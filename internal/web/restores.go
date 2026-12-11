package web

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/schedule"
	"github.com/flier268/homelab-backup/internal/units"
	"github.com/flier268/homelab-backup/internal/web/auth"
	"github.com/flier268/homelab-backup/internal/web/tasks"
)

// DownloadedRestore is one restore_root/SERVICE/RESTORE_ID directory.
type DownloadedRestore struct {
	Service   string     `json:"service"`
	ID        string     `json:"id"`
	Path      string     `json:"path"`
	CreatedAt *time.Time `json:"created_at"`
}

// handleRestores is GET /api/restores: the downloaded restores, newest
// first. Only names are read; "restore apply" checks each directory.
func (s *Server) handleRestores(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return
	}
	root := str(c["restore_root"])
	out := []DownloadedRestore{}
	services, _ := os.ReadDir(root)
	for _, svc := range services {
		if !svc.IsDir() || !manifest.ValidServiceName(svc.Name()) {
			continue
		}
		ids, _ := os.ReadDir(filepath.Join(root, svc.Name()))
		for _, id := range ids {
			if !id.IsDir() || !tasks.RestoreIDRE.MatchString(id.Name()) {
				continue
			}
			r := DownloadedRestore{Service: svc.Name(), ID: id.Name(), Path: filepath.Join(root, svc.Name(), id.Name())}
			if at, err := time.ParseInLocation("20060102-150405", id.Name()[:15], schedule.LocalTimezone()); err == nil {
				r.CreatedAt = &at
			}
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	writeJSON(w, http.StatusOK, map[string]any{"restore_root": root, "restores": out})
}

// handleRestoreManifest is GET /api/restores/{service}/{id}/manifest: the
// downloaded restore's _meta/backup.yaml, its SHA-256 and where "restore
// install-manifest" would install it. Nothing is changed.
func (s *Server) handleRestoreManifest(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	service, id := r.PathValue("service"), r.PathValue("id")
	if !manifest.ValidServiceName(service) || !tasks.RestoreIDRE.MatchString(id) {
		writeError(w, http.StatusNotFound, "no such restore")
		return
	}
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return
	}
	review, err := s.reviewManifest(c, service, filepath.Join(str(c["restore_root"]), service, id))
	if err != nil {
		writeErrorFrom(w, http.StatusUnprocessableEntity, "cannot read the restore's backup.yaml: ", err)
		return
	}
	writeJSON(w, http.StatusOK, review)
}

// handleUnitLog is GET /api/units/{unit}/log?lines=N: the unit's recent
// journal (a timer's log is its service's).
func (s *Server) handleUnitLog(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	unit := r.PathValue("unit")
	if !slices.Contains(units.UnitNames, unit) || strings.Contains(unit, "@") {
		writeError(w, http.StatusNotFound, "unknown unit")
		return
	}
	unit = strings.TrimSuffix(unit, ".timer")
	if !strings.HasSuffix(unit, ".service") {
		unit += ".service"
	}
	lines := 200
	if v := r.URL.Query().Get("lines"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 2000 {
			writeError(w, http.StatusBadRequest, "lines must be 1-2000")
			return
		}
		lines = n
	}
	res, err := s.run([]string{"journalctl", "--unit", unit, "--lines", strconv.Itoa(lines), "--no-pager", "--output", "short-iso", "--quiet"},
		runner.Options{Capture: true, NoCheck: true, Quiet: true, Timeout: 20 * time.Second})
	if err != nil || res.ReturnCode != 0 {
		writeError(w, http.StatusServiceUnavailable, "cannot read the journal: "+firstLine(res.Stderr+errString(err)))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unit": unit, "log": res.Stdout})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
