package storage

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

var helperConfig = types.GlobalConfig{"volume_helper_image": "helper"}

// RuntimeValidationTests (tests/test_storage.py)

func TestRestoreVolumeMapsComposeDriverOptionsAndLabels(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "demo_db\n"}, nil)
	fake.Push(runner.Result{Stdout: `[{"Name": "demo_db", "Driver": "custom-driver",
		"Options": {"device": "/dev/example", "mode": "rw"},
		"Labels": {"example.owner": "database", "com.docker.compose.project": "demo",
			"com.docker.compose.volume": "db", "io.homelab-backup.service": "demo",
			"io.homelab-backup.source": "db", "io.homelab-backup.operation": "operation"}}]`}, nil)
	err := CreateRestoreVolume("demo_db", "demo", src("id", "db", "compose_volume", "db"), RestoreVolumeOptions{
		ProjectName: "demo", OperationID: "operation", Driver: "custom-driver",
		DriverOpts: map[string]any{"mode": "rw", "device": "/dev/example"},
		Labels:     map[string]any{"example.owner": "database"},
	})
	must(t, err)
	want := [][]string{{
		"docker", "volume", "create",
		"--driver", "custom-driver",
		"--opt", "device=/dev/example",
		"--opt", "mode=rw",
		"--label", "example.owner=database",
		"--label", "io.homelab-backup.service=demo",
		"--label", "io.homelab-backup.source=db",
		"--label", "io.homelab-backup.operation=operation",
		"--label", "com.docker.compose.project=demo",
		"--label", "com.docker.compose.volume=db",
		"demo_db",
	}, {"docker", "volume", "inspect", "demo_db"}}
	if !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatalf("argv %q", fake.Argvs())
	}
}

func TestRestoreVolumeIsJournaledBeforeOwnershipInspection(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "demo_db\n"}, nil)
	fake.Push(runner.Result{}, errs.Runtime("inspect failed"))
	var journal []string
	err := CreateRestoreVolume("demo_db", "demo", src("id", "db"), RestoreVolumeOptions{
		OperationID: "operation", OnCreated: func(name string) { journal = append(journal, name) },
	})
	wantKind(t, err, errs.RuntimeError)
	if !reflect.DeepEqual(journal, []string{"demo_db"}) {
		t.Fatal(journal)
	}
}

func TestRestoreVolumeMustCarryThisOperationsLabel(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "demo_db\n"}, nil)
	fake.Push(runner.Result{Stdout: `[{"Labels": {"io.homelab-backup.service": "demo",
		"io.homelab-backup.source": "db", "io.homelab-backup.operation": "another-operation"}}]`}, nil)
	err := CreateRestoreVolume("demo_db", "demo", src("id", "db"), RestoreVolumeOptions{OperationID: "this-operation"})
	wantKind(t, err, errs.RuntimeError)
	for _, argv := range fake.Argvs() {
		if strings.Join(argv[:3], " ") == "docker volume rm" {
			t.Fatal("removed a volume it does not own")
		}
	}
}

func TestUnexpectedVolumeCreateResultRemovesTheNewVolume(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "unexpected\n"}, nil)
	fake.Push(runner.Result{}, nil)
	err := CreateRestoreVolume("demo_db", "demo", src("id", "db"), RestoreVolumeOptions{})
	wantKind(t, err, errs.RuntimeError)
	if got := fake.Argvs()[1]; !reflect.DeepEqual(got, []string{"docker", "volume", "rm", "demo_db"}) {
		t.Fatal(got)
	}
}

