package restore

import (
	"fmt"
	"os"
	"strings"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// run is replaced by tests; see package runner.
var run runner.Func = runner.Run

// Test seams for the collaborators of the restore plan, apply and commands.
// The docker helpers live in other packages whose run variable a test here
// cannot reach. Tests that replace them must
// not call t.Parallel().
var (
	loadManifest              = manifest.Manifest
	composeModel              = manifest.ComposeModel
	composeRun                = manifest.ComposeRun
	runningServices           = storage.RunningServices
	dockerMountConflicts      = storage.DockerMountConflicts
	dockerProjectContainers   = storage.DockerProjectContainers
	dockerVolumeExists        = storage.DockerVolumeExists
	validateVolumeIdentity    = storage.ValidateVolumeIdentity
	volumeOwnedByOperation    = storage.VolumeOwnedByOperation
	createRestoreVolume       = storage.CreateRestoreVolume
	validateDataMountBoundary = security.ValidateDataMountBoundary
	atomicCopyFile            = security.AtomicCopyFile
	runActions                = actions.RunActions
	syncVolumes               = func(c types.GlobalConfig, root string, resolved []storage.ResolvedVolume) error {
		_, err := storage.SyncVolumes(c, root, resolved, true, storage.SyncOptions{})
		return err
	}
)

// composeFilesExist reports whether every Compose file of m exists.
func composeFilesExist(m types.ServiceManifest) bool {
	for _, item := range composeFileNames(m) {
		if _, err := os.Stat(joinPath(str(m["_dir"]), item)); err != nil {
			return false
		}
	}
	return true
}

// str returns v as a string: manifest values that are strings after
// validation come back unchanged, nil is "", anything else is formatted.
func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// truthy reports whether a decoded YAML/JSON value counts as set: false for
// nil, false, 0, "" and empty collections.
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

// required reports whether source is required: true unless "required" is
// present and false.
func required(source map[string]any) bool {
	v, ok := source["required"]
	return !ok || truthy(v)
}

// section returns m[key] as a mapping, or nil when it is absent or not one.
func section(m map[string]any, key string) map[string]any {
	s, _ := m[key].(map[string]any)
	return s
}

// sources returns the source mappings of m's sources[kind] list.
func sources(m map[string]any, kind string) []map[string]any {
	items, _ := section(m, "sources")[kind].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if source, ok := item.(map[string]any); ok {
			out = append(out, source)
		}
	}
	return out
}

// stringList returns a copy of v as a list, or an empty one when v is not a
// list.
func stringList(v any) []any {
	items, _ := v.([]any)
	return append([]any{}, items...)
}

// composeFileNames returns m's compose.files, or compose.yaml by default.
func composeFileNames(m map[string]any) []string {
	files, ok := section(m, "compose")["files"].([]any)
	if !ok {
		return []string{"compose.yaml"}
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = str(f)
	}
	return out
}

// joinPath joins values onto dir lexically: empty and "." components are
// dropped and ".." is kept. An absolute value replaces what came before.
func joinPath(dir string, values ...string) string {
	value := dir
	for _, v := range values {
		if strings.HasPrefix(v, "/") {
			value = v
		} else {
			value += "/" + v
		}
	}
	var parts []string
	for _, p := range strings.Split(value, "/") {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	joined := strings.Join(parts, "/")
	if strings.HasPrefix(value, "/") {
		return "/" + joined
	}
	if joined == "" {
		return "."
	}
	return joined
}

// baseName returns the last non-empty, non-"." component of value.
func baseName(value string) string {
	var last string
	for _, p := range strings.Split(value, "/") {
		if p != "" && p != "." {
			last = p
		}
	}
	return last
}

// parentDir returns the lexical parent of value: "." for a bare name and "/"
// for a top-level path.
func parentDir(value string) string {
	p := joinPath(value)
	i := strings.LastIndex(p, "/")
	switch {
	case i < 0:
		return "."
	case i == 0:
		return "/"
	}
	return p[:i]
}

// lexists reports whether path exists, counting a dangling symlink.
func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// isSymlink reports whether path is a symlink.
func isSymlink(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

// isRegular reports whether path is a regular file, not a symlink to one.
func isRegular(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular()
}

// isRealDir reports whether path is a directory, not a symlink to one.
func isRealDir(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.IsDir()
}

// isFileFollow reports whether path is a regular file, following symlinks.
func isFileFollow(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// isDirFollow reports whether path is a directory, following symlinks.
func isDirFollow(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// unique drops repeated values, keeping the first occurrence of each.
func unique[T comparable](values []T) []T {
	seen := map[T]bool{}
	var out []T
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
