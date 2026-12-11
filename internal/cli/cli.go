package cli

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/flier268/homelab-backup/internal/archive"
	"github.com/flier268/homelab-backup/internal/backup"
	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/configops"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/install"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/maintenance"
	"github.com/flier268/homelab-backup/internal/restore"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/treelist"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/upgrade"
	"github.com/flier268/homelab-backup/internal/web"
)

// Seams that tests replace.
var (
	geteuid  = os.Geteuid
	cfg      = config.Cfg
	lockFile = config.LockFile
	acquire  = lock.Acquire
	cmdUpg   = upgrade.CmdUpgrade
	// cmdInstall and cmdUninstall run the install and uninstall commands.
	cmdInstall   = install.Install
	cmdUninstall = install.Uninstall
	// listTree prints the editor's directory listing to stdout.
	listTree = func(root string) error { return treelist.Write(stdio.Out, root) }
	// notifyFailure and status bypass the global lock.
	cmdNotifyFailure = maintenance.CmdNotifyFailure
	cmdStatus        = maintenance.CmdStatus
	configOpsMain    = configops.Main
	configCommand    = configops.Command
	webCommand       = web.Command
)

// commandFunc runs one locked subcommand with the config loaded under the
// global lock.
type commandFunc func(types.GlobalConfig, *args) error

// commands maps the subcommands that run inside the lock loop.
var commands = map[string]commandFunc{
	"services": func(c types.GlobalConfig, _ *args) error { return maintenance.CmdList(c) },
	"validate": func(c types.GlobalConfig, _ *args) error {
		return backup.CmdValidate(c)
	},
	"repo init": func(c types.GlobalConfig, _ *args) error { return backup.CmdInit(c) },
	"repo test": func(c types.GlobalConfig, _ *args) error { return backup.CmdRepoTest(c) },
	"backup": func(c types.GlobalConfig, a *args) error {
		return backup.CmdBackup(c, backup.BackupArgs{Services: a.list("services"), AllowLowSpace: a.flag("allow-low-space")})
	},
	"run-due": func(c types.GlobalConfig, _ *args) error { return maintenance.CmdRunDue(c) },
	"snapshots": func(c types.GlobalConfig, a *args) error {
		return maintenance.CmdSnapshots(c, maintenance.SnapshotsArgs{Service: a.one("service"), FromHost: a.value("from-host", ""),
			MissingManifest: a.flag("missing-manifest")})
	},
	"snapshots delete": func(c types.GlobalConfig, a *args) error {
		return restore.CmdDeleteSnapshot(c, restore.DeleteSnapshotArgs{
			Service: a.one("service"), Snapshot: a.one("snapshot"), Prune: a.flag("prune"), Yes: a.flag("yes"),
		})
	},
	"restore": func(c types.GlobalConfig, a *args) error {
		return restore.CmdRestore(c, restore.RestoreArgs{
			Services: a.list("services"), All: a.flag("all"), Yes: a.flag("yes"),
			Apply: a.flag("apply"), Start: a.flag("start"),
			RestoreManifest: a.flag("restore-manifest"), KeepManifest: a.flag("keep-manifest"),
			AllowLowSpace: a.flag("allow-low-space"), Snapshot: a.value("snapshot", "latest"),
			FromHost: a.value("from-host", ""),
		})
	},
	"restore clean": func(c types.GlobalConfig, a *args) error {
		return restore.CmdCleanupRestores(c, restore.CleanupRestoresArgs{
			Targets: a.list("targets"), All: a.flag("all"), Yes: a.flag("yes"),
		})
	},
	"restore install-manifest": func(c types.GlobalConfig, a *args) error {
		return restore.CmdInstallManifest(c, restore.InstallManifestArgs{
			Service: a.one("service"), RestoreDir: a.one("restore_dir"), SHA256: a.value("sha256", ""), Yes: a.flag("yes"),
		})
	},
	"restore apply": func(c types.GlobalConfig, a *args) error {
		return restore.CmdApply(c, restore.ApplyArgs{
			Service: a.one("service"), RestoreDir: a.one("restore_dir"), Start: a.flag("start"), Yes: a.flag("yes"),
		})
	},
	"repo maintain": func(c types.GlobalConfig, a *args) error {
		return maintenance.CmdMaintenance(c, maintenance.MaintenanceArgs{NoWait: a.flag("no-wait"), DryRun: a.flag("dry-run")})
	},
	"repo check": func(c types.GlobalConfig, a *args) error {
		return maintenance.CmdCheck(c, maintenance.CheckArgs{NoWait: a.flag("no-wait")})
	},
	"repo unlock": func(c types.GlobalConfig, _ *args) error { return maintenance.CmdUnlock(c) },
	"notify test": func(c types.GlobalConfig, a *args) error {
		return maintenance.CmdNotifyTest(c, a.one("webhook"))
	},
}

