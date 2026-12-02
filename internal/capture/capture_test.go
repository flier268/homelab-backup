package capture

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/btrfs"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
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
	must(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o600))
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

func pathSources(ids ...string) map[string]any {
	paths := []any{}
	for _, id := range ids {
		paths = append(paths, map[string]any{"id": id, "path": id})
	}
	return map[string]any{"paths": paths, "volumes": []any{}}
}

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

func captureStderr(t *testing.T) *bytes.Buffer {
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	return &errOut
}

func patch[T any](t *testing.T, target *T, value T) {
	previous := *target
	*target = value
	t.Cleanup(func() { *target = previous })
}

type syncCall struct {
	stage string
	opts  storage.SyncOptions
}

// stubCopy replaces the collaborators that touch Docker or the disk, like
// the patches in tests/test_backup.py and tests/test_backup_modes.py.
// It records every SyncPaths call and returns paths from it.
func stubCopy(t *testing.T, paths []storage.PathEntry, syncErr error) *[]syncCall {
	calls := &[]syncCall{}
	patch(t, &validateNoDockerWriters, func(types.ServiceManifest, string, []storage.ResolvedVolume, bool) error { return nil })
	patch(t, &validatePathPayloads, func(types.GlobalConfig, types.ServiceManifest, bool) error { return nil })
	patch(t, &estimateBackupSize, func(types.GlobalConfig, types.ServiceManifest, []storage.ResolvedVolume, map[string]string, string) (int64, error) {
		return 0, nil
	})
	patch(t, &checkSpace, func(types.GlobalConfig, types.ServiceManifest, string, int64, bool) error { return nil })
	patch(t, &syncPaths, func(_ types.GlobalConfig, _ types.ServiceManifest, stage string, opts storage.SyncOptions) ([]storage.PathEntry, error) {
		*calls = append(*calls, syncCall{stage, opts})
		if syncErr != nil {
			return nil, syncErr
		}
		return paths, nil
	})
	patch(t, &syncVolumes, func(types.GlobalConfig, string, []storage.ResolvedVolume, bool, storage.SyncOptions) ([]storage.VolumeEntry, error) {
		return []storage.VolumeEntry{}, nil
	})
	return calls
}

func context(t *testing.T, root string, m types.ServiceManifest) StageContext {
	consistency, _ := m["consistency"].(map[string]any)
	name, _ := consistency["mode"].(string)
	return StageContext{
		Config: types.GlobalConfig{"staging_root": filepath.Join(root, "staging")}, Manifest: m,
		Stage: filepath.Join(root, "staging", "demo"), Mode: name,
		Identity: &storage.ComposeIdentity{ProjectName: "demo"},
	}
}

func recordHooks(t *testing.T, fail map[string]error) *[]string {
	calls := &[]string{}
	patch(t, &hooks, func(_ types.ServiceManifest, key string) error {
		*calls = append(*calls, key)
		return fail[key]
	})
	return calls
}

// fakeServices makes the given Compose services "running" and returns the
// fake that receives compose stop/start.
func fakeServices(t *testing.T, services ...string) *runnertest.Fake {
	patch(t, &runningServices, func(types.ServiceManifest) ([]string, error) { return services, nil })
	return runnertest.Install(t, &run)
}

func TestHookMayCreateARequiredPathBeforeDynamicValidation(t *testing.T) {
	root := t.TempDir()
	m := testManifest(t, root, map[string]any{"consistency": mode("hooks"), "sources": map[string]any{
		"paths": []any{map[string]any{"id": "dump", "path": "backup-dumps"}}, "volumes": []any{},
	}})
	dump := filepath.Join(m["_dir"].(string), "backup-dumps")
	patch(t, &hooks, func(_ types.ServiceManifest, key string) error {
		if key == "before" {
			must(t, os.Mkdir(dump, 0o755))
			return os.WriteFile(filepath.Join(dump, "database.sql"), []byte("dump"), 0o644)
		}
		return nil
	})
	patch(t, &validateNoDockerWriters, func(types.ServiceManifest, string, []storage.ResolvedVolume, bool) error { return nil })
	patch(t, &checkSpace, func(types.GlobalConfig, types.ServiceManifest, string, int64, bool) error { return nil })
	captureStderr(t)
	ctx := context(t, root, m)
	must(t, os.MkdirAll(ctx.Stage, 0o700))
	result, err := CaptureStage(ctx)
	must(t, err)
	got, err := os.ReadFile(filepath.Join(ctx.Stage, "paths", "dump", "database.sql"))
	if err != nil || string(got) != "dump" || len(result.Paths) != 1 || result.Paths[0].CaptureMethod != "quiesced-copy" {
		t.Fatalf("%q %v %+v", got, err, result)
	}
}

