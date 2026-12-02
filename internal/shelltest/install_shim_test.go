package shelltest

// install.sh is a shim kept for the upgrader of 1.1.0, which runs
// `/bin/bash install.sh` in the unpacked release archive: it runs the
// archive's dist/backupctl-linux-<arch> install. These tests run it with
// fake binaries and a fake uname.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// shimTree is an unpacked archive root with install.sh and fake binaries
// that print their name, arguments and working directory.
func shimTree(t *testing.T) string {
	t.Helper()
	tree := t.TempDir()
	writeFile(t, filepath.Join(tree, "install.sh"), readRepo(t, "install.sh"))
	for _, arch := range []string{"amd64", "arm64"} {
		binary := filepath.Join(tree, "dist", "backupctl-linux-"+arch)
		writeFile(t, binary, "#!/bin/sh\necho \""+arch+" $* cwd=$(pwd)\"\n")
		if err := os.Chmod(binary, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return tree
}

// runShim runs `/bin/bash install.sh ARGS` (as backupctl upgrade does) in
// cwd with uname -m faked to machine.
func runShim(t *testing.T, tree, cwd, machine string, args ...string) result {
	t.Helper()
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "uname"), "#!/bin/sh\n[ \"$1\" = -m ] && echo "+machine+"\n")
	if err := os.Chmod(filepath.Join(bin, "uname"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{filepath.Join(tree, "install.sh")}, args...)...)
	cmd.Dir = cwd
	cmd.Env = setEnv(os.Environ(), "PATH", bin+":"+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// Replaces TestInstallerMapsOnlySupportedArchitectures and
// TestInstallerAnchorsRelativeSourcesToItsOwnDirectory: the shim picks the
// binary of the host architecture next to itself, whatever the working
// directory, and runs its install with the arguments passed through.
func TestInstallShimRunsTheHostArchitecturesBinary(t *testing.T) {
	tree := shimTree(t)
	elsewhere := t.TempDir()
	for machine, arch := range map[string]string{"x86_64": "amd64", "aarch64": "arm64"} {
		res := runShim(t, tree, elsewhere, machine, "--extra")
		if res.code != 0 {
			t.Fatalf("%s: exit %d: %s", machine, res.code, res.stderr)
		}
		if want := arch + " install --extra cwd=" + elsewhere + "\n"; res.stdout != want {
			t.Errorf("%s: ran %q, want %q", machine, res.stdout, want)
		}
	}
}

func TestInstallShimRefusesUnsupportedArchitectures(t *testing.T) {
	tree := shimTree(t)
	res := runShim(t, tree, tree, "riscv64")
	if res.code == 0 || res.stdout != "" {
		t.Fatalf("exit %d, stdout %q", res.code, res.stdout)
	}
	assertContains(t, res.stderr, "unsupported architecture: riscv64")
}

func TestInstallShimRefusesAMissingOrSymlinkedBinary(t *testing.T) {
	tree := shimTree(t)
	binary := filepath.Join(tree, "dist", "backupctl-linux-amd64")
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	res := runShim(t, tree, tree, "x86_64")
	if res.code == 0 {
		t.Fatal("a missing binary was accepted")
	}
	assertContains(t, res.stderr, "prebuilt binary is missing: "+binary)
	if err := os.Symlink(filepath.Join(tree, "dist", "backupctl-linux-arm64"), binary); err != nil {
		t.Fatal(err)
	}
	if res := runShim(t, tree, tree, "x86_64"); res.code == 0 || res.stdout != "" {
		t.Fatalf("a symlinked binary was run: %q", res.stdout)
	}
}

// A Git checkout's dist/ may predate the last `git pull`; install.sh used
// to rebuild it, the shim refuses and names the two commands instead.
func TestInstallShimRefusesAGitCheckout(t *testing.T) {
	tree := shimTree(t)
	if err := os.Mkdir(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := runShim(t, tree, tree, "x86_64")
	if res.code == 0 || res.stdout != "" {
		t.Fatalf("exit %d, stdout %q", res.code, res.stdout)
	}
	assertContains(t, res.stderr, "scripts/go-test.sh build && sudo dist/backupctl-linux-amd64 install")
}

// The shim stays a shim: no package installation, no release handling.
func TestInstallShimIsMinimal(t *testing.T) {
	script := readRepo(t, "install.sh")
	if n := strings.Count(script, "\n"); n > 40 {
		t.Errorf("install.sh has %d lines; the work belongs in backupctl install", n)
	}
	assertContains(t, script, `exec "$BINARY" install "$@"`)
	for _, unwanted := range []string{"apt-get", "docker", "systemctl", "flock", "/usr/local/lib"} {
		assertNotContains(t, script, unwanted)
	}
}
