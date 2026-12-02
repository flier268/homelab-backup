package storage

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
)

// run is replaced by tests; see package runner.
var run runner.Func = runner.Run

// Test seams for the system calls and helpers below. Tests that replace
// them must not call t.Parallel().
var (
	geteuid                   = os.Geteuid
	openDataPath              = security.OpenDataPath
	containingMount           = security.ContainingMount
	validateDataMountBoundary = security.ValidateDataMountBoundary
	copyPathSource            = copyOpenPathSource
	statfsFrsize              = frsize
	flistxattr                = unix.Flistxattr
)

// frsize is the f_frsize of path's filesystem (f_bsize when f_frsize is 0).
func frsize(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, &os.PathError{Op: "statvfs", Path: path, Err: err}
	}
	if st.Frsize != 0 {
		return st.Frsize, nil
	}
	return st.Bsize, nil
}

// str returns v as a string ("" for nil), for manifest and config values
// that are strings after validation.
func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// truthy reports whether a decoded YAML/JSON value is set: not nil, false,
// zero or empty.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// stringList returns source[key] as a string list (empty when absent).
func stringList(source map[string]any, key string) []string {
	items, _ := source[key].([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, str(item))
	}
	return out
}

// required reports whether the source is required (the default).
func required(source map[string]any) bool {
	v, ok := source["required"]
	return !ok || truthy(v)
}

// optString returns source[key] for an optional string; nil when absent or
// not a string.
func optString(source map[string]any, key string) *string {
	v, ok := source[key].(string)
	if !ok {
		return nil
	}
	return &v
}

// sources returns the map entries of m's sources.<kind> list (empty when
// absent).
func sources(m map[string]any, kind string) []map[string]any {
	section, _ := m["sources"].(map[string]any)
	items, _ := section[kind].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if source, ok := item.(map[string]any); ok {
			out = append(out, source)
		}
	}
	return out
}
