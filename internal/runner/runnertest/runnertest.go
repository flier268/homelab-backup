// Package runnertest provides the fake that replaces a package's run
// variable in unit tests, the Go form of
// mock.patch.object(module, 'run').
//
//	fake := runnertest.Install(t, &run)
//	fake.Push(runner.Result{Stdout: "id\n"}, nil)
//	err := codeUnderTest()
//	if got := fake.Calls[0].Argv; ...
//
// Scripted responses are consumed in order (Python's side_effect list).
// When the script is empty, Handler is called if set (side_effect
// function). Without a Handler, a call after the script ran out fails the
// test and returns an error, as an exhausted side_effect list raises in
// Python; if nothing was ever pushed, every call succeeds with an empty
// Result (plain return_value). The fake prints nothing and runs nothing.
//
// Allowed internal imports: errs, runner.
package runnertest

import (
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
)

// Call is one recorded invocation.
type Call struct {
	// Argv is the command as the code under test wrote it.
	Argv []string
	// ChildArgv is what a real child would receive after fd renumbering
	// (runner.ResolveArgv); nil if ResolveArgv rejected the call.
	ChildArgv []string
	Opts      runner.Options
}

type response struct {
	result runner.Result
	err    error
}

// Fake records calls and returns scripted results.
type Fake struct {
	Calls []Call
	// Handler, if set, answers calls once the script is exhausted.
	Handler runner.Func

	script []response
	pushed bool
	t      testing.TB
}

// Install replaces *target with a new Fake's Run for the duration of the
// test and returns the fake.
func Install(t testing.TB, target *runner.Func) *Fake {
	t.Helper()
	fake := &Fake{t: t}
	previous := *target
	*target = fake.Run
	t.Cleanup(func() { *target = previous })
	return fake
}

// Push appends a scripted response. Argv and ChildArgv of result are filled
// in from the call when left empty.
func (f *Fake) Push(result runner.Result, err error) *Fake {
	f.pushed = true
	f.script = append(f.script, response{result: result, err: err})
	return f
}

// Run implements runner.Func. Like the real Run, it rejects a
// /proc/self/fd path whose descriptor is missing from Options.PassFDs.
func (f *Fake) Run(argv []string, opts runner.Options) (runner.Result, error) {
	call := Call{Argv: append([]string(nil), argv...), Opts: opts}
	child, resolveErr := runner.ResolveArgv(argv, opts.PassFDs)
	call.ChildArgv = child
	f.Calls = append(f.Calls, call)
	if resolveErr != nil {
		return runner.Result{Argv: call.Argv}, resolveErr
	}

	var result runner.Result
	var err error
	switch {
	case len(f.script) > 0:
		next := f.script[0]
		f.script = f.script[1:]
		result, err = next.result, next.err
	case f.Handler != nil:
		result, err = f.Handler(argv, opts)
	case f.pushed:
		f.t.Errorf("runnertest: unexpected call %q after the scripted responses ran out", argv)
		return runner.Result{Argv: call.Argv, ChildArgv: child}, errs.Runtime("runnertest: scripted responses exhausted")
	}
	if result.Argv == nil {
		result.Argv = call.Argv
	}
	if result.ChildArgv == nil {
		result.ChildArgv = child
	}
	return result, err
}

// Argvs returns the argv of every call, for compact assertions.
func (f *Fake) Argvs() [][]string {
	out := make([][]string, len(f.Calls))
	for i, c := range f.Calls {
		out[i] = c.Argv
	}
	return out
}

// Remaining reports how many scripted responses were not consumed.
func (f *Fake) Remaining() int { return len(f.script) }
