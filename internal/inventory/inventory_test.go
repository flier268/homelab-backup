package inventory

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

type fixtureCase struct {
	ID       string          `json:"id"`
	Function string          `json:"function"`
	Input    json.RawMessage `json:"input"`
	Expected struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	} `json:"expected"`
}

const (
	modelFunction   = "homelab_backup.inventory_models.RestoreInventoryModel.from_snapshot_data+to_snapshot_dict"
	asModelFunction = "homelab_backup.restore_inventory._as_inventory_model"
)

// Functions of restore inventory authorisation: tested in package restore.
var skippedFunctions = map[string]bool{
	"homelab_backup.restore_inventory.validate_restore_inventory":          true,
	"homelab_backup.restore_inventory.restore_inventory_service_directory": true,
	"homelab_backup.restore_inventory.load_restore_inventory":              true,
	"homelab_backup.restore_inventory.restored_path_details":               true,
	"homelab_backup.restore_inventory.validate_restore_path_separation":    true,
}

func tree(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestFixtureInventory(t *testing.T) {
	raw, err := os.ReadFile("../../parity/fixtures/inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []fixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	passed, total := map[string]int{}, map[string]int{}
	skipped := map[string]int{}
	for _, c := range file.Cases {
		if skippedFunctions[c.Function] {
			skipped[c.Function]++
			continue
		}
		if c.Function != modelFunction && c.Function != asModelFunction {
			t.Errorf("%s: unknown function %s", c.ID, c.Function)
			continue
		}
		total[c.Function]++
		var input struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(c.Input, &input); err != nil {
			t.Fatal(err)
		}
		good := true
		for name, parse := range map[string]func() (*RestoreInventoryModel, error){
			"Parse":            func() (*RestoreInventoryModel, error) { return Parse(input.Data) },
			"FromSnapshotData": func() (*RestoreInventoryModel, error) { return FromSnapshotData(tree(t, input.Data)) },
		} {
			model, err := parse()
			if !c.Expected.OK {
				if err == nil || !errs.Is(err, errs.ValueError) {
					t.Errorf("%s %s: accepted or wrong kind: %v", c.ID, name, err)
					good = false
				}
				continue
			}
			if err != nil {
				t.Errorf("%s %s: %v", c.ID, name, err)
				good = false
				continue
			}
			got, _ := json.Marshal(model)
			if !reflect.DeepEqual(tree(t, got), tree(t, c.Expected.Result)) {
				t.Errorf("%s %s: snapshot dict differs\n got: %s\nwant: %s", c.ID, name, got, c.Expected.Result)
				good = false
			}
		}
		if good {
			passed[c.Function]++
		}
	}
	for function := range total {
		t.Logf("%s: %d/%d passed", function, passed[function], total[function])
	}
	for function, n := range skipped {
		t.Logf("skipped %d case(s) of %s", n, function)
	}
}

// Accept/reject decisions checked against the strict schema (pydantic 2.13.4,
// extra forbidden) that earlier releases used; the fixture file does not
// cover them all.
func TestAcceptRejectMatchesPydantic(t *testing.T) {
	path := func(extra string) string {
		return `{"version":1,"service":"d","volumes":[],"paths":[{"id":"a","path":"p","present":false` + extra + `}]}`
	}
	ancestors := func(items ...string) string {
		var b []string
		for _, p := range items {
			b = append(b, `{"path":"`+p+`","uid":0,"gid":0,"mode":1}`)
		}
		return path(`,"ancestors":[` + strings.Join(b, ",") + `]`)
	}
	const tail = `"service":"d","paths":[],"volumes":[]`
	accept := []string{
		`{"version":1,` + tail + `}`,
		` {"version":1,` + tail + `,"compose":null,"consistency":null,"service_directory":null} `,
		`{"version":1,"service":"","volumes":[],"paths":[{"id":"x","path":"","present":false}]}`,
		path(`,"ancestors":[],"writers":[],"capture_method":null,"type":null`),
		ancestors("./a", "a/b/"),
		ancestors("a", "a/b", "a/b/c"),
		ancestors("a/b", "a/b/c"),
		ancestors("a/./b", "a/b/c"),
		ancestors("a//b"),
		path(`,"ancestors":[{"path":"s","uid":-0,"gid":0,"mode":4095}]`),
		`{"version":1,` + tail + `,"compose":{"project_name":"p","compose_files":[""],"services":["B","Z","a","é"],"volumes":[]}}`,
		`{"version":1,` + tail + `,"consistency":{"mode":"stop","guarantee":"best-effort","optional_action_failures":[],"writers":["B","a"]}}`,
		`{"version":1,"service":"d","paths":[],"volumes":[{"id":"v","actual_name":"a","present":true,"name":null,"compose_volume":null,"writers":[]}]}`,
		`{"version":1,"version":1,` + tail + `}`,
	}
	for _, payload := range accept {
		if _, err := Parse([]byte(payload)); err != nil {
			t.Errorf("rejected %s: %v", payload, err)
		}
	}
	reject := []string{
		``, `[]`, `null`, `"x"`, `{}`,
		`{"version":1,` + tail + `} x`,
		`{"version":1,` + tail,
		`{"version":1.0,` + tail + `}`,
		`{"version":"1",` + tail + `}`,
		`{"version":true,` + tail + `}`,
		`{"version":2,` + tail + `}`,
		`{"version":null,` + tail + `}`,
		`{"version":1,` + tail + `,"extra":1}`,
		`{"version":1,"service":null,"paths":[],"volumes":[]}`,
		`{"version":1,"service":"d","volumes":[]}`,
		`{"version":1,"service":"d","paths":null,"volumes":[]}`,
		`{"version":1,"service":"d","paths":{},"volumes":[]}`,
		`{"version":1,"service":"d","paths":["x"],"volumes":[]}`,
		`{"version":1,` + tail + `,"consistency":[]}`,
		`{"version":1,` + tail + `,"service_directory":5}`,
		path(`,"type":5,"present":true`),
		path(`,"type":"socket","present":true`),
		path(`,"type":"file"`),
		`{"version":1,"service":"d","volumes":[],"paths":[{"id":"a","path":"p","present":true}]}`,
		path(`,"capture_method":"copy"`),
		path(`,"writers":"ab"`),
		path(`,"writers":null`),
		path(`,"writers":[1]`),
		path(`,"writers":["a","a"]`),
		path(`,"writers":[""]`),
		path(`,"ancestors":null`),
		path(`,"extra":1`),
		`{"version":1,"service":"d","volumes":[],"paths":[{"id":5,"path":"p","present":false}]}`,
		`{"version":1,"service":"d","volumes":[],"paths":[{"id":"a","path":"p","present":1}]}`,
		`{"version":1,"service":"d","volumes":[],"paths":[{"id":"a","path":"p"}]}`,
		`{"version":1,"service":"d","volumes":[],"paths":[{"id":"a","present":false}]}`,
		`{"version":1,"service":"d","volumes":[],"paths":[{"id":"a","path":"p","present":false},{"id":"a","path":"q","present":false}]}`,
		`{"version":1,"service":"d","volumes":[],"paths":[{"id":"","path":"p","present":false}]}`,
		`{"version":1,"service":"d","paths":[],"volumes":[{"id":"v","actual_name":"a","present":true},{"id":"v","actual_name":"a","present":true}]}`,
		`{"version":1,"service":"d","paths":[],"volumes":[{"id":"","actual_name":"a","present":true}]}`,
		`{"version":1,"service":"d","paths":[],"volumes":[{"id":"v","present":true}]}`,
		`{"version":1,"service":"d","paths":[],"volumes":[{"id":"v","actual_name":"a"}]}`,
		`{"version":1,"service":"d","paths":[],"volumes":[{"id":"v","actual_name":"a","present":true,"writers":["w","w"]}]}`,
		`{"version":1,"service":"d","paths":[],"volumes":[{"id":"v","actual_name":"a","present":true,"capture_method":"snapshot"}]}`,
		ancestors("/srv"), ancestors("srv/.."), ancestors("."), ancestors(""),
		ancestors("a", "a"), ancestors("a", "b"), ancestors("b", "a/b"), ancestors("a/b", "a/b/c", "x"),
		path(`,"ancestors":[{"path":"s","uid":-1,"gid":0,"mode":1}]`),
		path(`,"ancestors":[{"path":"s","uid":0,"gid":-1,"mode":1}]`),
		path(`,"ancestors":[{"path":"s","uid":0,"gid":0,"mode":4096}]`),
		path(`,"ancestors":[{"path":"s","uid":0,"gid":0,"mode":-1}]`),
		path(`,"ancestors":[{"path":"s","uid":1.0,"gid":0,"mode":1}]`),
		path(`,"ancestors":[{"path":"s","uid":1e2,"gid":0,"mode":1}]`),
		path(`,"ancestors":[{"path":"s","uid":true,"gid":0,"mode":1}]`),
		path(`,"ancestors":[{"path":"s","uid":null,"gid":0,"mode":1}]`),
		path(`,"ancestors":[{"path":"s","uid":"1","gid":0,"mode":1}]`),
		path(`,"ancestors":[{"path":"s","uid":-0.0,"gid":0,"mode":1}]`),
		path(`,"ancestors":[{"path":"s","uid":0,"gid":0}]`),
		`{"version":1,` + tail + `,"compose":{"project_name":"p","compose_files":[],"services":["b","a"],"volumes":[]}}`,
		`{"version":1,` + tail + `,"compose":{"project_name":"p","compose_files":[],"services":["a","a"],"volumes":[]}}`,
		`{"version":1,` + tail + `,"compose":{"project_name":"p","compose_files":[],"services":["é","😀","￿"],"volumes":[]}}`,
		`{"version":1,` + tail + `,"compose":{"project_name":"p","services":[],"volumes":[]}}`,
		`{"version":1,` + tail + `,"compose":{"project_name":"p","compose_files":{},"services":[],"volumes":[]}}`,
		`{"version":1,` + tail + `,"compose":{"project_name":"p","compose_files":[],"services":[],"volumes":[{"id":"a","actual_name":"x"},{"id":"a","actual_name":"x"}]}}`,
		`{"version":1,` + tail + `,"compose":{"project_name":"p","compose_files":[],"services":[],"volumes":[{"id":1,"actual_name":"x"}]}}`,
		`{"version":1,` + tail + `,"consistency":{"mode":"stop","guarantee":"best-effort","writers":[]}}`,
		`{"version":1,` + tail + `,"consistency":{"mode":"none","guarantee":"best-effort","optional_action_failures":[],"writers":[]}}`,
		`{"version":1,` + tail + `,"consistency":{"mode":"stop","guarantee":"best-effort","optional_action_failures":[],"writers":["b","a"]}}`,
		`{"version":1,` + tail + `,"consistency":{"mode":"stop","guarantee":"best-effort","optional_action_failures":[{"phase":"during","name":"x","result":"failed"}],"writers":[]}}`,
		`{"version":1,` + tail + `,"consistency":{"mode":"stop","guarantee":"best-effort","optional_action_failures":[{"phase":"before","name":"","result":"failed"}],"writers":[]}}`,
		`{"version":1,` + tail + `,"consistency":{"mode":"stop","guarantee":"best-effort","optional_action_failures":[{"phase":"before","name":"x","result":"skipped"}],"writers":[]}}`,
	}
	for _, payload := range reject {
		if _, err := Parse([]byte(payload)); err == nil {
			t.Errorf("accepted %s", payload)
		} else if !errs.Is(err, errs.ValueError) {
			t.Errorf("kind of %v", err)
		}
	}
}

func TestFromSnapshotData(t *testing.T) {
	good := map[string]any{
		"version": 1, "service": "demo", "paths": []any{}, "volumes": []map[string]any{},
		"compose": map[string]any{
			"project_name": "demo", "compose_files": []string{"compose.yaml"},
			"services": []string{}, "volumes": []any{},
		},
	}
	model, err := FromSnapshotData(good)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := FromSnapshotData(model); err != nil || again != model {
		t.Fatalf("an existing model must pass through: %v", err)
	}
	for _, update := range []map[string]any{
		{"unknown": true}, {"version": "1"}, {"version": true}, {"version": 1.5},
	} {
		bad := map[string]any{}
		for k, v := range good {
			bad[k] = v
		}
		for k, v := range update {
			bad[k] = v
		}
		if _, err := FromSnapshotData(bad); err == nil {
			t.Errorf("accepted %v", update)
		}
	}
}

func TestHelpers(t *testing.T) {
	model, err := Parse([]byte(`{"version":1,"service":"d","service_relative_directory":null,
		"paths":[{"id":"p1","path":"x","present":true,"type":"file"}],
		"volumes":[{"id":"v1","actual_name":"a","present":true,"compose_volume":"c"}],
		"compose":{"project_name":"p","compose_files":["c.yaml"],"services":["a"],"volumes":[{"id":"v1","actual_name":"a"},{"id":"v2","logical_name":"l","actual_name":"b"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !model.ServiceRelativeDirectorySet || model.ServiceRelativeDirectory != nil {
		t.Fatal("explicit null must count as set")
	}
	if model.PathsByID()["p1"].Type != "file" || model.VolumesByID()["v1"].ActualName != "a" {
		t.Fatal("by-id lookups")
	}
	if got := model.ComposeVolumesByID(); len(got) != 2 || *got["v2"].LogicalName != "l" {
		t.Fatalf("compose volumes: %v", got)
	}
	want := map[string]any{
		"project_name":  "p",
		"compose_files": []any{"c.yaml"},
		"services":      []any{"a"},
		"volumes": []any{
			map[string]any{"id": "v1", "logical_name": nil, "actual_name": "a"},
			map[string]any{"id": "v2", "logical_name": "l", "actual_name": "b"},
		},
	}
	if !reflect.DeepEqual(model.Compose.ModelDump(), want) {
		t.Fatalf("ModelDump = %#v", model.Compose.ModelDump())
	}
	empty, _ := Parse([]byte(`{"version":1,"service":"d","paths":[],"volumes":[]}`))
	if empty.ServiceRelativeDirectorySet || len(empty.ComposeVolumesByID()) != 0 {
		t.Fatal("defaults")
	}
	ancestor := InventoryAncestorModel{Path: "srv", UID: 1, GID: 2, Mode: 493}
	if !reflect.DeepEqual(ancestor.ModelDump(), map[string]any{"path": "srv", "uid": int64(1), "gid": int64(2), "mode": int64(493)}) {
		t.Fatalf("ancestor dump %v", ancestor.ModelDump())
	}
}

// A document Go writes must load in earlier releases: defaults omitted,
// required lists written as [] (never null), the same key names.
func TestMarshalOmitsDefaults(t *testing.T) {
	model, err := Parse([]byte(`{"version":1,"service":"d","service_directory":"/s",
		"paths":[{"id":"a","path":"p","present":false,"ancestors":[],"writers":[],"capture_method":null}],
		"volumes":[{"id":"v","name":null,"actual_name":"a","present":true}],
		"consistency":{"mode":"files","guarantee":"best-effort","optional_action_failures":[],"writers":[]}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(model)
	want := `{"version":1,"service":"d","service_directory":"/s","paths":[{"id":"a","path":"p","present":false}],` +
		`"volumes":[{"id":"v","actual_name":"a","present":true}],` +
		`"consistency":{"mode":"files","guarantee":"best-effort","optional_action_failures":[],"writers":[]}}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
