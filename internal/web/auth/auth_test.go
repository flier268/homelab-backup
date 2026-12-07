package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPasswordHashRoundTrip(t *testing.T) {
	hash, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "pbkdf2-sha256$600000$") || strings.Contains(hash, "correct") {
		t.Fatalf("hash %q", hash)
	}
	for password, want := range map[string]bool{"correct horse battery": true, "correct horse batterY": false, "": false} {
		if ok, err := VerifyPassword(hash, password); err != nil || ok != want {
			t.Errorf("%q: %v %v", password, ok, err)
		}
	}
	if again, _ := HashPassword("correct horse battery"); again == hash {
		t.Error("salt reused")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Error("short password accepted")
	}
	// Twelve characters, counted as characters rather than bytes.
	if _, err := HashPassword("密碼密碼密碼密碼密碼密碼"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "plain", "pbkdf2-sha256$1$AAAA$AAAA", "md5$600000$AAAAAAAAAAA$AAAA", "pbkdf2-sha256$600000$!!$!!"} {
		if ok, err := VerifyPassword(bad, "x"); err == nil || ok {
			t.Errorf("%q: %v %v", bad, ok, err)
		}
	}
}

func TestPasswordFileWriteReadAndIdentity(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	f := PasswordFile{Path: filepath.Join(dir, "admin-password")}
	if f.Exists() {
		t.Fatal("exists before Write")
	}
	if err := f.Write("first password!"); err != nil {
		t.Fatal(err)
	}
	hash, id1, err := f.Read()
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := VerifyPassword(hash, "first password!"); !ok {
		t.Fatal("stored hash does not verify")
	}
	if info, _ := os.Stat(f.Path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	if err := f.Write("second password"); err != nil {
		t.Fatal(err)
	}
	if id2, _ := f.Identity(); id2 == id1 {
		t.Fatal("identity unchanged after a new password")
	}
	os.Chmod(f.Path, 0o640)
	if _, _, err := f.Read(); err == nil {
		t.Fatal("group-readable password file accepted")
	}
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time      { return c.now }
func (c *clock) add(d time.Duration) { c.now = c.now.Add(d) }
func newClock() *clock               { return &clock{time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)} }

func TestSessionsIdleAbsoluteAndPasswordChange(t *testing.T) {
	c := newClock()
	s := NewSessions(15*time.Minute, time.Hour)
	s.Now = c.Now
	pw := Identity{Ino: 1}
	id, created := s.Create(pw)
	if len(id) < 40 || created.CSRF == "" || created.CSRF == id {
		t.Fatalf("id %q csrf %q", id, created.CSRF)
	}
	c.add(10 * time.Minute)
	if _, ok := s.Get(id, pw, false); !ok {
		t.Fatal("session lost before the idle timeout")
	}
	// Polling does not extend the idle timeout.
	c.add(6 * time.Minute)
	if _, ok := s.Get(id, pw, true); ok {
		t.Fatal("polling kept the session alive")
	}

	id, _ = s.Create(pw)
	for i := 0; i < 4; i++ {
		c.add(14 * time.Minute)
		if _, ok := s.Get(id, pw, true); !ok {
			t.Fatalf("active session expired after %d touches", i)
		}
	}
	// 70 minutes old: past the one-hour absolute lifetime.
	c.add(14 * time.Minute)
	if _, ok := s.Get(id, pw, true); ok {
		t.Fatal("absolute lifetime ignored")
	}

	id, session := s.Create(pw)
	if _, ok := s.Get(id, Identity{Ino: 2}, true); ok {
		t.Fatal("session survived a password change")
	}
	if _, ok := s.Get(id, pw, true); ok {
		t.Fatal("invalidated session came back")
	}
	if CSRFMatches(session, "") || CSRFMatches(session, session.CSRF+"x") || !CSRFMatches(session, session.CSRF) {
		t.Fatal("CSRF comparison")
	}
	id, _ = s.Create(pw)
	s.Delete(id)
	if _, ok := s.Get(id, pw, true); ok || s.Len() != 0 {
		t.Fatal("logout")
	}
	if _, ok := s.Get("", pw, true); ok {
		t.Fatal("empty id")
	}
}

func TestSessionsDoNotReviveAcrossPasswordModes(t *testing.T) {
	c := newClock()
	s := NewSessions(15*time.Minute, time.Hour)
	s.Now = c.Now

	oldID, _ := s.Create(Identity{})
	newID, _ := s.Rotate(Identity{Ino: 2})
	if _, ok := s.Get(newID, Identity{Ino: 2}, true); !ok {
		t.Fatal("rotated session missing")
	}
	s.Rotate(Identity{})
	if _, ok := s.Get(oldID, Identity{}, true); ok {
		t.Fatal("old zero-identity session revived after Rotate cycle")
	}

	// Out-of-band password creation observed through any Get purges old sessions.
	oldID, _ = s.Create(Identity{})
	if _, ok := s.Get("unrelated", Identity{Ino: 3}, false); ok {
		t.Fatal("unexpected session")
	}
	if _, ok := s.Get(oldID, Identity{}, true); ok {
		t.Fatal("old zero-identity session survived out-of-band identity change")
	}
}

func TestThrottlePerClientAndGlobal(t *testing.T) {
	c := newClock()
	th := NewThrottle()
	th.Now = c.Now
	for i := 0; i < 4; i++ {
		th.Failure("a")
	}
	if ok, _ := th.Allowed("a"); !ok {
		t.Fatal("locked out before five failures")
	}
	th.Failure("a")
	if ok, wait := th.Allowed("a"); ok || wait != 30*time.Second {
		t.Fatalf("fifth failure: %v %v", ok, wait)
	}
	if ok, _ := th.Allowed("b"); !ok {
		t.Fatal("another client locked out")
	}
	c.add(31 * time.Second)
	th.Failure("a")
	if _, wait := th.Allowed("a"); wait != time.Minute {
		t.Fatalf("lockout did not double: %v", wait)
	}
	for i := 0; i < 10; i++ {
		th.Failure("a")
	}
	if _, wait := th.Allowed("a"); wait != 15*time.Minute {
		t.Fatalf("lockout not capped: %v", wait)
	}
	th.Success("a")
	if ok, _ := th.Allowed("a"); !ok {
		t.Fatal("success did not clear the client")
	}

	g := NewThrottle()
	g.Now = c.Now
	for i := 0; i < 20; i++ {
		g.Failure(string(rune('A' + i)))
	}
	if ok, wait := g.Allowed("fresh"); ok || wait != time.Minute {
		t.Fatalf("global lockout: %v %v", ok, wait)
	}
	c.add(61 * time.Second)
	if ok, _ := g.Allowed("fresh"); !ok {
		t.Fatal("global lockout did not end")
	}
	c.add(10 * time.Minute)
	g.Failure("x")
	if ok, _ := g.Allowed("fresh"); !ok {
		t.Fatal("old failures still counted")
	}
}
