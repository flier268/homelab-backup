package btrfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

func identityError(e *entry, reason string) error {
	return errs.Runtime("Btrfs snapshot identity does not fully match state (%s); "+
		"refusing automatic deletion of %s. Inspect the snapshot and state file manually.",
		reason, errs.PyRepr(e.SnapshotPath))
}

// entryPaths ports _entry_paths: the anchor, workspace and snapshot of an
// entry, which must be <anchor>/.homelab-backup-snapshots/<name>.
func entryPaths(e *entry) (anchor, workspace, snapshot string, err error) {
	if anchor, err = security.LexicalAbsolute(e.WorkspaceAnchor); err != nil {
		return
	}
	if workspace, err = security.LexicalAbsolute(e.WorkspacePath); err != nil {
		return
	}
	if snapshot, err = security.LexicalAbsolute(e.SnapshotPath); err != nil {
		return
	}
	expected, err := snapshotParent(anchor)
	if err != nil {
		return
	}
	inside, err := security.PathContains(workspace, snapshot)
	if err != nil {
		return
	}
	if workspace != expected || filepath.Dir(snapshot) != workspace || !inside {
		err = identityError(e, "unexpected snapshot path")
	}
	return
}

// snapshotExists ports _snapshot_exists: only a missing entry is false.
func snapshotExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, errs.FromOS(err)
}

// validateCleanupIdentity ports _validate_cleanup_identity: the checks
// that must all pass before a recorded snapshot may be deleted. It never
// looks at the live source. With creating, the snapshot's own id and uuid
// are not yet recorded and are returned for adoption instead.
func validateCleanupIdentity(e *entry, creating bool) (string, *subvolume, error) {
	anchor, workspace, snapshot, err := entryPaths(e)
	if err != nil {
		return "", nil, err
	}
	var workspaceStat, snapshotStat unix.Stat_t
	_, err = security.ValidateControlDirectory(workspace, false)
	if err == nil {
		workspaceStat, err = lstat(workspace)
	}
	if err == nil {
		snapshotStat, err = lstat(snapshot)
	}
	if err != nil {
		if errs.Is(err, errs.FileNotFoundError) || errs.Is(err, errs.ValueError) {
			return "", nil, identityError(e, "workspace or snapshot path is invalid: "+err.Error())
		}
		return "", nil, err
	}
	if !allowedOwner(workspaceStat.Uid, workspaceStat.Gid) || workspaceStat.Mode&0o7777 != 0o700 ||
		snapshotStat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", nil, identityError(e, "workspace or snapshot path is invalid")
	}
	for _, p := range []string{anchor, workspace, snapshot} {
		uuid, err := filesystemUUID(p)
		if err != nil {
			return "", nil, err
		}
		if uuid != e.FilesystemUUID {
			return "", nil, identityError(e, "filesystem UUID")
		}
	}
	details, err := subvolumeDetails(snapshot, detailsOptions{})
	if err != nil {
		return "", nil, err
	}
	switch {
	case !details.ReadOnly:
		return "", nil, identityError(e, "snapshot is not read-only")
	case details.ParentUUID != e.SourceUUID:
		return "", nil, identityError(e, "parent UUID")
	case !creating && (e.SnapshotSubvolumeID == nil || details.ID != *e.SnapshotSubvolumeID):
		return "", nil, identityError(e, "snapshot subvolume ID")
	case !creating && (e.SnapshotUUID == nil || details.UUID != *e.SnapshotUUID):
		return "", nil, identityError(e, "snapshot UUID")
	}
	return snapshot, details, nil
}

// commitEntryRemoval ports _commit_entry_removal: drop the first entry,
// save the rest or remove the journal, and remove an empty workspace.
func commitEntryRemoval(c types.GlobalConfig, state *journal, workspace string) error {
	state.Snapshots = state.Snapshots[1:]
	var err error
	if len(state.Snapshots) > 0 {
		err = saveState(c, state)
	} else {
		err = clearState(c, state.Service)
	}
	if err != nil {
		return err
	}
	_ = unix.Rmdir(workspace) // _remove_empty_workspace ignores OSError
	return nil
}

// CleanupSnapshotState ports cleanup_snapshot_state: finish or refuse every
// journalled snapshot of service, oldest first.
//
//   - creating, snapshot absent: the entry is dropped.
//   - creating, snapshot present: its identity is checked (without id and
//     uuid), adopted into the entry as "deleting", then deleted.
//   - ready: the snapshot must exist and match fully; it becomes
//     "deleting" and is deleted.
//   - deleting: an absent snapshot is dropped, a present one is checked
//     again and deleted.
//
// Every delete is immediately preceded by a full identity check
// (validateCleanupIdentity), and the journal is written before it. Any
// mismatch stops with the entry left in the journal for the operator.
func CleanupSnapshotState(c types.GlobalConfig, service string) error {
	state, err := loadState(c, service)
	if err != nil || state == nil {
		return err
	}
	for len(state.Snapshots) > 0 {
		e := &state.Snapshots[0]
		_, workspace, snapshot, err := entryPaths(e)
		if err != nil {
			return err
		}
		exists, err := snapshotExists(snapshot)
		if err != nil {
			return err
		}
		switch e.Phase {
		case phaseCreating:
			if !exists {
				if err := commitEntryRemoval(c, state, workspace); err != nil {
					return err
				}
				continue
			}
			_, details, err := validateCleanupIdentity(e, true)
			if err != nil {
				return err
			}
			e.SnapshotSubvolumeID, e.SnapshotUUID = &details.ID, &details.UUID
			e.Phase = phaseDeleting
			if err := saveState(c, state); err != nil {
				return err
			}
		case phaseReady:
			if !exists {
				return identityError(e, "recorded snapshot is missing")
			}
			if _, _, err := validateCleanupIdentity(e, false); err != nil {
				return err
			}
			e.Phase = phaseDeleting
			if err := saveState(c, state); err != nil {
				return err
			}
		}
		if exists, err = snapshotExists(snapshot); err != nil {
			return err
		}
		if exists {
			if snapshot, _, err = validateCleanupIdentity(e, false); err != nil {
				return err
			}
			if _, err := run([]string{"btrfs", "subvolume", "delete", snapshot}, runner.Options{}); err != nil {
				return err
			}
			if _, err := run([]string{"btrfs", "subvolume", "sync", workspace}, runner.Options{}); err != nil {
				return err
			}
			if exists, err = snapshotExists(snapshot); err != nil {
				return err
			}
			if exists {
				return identityError(e, "snapshot still exists after deletion")
			}
		}
		if err := commitEntryRemoval(c, state, workspace); err != nil {
			return err
		}
	}
	return nil
}
