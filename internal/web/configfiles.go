package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	homelabbackup "github.com/flier268/homelab-backup"
	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

const (
	// absentETag is the ETag of a file that does not exist yet.
	absentETag = "absent"
	// keepBackups old versions are kept as NAME.bak.TIMESTAMP.
	keepBackups = 5
	// maxConfigFile bounds config.yaml and backup.yaml.
	maxConfigFile = 256 << 10
)

func etagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fileDoc is the GET response for an editable file.
type fileDoc struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Content string `json:"content"`
	ETag    string `json:"etag"`
	// IsExample: config.yaml is still the example "install" wrote (the
	// first-run wizard replaces it).
	IsExample bool `json:"is_example"`
	// Compose prefills a backup.yaml that does not exist yet.
	Compose *composeSummary `json:"compose,omitempty"`
}

type fileWrite struct {
	Content string `json:"content"`
}

// writeProblem is a 422 body: the validator's message.
type writeProblem struct {
	Error    string   `json:"error"`
	Problems []string `json:"problems"`
	permissionFix
}

// readEditable returns the content and ETag of path ("" and absentETag
// when it does not exist). The file must be a protected regular file.
func readEditable(path string) ([]byte, string, error) {
	text, err := security.ReadControlText(path, security.ControlFileOptions{})
	if errs.Is(err, errs.NotFound) {
		return nil, absentETag, nil
	}
	if err != nil {
		return nil, "", err
	}
	return []byte(text), etagOf([]byte(text)), nil
}

// ifMatch returns the request's If-Match ETag without quotes.
func ifMatch(r *http.Request) string {
	return strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
}

// writeEditable is the write path for config files the browser edits as
// text: If-Match must equal the current content's ETag (412 otherwise:
// someone else changed the file), then commit.
func (s *Server) writeEditable(w http.ResponseWriter, r *http.Request, path, action string, requireGlobalLock bool, content []byte, validate func([]byte) error) {
	content = normalizeNewlines(content)
	if len(content) > maxConfigFile {
		writeError(w, http.StatusRequestEntityTooLarge, "the file is too large")
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	current, etag, err := readEditable(path)
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	if want := ifMatch(r); want != etag {
		w.Header().Set("ETag", `"`+etag+`"`)
		writeError(w, http.StatusPreconditionFailed, "the file changed since it was loaded (by the CLI, an editor or another browser); reload it and apply your changes again")
		return
	}
	if !s.commit(w, r, path, action, requireGlobalLock, current, etag != absentETag, content, validate) {
		return
	}
	newETag := etagOf(content)
	w.Header().Set("ETag", `"`+newETag+`"`)
	writeJSON(w, http.StatusOK, fileDoc{Path: path, Exists: true, Content: string(content), ETag: newETag})
}

// normalizeNewlines turns "\r\n" and "\r" into "\n", as ReadControlText
// does when the file is read back.
func normalizeNewlines(data []byte) []byte {
	return []byte(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"))
}

// commit writes content to path after the caller checked its
// precondition, holding writeMu. It writes the error response itself and
// reports success:
//  1. validate must accept the new content (422);
//  2. when requireGlobalLock is true, the global lock must be free (409:
//     a backup or maintenance reads these files; the browser keeps the
//     draft and can retry);
//  3. the old version (current, when existed) is kept as
//     NAME.bak.TIMESTAMP, the newest 5;
//  4. the new content is written atomically (0600, fsync);
//  5. it is read back and compared.
//
// The audit record names the previous version's file, never the content.
func (s *Server) commit(w http.ResponseWriter, r *http.Request, path, action string, requireGlobalLock bool, current []byte, existed bool, content []byte, validate func([]byte) error) bool {
	if err := validate(content); err != nil {
		problem := writeProblem{Error: "the file is not valid; nothing was written", Problems: []string{err.Error() + errs.Suggestion(err)}}
		if c, loadErr := s.loadConfig(); loadErr == nil && path != s.configPath {
			problem.permissionFix = servicePermissionFix(err, str(c["services_root"]), filepath.Dir(path), composeEnvFile(content))
		}
		writeJSON(w, http.StatusUnprocessableEntity, problem)
		return false
	}
	if requireGlobalLock {
		release, ok := s.takeGlobalLock(w)
		if !ok {
			return false
		}
		defer release()
	}
	detail := path
	if existed {
		backup := s.backupName(path)
		if err := security.AtomicWriteFile(backup, current); err != nil {
			writeErrorFrom(w, http.StatusInternalServerError, "cannot keep the previous version: ", err)
			return false
		}
		pruneBackups(path)
		detail += " (previous version: " + filepath.Base(backup) + ")"
	}
	if err := security.AtomicWriteFile(path, content); err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return false
	}
	written, err := security.ReadControlText(path, security.ControlFileOptions{})
	if err != nil || written != string(content) {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("%s was written but does not read back the same: %v", path, err))
		return false
	}
	s.audit.Record(clientAddress(r), action, detail)
	return true
}

