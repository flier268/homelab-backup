package maintenance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

var (
	tz   = time.FixedZone("", 8*3600)
	now0 = time.Date(2026, 10, 11, 12, 0, 0, 0, tz)
)

func ago(d time.Duration) string { return now0.Add(-d).Format("2006-01-02T15:04:05.000000-07:00") }

// patch replaces a seam for the duration of the test.
func patch[T any](t *testing.T, target *T, value T) {
	t.Helper()
	old := *target
	*target = value
	t.Cleanup(func() { *target = old })
}

type notice struct {
	text string
	ok   bool
}

type fixture struct {
	t        *testing.T
	out, err bytes.Buffer
	fake     *runnertest.Fake
	cfg      types.GlobalConfig
	pings    []notice
	manifest []types.ServiceManifest
	events   []string // clearStaleLocks and backupOne calls
}

// newFixture installs the fake runner, captures output and replaces the
// seams that would reach the system. Everything else stays real.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, fake: runnertest.Install(t, &run)}
	t.Cleanup(stdio.Swap(&f.out, &f.err))
	t.Setenv("BACKUPCTL_DEBUG", "0")
	root := t.TempDir()
	f.cfg = types.GlobalConfig{
		"lock_file": filepath.Join(root, "lock", "backupctl.lock"), "host_id": "h",
		"state_root": filepath.Join(root, "state"),
	}
	patch(t, &now, func() time.Time { return now0 })
	patch(t, &loadManifests, func(_ types.GlobalConfig, _ bool, onError func(string, error)) ([]types.ServiceManifest, error) {
		return f.manifest, nil
	})
	patch(t, &resticEnv, func(types.GlobalConfig) (map[string]string, error) { return map[string]string{"E": "1"}, nil })
	patch(t, &clearStaleLocks, func(types.GlobalConfig) bool {
		f.events = append(f.events, fmt.Sprintf("unlock held=%v", lock.Held(f.cfg["lock_file"].(string))))
		return true
	})
	patch(t, &failedUnits, func() []string { return nil })
	patch(t, &notify, func(_ types.GlobalConfig, text string, ok bool) bool {
		f.pings = append(f.pings, notice{text, ok})
		return true
	})
	return f
}

func (f *fixture) argvs() [][]string { return f.fake.Argvs() }

func (f *fixture) exitCode(err error) int {
	f.t.Helper()
	if err == nil {
		return 0
	}
	var exit *errs.ExitError
	if !errors.As(err, &exit) {
		f.t.Fatalf("not an exit: %v", err)
	}
	return exit.Code
}

func svc(name string, extra ...any) types.ServiceManifest {
	m := types.ServiceManifest{"service": name, "_path": "/services/" + name + "/backup.yaml",
		"retention": map[string]any{"keep_last": 1}}
	for i := 0; i < len(extra); i += 2 {
		m[extra[i].(string)] = extra[i+1]
	}
	return m
}

func daily() types.ServiceManifest {
	return svc("demo", "schedule", map[string]any{"cron": "0 4 * * *"})
}

func dueAlways(f *fixture, due bool) {
	patch(f.t, &dueStatus, func(types.GlobalConfig, types.ServiceManifest, time.Time) (backupstate.Due, error) {
		return backupstate.Due{Due: due, Reason: "reason"}, nil
	})
}

func cmdErr(msg string) error { return errs.Invalidf("%s", msg) }

func TestListContinuesAfterManifestAndScheduleErrors(t *testing.T) {
	f := newFixture(t)
	patch(t, &loadManifests, func(_ types.GlobalConfig, _ bool, onError func(string, error)) ([]types.ServiceManifest, error) {
		onError("/services/bad-yaml/backup.yaml", cmdErr("bad yaml"))
		return []types.ServiceManifest{
			svc("bad-schedule", "schedule", map[string]any{"cron": "invalid"}),
			svc("good", "schedule", map[string]any{"cron": "0 0 * * *"}),
		}, nil
	})
	patch(t, &dueStatus, func(_ types.GlobalConfig, m types.ServiceManifest, _ time.Time) (backupstate.Due, error) {
		if m["service"] == "bad-schedule" {
			return backupstate.Due{}, cmdErr("bad cron")
		}
		return backupstate.Due{Reason: "next"}, nil
	})
	err := CmdList(f.cfg)
	if f.exitCode(err) != 1 {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "good: cron 0 0 * * *; next;") {
		t.Fatal(f.out.String())
	}
	for _, want := range []string{"bad-yaml", "bad-schedule", "LIST FAILURES"} {
		if !strings.Contains(f.err.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, f.err.String())
		}
	}
}

func TestListShowsDueAndReason(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{daily()}
	dueAlways(f, true)
	if err := CmdList(f.cfg); err != nil {
		t.Fatal(err)
	}
	if got := f.out.String(); got != "demo: cron 0 4 * * *; DUE; /services/demo/backup.yaml\n" {
		t.Fatal(got)
	}
}

func TestStatusContinuesAfterScheduleAndStateErrors(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("bad-schedule"), svc("bad-state"), svc("good")}
	patch(t, &dueStatus, func(_ types.GlobalConfig, m types.ServiceManifest, _ time.Time) (backupstate.Due, error) {
		if m["service"] == "bad-schedule" {
			return backupstate.Due{}, cmdErr("bad cron")
		}
		return backupstate.Due{Reason: "next"}, nil
	})
	patch(t, &loadState, func(_ types.GlobalConfig, service string) (types.BackupState, error) {
		if service == "bad-state" {
			return nil, cmdErr("corrupt state")
		}
		return types.BackupState{"last_result": "success"}, nil
	})
	err := CmdStatus(f.cfg, StatusArgs{})
	if f.exitCode(err) != 1 {
		t.Fatal(err)
	}
	var rec map[string]any
	if json.Unmarshal(f.out.Bytes(), &rec) != nil || rec["service"] != "good" || strings.Count(f.out.String(), "\n") != 1 {
		t.Fatal(f.out.String())
	}
	for _, want := range []string{"bad-schedule", "bad-state", "STATUS FAILURES"} {
		if !strings.Contains(f.err.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, f.err.String())
		}
	}
}