func TestExternalModeDoesNotRunHooks(t *testing.T) {
	root := t.TempDir()
	calls := recordHooks(t, nil)
	stubCopy(t, []storage.PathEntry{}, nil)
	_, err := CaptureStage(context(t, root, testManifest(t, root, nil)))
	if err != nil || len(*calls) != 0 {
		t.Fatal(err, *calls)
	}
}

func TestAfterHookRunsWhenStagingFails(t *testing.T) {
	root := t.TempDir()
	calls := recordHooks(t, nil)
	failure := errs.Runtime("sync failed")
	stubCopy(t, nil, failure)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("hooks")})))
	if !errors.Is(err, failure) || !slices.Equal(*calls, []string{"before", "after"}) {
		t.Fatal(err, *calls)
	}
}

func TestAfterHookFailureDoesNotHideStagingFailure(t *testing.T) {
	root := t.TempDir()
	recordHooks(t, map[string]error{"after": errs.Runtime("after failed")})
	failure := errs.Runtime("sync failed")
	stubCopy(t, nil, failure)
	stderr := captureStderr(t)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("hooks")})))
	if !errors.Is(err, failure) || len(errs.Notes(err)) != 1 || !strings.HasPrefix(stderr.String(), "ERROR: ") {
		t.Fatalf("%v %q %q", err, errs.Notes(err), stderr)
	}
}

func TestAfterHookFailureIsReturnedWhenCaptureSucceeded(t *testing.T) {
	root := t.TempDir()
	after := errs.Runtime("after failed")
	recordHooks(t, map[string]error{"after": after})
	stubCopy(t, []storage.PathEntry{}, nil)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("hooks")})))
	if !errors.Is(err, after) {
		t.Fatal(err)
	}
}

func TestAfterHookRunsWhenBeforeHookFails(t *testing.T) {
	root := t.TempDir()
	before := errs.Runtime("before failed")
	calls := recordHooks(t, map[string]error{"before": before})
	syncs := stubCopy(t, nil, nil)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("hooks")})))
	if !errors.Is(err, before) || !slices.Equal(*calls, []string{"before", "after"}) || len(*syncs) != 0 {
		t.Fatal(err, *calls, *syncs)
	}
}

func isStart(argv []string) bool { return slices.Contains(argv, "start") }

func TestRestartFailureIsNotSuppressed(t *testing.T) {
	root := t.TempDir()
	stubCopy(t, []storage.PathEntry{}, nil)
	fake := fakeServices(t, "app")
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		if isStart(argv) {
			return runner.Result{}, &runner.CommandError{Cmd: argv, ReturnCode: 1}
		}
		return runner.Result{}, nil
	}
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("stop")})))
	if _, ok := runner.AsCommandError(err); !ok {
		t.Fatal(err)
	}
}

func TestRestartFailureDoesNotHideStagingFailure(t *testing.T) {
	root := t.TempDir()
	failure := errs.Runtime("sync failed")
	stubCopy(t, nil, failure)
	fake := fakeServices(t, "app")
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		if isStart(argv) {
			return runner.Result{}, &runner.CommandError{Cmd: argv, ReturnCode: 1, Stderr: "restart failed"}
		}
		return runner.Result{}, nil
	}
	stderr := captureStderr(t)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("stop")})))
	if !errors.Is(err, failure) || len(errs.Notes(err)) != 1 || !strings.HasPrefix(stderr.String(), "ERROR: ") {
		t.Fatalf("%v %q", err, stderr)
	}
}