// HandleInterrupt turns SIGINT into a UserInterrupt error: each signal
// is recorded (errs.Interrupt) and the blocking point in flight returns a
// UserInterrupt error, which unwinds through the deferred cleanups to
// Main, which prints "ERROR: interrupted by user" and returns 130. SIGTERM
// keeps its default action (immediate death).
func HandleInterrupt() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt)
	go func() {
		for range ch {
			errs.Interrupt()
		}
	}()
}

// interruptOnTermination makes SIGHUP and SIGTERM interrupt the command
// like SIGINT, for the commands that must roll back or remove plaintext
// when those signals arrive (install, uninstall, config): the blocking point in flight returns a UserInterrupt and
// the deferred cleanups run. Tests replace it.
var interruptOnTermination = func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGTERM)
	go func() {
		for range ch {
			errs.Interrupt()
		}
	}()
}

// The install help says whether this build carries the web app, so a
// release build can be checked (CI greps for "This build embeds the web UI.").
func init() {
	c := findCommand("install")
	if _, built := web.WebApp(); built {
		c.description += " This build embeds the web UI."
	} else {
		c.description += " This build does not embed the web UI; `backupctl web serve` will show a placeholder page."
	}
}

// ManagesReleases reports whether argv (without the program name) is
// "install" or "uninstall", which must run without the release lease that
// cmd/backupctl otherwise takes (internal/launcher).
func ManagesReleases(argv []string) bool {
	return len(argv) > 0 && (argv[0] == "install" || argv[0] == "uninstall")
}

// Main runs backupctl with argv (without the program name) and returns the
// process exit status.
func Main(argv []string) int {
	argv, warning := Replacement(argv)
	if warning != "" {
		fmt.Fprintln(stdio.Err, warning)
	}
	if len(argv) > 0 && argv[0] == "config-ops" {
		// Hidden: the steps of "config export" that run as the output
		// user (runuser ... backupctl config-ops ...). No root check, no
		// global lock.
		return exitStatus(undelivered(configOpsMain(argv[1:])), false)
	}
	if len(argv) > 0 && argv[0] == "config" {
		// "config export|import" parse their own options, check root themselves and take the global
		// operation locks named by the configs they read and write.
		interruptOnTermination()
		return exitStatus(undelivered(configCommand(argv[1:])), true)
	}
	if len(argv) > 0 && argv[0] == "web" {
		// "web serve|passwd|2fa|url" parse their own options and check root
		// themselves; serve runs for days and must not hold the global lock.
		return exitStatus(undelivered(webCommand(argv[1:])), false)
	}
	a, err := parse(argv)
	if err != nil {
		return exitStatus(undelivered(err), false)
	}
	return exitStatus(undelivered(dispatch(a)), true)
}

// undelivered returns a SIGINT that no blocking point took (it arrived
// during Go-only work after the last one) in place of err, so the signal
// still ends the run.
func undelivered(err error) error {
	if interrupt := errs.TakeInterrupt(); interrupt != nil {
		return interrupt
	}
	return err
}

func dispatch(a *args) error {
	switch a.cmd {
	case "archive create":
		return archive.Create(a.list("path"), a.value("output", ""))
	case "archive extract":
		return archive.Extract(a.one("archive"), a.value("to", ""))
	case "archive list":
		return archive.List(a.one("archive"))
	}
	if a.cmd == "inventory" {
		// Reads only names and lstat metadata, so it works for whoever
		// runs it in the service directory: no root, no config and no
		// global lock.
		root := a.one("path")
		if root == "" {
			root = "."
		}
		if err := listTree(root); err != nil {
			return errs.Die(fmt.Sprintf("inventory: %v", err))
		}
		return nil
	}
	if geteuid() != 0 {
		fmt.Fprintln(stdio.Err, "ERROR: backupctl must run as root")
		return errs.Exit(1)
	}
	switch a.cmd {
	case "install", "uninstall":
		// Only the optional engine setting is needed. install.lock serialises
		// them, and cmd/backupctl pins no release for them.
		interruptOnTermination()
		dockerCommand, err := config.InstallDockerCommand()
		if err != nil {
			fmt.Fprintf(stdio.Err, "WARNING: could not read docker_command; using docker: %v\n", err)
		}
		previous := runner.DockerCommand()
		runner.SetDockerCommand(dockerCommand)
		defer runner.SetDockerCommand(previous)
		if a.cmd == "install" {
			return cmdInstall()
		}
		return cmdUninstall(a.flag("purge"))
	case "upgrade":
		// Needs neither the config nor the backup lock; the release's
		// installer coordinates with running releases itself.
		return cmdUpg()
	case "notify-failure":
		// Log first so the journal shows the failure even when the config
		// cannot be loaded. Must not wait behind the global lock.
		unit := a.one("unit")
		maintenance.PrintUnitFailureAlert(unit)
		c, err := cfg()
		if err != nil {
			return err
		}
		return cmdNotifyFailure(c, maintenance.NotifyFailureArgs{Unit: unit, AlertPrinted: true})
	case "status":
		// Reads only state files; must still alert while a backup or check
		// holds (or is stuck holding) the global lock.
		c, err := cfg()
		if err != nil {
			return err
		}
		return cmdStatus(c, maintenance.StatusArgs{MaxAge: a.value("max-age", ""), Notify: a.flag("notify")})
	}
	command := commands[a.cmd]
	if !needsGlobalLock(a.cmd) {
		c, err := cfg()
		if err != nil {
			return err
		}
		dockerCommand, _ := c["docker_command"].(string)
		previous := runner.DockerCommand()
		runner.SetDockerCommand(dockerCommand)
		defer runner.SetDockerCommand(previous)
		return command(c, a)
	}
	opts := lock.Options{NonBlocking: nonblockingRequested(a), Retries: lockRetries(a)}
	for {
		selected, err := lockFile()
		if err != nil {
			return err
		}
		done, err := func() (bool, error) {
			l, err := acquire(selected, opts)
			if errors.Is(err, lock.ErrBusy) {
				return true, reportUnavailableLock(a.cmd)
			}
			if err != nil {
				return true, err
			}
			defer l.Release()
			c, err := cfg()
			if err != nil {
				return true, err
			}
			current, _ := c["lock_file"].(string)
			if absPath(current) != absPath(selected) {
				return false, nil
			}
			dockerCommand, _ := c["docker_command"].(string)
			previous := runner.DockerCommand()
			runner.SetDockerCommand(dockerCommand)
			defer runner.SetDockerCommand(previous)
			return true, command(c, a)
		}()
		if done {
			return err
		}
	}
}