func TestStatusExposesRetentionFailure(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{daily()}
	dueAlways(f, false)
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) {
		return types.BackupState{"last_result": "success", "last_retention_error": "forget failed",
			"last_success_at": ago(time.Hour), "last_duration_seconds": json.Number("12.0")}, nil
	})
	if err := CmdStatus(f.cfg, StatusArgs{}); err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(f.out.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["last_retention_error"] != "forget failed" || rec["stale"] != false || rec["due"] != false || rec["schedule_status"] != "reason" {
		t.Fatal(rec)
	}
	// Key set and value types are what operators and scripts read.
	for _, key := range []string{"service", "due", "schedule_status", "last_result", "last_success_at",
		"last_duration_seconds", "last_error", "last_retention_error", "stale", "last_success_age_seconds", "max_success_age_seconds"} {
		if _, ok := rec[key]; !ok {
			t.Errorf("missing key %s", key)
		}
	}
	if rec["last_error"] != nil || len(rec) != 11 {
		t.Fatal(rec)
	}
	if !strings.Contains(f.out.String(), `"last_duration_seconds":12.0`) {
		t.Fatal(f.out.String())
	}
}

func TestRunDueDebugReraisesOriginalPlanningError(t *testing.T) {
	f := newFixture(t)
	t.Setenv("BACKUPCTL_DEBUG", "1")
	f.manifest = []types.ServiceManifest{svc("bad")}
	failure := cmdErr("invalid schedule")
	patch(t, &dueStatus, func(types.GlobalConfig, types.ServiceManifest, time.Time) (backupstate.Due, error) {
		return backupstate.Due{}, failure
	})
	if err := CmdRunDue(f.cfg); err != failure {
		t.Fatal(err)
	}
}

func TestRunDueContinuesAfterAnotherServicePlanningFailure(t *testing.T) {
	f := newFixture(t)
	good, bad := svc("good"), svc("bad")
	f.manifest = []types.ServiceManifest{good, bad}
	patch(t, &dueStatus, func(_ types.GlobalConfig, m types.ServiceManifest, _ time.Time) (backupstate.Due, error) {
		if m["service"] == "bad" {
			return backupstate.Due{}, cmdErr("invalid schedule")
		}
		return backupstate.Due{Due: true, Reason: "due"}, nil
	})
	var backed []string
	patch(t, &backupOne, func(_ types.GlobalConfig, m types.ServiceManifest, _ bool) error {
		backed = append(backed, m["service"].(string))
		return nil
	})
	if code := f.exitCode(CmdRunDue(f.cfg)); code != 1 {
		t.Fatal(code)
	}
	if !slices.Equal(backed, []string{"good"}) {
		t.Fatal(backed)
	}
	if !strings.Contains(f.err.String(), "SCHEDULED BACKUP FAILURES") || !strings.Contains(f.err.String(), "bad") {
		t.Fatal(f.err.String())
	}
}

func TestRunDueContinuesAfterMalformedManifest(t *testing.T) {
	f := newFixture(t)
	patch(t, &loadManifests, func(_ types.GlobalConfig, _ bool, onError func(string, error)) ([]types.ServiceManifest, error) {
		onError("/services/bad/backup.yaml", cmdErr("manifest must be a mapping"))
		return []types.ServiceManifest{svc("good")}, nil
	})
	dueAlways(f, true)
	var backed []string
	patch(t, &backupOne, func(_ types.GlobalConfig, m types.ServiceManifest, _ bool) error {
		backed = append(backed, m["service"].(string))
		return nil
	})
	if code := f.exitCode(CmdRunDue(f.cfg)); code != 1 {
		t.Fatal(code)
	}
	if !slices.Equal(backed, []string{"good"}) || !strings.Contains(f.err.String(), "/services/bad/backup.yaml") {
		t.Fatal(backed, f.err.String())
	}
}

func TestRunDueBackupFailureDoesNotStopOthers(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("first"), svc("second")}
	dueAlways(f, true)
	var backed []string
	patch(t, &backupOne, func(_ types.GlobalConfig, m types.ServiceManifest, _ bool) error {
		backed = append(backed, m["service"].(string))
		if m["service"] == "first" {
			return &runner.CommandError{Cmd: []string{"restic", "backup"}, ReturnCode: 1}
		}
		return nil
	})
	if code := f.exitCode(CmdRunDue(f.cfg)); code != 1 {
		t.Fatal(code)
	}
	if !slices.Equal(backed, []string{"first", "second"}) || !strings.Contains(f.err.String(), "  - first: ") {
		t.Fatal(backed, f.err.String())
	}
	if strings.Count(f.out.String(), "== Scheduled backup:") != 2 || !strings.Contains(f.out.String(), "first: DUE (reason)") {
		t.Fatal(f.out.String())
	}
}

func TestRunDueReachesBackupWithoutDocker(t *testing.T) {
	// Without Docker, run-due only plans and hands the manifest to BackupOne
	// with allowLowSpace false; it never runs docker itself.
	f := newFixture(t)
	m := svc("demo", "consistency", map[string]any{"mode": "files"})
	f.manifest = []types.ServiceManifest{m}
	dueAlways(f, true)
	calls := 0
	patch(t, &backupOne, func(c types.GlobalConfig, got types.ServiceManifest, low bool) error {
		calls++
		if !reflect.DeepEqual(got, m) || low {
			t.Error("wrong arguments", got, low)
		}
		return nil
	})
	if err := CmdRunDue(f.cfg); err != nil || calls != 1 || len(f.argvs()) != 0 {
		t.Fatal(err, calls, f.argvs())
	}
}

