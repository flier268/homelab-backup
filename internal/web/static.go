package web

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	homelabbackup "github.com/flier268/homelab-backup"
)

// WebApp returns the embedded web app: webui/dist when the build has it,
// otherwise the placeholder page.
func WebApp() (fs.FS, bool) {
	if dist, err := fs.Sub(homelabbackup.WebUI, "webui/dist"); err == nil {
		if _, err := fs.Stat(dist, "index.html"); err == nil {
			return dist, true
		}
	}
	placeholder, _ := fs.Sub(homelabbackup.WebUI, "webui/placeholder")
	return placeholder, false
}

// staticHandler serves the web app. Paths without a file fall back to
// index.html (the app routes in the browser). Hashed assets are cached
// for a year; index.html is never cached, so an upgrade takes effect on
// reload.
func (s *Server) staticHandler() http.Handler {
	files := http.FileServerFS(s.static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" || name == "index.html" {
			s.serveIndex(w, r)
			return
		}
		if info, err := fs.Stat(s.static, name); err != nil || info.IsDir() {
			// A missing asset is a stale page after an upgrade, not an
			// app route.
			if strings.HasPrefix(name, "assets/") {
				http.NotFound(w, r)
				return
			}
			s.serveIndex(w, r)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(s.static, "index.html")
	if err != nil {
		writeError(w, http.StatusNotFound, "this build has no web UI")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}
