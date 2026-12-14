package backup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/types"
)

type validateFixture struct {
	config    types.GlobalConfig
	ms        []types.ServiceManifest
	loadErrs  map[string]error
	missing   map[string]bool
	calls     []string
	runtime   []string
	dockerErr error
	runtimeOf func(types.ServiceManifest) error
	run       *runnertest.Fake
}

// newValidate replaces the collaborators of CmdValidate: control roots and files pass, every
// command is found and Docker is healthy.
func newValidate(t *testing.T, ms ...types.ServiceManifest) *validateFixture {
	root := t.TempDir()
	f := &validateFixture{ms: ms, loadErrs: map[string]error{}, missing: map[string]bool{}}
	f.config = types.GlobalConfig{
		"staging_root": filepath.Join(root, "staging"), "restore_root": filepath.Join(root, "restore"),
		"password_file": filepath.Join(root, "password"), "rclone_config": filepath.Join(root, "rclone.conf"),
		"services_root": root, "volume_helper_image": "helper:local",
	}
	patch(t, &loadManifests, func(_ types.GlobalConfig, includeDisabled bool, onError func(string, error)) ([]types.ServiceManifest, error) {
		if !includeDisabled {
			t.Fatal("cmd_validate must include disabled manifests")
		}
		for path, err := range f.loadErrs {
			onError(path, err)
		}
		return f.ms, nil
	})
	patch(t, &validateControlRoot, func(path string, allowMissing bool) (string, error) {
		f.calls = append(f.calls, "root")
		return path, nil
	})
	patch(t, &validateControlFile, func(path string) (string, error) {
		f.calls = append(f.calls, "file")
		return path, nil
	})
	patch(t, &which, func(name string) bool {
		f.calls = append(f.calls, "which "+name)
		return !f.missing[name]
	})
	patch(t, &validateDockerEnvironment, func() (string, error) {
		f.calls = append(f.calls, "docker-env")
		return "unix:///var/run/docker.sock", f.dockerErr
	})
	patch(t, &volumeHelperImagePresent, func(types.GlobalConfig) (bool, error) {
		f.calls = append(f.calls, "helper-image")
		return true, nil
	})
	patch(t, &volumeHelperDockerfile, func() string { return "" })
	patch(t, &composeModel, func(m types.ServiceManifest) (map[string]any, error) {
		f.calls = append(f.calls, "compose "+str(m["service"]))
		return map[string]any{}, nil
	})
	patch(t, &validateRuntimeSources, func(_ types.GlobalConfig, m types.ServiceManifest, model map[string]any, allowMissing bool) error {
		f.runtime = append(f.runtime, str(m["service"]))
		if (model == nil) == mustDocker(m) || allowMissing != (consistencyMode(m) == "hooks") {
			t.Fatal(model, allowMissing)
		}
		if f.runtimeOf != nil {
			return f.runtimeOf(m)
		}
		return nil
	})
	f.run = runnertest.Install(t, &run)
	return f
}

func mode(name string) map[string]any { return map[string]any{"mode": name} }

func mustDocker(m types.ServiceManifest) bool { return consistencyMode(m) != "files" }

func (f *validateFixture) dockerCalls() []string {
	var out []string
	for _, call := range f.calls {
		if call == "docker-env" || call == "helper-image" || strings.HasPrefix(call, "compose ") || call == "which docker" {
			out = append(out, call)
		}
	}
	return out
}

func summary(t *testing.T, stderr string) []string {
	t.Helper()
	_, after, ok := strings.Cut(stderr, "\nVALIDATION FAILED\n")
	if !ok {
		t.Fatalf("no summary: %q", stderr)
	}
	var items []string
	for _, line := range strings.Split(after, "\n") {
		if strings.HasPrefix(line, "  - ") {
			items = append(items, line)
		}
	}
	return items
}

func TestInvalidManifestDoesNotCreateDockerRequirements(t *testing.T) {
	m := testManifest(t, t.TempDir(), map[string]any{"consistency": mode("invalid")})
	f := newValidate(t, m)
	stdout, stderr := captureOutput(t)
	wantKind(t, CmdValidate(f.config), errs.ExitRequest)
	if slices.Contains(f.calls, "which docker") || len(f.dockerCalls()) != 0 || len(f.run.Calls) != 0 || len(f.runtime) != 0 {
		t.Fatal(f.calls)
	}
	if !strings.Contains(stdout.String(), "\n== Validating demo (") || strings.Count(stderr.String(), "ERROR: ") != 1 ||
		len(summary(t, stderr.String())) != 1 {
		t.Fatalf("%q %q", stdout, stderr)
	}
}

