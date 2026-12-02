package shelltest

// Behavioural tests of the config scripts, ported from
// tests/test_shell_scripts.py. Each sources a script in bash and calls one
// of its functions, as the Python run_sourced helper did.

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// writeConfigBundle ports RestoreConfigsTests._write_config_bundle.
func writeConfigBundle(t *testing.T, root, password, rclone string, version int) string {
	t.Helper()
	configs := filepath.Join(root, "configs")
	if err := os.MkdirAll(configs, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(configs, "restic-password"), password)
	writeFile(t, filepath.Join(configs, "rclone.conf"), rclone)
	writeFile(t, filepath.Join(configs, "config.yaml"), fmt.Sprintf(`version: %d
host_id: server-a
services_root: /srv/stacks
repository: rclone:onedrive:Backups/restic/server-a
password_file: /etc/homelab-backup/restic-password
rclone_config: /etc/homelab-backup/rclone/rclone.conf
staging_root: /var/lib/homelab-backup/staging
restore_root: /var/lib/homelab-backup/restores
state_root: /var/lib/homelab-backup/state
cache_root: /var/cache/homelab-backup/restic
lock_file: /run/homelab-backup/backupctl.lock
volume_helper_image: homelab/volume-rsync:release.test
`, version))
	return configs
}

const (
	defaultPassword = "restic-secret"
	defaultRclone   = "[onedrive]\ntype = onedrive\n"
)

func ids() (string, string) {
	return strconv.Itoa(os.Geteuid()), strconv.Itoa(os.Getegid())
}

// targetTree creates target/rclone (0700) with the old values.
func targetTree(t *testing.T, target string, values map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(target, "rclone"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{target, filepath.Join(target, "rclone")} {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for rel, value := range values {
		writeFile(t, filepath.Join(target, rel), value)
	}
}

func dirEntries(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// ---- RestoreConfigsTests

func TestConfigBundlePublishRejectsSymlinkTargetRoot(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source", "configs")
	referent := filepath.Join(root, "referent")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(referent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(referent, target); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"restic-password", "rclone.conf", "config.yaml"} {
		writeFile(t, filepath.Join(source, name), name)
	}
	uid, gid := ids()
	res := runSourced(t, "restore-configs.sh", "publish_config_bundle "+
		shquote(filepath.Join(root, "source"))+" "+shquote(target)+" "+uid+" "+gid, "", nil)

	if res.code == 0 {
		t.Fatal("publish through a symlinked target root succeeded")
	}
	assertContains(t, res.stderr, "real directory")
	if n := len(dirEntries(t, referent)); n != 0 {
		t.Errorf("referent has %d entries, want 0", n)
	}
}

func TestInvalidArchiveIsRejectedBeforeExtraction(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "invalid.zip")
	destination := filepath.Join(root, "extracted")
	writeZip(t, archive, map[string]string{"configs/unexpected": "secret"})

	res := runSourced(t, "restore-configs.sh", "validate_and_extract_archive "+
		shquote(archive)+" "+shquote(destination), "", nil)

	if res.code == 0 {
		t.Fatal("invalid archive was accepted")
	}
	assertContains(t, res.stderr, "unexpected or missing")
	if exists(destination) {
		t.Error("destination was created")
	}
}

func TestRestoreRejectsNonTmpfsPlaintextWorkspace(t *testing.T) {
	res := runSourced(t, "restore-configs.sh", "require_runtime_tmpfs /", "", nil)
	if res.code == 0 {
		t.Fatal("/ was accepted as tmpfs")
	}
	assertContains(t, res.stderr, "tmpfs")
}

func TestConfigBundlePublishHasRollbackForPartialFailure(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source", "configs")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	newValues := map[string]string{
		"restic-password":    "new-password",
		"rclone/rclone.conf": "new-rclone",
		"config.yaml":        "new-config",
	}
	oldValues := map[string]string{
		"restic-password":    "old-password",
		"rclone/rclone.conf": "old-rclone",
		"config.yaml":        "old-config",
	}
	for rel, value := range newValues {
		writeFile(t, filepath.Join(source, filepath.Base(rel)), value)
	}
	targetTree(t, target, oldValues)

	uid, gid := ids()
	command := "publish_config_bundle " + shquote(filepath.Join(root, "source")) + " " +
		shquote(target) + " " + uid + " " + gid + " 1"
	failed := runSourced(t, "restore-configs.sh", command, "", nil)
	if failed.code == 0 {
		t.Fatal("publish with an injected failure succeeded")
	}
	for rel, value := range oldValues {
		if got := readFile(t, filepath.Join(target, rel)); got != value {
			t.Errorf("after rollback %s = %q, want %q", rel, got, value)
		}
	}

	succeeded := runSourced(t, "restore-configs.sh", "publish_config_bundle "+
		shquote(filepath.Join(root, "source"))+" "+shquote(target)+" "+uid+" "+gid, "", nil)
	if succeeded.code != 0 {
		t.Fatalf("publish failed: %s", succeeded.stderr)
	}
	for rel, value := range newValues {
		if got := readFile(t, filepath.Join(target, rel)); got != value {
			t.Errorf("after publish %s = %q, want %q", rel, got, value)
		}
	}
}

func TestConfigBundlePublishSwitchesCompleteDirectoryGeneration(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source", "configs")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(root, ".target.restore.next.crashed")
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"restic-password": "new-password",
		"rclone.conf":     "new-rclone",
		"config.yaml":     "new-config",
	} {
		writeFile(t, filepath.Join(source, name), value)
	}
	targetTree(t, target, map[string]string{
		"restic-password":    "old-password",
		"rclone/rclone.conf": "old-rclone",
		"config.yaml":        "old-config",
	})
	uid, gid := ids()
	res := runSourced(t, "restore-configs.sh", "publish_config_bundle "+
		shquote(filepath.Join(root, "source"))+" "+shquote(target)+" "+uid+" "+gid, "", nil)
	if res.code != 0 {
		t.Fatalf("publish failed: %s", res.stderr)
	}
	if got := readFile(t, filepath.Join(target, "config.yaml")); got != "new-config" {
		t.Errorf("config.yaml = %q", got)
	}
	if got := readFile(t, filepath.Join(target, "restic-password")); got != "new-password" {
		t.Errorf("restic-password = %q", got)
	}
	if exists(stale) {
		t.Error("stale next generation was not removed")
	}
	if n := len(glob(t, filepath.Join(root, ".target.restore.retired.*"))); n != 0 {
		t.Errorf("%d retired generations left", n)
	}
}

