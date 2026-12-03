package auth

import (
	"sync"
	"time"
)

// Throttle limits password guessing. Every wrong password (at sign-in and
// when a destructive action asks for it again) is a failure:
//
//   - per client address, after PerClient failures the address is locked
//     out for FirstLockout, doubling with each further failure up to
//     MaxLockout; a correct password clears the address's record;
//   - for everyone, GlobalFailures failures within GlobalWindow lock out
//     every address for GlobalLockout after the latest failure.
//
// Allowed is checked before hashing, so a locked-out client costs nothing.
type Throttle struct {
	PerClient      int
	FirstLockout   time.Duration
	MaxLockout     time.Duration
	GlobalFailures int
	GlobalWindow   time.Duration
	GlobalLockout  time.Duration
	Now            func() time.Time

	mu      sync.Mutex
	clients map[string]*clientRecord
	recent  []time.Time
}

type clientRecord struct {
	failures int
	until    time.Time
	last     time.Time
}

// NewThrottle returns the default policy: 5 failures, then 30s doubling to
// 15min; 20 failures in 10min lock everyone out for 1min.
func NewThrottle() *Throttle {
	return &Throttle{
		PerClient: 5, FirstLockout: 30 * time.Second, MaxLockout: 15 * time.Minute,
		GlobalFailures: 20, GlobalWindow: 10 * time.Minute, GlobalLockout: time.Minute,
		Now: time.Now, clients: map[string]*clientRecord{},
	}
}

// Allowed reports whether client may try a password now, and otherwise
// how long to wait.
func (t *Throttle) Allowed(client string) (bool, time.Duration) {
	now := t.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(now)
	if len(t.recent) >= t.GlobalFailures {
		if until := t.recent[len(t.recent)-1].Add(t.GlobalLockout); now.Before(until) {
			return false, until.Sub(now)
		}
	}
	if r := t.clients[client]; r != nil && now.Before(r.until) {
		return false, r.until.Sub(now)
	}
	return true, 0
}

// Failure records a wrong password from client.
func (t *Throttle) Failure(client string) {
	now := t.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recent = append(t.recent, now)
	r := t.clients[client]
	if r == nil {
		r = &clientRecord{}
		t.clients[client] = r
	}
	r.failures++
	r.last = now
	if over := r.failures - t.PerClient; over >= 0 {
		lockout := t.FirstLockout
		for i := 0; i < over && lockout < t.MaxLockout; i++ {
			lockout *= 2
		}
		if lockout > t.MaxLockout {
			lockout = t.MaxLockout
		}
		r.until = now.Add(lockout)
	}
}

// Success clears client's failures.
func (t *Throttle) Success(client string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.clients, client)
}

func (t *Throttle) pruneLocked(now time.Time) {
	keep := t.recent[:0]
	for _, at := range t.recent {
		if now.Sub(at) < t.GlobalWindow {
			keep = append(keep, at)
		}
	}
	t.recent = keep
	for client, r := range t.clients {
		// Forget an address an hour after its last failure and lockout.
		if now.Sub(r.last) > time.Hour && !now.Before(r.until) {
			delete(t.clients, client)
		}
	}
}
