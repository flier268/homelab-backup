package shelltest

// Text and structure assertions on the shell scripts, ported from
// tests/test_shell_scripts.py (same names, same order within each class).

import (
	"regexp"
	"strings"
	"testing"
)

// ---- RestoreConfigsTests (text cases)

func TestRestoreCopiesUntrustedArchiveBeforeDecryption(t *testing.T) {
	script := readRepo(t, "restore-configs.sh")
	copyAt := index(t, script, "copy_untrusted_regular_file")
	decrypt := index(t, script, "age --decrypt")
	assertLess(t, copyAt, decrypt, "copy before decrypt")
	assertContains(t, script, `"$WORK_DIR/configs.zip.age"`)
	assertNotContains(t, script, "minisign")
	assertNotContains(t, script, "--sha256")
}

func TestRestoreAcceptsOnlyEncryptedArchiveAndPastedIdentity(t *testing.T) {
	script := readRepo(t, "restore-configs.sh")
	assertContains(t, script, "if ((EUID != 0)); then")
	assertContains(t, script, "homelab-backup-configs.zip.age")
	assertContains(t, script, "age --decrypt -i -")
	assertNotContains(t, script, "verify_archive_sha256")
	assertContains(t, script, `require_runtime_tmpfs "$RUNTIME_DIR"`)
	assertNotContains(t, script, "sudo install")
	assertNotContains(t, script, "$CONFIGS_DIR/restic-password")
}

func TestRestoreValidatesArchiveMembersBeforeInstalling(t *testing.T) {
	script := readRepo(t, "restore-configs.sh")
	extraction := index(t, script, "validate_and_extract_archive ")
	validation := index(t, script, `preflight_config_bundle "$WORK_DIR/extracted"`)
	publish := index(t, script, `publish_config_bundle "$WORK_DIR/extracted"`)
	assertLess(t, extraction, validation, "extraction before validation")
	assertLess(t, validation, publish, "validation before publish")
}

func TestRestorePreflightAndLockPrecedePublication(t *testing.T) {
	script := readRepo(t, "restore-configs.sh")
	preflight := index(t, script, `preflight_config_bundle "$WORK_DIR/extracted"`)
	lock := index(t, script, `acquire_config_locks "$current_lock"`)
	publish := index(t, script, `publish_config_bundle "$WORK_DIR/extracted"`)
	assertLess(t, preflight, lock, "preflight before lock")
	assertLess(t, lock, publish, "lock before publish")
}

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

func TestConfigBackupRevalidatesGenerationAfterLocking(t *testing.T) {
	script := readRepo(t, "backup-configs.sh")
	function := splitBefore(splitAfter(t, script, "acquire_consistent_global_operation_lock() {"), "\n}")
	if n := strings.Count(function, "configured_lock_file"); n < 2 {
		t.Errorf("configured_lock_file appears %d times, want >= 2", n)
	}
	assertContains(t, function, "confirmed_lock")
	assertContains(t, function, "continue")
	assertContains(t, script, "acquire_consistent_global_operation_lock")
}

func TestConfigScriptsShareOnePinnedHelperRuntime(t *testing.T) {
	adapter := readRepo(t, "config-ops-runtime.sh")
	for _, name := range []string{"backup-configs.sh", "restore-configs.sh"} {
		assertContains(t, readRepo(t, name), `source "$ROOT_DIR/config-ops-runtime.sh"`)
	}
	assertContains(t, adapter, "resolve_config_ops_runtime")
	assertContains(t, adapter, `[[ -z "$CONFIG_OPS_BINARY" ]] || return 0`)
	assertContains(t, adapter, "readlink -f -- /usr/local/lib/homelab-backup/current")
	assertContains(t, adapter, `flock -s "$lease_fd"`)
	assertContains(t, adapter, `CONFIG_OPS_BINARY="$release/backupctl"`)
	assertContains(t, adapter, "$CONFIG_OPS_SOURCE_DIR/dist/backupctl-linux-amd64")
}

