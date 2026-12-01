package config

import (
	"reflect"
	"testing"
)

func TestParseYAMLKeysAndMerges(t *testing.T) {
	if _, err := ParseYAML("!!null version: 1"); err == nil {
		t.Error("tagged non-string key accepted")
	}
	got, err := ParseYAML("a: &a {x: 1}\nb: &b {x: 2, y: 2}\nm:\n  <<: *a\n  <<: *b\n")
	if err != nil || !reflect.DeepEqual(got.(m)["m"], m{"x": 2, "y": 2}) {
		t.Errorf("later << should win: %#v %v", got, err)
	}
}
