package cli

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/docs"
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

// Ports test_repository_launcher_supports_help_and_version (--help part).
func TestHelpExitsZero(t *testing.T) {
	for _, argv := range [][]string{{"--help"}, {"-h"}, {"backup", "--help"}, {"restore", "-h"}, {"notify-failure", "--help"}} {
		out, _ := capture(t)
		if code := Main(argv); code != 0 || !strings.Contains(out.String(), "usage:") {
			t.Fatalf("%q: exit %d, %q", argv, code, out.String())
		}
	}
}

// Ports test_help_mentions_journal_lines.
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
		nil, {"frobnicate"}, {"--bogus"}, {"list", "extra"}, {"list", "--bogus"},
		{"delete-snapshot", "demo"}, {"apply", "demo"}, {"notify-failure"},
		{"restore", "--snapshot"}, {"restore", "--snapshot", "--yes"},
		{"restore", "--restore-manifest", "--keep-manifest"},
		{"snapshots", "a", "b"}, {"backup", "--allow-low-space=yes"}, {"check", "--dry-run"},
		{"status", "-x"}, {"maintenance", "--no-wait", "--dry", "--x"}, {"restore", "--a"},
		{"restore", "a", "--yes", "b"}, {"snapshots", "x", "--yes", "y"}, {"delete-snapshot", "a", "b", "--yes", "c"},
	} {
		out, errOut := capture(t)
		code := Main(argv)
		if code != 2 || out.Len() != 0 || strings.Contains(errOut.String(), "ERROR:") || !strings.Contains(errOut.String(), "usage:") {
			t.Errorf("%q: exit %d, %q %q", argv, code, out.String(), errOut.String())
		}
	}
}

// argparse matches each run of positionals between options against the
// positionals still open (checked against the container's Python 3.12).
func TestPositionalsAcrossOptions(t *testing.T) {
	a := mustParse(t, "delete-snapshot", "demo", "--yes", "01234567")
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

// Ports test_docs_parser_accepts_no_options.
func TestDocsParserAcceptsNoOptions(t *testing.T) {
	if a := mustParse(t, "docs"); a.cmd != "docs" {
		t.Fatal(a.cmd)
	}
}

// Ports test_docs_runs_without_root_config_or_backup_lock.
func TestDocsRunsWithoutRootConfigOrBackupLock(t *testing.T) {
	patch(t, &geteuid, func() int { return 1000 })
	patch(t, &lockFile, mustNotCall[string](t, "config_lock_file"))
	patch(t, &cfg, mustNotCall[types.GlobalConfig](t, "cfg"))
	refuseLock(t)
	called := 0
	patch(t, &cmdDocs, func() error { called++; return nil })
	if code := Main([]string{"docs"}); code != 0 || called != 1 {
		t.Fatalf("exit %d, called %d", code, called)
	}
}

func TestDocsAndUpgradeErrorsAreErrorLines(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &cmdDocs, func() error { return errs.New(docs.DocsError, "no guide") })
	patch(t, &cmdUpg, func() error { return errs.New(upgrade.UpgradeError, "no release") })
	for _, argv := range [][]string{{"docs"}, {"upgrade"}} {
		_, errOut := capture(t)
		if code := Main(argv); code != 1 || strings.Count(errOut.String(), "ERROR: ") != 1 || strings.Contains(errOut.String(), "BACKUPCTL_DEBUG") {
			t.Fatalf("%q: exit %d, %q", argv, code, errOut.String())
		}
	}
}

// Ports test_upgrade_requires_root_and_bypasses_config_and_backup_lock.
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

// Ports test_backup_parser_accepts_explicit_low_space_override.
func TestBackupParserAcceptsExplicitLowSpaceOverride(t *testing.T) {
	a := mustParse(t, "backup", "demo", "--allow-low-space")
	if !a.flag("allow-low-space") || !reflect.DeepEqual(a.list("services"), []string{"demo"}) {
		t.Fatal(a)
	}
	if a := mustParse(t, "backup", "--allow", "a", "b"); !a.flag("allow-low-space") || len(a.list("services")) != 2 {
		t.Fatal(a)
	}
}

// Ports test_restore_parser_accepts_explicit_low_space_override.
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

// Ports test_cleanup_restores_parser_supports_selected_and_batch_modes.
func TestCleanupRestoresParserSupportsSelectedAndBatchModes(t *testing.T) {
	selected := mustParse(t, "cleanup-restores", "demo/20260717-120000-000000001", "--yes")
	batch := mustParse(t, "cleanup-restores", "--all", "--yes")
	if !reflect.DeepEqual(selected.list("targets"), []string{"demo/20260717-120000-000000001"}) || selected.flag("all") || !selected.flag("yes") {
		t.Fatal(selected)
	}
	if len(batch.list("targets")) != 0 || !batch.flag("all") || !batch.flag("yes") {
		t.Fatal(batch)
	}
}

