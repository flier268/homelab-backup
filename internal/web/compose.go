package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

var (
	composeNames = []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"}
	// Compose loads the first of these next to the base file, but only
	// without -f. backupctl always passes -f, so compose.files must list it.
	composeOverrideNames = []string{"compose.override.yml", "compose.override.yaml", "docker-compose.override.yml", "docker-compose.override.yaml"}
)

// composeSummary is what the service editor suggests from a service's
// Compose files: names and paths only, never environment values or other
// content. The files are parsed without running Docker, so it is a
// suggestion; "backupctl validate" checks the real model.
type composeSummary struct {
	Files    []string        `json:"files"`
	EnvFile  string          `json:"env_file"`
	Services []string        `json:"services"`
	Volumes  []composeVolume `json:"volumes"`
	// Paths are existing files and directories the services use, relative
	// to the service directory and not overlapping each other.
	Paths   []composePath    `json:"paths"`
	Skipped []composeSkipped `json:"skipped"`
	// Databases hold their raw data files; Volumes and Paths do not.
	Databases []composeDatabase `json:"databases"`
	// Error says why the files could not be read; only Files and EnvFile
	// are set then.
	Error         string `json:"error"`
	err           error
	permissionFix // set by handleManifestGet
}

// composeVolume is a named volume an active service mounts. Name is set
// for external volumes only, which backup.yaml declares by exact name.
type composeVolume struct {
	Key  string `json:"key"`
	Name string `json:"name,omitempty"`
	// Data is set on a database's volume that also holds other files: the
	// directory in it with the raw data.
	Data string `json:"data,omitempty"`
}

type composePath struct {
	Path string `json:"path"`
	File bool   `json:"file"` // a regular file, not a directory
	// Services use the path or something below it, sorted.
	Services []string `json:"services"`
}

// composeUse is a host path as written in a Compose file and the service
// using it ("" for a config or secret no service refers to).
type composeUse struct{ path, service string }

// composeSkipped is something the editor cannot suggest as a source.
type composeSkipped struct {
	Value string `json:"value"`
	// Reason: anonymous, control, missing, outside, profile, special,
	// unparsed or variable.
	Reason string `json:"reason"`
	// Database is the database service whose raw data this is.
	Database string `json:"database,omitempty"`
}

// handleCompose is GET /api/compose?dir=REL[&file=F...][&env_file=E].
// Without file the Compose files and .env are detected.
func (s *Server) handleCompose(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	_, path, ok := s.manifestPath(w, r)
	if !ok {
		return
	}
	dir, query := filepath.Dir(path), r.URL.Query()
	files, envFile := query["file"], query.Get("env_file")
	if len(files) == 0 {
		writeJSON(w, http.StatusOK, detectCompose(dir))
		return
	}
	summary := summarizeCompose(dir, files, envFile)
	summary.Error += errs.Suggestion(summary.err)
	writeJSON(w, http.StatusOK, summary)
}

// firstRegular returns the first of names that is a regular file in dir.
func firstRegular(dir string, names ...string) string {
	for _, name := range names {
		if info, err := os.Lstat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
			return name
		}
	}
	return ""
}

// detectCompose picks the files "docker compose" would use in dir:
// COMPOSE_FILE from .env, or the default file and its override.
func detectCompose(dir string) composeSummary {
	envFile := firstRegular(dir, ".env")
	var files []string
	if envFile != "" {
		// An unreadable .env is reported by summarizeCompose.
		env, _ := readComposeEnv(filepath.Join(dir, envFile))
		separator := env["COMPOSE_PATH_SEPARATOR"]
		if separator == "" {
			separator = ":"
		}
		for _, file := range strings.Split(env["COMPOSE_FILE"], separator) {
			if file = strings.TrimSpace(file); file != "" && !slices.Contains(files, file) {
				files = append(files, file)
			}
		}
	}
	if len(files) == 0 {
		for _, names := range [][]string{composeNames, composeOverrideNames} {
			if name := firstRegular(dir, names...); name != "" {
				files = append(files, name)
			} else if len(files) == 0 {
				break
			}
		}
	}
	return summarizeCompose(dir, files, envFile)
}

func summarizeCompose(dir string, files []string, envFile string) composeSummary {
	p := composeParser{dir: dir, services: map[string]*composeService{}, volumes: map[string]map[string]any{},
		shared: map[string]string{}, refs: map[string][]string{}}
	err := p.load(files, envFile)
	if err == nil {
		p.collect()
	} else {
		p.out = composeSummary{Error: err.Error(), err: err}
	}
	out := p.out
	out.Files, out.EnvFile = append([]string{}, files...), envFile
	// Empty lists, not null, in the JSON.
	out.Services = append([]string{}, out.Services...)
	out.Volumes = append([]composeVolume{}, out.Volumes...)
	out.Paths = append([]composePath{}, out.Paths...)
	out.Skipped = append([]composeSkipped{}, out.Skipped...)
	out.Databases = append([]composeDatabase{}, out.Databases...)
	return out
}

