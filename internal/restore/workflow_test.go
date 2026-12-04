package restore

// Tests of the restore workflow: the steps are package seams and the claims
// run against real temporary files.

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

func TestRestoreQueriesSelectedHost(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, fromHost, host, selector, snapshot string
	}{
		{"default", "", "NEW", "latest", "latest"},
		{"old latest", "OLD", "OLD", "latest", "latest"},
		{"old explicit", "OLD", "OLD", id[:8], id},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quiet(t)
			fakeResticEnv(t, nil)
			patch(t, &lockAcquire, func(string, lock.Options) (*lock.Lock, error) { return nil, nil })
			patch(t, &ensurePrivateDirectory, func(path string) (string, error) { return path, nil })
			patch(t, &diskFree, func(string) (int64, error) { return 2 * MinRestoreFreeBytes, nil })
			patch(t, &newRestoreID, func() string { return "20260101-000000-000000001" })
			patch(t, &prepareRestoredManifestFn, func(c types.GlobalConfig, _, _, _ string) (types.ServiceManifest, error) {
				if c["host_id"] != "NEW" {
					t.Errorf("manifest preparation saw host_id %v", c["host_id"])
				}
				return types.ServiceManifest{"service": "demo"}, nil
			})
			row := snapshotsJSON(t, map[string]any{"id": id, "hostname": tc.host, "tags": []any{"service:demo"}})
			fake := runnertest.Install(t, &run).Push(row, nil)
			want := [][]string{{"restic", "snapshots", "--json", "--host", tc.host}}
			if tc.selector != "latest" {
				fake.Push(row, nil)
				want = append(want, []string{"restic", "snapshots", "--json", "--host", tc.host, "--tag", "service:demo"})
			}
			fake.Push(runner.Result{Stdout: `{"total_size":1}`}, nil).Push(runner.Result{}, nil)
			want = append(want,
				[]string{"restic", "stats", "--json", "--mode", "restore-size", "--host", tc.host, "--tag", "service:demo", tc.snapshot},
				[]string{"restic", "restore", tc.snapshot, "--host", tc.host, "--tag", "service:demo", "--target", "/restore/demo/20260101-000000-000000001"},
			)
			c := types.GlobalConfig{"host_id": "NEW", "restore_root": "/restore"}
			err := CmdRestore(c, RestoreArgs{Services: []string{"demo"}, Yes: true, Snapshot: tc.selector, FromHost: tc.fromHost})
			if err != nil || !reflect.DeepEqual(fake.Argvs(), want) || c["host_id"] != "NEW" {
				t.Fatalf("restore error %v, commands %v, host_id %v", err, fake.Argvs(), c["host_id"])
			}
		})
	}
}

func TestRestoreDownloadWorkflowUsesDeterministicWorkspace(t *testing.T) {
	out, _ := quiet(t)
	var events []string
	patch(t, &checkRestoreSpaceFn, func(types.GlobalConfig, string, string, string, bool) error {
		events = append(events, "space")
		return nil
	})
	patch(t, &ensurePrivateDirectory, func(path string) (string, error) {
		events = append(events, "directory "+path)
		return path, nil
	})
	patch(t, &newRestoreID, func() string { return "20260101-000000-000000001" })
	fakeResticEnv(t, map[string]string{"RESTIC": "env"})
	fake := runnertest.Install(t, &run)
	restored := map[string]any{"service": "demo"}
	patch(t, &prepareRestoredManifestFn, func(_ types.GlobalConfig, service, root, policy string) (types.ServiceManifest, error) {
		events = append(events, "manifest "+policy)
		return restored, nil
	})
	m, workspace, err := RestoreOne(types.GlobalConfig{"restore_root": "/restore", "host_id": "host"}, "host", "demo", "latest", "keep", false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m, types.ServiceManifest(restored)) || workspace != "/restore/demo/20260101-000000-000000001" {
		t.Fatalf("m %v, workspace %q", m, workspace)
	}
	wantEvents := []string{"space", "directory /restore", "directory /restore/demo",
		"directory /restore/demo/20260101-000000-000000001", "manifest keep"}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("events = %v", events)
	}
	wantArgv := []string{"restic", "restore", "latest", "--host", "host", "--tag", "service:demo", "--target", workspace}
	if len(fake.Calls) != 1 || !reflect.DeepEqual(fake.Calls[0].Argv, wantArgv) ||
		!reflect.DeepEqual(fake.Calls[0].Opts.Env, map[string]string{"RESTIC": "env"}) {
		t.Fatalf("calls = %v", fake.Argvs())
	}
	if out.String() != "Restored snapshot for demo: "+workspace+"\n" {
		t.Fatalf("stdout = %q", out)
	}
	if _, _, err := RestoreOne(types.GlobalConfig{}, "host", "../x", "latest", "keep", false); !errs.Is(err, errs.Invalid) {
		t.Fatalf("invalid service: %v", err)
	}
}

