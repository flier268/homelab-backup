package upgrade

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

type run1 struct {
	requested []string
	runner    *fakeRunner
	stdout    string
	err       error
}

// runUpgrade runs Upgrade() against fake release assets. A value that is an
// error is returned by the fake openAsset. configure adjusts the fake
// runner before the upgrade runs.
func runUpgrade(t *testing.T, files map[string]any, configure func(*fakeRunner)) run1 {
	t.Helper()
	var result run1
	useTestArch(t)
	previousVersion, previousOpen := currentVersion, openAsset
	currentVersion = "1.2.3"
	openAsset = func(name string) (io.ReadCloser, error) {
		result.requested = append(result.requested, name)
		switch content := files[name].(type) {
		case error:
			return nil, content
		case []byte:
			return io.NopCloser(bytes.NewReader(content)), nil
		}
		t.Fatalf("unexpected request for %q", name)
		return nil, nil
	}
	t.Cleanup(func() { currentVersion, openAsset = previousVersion, previousOpen })

	result.runner = installFakeRunner(t)
	if configure != nil {
		configure(result.runner)
	}
	var out bytes.Buffer
	restore := stdio.Swap(&out, nil)
	defer restore()
	result.err = Upgrade()
	result.stdout = out.String()
	return result
}

func assertUpgradeError(t *testing.T, err error, pattern string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want UpgradeFailed matching %q", pattern)
	}
	if !errs.Is(err, UpgradeFailed) {
		t.Fatalf("error %v is %s, want UpgradeError", err, errs.KindOf(err).Name())
	}
	if !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Fatalf("error %q does not match %q", err, pattern)
	}
}

func TestNewerReleaseIsVerifiedCheckedAndInstalled(t *testing.T) {
	r := runUpgrade(t, release("9.9.9"), nil)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if want := []string{"VERSION", "SHA256SUMS", testBinary}; !reflect.DeepEqual(r.requested, want) {
		t.Fatalf("requested %v", r.requested)
	}
	if len(r.runner.calls) != 2 {
		t.Fatalf("calls %v", r.runner.calls)
	}
	version, install := r.runner.calls[0], r.runner.calls[1]
	if filepath.Base(version.argv[0]) != testBinary || version.argv[1] != "--version" || len(version.argv) != 2 {
		t.Fatalf("version check argv %v", version.argv)
	}
	if !version.opts.Capture {
		t.Fatal("the version check must capture the output")
	}
	if install.argv[0] != version.argv[0] || install.argv[1] != "install" || len(install.argv) != 2 {
		t.Fatalf("install argv %v", install.argv)
	}
	if install.content != string(fakeBinary("9.9.9")) {
		t.Fatalf("installed content %q", install.content)
	}
	if install.mode != "0700" {
		t.Fatalf("binary mode %s", install.mode)
	}
	if !install.opts.Quiet || !install.opts.NoCheck {
		t.Fatalf("the installer must run quietly without exit-status checking; got %+v", install.opts)
	}
	if _, err := os.Stat(filepath.Dir(install.argv[0])); !os.IsNotExist(err) {
		t.Fatal("temporary directory must be removed")
	}
	want := "Downloading homelab-backup 9.9.9...\nInstalling homelab-backup 9.9.9...\nUpgraded homelab-backup 1.2.3 -> 9.9.9.\n"
	if r.stdout != want {
		t.Fatalf("stdout %q, want %q", r.stdout, want)
	}
}

func TestArm64HostDownloadsTheArm64Binary(t *testing.T) {
	files := release("9.9.9")
	arm := []byte("fake backupctl 9.9.9\n")
	files["SHA256SUMS"] = []byte(sumRecord([]byte("amd64"), testBinary) + sumRecord(arm, "backupctl-linux-arm64"))
	files["backupctl-linux-arm64"] = arm
	delete(files, testBinary)
	r := runUpgrade(t, files, func(*fakeRunner) { goarch = "arm64" })
	if r.err != nil {
		t.Fatal(r.err)
	}
	if want := []string{"VERSION", "SHA256SUMS", "backupctl-linux-arm64"}; !reflect.DeepEqual(r.requested, want) {
		t.Fatalf("requested %v", r.requested)
	}
}

