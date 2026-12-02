package btrfs

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

// Ports of tests/test_btrfs_snapshot.py (BtrfsIdentityTests), in order.

func TestSubvolumeShowParserIncludesParentUUID(t *testing.T) {
	parsed, err := parseSubvolumeShow("/data/world",
		"UUID: "+snapshotUUIDValue+"\nParent UUID: "+sourceUUIDValue+"\nSubvolume ID: 256\nFlags: readonly\n")
	if err != nil {
		t.Fatal(err)
	}
	want := subvolume{ID: 256, UUID: snapshotUUIDValue, ParentUUID: sourceUUIDValue, ReadOnly: true}
	if parsed != want {
		t.Fatalf("%+v", parsed)
	}
}

func TestIncompleteLegacyJournalIsRejected(t *testing.T) {
	_, c := sandbox(t)
	writeJournal(t, c, map[string]any{
		"version": 1, "service": "demo", "operation_id": strings.Repeat("0", 32),
		"snapshots": []any{map[string]any{
			"source_path":   "/data/world",
			"snapshot_path": "/data/.homelab-backup-snapshots/old",
		}},
	})
	_, err := loadState(c, "demo")
	wantKind(t, err, errs.RuntimeError, "invalid Btrfs snapshot state")
}

func TestLegacyWorkspaceAnchorNameIsMigratedForCleanup(t *testing.T) {
	root, c := sandbox(t)
	e := testEntry(root, phaseReady)
	e["trusted_root"] = e["workspace_anchor"]
	delete(e, "workspace_anchor")
	writeJournal(t, c, testState(e))
	state, err := loadState(c, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if state.Snapshots[0].WorkspaceAnchor != root {
		t.Fatalf("%+v", state.Snapshots[0])
	}
}

func TestPlainBtrfsDirectoryIsNotASnapshotSource(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{ReturnCode: 1, Stderr: "ERROR: Not a Btrfs subvolume: Invalid argument"}, nil)
	details, err := subvolumeDetails("/proc/self/fd/7", detailsOptions{
		allowPlain: true, filesystemType: "btrfs", passFDs: []int{7}, opened: &unix.Stat_t{Mode: unix.S_IFDIR | 0o755},
	})
	if err != nil || details != nil {
		t.Fatal(details, err)
	}
	opts := fake.Calls[0].Opts
	if !opts.Capture || !opts.NoCheck || opts.Quiet || !reflect.DeepEqual(opts.PassFDs, []int{7}) {
		t.Fatalf("%+v", opts)
	}
}

func TestSubvolumeInspectionFailureIncludesCommandDiagnostics(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{ReturnCode: 1, Stderr: "ERROR: cannot access device"}, nil)
	_, err := subvolumeDetails("/proc/self/fd/7", detailsOptions{
		allowPlain: true, filesystemType: "btrfs", passFDs: []int{7}, opened: &unix.Stat_t{Mode: unix.S_IFDIR | 0o755},
	})
	wantKind(t, err, errs.RuntimeError, "cannot access device")
}

func TestWorkspaceIsUnderInferredAnchorNotSourceParent(t *testing.T) {
	got, err := snapshotParent("/data")
	if err != nil || got != "/data/.homelab-backup-snapshots" {
		t.Fatal(got, err)
	}
}

func TestWorkspaceAnchorSkipsUnprotectedParent(t *testing.T) {
	root, _ := sandbox(t)
	source := root + "/container/world"
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root+"/container", 0o777); err != nil { // not protected
		t.Fatal(err)
	}
	install(t, root)
	got, err := snapshotWorkspaceAnchor(source)
	if err != nil || got != root {
		t.Fatal(got, err)
	}
}

func TestWorkspaceAnchorRejectsWithoutSafeSameFilesystemParent(t *testing.T) {
	root, _ := sandbox(t)
	source := root + "/standalone/world"
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root, root + "/standalone"} {
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	install(t, root) // parents above root are not on Btrfs
	_, err := snapshotWorkspaceAnchor(source)
	wantKind(t, err, errs.RuntimeError, "mount the Btrfs top-level or a common parent")
}

