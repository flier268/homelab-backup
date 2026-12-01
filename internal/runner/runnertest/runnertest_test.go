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
		// Script exhausted: default success.
		result, err = run([]string{"true"}, runner.Options{})
		if err != nil || result.ReturnCode != 0 {
			t.Fatalf("default: %+v %v", result, err)
		}
		if !fake.Calls[0].Opts.Capture || len(fake.Calls) != 3 || fake.Remaining() != 0 {
			t.Fatalf("calls %+v", fake.Calls)
		}
		want := [][]string{{"restic", "snapshots", "--json"}, {"restic", "check"}, {"true"}}
		if !reflect.DeepEqual(fake.Argvs(), want) {
			t.Fatalf("argvs %q", fake.Argvs())
		}
	})
	if reflect.ValueOf(run).Pointer() != reflect.ValueOf(runner.Func(runner.Run)).Pointer() {
		t.Fatal("Install did not restore the real runner")
	}
}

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
