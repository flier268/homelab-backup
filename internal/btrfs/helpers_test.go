package btrfs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

const (
	filesystemUUIDValue = "11111111-2222-3333-4444-555555555555"
	sourceUUIDValue     = "22222222-3333-4444-5555-666666666666"
	snapshotUUIDValue   = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	testOperationID     = "0123456789abcdef0123456789abcdef"
)

// fakeBtrfs answers findmnt and btrfs for a simulated filesystem: every
// path under root is on one Btrfs filesystem, subvolumes are listed by
// path, "snapshot -r" creates a directory with identity snapshot, and
// "delete" removes it.
type fakeBtrfs struct {
	fsUUID      string
	subvolumes  map[string]subvolume
	snapshot    subvolume
	keepDeleted bool
	onSnapshot  func()
	onDelete    func()
}

func showOutput(sv subvolume) string {
	parent, flags := sv.ParentUUID, "-"
	if parent == "" {
		parent = "-"
	}
	if sv.ReadOnly {
		flags = "readonly"
	}
	return fmt.Sprintf("snap\n\tName: \t\t\tsnap\n\tUUID: \t\t\t%s\n\tParent UUID: \t\t%s\n"+
		"\tCreation time: \t\t2024-01-01 12:00:00 +0000\n\tSubvolume ID: \t\t%d\n\tFlags: \t\t\t%s\n",
		sv.UUID, parent, sv.ID, flags)
}

func (w *fakeBtrfs) run(argv []string, _ runner.Options) (runner.Result, error) {
	if argv[0] == "findmnt" {
		return runner.Result{Stdout: w.fsUUID + "\n"}, nil
	}
	switch argv[2] {
	case "show":
		target := argv[3]
		if strings.HasPrefix(target, "/proc/self/fd/") {
			target, _ = os.Readlink(target)
		}
		sv, ok := w.subvolumes[target]
		if !ok {
			return runner.Result{ReturnCode: 1, Stderr: "ERROR: Not a Btrfs subvolume: Invalid argument\n"}, nil
		}
		return runner.Result{Stdout: showOutput(sv)}, nil
	case "snapshot":
		if w.onSnapshot != nil {
			w.onSnapshot()
		}
		dst := argv[len(argv)-1]
		if err := os.Mkdir(dst, 0o755); err != nil {
			return runner.Result{}, err
		}
		w.subvolumes[dst] = w.snapshot
	case "delete":
		if w.onDelete != nil {
			w.onDelete()
		}
		if !w.keepDeleted {
			delete(w.subvolumes, argv[3])
			return runner.Result{}, os.Remove(argv[3])
		}
	}
	return runner.Result{}, nil
}

// install puts the fake on run and makes containingMount report btrfs for
// root and everything below it.
func install(t *testing.T, root string) (*runnertest.Fake, *fakeBtrfs) {
	t.Helper()
	fake := runnertest.Install(t, &run)
	world := &fakeBtrfs{
		fsUUID:     filesystemUUIDValue,
		subvolumes: map[string]subvolume{},
		snapshot:   subvolume{ID: 300, UUID: snapshotUUIDValue, ParentUUID: sourceUUIDValue, ReadOnly: true},
	}
	fake.Handler = world.run
	previous := containingMount
	containingMount = func(p string) (security.MountRecord, error) {
		if inside, _ := security.PathContains(root, p); inside {
			return security.MountRecord{MountPoint: root, FilesystemType: "btrfs"}, nil
		}
		return security.MountRecord{MountPoint: "/", FilesystemType: "overlay"}, nil
	}
	t.Cleanup(func() { containingMount = previous })
	return fake, world
}

// sandbox is a protected temp root with a 0700 state root below it.
func sandbox(t *testing.T) (string, types.GlobalConfig) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root+"/state", 0o700); err != nil {
		t.Fatal(err)
	}
	return root, types.GlobalConfig{"state_root": root + "/state"}
}

// testEntry builds a journal entry in the given phase with paths below root.
func testEntry(root, phase string) map[string]any {
	workspace := root + "/" + SnapshotDirectory
	e := map[string]any{
		"phase":                 phase,
		"source_id":             "world",
		"source_path":           root + "/container/world",
		"source_subvolume_id":   256,
		"source_uuid":           sourceUUIDValue,
		"filesystem_uuid":       filesystemUUIDValue,
		"workspace_anchor":      root,
		"workspace_path":        workspace,
		"snapshot_path":         workspace + "/demo-" + testOperationID + "-world",
		"snapshot_subvolume_id": 300,
		"snapshot_uuid":         snapshotUUIDValue,
	}
	if phase == phaseCreating {
		e["snapshot_subvolume_id"], e["snapshot_uuid"] = nil, nil
	}
	return e
}

func testState(entries ...map[string]any) map[string]any {
	return map[string]any{"version": 1, "service": "demo", "operation_id": testOperationID, "snapshots": entries}
}

func writeJournal(t *testing.T, c types.GlobalConfig, value any) string {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		text = string(data)
	}
	path, err := statePath(c, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// readJournal decodes the journal on disk keeping numbers as json.Number.
func readJournal(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := security.ReadJSON(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// makeSnapshot creates the workspace (0700) and the snapshot directory of
// e and registers the snapshot's identity with the fake.
func makeSnapshot(t *testing.T, world *fakeBtrfs, e map[string]any) string {
	t.Helper()
	workspace, snapshot := e["workspace_path"].(string), e["snapshot_path"].(string)
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snapshot, 0o755); err != nil {
		t.Fatal(err)
	}
	world.subvolumes[snapshot] = world.snapshot
	return snapshot
}

func wantKind(t *testing.T, err error, kind *errs.Kind, substring string) {
	t.Helper()
	if err == nil || !errs.Is(err, kind) || !strings.Contains(err.Error(), substring) {
		t.Fatalf("want %s containing %q, got %v", kind.Name(), substring, err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// captureStderr swaps stdio for the rest of the test and returns stderr.
func captureStderr(t *testing.T) *bytes.Buffer {
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	return &errOut
}
