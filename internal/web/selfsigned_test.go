package web

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func selfSignedReloader(t *testing.T, dir string, s Settings) (*certReloader, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	return newCertReloader(s, filepath.Join(dir, "self-signed.pem"), log.New(&out, "", 0)), &out
}

func served(t *testing.T, c *certReloader) *x509.Certificate {
	t.Helper()
	c.checked = time.Time{}
	cert, err := c.get(nil)
	if err != nil {
		t.Fatal(err)
	}
	return cert.Leaf
}

func TestSelfSignedHandshake(t *testing.T) {
	dir := t.TempDir()
	settings := Settings{Listen: "192.168.1.5:8765", AllowRemote: "true",
		TrustedHosts: []string{"nas.lan", "backup.lan:8443", "[fd00::1]:8765", "備份.lan"}}
	c, out := selfSignedReloader(t, dir, settings)
	leaf := served(t, c)
	if !strings.Contains(out.String(), "tls_cert_file is not set") || !strings.Contains(out.String(), "SHA-256 fingerprint ") {
		t.Errorf("log %q", out)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener = tls.NewListener(listener, &tls.Config{GetCertificate: c.get})
	server := &http.Server{Handler: http.NotFoundHandler()}
	go server.Serve(listener)
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	for _, name := range []string{"localhost", "127.0.0.1", "::1", "192.168.1.5", "nas.lan", "backup.lan", "fd00::1"} {
		conn, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{RootCAs: roots, ServerName: name})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		conn.Close()
	}
	if leaf.IsCA {
		t.Error("the certificate is a CA")
	}
}

func TestSelfSignedIsKeptUntilItMustChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "self-signed.pem")
	settings := Settings{Listen: "192.168.1.5:8765", AllowRemote: "true"}
	start := func(s Settings, now time.Time) *x509.Certificate {
		c, _ := selfSignedReloader(t, dir, s)
		c.now = func() time.Time { return now }
		return served(t, c)
	}
	now := time.Now()
	first := start(settings, now)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	if !start(settings, now).Equal(first) {
		t.Fatal("a restart replaced the certificate")
	}
	settings.TrustedHosts = []string{"nas.lan"}
	second := start(settings, now)
	if second.Equal(first) || second.VerifyHostname("nas.lan") != nil {
		t.Fatal("a new trusted host is missing")
	}
	// A key others could read is not used again.
	os.Chmod(path, 0o644)
	third := start(settings, now)
	if info, _ := os.Stat(path); third.Equal(second) || info.Mode().Perm() != 0o600 {
		t.Fatal("an exposed key was kept")
	}
	os.WriteFile(path, []byte("garbage"), 0o600)
	fourth := start(settings, now)
	if fourth.Equal(third) {
		t.Fatal("garbage")
	}
	if start(settings, fourth.NotAfter.Add(-time.Hour)).Equal(fourth) {
		t.Fatal("not renewed before its end")
	}
	// A running server renews it too.
	c, _ := selfSignedReloader(t, dir, settings)
	running := served(t, c)
	c.now = func() time.Time { return running.NotAfter }
	if served(t, c).Equal(running) {
		t.Fatal("a running server kept an expired certificate")
	}
}

func TestSelfSignedIsUsedWhenItCannotBeStored(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "web")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	c, out := selfSignedReloader(t, dir, Settings{Listen: "192.168.1.5:8765", AllowRemote: "true"})
	if first := served(t, c); !served(t, c).Equal(first) {
		t.Error("the certificate changed while running")
	}
	if !strings.Contains(out.String(), "cannot store the self-signed certificate") || !strings.Contains(out.String(), "suggested action: ") {
		t.Errorf("log %q", out)
	}
}

func TestUnusableCertificateFallsBackToSelfSigned(t *testing.T) {
	dir := t.TempDir()
	settings := Settings{Listen: "127.0.0.1:8765", TLSCert: filepath.Join(dir, "cert.pem"), TLSKey: filepath.Join(dir, "key.pem")}
	c, out := selfSignedReloader(t, dir, settings)
	h := newHarness(t, settings)
	h.server.certs = c
	check := func(when, cn string, hsts bool) {
		t.Helper()
		if got := served(t, c).Subject.CommonName; got != cn {
			t.Errorf("%s: served %q, want %q", when, got, cn)
		}
		w := httptest.NewRecorder()
		r := plainRequest()
		r.Host = "localhost:8765"
		h.server.Handler().ServeHTTP(w, r)
		if got := w.Header().Get("Strict-Transport-Security") != ""; got != hsts {
			t.Errorf("%s: HSTS %v, want %v", when, got, hsts)
		}
	}
	const selfSigned = "homelab-backup self-signed"
	check("missing", selfSigned, false)
	check("still missing", selfSigned, false)
	if n := strings.Count(out.String(), "cannot load the TLS certificate"); n != 1 {
		t.Errorf("logged %d times: %s", n, out)
	}
	os.WriteFile(settings.TLSCert, []byte("garbage"), 0o600)
	os.WriteFile(settings.TLSKey, []byte("garbage"), 0o600)
	check("garbage", selfSigned, false)
	writeCert(t, dir, "real")
	check("valid", "real", true)
	c.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	check("expired", selfSigned, false)
	if !strings.Contains(out.String(), "cert.pem expired on ") {
		t.Errorf("log %s", out)
	}
	c.now = time.Now
	check("valid again", "real", true)
}