func TestRunDueUnlocksOnlyWhenABackupIsDue(t *testing.T) {
	for _, due := range []bool{false, true} {
		f := newFixture(t)
		f.manifest = []types.ServiceManifest{daily()}
		dueAlways(f, due)
		patch(t, &backupOne, func(types.GlobalConfig, types.ServiceManifest, bool) error {
			f.events = append(f.events, "backup")
			return nil
		})
		if err := CmdRunDue(f.cfg); err != nil {
			t.Fatal(err)
		}
		want := []string(nil)
		if due {
			want = []string{"unlock held=true", "backup"}
		}
		if !slices.Equal(f.events, want) {
			t.Errorf("due=%v: %v", due, f.events)
		}
		if got := strings.Contains(f.out.String(), "No backups are due."); got == due {
			t.Errorf("due=%v: %s", due, f.out.String())
		}
	}
}

// holdLock holds the lock file through a separate open file description.
func holdLock(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Write(fd, []byte(content)); err != nil {
		t.Fatal(err)
	}
}

func TestRunDueSkipsWhenLockStaysBusy(t *testing.T) {
	f := newFixture(t)
	patch(t, &loadManifests, func(types.GlobalConfig, bool, func(string, error)) ([]types.ServiceManifest, error) {
		t.Error("manifests loaded while the lock is busy")
		return nil, nil
	})
	holdLock(t, f.cfg["lock_file"].(string), "pid=1 started=x\n")
	if err := CmdRunDue(f.cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(f.out.String(), "SKIP: ") {
		t.Fatal(f.out.String())
	}
}

func TestLockOptionsPerCommand(t *testing.T) {
	// run-due retries a busy lock three times; the others do not.
	f := newFixture(t)
	var got []lock.Options
	patch(t, &acquire, func(_ string, o lock.Options) (*lock.Lock, error) {
		got = append(got, o)
		return nil, lock.ErrBusy
	})
	for _, err := range []error{
		CmdRunDue(f.cfg), CmdCheck(f.cfg, CheckArgs{NoWait: true}), CmdMaintenance(f.cfg, MaintenanceArgs{NoWait: true}),
		CmdCheck(f.cfg, CheckArgs{}), CmdMaintenance(f.cfg, MaintenanceArgs{}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []lock.Options{{NonBlocking: true, Retries: 3}, {NonBlocking: true}, {NonBlocking: true}, {}, {}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if strings.Count(f.out.String(), "SKIP: ") != 5 || len(f.argvs()) != 0 || len(f.events) != 0 {
		t.Fatal(f.out.String(), f.argvs(), f.events)
	}
}

func TestStatusNeverEntersGlobalLock(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{daily()}
	dueAlways(f, false)
	patch(t, &acquire, func(string, lock.Options) (*lock.Lock, error) {
		t.Error("status took the global lock")
		return nil, lock.ErrBusy
	})
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) {
		return types.BackupState{"last_success_at": ago(time.Hour)}, nil
	})
	holdLock(t, f.cfg["lock_file"].(string), "pid=4242 started="+ago(time.Minute)+"\n")
	if err := CmdStatus(f.cfg, StatusArgs{}); err != nil {
		t.Fatal(err)
	}
}

// maintenance

func forgetArgv(service string, extra ...string) []string {
	return append([]string{"restic", "forget", "--host", "h", "--tag", "service:" + service,
		"--group-by", "host,tags", "--keep-last", "1"}, extra...)
}

func TestMaintenanceContinuesAfterOneRetentionFailure(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("first"), svc("second")}
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) { return types.BackupState{}, nil })
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	f.fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		if slices.Contains(argv, "service:first") {
			return runner.Result{}, &runner.CommandError{Cmd: argv, ReturnCode: 1, Stderr: "forget failed"}
		}
		return runner.Result{}, nil
	}
	if code := f.exitCode(CmdMaintenance(f.cfg, MaintenanceArgs{})); code != 1 {
		t.Fatal(code)
	}
	want := [][]string{forgetArgv("first"), forgetArgv("second"), {"restic", "prune"}}
	if !reflect.DeepEqual(f.argvs(), want) {
		t.Fatal(f.argvs())
	}
	if !strings.Contains(f.err.String(), "MAINTENANCE FAILURES") || !strings.Contains(f.err.String(), "forget failed") {
		t.Fatal(f.err.String())
	}
	if f.fake.Calls[0].Opts.Env["E"] != "1" {
		t.Fatal("restic environment not passed")
	}
}

func TestMaintenanceRecoversOrphanJournalsAndContinuesAfterFailure(t *testing.T) {
	f := newFixture(t)
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return []string{"disabled", "removed"}, nil })
	var cleaned []string
	patch(t, &cleanupSnapshotState, func(_ types.GlobalConfig, service string) error {
		cleaned = append(cleaned, service)
		if service == "disabled" {
			return errs.Failedf("identity mismatch")
		}
		return nil
	})
	if code := f.exitCode(CmdMaintenance(f.cfg, MaintenanceArgs{})); code != 1 {
		t.Fatal(code)
	}
	if !slices.Equal(cleaned, []string{"disabled", "removed"}) || !reflect.DeepEqual(f.argvs(), [][]string{{"restic", "prune"}}) {
		t.Fatal(cleaned, f.argvs())
	}
	if !strings.Contains(f.err.String(), "  - disabled: Btrfs snapshot recovery failed: identity mismatch") {
		t.Fatal(f.err.String())
	}
}

func TestMaintenanceReportsUnreadableJournalScan(t *testing.T) {
	f := newFixture(t)
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, cmdErr("state root unreadable") })
	if code := f.exitCode(CmdMaintenance(f.cfg, MaintenanceArgs{})); code != 1 {
		t.Fatal(code)
	}
	if !strings.Contains(f.err.String(), "Btrfs snapshot recovery") || !reflect.DeepEqual(f.argvs(), [][]string{{"restic", "prune"}}) {
		t.Fatal(f.err.String(), f.argvs())
	}
}