func TestRestoreVolumeRejectsInvalidModelValues(t *testing.T) {
	cases := []RestoreVolumeOptions{
		{Driver: ""}, {Driver: 3},
		{DriverOpts: []any{}}, {DriverOpts: map[string]any{"a": 1}},
		{Labels: map[string]any{"": "x"}},
	}
	for _, opts := range cases {
		fake := runnertest.Install(t, &run)
		err := CreateRestoreVolume("demo_db", "demo", src("id", "db"), opts)
		wantKind(t, err, errs.ValueError)
		if len(fake.Calls) != 0 {
			t.Fatal(fake.Argvs())
		}
	}
	fake := runnertest.Install(t, &run)
	err := CreateRestoreVolume("demo_db", "demo", src("id", "db", "compose_volume", "db"), RestoreVolumeOptions{})
	wantKind(t, err, errs.ValueError) // Compose volume without a project name
	if len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

func TestDockerEnvironmentRejectsEndpointOverrides(t *testing.T) {
	for _, variable := range []string{"DOCKER_HOST", "DOCKER_CONTEXT"} {
		t.Run(variable, func(t *testing.T) {
			t.Setenv(variable, "attacker-controlled")
			fake := runnertest.Install(t, &run)
			_, err := ValidateDockerEnvironment()
			wantKind(t, err, errs.RuntimeError)
			if !strings.Contains(err.Error(), variable) || len(fake.Calls) != 0 {
				t.Fatal(err, fake.Argvs())
			}
		})
	}
}

func TestDockerEnvironmentRequiresLocalRootfulUnixSocket(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	for _, c := range [][2]string{
		{`"tcp://host:2375"`, `[]`},
		{`"unix:///run/user/1000/docker.sock"`, `[]`},
		{`"unix:///var/run/docker.sock"`, `["name=rootless"]`},
		{`not json`, `[]`},
		{`null`, `[]`},
	} {
		fake := runnertest.Install(t, &run)
		fake.Push(runner.Result{Stdout: c[0]}, nil)
		fake.Push(runner.Result{Stdout: c[1]}, nil)
		_, err := ValidateDockerEnvironment()
		wantKind(t, err, errs.RuntimeError)
	}
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "\"unix:///var/run/docker.sock\"\n"}, nil)
	fake.Push(runner.Result{Stdout: `["name=seccomp,profile=builtin"]`}, nil)
	endpoint, err := ValidateDockerEnvironment()
	must(t, err)
	want := [][]string{
		{"docker", "context", "inspect", "--format", "{{json .Endpoints.docker.Host}}"},
		{"docker", "info", "--format", "{{json .SecurityOptions}}"},
	}
	if endpoint != "unix:///var/run/docker.sock" || !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatal(endpoint, fake.Argvs())
	}
}

func TestRequiredPathMustExist(t *testing.T) {
	m := withSources(t, t.TempDir(), []any{src("id", "data", "path", "missing")}, nil)
	err := ValidateRuntimeSources(types.GlobalConfig{}, m, map[string]any{}, false)
	wantKind(t, err, errs.ValueError)
	// hooks mode tolerates a missing path; an optional source is skipped.
	must(t, ValidateRuntimeSources(types.GlobalConfig{}, m, map[string]any{}, true))
	m = withSources(t, t.TempDir(), []any{src("id", "data", "path", "missing", "required", false)}, nil)
	must(t, ValidateRuntimeSources(types.GlobalConfig{}, m, map[string]any{}, false))
}

func TestRuntimeValidationRejectsIncludeForFileAndSymlinkSources(t *testing.T) {
	root := t.TempDir()
	stack := filepath.Join(root, "demo")
	must(t, os.Mkdir(stack, 0o755))
	must(t, os.WriteFile(filepath.Join(stack, "file"), []byte("payload"), 0o644))
	must(t, os.Symlink("file", filepath.Join(stack, "link")))
	for _, name := range []string{"file", "link"} {
		m := withSources(t, root, []any{src("id", name, "path", name, "include", []any{"payload/**"})}, nil)
		wantKind(t, ValidateRuntimeSources(types.GlobalConfig{}, m, map[string]any{}, false), errs.ValueError)
	}
}

func TestDeclaredVolumeIsInspected(t *testing.T) {
	m := withSources(t, t.TempDir(), nil, []any{src("id", "db", "name", "demo-db")})
	fake := runnertest.Install(t, &run)
	must(t, ValidateRuntimeSources(types.GlobalConfig{}, m, map[string]any{}, false))
	if !reflect.DeepEqual(fake.Argvs(), [][]string{{"docker", "volume", "inspect", "demo-db"}}) {
		t.Fatal(fake.Argvs())
	}
	if !fake.Calls[0].Opts.Capture {
		t.Fatal("inspect must be captured")
	}
}

