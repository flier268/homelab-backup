package config

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

// ports tests/test_alerting.py: AlertConfigTests.

func TestAlertSectionIsAccepted(t *testing.T) {
	capture(t)
	path := useConfig(t)
	mockLoad(with(baseData(filepath.Dir(path)), map[string]any{"alert": map[string]any{
		"max_success_age": "36h", "notify_url_file": "/etc/homelab-backup/notify-url",
	}}))
	c, err := Cfg()
	if err != nil || c["alert"].(map[string]any)["max_success_age"] != "36h" {
		t.Fatalf("%v %v", c["alert"], err)
	}
}

func TestRetiredRenotifyAfterIsIgnoredWithWarning(t *testing.T) {
	errOut := capture(t)
	path := useConfig(t)
	mockLoad(with(baseData(filepath.Dir(path)), map[string]any{"alert": map[string]any{
		"renotify_after": "24h", "max_lock_age": "13h",
	}}))
	c, err := Cfg()
	if err != nil || fmt.Sprint(c["alert"]) != "map[max_lock_age:13h]" {
		t.Fatalf("%v %v", c["alert"], err)
	}
	if !strings.Contains(errOut.String(), "alert.renotify_after is no longer used") {
		t.Errorf("stderr %q", errOut.String())
	}
}

func TestInvalidAlertValuesAreRejected(t *testing.T) {
	for _, alert := range []map[string]any{
		{"max_success_age": "soon"}, {"notify_url_file": "relative/path"}, {"unknown": 1},
	} {
		capture(t)
		path := useConfig(t)
		mockLoad(with(baseData(filepath.Dir(path)), map[string]any{"alert": alert}))
		_, err := Cfg()
		wantDie(t, err)
	}
}

// ports tests/test_docs_contract.py: the documented global config is valid.
func TestDocumentedGlobalConfigIsAccepted(t *testing.T) {
	capture(t)
	useConfig(t)
	v, err := LoadYAML("../../docs/tests/fixtures/config.yaml", false)
	if err != nil {
		t.Fatal(err)
	}
	loadYAML = func(string, bool) (any, error) { return v, nil }
	c, err := Cfg()
	if err != nil || c["host_id"] != "editor-test" {
		t.Fatalf("%v %v", c["host_id"], err)
	}
}

func TestParseYAMLTags(t *testing.T) {
	for _, in := range []string{"x: !!python/object:os.system {}", "x: !local 1", "x: !!set {a}"} {
		if _, err := ParseYAML(in); !errs.Is(err, YAMLError) {
			t.Errorf("%q accepted: %v", in, err)
		}
	}
	got, err := ParseYAML("a: !!binary aGVsbG8=\nb: !!str 12\nc: !!int '7'")
	if err != nil || !reflect.DeepEqual(got, m{"a": []byte("hello"), "b": "12", "c": 7}) {
		t.Errorf("%#v %v", got, err)
	}
}
