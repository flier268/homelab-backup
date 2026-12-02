package upgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/version"
)

// UpgradeError is upgrade.UpgradeError (a RuntimeError).
var UpgradeError = errs.NewKind("UpgradeError", errs.RuntimeError)

const (
	// RELEASE_BASE_URL in Python; a variable so tests can point it at an
	// httptest server.
	releaseBaseURLDefault = "https://github.com/flier268/homelab-backup/releases/latest/download"
	chunkBytes            = 1024 * 1024
	tempPrefix            = "homelab-backup-upgrade-"
)

// currentVersion is homelab_backup.VERSION as seen by upgrade.py; tests
// replace it (mock.patch.object(upgrade, 'VERSION', ...)).
var currentVersion = version.Version

// checksumRE is CHECKSUM_RE; Python uses fullmatch, so anchor both ends
// (in Go "$" without (?m) matches only at the end of the text).
var checksumRE = regexp.MustCompile(
	`^([0-9a-f]{64})  (homelab-backup-(\d+)\.(\d+)\.(\d+))\.tar\.gz\n?$`)

func upgradeError(format string, args ...any) error {
	return errs.Errorf(UpgradeError, format, args...)
}

// latestRelease ports _latest_release. The version is returned as digit
// strings (they can exceed any integer width), not yet normalised.
func latestRelease() (ver [3]string, rootName, digest string, err error) {
	response, err := openAsset("SHA256SUMS")
	if err != nil {
		return ver, "", "", err
	}
	defer response.Close()
	// response.read(4096)
	raw, err := io.ReadAll(io.LimitReader(response, 4096))
	if err != nil {
		return ver, "", "", err
	}
	match := checksumRE.FindStringSubmatch(string(raw))
	if match == nil {
		return ver, "", "", upgradeError(
			"release SHA256SUMS is not a single homelab-backup archive record")
	}
	copy(ver[:], match[3:6])
	return ver, match[2], match[1], nil
}

// download ports _download.
func download(name, expectedDigest, destination string) (err error) {
	response, err := openAsset(name)
	if err != nil {
		return err
	}
	defer response.Close()
	// destination.open('xb')
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return errs.FromOS(err)
	}
	defer func() {
		if closeErr := output.Close(); err == nil && closeErr != nil {
			err = errs.FromOS(closeErr)
		}
	}()
	digest := sha256.New()
	buf := make([]byte, chunkBytes)
	for {
		n, readErr := io.ReadFull(response, buf)
		if n > 0 {
			if _, err := output.Write(buf[:n]); err != nil {
				return errs.FromOS(err)
			}
			digest.Write(buf[:n])
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != expectedDigest {
		return upgradeError(
			"release archive SHA-256 mismatch: expected %s, got %s", expectedDigest, got)
	}
	return nil
}

// extract ports _extract; it returns the unpacked release root.
func extract(archivePath, destination, rootName string) (string, error) {
	if err := extractAll(archivePath, destination); err != nil {
		return "", err
	}
	sourceRoot := filepath.Join(destination, rootName)
	// Path.is_file() follows symlinks.
	if info, err := os.Stat(filepath.Join(sourceRoot, "install.sh")); err != nil || !info.Mode().IsRegular() {
		return "", upgradeError("release archive has no %s/install.sh", rootName)
	}
	return sourceRoot, nil
}

// Upgrade ports upgrade.upgrade.
func Upgrade() error {
	err := upgrade()
	// Network, file, archive and installer-start failures are reported as
	// upgrade failures; UpgradeErrors already carry their own message.
	if err != nil && errs.Is(err, errs.Exception) && !errs.Is(err, UpgradeError) {
		return upgradeError("upgrade failed: %w", err)
	}
	return err
}

func upgrade() (err error) {
	current := strings.Split(currentVersion, ".")
	latest, rootName, digest, err := latestRelease()
	if err != nil {
		return err
	}
	for i := range latest {
		latest[i] = normalizeNumber(latest[i])
	}
	latestVersion := strings.Join(latest[:], ".")
	if compareVersions(latest[:], current) <= 0 {
		fmt.Fprintf(stdio.Out, "Already up to date: installed %s, latest stable %s.\n",
			currentVersion, latestVersion)
		return nil
	}
	temporary, err := makeTempDir()
	if err != nil {
		return err
	}
	// TemporaryDirectory cleanup on every path.
	defer os.RemoveAll(temporary)

	archiveName := rootName + ".tar.gz"
	archivePath := filepath.Join(temporary, archiveName)
	fmt.Fprintf(stdio.Out, "Downloading homelab-backup %s...\n", latestVersion)
	if err := download(archiveName, digest, archivePath); err != nil {
		return err
	}
	sourceRoot, err := extract(archivePath, temporary, rootName)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdio.Out, "Installing homelab-backup %s...\n", latestVersion)
	// subprocess.run([...], cwd=..., check=False): no "+" echo line.
	result, err := run([]string{"/bin/bash", "install.sh"},
		runner.Options{Dir: sourceRoot, NoCheck: true, Quiet: true})
	if err != nil {
		return err
	}
	if result.ReturnCode != 0 {
		return upgradeError("installer failed with exit status %d; version %s is still installed",
			result.ReturnCode, currentVersion)
	}
	fmt.Fprintf(stdio.Out, "Upgraded homelab-backup %s -> %s.\n", currentVersion, latestVersion)
	return nil
}

// CmdUpgrade ports cmd_upgrade.
func CmdUpgrade() error { return Upgrade() }

// normalizeNumber is str(int(s)) for a string of ASCII digits.
func normalizeNumber(s string) string {
	s = strings.TrimLeft(s, "0")
	if s == "" {
		return "0"
	}
	return s
}

// compareVersions compares two version tuples of decimal strings the way
// Python compares tuples of ints (element by element, shorter prefix
// first). Returns -1, 0 or 1.
func compareVersions(a, b []string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		x, y := normalizeNumber(a[i]), normalizeNumber(b[i])
		switch {
		case len(x) != len(y):
			if len(x) < len(y) {
				return -1
			}
			return 1
		case x != y:
			if x < y {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}
