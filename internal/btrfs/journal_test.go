package btrfs

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

// TestJournalAcceptReject mirrors _load_state/_validate_state_entry.
func TestJournalAcceptReject(t *testing.T) {
	root, c := sandbox(t)
	valid := func() (map[string]any, map[string]any) {
		e := testEntry(root, phaseReady)
		return testState(e), e
	}
	cases := []struct {
		name   string
		edit   func(doc, e map[string]any)
		accept bool
	}{
		{"valid ready", func(doc, e map[string]any) {}, true},
		{"valid deleting", func(doc, e map[string]any) { e["phase"] = phaseDeleting }, true},
		{"valid creating", func(doc, e map[string]any) {
			e["phase"], e["snapshot_subvolume_id"], e["snapshot_uuid"] = phaseCreating, nil, nil
		}, true},
		{"no snapshots", func(doc, e map[string]any) { doc["snapshots"] = []any{} }, true},
		{"version 1.0 equals 1", func(doc, e map[string]any) { doc["version"] = json.Number("1.0") }, true},
		{"version 2", func(doc, e map[string]any) { doc["version"] = 2 }, false},
		{"version string", func(doc, e map[string]any) { doc["version"] = "1" }, false},
		{"other service", func(doc, e map[string]any) { doc["service"] = "other" }, false},
		{"extra top-level key", func(doc, e map[string]any) { doc["extra"] = 1 }, false},
		{"missing top-level key", func(doc, e map[string]any) { delete(doc, "operation_id") }, false},
		{"uppercase operation id", func(doc, e map[string]any) { doc["operation_id"] = strings.ToUpper(testOperationID) }, false},
		{"snapshots not a list", func(doc, e map[string]any) { doc["snapshots"] = map[string]any{} }, false},
		{"entry not a mapping", func(doc, e map[string]any) { doc["snapshots"] = []any{"x"} }, false},
		{"extra entry key", func(doc, e map[string]any) { e["extra"] = 1 }, false},
		{"missing snapshot_uuid key", func(doc, e map[string]any) { delete(e, "snapshot_uuid") }, false},
		{"unknown phase", func(doc, e map[string]any) { e["phase"] = "done" }, false},
		{"capitalised key", func(doc, e map[string]any) { e["Phase"] = e["phase"]; delete(e, "phase") }, false},
		{"empty source path", func(doc, e map[string]any) { e["source_path"] = "" }, false},
		{"bad source id", func(doc, e map[string]any) { e["source_id"] = "-x" }, false},
		{"short source uuid", func(doc, e map[string]any) { e["source_uuid"] = "abc" }, false},
		{"float subvolume id", func(doc, e map[string]any) { e["source_subvolume_id"] = json.Number("256.0") }, false},
		{"exponent subvolume id", func(doc, e map[string]any) { e["snapshot_subvolume_id"] = json.Number("3e2") }, false},
		{"zero subvolume id", func(doc, e map[string]any) { e["source_subvolume_id"] = 0 }, false},
		{"string subvolume id", func(doc, e map[string]any) { e["source_subvolume_id"] = "256" }, false},
		{"ready without snapshot id", func(doc, e map[string]any) { e["snapshot_subvolume_id"] = nil }, false},
		{"creating with snapshot id", func(doc, e map[string]any) { e["phase"] = phaseCreating; e["snapshot_uuid"] = nil }, false},
		{"snapshot name mismatch", func(doc, e map[string]any) {
			e["snapshot_path"] = root + "/" + SnapshotDirectory + "/demo-" + testOperationID + "-other"
		}, false},
		{"snapshot name with trailing slash", func(doc, e map[string]any) {
			e["snapshot_path"] = e["snapshot_path"].(string) + "/"
		}, true},
		{"legacy trusted_root", func(doc, e map[string]any) {
			e["trusted_root"] = e["workspace_anchor"]
			delete(e, "workspace_anchor")
		}, true},
		{"trusted_root and workspace_anchor", func(doc, e map[string]any) { e["trusted_root"] = root }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, e := valid()
			tc.edit(doc, e)
			writeJournal(t, c, doc)
			state, err := loadState(c, "demo")
			if tc.accept && (err != nil || state == nil) {
				t.Fatalf("rejected: %v", err)
			}
			if !tc.accept {
				wantKind(t, err, errs.RuntimeError, "invalid Btrfs snapshot state")
			}
		})
	}
	for _, text := range []string{"{", "[]", `{"version": 1}`, `{"version": 1, "service": "demo", "operation_id": "` + testOperationID + `", "snapshots": []} x`} {
		writeJournal(t, c, text)
		if _, err := loadState(c, "demo"); !errs.Is(err, errs.RuntimeError) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestMissingJournalIsNotAnError(t *testing.T) {
	_, c := sandbox(t)
	state, err := loadState(c, "demo")
	if state != nil || err != nil {
		t.Fatal(state, err)
	}
	if err := CleanupSnapshotState(c, "demo"); err != nil {
		t.Fatal(err)
	}
}

func TestUnprotectedJournalCannotBeLoaded(t *testing.T) {
	root, c := sandbox(t)
	path := writeJournal(t, c, testState(testEntry(root, phaseReady)))
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := loadState(c, "demo")
	wantKind(t, err, errs.RuntimeError, "cannot load Btrfs snapshot state")
}

// TestSavedJournalKeepsIntegersAndNulls checks what the journal
// validation requires of a file written by Go: integer ids and explicit
// nulls.
func TestSavedJournalKeepsIntegersAndNulls(t *testing.T) {
	root, c := sandbox(t)
	creating, ready := testEntry(root, phaseCreating), testEntry(root, phaseReady)
	ready["source_id"] = "other"
	ready["snapshot_path"] = root + "/" + SnapshotDirectory + "/demo-" + testOperationID + "-other"
	ready["source_subvolume_id"] = json.Number("9007199254740993") // 2**53 + 1
	path := writeJournal(t, c, testState(creating, ready))
	state, err := loadState(c, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := saveState(c, state); err != nil {
		t.Fatal(err)
	}
	doc := readJournal(t, path)
	entries := doc["snapshots"].([]any)
	first, second := entries[0].(map[string]any), entries[1].(map[string]any)
	if doc["version"] != json.Number("1") || len(first) != len(entryFields) ||
		first["source_subvolume_id"] != json.Number("256") ||
		first["snapshot_subvolume_id"] != nil || first["snapshot_uuid"] != nil {
		t.Fatalf("%v", doc)
	}
	if _, has := first["snapshot_uuid"]; !has {
		t.Fatal("snapshot_uuid must be written as null")
	}
	if second["source_subvolume_id"] != json.Number("9007199254740993") || second["snapshot_subvolume_id"] != json.Number("300") {
		t.Fatalf("%v", second)
	}
	if again, err := loadState(c, "demo"); err != nil || !reflect.DeepEqual(again, state) {
		t.Fatal(again, err)
	}
}

func TestSnapshotStateServices(t *testing.T) {
	root, c := sandbox(t)
	got, err := SnapshotStateServices(map[string]any{"state_root": root + "/missing"})
	if err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	for _, name := range []string{".zeta.btrfs-snapshots.json", ".alpha.btrfs-snapshots.json",
		".app.btrfs-snapshots.json", ".app-db.btrfs-snapshots.json",
		"alpha.json", ".-bad.btrfs-snapshots.json", ".x.btrfs-snapshots.json.tmp"} {
		if err := os.WriteFile(root+"/state/"+name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err = SnapshotStateServices(c)
	if err != nil || !reflect.DeepEqual(got, []string{"alpha", "app", "app-db", "zeta"}) {
		t.Fatal(got, err)
	}
	if err := os.Chmod(root+"/state", 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := SnapshotStateServices(c); !errs.Is(err, errs.ValueError) {
		t.Fatal(err)
	}
}

func TestStatePathMustStayInStateRoot(t *testing.T) {
	_, err := statePath(map[string]any{"state_root": "/state"}, "x/../../etc")
	wantKind(t, err, errs.ValueError, "escapes state_root")
	if got, _ := statePath(map[string]any{"state_root": "/"}, "demo"); got != "/.demo.btrfs-snapshots.json" {
		t.Fatal(got)
	}
}

func TestSubvolumeShowParser(t *testing.T) {
	for _, tc := range []struct {
		output string
		ok     bool
		want   subvolume
	}{
		{showOutput(subvolume{ID: 5, UUID: snapshotUUIDValue}), true, subvolume{ID: 5, UUID: snapshotUUIDValue}},
		{"UUID: " + strings.ToUpper(snapshotUUIDValue) + "\nSubvolume ID: 7\nFlags: noatime readonly\n", true,
			subvolume{ID: 7, UUID: snapshotUUIDValue, ReadOnly: true}},
		{"UUID: " + snapshotUUIDValue + "\nSubvolume ID: 7\nFlags: readonlyish\n", true, subvolume{ID: 7, UUID: snapshotUUIDValue}},
		{"UUID: " + snapshotUUIDValue + "\n", false, subvolume{}},
		{"Subvolume ID: 7\n", false, subvolume{}},
		{"UUID: -\nSubvolume ID: 7\n", false, subvolume{}},
		{"UUID: " + snapshotUUIDValue + "\nSubvolume ID: 0\n", false, subvolume{}},
		{"UUID: " + snapshotUUIDValue + "\nSubvolume ID: x\n", false, subvolume{}},
		{"UUID: " + snapshotUUIDValue + "\nParent UUID: zz\nSubvolume ID: 7\n", false, subvolume{}},
	} {
		got, err := parseSubvolumeShow("/p", tc.output)
		if tc.ok != (err == nil) || got != tc.want {
			t.Errorf("%q: %+v %v", tc.output, got, err)
		}
		if err != nil && !errs.Is(err, errs.RuntimeError) {
			t.Errorf("%q: kind %v", tc.output, err)
		}
	}
}
