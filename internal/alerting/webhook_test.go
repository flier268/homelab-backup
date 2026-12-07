package alerting

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/types"
)

type sentRequest struct {
	request
	payload map[string]any
}

// fakeWebhooks replaces the transport; fail maps a URL to its error.
func fakeWebhooks(t *testing.T, fail map[string]error) *[]sentRequest {
	t.Helper()
	var mu sync.Mutex
	var got []sentRequest
	prev := sendWebhook
	sendWebhook = func(r request) error {
		mu.Lock()
		defer mu.Unlock()
		s := sentRequest{request: r}
		_ = json.Unmarshal(r.Body, &s.payload)
		got = append(got, s)
		return fail[r.URL]
	}
	t.Cleanup(func() { sendWebhook = prev })
	return &got
}

func fixedNow(t *testing.T) {
	t.Helper()
	prev := now
	now = func() time.Time { return time.Date(2026, 12, 7, 3, 4, 5, 0, time.UTC) }
	t.Cleanup(func() { now = prev })
}

// urlFile writes a private URL file and returns its path.
func urlFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook.url")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func hooksConfig(hooks ...map[string]any) types.GlobalConfig {
	list := make([]any, len(hooks))
	for i, h := range hooks {
		list[i] = h
	}
	return types.GlobalConfig{"host_id": "server-a", "alert": map[string]any{"webhooks": list}}
}