func TestDryRunDoesNotRecoverSnapshotJournalsOrPrune(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("demo")}
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) {
		t.Error("journal scan in dry-run")
		return nil, nil
	})
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) {
		t.Error("state read in dry-run")
		return nil, nil
	})
	if err := CmdMaintenance(f.cfg, MaintenanceArgs{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.argvs(), [][]string{forgetArgv("demo", "--dry-run")}) || len(f.events) != 1 {
		t.Fatal(f.argvs(), f.events)
	}
}

func TestMaintenanceClearsRetentionErrorAfterSuccess(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("demo")}
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	state := types.BackupState{"last_retention_error": "forget failed"}
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) { return state, nil })
	var saved []types.BackupState
	patch(t, &saveState, func(_ types.GlobalConfig, service string, s types.BackupState) error {
		if service != "demo" {
			t.Error(service)
		}
		saved = append(saved, s)
		return nil
	})
	if err := CmdMaintenance(f.cfg, MaintenanceArgs{}); err != nil {
		t.Fatal(err)
	}
	if state["last_retention_error"] != nil || len(saved) != 1 {
		t.Fatal(state, saved)
	}
}

func TestMaintenanceSkipsSaveWithoutRetentionError(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("demo")}
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) {
		return types.BackupState{"last_retention_error": nil}, nil
	})
	patch(t, &saveState, func(types.GlobalConfig, string, types.BackupState) error {
		t.Error("state saved without a retention error")
		return nil
	})
	if err := CmdMaintenance(f.cfg, MaintenanceArgs{}); err != nil {
		t.Fatal(err)
	}
}

func TestMaintenanceRejectsUnsafeServiceBeforeStateAccess(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("../outside")}
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) {
		t.Error("state read for an unsafe service")
		return nil, nil
	})
	if code := f.exitCode(CmdMaintenance(f.cfg, MaintenanceArgs{})); code != 1 {
		t.Fatal(code)
	}
	for _, argv := range f.argvs() {
		if argv[1] == "forget" {
			t.Fatal(argv)
		}
	}
	if !strings.Contains(f.err.String(), "outside") {
		t.Fatal(f.err.String())
	}
}

func TestMaintenanceContinuesWhenClearingStateFails(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("first"), svc("second")}
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) {
		return types.BackupState{"last_retention_error": "pending"}, nil
	})
	saves := 0
	patch(t, &saveState, func(types.GlobalConfig, string, types.BackupState) error {
		saves++
		if saves == 1 {
			return errs.New(errs.OS, "state unavailable")
		}
		return nil
	})
	if code := f.exitCode(CmdMaintenance(f.cfg, MaintenanceArgs{})); code != 1 {
		t.Fatal(code)
	}
	if saves != 2 || !strings.Contains(f.err.String(), "retention state update failed") {
		t.Fatal(saves, f.err.String())
	}
}

func TestMaintenanceUnlocksBeforeForgetAndPrune(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{svc("demo")}
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) { return types.BackupState{}, nil })
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	if err := CmdMaintenance(f.cfg, MaintenanceArgs{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.events, []string{"unlock held=true"}) {
		t.Fatal(f.events)
	}
	if !reflect.DeepEqual(f.argvs(), [][]string{forgetArgv("demo"), {"restic", "prune"}}) {
		t.Fatal(f.argvs())
	}
}

func TestMaintenancePruneFailureIsAFailure(t *testing.T) {
	f := newFixture(t)
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	f.fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"restic", "prune"}, ReturnCode: 1})
	if code := f.exitCode(CmdMaintenance(f.cfg, MaintenanceArgs{})); code != 1 {
		t.Fatal(code)
	}
	if !strings.Contains(f.err.String(), "  - repository prune: ") {
		t.Fatal(f.err.String())
	}
}

// check, unlock, snapshots

func TestCheckUnlocksBeforeResticCheck(t *testing.T) {
	f := newFixture(t)
	f.cfg["check"] = map[string]any{"read_data_subset": "5%"}
	if err := CmdCheck(f.cfg, CheckArgs{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.events, []string{"unlock held=true"}) ||
		!reflect.DeepEqual(f.argvs(), [][]string{{"restic", "check", "--read-data-subset", "5%"}}) {
		t.Fatal(f.events, f.argvs())
	}
}

func TestCheckWithoutSubsetAndFailure(t *testing.T) {
	f := newFixture(t)
	f.fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"restic", "check"}, ReturnCode: 3})
	err := CmdCheck(f.cfg, CheckArgs{})
	if ce, ok := runner.AsCommandError(err); !ok || ce.ReturnCode != 3 {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.argvs(), [][]string{{"restic", "check"}}) {
		t.Fatal(f.argvs())
	}
}

func TestUnlockRemovesOnlyStaleRepositoryLocks(t *testing.T) {
	f := newFixture(t)
	if err := CmdUnlock(f.cfg); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.argvs(), [][]string{{"restic", "unlock"}}) || f.fake.Calls[0].Opts.Env["E"] != "1" {
		t.Fatal(f.argvs())
	}
}

func TestUnlockRefusesWhileAnotherProcessHoldsTheLock(t *testing.T) {
	f := newFixture(t)
	holdLock(t, f.cfg["lock_file"].(string), "pid=1 started=x\n")
	err := CmdUnlock(f.cfg)
	if f.exitCode(err) != 1 || len(f.argvs()) != 0 || !strings.HasPrefix(f.err.String(), "ERROR: ") {
		t.Fatal(err, f.argvs(), f.err.String())
	}
}

func TestSnapshotsAlwaysFiltersByHost(t *testing.T) {
	f := newFixture(t)
	f.cfg["host_id"] = "server-a"
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.argvs(), [][]string{{"restic", "snapshots", "--host", "server-a"}}) ||
		!strings.Contains(f.out.String(), "backupctl snapshots SERVICE") {
		t.Fatal(f.argvs(), f.out.String())
	}
}

