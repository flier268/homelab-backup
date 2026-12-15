package alerting

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func customEntry(fields map[string]any) map[string]any {
	entry := map[string]any{"name": "c", "type": "custom", "url_file": "/etc/c.url"}
	for k, v := range fields {
		entry[k] = v
	}
	return entry
}

func TestValidateCustomWebhooks(t *testing.T) {
	hooks, err := ValidateWebhooks([]any{customEntry(map[string]any{
		"method": "put", "content_type": "text/plain", "body": "{{.level | upper}}: {{.title}}",
	})})
	if err != nil || hooks[0].Method != "PUT" || hooks[0].ContentType != "text/plain" {
		t.Fatalf("%+v %v", hooks, err)
	}
	for _, tc := range []struct {
		entry map[string]any
		want  string
	}{
		{map[string]any{"name": "d", "type": "discord", "url_file": "/x", "body": "x"}, ".body is only for type custom"},
		{customEntry(map[string]any{"method": "DELETE"}), ".method must be one of POST, PUT, PATCH, GET"},
		{customEntry(map[string]any{"body": "{{.titel}}"}), `map has no entry for key "titel"`},
		{customEntry(map[string]any{"body": "{{nope .title}}"}), `function "nope" not defined`},
		{customEntry(map[string]any{"body": 3}), ".body must be a string"},
		{customEntry(map[string]any{"method": "GET", "body": "x"}), "cannot be sent with method GET"},
		{customEntry(map[string]any{"content_type": "a\nb"}), "must be one line"},
	} {
		if _, err := ValidateWebhooks([]any{tc.entry}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: got %v, want %q", tc.entry, err, tc.want)
		}
	}
}

func TestCustomRequestRendersTemplates(t *testing.T) {
	fixedNow(t)
	ev := NewEvent(EventBackupFailed, `backup of "web" failed`, "line 1\nline 2", "web")
	h := Webhook{Type: TypeCustom, Method: "PUT", ContentType: "application/json",
		Body: `{"text": {{json (printf "%s\n%s" .title .message)}}, "lvl": "{{.level}}", "at": "{{.time}}"}`}
	r, err := buildRequest(h, "https://example.org/hook", "server-a", ev)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]string
	if err := json.Unmarshal(r.Body, &payload); err != nil {
		t.Fatalf("%s: %v", r.Body, err)
	}
	if r.Method != "PUT" || payload["text"] != "backup of \"web\" failed\nline 1\nline 2" ||
		payload["lvl"] != "error" || payload["at"] != "2026-12-07T03:04:05Z" {
		t.Errorf("%+v %v", r, payload)
	}

	// GET with a URL template, as for services that take the message in the URL.
	get := Webhook{Type: TypeCustom, Method: "GET"}
	r, err = buildRequest(get, "https://push.example/KEY/{{pathescape .title}}?level={{urlquery .level}}", "h", ev)
	if err != nil || r.Method != "GET" || r.Body != nil || r.ContentType != "" ||
		r.URL != "https://push.example/KEY/backup%20of%20%22web%22%20failed?level=error" {
		t.Errorf("%+v %v", r, err)
	}

	// Without a body template a custom webhook sends the generic JSON.
	r, err = buildRequest(Webhook{Type: TypeCustom, Method: "PATCH"}, "https://example.org/x", "h", ev)
	if err != nil || r.Method != "PATCH" || !strings.Contains(string(r.Body), `"event":"backup.failed"`) {
		t.Errorf("%+v %v", r, err)
	}
}

func TestCloudEventsFormat(t *testing.T) {
	fixedNow(t)
	r, err := buildRequest(Webhook{Type: TypeCloudEvents}, "https://example.org/events", "server-a",
		NewEvent(EventCheckFailed, "check failed", "boom", ""))
	if err != nil {
		t.Fatal(err)
	}
	var ce map[string]any
	_ = json.Unmarshal(r.Body, &ce)
	data, _ := ce["data"].(map[string]any)
	if r.ContentType != "application/cloudevents+json" || ce["specversion"] != "1.0" || len(ce["id"].(string)) != 32 ||
		ce["source"] != "homelab-backup://server-a" || ce["type"] != "io.github.flier268.homelab-backup.check.failed" ||
		ce["time"] != "2026-12-07T03:04:05Z" || data["message"] != "boom" || data["level"] != "error" {
		t.Errorf("%v", ce)
	}
}

func TestURLFileHeadersAreSentAndValidated(t *testing.T) {
	got := fakeWebhooks(t, nil)
	path := urlFile(t, "https://example.org/hook\nAuthorization: Bearer s3cret\nContent-Type: application/x-custom\n")
	c := hooksConfig(map[string]any{"name": "h", "type": "generic", "url_file": path, "min_level": "info"})
	if Emit(c, NewEvent(EventBackupSuccess, "ok", "", "")) != 1 {
		t.Fatal("not delivered")
	}
	r := (*got)[0]
	if r.Header["Authorization"] != "Bearer s3cret" || r.ContentType != "application/x-custom" {
		t.Errorf("%+v", r.request)
	}
	for _, tc := range []struct{ text, want string }{
		{"https://x/y\nnot a header\n", "line 1 after the URL is not"},
		{"https://x/y\nBad Name: v\n", "line 1 after the URL is not"},
		{"https://x/y\nHost: other\n", "cannot be overridden"},
	} {
		err := CheckURLFile(TypeGeneric, tc.text)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "other") {
			t.Errorf("%q: %v", tc.text, err)
		}
	}
	if err := CheckURLFile(TypeCustom, "https://push.example/{{pathescape .title}}\n"); err != nil {
		t.Errorf("URL template: %v", err)
	}
	if err := CheckURLFile(TypeCustom, "{{.title}}\n"); err == nil {
		t.Error("a URL template must render to an http URL")
	}
}

func TestSendTestDraftNeedsNothingSaved(t *testing.T) {
	got := fakeWebhooks(t, nil)
	c := hooksConfig()
	path := urlFile(t, "https://example.org/saved\n")
	draft := map[string]any{"name": "new", "type": "custom", "url_file": path, "body": "draft {{.event}}"}

	// A typed URL wins over the file; its headers are sent too.
	result, err := SendTestDraft(c, draft, "https://example.org/typed\nX-Key: k\n")
	if err != nil || result.Err != nil || len(*got) != 1 || string((*got)[0].Body) != "draft test" ||
		(*got)[0].URL != "https://example.org/typed" || (*got)[0].Header["X-Key"] != "k" {
		t.Fatalf("%+v %v %+v", result, err, *got)
	}
	// Without one the url_file is read.
	if result, err = SendTestDraft(c, draft, ""); err != nil || result.Err != nil || (*got)[1].URL != "https://example.org/saved" {
		t.Fatalf("%+v %v %+v", result, err, *got)
	}
	if _, err := SendTestDraft(c, draft, "ftp://secret.example.org/token"); err == nil || strings.Contains(err.Error(), "token") {
		t.Errorf("invalid URL: %v", err)
	}
	if _, err := SendTestDraft(c, customEntry(map[string]any{"body": "{{.nope}}"}), ""); err == nil {
		t.Error("invalid draft accepted")
	}
	_ = os.Remove(path)
	result, err = SendTestDraft(c, draft, "")
	if err != nil || result.Err == nil || !strings.Contains(result.Err.Error(), "URL file is missing") {
		t.Errorf("%+v %v", result, err)
	}
	if len(*got) != 2 {
		t.Errorf("sent %d requests", len(*got))
	}
}
