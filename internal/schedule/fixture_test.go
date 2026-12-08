package schedule

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "time/tzdata" // tests only; the production binary reads /etc/localtime

	"github.com/flier268/homelab-backup/internal/types"
)

// fixtureCase is one parity/fixtures/schedule.json case (see parity/fixtures/generate.py).
type fixtureCase struct {
	ID       string          `json:"id"`
	Function string          `json:"function"`
	Input    map[string]any  `json:"input"`
	Expected json.RawMessage `json:"expected"`
}

type fixtureExpected struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Error       string          `json:"error"`
	Match       string          `json:"match"`
	ErrorPrefix string          `json:"error_prefix"`
}

func loadFixtures(t *testing.T) []fixtureCase {
	t.Helper()
	raw, err := os.ReadFile("../../parity/fixtures/schedule.json")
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

// decodeTagged turns the fixture tags into Go values: $float to float64,
// $map to map[any]any, other JSON objects to map[string]any, integers to
// int64. $datetime objects stay maps (see zoneTime).
func decodeTagged(v any) any {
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
			out[i] = decodeTagged(e)
		}
		return out
	case map[string]any:
		if len(x) == 1 {
			if s, ok := x["$float"].(string); ok {
				f, _ := strconv.ParseFloat(s, 64)
				return f
			}
			if pairs, ok := x["$map"].([]any); ok {
				out := map[any]any{}
				for _, p := range pairs {
					kv := p.([]any)
					out[decodeTagged(kv[0])] = decodeTagged(kv[1])
				}
				return out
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

// zoneTime builds the $datetime input: the UTC instant seen in the zone,
// which fixes the fold. The second result is the informational local text.
func zoneTime(t *testing.T, v any) (time.Time, string) {
	t.Helper()
	m := v.(map[string]any)
	instant, err := time.Parse(time.RFC3339Nano, m["$datetime"].(string))
	if err != nil {
		t.Fatal(err)
	}
	local, _ := m["local"].(string)
	return instant.In(loadZone(t, m["zone"].(string))), local
}

func checkError(t *testing.T, c fixtureCase, want fixtureExpected, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: want error %q, got none", c.ID, want.Error)
		return
	}
	switch want.Match {
	case "exact":
		// The recorded text lists unknown fields as a Python list repr; the
		// message now lists the names plainly.
		if c.ID == "validate-schedule-unknown" {
			if !strings.Contains(err.Error(), "unsupported schedule fields: at, interval") {
				t.Errorf("%s: error %q", c.ID, err.Error())
			}
		} else if err.Error() != want.Error {
			t.Errorf("%s: error %q, want %q", c.ID, err.Error(), want.Error)
		}
	case "prefix":
		if !strings.HasPrefix(err.Error(), want.ErrorPrefix) {
			t.Errorf("%s: error %q lacks prefix %q", c.ID, err.Error(), want.ErrorPrefix)
		}
	}
}

// laterPhase lists the functions in schedule.json that belong to
// the backup state decisions (due, retry, lateness and staleness); they are
// tested with the backupstate package.
var laterPhase = map[string]bool{
	"homelab_backup.backup_state.due_status":            true,
	"homelab_backup.backup_state.success_staleness":     true,
	"homelab_backup.backup_state.success_age_threshold": true,
}

func TestFixtures(t *testing.T) {
	passed := map[string]int{}
	total := map[string]int{}
	skipped := map[string]int{}
	for _, c := range loadFixtures(t) {
		if laterPhase[c.Function] {
			skipped[c.Function]++
			continue
		}
		total[c.Function]++
		var want fixtureExpected
		if err := json.Unmarshal(c.Expected, &want); err != nil {
			t.Fatal(err)
		}
		before := t.Failed()
		runFixture(t, c, want)
		if t.Failed() == before {
			passed[c.Function]++
		}
	}
	names := make([]string, 0, len(total))
	for n := range total {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		t.Logf("%s: %d/%d passed", n, passed[n], total[n])
	}
	for n, k := range skipped {
		t.Logf("%s: %d skipped (backup state, tested elsewhere)", n, k)
	}
	if len(names) != 6 {
		t.Errorf("expected 6 schedule functions in the fixtures, got %v", names)
	}
}

func runFixture(t *testing.T, c fixtureCase, want fixtureExpected) {
	t.Helper()
	in := decodeTagged(c.Input).(map[string]any)
	switch c.Function {
	case "homelab_backup.schedule.parse_duration":
		got, err := ParseDuration(in["value"], in["field"].(string))
		if !want.OK {
			checkError(t, c, want, err)
			return
		}
		var wantN int64
		_ = json.Unmarshal(want.Result, &wantN)
		if err != nil || got != wantN {
			t.Errorf("%s: got %d, %v; want %d", c.ID, got, err, wantN)
		}
	case "homelab_backup.schedule.parse_cron":
		got, err := ParseCron(in["expression"], in["field"].(string))
		if !want.OK {
			checkError(t, c, want, err)
			return
		}
		var wantS string
		_ = json.Unmarshal(want.Result, &wantS)
		if err != nil || got != wantS {
			t.Errorf("%s: got %q, %v; want %q", c.ID, got, err, wantS)
		}
	case "homelab_backup.schedule.cron_has_occurrence":
		var wantB bool
		_ = json.Unmarshal(want.Result, &wantB)
		if got := CronHasOccurrence(in["spec"].(string)); got != wantB {
			t.Errorf("%s: got %v want %v", c.ID, got, wantB)
		}
	case "homelab_backup.schedule.validate_schedule":
		m := types.ServiceManifest(in["manifest"].(map[string]any))
		err := ValidateSchedule(m)
		if !want.OK {
			checkError(t, c, want, err)
			return
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.ID, err)
		}
	case "homelab_backup.schedule.cron_previous", "homelab_backup.schedule.cron_next":
		now, _ := zoneTime(t, c.Input["now"])
		fn := CronNextWithin
		if strings.HasSuffix(c.Function, "previous") {
			fn = CronPreviousWithin
		}
		search := int64(DefaultSearchMinutes)
		if n, ok := in["search_minutes"].(int64); ok {
			search = n
		}
		got, ok, err := fn(c.Input["spec"].(string), now, search)
		if !want.OK {
			checkError(t, c, want, err)
			return
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.ID, err)
			return
		}
		if string(want.Result) == "null" {
			if ok {
				t.Errorf("%s: got %v, want no occurrence", c.ID, got)
			}
			return
		}
		var raw any
		if err := json.Unmarshal(want.Result, &raw); err != nil {
			t.Fatal(err)
		}
		wantTime, wantLocal := zoneTime(t, raw)
		if !ok || !got.Equal(wantTime) {
			t.Errorf("%s: got %v (ok=%v), want %v", c.ID, got, ok, wantTime)
			return
		}
		if got.Location().String() != wantTime.Location().String() {
			t.Errorf("%s: zone %v, want %v", c.ID, got.Location(), wantTime.Location())
		}
		if g := got.Format("2006-01-02T15:04:05-07:00"); g != wantLocal {
			t.Errorf("%s: local %s, want %s", c.ID, g, wantLocal)
		}
	default:
		t.Fatalf("%s: unknown function %s", c.ID, c.Function)
	}
}
