package restore

// Tests of the restore plan (the projection cases are also covered by the
// restore_plan fixtures).

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

func wantRuntime(t *testing.T, err error, pattern string) {
	t.Helper()
	if !errs.Is(err, errs.Failed) || !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Fatalf("err = %v, want RuntimeError matching %q", err, pattern)
	}
}

// testManifest writes a minimal external-mode manifest and Compose file
// under base and returns the manifest.
func testManifest(t *testing.T, base string) map[string]any {
	dir := filepath.Join(base, "demo")
	writeFile(t, filepath.Join(dir, "backup.yaml"), "version: 1\nservice: demo\n")
	writeFile(t, filepath.Join(dir, "compose.yaml"), "services: {}\n")
	for _, name := range []string{"backup.yaml", "compose.yaml"} {
		if err := os.Chmod(filepath.Join(dir, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return map[string]any{"_path": filepath.Join(dir, "backup.yaml"), "_dir": dir, "version": 1, "service": "demo",
		"schedule": map[string]any{"cron": "0 0 * * *"}, "retention": map[string]any{"keep_last": 1},
		"consistency": map[string]any{"mode": "external"}, "sources": map[string]any{"paths": []any{}, "volumes": []any{}}}
}

func snapshotYAML(m map[string]any) string {
	// The fixed fields of testManifest; the restore only compares the
	// projections, so an equivalent document is enough.
	return "version: 1\nservice: demo\nschedule:\n  cron: 0 0 * * *\nretention:\n  keep_last: 1\n" +
		"consistency:\n  mode: external\nsources:\n  paths: []\n  volumes: []\n"
}

func noDockerMounts(t *testing.T) {
	patch(t, &dockerProjectContainers, func(string, bool) ([]string, error) { return nil, nil })
	patch(t, &dockerMountConflicts, func([]string, []string, storage.MountConflictOptions) ([]string, error) { return nil, nil })
}

func TestExistingDeploymentUsesLocalComposeIdentity(t *testing.T) {
	for _, snapshotServices := range [][]any{{}, {"old-service"}} {
		base := t.TempDir()
		m := testManifest(t, base)
		restored := filepath.Join(base, "restored")
		writeRestoreInventory(t, restored, map[string]any{"version": 1, "service": "demo", "paths": []any{}, "volumes": []any{},
			"compose": map[string]any{"project_name": "demo", "services": snapshotServices, "compose_files": []any{"compose.yaml"}, "volumes": []any{}}})
		writeFile(t, filepath.Join(restored, "_meta", "backup.yaml"), snapshotYAML(m))
		patch(t, &loadManifest, func(types.GlobalConfig, string) (types.ServiceManifest, error) { return m, nil })
		patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) {
			return map[string]any{"name": "demo", "services": map[string]any{"new-service": map[string]any{}}, "volumes": map[string]any{}}, nil
		})
		patch(t, &runningServices, func(types.ServiceManifest) ([]string, error) { return nil, nil })
		noDockerMounts(t)
		plan, err := PrepareRestorePlan(types.GlobalConfig{"services_root": base}, m, restored)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Mode != "existing" || plan.ProjectName != "demo" {
			t.Fatalf("plan = %+v", plan)
		}
	}
}

func TestExistingRestoreRejectsSnapshotFilterMismatchWhenManifestIsKept(t *testing.T) {
	base := t.TempDir()
	local := testManifest(t, base)
	local["sources"] = map[string]any{"paths": []any{map[string]any{"id": "data", "path": "data", "include": []any{"config/**"}}}, "volumes": []any{}}
	snapshotPath := filepath.Join(base, "snapshot-backup.yaml")
	writeFile(t, snapshotPath, "version: 1\nservice: demo\nschedule:\n  cron: 0 0 * * *\nretention:\n  keep_last: 1\n"+
		"consistency:\n  mode: external\nsources:\n  paths:\n  - id: data\n    path: data\n    include: ['world/**']\n  volumes: []\n")
	requested := map[string]any{}
	for k, v := range local {
		requested[k] = v
	}
	requested["_snapshot_manifest"] = snapshotPath
	requested["_restore_manifest_requested"] = false
	patch(t, &loadManifest, func(types.GlobalConfig, string) (types.ServiceManifest, error) { return local, nil })
	inv := pathInventory(dirEntry("data", "data"))
	inv.Compose = &inventory.ComposeIdentityModel{ProjectName: "demo", ComposeFiles: []string{"compose.yaml"}}
	_, err := authorizeAgainstLocal(types.GlobalConfig{"services_root": base}, requested, inv)
	wantRuntime(t, err, "filters differ")
}

// rebuildFixture returns a manifest and a restored directory set up for a
// rebuild-mode plan.
func rebuildFixture(t *testing.T, base string) (map[string]any, string) {
	serviceDir := filepath.Join(base, "services", "demo")
	m := map[string]any{"_path": filepath.Join(serviceDir, "backup.yaml"), "_dir": serviceDir, "version": 1, "service": "demo",
		"schedule": map[string]any{"cron": "0 0 * * *"}, "retention": map[string]any{"keep_last": 1},
		"compose": map[string]any{"files": []any{"compose.yaml"}}, "consistency": map[string]any{"mode": "stop"},
		"sources": map[string]any{"paths": []any{map[string]any{"id": "compose", "path": "compose.yaml", "required": true}}, "volumes": []any{}}}
	restored := filepath.Join(base, "restored")
	writeFile(t, filepath.Join(restored, "paths", "compose", "compose.yaml"), "services: {}\n")
	writeRebuildInventory(t, restored, nil, nil)
	return m, restored
}

var composeEntry = map[string]any{"id": "compose", "path": "compose.yaml", "type": "file", "present": true}

func writeRebuildInventory(t *testing.T, restored string, paths, volumes []any) {
	if paths == nil {
		paths = []any{composeEntry}
	}
	identities := []any{}
	for _, v := range volumes {
		v := v.(map[string]any)
		identities = append(identities, map[string]any{"id": v["id"], "logical_name": v["compose_volume"], "actual_name": v["actual_name"]})
	}
	if volumes == nil {
		volumes = []any{}
	}
	writeRestoreInventory(t, restored, map[string]any{"version": 1, "service": "demo", "paths": paths, "volumes": volumes,
		"compose": map[string]any{"project_name": "demo", "services": []any{}, "compose_files": []any{"compose.yaml"}, "volumes": identities}})
}

func TestComposeEnvSourceIsDeferredAndRequired(t *testing.T) {
	m, _ := rebuildFixture(t, t.TempDir())
	m["compose"].(map[string]any)["env_file"] = "compose.env"
	if _, err := validateRebuildComposeSources(m, "rebuild"); !errs.Is(err, errs.Failed) {
		t.Fatalf("missing env source: %v", err)
	}
	sources := m["sources"].(map[string]any)
	sources["paths"] = append(sources["paths"].([]any), map[string]any{"id": "env", "path": "compose.env", "required": true})
	deferred, err := DeferredComposeSources(m)
	if err != nil || !reflect.DeepEqual(deferred, []string{"compose", "env"}) {
		t.Fatalf("deferred = %v, %v", deferred, err)
	}
}

func TestRebuildRequiresEveryTargetToBeAbsent(t *testing.T) {
	base := t.TempDir()
	m, restored := rebuildFixture(t, base)
	noDockerMounts(t)
	plan, err := PrepareRestorePlan(types.GlobalConfig{}, m, restored)
	if err != nil || plan.Mode != "rebuild" || !reflect.DeepEqual(plan.DeferredSources, []string{"compose"}) {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	writeFile(t, filepath.Join(str(m["_dir"]), "compose.yaml"), "occupied\n")
	_, err = PrepareRestorePlan(types.GlobalConfig{}, m, restored)
	wantRuntime(t, err, "mixed|already exists")
}

func TestPartialManifestAndComposeStateFailsClosed(t *testing.T) {
	base := t.TempDir()
	m, restored := rebuildFixture(t, base)
	writeFile(t, str(m["_path"]), "version: 1\nservice: demo\n")
	_, err := PrepareRestorePlan(types.GlobalConfig{}, m, restored)
	wantRuntime(t, err, "mixed")
}

func TestRebuildRejectsExistingSnapshotAbsentPath(t *testing.T) {
	base := t.TempDir()
	m, restored := rebuildFixture(t, base)
	sources := m["sources"].(map[string]any)
	sources["paths"] = append(sources["paths"].([]any), map[string]any{"id": "optional", "path": "optional", "required": false})
	writeFile(t, filepath.Join(str(m["_dir"]), "optional"), "stale")
	writeRebuildInventory(t, restored, []any{composeEntry, map[string]any{"id": "optional", "path": "optional", "type": nil, "present": false}}, nil)
	_, err := PrepareRestorePlan(types.GlobalConfig{}, m, restored)
	wantRuntime(t, err, "absent.*already exists")
}

func TestRebuildRejectsExistingSnapshotAbsentVolume(t *testing.T) {
	base := t.TempDir()
	m, restored := rebuildFixture(t, base)
	m["sources"].(map[string]any)["volumes"] = []any{map[string]any{"id": "cache", "name": "demo_cache", "required": false}}
	writeRebuildInventory(t, restored, nil, []any{map[string]any{"id": "cache", "name": "demo_cache", "actual_name": "demo_cache", "present": false}})
	patch(t, &dockerVolumeExists, func(string) (bool, error) { return true, nil })
	_, err := PrepareRestorePlan(types.GlobalConfig{}, m, restored)
	wantRuntime(t, err, "volume already exists")
}

func TestRebuildAuthorizesComposeVolumeByProtectedLogicalKey(t *testing.T) {
	base := t.TempDir()
	m, restored := rebuildFixture(t, base)
	m["sources"].(map[string]any)["volumes"] = []any{map[string]any{"id": "db", "compose_volume": "db"}}
	writeRebuildInventory(t, restored, nil, []any{map[string]any{"id": "db", "compose_volume": "db", "actual_name": "attacker_selected", "present": true}})
	inv, err := LoadRestoreInventory(restored, "")
	if err != nil {
		t.Fatal(err)
	}
	volumes, err := inventoryVolumes(m, inv)
	if err != nil {
		t.Fatal(err)
	}
	patch(t, &dockerProjectContainers, func(string, bool) ([]string, error) { return nil, nil })
	project, err := authorizeRebuildRestore(m, inv, volumes)
	if err != nil || project != inv.Compose.ProjectName {
		t.Fatalf("project = %q, %v", project, err)
	}
}

func TestRebuildAcceptsComposeVolumeWithoutRewritingItToName(t *testing.T) {
	base := t.TempDir()
	m, restored := rebuildFixture(t, base)
	source := map[string]any{"id": "db", "compose_volume": "db"}
	m["sources"].(map[string]any)["volumes"] = []any{source}
	writeRebuildInventory(t, restored, nil, []any{map[string]any{"id": "db", "compose_volume": "db", "actual_name": "reviewed_db", "present": true}})
	mkdirs(t, filepath.Join(restored, "volumes", "db"))
	patch(t, &dockerVolumeExists, func(string) (bool, error) { return false, nil })
	noDockerMounts(t)
	plan, err := PrepareRestorePlan(types.GlobalConfig{}, m, restored)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Mode != "rebuild" || !reflect.DeepEqual(plan.Volumes, []storage.ResolvedVolume{{Source: source, Name: "reviewed_db"}}) {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestRebuildPublishesComposeAndManifestAfterDataPhase(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	m, restored := rebuildFixture(t, base)
	mkdirs(t, filepath.Join(base, "services"))
	snapshotManifest := filepath.Join(restored, "_meta", "backup.yaml")
	writeFile(t, snapshotManifest, "version: 1\nservice: demo\n")
	m["_snapshot_manifest"] = snapshotManifest
	m["_restore_manifest_requested"] = true
	noDockerMounts(t)
	patch(t, &syncVolumes, func(types.GlobalConfig, string, []storage.ResolvedVolume) error { return nil })
	var publications []string
	patch(t, &atomicCopyFile, func(source, target string, opts security.AtomicCopyOptions) (security.FileIdentity, error) {
		publications = append(publications, filepath.Base(target))
		return security.AtomicCopyFile(source, target, opts)
	})
	if err := ApplyOne(types.GlobalConfig{}, m, restored, false); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(publications, []string{"compose.yaml", "backup.yaml"}) {
		t.Fatalf("publications = %v", publications)
	}
	if !isRegular(filepath.Join(str(m["_dir"]), "compose.yaml")) || !isRegular(str(m["_path"])) {
		t.Fatal("controls not published")
	}
}

// Restore keeps a readable env file's mode and only warns about it.
func TestRestoreWarnsAboutReadableEnvFile(t *testing.T) {
	m, _ := rebuildFixture(t, t.TempDir())
	m["compose"].(map[string]any)["env_file"] = "compose.env"
	env := filepath.Join(str(m["_dir"]), "compose.env")
	writeFile(t, env, "TOKEN=secret\n")
	_, stderr := quiet(t)
	warnReadableEnvFile(m)
	if out := stderr.String(); !strings.HasPrefix(out, "WARNING: ") || !strings.Contains(out, "chmod 600 -- "+env) {
		t.Fatalf("%q", out)
	}
	if info, err := os.Stat(env); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("mode changed: %v %v", info, err)
	}
	stderr.Reset()
	if err := os.Chmod(env, 0o600); err != nil {
		t.Fatal(err)
	}
	warnReadableEnvFile(m)
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	warnReadableEnvFile(m)
	if stderr.Len() != 0 {
		t.Fatalf("%q", stderr)
	}
}

func TestFilesPlansDoNotCallDocker(t *testing.T) {
	for _, deployment := range []string{"existing", "rebuild"} {
		base := t.TempDir()
		serviceDir := filepath.Join(base, "service")
		manifestPath := filepath.Join(serviceDir, "backup.yaml")
		if deployment == "existing" {
			writeFile(t, manifestPath, "version: 1\nservice: demo\n")
			if err := os.Chmod(manifestPath, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		m := map[string]any{"_path": manifestPath, "_dir": serviceDir, "version": 1, "service": "demo",
			"schedule": map[string]any{"cron": "0 0 * * *"}, "retention": map[string]any{"keep_last": 1},
			"consistency": map[string]any{"mode": "files"}, "sources": map[string]any{"paths": []any{}, "volumes": []any{}}}
		restored := filepath.Join(base, "restored")
		writeRestoreInventory(t, restored, map[string]any{"version": 1, "service": "demo", "paths": []any{}, "volumes": []any{},
			"consistency": map[string]any{"mode": "files", "guarantee": "best-effort", "optional_action_failures": []any{}, "writers": []any{}}})
		forbidDocker(t)
		plan, err := PrepareRestorePlan(types.GlobalConfig{}, m, restored)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Mode != deployment || plan.ProjectName != "" || len(plan.Volumes) != 0 {
			t.Fatalf("plan = %+v", plan)
		}
		if deployment == "existing" {
			quiet(t)
			patch(t, &composeRun, func(types.ServiceManifest, []string, runner.Options, runner.Func) (runner.Result, error) {
				t.Fatal("compose_run called")
				return runner.Result{}, nil
			})
			if err := ApplyOne(types.GlobalConfig{}, m, restored, false); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// forbidDocker makes every Docker seam fail the test.
func forbidDocker(t *testing.T) {
	fail := func(name string) { t.Fatalf("%s called", name) }
	patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) { fail("compose_model"); return nil, nil })
	patch(t, &runningServices, func(types.ServiceManifest) ([]string, error) { fail("running_services"); return nil, nil })
	patch(t, &dockerMountConflicts, func([]string, []string, storage.MountConflictOptions) ([]string, error) {
		fail("docker_mount_conflicts")
		return nil, nil
	})
	patch(t, &dockerProjectContainers, func(string, bool) ([]string, error) { fail("docker_project_containers"); return nil, nil })
	patch(t, &dockerVolumeExists, func(string) (bool, error) { fail("docker_volume_exists"); return false, nil })
	patch(t, &syncVolumes, func(types.GlobalConfig, string, []storage.ResolvedVolume) error { fail("sync_volumes"); return nil })
}

func parsedManifest(t *testing.T, text string) map[string]any {
	t.Helper()
	value, err := config.ParseYAML(text)
	if err != nil {
		t.Fatal(err)
	}
	return asMap(value)
}

// The projections are compared with reflect.DeepEqual in production, so
// equivalent manifests parsed from YAML (and the Go defaults) must compare
// equal without a JSON round-trip.
func TestRestoreAuthorizationProjectionNormalizesDefaults(t *testing.T) {
	base := "service: demo\n"
	implicit := parsedManifest(t, base+"actions:\n  restore:\n    after:\n    - {name: import, script: echo trusted, run_as: root}\n")
	explicit := parsedManifest(t, base+"actions:\n  restore:\n    after:\n    - {name: import, script: echo trusted, timeout: 30, required: true, run_as: root}\n")
	changed := parsedManifest(t, base+"actions:\n  restore:\n    after:\n    - {name: import, script: echo changed, run_as: root}\n")
	absent := parsedManifest(t, base)
	emptyPhases := parsedManifest(t, base+"actions:\n  restore: {before: [], after: [], finally: [], on_success: [], on_failure: []}\n")
	if !reflect.DeepEqual(RestoreAuthorizationProjection(implicit), RestoreAuthorizationProjection(explicit)) {
		t.Fatal("action defaults are not normalised")
	}
	if !reflect.DeepEqual(RestoreAuthorizationProjection(absent), RestoreAuthorizationProjection(emptyPhases)) {
		t.Fatal("empty phases are not normalised")
	}
	if reflect.DeepEqual(RestoreAuthorizationProjection(implicit), RestoreAuthorizationProjection(changed)) {
		t.Fatal("a changed restore action is not part of the authorization")
	}
	noFilters := parsedManifest(t, base+"sources:\n  paths:\n  - {id: data, path: data}\n")
	emptyFilters := parsedManifest(t, base+"sources:\n  paths:\n  - {id: data, path: data, include: [], exclude: []}\n")
	if !reflect.DeepEqual(RestoreFilterProjection(noFilters), RestoreFilterProjection(emptyFilters)) {
		t.Fatal("missing and empty filters differ")
	}
}

// A requested snapshot manifest equivalent to the protected local one is
// accepted when both are parsed separately; a changed action is refused.
func TestRequestedSnapshotManifestEquivalentToLocalIsAuthorized(t *testing.T) {
	base := t.TempDir()
	head := "version: 1\nservice: demo\nschedule: {cron: 0 0 * * *}\nretention: {keep_last: 1}\nconsistency: {mode: files}\n"
	localText := head + "actions:\n  restore:\n    after:\n    - {name: import, script: echo trusted, run_as: root}\n" +
		"sources:\n  paths:\n  - {id: data, path: data}\n  volumes: []\n"
	snapshotText := head + "actions:\n  restore:\n    before: []\n    after:\n    - {name: import, script: echo trusted, run_as: root, timeout: 30, required: true}\n" +
		"sources:\n  paths:\n  - {id: data, path: data}\n  volumes: []\n"
	serviceDir := filepath.Join(base, "demo")
	local := parsedManifest(t, localText)
	local["_path"], local["_dir"], local["_relative_dir"] = filepath.Join(serviceDir, "backup.yaml"), serviceDir, "demo"
	snapshotPath := filepath.Join(base, "snapshot.yaml")
	inv := pathInventory(dirEntry("data", "data"))
	inv.Consistency = &inventory.ConsistencyMetadataModel{Mode: "files", Guarantee: "best-effort"}
	patch(t, &loadManifest, func(types.GlobalConfig, string) (types.ServiceManifest, error) { return local, nil })
	request := func(text string) map[string]any {
		writeFile(t, snapshotPath, text)
		requested := parsedManifest(t, text)
		requested["_path"], requested["_dir"], requested["_relative_dir"] = local["_path"], serviceDir, "demo"
		requested["_snapshot_manifest"] = snapshotPath
		requested["_restore_manifest_requested"] = true
		return requested
	}
	got, err := authorizeAgainstLocal(types.GlobalConfig{"services_root": base}, request(snapshotText), inv)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, types.ServiceManifest(local)) {
		t.Fatalf("authorised by %v", got)
	}
	_, err = authorizeAgainstLocal(types.GlobalConfig{"services_root": base}, request(strings.Replace(snapshotText, "echo trusted", "echo changed", 1)), inv)
	wantRuntime(t, err, "security settings differ")
}