func TestMissingRequiredVolumeIsRefusedByRuntimeValidation(t *testing.T) {
	m := withSources(t, t.TempDir(), nil, []any{src("id", "db", "name", "missing-db")})
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, noSuchVolumeError("missing-db"))
	wantKind(t, ValidateRuntimeSources(types.GlobalConfig{}, m, map[string]any{}, false), errs.RuntimeError)
}

func resolve(t *testing.T, m types.ServiceManifest) []ResolvedVolume {
	t.Helper()
	resolved, err := ResolvedVolumeSources(m, map[string]any{})
	must(t, err)
	return resolved
}

func TestMissingRequiredVolumeAbortsBeforeDockerRun(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, nil, []any{src("id", "db", "name", "missing-db")})
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, noSuchVolumeError("missing-db"))
	_, err := SyncVolumes(helperConfig, filepath.Join(root, "stage"), resolve(t, m), false, SyncOptions{})
	wantKind(t, err, errs.RuntimeError)
	if !reflect.DeepEqual(fake.Argvs(), [][]string{{"docker", "volume", "inspect", "missing-db"}}) {
		t.Fatal(fake.Argvs())
	}
}

func TestMissingOptionalVolumeIsSkipped(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, nil, []any{src("id", "db", "name", "missing-db", "required", false)})
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, noSuchVolumeError("missing-db"))
	var out bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &bytes.Buffer{}))
	entries, err := SyncVolumes(helperConfig, filepath.Join(root, "stage"), resolve(t, m), false, SyncOptions{
		WriterMap: map[string][]string{"db": {"abc"}},
	})
	must(t, err)
	name := "missing-db"
	want := []VolumeEntry{{ID: "db", Name: &name, ActualName: name, Present: false, CaptureMethod: "quiesced-copy"}}
	if len(fake.Calls) != 1 || !reflect.DeepEqual(entries, want) {
		t.Fatalf("%d calls, %+v", len(fake.Calls), entries)
	}
	if out.String() != "SKIP: optional Docker volume is unavailable: missing-db\n" {
		t.Fatalf("%q", out.String())
	}
}

func TestOptionalVolumeDoesNotHideDockerFailure(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, nil, []any{src("id", "db", "name", "demo-db", "required", false)})
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, &runner.CommandError{
		Cmd: []string{"docker", "volume", "inspect", "demo-db"}, ReturnCode: 1,
		Stderr: "permission denied while trying to connect to the Docker daemon socket",
	})
	_, err := SyncVolumes(helperConfig, filepath.Join(root, "stage"), resolve(t, m), false, SyncOptions{})
	if _, ok := runner.AsCommandError(err); !ok {
		t.Fatal(err)
	}
}

func TestDockerStartFailureIsNotAMissingVolume(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, errs.OSErrorFor(2, "docker"))
	if _, err := DockerVolumeExists("x"); !errs.Is(err, errs.FileNotFoundError) {
		t.Fatal(err)
	}
	fake = runnertest.Install(t, &run)
	fake.Push(runner.Result{}, errs.OSErrorFor(2, "docker"))
	if _, err := VolumeHelperImagePresent(helperConfig); !errs.Is(err, errs.FileNotFoundError) {
		t.Fatal(err)
	}
}

