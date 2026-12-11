package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/restore"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/types"
)

func TestDestructiveTasksNeedConfirmationAndPassword(t *testing.T) {
	h, cookie, csrf, exec := taskHarness(t)
	h.server.loadConfig = func() (types.GlobalConfig, error) {
		return types.GlobalConfig{"restore_root": "/var/lib/homelab-backup/restores"}, nil
	}
	const id = "20261203-110000-000000001"
	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"kind":"restore-apply","services":["web"],"restore_id":"` + id + `","confirm":"web"}`, 403},
		{`{"kind":"restore-apply","services":["web"],"restore_id":"` + id + `","confirm":"web","admin_password":"wrong password!"}`, 403},
		{`{"kind":"restore-apply","services":["web"],"restore_id":"` + id + `","admin_password":"` + testPassword + `"}`, 422},
		{`{"kind":"restore-apply","services":["web"],"restore_id":"` + id + `","confirm":"db","admin_password":"` + testPassword + `"}`, 422},
		{`{"kind":"restore-apply","services":["web"],"restore_id":"../x","confirm":"web","admin_password":"` + testPassword + `"}`, 400},
		{`{"kind":"snapshot-delete","services":["web"],"snapshot":"latest","confirm":"web","admin_password":"` + testPassword + `"}`, 400},
		{`{"kind":"restore-clean","targets":["all"],"confirm":"web","admin_password":"` + testPassword + `"}`, 422},
	} {
		if code, body := h.post("/api/tasks", tc.body, cookie, csrf); code != tc.code {
			t.Errorf("%s: %d %v", tc.body, code, body)
		}
	}
	if len(exec.launched) != 0 {
		t.Fatalf("launched %v", exec.launched)
	}
	// A wrong password is a 403 (not 401: the browser stays signed in) and
	// counts towards the sign-in throttle.
	if !strings.Contains(h.log.String(), "task.confirm.failed") {
		t.Errorf("audit: %s", h.log)
	}

	code, created := h.post("/api/tasks", `{"kind":"restore-apply","services":["web"],"restore_id":"`+id+`","start":true,"confirm":" web ","admin_password":"`+testPassword+`"}`, cookie, csrf)
	if code != 201 || strings.Join(toStrings(created["argv"]), " ") != "restore apply web /var/lib/homelab-backup/restores/web/"+id+" --yes --start" {
		t.Fatalf("%d %v", code, created)
	}
	spec, _ := os.ReadFile(filepath.Join(StateDir, "tasks", created["id"].(string), "spec.json"))
	if strings.Contains(string(spec), testPassword) {
		t.Fatal("the password was stored with the task")
	}
	h.server.SetExecutor(&fakeExecutor{})
	for _, dir := range listDirs(t, filepath.Join(StateDir, "tasks")) {
		os.WriteFile(filepath.Join(StateDir, "tasks", dir, "result.json"), []byte(`{"exit_code":0,"finished_at":"2026-12-03T12:00:00Z"}`), 0o600)
	}
	code, created = h.post("/api/tasks", `{"kind":"restore-clean","targets":["all"],"confirm":"delete","admin_password":"`+testPassword+`"}`, cookie, csrf)
	if code != 201 || strings.Join(toStrings(created["argv"]), " ") != "restore clean --all --yes" {
		t.Fatalf("%d %v", code, created)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func listDirs(t *testing.T, dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestRestoresList(t *testing.T) {
	h := defaultHarness(t)
	cookie, _ := h.login()
	root := filepath.Join(t.TempDir(), "restores")
	for _, d := range []string{"web/20261201-100000-000000001", "web/20261203-090000-000000002", "db/20261202-100000-000000003", "web/junk", "BAD NAME/20261201-100000-000000001"} {
		os.MkdirAll(filepath.Join(root, d), 0o700)
	}
	h.server.loadConfig = func() (types.GlobalConfig, error) { return types.GlobalConfig{"restore_root": root}, nil }
	w := h.do(req{method: "GET", path: "/api/restores", cookie: cookie})
	var out struct {
		Restores []DownloadedRestore `json:"restores"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || len(out.Restores) != 3 || out.Restores[0].ID != "20261203-090000-000000002" || out.Restores[0].Service != "web" ||
		out.Restores[0].CreatedAt == nil || out.Restores[0].CreatedAt.Hour() != 9 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestRestoreManifestReview(t *testing.T) {
	h := defaultHarness(t)
	cookie, _ := h.login()
	h.server.loadConfig = func() (types.GlobalConfig, error) { return types.GlobalConfig{"restore_root": "/r"}, nil }
	var asked []string
	h.server.reviewManifest = func(_ types.GlobalConfig, service, dir string) (restore.ManifestReview, error) {
		asked = append(asked, service+" "+dir)
		if service == "gone" {
			return restore.ManifestReview{}, errs.Failedf("restored snapshot does not contain /r/gone/x/_meta/backup.yaml")
		}
		return restore.ManifestReview{Service: service, Content: "service: web\n", SHA256: strings.Repeat("ab", 32), Target: "/srv/stacks/web/backup.yaml"}, nil
	}
	w := h.do(req{method: "GET", path: "/api/restores/web/20261203-090000-000000002/manifest", cookie: cookie})
	var out restore.ManifestReview
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out.Content != "service: web\n" || out.Target != "/srv/stacks/web/backup.yaml" || out.Installed ||
		len(asked) != 1 || asked[0] != "web /r/web/20261203-090000-000000002" {
		t.Fatalf("%d %s %v", w.Code, w.Body, asked)
	}
	if w := h.do(req{method: "GET", path: "/api/restores/gone/20261203-090000-000000002/manifest", cookie: cookie}); w.Code != 422 ||
		!strings.Contains(w.Body.String(), "does not contain") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/api/restores/web/junk/manifest", "/api/restores/BAD%20NAME/20261203-090000-000000002/manifest"} {
		if w := h.do(req{method: "GET", path: path, cookie: cookie}); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := h.do(req{method: "GET", path: "/api/restores/web/20261203-090000-000000002/manifest"}); w.Code != 401 {
		t.Errorf("without a session: %d", w.Code)
	}
}

