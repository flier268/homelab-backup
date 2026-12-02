package runner

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

func resetInterrupt(t *testing.T) {
	t.Helper()
	_ = errs.TakeInterrupt()
	t.Cleanup(func() { _ = errs.TakeInterrupt() })
}

// A SIGINT since the last blocking point stops the next command before it
// starts (Python raises KeyboardInterrupt before subprocess.run); the one
// after that runs normally, which is how cleanup commands still run.
func TestRunPendingInterruptStartsNothingAndIsDeliveredOnce(t *testing.T) {
	resetInterrupt(t)
	out, _ := capture(t)
	marker := filepath.Join(t.TempDir(), "ran")
	errs.Interrupt()
	_, err := Run([]string{"touch", marker}, Options{})
	if !errs.Is(err, errs.KeyboardInterrupt) || errs.Is(err, errs.Exception) {
		t.Fatalf("got %v", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil || out.Len() != 0 {
		t.Fatalf("command started: %q", out)
	}
	if _, err := Run([]string{"touch", marker}, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("cleanup command did not run")
	}
}

// processGone reports whether pid has exited (or is an unreaped zombie).
func processGone(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err != nil || strings.Contains(string(stat), ") Z ")
}

// subprocess.run on KeyboardInterrupt: wait _sigint_wait_secs for the child,
// then SIGKILL it. Here only backupctl was signalled (kill -INT <pid>), so
// the child has to be killed.
func TestRunInterruptDuringChildKillsItAndReturnsKeyboardInterrupt(t *testing.T) {
	resetInterrupt(t)
	capture(t)
	for _, opts := range []Options{{}, {NoCheck: true}, {Capture: true}} {
		pidFile := filepath.Join(t.TempDir(), "pid")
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
		_, err := Run([]string{"sh", "-c", "echo $$ > " + pidFile + "; exec sleep 30"}, opts)
		if !errs.Is(err, errs.KeyboardInterrupt) {
			t.Fatalf("%+v: got %v", opts, err)
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("took %v", elapsed)
		}
		data, _ := os.ReadFile(pidFile)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		deadline := time.Now().Add(5 * time.Second)
		for !processGone(pid) {
			if time.Now().After(deadline) {
				t.Fatalf("child %d still running", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// The terminal signals the child too; it dies from SIGINT, and the error is
// still the KeyboardInterrupt, even when the signal is recorded a little
// after the child's exit and even with NoCheck.
func TestRunChildKilledBySigintIsKeyboardInterrupt(t *testing.T) {
	resetInterrupt(t)
	capture(t)
	prev := interruptRace
	interruptRace = 5 * time.Second
	t.Cleanup(func() { interruptRace = prev })
	go func() {
		time.Sleep(200 * time.Millisecond)
		errs.Interrupt()
	}()
	_, err := Run([]string{"sh", "-c", "kill -INT $$"}, Options{NoCheck: true})
	if !errs.Is(err, errs.KeyboardInterrupt) {
		t.Fatalf("got %v", err)
	}
	if _, ok := AsCommandError(err); ok {
		t.Fatal("an interrupt is not a CommandError")
	}
}

// Without a SIGINT a failing command is still a CommandError.
func TestRunFailureWithoutInterruptIsCommandError(t *testing.T) {
	resetInterrupt(t)
	capture(t)
	_, err := Run([]string{"false"}, Options{})
	if _, ok := AsCommandError(err); !ok {
		t.Fatalf("got %v", err)
	}
}

// run_cleanup catches only Exception: a second Ctrl-C during a cleanup
// command replaces the error in flight.
func TestRunCleanupLetsASecondInterruptThrough(t *testing.T) {
	resetInterrupt(t)
	capture(t)
	errs.Interrupt()
	err := errs.TakeInterrupt()
	started := filepath.Join(t.TempDir(), "started")
	go func() {
		for i := 0; i < 500; i++ {
			if _, statErr := os.Stat(started); statErr == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		errs.Interrupt() // second Ctrl-C, during the restart command
	}()
	RunCleanup(&err, "service restart", func() error {
		_, err := Run([]string{"sh", "-c", "touch " + started + "; exec sleep 30"}, Options{})
		return err
	})
	if !errs.Is(err, errs.KeyboardInterrupt) || len(errs.Notes(err)) != 0 || errs.InterruptPending() {
		t.Fatalf("got %v notes %v", err, errs.Notes(err))
	}
}

// A SIGINT during Go-only work in the protected block is the error in
// flight; the cleanup command still runs (Python raised it before the
// finally).
func TestRunCleanupRunsAfterAnUndeliveredInterrupt(t *testing.T) {
	resetInterrupt(t)
	capture(t)
	marker := filepath.Join(t.TempDir(), "restarted")
	var err error
	errs.Interrupt()
	RunCleanup(&err, "service restart", func() error {
		_, err := Run([]string{"touch", marker}, Options{})
		return err
	})
	if _, statErr := os.Stat(marker); statErr != nil || !errs.Is(err, errs.KeyboardInterrupt) {
		t.Fatalf("restart ran: %v; err %v", statErr == nil, err)
	}
}
