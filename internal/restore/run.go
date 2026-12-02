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

// Test seams, one per Python mock.patch target of restore_plan,
// restore_apply and restore. The docker helpers live in other packages
// whose run variable a test here cannot reach. Tests that replace them must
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
	composeFilesExist = func(m types.ServiceManifest) bool {
		for _, item := range composeFileNames(m) {
			if _, err := os.Stat(pyJoin(str(m["_dir"]), item)); err != nil {
				return false
			}
		}
		return true
	}
)

// str is str(value) for manifest values that are strings after validation.
func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// truthy is Python truthiness for decoded YAML/JSON values.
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

// required is source.get('required', True).
func required(source map[string]any) bool {
	v, ok := source["required"]
	return !ok || truthy(v)
}

// section is m.get(key) or {} for a mapping value.
func section(m map[string]any, key string) map[string]any {
	s, _ := m[key].(map[string]any)
	return s
}

// sources is (m.get('sources') or {}).get(kind, []).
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

// stringList is list(value or []) for a list of strings.
func stringList(v any) []any {
	items, _ := v.([]any)
	return append([]any{}, items...)
}

// composeFileNames is m.get('compose', {}).get('files', ['compose.yaml']).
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

// pyJoin is Path(dir) / value: pathlib drops empty and "." components and
// keeps "..". An absolute value replaces dir.
func pyJoin(dir string, values ...string) string {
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

// pyName is Path(value).name.
func pyName(value string) string {
	var last string
	for _, p := range strings.Split(value, "/") {
		if p != "" && p != "." {
			last = p
		}
	}
	return last
}

// pyParent is Path(value).parent.
func pyParent(value string) string {
	p := pyJoin(value)
	i := strings.LastIndex(p, "/")
	switch {
	case i < 0:
		return "."
	case i == 0:
		return "/"
	}
	return p[:i]
}

// lexists is Path.exists() or Path.is_symlink().
func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// isSymlink is Path.is_symlink().
func isSymlink(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

// isRegular is Path.is_file() and not Path.is_symlink().
func isRegular(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular()
}

// isRealDir is Path.is_dir() and not Path.is_symlink().
func isRealDir(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.IsDir()
}

// isFileFollow is Path.is_file() (follows symlinks).
func isFileFollow(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// isDirFollow is Path.is_dir() (follows symlinks).
func isDirFollow(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// unique is list(dict.fromkeys(values)).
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
