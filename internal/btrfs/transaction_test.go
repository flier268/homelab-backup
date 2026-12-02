package btrfs

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/types"
)

// snapshotScenario is parity/scenarios/btrfs.yaml: source "data" is a
// subvolume, source "plain" a plain directory, both directly below the
// anchor root.
func snapshotScenario(t *testing.T) (string, types.GlobalConfig, types.ServiceManifest, *runnertest.Fake, *fakeBtrfs) {
	t.Helper()
	root, c := sandbox(t)
	for _, dir := range []string{"data", "plain"} {
		if err := os.Mkdir(root+"/"+dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake, world := install(t, root)
	world.subvolumes[root+"/data"] = subvolume{ID: 257, UUID: sourceUUIDValue}
	m := types.ServiceManifest{"service": "demo", "_dir": root, "sources": map[string]any{"paths": []any{
		map[string]any{"id": "data", "path": root + "/data"},
		map[string]any{"id": "plain", "path": "plain"},
	}}}
	return root, c, m, fake, world
}

// normalised replaces the temp root, fd numbers and the operation id the
// way the parity harness does.
func normalised(fake *runnertest.Fake, root string) []string {
	fd := regexp.MustCompile(`/proc/self/fd/\d+`)
	op := regexp.MustCompile(`demo-[0-9a-f]{32}-`)
	var out []string
	for _, argv := range fake.Argvs() {
		line := strings.ReplaceAll(strings.Join(argv, " "), root, "/srv/parity-btrfs")
		out = append(out, op.ReplaceAllString(fd.ReplaceAllString(line, "/proc/self/fd/<FD>"), "demo-<HEX32>-"))
	}
	return out
}

const (
	findmnt  = "findmnt --noheadings --output UUID --target /srv/parity-btrfs"
	snapPath = "/srv/parity-btrfs/.homelab-backup-snapshots/demo-<HEX32>-data"
)

// Calls [7]-[15] of golden/backup-snapshot-mode-btrfs.txt (docker ps is the
// conflict checker, not part of this package).
var goldenCreate = []string{
	"btrfs subvolume show /proc/self/fd/<FD>",
	findmnt + "/data",
	findmnt,
	findmnt,
	findmnt + "/.homelab-backup-snapshots",
	"btrfs subvolume snapshot -r /proc/self/fd/<FD> " + snapPath,
	"btrfs subvolume show " + snapPath,
	"btrfs subvolume show /proc/self/fd/<FD>",
}

// Calls [24]-[33]: "ready" is verified, journalled as "deleting", verified
// again, deleted and synced.
var goldenCleanup = []string{
	findmnt,
	findmnt + "/.homelab-backup-snapshots",
	findmnt + "/.homelab-backup-snapshots/demo-<HEX32>-data",
	"btrfs subvolume show " + snapPath,
	findmnt,
	findmnt + "/.homelab-backup-snapshots",
	findmnt + "/.homelab-backup-snapshots/demo-<HEX32>-data",
	"btrfs subvolume show " + snapPath,
	"btrfs subvolume delete " + snapPath,
	"btrfs subvolume sync /srv/parity-btrfs/.homelab-backup-snapshots",
}

func TestSnapshotModeMatchesGolden(t *testing.T) {
	root, c, m, fake, world := snapshotScenario(t)
	tx := NewSnapshotTransaction(c, m, func(string) ([]string, error) { return nil, nil })
	overrides, err := tx.Create()
	if err != nil {
		t.Fatal(err)
	}
	if got := normalised(fake, root); !reflect.DeepEqual(got, goldenCreate) {
		t.Fatalf("create calls:\n%s", strings.Join(got, "\n"))
	}
	for _, call := range fake.Calls {
		quiet := call.Opts.Quiet || call.Opts.Dir != "" || call.Opts.Env != nil
		if strings.Contains(strings.Join(call.Argv, " "), "/proc/self/fd/") != (len(call.Opts.PassFDs) == 1) || quiet {
			t.Errorf("%v: %+v", call.Argv, call.Opts)
		}
	}
	if len(overrides) != 1 || !exists(overrides["data"]) {
		t.Fatal(overrides)
	}
	path, _ := statePath(c, "demo")
	doc := readJournal(t, path)
	e := doc["snapshots"].([]any)[0].(map[string]any)
	want := map[string]any{
		"phase": "ready", "source_id": "data", "source_path": root + "/data",
		"source_subvolume_id": json.Number("257"), "source_uuid": sourceUUIDValue,
		"filesystem_uuid": filesystemUUIDValue, "workspace_anchor": root,
		"workspace_path": root + "/" + SnapshotDirectory, "snapshot_path": overrides["data"],
		"snapshot_subvolume_id": json.Number("300"), "snapshot_uuid": snapshotUUIDValue,
	}
	if !reflect.DeepEqual(e, want) {
		t.Fatalf("journal entry %v", e)
	}
	if st, _ := lstat(root + "/" + SnapshotDirectory); st.Mode&0o7777 != 0o700 {
		t.Fatalf("workspace mode %o", st.Mode)
	}

	fake.Calls = nil
	if err := tx.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if got := normalised(fake, root); !reflect.DeepEqual(got, goldenCleanup) {
		t.Fatalf("cleanup calls:\n%s", strings.Join(got, "\n"))
	}
	if exists(path) || exists(overrides["data"]) || exists(root+"/"+SnapshotDirectory) || len(world.subvolumes) != 1 {
		t.Fatal("journal, snapshot or workspace left behind")
	}
}

// golden/backup-snapshot-mode-btrfs-writable-snapshot.txt: creation fails,
// cleanup refuses to delete and the "creating" entry stays.
func TestWritableSnapshotIsRefusedAndKept(t *testing.T) {
	root, c, m, fake, world := snapshotScenario(t)
	world.snapshot.ReadOnly = false
	tx := NewSnapshotTransaction(c, m, func(string) ([]string, error) { return nil, nil })
	_, err := tx.Create()
	wantKind(t, err, errs.RuntimeError, "writable snapshot")
	fake.Calls = nil
	err = tx.Cleanup()
	wantKind(t, err, errs.RuntimeError, "snapshot is not read-only")
	want := []string{findmnt, findmnt + "/.homelab-backup-snapshots",
		findmnt + "/.homelab-backup-snapshots/demo-<HEX32>-data", "btrfs subvolume show " + snapPath}
	if got := normalised(fake, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("cleanup calls:\n%s", strings.Join(got, "\n"))
	}
	path, _ := statePath(c, "demo")
	e := readJournal(t, path)["snapshots"].([]any)[0].(map[string]any)
	if e["phase"] != phaseCreating || e["snapshot_subvolume_id"] != nil || e["snapshot_uuid"] != nil {
		t.Fatalf("%v", e)
	}
	snapshot := e["snapshot_path"].(string)
	if !exists(snapshot) {
		t.Fatal("snapshot was deleted")
	}

	// RunCleanup keeps the first error and attaches the cleanup failure.
	run := func() (err error) {
		defer runner.RunCleanup(&err, "Btrfs snapshot", tx.Cleanup)
		_, err = tx.Create()
		return err
	}
	errOut := captureStderr(t)
	err = run()
	wantKind(t, err, errs.RuntimeError, "writable snapshot")
	if notes := errs.Notes(err); len(notes) != 1 || !strings.Contains(notes[0], "not read-only") {
		t.Fatal(notes)
	}
	if !strings.Contains(errOut.String(), "ERROR: Btrfs snapshot cleanup also failed") {
		t.Fatal(errOut.String())
	}
}

func TestConflictingContainersAbortBeforeJournal(t *testing.T) {
	_, c, m, fake, _ := snapshotScenario(t)
	tx := NewSnapshotTransaction(c, m, func(string) ([]string, error) { return []string{"app", "db"}, nil })
	_, err := tx.Create()
	wantKind(t, err, errs.RuntimeError, "mounted by containers: app, db")
	path, _ := statePath(c, "demo")
	for _, argv := range fake.Argvs() {
		if argv[0] == "btrfs" && argv[2] == "snapshot" {
			t.Fatal("snapshot created despite conflicts")
		}
	}
	if exists(path) {
		t.Fatal("journal written")
	}
}

func TestPlainAndMissingOptionalSourcesAreSkipped(t *testing.T) {
	root, c, _, fake, _ := snapshotScenario(t)
	m := types.ServiceManifest{"service": "demo", "_dir": root, "sources": map[string]any{"paths": []any{
		map[string]any{"id": "plain", "path": "plain"},
		map[string]any{"id": "gone", "path": "gone", "required": false},
	}}}
	tx := NewSnapshotTransaction(c, m, nil)
	overrides, err := tx.Create()
	if err != nil || len(overrides) != 0 || len(fake.Calls) != 1 {
		t.Fatal(overrides, err, fake.Argvs())
	}
	m["sources"].(map[string]any)["paths"] = []any{map[string]any{"id": "gone", "path": "gone"}}
	if _, err := NewSnapshotTransaction(c, m, nil).Create(); !errs.Is(err, errs.FileNotFoundError) {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(root + "/state"); len(entries) != 0 {
		t.Fatal(entries)
	}
}

// golden/backup-btrfs-journal-ready-unverifiable.txt: the recorded
// snapshot is on a non-Btrfs mount, so three findmnt calls and no btrfs
// call; the journal is left unchanged.
func TestReadyJournalOnNonBtrfsIsRefused(t *testing.T) {
	root, c := sandbox(t)
	fake, world := install(t, root+"/elsewhere")
	raw := testEntry(root, phaseReady)
	makeSnapshot(t, world, raw)
	path := writeJournal(t, c, testState(raw))
	before, _ := os.ReadFile(path)
	err := CleanupSnapshotState(c, "demo")
	wantKind(t, err, errs.RuntimeError, "path is not a Btrfs subvolume")
	argvs := fake.Argvs()
	if len(argvs) != 3 || argvs[2][len(argvs[2])-1] != raw["snapshot_path"] {
		t.Fatal(argvs)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("journal changed")
	}
}

func TestReadyJournalWithMissingSnapshotIsRefused(t *testing.T) {
	root, c := sandbox(t)
	fake, _ := install(t, root)
	path := writeJournal(t, c, testState(testEntry(root, phaseReady)))
	err := CleanupSnapshotState(c, "demo")
	wantKind(t, err, errs.RuntimeError, "recorded snapshot is missing")
	if len(fake.Calls) != 0 || !exists(path) {
		t.Fatal(fake.Argvs())
	}
}

func TestSnapshotStillPresentAfterDeleteIsRefused(t *testing.T) {
	root, c := sandbox(t)
	_, world := install(t, root)
	world.keepDeleted = true
	raw := testEntry(root, phaseDeleting)
	makeSnapshot(t, world, raw)
	path := writeJournal(t, c, testState(raw))
	err := CleanupSnapshotState(c, "demo")
	wantKind(t, err, errs.RuntimeError, "still exists after deletion")
	if !exists(path) {
		t.Fatal("journal removed")
	}
}

func TestCleanupKeepsRemainingEntriesAndStopsAtFirstRefusal(t *testing.T) {
	root, c := sandbox(t)
	fake, world := install(t, root)
	gone := testEntry(root, phaseCreating)
	kept := testEntry(root, phaseReady)
	kept["source_id"] = "other"
	kept["snapshot_path"] = root + "/" + SnapshotDirectory + "/demo-" + testOperationID + "-other"
	makeSnapshot(t, world, kept)
	world.subvolumes[kept["snapshot_path"].(string)] = subvolume{ID: 301, UUID: snapshotUUIDValue, ParentUUID: sourceUUIDValue, ReadOnly: true}
	path := writeJournal(t, c, testState(gone, kept))
	err := CleanupSnapshotState(c, "demo")
	wantKind(t, err, errs.RuntimeError, "snapshot subvolume ID")
	for _, argv := range fake.Argvs() {
		if argv[0] == "btrfs" && argv[2] == "delete" {
			t.Fatal("deleted a mismatching snapshot")
		}
	}
	entries := readJournal(t, path)["snapshots"].([]any)
	if len(entries) != 1 || entries[0].(map[string]any)["source_id"] != "other" ||
		entries[0].(map[string]any)["phase"] != phaseReady {
		t.Fatal(entries)
	}
}

func TestWorkspaceWithWrongModeIsRefused(t *testing.T) {
	_, _, _, e := identityEntry(t, phaseReady)
	if err := os.Chmod(e.WorkspacePath, 0o750); err != nil {
		t.Fatal(err)
	}
	_, _, err := validateCleanupIdentity(e, false)
	wantKind(t, err, errs.RuntimeError, "workspace or snapshot path is invalid")
	geteuidBefore := geteuid
	geteuid = func() int { return 0 } // as root, a non-root owner is refused
	t.Cleanup(func() { geteuid = geteuidBefore })
	if err := os.Chmod(e.WorkspacePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		_, _, err = validateCleanupIdentity(e, false)
		wantKind(t, err, errs.RuntimeError, "workspace or snapshot path is invalid")
	}
}
