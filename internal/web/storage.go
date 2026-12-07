package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/backup"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/restic"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// The storage page edits the files that hold secrets: the restic
// password, repository_env_file and rclone_config. Their content never
// leaves the server: GET returns metadata only and the version used for
// If-Match comes from the file's identity (inode, size, mtime), not from
// its content, so it cannot be used to guess a short secret.

// SecretFile is the metadata of one secret file.
type SecretFile struct {
	Field      string     `json:"field"` // the config.yaml key
	Path       *string    `json:"path"`  // nil: not configured
	Exists     bool       `json:"exists"`
	Version    string     `json:"version"`
	ModifiedAt *time.Time `json:"modified_at"`
	Error      *string    `json:"error"`
	// How to fix Error (e.g. the chmod for a file others can read).
	Remediation
}

// fail records err (and its fix) as the file's problem.
func (f *SecretFile) fail(err error) {
	f.Error, f.Remediation = ptr(err.Error()), remediationOf(err)
}

// RcloneRemote is one section of rclone.conf.
type RcloneRemote struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// Storage is GET /api/storage.
type Storage struct {
	Repository     *string        `json:"repository"` // credentials hidden
	ConfigError    *string        `json:"config_error"`
	ConfigFix      *Remediation   `json:"config_fix,omitempty"`
	Password       SecretFile     `json:"password_file"`
	EnvFile        SecretFile     `json:"repository_env_file"`
	EnvKeys        []string       `json:"env_keys"`
	RcloneConfig   SecretFile     `json:"rclone_config"`
	RcloneRemotes  []RcloneRemote `json:"rclone_remotes"`
	RcloneVersion  *string        `json:"rclone_version"` // nil: rclone is not installed
	RcloneRequired bool           `json:"rclone_required"`
}

// secretVersion identifies the current state of path without depending
// on its content ("absent" when it does not exist).
func secretVersion(path string) (string, *time.Time, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		if os.IsNotExist(err) {
			return absentETag, nil, nil
		}
		return "", nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", nil, err
	}
	modified := info.ModTime().UTC()
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%d:%d", st.Dev, st.Ino, st.Size, modified.UnixNano()))
	return hex.EncodeToString(sum[:12]), &modified, nil
}

func secretFile(c types.GlobalConfig, field string, private bool) (SecretFile, string) {
	return secretFileAt(field, str(c[field]), private)
}

// secretFileAt is the metadata of the secret file at path ("": not
// configured) and its text; field names it. An existing file is checked
// the way the CLI reads it (private: no group/other access at all), so a
// file the CLI would refuse shows the error and the command that fixes it.
func secretFileAt(field, path string, private bool) (SecretFile, string) {
	f := SecretFile{Field: field, Version: absentETag}
	if path == "" {
		return f, ""
	}
	f.Path = ptr(path)
	version, modified, err := secretVersion(path)
	if err != nil {
		f.fail(err)
		return f, ""
	}
	f.Version, f.ModifiedAt, f.Exists = version, modified, version != absentETag
	if !f.Exists {
		return f, ""
	}
	text, err := readSecretFile(path, private)
	if err != nil {
		f.fail(err)
	}
	return f, text
}

// readSecretFile returns the text of a configured secret file ("" when it
// does not exist). The file must be protected; repository_env_file must
// also be private (restic.Env requires that).
func readSecretFile(path string, private bool) (string, error) {
	text, err := security.ReadControlText(path, security.ControlFileOptions{Private: private})
	if errs.Is(err, errs.NotFound) {
		return "", nil
	}
	return text, err
}

func usesRclone(c types.GlobalConfig) bool {
	return strings.HasPrefix(str(c["repository"]), "rclone:") || str(c["rclone_config"]) != ""
}

