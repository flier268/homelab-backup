package manifest

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// Tests of the Compose control paths.

func TestComposeRunUsesOnlyExplicitProtectedControls(t *testing.T) {
	runner.SetDockerCommand("/snap/bin/docker")
	t.Cleanup(func() { runner.SetDockerCommand("docker") })
	m := testManifest(t, obj{"compose": obj{"files": list{"compose.yaml"}, "env_file": "compose.env"}})
	dir := m["_dir"].(string)
	envFile := filepath.Join(dir, "compose.env")
	if err := os.WriteFile(envFile, []byte("IMAGE_TAG=stable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COMPOSE_FILE", "/tmp/evil.yaml")
	t.Setenv("COMPOSE_ENV_FILES", "/tmp/evil.env")
	t.Setenv("UNTRUSTED_VALUE", "evil")
	t.Setenv("PATH", "/untrusted-bin:"+os.Getenv("PATH"))
	fake := runnertest.Install(t, &run)
	if _, err := ComposeRun(m, []string{"config"}, runner.Options{Capture: true}, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/snap/bin/docker", "compose", "--project-directory", dir, "--env-file", envFile,
		"-f", filepath.Join(dir, "compose.yaml"), "config",
	}
	call := fake.Calls[0]
	if !reflect.DeepEqual(call.Argv, want) {
		t.Errorf("argv %v, want %v", call.Argv, want)
	}
	if call.Opts.Dir != dir || !call.Opts.Capture || !reflect.DeepEqual(call.Opts.Env, ComposeEnv()) {
		t.Errorf("options %+v", call.Opts)
	}
	path := filepath.SplitList(call.Opts.Env["PATH"])
	if len(path) < 2 || !reflect.DeepEqual(path[len(path)-2:], []string{"/snap/bin", "/var/lib/snapd/snap/bin"}) ||
		strings.Contains(call.Opts.Env["PATH"], "/untrusted-bin") {
		t.Errorf("Compose PATH should include system Snap launchers without inheriting the caller's PATH: %v", path)
	}
	for k := range call.Opts.Env {
		if strings.HasPrefix(k, "COMPOSE_") || k == "UNTRUSTED_VALUE" {
			t.Errorf("environment leaks %s", k)
		}
	}
}

func TestComposeRunRejectsWritableOrSymlinkControls(t *testing.T) {
	m := testManifest(t, nil)
	compose := filepath.Join(m["_dir"].(string), "compose.yaml")
	if err := os.Chmod(compose, 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := ComposeCmd(m)
	wantValueError(t, err, "group/world writable")

	if err := os.Remove(compose); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(m["_dir"].(string)), "outside.yaml")
	if err := os.WriteFile(outside, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, compose); err != nil {
		t.Fatal(err)
	}
	_, err = ComposeCmd(m)
	wantValueError(t, err, "regular file")
}

// The env file holds secrets: ValidateComposeControls refuses any
// group/other bit, while ComposeCmd (also used by restore) accepts a
// readable one as long as it is protected.
func TestValidateComposeControlsRejectsReadableEnvFile(t *testing.T) {
	m := testManifest(t, obj{"compose": obj{"files": list{"compose.yaml"}, "env_file": "compose.env"}})
	envFile := filepath.Join(m["_dir"].(string), "compose.env")
	if err := os.WriteFile(envFile, []byte("TOKEN=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604} {
		if err := os.Chmod(envFile, mode); err != nil {
			t.Fatal(err)
		}
		_, _, err := ValidateComposeControls(m)
		wantValueError(t, err, "group/others")
		if r := errs.Remediation(err); r == nil || !reflect.DeepEqual(r.SuggestedCommand, []string{"sudo", "chmod", "600", "--", envFile}) {
			t.Errorf("%o: remediation %+v", mode, r)
		}
		if _, err := ComposeCmd(m); err != nil {
			t.Errorf("%o: ComposeCmd: %v", mode, err)
		}
	}
	if err := os.Chmod(envFile, 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := ComposeCmd(m)
	wantValueError(t, err, "group/world writable")
	if err := os.Chmod(envFile, 0o600); err != nil {
		t.Fatal(err)
	}
	files, env, err := ValidateComposeControls(m)
	if err != nil || env != envFile || !reflect.DeepEqual(files, []string{filepath.Join(m["_dir"].(string), "compose.yaml")}) {
		t.Fatalf("%v %q %v", files, env, err)
	}
}

func TestMissingEnvFileIsRejectedAndImplicitDotenvIsIgnored(t *testing.T) {
	m := testManifest(t, nil)
	if err := os.WriteFile(filepath.Join(m["_dir"].(string), ".env"), []byte("COMPOSE_FILE=/tmp/evil.yaml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd, err := ComposeCmd(m)
	if err != nil || !reflect.DeepEqual(cmd[4:6], []string{"--env-file", "/dev/null"}) {
		t.Fatalf("%v %v", cmd, err)
	}
	m["compose"] = obj{"env_file": "missing.env"}
	if _, err := ComposeCmd(m); !errs.Is(err, errs.NotFound) {
		t.Fatalf("want FileNotFoundError, got %v", err)
	}
}

func TestComposeModelAndActualVolumeName(t *testing.T) {
	m := testManifest(t, nil)
	dir := m["_dir"].(string)
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: `{"volumes": {"data": {"name": "demo_data"}, "plain": {}}}`}, nil)
	name, err := ActualVolumeName(m, obj{"id": "a", "compose_volume": "data"}, nil)
	if err != nil || name != "demo_data" {
		t.Fatalf("%q %v", name, err)
	}
	want := []string{"docker", "compose", "--project-directory", dir, "--env-file", "/dev/null",
		"-f", filepath.Join(dir, "compose.yaml"), "config", "--format", "json"}
	if !reflect.DeepEqual(fake.Calls[0].Argv, want) || fake.Calls[0].Opts.Dir != dir ||
		!fake.Calls[0].Opts.Capture || !reflect.DeepEqual(fake.Calls[0].Opts.Env, ComposeEnv()) {
		t.Errorf("call %+v", fake.Calls[0])
	}
	model := obj{"volumes": obj{"plain": obj{}, "named": obj{"name": "proj_named"}, "bad": obj{"name": "/etc"}}}
	for item, want := range map[string]string{"named": "proj_named"} {
		if got, err := ActualVolumeName(m, obj{"compose_volume": item}, model); err != nil || got != want {
			t.Errorf("%s: %q %v", item, got, err)
		}
	}
	for _, item := range []obj{{"compose_volume": "plain"}, {"compose_volume": "bad"}, {"compose_volume": "missing"}, {"id": "x"}, {"name": "../x"}} {
		if _, err := ActualVolumeName(m, item, model); !errs.Is(err, errs.Invalid) {
			t.Errorf("%v: %v", item, err)
		}
	}
	if got, err := ActualVolumeName(m, obj{"name": "named_volume", "compose_volume": "ignored"}, nil); err != nil || got != "named_volume" {
		t.Errorf("explicit name: %q %v", got, err)
	}
	if len(fake.Calls) != 1 {
		t.Errorf("docker ran %d times", len(fake.Calls))
	}
}

func TestComposeModelReportsCommandFailureAndBadJSON(t *testing.T) {
	m := testManifest(t, nil)
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"docker"}, ReturnCode: 1, Stderr: "boom"})
	_, err := ComposeModel(m)
	if _, ok := runner.AsCommandError(err); !ok {
		t.Fatalf("want CommandError, got %v", err)
	}
	if s := errOut.String(); !strings.Contains(s, "ERROR: Compose configuration validation failed for service 'demo'") ||
		!strings.Contains(s, "diagnostic hints:") {
		t.Errorf("stderr %q", s)
	}
	fake.Push(runner.Result{Stdout: "not json"}, nil)
	if _, err := ComposeModel(m); !errs.Is(err, errs.Failed) {
		t.Errorf("bad JSON: %v", err)
	}
}

