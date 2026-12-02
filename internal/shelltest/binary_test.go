package shelltest

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

// Replaces tests/test_cli.py test_repository_launcher_supports_help_and_version,
// which ran the repository's Python launcher: the built binary (what
// install.sh installs and the config scripts run from a checkout) answers
// --help and --version without root, and --version names the source
// version.
func TestBuiltBinarySupportsHelpAndVersion(t *testing.T) {
	binary := filepath.Join(checkout(t), "dist", "backupctl-linux-"+runtime.GOARCH)
	m := regexp.MustCompile(`(?m)^const Version = "([0-9.]+)"$`).FindStringSubmatch(readRepo(t, "internal/version/version.go"))
	if m == nil {
		t.Fatal("no Version in internal/version/version.go")
	}
	for _, argument := range []string{"--help", "--version"} {
		cmd := exec.Command(binary, argument)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: %v %s", argument, err, stderr.String())
		}
		if argument == "--version" && stdout.String() != "backupctl "+m[1]+"\n" {
			t.Errorf("--version printed %q", stdout.String())
		}
	}
}
