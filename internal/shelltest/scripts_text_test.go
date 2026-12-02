package shelltest

// Text and structure assertions on the shell scripts, ported from
// tests/test_shell_scripts.py (same names, same order within each class).

import (
	"regexp"
	"strings"
	"testing"
)

// ---- DeploymentScriptTests (text cases)

func TestReleaseArchiveUsesFixedUmaskAndExportIgnores(t *testing.T) {
	workflow := readRepo(t, ".github/workflows/ci-release.yml")
	builder := readRepo(t, "scripts/build-release-archive.sh")
	attributes := strings.Split(strings.TrimSuffix(readRepo(t, ".gitattributes"), "\n"), "\n")

	assertContains(t, workflow, "scripts/build-release-archive.sh")
	assertContains(t, builder, "git -c tar.umask=0022 archive")
	assertNotContains(t, strings.ToLower(splitAfter(t, workflow, "  release:")), "python")
	want := []string{
		"/.codegraph export-ignore",
		"/.github export-ignore",
		"/.gitignore export-ignore",
	}
	if strings.Join(attributes, "\n") != strings.Join(want, "\n") {
		t.Errorf(".gitattributes = %q, want %q", attributes, want)
	}
}

// The release publishes the archive with its single-record SHA256SUMS
// (what the upgrader of 1.1.0 accepts), plus the bare binaries, built with
// the tested guide embedded, and their own checksum file. Every archive
// keeps install.sh, which that upgrader runs.
func TestReleasePublishesArchiveAndBareBinaries(t *testing.T) {
	workflow := readRepo(t, ".github/workflows/ci-release.yml")
	builder := readRepo(t, "scripts/build-release-archive.sh")
	publish := splitAfter(t, workflow, "gh release create")
	for _, asset := range []string{
		"dist/homelab-backup-*.tar.gz", "dist/SHA256SUMS", "dist/backupctl-linux-amd64",
		"dist/backupctl-linux-arm64", "dist/backupctl-SHA256SUMS",
	} {
		assertContains(t, publish, asset)
	}
	assertContains(t, workflow, "HOMELAB_REQUIRE_GUIDE=1 scripts/go-test.sh build")
	assertContains(t, workflow, "This build embeds GUIDE.html.")
	assertContains(t, builder, `sha256sum "$root.tar.gz" > SHA256SUMS`)
	assertContains(t, builder, "sha256sum backupctl-linux-amd64 backupctl-linux-arm64 > backupctl-SHA256SUMS")
	assertContains(t, builder, `git cat-file -e "$rev:install.sh"`)
	assertContains(t, builder, "This build embeds GUIDE.html.")
}

func TestShippedScriptsNeedNoPython(t *testing.T) {
	for _, name := range []string{
		"install.sh",
	} {
		t.Run(name, func(t *testing.T) {
			var code []string
			for _, line := range strings.Split(readRepo(t, name), "\n") {
				if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
					code = append(code, line)
				}
			}
			text := strings.Join(code, "\n")
			assertNotContains(t, strings.ToLower(text), "python")
			assertNotContains(t, text, "<<'PY'")
		})
	}
}

func TestVolumeHelperDependenciesArePinned(t *testing.T) {
	dockerfile := readRepo(t, "Dockerfile.volume-rsync")
	if !regexp.MustCompile(`FROM alpine:3\.24@sha256:[0-9a-f]{64}`).MatchString(dockerfile) {
		t.Error("base image is not alpine:3.24 pinned by digest")
	}
	// major.minor pins: Alpine drops superseded exact package revisions.
	for _, pkg := range []string{"acl", "attr", "coreutils", "rsync"} {
		if !regexp.MustCompile(`\b` + pkg + `~[0-9]+\.[0-9]+\s`).MatchString(dockerfile) {
			t.Errorf("%s has no major.minor pin", pkg)
		}
	}
}

func TestGitStagesOnlyTheEncryptedArchive(t *testing.T) {
	ignored := readRepo(t, ".gitignore")
	for _, path := range []string{"configs/restic-password", "configs/rclone.conf", "configs/config.yaml"} {
		assertContains(t, ignored, path)
	}
}

func TestWeeklyMaintenanceWaitsForTheGlobalLock(t *testing.T) {
	assertNotContains(t, readRepo(t, "systemd/homelab-backup-maintenance.service"), "--no-wait")
}

func TestRepositoryCheckIsNotMaintenanceCleanup(t *testing.T) {
	// Stop-the-bleeding change 4: restic check has its own service so a
	// failing check is visible and alerting instead of hidden in
	// ExecStopPost of maintenance.
	unit := readRepo(t, "systemd/homelab-backup-maintenance.service")
	assertNotContains(t, unit, "ExecStopPost")
	assertNotContains(t, unit, "backupctl check")
	if n := strings.Count(unit, "ExecStart="); n != 1 {
		t.Errorf("ExecStart= appears %d times, want 1", n)
	}
}