func TestUnsupportedArchitectureDownloadsNothing(t *testing.T) {
	r := runUpgrade(t, release("9.9.9"), func(*fakeRunner) { goarch = "riscv64" })
	assertUpgradeError(t, r.err, "unsupported architecture riscv64")
	if want := []string{"VERSION"}; !reflect.DeepEqual(r.requested, want) {
		t.Fatalf("requested %v", r.requested)
	}
}

func TestSameOrOlderReleaseDownloadsAndInstallsNothing(t *testing.T) {
	for _, version := range []string{"1.2.3", "1.2.2", "0.9.9"} {
		t.Run(version, func(t *testing.T) {
			r := runUpgrade(t, release(version), nil)
			if r.err != nil {
				t.Fatal(r.err)
			}
			if want := []string{"VERSION"}; !reflect.DeepEqual(r.requested, want) {
				t.Fatalf("requested %v", r.requested)
			}
			if len(r.runner.calls) != 0 {
				t.Fatalf("calls %v", r.runner.calls)
			}
			want := "Already up to date: installed 1.2.3, latest stable " + version + ".\n"
			if r.stdout != want {
				t.Fatalf("stdout %q", r.stdout)
			}
		})
	}
}

func TestVersionsCompareNumerically(t *testing.T) {
	r := runUpgrade(t, release("1.10.0"), nil)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(r.runner.installs()) != 1 {
		t.Fatalf("calls %v", r.runner.calls)
	}
}

func TestVersionComparisonEdgeCases(t *testing.T) {
	// Digit groups are compared as numbers of any width, and the printed
	// version is the integer-normalised one.
	r := runUpgrade(t, release("01.2.3"), nil)
	if r.err != nil || r.stdout != "Already up to date: installed 1.2.3, latest stable 1.2.3.\n" {
		t.Fatalf("%v %q", r.err, r.stdout)
	}
	huge := "99999999999999999999999999.0.0"
	r = runUpgrade(t, release(huge), nil)
	if r.err != nil || len(r.runner.installs()) != 1 {
		t.Fatalf("%v %v", r.err, r.runner.calls)
	}
}

func TestMalformedVersionFileIsRejected(t *testing.T) {
	for _, content := range []string{"", "9.9\n", "v9.9.9\n", "9.9.9-rc1\n", "9.9.9\n\n", "9.9.9 \n"} {
		files := release("9.9.9")
		files["VERSION"] = []byte(content)
		r := runUpgrade(t, files, nil)
		assertUpgradeError(t, r.err, "VERSION")
		if want := []string{"VERSION"}; !reflect.DeepEqual(r.requested, want) {
			t.Fatalf("requested %v for %q", r.requested, content)
		}
	}
}

func TestVersionFileWithoutTrailingNewlineIsAccepted(t *testing.T) {
	files := release("1.2.3")
	files["VERSION"] = []byte("1.2.3")
	r := runUpgrade(t, files, nil)
	if r.err != nil || !strings.HasPrefix(r.stdout, "Already up to date") {
		t.Fatalf("%v %q", r.err, r.stdout)
	}
}

func TestBadChecksumFileIsRejected(t *testing.T) {
	binary := fakeBinary("9.9.9")
	record := sumRecord(binary, testBinary)
	for content, pattern := range map[string]string{
		"": "malformed line",
		sumRecord(binary, "backupctl-linux-arm64"): "no record for " + testBinary,
		"not a checksum\n":                         "malformed line",
		record + record:                            "lists " + testBinary + " twice",
		strings.Replace(record, "  ", " *", 1):     "malformed line",
		record + "\n":                              "malformed line",
		// The single archive record of releases up to 1.3.1.
		sumRecord(binary, "homelab-backup-9.9.9.tar.gz"): "no record for " + testBinary,
		record + strings.Repeat(" ", 5000):               "malformed line", // capped at 4096 bytes
	} {
		files := release("9.9.9")
		files["SHA256SUMS"] = []byte(content)
		r := runUpgrade(t, files, nil)
		assertUpgradeError(t, r.err, regexp.QuoteMeta(pattern))
		if !strings.Contains(r.err.Error(), "SHA256SUMS") {
			t.Fatalf("%q does not name SHA256SUMS", r.err)
		}
		if want := []string{"VERSION", "SHA256SUMS"}; !reflect.DeepEqual(r.requested, want) {
			t.Fatalf("requested %v for %q", r.requested, content)
		}
	}
}

