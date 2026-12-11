package cli

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/maintenance"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/upgrade"
	"github.com/flier268/homelab-backup/internal/version"
)

// patch replaces *target with value until the test ends.
func patch[T any](t *testing.T, target *T, value T) {
	t.Helper()
	old := *target
	*target = value
	t.Cleanup(func() { *target = old })
}

func capture(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	return &out, &errOut
}

// mustNotCall returns a seam that fails the test when called.
func mustNotCall[T any](t *testing.T, name string) func() (T, error) {
	return func() (T, error) {
		t.Helper()
		t.Errorf("%s called", name)
		var zero T
		return zero, errors.New(name + " called")
	}
}

func refuseLock(t *testing.T) {
	patch(t, &acquire, func(string, lock.Options) (*lock.Lock, error) {
		t.Errorf("global lock taken")
		return nil, errors.New("locked")
	})
}

func patchCommand(t *testing.T, name string, f commandFunc) {
	old, had := commands[name]
	commands[name] = f
	t.Cleanup(func() {
		if had {
			commands[name] = old
		} else {
			delete(commands, name)
		}
	})
}

func mustParse(t *testing.T, argv ...string) *args {
	t.Helper()
	a, err := parse(argv)
	if err != nil {
		t.Fatalf("parse %q: %v", argv, err)
	}
	return a
}

func TestVersion(t *testing.T) {
	out, errOut := capture(t)
	if code := Main([]string{"--version"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if out.String() != "backupctl "+version.Version+"\n" || errOut.Len() != 0 {
		t.Fatalf("output %q %q", out.String(), errOut.String())
	}
}

// --help and -h print the help and exit 0.
func TestHelpExitsZero(t *testing.T) {
	for _, argv := range [][]string{{"--help"}, {"-h"}, {"backup", "--help"}, {"restore", "-h"}, {"notify-failure", "--help"}} {
		out, _ := capture(t)
		if code := Main(argv); code != 0 || !strings.Contains(out.String(), "usage:") {
			t.Fatalf("%q: exit %d, %q", argv, code, out.String())
		}
	}
}

// The notify-failure help mentions the journal lines option.
func TestNotifyFailureHelpMentionsJournalLines(t *testing.T) {
	out, _ := capture(t)
	Main([]string{"notify-failure", "--help"})
	if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), "last 30 journal lines") {
		t.Fatal(out.String())
	}
}

func TestUsageErrorsExitTwoWithoutAnErrorLine(t *testing.T) {
	refuseLock(t)
	patch(t, &geteuid, func() int { t.Error("root check reached"); return 0 })
	for _, argv := range [][]string{
		nil, {"frobnicate"}, {"--bogus"}, {"services", "extra"}, {"services", "--bogus"}, {"repo"},
		{"snapshots", "delete", "demo"}, {"restore", "apply", "demo"}, {"notify-failure"},
		{"restore", "--snapshot"}, {"restore", "--snapshot", "--yes"},
		{"restore", "--restore-manifest", "--keep-manifest"},
		{"snapshots", "a", "b"}, {"backup", "--allow-low-space=yes"}, {"repo", "check", "--dry-run"},
		{"status", "-x"}, {"repo", "maintain", "--no-wait", "--dry", "--x"}, {"restore", "--a"},
		{"restore", "a", "--yes", "b"}, {"snapshots", "x", "--yes", "y"}, {"snapshots", "delete", "a", "b", "--yes", "c"},
	} {
		out, errOut := capture(t)
		code := Main(argv)
		if code != 2 || out.Len() != 0 || strings.Contains(errOut.String(), "ERROR:") || !strings.Contains(errOut.String(), "usage:") {
			t.Errorf("%q: exit %d, %q %q", argv, code, out.String(), errOut.String())
		}
	}
}

