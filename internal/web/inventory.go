package web

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"

	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/treelist"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// maxInventory bounds one listing (about 100,000 entries).
const maxInventory = 8 << 20

// handleInventory is GET /api/inventory?dir=REL: "backupctl inventory"
// of services_root/REL, for the service editor's path picker. Only names
// and lstat metadata are read. The directory must be a real directory
// below services_root (no symlink on the way).
func (s *Server) handleInventory(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	c, err := s.loadConfig()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: "+err.Error())
		return
	}
	rel := r.URL.Query().Get("dir")
	if _, err := manifest.ValidateServiceRelativeDirectory(rel, "dir"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	root := filepath.Clean(str(c["services_root"]))
	dir := filepath.Join(root, rel)
	resolvedRoot, err1 := filepath.EvalSymlinks(root)
	resolved, err2 := filepath.EvalSymlinks(dir)
	if info, err := os.Lstat(dir); err1 != nil || err2 != nil || err != nil || !info.IsDir() ||
		resolved != filepath.Join(resolvedRoot, rel) {
		writeError(w, http.StatusNotFound, "no such directory below services_root: "+dir)
		return
	}
	if !s.inventoryBusy.TryLock() {
		writeError(w, http.StatusConflict, "another listing is running")
		return
	}
	defer s.inventoryBusy.Unlock()
	var buf bytes.Buffer
	if err := treelist.Write(&buf, dir); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "cannot list "+dir+": "+err.Error())
		return
	}
	if buf.Len() > maxInventory {
		writeError(w, http.StatusRequestEntityTooLarge, "the directory has too many entries to list; choose a subdirectory")
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
