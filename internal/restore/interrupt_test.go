package restore

import (
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/types"
)

// _apply_stopped handles failures under "except Exception" only: Python's
// KeyboardInterrupt mid-restore skips the finally and on_failure actions,
// the rebuild rollback and the restart. The services stay stopped.
func TestInterruptedApplyRunsNoRollbackOrRestart(t *testing.T) {
	_, errOut := quiet(t)
	var events []string
	plan := &RestorePlan{Mode: "rebuild", Manifest: map[string]any{}}
	patch(t, &prepareRestorePlanFn, func(types.GlobalConfig, types.ServiceManifest, string) (*RestorePlan, error) { return plan, nil })
	record := func(name string) error { events = append(events, name); return nil }
	patch(t, &stopRunningServicesFn, func(*RestorePlan) error { return record("stop") })
	patch(t, &dynamicPreflightFn, func(types.GlobalConfig, *RestorePlan) error { return record("preflight") })
	patch(t, &publishControlsFn, func(types.GlobalConfig, types.ServiceManifest, *RestorePlan, *restoreChanges) error {
		return record("publish")
	})
	patch(t, &restoreDataFn, func(types.GlobalConfig, *RestorePlan, *restoreChanges, string) error {
		events = append(events, "restore-data")
		errs.Interrupt()
		return errs.TakeInterrupt()
	})
	patch(t, &runRestoreActionsFn, func(_ *RestorePlan, _ string, phase string, _ error, _ string) ([]actions.Failure, error) {
		return nil, record("actions " + phase)
	})
	patch(t, &rollbackFn, func(*rollbackLedger, *error) error { return record("rollback") })
	patch(t, &restartServicesFn, func(*RestorePlan, []string, bool) error { return record("restart") })
	patch(t, &newOperationID, func() string { return "operation" })
	runnertest.Install(t, &run)
	err := ApplyOne(types.GlobalConfig{}, map[string]any{}, "/restore", false)
	if !errs.Is(err, errs.KeyboardInterrupt) || errOut.Len() != 0 {
		t.Fatalf("err %v stderr %q", err, errOut)
	}
	if !reflect.DeepEqual(events, []string{"stop", "preflight", "actions before", "publish", "restore-data"}) {
		t.Fatalf("events = %v", events)
	}
}

// cmd_restore's loop catches Exception: Ctrl-C ends the batch, without the
// next service and without a RESTORE FAILURES summary.
func TestInterruptStopsTheRestoreBatch(t *testing.T) {
	_, errOut := quiet(t)
	commandSeams(t, "one", "two")
	errs.Interrupt()
	calls := recordRestoreOne(t, "/restore", map[string]error{"one": errs.TakeInterrupt()})
	err := CmdRestore(types.GlobalConfig{"host_id": "host"}, RestoreArgs{All: true, Yes: true, KeepManifest: true, Snapshot: "latest"})
	if !errs.Is(err, errs.KeyboardInterrupt) || len(*calls) != 1 || strings.Contains(errOut.String(), "FAILURES") {
		t.Fatalf("err %v calls %v stderr %q", err, *calls, errOut)
	}
}