func (s *Server) handleStorage(w http.ResponseWriter, _ *http.Request, _ string, _ auth.Session) {
	out := Storage{EnvKeys: []string{}, RcloneRemotes: []RcloneRemote{}}
	c, err := s.loadConfig()
	if err != nil {
		out.ConfigError, out.ConfigFix = ptr(err.Error()), fixOf(err)
		writeJSON(w, http.StatusOK, out)
		return
	}
	out.Repository = ptr(backup.RedactRepository(str(c["repository"])))
	out.Password, _ = secretFile(c, "password_file", false)
	var text string
	out.EnvFile, text = secretFile(c, "repository_env_file", true)
	if out.EnvFile.Exists && out.EnvFile.Error == nil {
		if env, err := restic.ParseEnvFile(*out.EnvFile.Path, text); err != nil {
			out.EnvFile.fail(err)
		} else {
			for k := range env {
				out.EnvKeys = append(out.EnvKeys, k)
			}
			sort.Strings(out.EnvKeys)
		}
	}
	out.RcloneConfig, text = secretFile(c, "rclone_config", false)
	if out.RcloneConfig.Exists && out.RcloneConfig.Error == nil {
		if sections, err := parseRcloneConf(text); err != nil {
			out.RcloneConfig.fail(err)
		} else {
			for _, sec := range sections {
				out.RcloneRemotes = append(out.RcloneRemotes, RcloneRemote{Name: sec.name, Type: sec.value("type")})
			}
		}
	}
	out.RcloneRequired = usesRclone(c)
	res, err := s.run([]string{"rclone", "version"}, runner.Options{Capture: true, NoCheck: true, Quiet: true, Timeout: 10 * time.Second})
	if err == nil && res.ReturnCode == 0 {
		out.RcloneVersion = ptr(strings.TrimPrefix(firstLine(res.Stdout), "rclone "))
	}
	writeJSON(w, http.StatusOK, out)
}

// secretTarget loads the config and the path of a secret file field; it
// writes the error response when there is none.
func (s *Server) secretTarget(w http.ResponseWriter, field string) (types.GlobalConfig, string, bool) {
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return nil, "", false
	}
	path := str(c[field])
	if path == "" {
		writeError(w, http.StatusConflict, field+" is not set in config.yaml; set it there first")
		return nil, "", false
	}
	return c, path, true
}

// writeSecret replaces a secret file with what build returns from its
// current text, under writeMu and If-Match (the file's version).
func (s *Server) writeSecret(w http.ResponseWriter, r *http.Request, path string, private bool, action string, build func(current string) ([]byte, error)) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	version, _, err := secretVersion(path)
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	if ifMatch(r) != version {
		w.Header().Set("ETag", `"`+version+`"`)
		writeError(w, http.StatusPreconditionFailed, "the file changed since the page was loaded; reload it and try again")
		return
	}
	current, err := readSecretFile(path, private)
	if err != nil {
		writeErrorFrom(w, http.StatusInternalServerError, "", err)
		return
	}
	content, buildErr := build(current)
	validate := func([]byte) error { return buildErr }
	if !s.commit(w, r, path, action, true, []byte(current), version != absentETag, content, validate) {
		return
	}
	version, modified, _ := secretVersion(path)
	w.Header().Set("ETag", `"`+version+`"`)
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "version": version, "modified_at": modified})
}

type resticPasswordWrite struct {
	AdminPassword string `json:"admin_password"`
	Password      string `json:"password"`
}

// handleResticPassword is PUT /api/storage/restic-password. It needs the
// administrator password again (or a recent POST /api/reauth). It writes the file only: the repository's
// key is not changed (that is "restic key passwd"), so this is for
// connecting to an existing repository or before "repo init".
func (s *Server) handleResticPassword(w http.ResponseWriter, r *http.Request, _ string, session auth.Session) {
	var req resticPasswordWrite
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return
	}
	if !s.accountAuth(w, r, session, req.AdminPassword, "restic-password.write") {
		return
	}
	_, path, ok := s.secretTarget(w, "password_file")
	if !ok {
		return
	}
	s.writeSecret(w, r, path, false, "restic-password.write", func(string) ([]byte, error) {
		p := req.Password
		switch {
		case p == "":
			return nil, errs.Invalidf("the repository password is empty")
		case strings.ContainsAny(p, "\r\n\x00"):
			return nil, errs.Invalidf("the repository password must be one line")
		case len(p) > 4096:
			return nil, errs.Invalidf("the repository password is longer than 4096 bytes")
		}
		return []byte(p + "\n"), nil
	})
}

type envWrite struct {
	Set    map[string]string `json:"set"`
	Remove []string          `json:"remove"`
}

