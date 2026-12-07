package configops

// Tests of "backupctl config backup" and "backupctl config restore". They run the commands in-process against a
// private sandbox (live config, lock and runtime directories below a
// temporary directory) with the real age and ssh-keygen when available
// (scripts/go-test.sh has both) or a fake age where a failure is injected.

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// TestMain doubles as the hidden config-ops process: the cross-user tests
// run this test binary through runuser with HOMELAB_CONFIGOPS_HELPER=1.
func TestMain(m *testing.M) {
	if os.Getenv("HOMELAB_CONFIGOPS_HELPER") == "1" && len(os.Args) > 2 && os.Args[1] == "config-ops" {
		status, err := statusOf(Main(os.Args[2:]))
		if err != nil {
			status = 130
		}
		os.Exit(status)
	}
	// The commands take the invoking user from SUDO_USER; a test run under
	// sudo must not hand them the user that ran sudo.
	for _, key := range []string{"SUDO_USER", "SUDO_UID", "SUDO_GID"} {
		os.Unsetenv(key)
	}
	os.Exit(m.Run())
}

func patch[T any](t *testing.T, target *T, value T) {
	t.Helper()
	saved := *target
	*target = value
	t.Cleanup(func() { *target = saved })
}

func requireTools(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("requires %s on PATH", name)
		}
	}
}

// sandbox is one host for the config commands.
type sandbox struct {
	t       *testing.T
	root    string
	runtime string // the "/run" of the commands
	config  string // the "/etc/homelab-backup"
	cwd     string // the directory the command runs in
	lockDir string
	out     *bytes.Buffer
	err     *bytes.Buffer
}

const liveConfig = `version: 1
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
`

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	root := t.TempDir()
	s := &sandbox{
		t: t, root: root,
		runtime: filepath.Join(root, "run"),
		config:  filepath.Join(root, "etc", "homelab-backup"),
		cwd:     filepath.Join(root, "checkout"),
		lockDir: filepath.Join(root, "run", "homelab-backup"),
		out:     &bytes.Buffer{}, err: &bytes.Buffer{},
	}
	for _, dir := range []string{s.runtime, s.cwd} {
		mustMkdir(t, dir, 0o755)
	}
	mustMkdir(t, s.lockDir, 0o700)
	mustMkdir(t, filepath.Join(s.config, "rclone"), 0o700)
	if err := os.Chmod(s.config, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.config, "restic-password"), "live-password\n")
	writeFile(t, filepath.Join(s.config, "rclone", "rclone.conf"), "[onedrive]\ntype = onedrive\n")
	writeFile(t, filepath.Join(s.config, "config.yaml"), liveConfig)

	patch(t, &isRoot, func() bool { return true })
	patch(t, &runtimeDir, s.runtime)
	patch(t, &configDir, s.config)
	patch(t, &defaultLockFile, filepath.Join(s.lockDir, "backupctl.lock"))
	patch(t, &bundleOwner, [2]int{os.Geteuid(), os.Getegid()})
	patch(t, &filesystemType, func(string) (string, error) { return "tmpfs", nil })
	patch(t, &getwd, func() (string, error) { return s.cwd, nil })
	patch(t, &now, func() time.Time { return time.Date(2026, 12, 2, 3, 4, 5, 0, time.Local) })
	patch(t, &isTerminal, func(*os.File) bool { return true })
	// Every lock_file below /run/homelab-backup is the sandbox's.
	patch(t, &configLockPath, func(path string) (string, error) {
		lock, err := ConfigLockPath(path)
		if name, ok := strings.CutPrefix(lock, "/run/homelab-backup/"); ok {
			lock = filepath.Join(s.lockDir, name)
		}
		return lock, err
	})
	t.Cleanup(stdio.Swap(s.out, s.err))
	return s
}

func mustMkdir(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
}

// input makes stdin a file holding text (prompt answers, then a key).
func (s *sandbox) input(text string) {
	s.t.Helper()
	path := filepath.Join(s.t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { f.Close() })
	patch(s.t, &stdin, f)
}

// runtimeEntries lists what the commands left in the runtime directory.
func (s *sandbox) runtimeEntries() []string {
	entries, _ := os.ReadDir(s.runtime)
	var names []string
	for _, e := range entries {
		if e.Name() != "homelab-backup" {
			names = append(names, e.Name())
		}
	}
	return names
}

func (s *sandbox) live(rel string) string {
	return readText(s.t, filepath.Join(s.config, rel))
}

// sshKey generates an ed25519 key pair and returns the private key path.
func sshKey(t *testing.T) string {
	t.Helper()
	requireTools(t, "ssh-keygen", "age")
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	return path
}

func publicKey(t *testing.T, key string) string {
	return strings.TrimSpace(readText(t, key+".pub"))
}

func ageEncrypt(t *testing.T, key, input, output string) {
	t.Helper()
	cmd := exec.Command("age", "--encrypt", "-R", "-", "-o", output, input)
	cmd.Stdin = strings.NewReader(publicKey(t, key) + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("age --encrypt: %v %s", err, out)
	}
}

func ageDecrypt(t *testing.T, key, input string) ([]byte, error) {
	return exec.Command("age", "--decrypt", "-i", key, input).Output()
}

// bundleZip writes the three members of a restorable bundle into a ZIP.
func bundleZip(t *testing.T, path string, version int, extra map[string]string) {
	t.Helper()
	members := map[string]string{
		"configs/restic-password": "restored-password\n",
		"configs/rclone.conf":     "[onedrive]\ntype = onedrive\n",
		"configs/config.yaml":     strings.Replace(liveConfig, "version: 1", "version: "+strconv.Itoa(version), 1),
	}
	for k, v := range extra {
		members[k] = v
	}
	writeZip(t, path, members)
}

// encryptedBundle is an age archive of a bundle for key.
func encryptedBundle(t *testing.T, key string, version int, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	plain := filepath.Join(dir, "configs.zip")
	bundleZip(t, plain, version, extra)
	archive := filepath.Join(dir, "configs.zip.age")
	ageEncrypt(t, key, plain, archive)
	return archive
}

