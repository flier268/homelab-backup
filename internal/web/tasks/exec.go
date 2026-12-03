package tasks

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// Exec is "backupctl web task-exec ID": it runs the task's command with
// exe (this backupctl), records state.json and result.json, and returns
// the command's exit status. out is the task's output log (stdout).
//
// Cancelling sends SIGINT to the whole unit (systemd) or process group
// (child), as Ctrl-C does in a terminal, so backupctl and its restic each
// get exactly one. Exec therefore catches SIGINT without forwarding it (a
// second SIGINT would interrupt backupctl's cleanup). SIGTERM, which only
// reaches Exec when someone signals it alone, is passed on.
func Exec(store *Store, id, exe string, out io.Writer) int {
	spec, err := store.Spec(id)
	if err != nil {
		fmt.Fprintf(out, "ERROR: task %s: %v\n", id, err)
		return 1
	}
	signals := make(chan os.Signal, 4)
	signal.Reset(os.Interrupt)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	argv := Argv(spec)
	now := store.Now()
	if err := store.WriteState(id, State{PID: os.Getpid(), StartedAt: now}); err != nil {
		fmt.Fprintf(out, "ERROR: task %s: %v\n", id, err)
		return 1
	}
	fmt.Fprintf(out, "$ backupctl %s\n", strings.Join(argv, " "))
	cmd := exec.Command(exe, argv...)
	cmd.Stdout, cmd.Stderr = out, out
	code := 0
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(out, "ERROR: cannot start backupctl: %v\n", err)
		code = 1
	} else {
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
	wait:
		for {
			select {
			case sig := <-signals:
				if sig == syscall.SIGTERM {
					_ = cmd.Process.Signal(syscall.SIGTERM)
				}
			case err := <-done:
				code = exitCode(cmd, err)
				break wait
			}
		}
	}
	finished := store.Now()
	fmt.Fprintf(out, "\n[exit status %d after %s]\n", code, finished.Sub(now).Round(time.Second))
	if err := store.WriteResult(id, Result{ExitCode: code, FinishedAt: finished}); err != nil {
		fmt.Fprintf(out, "ERROR: task %s: cannot record the result: %v\n", id, err)
	}
	return code
}

// exitCode reports a signal the way a shell does (128+N).
func exitCode(cmd *exec.Cmd, err error) int {
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return 1
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return cmd.ProcessState.ExitCode()
}