// handleEnvFile is PUT /api/storage/env: sets and removes keys of
// repository_env_file. Other lines, comments included, stay as they are;
// values are never returned.
func (s *Server) handleEnvFile(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req envWrite
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"set": {"KEY": "value"}, "remove": ["KEY"]}`)
		return
	}
	_, path, ok := s.secretTarget(w, "repository_env_file")
	if !ok {
		return
	}
	s.writeSecret(w, r, path, true, "env-file.write", func(current string) ([]byte, error) {
		updated, err := mergeEnv(current, req.Set, req.Remove)
		if err != nil {
			return nil, err
		}
		_, err = restic.ParseEnvFile(path, updated)
		return []byte(updated), err
	})
}

// mergeEnv replaces or appends the KEY=VALUE lines of set and drops the
// lines of remove.
func mergeEnv(text string, set map[string]string, remove []string) (string, error) {
	for k, v := range set {
		if strings.ContainsAny(v, "\r\n\x00") || !utf8.ValidString(v) {
			return "", errs.Invalidf("the value of %s must be one line", k)
		}
		if slices.Contains(remove, k) {
			return "", errs.Invalidf("%s is both set and removed", k)
		}
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if text == "" {
		lines = nil
	}
	done := map[string]bool{}
	var out []string
	for _, line := range lines {
		key, _, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		trimmed := strings.TrimSpace(line)
		if !ok || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out = append(out, line)
			continue
		}
		if slices.Contains(remove, key) {
			continue
		}
		if v, ok := set[key]; ok {
			out = append(out, key+"="+v)
			done[key] = true
			continue
		}
		out = append(out, line)
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		if !done[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+set[k])
	}
	if len(out) == 0 {
		return "", nil
	}
	return strings.Join(out, "\n") + "\n", nil
}

// rcloneSection is one [name] section of rclone.conf with its lines
// (comments included) after the header.
type rcloneSection struct {
	name  string
	lines []string
}

func (s rcloneSection) value(key string) string {
	for _, l := range s.lines {
		k, v, ok := strings.Cut(l, "=")
		if ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var rcloneName = regexp.MustCompile(`^[\p{L}\p{N}_.+@]([\p{L}\p{N}_.+@ -]*[\p{L}\p{N}_.+@-])?$`)

// parseRcloneConf splits rclone.conf into sections. Lines before the
// first section must be blank or comments; an encrypted file is refused.
func parseRcloneConf(text string) ([]rcloneSection, error) {
	var out []rcloneSection
	seen := map[string]bool{}
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "RCLONE_ENCRYPT_V"):
			return nil, errs.Invalidf("the rclone configuration is encrypted; edit it with rclone config")
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			name := line[1 : len(line)-1]
			if !rcloneName.MatchString(name) {
				return nil, errs.Invalidf("line %d: %q is not a valid remote name", i+1, name)
			}
			if seen[name] {
				return nil, errs.Invalidf("line %d: remote %s appears twice", i+1, name)
			}
			seen[name] = true
			out = append(out, rcloneSection{name: name})
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
			if len(out) > 0 {
				out[len(out)-1].lines = append(out[len(out)-1].lines, raw)
			}
		case len(out) == 0:
			return nil, errs.Invalidf("line %d: expected a [remote] section first", i+1)
		case !strings.Contains(line, "="):
			return nil, errs.Invalidf("line %d: expected key = value", i+1)
		default:
			out[len(out)-1].lines = append(out[len(out)-1].lines, raw)
		}
	}
	for _, sec := range out {
		if sec.value("type") == "" {
			return nil, errs.Invalidf("remote %s has no type", sec.name)
		}
	}
	return out, nil
}

func renderRcloneConf(sections []rcloneSection) string {
	var b strings.Builder
	for i, sec := range sections {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("[" + sec.name + "]\n")
		lines := sec.lines
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		for _, l := range lines {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

type rcloneWrite struct {
	// Content holds the sections to add or replace, as printed by
	// "rclone config show NAME" on another computer.
	Content string   `json:"content"`
	Remove  []string `json:"remove"`
}

// handleRcloneConfig is PUT /api/storage/rclone: adds or replaces the
// pasted remotes and removes the named ones; other remotes are kept.
func (s *Server) handleRcloneConfig(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req rcloneWrite
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"content": "[remote]\n...", "remove": ["name"]}`)
		return
	}
	_, path, ok := s.secretTarget(w, "rclone_config")
	if !ok {
		return
	}
	s.writeSecret(w, r, path, false, "rclone-config.write", func(current string) ([]byte, error) {
		existing, err := parseRcloneConf(current)
		if err != nil {
			return nil, errs.Invalidf("the current %s: %v", path, err)
		}
		pasted, err := parseRcloneConf(string(normalizeNewlines([]byte(req.Content))))
		if err != nil {
			return nil, errs.Invalidf("the pasted configuration: %v", err)
		}
		if len(pasted) == 0 && len(req.Remove) == 0 {
			return nil, errs.Invalidf("nothing to change: paste at least one [remote] section")
		}
		return mergeRclone(existing, pasted, req.Remove), nil
	})
}

// mergeRclone drops the remove names and the sections pasted replaces
// from existing and appends pasted.
func mergeRclone(existing, pasted []rcloneSection, remove []string) []byte {
	var out []rcloneSection
	for _, sec := range existing {
		if slices.Contains(remove, sec.name) || slices.ContainsFunc(pasted, func(p rcloneSection) bool { return p.name == sec.name }) {
			continue
		}
		out = append(out, sec)
	}
	out = append(out, pasted...)
	return []byte(renderRcloneConf(out))
}
