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
		"install.sh", "uninstall.sh",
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

func TestInstallerAnchorsRelativeSourcesToItsOwnDirectory(t *testing.T) {
	script := readRepo(t, "install.sh")
	assertContains(t, script, "ROOT_DIR=")
	assertContains(t, script, `cd -- "$ROOT_DIR"`)
}

func TestUninstallerRemovesInstalledAssetsButPreservesDataByDefault(t *testing.T) {
	script := readRepo(t, "uninstall.sh")
	assertContains(t, script, `systemctl disable --now "$unit"`)
	assertContains(t, script, "systemctl daemon-reload")
	assertContains(t, script, `rm -f -- "$LAUNCHER"`)
	assertContains(t, script, `docker image rm "$helper_image"`)
	assertContains(t, script, `rm -rf -- "$LIB_ROOT"`)
	purge := splitAfter(t, script, "if (( PURGE )); then")
	assertContains(t, purge, "/etc/homelab-backup")
	assertContains(t, purge, "/var/lib/homelab-backup")
	assertContains(t, purge, "/var/cache/homelab-backup")
	assertNotContains(t, script, "rm -rf -- /srv")
	assertNotContains(t, script, "apt-get remove")
}

func TestUninstallerRefusesToRemoveAnActiveRelease(t *testing.T) {
	script := readRepo(t, "uninstall.sh")
	lease := index(t, script, `exec {lease_fd}<"$release/.lease"`)
	exclusive := indexFrom(t, script, `flock -n -x "$lease_fd"`, lease)
	removal := indexFrom(t, script, `rm -rf -- "$LIB_ROOT"`, exclusive)
	assertLess(t, lease, exclusive, "lease before flock")
	assertLess(t, exclusive, removal, "flock before removal")
	assertContains(t, script, "an active process still uses release")
}

func TestInstallerInstallsPackage(t *testing.T) {
	script := readRepo(t, "install.sh")
	assertContains(t, script, "LIB_ROOT=/usr/local/lib/homelab-backup")
	assertNotContains(t, script, `rm -rf -- "$LIB_ROOT"`)
	assertContains(t, script, `RELEASES_ROOT="$LIB_ROOT/releases"`)
	assertContains(t, script, `CURRENT_ROOT="$LIB_ROOT/current"`)
	assertContains(t, script, "RELEASE_NEXT=")
	assertContains(t, script, `install -m 0755 "$BINARY" "$RELEASE_NEXT/backupctl"`)
	assertContains(t, script, `install -m 0644 GUIDE.html "$RELEASE_NEXT/GUIDE.html"`)
	assertContains(t, script, `BINARY="$ROOT_DIR/dist/backupctl-linux-$GOARCH"`)
	assertContains(t, script, `scripts/go-test.sh build "$BUILD_DIR"`)
}

func TestInstallerMapsOnlySupportedArchitectures(t *testing.T) {
	script := readRepo(t, "install.sh")
	mapping := splitBefore(splitAfter(t, script, `case "$(uname -m)" in`), "esac")
	assertContains(t, mapping, "x86_64) GOARCH=amd64 ;;")
	assertContains(t, mapping, "aarch64) GOARCH=arm64 ;;")
	assertContains(t, mapping, "unsupported architecture")
	assertLess(t, index(t, script, "unsupported architecture"), index(t, script, "apt-get update"),
		"architecture check before apt-get update")
}

func TestInstallerChecksBinaryVersionAgainstSource(t *testing.T) {
	script := readRepo(t, "install.sh")
	assertContains(t, script, "internal/version/version.go")
	check := index(t, script, `"$BINARY_VERSION" != "backupctl $EXPECTED_VERSION"`)
	releaseCheck := index(t, script, `"$("$RELEASE_NEXT/backupctl" --version)" != "backupctl $EXPECTED_VERSION"`)
	metadata := index(t, script, `> "$RELEASE_NEXT/volume-helper-image"`)
	publish := index(t, script, `mv -Tf -- "$CURRENT_NEXT" "$CURRENT_ROOT"`)
	assertLess(t, check, metadata, "binary check before metadata")
	assertLess(t, metadata, releaseCheck, "metadata before release check")
	assertLess(t, releaseCheck, publish, "release check before publish")
}

func TestInstallerAtomicallyPublishesBinaryAsOneRelease(t *testing.T) {
	script := readRepo(t, "install.sh")
	lease := index(t, script, `install -m 0644 /dev/null "$RELEASE_NEXT/.lease"`)
	app := index(t, script, `install -m 0755 "$BINARY" "$RELEASE_NEXT/backupctl"`)
	guide := index(t, script, `install -m 0644 GUIDE.html "$RELEASE_NEXT/GUIDE.html"`)
	helper := index(t, script, `docker build -t "$HELPER_IMAGE" -f Dockerfile.volume-rsync .`)
	units := index(t, script, "systemctl daemon-reload")
	publish := index(t, script, `mv -Tf -- "$CURRENT_NEXT" "$CURRENT_ROOT"`)
	publishLauncher := index(t, script, `mv -Tf -- "$LAUNCHER_NEXT" /usr/local/sbin/backupctl`)
	for name, at := range map[string]int{
		"lease": lease, "binary": app, "guide": guide, "helper": helper,
		"daemon-reload": units, "launcher": publishLauncher,
	} {
		assertLess(t, at, publish, name+" before current is published")
	}
	assertNotContains(t, script, "venv")
	assertContains(t, script, `docker run --rm --network none "$HELPER_IMAGE_ID" rsync --version`)
}

