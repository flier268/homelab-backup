package restore

import (
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
)

// validateInventoryData parses a raw inventory as LoadRestoreInventory
// does and validates it against m.
func validateInventoryData(m map[string]any, data map[string]any) error {
	inv, err := inventory.FromSnapshotData(data)
	if err != nil {
		return err
	}
	_, err = ValidateRestoreInventory(m, inv)
	return err
}

func emptyCompose() map[string]any {
	return map[string]any{"project_name": "demo", "services": []any{},
		"compose_files": []any{"compose.yaml"}, "volumes": []any{}}
}

// Ports tests/test_restore_inventory.py test_service_relative_directory_is_validated.
func TestServiceRelativeDirectoryIsValidated(t *testing.T) {
	m := testManifest(t, t.TempDir())
	data := map[string]any{"version": 1, "service": "demo",
		"service_relative_directory": "Minecraft/Advent Plus",
		"paths":                      []any{}, "volumes": []any{}, "compose": emptyCompose()}
	if err := validateInventoryData(m, data); err != nil {
		t.Fatal(err)
	}
	for _, unsafe := range []any{nil, "/outside", "../outside", "Minecraft//Server", "Minecraft/two  spaces"} {
		data["service_relative_directory"] = unsafe
		if err := validateInventoryData(m, data); !errs.Is(err, errs.ValueError) {
			t.Errorf("%v: got %v, want a ValueError", unsafe, err)
		}
	}
}

// Ports tests/test_restore_inventory.py test_capture_and_consistency_metadata_are_validated.
// Python reports the invalid capture method as a RuntimeError from
// validate_restore_inventory; Go rejects it when the inventory is parsed.
// Either way the restore is refused before anything is touched.
func TestCaptureAndConsistencyMetadataAreValidated(t *testing.T) {
	m := testManifest(t, t.TempDir())
	m["consistency"] = map[string]any{"mode": "snapshot"}
	m["sources"] = map[string]any{"paths": []any{map[string]any{"id": "data", "path": "data"}}, "volumes": []any{}}
	path := map[string]any{"id": "data", "path": "data", "type": "directory", "present": true,
		"capture_method": "btrfs-snapshot", "writers": []any{"container"}}
	data := map[string]any{"version": 1, "service": "demo",
		"paths": []any{path}, "volumes": []any{}, "compose": emptyCompose(),
		"consistency": map[string]any{"mode": "snapshot", "guarantee": "btrfs-snapshot",
			"optional_action_failures": []any{map[string]any{"phase": "finally", "name": "resume", "result": "failed"}},
			"writers":                  []any{"container"}}}
	if err := validateInventoryData(m, data); err != nil {
		t.Fatal(err)
	}
	path["capture_method"] = "unknown"
	if err := validateInventoryData(m, data); err == nil {
		t.Fatal("an unknown capture method was accepted")
	}
}
