package restore

// Ports RestoreApplyPreflightTests and RestoreApplyLifecycleTests of
// tests/test_restore_apply.py.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

func allPhaseActions(phases ...string) map[string]any {
	restore := map[string]any{}
	for _, phase := range phases {
		restore[phase] = []any{map[string]any{"name": phase, "command": []any{"/usr/bin/true"}, "run_as": "root"}}
	}
	return map[string]any{"restore": restore}
}

// lifecycle records the phases ApplyOne goes through with every step
// replaced by a recorder; fail maps a step to the error it returns.
type lifecycle struct {
	events []string
	fail   map[string]error
	result map[string][]actions.Failure
}

func (l *lifecycle) step(name string) error {
	l.events = append(l.events, name)
	return l.fail[name]
}

func installLifecycle(t *testing.T, plan *RestorePlan) *lifecycle {
	l := &lifecycle{fail: map[string]error{}, result: map[string][]actions.Failure{}}
	usePlan(t, plan)
	patch(t, &stopRunningServicesFn, func(*RestorePlan) error { return l.step("stop") })
	patch(t, &dynamicPreflightFn, func(types.GlobalConfig, *RestorePlan) error { return l.step("preflight") })
	patch(t, &restoreDataFn, func(types.GlobalConfig, *RestorePlan, *restoreChanges, string) error { return l.step("data") })
	patch(t, &publishControlsFn, func(types.GlobalConfig, types.ServiceManifest, *RestorePlan, *restoreChanges) error {
		return l.step("publish")
	})
	patch(t, &restartServicesFn, func(*RestorePlan, []string, bool) error { return l.step("restart") })
	patch(t, &runRestoreActionsFn, func(_ *RestorePlan, _ string, phase string, _ error, failurePhase string) ([]actions.Failure, error) {
		if phase == "on_failure" {
			l.events = append(l.events, "on_failure:"+failurePhase)
			return nil, l.fail[phase]
		}
		return l.result[phase], l.step(phase)
	})
	patch(t, &stopHookStartedServicesFn, func(*RestorePlan) error { return l.step("reconcile") })
	return l
}

func existingPlan(m map[string]any, running ...string) *RestorePlan {
	return &RestorePlan{Root: "/restore", Inventory: pathInventory(), Manifest: m, Mode: "existing",
		RunningServices: running, ProjectName: "demo"}
}

func TestRestoreActionsWrapDataAndRestartInPhaseOrder(t *testing.T) {
	quiet(t)
	m := map[string]any{"service": "demo", "consistency": map[string]any{"mode": "files"},
		"actions": allPhaseActions("before", "after", "finally", "on_success", "on_failure")}
	l := installLifecycle(t, existingPlan(m))
	if err := ApplyOne(types.GlobalConfig{}, m, "/restore", false); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop", "preflight", "before", "data", "publish", "after", "finally", "restart", "on_success"}
	if !reflect.DeepEqual(l.events, want) {
		t.Fatalf("events = %v", l.events)
	}
}

func TestRebuildPublishesControlsBeforeData(t *testing.T) {
	quiet(t)
	m := map[string]any{"service": "demo"}
	plan := existingPlan(m)
	plan.Mode = "rebuild"
	l := installLifecycle(t, plan)
	if err := ApplyOne(types.GlobalConfig{}, m, "/restore", false); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop", "preflight", "before", "publish", "data", "after", "finally", "restart", "on_success"}
	if !reflect.DeepEqual(l.events, want) {
		t.Fatalf("events = %v", l.events)
	}
}

func TestRestoreAfterFailureRunsFinallyAndFailureButNotRestart(t *testing.T) {
	_, errOut := quiet(t)
	m := map[string]any{"service": "demo", "consistency": map[string]any{"mode": "files"}}
	l := installLifecycle(t, existingPlan(m))
	l.fail["after"] = errs.Runtime("import failed")
	err := ApplyOne(types.GlobalConfig{}, m, "/restore", false)
	if err == nil || err.Error() != "import failed" {
		t.Fatalf("err = %v", err)
	}
	want := []string{"stop", "preflight", "before", "data", "publish", "after", "finally", "on_failure:after", "reconcile"}
	if !reflect.DeepEqual(l.events, want) {
		t.Fatalf("events = %v", l.events)
	}
	// Files mode: no "services remain stopped".
	if got := errOut.String(); !strings.Contains(got, "ERROR: restore failed after live mutation\n") {
		t.Fatalf("stderr = %q", got)
	}
}