// takeGlobalLock takes the global lock without waiting; when it is busy it
// writes the 409 and reports false.
func (s *Server) takeGlobalLock(w http.ResponseWriter) (release func(), ok bool) {
	lockPath := s.lockPath()
	held, err := lock.Acquire(lockPath, lock.Options{NonBlocking: true})
	if errors.Is(err, lock.ErrBusy) {
		holder, _ := s.lockHolder(lockPath)
		writeLockBusy(w, holder, " and reads this file")
		return nil, false
	}
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "global lock: ", err)
		return nil, false
	}
	return func() { held.Release() }, true
}

// backupName is a new NAME.bak.TIMESTAMP; names sort by age.
func (s *Server) backupName(path string) string {
	base := fmt.Sprintf("%s.bak.%s", path, s.now().UTC().Format("20060102T150405.000000Z"))
	name := base
	for i := 1; ; i++ {
		if _, err := os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return name
		}
		name = fmt.Sprintf("%s-%02d", base, i)
	}
}

// pruneBackups keeps the newest keepBackups NAME.bak.* files.
func pruneBackups(path string) {
	matches, _ := filepath.Glob(path + ".bak.*")
	sort.Strings(matches)
	for len(matches) > keepBackups {
		_ = os.Remove(matches[0])
		matches = matches[1:]
	}
}

// lockPath is the configured global lock, or the default when the
// configuration cannot be read (the web UI is how it gets fixed).
func (s *Server) lockPath() string {
	if c, err := s.loadConfig(); err == nil && str(c["lock_file"]) != "" {
		return str(c["lock_file"])
	}
	return s.defaultLock
}

// GET/PUT /api/config: /etc/homelab-backup/config.yaml.
func (s *Server) handleConfigGet(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	data, etag, err := readEditable(s.configPath)
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	example, _ := homelabbackup.Files.ReadFile("config.yaml.example")
	w.Header().Set("ETag", `"`+etag+`"`)
	writeJSON(w, http.StatusOK, fileDoc{Path: s.configPath, Exists: etag != absentETag, Content: string(data), ETag: etag,
		IsExample: etag != absentETag && string(data) == string(normalizeNewlines(example))})
}

func (s *Server) handleConfigPut(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req fileWrite
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "expected {\"content\": \"...\"}")
		return
	}
	s.writeEditable(w, r, s.configPath, "config.write", true, []byte(req.Content), func(data []byte) error {
		_, _, err := config.Parse(data, s.configPath)
		return err
	})
}

// ManifestFile is one directory below services_root that has, or may
// get, a backup.yaml.
type ManifestFile struct {
	Dir     string  `json:"dir"` // relative to services_root
	Path    string  `json:"path"`
	Exists  bool    `json:"exists"`
	Service *string `json:"service"`
	Error   *string `json:"error"`
	Remediation
}

// handleManifestList is GET /api/manifests: every backup.yaml, plus the
// first-level directories that hold a Compose file but no backup.yaml yet.
func (s *Server) handleManifestList(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return
	}
	root := str(c["services_root"])
	out := []ManifestFile{}
	seen := map[string]bool{}
	ms, err := s.manifests(c, true, func(path string, err error) {
		rel, _ := filepath.Rel(root, filepath.Dir(path))
		seen[rel] = true
		out = append(out, ManifestFile{Dir: rel, Path: path, Exists: true, Error: ptr(err.Error()), Remediation: remediationOf(err)})
	})
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	for _, m := range ms {
		rel := str(m["_relative_dir"])
		seen[rel] = true
		out = append(out, ManifestFile{Dir: rel, Path: str(m["_path"]), Exists: true, Service: ptr(str(m["service"]))})
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !e.IsDir() || seen[e.Name()] || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if hasCompose(filepath.Join(root, e.Name())) {
			out = append(out, ManifestFile{Dir: e.Name(), Path: filepath.Join(root, e.Name(), "backup.yaml")})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dir < out[j].Dir })
	writeJSON(w, http.StatusOK, map[string]any{"services_root": root, "manifests": out})
}

