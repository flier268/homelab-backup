package web

import (
	"net/http"
	"strings"

	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// The notifications page shows the webhooks of alert.webhooks, sets the
// URL in each one's url_file and sends test notifications. Webhooks are
// defined in config.yaml (the config editor); a URL is a credential, so
// it is written to the private url_file and never returned.

// WebhookStatus is one alert.webhooks entry with its URL file's metadata.
type WebhookStatus struct {
	Name     string     `json:"name"`
	Type     string     `json:"type"`
	MinLevel string     `json:"min_level"`
	Events   []string   `json:"events"`
	Enabled  bool       `json:"enabled"`
	URLFile  SecretFile `json:"url_file"`
}

// Notifications is GET /api/notifications.
type Notifications struct {
	ConfigError *string         `json:"config_error"`
	ConfigFix   *Remediation    `json:"config_fix,omitempty"`
	Webhooks    []WebhookStatus `json:"webhooks"`
}

func (s *Server) handleNotifications(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	out := Notifications{Webhooks: []WebhookStatus{}}
	c, err := s.loadConfig()
	if err != nil {
		out.ConfigError, out.ConfigFix = ptr(err.Error()), fixOf(err)
		writeJSON(w, http.StatusOK, out)
		return
	}
	for _, h := range alerting.Webhooks(c) {
		events := h.Events
		if events == nil {
			events = []string{}
		}
		// Checked like delivery reads it (private), so a file only the
		// sender would refuse shows the error and its chmod here. The text
		// (the secret URL) is dropped.
		file, _ := secretFileAt("url_file", h.URLFile, true)
		out.Webhooks = append(out.Webhooks, WebhookStatus{
			Name: h.Name, Type: h.Type, MinLevel: h.MinLevel.String(), Events: events, Enabled: h.Enabled,
			URLFile: file,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// webhookTarget loads the config and the webhook named in the path; it
// writes the error response when there is none. The url_file always comes
// from config.yaml, never from the request.
func (s *Server) webhookTarget(w http.ResponseWriter, r *http.Request) (alerting.Webhook, bool) {
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return alerting.Webhook{}, false
	}
	name := r.PathValue("name")
	for _, h := range alerting.Webhooks(c) {
		if h.Name == name {
			return h, true
		}
	}
	writeError(w, http.StatusNotFound, "no webhook named "+errs.Quote(name)+" in alert.webhooks; save config.yaml first")
	return alerting.Webhook{}, false
}

type webhookURLWrite struct {
	URL string `json:"url"`
	// Headers are "Name: value" lines sent with every request (for example
	// an Authorization token); they are stored after the URL.
	Headers string `json:"headers"`
}

// handleWebhookURL is PUT /api/notifications/webhooks/{name}/url: replaces
// the webhook's url_file (If-Match: its version).
func (s *Server) handleWebhookURL(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req webhookURLWrite
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"url": "https://..."}`)
		return
	}
	h, ok := s.webhookTarget(w, r)
	if !ok {
		return
	}
	s.writeSecret(w, r, h.URLFile, true, "webhook-url.write", func(string) ([]byte, error) {
		raw := strings.TrimSpace(req.URL)
		headers := strings.TrimSpace(strings.ReplaceAll(req.Headers, "\r\n", "\n"))
		switch {
		case strings.ContainsAny(raw, "\r\n\x00"):
			return nil, errs.Invalidf("the webhook URL must be one line")
		case strings.ContainsAny(headers, "\r\x00"):
			return nil, errs.Invalidf("the headers contain control characters")
		case len(raw)+len(headers) > 16384:
			return nil, errs.Invalidf("the webhook URL and headers are longer than 16384 bytes")
		}
		text := raw + "\n"
		if headers != "" {
			text += headers + "\n"
		}
		if err := alerting.CheckURLFile(h.Type, text); err != nil {
			return nil, errs.Invalidf("the webhook URL file %v", err)
		}
		return []byte(text), nil
	})
}

type webhookTestRequest struct {
	// Webhook is an unsaved alert.webhooks entry from the config editor; its
	// url_file is ignored (the saved one of the same name is used).
	Webhook map[string]any `json:"webhook"`
}

// handleWebhookTest is POST /api/notifications/webhooks/{name}/test: sends
// a test notification, ignoring the webhook's filters. With a body
// {"webhook": {...}} it renders the editor's draft instead of the saved
// entry.
func (s *Server) handleWebhookTest(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req webhookTestRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, `expected no body or {"webhook": {...}}`)
			return
		}
	}
	h, ok := s.webhookTarget(w, r)
	if !ok {
		return
	}
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return
	}
	var result alerting.TestResult
	if req.Webhook != nil {
		req.Webhook["name"] = h.Name
		if result, err = sendWebhookDraft(c, req.Webhook); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, writeProblem{Error: "the webhook is not valid; nothing was sent", Problems: []string{err.Error()}})
			return
		}
	} else {
		results, err := sendWebhookTest(c, h.Name)
		if err != nil {
			writeErrorFrom(w, http.StatusNotFound, "", err)
			return
		}
		result = results[0]
	}
	if result.Err != nil {
		s.audit.Record(clientAddress(r), "webhook.test", h.Name+" (failed)")
		writeJSON(w, http.StatusOK, webhookTestResult{Error: ptr(result.Err.Error()), Remediation: remediationOf(result.Err)})
		return
	}
	s.audit.Record(clientAddress(r), "webhook.test", h.Name)
	writeJSON(w, http.StatusOK, webhookTestResult{OK: true})
}

// webhookTestResult is the answer of a test send; a failure carries its
// fix (e.g. the chmod for a URL file others can read).
type webhookTestResult struct {
	OK    bool    `json:"ok"`
	Error *string `json:"error"`
	Remediation
}

// sendWebhookTest and sendWebhookDraft are replaced by tests.
var (
	sendWebhookTest  = alerting.SendTest
	sendWebhookDraft = alerting.SendTestDraft
)
