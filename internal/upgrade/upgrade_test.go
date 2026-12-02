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
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
)

type install struct {
	argv         []string
	cwd          string
	hadInstaller bool
	opts         runner.Options
}

// installerError, when set, is what the fake installer call returns.
var installerError error

type run1 struct {
	requested []string
	installs  []install
	stdout    string
	err       error
}

// runUpgrade runs Upgrade() against fake release assets. A value that is an
// error is returned by the fake openAsset.
func runUpgrade(t *testing.T, files map[string]any, installerStatus int) run1 {
	t.Helper()
	var result run1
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

	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
		_, statErr := os.Stat(filepath.Join(opts.Dir, "install.sh"))
		result.installs = append(result.installs, install{argv, opts.Dir, statErr == nil, opts})
		return runner.Result{Argv: argv, ReturnCode: installerStatus}, installerError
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

func TestNewerReleaseIsVerifiedUnpackedAndInstalled(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	r := runUpgrade(t, map[string]any{
		"SHA256SUMS":                  checksums(archive, "9.9.9"),
		"homelab-backup-9.9.9.tar.gz": archive,
	}, 0)

	if r.err != nil {
		t.Fatal(r.err)
	}
	if want := []string{"SHA256SUMS", "homelab-backup-9.9.9.tar.gz"}; !reflect.DeepEqual(r.requested, want) {
		t.Fatalf("requested %v", r.requested)
	}
	if len(r.installs) != 1 {
		t.Fatalf("installs %v", r.installs)
	}
	got := r.installs[0]
	if want := []string{"/bin/bash", "install.sh"}; !reflect.DeepEqual(got.argv, want) {
		t.Fatalf("argv %v", got.argv)
	}
	if filepath.Base(got.cwd) != "homelab-backup-9.9.9" {
		t.Fatalf("cwd %q", got.cwd)
	}
	if !got.hadInstaller {
		t.Fatal("install.sh was not in the working directory")
	}
	if _, err := os.Stat(got.cwd); !os.IsNotExist(err) {
		t.Fatal("temporary tree must be removed")
	}
	if !strings.Contains(r.stdout, "1.2.3 -> 9.9.9") {
		t.Fatalf("stdout %q", r.stdout)
	}
	want := "Downloading homelab-backup 9.9.9...\nInstalling homelab-backup 9.9.9...\nUpgraded homelab-backup 1.2.3 -> 9.9.9.\n"
	if r.stdout != want {
		t.Fatalf("stdout %q, want %q", r.stdout, want)
	}
}

func TestSameOrOlderReleaseDownloadsAndInstallsNothing(t *testing.T) {
	for _, version := range []string{"1.2.3", "1.2.2", "0.9.9"} {
		t.Run(version, func(t *testing.T) {
			archive := releaseArchive(t, version, nil)
			r := runUpgrade(t, map[string]any{"SHA256SUMS": checksums(archive, version)}, 0)
			if r.err != nil {
				t.Fatal(r.err)
			}
			if want := []string{"SHA256SUMS"}; !reflect.DeepEqual(r.requested, want) {
				t.Fatalf("requested %v", r.requested)
			}
			if len(r.installs) != 0 {
				t.Fatalf("installs %v", r.installs)
			}
			want := "Already up to date: installed 1.2.3, latest stable " + version + ".\n"
			if r.stdout != want {
				t.Fatalf("stdout %q", r.stdout)
			}
		})
	}
}

func TestVersionsCompareNumerically(t *testing.T) {
	archive := releaseArchive(t, "1.10.0", nil)
	r := runUpgrade(t, map[string]any{
		"SHA256SUMS":                   checksums(archive, "1.10.0"),
		"homelab-backup-1.10.0.tar.gz": archive,
	}, 0)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(r.installs) != 1 {
		t.Fatalf("installs %v", r.installs)
	}
}

func TestVersionComparisonEdgeCases(t *testing.T) {
	// Digit groups are compared as numbers of any width, and the printed
	// version is the integer-normalised one (str(int(part))).
	archive := releaseArchive(t, "01.2.3", nil)
	r := runUpgrade(t, map[string]any{"SHA256SUMS": checksums(archive, "01.2.3")}, 0)
	if r.err != nil || r.stdout != "Already up to date: installed 1.2.3, latest stable 1.2.3.\n" {
		t.Fatalf("%v %q", r.err, r.stdout)
	}
	huge := "99999999999999999999999999.0.0"
	archive = releaseArchive(t, huge, nil)
	r = runUpgrade(t, map[string]any{
		"SHA256SUMS":                         checksums(archive, huge),
		"homelab-backup-" + huge + ".tar.gz": archive,
	}, 0)
	if r.err != nil || len(r.installs) != 1 {
		t.Fatalf("%v %v", r.err, r.installs)
	}
}

func TestMalformedChecksumFileIsRejected(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	record := checksums(archive, "9.9.9")
	for _, content := range [][]byte{
		{},
		[]byte("not a checksum\n"),
		append(append([]byte(nil), record...), record...),
		bytes.Replace(record, []byte("homelab-backup-"), []byte("../evil-"), 1),
		bytes.Replace(record, []byte(".tar.gz"), []byte("-rc1.tar.gz"), 1),
		append(append([]byte(nil), record...), '\n'), // fullmatch allows one "\n" only
	} {
		r := runUpgrade(t, map[string]any{"SHA256SUMS": content}, 0)
		assertUpgradeError(t, r.err, "SHA256SUMS")
		if want := []string{"SHA256SUMS"}; !reflect.DeepEqual(r.requested, want) {
			t.Fatalf("requested %v for %q", r.requested, content)
		}
	}
}

func TestChecksumFileWithoutTrailingNewlineIsAccepted(t *testing.T) {
	archive := releaseArchive(t, "1.2.3", nil)
	record := bytes.TrimSuffix(checksums(archive, "1.2.3"), []byte("\n"))
	r := runUpgrade(t, map[string]any{"SHA256SUMS": record}, 0)
	if r.err != nil || !strings.HasPrefix(r.stdout, "Already up to date") {
		t.Fatalf("%v %q", r.err, r.stdout)
	}
}

func TestChecksumFileIsCappedAt4096Bytes(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	record := checksums(archive, "9.9.9")
	padded := append(append([]byte(nil), record...), bytes.Repeat([]byte(" "), 5000)...)
	r := runUpgrade(t, map[string]any{"SHA256SUMS": padded}, 0)
	assertUpgradeError(t, r.err, "SHA256SUMS")
}

func TestDigestMismatchOrTruncationNeverReachesTheInstaller(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	for name, served := range map[string][]byte{
		"truncated": archive[:len(archive)-10],
		"different": releaseArchive(t, "9.9.9", []entry{
			file("homelab-backup-9.9.9/install.sh", "#!/bin/bash\nexit 1\n"),
		}),
	} {
		t.Run(name, func(t *testing.T) {
			r := runUpgrade(t, map[string]any{
				"SHA256SUMS":                  checksums(archive, "9.9.9"),
				"homelab-backup-9.9.9.tar.gz": served,
			}, 0)
			assertUpgradeError(t, r.err, "SHA-256 mismatch")
			if len(r.installs) != 0 {
				t.Fatalf("installs %v", r.installs)
			}
		})
	}
}

func TestAbsoluteMemberIsRejectedAndNothingIsInstalled(t *testing.T) {
	outside := "/tmp/homelab-backup-upgrade-test-escape"
	os.Remove(outside)
	archive := releaseArchive(t, "9.9.9", []entry{
		file("homelab-backup-9.9.9/install.sh", "#!/bin/bash\n"),
		file(outside, "escaped\n"),
	})
	r := runUpgrade(t, map[string]any{
		"SHA256SUMS":                  checksums(archive, "9.9.9"),
		"homelab-backup-9.9.9.tar.gz": archive,
	}, 0)
	assertUpgradeError(t, r.err, "absolute")
	if len(r.installs) != 0 {
		t.Fatal("installer ran")
	}
	if _, err := os.Lstat(outside); err == nil {
		os.Remove(outside)
		t.Fatal("absolute member escaped the temporary tree")
	}
}

func TestArchiveEscapingItsDirectoryIsRejected(t *testing.T) {
	for _, bad := range []entry{
		file("../escape.sh", "escaped\n"),
		symlink("homelab-backup-9.9.9/link", "/etc/passwd"),
		symlink("homelab-backup-9.9.9/link", "../../outside"),
	} {
		t.Run(bad.name+" "+bad.link, func(t *testing.T) {
			archive := releaseArchive(t, "9.9.9", []entry{
				file("homelab-backup-9.9.9/install.sh", "#!/bin/bash\n"),
				bad,
			})
			r := runUpgrade(t, map[string]any{
				"SHA256SUMS":                  checksums(archive, "9.9.9"),
				"homelab-backup-9.9.9.tar.gz": archive,
			}, 0)
			assertUpgradeError(t, r.err, "upgrade failed")
			if len(r.installs) != 0 {
				t.Fatalf("installs %v", r.installs)
			}
		})
	}
}

func TestArchiveWithoutInstallerIsRejected(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", []entry{file("homelab-backup-9.9.9/README.md", "hello\n")})
	r := runUpgrade(t, map[string]any{
		"SHA256SUMS":                  checksums(archive, "9.9.9"),
		"homelab-backup-9.9.9.tar.gz": archive,
	}, 0)
	assertUpgradeError(t, r.err, "install.sh")
	if r.err.Error() != "release archive has no homelab-backup-9.9.9/install.sh" {
		t.Fatal(r.err)
	}
	if len(r.installs) != 0 {
		t.Fatalf("installs %v", r.installs)
	}
}

func TestInstallerFailureIsReportedAndTemporaryTreeRemoved(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	r := runUpgrade(t, map[string]any{
		"SHA256SUMS":                  checksums(archive, "9.9.9"),
		"homelab-backup-9.9.9.tar.gz": archive,
	}, 7)
	assertUpgradeError(t, r.err, "exit status 7.*1.2.3 is still installed")
	if want := "installer failed with exit status 7; version 1.2.3 is still installed"; r.err.Error() != want {
		t.Fatalf("%q", r.err)
	}
	if len(r.installs) != 1 {
		t.Fatalf("installs %v", r.installs)
	}
	if _, err := os.Stat(r.installs[0].cwd); !os.IsNotExist(err) {
		t.Fatal("temporary tree must be removed")
	}
	if strings.Contains(r.stdout, "Upgraded") {
		t.Fatalf("stdout %q", r.stdout)
	}
}

func TestInstallerStartFailureIsAnUpgradeFailure(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	installerError = errs.FromErrno(2, "/bin/bash")
	t.Cleanup(func() { installerError = nil })
	r := runUpgrade(t, map[string]any{
		"SHA256SUMS":                  checksums(archive, "9.9.9"),
		"homelab-backup-9.9.9.tar.gz": archive,
	}, 0)
	assertUpgradeError(t, r.err, `^upgrade failed: .*/bin/bash`)
	opts := r.installs[0].opts
	if !opts.Quiet || !opts.NoCheck {
		t.Fatalf("the installer must run quietly without exit-status checking; got %+v", opts)
	}
}

func TestNetworkFailureIsReportedAsUpgradeError(t *testing.T) {
	r := runUpgrade(t, map[string]any{
		"SHA256SUMS": errors.New("no route"),
	}, 0)
	assertUpgradeError(t, r.err, "no route")
	if r.err.Error() != "upgrade failed: no route" {
		t.Fatal(r.err)
	}
}

func TestTemporaryDirectoryUsesThePythonPrefix(t *testing.T) {
	archive := releaseArchive(t, "9.9.9", nil)
	r := runUpgrade(t, map[string]any{
		"SHA256SUMS":                  checksums(archive, "9.9.9"),
		"homelab-backup-9.9.9.tar.gz": archive,
	}, 0)
	if r.err != nil {
		t.Fatal(r.err)
	}
	parent := filepath.Base(filepath.Dir(r.installs[0].cwd))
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
