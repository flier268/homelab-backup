package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const testTag = "homelab/volume-rsync:release.test"

// layout builds <tmp>/lib/homelab-backup/releases/release.test with a
// binary placeholder, a lease and the given metadata, points the executable
// seam at <tmp>/sbin/backupctl (a symlink to the release binary, as
// install.sh publishes it) and resets the environment and the lease.
func layout(t *testing.T, metadata string, dockerfile bool) string {
	t.Helper()
	root := t.TempDir()
	release := filepath.Join(root, "lib", "homelab-backup", "releases", "release.test")
	must(t, os.MkdirAll(release, 0o755))
	write(t, filepath.Join(release, "backupctl"), "binary", 0o755)
	write(t, filepath.Join(release, ".lease"), "", 0o644)
	write(t, filepath.Join(release, "volume-helper-image"), metadata, 0o644)
	if dockerfile {
		write(t, filepath.Join(release, "Dockerfile.volume-rsync"), "FROM scratch\n", 0o644)
	}
	sbin := filepath.Join(root, "sbin")
	must(t, os.MkdirAll(sbin, 0o755))
	must(t, os.Symlink(filepath.Join(release, "backupctl"), filepath.Join(sbin, "backupctl")))
	setExecutable(t, filepath.Join(sbin, "backupctl"))
	for _, name := range []string{ReleaseRootEnv, HelperImageEnv, HelperDockerfileEnv} {
		t.Setenv(name, "inherited")
	}
	t.Cleanup(func() {
		if lease != nil {
			lease.Close()
			lease = nil
		}
	})
	resolved, err := filepath.EvalSymlinks(release)
	must(t, err)
	return resolved
}

func setExecutable(t *testing.T, path string) {
	saved := executable
	executable = func() (string, error) { return path, nil }
	t.Cleanup(func() { executable = saved })
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(content), mode))
	must(t, os.Chmod(path, mode))
}

// exclusiveFree reports whether an exclusive non-blocking flock on path
// succeeds, as install.sh and uninstall.sh try it (flock -n -x).
func exclusiveFree(t *testing.T, path string) bool {
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

func TestExportsTagNotImageID(t *testing.T) {
	release := layout(t, `{"tag":"`+testTag+`","image_id":"sha256:`+strings.Repeat("a", 64)+`"}`+"\n", true)
	if err := Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(HelperImageEnv); got != testTag {
		t.Fatalf("helper image = %q", got)
	}
	if got := os.Getenv(HelperDockerfileEnv); got != filepath.Join(release, "Dockerfile.volume-rsync") {
		t.Fatalf("dockerfile = %q", got)
	}
	if got := os.Getenv(ReleaseRootEnv); got != release {
		t.Fatalf("release root = %q, want %q", got, release)
	}
}

func TestLeaseIsHeldShared(t *testing.T) {
	release := layout(t, `{"tag":"`+testTag+`"}`, false)
	leasePath := filepath.Join(release, ".lease")
	if !exclusiveFree(t, leasePath) {
		t.Fatal("lease taken before Prepare")
	}
	if err := Prepare(); err != nil {
		t.Fatal(err)
	}
	if exclusiveFree(t, leasePath) {
		t.Fatal("an exclusive lock succeeded while the release is in use")
	}
	// A second backupctl (shared) is not blocked.
	f, err := os.Open(leasePath)
	must(t, err)
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatalf("shared lock refused: %v", err)
	}
}

func TestTagOnlyMetadataWithoutDockerfile(t *testing.T) {
	layout(t, `{"tag":"`+testTag+`"}`, false)
	if err := Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(HelperImageEnv); got != testTag {
		t.Fatalf("helper image = %q", got)
	}
	if _, set := os.LookupEnv(HelperDockerfileEnv); set {
		t.Fatal("an inherited Dockerfile path survived for a release without one")
	}
}

func TestPinsOwnReleaseNotCurrent(t *testing.T) {
	release := layout(t, `{"tag":"`+testTag+`"}`, false)
	other := filepath.Join(filepath.Dir(release), "release.other")
	must(t, os.MkdirAll(other, 0o755))
	must(t, os.Symlink("releases/release.other", filepath.Join(filepath.Dir(filepath.Dir(release)), "current")))
	if err := Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(ReleaseRootEnv); got != release {
		t.Fatalf("release root = %q, want the executable's own release %q", got, release)
	}
}

func TestRejectsInvalidMetadata(t *testing.T) {
	for name, metadata := range map[string]string{
		"unsafe tag":  `{"tag":"evil/image:latest"}`,
		"extra field": `{"tag":"` + testTag + `","other":1}`,
		"empty":       `{}`,
		"not a tag":   `{"image_id":"sha256:abc"}`,
		"tag number":  `{"tag":1}`,
		"plain text":  testTag,
	} {
		t.Run(name, func(t *testing.T) {
			layout(t, metadata, false)
			err := Prepare()
			if err == nil || !strings.Contains(err.Error(), "helper image metadata is invalid") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestRejectsUnprotectedFiles(t *testing.T) {
	t.Run("group-writable metadata", func(t *testing.T) {
		release := layout(t, `{"tag":"`+testTag+`"}`, false)
		must(t, os.Chmod(filepath.Join(release, "volume-helper-image"), 0o664))
		if err := Prepare(); err == nil || !strings.Contains(err.Error(), "metadata is invalid") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("symlinked lease", func(t *testing.T) {
		release := layout(t, `{"tag":"`+testTag+`"}`, false)
		leasePath := filepath.Join(release, ".lease")
		must(t, os.Remove(leasePath))
		write(t, filepath.Join(release, "lease-target"), "", 0o644)
		must(t, os.Symlink("lease-target", leasePath))
		if err := Prepare(); err == nil || !strings.Contains(err.Error(), "lease is invalid") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing lease", func(t *testing.T) {
		release := layout(t, `{"tag":"`+testTag+`"}`, false)
		must(t, os.Remove(filepath.Join(release, ".lease")))
		if err := Prepare(); err == nil || !strings.Contains(err.Error(), "lease is invalid") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestDevelopmentRunLeavesEnvironmentAlone(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{
		filepath.Join(dir, "dist", "backupctl-linux-amd64"),
		filepath.Join(dir, "releases", "notarelease", "backupctl"),
		filepath.Join(dir, "releases", "release.x", "other-name"),
	} {
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		write(t, path, "binary", 0o755)
		setExecutable(t, path)
		t.Setenv(HelperImageEnv, "from-parity")
		if err := Prepare(); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if os.Getenv(HelperImageEnv) != "from-parity" || lease != nil {
			t.Fatalf("%s was treated as installed", path)
		}
	}
}
