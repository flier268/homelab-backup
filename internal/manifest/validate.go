package manifest

import (
	"fmt"
	"sort"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/identity"
	"github.com/flier268/homelab-backup/internal/schedule"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

// RetentionFlags is RETENTION_FLAGS: manifest key and restic flag, in order.
var RetentionFlags = [][2]string{
	{"keep_last", "--keep-last"},
	{"keep_hourly", "--keep-hourly"},
	{"keep_daily", "--keep-daily"},
	{"keep_weekly", "--keep-weekly"},
	{"keep_monthly", "--keep-monthly"},
	{"keep_yearly", "--keep-yearly"},
}

// retiredManifestFields are accepted and ignored: deployed manifests and the
// _meta/backup.yaml copies inside old snapshots still carry them.
var retiredManifestFields = []string{"create_snapshot_if_unchanged"}

var (
	manifestFields = append([]string{
		"version", "service", "name", "enabled", "schedule", "retention",
		"compose", "consistency", "actions", "sources", "_path", "_dir",
		"_relative_dir", "_snapshot_manifest", "_restore_manifest_requested",
	}, retiredManifestFields...)
	actionFields       = []string{"name", "command", "script", "timeout", "required", "run_as", "skip_if_not_running"}
	consistencyFields  = []string{"mode", "timeout", "before", "after"}
	composeFields      = []string{"files", "env_file"}
	sourcesFields      = []string{"paths", "volumes"}
	pathSourceFields   = []string{"id", "path", "required", "include", "exclude"}
	volumeSourceFields = []string{"id", "name", "compose_volume", "required", "exclude"}
	consistencyModes   = []string{"stop", "hooks", "external", "live", "snapshot", "files"}
	operations         = []string{"backup", "restore"}
	phases             = []string{"before", "after", "finally", "on_success", "on_failure"}
	legacyPhases       = []string{"before", "finally", "on_success", "on_failure"}
)

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// unknownKeys returns the keys of m outside allowed, sorted and formatted
// as a list; "" when there is none.
func unknownKeys(m map[string]any, allowed ...string) string {
	var unknown []string
	for k := range m {
		if !contains(allowed, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return ""
	}
	sort.Strings(unknown)
	return "[" + strings.Join(unknown, ", ") + "]"
}

// getd returns m[key], or def for an absent key: the default applies only
// to an absent key, so an explicit null stays nil.
func getd(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// positiveInt reports whether v is an int (not a bool) greater than zero.
func positiveInt(v any) bool {
	n, ok := v.(int)
	return ok && n > 0
}

// strList reports whether v is a list of at least minLen strings that all
// satisfy ok.
func strList(v any, minLen int, ok func(string) bool) bool {
	list, isList := v.([]any)
	if !isList || len(list) < minLen {
		return false
	}
	for _, item := range list {
		if s, isStr := item.(string); !isStr || !ok(s) {
			return false
		}
	}
	return true
}

func nonEmpty(s string) bool { return s != "" }
func anyString(string) bool  { return true }

func pathOf(m types.ServiceManifest) string {
	if p, ok := m["_path"]; ok {
		return str(p)
	}
	return "<manifest>"
}

// ValidateRetention validates the retention settings of m.
func ValidateRetention(m types.ServiceManifest) error {
	path := pathOf(m)
	retention, ok := m["retention"].(map[string]any)
	if !ok || len(retention) == 0 {
		return errs.Invalidf("%s: retention must be a non-empty mapping", path)
	}
	var keys []string
	for _, f := range RetentionFlags {
		keys = append(keys, f[0])
	}
	if unknown := unknownKeys(retention, keys...); unknown != "" {
		return errs.Invalidf("%s: unsupported retention fields: %s", path, unknown)
	}
	found, keeps := false, false
	for _, key := range keys {
		if v, ok := retention[key]; ok {
			n, isInt := v.(int)
			if !isInt || n < 0 {
				return errs.Invalidf("%s: retention.%s must be an integer >= 0", path, key)
			}
			found, keeps = true, keeps || n > 0
		}
	}
	if !found {
		return errs.Invalidf("%s: retention must define at least one keep_* rule", path)
	}
	if !keeps {
		return errs.Invalidf("%s: retention must keep at least one snapshot", path)
	}
	return nil
}

func validateHeader(m types.ServiceManifest) (string, error) {
	path := pathOf(m)
	if unknown := unknownKeys(m, manifestFields...); unknown != "" {
		return "", errs.Invalidf("%s: unsupported manifest fields: %s", path, unknown)
	}
	if version, ok := m["version"].(int); !ok || version != 1 {
		return "", errs.Invalidf("%s: version must be 1", path)
	}
	if !truthy(m["service"]) {
		return "", errs.Invalidf("%s: missing service", path)
	}
	if !ValidServiceName(m["service"]) {
		return "", errs.Invalidf("%s: service contains unsupported characters", path)
	}
	if name, ok := m["name"]; ok && !ValidDisplayName(name) {
		return "", errs.Invalidf("%s: name contains unsupported characters", path)
	}
	if rel, ok := m["_relative_dir"]; ok {
		if _, err := ValidateServiceRelativeDirectory(rel, path+": service directory"); err != nil {
			return "", err
		}
	}
	if enabled, ok := m["enabled"]; ok {
		if _, isBool := enabled.(bool); !isBool {
			return "", errs.Invalidf("%s: enabled must be boolean", path)
		}
	}
	return path, nil
}

func validateConsistency(m types.ServiceManifest, path string) error {
	var consistency map[string]any
	switch v := m["consistency"].(type) {
	case nil:
		consistency = map[string]any{}
	case map[string]any:
		consistency = v
	default:
		return errs.Invalidf("%s: consistency must be a mapping", path)
	}
	if unknown := unknownKeys(consistency, consistencyFields...); unknown != "" {
		return errs.Invalidf("%s: unsupported consistency fields: %s", path, unknown)
	}
	mode, _ := getd(consistency, "mode", "stop").(string)
	if !contains(consistencyModes, mode) {
		return errs.Invalidf("%s: invalid consistency.mode %s; expected %s", path,
			str(consistency["mode"]), strings.Join(consistencyModes, ", "))
	}
	if !positiveInt(getd(consistency, "timeout", 120)) {
		return errs.Invalidf("%s: consistency.timeout must be an integer greater than zero", path)
	}
	for _, hook := range []string{"before", "after"} {
		values := getd(consistency, hook, []any{})
		if !strList(values, 0, nonEmpty) {
			return errs.Invalidf("%s: consistency.%s must be a list of non-empty strings", path, hook)
		}
		if mode != "hooks" && len(values.([]any)) > 0 {
			return errs.Invalidf("%s: consistency.%s is only valid with mode hooks", path, hook)
		}
	}
	return nil
}

func validateActionDefinition(action any, field string, seen map[string]bool) error {
	a, ok := action.(map[string]any)
	if !ok {
		return errs.Invalidf("%s must be a mapping", field)
	}
	if unknown := unknownKeys(a, actionFields...); unknown != "" {
		return errs.Invalidf("%s has unsupported fields: %s", field, unknown)
	}
	name, ok := a["name"].(string)
	if !ok || name == "" {
		return errs.Invalidf("%s.name must be a non-empty string", field)
	}
	if seen[name] {
		return errs.Invalidf("duplicate action name %s", name)
	}
	seen[name] = true
	if _, err := identity.ValidateIdentity(a["run_as"], field+".run_as"); err != nil {
		return err
	}
	command, script := a["command"], a["script"]
	if (command == nil) == (script == nil) {
		return errs.Invalidf("%s must define exactly one of command or script", field)
	}
	if command != nil && !strList(command, 1, nonEmpty) {
		return errs.Invalidf("%s.command must be a non-empty list of non-empty strings", field)
	}
	if s, isStr := script.(string); script != nil && (!isStr || s == "") {
		return errs.Invalidf("%s.script must be a non-empty string", field)
	}
	if !positiveInt(getd(a, "timeout", 30)) {
		return errs.Invalidf("%s.timeout must be an integer greater than zero", field)
	}
	if _, isBool := getd(a, "required", true).(bool); !isBool {
		return errs.Invalidf("%s.required must be boolean", field)
	}
	if containers, ok := a["skip_if_not_running"]; ok {
		if s, isStr := containers.(string); isStr {
			containers = []any{s}
		}
		if !strList(containers, 1, containerNameRE.MatchString) {
			return errs.Invalidf("%s.skip_if_not_running must be a container name or a non-empty list of container names", field)
		}
	}
	return nil
}

func validateActions(m types.ServiceManifest, path string) error {
	v := m["actions"]
	if v == nil {
		return nil
	}
	actions, ok := v.(map[string]any)
	if !ok {
		return errs.Invalidf("%s: actions must be a mapping", path)
	}
	has := func(keys []string) bool {
		for _, k := range keys {
			if _, ok := actions[k]; ok {
				return true
			}
		}
		return false
	}
	nested, legacy := has(operations), has(legacyPhases)
	if nested && legacy {
		return errs.Invalidf("%s: nested backup/restore actions cannot be mixed with legacy flat actions", path)
	}
	allowed := legacyPhases
	if nested {
		allowed = operations
	}
	if unknown := unknownKeys(actions, allowed...); unknown != "" {
		return errs.Invalidf("%s: unsupported actions fields: %s", path, unknown)
	}
	consistency := section(m, "consistency")
	_, hasBefore := consistency["before"]
	_, hasAfter := consistency["after"]
	if nested && (hasBefore || hasAfter) {
		return errs.Invalidf("%s: nested actions cannot be mixed with consistency.before/after hooks", path)
	}
	type group struct {
		operation string
		section   any
		phases    []string
	}
	groups := []group{{"", actions, legacyPhases}}
	if nested {
		groups = nil
		for _, op := range operations {
			groups = append(groups, group{op, getd(actions, op, map[string]any{}), phases})
		}
	}
	seen := map[string]bool{}
	for _, g := range groups {
		sec, ok := g.section.(map[string]any)
		if !ok {
			return errs.Invalidf("%s: actions.%s must be a mapping", path, g.operation)
		}
		prefix := "actions"
		if g.operation != "" {
			prefix += "." + g.operation
		}
		if unknown := unknownKeys(sec, g.phases...); unknown != "" {
			return errs.Invalidf("%s: unsupported %s fields: %s", path, prefix, unknown)
		}
		for _, phase := range g.phases {
			entries, ok := getd(sec, phase, []any{}).([]any)
			if !ok {
				return errs.Invalidf("%s: %s.%s must be a list", path, prefix, phase)
			}
			for i, action := range entries {
				field := fmt.Sprintf("%s: %s.%s[%d]", path, prefix, phase, i)
				if a, isMap := action.(map[string]any); g.operation == "restore" && isMap {
					if _, skip := a["skip_if_not_running"]; skip {
						// A restore must never silently skip a step.
						return errs.Invalidf("%s.skip_if_not_running is only supported for backup actions", field)
					}
				}
				if err := validateActionDefinition(action, field, seen); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateCompose(m types.ServiceManifest, path string) error {
	if _, present := m["compose"]; present && !RequiresDocker(m) {
		return errs.Invalidf("%s: compose is not supported with consistency.mode files", path)
	}
	var compose map[string]any
	switch v := m["compose"].(type) {
	case nil:
		compose = map[string]any{}
	case map[string]any:
		compose = v
	default:
		return errs.Invalidf("%s: compose must be a mapping", path)
	}
	if unknown := unknownKeys(compose, composeFields...); unknown != "" {
		return errs.Invalidf("%s: unsupported compose fields: %s", path, unknown)
	}
	if !strList(getd(compose, "files", []any{"compose.yaml"}), 1, nonEmpty) {
		return errs.Invalidf("%s: compose.files must be a non-empty list of strings", path)
	}
	if env := compose["env_file"]; env != nil {
		if s, ok := env.(string); !ok || s == "" {
			return errs.Invalidf("%s: compose.env_file must be a non-empty string", path)
		}
	}
	return nil
}

func validateSourceCommon(path, kind string, index int, source map[string]any, ids map[string]bool) error {
	allowed := volumeSourceFields
	if kind == "paths" {
		allowed = pathSourceFields
	}
	where := fmt.Sprintf("%s: sources.%s[%d]", path, kind, index)
	if unknown := unknownKeys(source, allowed...); unknown != "" {
		return errs.Invalidf("%s: unsupported sources.%s[%d] fields: %s", path, kind, index, unknown)
	}
	if !truthy(source["id"]) {
		return errs.Invalidf("%s is missing id", where)
	}
	id, ok := source["id"].(string)
	if !ok || !serviceRE.MatchString(id) {
		return errs.Invalidf("%s.id must be a safe single path component", where)
	}
	if ids[id] {
		return errs.Invalidf("%s: duplicate source id %s", path, id)
	}
	ids[id] = true
	if !strList(getd(source, "exclude", []any{}), 0, anyString) {
		return errs.Invalidf("%s.exclude must be a list of strings", where)
	}
	if include, ok := source["include"]; ok && kind == "paths" && !strList(include, 1, nonEmpty) {
		return errs.Invalidf("%s.include must be a non-empty list of non-empty strings", where)
	}
	if _, isBool := getd(source, "required", true).(bool); !isBool {
		return errs.Invalidf("%s.required must be boolean", where)
	}
	return nil
}

func validatePathSource(m types.ServiceManifest, path string, index int, source map[string]any, targets *[]string) error {
	if p, ok := source["path"].(string); !ok || p == "" {
		return errs.Invalidf("%s: sources.paths[%d].path must be a non-empty string", path, index)
	}
	target, err := security.LexicalAbsolute(SourcePath(m, source))
	if err != nil {
		return err
	}
	for _, existing := range *targets {
		overlap, err := security.PathsOverlap(target, existing)
		if err != nil {
			return err
		}
		if overlap {
			return errs.Invalidf("%s: duplicate or overlapping path target: %s", path, target)
		}
	}
	kind, control, err := PathSourceControlOverlap(m, source)
	if err != nil {
		return err
	}
	if kind != "" {
		return errs.Invalidf("%s: path source %s must not overlap protected %s: %s", path, target, kind, control)
	}
	*targets = append(*targets, target)
	return nil
}

func validateVolumeSource(path string, index int, source map[string]any, targets map[[2]string]bool) error {
	var fields []string
	for _, key := range []string{"name", "compose_volume"} {
		if truthy(source[key]) {
			fields = append(fields, key)
		}
	}
	where := fmt.Sprintf("%s: sources.volumes[%d]", path, index)
	if len(fields) != 1 {
		return errs.Invalidf("%s must define exactly one of name or compose_volume", where)
	}
	field := fields[0]
	value, ok := source[field].(string)
	if !ok {
		return errs.Invalidf("%s.%s must be a non-empty string", where, field)
	}
	if field == "name" {
		if _, err := ValidateDockerVolumeName(value, where+".name"); err != nil {
			return err
		}
	}
	target := [2]string{field, value}
	if targets[target] {
		return errs.Invalidf("%s: duplicate Docker volume target declaration: %s", path, value)
	}
	targets[target] = true
	return nil
}

func validateSources(m types.ServiceManifest, path string) error {
	var sources map[string]any
	switch v := m["sources"].(type) {
	case nil:
		sources = map[string]any{}
	case map[string]any:
		sources = v
	default:
		return errs.Invalidf("%s: sources must be a mapping", path)
	}
	if unknown := unknownKeys(sources, sourcesFields...); unknown != "" {
		return errs.Invalidf("%s: unsupported sources fields: %s", path, unknown)
	}
	ids := map[string]bool{}
	var pathTargets []string
	volumeTargets := map[[2]string]bool{}
	for _, kind := range []string{"paths", "volumes"} {
		entries, ok := getd(sources, kind, []any{}).([]any)
		if !ok {
			return errs.Invalidf("%s: sources.%s must be a list", path, kind)
		}
		if kind == "volumes" && len(entries) > 0 && !RequiresDocker(m) {
			return errs.Invalidf("%s: sources.volumes is not supported with consistency.mode files", path)
		}
		for index, entry := range entries {
			source, ok := entry.(map[string]any)
			if !ok {
				return errs.Invalidf("%s: sources.%s[%d] must be a mapping", path, kind, index)
			}
			err := validateSourceCommon(path, kind, index, source, ids)
			if err == nil && kind == "paths" {
				err = validatePathSource(m, path, index, source, &pathTargets)
			} else if err == nil {
				err = validateVolumeSource(path, index, source, volumeTargets)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidateManifest validates m. The first problem found is returned as an
// errs.Invalid (or the underlying error of a path check).
func ValidateManifest(m types.ServiceManifest) error {
	path, err := validateHeader(m)
	if err != nil {
		return err
	}
	for _, step := range []func() error{
		func() error { return validateConsistency(m, path) },
		func() error { return validateActions(m, path) },
		func() error { return validateCompose(m, path) },
		func() error { return schedule.ValidateSchedule(m) },
		func() error { return ValidateRetention(m) },
		func() error { return validateSources(m, path) },
	} {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}