// Argv checked against parity/golden/backup-stop-mode.txt (calls 8 and 17)
// and backup-stop-mode-still-running.txt (the default timeout of 120).
func TestStopModeRestartsOnlyExistingTargetContainers(t *testing.T) {
	root := t.TempDir()
	stubCopy(t, []storage.PathEntry{}, nil)
	var stopped []bool
	patch(t, &validateNoDockerWriters, func(_ types.ServiceManifest, project string, _ []storage.ResolvedVolume, mustBeStopped bool) error {
		stopped = append(stopped, mustBeStopped && project == "demo")
		return nil
	})
	fake := fakeServices(t, "app")
	m := testManifest(t, root, map[string]any{"consistency": mode("stop")})
	_, err := CaptureStage(context(t, root, m))
	must(t, err)
	argvs := fake.Argvs()
	if len(argvs) != 2 || !slices.Equal(stopped, []bool{true}) {
		t.Fatal(argvs, stopped)
	}
	dir := m["_dir"].(string)
	prefix := []string{"docker", "compose", "--project-directory", dir, "--env-file", "/dev/null", "-f", filepath.Join(dir, "compose.yaml")}
	if !slices.Equal(argvs[0], append(slices.Clone(prefix), "stop", "-t", "120", "app")) ||
		!slices.Equal(argvs[1], append(slices.Clone(prefix), "start", "app")) || fake.Calls[1].Opts.Dir != dir {
		t.Fatal(argvs)
	}

	fake = fakeServices(t, "app", "worker")
	m["consistency"] = map[string]any{"mode": "stop", "timeout": 45}
	_, err = CaptureStage(context(t, root, m))
	must(t, err)
	if got := fake.Argvs(); !slices.Equal(got[0][len(prefix):], []string{"stop", "-t", "45", "app", "worker"}) ||
		!slices.Equal(got[1][len(prefix):], []string{"start", "app", "worker"}) {
		t.Fatal(got)
	}
}

func TestStopModeWithNothingRunningRestartsNothing(t *testing.T) {
	root := t.TempDir()
	stubCopy(t, []storage.PathEntry{}, nil)
	fake := fakeServices(t)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("stop")})))
	if err != nil || len(fake.Calls) != 0 {
		t.Fatal(err, fake.Argvs())
	}
}

func TestFailedStopStillRestartsTargets(t *testing.T) {
	root := t.TempDir()
	syncs := stubCopy(t, nil, nil)
	fake := fakeServices(t, "app")
	stopErr := &runner.CommandError{Cmd: []string{"docker"}, ReturnCode: 1}
	fake.Push(runner.Result{}, stopErr).Push(runner.Result{}, nil)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("stop")})))
	if ce, ok := runner.AsCommandError(err); !ok || ce != stopErr || len(fake.Calls) != 2 || !isStart(fake.Calls[1].Argv) || len(*syncs) != 0 {
		t.Fatal(err, fake.Argvs())
	}
}

// Python: test_inventory_uses_final_sync_metadata_before_restart. The
// entries come from the copy, not from looking at the sources again after
// the restart changed them.
func TestInventoryUsesFinalSyncMetadataBeforeRestart(t *testing.T) {
	root := t.TempDir()
	m := testManifest(t, root, map[string]any{"consistency": mode("stop"), "sources": pathSources("data")})
	live := filepath.Join(m["_dir"].(string), "data")
	must(t, os.WriteFile(live, []byte("snapshot-file"), 0o644))
	entry := storage.PathEntry{ID: "data", Path: "data", Type: "file", Present: true, CaptureMethod: "quiesced-copy"}
	stubCopy(t, []storage.PathEntry{entry}, nil)
	fake := fakeServices(t, "app")
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		if isStart(argv) {
			must(t, os.Remove(live))
			must(t, os.Mkdir(live, 0o755))
		}
		return runner.Result{}, nil
	}
	result, err := CaptureStage(context(t, root, m))
	if err != nil || !reflect.DeepEqual(result.Paths, []storage.PathEntry{entry}) {
		t.Fatal(err, result)
	}
}

func TestQuiescedModesMarkEverySourceQuiesced(t *testing.T) {
	for _, name := range []string{"external", "hooks", "stop"} {
		root := t.TempDir()
		recordHooks(t, nil)
		fakeServices(t)
		syncs := stubCopy(t, []storage.PathEntry{}, nil)
		ctx := context(t, root, testManifest(t, root, map[string]any{"consistency": mode(name), "sources": pathSources("a", "b")}))
		_, err := CaptureStage(ctx)
		must(t, err)
		want := map[string]string{"a": "quiesced-copy", "b": "quiesced-copy"}
		if len(*syncs) != 1 || !reflect.DeepEqual((*syncs)[0].opts.CaptureMethods, want) || (*syncs)[0].stage != ctx.Stage {
			t.Fatal(name, *syncs)
		}
	}
}