func TestConfigScriptsNeedNoPython(t *testing.T) {
	for _, name := range []string{
		"backup-configs.sh", "restore-configs.sh", "config-ops-runtime.sh",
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

func TestConfigArchiveIsEncryptedBeforeLeavingRuntimeTmpfs(t *testing.T) {
	script := readRepo(t, "backup-configs.sh")
	assertContains(t, script, `require_runtime_tmpfs "$RUNTIME_DIR"`)
	assertContains(t, script, "age --encrypt -R -")
	assertContains(t, script, ".zip.age")
	assertContains(t, script, "trap cleanup EXIT")
	assertNotContains(t, script, "ZIP itself is not encrypted")
}

func TestConfigArchiveUsesOnlyAgeEncryption(t *testing.T) {
	script := readRepo(t, "backup-configs.sh")
	assertNotContains(t, script, "minisign")
	assertNotContains(t, script, ".minisig")
	assertNotContains(t, script, "archive_sha256")
	assertNotContains(t, script, "TRUSTED_SHA256")
}

func TestConfigBackupIsRootOnly(t *testing.T) {
	script := readRepo(t, "backup-configs.sh")
	assertContains(t, script, "if ((EUID != 0)); then")
	assertNotContains(t, script, "sudo cat")
}

func TestGitStagesOnlyTheEncryptedArchive(t *testing.T) {
	ignored := readRepo(t, ".gitignore")
	for _, path := range []string{"configs/restic-password", "configs/rclone.conf", "configs/config.yaml"} {
		assertContains(t, ignored, path)
	}
	script := readRepo(t, "backup-configs.sh")
	assertContains(t, script, "configs/homelab-backup-configs.zip.age")
	assertContains(t, script, "add -f --")
	assertNotContains(t, script, ".minisig")
	assertNotContains(t, script, "add -f -- \\\n      configs/restic-password")
	assertNotContains(t, script, "for legacy in")
	assertNotContains(t, script, `runuser --user "$git_user" -- rm -f`)
}

func TestPrivateGitConfirmationPrecedesAutomaticForceAdd(t *testing.T) {
	script := readRepo(t, "backup-configs.sh")
	main := splitAfter(t, script, "main() {")
	assertContains(t, script, "remote -v")
	assertContains(t, script, "Type PRIVATE to continue with Git")
	assertContains(t, script, `[[ "$private_confirmation" != 'PRIVATE' ]]`)
	assertLess(t, index(t, main, "Type PRIVATE"), index(t, main, "commit_git_archive_transaction"),
		"PRIVATE confirmation before commit")
	assertNotContains(t, script, "Run git add and commit")
}

func TestConfigGitCommandsAlwaysRunAsANonRootUser(t *testing.T) {
	script := readRepo(t, "backup-configs.sh")
	assertContains(t, script, "git_user=")
	assertContains(t, script, "git_uid=")
	assertContains(t, script, "((git_uid == 0))")
	assertContains(t, script, `runuser --user "$git_user" -- git`)
	assertContains(t, script, "publish_ciphertext_for_user")
	assertNotContains(t, script, `git -c "safe.directory=`)
}

func TestDecryptedArchiveHasOutputAndMemberSizeLimits(t *testing.T) {
	for _, name := range []string{"backup-configs.sh", "restore-configs.sh"} {
		assertContains(t, readRepo(t, name), "ulimit -f 131072")
	}
	// The member cap moved with the ZIP handling into config-ops.
	assertContains(t, readRepo(t, "backup-configs.sh"), "run_config_ops validate-archive")
	assertContains(t, readRepo(t, "restore-configs.sh"), "run_config_ops extract-archive")
	assertContains(t, readRepo(t, "internal/configops/archive.go"), "memberLimit = 16 * mib")
}

func TestConfigKeyRotationDecryptsValidatesAndAtomicallyReencrypts(t *testing.T) {
	script := readRepo(t, "backup-configs.sh")
	assertContains(t, script, "--rotate")
	rotation := splitBefore(splitAfter(t, script, "rotate_key() {"), "\n}")
	copyAt := index(t, rotation, "copy_rotation_archive_as_user")
	decrypt := index(t, rotation, "decrypt_with_pasted_identity")
	validate := index(t, rotation, "validate_archive")
	encrypt := index(t, rotation, "encrypt_archive")
	publish := index(t, rotation, "publish_ciphertext_for_user")
	assertLess(t, copyAt, decrypt, "copy before decrypt")
	assertLess(t, decrypt, validate, "decrypt before validate")
	assertLess(t, validate, encrypt, "validate before encrypt")
	assertLess(t, encrypt, publish, "encrypt before publish")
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