func TestSnapshotsForServiceIncludeRetentionReasonsPreview(t *testing.T) {
	f := newFixture(t)
	f.cfg["host_id"] = "server-a"
	m := svc("demo", "retention", map[string]any{"keep_last": json.Number("3")})
	patch(t, &loadManifest, func(_ types.GlobalConfig, name string) (types.ServiceManifest, error) { return m, nil })
	validated := 0
	patch(t, &validateManifest, func(got types.ServiceManifest) error { validated++; return nil })
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{Service: "demo"}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"restic", "snapshots", "--host", "server-a", "--tag", "service:demo"},
		{"restic", "forget", "--host", "server-a", "--tag", "service:demo", "--group-by", "host,tags", "--keep-last", "3", "--dry-run"},
	}
	if !reflect.DeepEqual(f.argvs(), want) || validated != 1 || !strings.Contains(f.out.String(), "== Retention preview: demo ==") {
		t.Fatal(f.argvs(), validated, f.out.String())
	}
}

func TestSnapshotsFromAnotherHostOnlyListsSnapshots(t *testing.T) {
	f := newFixture(t)
	f.cfg["host_id"] = "NEW"
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{Service: "demo", FromHost: "OLD"}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"restic", "snapshots", "--host", "OLD", "--tag", "service:demo"}}
	if !reflect.DeepEqual(f.argvs(), want) || f.cfg["host_id"] != "NEW" {
		t.Fatal(f.argvs(), f.cfg["host_id"])
	}
}

func TestSnapshotsRemainAvailableWithoutALocalManifest(t *testing.T) {
	f := newFixture(t)
	patch(t, &loadManifest, func(types.GlobalConfig, string) (types.ServiceManifest, error) {
		return nil, cmdErr("unknown service")
	})
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{Service: "removed"}); err != nil {
		t.Fatal(err)
	}
	if len(f.argvs()) != 1 || !strings.HasPrefix(f.err.String(), "WARNING: retention preview unavailable for removed") {
		t.Fatal(f.argvs(), f.err.String())
	}
}

func TestSnapshotsInvalidManifestOnlyWarns(t *testing.T) {
	f := newFixture(t)
	patch(t, &loadManifest, func(types.GlobalConfig, string) (types.ServiceManifest, error) { return svc("demo"), nil })
	patch(t, &validateManifest, func(types.ServiceManifest) error { return cmdErr("bad retention") })
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{Service: "demo"}); err != nil || len(f.argvs()) != 1 ||
		!strings.Contains(f.err.String(), "WARNING: retention preview unavailable for demo") {
		t.Fatal(err, f.argvs(), f.err.String())
	}
}

// status --notify

type statusRun struct {
	code    int
	out     string
	err     string
	pings   []notice
	checked int
}

func runStatus(t *testing.T, f *fixture, state types.BackupState, args StatusArgs, ms ...types.ServiceManifest) statusRun {
	t.Helper()
	if ms == nil {
		ms = []types.ServiceManifest{daily()}
	}
	f.manifest = ms
	dueAlways(f, false)
	units := 0
	patch(t, &failedUnits, func() []string { units++; return nil })
	if state != nil {
		patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) { return state, nil })
	}
	err := CmdStatus(f.cfg, args)
	want := 0
	if args.Notify {
		want = 1
	}
	if units != want {
		t.Fatalf("failed units checked %d times", units)
	}
	return statusRun{f.exitCode(err), f.out.String(), f.err.String(), f.pings, units}
}

func TestStaleStatusExitsNonzeroAndPrintsAlert(t *testing.T) {
	f := newFixture(t)
	r := runStatus(t, f, types.BackupState{"last_success_at": "2026-08-11T04:00:00+08:00",
		"last_result": "failed", "last_error": "RuntimeError: boom"}, StatusArgs{})
	if r.code != StaleExitCode || !strings.Contains(r.out, `"stale":true`) ||
		!strings.Contains(r.err, "ALERT: demo") || !strings.Contains(r.err, "RuntimeError: boom") || len(r.pings) != 0 {
		t.Fatal(r)
	}
}

func TestStaleStatusWithNotifySendsFailWithBody(t *testing.T) {
	f := newFixture(t)
	r := runStatus(t, f, types.BackupState{"last_success_at": ago(5 * 24 * time.Hour), "last_error": "RuntimeError: boom"},
		StatusArgs{Notify: true})
	if r.code != 2 || len(r.pings) != 1 || r.pings[0].ok {
		t.Fatal(r)
	}
	for _, want := range []string{"homelab-backup on h: backups are stale", "demo: last success", "RuntimeError: boom"} {
		if !strings.Contains(r.pings[0].text, want) {
			t.Errorf("body lacks %q: %s", want, r.pings[0].text)
		}
	}
}

func TestFreshStatusExitsZeroAndPingsOKWhenNotifying(t *testing.T) {
	f := newFixture(t)
	r := runStatus(t, f, types.BackupState{"last_success_at": ago(2 * time.Hour), "last_result": "success"}, StatusArgs{Notify: true})
	if r.code != 0 || !strings.Contains(r.out, `"stale":false`) || len(r.pings) != 1 || !r.pings[0].ok {
		t.Fatal(r)
	}
}

func TestStatusErrorSendsFailAndExitsOne(t *testing.T) {
	f := newFixture(t)
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) { return nil, cmdErr("state is corrupt") })
	r := runStatus(t, f, nil, StatusArgs{Notify: true})
	if r.code != 1 || !strings.Contains(r.err, "STATUS FAILURES") || len(r.pings) != 1 || r.pings[0].ok ||
		!strings.Contains(r.pings[0].text, "status check failed") ||
		!strings.Contains(r.pings[0].text, "status error: demo: state loading failed") {
		t.Fatal(r)
	}
}

