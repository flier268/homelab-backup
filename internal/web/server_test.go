package web

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/flier268/homelab-backup/internal/web/auth"
)

const testPassword = "correct horse battery"

type clock struct{ now time.Time }

func (c *clock) Now() time.Time      { return c.now }
func (c *clock) add(d time.Duration) { c.now = c.now.Add(d) }

type harness struct {
	t        *testing.T
	server   *Server
	handler  http.Handler
	clock    *clock
	password auth.PasswordFile
	log      *bytes.Buffer
}

func newHarness(t *testing.T, settings Settings) *harness {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := StateDir
	StateDir = filepath.Join(dir, "state")
	t.Cleanup(func() { StateDir = saved })
	pw := auth.PasswordFile{Path: filepath.Join(dir, "admin-password")}
	if err := pw.Write(testPassword); err != nil {
		t.Fatal(err)
	}
	static := fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html><title>app</title>")},
		"assets/app-1.js":  {Data: []byte("console.log(1)")},
		"assets/app-1.css": {Data: []byte("body{}")},
	}
	log := &bytes.Buffer{}
	s := NewServer(settings, pw.Path, static, log)
	c := &clock{time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	s.SetClock(c.Now)
	return &harness{t: t, server: s, handler: s.Handler(), clock: c, password: pw, log: log}
}

func defaultHarness(t *testing.T) *harness { return newHarness(t, DefaultSettings()) }

type req struct {
	method, path, body string
	host               string
	headers            map[string]string
	cookie             string
	remote             string
}

func (h *harness) do(r req) *httptest.ResponseRecorder {
	h.t.Helper()
	var body io.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	hr := httptest.NewRequest(r.method, r.path, body)
	hr.Host = "127.0.0.1:8765"
	if r.host != "" {
		hr.Host = r.host
	}
	if r.remote != "" {
		hr.RemoteAddr = r.remote
	}
	if r.body != "" {
		hr.Header.Set("Content-Type", "application/json")
	}
	for k, v := range r.headers {
		hr.Header.Set(k, v)
	}
	if r.cookie != "" {
		hr.AddCookie(&http.Cookie{Name: h.server.cookieName(httptest.NewRequest("GET", "/", nil)), Value: r.cookie})
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, hr)
	return w
}

// login signs in and returns the session cookie and the CSRF token.
func (h *harness) login() (string, string) {
	h.t.Helper()
	w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"` + testPassword + `"}`})
	if w.Code != http.StatusOK {
		h.t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	var info sessionInfo
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		h.t.Fatal(err)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == h.server.cookieName(httptest.NewRequest("GET", "/", nil)) {
			return c.Value, info.CSRF
		}
	}
	h.t.Fatal("no session cookie")
	return "", ""
}

func TestLoginSetsAStrictHttpOnlyCookie(t *testing.T) {
	h := defaultHarness(t)
	w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"` + testPassword + `"}`})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	cookie := w.Header().Get("Set-Cookie")
	for _, want := range []string{"hb_session=", "Path=/", "HttpOnly", "SameSite=Strict"} {
		if !strings.Contains(cookie, want) {
			t.Errorf("cookie %q lacks %s", cookie, want)
		}
	}
	if strings.Contains(cookie, "Secure") {
		t.Errorf("Secure without TLS: %q", cookie)
	}
	var info sessionInfo
	json.Unmarshal(w.Body.Bytes(), &info)
	if info.CSRF == "" || info.IdleTimeoutSeconds != 900 || !info.IdleExpiresAt.Equal(h.clock.now.Add(15*time.Minute)) ||
		!info.AbsoluteExpiresAt.Equal(h.clock.now.Add(12*time.Hour)) {
		t.Errorf("%+v", info)
	}
	if !strings.Contains(h.log.String(), "audit: 192.0.2.1 login") {
		t.Errorf("log %q", h.log)
	}
}