func TestValidateWebhooks(t *testing.T) {
	good := map[string]any{"name": "ops", "type": "discord", "url_file": "/etc/x"}
	hooks, err := ValidateWebhooks([]any{good, map[string]any{
		"name": "teams-1", "type": "teams", "url_file": "/etc/y", "min_level": "error",
		"events": []any{"backup.failed", "backup.failed", "unit.failed"}, "enabled": false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if hooks[0].MinLevel != Warning || !hooks[0].Enabled || hooks[0].Events != nil {
		t.Errorf("defaults: %+v", hooks[0])
	}
	if hooks[1].MinLevel != Error || hooks[1].Enabled || strings.Join(hooks[1].Events, ",") != "backup.failed,unit.failed" {
		t.Errorf("explicit: %+v", hooks[1])
	}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for key, value := range good {
			m[key] = value
		}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	for _, tc := range []struct {
		value any
		want  string
	}{
		{"x", "must be a list"},
		{[]any{"x"}, "must be a mapping"},
		{[]any{with("bogus", 1)}, "unsupported alert.webhooks[0] fields: [bogus]"},
		{[]any{with("name", nil)}, ".name must be"},
		{[]any{with("name", "bad name")}, ".name must be"},
		{[]any{with("name", false)}, ".name must be a string; quote it"},
		{[]any{good, good}, "used by another webhook"},
		{[]any{with("type", "irc")}, ".type must be one of discord, slack, teams"},
		{[]any{with("url_file", "relative")}, ".url_file must be an absolute path"},
		{[]any{with("min_level", "debug")}, ".min_level must be one of info, warning, error"},
		{[]any{with("events", "backup.failed")}, ".events must be a list"},
		{[]any{with("events", []any{"backup.started"})}, "unknown event backup.started"},
		{[]any{with("enabled", "yes")}, ".enabled must be true or false"},
	} {
		if _, err := ValidateWebhooks(tc.value); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: got %v, want %q", tc.value, err, tc.want)
		}
	}
}

func TestWantsFiltersByLevelEventsAndEnabled(t *testing.T) {
	h := Webhook{MinLevel: Warning, Enabled: true}
	if h.Wants(Event{Name: EventBackupSuccess, Level: Info}) || !h.Wants(Event{Name: EventStatusAlert, Level: Warning}) ||
		!h.Wants(Event{Name: EventBackupFailed, Level: Error}) {
		t.Error("min_level filter")
	}
	h.Events = []string{EventUnitFailed}
	if h.Wants(Event{Name: EventBackupFailed, Level: Error}) || !h.Wants(Event{Name: EventUnitFailed, Level: Error}) {
		t.Error("events filter")
	}
	h.Enabled = false
	if h.Wants(Event{Name: EventUnitFailed, Level: Error}) || !h.Wants(Event{Name: EventTest, Level: Info}) {
		t.Error("enabled filter; test events ignore filters")
	}
}

func TestEmitWithoutWebhooksIsSilent(t *testing.T) {
	errOut := captureErr(t)
	got := fakeWebhooks(t, nil)
	for _, c := range []types.GlobalConfig{{}, {"alert": map[string]any{"notify_url_file": "/x"}}} {
		if n := Emit(c, NewEvent(EventBackupFailed, "t", "m", "svc")); n != 0 {
			t.Errorf("delivered %d", n)
		}
	}
	if len(*got) != 0 || errOut.Len() != 0 {
		t.Errorf("sent %v, stderr %q", *got, errOut.String())
	}
}

func TestEmitSendsOnlyToMatchingWebhooksAndWarnsWithoutURL(t *testing.T) {
	fixedNow(t)
	errOut := captureErr(t)
	errorsOnly := urlFile(t, "\n https://discord.com/api/webhooks/1/secret-token \n")
	everything := urlFile(t, "https://hooks.slack.com/services/T/B/secret2\n")
	broken := urlFile(t, "https://example.org/broken-secret\n")
	got := fakeWebhooks(t, map[string]error{"https://example.org/broken-secret": errors.New("HTTP status 500")})
	c := hooksConfig(
		map[string]any{"name": "errors", "type": "discord", "url_file": errorsOnly, "min_level": "error"},
		map[string]any{"name": "all", "type": "slack", "url_file": everything, "min_level": "info"},
		map[string]any{"name": "broken", "type": "generic", "url_file": broken, "min_level": "info"},
		map[string]any{"name": "off", "type": "generic", "url_file": "/missing", "min_level": "info", "enabled": false},
	)
	if n := Emit(c, NewEvent(EventBackupSuccess, "ok", "", "svc")); n != 1 {
		t.Errorf("info delivered to %d", n)
	}
	if len(*got) != 2 || errOut.String() != "WARNING: webhook broken (generic) delivery failed for backup.success: HTTP status 500\n" {
		t.Errorf("sent %d, stderr %q", len(*got), errOut.String())
	}
	*got = nil
	if n := Emit(c, NewEvent(EventBackupFailed, "bad", "boom", "svc")); n != 2 || len(*got) != 3 {
		t.Errorf("error delivered to %d of %d", n, len(*got))
	}
	if strings.Contains(errOut.String(), "secret") {
		t.Errorf("URL leaked: %q", errOut.String())
	}

	errOut.Reset()
	gone := filepath.Join(t.TempDir(), "hook")
	missing := hooksConfig(map[string]any{"name": "gone", "type": "ntfy", "url_file": gone})
	if Emit(missing, NewEvent(EventUnitFailed, "t", "", "")) != 0 ||
		!strings.Contains(errOut.String(), "WARNING: webhook gone (ntfy) delivery failed for unit.failed: URL file is missing: "+gone) {
		t.Errorf("stderr %q", errOut.String())
	}
}

func TestWebhookURLMustBePrivateAndHTTP(t *testing.T) {
	path := urlFile(t, "ftp://example.org/x\n")
	if _, _, err := ReadWebhookURL(Webhook{Type: TypeGeneric, URLFile: path}); err == nil || !strings.Contains(err.Error(), "http or https URL") {
		t.Errorf("scheme: %v", err)
	}
	if err := os.WriteFile(path, []byte("https://api.telegram.org/botX/sendMessage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadWebhookURL(Webhook{Type: TypeTelegram, URLFile: path}); err == nil || !strings.Contains(err.Error(), "chat_id") {
		t.Errorf("telegram: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadWebhookURL(Webhook{Type: TypeGeneric, URLFile: path}); err == nil || !strings.Contains(err.Error(), "unusable") {
		t.Errorf("mode 0644 accepted: %v", err)
	}
}

func TestPayloadFormats(t *testing.T) {
	fixedNow(t)
	ev := NewEvent(EventBackupFailed, "homelab-backup on server-a: backup of web failed", "restic exited 1\nline 2", "web")
	render := func(kind, target string) (request, map[string]any) {
		t.Helper()
		r, err := buildRequest(Webhook{Type: kind}, target, "server-a", ev)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if r.ContentType == "application/json" {
			if err := json.Unmarshal(r.Body, &payload); err != nil {
				t.Fatal(err)
			}
		}
		return r, payload
	}

	_, discord := render(TypeDiscord, "https://discord.com/api/webhooks/1/x")
	embed := discord["embeds"].([]any)[0].(map[string]any)
	if embed["title"] != ev.Title || embed["color"] != float64(0xD32F2F) ||
		embed["description"] != "```\nrestic exited 1\nline 2\n```" || embed["timestamp"] != "2026-12-07T03:04:05Z" ||
		len(embed["fields"].([]any)) != 4 {
		t.Errorf("discord: %v", discord)
	}

	_, slack := render(TypeSlack, "https://hooks.slack.com/services/x")
	attachment := slack["attachments"].([]any)[0].(map[string]any)
	if slack["text"] != "🔴 "+ev.Title || attachment["color"] != "#D32F2F" || attachment["text"] != "```restic exited 1\nline 2```" {
		t.Errorf("slack: %v", slack)
	}

	_, teams := render(TypeTeams, "https://prod.westus.logic.azure.com/workflows/x")
	card := teams["attachments"].([]any)[0].(map[string]any)
	content := card["content"].(map[string]any)
	body := content["body"].([]any)
	if teams["type"] != "message" || card["contentType"] != "application/vnd.microsoft.card.adaptive" ||
		content["type"] != "AdaptiveCard" || content["version"] != "1.4" || len(body) != 3 ||
		body[0].(map[string]any)["color"] != "Attention" || body[2].(map[string]any)["text"] != ev.Message {
		t.Errorf("teams: %v", teams)
	}

	_, telegram := render(TypeTelegram, "https://api.telegram.org/botT/sendMessage?chat_id=-100123")
	if telegram["chat_id"] != "-100123" || telegram["text"] != "🔴 "+ev.Title+"\n\n"+ev.Message {
		t.Errorf("telegram: %v", telegram)
	}

	ntfy, _ := render(TypeNtfy, "https://ntfy.sh/topic")
	if string(ntfy.Body) != ev.Message || ntfy.Header["Title"] != ev.Title || ntfy.Header["Priority"] != "5" ||
		ntfy.Header["Tags"] != "rotating_light,homelab-backup" || !strings.HasPrefix(ntfy.ContentType, "text/plain") {
		t.Errorf("ntfy: %+v", ntfy)
	}

	_, gotify := render(TypeGotify, "https://gotify.lan/message?token=x")
	if gotify["title"] != ev.Title || gotify["message"] != ev.Message || gotify["priority"] != float64(8) {
		t.Errorf("gotify: %v", gotify)
	}

	_, generic := render(TypeGeneric, "https://example.org/hook")
	if generic["event"] != "backup.failed" || generic["level"] != "error" || generic["service"] != "web" ||
		generic["host"] != "server-a" || generic["source"] != "homelab-backup" || generic["time"] != "2026-12-07T03:04:05Z" {
		t.Errorf("generic: %v", generic)
	}
}

func TestLongMessagesAreCut(t *testing.T) {
	ev := NewEvent(EventUnitFailed, strings.Repeat("t", 400), strings.Repeat("日", 10000), "")
	r, err := buildRequest(Webhook{Type: TypeDiscord}, "https://x/y", "h", ev)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Embeds []struct{ Title, Description string }
	}
	if err := json.Unmarshal(r.Body, &p); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(p.Embeds[0].Title)); n != 250 {
		t.Errorf("title %d characters", n)
	}
	if d := p.Embeds[0].Description; len([]rune(d)) > 4096 || !strings.Contains(d, "… (truncated)") {
		t.Errorf("description %d characters", len([]rune(d)))
	}
}

func TestPostRequestHidesURLAndReportsBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Type") != "application/json" || string(data) != `{"a":1}` {
			t.Errorf("request %s %q", r.Header.Get("Content-Type"), data)
		}
		if r.URL.Path == "/bad/secret-token" {
			http.Error(w, `{"message": "Invalid Webhook Token for /bad/secret-token"}`, http.StatusUnauthorized)
		}
	}))
	defer server.Close()
	if err := postRequest(request{URL: server.URL + "/ok", ContentType: "application/json", Body: []byte(`{"a":1}`)}); err != nil {
		t.Errorf("ok: %v", err)
	}
	err := postRequest(request{URL: server.URL + "/bad/secret-token", ContentType: "application/json", Body: []byte(`{"a":1}`)})
	if err == nil || !strings.HasPrefix(err.Error(), "HTTP status 401: ") || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("401: %v", err)
	}
	server.Close()
	err = postRequest(request{URL: server.URL + "/secret-token", ContentType: "application/json", Body: []byte(`{"a":1}`)})
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("closed server: %v", err)
	}
}

func TestSendTestIgnoresFiltersAndNamesUnknownWebhooks(t *testing.T) {
	path := urlFile(t, "https://example.org/hook\n")
	got := fakeWebhooks(t, nil)
	c := hooksConfig(
		map[string]any{"name": "a", "type": "generic", "url_file": path, "enabled": false, "events": []any{"unit.failed"}},
		map[string]any{"name": "b", "type": "generic", "url_file": "/nonexistent"},
	)
	results, err := SendTest(c, "a")
	if err != nil || len(results) != 1 || results[0].Err != nil || len(*got) != 1 || (*got)[0].payload["event"] != "test" {
		t.Fatalf("%v %v %v", results, err, *got)
	}
	results, err = SendTest(c, "")
	if err != nil || len(results) != 2 || results[0].Err != nil || results[1].Err == nil {
		t.Errorf("all: %v %v", results, err)
	}
	if _, err := SendTest(c, "zzz"); err == nil || !strings.Contains(err.Error(), "no webhook named") {
		t.Errorf("unknown: %v", err)
	}
	if _, err := SendTest(types.GlobalConfig{}, ""); err == nil || !strings.Contains(err.Error(), "no webhooks are configured") {
		t.Errorf("none: %v", err)
	}
}
