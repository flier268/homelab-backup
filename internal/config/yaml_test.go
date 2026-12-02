package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

type m = map[string]any

func TestParseYAML(t *testing.T) {
	cases := []struct {
		name, in string
		want     any
	}{
		{"bool spellings", "a: yes\nb: No\nc: ON\nd: oFf\ne: 'yes'\nf: !!str yes\ng: y\nh: TRUE\ni: False",
			m{"a": true, "b": false, "c": true, "d": "oFf", "e": "yes", "f": "yes", "g": "y", "h": true, "i": false}},
		{"bool keys become text", "on: 1\nyes: 2\n1: 3\n~: 4", m{"on": 1, "yes": 2, "1": 3, "~": 4}},
		{"duplicate key last wins", "a: 1\na: 2", m{"a": 2}},
		{"int float string", "i: 1\nf: 1.0\ns: \"1\"\nn: -5\nh: 0x1F\nu: 1_0", m{"i": 1, "f": 1.0, "s": "1", "n": -5, "h": 31, "u": 10}},
		{"octal like", "v: 010", m{"v": 8}},
		{"null forms", "a: ~\nb: null\nc:\n", m{"a": nil, "b": nil, "c": nil}},
		{"date", "d: 2026-01-01", m{"d": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}},
		{"merge, explicit key wins", "base: &b {x: 1, y: 2}\nm:\n  <<: *b\n  y: 3\n",
			m{"base": m{"x": 1, "y": 2}, "m": m{"x": 1, "y": 3}}},
		{"merge list, earlier wins", "a: &a {x: 1}\nb: &b {x: 9, z: 5}\nm:\n  <<: [*a, *b]\n",
			m{"a": m{"x": 1}, "b": m{"x": 9, "z": 5}, "m": m{"x": 1, "z": 5}}},
		{"alias value", "a: &v host\nb: *v", m{"a": "host", "b": "host"}},
		{"empty", "", m{}},
		{"comment only", "# nothing\n", m{}},
		{"null document", "null", m{}},
		{"falsy list", "[]", m{}},
		{"list", "[1, 2]", []any{1, 2}},
	}
	for _, c := range cases {
		got, err := ParseYAML(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v, %v; want %#v", c.name, got, err, c.want)
		}
	}
	// Integers and floats stay distinct types.
	got, _ := ParseYAML("a: 1\nb: 1.0")
	if _, ok := got.(m)["a"].(int); !ok {
		t.Error("1 is not an int")
	}
	if _, ok := got.(m)["b"].(float64); !ok {
		t.Error("1.0 is not a float64")
	}
}

func TestParseYAMLRejects(t *testing.T) {
	for name, in := range map[string]string{
		"two documents":     "a: 1\n---\nb: 2\n",
		"invalid":           "a: [1,\n",
		"tab indentation":   "a:\n\tb: 1",
		"undefined alias":   "a: *x",
		"collection as key": "? [a]\n: b",
		"recursive alias":   "a: &x [*x]",
		"merge of scalar":   "a:\n  <<: 5",
	} {
		if _, err := ParseYAML(in); !errs.Is(err, YAMLFailed) {
			t.Errorf("%s: want YAMLFailed, got %v", name, err)
		}
	}
}

func TestLoadYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.yaml")
	if err := os.WriteFile(path, []byte("a: on\r\nb: 2\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, protected := range []bool{false, true} {
		got, err := LoadYAML(path, protected)
		if err != nil || !reflect.DeepEqual(got, m{"a": true, "b": 2}) {
			t.Errorf("protected=%v: %#v, %v", protected, got, err)
		}
	}
	if _, err := LoadYAML(path+".missing", false); !errs.Is(err, errs.NotFound) {
		t.Errorf("missing file: %v", err)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadYAML(path, true); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("group-writable file accepted: %v", err)
	}
}

// The external name is the BACKUPCTL_FAILURE_TYPE contract (see package errs).
func TestYAMLFailedExternalName(t *testing.T) {
	if got := YAMLFailed.Name(); got != "YAMLError" {
		t.Fatalf("external name %q, want YAMLError", got)
	}
}
