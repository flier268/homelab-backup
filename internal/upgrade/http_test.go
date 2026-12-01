package upgrade

import (
	"bytes"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// httpUpgrade runs Upgrade() against baseURL with the real HTTP code and a
// fake installer. It returns stdout and the error.
func httpUpgrade(t *testing.T, baseURL string) (string, error) {
	t.Helper()
	previousVersion, previousBase := currentVersion, releaseBaseURL
	currentVersion, releaseBaseURL = "1.2.3", baseURL
	t.Cleanup(func() { currentVersion, releaseBaseURL = previousVersion, previousBase })
	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
		return runner.Result{Argv: argv}, nil
	}
	var out bytes.Buffer
	restore := stdio.Swap(&out, nil)
	defer restore()
	err := Upgrade()
	return out.String(), err
}

func TestHTTPRequestsCarryUserAgentAndFollowRedirects(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	sums := checksums(archive, "9.9.9")

	var mu sync.Mutex
	type seen struct{ path, agent, encoding string }
	var requests []seen
	record := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, seen{r.URL.Path, r.Header.Get("User-Agent"), r.Header.Get("Accept-Encoding")})
	}
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		switch r.URL.Path {
		case "/object/sums":
			w.Write(sums)
		case "/object/archive":
			w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer objects.Close()
	// GitHub redirects release downloads to another host.
	releases := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		switch r.URL.Path {
		case "/dl/SHA256SUMS":
			http.Redirect(w, r, objects.URL+"/object/sums", http.StatusFound)
		case "/dl/homelab-backup-9.9.9.tar.gz":
			http.Redirect(w, r, objects.URL+"/object/archive", http.StatusMovedPermanently)
		default:
			http.NotFound(w, r)
		}
	}))
	defer releases.Close()

	out, err := httpUpgrade(t, releases.URL+"/dl")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out, "Upgraded homelab-backup 1.2.3 -> 9.9.9.\n") {
		t.Fatalf("stdout %q", out)
	}
	wantPaths := []string{"/dl/SHA256SUMS", "/object/sums", "/dl/homelab-backup-9.9.9.tar.gz", "/object/archive"}
	if len(requests) != len(wantPaths) {
		t.Fatalf("requests %v", requests)
	}
	for i, r := range requests {
		if r.path != wantPaths[i] {
			t.Errorf("request %d path %q, want %q", i, r.path, wantPaths[i])
		}
		if r.agent != "homelab-backup/1.2.3" {
			t.Errorf("request %d User-Agent %q (must also survive the redirect)", i, r.agent)
		}
		if r.encoding != "identity" {
			t.Errorf("request %d Accept-Encoding %q", i, r.encoding)
		}
	}
}

func TestHTTPErrorStatusText(t *testing.T) {
	for status, want := range map[int]string{
		404: "upgrade failed: HTTP Error 404: Not Found",
		500: "upgrade failed: HTTP Error 500: Internal Server Error",
		304: "upgrade failed: HTTP Error 304: Not Modified",
		403: "upgrade failed: HTTP Error 403: Forbidden",
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))
		_, err := httpUpgrade(t, server.URL)
		server.Close()
		assertUpgradeError(t, err, "^"+want+"$")
	}
}

func TestHTTPBodyIsHashedAsSentNotDecoded(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "SHA256SUMS") {
			w.Write(checksums(archive, "9.9.9"))
			return
		}
		w.Header().Set("Content-Encoding", "gzip") // a hostile or confused server
		w.Write(archive)
	}))
	defer server.Close()
	if _, err := httpUpgrade(t, server.URL); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPTruncatedBodyIsADigestMismatch(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "SHA256SUMS") {
			w.Write(checksums(archive, "9.9.9"))
			return
		}
		w.Header().Set("Content-Length", "100000")
		w.Write(archive[:20])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	_, err := httpUpgrade(t, server.URL)
	assertUpgradeError(t, err, "SHA-256 mismatch")
}

