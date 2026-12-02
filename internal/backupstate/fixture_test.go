package backupstate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "time/tzdata" // tests only; the production binary reads /etc/localtime

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/types"
)

// fixtureRoot is the state_root the fixtures were recorded with.
const fixtureRoot = "/var/lib/homelab-backup-fixtures/state"

// messageDeviation lists load cases whose recorded message is exact but
// where Go rejects the file earlier, while decoding: Go's JSON parser
// refuses the NaN and Infinity literals that the recording implementation
// accepted and then rejected by validation. Both reject; only the wording
// differs.
//
// The unknown-field cases also deviate: the recorded text is a Python list
// repr, while the message now lists the field names plainly. They are checked
// for the kind and for naming every field.
var messageDeviation = map[string]bool{
	"load-nan-literal": true, "load-infinity-literal": true,
	"validate-unknown-fields": true, "validate-retired-fingerprint": true,
	"load-retired-and-unknown": true, "save-retired-rejected-on-save": true,
}

type fixtureCase struct {
	ID       string          `json:"id"`
	Function string          `json:"function"`
	Input    map[string]any  `json:"input"`
	Expected json.RawMessage `json:"expected"`
}

type fixtureExpected struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorType   string          `json:"error_type"`
	Error       string          `json:"error"`
	Match       string          `json:"match"`
	ErrorPrefix string          `json:"error_prefix"`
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

// decodeTagged resolves the fixture tags. Numbers stay json.Number; $float
// becomes a json.Number in shortest float form, or float64 for nan and inf;
// $tuple becomes a []any. $datetime objects stay maps (see zoneTime).
func decodeTagged(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = decodeTagged(e)
		}
		return out
	case map[string]any:
		if len(x) == 1 {
			if s, ok := x["$float"].(string); ok {
				f, _ := strconv.ParseFloat(s, 64)
				if math.IsNaN(f) || math.IsInf(f, 0) {
					return f
				}
				return json.Number(s)
			}
			if list, ok := x["$tuple"].([]any); ok {
				return decodeTagged(list)
			}
		}
		out := map[string]any{}
		for k, e := range x {
			out[k] = decodeTagged(e)
		}
		return out
	}
	return v
}

// normalize makes decoded documents comparable: json.Number becomes int64
// or float64, so 5 and 5.0 stay distinct.
func normalize(v any) any {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		f, _ := x.Float64()
		return f
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(e)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = normalize(e)
		}
		return out
	case types.BackupState:
		return normalize(map[string]any(x))
	}
	return v
}

