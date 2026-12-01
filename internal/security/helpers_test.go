package security

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
)

// openFDs lists /proc/self/fd, excluding the descriptor used to read it.
func openFDs(t *testing.T) map[string]string {
	t.Helper()
	dir, err := os.Open("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	self := dir.Fd()
	fds := map[string]string{}
	for _, name := range names {
		if name == strconv.Itoa(int(self)) {
			continue
		}
		target, _ := os.Readlink("/proc/self/fd/" + name)
		fds[name] = target
	}
	return fds
}

// checkNoFDLeak runs fn twice (the first run warms up lazily opened
// runtime descriptors) and fails if the second run leaves a descriptor
// open.
func checkNoFDLeak(t *testing.T, name string, fn func()) {
	t.Helper()
	fn()
	before := openFDs(t)
	fn()
	after := openFDs(t)
	for fd, target := range after {
		if _, ok := before[fd]; !ok {
			t.Errorf("%s leaked fd %s -> %s", name, fd, target)
		}
	}
}

func wantError(t *testing.T, err error, kind *errs.Kind, substring string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s containing %q, got nil", kind.Name(), substring)
	}
	if !errs.Is(err, kind) {
		t.Fatalf("expected %s, got %s: %v", kind.Name(), errs.KindOf(err).Name(), err)
	}
	if !strings.Contains(err.Error(), substring) {
		t.Fatalf("error %q does not contain %q", err.Error(), substring)
	}
}

func wantExactError(t *testing.T, err error, kind *errs.Kind, message string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s %q, got nil", kind.Name(), message)
	}
	if !errs.Is(err, kind) || err.Error() != message {
		t.Fatalf("got %s %q, want %s %q", errs.KindOf(err).Name(), err.Error(), kind.Name(), message)
	}
}

func remediable(t *testing.T, err error) *errs.RemediableValidationError {
	t.Helper()
	r, ok := err.(*errs.RemediableValidationError)
	if !ok {
		t.Fatalf("expected RemediableValidationError, got %T: %v", err, err)
	}
	return r
}

// tempDir is tempfile.TemporaryDirectory(): a fresh private directory.
func tempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// t.TempDir already resolves to a real path below TMPDIR.
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func stat(t *testing.T, path string) unix.Stat_t {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("tests a non-root relaxation")
	}
}
