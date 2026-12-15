package alerting

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// NotifyTimeout is NOTIFY_TIMEOUT_SECONDS.
const NotifyTimeout = 10 * time.Second

// client is replaced by tests (httptest).
var client = &http.Client{Timeout: NotifyTimeout}

// IsHealthchecksURL reports whether raw looks like a healthchecks ping URL.
func IsHealthchecksURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "hc-ping.com" || strings.HasSuffix(host, ".hc-ping.com") ||
		strings.Contains(u.EscapedPath(), "/ping/")
}

// CheckHealthchecksURL reports why raw cannot be used as the ping URL,
// without repeating it. It is stricter than delivery: /fail and /log are
// appended to the URL, so a query would break them.
func CheckHealthchecksURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Scheme != "https" || u.Host == "":
		return errs.Invalidf("the healthchecks URL must be an https URL")
	case !IsHealthchecksURL(raw):
		return errs.Invalidf("not a healthchecks ping URL: only hc-ping.com, or a self-hosted path containing /ping/, is supported")
	case u.RawQuery != "" || u.Fragment != "":
		return errs.Invalidf("the healthchecks URL must not have a query or fragment")
	}
	return nil
}

// ReadHealthchecksURL returns the ping URL in the file at path (the first
// non-empty line), which must be root-owned and private.
func ReadHealthchecksURL(path string) (string, error) {
	text, err := security.ReadControlText(path, security.ControlFileOptions{Private: true})
	if err != nil {
		return "", err
	}
	raw := firstLine(text)
	return raw, CheckHealthchecksURL(raw)
}

// TestHealthchecks sends a log event to the ping URL raw. Unlike a success
// or /fail ping it leaves the state of the check as it is, so a test can
// neither raise an alarm nor hide one.
func TestHealthchecks(raw string) error {
	if err := CheckHealthchecksURL(raw); err != nil {
		return err
	}
	reply, err := postReply(strings.TrimRight(raw, "/")+"/log", []byte("homelab-backup: test"))
	if err != nil {
		return err
	}
	// Some healthchecks endpoints answer an unknown check with 200.
	if strings.Contains(reply, "not found") {
		return errs.Failedf("healthchecks does not know this check")
	}
	if strings.Contains(reply, "rate limited") {
		return errs.Failedf("healthchecks limited the rate of requests; try again in a minute")
	}
	return nil
}

// firstLine is the first non-empty line of text, trimmed.
func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

func warn(format string, args ...any) {
	fmt.Fprintf(stdio.Err, "WARNING: "+format+"\n", args...)
}

// NotificationURL returns the ping URL read from alert.notify_url_file. It
// returns "" when nothing is configured or the file is unusable (after a
// WARNING); the URL itself is never printed.
func NotificationURL(c types.GlobalConfig) string {
	alert, _ := c["alert"].(map[string]any)
	path, _ := alert["notify_url_file"].(string)
	if path == "" {
		return ""
	}
	// Private: the URL is a secret, so the file must be mode 0600 or stricter.
	text, err := security.ReadControlText(path, security.ControlFileOptions{Private: true})
	if err != nil {
		if errs.Is(err, errs.NotFound) {
			warn("notification URL file is missing: %s", path)
		} else {
			warn("notification URL file is unusable: %s: %s", path, err.Error()+errs.Suggestion(err))
		}
		return ""
	}
	raw := firstLine(text)
	if u, err := url.Parse(raw); err != nil || u.Scheme != "https" || u.Host == "" {
		warn("notification URL file does not contain an https URL: %s", path)
		return ""
	}
	if !IsHealthchecksURL(raw) {
		warn("notification URL file does not contain a healthchecks ping URL: %s; "+
			"only healthchecks ping URLs (hc-ping.com, or a self-hosted path containing "+
			"/ping/) are supported, nothing is sent", path)
		return ""
	}
	return raw
}

// post sends one request. Its errors never contain the URL.
func post(target string, body []byte) error {
	_, err := postReply(target, body)
	return err
}

// postReply is post that also returns the start of the reply.
func postReply(target string, body []byte) (string, error) {
	// A SIGINT cancels the request.
	ctx, cancel := errs.InterruptContext()
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(body)))
	if err != nil {
		return "", fmt.Errorf("bad request")
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := client.Do(req)
	if err != nil {
		if errs.InterruptPending() {
			return "", errs.TakeInterrupt()
		}
		return "", fmt.Errorf("request failed")
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	return string(reply), nil
}

// send is replaced by tests that only look at the target and body.
var send = post

// Notify sends one healthchecks ping and returns true when delivered. ok sends
// a success ping; otherwise text goes to <url>/fail. Delivery problems are
// warnings, never errors.
func Notify(c types.GlobalConfig, text string, ok bool) bool {
	u := NotificationURL(c)
	if u == "" {
		return false
	}
	target := strings.TrimRight(u, "/")
	if !ok {
		target += "/fail"
	}
	if err := send(target, []byte(strings.ToValidUTF8(text, "�"))); err != nil {
		// An interrupt is not a delivery problem; Notify returns no error,
		// so the interrupt stays pending.
		if errs.KeepPending(err) {
			return false
		}
		warn("notification delivery failed: %v", err)
		return false
	}
	return true
}
