package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// testManifest writes a minimal manifest and Compose file under root and
// returns the manifest with overrides applied.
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

func captureOutput(t *testing.T) (stdout, stderr *bytes.Buffer) {
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	t.Cleanup(stdio.Swap(stdout, stderr))
	return stdout, stderr
}

type failureCall struct {
	err   error
	phase string
}

// workflowFixture replaces every collaborator of BackupOne.
type workflowFixture struct {
	root     string
	config   types.GlobalConfig
	m        types.ServiceManifest
	stage    string
	loaded   types.BackupState
	saved    []types.BackupState
	saveErrs map[int]error // by 1-based save number
	events   []string
	failures []failureCall
	run      *runnertest.Fake
}

func newWorkflow(t *testing.T) *workflowFixture {
	f := &workflowFixture{root: t.TempDir(), loaded: types.BackupState{}, saveErrs: map[int]error{}}
	f.m = testManifest(t, f.root, nil)
	f.config = types.GlobalConfig{"host_id": "host", "repository": "repo-one", "staging_root": filepath.Join(f.root, "stage-root")}
	f.stage = filepath.Join(f.root, "stage")
	moments := []time.Time{
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 0, 0, 5, 0, time.UTC),
	}
	patch(t, &now, func() time.Time {
		next := moments[0]
		if len(moments) > 1 {
			moments = moments[1:]
		}
		return next
	})
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) { return maps.Clone(f.loaded), nil })
	patch(t, &saveState, func(_ types.GlobalConfig, service string, state types.BackupState) error {
		if service != "demo" {
			t.Fatal(service)
		}
		f.saved = append(f.saved, maps.Clone(state))
		return f.saveErrs[len(f.saved)]
	})
	patch(t, &stageService, func(types.GlobalConfig, types.ServiceManifest, bool) (string, error) {
		f.events = append(f.events, "stage")
		return f.stage, nil
	})
	patch(t, &checkSpace, func(types.GlobalConfig, types.ServiceManifest, string, int64, bool) error {
		f.events = append(f.events, "space")
		return nil
	})
	f.run = runnertest.Install(t, &run)
	f.run.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		f.events = append(f.events, strings.Join(argv[:2], " "))
		return runner.Result{}, nil
	}
	patch(t, &resticEnv, func(types.GlobalConfig) (map[string]string, error) { return map[string]string{"RESTIC": "1"}, nil })
	patch(t, &runSuccessActions, func(types.ServiceManifest) ([]actions.Failure, error) {
		f.events = append(f.events, "success-actions")
		return nil, nil
	})
	patch(t, &runFailureActions, func(_ types.ServiceManifest, err error, phase string) ([]actions.Failure, error) {
		f.failures = append(f.failures, failureCall{err, phase})
		f.events = append(f.events, "failure-actions:"+phase)
		return nil, nil
	})
	patch(t, &removeStage, func(path string) error {
		f.events = append(f.events, "remove-stage")
		return os.RemoveAll(path)
	})
	return f
}

func (f *workflowFixture) last() types.BackupState { return f.saved[len(f.saved)-1] }

func TestBackupWorkflowUsesInjectedPortsAcrossCommitBoundary(t *testing.T) {
	f := newWorkflow(t)
	must(t, BackupOne(f.config, f.m, false))
	want := []string{"stage", "space", "restic backup", "remove-stage", "success-actions"}
	if !slices.Equal(f.events, want) || len(f.saved) != 2 || f.saved[0]["last_result"] != "running" || f.last()["last_result"] != "success" {
		t.Fatal(f.events, f.saved)
	}
	running := types.BackupState{
		"service": "demo", "first_seen_at": "2026-01-01T00:00:00+00:00", "last_attempt_at": "2026-01-01T00:00:00+00:00",
		"last_result": "running", "last_error": nil,
	}
	success := maps.Clone(running)
	maps.Copy(success, types.BackupState{
		"last_result": "success", "last_success_at": "2026-01-01T00:00:05+00:00", "last_finished_at": "2026-01-01T00:00:05+00:00",
		"last_duration_seconds": json.Number("5.0"),
	})
	if !reflect.DeepEqual(f.saved[0], running) || !reflect.DeepEqual(f.last(), success) {
		t.Fatal(f.saved)
	}
}