// Each run of positionals between options is matched against the
// positionals still open.
func TestPositionalsAcrossOptions(t *testing.T) {
	a := mustParse(t, "snapshots", "delete", "demo", "--yes", "01234567")
	if a.one("service") != "demo" || a.one("snapshot") != "01234567" || !a.flag("yes") {
		t.Fatal(a)
	}
	a = mustParse(t, "restore", "--yes", "a", "b")
	if !reflect.DeepEqual(a.list("services"), []string{"a", "b"}) {
		t.Fatal(a)
	}
	if a := mustParse(t, "snapshots", "--", "-odd"); a.one("service") != "-odd" {
		t.Fatal(a)
	}
	if a := mustParse(t, "snapshots"); a.one("service") != "" {
		t.Fatal(a)
	}
}

func TestUpgradeErrorsAreErrorLines(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &cmdUpg, func() error { return errs.New(upgrade.UpgradeFailed, "no release") })
	for _, argv := range [][]string{{"upgrade"}} {
		_, errOut := capture(t)
		if code := Main(argv); code != 1 || strings.Count(errOut.String(), "ERROR: ") != 1 || strings.Contains(errOut.String(), "BACKUPCTL_DEBUG") {
			t.Fatalf("%q: exit %d, %q", argv, code, errOut.String())
		}
	}
}

// upgrade requires root but bypasses the config and the backup lock.
func TestUpgradeRequiresRootAndBypassesConfigAndBackupLock(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &lockFile, mustNotCall[string](t, "config_lock_file"))
	patch(t, &cfg, mustNotCall[types.GlobalConfig](t, "cfg"))
	refuseLock(t)
	called := 0
	patch(t, &cmdUpg, func() error { called++; return nil })
	if code := Main([]string{"upgrade"}); code != 0 || called != 1 {
		t.Fatalf("exit %d, called %d", code, called)
	}

	patch(t, &geteuid, func() int { return 1000 })
	_, errOut := capture(t)
	if code := Main([]string{"upgrade"}); code != 1 || called != 1 || !strings.HasPrefix(errOut.String(), "ERROR: ") {
		t.Fatalf("exit %d, called %d, %q", code, called, errOut.String())
	}
}

// backup accepts an explicit low-space override.
func TestBackupParserAcceptsExplicitLowSpaceOverride(t *testing.T) {
	a := mustParse(t, "backup", "demo", "--allow-low-space")
	if !a.flag("allow-low-space") || !reflect.DeepEqual(a.list("services"), []string{"demo"}) {
		t.Fatal(a)
	}
	if a := mustParse(t, "backup", "--allow", "a", "b"); !a.flag("allow-low-space") || len(a.list("services")) != 2 {
		t.Fatal(a)
	}
}

// restore accepts an explicit low-space override.
func TestRestoreParserAcceptsExplicitLowSpaceOverride(t *testing.T) {
	a := mustParse(t, "restore", "demo", "--allow-low-space", "--yes")
	if !a.flag("allow-low-space") || !a.flag("yes") || a.value("snapshot", "latest") != "latest" {
		t.Fatal(a)
	}
	a = mustParse(t, "restore", "demo", "--snapshot=abcdef12", "--restore-manifest")
	if a.value("snapshot", "latest") != "abcdef12" || !a.flag("restore-manifest") || a.flag("keep-manifest") {
		t.Fatal(a)
	}
}

// cleanup-restores supports selected and batch modes.
func TestCleanupRestoresParserSupportsSelectedAndBatchModes(t *testing.T) {
	selected := mustParse(t, "restore", "clean", "demo/20260717-120000-000000001", "--yes")
	batch := mustParse(t, "restore", "clean", "--all", "--yes")
	if !reflect.DeepEqual(selected.list("targets"), []string{"demo/20260717-120000-000000001"}) || selected.flag("all") || !selected.flag("yes") {
		t.Fatal(selected)
	}
	if len(batch.list("targets")) != 0 || !batch.flag("all") || !batch.flag("yes") {
		t.Fatal(batch)
	}
}

// delete-snapshot accepts confirmation and prune.
func TestDeleteSnapshotParserAcceptsConfirmationAndPrune(t *testing.T) {
	a := mustParse(t, "snapshots", "delete", "demo", "01234567", "--prune", "--yes")
	if a.one("service") != "demo" || a.one("snapshot") != "01234567" || !a.flag("prune") || !a.flag("yes") {
		t.Fatal(a)
	}
}

