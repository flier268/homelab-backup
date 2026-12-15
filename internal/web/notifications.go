package web

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// The notifications page manages alert.webhooks: it tests a webhook before
// anything is saved, then writes its config.yaml entry and its URL file in
// one request. A URL is a credential, so it goes to the private url_file
// and is never returned.
//
// Several browser tabs may edit config.yaml at once. A webhook write never
// carries the rest of the file: the server edits the one entry in the
// current text (editWebhook), and If-Match is the version of that entry,
// not of the file. The config editor's whole-file PUT has the file's ETag,
// so it is refused after a webhook write instead of undoing it.

// WebhookStatus is one alert.webhooks entry with its URL file's metadata.
type WebhookStatus struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	MinLevel    string   `json:"min_level"`
	Events      []string `json:"events"`
	Enabled     bool     `json:"enabled"`
	Method      string   `json:"method,omitempty"`
	ContentType string   `json:"content_type,omitempty"`
	Body        string   `json:"body,omitempty"`
	// Version is the If-Match of a write: the entry and its URL file.
	Version string     `json:"version"`
	URLFile SecretFile `json:"url_file"`
}

// Notifications is GET /api/notifications.
type Notifications struct {
	ConfigError *string      `json:"config_error"`
	ConfigFix   *Remediation `json:"config_fix,omitempty"`
	// Healthchecks is nil while the configuration cannot be loaded.
	Healthchecks *HealthchecksStatus `json:"healthchecks"`
	Webhooks     []WebhookStatus     `json:"webhooks"`
}