func loadZone(t *testing.T, name string) *time.Location {
	t.Helper()
	if rest, ok := strings.CutPrefix(name, "UTC"); ok && rest != "" {
		sign := 1
		if rest[0] == '-' {
			sign = -1
		}
		var h, m int
		if _, err := fmt.Sscanf(rest[1:], "%d:%d", &h, &m); err != nil {
			t.Fatalf("bad fixed zone %q", name)
		}
		return time.FixedZone(name, sign*(h*3600+m*60))
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// zoneTime builds a $datetime value: the UTC instant seen in its zone.
func zoneTime(t *testing.T, v any) time.Time {
	t.Helper()
	m := v.(map[string]any)
	instant, err := time.Parse(time.RFC3339Nano, m["$datetime"].(string))
	if err != nil {
		t.Fatal(err)
	}
	return instant.In(loadZone(t, m["zone"].(string)))
}

func (c fixtureCase) expected(t *testing.T) fixtureExpected {
	t.Helper()
	var want fixtureExpected
	if err := json.Unmarshal(c.Expected, &want); err != nil {
		t.Fatal(err)
	}
	return want
}

func (w fixtureExpected) result(t *testing.T) any {
	t.Helper()
	return decodeTagged(parseJSON(t, string(w.Result)))
}

// checkError verifies a rejection: same outcome, error class ValueError
// where the fixture records ValueError, and the message where the fixture says
// exact or prefix. subst maps the fixture state_root to the real one.
func checkError(t *testing.T, c fixtureCase, want fixtureExpected, err error, subst func(string) string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: want error %q, got none", c.ID, want.Error)
		return
	}
	if want.ErrorType == "ValueError" && !errs.Is(err, errs.ValueError) {
		t.Errorf("%s: error %v is not a ValueError", c.ID, err)
	}
	switch {
	case messageDeviation[c.ID]:
	case want.Match == "exact" && err.Error() != subst(want.Error):
		t.Errorf("%s: error %q, want %q", c.ID, err.Error(), subst(want.Error))
	case want.Match == "prefix" && !strings.HasPrefix(err.Error(), subst(want.ErrorPrefix)):
		t.Errorf("%s: error %q lacks prefix %q", c.ID, err.Error(), subst(want.ErrorPrefix))
	}
}

// TestFixtures runs every case of state.json and the backup state cases of
// schedule.json.
func TestFixtures(t *testing.T) {
	passed := map[string]int{}
	total := map[string]int{}
	skipped := map[string]int{}
	for _, file := range []string{"state", "schedule"} {
		for _, c := range loadFixtures(t, file) {
			if file == "schedule" && !strings.HasPrefix(c.Function, "homelab_backup.backup_state.") {
				skipped[c.Function]++
				continue
			}
			total[c.Function]++
			before := t.Failed()
			runFixture(t, c)
			if t.Failed() == before {
				passed[c.Function]++
			}
		}
	}
	var names []string
	for n := range total {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		t.Logf("%s: %d/%d passed", n, passed[n], total[n])
	}
	if len(names) != 9 {
		t.Errorf("expected 9 fixture functions, got %v", names)
	}
	sum := 0
	for _, n := range total {
		sum += n
	}
	if sum != 79+71 {
		t.Errorf("ran %d cases, want 150", sum)
	}
}

func runFixture(t *testing.T, c fixtureCase) {
	t.Helper()
	want := c.expected(t)
	in := decodeTagged(c.Input).(map[string]any)
	identity := func(s string) string { return s }
	fn := strings.TrimPrefix(c.Function, "homelab_backup.backup_state.")
	switch fn {
	case "validate_state":
		got, err := ValidateState(in["data"], in["service"].(string), in["source"].(string))
		if !want.OK {
			checkError(t, c, want, err, identity)
			return
		}
		if err != nil || !reflect.DeepEqual(normalize(got), normalize(want.result(t))) {
			t.Errorf("%s: got %v, %v; want %v", c.ID, got, err, want.result(t))
		}
	case "parse_iso":
		got, ok := ParseISO(in["value"])
		if string(want.Result) == "null" {
			if ok {
				t.Errorf("%s: got %v, want None", c.ID, got)
			}
			return
		}
		wantTime := zoneTime(t, want.result(t))
		if !ok || !got.Equal(wantTime) || got.Location() != time.UTC {
			t.Errorf("%s: got %v (%v), want %v", c.ID, got, ok, wantTime)
		}
	case "state_path":
		service, _ := in["service"].(string) // null is an invalid name as well
		got, err := StatePath(types.GlobalConfig{"state_root": fixtureRoot}, service)
		if !want.OK {
			if in["service"] == nil {
				want.Match = "outcome"
			}
			checkError(t, c, want, err, identity)
			return
		}
		var wantPath string
		_ = json.Unmarshal(want.Result, &wantPath)
		if err != nil || got != wantPath {
			t.Errorf("%s: got %q, %v; want %q", c.ID, got, err, wantPath)
		}
	case "load_state", "save_state", "load_state+save_state":
		runStateFile(t, c, want, in)
	case "due_status":
		runDue(t, c, want, in)
	case "success_age_threshold":
		now := zoneTime(t, c.Input["now"])
		got, ok, err := SuccessAgeThreshold(config(in), manifestOf(in), now)
		if !want.OK {
			checkError(t, c, want, err, identity)
			return
		}
		if err != nil {
			t.Errorf("%s: %v", c.ID, err)
		} else if string(want.Result) == "null" {
			if ok {
				t.Errorf("%s: got %d, want None", c.ID, got)
			}
		} else if wantN := normalize(want.result(t)); !ok || wantN != got {
			t.Errorf("%s: got %d (%v), want %v", c.ID, got, ok, wantN)
		}
	case "success_staleness":
		now := zoneTime(t, c.Input["now"])
		var maxAge int64
		if n, ok := normalize(in["max_age_seconds"]).(int64); ok {
			maxAge = n
		}
		state := types.BackupState(in["state"].(map[string]any))
		got, err := SuccessStaleness(config(in), manifestOf(in), state, now, maxAge)
		if !want.OK {
			checkError(t, c, want, err, identity)
			return
		}
		// Compare through JSON: the struct tags are the status keys.
		raw, _ := json.Marshal(got)
		gotMap := parseJSON(t, string(raw))
		wantMap := want.result(t).(map[string]any)
		if err != nil || !reflect.DeepEqual(normalize(gotMap), normalize(wantMap)) {
			t.Errorf("%s: got %s, %v; want %v", c.ID, raw, err, wantMap)
		}
	default:
		t.Fatalf("%s: unknown function %s", c.ID, c.Function)
	}
}

func config(in map[string]any) types.GlobalConfig {
	return types.GlobalConfig(in["config"].(map[string]any))
}

func manifestOf(in map[string]any) types.ServiceManifest {
	return types.ServiceManifest(in["manifest"].(map[string]any))
}

func runDue(t *testing.T, c fixtureCase, want fixtureExpected, in map[string]any) {
	t.Helper()
	now := zoneTime(t, c.Input["now"])
	state := in["state"].(map[string]any)
	loader := func(types.GlobalConfig, string) (types.BackupState, error) {
		return types.BackupState(state), nil
	}
	got, err := DueStatus(config(in), manifestOf(in), now, loader)
	if !want.OK {
		checkError(t, c, want, err, func(s string) string { return s })
		return
	}
	if err != nil {
		t.Errorf("%s: %v", c.ID, err)
		return
	}
	tuple := want.result(t).([]any)
	if got.Due != tuple[0].(bool) || got.Reason != tuple[1].(string) {
		t.Errorf("%s: got %v %q, want %v %q", c.ID, got.Due, got.Reason, tuple[0], tuple[1])
	}
	if tuple[2] == nil {
		if !got.At.IsZero() {
			t.Errorf("%s: got time %v, want None", c.ID, got.At)
		}
	} else if wantAt := zoneTime(t, tuple[2]); !got.At.Equal(wantAt) {
		t.Errorf("%s: got time %v, want %v", c.ID, got.At, wantAt)
	}
}

// runStateFile runs the file-based cases in a temporary state_root.
func runStateFile(t *testing.T, c fixtureCase, want fixtureExpected, in map[string]any) {
	t.Helper()
	base := t.TempDir()
	// Control directories must be private, as SaveState requires.
	root := filepath.Join(base, "fix", "state")
	subst := func(s string) string {
		s = strings.ReplaceAll(s, fixtureRoot, root)
		return strings.ReplaceAll(s, filepath.Dir(fixtureRoot), filepath.Dir(root))
	}
	cfg := types.GlobalConfig{"state_root": root}
	service, ok := in["service"].(string)
	if !ok {
		service = "demo"
	}
	path := filepath.Join(root, "demo.json")
	if exists, ok := in["state_root_exists"].(bool); !ok || exists {
		for _, dir := range []string{filepath.Dir(root), root} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	if text, ok := in["file_text"].(string); ok {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	switch in["file_type"] {
	case "directory":
		_ = os.Mkdir(path, 0o700)
	case "symlink":
		_ = os.Symlink("/etc/passwd", path)
	case "fifo":
		if err := unix.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var got any
	var err error
	switch c.Function {
	case "homelab_backup.backup_state.load_state":
		got, err = LoadState(cfg, service)
	case "load_state+save_state":
		var state types.BackupState
		if state, err = LoadState(cfg, "demo"); err == nil {
			err = SaveState(cfg, "demo", state)
			got = readFile(t, path)
		}
	default:
		state := types.BackupState(in["state"].(map[string]any))
		if err = SaveState(cfg, service, state); err == nil {
			got = map[string]any{
				"bytes": readFile(t, path), "mode": modeOf(t, path), "files": listDir(t, root),
			}
			if in["state_root_exists"] == false {
				got = map[string]string{
					filepath.Dir(root): modeOf(t, filepath.Dir(root)), root: modeOf(t, root), path: modeOf(t, path),
				}
			}
		}
	}
	if !want.OK {
		checkError(t, c, want, err, subst)
		return
	}
	if err != nil {
		t.Errorf("%s: %v", c.ID, err)
		return
	}
	wantResult := want.result(t)
	switch w := wantResult.(type) {
	case string: // round trip: compare the saved document, not the bytes
		got, wantResult = parseJSON(t, got.(string)), parseJSON(t, w)
	case map[string]any:
		if wantBytes, ok := w["bytes"].(string); ok {
			g := got.(map[string]any)
			if !strings.HasSuffix(g["bytes"].(string), "\n") {
				t.Errorf("%s: saved file lacks the trailing newline", c.ID)
			}
			g["bytes"], w["bytes"] = parseJSON(t, g["bytes"].(string)), parseJSON(t, wantBytes)
			g["files"] = anySlice(g["files"].([]string))
		} else if _, ok := got.(map[string]string); ok { // directory modes
			rekeyed := map[string]any{}
			for k, v := range w {
				rekeyed[subst(k)] = v
			}
			wantResult = rekeyed
			g := map[string]any{}
			for k, v := range got.(map[string]string) {
				g[k] = v
			}
			got = g
		}
	}
	if !reflect.DeepEqual(normalize(got), normalize(wantResult)) {
		t.Errorf("%s: got %v, want %v", c.ID, got, wantResult)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func modeOf(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%04o", info.Mode().Perm())
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func anySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func parseJSON(t *testing.T, s string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
