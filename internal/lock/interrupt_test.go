package lock

import (
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// Ctrl-C ends a blocking flock and the retry sleep with KeyboardInterrupt.
// Go restarts flock after a signal, so Acquire must stop waiting itself.
func TestInterruptEndsABlockingWait(t *testing.T) {
	_ = errs.TakeInterrupt()
	t.Cleanup(func() { _ = errs.TakeInterrupt() })
	path := lockPath(t)
	hold(t, path, "pid=1 started=x\n")
	go func() {
		time.Sleep(100 * time.Millisecond)
		errs.Interrupt()
	}()
	if _, err := Acquire(path, Options{}); !errs.Is(err, errs.KeyboardInterrupt) {
		t.Fatal(err)
	}
	if Held(path) || readFile(t, path) != "pid=1 started=x\n" {
		t.Fatal("lock state changed")
	}
}

func TestInterruptEndsTheRetrySleep(t *testing.T) {
	_ = errs.TakeInterrupt()
	t.Cleanup(func() { _ = errs.TakeInterrupt() })
	path := lockPath(t)
	hold(t, path, "pid=1 started=x\n")
	errs.Interrupt()
	if _, err := Acquire(path, Options{NonBlocking: true, Retries: 3}); !errs.Is(err, errs.KeyboardInterrupt) {
		t.Fatal(err)
	}
}