type composeMount struct {
	source string
	kind   string // bind, volume, or a composeSkipped reason
	// subpath is the mounted directory of a volume; "" is all of it.
	subpath string
}

type composeService struct {
	mounts   map[string]composeMount // by container path; a later file replaces
	profiles []string
	image    string // not expanded
	command  string // the first word of entrypoint, else of command
	pgdata   string // PGDATA, not expanded
}

type composeParser struct {
	dir      string
	env      map[string]string
	controls []string // absolute Compose files and env file
	services map[string]*composeService
	volumes  map[string]map[string]any
	files    []composeUse        // env_file entries, not expanded
	shared   map[string]string   // "configs/KEY" or "secrets/KEY" to its file
	refs     map[string][]string // the services using a key of shared
	database string              // the database whose data is being collected
	subpaths map[string]bool     // volumes a database mounts a subpath of
	// serverData are the data mounts of services with a database image.
	serverData map[string]bool
	out        composeSummary
}

func (p *composeParser) skip(value, reason string) {
	if item := (composeSkipped{value, reason, p.database}); !slices.Contains(p.out.Skipped, item) {
		p.out.Skipped = append(p.out.Skipped, item)
	}
}

func (p *composeParser) load(files []string, envFile string) error {
	list := make([]any, len(files))
	for i, file := range files {
		list[i] = file
	}
	m := types.ServiceManifest{"_dir": p.dir, "compose": map[string]any{"files": list, "env_file": envFile}}
	paths, err := manifest.ComposeFilePaths(m)
	if err != nil {
		return err
	}
	envPath, err := manifest.ComposeEnvPath(m)
	if err != nil {
		return err
	}
	p.controls = paths
	if envPath != "" {
		p.controls = append(slices.Clone(paths), envPath)
		if p.env, err = readComposeEnv(envPath); err != nil {
			return err
		}
	}
	for _, path := range paths {
		text, err := readComposeText(path, false)
		if err != nil {
			return err
		}
		doc, err := config.ParseYAML(text)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		root, ok := doc.(map[string]any)
		if !ok {
			return errs.Invalidf("%s: the Compose file must be a mapping", path)
		}
		p.merge(root)
	}
	return nil
}

// readComposeText reads a Compose control file; private (env files, which
// hold secrets) also refuses any group/other access, as backups do.
func readComposeText(path string, private bool) (string, error) {
	if info, err := os.Lstat(path); err == nil && info.Size() > maxConfigFile {
		return "", errs.Invalidf("%s is too large", path)
	}
	return security.ReadControlText(path, security.ControlFileOptions{Private: private})
}

