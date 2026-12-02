package restore

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/types"
)

// fixtureRoot is the directory the restore_plan and load_restore_inventory
// fixtures were recorded under; tests rewrite it to a temporary directory.
const fixtureRoot = "/srv/parity-fixtures"

type fixtureCase struct {
	ID       string         `json:"id"`
	Function string         `json:"function"`
	Input    map[string]any `json:"input"`
	Expected struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	} `json:"expected"`
	Waived []string `json:"waived"`
}

func loadFixtures(t *testing.T, name string) []fixtureCase {
	t.Helper()
	raw, err := os.ReadFile("../../parity/fixtures/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc struct {
		Cases []fixtureCase `json:"cases"`
	}
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc.Cases
}

// detag turns {"$tuple": [...]} into a list; the fixtures use no other tag
// in these areas.
func detag(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = detag(e)
		}
		return out
	case map[string]any:
		if items, ok := x["$tuple"].([]any); ok && len(x) == 1 {
			return detag(items)
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = detag(e)
		}
		return out
	}
	return v
}

// normalize round-trips v through JSON so Go values compare with decoded
// fixture values.
func normalize(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return detag(out)
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func mapList(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, asMap(item))
	}
	return out
}

// fixtureInventory converts a fixture inventory (a dict, as Python also
// accepts) into the model; a conversion failure is a rejection.
func fixtureInventory(v any) (*Inventory, error) { return inventory.FromSnapshotData(v) }

// rewrite replaces the fixture root in every string of v.
func rewrite(v any, root string) any {
	switch x := v.(type) {
	case string:
		return strings.ReplaceAll(x, fixtureRoot, root)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = rewrite(e, root)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = rewrite(e, root)
		}
		return out
	}
	return v
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runInventoryCase(t *testing.T, c fixtureCase) (any, error) {
	in := c.Input
	if model, ok := in["inventory_model"]; ok {
		in["inventory"] = model
	}
	switch strings.TrimPrefix(c.Function, "homelab_backup.restore_inventory.") {
	case "load_restore_inventory":
		root := filepath.Join(t.TempDir(), "restore")
		if text, ok := in["file_text"].(string); ok {
			writeFile(t, filepath.Join(root, "_meta", "inventory.json"), text)
		}
		expected, _ := in["expected_service"].(string)
		return LoadRestoreInventory(root, expected)
	case "restore_inventory_service_directory":
		inv, err := fixtureInventory(in["inventory"])
		if err != nil {
			return nil, err
		}
		return RestoreInventoryServiceDirectory(inv, str(in["service"]))
	case "validate_restore_inventory":
		inv, err := fixtureInventory(in["inventory"])
		if err != nil {
			return nil, err
		}
		return ValidateRestoreInventory(asMap(in["manifest"]), inv)
	case "restored_path_details":
		inv, err := fixtureInventory(in["inventory"])
		if err != nil {
			return nil, err
		}
		kind, staged, target, err := RestoredPathDetails(asMap(in["manifest"]), str(in["root"]), asMap(in["source"]), inv)
		return []any{kind, staged, target}, err
	case "validate_restore_path_separation":
		inv, err := fixtureInventory(in["inventory"])
		if err != nil {
			return nil, err
		}
		return nil, ValidateRestorePathSeparation(asMap(in["manifest"]), str(in["root"]), inv)
	}
	return nil, nil
}

func TestInventoryFixtures(t *testing.T) {
	counts := map[string][2]int{}
	waived := 0
	for _, c := range loadFixtures(t, "inventory") {
		if !strings.HasPrefix(c.Function, "homelab_backup.restore_inventory.") ||
			strings.HasSuffix(c.Function, "._as_inventory_model") {
			continue
		}
		if len(c.Waived) > 0 {
			waived++
			continue
		}
		t.Run(c.ID, func(t *testing.T) {
			result, err := runInventoryCase(t, c)
			checkFixture(t, c, result, err, counts)
		})
	}
	t.Logf("restore_inventory fixtures: %v, waived %d", counts, waived)
}

// checkFixture enforces accept/reject and, on accept, the result.
func checkFixture(t *testing.T, c fixtureCase, result any, err error, counts map[string][2]int) {
	t.Helper()
	n := counts[c.Function]
	n[1]++
	defer func() { counts[c.Function] = n }()
	if (err == nil) != c.Expected.OK {
		t.Fatalf("ok = %v, want %v (err %v)", err == nil, c.Expected.OK, err)
	}
	if c.Expected.OK {
		dec := json.NewDecoder(bytes.NewReader(c.Expected.Result))
		dec.UseNumber()
		var want any
		if err := dec.Decode(&want); err != nil {
			t.Fatal(err)
		}
		if got := normalize(t, result); !reflect.DeepEqual(got, detag(want)) {
			t.Fatalf("result:\n got %#v\nwant %#v", got, detag(want))
		}
	}
	n[0]++
}