// Tests of manifest selection.

func service(t *testing.T, root, rel, text string) {
	t.Helper()
	writeTree(t, root, map[string]string{rel + "/backup.yaml": text}, nil, nil)
}

func TestManifestWithoutValidServiceRemainsAvailableForValidation(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "Unindexed Service", "version: 1\nname: \"Unindexed Service\"\n")
	values, err := Manifests(cfg, true, nil)
	if err != nil || len(values) != 1 {
		t.Fatalf("%v %v", values, err)
	}
	wantValueError(t, ValidateManifest(values[0]), "missing service")
}

func TestNestedManifestWithSpacedDirectoriesIsDiscoveredByID(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "Minecraft/Advent of Ascension Plus-2026",
		"version: 1\nservice: advent-plus\nname: \"Advent of Ascension Plus-2026\"\n")
	values, err := Manifests(cfg, false, nil)
	selected, err2 := Manifest(cfg, "advent-plus")
	if err != nil || err2 != nil || len(values) != 1 {
		t.Fatalf("%v %v %v", values, err, err2)
	}
	if selected["_relative_dir"] != "Minecraft/Advent of Ascension Plus-2026" || selected["service"] != "advent-plus" {
		t.Errorf("%v", selected)
	}
}

func TestDuplicateIDsAreIsolatedWhileOtherServicesContinue(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "Games/One", "version: 1\nservice: duplicate\nenabled: true\n")
	service(t, root, "Archive/Two", "version: 1\nservice: duplicate\nenabled: false\n")
	service(t, root, "Other/Good", "version: 1\nservice: good\nenabled: true\n")
	var failed []error
	values, err := Manifests(cfg, false, func(_ string, err error) { failed = append(failed, err) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Manifest(cfg, "duplicate"); err == nil || !strings.Contains(err.Error(), "duplicate service ID") {
		t.Errorf("Manifest(duplicate): %v", err)
	}
	if len(values) != 1 || values[0]["service"] != "good" || len(failed) != 2 {
		t.Fatalf("%v %v", values, failed)
	}
	for _, err := range failed {
		if !strings.Contains(err.Error(), "duplicate service ID") {
			t.Error(err)
		}
	}
	if _, err := Manifests(cfg, false, nil); err == nil {
		t.Error("duplicates accepted without an error handler")
	}
}

func TestDirectorySymlinkIsNotFollowedDuringDiscovery(t *testing.T) {
	root, cfg := newRoot(t)
	outside := filepath.Join(filepath.Dir(root), "outside")
	writeTree(t, outside, map[string]string{"Nested/backup.yaml": "version: 1\nservice: outside\n"}, nil, nil)
	if err := os.Chmod(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	values, err := Manifests(cfg, false, nil)
	if err != nil || len(values) != 0 {
		t.Fatalf("%v %v", values, err)
	}
}

func TestInvalidFalseyEnabledIsReportedInsteadOfTreatedAsDisabled(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "zero", "version: 1\nservice: zero\nenabled: 0\n")
	service(t, root, "null", "version: 1\nservice: null\nenabled: null\n")
	var failed []error
	values, err := Manifests(cfg, false, func(_ string, err error) { failed = append(failed, err) })
	if err != nil || len(values) != 0 || len(failed) != 2 {
		t.Fatalf("%v %v %v", values, err, failed)
	}
	for _, err := range failed {
		wantValueError(t, err, "enabled must be boolean")
	}
}

func TestOnlyExactFalseDisablesAManifest(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "disabled", "version: 1\nservice: disabled\nenabled: false\n")
	if values, err := Manifests(cfg, false, nil); err != nil || len(values) != 0 {
		t.Errorf("%v %v", values, err)
	}
	if values, err := Manifests(cfg, true, nil); err != nil || len(values) != 1 {
		t.Errorf("%v %v", values, err)
	}
}

