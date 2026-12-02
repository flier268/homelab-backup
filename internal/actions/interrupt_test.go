package actions

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// A KeyboardInterrupt during _run_action's communicate(): the action is in
// its own session, so it did not get the terminal's SIGINT. Python waits
// _sigint_wait_secs for it, re-raises, and leaves it running: no killpg and
// no echo of its output.
func TestInterruptLeavesTheActionRunningWithoutEcho(t *testing.T) {
	_ = errs.TakeInterrupt()
	t.Cleanup(func() { _ = errs.TakeInterrupt() })
	out, errOut := captureOutput(t)
	m := realManifest(t)
	pidFile := filepath.Join(text(m["_dir"]), "action.pid")
	go func() {
		for i := 0; i < 500; i++ {
			if data, _ := os.ReadFile(pidFile); len(data) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		errs.Interrupt()
	}()
	start := time.Now()
	err := runOneAction(scriptAction(t, `echo started; echo warn >&2; echo $$ > action.pid; sleep 60`, 30), m, "backup", "before", nil)
	if !errs.Is(err, errs.KeyboardInterrupt) {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	pid := readPID(t, pidFile)
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
	time.Sleep(100 * time.Millisecond)
	if gone(pid) {
		t.Fatal("the action was killed")
	}
	if strings.Contains(out.String(), "started") || errOut.Len() != 0 {
		t.Fatalf("output echoed: %q %q", out, errOut)
	}
}

func TestPendingInterruptStartsNoAction(t *testing.T) {
	_ = errs.TakeInterrupt()
	t.Cleanup(func() { _ = errs.TakeInterrupt() })
	captureOutput(t)
	m := realManifest(t)
	errs.Interrupt()
	err := runOneAction(scriptAction(t, `touch ran`, 5), m, "backup", "before", nil)
	if !errs.Is(err, errs.KeyboardInterrupt) {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(text(m["_dir"]), "ran")); statErr == nil {
		t.Fatal("action ran")
	}
}