func TestDockerRestoreFailureAfterMutationReportsStoppedServices(t *testing.T) {
	_, errOut := quiet(t)
	m := map[string]any{"service": "demo", "_dir": "/srv/demo",
		"sources": map[string]any{"paths": []any{map[string]any{"id": "data", "path": "data"}}}}
	plan := existingPlan(m)
	plan.Inventory = pathInventory(dirEntry("data", "data"))
	plan.Volumes = []storage.ResolvedVolume{{Source: map[string]any{"id": "db"}, Name: "demo_db"}}
	usePlan(t, plan)
	patch(t, &stopRunningServicesFn, func(*RestorePlan) error { return nil })
	patch(t, &restorePathSourceFn, func(types.ServiceManifest, string, map[string]any, *Inventory, pathRestoreOptions) error {
		return errs.Runtime("rsync failed")
	})
	patch(t, &stopHookStartedServicesFn, func(*RestorePlan) error { return nil })
	if err := ApplyOne(types.GlobalConfig{}, m, "/restore", false); !errs.Is(err, errs.RuntimeError) {
		t.Fatalf("err = %v", err)
	}
	want := "ERROR: restore failed after live mutation; services remain stopped\n  - possibly modified: /srv/demo/data\n"
	if got := errOut.String(); !strings.Contains(got, want) {
		t.Fatalf("stderr = %q", got)
	}
}

func TestFinallyFailureIsNotedOnThePrimaryError(t *testing.T) {
	quiet(t)
	m := map[string]any{"service": "demo", "consistency": map[string]any{"mode": "files"}}
	l := installLifecycle(t, existingPlan(m))
	l.fail["after"] = errs.Runtime("import failed")
	l.fail["finally"] = errs.Value("cleanup failed")
	err := ApplyOne(types.GlobalConfig{}, m, "/restore", false)
	if !errs.Is(err, errs.RuntimeError) {
		t.Fatalf("err = %v", err)
	}
	if !slices.Contains(errs.Notes(err), "restore.finally also failed: ValueError: cleanup failed") {
		t.Fatalf("notes = %v", errs.Notes(err))
	}
	if !slices.Contains(l.events, "on_failure:after") {
		t.Fatalf("events = %v", l.events)
	}
}

func TestFinallyFailureAloneFailsTheRestore(t *testing.T) {
	quiet(t)
	m := map[string]any{"service": "demo", "consistency": map[string]any{"mode": "files"}}
	l := installLifecycle(t, existingPlan(m))
	l.fail["finally"] = errs.Runtime("cleanup failed")
	if err := ApplyOne(types.GlobalConfig{}, m, "/restore", false); err == nil {
		t.Fatal("restore succeeded")
	}
	if !slices.Contains(l.events, "on_failure:finally") || slices.Contains(l.events, "restart") {
		t.Fatalf("events = %v", l.events)
	}
}

func applyWithOptionalFailures(t *testing.T, failAfter bool) string {
	_, errOut := quiet(t)
	m := map[string]any{"service": "demo", "consistency": map[string]any{"mode": "files"}}
	l := installLifecycle(t, existingPlan(m))
	l.result["before"] = []actions.Failure{{Phase: "before", Name: "before-hook", Result: "failed"}}
	l.result["finally"] = []actions.Failure{{Phase: "finally", Name: "finally-hook", Result: "timeout"}}
	if failAfter {
		l.fail["after"] = errs.Runtime("import failed")
	}
	err := ApplyOne(types.GlobalConfig{}, m, "/restore", false)
	if (err != nil) != failAfter {
		t.Fatalf("err = %v", err)
	}
	return errOut.String()
}

func TestOptionalRestoreActionFailuresAreSummarized(t *testing.T) {
	for _, failAfter := range []bool{false, true} {
		got := applyWithOptionalFailures(t, failAfter)
		for _, want := range []string{"WARNING: 2 optional restore action(s)",
			"restore.before 'before-hook': failed", "restore.finally 'finally-hook': timeout"} {
			if !strings.Contains(got, want) {
				t.Fatalf("failAfter=%v: stderr %q lacks %q", failAfter, got, want)
			}
		}
	}
}