func TestTLSUsesTheHostPrefixedSecureCookie(t *testing.T) {
	s := DefaultSettings()
	s.TLSCert, s.TLSKey = "/c.pem", "/k.pem"
	h := newHarness(t, s)
	w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"` + testPassword + `"}`})
	cookie := w.Header().Get("Set-Cookie")
	if !strings.HasPrefix(cookie, "__Host-hb_session=") || !strings.Contains(cookie, "Secure") {
		t.Fatalf("%q", cookie)
	}
	if w.Header().Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS with TLS")
	}
}

func TestWrongPasswordAndMalformedLogin(t *testing.T) {
	h := defaultHarness(t)
	if w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"nope"}`}); w.Code != 401 || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Set-Cookie"))
	}
	if w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"x","extra":1}`}); w.Code != 400 {
		t.Fatalf("unknown field: %d", w.Code)
	}
	if w := h.do(req{method: "POST", path: "/api/login", body: `password=x`, headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}}); w.Code != 415 {
		t.Fatalf("form body: %d", w.Code)
	}
	if !strings.Contains(h.log.String(), "audit: 192.0.2.1 login.failed") {
		t.Errorf("log %q", h.log)
	}
}

func TestNoPasswordSetIs503(t *testing.T) {
	h := defaultHarness(t)
	os.Remove(h.password.Path)
	w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"anything at all"}`})
	if w.Code != 503 || !strings.Contains(w.Body.String(), "backupctl web passwd") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// After five wrong passwords the client gets 429 with Retry-After, even
