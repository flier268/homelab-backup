package shelltest

// Text and structure assertions on the shell scripts.

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestReleasePublishesBareBinariesWithChecksumsAndVersion(t *testing.T) {
	workflow := readRepo(t, ".github/workflows/ci-release.yml")
	builder := readRepo(t, "scripts/build-release-assets.sh")
	assertContains(t, workflow, "scripts/build-release-assets.sh")
	assertNotContains(t, strings.ToLower(splitAfter(t, workflow, "  release:")), "python")
	publish := splitAfter(t, workflow, "gh release create")
	for _, asset := range []string{
		"dist/backupctl-linux-amd64", "dist/backupctl-linux-arm64", "dist/SHA256SUMS", "dist/VERSION",
	} {
		assertContains(t, publish, asset)
	}
	assertNotContains(t, publish, "tar.gz")
	assertContains(t, workflow, "HOMELAB_REQUIRE_WEBUI=1 scripts/go-test.sh build")
	assertContains(t, workflow, "This build embeds the web UI.")
	// The names and format internal/upgrade reads.
	assertContains(t, builder, "sha256sum backupctl-linux-amd64 backupctl-linux-arm64 > SHA256SUMS")
	assertContains(t, builder, `printf '%s\n' "$version" > "$out_dir/VERSION"`)
	assertContains(t, builder, "This build embeds the web UI.")
}

func TestVolumeHelperDependenciesArePinned(t *testing.T) {
	dockerfile := readRepo(t, "Dockerfile.volume-rsync")
	if !regexp.MustCompile(`FROM docker\.io/library/alpine:3\.24@sha256:[0-9a-f]{64}`).MatchString(dockerfile) {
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
	for _, path := range []string{"configs/restic-password", "configs/rclone.conf", "configs/config.yaml", "configs/repository.env"} {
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
	assertNotContains(t, unit, "backupctl repo check")
	if n := strings.Count(unit, "ExecStart="); n != 1 {
		t.Errorf("ExecStart= appears %d times, want 1", n)
	}
}

func TestVMUsesThePinnedGoVersion(t *testing.T) {
	m := regexp.MustCompile(`GO_IMAGE=golang:([0-9.]+)-`).FindStringSubmatch(readRepo(t, "scripts/go-test.sh"))
	if m == nil {
		t.Fatal("scripts/go-test.sh has no GO_IMAGE version")
	}
	assertContains(t, readRepo(t, "vm-guest-e2e.sh"), "GO_VERSION="+m[1])
}

func TestEveryParityScenarioHasAGolden(t *testing.T) {
	var scenarios, goldens []string
	files, _ := filepath.Glob(filepath.Join(repoRoot, "parity", "scenarios", "*.yaml"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`(?m)^ {0,2}- name: (\S+)$`).FindAllStringSubmatch(string(data), -1) {
			scenarios = append(scenarios, m[1])
		}
	}
	files, _ = filepath.Glob(filepath.Join(repoRoot, "parity", "golden", "*.txt"))
	for _, file := range files {
		goldens = append(goldens, strings.TrimSuffix(filepath.Base(file), ".txt"))
	}
	slices.Sort(scenarios)
	slices.Sort(goldens)
	if len(scenarios) == 0 || !slices.Equal(scenarios, goldens) {
		t.Errorf("parity/scenarios and parity/golden differ (record the new scenario with parity/run.sh record):\nscenarios %q\ngoldens %q", scenarios, goldens)
	}
}