// Argv, cwd and environment checked against the restic call of every
// successful parity/golden/backup-*.txt scenario.
// A group/other-readable env file fails the backup before staging, as a
// recorded staging failure with the chmod suggestion.
func TestReadableEnvFileFailsBackupBeforeStaging(t *testing.T) {
	f := newWorkflow(t)
	f.m["compose"] = map[string]any{"env_file": "compose.env"}
	env := filepath.Join(str(f.m["_dir"]), "compose.env")
	must(t, os.WriteFile(env, []byte("TOKEN=secret\n"), 0o600))
	must(t, os.Chmod(env, 0o644))
	err := BackupOne(f.config, f.m, false)
	if err == nil || !strings.Contains(err.Error(), "group/others") || !strings.Contains(errs.Suggestion(err), "chmod 600") {
		t.Fatalf("%v", err)
	}
	if slices.Contains(f.events, "stage") || f.last()["last_result"] != "failed" || len(f.failures) != 1 || f.failures[0].phase != "staging" {
		t.Fatal(f.events, f.saved, f.failures)
	}
	must(t, os.Chmod(env, 0o600))
	must(t, BackupOne(f.config, f.m, false))
}

func TestResticBackupCommandLine(t *testing.T) {
	f := newWorkflow(t)
	f.config["host_id"] = "parity-host"
	must(t, BackupOne(f.config, f.m, false))
	call := f.run.Calls[0]
	want := []string{"restic", "backup", ".", "--host", "parity-host", "--tag", "service:demo"}
	if !slices.Equal(call.Argv, want) || call.Opts.Dir != f.stage || call.Opts.Env["RESTIC"] != "1" || len(f.run.Calls) != 1 {
		t.Fatalf("%+v", f.run.Calls)
	}
}

func TestAllowLowSpaceReachesStagingAndTheFinalSpaceCheck(t *testing.T) {
	f := newWorkflow(t)
	var got []bool
	patch(t, &stageService, func(_ types.GlobalConfig, _ types.ServiceManifest, allow bool) (string, error) {
		got = append(got, allow)
		return f.stage, nil
	})
	patch(t, &checkSpace, func(_ types.GlobalConfig, _ types.ServiceManifest, stage string, estimated int64, allow bool) error {
		if stage != f.stage || estimated != 0 {
			t.Fatal(stage, estimated)
		}
		got = append(got, allow)
		return nil
	})
	must(t, BackupOne(f.config, f.m, true))
	must(t, BackupOne(f.config, f.m, false))
	if !slices.Equal(got, []bool{true, true, false, false}) {
		t.Fatal(got)
	}
}

func TestBackupCleanupFailureIsPostcommitAndPreservesFirstError(t *testing.T) {
	f := newWorkflow(t)
	cleanupFailure := errs.New(errs.OS, "staging filesystem unavailable")
	actionFailure := errs.Failedf("notification failed")
	stateFailure := errs.New(errs.OS, "state filesystem unavailable")
	f.saveErrs[2] = stateFailure
	patch(t, &removeStage, func(string) error { return cleanupFailure })
	patch(t, &runSuccessActions, func(types.ServiceManifest) ([]actions.Failure, error) { return nil, actionFailure })
	_, stderr := captureOutput(t)
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, cleanupFailure) || f.last()["last_result"] != "success" {
		t.Fatal(err, f.saved)
	}
	var phases []string
	for _, call := range f.failures {
		phases = append(phases, call.phase)
	}
	if !slices.Equal(phases, []string{"cleanup", "on_success", "state"}) || f.failures[0].err != cleanupFailure ||
		f.failures[1].err != actionFailure || f.failures[2].err != stateFailure {
		t.Fatal(f.failures)
	}
	if notes := errs.Notes(err); len(notes) != 2 {
		t.Fatal(notes)
	}
	if n := strings.Count(stderr.String(), "ERROR: "); n != 3 {
		t.Fatalf("%q", stderr)
	}
}

func TestSuccessWithoutPendingRetentionErrorAddsNone(t *testing.T) {
	f := newWorkflow(t)
	must(t, BackupOne(f.config, f.m, false))
	if _, ok := f.last()["last_retention_error"]; ok || f.last()["last_result"] != "success" {
		t.Fatal(f.last())
	}
}