func TestDuplicateResolvedVolumesAreRejected(t *testing.T) {
	m := withSources(t, t.TempDir(), nil, []any{
		src("id", "direct", "name", "project_db"), src("id", "logical", "compose_volume", "db"),
	})
	model := map[string]any{"volumes": map[string]any{"db": map[string]any{"name": "project_db"}}}
	fake := runnertest.Install(t, &run)
	wantKind(t, ValidateRuntimeSources(types.GlobalConfig{}, m, model, false), errs.ValueError)
	if len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

func TestComposeResolvedVolumeNameCannotBeAHostPath(t *testing.T) {
	m := withSources(t, t.TempDir(), nil, []any{src("id", "db", "compose_volume", "db")})
	model := map[string]any{"volumes": map[string]any{"db": map[string]any{"name": "/etc"}}}
	fake := runnertest.Install(t, &run)
	wantKind(t, ValidateRuntimeSources(types.GlobalConfig{}, m, model, false), errs.ValueError)
	if len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

// Argv checked against parity/golden/backup-external-volumes.txt.
func TestVolumeHelperUsesExplicitNamedVolumeMount(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	must(t, os.Mkdir(stage, 0o700))
	m := withSources(t, root, nil, []any{src("id", "db", "name", "demo-db", "exclude", []any{"*.tmp"})})
	fake := runnertest.Install(t, &run)
	var seen []string
	entries, err := SyncVolumes(helperConfig, stage, resolve(t, m), false, SyncOptions{
		BeforeCopy:     func(source map[string]any) error { seen = append(seen, str(source["id"])); return nil },
		CaptureMethods: map[string]string{"db": "best-effort"},
		WriterMap:      map[string][]string{"db": {"bbb222"}},
	})
	must(t, err)
	dst := filepath.Join(stage, "volumes", "db")
	want := [][]string{
		{"docker", "volume", "inspect", "demo-db"},
		{"docker", "run", "--rm", "--network", "none",
			"--mount", "type=volume,src=demo-db,dst=/src,readonly",
			"--mount", "type=bind,src=" + dst + ",dst=/dst",
			"helper", "rsync", "-aHAX", "--numeric-ids", "--delete", "--exclude", "*.tmp", "/src/", "/dst/"},
	}
	if !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatalf("%q", fake.Argvs())
	}
	if fake.Calls[1].Opts.Capture || fake.Calls[1].Opts.NoCheck {
		t.Fatal("copy must be checked and not captured")
	}
	name := "demo-db"
	wantEntries := []VolumeEntry{{ID: "db", Name: &name, ActualName: name, Present: true,
		CaptureMethod: "best-effort", Writers: []string{"bbb222"}}}
	if !reflect.DeepEqual(entries, wantEntries) || !reflect.DeepEqual(seen, []string{"db"}) {
		t.Fatalf("%+v %v", entries, seen)
	}
	if info, err := os.Lstat(dst); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatal(info, err)
	}
}