// status accepts --notify and --max-age.
func TestStatusParserAcceptsNewFlags(t *testing.T) {
	a := mustParse(t, "status", "--notify", "--max-age", "36h")
	if !a.flag("notify") || a.value("max-age", "") != "36h" {
		t.Fatal(a)
	}
}

// A non-root subcommand is rejected before the config is loaded.
func TestNonRootSubcommandIsRejectedBeforeLoadingConfig(t *testing.T) {
	patch(t, &geteuid, func() int { return 1000 })
	patch(t, &cfg, mustNotCall[types.GlobalConfig](t, "cfg"))
	patch(t, &lockFile, mustNotCall[string](t, "config_lock_file"))
	_, errOut := capture(t)
	if code := Main([]string{"services"}); code != 1 || !strings.HasPrefix(errOut.String(), "ERROR: ") {
		t.Fatalf("exit %d, %q", code, errOut.String())
	}
}

type trackingLock struct {
	paths []string
	opts  []lock.Options
	busy  bool
}

func (l *trackingLock) install(t *testing.T) {
	patch(t, &acquire, func(path string, opts lock.Options) (*lock.Lock, error) {
		l.paths = append(l.paths, path)
		l.opts = append(l.opts, opts)
		if l.busy {
			return nil, lock.ErrBusy
		}
		return &lock.Lock{}, nil
	})
}

