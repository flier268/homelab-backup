package restore

// Tests of the restore commands, including files mode.

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

func isExit(err error) bool { return errs.Is(err, errs.ExitRequest) }

func fakeResticEnv(t *testing.T, env map[string]string) {
	patch(t, &resticEnv, func(types.GlobalConfig) (map[string]string, error) { return env, nil })
}

func snapshotsJSON(t *testing.T, items ...map[string]any) runner.Result {
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	return runner.Result{Stdout: string(raw)}
}

func noTTY(t *testing.T, tty bool) {
	patch(t, &isTTY, func(*os.File) bool { return tty })
}

func TestInvalidServiceTagIsRejected(t *testing.T) {
	fakeResticEnv(t, map[string]string{})
	runnertest.Install(t, &run).Push(snapshotsJSON(t, map[string]any{"tags": []any{"service:/etc"}}), nil)
	_, err := RepositoryServices(types.GlobalConfig{"host_id": "host"}, "host")
	if !errs.Is(err, errs.Failed) || !strings.Contains(err.Error(), "invalid service tag") {
		t.Fatalf("err = %v", err)
	}
}

func TestRepositoryServicesAreSortedAndUnique(t *testing.T) {
	fakeResticEnv(t, map[string]string{"RESTIC": "env"})
	fake := runnertest.Install(t, &run).Push(snapshotsJSON(t,
		map[string]any{"tags": []any{"service:b", "other"}},
		map[string]any{"tags": []any{"service:a"}},
		map[string]any{"tags": []any{"service:b"}}), nil)
	services, err := RepositoryServices(types.GlobalConfig{"host_id": "host"}, "host")
	if err != nil || !reflect.DeepEqual(services, []string{"a", "b"}) {
		t.Fatalf("services = %v, %v", services, err)
	}
	want := []string{"restic", "snapshots", "--json", "--host", "host"}
	if !reflect.DeepEqual(fake.Calls[0].Argv, want) || !fake.Calls[0].Opts.Capture ||
		!reflect.DeepEqual(fake.Calls[0].Opts.Env, map[string]string{"RESTIC": "env"}) {
		t.Fatalf("call = %+v", fake.Calls[0])
	}
}

func TestExplicitSnapshotIsResolvedForTheRequestedService(t *testing.T) {
	id := strings.Repeat("a", 64)
	fakeResticEnv(t, map[string]string{})
	fake := runnertest.Install(t, &run).Push(snapshotsJSON(t, map[string]any{"id": id, "hostname": "host", "tags": []any{"service:demo"}}), nil)
	resolved, err := ResolveExplicitSnapshot(types.GlobalConfig{"host_id": "host"}, "host", "demo", id[:8])
	if err != nil || resolved != id {
		t.Fatalf("resolved = %q, %v", resolved, err)
	}
	want := []string{"restic", "snapshots", "--json", "--host", "host", "--tag", "service:demo"}
	if !reflect.DeepEqual(fake.Calls[0].Argv, want) {
		t.Fatalf("argv = %v", fake.Calls[0].Argv)
	}
}

func TestExplicitSnapshotFromAnotherServiceOrAmbiguousIsRejected(t *testing.T) {
	quiet(t)
	fakeResticEnv(t, map[string]string{})
	for _, items := range [][]map[string]any{
		{{"id": strings.Repeat("a", 64), "hostname": "host", "tags": []any{"service:other"}}},
		{{"id": strings.Repeat("a", 64), "hostname": "other-host", "tags": []any{"service:demo"}}},
		{{"id": strings.Repeat("a", 64), "hostname": "host", "tags": []any{"service:demo"}},
			{"id": "aaaaaaaa" + strings.Repeat("b", 56), "hostname": "host", "tags": []any{"service:demo"}}},
	} {
		runnertest.Install(t, &run).Push(snapshotsJSON(t, items...), nil)
		if _, err := ResolveExplicitSnapshot(types.GlobalConfig{"host_id": "host"}, "host", "demo", "aaaaaaaa"); !isExit(err) {
			t.Fatalf("%v: err = %v", items, err)
		}
	}
}

func TestInvalidExplicitSnapshotIDIsRejectedBeforeRepositoryAccess(t *testing.T) {
	quiet(t)
	fake := runnertest.Install(t, &run)
	for _, selector := range []string{"latest:subfolder", "AAAAAAAA", "abc", strings.Repeat("a", 65)} {
		if _, err := ResolveExplicitSnapshot(types.GlobalConfig{"host_id": "host"}, "host", "demo", selector); !isExit(err) {
			t.Fatalf("%s: err = %v", selector, err)
		}
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("ran %v", fake.Argvs())
	}
}

func TestDeleteSnapshotResolvesScopeBeforeForget(t *testing.T) {
	out, _ := quiet(t)
	id := strings.Repeat("a", 64)
	fakeResticEnv(t, map[string]string{"RESTIC": "env"})
	fake := runnertest.Install(t, &run)
	fake.Push(snapshotsJSON(t, map[string]any{"id": id, "hostname": "host", "tags": []any{"service:demo"}}), nil)
	fake.Push(runner.Result{}, nil)
	if err := CmdDeleteSnapshot(types.GlobalConfig{"host_id": "host"}, DeleteSnapshotArgs{Service: "demo", Snapshot: "aaaaaaaa", Yes: true}); err != nil {
		t.Fatal(err)
	}
	if got := fake.Calls[1]; !reflect.DeepEqual(got.Argv, []string{"restic", "forget", id}) ||
		!reflect.DeepEqual(got.Opts.Env, map[string]string{"RESTIC": "env"}) || len(fake.Calls) != 2 {
		t.Fatalf("calls = %v", fake.Argvs())
	}
	if !strings.Contains(out.String(), "Deleted snapshot "+id+" for demo.") {
		t.Fatalf("stdout = %q", out)
	}
}

