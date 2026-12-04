package upgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
)

// testBinary is the asset name of the fake host architecture (amd64).
const testBinary = "backupctl-linux-amd64"

// useTestArch makes the upgrader pick testBinary.
func useTestArch(t *testing.T) {
	t.Helper()
	previous := goarch
	goarch = "amd64"
	t.Cleanup(func() { goarch = previous })
}

// fakeBinary is the content of a release binary.
func fakeBinary(version string) []byte {
	return []byte("fake backupctl " + version + "\n")
}

// sumRecord is one SHA256SUMS line.
func sumRecord(content []byte, name string) string {
	digest := sha256.Sum256(content)
	return fmt.Sprintf("%s  %s\n", hex.EncodeToString(digest[:]), name)
}

// checksums is the SHA256SUMS of a release whose amd64 binary is content.
func checksums(content []byte) []byte {
	return []byte(sumRecord(content, testBinary) + sumRecord([]byte("arm64"), "backupctl-linux-arm64"))
}

// release is the set of assets of a release of version.
func release(version string) map[string]any {
	binary := fakeBinary(version)
	return map[string]any{
		"VERSION":    []byte(version + "\n"),
		"SHA256SUMS": checksums(binary),
		testBinary:   binary,
	}
}

// call is one command the upgrader ran.
type call struct {
	argv []string
	opts runner.Options
	// content is the downloaded binary at the time of the call.
	content string
	mode    string
}

// fakeRunner installs a fake run: `--version` reports "backupctl
// reported" (the version the binary file names when reported is ""),
// `install` exits with installStatus and installErr.
type fakeRunner struct {
	calls         []call
	reported      string
	installStatus int
	installErr    error
}

func installFakeRunner(t *testing.T) *fakeRunner {
	t.Helper()
	f := &fakeRunner{}
	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
		c := call{argv: argv, opts: opts}
		if info, err := statMode(argv[0]); err == nil {
			c.mode = info
		}
		content, _ := readFile(argv[0])
		c.content = content
		f.calls = append(f.calls, c)
		switch argv[1] {
		case "--version":
			reported := f.reported
			if reported == "" {
				first, _, _ := strings.Cut(content, "\n")
				reported = strings.TrimPrefix(first, "fake backupctl ")
			}
			return runner.Result{Argv: argv, Stdout: "backupctl " + reported + "\n"}, nil
		default:
			return runner.Result{Argv: argv, ReturnCode: f.installStatus}, f.installErr
		}
	}
	return f
}

// installs are the install calls.
func (f *fakeRunner) installs() []call {
	var out []call
	for _, c := range f.calls {
		if len(c.argv) > 1 && c.argv[1] == "install" {
			out = append(out, c)
		}
	}
	return out
}

func statMode(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%#o", info.Mode().Perm()), nil
}

func readFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	return string(raw), err
}
