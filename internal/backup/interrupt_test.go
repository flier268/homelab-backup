package backup

import (
	"slices"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/types"
)

func interrupt() error {
	errs.Interrupt()
	return errs.TakeInterrupt()
}

// CmdBackup's loop records only errs.Exception errors; an interrupt ends the batch
// (no later service, no BACKUP FAILURES summary) and the lock is released.
func TestInterruptStopsTheBatch(t *testing.T) {
	f := newCommand(t)
	f.fail["one"] = interrupt()
	_, stderr := captureOutput(t)
	err := CmdBackup(f.config, BackupArgs{Services: []string{"one", "two"}})
	if !errs.Is(err, errs.KeyboardInterrupt) || !slices.Equal(f.calls, []string{"one"}) || stderr.Len() != 0 {
		t.Fatal(err, f.calls, stderr)
	}
	if lock.Held(f.config["lock_file"].(string)) {
		t.Fatal("lock not released")
	}
}

// recordPrecommitFailure handles only errs.Exception errors, so an
// interrupted backup keeps last_result "running" and runs no on_failure
// actions.
func TestInterruptedStagingIsNotRecordedAsFailure(t *testing.T) {
	f := newWorkflow(t)
	patch(t, &stageService, func(types.GlobalConfig, types.ServiceManifest, bool) (string, error) { return "", interrupt() })
	err := BackupOne(f.config, f.m, false)
	wantKind(t, err, errs.KeyboardInterrupt)
	if len(f.saved) != 1 || len(f.failures) != 0 {
		t.Fatal(f.saved, f.failures)
	}
}