func TestRestoreFailureEnvironmentUsesTriggeringPhase(t *testing.T) {
	m := map[string]any{"service": "demo", "actions": map[string]any{"restore": map[string]any{
		"on_failure": []any{map[string]any{"name": "notify", "command": []any{"/usr/bin/true"}, "run_as": "root"}}}}}
	var env map[string]string
	patch(t, &runActions, func(_ types.ServiceManifest, op, phase string, extra map[string]string) ([]actions.Failure, error) {
		env = extra
		return nil, nil
	})
	if _, err := runRestoreActions(existingPlan(m), "/restore", "on_failure", errs.Runtime("import failed"), "after"); err != nil {
		t.Fatal(err)
	}
	if env["BACKUPCTL_FAILURE_PHASE"] != "after" || env["BACKUPCTL_RESTORE_ROOT"] != "/restore" || env["BACKUPCTL_RESTORE_MODE"] != "existing" {
		t.Fatalf("env = %v", env)
	}
}

func TestOnSuccessFailureReconcilesAfterOnFailureActions(t *testing.T) {
	quiet(t)
	m := map[string]any{"service": "demo"}
	l := installLifecycle(t, existingPlan(m, "app"))
	l.fail["on_success"] = errs.Runtime("notification failed")
	err := ApplyOne(types.GlobalConfig{}, m, "/restore", false)
	if err == nil || err.Error() != "notification failed" {
		t.Fatalf("err = %v", err)
	}
	want := []string{"stop", "preflight", "before", "data", "publish", "after", "finally", "restart",
		"on_success", "on_failure:on_success", "restart"}
	if !reflect.DeepEqual(l.events, want) {
		t.Fatalf("events = %v", l.events)
	}
}

func TestRestartFailureRunsOnFailureAndStopsHookServices(t *testing.T) {
	quiet(t)
	m := map[string]any{"service": "demo"}
	l := installLifecycle(t, existingPlan(m, "app"))
	l.fail["restart"] = errs.Runtime("up failed")
	if err := ApplyOne(types.GlobalConfig{}, m, "/restore", false); err == nil {
		t.Fatal("restore succeeded")
	}
	want := []string{"stop", "preflight", "before", "data", "publish", "after", "finally", "restart",
		"on_failure:restart", "reconcile"}
	if !reflect.DeepEqual(l.events, want) {
		t.Fatalf("events = %v", l.events)
	}
}

func TestStartIsRejectedForFilesModeBeforeMutation(t *testing.T) {
	quiet(t)
	m := map[string]any{"service": "demo", "consistency": map[string]any{"mode": "files"},
		"sources": map[string]any{"paths": []any{}, "volumes": []any{}}}
	l := installLifecycle(t, existingPlan(m))
	if err := ApplyOne(types.GlobalConfig{}, m, "/restore", true); !errs.Is(err, errs.ValueError) {
		t.Fatalf("err = %v", err)
	}
	if len(l.events) != 0 {
		t.Fatalf("events = %v", l.events)
	}
}

// composeRecorder fakes manifest.ComposeRun and records the Compose args.
func composeRecorder(t *testing.T, fail func(args []string) error) *[][]string {
	var calls [][]string
	patch(t, &composeRun, func(_ types.ServiceManifest, args []string, _ runner.Options, _ runner.Func) (runner.Result, error) {
		calls = append(calls, args)
		if fail != nil {
			return runner.Result{}, fail(args)
		}
		return runner.Result{}, nil
	})
	return &calls
}

func TestRebuildWithoutStartDoesNotTouchComposeProject(t *testing.T) {
	calls := composeRecorder(t, nil)
	plan := existingPlan(map[string]any{"service": "demo"})
	plan.Mode = "rebuild"
	if err := restartServices(plan, nil, false); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 {
		t.Fatalf("compose calls %v", *calls)
	}
}

