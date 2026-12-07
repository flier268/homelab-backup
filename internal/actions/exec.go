package actions

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/identity"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/shlex"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// Test seams: the credential lookup, the process start, the kill grace
// period and the wait after an interrupt.
var (
	subprocessIdentity = identity.SubprocessIdentity
	startProcess       = (*exec.Cmd).Start
	killGrace          = 2 * time.Second
	// sigintWait is how long an interrupted wait gives the action to exit.
	sigintWait = 250 * time.Millisecond
)

var bashArgv = []string{"/bin/bash", "-euo", "pipefail", "-c"}

// runOneAction runs one action in phase of operation, echoing its output
// and returning its failure.
func runOneAction(action map[string]any, m types.ServiceManifest, operation, phase string, extraEnv map[string]string) error {
	name := text(action["name"])
	script, isScript := action["script"]
	isScript = isScript && script != nil
	var argv []string
	if isScript {
		argv = append(append([]string(nil), bashArgv...), text(script))
	} else {
		argv = append([]string(nil), stringList(action["command"])...)
		if len(argv) == 0 {
			return errs.Invalidf("action %s has no command", errs.Quote(name))
		}
	}
	timeout, err := integer(action["timeout"], 30)
	if err != nil {
		return err
	}
	user, err := identity.ActionUser(action)
	if err != nil {
		return err
	}
	record, err := identity.AccountFor(user)
	if err != nil {
		return err
	}
	env, err := identity.FixedEnvironment(user)
	if err != nil {
		return err
	}
	env = setEnv(env, "BACKUPCTL_OPERATION", operation)
	env = setEnv(env, "BACKUPCTL_ACTION_PHASE", phase)
	env = setEnv(env, "BACKUPCTL_SERVICE", text(m["service"]))
	if docker := runner.DockerCommand(); docker != "docker" {
		env = setEnv(env, "BACKUPCTL_DOCKER_COMMAND", docker)
	}
	for _, key := range slices.Sorted(maps.Keys(extraEnv)) {
		env = setEnv(env, key, extraEnv[key])
	}
	executable, err := ActionExecutable(argv, user)
	if err != nil {
		return err
	}
	if executable == "" {
		return errs.Failedf("action %s executable was not found: %s", errs.Quote(name), argv[0])
	}
	argv[0] = executable
	display := argv
	shown := shlex.Join(argv)
	if isScript {
		display = append(append([]string(nil), bashArgv...), "<inline script>")
		shown = "/bin/bash -euo pipefail -c <inline script>"
	}
	fmt.Fprintf(stdio.Out, "+ [%s.%s %s as %d:%d] %s\n", operation, phase, errs.Quote(name), record.UID, record.GID, shown)

	credential, err := subprocessIdentity(user)
	if err != nil {
		return err
	}
	dir := text(m["_dir"])
	out, err := spawn(argv, dir, env, credential, time.Duration(timeout)*time.Second)
	if err != nil {
		return err
	}
	if out.code != 0 && !out.timedOut {
		return &runner.CommandError{Cmd: display, ReturnCode: out.code, Cwd: dir, Stdout: out.stdout, Stderr: out.stderr}
	}
	if out.stdout != "" {
		fmt.Fprint(stdio.Out, out.stdout)
	}
	if out.stderr != "" {
		fmt.Fprint(stdio.Err, out.stderr)
	}
	if out.timedOut {
		return &ActionTimeoutError{Name: name, Timeout: timeout}
	}
	return nil
}

type outcome struct {
	stdout, stderr string
	code           int
	timedOut       bool
}

