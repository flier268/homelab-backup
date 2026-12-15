package alerting

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

type sent struct{ target, body string }

// fakeSend replaces the transport and records what would be sent.
func fakeSend(t *testing.T, err error) *[]sent {
	t.Helper()
	var got []sent
	prev := send
	send = func(target string, body []byte) error {
		got = append(got, sent{target, string(body)})
		return err
	}
	t.Cleanup(func() { send = prev })
	return &got
}

func captureErr(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	return &errOut
}

func urlConfig(t *testing.T, content string, mode os.FileMode) (types.GlobalConfig, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notify-url")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return types.GlobalConfig{"alert": map[string]any{"notify_url_file": path}}, path
}

func TestHealthchecksFailAndSuccessEndpoints(t *testing.T) {
	for _, tc := range []struct {
		url, text string
		ok        bool
		want      string
	}{
		{"https://hc-ping.com/uuid\n", "備份 failed", false, "https://hc-ping.com/uuid/fail"},
		{"https://hc-ping.com/uuid\n", "Title\n\nbody", true, "https://hc-ping.com/uuid"},
		{"https://hc.example.org/ping/abc/\n", "x", false, "https://hc.example.org/ping/abc/fail"},
	} {
		got := fakeSend(t, nil)
		c, _ := urlConfig(t, tc.url, 0o600)
		if !Notify(c, tc.text, tc.ok) {
			t.Fatalf("%s: not delivered", tc.url)
		}
		if len(*got) != 1 || (*got)[0] != (sent{tc.want, tc.text}) {
			t.Fatalf("%s: %+v", tc.url, *got)
		}
	}
}

func TestHealthchecksURLsAreRecognised(t *testing.T) {
	for _, u := range []string{"https://hc-ping.com/uuid", "https://eu.hc-ping.com/uuid", "https://hc.example.org/ping/abc"} {
		if !IsHealthchecksURL(u) {
			t.Errorf("%s refused", u)
		}
	}
	for _, u := range []string{"https://ntfy.sh/topic", "https://nothc-ping.com/uuid", "https://example.org/hooks/abc"} {
		if IsHealthchecksURL(u) {
			t.Errorf("%s accepted", u)
		}
	}
}

func TestNonHealthchecksURLIsRefusedAndNothingIsSent(t *testing.T) {
	got := fakeSend(t, nil)
	errOut := captureErr(t)
	c, path := urlConfig(t, "https://ntfy.sh/secret-topic\n", 0o600)
	if NotificationURL(c) != "" || Notify(c, "text", false) {
		t.Fatal("accepted")
	}
	s := errOut.String()
	if len(*got) != 0 || !strings.Contains(s, "WARNING") || !strings.Contains(s, "only healthchecks ping URLs") ||
		!strings.Contains(s, path) || strings.Contains(s, "secret-topic") {
		t.Fatalf("sent=%v stderr=%q", *got, s)
	}
}

func TestNoURLConfiguredIsAQuietNoop(t *testing.T) {
	got := fakeSend(t, nil)
	errOut := captureErr(t)
	if NotificationURL(types.GlobalConfig{}) != "" || Notify(types.GlobalConfig{}, "x", true) {
		t.Fatal("delivered")
	}
	if len(*got) != 0 || errOut.Len() != 0 {
		t.Fatal("not quiet")
	}
}

func TestDeliveryFailureIsOnlyAWarning(t *testing.T) {
	const secret = "https://hc-ping.com/secret-uuid"
	fakeSend(t, io.ErrUnexpectedEOF)
	errOut := captureErr(t)
	c, _ := urlConfig(t, secret+"\n", 0o600)
	if Notify(c, "x", false) {
		t.Fatal("delivered")
	}
	if s := errOut.String(); !strings.HasPrefix(s, "WARNING: notification delivery failed") || strings.Contains(s, "secret-uuid") {
		t.Fatal(s)
	}
}

