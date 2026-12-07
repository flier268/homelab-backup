package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/types"
)

func newNotificationsFixture(t *testing.T) (*filesFixture, string) {
	f := newFilesFixture(t)
	urlFile := filepath.Join(f.dir, "etc", "webhook-ops.url")
	text := f.configText("a") + "alert:\n  webhooks:\n" +
		"    - name: ops\n      type: telegram\n      url_file: " + urlFile + "\n      min_level: error\n" +
		"    - name: all\n      type: generic\n      url_file: " + filepath.Join(f.dir, "etc", "webhook-all.url") + "\n      events: [backup.failed]\n"
	if err := os.WriteFile(f.cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return f, urlFile
}

func notifications(t *testing.T, f *filesFixture) Notifications {
	t.Helper()
	w := f.do(req{method: "GET", path: "/api/notifications", cookie: f.cookie})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "bot123") {
		t.Fatalf("the URL leaked: %s", w.Body)
	}
	var out Notifications
	json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func TestWebhookURLIsWriteOnlyAndTestable(t *testing.T) {
	f, urlFile := newNotificationsFixture(t)
	n := notifications(t, f)
	if n.ConfigError != nil || len(n.Webhooks) != 2 {
		t.Fatalf("%+v", n)
	}
	ops, all := n.Webhooks[0], n.Webhooks[1]
	if ops.Name != "ops" || ops.Type != "telegram" || ops.MinLevel != "error" || ops.URLFile.Exists || !ops.Enabled ||
		all.MinLevel != "warning" || strings.Join(all.Events, ",") != "backup.failed" {
		t.Fatalf("%+v", n.Webhooks)
	}

	path := "/api/notifications/webhooks/ops/url"
	if got := f.call("PUT", path, absentETag, webhookURLWrite{URL: "https://api.telegram.org/bot123:abc/sendMessage"}); got.Code != 422 ||
		!strings.Contains(strings.Join(got.Problems, " "), "chat_id") {
		t.Fatalf("%+v", got)
	}
	if got := f.call("PUT", path, absentETag, webhookURLWrite{URL: "javascript:alert(1)"}); got.Code != 422 {
		t.Fatalf("%+v", got)
	}
	secret := "https://api.telegram.org/bot123:abc/sendMessage?chat_id=42"
	if got := f.call("PUT", path, absentETag, webhookURLWrite{URL: " " + secret + " "}); got.Code != 200 {
		t.Fatalf("%+v", got)
	}
	if data, _ := os.ReadFile(urlFile); string(data) != secret+"\n" {
		t.Fatalf("%q", data)
	}
	if info, _ := os.Stat(urlFile); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	n = notifications(t, f)
	if !n.Webhooks[0].URLFile.Exists {
		t.Fatalf("%+v", n.Webhooks[0])
	}
	// A stale version is refused.
	if got := f.call("PUT", path, absentETag, webhookURLWrite{URL: secret}); got.Code != 412 {
		t.Fatalf("%+v", got)
	}
	if got := f.call("PUT", "/api/notifications/webhooks/nope/url", absentETag, webhookURLWrite{URL: secret}); got.Code != 404 {
		t.Fatalf("%+v", got)
	}

	var tested []string
	prev := sendWebhookTest
	sendWebhookTest = func(_ types.GlobalConfig, name string) ([]alerting.TestResult, error) {
		tested = append(tested, name)
		if name == "all" {
			return []alerting.TestResult{{Name: name, Err: fmt.Errorf("URL file is unusable: %w",
				errs.NewRemediableCommand("mode 0644", "sudo", "chmod", "600", "--", "/etc/x.url"))}}, nil
		}
		return []alerting.TestResult{{Name: name}}, nil
	}
	t.Cleanup(func() { sendWebhookTest = prev })
	for _, tc := range []struct{ name, want string }{
		{"ops", `{"ok":true,"error":null}`},
		{"all", `{"ok":false,"error":"URL file is unusable: mode 0644","suggested_command":"sudo chmod 600 -- /etc/x.url"}`},
	} {
		w := f.do(req{method: "POST", path: "/api/notifications/webhooks/" + tc.name + "/test", cookie: f.cookie,
			headers: map[string]string{csrfHeader: f.csrf}})
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != tc.want {
			t.Errorf("%s: %d %s", tc.name, w.Code, w.Body)
		}
	}
	if strings.Join(tested, ",") != "ops,all" {
		t.Fatal(tested)
	}

	// The editor tests an unsaved draft; the server keeps the saved url_file.
	var drafts []map[string]any
	prevDraft := sendWebhookDraft
	sendWebhookDraft = func(_ types.GlobalConfig, draft map[string]any) (alerting.TestResult, error) {
		drafts = append(drafts, draft)
		if draft["type"] == "irc" {
			return alerting.TestResult{}, errors.New("alert.webhooks[0] (all).type must be one of ...")
		}
		return alerting.TestResult{Name: "all"}, nil
	}
	t.Cleanup(func() { sendWebhookDraft = prevDraft })
	w := f.do(req{method: "POST", path: "/api/notifications/webhooks/all/test", cookie: f.cookie,
		headers: map[string]string{csrfHeader: f.csrf},
		body:    `{"webhook": {"name": "renamed", "type": "custom", "body": "{{.title}}"}}`})
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"ok":true,"error":null}` || drafts[0]["name"] != "all" {
		t.Fatalf("%d %s %v", w.Code, w.Body, drafts)
	}
	w = f.do(req{method: "POST", path: "/api/notifications/webhooks/all/test", cookie: f.cookie,
		headers: map[string]string{csrfHeader: f.csrf}, body: `{"webhook": {"type": "irc"}}`})
	if w.Code != 422 || !strings.Contains(w.Body.String(), "must be one of") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestWebhookURLFileKeepsSecretHeaders(t *testing.T) {
	f, _ := newNotificationsFixture(t)
	path := "/api/notifications/webhooks/all/url"
	allFile := filepath.Join(f.dir, "etc", "webhook-all.url")
	if got := f.call("PUT", path, absentETag, webhookURLWrite{URL: "https://example.org/h", Headers: "not a header"}); got.Code != 422 ||
		!strings.Contains(strings.Join(got.Problems, " "), "is not a") {
		t.Fatalf("%+v", got)
	}
	if got := f.call("PUT", path, absentETag, webhookURLWrite{URL: "https://example.org/h",
		Headers: "Authorization: Bearer tok\r\nX-Team: ops\n"}); got.Code != 200 {
		t.Fatalf("%+v", got)
	}
	if data, _ := os.ReadFile(allFile); string(data) != "https://example.org/h\nAuthorization: Bearer tok\nX-Team: ops\n" {
		t.Fatalf("%q", data)
	}
	if strings.Contains(f.do(req{method: "GET", path: "/api/notifications", cookie: f.cookie}).Body.String(), "Bearer") {
		t.Fatal("a header leaked")
	}
}

// A URL file the sender would refuse shows the error and the command
// that fixes it (DEVELOPMENT.md: permission checks say how to fix them).
func TestWebhookURLFilePermissionShowsTheFix(t *testing.T) {
	f, urlFile := newNotificationsFixture(t)
	if err := os.WriteFile(urlFile, []byte("https://api.telegram.org/bot123:abc/sendMessage?chat_id=42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := notifications(t, f); n.Webhooks[0].URLFile.Error != nil {
		t.Fatalf("%+v", n.Webhooks[0].URLFile)
	}
	if err := os.Chmod(urlFile, 0o644); err != nil {
		t.Fatal(err)
	}
	got := notifications(t, f).Webhooks[0].URLFile
	if got.Error == nil || !strings.Contains(*got.Error, "group/others") ||
		got.SuggestedCommand != "sudo chmod 600 -- "+urlFile {
		t.Fatalf("%+v", got)
	}
}

// Errors that reach the browser keep the security check's fix.
func TestConfigErrorsCarryTheFix(t *testing.T) {
	f, _ := newNotificationsFixture(t)
	if err := os.Chmod(f.cfg, 0o666); err != nil {
		t.Fatal(err)
	}
	n := notifications(t, f)
	if n.ConfigError == nil || n.ConfigFix == nil || !strings.Contains(n.ConfigFix.SuggestedCommand, "chmod go-w -- "+f.cfg) {
		t.Fatalf("%+v %+v", n.ConfigError, n.ConfigFix)
	}
	w := f.do(req{method: "POST", path: "/api/notifications/webhooks/ops/test", cookie: f.cookie,
		headers: map[string]string{csrfHeader: f.csrf}})
	var body apiError
	json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 503 || !strings.HasPrefix(body.Error, "the configuration cannot be loaded: ") ||
		body.SuggestedCommand != n.ConfigFix.SuggestedCommand {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
