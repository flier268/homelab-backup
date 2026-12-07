package config

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/schedule"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// CFG is the global configuration path. It is a variable so tests can point it elsewhere.
var CFG = "/etc/homelab-backup/config.yaml"

// loadYAML is replaced by tests.
var loadYAML = LoadYAML

// trustedRootsWarningShown records that the retired trusted_data_roots
// warning was printed; it is printed once per process.
var trustedRootsWarningShown bool

var (
	allowedFields = []string{
		"version", "host_id", "services_root", "repository", "password_file",
		"rclone_config", "staging_root", "restore_root", "cache_root",
		"volume_helper_image", "docker_command", "state_root", "lock_file", "trusted_data_roots",
		"repository_env_file", "rclone", "check", "alert",
	}
	requiredStrings = []string{"host_id", "repository"}
	// Defaults fills in the paths a typical installation never changes; a
	// field that is present must still be a non-empty string.
	Defaults = []struct{ Key, Value string }{
		{"services_root", "/srv/stacks"},
		{"password_file", "/etc/homelab-backup/restic-password"},
		{"staging_root", "/var/lib/homelab-backup/staging"},
		{"restore_root", "/var/lib/homelab-backup/restores"},
		{"cache_root", "/var/cache/homelab-backup/restic"},
		{"volume_helper_image", "homelab/volume-rsync:1"},
		{"state_root", "/var/lib/homelab-backup/state"},
		{"lock_file", "/run/homelab-backup/backupctl.lock"},
	}
	// optionalPaths must be absolute paths when present: rclone_config is
	// needed only for rclone: repositories, repository_env_file only for
	// backends that take credentials from the environment.
	optionalPaths = []string{"rclone_config", "repository_env_file"}
	// optionalSections maps each optional section to its allowed fields.
	optionalSections = []struct {
		name   string
		fields []string
	}{
		{"rclone", []string{"bwlimit"}},
		{"check", []string{"read_data_subset"}},
		{"alert", []string{"max_success_age", "max_lock_age", "notify_url_file", "webhooks"}},
	}
)

// Problem is a configuration error found while validating config.yaml.
// Cfg reports it as errs.Die; Parse returns it, so the message can be shown
// without printing anything.
type Problem struct{ Message string }

func (p *Problem) Error() string { return p.Message }

func problemf(format string, args ...any) error {
	return &Problem{Message: fmt.Sprintf(format, args...)}
}

// asDie turns a Problem into errs.Die (ERROR line on stderr, exit status 1)
// and returns any other error unchanged.
func asDie(err error) error {
	var p *Problem
	if errors.As(err, &p) {
		return errs.Die(p.Message)
	}
	return err
}

// Cfg loads, validates and returns the global configuration. A missing or
// invalid configuration is reported as errs.Die (ERROR line on stderr, exit
// status 1).
func Cfg() (types.GlobalConfig, error) {
	c, err := load()
	if err != nil {
		return nil, err
	}
	if image := os.Getenv("HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE"); image != "" {
		c["volume_helper_image"] = image
	}
	for _, w := range discardRetired(c, CFG) {
		if w.once {
			if trustedRootsWarningShown {
				continue
			}
			trustedRootsWarningShown = true
		}
		fmt.Fprintf(stdio.Err, "WARNING: %s\n", w.message)
	}
	if err := validateBody(c, CFG); err != nil {
		return nil, asDie(err)
	}
	return c, nil
}

// Parse validates the content of a config.yaml the way Cfg validates the
// installed file, without reading or printing anything and without the
// release's helper image override. name is the path used in messages.
// Configuration errors are *Problem; warnings (retired fields that were
// dropped) are returned separately.
func Parse(data []byte, name string) (types.GlobalConfig, []string, error) {
	if !utf8.Valid(data) {
		return nil, nil, problemf("%s is not valid UTF-8", name)
	}
	text := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
	v, err := ParseYAML(text)
	if err != nil {
		return nil, nil, problemf("%s: %v", name, err)
	}
	c, err := header(v, name)
	if err != nil {
		return nil, nil, err
	}
	var warnings []string
	for _, w := range discardRetired(c, name) {
		warnings = append(warnings, w.message)
	}
	if err := validateBody(c, name); err != nil {
		return nil, warnings, err
	}
	return c, warnings, nil
}

