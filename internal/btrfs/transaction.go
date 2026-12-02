package btrfs

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

// ConflictChecker lists the containers that mount a snapshot workspace
// (capture passes docker_mount_conflicts).
type ConflictChecker func(workspace string) ([]string, error)

// SnapshotTransaction ports btrfs_snapshot.SnapshotTransaction. Python has
// no context manager here; the caller pairs Create with Cleanup:
//
//	tx := btrfs.NewSnapshotTransaction(c, m, checker)
//	defer runner.RunCleanup(&err, "Btrfs snapshot", tx.Cleanup)
//	overrides, err := tx.Create()
//
// Cleanup runs whether Create succeeded or not; it works from the journal
// on disk, so a partly created transaction is cleaned up too. RunCleanup
// keeps the first error and attaches a cleanup failure as a note.
type SnapshotTransaction struct {
	c         types.GlobalConfig
	m         types.ServiceManifest
	conflicts ConflictChecker
	overrides map[string]string
}

// NewSnapshotTransaction ports SnapshotTransaction(c, m, conflict_checker).
func NewSnapshotTransaction(c types.GlobalConfig, m types.ServiceManifest, conflicts ConflictChecker) *SnapshotTransaction {
	return &SnapshotTransaction{c: c, m: m, conflicts: conflicts, overrides: map[string]string{}}
}

func (t *SnapshotTransaction) service() string {
	service, _ := t.m["service"].(string)
	return service
}

// Create snapshots every path source that is a Btrfs subvolume and returns
// source id -> read-only snapshot path. Plain directories and missing
// optional sources are skipped.
func (t *SnapshotTransaction) Create() (map[string]string, error) {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	state := &journal{Version: stateVersion, Service: t.service(), OperationID: hex.EncodeToString(id), Snapshots: []entry{}}
	sources, _ := t.m["sources"].(map[string]any)
	paths, _ := sources["paths"].([]any)
	for _, item := range paths {
		source, _ := item.(map[string]any)
		if err := t.snapshotSource(state, source); err != nil {
			return nil, err
		}
	}
	return maps.Clone(t.overrides), nil
}

// Cleanup ports SnapshotTransaction.cleanup.
func (t *SnapshotTransaction) Cleanup() error {
	return CleanupSnapshotState(t.c, t.service())
}

// snapshotSource is one iteration of Python's create loop. The journal
// gets the "creating" intent before "btrfs subvolume snapshot" runs and the
// verified identity ("ready") after it.
func (t *SnapshotTransaction) snapshotSource(state *journal, source map[string]any) error {
	sourcePath, err := security.LexicalAbsolute(manifest.SourcePath(t.m, source))
	if err != nil {
		return err
	}
	fd, metadata, err := security.OpenDataPath(sourcePath)
	if err != nil {
		if required, ok := source["required"].(bool); ok && !required && errs.Is(err, errs.FileNotFoundError) {
			return nil
		}
		return err
	}
	defer unix.Close(fd)
	mount, err := containingMount(sourcePath)
	if err != nil {
		return err
	}
	procPath := fmt.Sprintf("/proc/self/fd/%d", fd)
	sourceDetails, err := subvolumeDetails(procPath, detailsOptions{
		allowPlain: true, filesystemType: mount.FilesystemType, passFDs: []int{fd}, opened: &metadata,
	})
	if err != nil || sourceDetails == nil {
		return err
	}
	anchor, err := snapshotWorkspaceAnchor(sourcePath)
	if err != nil {
		return err
	}
	workspace, err := snapshotParent(anchor)
	if err == nil {
		workspace, err = validateWorkspace(workspace)
	}
	if err != nil {
		return err
	}
	// Btrfs may give each subvolume its own st_dev; the filesystem UUID is
	// the cross-subvolume identity.
	fsUUID, err := filesystemUUID(anchor)
	if err != nil {
		return err
	}
	workspaceUUID, err := filesystemUUID(workspace)
	if err != nil {
		return err
	}
	if workspaceUUID != fsUUID {
		return errs.Runtime("Btrfs snapshot workspace is not on the source filesystem: %s", workspace)
	}
	conflicts, err := t.conflicts(workspace)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return errs.Runtime("Btrfs snapshot workspace is mounted by containers: %s", strings.Join(conflicts, ", "))
	}
	sourceID, _ := source["id"].(string)
	snapshot := workspace + "/" + snapshotName(state.Service, state.OperationID, sourceID)
	state.Snapshots = append(state.Snapshots, entry{
		Phase:             phaseCreating,
		SourceID:          sourceID,
		SourcePath:        sourcePath,
		SourceSubvolumeID: sourceDetails.ID,
		SourceUUID:        sourceDetails.UUID,
		FilesystemUUID:    fsUUID,
		WorkspaceAnchor:   anchor,
		WorkspacePath:     workspace,
		SnapshotPath:      snapshot,
	})
	e := &state.Snapshots[len(state.Snapshots)-1]
	if err := saveState(t.c, state); err != nil {
		return err
	}
	if _, err := run([]string{"btrfs", "subvolume", "snapshot", "-r", procPath, snapshot},
		runner.Options{PassFDs: []int{fd}}); err != nil {
		return err
	}
	details, err := subvolumeDetails(snapshot, detailsOptions{})
	if err != nil {
		return err
	}
	if !details.ReadOnly {
		return errs.Runtime("Btrfs created a writable snapshot: %s", snapshot)
	}
	if details.ParentUUID != sourceDetails.UUID {
		return errs.Runtime("Btrfs snapshot parent UUID does not match source: %s", snapshot)
	}
	e.SnapshotSubvolumeID, e.SnapshotUUID = &details.ID, &details.UUID
	e.Phase = phaseReady
	if err := saveState(t.c, state); err != nil {
		return err
	}
	t.overrides[sourceID] = snapshot
	return nil
}