// identityEntry writes a valid journal entry and its snapshot and returns
// the loaded entry.
func identityEntry(t *testing.T, phase string) (string, *fakeBtrfs, *runnertest.Fake, *entry) {
	t.Helper()
	root, _ := sandbox(t)
	fake, world := install(t, root)
	raw := testEntry(root, phase)
	makeSnapshot(t, world, raw)
	e, ok := parseEntry(roundTrip(t, raw))
	if !ok {
		t.Fatal("entry rejected")
	}
	return root, world, fake, &e
}

func roundTrip(t *testing.T, value any) any {
	t.Helper()
	data, _ := json.Marshal(value)
	var out any
	if err := security.ReadJSON(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCleanupDoesNotDependOnLiveSource(t *testing.T) {
	root, _, fake, e := identityEntry(t, phaseReady)
	snapshot, _, err := validateCleanupIdentity(e, false)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot != e.SnapshotPath {
		t.Fatal(snapshot)
	}
	workspace := root + "/" + SnapshotDirectory
	want := [][]string{
		{"findmnt", "--noheadings", "--output", "UUID", "--target", root},
		{"findmnt", "--noheadings", "--output", "UUID", "--target", workspace},
		{"findmnt", "--noheadings", "--output", "UUID", "--target", snapshot},
		{"btrfs", "subvolume", "show", snapshot},
	}
	if !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatal(fake.Argvs())
	}
}

func TestCleanupRejectsEachSnapshotIdentityMismatch(t *testing.T) {
	cases := []struct {
		details subvolume
		reason  string
	}{
		{subvolume{ID: 999, UUID: snapshotUUIDValue, ParentUUID: sourceUUIDValue, ReadOnly: true}, "snapshot subvolume ID"},
		{subvolume{ID: 300, UUID: strings.Repeat("f", 32), ParentUUID: sourceUUIDValue, ReadOnly: true}, "snapshot UUID"},
		{subvolume{ID: 300, UUID: snapshotUUIDValue, ParentUUID: strings.Repeat("f", 32), ReadOnly: true}, "parent UUID"},
		{subvolume{ID: 300, UUID: snapshotUUIDValue, ParentUUID: "", ReadOnly: true}, "parent UUID"},
		{subvolume{ID: 300, UUID: snapshotUUIDValue, ParentUUID: sourceUUIDValue, ReadOnly: false}, "not read-only"},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			_, world, _, e := identityEntry(t, phaseReady)
			world.subvolumes[e.SnapshotPath] = tc.details
			_, _, err := validateCleanupIdentity(e, false)
			wantKind(t, err, errs.RuntimeError, tc.reason)
		})
	}
}

func TestCleanupRejectsFilesystemOrWorkspaceIdentityMismatch(t *testing.T) {
	root, world, _, e := identityEntry(t, phaseReady)
	world.fsUUID = strings.Repeat("f", 32)
	_, _, err := validateCleanupIdentity(e, false)
	wantKind(t, err, errs.RuntimeError, "filesystem UUID")

	e.WorkspacePath = root + "/container/" + SnapshotDirectory
	_, _, err = validateCleanupIdentity(e, false)
	wantKind(t, err, errs.RuntimeError, "unexpected snapshot path")
}

func TestCreatingRecoveryAdoptsExistingSnapshotBeforeDelete(t *testing.T) {
	root, c := sandbox(t)
	fake, world := install(t, root)
	raw := testEntry(root, phaseCreating)
	snapshot := makeSnapshot(t, world, raw)
	path := writeJournal(t, c, testState(raw))
	var saved map[string]any
	world.onDelete = func() { saved = readJournal(t, path) }
	if err := CleanupSnapshotState(c, "demo"); err != nil {
		t.Fatal(err)
	}
	e := saved["snapshots"].([]any)[0].(map[string]any)
	if e["phase"] != phaseDeleting || e["snapshot_uuid"] != snapshotUUIDValue || e["snapshot_subvolume_id"] != json.Number("300") {
		t.Fatalf("journal before delete: %v", e)
	}
	argvs := fake.Argvs()
	if got := argvs[len(argvs)-2]; !reflect.DeepEqual(got, []string{"btrfs", "subvolume", "delete", snapshot}) {
		t.Fatal(argvs)
	}
	if exists(path) || exists(snapshot) || exists(root+"/"+SnapshotDirectory) {
		t.Fatal("journal, snapshot or empty workspace left behind")
	}
}

