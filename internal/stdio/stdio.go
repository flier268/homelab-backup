// Package stdio holds the writers that stand in for Python's sys.stdout and
// sys.stderr. Every line the Go port prints on behalf of backupctl (the
// "+ cmd" echo, ALERT:/SKIP:/WARNING:/ERROR: lines, failure reports) goes to
// Out or Err, never directly to os.Stdout or os.Stderr, so tests can capture
// it the way Python tests use contextlib.redirect_stdout/redirect_stderr.
//
// Child processes that inherit the streams (runner.Run without capture) get
// the real os.Stdout/os.Stderr file descriptors, exactly like Python, where
// redirect_stdout does not affect subprocesses either.
//
// Tests that call Swap change process-wide state and must not use
// t.Parallel.
//
// Allowed internal imports: none.
package stdio

import (
	"io"
	"os"
)

var (
	// Out replaces sys.stdout.
	Out io.Writer = os.Stdout
	// Err replaces sys.stderr.
	Err io.Writer = os.Stderr
)

// Swap installs out and errw as Out and Err and returns a function that
// restores the previous writers. A nil argument leaves that writer alone.
//
//	var out, errOut bytes.Buffer
//	t.Cleanup(stdio.Swap(&out, &errOut))
func Swap(out, errw io.Writer) (restore func()) {
	prevOut, prevErr := Out, Err
	if out != nil {
		Out = out
	}
	if errw != nil {
		Err = errw
	}
	return func() { Out, Err = prevOut, prevErr }
}