// with the right password, and the hash is not computed.
func TestLoginThrottleRunsBeforeTheHash(t *testing.T) {
	h := defaultHarness(t)
	for i := 0; i < 5; i++ {
		h.do(req{method: "POST", path: "/api/login", body: `{"password":"wrong"}`})
	}
	// Replace the hash with garbage: a hashing attempt would now give 500.
	os.WriteFile(h.password.Path, []byte("garbage\n"), 0o600)
	w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"` + testPassword + `"}`})
	if w.Code != 429 || w.Header().Get("Retry-After") != "30" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Retry-After"))
	}
	// Another address is not locked out.
	if w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"x"}`, remote: "198.51.100.7:4000"}); w.Code == 429 {
		t.Fatal("other client throttled")
	}
	h.password.Write(testPassword)
	h.clock.add(31 * time.Second)
	if w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"` + testPassword + `"}`}); w.Code != 200 {
		t.Fatalf("after lockout: %d %s", w.Code, w.Body)
	}
}

func TestSessionRequiresCookieAndCSRF(t *testing.T) {
	h := defaultHarness(t)
	if w := h.do(req{method: "GET", path: "/api/session"}); w.Code != 401 {
		t.Fatalf("no cookie: %d", w.Code)
	}
	cookie, csrf := h.login()
	if w := h.do(req{method: "GET", path: "/api/session", cookie: cookie}); w.Code != 200 {
		t.Fatalf("GET: %d", w.Code)
	}
	if w := h.do(req{method: "POST", path: "/api/session/refresh", cookie: cookie}); w.Code != 403 {
		t.Fatalf("POST without CSRF: %d", w.Code)
	}
	if w := h.do(req{method: "POST", path: "/api/session/refresh", cookie: cookie, headers: map[string]string{csrfHeader: "wrong"}}); w.Code != 403 {
		t.Fatalf("POST with wrong CSRF: %d", w.Code)
	}
	if w := h.do(req{method: "POST", path: "/api/session/refresh", cookie: cookie, headers: map[string]string{csrfHeader: csrf}}); w.Code != 200 {
		t.Fatalf("POST with CSRF: %d", w.Code)
	}
	if w := h.do(req{method: "GET", path: "/api/session", cookie: "forged"}); w.Code != 401 {
		t.Fatalf("forged cookie: %d", w.Code)
	}
}

// Only user activity extends the idle timeout; X-HB-Poll requests do not.
func TestIdleTimeoutIgnoresPolling(t *testing.T) {
	h := defaultHarness(t)
	cookie, csrf := h.login()
	poll := map[string]string{pollHeader: "1"}
	for i := 0; i < 2; i++ {
		h.clock.add(7 * time.Minute)
		if w := h.do(req{method: "GET", path: "/api/session", cookie: cookie, headers: poll}); w.Code != 200 {
			t.Fatalf("poll %d: %d", i, w.Code)
		}
	}
	h.clock.add(time.Minute) // 15 minutes without activity
	if w := h.do(req{method: "GET", path: "/api/session", cookie: cookie, headers: poll}); w.Code != 401 {
		t.Fatalf("after idle timeout: %d", w.Code)
	}

	cookie, csrf = h.login()
	for i := 0; i < 3; i++ {
		h.clock.add(10 * time.Minute)
		if w := h.do(req{method: "POST", path: "/api/session/refresh", cookie: cookie, headers: map[string]string{csrfHeader: csrf}}); w.Code != 200 {
			t.Fatalf("refresh %d: %d", i, w.Code)
		}
	}
}

func TestAbsoluteExpiry(t *testing.T) {
	h := defaultHarness(t)
	cookie, csrf := h.login()
	for elapsed := time.Duration(0); elapsed < 12*time.Hour-10*time.Minute; elapsed += 10 * time.Minute {
		h.clock.add(10 * time.Minute)
		if w := h.do(req{method: "POST", path: "/api/session/refresh", cookie: cookie, headers: map[string]string{csrfHeader: csrf}}); w.Code != 200 {
			t.Fatalf("at %v: %d", elapsed, w.Code)
		}
	}
	h.clock.add(10 * time.Minute)
	w := h.do(req{method: "GET", path: "/api/session", cookie: cookie})
	if w.Code != 401 || !strings.Contains(w.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("after 12h: %d %q", w.Code, w.Header().Get("Set-Cookie"))
	}
}

// A new password (web passwd) ends every session.
func TestPasswordChangeEndsSessions(t *testing.T) {
	h := defaultHarness(t)
	cookie, _ := h.login()
	if err := h.password.Write("another long password"); err != nil {
		t.Fatal(err)
	}
	if w := h.do(req{method: "GET", path: "/api/session", cookie: cookie}); w.Code != 401 {
		t.Fatalf("%d", w.Code)
	}
}

func TestLogout(t *testing.T) {
	h := defaultHarness(t)
	cookie, csrf := h.login()
	w := h.do(req{method: "POST", path: "/api/logout", cookie: cookie, headers: map[string]string{csrfHeader: csrf}})
	if w.Code != 204 || !strings.Contains(w.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Set-Cookie"))
	}
	if w := h.do(req{method: "GET", path: "/api/session", cookie: cookie}); w.Code != 401 {
		t.Fatalf("after logout: %d", w.Code)
	}
}

// DNS rebinding: a page on evil.example resolving to 127.0.0.1 sends
// Host: evil.example:8765.
func TestHostHeaderAllowList(t *testing.T) {
	s := DefaultSettings()
	s.TrustedHosts = []string{"backup.lan", "proxy.example:443"}
	h := newHarness(t, s)
	for host, want := range map[string]int{
		"127.0.0.1:8765":       200,
		"localhost:8765":       200,
		"LOCALHOST:8765":       200,
		"[::1]:8765":           200,
		"backup.lan":           200,
		"backup.lan:8765":      200,
		"proxy.example:443":    200,
		"proxy.example":        421,
		"evil.example:8765":    421,
		"127.0.0.1:9999":       421,
		"backup.lan.evil:8765": 421,
	} {
		if w := h.do(req{method: "GET", path: "/api/healthz", host: host}); w.Code != want {
			t.Errorf("Host %q: %d, want %d", host, w.Code, want)
		}
	}
}

// With a wildcard listen address, browsers must use a trusted host.
func TestWildcardListenAcceptsTrustedHostsOnly(t *testing.T) {
	s := DefaultSettings()
	s.Listen, s.AllowRemote, s.TrustedHosts = "0.0.0.0:8765", "insecure", []string{"nas.lan", "192.168.1.5"}
	h := newHarness(t, s)
	for host, want := range map[string]int{
		"nas.lan:8765":     200,
		"192.168.1.5:8765": 200,
		"127.0.0.1:8765":   200,
		"0.0.0.0:8765":     200,
		"10.0.0.9:8765":    421,
	} {
		if w := h.do(req{method: "GET", path: "/api/healthz", host: host}); w.Code != want {
			t.Errorf("Host %q: %d, want %d", host, w.Code, want)
		}
	}
}

func TestCrossOriginWritesAreRefused(t *testing.T) {
	h := defaultHarness(t)
	body := `{"password":"` + testPassword + `"}`
	for name, headers := range map[string]map[string]string{
		"cross-site fetch": {"Sec-Fetch-Site": "cross-site"},
		"same-site fetch":  {"Sec-Fetch-Site": "same-site"},
		"foreign origin":   {"Origin": "http://evil.example"},
		"other port":       {"Origin": "http://127.0.0.1:9999"},
	} {
		if w := h.do(req{method: "POST", path: "/api/login", body: body, headers: headers}); w.Code != 403 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	for name, headers := range map[string]map[string]string{
		"same-origin fetch": {"Sec-Fetch-Site": "same-origin"},
		"own origin":        {"Origin": "http://127.0.0.1:8765"},
		"no headers (curl)": {},
	} {
		if w := h.do(req{method: "POST", path: "/api/login", body: body, headers: headers}); w.Code != 200 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := defaultHarness(t)
	for _, path := range []string{"/", "/api/healthz", "/api/nope"} {
		w := h.do(req{method: "GET", path: path})
		hd := w.Header()
		if !strings.Contains(hd.Get("Content-Security-Policy"), "script-src 'self'") ||
			!strings.Contains(hd.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
			hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "no-referrer" ||
			hd.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: %v", path, hd)
		}
		if strings.HasPrefix(path, "/api/") && hd.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control %q", path, hd.Get("Cache-Control"))
		}
	}
	if w := h.do(req{method: "GET", path: "/api/nope"}); w.Code != 404 || !strings.Contains(w.Body.String(), `"error"`) {
		t.Errorf("unknown API: %d %s", w.Code, w.Body)
	}
}

func TestBodyLimit(t *testing.T) {
	h := defaultHarness(t)
	big := `{"password":"` + strings.Repeat("a", maxLoginBody) + `"}`
	if w := h.do(req{method: "POST", path: "/api/login", body: big}); w.Code != 400 {
		t.Fatalf("%d", w.Code)
	}
}

func TestStaticFilesAndSPAFallback(t *testing.T) {
	h := defaultHarness(t)
	for path, want := range map[string]string{
		"/":                "<title>app</title>",
		"/index.html":      "<title>app</title>",
		"/dashboard":       "<title>app</title>",
		"/services/demo":   "<title>app</title>",
		"/assets/app-1.js": "console.log(1)",
	} {
		w := h.do(req{method: "GET", path: path})
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %q", path, w.Code, w.Body)
		}
	}
	if cc := h.do(req{method: "GET", path: "/assets/app-1.css"}).Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("asset Cache-Control %q", cc)
	}
	if cc := h.do(req{method: "GET", path: "/"}).Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("index Cache-Control %q", cc)
	}
	if w := h.do(req{method: "GET", path: "/assets/app-0.js"}); w.Code != 404 {
		t.Errorf("missing asset: %d", w.Code)
	}
	if w := h.do(req{method: "POST", path: "/", body: "{}"}); w.Code != 405 {
		t.Errorf("POST /: %d", w.Code)
	}
}

// The binary always embeds something: the built app or the placeholder.
func TestEmbeddedWebApp(t *testing.T) {
	app, _ := WebApp()
	data, err := fs.ReadFile(app, "index.html")
	if err != nil || !strings.Contains(strings.ToLower(string(data)), "<html") {
		t.Fatalf("%v %q", err, data)
	}
}

type blockingReader struct {
	reading chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingReader) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.reading) })
	<-b.release
	return 0, io.EOF
}

func TestSlowLoginBodyDoesNotBlockOtherLogins(t *testing.T) {
	h := defaultHarness(t)
	body := &blockingReader{reading: make(chan struct{}), release: make(chan struct{})}
	hr := httptest.NewRequest("POST", "/api/login", body)
	hr.Host = "127.0.0.1:8765"
	hr.RemoteAddr = "198.51.100.10:1234"
	hr.Header.Set("Content-Type", "application/json")
	slowRec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.handler.ServeHTTP(slowRec, hr)
	}()
	<-body.reading

	fast := h.do(req{
		method: "POST",
		path:   "/api/login",
		body:   `{"password":"` + testPassword + `"}`,
		remote: "198.51.100.20:1234",
	})
	if fast.Code != http.StatusOK {
		close(body.release)
		<-done
		t.Fatalf("normal login blocked or failed: %d %s", fast.Code, fast.Body)
	}

	close(body.release)
	<-done
	if slowRec.Code != http.StatusBadRequest {
		t.Fatalf("slow malformed login got %d %s, want 400", slowRec.Code, slowRec.Body)
	}
}
