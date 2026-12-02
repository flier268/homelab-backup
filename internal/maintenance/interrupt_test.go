package maintenance

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/types"
)

func interrupt() error {
	errs.Interrupt()
	return errs.TakeInterrupt()
}

// The run-due loop records only errs.Exception errors: Ctrl-C ends it.
func TestInterruptStopsRunDue(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("one"), svc("two")}
	patch(t, &dueStatus, func(types.GlobalConfig, types.ServiceManifest, time.Time) (backupstate.Due, error) {
		return backupstate.Due{Due: true, Reason: "due"}, nil
	})
	var backed []string
	patch(t, &backupOne, func(_ types.GlobalConfig, m types.ServiceManifest, _ bool) error {
		backed = append(backed, m["service"].(string))
		return interrupt()
	})
	err := CmdRunDue(f.cfg)
	if !errs.Is(err, errs.KeyboardInterrupt) || !slices.Equal(backed, []string{"one"}) || strings.Contains(f.err.String(), "FAILURES") {
		t.Fatal(err, backed, f.err.String())
	}
}

// The retention loop of maintenance records only errs.Exception errors:
// Ctrl-C ends it.
func TestInterruptStopsMaintenance(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("first"), svc("second")}
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) { return types.BackupState{}, nil })
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	f.fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		return runner.Result{}, interrupt()
	}
	err := CmdMaintenance(f.cfg, MaintenanceArgs{})
	if !errs.Is(err, errs.KeyboardInterrupt) || !reflect.DeepEqual(f.argvs(), [][]string{forgetArgv("first")}) {
		t.Fatal(err, f.argvs())
	}
}

// CmdNotifyFailure's journal lookup catches errs.Exception errors, not Ctrl-C.
func TestInterruptedJournalLookupEndsNotifyFailure(t *testing.T) {
	f := newFixture(t)
	f.fake.Handler = func([]string, runner.Options) (runner.Result, error) { return runner.Result{}, interrupt() }
	err := CmdNotifyFailure(f.cfg, NotifyFailureArgs{Unit: "u.service", AlertPrinted: true})
	if !errs.Is(err, errs.KeyboardInterrupt) || len(f.pings) != 0 {
		t.Fatal(err, f.pings)
	}
}

// Notify returns no error; an interrupted ping leaves the interrupt pending
// and notify-failure returns it instead of the "not delivered" warning.
func TestInterruptedPingEndsNotifyFailure(t *testing.T) {
	f := newFixture(t)
	patch(t, &notify, func(types.GlobalConfig, string, bool) bool {
		errs.Interrupt()
		return false
	})
	err := CmdNotifyFailure(f.cfg, NotifyFailureArgs{Unit: "u.service", AlertPrinted: true})
	if !errs.Is(err, errs.KeyboardInterrupt) || strings.Contains(f.err.String(), "WARNING") {
		t.Fatal(err, f.err.String())
	}
}