// Python: the capture half of
// test_live_writer_is_best_effort_and_optional_action_downgrades_inventory.
func TestLiveWriterIsBestEffort(t *testing.T) {
	root := t.TempDir()
	syncs := stubCopy(t, []storage.PathEntry{}, nil)
	patch(t, &dockerWriterMaps, func(types.ServiceManifest, []storage.ResolvedVolume) (map[string][]string, map[string][]string, error) {
		return map[string][]string{"data": {"container"}}, map[string][]string{"db": {"one", "two"}}, nil
	})
	m := testManifest(t, root, map[string]any{"consistency": mode("live"), "sources": pathSources("data", "other")})
	ctx := context(t, root, m)
	ctx.ResolvedVolumes = []storage.ResolvedVolume{{Source: map[string]any{"id": "db"}, Name: "db"}, {Source: map[string]any{"id": "quiet"}, Name: "q"}}
	var volumeOpts storage.SyncOptions
	patch(t, &syncVolumes, func(_ types.GlobalConfig, _ string, _ []storage.ResolvedVolume, _ bool, opts storage.SyncOptions) ([]storage.VolumeEntry, error) {
		volumeOpts = opts
		return []storage.VolumeEntry{}, nil
	})
	stderr := captureStderr(t)
	_, err := CaptureStage(ctx)
	must(t, err)
	opts := (*syncs)[0].opts
	if !reflect.DeepEqual(opts.CaptureMethods, map[string]string{"data": "best-effort", "other": "quiesced-copy"}) ||
		!reflect.DeepEqual(opts.WriterMap, map[string][]string{"data": {"container"}}) ||
		!reflect.DeepEqual(volumeOpts.CaptureMethods, map[string]string{"db": "best-effort", "quiet": "quiesced-copy"}) {
		t.Fatalf("%+v %+v", opts, volumeOpts)
	}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "WARNING: path source 'data'") || !strings.HasPrefix(lines[1], "WARNING: volume source 'db'") {
		t.Fatalf("%q", lines)
	}
}

type fakeTransaction struct {
	overrides  map[string]string
	createErr  error
	cleanupErr error
	events     *[]string
}

func (f *fakeTransaction) Create() (map[string]string, error) {
	*f.events = append(*f.events, "create")
	return f.overrides, f.createErr
}

func (f *fakeTransaction) Cleanup() error {
	*f.events = append(*f.events, "cleanup")
	return f.cleanupErr
}

func installTransaction(t *testing.T, tx *fakeTransaction) *btrfs.ConflictChecker {
	var checker btrfs.ConflictChecker
	if tx.events == nil {
		tx.events = &[]string{}
	}
	patch(t, &newSnapshotTransaction, func(_ types.GlobalConfig, _ types.ServiceManifest, conflicts btrfs.ConflictChecker) snapshotTransaction {
		checker = conflicts
		return tx
	})
	patch(t, &dockerWriterMaps, func(types.ServiceManifest, []storage.ResolvedVolume) (map[string][]string, map[string][]string, error) {
		return map[string][]string{"data": {"writer"}}, map[string][]string{}, nil
	})
	return &checker
}

func TestSnapshotOverrideIsStagedAndCleanupRuns(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, ".snapshots", "data")
	tx := &fakeTransaction{overrides: map[string]string{"data": physical}}
	checker := installTransaction(t, tx)
	syncs := stubCopy(t, []storage.PathEntry{}, nil)
	stderr := captureStderr(t)
	m := testManifest(t, root, map[string]any{"consistency": mode("snapshot"), "sources": pathSources("data")})
	_, err := CaptureStage(context(t, root, m))
	must(t, err)
	opts := (*syncs)[0].opts
	if !reflect.DeepEqual(opts.SourceOverrides, map[string]string{"data": physical}) ||
		opts.CaptureMethods["data"] != "btrfs-snapshot" || !slices.Equal(*tx.events, []string{"create", "cleanup"}) {
		t.Fatalf("%+v %v", opts, *tx.events)
	}
	// A snapshotted source is not warned about even though a container
	// writes the live path.
	if stderr.Len() != 0 {
		t.Fatalf("%q", stderr)
	}
	// The workspace check also counts read-only mounts (writable_only=False).
	var gotOpts storage.MountConflictOptions
	patch(t, &dockerMountConflicts, func(paths, volumes []string, o storage.MountConflictOptions) ([]string, error) {
		gotOpts = o
		if !slices.Equal(paths, []string{"/ws"}) || len(volumes) != 0 {
			t.Fatal(paths, volumes)
		}
		return nil, nil
	})
	if _, err := (*checker)("/ws"); err != nil || !gotOpts.IncludeReadOnly || gotOpts.IncludeStopped {
		t.Fatal(err, gotOpts)
	}
}

