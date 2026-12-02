package restore

// Pins the order of the Docker steps of an existing-mode apply with
// --start, as parity/golden/restore-apply-docker-existing.txt records them
// (calls 7 to 19). Planning and the dynamic preflight run unpatched; only
// the Docker and rsync boundaries are recorders.

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// dockerExistingApply prepares the existing-mode apply of a stop-free
// Compose service with one path and one volume, with recorders at the
// Docker and rsync boundaries. composeFail and syncErr inject failures.
func dockerExistingApply(t *testing.T, composeFail func(args []string) error, syncErr error) (types.GlobalConfig, types.ServiceManifest, string, *[]string) {
	t.Helper()
	quiet(t)
	base := t.TempDir()
	m := testManifest(t, base)
	target := filepath.Join(base, "data")
	mkdirs(t, target)
	m["sources"] = map[string]any{
		"paths":   []any{map[string]any{"id": "conf", "path": target}},
		"volumes": []any{map[string]any{"id": "db", "compose_volume": "db"}},
	}
	restored := filepath.Join(base, "restores", "demo", "20260101-000000-000000001")
	mkdirs(t, filepath.Join(restored, "paths", "conf"), filepath.Join(restored, "volumes", "db"))
	writeRestoreInventory(t, restored, map[string]any{"version": 1, "service": "demo",
		"paths":   []any{map[string]any{"id": "conf", "path": target, "type": "directory", "present": true}},
		"volumes": []any{map[string]any{"id": "db", "compose_volume": "db", "actual_name": "demo_db", "present": true}},
		"compose": map[string]any{"project_name": "demo", "services": []any{"app"}, "compose_files": []any{"compose.yaml"},
			"volumes": []any{map[string]any{"id": "db", "logical_name": "db", "actual_name": "demo_db"}}}})
	writeFile(t, filepath.Join(restored, "_meta", "backup.yaml"),
		"version: 1\nservice: demo\nschedule:\n  cron: 0 0 * * *\nretention:\n  keep_last: 1\nconsistency:\n  mode: external\n"+
			"sources:\n  paths:\n  - {id: conf, path: "+target+"}\n  volumes:\n  - {id: db, compose_volume: db}\n")

	var events []string
	record := func(event string) { events = append(events, event) }
	patch(t, &loadManifest, func(types.GlobalConfig, string) (types.ServiceManifest, error) { return m, nil })
	patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) {
		record("compose config")
		return map[string]any{"name": "demo", "services": map[string]any{"app": map[string]any{}},
			"volumes": map[string]any{"db": map[string]any{"name": "demo_db"}}}, nil
	})
	patch(t, &dockerVolumeExists, func(name string) (bool, error) { record("volume exists " + name); return true, nil })
	patch(t, &validateVolumeIdentity, func(name, project, logical string) (map[string]any, error) {
		record("volume identity " + name + " " + project + " " + logical)
		return nil, nil
	})
	patch(t, &runningServices, func(types.ServiceManifest) ([]string, error) { record("compose ps"); return []string{"app"}, nil })
	patch(t, &dockerMountConflicts, func(paths, names []string, opts storage.MountConflictOptions) ([]string, error) {
		record("mount users " + strings.Join(names, ","))
		return nil, nil
	})
	patch(t, &dockerProjectContainers, func(project string, stopped bool) ([]string, error) {
		record("project containers " + project)
		return nil, nil
	})
	patch(t, &composeRun, func(_ types.ServiceManifest, args []string, _ runner.Options, _ runner.Func) (runner.Result, error) {
		record("compose " + strings.Join(args, " "))
		if composeFail != nil {
			if err := composeFail(args); err != nil {
				return runner.Result{}, err
			}
		}
		return runner.Result{}, nil
	})
	patch(t, &restorePathSourceFn, func(_ types.ServiceManifest, _ string, source map[string]any, _ *Inventory, _ pathRestoreOptions) error {
		record("rsync path " + str(source["id"]))
		return nil
	})
	patch(t, &syncVolumes, func(_ types.GlobalConfig, _ string, resolved []storage.ResolvedVolume) error {
		record("volume helper " + resolved[0].Name)
		return syncErr
	})
	return types.GlobalConfig{"services_root": base}, m, restored, &events
}

func TestDockerExistingApplyStepOrder(t *testing.T) {
	c, m, restored, recorded := dockerExistingApply(t, nil, nil)
	if err := ApplyOne(c, m, restored, true); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"compose config",
		"volume exists demo_db", "volume identity demo_db demo db",
		"compose ps",
		"mount users demo_db",
		"compose stop -t 120 app",
		"mount users demo_db",
		"project containers demo",
		"volume exists demo_db", "volume identity demo_db demo db",
		"rsync path conf",
		"volume helper demo_db",
		"compose up -d",
	}
	if !reflect.DeepEqual(*recorded, want) {
		t.Fatalf("events:\n got %q\nwant %q", *recorded, want)
	}
}

// Ports tests/test_restore_apply.py test_apply_reports_restart_failure: a
// failing "compose up" of the previously running services (no --start),
// after the data was restored, is the error ApplyOne returns, as the
// CommandError it is.
func TestApplyReportsRestartFailure(t *testing.T) {
	upErr := &runner.CommandError{Cmd: []string{"docker", "compose", "up", "-d"}, ReturnCode: 1}
	c, m, restored, recorded := dockerExistingApply(t, func(args []string) error {
		if len(args) > 0 && args[0] == "up" {
			return upErr
		}
		return nil
	}, nil)
	err := ApplyOne(c, m, restored, false)
	ce, ok := runner.AsCommandError(err)
	if !ok || ce != upErr {
		t.Fatalf("err = %v, want the compose up CommandError", err)
	}
	if !slices.Contains(*recorded, "volume helper demo_db") {
		t.Fatalf("the data was not restored before the restart: %q", *recorded)
	}
}

// Ports tests/test_restore_apply.py test_apply_failure_does_not_restart_services:
// with --start, a data restore failure leaves the stopped services stopped
// (no "compose up") and is the error returned.
func TestApplyFailureDoesNotRestartServices(t *testing.T) {
	c, m, restored, recorded := dockerExistingApply(t, nil, errs.Runtime("restore failed"))
	err := ApplyOne(c, m, restored, true)
	if !errs.Is(err, errs.RuntimeError) || !strings.Contains(err.Error(), "restore failed") {
		t.Fatalf("err = %v", err)
	}
	stopped := false
	for _, event := range *recorded {
		stopped = stopped || strings.HasPrefix(event, "compose stop")
		if strings.HasPrefix(event, "compose up") {
			t.Fatalf("services were restarted after a failed restore: %q", *recorded)
		}
	}
	if !stopped {
		t.Fatalf("services were not stopped: %q", *recorded)
	}
}
