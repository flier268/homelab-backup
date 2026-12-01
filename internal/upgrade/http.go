package upgrade

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// releaseBaseURL is RELEASE_BASE_URL; tests point it at an httptest server.
var releaseBaseURL = releaseBaseURLDefault

// requestTimeout is urlopen's timeout=30. It is applied per connect, read
// and write (as a socket timeout is), not to the whole transfer, so a large
// archive that keeps arriving is not cut off.
var requestTimeout = 30 * time.Second

// openAsset is replaced by tests (Python's _open); it returns the response
// body of one release asset.
var openAsset = openHTTP

// httpClient is replaced by tests that need another trust store.
var httpClient = defaultClient

func defaultClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone() // keeps proxy variables
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{Timeout: requestTimeout}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &deadlineConn{conn}, nil
	}
	transport.TLSHandshakeTimeout = requestTimeout
	// The digest is over the bytes on the wire: never decode them.
	transport.DisableCompression = true
	return &http.Client{Transport: transport} // redirects: up to 10, as default
}

// deadlineConn gives every Read and Write a fresh deadline.
type deadlineConn struct{ net.Conn }

func (c *deadlineConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(requestTimeout))
	return c.Conn.Read(p)
}

func (c *deadlineConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(requestTimeout))
	return c.Conn.Write(p)
}

// openHTTP ports _open: GET releaseBaseURL/name with the homelab-backup
// User-Agent; any non-2xx status after redirects is an error.
func openHTTP(name string) (io.ReadCloser, error) {
	request, err := http.NewRequest(http.MethodGet, releaseBaseURL+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "homelab-backup/"+currentVersion)
	request.Header.Set("Accept-Encoding", "identity")
	response, err := httpClient().Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		response.Body.Close()
		return nil, fmt.Errorf("download of %s failed: HTTP %s", name, response.Status)
	}
	return response.Body, nil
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