func TestSnapshotCleanupRunsWhenStagingFails(t *testing.T) {
	root := t.TempDir()
	tx := &fakeTransaction{overrides: map[string]string{}}
	installTransaction(t, tx)
	failure := errs.Runtime("sync failed")
	stubCopy(t, nil, failure)
	captureStderr(t)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("snapshot")})))
	if !errors.Is(err, failure) || !slices.Equal(*tx.events, []string{"create", "cleanup"}) {
		t.Fatal(err, *tx.events)
	}
}

func TestSnapshotCleanupRunsWhenCreateFails(t *testing.T) {
	root := t.TempDir()
	failure := errs.Runtime("writable snapshot")
	tx := &fakeTransaction{createErr: failure}
	installTransaction(t, tx)
	syncs := stubCopy(t, nil, nil)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("snapshot")})))
	if !errors.Is(err, failure) || !slices.Equal(*tx.events, []string{"create", "cleanup"}) || len(*syncs) != 0 {
		t.Fatal(err, *tx.events)
	}
}

// parity/golden/backup-snapshot-mode-btrfs-nested-subvolume.txt: a payload
// that fails validation never starts a transaction, so nothing is cleaned.
func TestSnapshotPayloadFailureStartsNoTransaction(t *testing.T) {
	root := t.TempDir()
	tx := &fakeTransaction{}
	installTransaction(t, tx)
	stubCopy(t, nil, nil)
	failure := errs.Runtime("nested subvolume")
	patch(t, &validatePathPayloads, func(types.GlobalConfig, types.ServiceManifest, bool) error { return failure })
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("snapshot")})))
	if !errors.Is(err, failure) || len(*tx.events) != 0 {
		t.Fatal(err, *tx.events)
	}
}

// Python: the capture half of
// test_cleanup_and_finally_failures_preserve_capture_error.
func TestSnapshotCleanupFailurePreservesCaptureError(t *testing.T) {
	root := t.TempDir()
	tx := &fakeTransaction{overrides: map[string]string{}, cleanupErr: errs.Runtime("cleanup failed")}
	installTransaction(t, tx)
	failure := errs.Runtime("capture failed")
	stubCopy(t, nil, failure)
	captureStderr(t)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("snapshot")})))
	if !errors.Is(err, failure) || len(errs.Notes(err)) != 1 || !slices.Equal(*tx.events, []string{"create", "cleanup"}) {
		t.Fatal(err, *tx.events)
	}
}

func TestEachConsistencyModeDispatchesToExactlyOneHandler(t *testing.T) {
	expected := []string{"external", "files", "hooks", "live", "snapshot", "stop"}
	var names []string
	for name := range modeHandlers {
		names = append(names, name)
	}
	slices.Sort(names)
	if !slices.Equal(names, expected) {
		t.Fatal(names)
	}
	for _, name := range expected {
		want := Result{Paths: []storage.PathEntry{{ID: name}}}
		var got []StageContext
		previous := modeHandlers[name]
		modeHandlers[name] = func(ctx StageContext) (Result, error) {
			got = append(got, ctx)
			return want, nil
		}
		ctx := StageContext{Mode: name, Stage: t.TempDir()}
		result, err := CaptureStage(ctx)
		modeHandlers[name] = previous
		if err != nil || !reflect.DeepEqual(result, want) || len(got) != 1 || got[0].Stage != ctx.Stage {
			t.Fatal(name, result, got)
		}
	}
}

func TestUnsupportedModeIsARuntimeError(t *testing.T) {
	_, err := CaptureStage(StageContext{Mode: "bogus"})
	wantKind(t, err, errs.RuntimeError)
}

