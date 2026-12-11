package manifest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

var (
	serviceRE       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	displayNameRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*(?: [A-Za-z0-9][A-Za-z0-9_.-]*)*$`)
	dockerVolumeRE  = serviceRE
	containerNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
)

// ValidDisplayName reports whether v is a valid display name.
func ValidDisplayName(v any) bool {
	s, ok := v.(string)
	return ok && displayNameRE.MatchString(s)
}

// ValidServiceName reports whether v is a valid service ID.
func ValidServiceName(v any) bool {
	s, ok := v.(string)
	return ok && serviceRE.MatchString(s)
}

// ValidateDockerVolumeName accepts only
// Docker-managed named volumes; host paths, mount syntax and driver options
// are refused. field names the value in the error ("" is the default).
func ValidateDockerVolumeName(v any, field string) (string, error) {
	s, ok := v.(string)
	if !ok || !dockerVolumeRE.MatchString(s) {
		if field == "" {
			field = "Docker volume name"
		}
		return "", errs.Invalidf("%s must be a safe Docker volume name", field)
	}
	return s, nil
}

// ServiceLabel returns "name [service]" when the display name
// differs from the service ID.
func ServiceLabel(m types.ServiceManifest) string {
	service, ok := m["service"]
	if !ok {
		service = "<unnamed>"
	}
	name, ok := m["name"]
	if !ok {
		name = service
	}
	if reflect.DeepEqual(name, service) {
		return str(service)
	}
	return str(name) + " [" + str(service) + "]"
}

// ValidateServiceRelativeDirectory checks the directory of a service
// relative to services_root. field "" is the default "service directory".
func ValidateServiceRelativeDirectory(v any, field string) (string, error) {
	if field == "" {
		field = "service directory"
	}
	value, ok := v.(string)
	if !ok || value == "" {
		return "", errs.Invalidf("%s must be a non-empty relative path", field)
	}
	var parts []string // drop empty and "." components
	for _, p := range strings.Split(value, "/") {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	if strings.HasPrefix(value, "/") || strings.Join(parts, "/") != value || len(parts) == 0 {
		return "", errs.Invalidf("%s must be a normalized relative path", field)
	}
	for _, p := range parts {
		if !ValidDisplayName(p) {
			return "", errs.Invalidf("%s contains an unsupported path component", field)
		}
	}
	return value, nil
}

// discovered finds every entry named backup.yaml under root, sorted
// component by component. Symlinked directories are not entered;
// unreadable directories are skipped.
func discovered(root string) []string {
	var found []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() && path != root {
				return fs.SkipDir
			}
			return nil
		}
		if path != root && d.Name() == "backup.yaml" {
			found = append(found, path)
		}
		return nil
	})
	// Compare component-wise: "/" sorts before any name byte.
	key := func(p string) string { return strings.ReplaceAll(p, "/", "\x00") }
	sort.Slice(found, func(i, j int) bool { return key(found[i]) < key(found[j]) })
	return found
}

func loadDiscovered(root, path string) (types.ServiceManifest, error) {
	dir, rel, err := manifestLocation(root, path)
	if err != nil {
		return nil, err
	}
	v, err := config.LoadYAML(path, true)
	if err != nil {
		if errs.Is(err, config.YAMLFailed) {
			return nil, errs.Invalidf("%s: invalid manifest YAML: %v", path, err)
		}
		return nil, err
	}
	return manifestFromYAML(v, path, dir, rel)
}

// manifestLocation checks the directory of a backup.yaml at path below
// root: a valid service relative directory and a protected control
// directory. It returns the directory and its path relative to root.
func manifestLocation(root, path string) (dir, rel string, err error) {
	dir = filepath.Dir(path)
	rel, err = filepath.Rel(root, dir)
	if err != nil {
		return "", "", errs.FromOS(err)
	}
	if _, err := ValidateServiceRelativeDirectory(rel, path+" parent directory"); err != nil {
		return "", "", err
	}
	if _, err := security.ValidateControlDirectory(dir, false); err != nil {
		return "", "", err
	}
	return dir, rel, nil
}

// ParseManifest parses candidate content for the backup.yaml at path
// below services_root root the way the scan loads the installed file
// (location checks, YAML, enabled flag), without reading path. The result
// still needs ValidateManifest.
func ParseManifest(root, path string, data []byte) (types.ServiceManifest, error) {
	dir, rel, err := manifestLocation(root, path)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, errs.Invalidf("%s is not valid UTF-8", path)
	}
	text := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
	v, err := config.ParseYAML(text)
	if err != nil {
		return nil, errs.Invalidf("%s: invalid manifest YAML: %v", path, err)
	}
	return manifestFromYAML(v, path, dir, rel)
}

func manifestFromYAML(v any, path, dir, rel string) (types.ServiceManifest, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errs.Invalidf("%s: manifest must be a YAML mapping", path)
	}
	if enabled, ok := m["enabled"]; ok {
		if _, isBool := enabled.(bool); !isBool {
			return nil, errs.Invalidf("%s: enabled must be boolean", path)
		}
	}
	m["_path"], m["_dir"], m["_relative_dir"] = path, dir, rel
	return m, nil
}

type scan struct {
	loaded    []types.ServiceManifest
	byService map[string][]types.ServiceManifest
	invalid   []scanError
}

type scanError struct {
	path string
	err  error
}

func manifestScan(c types.GlobalConfig) (*scan, error) {
	s := &scan{byService: map[string][]types.ServiceManifest{}}
	root, _ := c["services_root"].(string)
	root, err := security.ValidateControlDirectory(root, false)
	if err != nil {
		return nil, err
	}
	for _, path := range discovered(root) {
		m, err := loadDiscovered(root, path)
		if err != nil {
			s.invalid = append(s.invalid, scanError{path, err})
			continue
		}
		s.loaded = append(s.loaded, m)
		if ValidServiceName(m["service"]) {
			name := m["service"].(string)
			s.byService[name] = append(s.byService[name], m)
		}
	}
	return s, nil
}

func duplicateError(service string, values []types.ServiceManifest) error {
	paths := make([]string, len(values))
	for i, v := range values {
		paths[i] = str(v["_path"])
	}
	return errs.Invalidf("duplicate service ID %s: %s", errs.Quote(service), strings.Join(paths, ", "))
}

// Manifests returns every manifest under services_root.
// Invalid and duplicate-ID manifests are reported through onError and left
// out; with onError nil the first problem is returned as an error.
func Manifests(c types.GlobalConfig, includeDisabled bool, onError func(path string, err error)) ([]types.ServiceManifest, error) {
	s, err := manifestScan(c)
	if err != nil {
		return nil, err
	}
	if len(s.invalid) > 0 {
		if onError == nil {
			return nil, s.invalid[0].err
		}
		for _, e := range s.invalid {
			onError(e.path, e.err)
		}
	}
	var services []string
	for service, values := range s.byService {
		if len(values) > 1 {
			services = append(services, service)
		}
	}
	sort.Strings(services)
	dup := map[string]bool{}
	for _, service := range services {
		values := s.byService[service]
		err := duplicateError(service, values)
		if onError == nil {
			return nil, err
		}
		for _, v := range values {
			onError(str(v["_path"]), err)
		}
		dup[service] = true
	}
	var out []types.ServiceManifest
	for _, m := range s.loaded {
		if name, ok := m["service"].(string); ok && dup[name] {
			continue
		}
		if includeDisabled || m["enabled"] != false {
			out = append(out, m)
		}
	}
	return out, nil
}

// FindManifest returns the manifest of service name. It returns nil when the name
// is unknown or the service is disabled and includeDisabled is false.
func FindManifest(c types.GlobalConfig, name string, includeDisabled bool) (types.ServiceManifest, error) {
	if !ValidServiceName(name) {
		return nil, nil
	}
	s, err := manifestScan(c)
	if err != nil {
		return nil, err
	}
	matches := s.byService[name]
	if len(matches) > 1 {
		return nil, duplicateError(name, matches)
	}
	if len(matches) == 0 || (matches[0]["enabled"] == false && !includeDisabled) {
		return nil, nil
	}
	return matches[0], nil
}

// servicesRootMissing reports whether services_root does not exist yet, as
// on a new host during disaster recovery. The parts of the path that do
// exist must still be protected control directories.
func servicesRootMissing(c types.GlobalConfig) (bool, error) {
	root, _ := c["services_root"].(string)
	p, err := security.ValidateControlDirectory(root, true)
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(p)
	return errors.Is(err, fs.ErrNotExist), nil
}

// FindManifestAllowMissingRoot is FindManifest, except that a services_root
// that does not exist yet has no manifests instead of being an error. A
// download-only restore uses it: the snapshot's _meta/backup.yaml is what
// a new host has before the service directory exists.
func FindManifestAllowMissingRoot(c types.GlobalConfig, name string, includeDisabled bool) (types.ServiceManifest, error) {
	if missing, err := servicesRootMissing(c); err != nil || missing {
		return nil, err
	}
	return FindManifest(c, name, includeDisabled)
}

// LocalServices returns the service IDs that have a backup.yaml below
// services_root: disabled services and duplicate IDs included, files whose
// service ID cannot be read left out. A services_root that does not exist
// yet has none.
func LocalServices(c types.GlobalConfig) (map[string]bool, error) {
	out := map[string]bool{}
	if missing, err := servicesRootMissing(c); err != nil || missing {
		return out, err
	}
	s, err := manifestScan(c)
	if err != nil {
		return nil, err
	}
	for name := range s.byService {
		out[name] = true
	}
	return out, nil
}

// Manifest returns the one enabled manifest for a service ID, or an
// errs.Invalid.
func Manifest(c types.GlobalConfig, name string) (types.ServiceManifest, error) {
	m, err := FindManifest(c, name, false)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errs.Invalidf("unknown or disabled service: %s", name)
	}
	return m, nil
}

// RequiresDocker reports whether m needs Docker: every consistency mode
// except "files" does.
func RequiresDocker(m types.ServiceManifest) bool {
	consistency, ok := m["consistency"].(map[string]any)
	if !ok {
		return true
	}
	mode, present := consistency["mode"]
	return !present || mode != "files"
}
