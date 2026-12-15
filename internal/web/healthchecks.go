package web

import (
	"net/http"
	"path/filepath"
	"strings"

	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// The healthchecks ping URL on the notifications page: like a webhook it
// is tested before it is saved, and a write changes only
// alert.notify_url_file and the file it names.

// HealthchecksStatus is alert.notify_url_file with its file's metadata.
type HealthchecksStatus struct {
	// Version is the If-Match of a write: the setting and its file.
	Version string     `json:"version"`
	URLFile SecretFile `json:"url_file"`
}

func notifyURLFile(c types.GlobalConfig) string {
	alert, _ := c["alert"].(map[string]any)
	return str(alert["notify_url_file"])
}

func healthchecksVersion(path string) string {
	file := absentETag
	if path != "" {
		version, _, err := secretVersion(path)
		if err != nil {
			version = "unreadable"
		}
		file = version
	}
	return etagOf([]byte(path + "\n" + file))[:24]
}

func healthchecksStatus(c types.GlobalConfig) *HealthchecksStatus {
	path := notifyURLFile(c)
	file, text := secretFileAt("notify_url_file", path, true)
	// Delivery refuses such a file with a warning in the journal only.
	if file.Exists && file.Error == nil {
		if _, err := alerting.ReadHealthchecksURL(path); err != nil || text == "" {
			file.fail(errs.Invalidf("the file does not hold a usable healthchecks ping URL"))
		}
	}
	return &HealthchecksStatus{Version: healthchecksVersion(path), URLFile: file}
}

// sendHealthchecksTest is replaced by tests.
var sendHealthchecksTest = alerting.TestHealthchecks

type healthchecksTest struct {
	// URL is the one to test; empty tests the saved one.
	URL string `json:"url"`
}

// handleHealthchecksTest is POST /api/notifications/healthchecks/test. It
// writes nothing and does not change the state of the check.
func (s *Server) handleHealthchecksTest(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req healthchecksTest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"url": "https://..."}`)
		return
	}
	raw := strings.TrimSpace(req.URL)
	if raw == "" {
		c, err := s.loadConfig()
		if err != nil {
			writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
			return
		}
		path := notifyURLFile(c)
		if path == "" {
			writeWebhookProblem(w, "nothing was sent", errs.Invalidf("enter the healthchecks URL"))
			return
		}
		if raw, err = alerting.ReadHealthchecksURL(path); err != nil {
			s.answerWebhookTest(w, r, "healthchecks", alerting.TestResult{Err: err})
			return
		}
	} else if err := alerting.CheckHealthchecksURL(raw); err != nil {
		writeWebhookProblem(w, "nothing was sent", err)
		return
	}
	s.answerWebhookTest(w, r, "healthchecks", alerting.TestResult{Err: sendHealthchecksTest(raw)})
}

type healthchecksWrite struct {
	URL     string `json:"url"`
	URLFile string `json:"url_file"`
}

// handleHealthchecksSave is PUT /api/notifications/healthchecks (If-Match:
// its version, also when it is not configured yet).
func (s *Server) handleHealthchecksSave(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	const refused = "the healthchecks setting is not valid; nothing was written"
	var req healthchecksWrite
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"url": "https://...", "url_file": "/..."}`)
		return
	}
	raw := strings.TrimSpace(req.URL)
	if err := alerting.CheckHealthchecksURL(raw); err != nil {
		writeWebhookProblem(w, refused, err)
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	text, c, ok := s.currentConfig(w)
	if !ok {
		return
	}
	saved := notifyURLFile(c)
	if !checkVersion(w, r, healthchecksVersion(saved)) {
		return
	}
	updated := text
	var err error
	if req.URLFile != saved {
		updated, err = editNotifyURLFile(text, req.URLFile)
		if err == nil {
			_, _, err = config.Parse([]byte(updated), s.configPath)
		}
		if err == nil && (saved == "" || filepath.Clean(req.URLFile) != filepath.Clean(saved)) {
			err = s.checkNewURLFile(c, req.URLFile)
		}
	}
	if err == nil && req.URLFile == "" {
		err = errs.Invalidf("url_file must be an absolute path")
	}
	if err != nil {
		writeWebhookProblem(w, refused, err)
		return
	}
	if !s.writeURLAndConfig(w, r, req.URLFile, raw+"\n", text, updated, "healthchecks") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": healthchecksVersion(req.URLFile)})
}

// handleHealthchecksDelete is DELETE /api/notifications/healthchecks
// (If-Match: its version); ?url_file=1 also deletes the URL file.
func (s *Server) handleHealthchecksDelete(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	text, c, ok := s.currentConfig(w)
	if !ok {
		return
	}
	path := notifyURLFile(c)
	if path == "" {
		writeError(w, http.StatusNotFound, "healthchecks is not configured")
		return
	}
	if !checkVersion(w, r, healthchecksVersion(path)) {
		return
	}
	updated, err := editNotifyURLFile(text, "")
	if err == nil {
		c, _, err = config.Parse([]byte(updated), s.configPath)
	}
	if err != nil {
		writeWebhookProblem(w, "healthchecks cannot be removed; nothing was written", err)
		return
	}
	kept, ok := s.deleteFromConfig(w, r, c, path, text, updated, "healthchecks")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url_file_error": kept})
}
