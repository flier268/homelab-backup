package actions

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/types"
)

// Tests with real child processes: timeouts, process groups, environment,
// working directory and exit codes.

func realManifest(t *testing.T) types.ServiceManifest {
	return types.ServiceManifest{"service": "demo", "_dir": t.TempDir()}
}

func scriptAction(t *testing.T, script string, timeout int) map[string]any {
	return map[string]any{"name": "act", "script": script, "timeout": timeout, "run_as": currentUser(t).Username}
}

// gone reports whether pid has exited (a zombie waiting for its reaper
// counts as gone).
func gone(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	return len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X")
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !gone(pid) {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("process %d is still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func shortGrace(t *testing.T) {
	previous := killGrace
	killGrace = 300 * time.Millisecond
	t.Cleanup(func() { killGrace = previous })
}

// Port of test_timeout_terminates_the_process_group: the grandchild does
// not hold the output pipes, so only a kill of the whole group stops it.
func TestTimeoutTerminatesTheProcessGroup(t *testing.T) {
	out, errOut := captureOutput(t)
	m := realManifest(t)
	script := `echo started; echo warn >&2; sleep 60 >/dev/null 2>&1 & echo $! > grandchild.pid; sleep 60`
	start := time.Now()
	err := runOneAction(scriptAction(t, script, 1), m, "backup", "before", nil)
	var timeout *ActionTimeoutError
	if !errs.Is(err, ActionTimeoutErrorKind) || err.Error() != "action 'act' timed out after 1 seconds" {
		t.Fatal(err)
	}
	if timeout, _ = err.(*ActionTimeoutError); timeout.Timeout != 1 {
		t.Fatal(timeout)
	}
	if elapsed := time.Since(start); elapsed > 2500*time.Millisecond {
		t.Fatalf("SIGTERM should have ended the action, took %v", elapsed)
	}
	waitGone(t, readPID(t, filepath.Join(text(m["_dir"]), "grandchild.pid")))
	// Output collected before the timeout is echoed.
	if !strings.HasSuffix(out.String(), "\nstarted\n") || errOut.String() != "warn\n" {
		t.Fatalf("%q %q", out.String(), errOut.String())
	}
}

func TestTimeoutKillsGroupThatIgnoresSIGTERM(t *testing.T) {
	shortGrace(t)
	captureOutput(t)
	m := realManifest(t)
	script := `trap '' TERM; sleep 60 >/dev/null 2>&1 & echo $! > grandchild.pid; while :; do sleep 0.1; done`
	start := time.Now()
	err := runOneAction(scriptAction(t, script, 1), m, "backup", "before", nil)
	if !errs.Is(err, ActionTimeoutErrorKind) {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 1300*time.Millisecond {
		t.Fatalf("SIGKILL came before the grace period: %v", elapsed)
	}
	waitGone(t, readPID(t, filepath.Join(text(m["_dir"]), "grandchild.pid")))
}

// communicate() waits for EOF on the pipes, so a grandchild still holding
// them keeps the action running until the timeout kills the group.
func TestGrandchildHoldingOutputRunsIntoTimeout(t *testing.T) {
	captureOutput(t)
	m := realManifest(t)
	err := runOneAction(scriptAction(t, `sleep 60 & echo $! > grandchild.pid`, 1), m, "backup", "before", nil)
	if !errs.Is(err, ActionTimeoutErrorKind) {
		t.Fatal(err)
	}
	waitGone(t, readPID(t, filepath.Join(text(m["_dir"]), "grandchild.pid")))
}

func TestActionRunsInItsOwnSession(t *testing.T) {
	out, _ := captureOutput(t)
	script := `read -r pid comm state ppid pgrp sid rest < /proc/$$/stat; echo "ids $pid $pgrp $sid"`
	if err := runOneAction(scriptAction(t, script, 5), realManifest(t), "backup", "before", nil); err != nil {
		t.Fatal(err)
	}
	line := out.String()[strings.Index(out.String(), "ids "):]
	f := strings.Fields(line)
	if len(f) != 4 || f[1] != f[2] || f[1] != f[3] || f[1] == strconv.Itoa(os.Getpid()) {
		t.Fatal(line)
	}
}

func TestActionEnvironmentAndWorkingDirectory(t *testing.T) {
	out, errOut := captureOutput(t)
	m := realManifest(t)
	u := currentUser(t)
	action := map[string]any{"name": "env", "command": []any{"env"}, "run_as": u.Username}
	extra := map[string]string{"BACKUPCTL_RESTORE_ROOT": "/restore", "BACKUPCTL_SERVICE": "override"}
	if err := runOneAction(action, m, "restore", "on_failure", extra); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if want := "+ [restore.on_failure 'env' as " + u.Uid + ":" + u.Gid + "] /usr/bin/env"; lines[0] != want {
		t.Fatalf("%q, want %q", lines[0], want)
	}
	want := []string{
		"HOME=" + u.HomeDir, "LANG=C.UTF-8", "LC_ALL=C.UTF-8",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"BACKUPCTL_OPERATION=restore", "BACKUPCTL_ACTION_PHASE=on_failure", "BACKUPCTL_SERVICE=override",
		"BACKUPCTL_RESTORE_ROOT=/restore",
	}
	if !reflect.DeepEqual(lines[1:], want) || errOut.Len() != 0 {
		t.Fatal(lines[1:], errOut.String())
	}

	out.Reset()
	action = map[string]any{"name": "pwd", "command": []any{"pwd"}, "run_as": u.Username}
	if err := runOneAction(action, m, "backup", "before", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.String(), "\n"+text(m["_dir"])+"\n") {
		t.Fatal(out.String())
	}
}

func TestExitStatusAndSignals(t *testing.T) {
	captureOutput(t)
	for script, code := range map[string]int{"exit 3": 3, "kill -TERM $$": -15} {
		err := runOneAction(scriptAction(t, script, 5), realManifest(t), "backup", "before", nil)
		ce, ok := runner.AsCommandError(err)
		if !ok || ce.ReturnCode != code {
			t.Fatal(script, err)
		}
	}
}

func TestStartFailureIsOSError(t *testing.T) {
	captureOutput(t)
	m := types.ServiceManifest{"service": "demo", "_dir": filepath.Join(t.TempDir(), "missing")}
	err := runOneAction(scriptAction(t, "true", 5), m, "backup", "before", nil)
	if !errs.Is(err, errs.FileNotFoundError) {
		t.Fatal(err)
	}
}

// Unprivileged, a credential with an empty group list fails in setgroups
// (EPERM) even for our own uid and gid, while NoSetGroups succeeds: this
// shows the child really calls setgroups before exec.
func TestCredentialClearsSupplementaryGroups(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs an unprivileged user")
	}
	captureOutput(t)
	uid, gid := uint32(os.Getuid()), uint32(os.Getgid())
	fakeIdentity(t, &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}})
	err := runOneAction(scriptAction(t, "true", 5), realManifest(t), "backup", "before", nil)
	if !errs.Is(err, errs.PermissionError) {
		t.Fatal(err)
	}
	fakeIdentity(t, &syscall.Credential{Uid: uid, Gid: gid, NoSetGroups: true})
	if err := runOneAction(scriptAction(t, "true", 5), realManifest(t), "backup", "before", nil); err != nil {
		t.Fatal(err)
	}
}
