package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/types"
)

type obj = map[string]any
type list = []any

// drop removes the key from a test manifest override.
type dropKey struct{}

// testManifest is tests/helpers.manifest: a valid manifest in dir.
func testManifest(t *testing.T, over obj) types.ServiceManifest {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"backup.yaml": "version: 1\nservice: demo\n", "compose.yaml": "services: {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := types.ServiceManifest{
		"_path": filepath.Join(dir, "backup.yaml"), "_dir": dir,
		"version": 1, "service": "demo",
		"schedule":    obj{"cron": "0 0 * * *"},
		"retention":   obj{"keep_last": 1},
		"consistency": obj{"mode": "external"},
		"sources":     obj{"paths": list{}, "volumes": list{}},
	}
	for k, v := range over {
		if _, drop := v.(dropKey); drop {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	return m
}

func wantValueError(t *testing.T, err error, substring string) {
	t.Helper()
	if err == nil || !errs.Is(err, errs.ValueError) || !strings.Contains(err.Error(), substring) {
		t.Fatalf("want ValueError containing %q, got %v", substring, err)
	}
}

func valid(t *testing.T, over obj) {
	t.Helper()
	if err := ValidateManifest(testManifest(t, over)); err != nil {
		t.Fatalf("%v: %v", over, err)
	}
}

func invalid(t *testing.T, over obj, substring string) {
	t.Helper()
	wantValueError(t, ValidateManifest(testManifest(t, over)), substring)
}

func paths(entries ...obj) obj {
	l := list{}
	for _, e := range entries {
		l = append(l, e)
	}
	return obj{"paths": l, "volumes": list{}}
}

func TestRetentionMustKeepAtLeastOneSnapshot(t *testing.T) {
	invalid(t, obj{"retention": obj{"keep_last": 0}}, "must keep at least one snapshot")
	invalid(t, obj{"retention": obj{"keep_last": true}}, "")
}

func TestOnlyFilesModeAvoidsDockerCapability(t *testing.T) {
	for _, mode := range []string{"stop", "hooks", "external", "live", "snapshot"} {
		if !RequiresDocker(types.ServiceManifest{"consistency": obj{"mode": mode}}) {
			t.Errorf("%s does not require docker", mode)
		}
	}
	if RequiresDocker(types.ServiceManifest{"consistency": obj{"mode": "files"}}) {
		t.Error("files requires docker")
	}
	if !RequiresDocker(types.ServiceManifest{}) {
		t.Error("default mode must require docker")
	}
}

func TestRetiredManifestFieldIsAcceptedAndIgnored(t *testing.T) {
	valid(t, obj{"consistency": obj{"mode": "files"}, "create_snapshot_if_unchanged": false})
	invalid(t, obj{"consistency": obj{"mode": "files"}, "bogus": 1}, "unsupported manifest fields")
}

func TestFilesModeAcceptsPathsAndRejectsDockerSections(t *testing.T) {
	files := obj{"mode": "files"}
	src := paths(obj{"id": "data", "path": "data"})
	valid(t, obj{"consistency": files, "sources": src})
	invalid(t, obj{"consistency": files, "sources": src, "compose": obj{"files": list{"compose.yaml"}}}, "compose is not supported")
	invalid(t, obj{"consistency": files, "sources": src, "compose": nil}, "compose is not supported")
	invalid(t, obj{"consistency": files, "sources": obj{"paths": list{}, "volumes": list{obj{"id": "data", "name": "demo_data"}}}}, "volumes is not supported")
	invalid(t, obj{"consistency": obj{"mode": "files", "before": list{"systemctl stop demo"}}, "sources": src}, "only valid with mode hooks")
}

func TestValidationPrecedenceKeepsConsistencyBeforeCompose(t *testing.T) {
	invalid(t, obj{"consistency": obj{"mode": "invalid"}, "compose": list{}}, "invalid consistency.mode")
}

func TestVersionMustBeOne(t *testing.T) {
	for _, v := range []any{dropKey{}, 2, true} {
		invalid(t, obj{"version": v}, "version must be 1")
	}
}

func TestImpossibleCalendarScheduleIsRejected(t *testing.T) {
	invalid(t, obj{"schedule": obj{"cron": "0 0 31 2 *"}}, "never matches")
}

func TestServiceMustBeAString(t *testing.T) {
	invalid(t, obj{"service": 123}, "")
}

func TestConsistencySchemaIsValidated(t *testing.T) {
	for _, c := range []any{
		list{},
		obj{"mode": "stop", "services": "db"},
		obj{"mode": "hooks", "before": "echo freeze"},
		obj{"mode": "hooks", "after": list{1}},
		obj{"mode": "stop", "timeout": true},
		obj{"mode": "stop", "timeout": 0},
	} {
		invalid(t, obj{"consistency": c}, "")
	}
}

func TestSourcesMustBeAMapping(t *testing.T) { invalid(t, obj{"sources": list{}}, "") }

func TestSourceIDMustBeASafeSingleComponent(t *testing.T) {
	for _, id := range []string{"/etc", "../etc", "a/b", ".", ".."} {
		invalid(t, obj{"sources": paths(obj{"id": id, "path": "data"})}, "")
	}
}

func TestPathAndVolumeRequiredFieldsAreValidated(t *testing.T) {
	for _, s := range []obj{
		paths(obj{"id": "data"}),
		{"paths": list{}, "volumes": list{obj{"id": "data"}}},
		{"paths": list{}, "volumes": list{obj{"id": "data", "name": "one", "compose_volume": "two"}}},
	} {
		invalid(t, obj{"sources": s}, "")
	}
}

func TestPathIncludeMustBeANonEmptyListOfNonEmptyStrings(t *testing.T) {
	valid(t, obj{"sources": paths(obj{"id": "data", "path": "data", "include": list{"world/**", "server.properties"}})})
	for _, include := range []any{list{}, "world/**", list{1}, list{""}} {
		invalid(t, obj{"sources": paths(obj{"id": "data", "path": "data", "include": include})}, "include must be")
	}
}

func TestPathSourceMustNotCoverProtectedControlFiles(t *testing.T) {
	for _, c := range [][2]string{{".", "manifest"}, {"backup.yaml", "manifest"}, {"config", "Compose control"}} {
		invalid(t, obj{
			"compose": obj{"files": list{"config/compose.yaml"}},
			"sources": paths(obj{"id": "data", "path": c[0]}),
		}, c[1])
	}
}

func TestExactComposeControlsRemainValidDeferredSources(t *testing.T) {
	valid(t, obj{
		"compose": obj{"files": list{"compose.yaml"}, "env_file": "compose.env"},
		"sources": paths(obj{"id": "compose", "path": "compose.yaml"}, obj{"id": "env", "path": "compose.env"}),
	})
}

func TestVolumeIncludeIsNotSupported(t *testing.T) {
	invalid(t, obj{"sources": obj{"paths": list{}, "volumes": list{obj{"id": "db", "name": "demo-db", "include": list{"data/**"}}}}}, "unsupported")
}

func TestDockerVolumeNameCannotBeAHostPathOrMountOption(t *testing.T) {
	for _, name := range []string{"/etc", "../data", "name,readonly", "name:/dst"} {
		invalid(t, obj{"sources": obj{"paths": list{}, "volumes": list{obj{"id": "data", "name": name}}}}, "Docker volume name")
	}
}

func TestUnknownManifestFieldsAreRejected(t *testing.T) {
	for _, over := range []obj{
		{"unexpected": true},
		{"compose": obj{"files": list{"compose.yaml"}, "file": "compose.yml"}},
		{"sources": obj{"path": list{}, "paths": list{}, "volumes": list{}}},
		{"sources": paths(obj{"id": "data", "path": "data", "excludes": list{"secret"}})},
		{"sources": obj{"paths": list{}, "volumes": list{obj{"id": "db", "name": "db", "optional": true}}}},
		{"execution": obj{"user": "root", "allow_root": true}},
	} {
		invalid(t, over, "unsupported")
	}
}

func TestHooksAreOnlyAllowedInHooksMode(t *testing.T) {
	for _, mode := range []string{"external", "stop", "live", "snapshot"} {
		invalid(t, obj{"consistency": obj{"mode": mode, "before": list{"echo freeze"}, "after": list{}}}, "only valid with mode hooks")
	}
}

func TestNoneModeIsRejected(t *testing.T) {
	invalid(t, obj{"consistency": obj{"mode": "none"}}, "invalid consistency.mode")
}

func action(name string, extra obj) obj {
	a := obj{"name": name, "command": list{"/usr/bin/true"}, "run_as": "root"}
	for k, v := range extra {
		if _, drop := v.(dropKey); drop {
			delete(a, k)
		} else {
			a[k] = v
		}
	}
	return a
}

func TestBeforeActionsSchemaIsValidated(t *testing.T) {
	valid(t, obj{"actions": obj{
		"before":     list{obj{"name": "save", "command": list{"curl", "--fail", "http://localhost"}, "timeout": 10, "required": false, "run_as": "root"}},
		"finally":    list{action("resume", nil)},
		"on_success": list{action("success", nil)},
		"on_failure": list{action("failure", nil)},
	}})
	for _, actions := range []any{
		list{},
		obj{"during": list{}},
		obj{"before": "save"},
		obj{"before": list{obj{}}},
		obj{"before": list{action("save", obj{"command": list{}})}},
		obj{"before": list{action("save", obj{"command": list{"curl", 1}})}},
		obj{"before": list{action("save", obj{"timeout": true})}},
		obj{"before": list{action("save", obj{"required": 1})}},
		obj{"before": list{action("save", nil), action("save", nil)}},
		obj{"before": list{action("same", nil)}, "finally": list{action("same", nil)}},
		obj{"finally": list{action("same", nil), action("same", nil)}},
	} {
		invalid(t, obj{"actions": actions}, "")
	}
}

func TestNestedBackupRestoreActionsSupportCommandAndScript(t *testing.T) {
	valid(t, obj{"actions": obj{
		"backup": obj{
			"before": list{obj{"name": "dump", "script": "echo dump", "timeout": 60, "required": true, "run_as": "root"}},
			"after":  list{}, "finally": list{}, "on_success": list{}, "on_failure": list{},
		},
		"restore": obj{"after": list{action("import", nil)}},
	}})
}

func TestNestedActionsRejectMixedShapesAndAmbiguousExecution(t *testing.T) {
	for _, actions := range []obj{
		{"backup": obj{}, "before": list{}},
		{"backup": obj{"before": list{obj{"name": "missing-execution", "run_as": "root"}}}},
		{"backup": obj{"before": list{action("ambiguous", obj{"script": "true"})}}},
		{
			"backup":  obj{"before": list{action("same", nil)}},
			"restore": obj{"after": list{action("same", obj{"command": dropKey{}, "script": "true"})}},
		},
	} {
		invalid(t, obj{"actions": actions}, "")
	}
}

func TestNestedActionsRejectFalsyNonMappingOperations(t *testing.T) {
	for _, section := range []any{nil, list{}, "", 0, false} {
		invalid(t, obj{"actions": obj{"backup": section}}, "actions.backup must be a mapping")
	}
}

func TestNestedActionsRejectLegacyConsistencyHooks(t *testing.T) {
	invalid(t, obj{
		"consistency": obj{"mode": "hooks", "before": list{"true"}, "after": list{}},
		"actions":     obj{"backup": obj{"before": list{}}},
	}, "cannot be mixed")
}

func TestActionIdentityUsesSingleRunAsField(t *testing.T) {
	for _, actions := range []obj{
		{"user": 1000, "before": list{}},
		{"group": 1000, "before": list{}},
		{"before": list{action("missing", obj{"run_as": dropKey{}})}},
		{"before": list{action("numeric", obj{"run_as": 1000})}},
		{"before": list{action("old-shape", obj{"run_as": "2000:2000", "run_group": 2000})}},
	} {
		invalid(t, obj{"actions": actions}, "")
	}
	valid(t, obj{"actions": obj{"before": list{action("numeric", obj{"run_as": "2000:3000"})}}})
}

func TestSkipIfNotRunningSchema(t *testing.T) {
	backup := func(v any) obj {
		return obj{"actions": obj{"backup": obj{"before": list{action("dump", obj{"skip_if_not_running": v})}}}}
	}
	valid(t, backup("db"))
	valid(t, backup(list{"db", "app_1"}))
	for _, v := range []any{"", list{}, list{""}, true, list{"bad name"}, "-leading"} {
		invalid(t, backup(v), "skip_if_not_running")
	}
	for _, phase := range []string{"before", "after", "finally", "on_success", "on_failure"} {
		invalid(t, obj{"actions": obj{"restore": obj{phase: list{action("load", obj{"skip_if_not_running": "db"})}}}},
			"skip_if_not_running")
	}
}

func TestDuplicateOrOverlappingPathTargetsAreRejected(t *testing.T) {
	for _, second := range []string{"data", "data/child"} {
		invalid(t, obj{"sources": paths(obj{"id": "first", "path": "./data"}, obj{"id": "second", "path": second})}, "overlapping path target")
	}
}

func TestManifestDirectoryIsIndependentFromService(t *testing.T) {
	m := testManifest(t, nil)
	m["_dir"] = filepath.Join(filepath.Dir(m["_dir"].(string)), "other-name")
	if err := ValidateManifest(m); err != nil {
		t.Fatal(err)
	}
}

func TestOptionalDisplayNameIsValidated(t *testing.T) {
	for _, name := range []string{"Advent of Ascension Plus-2026", "Minecraft_Server 2.0"} {
		valid(t, obj{"name": name})
	}
	for _, name := range []string{"", " leading", "trailing ", "two  spaces", "a/b", "line\nbreak"} {
		invalid(t, obj{"name": name}, "name contains unsupported characters")
	}
}

func TestServiceLabelUsesNameWithoutChangingServiceID(t *testing.T) {
	if got := ServiceLabel(types.ServiceManifest{"service": "advent-plus", "name": "Advent Plus"}); got != "Advent Plus [advent-plus]" {
		t.Error(got)
	}
	if got := ServiceLabel(types.ServiceManifest{"service": "demo"}); got != "demo" {
		t.Error(got)
	}
}

func TestSourcePathAndRelativeDirectory(t *testing.T) {
	m := types.ServiceManifest{"_dir": "/srv/stacks/demo"}
	for in, want := range map[string]string{
		"./data": "/srv/stacks/demo/data", "a//b/./c": "/srv/stacks/demo/a/b/c", "../x": "/srv/stacks/demo/../x",
		".": "/srv/stacks/demo", "/abs//p/": "/abs/p",
	} {
		if got := SourcePath(m, obj{"path": in}); got != want {
			t.Errorf("SourcePath(%q) = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []any{"", ".", "/a", "a/", "a//b", "a/./b", "../a", "a/..", "bad dir!", 5} {
		if _, err := ValidateServiceRelativeDirectory(bad, ""); err == nil {
			t.Errorf("%#v accepted", bad)
		}
	}
	if got, err := ValidateServiceRelativeDirectory("Minecraft/Advent of Ascension Plus-2026", ""); err != nil || got == "" {
		t.Error(err)
	}
}

// Documented examples must stay valid (tests/test_docs_contract.py).
func TestDocumentedServiceExamplesAreRuntimeValid(t *testing.T) {
	files, err := filepath.Glob("../../examples/*.backup.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples found: %v", err)
	}
	files = append(files, "../../docs/tests/fixtures/backup.yaml")
	for _, file := range files {
		if _, err := os.Stat(file); err != nil {
			continue
		}
		v, err := config.LoadYAML(file, false)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		m, ok := v.(obj)
		if !ok {
			t.Errorf("%s: not a mapping", file)
			continue
		}
		dir := t.TempDir()
		m["_path"], m["_dir"] = filepath.Join(dir, "backup.yaml"), dir
		if err := ValidateManifest(m); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}
