package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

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

const telegramURL = "https://api.telegram.org/bot123:abc/sendMessage?chat_id=42"

func (f *filesFixture) hook(name, kind string) map[string]any {
	return map[string]any{"name": name, "type": kind, "url_file": filepath.Join(f.dir, "etc", "webhook-"+name+".url"), "min_level": "warning"}
}

func webhookNamed(t *testing.T, f *filesFixture, name string) WebhookStatus {
	t.Helper()
	for _, h := range notifications(t, f).Webhooks {
		if h.Name == name {
			return h
		}
	}
	t.Fatalf("no webhook %s", name)
	return WebhookStatus{}
}

func auditText(t *testing.T, f *filesFixture) string {
	t.Helper()
	return f.do(req{method: "GET", path: "/api/audit", cookie: f.cookie}).Body.String()
}

// A webhook is tested with its URL before anything is saved.
func TestWebhookDraftIsTestedWithoutWriting(t *testing.T) {
	f, urlFile := newNotificationsFixture(t)
	before := readFile(t, f.cfg)
	type sent struct {
		draft map[string]any
		text  string
	}
	var got []sent
	prev := sendWebhookDraft
	sendWebhookDraft = func(_ types.GlobalConfig, draft map[string]any, text string) (alerting.TestResult, error) {
		got = append(got, sent{draft, text})
		return alerting.TestResult{}, nil
	}
	t.Cleanup(func() { sendWebhookDraft = prev })

	const path = "/api/notifications/test"
	draft := func(hook map[string]any, url, headers, saved string) fileResult {
		return f.call("POST", path, "", map[string]any{"webhook": hook, "url": url, "headers": headers, "saved": saved})
	}
	if r := draft(f.hook("new", "telegram"), " "+telegramURL+" ", "X-Key: k", ""); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	if len(got) != 1 || got[0].text != telegramURL+"\nX-Key: k\n" || got[0].draft["name"] != "new" {
		t.Fatalf("%+v", got)
	}
	if readFile(t, f.cfg) != before || strings.Contains(auditText(t, f), "bot123") {
		t.Fatal("a test wrote the configuration or logged the URL")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "etc", "webhook-new.url")); !os.IsNotExist(err) {
		t.Fatalf("a test wrote the URL: %v", err)
	}
	for name, r := range map[string]fileResult{
		"no URL":          draft(f.hook("new", "telegram"), "", "", ""),
		"bad URL":         draft(f.hook("new", "telegram"), "https://api.telegram.org/bot123:abc/sendMessage", "", ""),
		"headers only":    draft(f.hook("ops", "telegram"), "", "X-Key: k", "ops"),
		"another file":    draft(f.hook("other", "telegram"), "", "", "ops"),
		"unsupported":     draft(f.hook("new", "irc"), telegramURL, "", ""),
		"script protocol": draft(f.hook("new", "generic"), "javascript:alert(1)", "", ""),
	} {
		if r.Code != 422 || len(r.Problems) != 1 || strings.Contains(r.Problems[0], "bot123") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// An edited webhook without a new URL uses the saved file, also renamed.
	renamed := f.hook("renamed", "telegram")
	renamed["url_file"] = urlFile
	if r := draft(renamed, "", "", "ops"); r.Code != 200 || len(got) != 2 || got[1].text != "" {
		t.Fatalf("%+v %+v", r, got)
	}
}

func TestSavedWebhookTest(t *testing.T) {
	f, _ := newNotificationsFixture(t)
	prev := sendWebhookTest
	sendWebhookTest = func(_ types.GlobalConfig, name string) ([]alerting.TestResult, error) {
		if name == "all" {
			return []alerting.TestResult{{Name: name, Err: fmt.Errorf("URL file is unusable: %w",
				errs.NewRemediableCommand("mode 0644", "sudo", "chmod", "600", "--", "/etc/x.url"))}}, nil
		}
		return []alerting.TestResult{{Name: name}}, nil
	}
	t.Cleanup(func() { sendWebhookTest = prev })
	for _, tc := range []struct {
		name string
		code int
		want string
	}{
		{"ops", 200, `{"ok":true,"error":null}`},
		{"all", 200, `{"ok":false,"error":"URL file is unusable: mode 0644","suggested_command":"sudo chmod 600 -- /etc/x.url"}`},
		{"nope", 404, `{"error":"no webhook named 'nope' in alert.webhooks"}`},
	} {
		w := f.do(req{method: "POST", path: "/api/notifications/webhooks/" + tc.name + "/test", cookie: f.cookie,
			headers: map[string]string{csrfHeader: f.csrf}})
		if w.Code != tc.code || strings.TrimSpace(w.Body.String()) != tc.want {
			t.Errorf("%s: %d %s", tc.name, w.Code, w.Body)
		}
	}
}