func TestPreResolvedVolumeNameIsRevalidatedAtDockerBoundary(t *testing.T) {
	stage := filepath.Join(t.TempDir(), "stage")
	must(t, os.MkdirAll(filepath.Join(stage, "volumes", "db"), 0o700))
	fake := runnertest.Install(t, &run)
	_, err := SyncVolumes(helperConfig, stage, []ResolvedVolume{{Source: src("id", "db", "name", "demo-db"), Name: "/etc"}}, true, SyncOptions{})
	wantKind(t, err, errs.ValueError)
	if len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

func TestVolumeRestoreRevalidatesStagedDirectoryWithoutFollowingLinks(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	referent := filepath.Join(root, "referent")
	must(t, os.Mkdir(referent, 0o700))
	must(t, os.MkdirAll(filepath.Join(stage, "volumes"), 0o700))
	must(t, os.Symlink(referent, filepath.Join(stage, "volumes", "db")))
	fake := runnertest.Install(t, &run)
	resolved := []ResolvedVolume{{Source: src("id", "db", "name", "demo-db"), Name: "demo-db"}}
	_, err := SyncVolumes(helperConfig, stage, resolved, true, SyncOptions{})
	wantKind(t, err, errs.RuntimeError)
	if len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

// tests/test_restore_apply.py, the cases that call storage.sync_volumes.

func TestMissingVolumeSourceNeverRunsDocker(t *testing.T) {
	root := filepath.Join(t.TempDir(), "restore")
	must(t, os.Mkdir(root, 0o700))
	fake := runnertest.Install(t, &run)
	resolved := []ResolvedVolume{{Source: src("id", "db", "name", "demo-db"), Name: "demo-db"}}
	_, err := SyncVolumes(helperConfig, root, resolved, true, SyncOptions{})
	wantKind(t, err, errs.RuntimeError)
	if len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

func TestVolumeRestoreRejectsStagedSymlink(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "restore")
	referent := filepath.Join(base, "host-data")
	must(t, os.Mkdir(referent, 0o700))
	must(t, os.MkdirAll(filepath.Join(root, "volumes"), 0o700))
	must(t, os.Symlink(referent, filepath.Join(root, "volumes", "db")))
	fake := runnertest.Install(t, &run)
	resolved := []ResolvedVolume{{Source: src("id", "db", "name", "demo-db"), Name: "demo-db"}}
	_, err := SyncVolumes(helperConfig, root, resolved, true, SyncOptions{})
	wantKind(t, err, errs.RuntimeError)
	if len(fake.Calls) != 0 {
		t.Fatal(fake.Argvs())
	}
}

// Argv checked against parity/golden/apply-rebuild.txt and
// restore-apply-docker-existing.txt.
func TestVolumeRestorePreservesExcludedTargets(t *testing.T) {
	root := filepath.Join(t.TempDir(), "restore")
	must(t, os.MkdirAll(filepath.Join(root, "volumes", "db"), 0o700))
	fake := runnertest.Install(t, &run)
	resolved := []ResolvedVolume{{Source: src("id", "db", "name", "demo-db", "exclude", []any{"cache/**"}), Name: "demo-db"}}
	entries, err := SyncVolumes(helperConfig, root, resolved, true, SyncOptions{})
	must(t, err)
	want := [][]string{{"docker", "run", "--rm", "--network", "none",
		"--mount", "type=volume,src=demo-db,dst=/dst",
		"--mount", "type=bind,src=" + filepath.Join(root, "volumes", "db") + ",dst=/src,readonly",
		"helper", "rsync", "-aHAX", "--numeric-ids", "--delete", "--exclude", "cache/**", "/src/", "/dst/"}}
	if !reflect.DeepEqual(fake.Argvs(), want) || len(entries) != 0 {
		t.Fatalf("%q %v", fake.Argvs(), entries)
	}
}

// EnsureHelperImageTests (tests/test_helper_image.py)

const helperTag = "homelab/volume-rsync:release.test"

func TestPresentImageIsNotRebuilt(t *testing.T) {
	fake := runnertest.Install(t, &run)
	image, err := EnsureVolumeHelperImage(types.GlobalConfig{"volume_helper_image": helperTag})
	must(t, err)
	if image != helperTag || !reflect.DeepEqual(fake.Argvs(), [][]string{{"docker", "image", "inspect", helperTag}}) ||
		!fake.Calls[0].Opts.Capture {
		t.Fatal(image, fake.Calls)
	}
}

// Argv checked against parity/golden/backup-helper-image-rebuild.txt.
func TestMissingImageIsRebuiltFromBundledDockerfile(t *testing.T) {
	dockerfile := filepath.Join(t.TempDir(), "Dockerfile.volume-rsync")
	must(t, os.WriteFile(dockerfile, []byte("FROM scratch\n"), 0o644))
	t.Setenv(HelperDockerfileEnv, dockerfile)
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"docker"}, ReturnCode: 1, Stderr: "No such image"})
	fake.Push(runner.Result{}, nil)
	var errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&bytes.Buffer{}, &errOut))
	_, err := EnsureVolumeHelperImage(types.GlobalConfig{"volume_helper_image": helperTag})
	must(t, err)
	build := fake.Argvs()[1]
	if len(fake.Calls) != 2 || !reflect.DeepEqual(build[:6], []string{"docker", "build", "--tag", helperTag, "--file", dockerfile}) {
		t.Fatal(fake.Argvs())
	}
	if !strings.HasPrefix(filepath.Base(build[6]), "homelab-backup-helper-") {
		t.Fatal(build[6])
	}
	if _, err := os.Stat(build[6]); !os.IsNotExist(err) {
		t.Fatal("build context was not removed")
	}
	if !strings.HasPrefix(errOut.String(), "WARNING: ") || !strings.Contains(errOut.String(), "rebuilding") {
		t.Fatal(errOut.String())
	}
}

func TestMissingImageWithoutDockerfileFailsWithRemediation(t *testing.T) {
	t.Setenv(HelperDockerfileEnv, "")
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"docker"}, ReturnCode: 1, Stderr: "no"})
	_, err := EnsureVolumeHelperImage(types.GlobalConfig{"volume_helper_image": helperTag})
	wantKind(t, err, errs.RuntimeError)
	if !strings.Contains(err.Error(), "install.sh") {
		t.Fatal(err)
	}
}

func TestRelativeDockerfileEnvIsIgnored(t *testing.T) {
	t.Setenv(HelperDockerfileEnv, "Dockerfile.volume-rsync")
	if got := VolumeHelperDockerfile(); got != "" {
		t.Fatal(got)
	}
	t.Setenv(HelperDockerfileEnv, t.TempDir()) // a directory is not a Dockerfile
	if got := VolumeHelperDockerfile(); got != "" {
		t.Fatal(got)
	}
}