func TestRebuildRestoreActionsRemoveTemporaryContainersWithoutVolumes(t *testing.T) {
	calls := composeRecorder(t, nil)
	patch(t, &runningServices, func(types.ServiceManifest) ([]string, error) {
		t.Fatal("running_services called")
		return nil, nil
	})
	plan := existingPlan(map[string]any{"service": "demo", "actions": allPhaseActions("after")})
	plan.Mode = "rebuild"
	if err := stopHookStartedServices(plan); err != nil {
		t.Fatal(err)
	}
	if err := restartServices(plan, nil, false); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"down", "--remove-orphans"}, {"down", "--remove-orphans"}}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("compose calls %v", *calls)
	}
}

func TestExistingRestoreStopsOnlyServicesStartedByActions(t *testing.T) {
	calls := composeRecorder(t, nil)
	patch(t, &runningServices, func(types.ServiceManifest) ([]string, error) { return []string{"app", "postgres"}, nil })
	plan := existingPlan(map[string]any{"service": "demo", "actions": allPhaseActions("after")}, "app")
	if err := restartServices(plan, []string{"app"}, false); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"stop", "postgres"}, {"up", "-d", "--no-deps", "app"}}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("compose calls %v", *calls)
	}
}

func TestPreflightErrorIsNotReplacedByRestartError(t *testing.T) {
	_, errOut := quiet(t)
	m := map[string]any{"_dir": "/service", "service": "demo"}
	usePlan(t, existingPlan(m, "app"))
	primary := errs.Runtime("preflight conflict")
	patch(t, &dynamicPreflightFn, func(types.GlobalConfig, *RestorePlan) error { return primary })
	calls := composeRecorder(t, func(args []string) error {
		if slices.Contains(args, "up") {
			return &runner.CommandError{Cmd: append([]string{"docker", "compose"}, args...), ReturnCode: 1}
		}
		return nil
	})
	err := ApplyOne(types.GlobalConfig{}, m, "/restore", false)
	if !errors.Is(err, primary) {
		t.Fatalf("err = %v, want the preflight error", err)
	}
	if !slices.ContainsFunc(*calls, func(args []string) bool { return slices.Contains(args, "up") }) {
		t.Fatalf("no recovery attempted: %v", *calls)
	}
	if !strings.Contains(errOut.String(), "service recovery after restore preflight cleanup also failed") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestPartialStopFailureAttemptsToRestoreOriginalServices(t *testing.T) {
	quiet(t)
	m := map[string]any{"_dir": "/service", "service": "demo", "actions": allPhaseActions("on_failure")}
	usePlan(t, existingPlan(m, "one", "two"))
	stopError := &runner.CommandError{Cmd: []string{"docker", "compose", "stop"}, ReturnCode: 1}
	calls := composeRecorder(t, func(args []string) error {
		if slices.Contains(args, "stop") {
			return stopError
		}
		return nil
	})
	var events []string
	patch(t, &runRestoreActionsFn, func(_ *RestorePlan, _ string, phase string, _ error, failurePhase string) ([]actions.Failure, error) {
		events = append(events, phase+":"+failurePhase)
		return nil, nil
	})
	patch(t, &stopHookStartedServicesFn, func(*RestorePlan) error {
		events = append(events, "reconcile")
		return nil
	})
	err := ApplyOne(types.GlobalConfig{}, m, "/restore", false)
	if ce, ok := runner.AsCommandError(err); !ok || ce != stopError {
		t.Fatalf("err = %v, want the stop error", err)
	}
	if !reflect.DeepEqual(events, []string{"on_failure:stop", "reconcile"}) {
		t.Fatalf("events = %v", events)
	}
	if !slices.ContainsFunc(*calls, func(args []string) bool { return slices.Contains(args, "up") }) {
		t.Fatalf("no recovery attempted: %v", *calls)
	}
}

// writeRestoreInventory ports tests.helpers.write_restore_inventory for a
// Docker inventory without sources.
func writeRestoreInventory(t *testing.T, root string, payload map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "_meta", "inventory.json"), string(raw))
}

