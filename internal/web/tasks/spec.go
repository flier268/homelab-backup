package tasks

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
)

// Kind is what a task does.
type Kind string

// The kinds the web UI may start. None of them changes service data: a
// restore only downloads into restore_root.
const (
	Validate     Kind = "validate"
	Backup       Kind = "backup"
	RepoTest     Kind = "repo-test"
	RepoInit     Kind = "repo-init"
	RepoCheck    Kind = "repo-check"
	RepoMaintain Kind = "repo-maintain"
	RepoUnlock   Kind = "repo-unlock"
	Restore      Kind = "restore"
	// Destructive kinds: the server asks for the administrator password
	// and a typed confirmation first.
	RestoreApply   Kind = "restore-apply"
	SnapshotDelete Kind = "snapshot-delete"
	RestoreClean   Kind = "restore-clean"
	// RestoreInstallManifest installs a downloaded restore's reviewed
	// _meta/backup.yaml as a service's missing local manifest.
	RestoreInstallManifest Kind = "restore-install-manifest"
)

// Kinds lists every kind, in the order the UI offers them.
var Kinds = []Kind{Backup, Validate, RepoTest, RepoCheck, RepoMaintain, RepoUnlock, RepoInit, Restore,
	RestoreApply, SnapshotDelete, RestoreClean, RestoreInstallManifest}

// Destructive reports whether k replaces or deletes data, or installs a
// manifest that decides what a restore replaces: the server asks for the
// administrator and a typed confirmation first.
func Destructive(k Kind) bool {
	return k == RestoreApply || k == SnapshotDelete || k == RestoreClean || k == RestoreInstallManifest
}

// ReadOnly reports whether a kind only reads: such tasks may run next to
// others. Every other kind takes the global lock or writes the repository,
// so the web UI runs one of them at a time.
func ReadOnly(k Kind) bool { return k == Validate || k == RepoTest }