func (s *Server) handleNotifications(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	out := Notifications{Webhooks: []WebhookStatus{}}
	c, err := s.loadConfig()
	if err != nil {
		out.ConfigError, out.ConfigFix = ptr(err.Error()), fixOf(err)
		writeJSON(w, http.StatusOK, out)
		return
	}
	out.Healthchecks = healthchecksStatus(c)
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
			Method: h.Method, ContentType: h.ContentType, Body: h.Body,
			Version: webhookVersion(h), URLFile: file,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// webhookVersion identifies the saved state of h: its settings and, by
// identity and not content, its URL file.
func webhookVersion(h alerting.Webhook) string {
	file, _, err := secretVersion(h.URLFile)
	if err != nil {
		file = "unreadable"
	}
	data, _ := json.Marshal([]any{h.Name, h.Type, h.URLFile, h.MinLevel, h.Events, h.Enabled, h.Method, h.ContentType, h.Body, file})
	return etagOf(data)[:24]
}

func findWebhook(c types.GlobalConfig, name string) (int, alerting.Webhook, bool) {
	hooks := alerting.Webhooks(c)
	i := slices.IndexFunc(hooks, func(h alerting.Webhook) bool { return h.Name == name })
	if i < 0 {
		return len(hooks), alerting.Webhook{}, false
	}
	return i, hooks[i], true
}

func writeNoWebhook(w http.ResponseWriter, name string) {
	writeError(w, http.StatusNotFound, "no webhook named "+errs.Quote(name)+" in alert.webhooks")
}

func writeWebhookProblem(w http.ResponseWriter, message string, err error) {
	writeJSON(w, http.StatusUnprocessableEntity, writeProblem{Error: message, Problems: []string{err.Error() + errs.Suggestion(err)}})
}

// urlFileText is the content of a url_file: the URL, then the "Name:
// value" header lines. "" when no URL was entered.
func urlFileText(kind, rawURL, rawHeaders string) (string, error) {
	raw := strings.TrimSpace(rawURL)
	headers := strings.TrimSpace(strings.ReplaceAll(rawHeaders, "\r\n", "\n"))
	switch {
	case raw == "" && headers == "":
		return "", nil
	case raw == "":
		return "", errs.Invalidf("enter the webhook URL again to change its headers; they are stored together")
	case strings.ContainsAny(raw, "\r\n\x00"):
		return "", errs.Invalidf("the webhook URL must be one line")
	case strings.ContainsAny(headers, "\r\x00"):
		return "", errs.Invalidf("the headers contain control characters")
	case len(raw)+len(headers) > 16384:
		return "", errs.Invalidf("the webhook URL and headers are longer than 16384 bytes")
	}
	text := raw + "\n"
	if headers != "" {
		text += headers + "\n"
	}
	if err := alerting.CheckURLFile(kind, text); err != nil {
		return "", errs.Invalidf("the webhook URL file %w", err)
	}
	return text, nil
}

// webhookDraft is a webhook as the form holds it.
type webhookDraft struct {
	// Webhook is the alert.webhooks entry.
	Webhook map[string]any `json:"webhook"`
	// URL and Headers ("Name: value" lines) replace the URL file; an empty
	// URL keeps it.
	URL     string `json:"url"`
	Headers string `json:"headers"`
}

// parse validates the draft on its own and returns it with the text of its
// URL file ("" keeps the saved one).
func (d webhookDraft) parse() (alerting.Webhook, string, error) {
	maps.DeleteFunc(d.Webhook, func(_ string, v any) bool { return v == nil })
	hooks, err := alerting.ValidateWebhooks([]any{d.Webhook})
	if err != nil {
		return alerting.Webhook{}, "", err
	}
	text, err := urlFileText(hooks[0].Type, d.URL, d.Headers)
	return hooks[0], text, err
}

var (
	errURLNeeded     = errs.Invalidf("enter the webhook URL")
	errURLNeededMove = errs.Invalidf("enter the webhook URL again when url_file changes")
)

type webhookDraftTest struct {
	webhookDraft
	// Saved names the webhook being edited ("" for a new one): without a
	// URL in the request its saved URL file is used.
	Saved string `json:"saved"`
}

// handleWebhookDraftTest is POST /api/notifications/test: sends a test
// notification with a webhook that need not be saved. Nothing is written,
// and no lock is needed, so it also works while a backup runs.
func (s *Server) handleWebhookDraftTest(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req webhookDraftTest
	if err := decodeJSON(r, &req); err != nil || req.Webhook == nil {
		writeError(w, http.StatusBadRequest, `expected {"webhook": {...}, "url": "https://...", "headers": "", "saved": ""}`)
		return
	}
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return
	}
	const refused = "the webhook is not valid; nothing was sent"
	h, text, err := req.parse()
	if err == nil && text == "" {
		_, saved, ok := findWebhook(c, req.Saved)
		switch {
		case !ok:
			err = errURLNeeded
		case filepath.Clean(saved.URLFile) != filepath.Clean(h.URLFile):
			// The path read here is always the saved one.
			err = errURLNeededMove
		}
	}
	if err != nil {
		writeWebhookProblem(w, refused, err)
		return
	}
	result, err := sendWebhookDraft(c, req.Webhook, text)
	if err != nil {
		writeWebhookProblem(w, refused, err)
		return
	}
	s.answerWebhookTest(w, r, h.Name, result)
}

// handleWebhookTest is POST /api/notifications/webhooks/{name}/test: sends
// a test notification with a saved webhook, ignoring its filters.
func (s *Server) handleWebhookTest(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return
	}
	name := r.PathValue("name")
	if _, _, ok := findWebhook(c, name); !ok {
		writeNoWebhook(w, name)
		return
	}
	results, err := sendWebhookTest(c, name)
	if err != nil {
		writeErrorFrom(w, http.StatusNotFound, "", err)
		return
	}
	s.answerWebhookTest(w, r, name, results[0])
}

func (s *Server) answerWebhookTest(w http.ResponseWriter, r *http.Request, name string, result alerting.TestResult) {
	if result.Err != nil {
		s.audit.Record(clientAddress(r), "webhook.test", name+" (failed)")
		writeJSON(w, http.StatusOK, webhookTestResult{Error: ptr(result.Err.Error()), Remediation: remediationOf(result.Err)})
		return
	}
	s.audit.Record(clientAddress(r), "webhook.test", name)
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

// handleWebhookCreate is POST /api/notifications/webhooks.
func (s *Server) handleWebhookCreate(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	s.saveWebhook(w, r, "")
}

// handleWebhookUpdate is PUT /api/notifications/webhooks/{name} (If-Match:
// the webhook's version). The entry's name may differ: a rename.
func (s *Server) handleWebhookUpdate(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	s.saveWebhook(w, r, r.PathValue("name"))
}

// currentConfig is the config.yaml text and its parsed form, read under
// writeMu by a webhook write. It writes the error response itself.
func (s *Server) currentConfig(w http.ResponseWriter) (string, types.GlobalConfig, bool) {
	text, _, err := readEditable(s.configPath)
	var c types.GlobalConfig
	if err == nil {
		c, _, err = config.Parse(text, s.configPath)
	}
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return "", nil, false
	}
	return string(text), c, true
}

