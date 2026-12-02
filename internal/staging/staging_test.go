package staging

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/capture"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// testManifest ports tests/helpers.manifest.
func testManifest(t *testing.T, root string, overrides map[string]any) types.ServiceManifest {
	t.Helper()
	dir := filepath.Join(root, "demo")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.Chmod(dir, 0o755))
	path := filepath.Join(dir, "backup.yaml")
	must(t, os.WriteFile(path, []byte("version: 1\nservice: demo\n"), 0o600))
	if _, err := os.Stat(filepath.Join(dir, "compose.yaml")); err != nil {
		must(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o600))
	}
	m := types.ServiceManifest{
		"_path": path, "_dir": dir, "version": 1, "service": "demo",
		"schedule":    map[string]any{"cron": "0 0 * * *"},
		"retention":   map[string]any{"keep_last": 1},
		"consistency": map[string]any{"mode": "external"},
		"sources":     map[string]any{"paths": []any{}, "volumes": []any{}},
	}
	for k, v := range overrides {
		m[k] = v
	}
	return m
}

func mode(name string) map[string]any { return map[string]any{"mode": name} }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantKind(t *testing.T, err error, kind *errs.Kind) {
	t.Helper()
	if !errs.Is(err, kind) {
		t.Fatalf("want %s, got %v", kind.Name(), err)
	}
}

func patch[T any](t *testing.T, target *T, value T) {
	previous := *target
	*target = value
	t.Cleanup(func() { *target = previous })
}

func quiet(t *testing.T) *bytes.Buffer {
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	return &errOut
}

type fixture struct {
	root     string
	config   types.GlobalConfig
	events   []string
	contexts []capture.StageContext
	result   capture.Result
	capErr   error
}

// setup ports the setUp / common_patches of tests/test_backup.py and
// tests/test_backup_modes.py: Docker preflight, the snapshot journal and
// capture are replaced; the staging directories are real.
func setup(t *testing.T) *fixture {
	f := &fixture{root: t.TempDir()}
	f.config = types.GlobalConfig{"staging_root": filepath.Join(f.root, "staging")}
	f.result = capture.Result{Paths: []storage.PathEntry{}, Volumes: []storage.VolumeEntry{}}
	patch(t, &cleanupSnapshotState, func(types.GlobalConfig, string) error {
		f.events = append(f.events, "snapshot-cleanup")
		return nil
	})
	patch(t, &validateDockerEnvironment, func() (string, error) { return "unix:///var/run/docker.sock", nil })
	patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) {
		return map[string]any{"name": "demo", "services": map[string]any{"app": map[string]any{}}, "volumes": map[string]any{}}, nil
	})
	patch(t, &validateRuntimeSources, func(types.GlobalConfig, types.ServiceManifest, map[string]any, bool) error { return nil })
	patch(t, &ensureVolumeHelperImage, func(types.GlobalConfig) (string, error) {
		f.events = append(f.events, "helper-image")
		return "", nil
	})
	patch(t, &captureStage, func(ctx capture.StageContext) (capture.Result, error) {
		f.contexts = append(f.contexts, ctx)
		f.events = append(f.events, "capture")
		return f.result, f.capErr
	})
	patch(t, &runBeforeActions, func(types.ServiceManifest) ([]actions.Failure, error) {
		f.events = append(f.events, "before")
		return nil, nil
	})
	patch(t, &runAfterActions, func(types.ServiceManifest) ([]actions.Failure, error) {
		f.events = append(f.events, "after")
		return nil, nil
	})
	patch(t, &runFinallyActions, func(types.ServiceManifest) ([]actions.Failure, error) {
		f.events = append(f.events, "finally")
		return nil, nil
	})
	return f
}

func (f *fixture) stage() string { return filepath.Join(f.root, "staging", "demo") }

func readInventory(t *testing.T, stage string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stage, "_meta", "inventory.json"))
	must(t, err)
	if _, err := inventory.Parse(raw); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	must(t, json.Unmarshal(raw, &data))
	return data
}

func consistency(t *testing.T, stage string) map[string]any {
	return readInventory(t, stage)["consistency"].(map[string]any)
}

func TestHooksModeAllowsMissingPathsInRuntimeValidation(t *testing.T) {
	f := setup(t)
	var allowed []bool
	patch(t, &validateRuntimeSources, func(_ types.GlobalConfig, _ types.ServiceManifest, model map[string]any, allowMissing bool) error {
		allowed = append(allowed, allowMissing && model != nil)
		return nil
	})
	for _, name := range []string{"hooks", "external"} {
		_, err := StageService(f.config, testManifest(t, f.root, map[string]any{"consistency": mode(name)}), false)
		must(t, err)
	}
	if !slices.Equal(allowed, []bool{true, false}) {
		t.Fatal(allowed)
	}
}