func TestApplyRejectsDirectoryInventoryBackedByStagedSymlink(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	target := filepath.Join(base, "demo", "data")
	restoreRoot := filepath.Join(base, "restore")
	mkdirs(t, target, filepath.Join(restoreRoot, "paths"))
	if err := os.Symlink(target, filepath.Join(restoreRoot, "paths", "data")); err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"service": "demo", "_dir": filepath.Join(base, "demo"), "version": 1,
		"schedule": map[string]any{"cron": "0 0 * * *"}, "retention": map[string]any{"keep_last": 1},
		"compose": map[string]any{"files": []any{"compose.yaml"}}, "consistency": map[string]any{"mode": "external"},
		"sources": map[string]any{"paths": []any{map[string]any{"id": "data", "path": target}}, "volumes": []any{}}}
	writeRestoreInventory(t, restoreRoot, map[string]any{"version": 1, "service": "demo",
		"paths":   []any{map[string]any{"id": "data", "path": target, "type": "directory", "present": true}},
		"volumes": []any{},
		"compose": map[string]any{"project_name": "demo", "services": []any{}, "compose_files": []any{"compose.yaml"}, "volumes": []any{}}})
	patch(t, &runningServices, func(types.ServiceManifest) ([]string, error) {
		t.Fatal("running_services called")
		return nil, nil
	})
	patch(t, &restorePathSourceFn, func(types.ServiceManifest, string, map[string]any, *Inventory, pathRestoreOptions) error {
		t.Fatal("restore_path_source called")
		return nil
	})
	err := ApplyOne(types.GlobalConfig{}, m, restoreRoot, false)
	if !errs.Is(err, errs.RuntimeError) || !strings.Contains(err.Error(), "directory artifact is missing") {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyRejectsForeignOrMissingInventory(t *testing.T) {
	quiet(t)
	for _, payload := range []map[string]any{
		{"version": 1, "service": "other-service", "paths": []any{}, "volumes": []any{}, "compose": map[string]any{}},
		nil,
	} {
		root := t.TempDir()
		restoreRoot := filepath.Join(root, "restore")
		mkdirs(t, restoreRoot)
		if payload != nil {
			writeRestoreInventory(t, restoreRoot, payload)
		}
		m := map[string]any{"service": "demo", "_dir": filepath.Join(root, "demo"), "version": 1,
			"schedule": map[string]any{"cron": "0 0 * * *"}, "retention": map[string]any{"keep_last": 1},
			"sources": map[string]any{"paths": []any{}, "volumes": []any{}}, "consistency": map[string]any{"mode": "external"}}
		patch(t, &runningServices, func(types.ServiceManifest) ([]string, error) {
			t.Fatal("running_services called")
			return nil, nil
		})
		err := ApplyOne(types.GlobalConfig{}, m, restoreRoot, false)
		want := "inventory is missing"
		if payload != nil {
			want = "other-service"
		}
		if !errs.Is(err, errs.RuntimeError) || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	}
}

func TestDynamicRebuildRejectsTargetsThatAppeared(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	serviceDir := filepath.Join(root, "trusted", "demo")
	mkdirs(t, serviceDir)
	writeFile(t, filepath.Join(serviceDir, "optional"), "stale")
	source := map[string]any{"id": "optional", "path": "optional", "required": false}
	m := rebuildManifest(serviceDir, []any{source}, nil)
	entry := dirEntry("optional", "optional")
	entry.Present, entry.Type = false, ""
	plan := &RestorePlan{Root: root, Inventory: pathInventory(entry), Manifest: m, Mode: "rebuild", ProjectName: "demo"}
	patch(t, &prepareRestorePlanFn, func(types.GlobalConfig, types.ServiceManifest, string) (*RestorePlan, error) { return plan, nil })
	patch(t, &dockerMountConflicts, func([]string, []string, storage.MountConflictOptions) ([]string, error) { return nil, nil })
	patch(t, &dockerProjectContainers, func(string, bool) ([]string, error) { return nil, nil })
	runnertest.Install(t, &run)
	err := ApplyOne(types.GlobalConfig{}, m, root, false)
	if !errs.Is(err, errs.RuntimeError) || !strings.Contains(err.Error(), "target appeared") {
		t.Fatalf("err = %v", err)
	}

	plan = &RestorePlan{Root: root, Inventory: pathInventory(), Manifest: rebuildManifest(serviceDir, nil, nil),
		Mode: "rebuild", AllVolumeNames: []string{"demo_cache"}, ProjectName: "demo"}
	patch(t, &dockerVolumeExists, func(string) (bool, error) { return true, nil })
	err = ApplyOne(types.GlobalConfig{}, plan.Manifest, root, false)
	if !errs.Is(err, errs.RuntimeError) || !strings.Contains(err.Error(), "volume appeared") {
		t.Fatalf("err = %v", err)
	}
}

func TestDynamicPreflightFailureRestartsPreviouslyRunningServices(t *testing.T) {
	quiet(t)
	m := map[string]any{"_dir": "/service", "service": "demo"}
	plan := existingPlan(m, "app")
	patch(t, &prepareRestorePlanFn, func(types.GlobalConfig, types.ServiceManifest, string) (*RestorePlan, error) { return plan, nil })
	patch(t, &dockerMountConflicts, func([]string, []string, storage.MountConflictOptions) ([]string, error) {
		return []string{"other-container"}, nil
	})
	calls := composeRecorder(t, nil)
	err := ApplyOne(types.GlobalConfig{}, m, "/restore", false)
	if !errs.Is(err, errs.RuntimeError) || !strings.Contains(err.Error(), "used by containers") {
		t.Fatalf("err = %v", err)
	}
	want := [][]string{{"stop", "-t", "120", "app"}, {"up", "-d", "--no-deps", "app"}}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("compose calls %v", *calls)
	}
}

