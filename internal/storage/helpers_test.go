package storage

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/types"
)

// testManifest ports tests/helpers.manifest: a service directory
// root/demo with backup.yaml and compose.yaml.
func testManifest(t *testing.T, root string, overrides map[string]any) types.ServiceManifest {
	t.Helper()
	dir := filepath.Join(root, "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, os.Chmod(dir, 0o755))
	path := filepath.Join(dir, "backup.yaml")
	must(t, os.WriteFile(path, []byte("version: 1\nservice: demo\n"), 0o600))
	compose := filepath.Join(dir, "compose.yaml")
	if _, err := os.Stat(compose); err != nil {
		must(t, os.WriteFile(compose, []byte("services: {}\n"), 0o600))
	}
	m := types.ServiceManifest{
		"_path": path, "_dir": dir, "version": 1, "service": "demo",
		"schedule":    map[string]any{"cron": "0 0 * * *"},
		"retention":   map[string]any{"keep_last": 1},
		"consistency": map[string]any{"mode": "external"},
		"sources":     map[string]any{"paths": []any{}, "volumes": []any{}},
	}
	for k, v := range overrides {
		m[k] = v
	}
	return m
}

// withSources returns a manifest whose sources are the given path and
// volume entries.
func withSources(t *testing.T, root string, paths, volumes []any) types.ServiceManifest {
	t.Helper()
	if paths == nil {
		paths = []any{}
	}
	if volumes == nil {
		volumes = []any{}
	}
	return testManifest(t, root, map[string]any{"sources": map[string]any{"paths": paths, "volumes": volumes}})
}

func src(kv ...any) map[string]any {
	out := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantKind(t *testing.T, err error, kind *errs.Kind) {
	t.Helper()
	if !errs.Is(err, kind) {
		t.Fatalf("want %s, got %v (%T)", kind.Name(), err, err)
	}
}

func noSuchVolumeError(name string) error {
	return &runner.CommandError{
		Cmd: []string{"docker", "volume", "inspect", name}, ReturnCode: 1,
		Stderr: "Error: No such volume: " + name,
	}
}

func contains(argv []string, item string) bool { return slices.Contains(argv, item) }