// Ports test_delete_snapshot_parser_accepts_confirmation_and_prune.
func TestDeleteSnapshotParserAcceptsConfirmationAndPrune(t *testing.T) {
	a := mustParse(t, "delete-snapshot", "demo", "01234567", "--prune", "--yes")
	if a.one("service") != "demo" || a.one("snapshot") != "01234567" || !a.flag("prune") || !a.flag("yes") {
		t.Fatal(a)
	}
}

// Ports test_status_parser_accepts_new_flags (test_alerting.py).
func TestStatusParserAcceptsNewFlags(t *testing.T) {
	a := mustParse(t, "status", "--notify", "--max-age", "36h")
	if !a.flag("notify") || a.value("max-age", "") != "36h" {
		t.Fatal(a)
	}
}

// Ports test_non_root_subcommand_is_rejected_before_loading_config.
func TestNonRootSubcommandIsRejectedBeforeLoadingConfig(t *testing.T) {
	patch(t, &geteuid, func() int { return 1000 })
	patch(t, &cfg, mustNotCall[types.GlobalConfig](t, "cfg"))
	patch(t, &lockFile, mustNotCall[string](t, "config_lock_file"))
	_, errOut := capture(t)
	if code := Main([]string{"list"}); code != 1 || !strings.HasPrefix(errOut.String(), "ERROR: ") {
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

// Ports test_main_reloads_config_if_lock_file_changes_before_acquisition.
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
	patchCommand(t, "list", func(c types.GlobalConfig, _ *args) error { got = append(got, c); return nil })
	if code := Main([]string{"list"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !reflect.DeepEqual(tracking.paths, []string{"/run/old.lock", "/run/current.lock"}) || loads != 2 {
		t.Fatalf("paths %q, loads %d", tracking.paths, loads)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], current) {
		t.Fatal(got)
	}
}

// Ports test_no_wait_does_not_block_while_loading_consistent_config.
func TestNoWaitDoesNotBlockWhileLoadingConsistentConfig(t *testing.T) {
	patch(t, &geteuid, func() int { return 0 })
	patch(t, &lockFile, func() (string, error) { return "/run/current.lock", nil })
	patch(t, &cfg, mustNotCall[types.GlobalConfig](t, "cfg"))
	tracking := &trackingLock{busy: true}
	tracking.install(t)
	patchCommand(t, "check", func(types.GlobalConfig, *args) error { t.Error("command called"); return nil })
	out, _ := capture(t)
	if code := Main([]string{"check", "--no-wait"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !reflect.DeepEqual(tracking.opts, []lock.Options{{NonBlocking: true}}) || !strings.HasPrefix(out.String(), "SKIP: ") {
		t.Fatalf("%v %q", tracking.opts, out.String())
	}
}

// Ports test_cli_run_due_retries_before_skip and
// test_other_nonblocking_commands_do_not_retry (test_stalled_lock.py). The
// retry loop itself (three sleeps of LOCK_RETRY_SECONDS) is tested in
// package lock; here the CLI must ask for it only for run-due.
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
		{[]string{"check", "--no-wait"}, lock.Options{NonBlocking: true}, 0, "SKIP", ""},
		{[]string{"maintenance", "--no-wait"}, lock.Options{NonBlocking: true}, 0, "SKIP", ""},
		{[]string{"unlock"}, lock.Options{NonBlocking: true}, 1, "", "ERROR: another backupctl process is running"},
		{[]string{"backup"}, lock.Options{}, 1, "", "ERROR: another backupctl process is running"},
		{[]string{"maintenance"}, lock.Options{}, 0, "SKIP", ""},
	} {
		tracking := &trackingLock{busy: true}
		tracking.install(t)
		patchCommand(t, tc.argv[0], func(types.GlobalConfig, *args) error { t.Error("command called"); return nil })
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

// Ports test_notify_failure_bypasses_global_lock (test_alerting.py).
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

// Ports test_alert_is_logged_before_config_loading_fails (test_alerting.py).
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

// Ports test_alert_is_printed_once_through_the_cli (test_alerting.py) at
// the CLI seam: the real command is told the alert was printed.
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

// Ports test_status_never_enters_global_lock (test_stalled_lock.py) at the
// CLI seam; maintenance tests the command itself.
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
	patchCommand(t, "list", func(types.GlobalConfig, *args) error { return err })
	_, errOut := capture(t)
	return Main([]string{"list"}), errOut.String()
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
	if code, text := runLocked(t, errs.New(errs.KeyboardInterrupt, "")); code != 130 || !strings.Contains(text, "ERROR: interrupted by user") {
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
		case "docs", "inventory", "upgrade", "notify-failure", "status", "install", "uninstall", "config":
		default:
			if commands[c.name] == nil {
				t.Errorf("parser entry %q has no command", c.name)
			}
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
