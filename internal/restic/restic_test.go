package restic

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

func credentials(t *testing.T) (types.GlobalConfig, string, string) {
	t.Helper()
	root := t.TempDir()
	password, rclone := filepath.Join(root, "password"), filepath.Join(root, "rclone.conf")
	for _, p := range []string{password, rclone} {
		if err := os.WriteFile(p, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return types.GlobalConfig{
		"repository":    "rclone:test:repo",
		"password_file": password,
		"rclone_config": rclone,
		"cache_root":    filepath.Join(root, "cache"),
	}, password, rclone
}

func TestResticEnvironmentRequiresProtectedRegularCredentials(t *testing.T) {
	c, password, rclone := credentials(t)
	t.Setenv("PARENT_VAR", "kept")
	env, err := Env(c)
	if err != nil {
		t.Fatal(err)
	}
	if env["RESTIC_PASSWORD_FILE"] != password || env["RCLONE_CONFIG"] != rclone ||
		env["RESTIC_REPOSITORY"] != "rclone:test:repo" ||
		env["RESTIC_CACHE_DIR"] != c["cache_root"] || env["PARENT_VAR"] != "kept" {
		t.Fatalf("env: %v", env)
	}
	if _, ok := env["RCLONE_BWLIMIT"]; ok {
		t.Fatal("bwlimit set without config")
	}

	c["rclone"] = map[string]any{"bwlimit": "10M"}
	if env, _ = Env(c); env["RCLONE_BWLIMIT"] != "10M" {
		t.Fatalf("bwlimit: %v", env["RCLONE_BWLIMIT"])
	}
	c["rclone"] = map[string]any{"bwlimit": ""}
	env, _ = Env(c)
	if _, ok := env["RCLONE_BWLIMIT"]; ok {
		t.Fatal("empty bwlimit must not be exported")
	}

	if err := os.Chmod(password, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := Env(c); !errs.Is(err, errs.Invalid) || !strings.Contains(err.Error(), "group/world writable") {
		t.Fatalf("writable: %v", err)
	}

	os.Remove(password)
	os.Symlink(rclone, password)
	if _, err := Env(c); !errs.Is(err, errs.Invalid) || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("symlink: %v", err)
	}
}

func TestRunsPlainUnlockNeverRemoveAll(t *testing.T) {
	c, _, _ := credentials(t)
	fake := runnertest.Install(t, &run)
	if !ClearStaleLocks(c) {
		t.Fatal("false")
	}
	want := [][]string{{"restic", "unlock"}}
	if !reflect.DeepEqual(fake.Argvs(), want) {
		t.Fatal(fake.Argvs())
	}
	env, _ := Env(c)
	if !reflect.DeepEqual(fake.Calls[0].Opts, runner.Options{Env: env}) {
		t.Fatalf("opts %+v", fake.Calls[0].Opts)
	}
}

func TestUnlockFailureIsOnlyAWarning(t *testing.T) {
	c, _, _ := credentials(t)
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"restic", "unlock"}, ReturnCode: 1, Stderr: "repo offline"})
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	if ClearStaleLocks(c) {
		t.Fatal("true")
	}
	if !strings.HasPrefix(errOut.String(), "WARNING: could not clear stale restic locks") {
		t.Fatal(errOut.String())
	}
	// Unusable credentials are a warning too, and restic is not started.
	fake2 := runnertest.Install(t, &run)
	errOut.Reset()
	if ClearStaleLocks(types.GlobalConfig{"password_file": "/nonexistent/x", "rclone_config": "/nonexistent/y"}) {
		t.Fatal("true")
	}
	if len(fake2.Calls) != 0 || !strings.HasPrefix(errOut.String(), "WARNING: could not clear") {
		t.Fatal(errOut.String())
	}
}

func TestResticEnvironmentWithoutRcloneConfig(t *testing.T) {
	c, _, _ := credentials(t)
	delete(c, "rclone_config")
	c["repository"] = "/mnt/backup/restic"
	c["rclone"] = map[string]any{"bwlimit": "10M"}
	t.Setenv("RCLONE_CONFIG", "")
	env, err := Env(c)
	if err != nil {
		t.Fatal(err)
	}
	if env["RESTIC_REPOSITORY"] != "/mnt/backup/restic" {
		t.Fatalf("repository: %v", env["RESTIC_REPOSITORY"])
	}
	if env["RCLONE_CONFIG"] != "" || env["RCLONE_BWLIMIT"] != "" {
		t.Fatalf("rclone variables set without rclone_config: %v", env)
	}
}

func TestResticEnvironmentReadsRepositoryEnvFile(t *testing.T) {
	c, _, _ := credentials(t)
	path := filepath.Join(filepath.Dir(c["password_file"].(string)), "repository.env")
	text := "# S3 credentials\n\nAWS_ACCESS_KEY_ID=key\nAWS_SECRET_ACCESS_KEY=a=b c\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c["repository_env_file"] = path
	env, err := Env(c)
	if err != nil {
		t.Fatal(err)
	}
	if env["AWS_ACCESS_KEY_ID"] != "key" || env["AWS_SECRET_ACCESS_KEY"] != "a=b c" {
		t.Fatalf("env file values: %v", env)
	}

	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Env(c); err == nil {
		t.Fatal("a group-readable env file must be refused")
	}
}

func TestParseEnvFileRejectsReservedAndMalformedKeys(t *testing.T) {
	for _, text := range []string{
		"RESTIC_PASSWORD=x", "RESTIC_REPOSITORY=/tmp", "PATH=/tmp", "LD_PRELOAD=/x.so",
		"RCLONE_CONFIG=/x", "lower=x", "NOEQUALS", "A=1\nA=2", "export A=1",
	} {
		if _, err := ParseEnvFile("f", text); !errs.Is(err, errs.Invalid) {
			t.Errorf("%q: want Invalid, got %v", text, err)
		}
	}
	got, err := ParseEnvFile("f", "B2_ACCOUNT_ID=id\n  # comment\nB2_ACCOUNT_KEY=\n")
	if err != nil || !reflect.DeepEqual(got, map[string]string{"B2_ACCOUNT_ID": "id", "B2_ACCOUNT_KEY": ""}) {
		t.Fatalf("got %v, %v", got, err)
	}
}
