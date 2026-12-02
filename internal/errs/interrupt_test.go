package errs

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func resetInterrupt(t *testing.T) {
	t.Helper()
	_ = TakeInterrupt()
	t.Cleanup(func() { _ = TakeInterrupt() })
}

func TestInterruptIsDeliveredOnce(t *testing.T) {
	resetInterrupt(t)
	if TakeInterrupt() != nil || InterruptPending() {
		t.Fatal("nothing should be pending")
	}
	Interrupt()
	Interrupt() // two signals before a delivery are one KeyboardInterrupt
	select {
	case <-Interrupted():
	default:
		t.Fatal("wake channel not closed")
	}
	err := TakeInterrupt()
	if KindOf(err) != KeyboardInterrupt || Is(err, Exception) || !Is(err, BaseException) {
		t.Fatalf("got %v (%v)", err, KindOf(err))
	}
	if TakeInterrupt() != nil {
		t.Fatal("delivered twice")
	}
	select {
	case <-Interrupted():
		t.Fatal("wake channel closed after delivery")
	default:
	}
}

// An interrupt is never meant to be re-wrapped, so a wrapper must not hide it.
func TestWrappedInterruptKeepsItsKind(t *testing.T) {
	resetInterrupt(t)
	Interrupt()
	ki := TakeInterrupt()
	for _, err := range []error{
		Errorf(RuntimeError, "upgrade failed: %w", ki),
		fmt.Errorf("context: %w", ki),
		errors.Join(Value("x"), ki),
		AddNote(ki, "note"),
	} {
		if KindOf(err) != KeyboardInterrupt || Is(err, Exception) || Is(err, RuntimeError) {
			t.Fatalf("%v: kind %v", err, KindOf(err))
		}
	}
	if KindOf(New(KeyboardInterrupt, "")) != KeyboardInterrupt {
		t.Fatal("plain KeyboardInterrupt")
	}
}

func TestAwaitAndSleepReturnOnInterrupt(t *testing.T) {
	resetInterrupt(t)
	if err := Sleep(time.Millisecond); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		Interrupt()
	}()
	start := time.Now()
	if err := Sleep(time.Minute); !Is(err, KeyboardInterrupt) || time.Since(start) > 10*time.Second {
		t.Fatal(err)
	}
	ch := make(chan int, 1)
	ch <- 7
	if v, err := Await(ch); v != 7 || err != nil {
		t.Fatal(v, err)
	}
}

func TestKeepPendingRecordsTheInterruptAgain(t *testing.T) {
	resetInterrupt(t)
	if KeepPending(Runtime("x")) || KeepPending(nil) || InterruptPending() {
		t.Fatal("not an interrupt")
	}
	Interrupt()
	if !KeepPending(TakeInterrupt()) || !Is(TakeInterrupt(), KeyboardInterrupt) {
		t.Fatal("interrupt lost")
	}
}

func TestInterruptContextIsCancelledByASignal(t *testing.T) {
	resetInterrupt(t)
	ctx, cancel := InterruptContext()
	defer cancel()
	Interrupt()
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("not cancelled")
	}
	if !InterruptPending() {
		t.Fatal("the context must not consume the interrupt")
	}
}