func TestConfigBundlePostCommitSyncFailureReportsSuccess(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	writeConfigBundle(t, source, defaultPassword, defaultRclone, 1)
	targetTree(t, target, map[string]string{
		"restic-password":    "old-password",
		"rclone/rclone.conf": "old-rclone",
		"config.yaml":        "old-config",
	})
	uid, gid := ids()
	res := runSourced(t, "restore-configs.sh", "publish_config_bundle "+
		shquote(source)+" "+shquote(target)+" "+uid+" "+gid+" 0 1", "", nil)

	if res.code != 0 {
		t.Fatalf("publish failed: %s", res.stderr)
	}
	assertContains(t, res.stderr, "was published")
	if got := readFile(t, filepath.Join(target, "restic-password")); got != defaultPassword {
		t.Errorf("restic-password = %q", got)
	}
	if n := len(glob(t, filepath.Join(root, ".target.restore.retired.*"))); n != 0 {
		t.Errorf("%d retired generations left", n)
	}
}

func TestConfigBundlePreflightRejectsInvalidContent(t *testing.T) {
	root := t.TempDir()
	valid := filepath.Join(root, "valid")
	writeConfigBundle(t, valid, defaultPassword, defaultRclone, 1)
	res := runSourced(t, "restore-configs.sh", "preflight_config_bundle "+shquote(valid), "", nil)
	if res.code != 0 {
		t.Fatalf("valid bundle rejected: %s", res.stderr)
	}

	for _, c := range []struct {
		name, password, rclone string
		version                int
		want                   string
	}{
		{"invalid-schema", defaultPassword, defaultRclone, 2, "version must be 1"},
		{"invalid-password", " \n", defaultRclone, 1, "restic password"},
		{"invalid-rclone", defaultPassword, "[other]\ntype = local\n", 1, "rclone remote"},
	} {
		dir := filepath.Join(root, c.name)
		writeConfigBundle(t, dir, c.password, c.rclone, c.version)
		res := runSourced(t, "restore-configs.sh", "preflight_config_bundle "+shquote(dir), "", nil)
		if res.code == 0 {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if !strings.Contains(res.stderr, c.want) {
			t.Errorf("%s: stderr %q lacks %q", c.name, res.stderr, c.want)
		}
	}
}

// ---- DeploymentScriptTests

func gitIn(t *testing.T, repo string, args ...string) string {
	t.Helper()
	return run(t, "git", append([]string{"-C", repo}, args...)...)
}

func TestGitArchiveCommitFailureRestoresFileAndExactIndex(t *testing.T) {
	requireCommand(t, "git")
	root := t.TempDir()
	repository := filepath.Join(root, "repository")
	configs := filepath.Join(repository, "configs")
	if err := os.MkdirAll(configs, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, "git", "init", "-q", repository)
	gitIn(t, repository, "config", "user.name", "Test")
	gitIn(t, repository, "config", "user.email", "test@example.invalid")
	archive := filepath.Join(configs, "homelab-backup-configs.zip.age")
	writeFile(t, archive, "base")
	gitIn(t, repository, "add", "--", "configs/homelab-backup-configs.zip.age")
	gitIn(t, repository, "commit", "-qm", "base")
	writeFile(t, archive, "previous-index")
	gitIn(t, repository, "add", "--", "configs/homelab-backup-configs.zip.age")
	writeFile(t, archive, "previous-working-tree")
	hook := filepath.Join(repository, ".git", "hooks", "pre-commit")
	writeFile(t, hook, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(root, "replacement.age")
	writeFile(t, replacement, "new-ciphertext")

	command := "ROOT_DIR=" + shquote(repository) + "; " +
		"CONFIGS_DIR=" + shquote(configs) + "; " +
		"GIT_ARCHIVE=" + shquote(archive) + "; " +
		"RUNTIME_DIR=" + shquote(root) + "; " +
		"WORK_DIR=" + shquote(filepath.Join(root, "work")) + "; " +
		`mkdir -p -m 700 "$WORK_DIR"; ` +
		"git_cmd=(git -C " + shquote(repository) + "); " +
		"commit_git_archive_transaction " + shquote(replacement) + ` "$(id -un)" "$(id -u)" "$(id -g)"`
	res := runSourced(t, "backup-configs.sh", command, "", nil)

	if res.code == 0 {
		t.Fatal("commit with a failing pre-commit hook succeeded")
	}
	if got := readFile(t, archive); got != "previous-working-tree" {
		t.Errorf("working tree archive = %q", got)
	}
	if got := gitIn(t, repository, "show", ":configs/homelab-backup-configs.zip.age"); got != "previous-index" {
		t.Errorf("staged archive = %q", got)
	}

	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	succeeded := runSourced(t, "backup-configs.sh", command, "", nil)
	if succeeded.code != 0 {
		t.Fatalf("commit failed: %s", succeeded.stderr)
	}
	if got := gitIn(t, repository, "show", "HEAD:configs/homelab-backup-configs.zip.age"); got != "new-ciphertext" {
		t.Errorf("committed archive = %q", got)
	}
}

func TestRotationCopyRejectsOversizedCiphertext(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "oversized.age")
	output := filepath.Join(root, "copied.age")
	writeFile(t, source, "")
	if err := os.Truncate(source, 128*1024*1024+1); err != nil {
		t.Fatal(err)
	}
	user := idOf(t, "-un")
	uid := idOf(t, "-u")
	res := runSourced(t, "backup-configs.sh", "copy_rotation_archive_as_user "+
		shquote(source)+" "+shquote(user)+" "+uid+" "+shquote(output), "", nil)

	if res.code == 0 {
		t.Fatal("oversized archive was copied")
	}
	assertContains(t, res.stderr, "128 MiB")
	if exists(output) {
		t.Error("output was left behind")
	}
}

func TestConfigBackupAcceptsRuntimeTmpfsAndRejectsDisk(t *testing.T) {
	accepted := runSourced(t, "backup-configs.sh", "require_runtime_tmpfs /dev/shm", "", nil)
	if accepted.code != 0 {
		t.Fatalf("/dev/shm rejected: %s", accepted.stderr)
	}
	rejected := runSourced(t, "backup-configs.sh", "require_runtime_tmpfs /", "", nil)
	if rejected.code == 0 {
		t.Fatal("/ accepted")
	}
	assertContains(t, rejected.stderr, "tmpfs")
}

func TestArchivePublicationIsTraversableByOutputUser(t *testing.T) {
	requireRoot(t)
	requireCommand(t, "runuser")
	const user = "nobody"
	uid := idOf(t, "-u", user)
	gid := idOf(t, "-g", user)
	root := shmTempDir(t)
	source := filepath.Join(root, "ciphertext.age")
	destinationDir := filepath.Join(root, "output")
	destination := filepath.Join(destinationDir, "archive.age")
	writeFile(t, source, "encrypted-only")
	if err := os.Mkdir(destinationDir, 0o755); err != nil {
		t.Fatal(err)
	}
	u, _ := strconv.Atoi(uid)
	g, _ := strconv.Atoi(gid)
	for _, dir := range []string{root, destinationDir} {
		if err := os.Chown(dir, u, g); err != nil {
			t.Fatal(err)
		}
	}
	command := "RUNTIME_DIR=/dev/shm; WORK_DIR=" + shquote(root) + "; " +
		"publish_ciphertext_for_user " + shquote(source) + " " + user + " " + uid + " " + gid +
		" " + shquote(destination) + " create"
	res := runSourced(t, "backup-configs.sh", command, "", nil)

	if res.code != 0 {
		t.Fatalf("publication failed: %s", res.stderr)
	}
	if got := readFile(t, destination); got != "encrypted-only" {
		t.Errorf("destination = %q", got)
	}
	info, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if owner := statUID(info); owner != u {
		t.Errorf("destination owner = %d, want %d", owner, u)
	}
}

func TestArchivePublicationRollsBackAfterLateFsyncFailure(t *testing.T) {
	root := shmTempDir(t)
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "new.age")
	archive := filepath.Join(root, "archive.age")
	writeFile(t, source, "new-ciphertext")
	writeFile(t, archive, "old-ciphertext")
	user := idOf(t, "-un")
	command := "RUNTIME_DIR=" + shquote(root) + "; " +
		"WORK_DIR=" + shquote(work) + "; " +
		"publish_ciphertext_for_user " + shquote(source) + " " + shquote(user) + ` "$(id -u)" "$(id -g)" ` +
		shquote(archive) + " replace 1"

	res := runSourced(t, "backup-configs.sh", command, "", nil)

	if res.code == 0 {
		t.Fatal("publication with an injected late failure succeeded")
	}
	if got := readFile(t, archive); got != "old-ciphertext" {
		t.Errorf("archive = %q, want the old ciphertext", got)
	}
	if left := glob(t, filepath.Join(root, ".archive.age.*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestConfigBackupPinsHelperRuntimeBeforeLockPathSubshell(t *testing.T) {
	resolutions := filepath.Join(t.TempDir(), "resolutions")
	command := `CONFIG_OPS_BINARY=""; ` +
		"resolve_config_ops_runtime() { " +
		`  [[ -z "$CONFIG_OPS_BINARY" ]] || return 0; ` +
		"  printf x >> " + shquote(resolutions) + "; " +
		"  CONFIG_OPS_BINARY=/pinned/backupctl; " +
		"}; " +
		"configured_lock_file() { " +
		`  resolve_config_ops_runtime; printf "/tmp/config.lock\n"; ` +
		"}; " +
		"acquire_global_operation_lock() { " +
		`  [[ "$CONFIG_OPS_BINARY" == /pinned/backupctl ]]; ` +
		"}; " +
		"acquire_consistent_global_operation_lock"

	res := runSourced(t, "backup-configs.sh", command, "", nil)

	if res.code != 0 {
		t.Fatalf("lock acquisition failed: %s", res.stderr)
	}
	if got := readFile(t, resolutions); got != "x" {
		t.Errorf("runtime resolved %q times, want exactly once", got)
	}
}

// helperFunction extracts helper_tag_from_metadata() from a script, as the
// Python test did.
func helperFunction(t *testing.T, script string) string {
	t.Helper()
	body := splitAfter(t, script, "helper_tag_from_metadata() {")
	return "helper_tag_from_metadata() {" + splitBefore(body, "\n}\n") + "\n}\n"
}

func TestHelperMetadataParserReadsEveryWrittenFormat(t *testing.T) {
	const tag = "homelab/volume-rsync:release.AbC123"
	samples := []struct {
		raw  string
		want string // "" means the parser must fail
	}{
		{`{"tag":"` + tag + `","image_id":"sha256:` + strings.Repeat("a", 64) + "\"}\n", tag},
		{`{"tag": "` + tag + `", "image_id": "sha256:` + strings.Repeat("b", 64) + "\"}\n", tag},
		{`{"image_id": "sha256:` + strings.Repeat("c", 64) + `", "tag": "` + tag + `"}`, tag},
		{tag + "\n", tag},
		{"{\"tag\": 1}\n", ""},
		{"{\"image_id\": \"x\"}\n", ""},
	}
	for _, name := range []string{"install.sh", "uninstall.sh"} {
		function := helperFunction(t, readRepo(t, name))
		for _, sample := range samples {
			metadata := filepath.Join(t.TempDir(), "volume-helper-image")
			writeFile(t, metadata, sample.raw)
			cmd := exec.Command("bash", "-c", function+`helper_tag_from_metadata "$1"`, "bash", metadata)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if sample.want == "" {
				if err == nil {
					t.Errorf("%s accepted %q", name, sample.raw)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s rejected %q: %v %s", name, sample.raw, err, stderr.String())
				continue
			}
			if stdout.String() != sample.want+"\n" {
				t.Errorf("%s parsed %q as %q", name, sample.raw, stdout.String())
			}
		}
	}
}

func TestUninstallerHelpDoesNotRequireRoot(t *testing.T) {
	cmd := exec.Command("bash", filepath.Join(repoRoot, "uninstall.sh"), "--help")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("uninstall.sh --help: %v %s", err, stderr.String())
	}
	assertContains(t, stdout.String(), "sudo ./uninstall.sh [--purge]")
}

// writeZip writes members (in sorted order) into a new ZIP file.
func writeZip(t *testing.T, path string, members map[string]string) {
	t.Helper()
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	// Deterministic member order, as the Python dict literal order.
	sortStrings(names)
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range names {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(members[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// configsZip is the three-member archive the rotation tests encrypt.
func configsZip(t *testing.T, path string) {
	t.Helper()
	writeZip(t, path, map[string]string{
		"configs/restic-password": "restic",
		"configs/rclone.conf":     "rclone",
		"configs/config.yaml":     "version: 1\n",
	})
}

func sshKey(t *testing.T, path string) {
	t.Helper()
	run(t, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", path)
}

func ageEncrypt(t *testing.T, recipient, output, input string) {
	t.Helper()
	cmd := exec.Command("age", "--encrypt", "-R", "-", "-o", output, input)
	cmd.Stdin = strings.NewReader(recipient)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("age --encrypt: %v %s", err, out)
	}
}

func setEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, key+"=") {
			out = append(out, kv)
		}
	}
	return append(out, key+"="+value)
}

func TestKeyRotationRejectsWrongKeyAndPreservesArchive(t *testing.T) {
	requireCommand(t, "age", "ssh-keygen")
	root := shmTempDir(t)
	oldKey := filepath.Join(root, "old-key")
	newKey := filepath.Join(root, "new-key")
	wrongKey := filepath.Join(root, "wrong-key")
	for _, key := range []string{oldKey, newKey, wrongKey} {
		sshKey(t, key)
	}
	plain := filepath.Join(root, "configs.zip")
	configsZip(t, plain)
	encrypted := filepath.Join(root, "configs.zip.age")
	ageEncrypt(t, readFile(t, oldKey+".pub"), encrypted, plain)
	original := readFile(t, encrypted)

	env := os.Environ()
	if os.Geteuid() == 0 {
		const rotationUser = "nobody"
		u, _ := strconv.Atoi(idOf(t, "-u", rotationUser))
		g, _ := strconv.Atoi(idOf(t, "-g", rotationUser))
		for _, path := range []string{root, encrypted} {
			if err := os.Chown(path, u, g); err != nil {
				t.Fatal(err)
			}
		}
		env = setEnv(env, "SUDO_USER", rotationUser)
	}
	env = setEnv(env, "NEW_RECIPIENT", strings.TrimSpace(readFile(t, newKey+".pub")))
	command := "RUNTIME_DIR=/dev/shm; " +
		"WORK_DIR=" + shquote(filepath.Join(root, "work")) + "; " +
		`rm -rf -- "$WORK_DIR"; mkdir -m 700 "$WORK_DIR"; ` +
		`read_recipient() { RECIPIENT="$NEW_RECIPIENT"; }; ` +
		"rotate_key " + shquote(encrypted)

	wrong := runSourced(t, "backup-configs.sh", command, readFile(t, wrongKey), env)
	if wrong.code == 0 {
		t.Fatal("rotation with the wrong key succeeded")
	}
	if readFile(t, encrypted) != original {
		t.Fatal("archive changed after a failed rotation")
	}

	rotated := runSourced(t, "backup-configs.sh", command, readFile(t, oldKey), env)
	if rotated.code != 0 {
		t.Fatalf("rotation failed: %s", rotated.stderr)
	}
	if readFile(t, encrypted) == original {
		t.Fatal("archive unchanged after rotation")
	}

	output := filepath.Join(root, "decrypted.zip")
	run(t, "age", "--decrypt", "-i", newKey, "-o", output, encrypted)
	if readFile(t, output) != readFile(t, plain) {
		t.Error("the new key does not decrypt to the original archive")
	}
	if err := exec.Command("age", "--decrypt", "-i", oldKey, encrypted).Run(); err == nil {
		t.Error("the old key still decrypts the rotated archive")
	}
}

func TestKeyRotationCannotFollowASwappedAncestorSymlink(t *testing.T) {
	requireRoot(t)
	requireCommand(t, "age", "ssh-keygen", "runuser")
	const user = "nobody"
	u, _ := strconv.Atoi(idOf(t, "-u", user))
	g, _ := strconv.Atoi(idOf(t, "-g", user))
	root := shmTempDir(t)
	originalDir := filepath.Join(root, "original")
	protectedDir := filepath.Join(root, "protected")
	workDir := filepath.Join(root, "work")
	for _, dir := range []string{originalDir, protectedDir, workDir} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{root, originalDir} {
		if err := os.Chown(dir, u, g); err != nil {
			t.Fatal(err)
		}
	}
	key := filepath.Join(root, "key")
	sshKey(t, key)
	recipient := readFile(t, key+".pub")
	plain := filepath.Join(root, "configs.zip")
	configsZip(t, plain)

	original := filepath.Join(originalDir, "archive.age")
	ageEncrypt(t, recipient, original, plain)
	if err := os.Chown(original, u, g); err != nil {
		t.Fatal(err)
	}
	originalBytes := readFile(t, original)
	protected := filepath.Join(protectedDir, "archive.age")
	writeFile(t, protected, "root-owned-sentinel")
	if err := os.Chmod(protected, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "current")
	if err := os.Symlink(originalDir, link); err != nil {
		t.Fatal(err)
	}

	env := os.Environ()
	env = setEnv(env, "NEW_RECIPIENT", strings.TrimSpace(recipient))
	env = setEnv(env, "SWAP_LINK", link)
	env = setEnv(env, "SWAP_TARGET", protectedDir)
	env = setEnv(env, "SUDO_USER", user)
	command := "RUNTIME_DIR=/dev/shm; " +
		"WORK_DIR=" + shquote(workDir) + "; " +
		"trap cleanup EXIT; " +
		"read_recipient() { " +
		`ln -sfn "$SWAP_TARGET" "$SWAP_LINK"; ` +
		`RECIPIENT="$NEW_RECIPIENT"; }; ` +
		"rotate_key " + shquote(filepath.Join(link, "archive.age"))
	res := runSourced(t, "backup-configs.sh", command, readFile(t, key), env)

	if res.code == 0 {
		t.Fatal("rotation through a swapped ancestor symlink succeeded")
	}
	if got := readFile(t, protected); got != "root-owned-sentinel" {
		t.Errorf("protected file = %q", got)
	}
	if readFile(t, original) != originalBytes {
		t.Error("original archive changed")
	}
}