func TestNoSuccessPingWhileLatestAttemptFailed(t *testing.T) {
	// Not stale yet, so the exit status stays 0, but notify-failure already
	// reported this failure: a success ping would flap the check.
	f := newFixture(t)
	r := runStatus(t, f, types.BackupState{"last_success_at": ago(20 * time.Hour), "last_result": "failed",
		"last_error": "RuntimeError: boom\nmore"}, StatusArgs{Notify: true})
	if r.code != 0 || len(r.pings) != 1 || r.pings[0].ok {
		t.Fatal(r)
	}
	text := r.pings[0].text
	if !strings.Contains(text, "latest run failed") ||
		!strings.Contains(text, "demo: latest backup attempt failed; last error RuntimeError: boom") ||
		strings.Contains(text, "more") || !strings.Contains(r.err, "not sending a success ping: demo") {
		t.Fatal(r)
	}
}

func TestFailedAttemptOfDisabledScheduleDoesNotBlockSuccess(t *testing.T) {
	f := newFixture(t)
	disabled := svc("demo", "schedule", map[string]any{"cron": "0 4 * * *", "enabled": false})
	r := runStatus(t, f, types.BackupState{"last_success_at": ago(30 * 24 * time.Hour), "last_result": "failed"},
		StatusArgs{Notify: true}, disabled)
	if r.code != 0 || len(r.pings) != 1 || !r.pings[0].ok {
		t.Fatal(r)
	}
}