// preparePlanCase rebuilds the generator's files-mode tree under a
// temporary directory and runs PrepareRestorePlan with an empty config.
func preparePlanCase(t *testing.T, in map[string]any) (any, error) {
	base := t.TempDir()
	in = asMap(rewrite(in, base))
	dataRoot := filepath.Join(base, "data")
	serviceDir := filepath.Join(base, "services", "demo")
	for _, dir := range []string{dataRoot, serviceDir, filepath.Join(base, "restores", "demo")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	text := str(in["manifest_text"])
	if in["local_manifest"] == true {
		writeFile(t, filepath.Join(serviceDir, "backup.yaml"), text)
	}
	for _, name := range in["existing_targets"].([]any) {
		if name == "a" {
			if err := os.Mkdir(filepath.Join(dataRoot, "a"), 0o755); err != nil {
				t.Fatal(err)
			}
		} else {
			writeFile(t, filepath.Join(dataRoot, str(name)), "old\n")
		}
	}
	root := str(in["root"])
	raw, err := json.Marshal(in["inventory"])
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "_meta", "inventory.json"), string(raw))
	writeFile(t, filepath.Join(root, "_meta", "backup.yaml"), text)
	for _, name := range in["artifacts"].([]any) {
		if name == "a" {
			if err := os.MkdirAll(filepath.Join(root, "paths", "a"), 0o755); err != nil {
				t.Fatal(err)
			}
		} else {
			writeFile(t, filepath.Join(root, "paths", "b", "b"), "new\n")
		}
	}
	value, err := config.ParseYAML(text)
	if err != nil {
		t.Fatal(err)
	}
	m := asMap(value)
	m["_path"] = filepath.Join(serviceDir, "backup.yaml")
	m["_dir"] = serviceDir
	m["_relative_dir"] = "demo"
	plan, err := PrepareRestorePlan(types.GlobalConfig{}, m, root)
	if err != nil {
		return nil, err
	}
	volumes := []any{}
	for _, v := range plan.Volumes {
		volumes = append(volumes, v)
	}
	return map[string]any{
		"mode": plan.Mode, "volumes": volumes, "deferred_sources": nonNil(plan.DeferredSources),
		"project_name": plan.ProjectName, "running_services": nonNil(plan.RunningServices),
	}, nil
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func runPlanCase(t *testing.T, c fixtureCase) (any, error) {
	in := c.Input
	m := asMap(in["manifest"])
	switch strings.TrimPrefix(c.Function, "homelab_backup.restore_plan.") {
	case "restore_authorization_projection":
		return RestoreAuthorizationProjection(m), nil
	case "restore_filter_projection":
		return RestoreFilterProjection(m), nil
	case "deferred_compose_sources":
		return DeferredComposeSources(m)
	case "compose_authorization_projection":
		identityInput, ok := in["identity"]
		if !ok {
			identityInput = in["identity_model"]
		}
		raw, err := json.Marshal(identityInput)
		if err != nil {
			t.Fatal(err)
		}
		var identity inventory.ComposeIdentityModel
		if err := json.Unmarshal(raw, &identity); err != nil {
			t.Fatal(err)
		}
		return composeProjection(&identity), nil
	case "inventory_volumes":
		inv := &Inventory{}
		for _, item := range mapList(in["inventory_volumes"]) {
			inv.Volumes = append(inv.Volumes, inventory.InventoryVolumeModel{
				ID: str(item["id"]), ActualName: str(item["actual_name"]), Present: item["present"] == true})
		}
		volumes, err := inventoryVolumes(m, inv)
		out := []any{}
		for _, v := range volumes {
			out = append(out, []any{v.Source, v.Name, v.Present})
		}
		return out, err
	case "prepare_restore_plan":
		return preparePlanCase(t, in)
	}
	t.Fatalf("unknown function %s", c.Function)
	return nil, nil
}

func TestRestorePlanFixtures(t *testing.T) {
	counts := map[string][2]int{}
	waived := 0
	for _, c := range loadFixtures(t, "restore_plan") {
		if c.Function == "n/a" {
			continue
		}
		if len(c.Waived) > 0 {
			waived++
			continue
		}
		t.Run(c.ID, func(t *testing.T) {
			result, err := runPlanCase(t, c)
			checkFixture(t, c, result, err, counts)
		})
	}
	t.Logf("restore_plan fixtures: %v, waived %d", counts, waived)
}