func TestHTTPTimeoutAppliesToEachOperationNotTheWholeTransfer(t *testing.T) {
	previous := requestTimeout
	requestTimeout = 300 * time.Millisecond
	t.Cleanup(func() { requestTimeout = previous })

	archive := releaseArchive(t, "9.9.9", []entry{
		file("homelab-backup-9.9.9/install.sh", "#!/bin/bash\n"),
		file("homelab-backup-9.9.9/pad", strings.Repeat("0123456789", 4000)),
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "SHA256SUMS") {
			w.Write(checksums(archive, "9.9.9"))
			return
		}
		// Five pauses of 150 ms: longer than the timeout in total, each
		// shorter than it.
		const parts = 6
		size := (len(archive) + parts - 1) / parts
		for i := 0; i < len(archive); i += size {
			end := min(i+size, len(archive))
			w.Write(archive[i:end])
			w.(http.Flusher).Flush()
			time.Sleep(150 * time.Millisecond)
		}
	}))
	defer server.Close()
	start := time.Now()
	_, err := httpUpgrade(t, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 600*time.Millisecond {
		t.Fatal("test did not exceed the timeout in total")
	}
}

func TestHTTPTimeoutWaitingForTheResponse(t *testing.T) {
	previous := requestTimeout
	requestTimeout = 100 * time.Millisecond
	t.Cleanup(func() { requestTimeout = previous })
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer server.Close()
	defer close(release)
	_, err := httpUpgrade(t, server.URL)
	assertUpgradeError(t, err, `^upgrade failed: timed out$`)
}

func TestHTTPTimeoutWhileReadingTheBody(t *testing.T) {
	previous := requestTimeout
	requestTimeout = 100 * time.Millisecond
	t.Cleanup(func() { requestTimeout = previous })
	archive := releaseArchive(t, "9.9.9", nil)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "SHA256SUMS") {
			w.Write(checksums(archive, "9.9.9"))
			return
		}
		w.Header().Set("Content-Length", "100000")
		w.Write(archive[:10])
		w.(http.Flusher).Flush()
		<-release
	}))
	defer server.Close()
	defer close(release)
	_, err := httpUpgrade(t, server.URL)
	assertUpgradeError(t, err, `^upgrade failed: timed out$`)
	if !errs.Is(err, UpgradeError) {
		t.Fatal(err)
	}
}

func TestHTTPConnectionRefused(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	_, err := httpUpgrade(t, url)
	assertUpgradeError(t, err, `^upgrade failed: <urlopen error \[Errno 111\] Connection refused>$`)
}

func TestHTTPUntrustedCertificate(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	_, err := httpUpgrade(t, server.URL)
	assertUpgradeError(t, err,
		`^upgrade failed: <urlopen error \[SSL: CERTIFICATE_VERIFY_FAILED\] certificate verify failed: unable to get local issuer certificate \(_ssl\.c:\d+\)>$`)
}

func TestRequestErrorPhases(t *testing.T) {
	timeout := os.ErrDeadlineExceeded
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"connect timeout": {&url.Error{Op: "Get", URL: "https://x", Err: &net.OpError{Op: "dial", Err: timeout}},
			"<urlopen error timed out>"},
		"response timeout": {&url.Error{Err: &net.OpError{Op: "read", Err: timeout}}, "timed out"},
		"reset while reading the response": {&url.Error{Err: &net.OpError{Op: "read", Err: syscall.ECONNRESET}},
			"[Errno 104] Connection reset by peer"},
		"closed without response": {&url.Error{Err: io.EOF}, "Remote end closed connection without response"},
		"dns": {&url.Error{Err: &net.OpError{Op: "dial", Err: &net.DNSError{IsNotFound: true}}},
			"<urlopen error [Errno -2] Name or service not known>"},
		"tls handshake timeout": {&url.Error{Err: errors.New("net/http: TLS handshake timeout")},
			"<urlopen error _ssl.c:994: The handshake operation timed out>"},
		"expired": {&url.Error{Err: x509.CertificateInvalidError{Reason: x509.Expired}},
			"<urlopen error [SSL: CERTIFICATE_VERIFY_FAILED] certificate verify failed: certificate has expired (_ssl.c:1000)>"},
	} {
		t.Run(name, func(t *testing.T) {
			err := requestError(tc.err)
			if err.Error() != tc.want || !errs.Is(err, errs.OSError) {
				t.Fatalf("%s %q, want %q", errs.KindOf(err).Name(), err, tc.want)
			}
		})
	}
}
