package tasks

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
)

// Executor starts "backupctl web task-exec ID" and cancels it.
type Executor interface {
	// Name is "systemd" or "child".
	Name() string
	// Launch starts task id; its output goes to logPath.
	Launch(id, logPath string) error
	// Cancel sends SIGINT to the task's processes. pid is task-exec's
	// PID from state.json (0 when it has not started).
	Cancel(id string, pid int) error
	// SurvivesRestart reports whether tasks keep running when the web
	// server restarts.
	SurvivesRestart() bool
}

// UnitName is the transient unit of task id.
func UnitName(id string) string { return "homelab-backup-task-" + id + ".service" }

// Systemd runs each task as a transient systemd unit. KillSignal=SIGINT
// makes "systemctl stop" behave like Ctrl-C, so the CLI cleans up; the
// unit is collected after it ends (--collect), whatever its result.
type Systemd struct {
	Exe string
	Run runner.Func
}

func (Systemd) Name() string          { return "systemd" }
func (Systemd) SurvivesRestart() bool { return true }

// Launch runs systemd-run; it returns once the unit has started.
func (e Systemd) Launch(id, logPath string) error {
	argv := []string{
		"systemd-run", "--unit=" + UnitName(id), "--collect", "--quiet",
		"--description=homelab-backup web task " + id,
		"--property=KillSignal=SIGINT",
		"--property=TimeoutStopSec=10min",
		"--property=StandardInput=null",
		"--property=StandardOutput=append:" + logPath,
		"--property=StandardError=append:" + logPath,
		e.Exe, "web", "task-exec", id,
	}
	res, err := e.Run(argv, runner.Options{Capture: true, NoCheck: true, Quiet: true, Timeout: 30 * time.Second})
	if err != nil {
		return err
	}
	if res.ReturnCode != 0 {
		return errs.Failedf("systemd-run failed (exit %d): %s", res.ReturnCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// Cancel signals the unit's whole cgroup (systemctl kill's default).
func (e Systemd) Cancel(id string, _ int) error {
	res, err := e.Run([]string{"systemctl", "kill", "--signal=SIGINT", UnitName(id)},
		runner.Options{Capture: true, NoCheck: true, Quiet: true, Timeout: 30 * time.Second})
	if err != nil {
		return err
	}
	if res.ReturnCode != 0 {
		return errs.Failedf("systemctl kill failed (exit %d): %s", res.ReturnCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// Child runs each task as a child process group of the web server: for
// development and hosts without systemd. Restarting the server ends the
// tasks (they show as lost).
type Child struct{ Exe string }

func (Child) Name() string          { return "child" }
func (Child) SurvivesRestart() bool { return false }

// Launch starts the child and reaps it in the background.
func (e Child) Launch(id, logPath string) error {
	out, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return errs.FromOS(err)
	}
	defer out.Close()
	cmd := exec.Command(e.Exe, "web", "task-exec", id)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return errs.FromOS(err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// Cancel signals task-exec's process group (it and the backupctl child).
func (Child) Cancel(_ string, pid int) error {
	if pid <= 1 {
		return errs.Invalidf("the task has not started yet")
	}
	return errs.FromOS(syscall.Kill(-pid, syscall.SIGINT))
}

// SystemdAvailable reports whether this host runs systemd with
// systemd-run on PATH.
// MinSystemd is the oldest systemd the systemd executor supports: it
// needs StandardOutput=append: (systemd 240).
const MinSystemd = 240

// SystemdVersion returns the major version "systemctl --version" prints
// ("systemd 252 (252.22-1~deb12u1)").
func SystemdVersion(run runner.Func) (int, error) {
	res, err := run([]string{"systemctl", "--version"}, runner.Options{Capture: true, Quiet: true, Timeout: 10 * time.Second})
	if err != nil {
		return 0, err
	}
	return parseSystemdVersion(res.Stdout)
}

func parseSystemdVersion(out string) (int, error) {
	first, _, _ := strings.Cut(out, "\n")
	fields := strings.Fields(first)
	if len(fields) < 2 || fields[0] != "systemd" {
		return 0, errs.Failedf("unexpected systemctl --version output: %q", first)
	}
	digits := fields[1]
	if i := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		digits = digits[:i]
	}
	v, err := strconv.Atoi(digits)
	if err != nil {
		return 0, errs.Failedf("unexpected systemctl --version output: %q", first)
	}
	return v, nil
}

func SystemdAvailable() bool {
	if info, err := os.Stat("/run/systemd/system"); err != nil || !info.IsDir() {
		return false
	}
	_, err := exec.LookPath("systemd-run")
	return err == nil
}