func TestNoSuccessPingWhileABackupUnitIsFailed(t *testing.T) {
	f := newFixture(t)
	f.manifest = []types.ServiceManifest{daily()}
	dueAlways(f, false)
	patch(t, &failedUnits, func() []string { return []string{CheckUnit} })
	patch(t, &loadState, func(types.GlobalConfig, string) (types.BackupState, error) {
		return types.BackupState{"last_success_at": ago(2 * time.Hour), "last_result": "success"}, nil
	})
	if err := CmdStatus(f.cfg, StatusArgs{Notify: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.pings) != 1 || f.pings[0].ok || !strings.Contains(f.pings[0].text, "homelab-backup-check.service is in failed state") ||
		!strings.Contains(f.err.String(), "not sending a success ping") {
		t.Fatal(f.pings, f.err.String())
	}
}

func TestStatusBodyIsCapped(t *testing.T) {
	f := newFixture(t)
	var many []types.ServiceManifest
	for i := range 200 {
		many = append(many, svc(fmt.Sprintf("svc-%d", i), "schedule", map[string]any{"cron": "0 4 * * *"}))
	}
	r := runStatus(t, f, types.BackupState{"last_success_at": ago(5 * 24 * time.Hour), "last_error": strings.Repeat("備份失敗", 100)},
		StatusArgs{Notify: true}, many...)
	text := r.pings[0].text
	if len(text) > NotifyBodyLimit || !strings.HasPrefix(text, "homelab-backup on h: backups are stale") ||
		!strings.HasSuffix(text, "…") || !utf8.ValidString(text) {
		t.Fatal(len(text), text)
	}
}

func TestMaxAgeFlagOverridesThreshold(t *testing.T) {
	f := newFixture(t)
	r := runStatus(t, f, types.BackupState{"last_success_at": ago(2 * time.Hour)}, StatusArgs{MaxAge: "1h"})
	if r.code != 2 || !strings.Contains(r.out, `"max_success_age_seconds":3600`) {
		t.Fatal(r)
	}
}

func TestInvalidMaxAgeIsAnErrorBeforeAnyOutput(t *testing.T) {
	f := newFixture(t)
	err := CmdStatus(f.cfg, StatusArgs{MaxAge: "30s"})
	if !errs.Is(err, errs.Invalid) || f.out.Len() != 0 {
		t.Fatal(err, f.out.String())
	}
}

func TestFailedUnits(t *testing.T) {
	f := newFixture(t)
	failedUnits = systemdFailedUnits
	f.fake.Push(runner.Result{Stdout: "inactive\nfailed\nactivating\n"}, nil)
	if got := systemdFailedUnits(); !slices.Equal(got, []string{MaintenanceUnit}) {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(f.argvs(), [][]string{{"systemctl", "is-failed", BackupUnit, MaintenanceUnit, CheckUnit}}) {
		t.Fatal(f.argvs())
	}
	opts := f.fake.Calls[0].Opts
	if !opts.Quiet || !opts.NoCheck || !opts.Capture || opts.Timeout != 30*time.Second {
		t.Fatal(opts)
	}
	// Unusable systemctl reports nothing: a start failure, or a short answer.
	f.fake.Push(runner.Result{}, errs.FromOS(os.ErrNotExist))
	f.fake.Push(runner.Result{Stdout: "failed\n"}, nil)
	for range 2 {
		if got := systemdFailedUnits(); got != nil {
			t.Fatal(got)
		}
	}
}

// stalled lock

func statusWithLock(t *testing.T, f *fixture, alert map[string]any) (int, string) {
	t.Helper()
	if alert != nil {
		f.cfg["alert"] = alert
	}
	r := runStatus(t, f, types.BackupState{"last_success_at": ago(8 * time.Hour)}, StatusArgs{Notify: true})
	return r.code, r.err
}

func heldSince(d time.Duration) string { return "pid=4242 started=" + ago(d) + "\n" }

func TestStatusNoLockFileIsOK(t *testing.T) {
	f := newFixture(t)
	code, err := statusWithLock(t, f, nil)
	if code != 0 || strings.Contains(err, "ALERT") {
		t.Fatal(code, err)
	}
	if _, statErr := os.Stat(f.cfg["lock_file"].(string)); statErr == nil {
		t.Fatal("status created the lock file")
	}
}

func TestStatusLockHeldLongerThanDefaultAlerts(t *testing.T) {
	f := newFixture(t)
	holdLock(t, f.cfg["lock_file"].(string), heldSince(14*time.Hour))
	code, err := statusWithLock(t, f, nil)
	if code != StaleExitCode || !strings.Contains(err, "ALERT: global lock held by pid=4242") || !strings.Contains(err, `"held_seconds":50400`) {
		t.Fatal(code, err)
	}
	if len(f.pings) != 1 || f.pings[0].ok {
		t.Fatal(f.pings)
	}
	title, body, _ := strings.Cut(f.pings[0].text, "\n\n")
	if !strings.Contains(title, "stalled") || !strings.Contains(body, "pid=4242") {
		t.Fatal(f.pings[0].text)
	}
}

func TestStatusLockHeldBrieflyIsOK(t *testing.T) {
	f := newFixture(t)
	holdLock(t, f.cfg["lock_file"].(string), heldSince(30*time.Minute))
	code, err := statusWithLock(t, f, nil)
	if code != 0 || strings.Contains(err, "ALERT") || !strings.Contains(err, `"held_seconds":1800`) ||
		len(f.pings) != 1 || !f.pings[0].ok {
		t.Fatal(code, err, f.pings)
	}
}

func TestStatusConfiguredMaxLockAgeIsUsed(t *testing.T) {
	f := newFixture(t)
	holdLock(t, f.cfg["lock_file"].(string), heldSince(2*time.Hour))
	code, err := statusWithLock(t, f, map[string]any{"max_lock_age": "1h"})
	if code != StaleExitCode || !strings.Contains(err, "ALERT: global lock") {
		t.Fatal(code, err)
	}
}

func TestStatusInvalidMaxLockAgeIsAnError(t *testing.T) {
	f := newFixture(t)
	holdLock(t, f.cfg["lock_file"].(string), heldSince(2*time.Hour))
	f.cfg["alert"] = map[string]any{"max_lock_age": "soon"}
	f.manifest = []types.ServiceManifest{daily()}
	dueAlways(f, false)
	if err := CmdStatus(f.cfg, StatusArgs{}); !errs.Is(err, errs.Invalid) {
		t.Fatal(err)
	}
}

func TestStatusUnparsableStartedOnlyWarns(t *testing.T) {
	f := newFixture(t)
	holdLock(t, f.cfg["lock_file"].(string), "pid=4242 started=garbage\n")
	code, err := statusWithLock(t, f, nil)
	if code != 0 || !strings.Contains(err, "WARNING: global lock held by pid=4242") || strings.Contains(err, "ALERT") {
		t.Fatal(code, err)
	}
}

func TestStatusUnheldOldLockFileIsOK(t *testing.T) {
	f := newFixture(t)
	path := f.cfg["lock_file"].(string)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("pid=4242 started=2026-01-01T00:00:00+08:00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := statusWithLock(t, f, nil); code != 0 || err != "" {
		t.Fatal(code, err)
	}
}

// notify-failure

func notifyFailure(t *testing.T, f *fixture, unit, journal string, delivered bool) {
	t.Helper()
	f.fake.Push(runner.Result{Stdout: journal}, nil)
	patch(t, &notify, func(_ types.GlobalConfig, text string, ok bool) bool {
		f.pings = append(f.pings, notice{text, ok})
		return delivered
	})
	if err := CmdNotifyFailure(f.cfg, NotifyFailureArgs{Unit: unit}); err != nil {
		t.Fatal(err)
	}
}

func TestNotifyFailureSendsUnitAndJournalTail(t *testing.T) {
	f := newFixture(t)
	notifyFailure(t, f, "homelab-backup.service", "line1\nline2\n", true)
	want := []string{"journalctl", "--unit", "homelab-backup.service", "--lines", "30", "--no-pager", "--output", "cat"}
	if !reflect.DeepEqual(f.argvs(), [][]string{want}) {
		t.Fatal(f.argvs())
	}
	if o := f.fake.Calls[0].Opts; !o.Capture || !o.NoCheck {
		t.Fatal(o)
	}
	p := f.pings[0]
	if p.ok || !strings.HasPrefix(p.text, "homelab-backup on h: homelab-backup.service failed") || !strings.Contains(p.text, "line2") {
		t.Fatal(p)
	}
}

func TestEveryFailurePingsAndLogs(t *testing.T) {
	// The CLI prints the ALERT line itself and sets AlertPrinted.
	f := newFixture(t)
	for range 3 {
		f.err.Reset()
		notifyFailure(t, f, "homelab-backup.service", "", true)
		if f.err.String() != "ALERT: systemd unit failed: homelab-backup.service\n" {
			t.Fatal(f.err.String())
		}
	}
	if len(f.pings) != 3 {
		t.Fatal(f.pings)
	}
	f.err.Reset()
	f.fake.Push(runner.Result{}, nil)
	if err := CmdNotifyFailure(f.cfg, NotifyFailureArgs{Unit: "u.service", AlertPrinted: true}); err != nil || strings.Contains(f.err.String(), "ALERT") {
		t.Fatal(err, f.err.String())
	}
}

func TestUndeliveredPingStillLogsAlert(t *testing.T) {
	f := newFixture(t)
	notifyFailure(t, f, "homelab-backup-check.service", "", false)
	if !strings.Contains(f.err.String(), "ALERT: systemd unit failed: homelab-backup-check.service") ||
		!strings.Contains(f.err.String(), "WARNING: failure notification was not delivered") {
		t.Fatal(f.err.String())
	}
}

func TestJournalFailureStillSendsPing(t *testing.T) {
	f := newFixture(t)
	f.fake.Push(runner.Result{}, errs.FromOS(os.ErrNotExist))
	if err := CmdNotifyFailure(f.cfg, NotifyFailureArgs{Unit: "u.service"}); err != nil {
		t.Fatal(err)
	}
	if len(f.pings) != 1 || !strings.Contains(f.pings[0].text, "(journal unavailable:") {
		t.Fatal(f.pings)
	}
}

func TestSystemdResultIsIncluded(t *testing.T) {
	f := newFixture(t)
	t.Setenv("MONITOR_SERVICE_RESULT", "timeout")
	t.Setenv("MONITOR_EXIT_CODE", "killed")
	t.Setenv("MONITOR_EXIT_STATUS", "TERM")
	notifyFailure(t, f, "homelab-backup.service", "", true)
	if !strings.Contains(f.pings[0].text, "result=timeout, exit_code=killed, exit_status=TERM") {
		t.Fatal(f.pings[0].text)
	}
}

func TestLongJournalIsCappedThroughTheCommand(t *testing.T) {
	f := newFixture(t)
	var journal strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&journal, "第%d行：備份失敗\n", i)
	}
	notifyFailure(t, f, "homelab-backup.service", journal.String(), true)
	text := f.pings[0].text
	if len(text) > NotifyBodyLimit || !strings.Contains(text, "homelab-backup.service failed") || !strings.Contains(text, "第1999行") {
		t.Fatal(len(text), text)
	}
}