func TestApplyWorkflowRollsBackAndPreservesPrimaryError(t *testing.T) {
	_, errOut := quiet(t)
	var events []string
	plan := &RestorePlan{Mode: "rebuild", Manifest: map[string]any{}}
	failure := errs.Failedf("restore failed")
	patch(t, &prepareRestorePlanFn, func(types.GlobalConfig, types.ServiceManifest, string) (*RestorePlan, error) { return plan, nil })
	record := func(name string) func() error {
		return func() error { events = append(events, name); return nil }
	}
	patch(t, &stopRunningServicesFn, func(*RestorePlan) error { return record("stop")() })
	patch(t, &dynamicPreflightFn, func(types.GlobalConfig, *RestorePlan) error { return record("preflight")() })
	patch(t, &publishControlsFn, func(types.GlobalConfig, types.ServiceManifest, *RestorePlan, *restoreChanges) error {
		return record("publish")()
	})
	patch(t, &restoreDataFn, func(types.GlobalConfig, *RestorePlan, *restoreChanges, string) error {
		events = append(events, "restore-data")
		return failure
	})
	patch(t, &rollbackFn, func(*rollbackLedger, *error) error { return record("rollback")() })
	patch(t, &restartServicesFn, func(*RestorePlan, []string, bool) error { return record("restart")() })
	patch(t, &newOperationID, func() string { return "operation" })
	runnertest.Install(t, &run)
	err := ApplyOne(types.GlobalConfig{}, map[string]any{}, "/restore", false)
	if !errors.Is(err, failure) {
		t.Fatalf("err = %v", err)
	}
	if !reflect.DeepEqual(events, []string{"stop", "preflight", "publish", "restore-data", "rollback"}) {
		t.Fatalf("events = %v", events)
	}
	if errOut.String() != "ERROR: rebuild restore failed; rollback of new targets was attempted\n" {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestVolumeClaimOnlyRemovesVolumeOwnedByThisOperation(t *testing.T) {
	quiet(t)
	fake := runnertest.Install(t, &run)
	patch(t, &volumeOwnedByOperation, func(name, operation string) (bool, error) {
		return name == "demo-data" && operation == "operation", nil
	})
	c := &volumeClaim{name: "demo-data", operationID: "operation"}
	for _, owned := range []bool{false, true} {
		c.owned = owned
		if err := c.rollback(); err != nil {
			t.Fatal(err)
		}
	}
	other := &volumeClaim{name: "demo-data", operationID: "other", owned: true}
	if err := other.rollback(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fake.Argvs(), [][]string{{"docker", "volume", "rm", "demo-data"}}) {
		t.Fatalf("calls = %v", fake.Argvs())
	}
}

func pathIdentity(t *testing.T, path string) security.FileIdentity {
	t.Helper()
	fd, st, err := security.OpenDataPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(fd)
	return identityOf(st)
}

func pathState(t *testing.T, path string) security.ObjectState {
	t.Helper()
	fd, _, err := security.OpenDataPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(fd)
	state, err := security.DataObjectState(fd)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestDataPathClaimRequiresOwnershipIdentityAndContent(t *testing.T) {
	quiet(t)
	target := filepath.Join(t.TempDir(), "payload")
	writeFile(t, target, "restored")
	identity := pathIdentity(t, target)
	c := &dataPathClaim{path: target, identity: identity, state: pathState(t, target)}
	rollback := func() {
		t.Helper()
		if err := c.rollback(); err != nil {
			t.Fatal(err)
		}
	}
	rollback() // not owned
	c.owned = true
	c.identity = security.FileIdentity{Dev: identity.Dev, Ino: identity.Ino + 1}
	rollback() // another object
	c.identity = identity
	// A different size: the claim compares metadata only (size, mtime and
	// ctime), and a same-size rewrite within one coarse kernel timestamp tick
	// is indistinguishable on ext4.
	writeFile(t, target, "modified after publication")
	rollback() // content changed after publication
	if !lexists(target) {
		t.Fatal("removed a target that was not exactly what the restore left")
	}
	c.state = pathState(t, target)
	rollback()
	if lexists(target) {
		t.Fatal("owned, unchanged target survived")
	}
	rollback() // already gone
}

func TestDataAncestorClaimRemovesOnlySameEmptyDirectory(t *testing.T) {
	_, errOut := quiet(t)
	target := filepath.Join(t.TempDir(), "created")
	mkdirs(t, target)
	identity := pathIdentity(t, target)
	changed := &dataAncestorClaim{path: target, identity: security.FileIdentity{Dev: identity.Dev, Ino: identity.Ino + 1}}
	if err := changed.rollback(); err != nil || !lexists(target) {
		t.Fatalf("changed ancestor: %v, exists %v", err, lexists(target))
	}
	child := filepath.Join(target, "concurrent")
	writeFile(t, child, "")
	c := &dataAncestorClaim{path: target, identity: identity}
	if err := c.rollback(); err != nil || !lexists(target) {
		t.Fatalf("non-empty ancestor: %v, exists %v", err, lexists(target))
	}
	if err := os.Remove(child); err != nil {
		t.Fatal(err)
	}
	if err := c.rollback(); err != nil || lexists(target) {
		t.Fatalf("empty ancestor: %v, exists %v", err, lexists(target))
	}
	if err := c.rollback(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ownership changed", "non-empty rebuild ancestor"} {
		if !contains(errOut.String(), want) {
			t.Fatalf("stderr %q lacks %q", errOut, want)
		}
	}
}

func TestControlPathClaimRequiresOwnershipAndIdentity(t *testing.T) {
	quiet(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "backup.yaml")
	writeFile(t, target, "")
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	identity := pathIdentity(t, target)
	c := &controlPathClaim{path: target}
	if err := c.rollback(); err != nil || !lexists(target) {
		t.Fatalf("not owned: %v", err)
	}
	c.owned = true
	c.identity = security.FileIdentity{Dev: identity.Dev, Ino: identity.Ino + 1}
	if err := c.rollback(); err != nil || !lexists(target) {
		t.Fatalf("other identity: %v", err)
	}
	c.identity = identity
	if err := c.rollback(); err != nil || lexists(target) {
		t.Fatalf("owned: %v, exists %v", err, lexists(target))
	}
	if err := c.rollback(); err != nil {
		t.Fatal(err)
	}
}