func TestDeleteSnapshotRejectsInvalidServiceBeforeRepositoryAccess(t *testing.T) {
	quiet(t)
	fake := runnertest.Install(t, &run)
	err := CmdDeleteSnapshot(types.GlobalConfig{"host_id": "host"}, DeleteSnapshotArgs{Service: "../other", Snapshot: "aaaaaaaa", Yes: true})
	if !isExit(err) || len(fake.Calls) != 0 {
		t.Fatalf("err = %v, calls %v", err, fake.Argvs())
	}
}

func TestDeleteSnapshotCanPruneImmediately(t *testing.T) {
	out, _ := quiet(t)
	fakeResticEnv(t, map[string]string{})
	fake := runnertest.Install(t, &run)
	id := strings.Repeat("a", 64)
	fake.Push(snapshotsJSON(t, map[string]any{"id": id, "hostname": "host", "tags": []any{"service:demo"}}), nil)
	fake.Push(runner.Result{}, nil).Push(runner.Result{}, nil)
	if err := CmdDeleteSnapshot(types.GlobalConfig{"host_id": "host"}, DeleteSnapshotArgs{Service: "demo", Snapshot: "aaaaaaaa", Prune: true, Yes: true}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"restic", "forget", id}, {"restic", "prune"}}
	if !reflect.DeepEqual(fake.Argvs()[1:], want) {
		t.Fatalf("calls = %v", fake.Argvs())
	}
	if !strings.Contains(out.String(), "Reclaimed unreferenced repository data.") {
		t.Fatalf("stdout = %q", out)
	}
}