func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return filepath.Clean(p)
}

// needsGlobalLock reports whether cmd serialises on the global lock.
// Read-only commands (services, validate, repo test) must run even when
// another backup, check, or maintenance process holds the lock.
func needsGlobalLock(cmd string) bool {
	switch cmd {
	case "services", "validate", "repo test", "notify test":
		return false
	}
	return true
}

// nonblockingRequested reports whether the command must not wait for the
// global lock.
func nonblockingRequested(a *args) bool {
	switch a.cmd {
	case "run-due", "repo unlock":
		return true
	case "repo maintain", "repo check":
		return a.flag("no-wait")
	}
	return false
}

// lockRetries returns how often to retry the lock: a timer-driven run-due that collides with
// a just-finishing run would otherwise skip a whole interval.
func lockRetries(a *args) int {
	if a.cmd == "run-due" {
		return lock.RunDueLockRetries
	}
	return 0
}

// reportUnavailableLock reports that the global lock could not be taken: a
// SKIP line for the timer-driven commands, an error for the others.
func reportUnavailableLock(cmd string) error {
	switch cmd {
	case "run-due":
		fmt.Fprintln(stdio.Out, "SKIP: another backup or maintenance process is still running")
	case "repo maintain", "repo check":
		fmt.Fprintln(stdio.Out, "SKIP: backup or maintenance is still running")
	default:
		fmt.Fprintln(stdio.Err, "ERROR: another backupctl process is running")
		return errs.Exit(1)
	}
	return nil
}

// exitStatus maps the error of a run to the process exit status and prints
// it. full is false for parse errors and config-ops, which skip the
// upgrade ERROR lines, the command-failure report and the debug hint.
func exitStatus(err error, full bool) int {
	if err == nil {
		return 0
	}
	var exit *errs.ExitError
	if errors.As(err, &exit) && errs.Is(err, errs.ExitRequest) {
		if exit.Message != "" {
			fmt.Fprintln(stdio.Err, exit.Message)
		}
		return exit.Code
	}
	if full && (errs.Is(err, upgrade.UpgradeFailed)) {
		fmt.Fprintf(stdio.Err, "ERROR: %s\n", err)
		return 1
	}
	if ce, ok := runner.AsCommandError(err); ok && full {
		if !ce.Reported {
			runner.PrintCommandFailure(ce, "")
		}
		if ce.ReturnCode != 0 {
			return ce.ReturnCode
		}
		return 1
	}
	if errs.Is(err, errs.UserInterrupt) {
		fmt.Fprintln(stdio.Err, "\nERROR: interrupted by user")
		return 130
	}
	fmt.Fprintf(stdio.Err, "ERROR: %s\n", err.Error()+errs.Suggestion(err))
	if full {
		fmt.Fprintln(stdio.Err, "Run with BACKUPCTL_DEBUG=1 to display the error kind, cause chain and notes.")
	}
	if os.Getenv("BACKUPCTL_DEBUG") == "1" {
		fmt.Fprintf(stdio.Err, "  kind: %s\n", errs.KindOf(err).Name())
		for e := errors.Unwrap(err); e != nil; e = errors.Unwrap(e) {
			fmt.Fprintf(stdio.Err, "  caused by: %v\n", e)
		}
		for _, note := range errs.Notes(err) {
			fmt.Fprintf(stdio.Err, "  note: %s\n", note)
		}
	}
	return 1
}
