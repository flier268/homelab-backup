// Package stdio holds the writers behind backupctl's standard output and
// standard error. Every line backupctl prints (the "+ cmd" echo,
// ALERT:/SKIP:/WARNING:/ERROR: lines, failure reports) goes to Out or Err,
// never directly to os.Stdout or os.Stderr, so tests can capture it by
// swapping the writers.
//
// Child processes that inherit the streams (runner.Run without capture) get
// the real os.Stdout/os.Stderr file descriptors; swapping Out or Err does
// not affect them.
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
	// Out is standard output.
	Out io.Writer = os.Stdout
	// Err is standard error.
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