func TestExplicitManifestIgnoresUnrelatedBrokenManifests(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "bad", "- malformed\n")
	service(t, root, "good", "version: 1\nservice: good\n")
	m, err := Manifest(cfg, "good")
	if err != nil || m["service"] != "good" || filepath.Base(filepath.Dir(m["_path"].(string))) != "good" {
		t.Fatalf("%v %v", m, err)
	}
	// A broken leaf named like the service ID does not shadow the real one.
	root, cfg = newRoot(t)
	service(t, root, "good", "- malformed\n")
	service(t, root, "Nested/Friendly Name", "version: 1\nservice: good\n")
	m, err = Manifest(cfg, "good")
	if err != nil || m["_relative_dir"] != "Nested/Friendly Name" {
		t.Fatalf("%v %v", m, err)
	}
}

func TestExplicitManifestRejectsUnsafeNamesAndMismatchedService(t *testing.T) {
	for _, name := range []string{"../outside", "", "bad name"} {
		if _, err := Manifest(types.GlobalConfig{"services_root": "/nonexistent"}, name); !errs.Is(err, errs.Invalid) {
			t.Errorf("%q: %v", name, err)
		}
	}
	root, cfg := newRoot(t)
	service(t, root, "good", "version: 1\nservice: other\n")
	if _, err := Manifest(cfg, "good"); !errs.Is(err, errs.Invalid) {
		t.Errorf("mismatched service accepted: %v", err)
	}
}