// Docker writer detection; argv and echo checked against
// parity/golden/backup-live-mode-writers.txt and backup-stop-mode.txt.

func TestWriterMapsQueryEachSourceWithEchoedUncheckedCommands(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "tree", "path", "data")}, []any{src("id", "db", "name", "live_db")})
	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		if argv[1] == "ps" {
			return runner.Result{Stdout: "aaa111\n"}, nil
		}
		return runner.Result{Stdout: `[{"Id": "aaa111", "Mounts": [
			{"Type": "bind", "Source": "` + filepath.Join(root, "demo", "data") + `", "RW": true},
			{"Type": "volume", "Name": "other", "RW": true}]}]`}, nil
	}
	paths, volumes, err := DockerWriterMaps(m, resolve(t, m))
	must(t, err)
	if !reflect.DeepEqual(paths, map[string][]string{"tree": {"aaa111"}}) || len(volumes) != 0 {
		t.Fatal(paths, volumes)
	}
	want := [][]string{{"docker", "ps", "-q"}, {"docker", "inspect", "aaa111"}, {"docker", "ps", "-q"}, {"docker", "inspect", "aaa111"}}
	if !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatalf("%q", fake.Argvs())
	}
	for _, call := range fake.Calls {
		if !reflect.DeepEqual(call.Opts, runner.Options{Capture: true, NoCheck: true}) {
			t.Fatalf("%+v", call.Opts)
		}
	}
}

func TestNoDockerWritersRefusesRunningProjectAndMountedSources(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "tree", "path", "data")}, nil)
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "c1\nc2\n"}, nil)
	err := ValidateNoDockerWriters(m, "webproj", nil, true)
	wantKind(t, err, errs.RuntimeError)
	if !reflect.DeepEqual(fake.Argvs(), [][]string{{"docker", "ps", "-q", "--filter", "label=com.docker.compose.project=webproj"}}) {
		t.Fatal(fake.Argvs())
	}

	fake = runnertest.Install(t, &run)
	fake.Push(runner.Result{}, nil)
	fake.Push(runner.Result{}, nil)
	must(t, ValidateNoDockerWriters(m, "webproj", nil, true))
	if !reflect.DeepEqual(fake.Argvs()[1], []string{"docker", "ps", "-q"}) {
		t.Fatal(fake.Argvs())
	}

	fake = runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "a\n"}, nil)
	fake.Push(runner.Result{Stdout: `[{"Id": "a", "Mounts": [{"Type": "bind", "Source": "` +
		filepath.Join(root, "demo", "data", "x") + `", "RW": true}]}]`}, nil)
	wantKind(t, ValidateNoDockerWriters(m, "webproj", nil, false), errs.RuntimeError)
}

func TestDockerProjectContainersIncludeStopped(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "a b\n"}, nil)
	ids, err := DockerProjectContainers("web", true)
	must(t, err)
	if !reflect.DeepEqual(ids, []string{"a", "b"}) ||
		!reflect.DeepEqual(fake.Argvs()[0], []string{"docker", "ps", "-a", "-q", "--filter", "label=com.docker.compose.project=web"}) {
		t.Fatal(ids, fake.Argvs())
	}
}

func TestValidateVolumeIdentityChecksComposeLabels(t *testing.T) {
	inspect := `[{"Labels": {"com.docker.compose.project": "web", "com.docker.compose.volume": "db"}}]`
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: inspect}, nil)
	_, err := ValidateVolumeIdentity("web_db", "web", "db")
	must(t, err)
	fake.Push(runner.Result{Stdout: inspect}, nil)
	_, err = ValidateVolumeIdentity("web_db", "other", "db")
	wantKind(t, err, errs.RuntimeError)
	fake.Push(runner.Result{Stdout: `[{"Labels": null}]`}, nil)
	_, err = ValidateVolumeIdentity("named", "web", "")
	must(t, err)
	fake.Push(runner.Result{Stdout: `[]`}, nil)
	_, err = DockerVolumeDetails("named")
	wantKind(t, err, errs.RuntimeError)
}