func TestValidateFilesOnlyRuntimeNeverCallsDocker(t *testing.T) {
	m := testManifest(t, t.TempDir(), map[string]any{"consistency": mode("files"), "sources": map[string]any{
		"paths": []any{map[string]any{"id": "data", "path": "data"}}, "volumes": []any{},
	}})
	f := newValidate(t, m)
	f.missing["docker"] = true
	stdout, _ := captureOutput(t)
	must(t, CmdValidate(f.config))
	if len(f.dockerCalls()) != 0 || len(f.run.Calls) != 0 || !slices.Equal(f.runtime, []string{"demo"}) {
		t.Fatal(f.calls, f.runtime)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if !strings.HasPrefix(lines[0], "== Validating demo (") || !strings.HasPrefix(lines[1], "OK: demo (") ||
		lines[len(lines)-1] != "OK: 1 service manifest(s) validated" {
		t.Fatalf("%q", lines)
	}
}

// Order checked against parity/golden/validate-ok-docker.txt: Docker
// environment, docker compose version, helper image, then the Compose
// model per service.
func TestValidateDockerModeRetainsDockerPreflight(t *testing.T) {
	m := testManifest(t, t.TempDir(), nil)
	f := newValidate(t, m)
	captureOutput(t)
	must(t, CmdValidate(f.config))
	want := []string{"which docker", "which docker", "docker-env", "helper-image", "compose demo"}
	if !slices.Equal(f.dockerCalls(), want) {
		t.Fatal(f.calls)
	}
	if got := f.run.Argvs(); len(got) != 1 || !slices.Equal(got[0], []string{"docker", "compose", "version"}) {
		t.Fatal(got)
	}
	checks := slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return c != "root" && c != "file" })
	if !slices.Equal(checks, []string{"root", "root", "file", "file"}) {
		t.Fatal(f.calls)
	}
}

// parity/golden/validate-docker-endpoint-tcp.txt and
// validate-staging-root-missing.txt: these problems only reach the
// summary, without an ERROR: line.
func TestEnvironmentProblemsAreSummarisedWithoutErrorLines(t *testing.T) {
	m := testManifest(t, t.TempDir(), nil)
	f := newValidate(t, m)
	f.dockerErr = errs.Failedf("only a local rootful Docker Unix socket is supported")
	f.missing["rclone"] = true
	patch(t, &validateControlRoot, func(string, bool) (string, error) { return "", errs.Invalidf("control root does not exist") })
	patch(t, &validateControlFile, func(string) (string, error) { return "", errs.New(errs.Permission, "unsafe") })
	patch(t, &volumeHelperImagePresent, func(types.GlobalConfig) (bool, error) { return false, nil })
	stdout, stderr := captureOutput(t)
	wantKind(t, CmdValidate(f.config), errs.ExitRequest)
	if strings.Contains(stderr.String(), "ERROR: ") || !strings.Contains(stdout.String(), "OK: demo (") {
		t.Fatalf("%q", stderr)
	}
	// staging_root, restore_root, rclone, Docker, helper image, two files.
	if items := summary(t, stderr.String()); len(items) != 7 || !strings.HasPrefix(items[2], "  - missing command: rclone") {
		t.Fatalf("%q", items)
	}
}

func TestMissingHelperImageWithReleaseDockerfileIsAWarning(t *testing.T) {
	f := newValidate(t, testManifest(t, t.TempDir(), nil))
	patch(t, &volumeHelperImagePresent, func(types.GlobalConfig) (bool, error) { return false, nil })
	patch(t, &volumeHelperDockerfile, func() string { return "/release/Dockerfile.volume-rsync" })
	_, stderr := captureOutput(t)
	must(t, CmdValidate(f.config))
	if strings.Count(stderr.String(), "WARNING: ") != 1 {
		t.Fatalf("%q", stderr)
	}
}

// validate reports a group/other-readable env file before running Compose.
func TestValidateRejectsReadableEnvFile(t *testing.T) {
	m := testManifest(t, t.TempDir(), map[string]any{"compose": map[string]any{"env_file": "compose.env"}})
	env := filepath.Join(str(m["_dir"]), "compose.env")
	must(t, os.WriteFile(env, []byte("TOKEN=secret\n"), 0o644))
	f := newValidate(t, m)
	_, stderr := captureOutput(t)
	wantKind(t, CmdValidate(f.config), errs.ExitRequest)
	if slices.Contains(f.calls, "compose demo") || !strings.Contains(stderr.String(), "group/others") || !strings.Contains(stderr.String(), "chmod 600") {
		t.Fatalf("%v %q", f.calls, stderr)
	}
}

// parity/golden/validate-docker-compose-failure.txt.
func TestComposeFailuresAreSummarised(t *testing.T) {
	f := newValidate(t, testManifest(t, t.TempDir(), nil))
	f.run.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"docker", "compose", "version"}, ReturnCode: 1})
	patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) {
		return nil, &runner.CommandError{Cmd: []string{"docker", "compose", "config"}, ReturnCode: 15}
	})
	stdout, stderr := captureOutput(t)
	wantKind(t, CmdValidate(f.config), errs.ExitRequest)
	items := summary(t, stderr.String())
	if len(items) != 2 || items[0] != "  - docker compose version failed" || !strings.HasSuffix(items[1], ": Docker Compose configuration failed") ||
		strings.Contains(stdout.String(), "OK: ") {
		t.Fatalf("%q %q", items, stdout)
	}
}

