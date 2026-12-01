package security

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

// A self-contained loader for parity/fixtures/security.json (format in
// parity/README.md). Every case is checked except the RemediableValidation
// Error constructor case, which belongs to package errs (its Go
// constructors cannot build an error without exactly one suggestion).

const securityFixtures = "../../parity/fixtures/security.json"

// generatedMountinfo is where the generator wrote synthetic mountinfo
// files; messages naming it are compared with our temporary path.
const generatedMountinfo = "/srv/parity-fixtures/mountinfo"

type fixtureCase struct {
	ID       string                     `json:"id"`
	Function string                     `json:"function"`
	Input    map[string]json.RawMessage `json:"input"`
	Expected struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Error       string          `json:"error"`
		ErrorType   string          `json:"error_type"`
		Match       string          `json:"match"`
		ErrorPrefix string          `json:"error_prefix"`
	} `json:"expected"`
}

type fixtureRecord struct {
	MountID        int    `json:"mount_id"`
	ParentID       int    `json:"parent_id"`
	Device         string `json:"device"`
	FilesystemRoot string `json:"filesystem_root"`
	MountPoint     string `json:"mount_point"`
	FilesystemType string `json:"filesystem_type"`
	Source         string `json:"source"`
}

func toFixtureRecord(r MountRecord) fixtureRecord {
	return fixtureRecord(r)
}

func fromFixtureRecords(records []fixtureRecord) []MountRecord {
	out := make([]MountRecord, len(records)) // non-nil, also when empty
	for i, r := range records {
		out[i] = MountRecord(r)
	}
	return out
}

func loadFixtureCases(t *testing.T) []fixtureCase {
	t.Helper()
	data, err := os.ReadFile(securityFixtures)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []fixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	return file.Cases
}

func inputString(t *testing.T, c fixtureCase, key string) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(c.Input[key], &s); err != nil {
		t.Fatalf("%s: input %s: %v", c.ID, key, err)
	}
	return s
}

func inputRecords(t *testing.T, c fixtureCase) []MountRecord {
	t.Helper()
	var records []fixtureRecord
	if err := json.Unmarshal(c.Input["records"], &records); err != nil {
		t.Fatalf("%s: records: %v", c.ID, err)
	}
	return fromFixtureRecords(records)
}

func TestSecurityFixtures(t *testing.T) {
	cases := loadFixtureCases(t)
	passed, skipped := 0, 0
	for _, c := range cases {
		ok := t.Run(c.ID, func(t *testing.T) {
			if c.Function == "homelab_backup.security.RemediableValidationError" {
				skipped++
				t.Skip("constructor validation belongs to package errs")
			}
			result, err, replacements := runFixtureCase(t, c)
			checkFixtureOutcome(t, c, result, err, replacements)
		})
		if ok {
			passed++
		}
	}
	t.Logf("security.json: %d of %d cases passed (%d skipped as not applicable)", passed-skipped, len(cases), skipped)
}

// runFixtureCase calls the Go port and returns its result in the
// fixture's JSON shape.
func runFixtureCase(t *testing.T, c fixtureCase) (any, error, *strings.Replacer) {
	replacements := strings.NewReplacer()
	switch strings.TrimPrefix(c.Function, "homelab_backup.security.") {
	case "mount_records":
		var path string
		if _, ok := c.Input["mountinfo"]; ok {
			path = filepath.Join(t.TempDir(), "mountinfo")
			if err := os.WriteFile(path, []byte(inputString(t, c, "mountinfo")), 0o644); err != nil {
				t.Fatal(err)
			}
			replacements = strings.NewReplacer(generatedMountinfo, path)
		} else {
			path = inputString(t, c, "path")
		}
		records, err := MountRecords(path)
		if err != nil {
			return nil, err, replacements
		}
		out := []fixtureRecord{}
		for _, r := range records {
			out = append(out, toFixtureRecord(r))
		}
		return map[string]any{"$tuple": out}, nil, replacements
	case "lexical_absolute":
		t.Setenv("HOME", inputString(t, c, "home"))
		result, err := LexicalAbsolute(inputString(t, c, "path"))
		return result, err, replacements
	case "path_contains":
		result, err := PathContains(inputString(t, c, "root"), inputString(t, c, "path"))
		return result, err, replacements
	case "paths_overlap":
		result, err := PathsOverlap(inputString(t, c, "left"), inputString(t, c, "right"))
		return result, err, replacements
	case "containing_mount":
		record, err := ContainingMount(inputString(t, c, "path"), inputRecords(t, c))
		return toFixtureRecord(record), err, replacements
	case "validate_mount_boundary":
		record, err := ValidateMountBoundary(inputString(t, c, "root"), inputRecords(t, c))
		return toFixtureRecord(record), err, replacements
	case "validate_data_mount_boundary":
		return nil, ValidateDataMountBoundary(inputString(t, c, "path"), inputRecords(t, c)), replacements
	case "_permission_error":
		var args []any
		if err := json.Unmarshal(c.Input["args"], &args); err != nil {
			t.Fatal(err)
		}
		owner, allowed := 0, true
		if len(args) > 3 {
			owner = int(args[3].(float64))
		}
		if len(args) > 4 {
			allowed = args[4].(bool)
		}
		err := permissionError(args[0].(string), args[1].(string), args[2].(string), owner, allowed)
		r := err.(*errs.RemediableValidationError)
		var command any
		if r.SuggestedCommand != nil {
			command = r.SuggestedCommand
		}
		var action any
		if r.SuggestedAction != "" {
			action = r.SuggestedAction
		}
		return map[string]any{
			"message":           r.Error(),
			"suggested_command": command,
			"suggested_action":  action,
			"formatted":         errs.FormatRemediable("ctx", err),
		}, nil, replacements
	}
	t.Fatalf("no Go port for %s", c.Function)
	return nil, nil, nil
}

func checkFixtureOutcome(t *testing.T, c fixtureCase, result any, err error, replacements *strings.Replacer) {
	t.Helper()
	if !c.Expected.OK {
		if err == nil {
			t.Fatalf("expected error %q, got result %v", c.Expected.Error, result)
		}
		want := replacements.Replace(c.Expected.Error)
		switch c.Expected.Match {
		case "exact":
			if err.Error() != want {
				t.Fatalf("error %q, want %q", err.Error(), want)
			}
		case "prefix":
			if !strings.HasPrefix(err.Error(), c.Expected.ErrorPrefix) {
				t.Fatalf("error %q, want prefix %q", err.Error(), c.Expected.ErrorPrefix)
			}
		}
		if c.Expected.ErrorType != "" && errs.KindOf(err).Name() != c.Expected.ErrorType {
			t.Errorf("error class %s, Python raised %s", errs.KindOf(err).Name(), c.Expected.ErrorType)
		}
		return
	}
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	gotJSON, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	var got, want any
	if err := json.Unmarshal(gotJSON, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(c.Expected.Result, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result %s, want %s", gotJSON, c.Expected.Result)
	}
}