func TestDeleteSnapshotReportsCommittedForgetWhenPruneFails(t *testing.T) {
	id := strings.Repeat("a", 64)
	context := "Snapshot " + id + " for demo was deleted, but repository prune failed"
	for _, failure := range []error{
		&os.PathError{Op: "exec", Path: "restic", Err: errors.New("prune unavailable")},
		&runner.CommandError{Cmd: []string{"restic", "prune"}, ReturnCode: 1, Stderr: "backend unavailable"},
	} {
		_, errOut := quiet(t)
		fakeResticEnv(t, map[string]string{})
		fake := runnertest.Install(t, &run)
		fake.Push(snapshotsJSON(t, map[string]any{"id": id, "hostname": "host", "tags": []any{"service:demo"}}), nil)
		fake.Push(runner.Result{}, nil).Push(runner.Result{}, failure)
		err := CmdDeleteSnapshot(types.GlobalConfig{"host_id": "host"}, DeleteSnapshotArgs{Service: "demo", Snapshot: "aaaaaaaa", Prune: true, Yes: true})
		if !errors.Is(err, failure) {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(errOut.String(), context) {
			t.Fatalf("stderr = %q", errOut)
		}
		if ce, ok := failure.(*runner.CommandError); ok {
			if !strings.Contains(errOut.String(), "backend unavailable") || !ce.Reported {
				t.Fatalf("command failure not reported once: %q", errOut)
			}
		}
	}
}

func TestDeleteSnapshotConfirmation(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, tty := range []bool{false, true} {
		out, _ := quiet(t)
		noTTY(t, tty)
		patch[io.Reader](t, &stdin, strings.NewReader("n\n"))
		fakeResticEnv(t, map[string]string{})
		fake := runnertest.Install(t, &run)
		fake.Push(snapshotsJSON(t, map[string]any{"id": id, "hostname": "host", "tags": []any{"service:demo"}}), nil)
		err := CmdDeleteSnapshot(types.GlobalConfig{"host_id": "host"}, DeleteSnapshotArgs{Service: "demo", Snapshot: "aaaaaaaa"})
		if tty {
			if err != nil || !strings.Contains(out.String(), "Snapshot deletion cancelled.") {
				t.Fatalf("err = %v, stdout %q", err, out)
			}
		} else if !isExit(err) {
			t.Fatalf("err = %v", err)
		}
		if len(fake.Calls) != 1 {
			t.Fatalf("calls = %v", fake.Argvs())
		}
	}
}

func TestRestoreSizeIsScopedToServiceSnapshotAndHost(t *testing.T) {
	fakeResticEnv(t, map[string]string{"RESTIC": "env"})
	fake := runnertest.Install(t, &run).Push(runner.Result{Stdout: `{"total_size": 123456, "total_file_count": 7}`}, nil)
	size, err := EstimateRestoreSize(types.GlobalConfig{"host_id": "host"}, "host", "demo", "01234567")
	if err != nil || size != 123456 {
		t.Fatalf("size = %d, %v", size, err)
	}
	want := []string{"restic", "stats", "--json", "--mode", "restore-size", "--host", "host", "--tag", "service:demo", "01234567"}
	if !reflect.DeepEqual(fake.Calls[0].Argv, want) || !fake.Calls[0].Opts.Capture {
		t.Fatalf("call = %+v", fake.Calls[0])
	}
}

func TestInvalidRestoreSizeOutputIsRejected(t *testing.T) {
	fakeResticEnv(t, map[string]string{})
	for _, stdout := range []string{`{"total_size": -1}`, `{"total_size": 1.5}`, `{"total_size": true}`, `[]`, `x`} {
		runnertest.Install(t, &run).Push(runner.Result{Stdout: stdout}, nil)
		if _, err := EstimateRestoreSize(types.GlobalConfig{"host_id": "host"}, "host", "demo", "latest"); !errs.Is(err, errs.Failed) {
			t.Fatalf("%s: err = %v", stdout, err)
		}
	}
}

func spaceCheck(t *testing.T, size, free int64) {
	patch(t, &ensurePrivateDirectory, func(path string) (string, error) { return path, nil })
	fakeResticEnv(t, map[string]string{})
	raw, _ := json.Marshal(map[string]any{"total_size": size})
	runnertest.Install(t, &run).Push(runner.Result{Stdout: string(raw)}, nil)
	patch(t, &diskFree, func(string) (int64, error) { return free, nil })
}

const gib = int64(1) << 30

func TestLowSpaceRestoreRequiresExplicitOverrideWithoutTTY(t *testing.T) {
	_, errOut := quiet(t)
	noTTY(t, false)
	spaceCheck(t, 2*gib, 3*gib-1)
	err := CheckRestoreSpace(types.GlobalConfig{"host_id": "host", "restore_root": "/restores"}, "host", "demo", "latest", false)
	if !errs.Is(err, errs.Failed) || !strings.Contains(err.Error(), "--allow-low-space") {
		t.Fatalf("err = %v", err)
	}
	if !strings.HasPrefix(errOut.String(), "WARNING: restore for demo") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestLowSpaceRestoreCanBeExplicitlyAllowed(t *testing.T) {
	_, errOut := quiet(t)
	spaceCheck(t, 2*gib, 2*gib)
	if err := CheckRestoreSpace(types.GlobalConfig{"host_id": "host", "restore_root": "/restores"}, "host", "demo", "latest", true); err != nil {
		t.Fatal(err)
	}
	if strings.Count(errOut.String(), "WARNING:") != 2 {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestLowSpaceRestoreCanBeConfirmedOnTTY(t *testing.T) {
	quiet(t)
	noTTY(t, true)
	patch[io.Reader](t, &stdin, strings.NewReader("y\n"))
	spaceCheck(t, 2*gib, 2*gib)
	if err := CheckRestoreSpace(types.GlobalConfig{"host_id": "host", "restore_root": "/restores"}, "host", "demo", "latest", false); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreWithExactlyOneGiBRemainingIsAllowed(t *testing.T) {
	_, errOut := quiet(t)
	spaceCheck(t, 2*gib, 3*gib)
	if err := CheckRestoreSpace(types.GlobalConfig{"host_id": "host", "restore_root": "/restores"}, "host", "demo", "latest", false); err != nil {
		t.Fatal(err)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q", errOut)
	}
}

const advantManifest = "version: 1\nservice: advent-plus\nname: \"Advent Plus\"\nschedule:\n  cron: \"0 0 * * *\"\n" +
	"retention:\n  keep_last: 1\nconsistency:\n  mode: external\nsources:\n  paths: []\n  volumes: []\n"

// writeInventory writes a Docker restore inventory with the given paths and
// service-relative directory.
func writeInventory(t *testing.T, root, service string, relative any, paths []any) {
	t.Helper()
	if paths == nil {
		paths = []any{}
	}
	payload := map[string]any{"version": 1, "service": service, "paths": paths, "volumes": []any{},
		"compose": map[string]any{"project_name": service, "services": []any{}, "compose_files": []any{"compose.yaml"}, "volumes": []any{}}}
	if relative != nil {
		payload["service_relative_directory"] = relative
	}
	writeRestoreInventory(t, root, payload)
}

func servicesRoot(t *testing.T, root string) string {
	services := filepath.Join(root, "services")
	mkdirs(t, services)
	return services
}

func TestApplyRebuildsIntoRecordedNestedServiceDirectory(t *testing.T) {
	quiet(t)
	snapshotManifest := "version: 1\nservice: advent-plus\nname: \"Advent Plus\"\nschedule:\n  cron: \"0 0 * * *\"\n" +
		"retention:\n  keep_last: 1\ncompose:\n  files:\n    - compose.yaml\nconsistency:\n  mode: external\n" +
		"sources:\n  paths:\n    - id: compose\n      path: compose.yaml\n  volumes: []\n"
	root := t.TempDir()
	services := servicesRoot(t, root)
	restored := filepath.Join(root, "restored")
	writeFile(t, filepath.Join(restored, "paths", "compose", "compose.yaml"), "services: {}\n")
	writeFile(t, filepath.Join(restored, "_meta", "backup.yaml"), snapshotManifest)
	writeInventory(t, restored, "advent-plus", "Minecraft/Advent Plus",
		[]any{map[string]any{"id": "compose", "path": "compose.yaml", "type": "file", "present": true}})
	m, err := PrepareRestoredManifest(types.GlobalConfig{"services_root": services}, "advent-plus", restored, "restore")
	if err != nil {
		t.Fatal(err)
	}
	patch(t, &dockerProjectContainers, func(string, bool) ([]string, error) { return nil, nil })
	patch(t, &dockerMountConflicts, func([]string, []string, storage.MountConflictOptions) ([]string, error) { return nil, nil })
	patch(t, &syncVolumes, func(types.GlobalConfig, string, []storage.ResolvedVolume) error { return nil })
	fake := runnertest.Install(t, &run)
	if err := ApplyOne(types.GlobalConfig{}, m, restored, false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(services, "Minecraft", "Advent Plus")
	if readText(t, filepath.Join(target, "compose.yaml")) != "services: {}\n" ||
		readText(t, filepath.Join(target, "backup.yaml")) != snapshotManifest {
		t.Fatal("controls were not published into the recorded directory")
	}
	if lexists(filepath.Join(services, "advent-plus")) {
		t.Fatal("restored into the service ID directory")
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("ran %v", fake.Argvs())
	}
}

func TestRestoredManifestDirectory(t *testing.T) {
	cases := []struct {
		name     string
		relative any
		local    string
		policy   string
		wantRel  string
	}{
		{"recorded-nested", "Minecraft/Advent Plus", "", "restore", "Minecraft/Advent Plus"},
		{"local-takes-precedence", "Old Location/Server", "Current Location/Server", "keep", "Current Location/Server"},
		{"legacy-uses-service-id", nil, "", "restore", "advent-plus"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			quiet(t)
			root := t.TempDir()
			services := servicesRoot(t, root)
			if tc.local != "" {
				writeFile(t, filepath.Join(services, tc.local, "backup.yaml"), advantManifest)
				if err := os.Chmod(filepath.Join(services, tc.local, "backup.yaml"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			restored := filepath.Join(root, "restored")
			writeFile(t, filepath.Join(restored, "_meta", "backup.yaml"), advantManifest)
			writeInventory(t, restored, "advent-plus", tc.relative, nil)
			m, err := PrepareRestoredManifest(types.GlobalConfig{"services_root": services}, "advent-plus", restored, tc.policy)
			if err != nil {
				t.Fatal(err)
			}
			if m["_relative_dir"] != tc.wantRel || m["_path"] != filepath.Join(services, tc.wantRel, "backup.yaml") {
				t.Fatalf("_relative_dir %v, _path %v", m["_relative_dir"], m["_path"])
			}
			if m["_snapshot_manifest"] != filepath.Join(restored, "_meta", "backup.yaml") ||
				m["_restore_manifest_requested"] != (tc.policy == "restore") {
				t.Fatalf("manifest = %v", m)
			}
		})
	}
}

func TestUnsafeSnapshotRelativeDirectoryIsRejectedBeforeWrite(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	services := servicesRoot(t, root)
	restored := filepath.Join(root, "restored")
	writeFile(t, filepath.Join(restored, "_meta", "backup.yaml"), advantManifest)
	writeInventory(t, restored, "advent-plus", "../outside", nil)
	_, err := PrepareRestoredManifest(types.GlobalConfig{"services_root": services}, "advent-plus", restored, "restore")
	if err == nil {
		t.Fatal("accepted ../outside")
	}
	if lexists(filepath.Join(root, "outside")) {
		t.Fatal("wrote outside services_root")
	}
	if entries, _ := os.ReadDir(services); len(entries) != 0 {
		t.Fatalf("services_root changed: %v", entries)
	}
}

func TestSnapshotManifestSymlinkIsRejected(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	services := servicesRoot(t, root)
	restored := filepath.Join(root, "restored")
	writeInventory(t, restored, "demo", nil, nil)
	outside := filepath.Join(root, "outside.yaml")
	writeFile(t, outside, "version: 1\nservice: demo\n")
	if err := os.Symlink(outside, filepath.Join(restored, "_meta", "backup.yaml")); err != nil {
		t.Fatal(err)
	}
	_, err := PrepareRestoredManifest(types.GlobalConfig{"services_root": services}, "demo", restored, "restore")
	if !errs.Is(err, errs.Invalid) || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("err = %v", err)
	}
}

func TestInvalidSnapshotManifestDoesNotReplaceLocalManifest(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	restored := filepath.Join(root, "restored")
	writeFile(t, filepath.Join(restored, "_meta", "backup.yaml"), "version: 1\nservice: wrong\n")
	services := servicesRoot(t, root)
	target := filepath.Join(services, "demo", "backup.yaml")
	writeFile(t, target, "original local manifest\n")
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	writeInventory(t, restored, "demo", nil, nil)
	if _, err := PrepareRestoredManifest(types.GlobalConfig{"services_root": services}, "demo", restored, "restore"); err == nil {
		t.Fatal("accepted a manifest for another service")
	}
	if readText(t, target) != "original local manifest\n" {
		t.Fatal("local manifest replaced")
	}
}

// commandSeams fakes the repository and the global lock for CmdRestore.
func commandSeams(t *testing.T, available ...string) *int {
	patch(t, &repositoryServicesFn, func(types.GlobalConfig, string) ([]string, error) { return available, nil })
	locks := 0
	patch(t, &lockAcquire, func(string, lock.Options) (*lock.Lock, error) {
		locks++
		return nil, nil
	})
	return &locks
}

type restoreCall struct {
	service, snapshot, policy string
	allowLowSpace             bool
}

func recordRestoreOne(t *testing.T, root string, fail map[string]error) *[]restoreCall {
	var calls []restoreCall
	patch(t, &restoreOneFn, func(_ types.GlobalConfig, _, service, snapshot, policy string, allow bool) (types.ServiceManifest, string, error) {
		calls = append(calls, restoreCall{service, snapshot, policy, allow})
		if err := fail[service]; err != nil {
			return nil, "", err
		}
		return map[string]any{"service": service, "consistency": map[string]any{"mode": "files"}}, filepath.Join(root, service), nil
	})
	return &calls
}

func TestLowSpaceOverrideIsForwardedToEachRestore(t *testing.T) {
	quiet(t)
	commandSeams(t, "demo")
	calls := recordRestoreOne(t, "/restore", nil)
	err := CmdRestore(types.GlobalConfig{"lock_file": "/run/test.lock"}, RestoreArgs{Services: []string{"demo"}, Yes: true,
		KeepManifest: true, Snapshot: "latest", AllowLowSpace: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*calls, []restoreCall{{"demo", "latest", "keep", true}}) {
		t.Fatalf("calls = %v", *calls)
	}
}

func TestRestoreArgumentsAreRejectedBeforeDownload(t *testing.T) {
	cases := []struct {
		name      string
		args      RestoreArgs
		available []string
	}{
		{"services-and-all", RestoreArgs{Services: []string{"demo"}, All: true, Yes: true, Snapshot: "latest"}, nil},
		{"start-without-apply", RestoreArgs{Services: []string{"demo"}, Start: true, Yes: true, Snapshot: "latest"}, nil},
		{"explicit-snapshot-many", RestoreArgs{Services: []string{"one", "two"}, Yes: true, Snapshot: "aaaaaaaa"}, []string{"one", "two"}},
		{"unknown-service", RestoreArgs{Services: []string{"ghost"}, Yes: true, Snapshot: "latest"}, []string{"demo"}},
		{"no-snapshots", RestoreArgs{All: true, Yes: true, Snapshot: "latest"}, nil},
		{"apply-needs-yes", RestoreArgs{Services: []string{"demo"}, Apply: true, Snapshot: "latest"}, []string{"demo"}},
		{"download-needs-yes", RestoreArgs{Services: []string{"demo"}, Snapshot: "latest"}, []string{"demo"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			quiet(t)
			noTTY(t, false)
			commandSeams(t, tc.available...)
			calls := recordRestoreOne(t, "/restore", nil)
			err := CmdRestore(types.GlobalConfig{"host_id": "host"}, tc.args)
			if !isExit(err) || len(*calls) != 0 {
				t.Fatalf("err = %v, calls %v", err, *calls)
			}
		})
	}
}

// Positional services cannot be combined with --all: the
// combination is refused before the repository is queried.
func TestPositionalServicesCannotBeCombinedWithAll(t *testing.T) {
	quiet(t)
	commandSeams(t)
	queried := 0
	patch(t, &repositoryServicesFn, func(types.GlobalConfig, string) ([]string, error) {
		queried++
		return []string{"demo"}, nil
	})
	calls := recordRestoreOne(t, "/restore", nil)
	err := CmdRestore(types.GlobalConfig{"host_id": "host"},
		RestoreArgs{Services: []string{"demo"}, All: true, Yes: true, KeepManifest: true, Snapshot: "latest"})
	if !isExit(err) || len(*calls) != 0 || queried != 0 {
		t.Fatalf("err = %v, restores %v, repository queried %d times", err, *calls, queried)
	}
}

func TestExplicitSnapshotIsResolvedBeforeDownload(t *testing.T) {
	quiet(t)
	commandSeams(t, "demo")
	id := strings.Repeat("a", 64)
	fakeResticEnv(t, map[string]string{})
	runnertest.Install(t, &run).Push(snapshotsJSON(t, map[string]any{"id": id, "hostname": "host", "tags": []any{"service:demo"}}), nil)
	calls := recordRestoreOne(t, "/restore", nil)
	if err := CmdRestore(types.GlobalConfig{"host_id": "host"}, RestoreArgs{Services: []string{"demo"}, Yes: true, KeepManifest: true, Snapshot: "aaaaaaaa"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].snapshot != id {
		t.Fatalf("calls = %v", *calls)
	}
}

func TestOneServiceFailureDoesNotSkipLaterServices(t *testing.T) {
	out, errOut := quiet(t)
	commandSeams(t, "one", "two")
	calls := recordRestoreOne(t, "/restore", map[string]error{"one": errs.Failedf("first failed")})
	err := CmdRestore(types.GlobalConfig{"host_id": "host"}, RestoreArgs{All: true, Yes: true, KeepManifest: true, Snapshot: "latest"})
	if !isExit(err) {
		t.Fatalf("err = %v", err)
	}
	if len(*calls) != 2 || (*calls)[1].service != "two" {
		t.Fatalf("calls = %v", *calls)
	}
	if !strings.Contains(errOut.String(), "ERROR: restore failed for one: first failed") ||
		!strings.Contains(out.String(), "RESTORE SUMMARY\n  - two: /restore/two\n") {
		t.Fatalf("stdout %q stderr %q", out, errOut)
	}
}

func TestMissingLocalManifestRejectsCombinedApplyBeforeDownload(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	services := servicesRoot(t, root)
	writeFile(t, filepath.Join(services, "two", "backup.yaml"), "service: two\n")
	if err := os.Chmod(filepath.Join(services, "two", "backup.yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	commandSeams(t, "one", "two")
	calls := recordRestoreOne(t, root, nil)
	patch(t, &applyOneFn, func(types.GlobalConfig, types.ServiceManifest, string, bool) error {
		t.Fatal("apply_one called")
		return nil
	})
	err := CmdRestore(types.GlobalConfig{"host_id": "host", "services_root": services},
		RestoreArgs{All: true, Yes: true, Apply: true, KeepManifest: true, Snapshot: "latest"})
	if !isExit(err) || len(*calls) != 0 {
		t.Fatalf("err = %v, calls %v", err, *calls)
	}
}

func TestSuccessfulApplyRemovesDownloadedRestore(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	restored := filepath.Join(root, "restores", "demo", "20260717-120000-000000001")
	writeFile(t, filepath.Join(restored, "payload"), "restored")
	commandSeams(t, "demo")
	patch(t, &restoreOneFn, func(types.GlobalConfig, string, string, string, string, bool) (types.ServiceManifest, string, error) {
		return map[string]any{"service": "demo"}, restored, nil
	})
	docker := 0
	patch(t, &validateDockerEnvironment, func() (string, error) { docker++; return "unix:///var/run/docker.sock", nil })
	patch(t, &ensureVolumeHelperImage, func(types.GlobalConfig, string) (string, error) {
		t.Fatal("helper image requested for a restore without volumes")
		return "", nil
	})
	patch(t, &applyOneFn, func(types.GlobalConfig, types.ServiceManifest, string, bool) error { return nil })
	if err := CmdRestore(types.GlobalConfig{"host_id": "host"}, RestoreArgs{Services: []string{"demo"}, Yes: true, Apply: true, KeepManifest: true, Snapshot: "latest"}); err != nil {
		t.Fatal(err)
	}
	if lexists(restored) || docker != 1 {
		t.Fatalf("restore kept (%v) or docker preflight count %d", lexists(restored), docker)
	}
}

func TestRestoreCleanupFailureIsReportedAndRetained(t *testing.T) {
	out, errOut := quiet(t)
	commandSeams(t, "demo")
	recordRestoreOne(t, "/restore", nil)
	patch(t, &applyOneFn, func(types.GlobalConfig, types.ServiceManifest, string, bool) error { return nil })
	patch(t, &clearControlLeaf, func(string) error { return errs.Failedf("busy") })
	err := CmdRestore(types.GlobalConfig{"host_id": "host"}, RestoreArgs{Services: []string{"demo"}, Yes: true, Apply: true, KeepManifest: true, Snapshot: "latest"})
	if !isExit(err) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(errOut.String(), "ERROR: demo was applied, but its temporary restore could not be removed: busy") ||
		!strings.Contains(out.String(), "  - demo: applied; cleanup failed; retained at /restore/demo") {
		t.Fatalf("stdout %q stderr %q", out, errOut)
	}
}

func TestRestoreCommandAppliesFilesSnapshotWithoutDocker(t *testing.T) {
	quiet(t)
	commandSeams(t, "demo")
	recordRestoreOne(t, "/restore", nil)
	noDocker(t)
	var applied []string
	patch(t, &applyOneFn, func(_ types.GlobalConfig, _ types.ServiceManifest, root string, start bool) error {
		applied = append(applied, root)
		return nil
	})
	patch(t, &clearControlLeaf, func(string) error { return nil })
	if err := CmdRestore(types.GlobalConfig{"host_id": "host"}, RestoreArgs{Services: []string{"demo"}, Yes: true, Apply: true, KeepManifest: true, Snapshot: "latest"}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(applied, []string{"/restore/demo"}) {
		t.Fatalf("applied = %v", applied)
	}
}

func noDocker(t *testing.T) {
	patch(t, &validateDockerEnvironment, func() (string, error) {
		t.Fatal("Docker validation called")
		return "", nil
	})
	patch(t, &ensureVolumeHelperImage, func(types.GlobalConfig, string) (string, error) {
		t.Fatal("Docker probe called")
		return "", nil
	})
}

func TestApplyCommandUsesDownloadedFilesSnapshotWithoutDocker(t *testing.T) {
	quiet(t)
	commandSeams(t)
	noDocker(t)
	workspace := "/restore/demo/20260717-120000-000000001"
	patch(t, &validatedApplyWorkspaceFn, func(types.GlobalConfig, string, string) (string, error) { return workspace, nil })
	patch(t, &loadManifest, func(types.GlobalConfig, string) (types.ServiceManifest, error) {
		return map[string]any{"service": "demo", "consistency": map[string]any{"mode": "files"}}, nil
	})
	var applied []string
	patch(t, &applyOneFn, func(_ types.GlobalConfig, _ types.ServiceManifest, root string, _ bool) error {
		applied = append(applied, root)
		return nil
	})
	if err := CmdApply(types.GlobalConfig{}, ApplyArgs{Service: "demo", RestoreDir: workspace, Yes: true}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(applied, []string{workspace}) {
		t.Fatalf("applied = %v", applied)
	}
}

func restoreTree(t *testing.T, root string, targets ...string) []string {
	var paths []string
	for _, target := range targets {
		path := filepath.Join(root, "restores", target)
		writeFile(t, filepath.Join(path, "payload"), "restored")
		paths = append(paths, path)
	}
	_ = filepath.Walk(filepath.Join(root, "restores"), func(path string, info os.FileInfo, _ error) error {
		if info.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return paths
}

func TestCleanupRestores(t *testing.T) {
	cases := []struct {
		name string
		args CleanupRestoresArgs
		tree []string
	}{
		{"selected", CleanupRestoresArgs{Targets: []string{"demo/20260717-120000-000000001"}, Yes: true}, []string{"demo/20260717-120000-000000001"}},
		{"duplicate", CleanupRestoresArgs{Targets: []string{"demo/20260717-120000-000000001", "demo/20260717-120000-000000001"}, Yes: true},
			[]string{"demo/20260717-120000-000000001"}},
		{"all", CleanupRestoresArgs{All: true, Yes: true}, []string{"one/20260717-120000-000000001", "two/20260717-120000-000000002"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := quiet(t)
			root := t.TempDir()
			paths := restoreTree(t, root, tc.tree...)
			c := types.GlobalConfig{"restore_root": filepath.Join(root, "restores"), "lock_file": filepath.Join(root, "run", "lock")}
			if err := CmdCleanupRestores(c, tc.args); err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				if lexists(path) {
					t.Fatalf("%s survived", path)
				}
			}
			if strings.Count(out.String(), "Removed restore: ") != len(paths) {
				t.Fatalf("stdout = %q", out)
			}
		})
	}
}

func TestCleanupRejectsPathTraversalAndBadArguments(t *testing.T) {
	quiet(t)
	commandSeams(t)
	c := types.GlobalConfig{"restore_root": "/var/lib/homelab-backup/restores", "lock_file": "/run/homelab-backup/backupctl.lock"}
	for _, args := range []CleanupRestoresArgs{
		{Targets: []string{"../victim"}, Yes: true},
		{Targets: []string{"demo/latest"}, Yes: true},
		{Targets: []string{"/demo/20260717-120000-000000001"}, Yes: true},
		{Targets: []string{"demo/20260717-120000-000000001"}},
		{Targets: []string{"demo/20260717-120000-000000001"}, All: true, Yes: true},
		{Yes: true},
	} {
		if err := CmdCleanupRestores(c, args); !isExit(err) {
			t.Fatalf("%+v: err = %v", args, err)
		}
	}
}

func TestApplyWorkspaceValidation(t *testing.T) {
	root := t.TempDir()
	restoreRoot := filepath.Join(root, "restores")
	mkdirs(t, filepath.Join(restoreRoot, "demo", "latest"), filepath.Join(root, "outside", "20260717-120000-000000001"))
	c := types.GlobalConfig{"restore_root": restoreRoot}
	for value, want := range map[string]string{
		filepath.Join(restoreRoot, "demo", "latest"):                    "invalid restore directory",
		filepath.Join(root, "outside", "20260717-120000-000000001"):     "under configured restore root",
		filepath.Join(restoreRoot, "demo", "20260717-120000-000000001"): "not a real directory",
	} {
		if strings.Contains(want, "real directory") {
			if err := os.Symlink(filepath.Join(root, "outside"), value); err != nil {
				t.Fatal(err)
			}
		}
		_, err := validatedApplyWorkspace(c, "demo", value)
		if !errs.Is(err, errs.Invalid) || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: err = %v, want %q", value, err, want)
		}
	}
}

func TestApplyValidatesWorkspaceWhileLockIsHeld(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	workspace := filepath.Join(root, "restores", "demo", "20260717-120000-000000001")
	restoreTree(t, root, "demo/20260717-120000-000000001")
	held := false
	patch(t, &lockAcquire, func(string, lock.Options) (*lock.Lock, error) {
		held = true
		t.Cleanup(func() { held = false })
		return nil, nil
	})
	patch(t, &validatedApplyWorkspaceFn, func(c types.GlobalConfig, service, value string) (string, error) {
		if !held {
			t.Fatal("workspace validated without the lock")
		}
		return validatedApplyWorkspace(c, service, value)
	})
	patch(t, &loadManifest, func(types.GlobalConfig, string) (types.ServiceManifest, error) {
		return map[string]any{"service": "demo", "consistency": map[string]any{"mode": "files"}}, nil
	})
	var applied []string
	patch(t, &applyOneFn, func(_ types.GlobalConfig, _ types.ServiceManifest, root string, _ bool) error {
		applied = append(applied, root)
		return nil
	})
	if err := CmdApply(types.GlobalConfig{"restore_root": filepath.Join(root, "restores")}, ApplyArgs{Service: "demo", RestoreDir: workspace, Yes: true}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(applied, []string{workspace}) {
		t.Fatalf("applied = %v", applied)
	}
	if err := CmdApply(types.GlobalConfig{}, ApplyArgs{Service: "demo", RestoreDir: workspace}); !isExit(err) {
		t.Fatalf("apply without --yes: %v", err)
	}
}

func TestMissingRestoreWorkspaceIsANormalException(t *testing.T) {
	dir := t.TempDir()
	m := map[string]any{"_path": filepath.Join(dir, "backup.yaml"), "_dir": dir, "version": 1, "service": "demo",
		"schedule": map[string]any{"cron": "0 0 * * *"}, "retention": map[string]any{"keep_last": 1},
		"consistency": map[string]any{"mode": "external"}, "sources": map[string]any{"paths": []any{}, "volumes": []any{}}}
	_, err := loadAndValidateRestoreInput(m, filepath.Join(dir, "missing"))
	if !errs.Is(err, errs.Failed) || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v", err)
	}
}

func TestInteractiveSelector(t *testing.T) {
	services := []string{"alpha", "beta", "gamma"}
	cases := []struct {
		input string
		want  []string
		ok    bool
	}{
		{"\n", services, true},
		{"2\n\n", []string{"alpha", "gamma"}, true},
		{"1, 3\n\n", []string{"beta"}, true},
		{"a\n\n", nil, true},
		{"a\n2\n\n", []string{"beta"}, true},
		{"x 9\n\n", services, true},
		{"q\n", nil, false},
		{"", nil, false},
	}
	for _, tc := range cases {
		quiet(t)
		noTTY(t, true)
		patch[io.Reader](t, &stdin, strings.NewReader(tc.input))
		got, ok, err := selectServicesInteractively(services)
		if err != nil || ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q: got %v, %v, %v", tc.input, got, ok, err)
		}
	}
	quiet(t)
	noTTY(t, false)
	if _, _, err := selectServicesInteractively(services); !isExit(err) {
		t.Fatalf("non-TTY selection: %v", err)
	}
}

func TestInteractiveRestoreSelectionCancelAndEmpty(t *testing.T) {
	for input, wantExit := range map[string]bool{"q\n": false, "a\n\n": true} {
		out, _ := quiet(t)
		noTTY(t, true)
		patch[io.Reader](t, &stdin, strings.NewReader(input))
		commandSeams(t, "demo")
		calls := recordRestoreOne(t, "/restore", nil)
		err := CmdRestore(types.GlobalConfig{"host_id": "host"}, RestoreArgs{Yes: true, Snapshot: "latest"})
		if wantExit != isExit(err) || len(*calls) != 0 {
			t.Fatalf("%q: err = %v, calls %v", input, err, *calls)
		}
		if !wantExit && !strings.Contains(out.String(), "Restore cancelled.") {
			t.Fatalf("stdout = %q", out)
		}
	}
}

func TestPromptYesNo(t *testing.T) {
	for input, want := range map[string]bool{"y\n": true, "YES\n": true, "\n": false, "maybe\nn\n": false, "maybe\nyes": true} {
		out, _ := quiet(t)
		noTTY(t, true)
		patch[io.Reader](t, &stdin, strings.NewReader(input))
		got, err := PromptYesNo("Go?", false)
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v", input, got, err)
		}
		if strings.HasPrefix(input, "maybe") && !strings.Contains(out.String(), "Please answer y or n.") {
			t.Fatalf("stdout = %q", out)
		}
	}
	noTTY(t, true)
	patch[io.Reader](t, &stdin, strings.NewReader(""))
	if _, err := PromptYesNo("Go?", true); !errs.Is(err, endOfInput) {
		t.Fatalf("EOF: %v", err)
	}
	noTTY(t, false)
	if got, err := PromptYesNo("Go?", true); err != nil || !got {
		t.Fatalf("non-TTY default: %v, %v", got, err)
	}
}

// The external name is the BACKUPCTL_FAILURE_TYPE contract (see package errs).
func TestEndOfInputExternalName(t *testing.T) {
	if got := endOfInput.Name(); got != "EOFError" {
		t.Fatalf("external name %q, want EOFError", got)
	}
}

// Disaster recovery on a new host: config.yaml is back, but services_root
// does not exist yet. A download still prepares the snapshot's manifest
// for the recorded service directory and creates nothing there.
func TestDownloadWithoutServicesRootUsesSnapshotManifest(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	services := filepath.Join(root, "services")
	restored := filepath.Join(root, "restored")
	writeFile(t, filepath.Join(restored, "_meta", "backup.yaml"), advantManifest)
	writeInventory(t, restored, "advent-plus", "Minecraft/Advent Plus", nil)
	m, err := PrepareRestoredManifest(types.GlobalConfig{"services_root": services}, "advent-plus", restored, "ask")
	if err != nil {
		t.Fatal(err)
	}
	if m["_path"] != filepath.Join(services, "Minecraft", "Advent Plus", "backup.yaml") ||
		m["_restore_manifest_requested"] != true || m["_snapshot_manifest"] != filepath.Join(restored, "_meta", "backup.yaml") {
		t.Fatalf("manifest = %v", m)
	}
	if lexists(services) {
		t.Fatal("services_root was created by a download")
	}
}

func TestMissingServicesRootRejectsCombinedApplyWithInstructions(t *testing.T) {
	_, errOut := quiet(t)
	root := t.TempDir()
	commandSeams(t, "one")
	calls := recordRestoreOne(t, root, nil)
	err := CmdRestore(types.GlobalConfig{"host_id": "host", "services_root": filepath.Join(root, "services")},
		RestoreArgs{All: true, Yes: true, Apply: true, Snapshot: "latest"})
	if !isExit(err) || !strings.Contains(errOut.String(), "requires a protected local manifest for: one") || len(*calls) != 0 {
		t.Fatalf("err = %v, stderr %q, calls %v", err, errOut, *calls)
	}
}