// Main reloads the config if the lock file changes before acquisition.
func TestMainReloadsConfigIfLockFileChangesBeforeAcquisition(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	lockFiles := []string{"/run/old.lock", "/run/current.lock"}
	patch(t, &lockFile, func() (string, error) {
		p := lockFiles[0]
		lockFiles = lockFiles[1:]
		return p, nil
	})
	current := types.GlobalConfig{"lock_file": "/run/current.lock"}
	loads := 0
	patch(t, &cfg, func() (types.GlobalConfig, error) { loads++; return current, nil })
	tracking := &trackingLock{}
	tracking.install(t)
	var got []types.GlobalConfig
	patchCommand(t, "backup", func(c types.GlobalConfig, _ *args) error { got = append(got, c); return nil })
	if code := Main([]string{"backup"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !reflect.DeepEqual(tracking.paths, []string{"/run/old.lock", "/run/current.lock"}) || loads != 2 {
		t.Fatalf("paths %q, loads %d", tracking.paths, loads)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], current) {
		t.Fatal(got)
	}
}

// --no-wait does not block while loading a consistent config.
func TestNoWaitDoesNotBlockWhileLoadingConsistentConfig(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &lockFile, func() (string, error) { return "/run/current.lock", nil })
	patch(t, &cfg, mustNotCall[types.GlobalConfig](t, "cfg"))
	tracking := &trackingLock{busy: true}
	tracking.install(t)
	patchCommand(t, "repo check", func(types.GlobalConfig, *args) error { t.Error("command called"); return nil })
	out, _ := capture(t)
	if code := Main([]string{"repo", "check", "--no-wait"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !reflect.DeepEqual(tracking.opts, []lock.Options{{NonBlocking: true}}) || !strings.HasPrefix(out.String(), "SKIP: ") {
		t.Fatalf("%v %q", tracking.opts, out.String())
	}
}

// run-due retries the lock before skipping; the other non-blocking
// commands do not retry. The retry loop itself (three sleeps of
// LOCK_RETRY_SECONDS) is tested in package lock; here the CLI must ask for it only for run-due.
func TestLockOptionsAndBusyReports(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &lockFile, func() (string, error) { return "/run/current.lock", nil })
	patch(t, &cfg, mustNotCall[types.GlobalConfig](t, "cfg"))
	for _, tc := range []struct {
		argv           []string
		opts           lock.Options
		code           int
		stdout, stderr string
	}{
		{[]string{"run-due"}, lock.Options{NonBlocking: true, Retries: 3}, 0, "SKIP: another backup", ""},
		{[]string{"repo", "check", "--no-wait"}, lock.Options{NonBlocking: true}, 0, "SKIP", ""},
		{[]string{"repo", "maintain", "--no-wait"}, lock.Options{NonBlocking: true}, 0, "SKIP", ""},
		{[]string{"repo", "unlock"}, lock.Options{NonBlocking: true}, 1, "", "ERROR: another backupctl process is running"},
		{[]string{"backup"}, lock.Options{}, 1, "", "ERROR: another backupctl process is running"},
		{[]string{"repo", "maintain"}, lock.Options{}, 0, "SKIP", ""},
	} {
		tracking := &trackingLock{busy: true}
		tracking.install(t)
		key := tc.argv[0]
		if len(tc.argv) > 1 && commands[key+" "+tc.argv[1]] != nil {
			key += " " + tc.argv[1]
		}
		patchCommand(t, key, func(types.GlobalConfig, *args) error { t.Error("command called"); return nil })
		out, errOut := capture(t)
		code := Main(tc.argv)
		if code != tc.code || !reflect.DeepEqual(tracking.opts, []lock.Options{tc.opts}) {
			t.Errorf("%q: exit %d, opts %v", tc.argv, code, tracking.opts)
		}
		if !strings.HasPrefix(out.String(), tc.stdout) || (tc.stdout == "") != (out.Len() == 0) {
			t.Errorf("%q: stdout %q", tc.argv, out.String())
		}
		if !strings.HasPrefix(errOut.String(), tc.stderr) || (tc.stderr == "") != (errOut.Len() == 0) {
			t.Errorf("%q: stderr %q", tc.argv, errOut.String())
		}
	}
}

// notify-failure bypasses the global lock.
func TestNotifyFailureBypassesGlobalLock(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &cfg, func() (types.GlobalConfig, error) { return types.GlobalConfig{"host_id": "h"}, nil })
	patch(t, &lockFile, mustNotCall[string](t, "config_lock_file"))
	refuseLock(t)
	var got maintenance.NotifyFailureArgs
	patch(t, &cmdNotifyFailure, func(_ types.GlobalConfig, a maintenance.NotifyFailureArgs) error { got = a; return nil })
	_, errOut := capture(t)
	if code := Main([]string{"notify-failure", "homelab-backup.service"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got != (maintenance.NotifyFailureArgs{Unit: "homelab-backup.service", AlertPrinted: true}) {
		t.Fatal(got)
	}
	if errOut.String() != "ALERT: systemd unit failed: homelab-backup.service\n" {
		t.Fatalf("%q", errOut.String())
	}
}

// The alert is logged before a config loading failure.
func TestAlertIsLoggedBeforeConfigLoadingFails(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &cfg, func() (types.GlobalConfig, error) { return nil, errs.Exit(1) })
	patch(t, &cmdNotifyFailure, func(types.GlobalConfig, maintenance.NotifyFailureArgs) error {
		t.Error("handler called")
		return nil
	})
	_, errOut := capture(t)
	if code := Main([]string{"notify-failure", "homelab-backup.service"}); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errOut.String(), "ALERT: systemd unit failed: homelab-backup.service") {
		t.Fatalf("%q", errOut.String())
	}
}

// The alert is printed once through the CLI, at the CLI seam: the real
// command is told the alert was printed.
func TestAlertIsPrintedOnceThroughTheCLI(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &cfg, func() (types.GlobalConfig, error) { return types.GlobalConfig{"host_id": "h"}, nil })
	patch(t, &cmdNotifyFailure, func(c types.GlobalConfig, a maintenance.NotifyFailureArgs) error {
		if !a.AlertPrinted {
			maintenance.PrintUnitFailureAlert(a.Unit)
		}
		return nil
	})
	_, errOut := capture(t)
	Main([]string{"notify-failure", "homelab-backup.service"})
	if n := strings.Count(errOut.String(), "ALERT: systemd unit failed"); n != 1 {
		t.Fatalf("%d alerts: %q", n, errOut.String())
	}
}

