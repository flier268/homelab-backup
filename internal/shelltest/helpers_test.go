package shelltest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// repoRoot is the repository root (the tests run in internal/shelltest).
var repoRoot = func() string {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		panic(err)
	}
	return root
}()

// readRepo returns a repository file as text.
func readRepo(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// splitAfter returns the text after the first sep; the test fails when sep
// is missing.
func splitAfter(t *testing.T, s, sep string) string {
	t.Helper()
	_, after, ok := strings.Cut(s, sep)
	if !ok {
		t.Fatalf("separator not found: %q", sep)
	}
	return after
}

// splitBefore returns the text before the first sep (all of s when sep is
// missing).
func splitBefore(s, sep string) string {
	before, _, _ := strings.Cut(s, sep)
	return before
}

func assertContains(t *testing.T, s, sub string) {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Errorf("missing %q", sub)
	}
}

func assertNotContains(t *testing.T, s, sub string) {
	t.Helper()
	if strings.Contains(s, sub) {
		t.Errorf("unexpected %q", sub)
	}
}

// result is a finished bash run.
type result struct {
	code   int
	stdout string
	stderr string
}

// The dist/backupctl-linux-<arch> that the first test needing it builds;
// see the package comment.
var (
	checkoutOnce sync.Once
	checkoutDir  string
	checkoutErr  error
)

func TestMain(m *testing.M) {
	// A test run under sudo (sudo -u tester go test in the VM) must not
	// hand the shell under test the user that ran sudo.
	for _, key := range []string{"SUDO_USER", "SUDO_UID", "SUDO_GID", "SUDO_COMMAND", "SUDO_HOME"} {
		os.Unsetenv(key)
	}
	code := m.Run()
	if checkoutDir != "" {
		os.RemoveAll(checkoutDir)
	}
	os.Exit(code)
}

// goTool finds the go command of the toolchain running the tests.
func goTool() (string, error) {
	if path, err := exec.LookPath("go"); err == nil {
		return path, nil
	}
	if root := runtime.GOROOT(); root != "" {
		path := filepath.Join(root, "bin", "go")
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", errors.New("the go command is not on PATH; set HOMELAB_BACKUP_TEST_BINARY to a backupctl binary")
}

func buildCheckout() (string, error) {
	dir, err := os.MkdirTemp("", "homelab-backup-shelltest-")
	if err != nil {
		return "", err
	}
	if err := os.Mkdir(filepath.Join(dir, "dist"), 0o755); err != nil {
		return dir, err
	}
	binary := filepath.Join(dir, "dist", "backupctl-linux-"+runtime.GOARCH)
	if given := os.Getenv("HOMELAB_BACKUP_TEST_BINARY"); given != "" {
		data, err := os.ReadFile(given)
		if err != nil {
			return dir, err
		}
		return dir, os.WriteFile(binary, data, 0o755)
	}
	gocmd, err := goTool()
	if err != nil {
		return dir, err
	}
	build := exec.Command(gocmd, "build", "-o", binary, "./cmd/backupctl")
	build.Dir = repoRoot
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		return dir, fmt.Errorf("go build ./cmd/backupctl: %v\n%s", err, out)
	}
	return dir, os.Chmod(binary, 0o755)
}

// checkout returns a directory holding dist/backupctl-linux-<arch>, built
// once per test run from ./cmd/backupctl (or HOMELAB_BACKUP_TEST_BINARY).
func checkout(t *testing.T) string {
	t.Helper()
	checkoutOnce.Do(func() { checkoutDir, checkoutErr = buildCheckout() })
	if checkoutErr != nil {
		t.Fatal(checkoutErr)
	}
	return checkoutDir
}

func requireCommand(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("requires %s on PATH", name)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func glob(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// setEnv returns env with key set to value.
func setEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, key+"=") {
			out = append(out, kv)
		}
	}
	return append(out, key+"="+value)
}
