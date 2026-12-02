package restore

// Ports the file-based cases of tests/test_restore_inventory.py; the pure
// validation cases are covered by the inventory fixtures.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/flier268/homelab-backup/internal/inventory"
)

func TestInventorySymlinkIsRejectedWithoutReadingReferent(t *testing.T) {
	root := t.TempDir()
	restored := filepath.Join(root, "restore")
	mkdirs(t, filepath.Join(restored, "_meta"))
	outside := filepath.Join(root, "outside.json")
	writeFile(t, outside, `{"version": 1}`)
	if err := os.Symlink(outside, filepath.Join(restored, "_meta", "inventory.json")); err != nil {
		t.Fatal(err)
	}
	_, err := LoadRestoreInventory(restored, "")
	wantRuntime(t, err, "regular file")
}

func TestPresentOptionalPathRequiresItsStagedArtifact(t *testing.T) {
	root := t.TempDir()
	m := testManifest(t, root)
	m["sources"] = map[string]any{"paths": []any{map[string]any{"id": "optional", "path": "optional", "required": false}}, "volumes": []any{}}
	inv := pathInventory(inventory.InventoryPathModel{ID: "optional", Path: "optional", Type: "file", Present: true})
	wantRuntime(t, ValidateRestoreSources(m, filepath.Join(root, "restore"), inv), "artifact is missing")
}

func volumeInventory(t *testing.T, root string, volume map[string]any) *Inventory {
	restored := filepath.Join(root, "restore")
	identity := map[string]any{"id": volume["id"], "logical_name": volume["compose_volume"], "actual_name": volume["actual_name"]}
	writeRestoreInventory(t, restored, map[string]any{"version": 1, "service": "demo", "paths": []any{}, "volumes": []any{volume},
		"compose": map[string]any{"project_name": "demo", "services": []any{}, "compose_files": []any{"compose.yaml"}, "volumes": []any{identity}}})
	inv, err := LoadRestoreInventory(restored, "")
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func TestVolumeInventoryAuthorization(t *testing.T) {
	cases := []struct {
		name    string
		source  map[string]any
		volume  map[string]any
		pattern string
	}{
		{"required-absent", map[string]any{"id": "db", "name": "demo_db", "required": true},
			map[string]any{"id": "db", "name": "demo_db", "actual_name": "demo_db", "present": false}, "required volume.*absent"},
		{"named-redirect", map[string]any{"id": "db", "name": "demo_db"},
			map[string]any{"id": "db", "name": "demo_db", "actual_name": "attacker_selected", "present": true}, "volume target differs"},
		{"named-pins-compose", map[string]any{"id": "db", "name": "reviewed_db"},
			map[string]any{"id": "db", "compose_volume": "db", "actual_name": "reviewed_db", "present": true}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			m := testManifest(t, root)
			m["sources"] = map[string]any{"paths": []any{}, "volumes": []any{tc.source}}
			inv := volumeInventory(t, root, tc.volume)
			got, err := ValidateRestoreInventory(m, inv)
			if tc.pattern == "" {
				if err != nil || got != inv {
					t.Fatalf("got %p, %v", got, err)
				}
				return
			}
			wantRuntime(t, err, tc.pattern)
		})
	}
}