// status never enters the global lock, checked at the CLI seam; maintenance
// tests the command itself.
func TestStatusNeverEntersGlobalLock(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &cfg, func() (types.GlobalConfig, error) { return types.GlobalConfig{"host_id": "h"}, nil })
	patch(t, &lockFile, mustNotCall[string](t, "config_lock_file"))
	refuseLock(t)
	var got maintenance.StatusArgs
	patch(t, &cmdStatus, func(_ types.GlobalConfig, a maintenance.StatusArgs) error {
		got = a
		return errs.Exit(maintenance.StaleExitCode)
	})
	if code := Main([]string{"status", "--notify"}); code != maintenance.StaleExitCode {
		t.Fatalf("exit %d", code)
	}
	if got != (maintenance.StatusArgs{Notify: true}) {
		t.Fatal(got)
	}
}

func runLocked(t *testing.T, err error) (int, string) {
	t.Helper()
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &lockFile, func() (string, error) { return "/run/x.lock", nil })
	patch(t, &cfg, func() (types.GlobalConfig, error) { return types.GlobalConfig{"lock_file": "/run/x.lock"}, nil })
	(&trackingLock{}).install(t)
	patchCommand(t, "backup", func(types.GlobalConfig, *args) error { return err })
	_, errOut := capture(t)
	return Main([]string{"backup"}), errOut.String()
}

func TestReadOnlyCommandsBypassGlobalLock(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &lockFile, mustNotCall[string](t, "config_lock_file"))
	refuseLock(t)
	want := types.GlobalConfig{"host_id": "h", "docker_command": "docker"}
	patch(t, &cfg, func() (types.GlobalConfig, error) { return want, nil })
	for _, tc := range []struct {
		key  string
		argv []string
	}{
		{"services", []string{"services"}},
		{"validate", []string{"validate"}},
		{"repo test", []string{"repo", "test"}},
	} {
		var got types.GlobalConfig
		patchCommand(t, tc.key, func(c types.GlobalConfig, _ *args) error { got = c; return nil })
		if code := Main(tc.argv); code != 0 || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: exit %d, cfg %+v", tc.argv, code, got)
		}
	}
}

func TestErrorToExitMapping(t *testing.T) {
	ce := &runner.CommandError{Cmd: []string{"restic", "check"}, ReturnCode: 3}
	if code, text := runLocked(t, ce); code != 3 || !strings.Contains(text, "ERROR: command exited with status 3") {
		t.Fatalf("exit %d, %q", code, text)
	}
	reported := &runner.CommandError{Cmd: []string{"restic"}, ReturnCode: 0, Reported: true}
	if code, text := runLocked(t, reported); code != 1 || text != "" {
		t.Fatalf("exit %d, %q", code, text)
	}
	if code, text := runLocked(t, errs.Exit(2)); code != 2 || text != "" {
		t.Fatalf("exit %d, %q", code, text)
	}
	if code, text := runLocked(t, errs.ExitMessage("ERROR: boom")); code != 1 || text != "ERROR: boom\n" {
		t.Fatalf("exit %d, %q", code, text)
	}
	if code, text := runLocked(t, errs.New(errs.UserInterrupt, "")); code != 130 || !strings.Contains(text, "ERROR: interrupted by user") {
		t.Fatalf("exit %d, %q", code, text)
	}
	code, text := runLocked(t, errs.NewRemediableCommand("bad mode", "chmod", "600", "/x"))
	if code != 1 || !strings.HasPrefix(text, "ERROR: ") || !strings.Contains(text, "suggested fix: chmod 600 /x") || !strings.Contains(text, "BACKUPCTL_DEBUG=1") {
		t.Fatalf("exit %d, %q", code, text)
	}
	if code, text := runLocked(t, errors.New("plain")); code != 1 || strings.Count(text, "ERROR: ") != 1 {
		t.Fatalf("exit %d, %q", code, text)
	}
}

