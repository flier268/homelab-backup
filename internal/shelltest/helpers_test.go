package shelltest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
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

// index is Python's str.index: the test fails when sub is missing.
func index(t *testing.T, s, sub string) int {
	t.Helper()
	return indexFrom(t, s, sub, 0)
}

// indexFrom is Python's str.index(sub, start).
func indexFrom(t *testing.T, s, sub string, start int) int {
	t.Helper()
	i := strings.Index(s[start:], sub)
	if i < 0 {
		t.Fatalf("substring not found (from offset %d): %q", start, sub)
	}
	return start + i
}

// splitAfter is Python's s.split(sep, 1)[1]: the test fails when sep is
// missing.
func splitAfter(t *testing.T, s, sep string) string {
	t.Helper()
	_, after, ok := strings.Cut(s, sep)
	if !ok {
		t.Fatalf("separator not found: %q", sep)
	}
	return after
}

// splitBefore is Python's s.split(sep, 1)[0].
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

func assertLess(t *testing.T, a, b int, what string) {
	t.Helper()
	if a >= b {
		t.Errorf("%s: %d is not before %d", what, a, b)
	}
}

// result is a finished bash run.
type result struct {
	code   int
	stdout string
	stderr string
}

// The config scripts copied next to a dist/backupctl-linux-<arch> that the
// first behavioural test builds; see the package comment.
var (
	checkoutOnce sync.Once
	checkoutDir  string
	checkoutErr  error
)

// checkoutScripts are the scripts the behavioural tests source.
var checkoutScripts = []string{
	"backup-configs.sh", "restore-configs.sh", "config-ops-runtime.sh",
}

func TestMain(m *testing.M) {
	// The scripts take the invoking user from SUDO_USER. A test run under
	// sudo (sudo -u tester go test in the VM) would otherwise hand them
	// the user that ran sudo; tests that need SUDO_USER set it themselves.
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
	// As root the copy must be traversable by the unprivileged users that
	// runuser runs config-ops as, and root's TMPDIR may be private (the VM
	// uses /root/...). /var/tmp is world-traversable; /dev/shm is often
	// mounted noexec.
	base := ""
	if os.Geteuid() == 0 {
		base = "/var/tmp"
	}
	dir, err := os.MkdirTemp(base, "homelab-backup-shelltest-")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return dir, err
	}
	for _, name := range checkoutScripts {
		data, err := os.ReadFile(filepath.Join(repoRoot, name))
		if err != nil {
			return dir, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o755); err != nil {
			return dir, err
		}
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

// checkout returns the directory holding the copied config scripts and
// their dist/ binary.
func checkout(t *testing.T) string {
	t.Helper()
	checkoutOnce.Do(func() { checkoutDir, checkoutErr = buildCheckout() })
	if checkoutErr != nil {
		t.Fatal(checkoutErr)
	}
	return checkoutDir
}

// runSourced ports run_sourced: bash -euo pipefail -c 'source "$1"; CMD'
// with the script as $1. env nil inherits the test's environment.
func runSourced(t *testing.T, script, command, input string, env []string) result {
	t.Helper()
	path := filepath.Join(checkout(t), script)
	cmd := exec.Command("bash", "-euo", "pipefail", "-c", `source "$1"; `+command, "bash", path)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// run runs a command and fails the test on error.
func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("%s %v: %v\n%s", name, args, err, exit.Stderr)
		}
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return string(out)
}

// shquote is shlex.quote.
func shquote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%+=:,./-_", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func requireCommand(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("requires %s (Python: skipUnless shutil.which(%q))", name, name)
		}
	}
}

func requireRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("requires root (Python: skipUnless geteuid() == 0)")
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

// shmTempDir is tempfile.TemporaryDirectory(dir='/dev/shm').
func shmTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "shelltest-")
	if err != nil {
		t.Skipf("requires a writable /dev/shm: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// idOf runs id FLAG [USER] and returns the trimmed output.
func idOf(t *testing.T, flag string, user ...string) string {
	t.Helper()
	return strings.TrimSpace(run(t, "id", append([]string{flag}, user...)...))
}

// statUID is the owner uid of a file.
func statUID(info os.FileInfo) int {
	return int(info.Sys().(*syscall.Stat_t).Uid)
}
