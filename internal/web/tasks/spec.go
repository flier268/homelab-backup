package tasks

import (
	"fmt"
	"regexp"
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
)

// Kinds lists every kind, in the order the UI offers them.
var Kinds = []Kind{Backup, Validate, RepoTest, RepoCheck, RepoMaintain, RepoUnlock, RepoInit, Restore}

// ReadOnly reports whether a kind only reads: such tasks may run next to
// others. Every other kind takes the global lock or writes the repository,
// so the web UI runs one of them at a time.
func ReadOnly(k Kind) bool { return k == Validate || k == RepoTest }

// Spec is a task request plus what the server adds.
type Spec struct {
	ID        string    `json:"id"`
	Kind      Kind      `json:"kind"`
	Services  []string  `json:"services,omitempty"`
	Snapshot  string    `json:"snapshot,omitempty"`
	DryRun    bool      `json:"dry_run,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Client is the address the request came from (for the audit log).
	Client string `json:"client,omitempty"`
}

var (
	idRE       = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}-[0-9a-f]{8}$`)
	snapshotRE = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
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
	if len(s.Services) > 0 && s.Kind != Backup && s.Kind != Restore {
		return errs.Invalidf("%s does not take services", s.Kind)
	}
	if s.Snapshot != "" && s.Kind != Restore {
		return errs.Invalidf("%s does not take a snapshot", s.Kind)
	}
	if s.DryRun && s.Kind != RepoMaintain {
		return errs.Invalidf("%s does not take dry_run", s.Kind)
	}
	if s.Kind == Restore {
		if len(s.Services) != 1 {
			return errs.Invalidf("restore takes exactly one service")
		}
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
	}
	panic(fmt.Sprintf("tasks.Argv: unchecked kind %q", s.Kind))
}