func TestCommandsGetTheirArguments(t *testing.T) {
	for name := range commands {
		if findCommand(name) == nil {
			t.Errorf("command %q has no parser entry", name)
		}
	}
	for _, c := range parserCommands {
		switch c.name {
		case "inventory", "archive create", "archive extract", "archive list", "upgrade", "notify-failure", "status", "install", "uninstall", "config", "web":
		default:
			if commands[c.name] == nil {
				t.Errorf("parser entry %q has no command", c.name)
			}
		}
	}
}

func TestSnapshotHostArguments(t *testing.T) {
	a := mustParse(t, "snapshots", "--from-host", "OLD")
	if a.cmd != "snapshots" || a.value("from-host", "") != "OLD" {
		t.Fatalf("%+v", a)
	}
	a = mustParse(t, "snapshots", "--from-host", "OLD", "--missing-manifest")
	if a.cmd != "snapshots" || !a.flag("missing-manifest") || a.value("from-host", "") != "OLD" {
		t.Fatalf("%+v", a)
	}
	a = mustParse(t, "restore", "demo", "--from-host", "OLD", "--yes")
	if a.cmd != "restore" || a.value("from-host", "") != "OLD" || !a.flag("yes") ||
		!reflect.DeepEqual(a.list("services"), []string{"demo"}) {
		t.Fatalf("%+v", a)
	}
	a = mustParse(t, "repo", "unlock")
	if a.cmd != "repo unlock" {
		t.Fatalf("%+v", a)
	}
}

func TestArchiveArguments(t *testing.T) {
	a := mustParse(t, "archive", "create", "/mnt/photos", "/home/me/notes.txt", "-o", "photos.tar.gz.age")
	if a.cmd != "archive create" || a.value("output", "") != "photos.tar.gz.age" ||
		!reflect.DeepEqual(a.list("path"), []string{"/mnt/photos", "/home/me/notes.txt"}) {
		t.Fatalf("%+v", a)
	}
	a = mustParse(t, "archive", "extract", "photos.tar.gz.age", "--to", "/tmp/out")
	if a.cmd != "archive extract" || a.one("archive") != "photos.tar.gz.age" || a.value("to", "") != "/tmp/out" {
		t.Fatalf("%+v", a)
	}
	patch(t, &geteuid, func() int { t.Error("root check reached"); return 1000 })
	refuseLock(t)
	for _, argv := range [][]string{
		{"archive", "create", "input"},
		{"archive", "create", "-o", "photos.tar.gz.age"},
		{"archive", "extract", "photos.tar.gz.age"},
	} {
		_, errOut := capture(t)
		if code := Main(argv); code != 2 || !strings.Contains(errOut.String(), "arguments are required") {
			t.Fatalf("%q: exit %d, %q", argv, code, errOut.String())
		}
	}
}

func TestConfigOpsForwardsArgumentsWithoutRootOrLock(t *testing.T) {
	patch(t, &geteuid, func() int { t.Error("root check reached"); return 1000 })
	refuseLock(t)
	var got []string
	patch(t, &configOpsMain, func(a []string) error { got = a; return errs.Exit(75) })
	if code := Main([]string{"config-ops", "publish-bundle", "a", "b", "--owner-uid", "5"}); code != 75 {
		t.Fatalf("exit %d", code)
	}
	if !reflect.DeepEqual(got, []string{"publish-bundle", "a", "b", "--owner-uid", "5"}) {
		t.Fatal(got)
	}
}

