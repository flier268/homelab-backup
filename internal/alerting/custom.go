package alerting

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"text/template"
	"time"
)

// Webhooks have no common protocol: every chat or push service defines its
// own request. The built-in types cover the common ones; "custom" lets the
// operator describe any other service with a method, a content type and a
// Go text/template for the body (and, optionally, the URL). "cloudevents"
// sends the CNCF CloudEvents 1.0 structured JSON format, the closest thing
// to a standard event envelope.

// CustomMethods are the accepted values of alert.webhooks[].method.
var CustomMethods = []string{"POST", "PUT", "PATCH", "GET"}

// customFields are the fields only a "custom" webhook may set.
var customFields = []string{"method", "content_type", "body"}

// templateFuncs are the functions a custom template may call besides the
// text/template built-ins (urlquery, html, printf, len, ...).
var templateFuncs = template.FuncMap{
	// json encodes a value as JSON: {{json .message}} is a quoted string.
	"json": func(v any) (string, error) {
		data, err := json.Marshal(v)
		return string(data), err
	},
	// pathescape escapes a value for one URL path segment.
	"pathescape": func(v any) string { return url.PathEscape(fmt.Sprint(v)) },
	// truncate shortens a string to at most n characters.
	"truncate": func(n int, v any) string {
		if n < 1 {
			return ""
		}
		return cut(fmt.Sprint(v), n)
	},
	"upper": func(v any) string { return strings.ToUpper(fmt.Sprint(v)) },
	"lower": func(v any) string { return strings.ToLower(fmt.Sprint(v)) },
}

// TemplateFields are the values a custom template sees, as {{.name}}.
var TemplateFields = []string{"source", "host", "event", "level", "title", "message", "service", "time"}

// templateData is the data of a custom template.
func templateData(host string, ev Event, messageLimit int) map[string]any {
	return map[string]any{
		"source": "homelab-backup", "host": host, "event": ev.Name, "level": ev.Level.String(),
		"title": ev.Title, "message": cutMessage(ev.Message, messageLimit), "service": ev.Service,
		"time": ev.Time.UTC().Format(time.RFC3339),
	}
}

// sampleEvent is rendered when a template is validated.
var sampleEvent = Event{Name: EventBackupFailed, Level: Error, Title: "homelab-backup on host: backup of svc failed",
	Message: "restic exited 1", Service: "svc", Time: time.Unix(0, 0)}

func parseTemplate(name, text string) (*template.Template, error) {
	return template.New(name).Funcs(templateFuncs).Option("missingkey=error").Parse(text)
}

func render(t *template.Template, data map[string]any) (string, error) {
	var out bytes.Buffer
	if err := t.Execute(&out, data); err != nil {
		return "", err
	}
	return out.String(), nil
}

// checkTemplate parses text and renders it with a sample event, so a typo
// such as {{.titel}} is refused when the configuration is loaded.
func checkTemplate(name, text string) error {
	t, err := parseTemplate(name, text)
	if err == nil {
		_, err = render(t, templateData("host", sampleEvent, 100))
	}
	if err != nil {
		return fmt.Errorf("is not a valid template: %v; fields: %s", err, "."+strings.Join(TemplateFields, ", ."))
	}
	return nil
}

// isTemplate reports whether a custom webhook's URL is a template.
func isTemplate(raw string) bool { return strings.Contains(raw, "{{") }

// renderURL renders a templated custom URL; path and query values must use
// pathescape or urlquery themselves.
func renderURL(raw, host string, ev Event) (string, error) {
	t, err := parseTemplate("url", raw)
	if err != nil {
		return "", fmt.Errorf("the URL template is invalid")
	}
	out, err := render(t, templateData(host, ev, 1500))
	if err != nil {
		// The error would quote the URL template, which holds the token.
		return "", fmt.Errorf("the URL template cannot be rendered")
	}
	return strings.TrimSpace(out), nil
}

// customRequest renders a custom webhook.
func customRequest(h Webhook, target, host string, ev Event) (request, error) {
	if isTemplate(target) {
		rendered, err := renderURL(target, host, ev)
		if err != nil {
			return request{}, err
		}
		if err := CheckWebhookURL(TypeGeneric, rendered); err != nil {
			return request{}, fmt.Errorf("the rendered URL %v", err)
		}
		target = rendered
	}
	method := h.Method
	if method == "" {
		method = "POST"
	}
	r := request{URL: target, Method: method}
	if method == "GET" {
		return r, nil
	}
	r.ContentType = h.ContentType
	if r.ContentType == "" {
		r.ContentType = "application/json"
	}
	if h.Body == "" {
		generic, err := buildRequest(Webhook{Type: TypeGeneric}, target, host, ev)
		generic.Method, generic.ContentType = method, r.ContentType
		return generic, err
	}
	t, err := parseTemplate("body", h.Body)
	if err != nil {
		return request{}, fmt.Errorf("body template: %v", err)
	}
	body, err := render(t, templateData(host, ev, 16000))
	if err != nil {
		return request{}, fmt.Errorf("body template: %v", err)
	}
	r.Body = []byte(body)
	return r, nil
}

// cloudEvent renders ev as a CloudEvents 1.0 structured-mode JSON event.
func cloudEvent(target, host string, ev Event) (request, error) {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	data := map[string]any{
		"host": host, "level": ev.Level.String(), "title": ev.Title,
		"message": cutMessage(ev.Message, 16000), "service": nil,
	}
	if ev.Service != "" {
		data["service"] = ev.Service
	}
	r, err := jsonRequest(target, map[string]any{
		"specversion":     "1.0",
		"id":              hex.EncodeToString(id),
		"source":          "homelab-backup://" + host,
		"type":            "io.github.flier268.homelab-backup." + ev.Name,
		"time":            ev.Time.UTC().Format(time.RFC3339),
		"datacontenttype": "application/json",
		"data":            data,
	})
	r.ContentType = "application/cloudevents+json"
	return r, err
}

// parseSecretHeaders reads the "Name: value" lines that follow the URL in
// a url_file. They are part of the secret (an Authorization header, say).
func parseSecretHeaders(lines []string) (map[string]string, error) {
	headers := map[string]string{}
	for i, line := range lines {
		name, value, ok := strings.Cut(line, ":")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || !validHeaderName(name) {
			// Never quote the line: it may hold a token.
			return nil, fmt.Errorf("line %d after the URL is not a \"Name: value\" header", i+1)
		}
		if strings.EqualFold(name, "Host") || strings.EqualFold(name, "Content-Length") {
			return nil, fmt.Errorf("line %d after the URL sets %s, which cannot be overridden", i+1, name)
		}
		headers[name] = value
	}
	return headers, nil
}

func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r > 0x7e || r <= ' ' || strings.ContainsRune("\"(),/:;<=>?@[\\]{}", r) {
			return false
		}
	}
	return true
}

// CheckURLFile reports what is wrong with the text of a url_file for a
// webhook of type kind, without repeating secrets.
func CheckURLFile(kind, text string) error {
	_, _, err := parseURLFile(kind, text)
	return err
}

// parseURLFile returns the URL (the first non-empty line) and the headers
// (the non-empty lines after it).
func parseURLFile(kind, text string) (string, map[string]string, error) {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "", nil, fmt.Errorf("does not contain an http or https URL")
	}
	raw := lines[0]
	if err := CheckWebhookURL(kind, raw); err != nil {
		return "", nil, err
	}
	headers, err := parseSecretHeaders(lines[1:])
	return raw, headers, err
}
