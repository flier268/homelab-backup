package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"time"
)

// Session is what the server knows about one signed-in browser.
type Session struct {
	// CSRF is sent back by the browser in X-CSRF-Token on every request
	// that changes something.
	CSRF       string
	Created    time.Time
	LastActive time.Time
	// ReauthUntil ends the window in which account changes (password,
	// sign-in factors) are allowed without the password again.
	ReauthUntil time.Time
	// password is the identity of the password file at sign-in; a session
	// from before a password change is invalid.
	password Identity
}

// IdleExpires returns when the session ends without further activity.
func (s Session) IdleExpires(idle time.Duration) time.Time { return s.LastActive.Add(idle) }

// AbsoluteExpires returns when the session ends regardless of activity.
func (s Session) AbsoluteExpires(max time.Duration) time.Time { return s.Created.Add(max) }

// Sessions holds the sessions in memory: a restart signs everyone out. Only
// the SHA-256 of each session ID is stored.
type Sessions struct {
	Idle   time.Duration
	MaxAge time.Duration
	Now    func() time.Time

	mu          sync.Mutex
	hasPassword bool
	password    Identity
	sessions    map[[32]byte]*Session
}

// NewSessions returns an empty store.
func NewSessions(idle, maxAge time.Duration) *Sessions {
	return &Sessions{Idle: idle, MaxAge: maxAge, Now: time.Now, sessions: map[[32]byte]*Session{}}
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func key(id string) [32]byte { return sha256.Sum256([]byte(id)) }

// Create starts a session for the password file version password and
// returns its ID (for the cookie) and a copy of it.
func (s *Sessions) Create(password Identity) (string, Session) {
	now := s.Now()
	id := randomToken()
	session := &Session{CSRF: randomToken(), Created: now, LastActive: now, password: password}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPassword {
		s.hasPassword = true
		s.password = password
	}
	s.expireLocked(now)
	s.sessions[key(id)] = session
	return id, *session
}

// Rotate ends every existing session, binds future checks to password, and
// starts a fresh session for the caller.
func (s *Sessions) Rotate(password Identity) (string, Session) {
	now := s.Now()
	id := randomToken()
	session := &Session{CSRF: randomToken(), Created: now, LastActive: now, password: password}
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.sessions)
	s.hasPassword = true
	s.password = password
	s.sessions[key(id)] = session
	return id, *session
}

// Get returns the live session for id. touch extends the idle timeout
// (user activity; background polling passes false). A session of another
// password file version is removed.
func (s *Sessions) Get(id string, password Identity, touch bool) (Session, bool) {
	if id == "" {
		return Session{}, false
	}
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hasPassword && s.password != password {
		s.prunePasswordLocked(password)
	}
	k := key(id)
	session, ok := s.sessions[k]
	if !ok {
		return Session{}, false
	}
	if session.password != password || !now.Before(session.IdleExpires(s.Idle)) || !now.Before(session.AbsoluteExpires(s.MaxAge)) {
		delete(s.sessions, k)
		return Session{}, false
	}
	if touch {
		session.LastActive = now
	}
	return *session, true
}

func (s *Sessions) prunePasswordLocked(password Identity) {
	for k, session := range s.sessions {
		if session.password != password {
			delete(s.sessions, k)
		}
	}
	s.password = password
}

// Delete ends the session for id.
func (s *Sessions) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, key(id))
}

// MarkReauth opens the re-authentication window of session id until
// until. It reports whether the session exists.
func (s *Sessions) MarkReauth(id string, until time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[key(id)]
	if ok {
		session.ReauthUntil = until
	}
	return ok
}

// EndOthers ends every session except keep (the browser that changed
// the sign-in factors).
func (s *Sessions) EndOthers(keep string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(keep)
	for id := range s.sessions {
		if id != k {
			delete(s.sessions, id)
		}
	}
}

// Len returns the number of stored sessions, expired ones included.
func (s *Sessions) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (s *Sessions) expireLocked(now time.Time) {
	for k, session := range s.sessions {
		if !now.Before(session.IdleExpires(s.Idle)) || !now.Before(session.AbsoluteExpires(s.MaxAge)) {
			delete(s.sessions, k)
		}
	}
}

// CSRFMatches compares a submitted CSRF token in constant time.
func CSRFMatches(session Session, submitted string) bool {
	return submitted != "" && subtle.ConstantTimeCompare([]byte(session.CSRF), []byte(submitted)) == 1
}
