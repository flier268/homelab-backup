package config

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/flier268/homelab-backup/internal/alerting"
)

// webList returns the string list the web editor exports as name.
func webList(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile("../../web/src/domain/schemaKeys.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)export const ` + name + ` = \[(.*?)\] as const`).FindSubmatch(data)
	if m == nil {
		t.Fatalf("schemaKeys.ts does not export %s", name)
	}
	var out []string
	for _, item := range regexp.MustCompile(`\x27([^\x27]+)\x27`).FindAllSubmatch(m[1], -1) {
		out = append(out, string(item[1]))
	}
	slices.Sort(out)
	return out
}

// retired are the fields discardRetired drops; they need no documentation.
var retired = []string{"trusted_data_roots"}

// A field the web editor does not know makes it refuse a valid config.yaml.
func TestWebSchemaKeysMatch(t *testing.T) {
	lists := map[string][]string{
		"RETIRED_GLOBAL_FIELDS": retired,
		"GLOBAL_FIELDS":         slices.DeleteFunc(slices.Clone(allowedFields), func(f string) bool { return slices.Contains(retired, f) }),
		"WEBHOOK_FIELDS":        alerting.WebhookFields,
		"WEBHOOK_TYPE_VALUES":   alerting.WebhookTypes,
	}
	for _, s := range optionalSections {
		lists[map[string]string{"rclone": "RCLONE_FIELDS", "check": "CHECK_FIELDS", "alert": "ALERT_FIELDS"}[s.name]] = s.fields
	}
	for name, fields := range lists {
		want := slices.Sorted(slices.Values(fields))
		if got := webList(t, name); !slices.Equal(got, want) {
			t.Errorf("web/src/domain/schemaKeys.ts %s = %q, backupctl accepts %q", name, got, want)
		}
		if name == "RETIRED_GLOBAL_FIELDS" {
			continue
		}
		for _, file := range []string{"config.yaml.example", "docs/configuration.md"} {
			text, err := os.ReadFile("../../" + file)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range fields {
				if !regexp.MustCompile(`\b` + field + `\b`).Match(text) {
					t.Errorf("%s does not mention %s (%s)", file, field, name)
				}
			}
		}
	}
}