func TestHookCannotCreateAMissingRequiredVolume(t *testing.T) {
	f := setup(t)
	patch(t, &validateRuntimeSources, func(types.GlobalConfig, types.ServiceManifest, map[string]any, bool) error {
		return errs.Runtime("Docker volume does not exist or is inaccessible: demo_database")
	})
	_, err := StageService(f.config, testManifest(t, f.root, map[string]any{"consistency": mode("hooks")}), false)
	wantKind(t, err, errs.RuntimeError)
	if slices.Contains(f.events, "capture") {
		t.Fatal(f.events)
	}
}

func TestStaleStagingContentIsRemoved(t *testing.T) {
	f := setup(t)
	stale := filepath.Join(f.stage(), "paths", "removed-source", "secret.txt")
	must(t, os.MkdirAll(filepath.Dir(stale), 0o700))
	must(t, os.Chmod(filepath.Join(f.root, "staging"), 0o700))
	must(t, os.Chmod(f.stage(), 0o700))
	must(t, os.WriteFile(stale, []byte("old data"), 0o600))
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	must(t, err)
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestStagingOverlapIsRejectedBeforeDeletion(t *testing.T) {
	f := setup(t)
	m := testManifest(t, f.root, nil)
	sentinel := filepath.Join(m["_dir"].(string), "compose.yaml")
	_, err := StageService(types.GlobalConfig{"staging_root": f.root}, m, false)
	wantKind(t, err, errs.ValueError)
	if _, err := os.Stat(sentinel); err != nil || len(f.contexts) != 0 {
		t.Fatal(err, f.events)
	}
}

func TestStagingOverlapWithPathSourceIsRejected(t *testing.T) {
	f := setup(t)
	m := testManifest(t, f.root, map[string]any{"sources": map[string]any{
		"paths": []any{map[string]any{"id": "all", "path": f.root}}, "volumes": []any{},
	}})
	_, err := StageService(f.config, m, false)
	wantKind(t, err, errs.ValueError)
}

func TestStagingServiceSymlinkIsRejectedWithoutTouchingTarget(t *testing.T) {
	f := setup(t)
	victim := filepath.Join(f.root, "victim")
	must(t, os.Mkdir(victim, 0o755))
	sentinel := filepath.Join(victim, "keep-me")
	must(t, os.WriteFile(sentinel, []byte("important"), 0o644))
	must(t, os.Mkdir(filepath.Join(f.root, "staging"), 0o700))
	must(t, os.Symlink(victim, f.stage()))
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	wantKind(t, err, errs.ValueError)
	if _, err := os.Stat(sentinel); err != nil || len(f.contexts) != 0 {
		t.Fatal(err, f.events)
	}
}

// Python: test_path_sources_can_be_staged, run in files mode with the real
// capture, storage and rsync (external mode would need Docker).
func TestPathSourcesCanBeStaged(t *testing.T) {
	f := setup(t)
	patch(t, &captureStage, capture.CaptureStage)
	quiet(t)
	source := filepath.Join(f.root, "demo", "data")
	must(t, os.MkdirAll(source, 0o755))
	must(t, os.WriteFile(filepath.Join(source, "payload.txt"), []byte("snapshot"), 0o644))
	m := testManifest(t, f.root, map[string]any{"consistency": mode("files"), "sources": map[string]any{
		"paths": []any{map[string]any{"id": "data", "path": "data"}}, "volumes": []any{},
	}})
	stage, err := StageService(f.config, m, false)
	must(t, err)
	if got, err := os.ReadFile(filepath.Join(stage, "paths", "data", "payload.txt")); err != nil || string(got) != "snapshot" {
		t.Fatal(string(got), err)
	}
	saved := readInventory(t, stage)
	path := saved["paths"].([]any)[0].(map[string]any)
	if len(path["ancestors"].([]any)) == 0 {
		t.Fatal(path)
	}
	delete(path, "ancestors")
	want := map[string]any{"id": "data", "path": "data", "type": "directory", "present": true, "capture_method": "best-effort"}
	if !reflect.DeepEqual(path, want) || saved["service"] != "demo" || saved["service_relative_directory"] != "demo" ||
		saved["service_directory"] != m["_dir"] {
		t.Fatal(saved)
	}
	if _, ok := saved["compose"]; ok {
		t.Fatal(saved)
	}
	copied, err := os.ReadFile(filepath.Join(stage, "_meta", "backup.yaml"))
	if err != nil || string(copied) != "version: 1\nservice: demo\n" {
		t.Fatal(string(copied), err)
	}
}

// Python: the staging half of
// test_inventory_uses_final_sync_metadata_before_restart and of the
// Compose identity in parity/golden/backup-stop-mode.txt.
func TestInventoryRecordsCaptureEntriesAndComposeIdentity(t *testing.T) {
	f := setup(t)
	name, logical := "dbdata", "dbdata"
	f.result = capture.Result{
		Paths: []storage.PathEntry{
			{ID: "data", Path: "data", Type: "file", Present: true, CaptureMethod: "quiesced-copy"},
			{ID: "gone", Path: "gone", Present: false, CaptureMethod: "best-effort"},
		},
		Volumes: []storage.VolumeEntry{
			{ID: "db", ComposeVolume: &logical, ActualName: name, Present: true, CaptureMethod: "quiesced-copy"},
			{ID: "opt", ActualName: "opt", Present: false, CaptureMethod: "best-effort"},
		},
	}
	m := testManifest(t, f.root, map[string]any{"consistency": mode("stop"), "_relative_dir": "group/demo"})
	stage, err := StageService(f.config, m, false)
	must(t, err)
	saved := readInventory(t, stage)
	wantVolumes := []any{
		map[string]any{"id": "db", "compose_volume": "dbdata", "actual_name": "dbdata", "present": true, "capture_method": "quiesced-copy"},
		map[string]any{"id": "opt", "actual_name": "opt", "present": false, "capture_method": "best-effort"},
	}
	wantCompose := map[string]any{"project_name": "demo", "services": []any{"app"}, "compose_files": []any{"compose.yaml"}, "volumes": []any{}}
	if !reflect.DeepEqual(saved["volumes"], wantVolumes) || !reflect.DeepEqual(saved["compose"], wantCompose) ||
		saved["service_relative_directory"] != "group/demo" {
		t.Fatal(saved)
	}
	// Absent sources do not lower the guarantee.
	if c := saved["consistency"].(map[string]any); c["guarantee"] != "quiesced-copy" || c["mode"] != "stop" {
		t.Fatal(c)
	}
}

// Python: the staging half of
// test_live_writer_is_best_effort_and_optional_action_downgrades_inventory.
func TestLiveWriterAndOptionalActionDowngradeInventory(t *testing.T) {
	f := setup(t)
	f.result.Paths = []storage.PathEntry{{ID: "data", Path: "data", Type: "directory", Present: true,
		CaptureMethod: "best-effort", Writers: []string{"zeta", "container"}}}
	f.result.Volumes = []storage.VolumeEntry{{ID: "db", ActualName: "db", Present: true, CaptureMethod: "quiesced-copy",
		Writers: []string{"container"}}}
	patch(t, &runBeforeActions, func(types.ServiceManifest) ([]actions.Failure, error) {
		return []actions.Failure{{Phase: "before", Name: "checkpoint", Result: "failed"}}, nil
	})
	stage, err := StageService(f.config, testManifest(t, f.root, map[string]any{"consistency": mode("live")}), false)
	must(t, err)
	c := consistency(t, stage)
	if c["guarantee"] != "best-effort" || !reflect.DeepEqual(c["writers"], []any{"container", "zeta"}) ||
		!reflect.DeepEqual(c["optional_action_failures"], []any{map[string]any{"phase": "before", "name": "checkpoint", "result": "failed"}}) {
		t.Fatal(c)
	}
}

func TestGuarantee(t *testing.T) {
	failed := []actions.Failure{{Phase: "after", Name: "x", Result: "failed"}}
	cases := []struct {
		mode     string
		failures []actions.Failure
		methods  []string
		want     string
	}{
		{"snapshot", nil, []string{"btrfs-snapshot"}, "btrfs-snapshot"},
		{"snapshot", nil, []string{"btrfs-snapshot", "quiesced-copy"}, "quiesced-copy"},
		{"snapshot", nil, []string{"btrfs-snapshot", "best-effort"}, "best-effort"},
		{"snapshot", failed, []string{"btrfs-snapshot"}, "best-effort"},
		{"snapshot", nil, nil, "quiesced-copy"},
		{"files", nil, []string{"quiesced-copy"}, "best-effort"},
		{"stop", nil, []string{"quiesced-copy"}, "quiesced-copy"},
	}
	for _, c := range cases {
		if got := guarantee(c.mode, c.failures, c.methods); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}

// Python: test_snapshot_override_is_staged_and_cleanup_runs_in_finally
// (staging half) and test_mode_cleanup_precedes_finally_for_hooks_and_stop:
// capture, including its own cleanup, completes before the finally actions.
func TestSnapshotGuaranteeAndCaptureCleanupPrecedesFinally(t *testing.T) {
	f := setup(t)
	f.result.Paths = []storage.PathEntry{{ID: "data", Path: "data", Type: "directory", Present: true, CaptureMethod: "btrfs-snapshot"}}
	stage, err := StageService(f.config, testManifest(t, f.root, map[string]any{"consistency": mode("snapshot")}), false)
	must(t, err)
	if c := consistency(t, stage); c["guarantee"] != "btrfs-snapshot" {
		t.Fatal(c)
	}
	want := []string{"snapshot-cleanup", "before", "capture", "after", "finally"}
	if !slices.Equal(f.events, want) {
		t.Fatal(f.events)
	}
}

func TestStaleSnapshotCleanupRunsBeforeActionsInNonSnapshotMode(t *testing.T) {
	f := setup(t)
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	must(t, err)
	if !slices.Equal(f.events[:2], []string{"snapshot-cleanup", "before"}) {
		t.Fatal(f.events)
	}
}

// parity/golden/backup-btrfs-journal-ready-unverifiable.txt: a journal that
// cannot be recovered stops before any action.
func TestSnapshotRecoveryFailureRunsNoActions(t *testing.T) {
	f := setup(t)
	failure := errs.Runtime("unverifiable snapshot")
	patch(t, &cleanupSnapshotState, func(types.GlobalConfig, string) error { return failure })
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	if !errors.Is(err, failure) || len(f.events) != 0 {
		t.Fatal(err, f.events)
	}
}

// Python: test_capture_failure_runs_finally_exactly_once and
// test_missing_mode_handler_still_runs_finally_once.
func TestCaptureFailureRunsFinallyExactlyOnce(t *testing.T) {
	f := setup(t)
	f.capErr = errs.Runtime("capture failed")
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	if !errors.Is(err, f.capErr) || !slices.Equal(f.events[len(f.events)-2:], []string{"capture", "finally"}) ||
		slices.Contains(f.events, "after") {
		t.Fatal(err, f.events)
	}
	if _, err := os.Lstat(filepath.Join(f.stage(), "_meta")); !os.IsNotExist(err) {
		t.Fatal("inventory written after a failure", err)
	}
}

func TestCleanupAndFinallyFailuresPreserveCaptureError(t *testing.T) {
	f := setup(t)
	f.capErr = errs.Runtime("capture failed")
	finals := 0
	patch(t, &runFinallyActions, func(types.ServiceManifest) ([]actions.Failure, error) {
		finals++
		return nil, errs.Runtime("finally failed")
	})
	quiet(t)
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	if !errors.Is(err, f.capErr) || finals != 1 || len(errs.Notes(err)) != 1 {
		t.Fatal(err, finals)
	}
}

func TestRequiredFinallyFailureAbortsBeforeInventoryIsWritten(t *testing.T) {
	f := setup(t)
	failure := errs.Runtime("resume failed")
	patch(t, &runFinallyActions, func(types.ServiceManifest) ([]actions.Failure, error) { return nil, failure })
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(f.stage(), "_meta")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestFinallyFailureDoesNotReplaceBeforeFailure(t *testing.T) {
	f := setup(t)
	before := errs.Runtime("quiesce failed")
	patch(t, &runBeforeActions, func(types.ServiceManifest) ([]actions.Failure, error) { return nil, before })
	finals := 0
	patch(t, &runFinallyActions, func(types.ServiceManifest) ([]actions.Failure, error) {
		finals++
		return nil, errs.Runtime("resume failed")
	})
	quiet(t)
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	if !errors.Is(err, before) || finals != 1 || len(f.contexts) != 0 {
		t.Fatal(err, finals)
	}
}

func TestFinallyRunsWhenDockerPreflightFails(t *testing.T) {
	f := setup(t)
	failure := errs.Runtime("bad compose")
	patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) { return nil, failure })
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	if !errors.Is(err, failure) || !slices.Equal(f.events, []string{"snapshot-cleanup", "before", "finally"}) {
		t.Fatal(err, f.events)
	}
}

func TestAfterActionFailureRunsFinally(t *testing.T) {
	f := setup(t)
	failure := errs.Runtime("after failed")
	patch(t, &runAfterActions, func(types.ServiceManifest) ([]actions.Failure, error) { return nil, failure })
	_, err := StageService(f.config, testManifest(t, f.root, nil), false)
	if !errors.Is(err, failure) || f.events[len(f.events)-1] != "finally" {
		t.Fatal(err, f.events)
	}
}

func TestOptionalFinallyFailureDowngradesInventory(t *testing.T) {
	f := setup(t)
	patch(t, &runFinallyActions, func(types.ServiceManifest) ([]actions.Failure, error) {
		return []actions.Failure{{Phase: "finally", Name: "resume", Result: "failed"}}, nil
	})
	stage, err := StageService(f.config, testManifest(t, f.root, nil), false)
	must(t, err)
	c := consistency(t, stage)
	if c["guarantee"] != "best-effort" ||
		!reflect.DeepEqual(c["optional_action_failures"], []any{map[string]any{"phase": "finally", "name": "resume", "result": "failed"}}) {
		t.Fatal(c)
	}
}

// Python: test_files_backup_runs_actions_and_never_calls_docker (staging
// half) and test_run_due_reaches_files_stage_without_docker.
func TestFilesBackupRunsActionsAndNeverCallsDocker(t *testing.T) {
	f := setup(t)
	f.result.Paths = []storage.PathEntry{{ID: "data", Path: "data", Type: "directory", Present: true, CaptureMethod: "best-effort"}}
	f.result.Volumes = nil
	docker := func() { t.Fatal("Docker called") }
	patch(t, &validateDockerEnvironment, func() (string, error) { docker(); return "", nil })
	patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) { docker(); return nil, nil })
	patch(t, &composeIdentity, func(types.ServiceManifest, map[string]any, []storage.ResolvedVolume) storage.ComposeIdentity {
		docker()
		return storage.ComposeIdentity{}
	})
	var calls []string
	patch(t, &validateRuntimeSources, func(_ types.GlobalConfig, _ types.ServiceManifest, model map[string]any, allowMissing bool) error {
		if model != nil || allowMissing {
			t.Fatal(model, allowMissing)
		}
		calls = append(calls, "validate")
		return nil
	})
	m := testManifest(t, f.root, map[string]any{"consistency": mode("files"), "sources": map[string]any{
		"paths": []any{map[string]any{"id": "data", "path": "data"}}, "volumes": []any{},
	}})
	stage, err := StageService(f.config, m, false)
	must(t, err)
	if !slices.Equal(f.events, []string{"snapshot-cleanup", "before", "capture", "after", "finally"}) || len(calls) != 1 {
		t.Fatal(f.events, calls)
	}
	if ctx := f.contexts[0]; ctx.Identity != nil || ctx.ResolvedVolumes != nil || ctx.Mode != "files" {
		t.Fatalf("%+v", ctx)
	}
	saved := readInventory(t, stage)
	c := saved["consistency"].(map[string]any)
	if _, ok := saved["compose"]; ok || !reflect.DeepEqual(saved["volumes"], []any{}) || c["mode"] != "files" || c["guarantee"] != "best-effort" {
		t.Fatal(saved)
	}
}

