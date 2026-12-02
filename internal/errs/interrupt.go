package errs

import (
	"context"
	"sync"
	"time"
)

// Python turns SIGINT into one KeyboardInterrupt, raised in whatever the
// main thread is doing. The Go port records the signal here (Interrupt) and
// the blocking point in flight delivers it (TakeInterrupt): runner.Run,
// action waits, lock waits, prompts and HTTP requests return a
// KeyboardInterrupt error, which unwinds through the normal error path so
// deferred cleanups run. A pending interrupt is delivered once; cleanup
// code that runs afterwards (docker start, btrfs subvolume delete) runs
// normally unless another SIGINT arrives, as in Python, where a second
// Ctrl-C raises a new KeyboardInterrupt inside the cleanup.

var (
	interruptMu      sync.Mutex
	interruptPending bool
	interruptWake    = make(chan struct{})
)

// interruptError is a delivered KeyboardInterrupt.
type interruptError struct{}

func (interruptError) Error() string { return "interrupted by user" }
func (interruptError) Kind() *Kind   { return KeyboardInterrupt }

// Interrupt records a SIGINT. It is called by the signal handler and never
// blocks; several signals before a delivery count as one, as in Python.
func Interrupt() {
	interruptMu.Lock()
	defer interruptMu.Unlock()
	if !interruptPending {
		interruptPending = true
		close(interruptWake)
	}
}

// Interrupted returns a channel that is closed while an interrupt is
// pending. Blocking points select on it and then call TakeInterrupt.
func Interrupted() <-chan struct{} {
	interruptMu.Lock()
	defer interruptMu.Unlock()
	return interruptWake
}

// InterruptPending reports whether an interrupt is waiting for delivery.
func InterruptPending() bool {
	interruptMu.Lock()
	defer interruptMu.Unlock()
	return interruptPending
}

// TakeInterrupt delivers a pending interrupt: it clears it and returns a
// KeyboardInterrupt error. Without one it returns nil.
func TakeInterrupt() error {
	interruptMu.Lock()
	defer interruptMu.Unlock()
	if !interruptPending {
		return nil
	}
	interruptPending = false
	interruptWake = make(chan struct{})
	return interruptError{}
}

// KeepPending is for helpers that return no error where Python lets the
// KeyboardInterrupt escape (a best-effort ping or probe): when err is a
// KeyboardInterrupt it is recorded again, so the next blocking point (or
// cli.Main) delivers it, and KeepPending reports true; the helper then
// returns its neutral result without warnings.
func KeepPending(err error) bool {
	if !Is(err, KeyboardInterrupt) {
		return false
	}
	Interrupt()
	return true
}

// Await waits for a value from ch or for an interrupt, whichever comes
// first. On an interrupt it returns the zero value and the
// KeyboardInterrupt; whatever was sending on ch is abandoned.
func Await[T any](ch <-chan T) (T, error) {
	for {
		select {
		case v := <-ch:
			return v, nil
		case <-Interrupted():
			if err := TakeInterrupt(); err != nil {
				var zero T
				return zero, err
			}
		}
	}
}

// Sleep is time.Sleep that a SIGINT cuts short with a KeyboardInterrupt.
func Sleep(d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	_, err := Await(timer.C)
	return err
}

// InterruptContext returns a context that is cancelled when an interrupt
// becomes pending (the interrupt itself stays pending), for HTTP requests.
// Call cancel when the request is done.
func InterruptContext() (ctx context.Context, cancel context.CancelFunc) {
	ctx, cancel = context.WithCancel(context.Background())
	wake := Interrupted()
	go func() {
		select {
		case <-wake:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// containsInterrupt reports whether a KeyboardInterrupt is anywhere in err's
// chain. Python never wraps one (no "except" clause in the code base
// catches it), so a Go wrapper around it is a site that Python would not
// have reached; KindOf therefore reports the interrupt.
func containsInterrupt(err error) bool {
	for err != nil {
		if k, ok := err.(Kinded); ok && k.Kind() == KeyboardInterrupt {
			return true
		}
		switch u := err.(type) {
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				if containsInterrupt(e) {
					return true
				}
			}
			return false
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		default:
			return false
		}
	}
	return false
}
