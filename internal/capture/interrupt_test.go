package capture

import (
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

func interrupt() error {
	errs.Interrupt()
	return errs.TakeInterrupt()
}

// Ctrl-C during the copy of a stop-mode backup: the deferred cleanup restarts
// the stopped services and the KeyboardInterrupt goes on.
func TestInterruptedStopModeCopyRestartsTheServices(t *testing.T) {
	root := t.TempDir()
	stubCopy(t, nil, interrupt())
	fake := fakeServices(t, "app")
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("stop")})))
	if !errs.Is(err, errs.KeyboardInterrupt) || len(fake.Calls) != 2 || !isStart(fake.Calls[1].Argv) {
		t.Fatal(err, fake.Argvs())
	}
}

// A second Ctrl-C during the restart: runner.RunCleanup does not catch it,
// so the interrupt propagates (and the after hook of a hooks-mode run still runs
// its own cleanup in the same way).
func TestSecondInterruptDuringRestartPropagates(t *testing.T) {
	root := t.TempDir()
	stubCopy(t, nil, interrupt())
	fake := fakeServices(t, "app")
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		if isStart(argv) {
			return runner.Result{}, interrupt()
		}
		return runner.Result{}, nil
	}
	captureStderr(t)
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("stop")})))
	if !errs.Is(err, errs.KeyboardInterrupt) || len(errs.Notes(err)) != 0 {
		t.Fatal(err, errs.Notes(err))
	}
}

func TestInterruptedHooksCopyRunsTheAfterHook(t *testing.T) {
	root := t.TempDir()
	stubCopy(t, []storage.PathEntry{}, interrupt())
	var ran []string
	patch(t, &hooks, func(_ types.ServiceManifest, key string) error {
		ran = append(ran, key)
		return nil
	})
	_, err := CaptureStage(context(t, root, testManifest(t, root, map[string]any{"consistency": mode("hooks")})))
	if !errs.Is(err, errs.KeyboardInterrupt) || len(ran) != 2 || ran[1] != "after" {
		t.Fatal(err, ran)
	}
}
