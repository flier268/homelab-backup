package maintenance

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestCommonFixtures enforces the cases of parity/fixtures/common.json whose
// function belongs to this package: outcome and returned value.
func TestCommonFixtures(t *testing.T) {
	raw, err := os.ReadFile("../../parity/fixtures/common.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			ID       string          `json:"id"`
			Function string          `json:"function"`
			Waived   []string        `json:"waived"`
			Input    json.RawMessage `json:"input"`
			Expected struct {
				OK     bool            `json:"ok"`
				Result json.RawMessage `json:"result"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, c := range doc.Cases {
		name, ok := strings.CutPrefix(c.Function, "homelab_backup.maintenance.")
		if !ok || len(c.Waived) > 0 {
			continue
		}
		var in struct {
			Error, Text, Title, Summary, Journal string
			Limit                                int
		}
		if err := json.Unmarshal(c.Input, &in); err != nil {
			t.Fatal(c.ID, err)
		}
		var got string
		switch name {
		case "_first_line":
			got = firstLine(in.Error)
		case "_utf8_head":
			got = utf8Head(in.Text, in.Limit)
		case "_utf8_tail":
			got = utf8Tail(in.Text, in.Limit)
		case "_notification_body":
			got = notificationBody(in.Title, in.Summary, in.Journal)
		default:
			t.Fatalf("%s: no Go counterpart for %s", c.ID, name)
		}
		counts[name]++
		var want string
		if err := json.Unmarshal(c.Expected.Result, &want); err != nil || !c.Expected.OK || got != want {
			t.Errorf("%s: got %q want %q (%v)", c.ID, got, want, err)
		}
	}
	want := map[string]int{"_first_line": 9, "_utf8_head": 11, "_utf8_tail": 11, "_notification_body": 7}
	for name, n := range want {
		if counts[name] != n {
			t.Errorf("%s: ran %d cases, want %d", name, counts[name], n)
		}
	}
}
