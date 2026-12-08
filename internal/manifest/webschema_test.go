package manifest

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/schedule"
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

// A field the web editor does not know makes it refuse a valid backup.yaml.
func TestWebSchemaKeysMatch(t *testing.T) {
	var service, retention []string
	for _, f := range manifestFields {
		if !strings.HasPrefix(f, "_") && !slices.Contains(retiredManifestFields, f) {
			service = append(service, f)
		}
	}
	for _, f := range RetentionFlags {
		retention = append(retention, f[0])
	}
	var guide []byte
	files, err := filepath.Glob("../../web/src/components/guide/*.vue")
	if err != nil || len(files) == 0 {
		t.Fatalf("no guide components: %v", err)
	}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		guide = append(guide, text...)
	}
	for name, fields := range map[string][]string{
		"RETIRED_SERVICE_FIELDS": retiredManifestFields,
		"SERVICE_FIELDS":         service,
		"SCHEDULE_FIELDS":        schedule.Fields,
		"RETENTION_FIELDS":       retention,
		"COMPOSE_FIELDS":         composeFields,
		"CONSISTENCY_FIELDS":     consistencyFields,
		"CONSISTENCY_MODES":      consistencyModes,
		"ACTION_OPERATIONS":      operations,
		"ACTION_PHASES":          phases,
		"ACTION_FIELDS":          actionFields,
		"SOURCES_FIELDS":         sourcesFields,
		"PATH_SOURCE_FIELDS":     pathSourceFields,
		"VOLUME_SOURCE_FIELDS":   volumeSourceFields,
	} {
		want := slices.Sorted(slices.Values(fields))
		if got := webList(t, name); !slices.Equal(got, want) {
			t.Errorf("web/src/domain/schemaKeys.ts %s = %q, backupctl accepts %q", name, got, want)
		}
		for _, field := range fields {
			if name != "RETIRED_SERVICE_FIELDS" && !regexp.MustCompile(`\b`+field+`\b`).Match(guide) {
				t.Errorf("the in-app guide (web/src/components/guide) does not mention %s (%s)", field, name)
			}
		}
	}
}
