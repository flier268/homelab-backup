package inventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

// Self-contained loader for parity/fixtures/inventory.json (format in
// parity/README.md).
type fixtureFile struct {
	Cases []fixtureCase `json:"cases"`
}

type fixtureCase struct {
	ID       string          `json:"id"`
	Function string          `json:"function"`
	Input    json.RawMessage `json:"input"`
	Expected struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorType   string          `json:"error_type"`
		Error       string          `json:"error"`
		Match       string          `json:"match"`
		ErrorPrefix string          `json:"error_prefix"`
	} `json:"expected"`
}

func loadFixture(t *testing.T) []fixtureCase {
	t.Helper()
	raw, err := os.ReadFile("../../parity/fixtures/inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var file fixtureFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	return file.Cases
}

const (
	modelFunction   = "homelab_backup.inventory_models.RestoreInventoryModel.from_snapshot_data+to_snapshot_dict"
	asModelFunction = "homelab_backup.restore_inventory._as_inventory_model"
)

// Functions of restore_inventory.py: ported with that module in a later phase.
var skippedFunctions = map[string]bool{
	"homelab_backup.restore_inventory.validate_restore_inventory":          true,
	"homelab_backup.restore_inventory.restore_inventory_service_directory": true,
	"homelab_backup.restore_inventory.load_restore_inventory":              true,
	"homelab_backup.restore_inventory.restored_path_details":               true,
	"homelab_backup.restore_inventory.validate_restore_path_separation":    true,
}

// modelError is a test-only copy of restore_inventory._model_error, to check
// that the Details this package reports drive the same operator message.
func modelError(err *ValidationError) string {
	first := err.Details[0]
	location := first.Loc
	message := first.Msg
	has := func(item string) bool { return slices.Contains(location, any(item)) }
	switch {
	case has("capture_method"):
		return "restore inventory capture method is invalid"
	case has("ancestors"):
		return "restore inventory ancestor is invalid"
	case len(location) == 1 && location[0] == "version":
		return "restore inventory version must be 1"
	case len(location) > 0 && location[0] == "consistency":
		return "restore inventory consistency metadata is invalid: " + message
	case len(location) > 0 && (location[0] == "paths" || location[0] == "volumes"):
		return fmt.Sprintf("restore inventory %s are invalid: %s", location[0], message)
	}
	return "restore inventory is invalid: " + message
}

// asInventoryModel is a test-only copy of restore_inventory._as_inventory_model.
func asInventoryModel(data any) (*RestoreInventoryModel, error) {
	model, err := FromSnapshotData(data)
	if err != nil {
		var verr *ValidationError
		if errors.As(err, &verr) {
			return nil, errs.New(errs.RuntimeError, modelError(verr))
		}
		return nil, errs.Runtime("restore inventory is invalid: %s", err)
	}
	return model, nil
}

func decodeLoose(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func compact(t *testing.T, raw []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestFixtureInventory(t *testing.T) {
	type tally struct{ pass, total int }
	counts := map[string]*tally{}
	skipped := map[string]int{}
	exactFull := 0
	for _, c := range loadFixture(t) {
		if skippedFunctions[c.Function] {
			skipped[c.Function]++
			continue
		}
		if c.Function != modelFunction && c.Function != asModelFunction {
			t.Errorf("%s: unknown function %s; port it or add it to the skip list", c.ID, c.Function)
			continue
		}
		entry := counts[c.Function]
		if entry == nil {
			entry = &tally{}
			counts[c.Function] = entry
		}
		entry.total++
		before := t.Failed()
		t.Run(c.ID, func(t *testing.T) {
			var input struct {
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(c.Input, &input); err != nil {
				t.Fatal(err)
			}
			// Both entry points: key-order-preserving JSON and a loose
			// decoded tree (what Go callers pass to FromSnapshotData).
			run := func(label string, parse func() (*RestoreInventoryModel, error)) {
				model, err := parse()
				checkOutcome(t, label, c, model, err, &exactFull)
			}
			run("ValidateJSON", func() (*RestoreInventoryModel, error) {
				m, err := ValidateJSON(input.Data)
				if c.Function == asModelFunction && err != nil {
					var verr *ValidationError
					if errors.As(err, &verr) {
						return nil, errs.New(errs.RuntimeError, modelError(verr))
					}
				}
				return m, err
			})
			run("FromSnapshotData", func() (*RestoreInventoryModel, error) {
				if c.Function == asModelFunction {
					return asInventoryModel(decodeLoose(t, input.Data))
				}
				return FromSnapshotData(decodeLoose(t, input.Data))
			})
		})
		if t.Failed() == before {
			entry.pass++
		}
	}
	for function, entry := range counts {
		t.Logf("%s: %d/%d passed", function, entry.pass, entry.total)
	}
	for function, n := range skipped {
		t.Logf("skipped %d case(s) of %s (restore_inventory.py, later phase)", n, function)
	}
	t.Logf("restore cases whose full message equals Python's: %d", exactFull)
}

func checkOutcome(t *testing.T, label string, c fixtureCase, model *RestoreInventoryModel, err error, exactFull *int) {
	t.Helper()
	if c.Expected.OK {
		if err != nil {
			t.Errorf("%s: unexpected error: %v", label, err)
			return
		}
		raw, merr := json.Marshal(model)
		if merr != nil {
			t.Fatal(merr)
		}
		if got, want := compact(t, raw), compact(t, c.Expected.Result); got != want {
			t.Errorf("%s: snapshot dict differs\n got: %s\nwant: %s", label, got, want)
		}
		return
	}
	if err == nil {
		t.Errorf("%s: accepted, want rejection", label)
		return
	}
	if c.Function == modelFunction {
		var verr *ValidationError
		if !errors.As(err, &verr) || !errs.Is(err, errs.ValueError) {
			t.Errorf("%s: want ValidationError (a ValueError), got %T %v", label, err, err)
		}
		return // outcome only
	}
	if !errs.Is(err, errs.RuntimeError) {
		t.Errorf("%s: want RuntimeError, got %v", label, errs.KindOf(err).Name())
	}
	switch c.Expected.Match {
	case "exact":
		if err.Error() != c.Expected.Error {
			t.Errorf("%s: message\n got: %q\nwant: %q", label, err.Error(), c.Expected.Error)
		}
	case "prefix":
		if !strings.HasPrefix(err.Error(), c.Expected.ErrorPrefix) {
			t.Errorf("%s: message %q lacks prefix %q", label, err.Error(), c.Expected.ErrorPrefix)
		}
		if err.Error() == c.Expected.Error {
			*exactFull++
		}
	}
}

// Ports tests/test_restore_inventory.py::test_inventory_model_round_trips_current_snapshot_shape.
func TestInventoryModelRoundTripsCurrentSnapshotShape(t *testing.T) {
	data := map[string]any{
		"version":                    1,
		"service":                    "demo",
		"service_directory":          "/srv/stacks/demo",
		"service_relative_directory": "demo",
		"paths": []any{map[string]any{
			"id": "data", "path": "data", "type": "directory",
			"present": true, "capture_method": "quiesced-copy",
		}},
		"volumes": []any{},
		"compose": map[string]any{
			"project_name": "demo", "compose_files": []any{"compose.yaml"},
			"services": []any{}, "volumes": []any{},
		},
		"consistency": map[string]any{
			"mode": "external", "guarantee": "quiesced-copy",
			"optional_action_failures": []any{}, "writers": []any{},
		},
	}
	model, err := FromSnapshotData(data)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(model)
	want, _ := json.Marshal(data) // map keys sorted; compare as trees
	var gotTree, wantTree any
	_ = json.Unmarshal(got, &gotTree)
	_ = json.Unmarshal(want, &wantTree)
	if !reflect.DeepEqual(gotTree, wantTree) {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	again, err := FromSnapshotData(model)
	if err != nil || again != model {
		t.Fatalf("an existing model must pass through: %v", err)
	}
}

// Ports test_inventory_model_rejects_unknown_fields_and_coercion.
func TestInventoryModelRejectsUnknownFieldsAndCoercion(t *testing.T) {
	for name, update := range map[string]map[string]any{
		"unknown": {"unknown": true},
		"string":  {"version": "1"},
		"bool":    {"version": true},
		"float":   {"version": 1.0},
	} {
		base := map[string]any{
			"version": 1, "service": "demo", "paths": []any{}, "volumes": []any{},
			"compose": map[string]any{
				"project_name": "demo", "compose_files": []any{"compose.yaml"},
				"services": []any{}, "volumes": []any{},
			},
		}
		for k, v := range update {
			base[k] = v
		}
		if _, err := FromSnapshotData(base); err == nil || !errs.Is(err, errs.ValueError) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// Ports tests/test_files_mode.py (files inventory: no compose, no volumes).
func TestFilesInventoryHasNoComposeOrVolumes(t *testing.T) {
	model, err := FromSnapshotData(map[string]any{
		"version": 1, "service": "demo", "paths": []any{}, "volumes": []any{},
		"consistency": map[string]any{
			"mode": "files", "guarantee": "best-effort",
			"optional_action_failures": []any{}, "writers": []any{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if model.Compose != nil || len(model.Volumes) != 0 || model.Volumes == nil {
		t.Fatalf("compose=%v volumes=%#v", model.Compose, model.Volumes)
	}
}

// Ports tests/test_skip_if_not_running.py: the optional action failure value
// stays inside the schema older releases can read.
func TestOptionalActionFailureSchema(t *testing.T) {
	for _, phase := range actionPhases {
		for _, result := range actionResults {
			_, err := FromSnapshotData(map[string]any{
				"version": 1, "service": "demo", "paths": []any{}, "volumes": []any{},
				"consistency": map[string]any{
					"mode": "stop", "guarantee": "best-effort", "writers": []any{},
					"optional_action_failures": []any{map[string]any{
						"phase": phase, "name": "dump", "result": result,
					}},
				},
			})
			if err != nil {
				t.Errorf("%s/%s: %v", phase, result, err)
			}
		}
	}
}

// Cases below were run against pydantic 2.13.4 (the pinned version) and the
// expected first error recorded; they cover what the fixture file does not.
func TestFirstErrorMatchesPydantic(t *testing.T) {
	const head = `{"version":1,"service":"d","paths":[%s],"volumes":[%s]}`
	pathWith := func(extra string) string {
		return `{"id":"a","path":"p","present":false` + extra + `}`
	}
	ancestor := func(body string) string {
		return pathWith(`,"ancestors":[` + body + `]`)
	}
	cases := []struct {
		name    string
		payload string
		loc     string
		typ     string
		msg     string
	}{
		{"top-list", `[]`, "", "model_type", "Input should be an object"},
		{"top-null", `null`, "", "model_type", "Input should be an object"},
		{"top-string", `"x"`, "", "model_type", "Input should be an object"},
		{"version-1.0", `{"version":1.0,"service":"d","paths":[],"volumes":[]}`, "version", "value_error", "Value error, version must be an integer"},
		{"uid-1.0", fmt.Sprintf(head, ancestor(`{"path":"s","uid":1.0,"gid":0,"mode":1}`), ""), "paths.0.ancestors.0.uid", "int_type", "Input should be a valid integer"},
		{"uid-1e2", fmt.Sprintf(head, ancestor(`{"path":"s","uid":1e2,"gid":0,"mode":1}`), ""), "paths.0.ancestors.0.uid", "int_type", "Input should be a valid integer"},
		{"uid-true", fmt.Sprintf(head, ancestor(`{"path":"s","uid":true,"gid":0,"mode":1}`), ""), "paths.0.ancestors.0.uid", "int_type", "Input should be a valid integer"},
		{"uid-null", fmt.Sprintf(head, ancestor(`{"path":"s","uid":null,"gid":0,"mode":1}`), ""), "paths.0.ancestors.0.uid", "int_type", "Input should be a valid integer"},
		{"paths-null", `{"version":1,"service":"d","paths":null,"volumes":[]}`, "paths", "tuple_type", "Input should be a valid array"},
		{"paths-missing", `{"version":1,"service":"d","volumes":[]}`, "paths", "missing", "Field required"},
		{"service-null", `{"version":1,"service":null,"paths":[],"volumes":[]}`, "service", "string_type", "Input should be a valid string"},
		{"type-int", fmt.Sprintf(head, pathWith(`,"type":5`), ""), "paths.0.type", "literal_error", "Input should be 'file', 'directory' or 'symlink'"},
		{"writers-string", fmt.Sprintf(head, pathWith(`,"writers":"ab"`), ""), "paths.0.writers", "tuple_type", "Input should be a valid array"},
		{"writers-null", fmt.Sprintf(head, pathWith(`,"writers":null`), ""), "paths.0.writers", "tuple_type", "Input should be a valid array"},
		{"writers-int-element", fmt.Sprintf(head, pathWith(`,"writers":[1]`), ""), "paths.0.writers.0", "string_type", "Input should be a valid string"},
		{"consistency-list", `{"version":1,"service":"d","paths":[],"volumes":[],"consistency":[]}`, "consistency", "model_type", "Input should be an object"},
		{"path-element-string", fmt.Sprintf(head, `"x"`, ""), "paths.0", "model_type", "Input should be an object"},
		// Unknown keys come before field errors, wherever they sit in the input.
		{"extra-before-fields", `{"version":2,"service":1,"paths":[],"volumes":[],"extra":1}`, "extra", "extra_forbidden", "Extra inputs are not permitted"},
		{"extra-before-service", `{"version":1,"service":1,"paths":[],"volumes":[],"zz":1}`, "zz", "extra_forbidden", "Extra inputs are not permitted"},
		// A child's after-validator error comes at the child's position.
		{"after-validator-then-later-field", fmt.Sprintf(head, `{"id":"a","path":"p","present":true},{"id":1,"path":"p","present":false}`, ""), "paths.0", "value_error", "Value error, present path entries require a type and absent entries forbid it"},
		// ... and after a top-level field error that precedes it.
		{"field-error-before-child", `{"version":1,"service":1,"paths":[{"id":"a","path":"p","present":true}],"volumes":[]}`, "service", "string_type", "Input should be a valid string"},
		{"empty-object", `{}`, "version", "missing", "Field required"},
		{"duplicate-key-last-wins", `{"version":1,"version":2,"service":"d","paths":[],"volumes":[]}`, "version", "literal_error", "Input should be 1"},
		{"ancestor-dot", fmt.Sprintf(head, ancestor(`{"path":".","uid":0,"gid":0,"mode":1}`), ""), "paths.0.ancestors.0", "value_error", "Value error, ancestor path and ownership must be valid"},
		{"ancestor-mode-negative", fmt.Sprintf(head, ancestor(`{"path":"s","uid":0,"gid":0,"mode":-1}`), ""), "paths.0.ancestors.0", "value_error", "Value error, ancestor mode must be between 0 and 07777"},
		{"chain-duplicate", fmt.Sprintf(head, ancestor(`{"path":"a","uid":0,"gid":0,"mode":1},{"path":"a","uid":0,"gid":0,"mode":1}`), ""), "paths.0", "value_error", "Value error, ancestor entries must form one ordered chain"},
		{"chain-reversed", fmt.Sprintf(head, ancestor(`{"path":"b","uid":0,"gid":0,"mode":1},{"path":"a/b","uid":0,"gid":0,"mode":1}`), ""), "paths.0", "value_error", "Value error, ancestor entries must form one ordered chain"},
		{"chain-skips-level", fmt.Sprintf(head, ancestor(`{"path":"a/b","uid":0,"gid":0,"mode":1},{"path":"a/b/c","uid":0,"gid":0,"mode":1},{"path":"x","uid":0,"gid":0,"mode":1}`), ""), "paths.0", "value_error", "Value error, ancestor entries must form one ordered chain"},
		{"compose-services-unsorted", `{"version":1,"service":"d","paths":[],"volumes":[],"compose":{"project_name":"p","compose_files":[],"services":["b","a"],"volumes":[]}}`, "compose.services", "value_error", "Value error, Compose services must be sorted"},
		{"compose-services-code-point-order", `{"version":1,"service":"d","paths":[],"volumes":[],"compose":{"project_name":"p","compose_files":[],"services":["é","😀","￿"],"volumes":[]}}`, "compose.services", "value_error", "Value error, Compose services must be sorted"},
		{"consistency-optional-failures-required", `{"version":1,"service":"d","paths":[],"volumes":[],"consistency":{"mode":"stop","guarantee":"best-effort","writers":[]}}`, "consistency.optional_action_failures", "missing", "Field required"},
		{"empty-volume-id", `{"version":1,"service":"d","paths":[],"volumes":[{"id":"","actual_name":"a","present":true}]}`, "", "value_error", "Value error, volume source IDs must contain unique non-empty strings"},
		{"compose-two-errors", `{"version":1,"service":"d","paths":[],"volumes":[],"compose":{"project_name":"p","compose_files":[],"services":["b","a"],"volumes":[{"id":1,"actual_name":"x"}]}}`, "compose.services", "value_error", "Value error, Compose services must be sorted"},
		{"compose-volume-ids-then-consistency", `{"version":1,"service":"d","paths":[],"volumes":[],"compose":{"project_name":"p","compose_files":[],"services":[],"volumes":[{"id":"a","actual_name":"x"},{"id":"a","actual_name":"x"}]},"consistency":{"mode":"zz"}}`, "compose", "value_error", "Value error, Compose volume IDs must contain unique non-empty strings"},
		{"path-many-errors-extra-first", fmt.Sprintf(head, `{"id":1,"path":2,"present":3,"type":"x","extra":1}`, ""), "paths.0.extra", "extra_forbidden", "Extra inputs are not permitted"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ValidateJSON([]byte(c.payload))
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("err = %v", err)
			}
			first := verr.Details[0]
			if got := LocString(first.Loc); got != c.loc || first.Type != c.typ || first.Msg != c.msg {
				t.Fatalf("first error = %s %s %q\nwant         %s %s %q", got, first.Type, first.Msg, c.loc, c.typ, c.msg)
			}
		})
	}
}

func TestLooseKeyTypesAndIntegersMatchPydantic(t *testing.T) {
	accepted := []string{
		// to_snapshot_dict keeps these as written (pydantic accepted them).
		`{"version":1,"service":"","paths":[{"id":"x","path":"","present":false}],"volumes":[]}`,
		`{"version":1,"service":"d","paths":[{"id":"a","path":"p","present":false,"ancestors":[{"path":"./a","uid":0,"gid":0,"mode":1},{"path":"a/b/","uid":0,"gid":0,"mode":4095}]}],"volumes":[]}`,
		`{"version":1,"service":"d","paths":[{"id":"a","path":"p","present":false,"ancestors":[{"path":"s","uid":-0,"gid":0,"mode":1}]}],"volumes":[]}`,
		`{"version":1,"service":"d","paths":[],"volumes":[],"compose":null,"consistency":null}`,
		`{"version":1,"service":"d","paths":[],"volumes":[],"compose":{"project_name":"p","compose_files":[""],"services":["B","Z","a","é"],"volumes":[]}}`,
		`{"version":1,"service":"d","paths":[],"volumes":[],"consistency":{"mode":"stop","guarantee":"best-effort","optional_action_failures":[],"writers":["B","a"]}}`,
		`{"version":1,"service":"d","paths":[{"id":"a","path":"p","present":false,"ancestors":[],"writers":[],"capture_method":null}],"volumes":[{"id":"v","actual_name":"a","present":true,"name":null,"compose_volume":null,"writers":[]}]}`,
	}
	for _, payload := range accepted {
		if _, err := ValidateJSON([]byte(payload)); err != nil {
			t.Errorf("rejected %s: %v", payload, err)
		}
	}
	rejected := []string{
		`{"version":1,"service":"d","paths":[],"volumes":[]} x`,
		`{"version":1,"service":"d","paths":[],"volumes":[]`,
		``,
		`{"version":1,"service":"d","paths":[{"id":"a","path":"p","present":false,"ancestors":[{"path":"s","uid":-0.0,"gid":0,"mode":1}]}],"volumes":[]}`,
	}
	for _, payload := range rejected {
		_, err := ValidateJSON([]byte(payload))
		if err == nil {
			t.Errorf("accepted %q", payload)
		}
	}
}

func TestFromSnapshotDataTreatsGoFloatsAsFloats(t *testing.T) {
	// Python: json.dumps(1.0) is "1.0", which strict int fields reject.
	_, err := FromSnapshotData(map[string]any{
		"version": 1, "service": "d", "volumes": []any{},
		"paths": []any{map[string]any{
			"id": "a", "path": "p", "present": false,
			"ancestors": []any{map[string]any{"path": "s", "uid": float64(1), "gid": 0, "mode": 1}},
		}},
	})
	var verr *ValidationError
	if !errors.As(err, &verr) || LocString(verr.Details[0].Loc) != "paths.0.ancestors.0.uid" {
		t.Fatalf("err = %v", err)
	}
	// Typed Go slices work like Python lists.
	if _, err := FromSnapshotData(map[string]any{
		"version": 1, "service": "d", "volumes": []map[string]any{}, "paths": []map[string]any{},
		"compose": map[string]any{"project_name": "p", "compose_files": []string{"c.yaml"}, "services": []string{"a"}, "volumes": []any{}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := FromSnapshotData(map[string]any{"version": 1, "service": make(chan int)}); err == nil || !errs.Is(err, errs.TypeError) {
		t.Fatalf("unserializable: %v", err)
	}
}

func TestHelpers(t *testing.T) {
	model, err := ValidateJSON([]byte(`{"version":1,"service":"d","service_relative_directory":null,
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
	empty, _ := ValidateJSON([]byte(`{"version":1,"service":"d","paths":[],"volumes":[]}`))
	if empty.ServiceRelativeDirectorySet || len(empty.ComposeVolumesByID()) != 0 {
		t.Fatal("defaults")
	}
	ancestor := InventoryAncestorModel{Path: "srv", UID: 1, GID: 2, Mode: 493}
	if !reflect.DeepEqual(ancestor.ModelDump(), map[string]any{"path": "srv", "uid": int64(1), "gid": int64(2), "mode": int64(493)}) {
		t.Fatalf("ancestor dump %v", ancestor.ModelDump())
	}
}

func TestSnapshotJSONBytes(t *testing.T) {
	model, err := ValidateJSON([]byte(`{"version":1,"service":"d<&>é x\\u2028","service_directory":"/s",
		"paths":[{"id":"a","path":"p","present":true,"type":"directory","capture_method":"best-effort","ancestors":[{"path":"srv","uid":0,"gid":0,"mode":493}]}],
		"volumes":[],"consistency":{"mode":"files","guarantee":"best-effort","optional_action_failures":[],"writers":[]}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := model.SnapshotJSON()
	if err != nil {
		t.Fatal(err)
	}
	// json.dumps(data, ensure_ascii=False, indent=2) + "\n"
	want := "{\n" +
		"  \"version\": 1,\n" +
		"  \"service\": \"d<&>é x\\\\u2028\",\n" +
		"  \"service_directory\": \"/s\",\n" +
		"  \"paths\": [\n" +
		"    {\n" +
		"      \"id\": \"a\",\n" +
		"      \"path\": \"p\",\n" +
		"      \"type\": \"directory\",\n" +
		"      \"present\": true,\n" +
		"      \"ancestors\": [\n" +
		"        {\n" +
		"          \"path\": \"srv\",\n" +
		"          \"uid\": 0,\n" +
		"          \"gid\": 0,\n" +
		"          \"mode\": 493\n" +
		"        }\n" +
		"      ],\n" +
		"      \"capture_method\": \"best-effort\"\n" +
		"    }\n" +
		"  ],\n" +
		"  \"volumes\": [],\n" +
		"  \"consistency\": {\n" +
		"    \"mode\": \"files\",\n" +
		"    \"guarantee\": \"best-effort\",\n" +
		"    \"optional_action_failures\": [],\n" +
		"    \"writers\": []\n" +
		"  }\n" +
		"}\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestValidationErrorKind(t *testing.T) {
	_, err := ValidateJSON([]byte(`{}`))
	if !errs.Is(err, errs.ValueError) || errs.KindOf(err).Name() != "ValidationError" {
		t.Fatalf("kind = %v", errs.KindOf(err))
	}
	if !strings.HasPrefix(err.Error(), "4 validation errors for RestoreInventoryModel\nversion\n  Field required") {
		t.Fatalf("text = %q", err.Error())
	}
}
