package runnertest

import (
	"reflect"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
)

// run stands in for a consuming package's "var run runner.Func = runner.Run".
var run runner.Func = runner.Run

func TestInstallRecordsAndRestores(t *testing.T) {
	t.Run("faked", func(t *testing.T) {
		fake := Install(t, &run)
		fake.Push(runner.Result{Stdout: "abc\n"}, nil)
		fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"restic", "check"}, ReturnCode: 1})

		result, err := run([]string{"restic", "snapshots", "--json"}, runner.Options{Capture: true})
		if err != nil || result.Stdout != "abc\n" {
			t.Fatalf("first call: %+v %v", result, err)
		}
		if !reflect.DeepEqual(result.Argv, []string{"restic", "snapshots", "--json"}) {
			t.Fatalf("argv not filled in: %q", result.Argv)
		}
		_, err = run([]string{"restic", "check"}, runner.Options{})
		if _, ok := runner.AsCommandError(err); !ok {
			t.Fatalf("second call: %v", err)
		}
		if !fake.Calls[0].Opts.Capture || len(fake.Calls) != 2 || fake.Remaining() != 0 {
			t.Fatalf("calls %+v", fake.Calls)
		}
		want := [][]string{{"restic", "snapshots", "--json"}, {"restic", "check"}}
		if !reflect.DeepEqual(fake.Argvs(), want) {
			t.Fatalf("argvs %q", fake.Argvs())
		}
	})
	if reflect.ValueOf(run).Pointer() != reflect.ValueOf(runner.Func(runner.Run)).Pointer() {
		t.Fatal("Install did not restore the real runner")
	}
}

func TestUnscriptedFakeAlwaysSucceeds(t *testing.T) {
	fake := Install(t, &run)
	for i := 0; i < 3; i++ {
		if result, err := run([]string{"true"}, runner.Options{}); err != nil || result.ReturnCode != 0 {
			t.Fatalf("%+v %v", result, err)
		}
	}
	if len(fake.Calls) != 3 {
		t.Fatal(fake.Calls)
	}
}

func TestExhaustedScriptFailsTheTest(t *testing.T) {
	probe := &recorder{TB: t}
	fake := Install(probe, &run)
	fake.Push(runner.Result{}, nil)
	run([]string{"first"}, runner.Options{})
	if _, err := run([]string{"extra"}, runner.Options{}); err == nil || !probe.failed {
		t.Fatalf("extra call accepted: err=%v failed=%v", err, probe.failed)
	}
}

// recorder captures Errorf so the test can check the fake reported it.
type recorder struct {
	testing.TB
	failed bool
}

func (r *recorder) Errorf(string, ...any) { r.failed = true }

func TestHandlerAndFDs(t *testing.T) {
	fake := Install(t, &run)
	fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
		return runner.Result{ReturnCode: 7}, nil
	}
	result, err := run([]string{"rsync", "/proc/self/fd/9/", "/dst/"}, runner.Options{PassFDs: []int{9}, NoCheck: true})
	if err != nil || result.ReturnCode != 7 {
		t.Fatalf("handler result %+v %v", result, err)
	}
	if !reflect.DeepEqual(fake.Calls[0].ChildArgv, []string{"rsync", "/proc/self/fd/3/", "/dst/"}) {
		t.Fatalf("child argv %q", fake.Calls[0].ChildArgv)
	}
	_, err = run([]string{"rsync", "/proc/self/fd/9/"}, runner.Options{})
	if !errs.Is(err, errs.ValueError) {
		t.Fatalf("missing PassFDs not rejected: %v", err)
	}
}
