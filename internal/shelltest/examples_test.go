package shelltest

// The action scripts of examples/ghost.backup.yaml, run in bash against a
// fake docker. Ported from GhostHookExampleTests in tests/test_backup.py:
// they test the documented example, not backupctl.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/flier268/homelab-backup/internal/config"
)

// ghostScript returns actions.<kind>.<phase>[0].script of the example,
// loaded with backupctl's YAML loader.
func ghostScript(t *testing.T, kind, phase string) string {
	t.Helper()
	value, err := config.LoadYAML(filepath.Join(repoRoot, "examples", "ghost.backup.yaml"), false)
	if err != nil {
		t.Fatal(err)
	}
	actions := value.(map[string]any)["actions"].(map[string]any)
	list := actions[kind].(map[string]any)[phase].([]any)
	return list[0].(map[string]any)["script"].(string)
}

// fakeDocker installs bin/docker (body after the logging line) and returns
// the bin directory and the log path.
func fakeDocker(t *testing.T, root, body string) (string, string) {
	t.Helper()
	bin := filepath.Join(root, "bin")
	log := filepath.Join(root, "docker.log")
	writeFile(t, filepath.Join(bin, "docker"),
		"#!/bin/sh\nprintf \"%s\\n\" \"$*\" >> \"$DOCKER_LOG\"\n"+body)
	if err := os.Chmod(filepath.Join(bin, "docker"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// runAction runs script as backupctl runs an argv action script
// (/bin/bash -euo pipefail -c SCRIPT) in dir.
func runAction(script, dir string, env []string) error {
	cmd := exec.Command("/bin/bash", "-euo", "pipefail", "-c", script)
	cmd.Dir = dir
	cmd.Env = env
	return cmd.Run()
}

func TestBackupCreatesLiveTransactionalDumpWithoutStoppingServices(t *testing.T) {
	root := t.TempDir()
	serviceDir := filepath.Join(root, "ghost")
	if err := os.Mkdir(serviceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin, log := fakeDocker(t, root, "if [ \"$1 $2\" = \"compose exec\" ]; then\n"+
		"  printf \"CREATE TABLE live_dump (id INT);\\n\"\nfi\n")
	env := setEnv(os.Environ(), "PATH", bin+":"+os.Getenv("PATH"))
	env = setEnv(env, "DOCKER_LOG", log)

	if err := runAction(ghostScript(t, "backup", "before"), serviceDir, env); err != nil {
		t.Fatal(err)
	}

	commands := readFile(t, log)
	assertContains(t, commands, "compose exec -T db sh -c")
	assertContains(t, commands, "--single-transaction")
	assertContains(t, commands, "--quick")
	assertContains(t, commands, "--skip-lock-tables")
	assertNotContains(t, commands, "compose stop")
	assertNotContains(t, commands, "compose start")
	dump := filepath.Join(serviceDir, "backup-dumps", "ghost.sql")
	if got := readFile(t, dump); got != "CREATE TABLE live_dump (id INT);\n" {
		t.Errorf("dump = %q", got)
	}
	if exists(dump + ".tmp") {
		t.Error("ghost.sql.tmp left behind")
	}
	info, err := os.Stat(dump)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("dump mode = %o, want 600", mode)
	}
}

func TestRestoreStartsDatabaseAndImportsRestoredDump(t *testing.T) {
	root := t.TempDir()
	serviceDir := filepath.Join(root, "ghost")
	writeFile(t, filepath.Join(serviceDir, "backup-dumps", "ghost.sql"), "CREATE TABLE restored (id INT);\n")
	bin, log := fakeDocker(t, root, "if [ \"$1 $2\" = \"compose exec\" ]; then\n"+
		"  cat > \"$DOCKER_STDIN\"\nfi\n")
	stdinCapture := filepath.Join(root, "docker.stdin")
	env := setEnv(os.Environ(), "PATH", bin+":"+os.Getenv("PATH"))
	env = setEnv(env, "DOCKER_LOG", log)
	env = setEnv(env, "DOCKER_STDIN", stdinCapture)

	if err := runAction(ghostScript(t, "restore", "after"), serviceDir, env); err != nil {
		t.Fatal(err)
	}

	commands := readFile(t, log)
	assertContains(t, commands, "compose up --wait --wait-timeout 180 db")
	assertContains(t, commands, "compose exec -T db sh -c")
	assertContains(t, commands, "mysqladmin ping")
	assertContains(t, commands, `drop "$MYSQL_DATABASE"`)
	assertContains(t, commands, `create "$MYSQL_DATABASE"`)
	if got := readFile(t, stdinCapture); got != "CREATE TABLE restored (id INT);\n" {
		t.Errorf("imported dump = %q", got)
	}
}

func TestFailedLiveDumpRemovesPartialFileWithoutStoppingServices(t *testing.T) {
	root := t.TempDir()
	serviceDir := filepath.Join(root, "ghost")
	if err := os.Mkdir(serviceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin, log := fakeDocker(t, root, "if [ \"$1 $2\" = \"compose exec\" ]; then\n"+
		"  printf \"partial dump\\n\"\n  exit 1\nfi\nexit 0\n")
	env := setEnv(os.Environ(), "PATH", bin+":"+os.Getenv("PATH"))
	env = setEnv(env, "DOCKER_LOG", log)

	if err := runAction(ghostScript(t, "backup", "before"), serviceDir, env); err == nil {
		t.Fatal("the action succeeded although the dump failed")
	}

	commands := readFile(t, log)
	assertNotContains(t, commands, "compose stop")
	assertNotContains(t, commands, "compose start")
	dump := filepath.Join(serviceDir, "backup-dumps", "ghost.sql")
	if exists(dump) {
		t.Error("partial ghost.sql published")
	}
	if exists(dump + ".tmp") {
		t.Error("ghost.sql.tmp left behind")
	}
}