// Python: test_helper_image.BindProbeRemovedTests, the two _stage_context
// cases.
func TestDockerStageEnsuresHelperImageOnlyWithVolumes(t *testing.T) {
	f := setup(t)
	m := testManifest(t, f.root, map[string]any{"consistency": mode("stop")})
	ctx, err := buildStageContext(f.config, m, "/x", "stop", false)
	if err != nil || slices.Contains(f.events, "helper-image") || ctx.Identity == nil || ctx.Identity.ProjectName != "demo" {
		t.Fatal(err, f.events, ctx)
	}
	resolved := []storage.ResolvedVolume{{Source: map[string]any{"id": "data"}, Name: "demo_data"}}
	patch(t, &resolvedVolumeSources, func(types.ServiceManifest, map[string]any) ([]storage.ResolvedVolume, error) { return resolved, nil })
	ctx, err = buildStageContext(f.config, m, "/x", "stop", true)
	if err != nil || !slices.Equal(f.events, []string{"helper-image"}) || !reflect.DeepEqual(ctx.ResolvedVolumes, resolved) ||
		!ctx.AllowLowSpace || ctx.Stage != "/x" {
		t.Fatal(err, f.events, ctx)
	}
}

func TestStageServiceRejectsAnInvalidManifestBeforeTouchingAnything(t *testing.T) {
	f := setup(t)
	_, err := StageService(f.config, testManifest(t, f.root, map[string]any{"consistency": mode("invalid")}), false)
	wantKind(t, err, errs.ValueError)
	if len(f.events) != 0 {
		t.Fatal(f.events)
	}
	if _, err := os.Lstat(filepath.Join(f.root, "staging")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