// parity/golden/validate-missing-required-source.txt and
// validate-manifest-schema-errors.txt: runtime and schema problems print
// an ERROR: line and a summary item each; load errors come first.
func TestManifestProblemsAreReportedInOrder(t *testing.T) {
	root := t.TempDir()
	bad := testManifest(t, filepath.Join(root, "a"), map[string]any{"service": "a-bad", "retention": map[string]any{}})
	good := testManifest(t, filepath.Join(root, "b"), map[string]any{"service": "b-missing"})
	f := newValidate(t, bad, good)
	f.loadErrs["/srv/k-enabled/backup.yaml"] = errs.Invalidf("enabled must be a boolean")
	f.runtimeOf = func(m types.ServiceManifest) error { return errs.Invalidf("missing required source: /data") }
	_, stderr := captureOutput(t)
	wantKind(t, CmdValidate(f.config), errs.ExitRequest)
	errorsLines := 0
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(line, "ERROR: ") {
			errorsLines++
		}
	}
	items := summary(t, stderr.String())
	if errorsLines != 3 || len(items) != 3 || !strings.Contains(items[0], "k-enabled") ||
		!strings.Contains(items[1], "a-bad") || !strings.Contains(items[2], "b-missing") {
		t.Fatalf("%q", stderr)
	}
	if !slices.Equal(f.runtime, []string{"b-missing"}) {
		t.Fatal(f.runtime)
	}
}

func TestNoEnabledManifestIsAProblem(t *testing.T) {
	f := newValidate(t, testManifest(t, t.TempDir(), map[string]any{"enabled": false}))
	stdout, stderr := captureOutput(t)
	wantKind(t, CmdValidate(f.config), errs.ExitRequest)
	if items := summary(t, stderr.String()); len(items) != 1 || !strings.Contains(stdout.String(), "OK: demo (") {
		t.Fatalf("%q", items)
	}
}

func TestSnapshotModeRequiresBtrfsTools(t *testing.T) {
	f := newValidate(t, testManifest(t, t.TempDir(), map[string]any{"consistency": mode("snapshot")}))
	f.missing["findmnt"] = true
	_, stderr := captureOutput(t)
	wantKind(t, CmdValidate(f.config), errs.ExitRequest)
	if items := summary(t, stderr.String()); len(items) != 1 || !strings.Contains(items[0], "demo") || len(f.runtime) != 0 {
		t.Fatalf("%q", items)
	}
	// A schema-valid manifest still makes Docker required.
	if !slices.Contains(f.calls, "docker-env") {
		t.Fatal(f.calls)
	}
}

// parity/golden/validate-action-executable-missing.txt and
// validate-action-unknown-user.txt, with the real identity and executable
// checks.
func TestActionUserAndExecutableAreChecked(t *testing.T) {
	cases := []struct {
		action map[string]any
		ok     bool
	}{
		{map[string]any{"name": "dump", "run_as": "0:0", "command": []any{"/usr/bin/true"}}, true},
		{map[string]any{"name": "dump", "run_as": "0:0", "command": []any{"/nonexistent/tool"}}, false},
		{map[string]any{"name": "dump", "run_as": "no-such-user-xyz", "command": []any{"/usr/bin/true"}}, false},
	}
	for i, c := range cases {
		m := testManifest(t, t.TempDir(), map[string]any{"consistency": mode("files"),
			"actions": map[string]any{"backup": map[string]any{"before": []any{c.action}}}})
		f := newValidate(t, m)
		_, stderr := captureOutput(t)
		err := CmdValidate(f.config)
		if c.ok != (err == nil) {
			t.Fatalf("%d: %v %q", i, err, stderr)
		}
	}
}

func TestRcloneIsRequiredOnlyForRcloneRepositories(t *testing.T) {
	f := newValidate(t, testManifest(t, t.TempDir(), nil))
	delete(f.config, "rclone_config")
	f.config["repository"] = "sftp:backup@nas:/restic"
	f.missing["rclone"] = true
	_, stderr := captureOutput(t)
	must(t, CmdValidate(f.config))
	if slices.Contains(f.calls, "which rclone") {
		t.Fatalf("rclone looked up for an sftp repository: %v (%q)", f.calls, stderr)
	}

	f.config["repository"] = "rclone:remote:restic"
	stdout, stderr := captureOutput(t)
	wantKind(t, CmdValidate(f.config), errs.ExitRequest)
	items := summary(t, stderr.String())
	if !slices.ContainsFunc(items, func(s string) bool { return strings.Contains(s, "uses rclone but rclone_config is not set") }) {
		t.Fatalf("%q %q", items, stdout)
	}
}