func TestInstallManifestTaskNeedsConfirmationAndTheReviewedDigest(t *testing.T) {
	h, cookie, csrf, exec := taskHarness(t)
	h.server.loadConfig = func() (types.GlobalConfig, error) {
		return types.GlobalConfig{"restore_root": "/var/lib/homelab-backup/restores"}, nil
	}
	const id = "20261203-110000-000000001"
	sha := strings.Repeat("ab", 32)
	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"kind":"restore-install-manifest","services":["web"],"restore_id":"` + id + `","sha256":"` + sha + `","confirm":"web"}`, 403},
		{`{"kind":"restore-install-manifest","services":["web"],"restore_id":"` + id + `","sha256":"` + sha + `","confirm":"delete","admin_password":"` + testPassword + `"}`, 422},
		{`{"kind":"restore-install-manifest","services":["web"],"restore_id":"` + id + `","confirm":"web","admin_password":"` + testPassword + `"}`, 400},
		{`{"kind":"restore-install-manifest","services":["web"],"restore_id":"../x","sha256":"` + sha + `","confirm":"web","admin_password":"` + testPassword + `"}`, 400},
		{`{"kind":"restore-apply","services":["web"],"restore_id":"` + id + `","sha256":"` + sha + `","confirm":"web","admin_password":"` + testPassword + `"}`, 400},
	} {
		if code, body := h.post("/api/tasks", tc.body, cookie, csrf); code != tc.code {
			t.Errorf("%s: %d %v", tc.body, code, body)
		}
	}
	if len(exec.launched) != 0 {
		t.Fatalf("launched %v", exec.launched)
	}
	code, created := h.post("/api/tasks", `{"kind":"restore-install-manifest","services":["web"],"restore_id":"`+id+`","sha256":"`+sha+`","confirm":"web","admin_password":"`+testPassword+`"}`, cookie, csrf)
	want := "restore install-manifest web /var/lib/homelab-backup/restores/web/" + id + " --sha256 " + sha + " --yes"
	if code != 201 || strings.Join(toStrings(created["argv"]), " ") != want {
		t.Fatalf("%d %v", code, created)
	}
}

func TestUnitLog(t *testing.T) {
	h := defaultHarness(t)
	cookie, _ := h.login()
	run := runner.Func(nil)
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "2026-12-03T03:00:01+00:00 host backupctl[1]: backup ok\n"}, nil)
	h.server.run = run
	w := h.do(req{method: "GET", path: "/api/units/homelab-backup.timer/log?lines=50", cookie: cookie})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "backup ok") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := strings.Join(fake.Argvs()[0], " "); got != "journalctl --unit homelab-backup.service --lines 50 --no-pager --output short-iso --quiet" {
		t.Errorf("argv %q", got)
	}
	for path, code := range map[string]int{
		"/api/units/sshd.service/log":                     404,
		"/api/units/homelab-backup-notify@.service/log":   404,
		"/api/units/homelab-backup.service/log?lines=0":   400,
		"/api/units/homelab-backup.service/log?lines=9e9": 400,
	} {
		if w := h.do(req{method: "GET", path: path, cookie: cookie}); w.Code != code {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	settings := DefaultSettings()
	settings.TrustedHosts = []string{"backup.example.com"}
	var err error
	if settings, err = ParseSettings("listen: 127.0.0.1:8765\ntrusted_hosts: [backup.example.com]\ntrusted_proxies: [127.0.0.1, 10.0.0.0/8]\n", "web.yaml"); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, settings)
	login := func(remote string, headers map[string]string) (int, string) {
		w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"wrong password!"}`, remote: remote, headers: headers, host: "backup.example.com"})
		return w.Code, w.Header().Get("Set-Cookie")
	}
	// Failures are counted per real client: the proxy's own address is
	// never locked out by one client.
	for i := 0; i < 5; i++ {
		login("127.0.0.1:5000", map[string]string{"X-Forwarded-For": "203.0.113.9, 10.1.2.3"})
	}
	if code, _ := login("127.0.0.1:5000", map[string]string{"X-Forwarded-For": "203.0.113.9"}); code != 429 {
		t.Fatalf("the client is not throttled: %d", code)
	}
	if code, _ := login("127.0.0.1:5000", map[string]string{"X-Forwarded-For": "198.51.100.7"}); code != 401 {
		t.Fatalf("another client behind the proxy is throttled: %d", code)
	}
	// A spoofed left part does not help: the rightmost untrusted hop counts.
	if code, _ := login("127.0.0.1:5000", map[string]string{"X-Forwarded-For": "1.2.3.4, 203.0.113.9"}); code != 429 {
		t.Fatalf("spoofed X-Forwarded-For: %d", code)
	}
	// Not from a trusted proxy: the headers are ignored.
	if code, _ := login("192.0.2.50:5000", map[string]string{"X-Forwarded-For": "198.51.100.7"}); code != 401 {
		t.Fatalf("untrusted: %d", code)
	}
	if !strings.Contains(h.log.String(), "audit: 203.0.113.9 login.failed") {
		t.Errorf("audit: %s", h.log)
	}
	// HTTPS at the proxy: Secure, __Host- cookie and HSTS.
	w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"` + testPassword + `"}`, remote: "10.0.0.2:1",
		headers: map[string]string{"X-Forwarded-For": "198.51.100.8", "X-Forwarded-Proto": "https"}, host: "backup.example.com"})
	if c := w.Header().Get("Set-Cookie"); w.Code != 200 || !strings.HasPrefix(c, "__Host-hb_session=") || !strings.Contains(c, "Secure") ||
		w.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("%d %q", w.Code, c)
	}
	_, c := login("192.0.2.50:5000", map[string]string{"X-Forwarded-Proto": "https"})
	if strings.Contains(c, "Secure") {
		t.Errorf("an untrusted client chose https: %q", c)
	}
	for _, bad := range []string{"trusted_proxies: [nope]\n", "trusted_proxies: 10.0.0.0/8\n", "trusted_proxies: [10.0.0.0/33]\n"} {
		if _, err := ParseSettings(bad, "web.yaml"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func writeCert(t *testing.T, dir, cn string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	os.WriteFile(filepath.Join(dir, "cert.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(filepath.Join(dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600)
}

func TestCertificateReload(t *testing.T) {
	dir := t.TempDir()
	writeCert(t, dir, "first")
	settings := Settings{TLSCert: filepath.Join(dir, "cert.pem"), TLSKey: filepath.Join(dir, "key.pem")}
	c := newCertReloader(settings, filepath.Join(dir, "self-signed.pem"), log.New(io.Discard, "", 0))
	cn := func() string {
		cert, _ := c.get(&tls.ClientHelloInfo{})
		parsed, _ := x509.ParseCertificate(cert.Certificate[0])
		return parsed.Subject.CommonName
	}
	if cn() != "first" {
		t.Fatal("first")
	}
	// A broken renewal keeps the old certificate.
	os.WriteFile(filepath.Join(dir, "cert.pem"), []byte("garbage"), 0o600)
	c.checked = time.Time{}
	if cn() != "first" {
		t.Fatal("broken renewal replaced the certificate")
	}
	writeCert(t, dir, "second")
	future := time.Now().Add(time.Minute)
	os.Chtimes(filepath.Join(dir, "cert.pem"), future, future)
	c.checked = time.Time{}
	if cn() != "second" {
		t.Fatal("renewal not loaded")
	}
}

func plainRequest() *http.Request { return httptest.NewRequest("GET", "/", nil) }