func TestBatchScanReportsSymlinkLeafAndWritableDirectory(t *testing.T) {
	root, cfg := newRoot(t)
	if err := os.Mkdir(filepath.Join(root, "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(root), "outside.yaml")
	if err := os.WriteFile(outside, []byte("version: 1\nservice: demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "demo", "backup.yaml")); err != nil {
		t.Fatal(err)
	}
	var failed []error
	values, err := Manifests(cfg, false, func(_ string, err error) { failed = append(failed, err) })
	if err != nil || len(values) != 0 || len(failed) != 1 {
		t.Fatalf("%v %v %v", values, err, failed)
	}
	wantValueError(t, failed[0], "regular file")

	root, cfg = newRoot(t)
	service(t, root, "demo", "version: 1\nservice: demo\n")
	if err := os.Chmod(filepath.Join(root, "demo"), 0o777); err != nil {
		t.Fatal(err)
	}
	failed = nil
	values, err = Manifests(cfg, false, func(_ string, err error) { failed = append(failed, err) })
	if err != nil || len(values) != 0 || len(failed) != 1 || !strings.Contains(failed[0].Error(), "group/world writable") {
		t.Fatalf("%v %v %v", values, err, failed)
	}
}

func TestManifestAtServicesRootIsInvalid(t *testing.T) {
	root, cfg := newRoot(t)
	if err := os.WriteFile(filepath.Join(root, "backup.yaml"), []byte("version: 1\nservice: top\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var failed []error
	values, err := Manifests(cfg, false, func(_ string, err error) { failed = append(failed, err) })
	if err != nil || len(values) != 0 || len(failed) != 1 {
		t.Fatalf("%v %v %v", values, err, failed)
	}
}

func TestParseManifestMatchesTheLoaderWithoutReadingTheFile(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "Games/One", "version: 1\nservice: one\n")
	installed, err := Manifest(cfg, "one")
	if err != nil {
		t.Fatal(err)
	}
	path := installed["_path"].(string)
	candidate, err := ParseManifest(root, path, []byte("version: 1\r\nservice: one\r\nenabled: false\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if candidate["_path"] != path || candidate["_dir"] != installed["_dir"] ||
		candidate["_relative_dir"] != "Games/One" || candidate["enabled"] != false {
		t.Fatalf("%v", candidate)
	}
	for text, want := range map[string]string{
		"version: 1\nenabled: yes please\n": "enabled must be boolean",
		"- a\n":                             "must be a YAML mapping",
		"service: [\n":                      "invalid manifest YAML",
		"\xff":                              "not valid UTF-8",
	} {
		if _, err := ParseManifest(root, path, []byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
	if _, err := ParseManifest(root, filepath.Join(root, "backup.yaml"), []byte("version: 1\n")); err == nil {
		t.Error("a backup.yaml directly in services_root accepted")
	}
}

func TestLocalServicesListsEveryInstalledServiceID(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "Games/One", "version: 1\nservice: duplicate\n")
	service(t, root, "Archive/Two", "version: 1\nservice: duplicate\n")
	service(t, root, "Quiet", "version: 1\nservice: quiet\nenabled: false\n")
	service(t, root, "Broken", "service: [\n")
	got, err := LocalServices(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]bool{"duplicate": true, "quiet": true}) {
		t.Fatalf("%v", got)
	}
}

func TestMissingServicesRootHasNoManifests(t *testing.T) {
	// Disaster recovery on a new host: config.yaml is back, services_root
	// is not created yet.
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := types.GlobalConfig{"services_root": filepath.Join(parent, "stacks")}
	got, err := LocalServices(cfg)
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if m, err := FindManifestAllowMissingRoot(cfg, "web", true); m != nil || err != nil {
		t.Fatalf("%v %v", m, err)
	}
	// The strict lookup still reports the missing directory.
	if _, err := FindManifest(cfg, "web", true); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("FindManifest: %v", err)
	}
	// An unsafe existing parent is still refused.
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalServices(cfg); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("writable parent: %v", err)
	}
	if _, err := FindManifestAllowMissingRoot(cfg, "web", true); err == nil {
		t.Fatal("writable parent accepted")
	}
}

func TestFindManifestAllowMissingRootFindsInstalledManifests(t *testing.T) {
	root, cfg := newRoot(t)
	service(t, root, "web", "version: 1\nservice: web\nenabled: false\n")
	if m, err := FindManifestAllowMissingRoot(cfg, "web", true); err != nil || m["service"] != "web" {
		t.Fatalf("%v %v", m, err)
	}
	if m, err := FindManifestAllowMissingRoot(cfg, "web", false); err != nil || m != nil {
		t.Fatalf("disabled: %v %v", m, err)
	}
}
