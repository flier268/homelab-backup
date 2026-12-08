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
// parity/fixtures/generate.py), checked for outcome only: accept or reject, and the
// returned value. Not applicable: the RemediableValidationError
// constructor (package errs, whose constructors cannot build an invalid
// error) and the three command forms of the private _permission_error
// helper, which Go inlines into the file checks (the chown/chmod
// suggestions are tested in TestControlFileSuggestions; owner_uid is never
// passed by a caller).

const securityFixtures = "../../parity/fixtures/security.json"

type fixtureCase struct {
	ID       string                     `json:"id"`
	Function string                     `json:"function"`
	Input    map[string]json.RawMessage `json:"input"`
	Expected struct {
		OK        bool            `json:"ok"`
		Result    json.RawMessage `json:"result"`
		ErrorType string          `json:"error_type"`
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
			if c.Function == "homelab_backup.security.RemediableValidationError" ||
				(c.Function == "homelab_backup.security._permission_error" && c.ID != "permission-error-no-command") {
				skipped++
				t.Skip("not applicable to the Go port")
			}
			result, err := runFixtureCase(t, c)
			checkFixtureOutcome(t, c, result, err)
		})
		if ok {
			passed++
		}
	}
	t.Logf("security.json: %d of %d cases passed (%d skipped as not applicable)", passed-skipped, len(cases), skipped)
}

// runFixtureCase calls the Go port and returns its result in the
// fixture's JSON shape.
func runFixtureCase(t *testing.T, c fixtureCase) (any, error) {
	switch strings.TrimPrefix(c.Function, "homelab_backup.security.") {
	case "mount_records":
		var path string
		if _, ok := c.Input["mountinfo"]; ok {
			path = filepath.Join(t.TempDir(), "mountinfo")
			if err := os.WriteFile(path, []byte(inputString(t, c, "mountinfo")), 0o644); err != nil {
				t.Fatal(err)
			}
		} else {
			path = inputString(t, c, "path")
		}
		records, err := mountRecords(path)
		if err != nil {
			return nil, err
		}
		out := []fixtureRecord{}
		for _, r := range records {
			out = append(out, toFixtureRecord(r))
		}
		return map[string]any{"$tuple": out}, nil
	case "lexical_absolute":
		t.Setenv("HOME", inputString(t, c, "home"))
		result, err := LexicalAbsolute(inputString(t, c, "path"))
		return result, err
	case "path_contains":
		result, err := PathContains(inputString(t, c, "root"), inputString(t, c, "path"))
		return result, err
	case "paths_overlap":
		result, err := PathsOverlap(inputString(t, c, "left"), inputString(t, c, "right"))
		return result, err
	case "containing_mount":
		record, err := containingMount(inputString(t, c, "path"), inputRecords(t, c))
		return toFixtureRecord(record), err
	case "validate_mount_boundary":
		record, err := validateMountBoundary(inputString(t, c, "root"), inputRecords(t, c))
		return toFixtureRecord(record), err
	case "validate_data_mount_boundary":
		return nil, validateDataMountBoundary(inputString(t, c, "path"), inputRecords(t, c))
	case "_permission_error":
		// Only the directory form (a manual-review action) is a helper
		// in Go; the file commands are covered by TestControlFileSuggestions.
		var args []any
		if err := json.Unmarshal(c.Input["args"], &args); err != nil {
			t.Fatal(err)
		}
		r := reviewDirectory(args[0].(string), args[2].(string)).(*errs.RemediableValidationError)
		return map[string]any{"suggested_command": nil, "suggested_action": r.SuggestedAction}, nil
	}
	t.Fatalf("no Go port for %s", c.Function)
	return nil, nil
}

func checkFixtureOutcome(t *testing.T, c fixtureCase, result any, err error) {
	t.Helper()
	if !c.Expected.OK {
		if err == nil {
			t.Fatalf("expected a rejection, got result %v", result)
		}
		// Error kinds stay behaviour: callers branch on them.
		if errs.KindOf(err).Name() != c.Expected.ErrorType {
			t.Errorf("error kind %s, fixture expects %s", errs.KindOf(err).Name(), c.Expected.ErrorType)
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
	if m, ok := want.(map[string]any); ok && c.Function == "homelab_backup.security._permission_error" {
		delete(m, "message")
		delete(m, "formatted")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result %s, want %s", gotJSON, c.Expected.Result)
	}
}