func TestInstallerDoesNotReplaceLauncherBeforeReleaseIsReady(t *testing.T) {
	script := readRepo(t, "install.sh")
	// The launcher is a symlink to the new release's own binary (not to
	// current), so it can be switched before current.
	stageLauncher := index(t, script, `ln -s -- "$RELEASES_ROOT/$RELEASE_NAME/backupctl" "$LAUNCHER_NEXT"`)
	helperTest := index(t, script, `docker run --rm --network none "$HELPER_IMAGE_ID" rsync --version`)
	daemonReload := index(t, script, "systemctl daemon-reload")
	publishRelease := index(t, script, `mv -Tf -- "$CURRENT_NEXT" "$CURRENT_ROOT"`)
	publishLauncher := index(t, script, `mv -Tf -- "$LAUNCHER_NEXT" /usr/local/sbin/backupctl`)

	assertLess(t, stageLauncher, helperTest, "stage launcher before helper test")
	assertLess(t, helperTest, publishRelease, "helper test before publish")
	assertLess(t, daemonReload, publishRelease, "daemon-reload before publish")
	assertLess(t, publishLauncher, publishRelease, "launcher before current")
	assertNotContains(t, script, "install -m 0755 backupctl /usr/local/sbin/backupctl")
	assertContains(t, script, `"$RELEASE_NEXT/volume-helper-image"`)
}

func TestInstallerRollsBackSharedAssetsBeforeDiscardingRelease(t *testing.T) {
	script := readRepo(t, "install.sh")
	publishLauncher := index(t, script, `mv -Tf -- "$LAUNCHER_NEXT" /usr/local/sbin/backupctl`)
	publishCurrent := index(t, script, `mv -Tf -- "$CURRENT_NEXT" "$CURRENT_ROOT"`)
	disableRollback := indexFrom(t, script, "trap - EXIT", publishCurrent)

	assertLess(t, publishLauncher, publishCurrent, "launcher before current")
	assertLess(t, publishCurrent, disableRollback, "current before trap removal")
	assertContains(t, script, "if (( CURRENT_PUBLISHED )); then")
	assertContains(t, script, "if (( LAUNCHER_PUBLISHED )); then")
	assertContains(t, script, "if (( PREVIOUS_PUBLISHED )); then")
	assertContains(t, script, "if (( UNITS_PUBLISHED )); then")
	assertContains(t, script, "systemctl daemon-reload ||\n"+
		`      echo "WARNING: systemd daemon-reload failed during rollback"`)
	assertContains(t, script, "(( ! CURRENT_PUBLISHED ))")
	assertContains(t, script, "flock -n 9")
}

func TestInstallerRetainsHelperMetadataWhenImagePruningFails(t *testing.T) {
	script := readRepo(t, "install.sh")
	pruning := splitAfter(t, script, `for release in "$RELEASES_ROOT"/release.*; do`)
	inspectImage := index(t, pruning, `docker image ls --quiet --no-trunc "$obsolete_helper"`)
	removeImage := index(t, pruning, `docker image rm "$obsolete_helper"`)
	retain := indexFrom(t, pruning, "continue", removeImage)
	removeRelease := index(t, pruning, `rm -rf -- "$release"`)

	assertLess(t, inspectImage, removeImage, "inspect before rm")
	assertLess(t, removeImage, retain, "rm before continue")
	assertLess(t, retain, removeRelease, "continue before release removal")
	assertContains(t, pruning, "retaining release metadata for retry")
}

func TestInstallerVersionsHelperImageWithReleasePublication(t *testing.T) {
	script := readRepo(t, "install.sh")
	build := index(t, script, `docker build -t "$HELPER_IMAGE" -f Dockerfile.volume-rsync .`)
	metadata := index(t, script, `"$HELPER_IMAGE" "$HELPER_IMAGE_ID" > "$RELEASE_NEXT/volume-helper-image"`)
	publish := index(t, script, `mv -Tf -- "$CURRENT_NEXT" "$CURRENT_ROOT"`)

	assertContains(t, script, `HELPER_IMAGE="homelab/volume-rsync:$RELEASE_NAME"`)
	assertLess(t, build, metadata, "build before metadata")
	assertLess(t, metadata, publish, "metadata before publish")
	assertNotContains(t, script, "docker build -t homelab/volume-rsync:1")
	assertContains(t, script, "docker image inspect --format '{{.Id}}'")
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

func TestInstallerKeepsOnlyCurrentAndPreviousReleases(t *testing.T) {
	script := readRepo(t, "install.sh")
	assertContains(t, script, `PREVIOUS_ROOT="$LIB_ROOT/previous"`)
	assertContains(t, script, "OLD_RELEASE=")
	assertContains(t, script, `for release in "$RELEASES_ROOT"/release.*`)
	assertContains(t, script, `rm -rf -- "$release"`)
}

func TestInstallerDoesNotPruneAReleaseWithAnActiveLease(t *testing.T) {
	script := readRepo(t, "install.sh")
	pruning := splitAfter(t, script, `for release in "$RELEASES_ROOT"/release.*; do`)
	lease := index(t, pruning, `"$release/.lease"`)
	exclusive := indexFrom(t, pruning, "flock -n -x", lease)
	removal := indexFrom(t, pruning, `rm -rf -- "$release"`, exclusive)
	assertLess(t, lease, exclusive, "lease before flock")
	assertLess(t, exclusive, removal, "flock before removal")
	assertContains(t, pruning[exclusive:removal], "active process")
}

func TestInstallerInstallsNoPythonRuntime(t *testing.T) {
	script := readRepo(t, "install.sh")
	packages := splitBefore(splitAfter(t, script, "apt-get install -y"), "\n")
	assertContains(t, packages, " age")
	assertNotContains(t, packages, " minisign")
	assertNotContains(t, packages, "python3")
	assertNotContains(t, script, "pip install")
	assertNotContains(t, script, "requirements.txt")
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
