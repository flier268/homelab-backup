package upgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/version"
)

// UpgradeFailed is the error kind for upgrade failures (a Failed error).
var UpgradeFailed = errs.NewKind("UpgradeError", errs.Failed)

const (
	// The release download URL, kept in a variable so tests can point it at
	// an httptest server.
	releaseBaseURLDefault = "https://github.com/flier268/homelab-backup/releases/latest/download"
	chunkBytes            = 1024 * 1024
	tempPrefix            = "homelab-backup-upgrade-"
)

// currentVersion is the running version; tests replace it.
var currentVersion = version.Version

// versionRE matches the whole VERSION asset.
var versionRE = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)\n?$`)

// checksumLineRE matches one SHA256SUMS record.
var checksumLineRE = regexp.MustCompile(`^([0-9a-f]{64})  (\S+)$`)

// goarch is the architecture whose binary is installed; tests replace it.
var goarch = runtime.GOARCH

func upgradeError(format string, args ...any) error {
	return errs.Errorf(UpgradeFailed, format, args...)
}

// readSmall reads a small text asset, at most limit bytes of it.
func readSmall(name string, limit int64) (string, error) {
	response, err := openAsset(name)
	if err != nil {
		return "", err
	}
	defer response.Close()
	raw, err := io.ReadAll(io.LimitReader(response, limit))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// latestVersion reads VERSION. The version is returned as digit strings
// (they can exceed any integer width), not yet normalised.
func latestVersion() (ver [3]string, err error) {
	raw, err := readSmall("VERSION", 64)
	if err != nil {
		return ver, err
	}
	match := versionRE.FindStringSubmatch(raw)
	if match == nil {
		return ver, upgradeError("release VERSION is not an X.Y.Z version")
	}
	copy(ver[:], match[1:4])
	return ver, nil
}

// binaryDigest reads SHA256SUMS and returns the digest recorded for name.
func binaryDigest(name string) (string, error) {
	raw, err := readSmall("SHA256SUMS", 4096)
	if err != nil {
		return "", err
	}
	digest := ""
	for _, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
		match := checksumLineRE.FindStringSubmatch(line)
		if match == nil {
			return "", upgradeError("release SHA256SUMS has a malformed line: %q", line)
		}
		if match[2] == name {
			if digest != "" {
				return "", upgradeError("release SHA256SUMS lists %s twice", name)
			}
			digest = match[1]
		}
	}
	if digest == "" {
		return "", upgradeError("release SHA256SUMS has no record for %s", name)
	}
	return digest, nil
}

// download fetches the asset name into destination and verifies its
// SHA-256 digest.
func download(name, expectedDigest, destination string) (err error) {
	response, err := openAsset(name)
	if err != nil {
		return err
	}
	defer response.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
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
			"release binary SHA-256 mismatch: expected %s, got %s", expectedDigest, got)
	}
	return nil
}

// Upgrade upgrades to the latest release.
func Upgrade() error {
	err := upgrade()
	// Network, file and installer-start failures are reported as upgrade
	// failures; UpgradeErrors already carry their own message.
	if err != nil && errs.Is(err, errs.Recoverable) && !errs.Is(err, UpgradeFailed) {
		return upgradeError("upgrade failed: %w", err)
	}
	return err
}

func upgrade() (err error) {
	current := strings.Split(currentVersion, ".")
	latest, err := latestVersion()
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
	if goarch != "amd64" && goarch != "arm64" {
		return upgradeError("unsupported architecture %s (homelab-backup ships linux/amd64 and linux/arm64 only)", goarch)
	}
	binaryName := "backupctl-linux-" + goarch
	digest, err := binaryDigest(binaryName)
	if err != nil {
		return err
	}
	temporary, err := makeTempDir()
	if err != nil {
		return err
	}
	// TemporaryDirectory cleanup on every path.
	defer os.RemoveAll(temporary)

	binary := filepath.Join(temporary, binaryName)
	fmt.Fprintf(stdio.Out, "Downloading homelab-backup %s...\n", latestVersion)
	if err := download(binaryName, digest, binary); err != nil {
		return err
	}
	if err := os.Chmod(binary, 0o700); err != nil {
		return errs.FromOS(err)
	}
	// The binary must be the release VERSION names.
	reported, err := run([]string{binary, "--version"},
		runner.Options{Dir: temporary, NoCheck: true, Quiet: true, Capture: true})
	if err != nil {
		return err
	}
	if want := "backupctl " + latestVersion; reported.ReturnCode != 0 || strings.TrimSpace(reported.Stdout) != want {
		return upgradeError("downloaded binary reports %q, not %q", strings.TrimSpace(reported.Stdout), want)
	}
	fmt.Fprintf(stdio.Out, "Installing homelab-backup %s...\n", latestVersion)
	// The new binary installs itself; no "+" echo line, and a failing exit
	// status is reported below.
	result, err := run([]string{binary, "install"},
		runner.Options{Dir: temporary, NoCheck: true, Quiet: true})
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

// CmdUpgrade runs the upgrade subcommand.
func CmdUpgrade() error { return Upgrade() }

// normalizeNumber strips leading zeros from a string of ASCII digits.
func normalizeNumber(s string) string {
	s = strings.TrimLeft(s, "0")
	if s == "" {
		return "0"
	}
	return s
}

// compareVersions compares two version tuples of decimal strings element by
// element as numbers, a shorter prefix first. It returns -1, 0 or 1.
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