// readComposeEnv reads the simple KEY=VALUE lines of an env file. A value
// that refers to other variables is left out, so its users are reported as
// unresolved instead of guessed.
func readComposeEnv(path string) (map[string]string, error) {
	text, err := readComposeText(path, true)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		delete(env, key)
		literal := false
		if value != "" && (value[0] == '"' || value[0] == '\'') {
			literal = value[0] == '\''
			end := strings.IndexByte(value[1:], value[0])
			if end < 0 {
				continue
			}
			value = value[1 : end+1]
		} else if strings.HasPrefix(value, "#") {
			value = ""
		} else if i := strings.Index(value, " #"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
		if literal || !strings.ContainsAny(value, `$\`) {
			env[key] = value
		}
	}
	return env, nil
}

var composeVariable = regexp.MustCompile(`\$(?:\$|([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-?])([^{}$]*))?\})`)

// expand interpolates value; false means it uses a variable or a form that
// cannot be resolved here.
func (p *composeParser) expand(value string) (string, bool) {
	ok := !strings.Contains(composeVariable.ReplaceAllString(value, ""), "$")
	out := composeVariable.ReplaceAllStringFunc(value, func(match string) string {
		if match == "$$" {
			return "$"
		}
		g := composeVariable.FindStringSubmatch(match)
		v, set := p.env[g[1]+g[2]]
		if set && (v != "" || !strings.HasPrefix(g[3], ":")) {
			return v
		}
		if strings.HasSuffix(g[3], "-") {
			return g[4]
		}
		ok = false
		return match
	})
	return out, ok
}

func mapping(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// stringItems returns v, a string or a list, as its string items.
func stringItems(v any) []string {
	if s, ok := v.(string); ok {
		return []string{s}
	}
	list, _ := v.([]any)
	var out []string
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// merge adds one Compose file on top of the ones before it.
func (p *composeParser) merge(root map[string]any) {
	if root["include"] != nil {
		p.skip("include", "unparsed")
	}
	for key, v := range mapping(root["volumes"]) {
		if p.volumes[key] == nil {
			p.volumes[key] = map[string]any{}
		}
		for field, value := range mapping(v) {
			p.volumes[key][field] = value
		}
	}
	for _, section := range []string{"configs", "secrets"} {
		items := mapping(root[section])
		for _, key := range sortedKeys(items) {
			if file, ok := mapping(items[key])["file"].(string); ok {
				p.shared[section+"/"+key] = file
			}
		}
	}
	services := mapping(root["services"])
	for _, name := range sortedKeys(services) {
		service := mapping(services[name])
		s := p.services[name]
		if s == nil {
			s = &composeService{mounts: map[string]composeMount{}}
			p.services[name] = s
		}
		if image, ok := service["image"].(string); ok {
			s.image = image
		}
		for _, key := range []string{"command", "entrypoint"} {
			if words := strings.Fields(strings.Join(stringItems(service[key]), " ")); len(words) > 0 {
				s.command = words[0]
			}
		}
		if value, ok := environmentValue(service["environment"], "PGDATA"); ok {
			s.pgdata = value
		}
		s.profiles = append(s.profiles, stringItems(service["profiles"])...)
		for _, key := range []string{"extends", "volumes_from"} {
			if service[key] != nil {
				p.skip(name+"."+key, "unparsed")
			}
		}
		for _, section := range []string{"configs", "secrets"} {
			keys := stringItems(service[section])
			list, _ := service[section].([]any)
			for _, item := range list {
				if source, ok := mapping(item)["source"].(string); ok {
					keys = append(keys, source)
				}
			}
			for _, key := range keys {
				p.refs[section+"/"+key] = append(p.refs[section+"/"+key], name)
			}
		}
		for _, file := range stringItems(service["env_file"]) {
			p.files = append(p.files, composeUse{file, name})
		}
		if list, ok := service["env_file"].([]any); ok {
			for _, item := range list {
				if file, ok := mapping(item)["path"].(string); ok {
					p.files = append(p.files, composeUse{file, name})
				}
			}
		}
		mounts, _ := service["volumes"].([]any)
		for _, v := range mounts {
			if target, mount := p.mount(v); target != "" {
				s.mounts[target] = mount
			}
		}
	}
}

// mount parses one entry of a service's volumes. An empty target means the
// entry holds no data to back up (tmpfs and the like).
func (p *composeParser) mount(v any) (target string, mount composeMount) {
	if long := mapping(v); long != nil {
		kind := str(long["type"])
		source, _ := long["source"].(string)
		if source == "" {
			source, _ = long["src"].(string)
		}
		for _, key := range []string{"target", "dst", "destination"} {
			if s, ok := long[key].(string); ok && target == "" {
				target, _ = p.expand(s)
			}
		}
		if target == "" || kind != "bind" && kind != "volume" {
			return "", mount
		}
		target = filepath.Clean(target)
		if source == "" {
			return target, composeMount{source: target, kind: "anonymous"}
		}
		expanded, ok := p.expand(source)
		if !ok {
			return target, composeMount{source: source, kind: "variable"}
		}
		subpath, _ := mapping(long["volume"])["subpath"].(string)
		return target, composeMount{expanded, kind, strings.Trim(filepath.Clean("/"+subpath), "/")}
	}
	raw, _ := v.(string)
	if raw == "" {
		return "", mount
	}
	value, ok := p.expand(raw)
	if !ok {
		return raw, composeMount{source: raw, kind: "variable"}
	}
	parts := strings.Split(value, ":")
	if len(parts) == 1 {
		return filepath.Clean(value), composeMount{source: value, kind: "anonymous"}
	}
	kind := "volume"
	if parts[0] == "" {
		return raw, composeMount{source: raw, kind: "variable"}
	} else if strings.ContainsAny(parts[0][:1], "./~") {
		kind = "bind"
	}
	return filepath.Clean(parts[1]), composeMount{source: parts[0], kind: kind}
}

// collect turns the merged services into suggestions.
func (p *composeParser) collect() {
	active := strings.Split(p.env["COMPOSE_PROFILES"], ",")
	for i := range active {
		active[i] = strings.TrimSpace(active[i])
	}
	used, raw := map[string]bool{}, map[string]bool{}
	p.subpaths, p.serverData = map[string]bool{}, p.databaseSources()
	var paths []composeUse
	for _, name := range sortedKeys(p.services) {
		s := p.services[name]
		p.out.Services = append(p.out.Services, name)
		if len(s.profiles) > 0 && !slices.Contains(active, "*") &&
			!slices.ContainsFunc(s.profiles, func(profile string) bool { return slices.Contains(active, profile) }) {
			p.skip(name, "profile")
			continue
		}
		p.collectDatabase(name, s, raw)
		for _, target := range sortedKeys(s.mounts) {
			switch mount := s.mounts[target]; mount.kind {
			case "bind":
				paths = append(paths, composeUse{mount.source, name})
			case "volume":
				used[mount.source] = true
			case "anonymous":
				p.skip(name+":"+mount.source, mount.kind)
			default:
				p.skip(mount.source, mount.kind)
			}
		}
	}
	for _, database := range p.out.Databases {
		for i, volume := range database.Volumes {
			if volume.Data == "" {
				continue
			}
			if used[volume.Key] || p.subpaths[volume.Key] {
				used[volume.Key], raw[volume.Key] = true, false
			} else {
				database.Volumes[i].Data = ""
			}
		}
	}
	for _, key := range sortedKeys(used) {
		if raw[key] {
			continue // another service shares a database's volume
		}
		if volume, ok := p.volume(key); ok {
			p.out.Volumes = append(p.out.Volumes, volume)
		}
	}
	for _, key := range sortedKeys(p.shared) {
		users := p.refs[key]
		if len(users) == 0 {
			users = []string{""}
		}
		for _, name := range users {
			p.files = append(p.files, composeUse{p.shared[key], name})
		}
	}
	for _, file := range p.files {
		if expanded, ok := p.expand(file.path); ok {
			paths = append(paths, composeUse{expanded, file.service})
		} else {
			p.skip(file.path, "variable")
		}
	}
	p.out.Paths = p.hostPaths(paths)
}

// volume describes a named volume; false means it was skipped.
func (p *composeParser) volume(key string) (composeVolume, bool) {
	volume := p.volumes[key]
	external := mapping(volume["external"])
	if enabled, _ := volume["external"].(bool); !enabled && external == nil {
		return composeVolume{Key: key}, true
	}
	name, _ := volume["name"].(string)
	if name == "" {
		name, _ = external["name"].(string)
	}
	if name == "" {
		name = key
	}
	expanded, ok := p.expand(name)
	if !ok {
		p.skip(name, "variable")
		return composeVolume{}, false
	}
	return composeVolume{Key: key, Name: expanded}, true
}

func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// systemPaths are mounts of the host itself, not worth a notice.
var systemPaths = []string{"/dev", "/proc", "/run", "/sys", "/var/run", "/etc/localtime", "/etc/timezone"}

// hostPaths turns uses into sources that do not overlap each other.
func (p *composeParser) hostPaths(uses []composeUse) []composePath {
	root, err := filepath.EvalSymlinks(p.dir)
	if err != nil {
		root = p.dir
	}
	var found []composePath
	for _, use := range uses {
		value, path := use.path, use.path
		if !filepath.IsAbs(path) {
			path = filepath.Join(p.dir, path)
		}
		path = filepath.Clean(path)
		if slices.Contains(p.controls, path) {
			continue // suggested as a control file
		}
		if strings.HasPrefix(value, "~") || !within(path, p.dir) {
			if !slices.ContainsFunc(systemPaths, func(host string) bool { return within(path, host) }) {
				p.skip(value, "outside")
			}
			continue
		}
		// A path source may not contain backup.yaml or a control file.
		if slices.ContainsFunc(append([]string{filepath.Join(p.dir, "backup.yaml")}, p.controls...),
			func(control string) bool { return within(control, path) }) {
			p.skip(value, "control")
			continue
		}
		rel, _ := filepath.Rel(p.dir, path)
		resolved, err := filepath.EvalSymlinks(path)
		if errors.Is(err, fs.ErrNotExist) {
			p.skip(value, "missing")
			continue
		}
		info, statErr := os.Lstat(path)
		if err != nil || statErr != nil || resolved != filepath.Join(root, rel) || !info.IsDir() && !info.Mode().IsRegular() {
			p.skip(value, "special")
			continue
		}
		found = append(found, composePath{Path: rel, File: !info.IsDir(), Services: []string{use.service}})
	}
	// Parents sort before their children, which they already cover.
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	out := []composePath{}
	for _, item := range found {
		i := slices.IndexFunc(out, func(parent composePath) bool { return within(item.Path, parent.Path) })
		if i < 0 {
			i = len(out)
			out = append(out, composePath{Path: item.Path, File: item.File, Services: []string{}})
		}
		if name := item.Services[0]; name != "" && !slices.Contains(out[i].Services, name) {
			out[i].Services = append(out[i].Services, name)
			sort.Strings(out[i].Services)
		}
	}
	return out
}