func TestDigestMismatchOrTruncationNeverRunsTheBinary(t *testing.T) {
	binary := fakeBinary("9.9.9")
	for name, served := range map[string][]byte{
		"truncated": binary[:len(binary)-3],
		"different": []byte("evil\n"),
	} {
		t.Run(name, func(t *testing.T) {
			files := release("9.9.9")
			files[testBinary] = served
			r := runUpgrade(t, files, nil)
			assertUpgradeError(t, r.err, "SHA-256 mismatch")
			if len(r.runner.calls) != 0 {
				t.Fatalf("calls %v", r.runner.calls)
			}
		})
	}
}

func TestBinaryReportingAnotherVersionIsNotInstalled(t *testing.T) {
	r := runUpgrade(t, release("9.9.9"), func(f *fakeRunner) { f.reported = "9.9.8" })
	assertUpgradeError(t, r.err, `reports "backupctl 9.9.8", not "backupctl 9.9.9"`)
	if len(r.runner.installs()) != 0 {
		t.Fatalf("calls %v", r.runner.calls)
	}
}

func TestInstallerFailureIsReportedAndTemporaryDirectoryRemoved(t *testing.T) {
	r := runUpgrade(t, release("9.9.9"), func(f *fakeRunner) { f.installStatus = 7 })
	if want := "installer failed with exit status 7; version 1.2.3 is still installed"; r.err == nil || r.err.Error() != want {
		t.Fatalf("%v", r.err)
	}
	assertUpgradeError(t, r.err, "exit status 7")
	installs := r.runner.installs()
	if len(installs) != 1 {
		t.Fatalf("calls %v", r.runner.calls)
	}
	if _, err := os.Stat(filepath.Dir(installs[0].argv[0])); !os.IsNotExist(err) {
		t.Fatal("temporary directory must be removed")
	}
	if strings.Contains(r.stdout, "Upgraded") {
		t.Fatalf("stdout %q", r.stdout)
	}
}

func TestInstallerStartFailureIsAnUpgradeFailure(t *testing.T) {
	r := runUpgrade(t, release("9.9.9"), func(f *fakeRunner) {
		f.installErr = errs.FromErrno(13, "backupctl-linux-amd64")
	})
	assertUpgradeError(t, r.err, `^upgrade failed: .*backupctl-linux-amd64`)
}

func TestNetworkFailureIsReportedAsUpgradeError(t *testing.T) {
	r := runUpgrade(t, map[string]any{"VERSION": errors.New("no route")}, nil)
	if r.err == nil || r.err.Error() != "upgrade failed: no route" {
		t.Fatal(r.err)
	}
	assertUpgradeError(t, r.err, "no route")
}

func TestTemporaryDirectoryUsesTheUpgradePrefix(t *testing.T) {
	r := runUpgrade(t, release("9.9.9"), nil)
	if r.err != nil {
		t.Fatal(r.err)
	}
	parent := filepath.Base(filepath.Dir(r.runner.calls[0].argv[0]))
	if !strings.HasPrefix(parent, "homelab-backup-upgrade-") {
		t.Fatalf("temporary directory %q", parent)
	}
}

// The external name is the BACKUPCTL_FAILURE_TYPE contract (see package errs).
func TestUpgradeFailedExternalName(t *testing.T) {
	if got := UpgradeFailed.Name(); got != "UpgradeError" {
		t.Fatalf("external name %q, want UpgradeError", got)
	}
}