func TestURLIsReadFromProtectedFile(t *testing.T) {
	c, _ := urlConfig(t, "\n  https://hc-ping.com/uuid  \nignored\n", 0o600)
	if got := NotificationURL(c); got != "https://hc-ping.com/uuid" {
		t.Fatal(got)
	}
	errOut := captureErr(t)
	c, _ = urlConfig(t, "not a url", 0o600)
	if NotificationURL(c) != "" || !strings.Contains(errOut.String(), "https URL") {
		t.Fatal(errOut.String())
	}
	errOut.Reset()
	missing := types.GlobalConfig{"alert": map[string]any{"notify_url_file": filepath.Join(t.TempDir(), "absent")}}
	if NotificationURL(missing) != "" || !strings.Contains(errOut.String(), "is missing") {
		t.Fatal(errOut.String())
	}
}

func TestPlainHTTPURLIsRejected(t *testing.T) {
	errOut := captureErr(t)
	c, _ := urlConfig(t, "http://hc-ping.com/secret-uuid\n", 0o600)
	if NotificationURL(c) != "" {
		t.Fatal("accepted")
	}
	if s := errOut.String(); !strings.Contains(s, "https") || strings.Contains(s, "secret-uuid") {
		t.Fatal(s)
	}
}

func TestPrivateURLFileIsAccepted(t *testing.T) {
	c, _ := urlConfig(t, "https://hc-ping.com/secret-uuid\n", 0o600)
	if got := NotificationURL(c); got != "https://hc-ping.com/secret-uuid" {
		t.Fatal(got)
	}
}

func TestGroupOrWorldReadableURLFileIsRefused(t *testing.T) {
	for _, mode := range []os.FileMode{0o640, 0o644, 0o604} {
		errOut := captureErr(t)
		c, _ := urlConfig(t, "https://hc-ping.com/secret-uuid\n", mode)
		if NotificationURL(c) != "" {
			t.Fatalf("%o accepted", mode)
		}
		s := errOut.String()
		if !strings.Contains(s, "WARNING: notification URL file is unusable") || !strings.Contains(s, "group/others") ||
			strings.Contains(s, "secret-uuid") {
			t.Fatalf("%o: %q", mode, s)
		}
	}
}

// The real transport: POST, content type, body and status handling.
func TestPostRequestAndStatus(t *testing.T) {
	status := http.StatusOK
	var method, ctype, body string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, ctype, body = r.Method, r.Header.Get("Content-Type"), string(b)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	prev := client
	client = srv.Client()
	t.Cleanup(func() { client = prev })

	if err := post(srv.URL+"/ping/x/fail", []byte("備份 failed")); err != nil {
		t.Fatal(err)
	}
	if method != "POST" || ctype != "text/plain; charset=utf-8" || body != "備份 failed" {
		t.Fatalf("%s %q %q", method, ctype, body)
	}
	status = http.StatusInternalServerError
	err := post(srv.URL+"/ping/x", nil)
	if err == nil || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("500: %v", err)
	}
	srv.Close()
	if err := post(srv.URL, nil); err == nil || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("closed server: %v", err)
	}
}

func TestInvalidUTF8BodyIsReplaced(t *testing.T) {
	got := fakeSend(t, nil)
	c, _ := urlConfig(t, "https://hc-ping.com/u\n", 0o600)
	Notify(c, "a\xffb", true)
	if (*got)[0].body != "a�b" {
		t.Fatalf("%q", (*got)[0].body)
	}
}

// A test is a log event: it must not change the state of the check.
func TestHealthchecksTestOnlyLogs(t *testing.T) {
	status, reply := 200, "OK"
	var paths []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	defer server.Close()
	prev := client
	client = server.Client()
	t.Cleanup(func() { client = prev })
	target := server.URL + "/ping/secret/"
	if err := TestHealthchecks(target); err != nil || len(paths) != 1 || paths[0] != "/ping/secret/log" {
		t.Fatalf("%v %v", err, paths)
	}
	for _, tc := range []struct {
		status int
		reply  string
	}{{200, "OK (not found)"}, {200, "OK (rate limited)"}, {404, "not found"}} {
		status, reply = tc.status, tc.reply
		if err := TestHealthchecks(target); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	for _, raw := range []string{"", "http://hc-ping.com/secret", "https://example.org/secret", "https://hc-ping.com/secret?create=1"} {
		if err := TestHealthchecks(raw); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: %v", raw, err)
		}
	}
	if len(paths) != 4 {
		t.Errorf("sent %v", paths)
	}
}