// fakeAge points ageBinary at a script; it records its arguments in
// <dir>/argv and its stdin in <dir>/stdin.
func fakeAge(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "age")
	writeFile(t, script, "#!/bin/sh\nprintf '%s\\n' \"$@\" > "+dir+"/argv\n"+body)
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	patch(t, &ageBinary, script)
	return dir
}

// nonRootInvoker skips as root: the command takes the invoking user from the
// owner of the working directory, which must be a non-root user for key
// rotation and Git mode. The unprivileged runs (scripts/go-test.sh and the
// VM's tester run) cover these cases.
func nonRootInvoker(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root invoking user; covered by the unprivileged run")
	}
}

func exitCode(err error) int {
	var exit *errs.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	if err != nil {
		return -1
	}
	return 0
}

// ---- restore

// The pasted private key decrypts the archive, which replaces the live
// configuration as one generation; no plaintext stays behind.
func TestRestoreDecryptsWithThePastedKeyAndReplacesTheLiveConfig(t *testing.T) {
	s := newSandbox(t)
	key := sshKey(t)
	archive := encryptedBundle(t, key, 1, nil)
	s.input(readText(t, key))
	if err := Restore([]string{"--yes", archive}); err != nil {
		t.Fatalf("restore: %v\n%s", err, s.err.String())
	}
	if s.live("restic-password") != "restored-password\n" {
		t.Errorf("restic-password = %q", s.live("restic-password"))
	}
	for _, rel := range []string{"restic-password", "rclone/rclone.conf", "config.yaml"} {
		if info, _ := os.Lstat(filepath.Join(s.config, rel)); info.Mode() != 0o600 {
			t.Errorf("%s mode %v", rel, info.Mode())
		}
	}
	if left := s.runtimeEntries(); len(left) != 0 {
		t.Errorf("runtime directory holds %v", left)
	}
	assertOut(t, s.out.String(), "Restored encrypted recovery configuration into /etc/homelab-backup.\n")
	for _, want := range []string{"Paste the complete SSH private key, then press Ctrl-D.", "not stored"} {
		if !strings.Contains(s.err.String(), want) {
			t.Errorf("stderr lacks %q", want)
		}
	}
}

func assertOut(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

// age only ever sees the private copy in the work directory, reads the identity from
// stdin (-i -), and the original path is never handed to it.
func TestRestoreCopiesUntrustedArchiveBeforeDecryption(t *testing.T) {
	s := newSandbox(t)
	dir := fakeAge(t, "cat > /dev/null\nexit 1\n")
	archive := filepath.Join(t.TempDir(), "user.zip.age")
	writeFile(t, archive, "ciphertext")
	s.input("key")
	err := Restore([]string{"--yes", archive})
	if exitCode(err) != 1 {
		t.Fatalf("restore = %v", err)
	}
	argv := strings.Fields(readText(t, filepath.Join(dir, "argv")))
	if len(argv) != 4 || strings.Join(argv[:3], " ") != "--decrypt -i -" ||
		!strings.HasPrefix(argv[3], s.runtime+"/homelab-backup-restore.") || filepath.Base(argv[3]) != "configs.zip.age" {
		t.Fatalf("age argv = %q", argv)
	}
	if strings.Contains(strings.Join(argv, " "), archive) {
		t.Error("age received the user's path")
	}
	if !strings.Contains(s.err.String(), "ERROR: decryption failed; no system config was changed.") {
		t.Errorf("stderr = %q", s.err.String())
	}
	if s.live("restic-password") != "live-password\n" {
		t.Error("live config changed")
	}
}

// A failed decryption exits with age's status.
func TestRestoreDecryptionFailureExitsWithAgesStatus(t *testing.T) {
	s := newSandbox(t)
	key, wrong := sshKey(t), sshKey(t)
	archive := encryptedBundle(t, key, 1, nil)
	s.input(readText(t, wrong))
	err := Restore([]string{"--yes", archive})
	if code := exitCode(err); code == 0 || code == 2 {
		t.Fatalf("restore with the wrong key = %v", err)
	}
	if s.live("restic-password") != "live-password\n" || len(s.runtimeEntries()) != 0 {
		t.Error("state changed or plaintext workspace left")
	}
}

// A tampered archive with an extra member is refused before anything under
// the live configuration changes.
func TestRestoreRejectsATamperedArchive(t *testing.T) {
	s := newSandbox(t)
	key := sshKey(t)
	archive := encryptedBundle(t, key, 1, map[string]string{"configs/evil": "x"})
	s.input(readText(t, key))
	err := Restore([]string{"--yes", archive})
	if err == nil || !strings.Contains(err.Error(), "unexpected or missing") {
		t.Fatalf("restore = %v", err)
	}
	if s.live("restic-password") != "live-password\n" || len(s.runtimeEntries()) != 0 {
		t.Error("state changed or plaintext workspace left")
	}
}

// An invalid archive is rejected before extraction: nothing is created
// below the destination.
func TestInvalidArchiveIsRejectedBeforeExtraction(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "invalid.zip")
	destination := filepath.Join(root, "extracted")
	writeZip(t, archive, map[string]string{"configs/unexpected": "secret"})
	err := ExtractArchive(archive, destination)
	if err == nil || !strings.Contains(err.Error(), "unexpected or missing") {
		t.Fatalf("extract = %v", err)
	}
	if _, err := os.Lstat(destination); err == nil {
		t.Error("destination was created")
	}
}

// An archive whose config does not validate never reaches publication.
func TestRestorePreflightPrecedesPublication(t *testing.T) {
	s := newSandbox(t)
	key := sshKey(t)
	archive := encryptedBundle(t, key, 2, nil)
	s.input(readText(t, key))
	err := Restore([]string{"--yes", archive})
	if err == nil || !strings.Contains(err.Error()+s.err.String(), "version must be 1") {
		t.Fatalf("restore = %v, stderr %q", err, s.err.String())
	}
	if s.live("restic-password") != "live-password\n" {
		t.Error("live config changed")
	}
}