// validateBody runs the checks that follow the header: optional sections,
// then root separation.
func validateBody(c types.GlobalConfig, name string) error {
	if err := validateOptionalSections(c, name); err != nil {
		return err
	}
	return validateRootSeparation(c)
}

// LockFile reads just enough of the config to
// select the lock guarding a full reload.
func LockFile() (string, error) {
	c, err := load()
	if err != nil {
		return "", err
	}
	return c["lock_file"].(string), nil
}

// load is _load_config followed by _validate_config_header.
func load() (types.GlobalConfig, error) {
	v, err := loadYAML(CFG, true)
	switch {
	case err == nil:
	case errs.Is(err, errs.NotFound):
		return nil, errs.Die("missing " + CFG)
	case errs.Is(err, errs.OS) || errs.Is(err, errs.Invalid) || errs.Is(err, YAMLFailed):
		return nil, errs.Die(errs.FormatRemediable("cannot securely read "+CFG, err))
	default:
		return nil, err
	}
	c, err := header(v, CFG)
	return c, asDie(err)
}

// header checks that v is a mapping with only known fields, the required
// strings and version 1, and fills in the path defaults.
func header(v any, name string) (types.GlobalConfig, error) {
	c, ok := v.(map[string]any)
	if !ok {
		return nil, problemf("%s must contain a YAML mapping", name)
	}
	return types.GlobalConfig(c), validateHeader(c, name)
}

