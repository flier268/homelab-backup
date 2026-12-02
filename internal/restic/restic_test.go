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
	if _, err := Env(c); !errs.Is(err, errs.ValueError) || !strings.Contains(err.Error(), "group/world writable") {
		t.Fatalf("writable: %v", err)
	}

	os.Remove(password)
	os.Symlink(rclone, password)
	if _, err := Env(c); !errs.Is(err, errs.ValueError) || !strings.Contains(err.Error(), "regular file") {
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