// spawn starts argv in its own session with stdout and stderr captured and
// waits for it, up to timeout. The wait covers the child's exit and
// EOF on both pipes, so a grandchild still holding them keeps the action
// running. On timeout the process group gets SIGTERM, then SIGKILL after
// killGrace, and spawn waits for the output to be complete.
func spawn(argv []string, dir string, env []string, credential *syscall.Credential, timeout time.Duration) (outcome, error) {
	var stdout, stderr bytes.Buffer
	cmd := &exec.Cmd{
		Path:        argv[0],
		Args:        argv,
		Dir:         dir,
		Env:         env,
		Stdin:       os.Stdin,
		Stdout:      &stdout,
		Stderr:      &stderr,
		SysProcAttr: &syscall.SysProcAttr{Setsid: true, Credential: credential},
	}
	if err := errs.TakeInterrupt(); err != nil {
		return outcome{}, err
	}
	if err := startProcess(cmd); err != nil {
		return outcome{}, errs.FromOS(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait() // the exit status is read from ProcessState
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var out outcome
	select {
	case <-done:
	case <-timer.C:
		out.timedOut = true
		if err := killGroup(cmd.Process.Pid, syscall.SIGTERM); err != nil {
			return out, err
		}
		select {
		case <-done:
		case <-time.After(killGrace):
			if err := killGroup(cmd.Process.Pid, syscall.SIGKILL); err != nil {
				return out, err
			}
			<-done
		case <-errs.Interrupted():
			return out, interrupted(done)
		}
	case <-errs.Interrupted():
		return out, interrupted(done)
	}
	if err := errs.TakeInterrupt(); err != nil {
		return out, err
	}
	out.stdout = universalNewlines(stdout.String())
	out.stderr = universalNewlines(stderr.String())
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		out.code = -int(ws.Signal())
	} else {
		out.code = cmd.ProcessState.ExitCode()
	}
	return out, nil
}

// interrupted handles an interrupt while waiting for an action: the
// action runs in its own session, so the terminal's SIGINT did not reach
// it. It waits sigintWait for the action to exit and returns the interrupt;
// nothing kills the process group and no output is echoed, so the action
// keeps running on its own.
func interrupted(done <-chan struct{}) error {
	select {
	case <-done:
	case <-time.After(sigintWait):
	}
	return errs.TakeInterrupt()
}

// killGroup signals a process group, ignoring a group that is already gone.
func killGroup(pgid int, signal syscall.Signal) error {
	if err := syscall.Kill(-pgid, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		return errs.FromOS(err)
	}
	return nil
}

// ActionExecutable returns the trusted path to run for
// command[0], or "" when there is none. A name without a slash is looked up
// on the fixed PATH; a relative path is refused. For root the file must
// pass validateRootExecutable (/bin/bash is first resolved to its
// canonical path, for merged-/usr systems); for other users it must be a
// regular file that is not a symlink.
func ActionExecutable(command []string, runAs any) (string, error) {
	executable := command[0]
	var candidate string
	if strings.Contains(executable, "/") {
		if !strings.HasPrefix(executable, "/") {
			return "", nil
		}
		candidate = cleanPath(executable)
	} else {
		if _, err := identity.AccountFor(runAs); err != nil {
			return "", err
		}
		candidate = which(executable, identity.FixedPATH)
		if candidate == "" {
			return "", nil
		}
		candidate = cleanPath(candidate)
	}
	record, err := identity.AccountFor(runAs)
	if err != nil {
		return "", err
	}
	if record.UID == 0 {
		if candidate == "/bin/bash" {
			resolved, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				return "", nil
			}
			candidate = resolved
		}
		return validateRootExecutable(candidate)
	}
	if info, err := os.Stat(candidate); err != nil || !info.Mode().IsRegular() {
		return "", nil
	}
	if info, err := os.Lstat(candidate); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return "", nil
	}
	return candidate, nil
}

// validateRootExecutable checks that candidate and
// every parent directory up to / are root-owned, not symlinks and not
// writable by group or others. A missing candidate is "", other lstat
// errors are returned.
func validateRootExecutable(candidate string) (string, error) {
	info, err := os.Lstat(candidate)
	if errors.Is(err, syscall.ENOENT) {
		return "", nil
	}
	if err != nil {
		return "", errs.FromOS(err)
	}
	if !info.Mode().IsRegular() || !rootOwnedNotWritable(info) {
		return "", nil
	}
	for current := parent(candidate); ; current = parent(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return "", errs.FromOS(err)
		}
		if !info.IsDir() || !rootOwnedNotWritable(info) {
			return "", nil
		}
		if current == parent(current) {
			return candidate, nil
		}
	}
}

func rootOwnedNotWritable(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0 && st.Mode&0o022 == 0
}

// which finds an executable file called name (no slash) in pathList.
func which(name, pathList string) string {
	for _, dir := range filepath.SplitList(pathList) {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && syscall.Access(candidate, 1) == nil {
			return candidate
		}
	}
	return ""
}

// cleanPath normalises p lexically: empty and "." components and a
// trailing slash are dropped, ".." is kept, and exactly two leading
// slashes stay as they are.
func cleanPath(p string) string {
	root := ""
	if strings.HasPrefix(p, "/") {
		root = "/"
		if strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "///") {
			root = "//"
		}
	}
	var parts []string
	for _, part := range strings.Split(p, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return root + strings.Join(parts, "/")
}

// parent is the lexical parent directory of a cleanPath result.
func parent(p string) string {
	i := strings.LastIndex(p, "/")
	switch {
	case i < 0:
		return "."
	case strings.TrimRight(p[:i+1], "/") == "":
		return p[:i+1]
	}
	return p[:i]
}

// setEnv sets one key of env: an existing key keeps its position.
func setEnv(env []string, key, value string) []string {
	for i, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			env[i] = key + "=" + value
			return env
		}
	}
	return append(env, key+"="+value)
}

func universalNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}