func TestCreatingRecoveryClearsAbsentIntent(t *testing.T) {
	root, c := sandbox(t)
	fake, _ := install(t, root)
	path := writeJournal(t, c, testState(testEntry(root, phaseCreating)))
	if err := CleanupSnapshotState(c, "demo"); err != nil {
		t.Fatal(err)
	}
	if exists(path) || len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

func TestDeletingRecoveryCommitsAbsentSnapshot(t *testing.T) {
	root, c := sandbox(t)
	fake, _ := install(t, root)
	path := writeJournal(t, c, testState(testEntry(root, phaseDeleting)))
	if err := CleanupSnapshotState(c, "demo"); err != nil {
		t.Fatal(err)
	}
	if exists(path) || len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

func TestTransactionJournalsIntentThenUsesPinnedFD(t *testing.T) {
	root, c := sandbox(t)
	source := root + "/container/world"
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	// An unprotected parent puts the anchor at root, outside the renamed tree.
	if err := os.Chmod(root+"/container", 0o777); err != nil {
		t.Fatal(err)
	}
	fake, world := install(t, root)
	world.subvolumes[source] = subvolume{ID: 256, UUID: sourceUUIDValue}
	m := types.ServiceManifest{"service": "demo", "_dir": root,
		"sources": map[string]any{"paths": []any{map[string]any{"id": "world", "path": source}}}}
	statePath, _ := statePath(c, "demo")
	var intent map[string]any
	var pinned string
	world.onSnapshot = func() {
		intent = readJournal(t, statePath)
		if err := os.Rename(root+"/container", root+"/renamed-container"); err != nil {
			t.Fatal(err)
		}
		call := fake.Calls[len(fake.Calls)-1]
		pinned, _ = os.Readlink(call.Argv[4])
	}
	var checked []string
	tx := NewSnapshotTransaction(c, m, func(ws string) ([]string, error) {
		checked = append(checked, ws)
		return nil, nil
	})
	overrides, err := tx.Create()
	if err != nil {
		t.Fatal(err)
	}
	if e := intent["snapshots"].([]any)[0].(map[string]any); e["phase"] != phaseCreating ||
		e["snapshot_subvolume_id"] != nil || e["snapshot_uuid"] != nil || e["source_subvolume_id"] != json.Number("256") {
		t.Fatalf("intent: %v", e)
	}
	ready := readJournal(t, statePath)
	if e := ready["snapshots"].([]any)[0].(map[string]any); e["phase"] != phaseReady ||
		e["snapshot_subvolume_id"] != json.Number("300") || e["snapshot_uuid"] != snapshotUUIDValue {
		t.Fatalf("ready: %v", e)
	}
	var snapshotCall *runnertest.Call
	for i := range fake.Calls {
		if fake.Calls[i].Argv[0] == "btrfs" && fake.Calls[i].Argv[2] == "snapshot" {
			snapshotCall = &fake.Calls[i]
		}
	}
	fd, err := strconv.Atoi(strings.TrimPrefix(snapshotCall.Argv[4], "/proc/self/fd/"))
	if err != nil || !reflect.DeepEqual(snapshotCall.Opts.PassFDs, []int{fd}) || snapshotCall.ChildArgv[4] != "/proc/self/fd/3" {
		t.Fatalf("%+v", snapshotCall)
	}
	if pinned != root+"/renamed-container/world" || exists(source) {
		t.Fatalf("fd pointed at %q", pinned)
	}
	workspace := root + "/" + SnapshotDirectory
	if overrides["world"] != workspace+"/demo-"+ready["operation_id"].(string)+"-world" ||
		!reflect.DeepEqual(checked, []string{workspace}) {
		t.Fatal(overrides, checked)
	}
}