// manifestPath resolves ?dir= to services_root/DIR/backup.yaml. The
// directory must exist and be a protected directory (no symlinks, root
// owned, not group/world writable).
func (s *Server) manifestPath(w http.ResponseWriter, r *http.Request) (types.GlobalConfig, string, bool) {
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return nil, "", false
	}
	rel := r.URL.Query().Get("dir")
	if _, err := manifest.ValidateServiceRelativeDirectory(rel, "dir"); err != nil {
		writeErrorFrom(w, http.StatusBadRequest, "", err)
		return nil, "", false
	}
	dir := filepath.Join(str(c["services_root"]), rel)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		writeError(w, http.StatusNotFound, "no such service directory: "+dir)
		return nil, "", false
	}
	if _, err := security.ValidateControlDirectory(dir, false); err != nil {
		writeServiceError(w, http.StatusBadRequest, err, str(c["services_root"]), dir, "")
		return nil, "", false
	}
	return c, filepath.Join(dir, "backup.yaml"), true
}

func (s *Server) handleManifestGet(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	c, path, ok := s.manifestPath(w, r)
	if !ok {
		return
	}
	root, dir := str(c["services_root"]), filepath.Dir(path)
	data, etag, err := readEditable(path)
	if err != nil {
		writeServiceError(w, http.StatusInternalServerError, err, root, dir, "")
		return
	}
	doc := fileDoc{Path: path, Exists: etag != absentETag, Content: string(data), ETag: etag}
	if !doc.Exists && hasCompose(dir) {
		doc.Compose = ptr(detectCompose(dir))
		doc.Compose.permissionFix = servicePermissionFix(doc.Compose.err, root, dir, doc.Compose.EnvFile)
	}
	w.Header().Set("ETag", `"`+etag+`"`)
	writeJSON(w, http.StatusOK, doc)
}

func (s *Server) handleManifestPut(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req fileWrite
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "expected {\"content\": \"...\"}")
		return
	}
	c, path, ok := s.manifestPath(w, r)
	if !ok {
		return
	}
	if _, etag, err := readEditable(path); err == nil && etag == absentETag && !hasCompose(filepath.Dir(path)) {
		writeError(w, http.StatusUnprocessableEntity, "a new backup.yaml goes next to the service's Compose file; this directory has none")
		return
	}
	s.writeEditable(w, r, path, "manifest.write", true, []byte(req.Content), func(data []byte) error {
		m, err := s.validateManifestCandidate(c, path, data)
		if err != nil || !manifest.RequiresDocker(m) {
			return err
		}
		_, _, err = manifest.ValidateComposeControls(m)
		return err
	})
}

// composeEnvFile returns compose.env_file of a backup.yaml candidate, ""
// when it has none or is not a mapping.
func composeEnvFile(data []byte) string {
	doc, err := config.ParseYAML(string(data))
	if err != nil {
		return ""
	}
	root, _ := doc.(map[string]any)
	compose, _ := root["compose"].(map[string]any)
	env, _ := compose["env_file"].(string)
	return env
}

// validateManifestCandidate checks the manifest structure and ensures its
// service ID is not used by another manifest.
func (s *Server) validateManifestCandidate(c types.GlobalConfig, path string, data []byte) (types.ServiceManifest, error) {
	m, err := manifest.ParseManifest(str(c["services_root"]), path, data)
	if err != nil {
		return nil, err
	}
	if err := manifest.ValidateManifest(m); err != nil {
		return nil, err
	}
	others, err := s.manifests(c, true, func(string, error) {})
	if err != nil {
		return nil, err
	}
	for _, o := range others {
		if o["service"] == m["service"] && str(o["_path"]) != path {
			return nil, errs.Invalidf("service ID %s is already used by %s", errs.Quote(str(m["service"])), str(o["_path"]))
		}
	}
	return m, nil
}

// hasCompose reports whether dir holds a Compose file.
func hasCompose(dir string) bool {
	return firstRegular(dir, composeNames...) != ""
}