// The publication waits for the global operation lock of the live config.
func TestRestoreWaitsForTheGlobalLockBeforePublishing(t *testing.T) {
	s := newSandbox(t)
	key := sshKey(t)
	archive := encryptedBundle(t, key, 1, nil)
	s.input(readText(t, key))
	holder, err := os.OpenFile(defaultLockFile, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Restore([]string{"--yes", archive}) }()
	select {
	case err := <-done:
		t.Fatalf("restore finished while the lock was held: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if s.live("restic-password") != "live-password\n" {
		t.Fatal("published while the lock was held")
	}
	holder.Close()
	if err := <-done; err != nil {
		t.Fatalf("restore: %v", err)
	}
	if s.live("restic-password") != "restored-password\n" {
		t.Error("not published after the lock was released")
	}
}

// An invalid live config falls back to the default lock with a warning.
func TestRestoreRecoversFromAnInvalidLiveConfig(t *testing.T) {
	s := newSandbox(t)
	key := sshKey(t)
	archive := encryptedBundle(t, key, 1, nil)
	writeFile(t, filepath.Join(s.config, "config.yaml"), "lock_file: relative.lock\n")
	s.input(readText(t, key))
	if err := Restore([]string{"--yes", archive}); err != nil {
		t.Fatalf("restore: %v\n%s", err, s.err.String())
	}
	if !strings.Contains(s.err.String(), "WARNING: live config is invalid; using the default global lock for recovery.") {
		t.Errorf("stderr = %q", s.err.String())
	}
	if !strings.Contains(s.live("config.yaml"), "host_id: server-a") {
		t.Error("config.yaml not restored")
	}
}

func TestRestoreCommandLine(t *testing.T) {
	s := newSandbox(t)
	fakeAge(t, "exit 1\n")
	archive := filepath.Join(t.TempDir(), "a.zip.age")
	writeFile(t, archive, "x")
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--bogus"}, 2, "Usage: sudo backupctl config import"},
		{[]string{"a", "b"}, 2, "Usage:"},
		{[]string{"--yes", filepath.Join(s.root, "missing")}, 2, "encrypted archive is not a regular non-symlink file"},
	} {
		s.err.Reset()
		if err := Restore(c.args); exitCode(err) != c.code || !strings.Contains(s.err.String(), c.want) {
			t.Errorf("%v: %v, stderr %q", c.args, err, s.err.String())
		}
	}
	// Without a terminal, --yes is required.
	patch(t, &isTerminal, func(*os.File) bool { return false })
	s.err.Reset()
	if err := Restore([]string{archive}); exitCode(err) != 2 || !strings.Contains(s.err.String(), "non-interactive restore requires --yes") {
		t.Errorf("non-interactive: %v %q", err, s.err.String())
	}
	// Declining the prompt changes nothing.
	patch(t, &isTerminal, func(*os.File) bool { return true })
	s.input("n\n")
	if err := Restore([]string{archive}); err != nil || !strings.HasSuffix(s.out.String(), "Cancelled.\n") {
		t.Errorf("declined: %v %q", err, s.out.String())
	}
	// The default archive is configs/ of the working directory.
	s.err.Reset()
	if err := Restore([]string{"--yes"}); exitCode(err) != 2 ||
		!strings.Contains(s.err.String(), filepath.Join(s.cwd, "configs/homelab-backup-configs.zip.age")) {
		t.Errorf("default archive: %v %q", err, s.err.String())
	}
	patch(t, &isRoot, func() bool { return false })
	if err := Restore([]string{"--yes", archive}); err == nil || !strings.Contains(err.Error(), "must be run as root") {
		t.Errorf("non-root: %v", err)
	}
}

// The runtime directory must be tmpfs: plaintext is never staged on disk.
func TestRuntimeDirectoryMustBeTmpfs(t *testing.T) {
	if info, err := os.Stat("/dev/shm"); err != nil || !info.IsDir() {
		t.Skip("no /dev/shm")
	}
	if fs, _ := statfsType("/dev/shm"); fs != "tmpfs" {
		t.Skip("/dev/shm is not tmpfs here")
	}
	if err := requireRuntimeTmpfs("/dev/shm"); err != nil {
		t.Errorf("/dev/shm rejected: %v", err)
	}
	if fs, _ := statfsType("/"); fs == "tmpfs" {
		t.Skip("/ is tmpfs here")
	}
	err := requireRuntimeTmpfs("/")
	if err == nil || !strings.Contains(err.Error(), "must be on tmpfs") {
		t.Errorf("/ accepted: %v", err)
	}
	s := newSandbox(t)
	patch(t, &filesystemType, statfsType)
	patch(t, &runtimeDir, "/")
	key := sshKey(t)
	s.input(readText(t, key))
	if err := Restore([]string{"--yes", encryptedBundle(t, key, 1, nil)}); err == nil || !strings.Contains(err.Error(), "tmpfs") {
		t.Errorf("restore on disk: %v", err)
	}
}

// The decrypted output is capped like `ulimit -f 131072` capped it.
func TestDecryptedOutputIsCapped(t *testing.T) {
	s := newSandbox(t)
	patch(t, &decryptedLimit, 1024)
	fakeAge(t, "cat > /dev/null\nhead -c 4096 /dev/zero\n")
	archive := filepath.Join(t.TempDir(), "a.zip.age")
	writeFile(t, archive, "x")
	s.input("key")
	err := Restore([]string{"--yes", archive})
	if exitCode(err) != statusFileTooLarge || !strings.Contains(s.err.String(), "exceeds the 0 MiB limit") && !strings.Contains(s.err.String(), "exceeds the") {
		t.Fatalf("restore = %v, stderr %q", err, s.err.String())
	}
	if len(s.runtimeEntries()) != 0 {
		t.Error("plaintext workspace left")
	}
}

// SIGINT, SIGTERM and SIGHUP become an interrupt (cli); it ends the
// command and the plaintext workspace is removed.
func TestInterruptRemovesThePlaintextWorkspace(t *testing.T) {
	s := newSandbox(t)
	archive := filepath.Join(t.TempDir(), "a.zip.age")
	writeFile(t, archive, "x")
	s.input("key")
	fakeAge(t, "exit 0\n")
	errs.Interrupt()
	err := Restore([]string{"--yes", archive})
	if !errs.Is(err, errs.UserInterrupt) {
		errs.TakeInterrupt()
		t.Fatalf("restore = %v", err)
	}
	if len(s.runtimeEntries()) != 0 {
		t.Errorf("runtime directory holds %v", s.runtimeEntries())
	}
}