// checkWebhookVersion answers 412 unless If-Match is h's current version.
func checkWebhookVersion(w http.ResponseWriter, r *http.Request, h alerting.Webhook) bool {
	return checkVersion(w, r, webhookVersion(h))
}

func checkVersion(w http.ResponseWriter, r *http.Request, version string) bool {
	if ifMatch(r) == version {
		return true
	}
	w.Header().Set("ETag", `"`+version+`"`)
	writeError(w, http.StatusPreconditionFailed, "the notification changed since the page was loaded; reload it and try again")
	return false
}

// saveWebhook adds the webhook in the request, or replaces the one named
// name. Everything is validated before the first write; the URL file is
// written first and put back when config.yaml cannot be written.
func (s *Server) saveWebhook(w http.ResponseWriter, r *http.Request, name string) {
	const refused = "the webhook is not valid; nothing was written"
	var req webhookDraft
	if err := decodeJSON(r, &req); err != nil || req.Webhook == nil {
		writeError(w, http.StatusBadRequest, `expected {"webhook": {...}, "url": "https://...", "headers": ""}`)
		return
	}
	h, urlText, err := req.parse()
	if err != nil {
		writeWebhookProblem(w, refused, err)
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	text, c, ok := s.currentConfig(w)
	if !ok {
		return
	}
	index, saved, exists := findWebhook(c, name)
	moved := true
	switch {
	case name == "":
		if urlText == "" {
			writeWebhookProblem(w, refused, errURLNeeded)
			return
		}
	case !exists:
		writeNoWebhook(w, name)
		return
	default:
		if !checkWebhookVersion(w, r, saved) {
			return
		}
		moved = filepath.Clean(h.URLFile) != filepath.Clean(saved.URLFile)
	}
	if moved {
		if urlText == "" {
			err = errURLNeededMove
		} else {
			err = s.checkNewURLFile(c, h.URLFile)
		}
	} else if urlText == "" && h.Type != saved.Type {
		// The kept URL must suit the new type. A missing or unusable file
		// is shown on the page and does not block other changes.
		if current, readErr := readSecretFile(h.URLFile, true); readErr == nil && current != "" {
			if checkErr := alerting.CheckURLFile(h.Type, current); checkErr != nil {
				err = errs.Invalidf("the saved webhook URL %w", checkErr)
			}
		}
	}
	if err != nil {
		writeWebhookProblem(w, refused, err)
		return
	}
	updated, err := editWebhook(text, index, req.Webhook)
	if err == nil {
		_, _, err = config.Parse([]byte(updated), s.configPath)
	}
	if err != nil {
		writeWebhookProblem(w, refused, err)
		return
	}

	if !s.writeURLAndConfig(w, r, h.URLFile, urlText, text, updated, "webhook") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": h.Name, "version": webhookVersion(h)})
}

// writeURLAndConfig writes urlText ("": nothing) to urlFile and then
// changes config.yaml from text to updated, both validated before, under
// one hold of the global lock. When config.yaml cannot be written the URL
// file is put back. It writes the error response itself; the caller holds
// writeMu. what prefixes the audit actions.
func (s *Server) writeURLAndConfig(w http.ResponseWriter, r *http.Request, urlFile, urlText, text, updated, what string) bool {
	release, ok := s.takeGlobalLock(w)
	if !ok {
		return false
	}
	defer release()
	undo := func() {}
	if urlText != "" {
		version, _, err := secretVersion(urlFile)
		if err != nil {
			writeErrorFrom(w, http.StatusInternalServerError, "", err)
			return false
		}
		previous, err := readSecretFile(urlFile, true)
		if err != nil {
			writeErrorFrom(w, http.StatusInternalServerError, "", err)
			return false
		}
		existed := version != absentETag
		if !s.commit(w, r, urlFile, what+"-url.write", false, []byte(previous), existed, []byte(urlText), acceptAny) {
			return false
		}
		undo = func() {
			if existed {
				_ = security.AtomicWriteFile(urlFile, []byte(previous))
			} else {
				_ = os.Remove(urlFile)
			}
		}
	}
	if updated != text && !s.commit(w, r, s.configPath, what+".write", false, []byte(text), true, []byte(updated), acceptAny) {
		undo()
		return false
	}
	return true
}

// acceptAny is commit's validate for content that was checked before.
func acceptAny([]byte) error { return nil }

// checkNewURLFile refuses a URL file the setting does not own yet when
// writing the URL there would overwrite something else.
func (s *Server) checkNewURLFile(c types.GlobalConfig, path string) error {
	if s.urlFileUsed(c, path) {
		return errs.Invalidf("%s is already used by another setting; choose another url_file", path)
	}
	current, err := readSecretFile(path, true)
	if err != nil {
		return err
	}
	if strings.TrimSpace(current) != "" && alerting.CheckURLFile(alerting.TypeCustom, current) != nil {
		return errs.Invalidf("%s already exists and does not hold a webhook URL; choose another url_file", path)
	}
	return nil
}

// urlFileUsed reports whether a webhook or another setting of c uses path.
func (s *Server) urlFileUsed(c types.GlobalConfig, path string) bool {
	path = filepath.Clean(path)
	used := []string{s.configPath}
	for _, h := range alerting.Webhooks(c) {
		used = append(used, h.URLFile)
	}
	alert, _ := c["alert"].(map[string]any)
	for _, v := range []any{alert["notify_url_file"], c["password_file"], c["repository_env_file"], c["rclone_config"], c["lock_file"]} {
		if p := str(v); p != "" {
			used = append(used, p)
		}
	}
	return slices.ContainsFunc(used, func(p string) bool { return filepath.Clean(p) == path })
}

// handleWebhookDelete is DELETE /api/notifications/webhooks/{name}
// (If-Match: its version). ?url_file=1 also deletes its URL file and the
// previous versions kept next to it.
func (s *Server) handleWebhookDelete(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	text, c, ok := s.currentConfig(w)
	if !ok {
		return
	}
	name := r.PathValue("name")
	index, h, exists := findWebhook(c, name)
	if !exists {
		writeNoWebhook(w, name)
		return
	}
	if !checkWebhookVersion(w, r, h) {
		return
	}
	updated, err := editWebhook(text, index, nil)
	if err == nil {
		c, _, err = config.Parse([]byte(updated), s.configPath)
	}
	if err != nil {
		writeWebhookProblem(w, "the webhook cannot be removed; nothing was written", err)
		return
	}
	kept, ok := s.deleteFromConfig(w, r, c, h.URLFile, text, updated, "webhook")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "url_file_error": kept})
}