func TestNotificationBodyKeepsSummaryAndJournalEnd(t *testing.T) {
	var journal strings.Builder
	for i := range 400 {
		fmt.Fprintf(&journal, "第%d行：備份失敗，無法連線到儲存庫\n", i)
	}
	text := notificationBody("h: check failed", "- svc-a: 錯誤", journal.String())
	if len(text) > NotifyBodyLimit || len(text) < NotifyBodyLimit-3 || strings.Contains(text, "�") {
		t.Fatal(len(text))
	}
	parts := strings.SplitN(text, "\n\n", 3)
	if parts[0] != "h: check failed" || parts[1] != "- svc-a: 錯誤" || !strings.HasPrefix(parts[2], "…") ||
		!strings.HasSuffix(journal.String(), parts[2][len("…"):]) || !strings.Contains(parts[2], "第399行") {
		t.Fatal(parts)
	}
	summary := strings.Repeat("服務失敗", 2000)
	body := strings.SplitN(notificationBody("h: check failed", summary, "journal line\n"), "\n\n", 2)[1]
	if !strings.HasSuffix(body, "…") || !strings.HasPrefix(summary, strings.TrimSuffix(body, "…")) || strings.Contains(body, "journal line") {
		t.Fatal(body)
	}
	if got := notificationBody("h: check failed", "- svc-a: x", "line1\nline2\n"); got != "h: check failed\n\n- svc-a: x\n\nline1\nline2\n" {
		t.Fatal(got)
	}
}

func TestUTF8CutsNeverSplitACharacter(t *testing.T) {
	text := strings.Repeat("a備份é😀", 50)
	for limit := range 40 {
		for name, cut := range map[string]func(string, int) string{"head": utf8Head, "tail": utf8Tail} {
			got := cut(text, limit)
			if len(got) > limit || !utf8.ValidString(got) || !strings.Contains(text, strings.Trim(got, "…")) {
				t.Errorf("%s(%d) = %q", name, limit, got)
			}
		}
	}
}

const repositoryWithLostManifests = `[
 {"id":"aaaaaaaa11111111","hostname":"OLD","tags":["service:web"]},
 {"id":"bbbbbbbb22222222","hostname":"OLD","tags":["service:db"]},
 {"id":"cccccccc33333333","hostname":"OLD","tags":["service:mail"]},
 {"id":"dddddddd44444444","hostname":"OLD","tags":["service:db"]},
 {"id":"eeeeeeee55555555","hostname":"OLD","tags":null}
]`

func TestSnapshotsMissingManifestListsOnlyServicesWithoutBackupYAML(t *testing.T) {
	f := newFixture(t)
	f.cfg["host_id"] = "NEW"
	f.cfg["services_root"] = "/srv/stacks"
	patch(t, &localServices, func(types.GlobalConfig) (map[string]bool, error) { return map[string]bool{"web": true}, nil })
	f.fake.Push(runner.Result{Stdout: repositoryWithLostManifests}, nil)
	f.fake.Push(runner.Result{}, nil)
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{FromHost: "OLD", MissingManifest: true}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"restic", "snapshots", "--json", "--host", "OLD"},
		{"restic", "snapshots", "--host", "OLD", "--tag", "service:db", "--tag", "service:mail"},
	}
	if !reflect.DeepEqual(f.argvs(), want) {
		t.Fatal(f.argvs())
	}
	out := f.out.String()
	if !strings.Contains(out, "no backup.yaml under /srv/stacks: db, mail") ||
		!strings.Contains(out, "backupctl restore SERVICE --from-host OLD --yes") {
		t.Fatal(out)
	}
}

func TestSnapshotsMissingManifestWhenEveryServiceHasOne(t *testing.T) {
	f := newFixture(t)
	f.cfg["services_root"] = "/srv/stacks"
	patch(t, &localServices, func(types.GlobalConfig) (map[string]bool, error) {
		return map[string]bool{"web": true, "db": true, "mail": true}, nil
	})
	f.fake.Push(runner.Result{Stdout: repositoryWithLostManifests}, nil)
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{MissingManifest: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.argvs()) != 1 || !strings.Contains(f.out.String(), "Every service with snapshots on host h has a backup.yaml") {
		t.Fatal(f.argvs(), f.out.String())
	}
}

func TestSnapshotsMissingManifestRefusesAServiceOrUnreadableRoot(t *testing.T) {
	f := newFixture(t)
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{Service: "web", MissingManifest: true}); f.exitCode(err) != 1 ||
		!strings.Contains(f.err.String(), "do not name a service") || len(f.argvs()) != 0 {
		t.Fatal(err, f.err.String(), f.argvs())
	}
	patch(t, &localServices, func(types.GlobalConfig) (map[string]bool, error) {
		return nil, cmdErr("control directory is group/world writable: /srv/stacks")
	})
	if err := CmdSnapshots(f.cfg, SnapshotsArgs{MissingManifest: true}); err == nil || len(f.argvs()) != 0 {
		t.Fatal(err, f.argvs())
	}
}