// A command name of 1.2 and earlier prints one WARNING and runs its
// replacement; the warning names the new command and the removal release.
func TestDeprecatedCommandsForwardToTheirReplacement(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &lockFile, func() (string, error) { return "/run/x.lock", nil })
	patch(t, &cfg, func() (types.GlobalConfig, error) { return types.GlobalConfig{"lock_file": "/run/x.lock"}, nil })
	(&trackingLock{}).install(t)
	for old, words := range deprecatedCommands {
		key := strings.Join(words, " ")
		if words[0] == "web" {
			continue // TestDocsForwardsToWebURL
		}
		var ran *args
		patchCommand(t, key, func(_ types.GlobalConfig, a *args) error { ran = a; return nil })
		argv := []string{old}
		switch key {
		case "snapshots delete":
			argv = append(argv, "demo", "01234567", "--yes")
		case "restore apply":
			argv = append(argv, "demo", "dir", "--yes")
		}
		_, errOut := capture(t)
		if code := Main(argv); code != 0 || ran == nil || ran.cmd != key {
			t.Errorf("%s: exit %d, ran %+v", old, code, ran)
			continue
		}
		want := fmt.Sprintf("WARNING: \"backupctl %s\" is deprecated and will be removed in %s; use \"backupctl %s\"\n", old, RemovedIn, key)
		if errOut.String() != want {
			t.Errorf("%s: stderr %q, want %q", old, errOut.String(), want)
		}
	}
}

// "docs" opened the offline GUIDE.html; it now prints the web UI address.
func TestDocsForwardsToWebURL(t *testing.T) {
	var got []string
	patch(t, &webCommand, func(a []string) error { got = a; return nil })
	_, errOut := capture(t)
	if code := Main([]string{"docs"}); code != 0 || !reflect.DeepEqual(got, []string{"url"}) {
		t.Fatalf("exit %d, web %q", code, got)
	}
	want := "WARNING: \"backupctl docs\" is deprecated and will be removed in " + RemovedIn + "; use \"backupctl web url\"\n"
	if errOut.String() != want {
		t.Fatalf("%q", errOut.String())
	}
}

// Every deprecated name points at a real command, and no new name is
// itself deprecated.
func TestDeprecatedNamesAreConsistent(t *testing.T) {
	for old, words := range deprecatedCommands {
		if words[0] == "web" {
			// "web ..." is dispatched before the parser.
			if findCommand("web") == nil {
				t.Errorf("%s -> %v: no web command", old, words)
			}
			continue
		}
		if findCommand(strings.Join(words, " ")) == nil {
			t.Errorf("%s -> %v: no such command", old, words)
		}
		if findCommand(old) != nil {
			t.Errorf("%s is both deprecated and a command", old)
		}
	}
	for _, c := range parserCommands {
		if _, ok := commands[c.name]; !ok && !map[string]bool{
			"status": true, "inventory": true, "config": true, "web": true, "upgrade": true,
			"install": true, "uninstall": true, "notify-failure": true,
			"archive create": true, "archive extract": true, "archive list": true,
		}[c.name] {
			t.Errorf("%s has no handler", c.name)
		}
	}
}

func TestGroupWordAloneListsItsCommands(t *testing.T) {
	_, errOut := capture(t)
	if code := Main([]string{"repo"}); code != 2 || !strings.Contains(errOut.String(), "repo needs a command: repo init, repo test, repo check, repo maintain, repo unlock") {
		t.Fatalf("exit %d, %q", code, errOut.String())
	}
}

// A service whose ID is a group's command word is reached with "--".
func TestDoubleDashReachesAServiceNamedLikeACommand(t *testing.T) {
	a := mustParse(t, "snapshots", "--", "delete")
	if a.cmd != "snapshots" || a.one("service") != "delete" {
		t.Fatalf("%+v", a)
	}
	a = mustParse(t, "restore", "--", "apply", "clean")
	if a.cmd != "restore" || !reflect.DeepEqual(a.list("services"), []string{"apply", "clean"}) {
		t.Fatalf("%+v", a)
	}
	if a = mustParse(t, "restore", "apply", "svc", "dir"); a.cmd != "restore apply" {
		t.Fatalf("%+v", a)
	}
}

func TestRestoreInstallManifestArguments(t *testing.T) {
	a := mustParse(t, "restore", "install-manifest", "svc", "/r/svc/20260101-000000-000000000", "--sha256", "abc", "--yes")
	if a.cmd != "restore install-manifest" || a.one("service") != "svc" || a.one("restore_dir") != "/r/svc/20260101-000000-000000000" ||
		a.value("sha256", "") != "abc" || !a.flag("yes") {
		t.Fatalf("%+v", a)
	}
}