// ---- backup

// config backup is root-only.
func TestConfigBackupIsRootOnly(t *testing.T) {
	newSandbox(t)
	patch(t, &isRoot, func() bool { return false })
	err := Backup(nil)
	if err == nil || err.Error() != "ERROR: backupctl config export must be run as root; use sudo backupctl config export." {
		t.Fatalf("backup = %v", err)
	}
}

// The timestamped archive is the
// age ciphertext of exactly the three live files for the pasted public
// key, owned by the invoking user, and no plaintext leaves the runtime
// directory, which is empty afterwards.
func TestTimestampedBackupEncryptsTheLiveConfig(t *testing.T) {
	s := newSandbox(t)
	key := sshKey(t)
	s.input("2\n" + publicKey(t, key) + "\n")
	if err := Backup(nil); err != nil {
		t.Fatalf("backup: %v\n%s", err, s.err.String())
	}
	archive := filepath.Join(s.cwd, "homelab-backup-configs-20261202-030405.zip.age")
	assertOut(t, s.out.String(), "How should the encrypted recovery archive be preserved?\n"+
		"  1) Replace configs/homelab-backup-configs.zip.age and commit it\n"+
		"  2) Create a timestamped .zip.age file\n"+
		"  q) Cancel\n"+
		"Created encrypted recovery archive: "+archive+"\n")
	plain, err := ageDecrypt(t, key, archive)
	if err != nil {
		t.Fatalf("the key does not decrypt the archive: %v", err)
	}
	path := filepath.Join(t.TempDir(), "plain.zip")
	if err := os.WriteFile(path, plain, 0o600); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	got := map[string]string{}
	for _, f := range zr.File {
		r, _ := f.Open()
		data, _ := io.ReadAll(r)
		r.Close()
		got[f.Name] = string(data)
	}
	want := map[string]string{
		"configs/restic-password": "live-password\n",
		"configs/rclone.conf":     "[onedrive]\ntype = onedrive\n",
		"configs/config.yaml":     liveConfig,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("archive members = %v", got)
	}
	if info, _ := os.Lstat(archive); info.Mode() != 0o600 || statUID(info) != os.Geteuid() {
		t.Errorf("archive mode %v owner %d", info.Mode(), statUID(info))
	}
	if left := s.runtimeEntries(); len(left) != 0 {
		t.Errorf("runtime directory holds %v", left)
	}
	// A second run in the same second refuses to overwrite it.
	s.input("2\n" + publicKey(t, key) + "\n")
	if err := Backup(nil); err == nil || !strings.Contains(err.Error(), "output already exists") {
		t.Errorf("second backup = %v", err)
	}
}

func statUID(info os.FileInfo) int { return int(info.Sys().(*syscall.Stat_t).Uid) }

func TestBackupUsesOnlyAgeWithThePastedRecipient(t *testing.T) {
	s := newSandbox(t)
	dir := fakeAge(t, "cat > "+"\"$(dirname \"$0\")/stdin\"\n"+`while [ $# -gt 0 ]; do [ "$1" = -o ] && { shift; echo ciphertext > "$1"; }; shift; done`+"\n")
	s.input("2\nssh-ed25519 AAAAtest user@host\n")
	if err := Backup(nil); err != nil {
		t.Fatalf("backup: %v\n%s", err, s.err.String())
	}
	argv := strings.Split(strings.TrimSpace(readText(t, filepath.Join(dir, "argv"))), "\n")
	if len(argv) != 6 || strings.Join(argv[:4], " ") != "--encrypt -R - -o" ||
		filepath.Dir(argv[5]) != filepath.Dir(argv[4]) || !strings.HasPrefix(argv[4], s.runtime+"/homelab-backup-configs.") {
		t.Errorf("age argv = %q", argv)
	}
	if got := readText(t, filepath.Join(dir, "stdin")); got != "ssh-ed25519 AAAAtest user@host\n" {
		t.Errorf("age recipient = %q", got)
	}
}

func TestBackupRecipientMustBeAnSSHPublicKey(t *testing.T) {
	s := newSandbox(t)
	fakeAge(t, "exit 0\n")
	s.input("2\nage1qqqq\n")
	err := Backup(nil)
	if err == nil || err.Error() != "ERROR: only ssh-ed25519 and ssh-rsa public keys are supported." {
		t.Fatalf("backup = %v", err)
	}
}