// deleteFromConfig changes config.yaml from text to updated (parsed: c)
// and, with ?url_file=1, deletes urlFile. The setting is gone either way;
// kept says why the URL file stayed.
func (s *Server) deleteFromConfig(w http.ResponseWriter, r *http.Request, c types.GlobalConfig, urlFile, text, updated, what string) (kept *string, ok bool) {
	release, ok := s.takeGlobalLock(w)
	if !ok {
		return nil, false
	}
	defer release()
	if !s.commit(w, r, s.configPath, what+".delete", false, []byte(text), true, []byte(updated), acceptAny) {
		return nil, false
	}
	if r.URL.Query().Get("url_file") == "1" {
		if err := s.deleteURLFile(c, urlFile); err != nil {
			return ptr(err.Error()), true
		}
		s.audit.Record(clientAddress(r), what+"-url.delete", urlFile)
	}
	return nil, true
}

// deleteURLFile removes the URL file of a removed setting unless c still uses
// it or it holds something else.
func (s *Server) deleteURLFile(c types.GlobalConfig, path string) error {
	if err := s.checkNewURLFile(c, path); err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return errs.FromOS(err)
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(path) && !strings.HasPrefix(e.Name(), filepath.Base(path)+".bak.") {
			continue
		}
		if err := os.Remove(filepath.Join(filepath.Dir(path), e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errs.FromOS(err)
		}
	}
	return nil
}
