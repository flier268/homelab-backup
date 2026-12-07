package web

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/units"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

type timerRequest struct {
	Enabled *bool `json:"enabled"`
}

// handleTimer is POST /api/timers/{unit}: enable --now or disable --now
// one of the shipped timers. The backup timer is only enabled once some
// service has a successful backup, so a broken setup does not start
// failing on schedule unnoticed.
func (s *Server) handleTimer(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	unit := r.PathValue("unit")
	if !units.IsTimer(unit) {
		writeError(w, http.StatusNotFound, "not one of the homelab-backup timers")
		return
	}
	var req timerRequest
	if err := decodeJSON(r, &req); err != nil || req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "expected {\"enabled\": true|false}")
		return
	}
	if *req.Enabled && unit == "homelab-backup.timer" {
		if ok, why := s.hasSuccessfulBackup(); !ok {
			writeError(w, http.StatusConflict, why)
			return
		}
	}
	verb := "disable"
	if *req.Enabled {
		verb = "enable"
	}
	res, err := s.run([]string{"systemctl", verb, "--now", unit}, runner.Options{Capture: true, NoCheck: true, Quiet: true, Timeout: 30 * time.Second})
	client := clientAddress(r)
	if err == nil && res.ReturnCode != 0 {
		err = fmt.Errorf("systemctl %s failed (exit %d): %s", verb, res.ReturnCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		s.audit.Record(client, "timer."+verb+"-failed", unit+": "+err.Error())
		writeErrorFrom(w, http.StatusBadGateway, "", err)
		return
	}
	s.audit.Record(client, "timer."+verb, unit)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) hasSuccessfulBackup() (bool, string) {
	const why = "run a backup successfully first (a manual backup task), then enable the schedule"
	c, err := s.loadConfig()
	if err != nil {
		return false, "the configuration cannot be loaded: " + err.Error() + errs.Suggestion(err)
	}
	ms, err := s.manifests(c, false, func(string, error) {})
	if err != nil {
		return false, err.Error()
	}
	for _, m := range ms {
		if state, err := s.loadState(c, str(m["service"])); err == nil && str(state["last_success_at"]) != "" {
			return true, ""
		}
	}
	return false, why
}