func sortedKeysNotIn(m map[string]any, allowed []string) []string {
	var unknown []string
	for k := range m {
		if !contains(allowed, k) {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func validateHeader(c map[string]any, name string) error {
	if unknown := sortedKeysNotIn(c, allowedFields); len(unknown) > 0 {
		return problemf("%s: unsupported fields: [%s]", name, strings.Join(unknown, ", "))
	}
	for _, key := range requiredStrings {
		if s, ok := c[key].(string); !ok || s == "" {
			return problemf("%s: %s must be a non-empty string", name, key)
		}
	}
	if _, err := dockerCommand(c, name); err != nil {
		return err
	}
	for _, d := range Defaults {
		v, present := c[d.Key]
		if !present {
			c[d.Key] = d.Value
			continue
		}
		if s, ok := v.(string); !ok || s == "" {
			return problemf("%s: %s must be a non-empty string", name, d.Key)
		}
	}
	for _, key := range optionalPaths {
		if v, present := c[key]; present {
			if s, ok := v.(string); !ok || !strings.HasPrefix(s, "/") {
				return problemf("%s: %s must be an absolute path", name, key)
			}
		}
	}
	if version, ok := c["version"].(int); !ok || version != 1 {
		return problemf("%s: version must be 1", name)
	}
	return nil
}

// InstallDockerCommand reads the optional engine setting from the protected
// config, even when the rest of the configuration is incomplete.
func InstallDockerCommand() (string, error) {
	value, err := loadYAML(CFG, true)
	if errs.Is(err, errs.NotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	c, ok := value.(map[string]any)
	if !ok {
		return "", problemf("%s: expected a mapping", CFG)
	}
	return dockerCommand(c, CFG)
}

func dockerCommand(c map[string]any, name string) (string, error) {
	value, present := c["docker_command"]
	if !present {
		return "", nil
	}
	command, ok := value.(string)
	if !ok || command == "" || command == "." || command == ".." ||
		strings.IndexFunc(command, unicode.IsSpace) >= 0 || strings.ContainsRune(command, 0) ||
		(strings.Contains(command, "/") && !strings.HasPrefix(command, "/")) {
		return "", problemf("%s: docker_command must be a command name or absolute path without whitespace", name)
	}
	return command, nil
}

// retiredWarning is a warning about a dropped field; once means Cfg prints
// it only once per process.
type retiredWarning struct {
	message string
	once    bool
}

// discardRetired drops trusted_data_roots and alert.renotify_after, which
// older deployed configs may still carry, and returns the warnings.
func discardRetired(c types.GlobalConfig, name string) []retiredWarning {
	var warnings []retiredWarning
	if _, ok := c["trusted_data_roots"]; ok {
		delete(c, "trusted_data_roots")
		warnings = append(warnings, retiredWarning{name + ": trusted_data_roots is deprecated and ignored; remove it from the configuration", true})
	}
	if alert, ok := c["alert"].(map[string]any); ok {
		if _, ok := alert["renotify_after"]; ok {
			delete(alert, "renotify_after")
			warnings = append(warnings, retiredWarning{name + ": alert.renotify_after is no longer used and is ignored; remove it from the configuration", false})
		}
	}
	return warnings
}

func validateOptionalSections(c types.GlobalConfig, name string) error {
	sections := map[string]map[string]any{}
	for _, s := range optionalSections {
		v, present := c[s.name]
		if !present {
			continue
		}
		section, ok := v.(map[string]any)
		if !ok {
			return problemf("%s: %s must be a mapping", name, s.name)
		}
		if unknown := sortedKeysNotIn(section, s.fields); len(unknown) > 0 {
			return problemf("%s: unsupported %s fields: [%s]", name, s.name, strings.Join(unknown, ", "))
		}
		sections[s.name] = section
	}
	if v, ok := sections["rclone"]["bwlimit"]; ok {
		if _, isString := v.(string); !isString {
			return problemf("%s: rclone.bwlimit must be a string", name)
		}
	}
	if v, ok := sections["check"]["read_data_subset"]; ok {
		if s, isString := v.(string); !isString || s == "" {
			return problemf("%s: check.read_data_subset must be a non-empty string", name)
		}
	}
	alert := sections["alert"]
	for _, field := range []string{"max_success_age", "max_lock_age"} {
		if v, ok := alert[field]; ok {
			if _, err := schedule.ParseDuration(v, "alert."+field); err != nil {
				return problemf("%s: %v", name, err)
			}
		}
	}
	if v, ok := alert["notify_url_file"]; ok {
		if s, isString := v.(string); !isString || !strings.HasPrefix(s, "/") {
			return problemf("%s: alert.notify_url_file must be an absolute path", name)
		}
	}
	if v, ok := alert["webhooks"]; ok {
		if _, err := alerting.ValidateWebhooks(v); err != nil {
			return problemf("%s: %v", name, err)
		}
	}
	return nil
}

func validateRootSeparation(c types.GlobalConfig) error {
	str := func(key string) string { s, _ := c[key].(string); return s }
	roots := []string{"services_root", "staging_root", "restore_root"}
	for i, left := range roots {
		for _, right := range roots[i+1:] {
			overlap, err := security.PathsOverlap(str(left), str(right))
			if err != nil {
				return err
			}
			if overlap {
				return problemf("%s must not overlap %s", left, right)
			}
		}
	}
	protected := []string{"password_file", "rclone_config", "repository_env_file", "cache_root", "state_root", "lock_file"}
	for _, root := range []string{"staging_root", "restore_root"} {
		for _, name := range protected {
			if str(name) == "" {
				continue
			}
			overlap, err := security.PathsOverlap(str(root), str(name))
			if err != nil {
				return err
			}
			if overlap {
				return problemf("%s must not overlap %s", root, name)
			}
		}
		if repository := LocalRepositoryPath(str("repository")); repository != "" {
			overlap, err := security.PathsOverlap(str(root), repository)
			if err != nil {
				return err
			}
			if overlap {
				return problemf("%s must not overlap repository", root)
			}
		}
	}
	return nil
}

// LocalRepositoryPath returns the directory of a local restic repository
// ("/path" or "local:/path"), or "" for any other backend.
func LocalRepositoryPath(repository string) string {
	switch {
	case strings.HasPrefix(repository, "/"):
		return repository
	case strings.HasPrefix(repository, "local:/"):
		return strings.TrimPrefix(repository, "local:")
	}
	return ""
}

// UsesRclone reports whether repository is an rclone: backend.
func UsesRclone(repository string) bool { return strings.HasPrefix(repository, "rclone:") }