// Python: the capture half of
// test_files_backup_runs_actions_and_never_calls_docker.
func TestFilesModeIsBestEffortAndNeverCallsDocker(t *testing.T) {
	root := t.TempDir()
	syncs := stubCopy(t, []storage.PathEntry{}, nil)
	patch(t, &syncVolumes, func(types.GlobalConfig, string, []storage.ResolvedVolume, bool, storage.SyncOptions) ([]storage.VolumeEntry, error) {
		t.Fatal("sync_volumes called")
		return nil, nil
	})
	patch(t, &dockerWriterMaps, func(types.ServiceManifest, []storage.ResolvedVolume) (map[string][]string, map[string][]string, error) {
		t.Fatal("docker_writer_maps called")
		return nil, nil, nil
	})
	patch(t, &validateNoDockerWriters, func(types.ServiceManifest, string, []storage.ResolvedVolume, bool) error {
		t.Fatal("validate_no_docker_writers called")
		return nil
	})
	ctx := context(t, root, testManifest(t, root, map[string]any{"consistency": mode("files"), "sources": pathSources("data")}))
	ctx.Identity = nil
	result, err := CaptureStage(ctx)
	if err != nil || result.Volumes == nil || len(result.Volumes) != 0 ||
		!reflect.DeepEqual((*syncs)[0].opts.CaptureMethods, map[string]string{"data": "best-effort"}) {
		t.Fatal(err, result, *syncs)
	}
}

// The space check runs on the estimate first, then before each source and
// after the path and volume phases (Python: _sync_stage).
func TestSpaceIsCheckedBeforeAndDuringTheCopy(t *testing.T) {
	root := t.TempDir()
	stubCopy(t, nil, nil)
	var events []string
	var estimates []int64
	patch(t, &estimateBackupSize, func(types.GlobalConfig, types.ServiceManifest, []storage.ResolvedVolume, map[string]string, string) (int64, error) {
		return 42, nil
	})
	patch(t, &checkSpace, func(_ types.GlobalConfig, _ types.ServiceManifest, _ string, estimated int64, allow bool) error {
		events = append(events, "space")
		estimates = append(estimates, estimated)
		if !allow {
			t.Fatal("allow_low_space not passed")
		}
		return nil
	})
	patch(t, &syncPaths, func(_ types.GlobalConfig, _ types.ServiceManifest, _ string, opts storage.SyncOptions) ([]storage.PathEntry, error) {
		events = append(events, "paths")
		return []storage.PathEntry{}, opts.BeforeCopy(nil)
	})
	patch(t, &syncVolumes, func(_ types.GlobalConfig, _ string, _ []storage.ResolvedVolume, _ bool, opts storage.SyncOptions) ([]storage.VolumeEntry, error) {
		events = append(events, "volumes")
		return nil, opts.BeforeCopy(nil)
	})
	ctx := context(t, root, testManifest(t, root, nil))
	ctx.AllowLowSpace = true
	_, err := CaptureStage(ctx)
	must(t, err)
	if !slices.Equal(events, []string{"space", "paths", "space", "space", "volumes", "space", "space"}) ||
		!slices.Equal(estimates, []int64{42, 0, 0, 0, 0}) {
		t.Fatal(events, estimates)
	}
}

func TestBackupSpaceRequiresReserveUnlessExplicitlyOverridden(t *testing.T) {
	patch(t, &diskFree, func(string) (int64, error) { return runner.MinFreeBytes + 99, nil })
	stderr := captureStderr(t)
	m := types.ServiceManifest{"service": "demo"}
	err := CheckBackupSpace(nil, m, t.TempDir(), 100, false)
	wantKind(t, err, errs.RuntimeError)
	if n := strings.Count(stderr.String(), "WARNING: "); n != 1 {
		t.Fatalf("%q", stderr)
	}
	stderr.Reset()
	must(t, CheckBackupSpace(nil, m, t.TempDir(), 100, true))
	if n := strings.Count(stderr.String(), "WARNING: "); n != 2 {
		t.Fatalf("%q", stderr)
	}
}

func TestBackupSpaceAcceptsExactOneGiBReserve(t *testing.T) {
	patch(t, &diskFree, func(string) (int64, error) { return runner.MinFreeBytes + 100, nil })
	stderr := captureStderr(t)
	must(t, CheckBackupSpace(nil, types.ServiceManifest{"service": "demo"}, t.TempDir(), 100, false))
	if stderr.Len() != 0 {
		t.Fatalf("%q", stderr)
	}
}

func TestFreeBytesReadsTheStagingFilesystem(t *testing.T) {
	free, err := freeBytes(t.TempDir())
	if err != nil || free <= 0 {
		t.Fatal(free, err)
	}
	_, err = freeBytes(filepath.Join(t.TempDir(), "missing"))
	wantKind(t, err, errs.FileNotFoundError)
}