func TestRebuildComposeVolumeIsCreatedDirectlyFromModelBeforeRestore(t *testing.T) {
	root := t.TempDir()
	source := map[string]any{"id": "db", "compose_volume": "db"}
	m := rebuildManifest(filepath.Join(root, "demo"), nil, []any{source})
	m["compose"] = map[string]any{"files": []any{"compose.yaml"}}
	plan := &RestorePlan{Root: root, Manifest: m, Mode: "rebuild",
		Volumes: []storage.ResolvedVolume{{Source: source, Name: "demo_db"}}, AllVolumeNames: []string{"demo_db"}, ProjectName: "demo"}
	model := map[string]any{"name": "demo",
		"services": map[string]any{"app": map[string]any{"volumes": []any{map[string]any{"type": "volume", "source": "db"}}}},
		"volumes": map[string]any{"db": map[string]any{"name": "demo_db", "driver": "custom-driver",
			"driver_opts": map[string]any{"device": "/dev/example"}}}}
	var events []string
	patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) { return model, nil })
	patch(t, &dockerVolumeExists, func(string) (bool, error) { return false, nil })
	patch(t, &createRestoreVolume, func(name, _ string, _ map[string]any, opts storage.RestoreVolumeOptions) error {
		if name != "demo_db" || opts.Driver != "custom-driver" || opts.ProjectName != "demo" || opts.OperationID != "operation" ||
			!reflect.DeepEqual(opts.DriverOpts, map[string]any{"device": "/dev/example"}) ||
			!reflect.DeepEqual(opts.Labels, map[string]any{}) {
			t.Fatalf("create_restore_volume(%q, %+v)", name, opts)
		}
		opts.OnCreated(name)
		events = append(events, "volume-create")
		return nil
	})
	patch(t, &syncVolumes, func(_ types.GlobalConfig, _ string, resolved []storage.ResolvedVolume) error {
		if !reflect.DeepEqual(resolved, []storage.ResolvedVolume{{Source: source, Name: "demo_db"}}) {
			t.Fatalf("resolved = %v", resolved)
		}
		events = append(events, "restore")
		return nil
	})
	calls := composeRecorder(t, nil)
	if err := restoreData(types.GlobalConfig{}, plan, &restoreChanges{}, "operation"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(events, []string{"volume-create", "restore"}) || len(*calls) != 0 {
		t.Fatalf("events %v, compose %v", events, *calls)
	}

	// An external Compose volume is refused before anything is created.
	model["volumes"] = map[string]any{"db": map[string]any{"name": "demo_db", "external": true}}
	events = nil
	err := restoreData(types.GlobalConfig{}, plan, &restoreChanges{}, "operation")
	if !errs.Is(err, errs.RuntimeError) || !strings.Contains(err.Error(), "external Compose volume") || len(events) != 0 {
		t.Fatalf("err = %v, events %v", err, events)
	}
}
