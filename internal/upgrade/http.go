package upgrade

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// Python's urllib.error classes. URLError and HTTPError are OSError
// subclasses, which is why upgrade() wraps them in "upgrade failed: ...".
var (
	URLError  = errs.NewKind("URLError", errs.OSError)
	HTTPError = errs.NewKind("HTTPError", URLError)
)

// releaseBaseURL is RELEASE_BASE_URL; tests point it at an httptest server.
var releaseBaseURL = releaseBaseURLDefault

// requestTimeout is urlopen's timeout=30. As in Python it is a socket
// timeout, applied to every connect, send and receive, not a deadline for
// the whole transfer.
var requestTimeout = 30 * time.Second

// openAsset is replaced by tests (Python's _open); it returns the response
// body of one release asset.
var openAsset = openHTTP

// httpClient builds the client for one request; tests replace it to trust a
// test server's certificate.
var httpClient = defaultClient

func defaultClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&dialer{timeout: requestTimeout}).DialContext
	transport.TLSHandshakeTimeout = requestTimeout
	// urllib sends "Accept-Encoding: identity" and never decodes bodies;
	// the digest is over the bytes on the wire.
	transport.DisableCompression = true
	// urllib speaks HTTP/1.1 only; this also keeps the server's reason
	// phrase available for the HTTP error text.
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	return &http.Client{Transport: transport}
}

// dialer returns connections whose every Read and Write gets a fresh
// deadline, the effect of a socket timeout.
type dialer struct{ timeout time.Duration }

func (d *dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: d.timeout, KeepAlive: 30 * time.Second}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &deadlineConn{Conn: conn, timeout: d.timeout}, nil
}

type deadlineConn struct {
	net.Conn
	timeout time.Duration
}

func (c *deadlineConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	return c.Conn.Read(p)
}

func (c *deadlineConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.timeout))
	return c.Conn.Write(p)
}

// openHTTP ports _open: GET RELEASE_BASE_URL/name with the homelab-backup
// User-Agent, redirects followed, any non-2xx status an HTTPError.
func openHTTP(name string) (io.ReadCloser, error) {
	request, err := http.NewRequest(http.MethodGet, releaseBaseURL+"/"+name, nil)
	if err != nil {
		return nil, errs.New(errs.ValueError, err.Error())
	}
	request.Header.Set("User-Agent", "homelab-backup/"+currentVersion)
	request.Header.Set("Accept-Encoding", "identity")
	response, err := httpClient().Do(request)
	if err != nil {
		return nil, requestError(err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		response.Body.Close()
		reason := strings.TrimSpace(strings.TrimPrefix(response.Status, fmt.Sprint(response.StatusCode)))
		if reason == "" {
			reason = http.StatusText(response.StatusCode)
		}
		return nil, errs.New(HTTPError, fmt.Sprintf("HTTP Error %d: %s", response.StatusCode, reason))
	}
	return &body{response.Body}, nil
}

// body maps errors from reading the response to the ones Python raises.
type body struct{ io.ReadCloser }

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	switch {
	case err == nil || err == io.EOF:
		return n, err
	case errors.Is(err, io.ErrUnexpectedEOF):
		// http.client's read(amt) returns what it got when the peer closes
		// a Content-Length body early; the digest check then fails.
		return n, io.EOF
	}
	return n, readError(err)
}

// readError is the OSError Python raises from a failed socket read.
func readError(err error) error {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errs.New(errs.TimeoutError, "timed out")
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errs.OSErrorFor(errno)
	}
	return errs.New(errs.OSError, err.Error())
}

// sslSuffix stands for CPython's "(_ssl.c:NNNN)" source position, which
// depends on the Python and OpenSSL build and cannot be reproduced.
const sslSuffix = " (_ssl.c:1000)"

// requestError maps a failure of the request to what http.client/urllib
// raise. do_open wraps errors from connecting and sending in URLError
// ("<urlopen error ...>") but lets errors from reading the response status
// line (timeouts, resets, "Remote end closed connection without response")
// propagate as plain OSErrors. Go reports both kinds through one error, so
// the phase is judged from the failing operation (dial, TLS, write versus
// read). Either way the result is an OSError and upgrade() reports it as
// "upgrade failed: <text>".
func requestError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err // urllib does not name the method and URL
	}
	var opErr *net.OpError
	var netErr net.Error
	var dnsErr *net.DNSError
	var errno syscall.Errno
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	wrapped := func(text string) error { return errs.New(URLError, "<urlopen error "+text+">") }
	isOp := errors.As(err, &opErr)
	switch {
	case errors.As(err, &unknownAuthority):
		return wrapped("[SSL: CERTIFICATE_VERIFY_FAILED] certificate verify failed: unable to get local issuer certificate" + sslSuffix)
	case errors.As(err, &hostname):
		return wrapped(fmt.Sprintf("[SSL: CERTIFICATE_VERIFY_FAILED] certificate verify failed: Hostname mismatch, certificate is not valid for '%s'.%s", hostname.Host, sslSuffix))
	case errors.As(err, &invalid):
		if invalid.Reason == x509.Expired {
			return wrapped("[SSL: CERTIFICATE_VERIFY_FAILED] certificate verify failed: certificate has expired" + sslSuffix)
		}
		return wrapped("[SSL: CERTIFICATE_VERIFY_FAILED] certificate verify failed: " + invalid.Error() + sslSuffix)
	case strings.Contains(err.Error(), "TLS handshake timeout"):
		return wrapped("_ssl.c:994: The handshake operation timed out")
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return wrapped("[Errno -2] Name or service not known")
	case errors.As(err, &dnsErr) && (dnsErr.IsTimeout || dnsErr.IsTemporary):
		return wrapped("[Errno -3] Temporary failure in name resolution")
	case errors.As(err, &netErr) && netErr.Timeout():
		if isOp && opErr.Op == "read" {
			return errs.New(errs.TimeoutError, "timed out") // from getresponse()
		}
		return wrapped("timed out")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errs.New(errs.ConnectionResetError, "Remote end closed connection without response")
	case errors.As(err, &errno):
		if isOp && opErr.Op == "read" {
			return errs.OSErrorFor(errno)
		}
		return wrapped(errs.OSErrorFor(errno).Error())
	}
	return wrapped(err.Error())
}

// makeTempDir is tempfile.TemporaryDirectory(prefix=...): a new 0700
// directory under the temporary directory.
func makeTempDir() (string, error) {
	dir, err := os.MkdirTemp("", tempPrefix)
	if err != nil {
		return "", errs.FromOS(err)
	}
	return dir, nil
}