func TestWebhookSaveWritesURLAndEntry(t *testing.T) {
	f, urlFile := newNotificationsFixture(t)
	base := readFile(t, f.cfg)
	const hooks = "/api/notifications/webhooks"
	headers := "Authorization: Bearer tok\r\nX-Team: ops\n"
	if r := f.call("POST", hooks, "", webhookDraft{Webhook: f.hook("new", "telegram"), URL: telegramURL, Headers: headers}); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	newFile := filepath.Join(f.dir, "etc", "webhook-new.url")
	if got := readFile(t, newFile); got != telegramURL+"\nAuthorization: Bearer tok\nX-Team: ops\n" {
		t.Fatalf("%q", got)
	}
	if info, _ := os.Stat(newFile); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	if got := readFile(t, f.cfg); !strings.HasPrefix(got, base) || strings.Contains(got, "bot123") {
		t.Fatalf("%s", got)
	}
	if body := f.do(req{method: "GET", path: "/api/notifications", cookie: f.cookie}).Body.String(); strings.Contains(body, "Bearer") {
		t.Fatal("a header leaked")
	}

	// Nothing is written when the name is taken, the URL is missing or the
	// URL file belongs to something else.
	after := readFile(t, f.cfg)
	taken := f.hook("again", "telegram")
	taken["url_file"] = newFile
	overConfig := f.hook("again", "telegram")
	overConfig["url_file"] = f.cfg
	foreign := f.hook("again", "telegram")
	foreign["url_file"] = filepath.Join(f.dir, "etc", "secret")
	os.WriteFile(foreign["url_file"].(string), []byte("hunter2\n"), 0o600)
	dup := f.hook("new", "telegram")
	dup["url_file"] = filepath.Join(f.dir, "etc", "dup.url")
	for name, d := range map[string]webhookDraft{
		"duplicate":   {Webhook: dup, URL: telegramURL},
		"no URL":      {Webhook: f.hook("again", "telegram")},
		"taken file":  {Webhook: taken, URL: telegramURL},
		"config.yaml": {Webhook: overConfig, URL: telegramURL},
		"other file":  {Webhook: foreign, URL: telegramURL},
	} {
		if r := f.call("POST", hooks, "", d); r.Code != 422 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if readFile(t, f.cfg) != after || readFile(t, newFile) != telegramURL+"\nAuthorization: Bearer tok\nX-Team: ops\n" ||
		readFile(t, foreign["url_file"].(string)) != "hunter2\n" {
		t.Fatal("a refused webhook was written")
	}
	if _, err := os.Stat(dup["url_file"].(string)); !os.IsNotExist(err) {
		t.Fatal("the URL of a refused webhook was written")
	}

	// An edit without a URL keeps the file; a rename keeps url_file.
	hook := webhookNamed(t, f, "new")
	edit := f.hook("renamed", "telegram")
	edit["url_file"], edit["enabled"] = newFile, false
	if r := f.call("PUT", hooks+"/new", hook.Version, webhookDraft{Webhook: edit}); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	if got := webhookNamed(t, f, "renamed"); got.Enabled || !got.URLFile.Exists || *got.URLFile.Path != newFile {
		t.Fatalf("%+v", got)
	}
	// A kept URL must suit a new type.
	os.WriteFile(urlFile, []byte("https://example.org/h\n"), 0o600)
	ops := f.hook("all", "generic")
	if r := f.call("PUT", hooks+"/all", webhookNamed(t, f, "all").Version, webhookDraft{Webhook: ops, URL: "https://example.org/h"}); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	ops["type"] = "telegram"
	if r := f.call("PUT", hooks+"/all", webhookNamed(t, f, "all").Version, webhookDraft{Webhook: ops}); r.Code != 422 || !strings.Contains(r.Problems[0], "chat_id") {
		t.Fatalf("%+v", r)
	}

	// Deleting leaves the URL file unless asked.
	if r := f.call("DELETE", hooks+"/all", webhookNamed(t, f, "all").Version, nil); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	readFile(t, filepath.Join(f.dir, "etc", "webhook-all.url"))
	if r := f.call("DELETE", hooks+"/renamed?url_file=1", webhookNamed(t, f, "renamed").Version, nil); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	if left, _ := filepath.Glob(newFile + "*"); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
	if strings.Contains(auditText(t, f), "bot123") {
		t.Fatal("the URL is in the audit log")
	}
}

// Tabs that edit config.yaml at the same time never undo each other: a
// webhook write keeps what another tab saved, and the editor's older
// whole file is refused.
func TestWebhookSaveAndOtherTabs(t *testing.T) {
	f, _ := newNotificationsFixture(t)
	const hooks = "/api/notifications/webhooks"
	get := func() string {
		return strings.Trim(f.do(req{method: "GET", path: "/api/config", cookie: f.cookie}).Header().Get("ETag"), `"`)
	}
	editorTag, editorText := get(), readFile(t, f.cfg)
	opsTab := webhookNamed(t, f, "ops")

	// Another tab saves other settings while the webhook form is open.
	changed := "# mine\n" + strings.Replace(editorText, "host_id: a", "host_id: b # note", 1)
	if r := f.call("PUT", "/api/config", editorTag, fileWrite{Content: changed}); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	if r := f.call("POST", hooks, "", webhookDraft{Webhook: f.hook("new", "generic"), URL: "https://example.org/h"}); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	got := readFile(t, f.cfg)
	if !strings.HasPrefix(got, changed) {
		t.Fatalf("other settings changed:\n%s", got)
	}
	// The editor tab opened before that cannot drop the new webhook.
	if r := f.call("PUT", "/api/config", editorTag, fileWrite{Content: editorText}); r.Code != 412 || readFile(t, f.cfg) != got {
		t.Fatalf("%+v", r)
	}
	// An untouched webhook keeps its version; a changed one is a conflict.
	edit := f.hook("ops", "telegram")
	edit["min_level"] = "info"
	if r := f.call("PUT", hooks+"/ops", opsTab.Version, webhookDraft{Webhook: edit, URL: telegramURL}); r.Code != 200 {
		t.Fatalf("%+v", r)
	}
	now := readFile(t, f.cfg)
	for _, method := range []string{"PUT", "DELETE"} {
		if r := f.call(method, hooks+"/ops", opsTab.Version, webhookDraft{Webhook: edit}); r.Code != 412 {
			t.Fatalf("%s: %+v", method, r)
		}
	}
	if readFile(t, f.cfg) != now {
		t.Fatal("a stale write changed the file")
	}
}

func TestWebhookSaveUnderLockAndRollback(t *testing.T) {
	f, _ := newNotificationsFixture(t)
	const hooks = "/api/notifications/webhooks"
	before := readFile(t, f.cfg)
	draft := webhookDraft{Webhook: f.hook("new", "generic"), URL: "https://example.org/h"}
	newFile := filepath.Join(f.dir, "etc", "webhook-new.url")
	os.MkdirAll(filepath.Dir(f.lockFile), 0o700)
	fd, err := unix.Open(f.lockFile, unix.O_RDWR|unix.O_CREAT, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	r := f.call("POST", hooks, "", draft)
	unix.Close(fd)
	if _, err := os.Stat(newFile); r.Code != 409 || !os.IsNotExist(err) || readFile(t, f.cfg) != before {
		t.Fatalf("%+v %v", r, err)
	}

	// config.yaml cannot be written: the URL file is put back.
	other := filepath.Join(f.dir, "urls")
	os.Mkdir(other, 0o700)
	etc := filepath.Dir(f.cfg)
	newFile = filepath.Join(other, "new.url")
	draft.Webhook["url_file"] = newFile
	os.Chmod(etc, 0o500)
	t.Cleanup(func() { os.Chmod(etc, 0o700) })
	r = f.call("POST", hooks, "", draft)
	if _, err := os.Stat(newFile); r.Code != 500 || !os.IsNotExist(err) || readFile(t, f.cfg) != before {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestEditWebhook(t *testing.T) {
	head := "# top\nversion: 1\nhost_id: a # host\nrepository: /r\n"
	entry := map[string]any{"name": "n", "type": "custom", "url_file": "/n.url", "enabled": false,
		"events": []any{"unit.failed"}, "body": "{\n  \"t\": {{json .title}}\n# not a comment\n\n}"}
	item := func(pad string) string {
		return pad + "- name: \"n\"\n" + pad + "  type: \"custom\"\n" + pad + "  url_file: \"/n.url\"\n" +
			pad + "  events: [\"unit.failed\"]\n" + pad + "  enabled: false\n" + pad + "  body: |-\n" +
			pad + "    {\n" + pad + "      \"t\": {{json .title}}\n" + pad + "    # not a comment\n\n" + pad + "    }\n"
	}
	list := "alert:\n  max_lock_age: 13h # age\n  webhooks: # hooks\n    # first\n    - name: a\n      type: slack\n      url_file: /a.url\n\n" +
		"    # second\n    - type: custom\n      name: b\n      url_file: /b.url\n      body: |\n        # x\n        y\n  # tail\n  max_success_age: 36h\n\n# check\ncheck:\n  read_data_subset: 5%\n"
	a := "    - name: a\n      type: slack\n      url_file: /a.url\n"
	b := "    - type: custom\n      name: b\n      url_file: /b.url\n      body: |\n        # x\n        y\n"
	for _, tc := range []struct {
		name, in string
		index    int
		entry    map[string]any
		want     string
	}{
		{"no alert", head, 0, entry, head + "alert:\n  webhooks:\n" + item("    ")},
		{"no final newline", strings.TrimSuffix(head, "\n"), 0, entry, head + "alert:\n  webhooks:\n" + item("    ")},
		{"null alert", head + "alert:\ncheck: {}\n", 0, entry, head + "alert:\n  webhooks:\n" + item("    ") + "check: {}\n"},
		{"empty alert", head + "alert: {} # c\n", 0, entry, head + "alert: # c\n  webhooks:\n" + item("    ")},
		{"no webhooks", head + "alert:\n    max_lock_age: 13h\n", 0, entry, head + "alert:\n    webhooks:\n" + item("      ") + "    max_lock_age: 13h\n"},
		{"empty list", head + "alert:\n  webhooks: []\n  max_lock_age: 13h\n", 0, entry, head + "alert:\n  webhooks:\n" + item("    ") + "  max_lock_age: 13h\n"},
		{"append", head + list, 2, entry, head + strings.Replace(list, b, b+item("    "), 1)},
		{"replace first", head + list, 0, entry, head + strings.Replace(list, a, item("    "), 1)},
		{"replace last", head + list, 1, entry, head + strings.Replace(list, b, item("    "), 1)},
		{"remove first", head + list, 0, nil, head + strings.Replace(list, a, "", 1)},
		{"remove last", head + list, 1, nil, head + strings.Replace(list, b, "", 1)},
		{"unindented dashes", head + "alert:\n  webhooks:\n  - name: a\n    type: slack\n    url_file: /a.url\n  max_lock_age: 13h\n", 1, entry,
			head + "alert:\n  webhooks:\n  - name: a\n    type: slack\n    url_file: /a.url\n" + item("  ") + "  max_lock_age: 13h\n"},
		{"remove only", head + "alert:\n  webhooks:\n    - name: a\n      type: slack\n      url_file: /a.url\n", 0, nil, head + "alert:\n  webhooks:\n"},
	} {
		got, err := editWebhook(tc.in, tc.index, tc.entry)
		if err != nil || got != tc.want {
			t.Errorf("%s: %v\n%s", tc.name, err, got)
		}
	}
	// A layout it cannot edit is refused, never guessed at.
	for _, in := range []string{
		"alert:\n  webhooks: [{name: a, type: slack, url_file: /a.url}]\n",
		"alert: {max_lock_age: 13h}\n",
		"x: &x\n  webhooks:\n    - {name: a, type: slack, url_file: /a.url}\nalert: *x\n",
	} {
		if got, err := editWebhook(head+in, 0, entry); err == nil {
			t.Errorf("accepted:\n%s", got)
		}
	}
}

// A URL file the sender would refuse shows the error and the command
// that fixes it.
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