// Spec is a task request plus what the server adds.
type Spec struct {
	ID       string   `json:"id"`
	Kind     Kind     `json:"kind"`
	Services []string `json:"services,omitempty"`
	Snapshot string   `json:"snapshot,omitempty"`
	DryRun   bool     `json:"dry_run,omitempty"`
	// RestoreDir is restore_root/SERVICE/RESTORE_ID (restore-apply,
	// restore-install-manifest; the server fills it in from the
	// configuration).
	RestoreDir string `json:"restore_dir,omitempty"`
	// SHA256 is the digest of the manifest the user reviewed
	// (restore-install-manifest).
	SHA256 string `json:"sha256,omitempty"`
	// Start starts the Compose stack after restore-apply.
	Start bool `json:"start,omitempty"`
	// Prune reclaims space right after snapshot-delete.
	Prune bool `json:"prune,omitempty"`
	// Targets are SERVICE/RESTORE_ID for restore-clean ("all": every one).
	Targets   []string  `json:"targets,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Client is the address the request came from (for the audit log).
	Client string `json:"client,omitempty"`
}

var (
	idRE       = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}-[0-9a-f]{8}$`)
	snapshotRE = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
	sha256RE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// RestoreIDRE is the name of a downloaded restore (restore.restoreIDRE).
	RestoreIDRE = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9]{9}$`)
)

// ValidID reports whether id has the form NewID produces.
func ValidID(id string) bool { return idRE.MatchString(id) }

// Check validates the request fields of s for its kind.
func (s Spec) Check() error {
	known := false
	for _, k := range Kinds {
		known = known || k == s.Kind
	}
	if !known {
		return errs.Invalidf("unknown task kind %q", s.Kind)
	}
	for _, svc := range s.Services {
		if !manifest.ValidServiceName(svc) {
			return errs.Invalidf("invalid service name %q", svc)
		}
	}
	withRestoreDir := s.Kind == RestoreApply || s.Kind == RestoreInstallManifest
	oneService := s.Kind == Restore || withRestoreDir || s.Kind == SnapshotDelete
	if len(s.Services) > 0 && s.Kind != Backup && !oneService {
		return errs.Invalidf("%s does not take services", s.Kind)
	}
	if oneService && len(s.Services) != 1 {
		return errs.Invalidf("%s takes exactly one service", s.Kind)
	}
	if s.RestoreDir != "" && !withRestoreDir {
		return errs.Invalidf("%s does not take restore_dir", s.Kind)
	}
	if s.Start && s.Kind != RestoreApply {
		return errs.Invalidf("%s does not take start", s.Kind)
	}
	if s.Prune && s.Kind != SnapshotDelete {
		return errs.Invalidf("%s does not take prune", s.Kind)
	}
	if s.SHA256 != "" && s.Kind != RestoreInstallManifest {
		return errs.Invalidf("%s does not take sha256", s.Kind)
	}
	if len(s.Targets) > 0 && s.Kind != RestoreClean {
		return errs.Invalidf("%s does not take targets", s.Kind)
	}
	switch s.Kind {
	case RestoreApply, RestoreInstallManifest:
		if s.Kind == RestoreInstallManifest && !sha256RE.MatchString(s.SHA256) {
			return errs.Invalidf("sha256 must be the 64 character hexadecimal SHA-256 of the reviewed manifest")
		}
		if !filepath.IsAbs(s.RestoreDir) || !RestoreIDRE.MatchString(filepath.Base(s.RestoreDir)) ||
			filepath.Base(filepath.Dir(s.RestoreDir)) != s.Services[0] {
			return errs.Invalidf("restore_dir must be RESTORE_ROOT/%s/RESTORE_ID", s.Services[0])
		}
	case SnapshotDelete:
		if !snapshotRE.MatchString(s.Snapshot) {
			return errs.Invalidf("snapshot must be an 8-64 character hexadecimal ID")
		}
	case RestoreClean:
		if len(s.Targets) == 0 {
			return errs.Invalidf("restore-clean needs targets (SERVICE/RESTORE_ID or all)")
		}
		for _, t := range s.Targets {
			svc, id, ok := strings.Cut(t, "/")
			if t == "all" && len(s.Targets) == 1 {
				continue
			}
			if !ok || !manifest.ValidServiceName(svc) || !RestoreIDRE.MatchString(id) {
				return errs.Invalidf("invalid restore target %q; expected SERVICE/RESTORE_ID", t)
			}
		}
	}
	if s.Snapshot != "" && s.Kind != Restore && s.Kind != SnapshotDelete {
		return errs.Invalidf("%s does not take a snapshot", s.Kind)
	}
	if s.DryRun && s.Kind != RepoMaintain {
		return errs.Invalidf("%s does not take dry_run", s.Kind)
	}
	if s.Kind == Restore {
		if s.Snapshot != "" && s.Snapshot != "latest" && !snapshotRE.MatchString(s.Snapshot) {
			return errs.Invalidf("snapshot must be latest or an 8-64 character hexadecimal ID")
		}
	}
	return nil
}

// Argv returns the backupctl arguments for s (without the program name).
// It assumes Check passed.
func Argv(s Spec) []string {
	switch s.Kind {
	case Validate:
		return []string{"validate"}
	case Backup:
		return append([]string{"backup"}, s.Services...)
	case RepoTest:
		return []string{"repo", "test"}
	case RepoInit:
		return []string{"repo", "init"}
	case RepoCheck:
		// --no-wait: a web task never queues behind a running backup.
		return []string{"repo", "check", "--no-wait"}
	case RepoMaintain:
		argv := []string{"repo", "maintain", "--no-wait"}
		if s.DryRun {
			argv = append(argv, "--dry-run")
		}
		return argv
	case RepoUnlock:
		return []string{"repo", "unlock"}
	case Restore:
		snapshot := s.Snapshot
		if snapshot == "" {
			snapshot = "latest"
		}
		// Download only (no --apply); --yes because there is no terminal.
		return []string{"restore", s.Services[0], "--snapshot", snapshot, "--yes"}
	case RestoreApply:
		argv := []string{"restore", "apply", s.Services[0], s.RestoreDir, "--yes"}
		if s.Start {
			argv = append(argv, "--start")
		}
		return argv
	case RestoreInstallManifest:
		return []string{"restore", "install-manifest", s.Services[0], s.RestoreDir, "--sha256", s.SHA256, "--yes"}
	case SnapshotDelete:
		argv := []string{"snapshots", "delete", s.Services[0], s.Snapshot, "--yes"}
		if s.Prune {
			argv = append(argv, "--prune")
		}
		return argv
	case RestoreClean:
		if len(s.Targets) == 1 && s.Targets[0] == "all" {
			return []string{"restore", "clean", "--all", "--yes"}
		}
		return append(append([]string{"restore", "clean"}, s.Targets...), "--yes")
	}
	panic(fmt.Sprintf("tasks.Argv: unchecked kind %q", s.Kind))
}