// Argv checked against parity/golden/backup-stop-mode.txt.
func TestEstimateVolumeSourceUsesLargerDuFigure(t *testing.T) {
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, nil)
	fake.Push(runner.Result{Stdout: "8192\t/src\n"}, nil)
	fake.Push(runner.Result{Stdout: "10000\t/src\n"}, nil)
	size, err := EstimateVolumeSource(helperConfig, src("id", "db"), "dbdata")
	must(t, err)
	base := []string{"docker", "run", "--rm", "--network", "none", "--mount", "type=volume,src=dbdata,dst=/src,readonly",
		"helper", "du", "-s", "-B1", "-x"}
	want := [][]string{{"docker", "volume", "inspect", "dbdata"}, append(base[:12:12], "/src"), append(base[:12:12], "--apparent-size", "/src")}
	if size != 10000 || !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatalf("%d %q", size, fake.Argvs())
	}

	fake = runnertest.Install(t, &run)
	fake.Push(runner.Result{}, nil)
	fake.Push(runner.Result{Stdout: "-5 /src\n"}, nil)
	_, err = EstimateVolumeSource(helperConfig, src("id", "db"), "dbdata")
	wantKind(t, err, errs.RuntimeError)

	fake = runnertest.Install(t, &run)
	fake.Push(runner.Result{}, noSuchVolumeError("gone"))
	size, err = EstimateVolumeSource(helperConfig, src("id", "db", "required", false), "gone")
	if err != nil || size != 0 || len(fake.Calls) != 1 {
		t.Fatal(size, err)
	}
}

func TestComposeIdentityOf(t *testing.T) {
	m := withSources(t, t.TempDir(), nil, nil)
	m["compose"] = map[string]any{"files": []any{"a.yaml", "b.yaml"}}
	model := map[string]any{"services": map[string]any{"worker": nil, "app": nil}}
	logical := "db"
	got := ComposeIdentityOf(m, model, []ResolvedVolume{
		{Source: src("id", "db", "compose_volume", "db"), Name: "demo_db"},
		{Source: src("id", "n", "name", "named"), Name: "named"},
	})
	want := ComposeIdentity{
		ProjectName: "demo", Services: []string{"app", "worker"}, ComposeFiles: []string{"a.yaml", "b.yaml"},
		Volumes: []ComposeVolumeIdentity{{ID: "db", LogicalName: &logical, ActualName: "demo_db"}, {ID: "n", ActualName: "named"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	delete(m, "compose")
	if got := ComposeIdentityOf(m, map[string]any{"name": "proj"}, nil); got.ProjectName != "proj" ||
		!reflect.DeepEqual(got.ComposeFiles, []string{"compose.yaml"}) {
		t.Fatalf("%+v", got)
	}
}

// Argv checked against parity/golden/backup-hooks-mode.txt and
// backup-stop-mode.txt.
func TestHooksAndRunningServices(t *testing.T) {
	m := withSources(t, t.TempDir(), nil, nil)
	m["consistency"] = map[string]any{"mode": "hooks", "before": []any{`parity-action hook-before "$PWD"`}}
	fake := runnertest.Install(t, &run)
	must(t, Hooks(m, "before"))
	must(t, Hooks(m, "after"))
	if !reflect.DeepEqual(fake.Argvs(), [][]string{{"/bin/bash", "-euo", "pipefail", "-c", `parity-action hook-before "$PWD"`}}) ||
		fake.Calls[0].Opts.Dir != m["_dir"] {
		t.Fatal(fake.Calls)
	}

	fake = runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "app\n\n  \nworker\n"}, nil)
	services, err := RunningServices(m)
	must(t, err)
	dir := str(m["_dir"])
	want := []string{"docker", "compose", "--project-directory", dir, "--env-file", "/dev/null",
		"-f", filepath.Join(dir, "compose.yaml"), "ps", "--services", "--filter", "status=running"}
	if !reflect.DeepEqual(services, []string{"app", "worker"}) || !reflect.DeepEqual(fake.Argvs()[0], want) ||
		fake.Calls[0].Opts.Dir != dir || fake.Calls[0].Opts.Env["LC_ALL"] != "C.UTF-8" {
		t.Fatalf("%v %q %+v", services, fake.Argvs(), fake.Calls[0].Opts)
	}
}