func TestBackupMenuAndCommandLine(t *testing.T) {
	s := newSandbox(t)
	fakeAge(t, "exit 0\n")
	s.input("q\n")
	if err := Backup(nil); err != nil || !strings.HasSuffix(s.out.String(), "Cancelled.\n") {
		t.Errorf("cancel: %v %q", err, s.out.String())
	}
	s.input("x\n")
	if err := Backup(nil); err == nil || err.Error() != "ERROR: invalid choice." {
		t.Errorf("invalid choice: %v", err)
	}
	for _, args := range [][]string{{"--bogus"}, {"--rotate"}, {"--rotate", "a", "b"}} {
		if err := Backup(args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	patch(t, &isTerminal, func(*os.File) bool { return false })
	if err := Backup(nil); err == nil || !strings.Contains(err.Error(), "an interactive terminal is required") {
		t.Errorf("no terminal: %v", err)
	}
	patch(t, &isTerminal, func(*os.File) bool { return true })
	if err := os.Remove(filepath.Join(s.config, "rclone", "rclone.conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(s.config, "rclone", "rclone.conf")); err != nil {
		t.Fatal(err)
	}
	if err := Backup(nil); err == nil || !strings.Contains(err.Error(), "required source is missing or is a symlink") {
		t.Errorf("symlinked source: %v", err)
	}
}

// When the lock path changes while the lock is being taken, it is released and the
// new one taken.
func TestConfigBackupRevalidatesGenerationAfterLocking(t *testing.T) {
	s := newSandbox(t)
	first, second := filepath.Join(s.lockDir, "a.lock"), filepath.Join(s.lockDir, "b.lock")
	answers := []string{first, second, second, second}
	patch(t, &configLockPath, func(string) (string, error) {
		next := answers[0]
		answers = answers[1:]
		return next, nil
	})
	lock, err := acquireConsistentGlobalLock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	if lock.f.Name() != second || len(answers) != 0 {
		t.Fatalf("held %s, %d answers left", lock.f.Name(), len(answers))
	}
	if !lockFree(t, first) || lockFree(t, second) {
		t.Error("the first lock is still held or the second is not")
	}
}

func lockFree(t *testing.T, path string) bool {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil
}

func TestAcquireLockWritesHolderLineAndClearsOnRelease(t *testing.T) {
	s := newSandbox(t)
	path := filepath.Join(s.lockDir, "held.lock")
	lock, err := acquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	got := readText(t, path)
	wantPrefix := "pid=" + strconv.Itoa(os.Getpid()) + " started="
	if !strings.HasPrefix(got, wantPrefix) || !strings.HasSuffix(got, "\n") {
		t.Fatalf("holder line = %q", got)
	}
	stamp := strings.TrimPrefix(strings.TrimSuffix(got, "\n"), wantPrefix)
	if _, err := time.Parse("2006-01-02T15:04:05.999999999Z07:00", stamp); err != nil {
		t.Fatalf("started %q: %v", stamp, err)
	}
	lock.release()
	if got := readText(t, path); got != "" {
		t.Fatalf("after release = %q", got)
	}
	if !lockFree(t, path) {
		t.Fatal("lock still held after release")
	}
}

// The state after a reboot with the example config: no lock_file setting and
// no lock directory below /run.
func TestGlobalLockUsesDefaultAndCreatesMissingDirectory(t *testing.T) {
	s := newSandbox(t)
	writeFile(t, filepath.Join(s.config, "config.yaml"), "version: 1\n")
	if err := os.RemoveAll(s.lockDir); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireConsistentGlobalLock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	if lockFree(t, defaultLockFile) {
		t.Error("default lock not held")
	}
	info, err := os.Stat(s.lockDir)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("lock directory mode %o, want 700", mode)
	}
}

func TestAcquireLockAnnouncesWaitForHeldLock(t *testing.T) {
	s := newSandbox(t)
	path := filepath.Join(s.lockDir, "busy.lock")
	holder, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.WriteString("pid=4242 started=2026-12-03T11:00:00+00:00\n"); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, func() { holder.Close() })
	held, err := acquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	held.release()
	want := "Waiting for the global lock " + path + " (PID 4242 since 2026-12-03T11:00:00+00:00)"
	if !strings.Contains(s.err.String(), want) {
		t.Fatalf("stderr = %q", s.err.String())
	}
}

func TestConfigBackupDoesNotHoldGlobalLockWhilePrompting(t *testing.T) {
	s := newSandbox(t)
	holder, err := os.OpenFile(defaultLockFile, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	s.input("q\n")
	if err := Backup(nil); err != nil || !strings.HasSuffix(s.out.String(), "Cancelled.\n") {
		holder.Close()
		t.Fatalf("cancel while locked: %v %q", err, s.out.String())
	}
	holder.Close()

	fakeAge(t, `while [ $# -gt 0 ]; do [ "$1" = -o ] && { shift; echo ciphertext > "$1"; }; shift; done`+"\n")
	promptChecked := false
	patch(t, &readRecipient, func() (string, error) {
		if !lockFree(t, defaultLockFile) {
			t.Error("global lock held while prompting for recipient")
		}
		promptChecked = true
		return "ssh-ed25519 AAAAtest", nil
	})
	s.input("2\n")
	if err := Backup(nil); err != nil {
		t.Fatalf("timestamped backup: %v", err)
	}
	if !promptChecked {
		t.Fatal("readRecipient was not called")
	}
	if !lockFree(t, defaultLockFile) {
		t.Fatal("global lock held after backup finished")
	}
}

// Exit status 75 (publication state uncertain) reaches the caller.
func TestUncertainPublicationExits75(t *testing.T) {
	s := newSandbox(t)
	fakeAge(t, `while [ $# -gt 0 ]; do [ "$1" = -o ] && { shift; echo ciphertext > "$1"; }; shift; done`+"\n")
	calls := 0
	patch(t, &fsync, func(fd int) error {
		calls++
		if calls == 1 {
			return nil // the temporary file; every directory sync fails
		}
		return fmt.Errorf("sync failed")
	})
	s.input("2\nssh-ed25519 AAAAtest\n")
	if err := Backup(nil); exitCode(err) != 75 {
		t.Fatalf("backup = %v", err)
	}
	if !strings.Contains(s.err.String(), "archive publication state is uncertain") {
		t.Errorf("stderr = %q", s.err.String())
	}
}

// A failed publication leaves the old archive, no
// temporary files and no publish directory.
func TestArchivePublicationRollsBackAfterLateFsyncFailure(t *testing.T) {
	s := newSandbox(t)
	work, err := privateDir("homelab-backup-configs.")
	if err != nil {
		t.Fatal(err)
	}
	sess := &session{work: work}
	defer sess.cleanup()
	source := filepath.Join(work, "new.age")
	archive := filepath.Join(s.cwd, "archive.age")
	writeFile(t, source, "new-ciphertext")
	writeFile(t, archive, "old-ciphertext")
	calls := 0
	patch(t, &fsync, func(fd int) error {
		calls++
		if calls == 2 { // the directory sync after the rename
			return fmt.Errorf("late failure")
		}
		return nil
	})
	status, err := sess.publishCiphertextForUser(source, me(t), archive, "replace")
	if err != nil || status != 1 {
		t.Fatalf("status %d, %v", status, err)
	}
	if readText(t, archive) != "old-ciphertext" {
		t.Error("archive changed")
	}
	if left := glob(t, filepath.Join(s.cwd, ".archive.age.*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	if left := s.runtimeEntries(); len(left) != 1 {
		t.Errorf("runtime holds %v, want only the work directory", left)
	}
}

func me(t *testing.T) outputUser {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return outputUser{u.Username, os.Geteuid(), os.Getegid()}
}

// Rotation rejects an oversized ciphertext.
func TestRotationCopyRejectsOversizedCiphertext(t *testing.T) {
	s := newSandbox(t)
	source := filepath.Join(t.TempDir(), "oversized.age")
	writeFile(t, source, "")
	if err := os.Truncate(source, archiveLimit+1); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(s.root, "copied.age")
	status, err := copyArchiveAsUser(source, me(t), output)
	if err != nil || status == 0 {
		t.Fatalf("status %d, %v", status, err)
	}
	if !strings.Contains(s.err.String(), "128 MiB") {
		t.Errorf("stderr = %q", s.err.String())
	}
	if _, err := os.Lstat(output); err == nil {
		t.Error("output was left behind")
	}
}

// The old key must decrypt the archive, whose members are validated before it is
// re-encrypted for the new key and atomically replaced.
func TestKeyRotationRejectsWrongKeyAndPreservesArchive(t *testing.T) {
	s := newSandbox(t)
	oldKey, newKey, wrongKey := sshKey(t), sshKey(t), sshKey(t)
	plain := filepath.Join(t.TempDir(), "configs.zip")
	bundleZip(t, plain, 1, nil)
	archive := filepath.Join(s.cwd, "configs.zip.age")
	// handOver gives the archive to its owner: the test's own user, or as
	// root (the VM) nobody, whose steps run through runuser.
	handOver := func() {}
	if os.Geteuid() == 0 {
		u := nobody(t)
		helperSelf(t)
		patch(t, &runtimeDir, shmDir(t))
		dir := shmDir(t)
		if err := os.Chown(dir, u.uid, u.gid); err != nil {
			t.Fatal(err)
		}
		archive = filepath.Join(dir, "configs.zip.age")
		t.Setenv("SUDO_USER", u.name)
		handOver = func() {
			if err := os.Chown(archive, u.uid, u.gid); err != nil {
				t.Fatal(err)
			}
		}
	}
	ageEncrypt(t, oldKey, plain, archive)
	handOver()
	original := readText(t, archive)
	asked := 0
	patch(t, &readRecipient, func() (string, error) { asked++; return publicKey(t, newKey), nil })

	s.input(readText(t, wrongKey))
	if err := Backup([]string{"--rotate", archive}); err == nil || err.Error() != "ERROR: decryption failed; the old archive was not changed." {
		t.Fatalf("rotation with the wrong key = %v", err)
	}
	if readText(t, archive) != original || asked != 0 {
		t.Fatal("archive changed, or the new key was asked for, after a failed decryption")
	}

	s.input(readText(t, oldKey))
	if err := Backup([]string{"--rotate", archive}); err != nil {
		t.Fatalf("rotation: %v\n%s", err, s.err.String())
	}
	if !strings.HasSuffix(s.out.String(), "Re-encrypted with the new key: "+archive+"\n") {
		t.Errorf("stdout = %q", s.out.String())
	}
	decrypted, err := ageDecrypt(t, newKey, archive)
	if err != nil || string(decrypted) != readText(t, plain) {
		t.Fatalf("the new key does not decrypt to the original archive: %v", err)
	}
	if _, err := ageDecrypt(t, oldKey, archive); err == nil {
		t.Error("the old key still decrypts the rotated archive")
	}
	if len(s.runtimeEntries()) != 0 {
		t.Error("plaintext workspace left")
	}

	// An archive with unexpected members is refused before re-encryption.
	bad := filepath.Join(t.TempDir(), "bad.zip")
	bundleZip(t, bad, 1, map[string]string{"configs/extra": "x"})
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	ageEncrypt(t, newKey, bad, archive)
	handOver()
	before := readText(t, archive)
	asked = 0
	s.input(readText(t, newKey))
	if err := Backup([]string{"--rotate", archive}); err == nil || !strings.Contains(err.Error(), "unexpected or missing") {
		t.Fatalf("rotation of a bad archive = %v", err)
	}
	if readText(t, archive) != before || asked != 0 {
		t.Error("a bad archive was re-encrypted")
	}
}

func TestKeyRotationRequiresANonRootOwner(t *testing.T) {
	newSandbox(t)
	fakeAge(t, "exit 1\n")
	t.Setenv("SUDO_USER", "root")
	if err := Backup([]string{"--rotate", "/nonexistent"}); err == nil || !strings.Contains(err.Error(), "key rotation requires a non-root invoking user") {
		t.Fatalf("rotation = %v", err)
	}
}

// The user steps re-run this very binary, resolved from /proc/self/exe once per
// call, so the pinned release (internal/launcher) is the one they run.
func TestUserStepsRunThisBinaryThroughRunuser(t *testing.T) {
	newSandbox(t)
	patch(t, &selfArgv, func() ([]string, error) { return []string{"/pinned/backupctl", "config-ops"}, nil })
	var got []string
	dir := t.TempDir()
	runuser := filepath.Join(dir, "runuser")
	writeFile(t, runuser, "#!/bin/sh\nprintf '%s\\n' \"$@\" > "+dir+"/argv\n")
	if err := os.Chmod(runuser, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	other := outputUser{"someone", os.Geteuid() + 1, os.Getegid()}
	status, err := other.configOps(io.Discard, "remove-archive", "/home/someone/a.age")
	if err != nil || status != 0 {
		t.Fatalf("status %d, %v", status, err)
	}
	got = strings.Split(strings.TrimSpace(readText(t, filepath.Join(dir, "argv"))), "\n")
	want := []string{"--user", "someone", "--", "/pinned/backupctl", "config-ops", "remove-archive", "/home/someone/a.age"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("runuser argv = %q", got)
	}
}

// ---- Git mode

func gitIn(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("git %v: %v %s", args, err, exit.Stderr)
		}
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

func gitRepoAt(t *testing.T, dir string) {
	t.Helper()
	requireTools(t, "git")
	gitIn(t, dir, "init", "-q")
	gitIn(t, dir, "config", "user.name", "Test")
	gitIn(t, dir, "config", "user.email", "test@example.invalid")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
}

// Git runs as the
// invoking user (through runuser when that is not the effective user) and
// root is refused as the Git user.
func TestConfigGitCommandsAlwaysRunAsANonRootUser(t *testing.T) {
	repo := gitRepo{root: "/repo", user: outputUser{"alice", os.Geteuid() + 1, 100}}
	if got := strings.Join(repo.argv("status"), " "); got != "runuser --user alice -- git -C /repo status" {
		t.Errorf("argv = %q", got)
	}
	self := gitRepo{root: "/repo", user: outputUser{"me", os.Geteuid(), 100}}
	if got := strings.Join(self.argv("status"), " "); got != "git -C /repo status" {
		t.Errorf("argv = %q", got)
	}
	s := newSandbox(t)
	fakeAge(t, "exit 0\n")
	t.Setenv("SUDO_USER", "root")
	s.input("1\n")
	if err := Backup(nil); err == nil || err.Error() != "ERROR: Git backup requires a non-root invoking user or repository owner." {
		t.Errorf("root Git user: %v", err)
	}
}

// Anything
// but PRIVATE cancels before a key is asked for or anything is staged.
func TestPrivateGitConfirmationPrecedesAutomaticForceAdd(t *testing.T) {
	nonRootInvoker(t)
	s := newSandbox(t)
	gitRepoAt(t, s.cwd)
	fakeAge(t, "exit 1\n")
	patch(t, &readRecipient, func() (string, error) { t.Error("recipient asked for"); return "", nil })
	s.input("1\nprivate\n")
	if err := Backup(nil); err != nil {
		t.Fatalf("backup: %v", err)
	}
	for _, want := range []string{"Configured Git remotes:\n  (none;", "Keep the repository private", "Git operation cancelled.\n"} {
		if !strings.Contains(s.out.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, s.out.String())
		}
	}
	if staged := gitIn(t, s.cwd, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("staged: %q", staged)
	}
}

// The Git mode commits only the encrypted archive.
func TestGitBackupCommitsOnlyTheEncryptedArchive(t *testing.T) {
	nonRootInvoker(t)
	s := newSandbox(t)
	gitRepoAt(t, s.cwd)
	key := sshKey(t)
	s.input("1\nPRIVATE\n" + publicKey(t, key) + "\nn\n")
	if err := Backup(nil); err != nil {
		t.Fatalf("backup: %v\n%s", err, s.err.String())
	}
	files := gitIn(t, s.cwd, "show", "--name-only", "--format=%s", "HEAD")
	if files != "Backup encrypted recovery configs 20261202-030405\n\n"+gitArchiveRelative+"\n" {
		t.Errorf("HEAD = %q", files)
	}
	committed := filepath.Join(t.TempDir(), "committed.age")
	if err := os.WriteFile(committed, []byte(gitIn(t, s.cwd, "show", "HEAD:"+gitArchiveRelative)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ageDecrypt(t, key, committed); err != nil {
		t.Errorf("the committed archive does not decrypt: %v", err)
	}
	if len(s.runtimeEntries()) != 0 {
		t.Error("plaintext workspace left")
	}
}

// Unrelated staged changes are refused, not committed along.
func TestGitBackupRefusesUnrelatedStagedChanges(t *testing.T) {
	nonRootInvoker(t)
	s := newSandbox(t)
	gitRepoAt(t, s.cwd)
	writeFile(t, filepath.Join(s.cwd, "notes.txt"), "x")
	gitIn(t, s.cwd, "add", "notes.txt")
	fakeAge(t, `while [ $# -gt 0 ]; do [ "$1" = -o ] && { shift; echo ciphertext > "$1"; }; shift; done`+"\n")
	s.input("1\nPRIVATE\nssh-ed25519 AAAAtest\n")
	if err := Backup(nil); exitCode(err) != 1 {
		t.Fatalf("backup = %v", err)
	}
	if !strings.Contains(s.err.String(), "refusing to include unrelated staged changes") || !strings.Contains(s.err.String(), "  - notes.txt") {
		t.Errorf("stderr = %q", s.err.String())
	}
	if _, err := os.Lstat(filepath.Join(s.cwd, gitArchiveRelative)); err == nil {
		t.Error("archive published")
	}
}

// A failed Git archive commit restores the file and the exact index.
func TestGitArchiveCommitFailureRestoresFileAndExactIndex(t *testing.T) {
	s := newSandbox(t)
	repository := s.cwd
	gitRepoAt(t, repository)
	archive := filepath.Join(repository, gitArchiveRelative)
	writeFile(t, archive, "base")
	gitIn(t, repository, "add", "--", gitArchiveRelative)
	gitIn(t, repository, "commit", "-qm", "archive")
	writeFile(t, archive, "previous-index")
	gitIn(t, repository, "add", "--", gitArchiveRelative)
	writeFile(t, archive, "previous-working-tree")
	hook := filepath.Join(repository, ".git", "hooks", "pre-commit")
	writeFile(t, hook, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	work, err := privateDir("homelab-backup-configs.")
	if err != nil {
		t.Fatal(err)
	}
	sess := &session{work: work}
	defer sess.cleanup()
	replacement := filepath.Join(work, "replacement.age")
	writeFile(t, replacement, "new-ciphertext")
	repo := gitRepo{root: repository, user: me(t)}

	status, err := sess.commitGitArchive(repo, replacement, "now")
	if err != nil || status == 0 {
		t.Fatalf("commit with a failing pre-commit hook: status %d, %v", status, err)
	}
	if got := readText(t, archive); got != "previous-working-tree" {
		t.Errorf("working tree archive = %q", got)
	}
	if got := gitIn(t, repository, "show", ":"+gitArchiveRelative); got != "previous-index" {
		t.Errorf("staged archive = %q", got)
	}

	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	if status, err := sess.commitGitArchive(repo, replacement, "now"); err != nil || status != 0 {
		t.Fatalf("commit: status %d, %v\n%s", status, err, s.err.String())
	}
	if got := gitIn(t, repository, "show", "HEAD:"+gitArchiveRelative); got != "new-ciphertext" {
		t.Errorf("committed archive = %q", got)
	}
}

// ---- cross-user cases (root only; run in the VM)

// helperSelf makes the hidden config-ops steps run this test binary (see
// TestMain), copied where the output user can execute it.
func helperSelf(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "configops-helper-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "configops.test")
	if err := os.WriteFile(binary, data, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMELAB_CONFIGOPS_HELPER", "1")
	patch(t, &selfArgv, func() ([]string, error) { return []string{binary, "config-ops"}, nil })
}

func nobody(t *testing.T) outputUser {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("requires root")
	}
	requireTools(t, "runuser")
	uid, gid, ok := userIDs("nobody")
	if !ok {
		t.Skip("no nobody user")
	}
	return outputUser{"nobody", uid, gid}
}

// shmDir is a private directory on tmpfs for the root cases.
func shmDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "configops-")
	if err != nil {
		t.Skipf("requires a writable /dev/shm: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// Like /run: the output user must be able to traverse it.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The ciphertext is handed to another user, who publishes it into a directory of theirs.
func TestArchivePublicationIsTraversableByOutputUser(t *testing.T) {
	u := nobody(t)
	helperSelf(t)
	root := shmDir(t)
	patch(t, &runtimeDir, root)
	work, err := privateDir("homelab-backup-configs.")
	if err != nil {
		t.Fatal(err)
	}
	sess := &session{work: work}
	defer sess.cleanup()
	source := filepath.Join(work, "ciphertext.age")
	writeFile(t, source, "encrypted-only")
	output := filepath.Join(root, "output")
	mustMkdir(t, output, 0o755)
	if err := os.Chown(output, u.uid, u.gid); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(output, "archive.age")
	status, err := sess.publishCiphertextForUser(source, u, destination, "create")
	if err != nil || status != 0 {
		t.Fatalf("publication: status %d, %v", status, err)
	}
	if got := readText(t, destination); got != "encrypted-only" {
		t.Errorf("destination = %q", got)
	}
	if info, _ := os.Lstat(destination); statUID(info) != u.uid {
		t.Errorf("destination owner = %d, want %d", statUID(info), u.uid)
	}
	if sess.publish != "" {
		t.Error("publish directory left")
	}
}

// An ancestor
// symlink swapped to a root-only directory between reading and replacing
// the archive cannot redirect the write, which runs as the archive owner.
func TestKeyRotationCannotFollowASwappedAncestorSymlink(t *testing.T) {
	u := nobody(t)
	requireTools(t, "age", "ssh-keygen")
	helperSelf(t)
	s := newSandbox(t)
	root := shmDir(t)
	patch(t, &runtimeDir, root)
	originalDir := filepath.Join(root, "original")
	protectedDir := filepath.Join(root, "protected")
	for _, dir := range []string{originalDir, protectedDir} {
		mustMkdir(t, dir, 0o755)
	}
	for _, dir := range []string{root, originalDir} {
		if err := os.Chown(dir, u.uid, u.gid); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	key := sshKey(t)
	plain := filepath.Join(t.TempDir(), "configs.zip")
	bundleZip(t, plain, 1, nil)
	original := filepath.Join(originalDir, "archive.age")
	ageEncrypt(t, key, plain, original)
	if err := os.Chown(original, u.uid, u.gid); err != nil {
		t.Fatal(err)
	}
	originalBytes := readText(t, original)
	protected := filepath.Join(protectedDir, "archive.age")
	writeFile(t, protected, "root-owned-sentinel")
	link := filepath.Join(root, "current")
	if err := os.Symlink(originalDir, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUDO_USER", u.name)
	patch(t, &readRecipient, func() (string, error) {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(protectedDir, link); err != nil {
			t.Fatal(err)
		}
		return publicKey(t, key), nil
	})
	s.input(readText(t, key))
	if err := Backup([]string{"--rotate", filepath.Join(link, "archive.age")}); err == nil {
		t.Fatal("rotation through a swapped ancestor symlink succeeded")
	}
	if got := readText(t, protected); got != "root-owned-sentinel" {
		t.Errorf("protected file = %q", got)
	}
	if readText(t, original) != originalBytes {
		t.Error("original archive changed")
	}
}

// The hidden config-ops command line keeps only the steps that run as the
// output user; the former lock-path, validate-lock, preflight-bundle,
// publish-bundle, copy-untrusted, create-archive, validate-archive and
// extract-archive commands are function calls of the config commands now.
func TestMainArgumentForms(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "new.age"), "ciphertext")
	archive := filepath.Join(root, "archive.age")
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	if err := Main([]string{"publish-archive", filepath.Join(root, "new.age"), archive, "create"}); err != nil {
		t.Fatal(err)
	}
	if err := Main([]string{"copy-archive", archive, "100"}); err != nil || out.String() != "ciphertext" {
		t.Fatalf("copy-archive: %q, %v", out.String(), err)
	}
	if err := Main([]string{"remove-archive", archive}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(archive); err == nil {
		t.Error("remove-archive left the archive")
	}
	for _, args := range [][]string{
		nil, {"bogus"}, {"lock-path", "x"}, {"publish-bundle", "a", "b"}, {"extract-archive", "a", "b"},
		{"publish-archive", "a", "b", "other"}, {"publish-archive", "a", "b", "create", "--fail-after-publish"},
		{"copy-archive", "a"}, {"copy-archive", "a", "-1"}, {"remove-archive", "--nope", "x"},
	} {
		wantExit(t, Main(args), 2, "")
	}
}

func TestCommandDispatch(t *testing.T) {
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	if err := Command(nil); exitCode(err) != 2 {
		t.Errorf("no action: %v", err)
	}
	if err := Command([]string{"bogus"}); exitCode(err) != 2 {
		t.Errorf("bogus: %v", err)
	}
	if err := Command([]string{"--help"}); err != nil || !strings.Contains(out.String(), "config import [--yes]") {
		t.Errorf("help: %v %q", err, out.String())
	}
	// The names of 1.2 and earlier warn and run their replacement (here it
	// fails: not root, or a usage error).
	for old, replacement := range map[string]string{"backup": "export", "restore": "import"} {
		errOut.Reset()
		err := Command([]string{old, "--bogus"})
		want := "WARNING: \"backupctl config " + old + "\" is deprecated and will be removed in 1.5; use \"backupctl config " + replacement + "\"\n"
		if err == nil || !strings.HasPrefix(errOut.String(), want) || !strings.Contains(errOut.String()+err.Error(), "config "+replacement) {
			t.Errorf("%s: %v %q", old, err, errOut.String())
		}
	}
}