func TestPrecommitFailurePreservesPendingRetentionError(t *testing.T) {
	f := newWorkflow(t)
	f.loaded["last_retention_error"] = "forget still pending"
	failure := errs.Failedf("staging failed")
	patch(t, &stageService, func(types.GlobalConfig, types.ServiceManifest, bool) (string, error) { return "", failure })
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || f.last()["last_retention_error"] != "forget still pending" {
		t.Fatal(err, f.last())
	}
}

func TestDefaultBackupNeverRunsRetention(t *testing.T) {
	f := newWorkflow(t)
	f.loaded["last_retention_error"] = "forget still pending"
	must(t, BackupOne(f.config, f.m, false))
	for _, argv := range f.run.Argvs() {
		if argv[1] == "forget" {
			t.Fatal(f.run.Argvs())
		}
	}
	if f.last()["last_result"] != "success" || f.last()["last_retention_error"] != "forget still pending" {
		t.Fatal(f.last())
	}
}

func TestFinalStateSaveFailureDoesNotPreserveCommittedStage(t *testing.T) {
	f := newWorkflow(t)
	f.stage = filepath.Join(f.root, "stage-root", "demo")
	marker := filepath.Join(f.stage, "snapshot-data")
	must(t, os.MkdirAll(f.stage, 0o700))
	must(t, os.WriteFile(marker, []byte("complete"), 0o600))
	failure := errs.New(errs.OS, "state filesystem unavailable")
	f.saveErrs[2] = failure
	captureOutput(t)
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || len(f.saved) != 2 || f.last()["last_result"] != "success" {
		t.Fatal(err, f.saved)
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// A source that vanishes during the backup records a failed state instead
// of running. The stage fails in the real storage.SyncPaths because a required source is
// gone.
func TestSourceRaceRecordsFailedStateInsteadOfRunning(t *testing.T) {
	f := newWorkflow(t)
	f.m = testManifest(t, f.root, map[string]any{"sources": map[string]any{
		"paths": []any{map[string]any{"id": "data", "path": "data"}}, "volumes": []any{},
	}})
	patch(t, &stageService, func(c types.GlobalConfig, m types.ServiceManifest, _ bool) (string, error) {
		_, err := storage.SyncPaths(c, m, filepath.Join(f.root, "stage"), storage.SyncOptions{})
		return "", err
	})
	err := BackupOne(f.config, f.m, false)
	wantKind(t, err, errs.Invalid)
	if f.last()["last_result"] != "failed" || f.last()["last_error"] == nil || len(f.run.Calls) != 0 {
		t.Fatal(f.last())
	}
	if _, ok := f.last()["last_duration_seconds"].(json.Number); !ok {
		t.Fatal(f.last())
	}
}

func TestFailedManifestRemovesPartialStageWithoutStartingResticBackup(t *testing.T) {
	f := newWorkflow(t)
	stagingRoot := f.config["staging_root"].(string)
	stage := filepath.Join(stagingRoot, "demo")
	failure := errs.Failedf("source staging failed")
	patch(t, &stageService, func(types.GlobalConfig, types.ServiceManifest, bool) (string, error) {
		must(t, os.MkdirAll(stage, 0o700))
		must(t, os.WriteFile(filepath.Join(stage, "partial"), []byte("incomplete"), 0o600))
		return "", failure
	})
	patch(t, &removeStage, removeStageReal)
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || f.last()["last_result"] != "failed" || len(f.run.Calls) != 0 {
		t.Fatal(err, f.last(), f.run.Argvs())
	}
	if _, err := os.Lstat(stage); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(f.failures) != 1 || f.failures[0].phase != "staging" || f.failures[0].err != failure {
		t.Fatal(f.failures)
	}
}

var removeStageReal = removeStage

func TestPartialStageRemovalIsSkippedWithoutStagingRoot(t *testing.T) {
	f := newWorkflow(t)
	delete(f.config, "staging_root")
	failure := errs.Failedf("staging failed")
	patch(t, &stageService, func(types.GlobalConfig, types.ServiceManifest, bool) (string, error) { return "", failure })
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || slices.Contains(f.events, "remove-stage") {
		t.Fatal(err, f.events)
	}
}

func TestResticFailureRecordsResticPhaseAndRemovesStage(t *testing.T) {
	f := newWorkflow(t)
	f.stage = filepath.Join(f.root, "stage-root", "demo")
	must(t, os.MkdirAll(f.stage, 0o700))
	failure := &runner.CommandError{Cmd: []string{"restic", "backup"}, ReturnCode: 1}
	f.run.Handler = nil
	f.run.Push(runner.Result{}, failure)
	err := BackupOne(f.config, f.m, false)
	if ce, ok := runner.AsCommandError(err); !ok || ce != failure {
		t.Fatal(err)
	}
	if len(f.failures) != 1 || f.failures[0].phase != "restic" || f.last()["last_result"] != "failed" ||
		!slices.Contains(f.events, "remove-stage") || slices.Contains(f.events, "success-actions") {
		t.Fatal(f.failures, f.events)
	}
	if _, err := os.Lstat(f.stage); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestResticEnvironmentFailureIsResticPhase(t *testing.T) {
	f := newWorkflow(t)
	failure := errs.Invalidf("unsafe password file")
	patch(t, &resticEnv, func(types.GlobalConfig) (map[string]string, error) { return nil, failure })
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || len(f.failures) != 1 || f.failures[0].phase != "restic" || len(f.run.Calls) != 0 {
		t.Fatal(err, f.failures)
	}
}

func TestFinalSpaceCheckFailureIsStagingPhase(t *testing.T) {
	f := newWorkflow(t)
	failure := errs.Failedf("insufficient backup staging space")
	patch(t, &checkSpace, func(types.GlobalConfig, types.ServiceManifest, string, int64, bool) error { return failure })
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || f.failures[0].phase != "staging" || len(f.run.Calls) != 0 {
		t.Fatal(err, f.failures)
	}
}

func TestSuccessActionRunsAfterResticCommit(t *testing.T) {
	f := newWorkflow(t)
	must(t, BackupOne(f.config, f.m, false))
	if !slices.Equal(f.events[2:], []string{"restic backup", "remove-stage", "success-actions"}) {
		t.Fatal(f.events)
	}
}

func TestStagingFailurePassesReasonToFailureAction(t *testing.T) {
	f := newWorkflow(t)
	failure := errs.Failedf("staging failed")
	patch(t, &stageService, func(types.GlobalConfig, types.ServiceManifest, bool) (string, error) { return "", failure })
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || len(f.failures) != 1 || f.failures[0].err != failure || f.failures[0].phase != "staging" {
		t.Fatal(err, f.failures)
	}
}

func TestSuccessActionFailureTriggersFailureActionButStateIsSuccess(t *testing.T) {
	f := newWorkflow(t)
	failure := errs.Failedf("notification failed")
	patch(t, &runSuccessActions, func(types.ServiceManifest) ([]actions.Failure, error) { return nil, failure })
	captureOutput(t)
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || f.last()["last_result"] != "success" || len(f.failures) != 1 ||
		f.failures[0].err != failure || f.failures[0].phase != "on_success" {
		t.Fatal(err, f.failures)
	}
}

func TestFailureActionFailureIsANoteOnTheStagingError(t *testing.T) {
	f := newWorkflow(t)
	failure := errs.Failedf("staging failed")
	patch(t, &stageService, func(types.GlobalConfig, types.ServiceManifest, bool) (string, error) { return "", failure })
	patch(t, &runFailureActions, func(types.ServiceManifest, error, string) ([]actions.Failure, error) {
		return nil, errs.Failedf("notify failed")
	})
	f.saveErrs[2] = errs.New(errs.OS, "disk gone")
	_, stderr := captureOutput(t)
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || len(errs.Notes(err)) != 2 || strings.Count(stderr.String(), "ERROR: ") != 2 {
		t.Fatalf("%v %q %q", err, errs.Notes(err), stderr)
	}
}

func TestRunningStateSaveFailureRunsStateFailureActions(t *testing.T) {
	f := newWorkflow(t)
	failure := errs.New(errs.OS, "read-only state")
	f.saveErrs[1] = failure
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || len(f.failures) != 1 || f.failures[0].phase != "state" || len(f.events) != 1 {
		t.Fatal(err, f.failures, f.events)
	}
}

// parity/golden/backup-invalid-state.txt: a state that does not load fails
// the backup before anything runs, without on_failure actions.
func TestUnreadableStateRunsNothing(t *testing.T) {
	f := newWorkflow(t)
	failure := errs.Invalidf("bad state")
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) { return nil, failure })
	err := BackupOne(f.config, f.m, false)
	if !errors.Is(err, failure) || len(f.events) != 0 || len(f.saved) != 0 {
		t.Fatal(err, f.events)
	}
}

func TestInvalidManifestIsRejectedBeforeState(t *testing.T) {
	f := newWorkflow(t)
	f.m["consistency"] = map[string]any{"mode": "invalid"}
	err := BackupOne(f.config, f.m, false)
	wantKind(t, err, errs.Invalid)
	if len(f.saved) != 0 || len(f.events) != 0 {
		t.Fatal(f.saved, f.events)
	}
}

func TestFirstSeenIsKept(t *testing.T) {
	f := newWorkflow(t)
	f.loaded["first_seen_at"] = "2025-01-01T00:00:00+00:00"
	f.loaded["last_error"] = "old"
	must(t, BackupOne(f.config, f.m, false))
	if f.saved[0]["first_seen_at"] != "2025-01-01T00:00:00+00:00" || f.saved[0]["last_error"] != nil {
		t.Fatal(f.saved[0])
	}
}

func TestNonExceptionErrorIsNotRecorded(t *testing.T) {
	f := newWorkflow(t)
	patch(t, &stageService, func(types.GlobalConfig, types.ServiceManifest, bool) (string, error) { return "", errs.Exit(3) })
	err := BackupOne(f.config, f.m, false)
	wantKind(t, err, errs.ExitRequest)
	if len(f.saved) != 1 || len(f.failures) != 0 {
		t.Fatal(f.saved, f.failures)
	}
}

// The real state store: the saved file loads in backupstate and keeps the
// duration a float (parity goldens: "last_duration_seconds": "<FLOAT>").
func TestStateFileRoundTripsThroughBackupstate(t *testing.T) {
	f := newWorkflow(t)
	patch(t, &loadState, loadStateReal)
	patch(t, &saveState, saveStateReal)
	f.config["state_root"] = filepath.Join(f.root, "state")
	must(t, BackupOne(f.config, f.m, false))
	raw, err := os.ReadFile(filepath.Join(f.root, "state", "demo.json"))
	must(t, err)
	if !bytes.Contains(raw, []byte(`"last_duration_seconds": 5.0`)) {
		t.Fatalf("%s", raw)
	}
	state, err := loadStateReal(f.config, "demo")
	if err != nil || state["last_result"] != "success" {
		t.Fatal(state, err)
	}
}

var loadStateReal, saveStateReal = loadState, saveState

func TestRetentionCmdFixtures(t *testing.T) {
	raw, err := os.ReadFile("../../parity/fixtures/common.json")
	must(t, err)
	var doc struct {
		Cases []struct {
			ID       string `json:"id"`
			Function string `json:"function"`
			Input    struct {
				Config   types.GlobalConfig    `json:"config"`
				Manifest types.ServiceManifest `json:"manifest"`
				Prune    bool                  `json:"prune"`
				DryRun   bool                  `json:"dry_run"`
			} `json:"input"`
			Expected struct {
				OK     bool            `json:"ok"`
				Result json.RawMessage `json:"result"`
			} `json:"expected"`
		} `json:"cases"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	must(t, dec.Decode(&doc))
	n := 0
	for _, c := range doc.Cases {
		if c.Function != "homelab_backup.backup.retention_cmd" {
			continue
		}
		n++
		if !c.Expected.OK {
			t.Fatal(c.ID)
		}
		var want []string
		must(t, json.Unmarshal(c.Expected.Result, &want))
		if got := RetentionCmd(c.Input.Config, c.Input.Manifest, c.Input.Prune, c.Input.DryRun); !slices.Equal(got, want) {
			t.Errorf("%s: %q", c.ID, got)
		}
	}
	if n != 5 {
		t.Fatal(n)
	}
}

// parity/golden/init-repository.txt.
func TestCmdInitRunsResticInit(t *testing.T) {
	patch(t, &resticEnv, func(types.GlobalConfig) (map[string]string, error) {
		return map[string]string{"RESTIC_REPOSITORY": "r"}, nil
	})
	fake := runnertest.Install(t, &run)
	must(t, CmdInit(types.GlobalConfig{}))
	if !reflect.DeepEqual(fake.Argvs(), [][]string{{"restic", "init"}}) || fake.Calls[0].Opts.Env["RESTIC_REPOSITORY"] != "r" {
		t.Fatal(fake.Calls)
	}
}

// commandFixture replaces the collaborators of CmdBackup.
type commandFixture struct {
	config   types.GlobalConfig
	manifest map[string]error
	calls    []string
	allowed  []bool
	fail     map[string]error
	events   []string
}

func newCommand(t *testing.T) *commandFixture {
	f := &commandFixture{manifest: map[string]error{}, fail: map[string]error{}}
	f.config = types.GlobalConfig{"lock_file": filepath.Join(t.TempDir(), "backupctl.lock"), "host_id": "host"}
	patch(t, &loadManifest, func(_ types.GlobalConfig, name string) (types.ServiceManifest, error) {
		if err := f.manifest[name]; err != nil {
			return nil, err
		}
		return types.ServiceManifest{"service": name}, nil
	})
	patch(t, &backupOne, func(_ types.GlobalConfig, m types.ServiceManifest, allowLowSpace bool) error {
		name := m["service"].(string)
		f.calls = append(f.calls, name)
		f.allowed = append(f.allowed, allowLowSpace)
		f.events = append(f.events, "backup")
		return f.fail[name]
	})
	patch(t, &clearStaleResticLocks, func(c types.GlobalConfig) bool {
		f.events = append(f.events, "unlock")
		if !lock.Held(f.config["lock_file"].(string)) {
			t.Error("restic unlock ran without the global lock")
		}
		return true
	})
	return f
}

func TestUnknownServiceDoesNotSkipLaterExplicitService(t *testing.T) {
	f := newCommand(t)
	f.manifest["missing"] = errs.Invalidf("unknown service")
	_, stderr := captureOutput(t)
	err := CmdBackup(f.config, BackupArgs{Services: []string{"missing", "two"}})
	wantKind(t, err, errs.ExitRequest)
	if !slices.Equal(f.calls, []string{"two"}) {
		t.Fatal(f.calls)
	}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "ERROR: ") || !strings.Contains(lines[0], "missing") ||
		lines[2] != "BACKUP FAILURES" || !strings.HasPrefix(lines[3], "  - missing: ") {
		t.Fatalf("%q", lines)
	}
}

func TestOneServiceFailureDoesNotSkipLaterServices(t *testing.T) {
	f := newCommand(t)
	f.fail["one"] = errs.Failedf("first failed")
	_, stderr := captureOutput(t)
	err := CmdBackup(f.config, BackupArgs{Services: []string{"one", "two", "one"}})
	wantKind(t, err, errs.ExitRequest)
	if !slices.Equal(f.calls, []string{"one", "two"}) || !strings.Contains(stderr.String(), "  - one: first failed") {
		t.Fatal(f.calls, stderr)
	}
}

func TestCommandFailureGetsTheFullReport(t *testing.T) {
	f := newCommand(t)
	f.fail["one"] = &runner.CommandError{Cmd: []string{"restic", "backup"}, ReturnCode: 3}
	_, stderr := captureOutput(t)
	wantKind(t, CmdBackup(f.config, BackupArgs{Services: []string{"one"}}), errs.ExitRequest)
	if ce := f.fail["one"].(*runner.CommandError); !ce.Reported || !strings.Contains(stderr.String(), "  command: restic backup") {
		t.Fatalf("%q", stderr)
	}
}

func TestNonExceptionStopsTheCommand(t *testing.T) {
	f := newCommand(t)
	f.fail["one"] = errs.Exit(130)
	captureOutput(t)
	err := CmdBackup(f.config, BackupArgs{Services: []string{"one", "two"}})
	var exit *errs.ExitError
	if !errors.As(err, &exit) || exit.Code != 130 || !slices.Equal(f.calls, []string{"one"}) {
		t.Fatal(err, f.calls)
	}
	if lock.Held(f.config["lock_file"].(string)) {
		t.Fatal("lock not released")
	}
}

// A manual backup unlocks stale restic locks before the first service.
func TestManualBackupUnlocksBeforeFirstService(t *testing.T) {
	f := newCommand(t)
	patch(t, &loadManifests, func(_ types.GlobalConfig, includeDisabled bool, _ func(string, error)) ([]types.ServiceManifest, error) {
		if includeDisabled {
			t.Fatal("disabled manifests included")
		}
		return []types.ServiceManifest{{"service": "demo"}}, nil
	})
	must(t, CmdBackup(f.config, BackupArgs{}))
	if !slices.Equal(f.events, []string{"unlock", "backup"}) {
		t.Fatal(f.events)
	}
}

func TestNoManifestsSkipsResticUnlock(t *testing.T) {
	f := newCommand(t)
	f.manifest["off"] = errs.Invalidf("unknown or disabled service: off")
	captureOutput(t)
	wantKind(t, CmdBackup(f.config, BackupArgs{Services: []string{"off"}}), errs.ExitRequest)
	if len(f.events) != 0 {
		t.Fatal(f.events)
	}
}

func TestInvalidManifestsAreSummarisedWhileOthersRun(t *testing.T) {
	f := newCommand(t)
	patch(t, &loadManifests, func(_ types.GlobalConfig, _ bool, onError func(string, error)) ([]types.ServiceManifest, error) {
		onError("/srv/broken/backup.yaml", errs.Invalidf("bad"))
		return []types.ServiceManifest{{"service": "alpha"}, {"service": "zeta"}}, nil
	})
	_, stderr := captureOutput(t)
	wantKind(t, CmdBackup(f.config, BackupArgs{}), errs.ExitRequest)
	if !slices.Equal(f.calls, []string{"alpha", "zeta"}) || !strings.Contains(stderr.String(), "  - /srv/broken/backup.yaml: ") {
		t.Fatal(f.calls, stderr)
	}
}

func TestAllowLowSpaceIsPassedToEveryService(t *testing.T) {
	f := newCommand(t)
	must(t, CmdBackup(f.config, BackupArgs{Services: []string{"one", "two"}, AllowLowSpace: true}))
	must(t, CmdBackup(f.config, BackupArgs{Services: []string{"one"}}))
	if !slices.Equal(f.allowed, []bool{true, true, false}) {
		t.Fatal(f.allowed)
	}
}

func TestCmdRepoTestReportsReachableUninitialisedAndFailure(t *testing.T) {
	patch(t, &resticEnv, func(types.GlobalConfig) (map[string]string, error) {
		return map[string]string{"RESTIC_REPOSITORY": "r"}, nil
	})
	c := types.GlobalConfig{"repository": "rest:https://user:secret@nas:8000/host"}
	for _, tc := range []struct {
		name   string
		result runner.Result
		code   int
		text   string
	}{
		{"ok", runner.Result{}, 0, "OK: repository rest:https://user:***@nas:8000/host is reachable"},
		{"status 10", runner.Result{ReturnCode: 10}, RepoTestUninitialised, "is not initialised"},
		{"old restic", runner.Result{ReturnCode: 1, Stderr: "Fatal: unable to open config file: Stat: stat /x/config: no such file or directory\nIs there a repository at the following location?\n"}, RepoTestUninitialised, "is not initialised"},
		{"wrong password", runner.Result{ReturnCode: 12, Stderr: "Fatal: wrong password or no key found\n"}, 1, "wrong password or no key found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := runnertest.Install(t, &run)
			fake.Push(tc.result, nil)
			stdout, stderr := captureOutput(t)
			err := CmdRepoTest(c)
			code := 0
			if err != nil {
				var e *errs.ExitError
				if !errors.As(err, &e) {
					t.Fatalf("err %v", err)
				}
				code = e.Code
			}
			out := stdout.String() + stderr.String()
			if code != tc.code || !strings.Contains(out, tc.text) || strings.Contains(out, "secret") {
				t.Fatalf("code %d, output %q", code, out)
			}
			call := fake.Calls[0]
			if !reflect.DeepEqual(call.Argv, []string{"restic", "cat", "config", "--no-lock"}) || !call.Opts.Capture || !call.Opts.NoCheck {
				t.Fatalf("call %+v", call)
			}
		})
	}
}

func TestRedactRepository(t *testing.T) {
	for in, want := range map[string]string{
		"/mnt/backup":                         "/mnt/backup",
		"sftp:user@host:/srv/restic":          "sftp:user@host:/srv/restic",
		"rest:https://u:p@h:8000/":            "rest:https://u:***@h:8000/",
		"rest:https://u@h":                    "rest:https://u@h",
		"s3:https://k:s@minio.local/bucket/x": "s3:https://k:***@minio.local/bucket/x",
		"rclone:remote:path":                  "rclone:remote:path",
	} {
		if got := RedactRepository(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
