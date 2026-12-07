package configops

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

type bundleOpts struct {
	password, rclone string
	version          int
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeConfigBundle(t *testing.T, root string, o bundleOpts) {
	t.Helper()
	if o.version == 0 {
		o.version = 1
	}
	if o.password == "" {
		o.password = "restic-secret"
	}
	if o.rclone == "" {
		o.rclone = "[onedrive]\ntype = onedrive\n"
	}
	configs := filepath.Join(root, "configs")
	writeFile(t, filepath.Join(configs, "restic-password"), o.password)
	writeFile(t, filepath.Join(configs, "rclone.conf"), o.rclone)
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
`, o.version))
}

func writeLiveBundle(t *testing.T, target string, values map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(target, "rclone"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{target, filepath.Join(target, "rclone")} {
		if err := os.Chmod(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for rel, v := range values {
		writeFile(t, filepath.Join(target, rel), v)
	}
}

var oldValues = map[string]string{
	"restic-password":    "old-password",
	"rclone/rclone.conf": "old-rclone",
	"config.yaml":        "old-config",
}

func ownerOpts() BundleOptions {
	return BundleOptions{OwnerUID: os.Geteuid(), OwnerGID: os.Getegid()}
}

func glob(t *testing.T, pattern string) []string {
	t.Helper()
	m, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func wantExit(t *testing.T, err error, code int, msg string) {
	t.Helper()
	var e *errs.ExitError
	if !asExit(err, &e) || e.Code != code || !strings.Contains(e.Message, msg) {
		t.Fatalf("got %v, want exit %d containing %q", err, code, msg)
	}
}

func asExit(err error, target **errs.ExitError) bool {
	e, ok := err.(*errs.ExitError)
	if ok {
		*target = e
	}
	return ok
}

func TestLockPathRequiresAnAbsoluteValue(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, config, "lock_file: /run/demo.lock\n")
	got, err := ConfigLockPath(config)
	if err != nil || got != "/run/demo.lock" {
		t.Fatalf("got %q, %v", got, err)
	}
	writeFile(t, config, "lock_file: relative.lock\n")
	_, err = ConfigLockPath(config)
	wantExit(t, err, 1, "absolute path")
	writeFile(t, config, "lock_file:\n")
	_, err = ConfigLockPath(config)
	wantExit(t, err, 1, "absolute path")
	writeFile(t, config, "- item\n")
	_, err = ConfigLockPath(config)
	wantExit(t, err, 1, "YAML mapping")
}

// lock_file is optional: config.yaml.example leaves it commented out.
func TestLockPathDefaultsWhenOmitted(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, config, "version: 1\n")
	got, err := ConfigLockPath(config)
	if err != nil || got != "/run/homelab-backup/backupctl.lock" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestLockPathRejectsSymlinkedConfig(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "target.yaml"), "lock_file: /run/demo.lock\n")
	config := filepath.Join(root, "config.yaml")
	if err := os.Symlink(filepath.Join(root, "target.yaml"), config); err != nil {
		t.Fatal(err)
	}
	_, err := ConfigLockPath(config)
	wantExit(t, err, 1, "regular file")
}

func TestLockValidationRejectsASymlinkLeaf(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "target"), "")
	lock := filepath.Join(root, "lock")
	if err := os.Symlink(filepath.Join(root, "target"), lock); err != nil {
		t.Fatal(err)
	}
	wantExit(t, ValidateLockPath(lock), 1, "regular file")
	if err := ValidateLockPath(filepath.Join(root, "missing")); err != nil {
		t.Fatal(err)
	}
}

func TestPreflightRejectsInvalidBundleContent(t *testing.T) {
	root := t.TempDir()
	valid := filepath.Join(root, "valid")
	writeConfigBundle(t, valid, bundleOpts{})
	if err := PreflightBundle(valid); err != nil {
		t.Fatal(err)
	}

	var errOut bytes.Buffer
	t.Cleanup(stdio.Swap(nil, &errOut))
	schema := filepath.Join(root, "invalid-schema")
	writeConfigBundle(t, schema, bundleOpts{version: 2})
	if err := PreflightBundle(schema); err == nil || !strings.Contains(errOut.String(), "version must be 1") {
		t.Fatalf("got %v, stderr %q", err, errOut.String())
	}

	password := filepath.Join(root, "invalid-password")
	writeConfigBundle(t, password, bundleOpts{password: " \n"})
	wantExit(t, PreflightBundle(password), 1, "restic password")

	rclone := filepath.Join(root, "invalid-rclone")
	writeConfigBundle(t, rclone, bundleOpts{rclone: "[other]\ntype = local\n"})
	wantExit(t, PreflightBundle(rclone), 1, "rclone remote")
}

func TestPreflightRcloneConfigParsing(t *testing.T) {
	for rclone, want := range map[string]string{
		"[onedrive]\ntype = onedrive\n":                "",
		"[onedrive]\nTYPE: onedrive\nx = 1\n":          "",
		"[onedrive]\n# c\ntype =\n  onedrive\n":        "",
		"[DEFAULT]\ntype = s3\n[onedrive]\n":           "",
		"[onedrive]\n":                                 "missing a type",
		"[onedrive]\ntype =  \n":                       "missing a type",
		"type = onedrive\n[onedrive]\n":                "invalid rclone config",
		"[onedrive]\ntype = a\ntype = b\n":             "invalid rclone config",
		"[onedrive]\ntype = a\n[onedrive]\ntype = b\n": "invalid rclone config",
		"[onedrive]\ntype = a\nnonsense\n":             "invalid rclone config",
		"# nothing\n":                                  "at least one remote",
	} {
		dir := filepath.Join(t.TempDir(), "b")
		writeConfigBundle(t, dir, bundleOpts{rclone: rclone})
		err := PreflightBundle(dir)
		if want == "" {
			if err != nil {
				t.Errorf("%q: %v", rclone, err)
			}
			continue
		}
		var e *errs.ExitError
		if !asExit(err, &e) || !strings.Contains(e.Message, want) {
			t.Errorf("%q: got %v, want %q", rclone, err, want)
		}
	}
}

func TestArchivePublicationRollsBackAfterLateFailure(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "new.age"), "new-ciphertext")
	writeFile(t, filepath.Join(root, "archive.age"), "old-ciphertext")
	err := PublishArchive(filepath.Join(root, "new.age"), filepath.Join(root, "archive.age"), "replace", true)
	if err == nil || !strings.Contains(err.Error(), "late publication failure") || !errs.Is(err, errs.OS) {
		t.Fatalf("got %v", err)
	}
	if got := readText(t, filepath.Join(root, "archive.age")); got != "old-ciphertext" {
		t.Errorf("archive %q", got)
	}
	if m := glob(t, filepath.Join(root, ".archive.age.*")); len(m) != 0 {
		t.Errorf("leftovers %v", m)
	}
}

func TestArchivePublicationUsesExit75WhenRollbackSyncFails(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "new.age"), "new-ciphertext")
	writeFile(t, filepath.Join(root, "archive.age"), "old-ciphertext")
	calls := 0
	saved := fsync
	fsync = func(fd int) error {
		calls++
		if calls == 1 { // the temporary file; every directory sync fails
			return nil
		}
		return fmt.Errorf("sync failed")
	}
	t.Cleanup(func() { fsync = saved })
	var errOut bytes.Buffer
	t.Cleanup(stdio.Swap(nil, &errOut))
	err := PublishArchive(filepath.Join(root, "new.age"), filepath.Join(root, "archive.age"), "replace", true)
	wantExit(t, err, 75, "")
	if got := readText(t, filepath.Join(root, "archive.age")); got != "old-ciphertext" {
		t.Errorf("archive %q", got)
	}
	if !strings.Contains(errOut.String(), "state is uncertain") {
		t.Errorf("stderr %q", errOut.String())
	}
}

func TestArchivePublicationCreateAndReplace(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "new.age"), "new")
	archive := filepath.Join(root, "archive.age")
	if err := PublishArchive(filepath.Join(root, "new.age"), archive, "create", false); err != nil {
		t.Fatal(err)
	}
	wantExit(t, PublishArchive(filepath.Join(root, "new.age"), archive, "create", false), 1, "already exists")
	writeFile(t, filepath.Join(root, "newer.age"), "newer")
	if err := PublishArchive(filepath.Join(root, "newer.age"), archive, "replace", false); err != nil {
		t.Fatal(err)
	}
	if readText(t, archive) != "newer" || len(glob(t, filepath.Join(root, ".archive.age.*"))) != 0 {
		t.Error("replace did not leave a clean archive")
	}
	wantExit(t, PublishArchive(archive, archive, "bogus", false), 1, "invalid archive publication mode")
	// A late failure after create removes the new archive again.
	gone := filepath.Join(root, "gone.age")
	if err := PublishArchive(archive, gone, "create", true); err == nil {
		t.Fatal("want failure")
	}
	if _, err := os.Lstat(gone); err == nil {
		t.Error("created archive not rolled back")
	}
}

func TestBundlePublicationRollsBackPartialFailure(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	writeConfigBundle(t, source, bundleOpts{})
	writeLiveBundle(t, target, oldValues)
	o := ownerOpts()
	o.FailAfter = true
	err := PublishBundle(source, target, o)
	if err == nil || !errs.Is(err, errs.Failed) || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("got %v", err)
	}
	for rel, v := range oldValues {
		if got := readText(t, filepath.Join(target, rel)); got != v {
			t.Errorf("%s = %q", rel, got)
		}
	}
	if m := glob(t, filepath.Join(root, ".target.restore.*")); len(m) != 0 {
		t.Errorf("leftovers %v", m)
	}
}

func TestBundlePublicationSwitchesCompleteGeneration(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	writeConfigBundle(t, source, bundleOpts{})
	writeLiveBundle(t, target, oldValues)
	stale := filepath.Join(root, ".target.restore.next.crashed")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PublishBundle(source, target, ownerOpts()); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(target, "restic-password")); got != "restic-secret" {
		t.Errorf("password %q", got)
	}
	for _, d := range []string{target, filepath.Join(target, "rclone")} {
		if info, _ := os.Stat(d); info.Mode().Perm() != 0o700 {
			t.Errorf("%s mode %v", d, info.Mode())
		}
	}
	if info, _ := os.Stat(filepath.Join(target, "config.yaml")); info.Mode().Perm() != 0o600 {
		t.Errorf("config.yaml mode %v", info.Mode())
	}
	if _, err := os.Lstat(stale); err == nil {
		t.Error("stale generation kept")
	}
	if m := glob(t, filepath.Join(root, ".target.restore.retired.*")); len(m) != 0 {
		t.Errorf("retired kept %v", m)
	}
}

func TestBundlePublicationCreatesMissingTarget(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	writeConfigBundle(t, source, bundleOpts{})
	if err := PublishBundle(source, target, ownerOpts()); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(target, "rclone", "rclone.conf")); !strings.Contains(got, "onedrive") {
		t.Errorf("rclone.conf %q", got)
	}
}

func TestPostCommitSyncFailureKeepsPublishedGeneration(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	writeConfigBundle(t, source, bundleOpts{})
	writeLiveBundle(t, target, oldValues)
	var errOut bytes.Buffer
	t.Cleanup(stdio.Swap(nil, &errOut))
	o := ownerOpts()
	o.FailAfterCommit = true
	if err := PublishBundle(source, target, o); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(target, "restic-password")); got != "restic-secret" {
		t.Errorf("password %q", got)
	}
	if m := glob(t, filepath.Join(root, ".target.restore.retired.*")); len(m) != 0 {
		t.Errorf("retired kept %v", m)
	}
	if !strings.Contains(errOut.String(), "WARNING: config generation was published") {
		t.Errorf("stderr %q", errOut.String())
	}
}

func TestBundlePublicationRejectsSymlinkTargetRoot(t *testing.T) {
	root := t.TempDir()
	source, referent, target := filepath.Join(root, "source"), filepath.Join(root, "referent"), filepath.Join(root, "target")
	writeConfigBundle(t, source, bundleOpts{})
	if err := os.Mkdir(referent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(referent, target); err != nil {
		t.Fatal(err)
	}
	wantExit(t, PublishBundle(source, target, ownerOpts()), 1, "real directory")
	if entries, _ := os.ReadDir(referent); len(entries) != 0 {
		t.Errorf("referent modified: %v", entries)
	}
}

// writeNonRcloneBundle writes a bundle for an sftp repository: no
// rclone_config and no rclone.conf member, optionally a repository.env.
func writeNonRcloneBundle(t *testing.T, root, repository, extra string, env *string) {
	t.Helper()
	writeConfigBundle(t, root, bundleOpts{})
	configs := filepath.Join(root, "configs")
	if err := os.Remove(filepath.Join(configs, "rclone.conf")); err != nil {
		t.Fatal(err)
	}
	if env != nil {
		writeFile(t, filepath.Join(configs, "repository.env"), *env)
	}
	writeFile(t, filepath.Join(configs, "config.yaml"), "version: 1\nhost_id: server-a\nrepository: "+repository+"\n"+extra)
}

func TestPreflightAcceptsBundlesWithoutRclone(t *testing.T) {
	root := t.TempDir()
	plain := filepath.Join(root, "sftp")
	writeNonRcloneBundle(t, plain, "sftp:backup@nas:/restic", "", nil)
	if err := PreflightBundle(plain); err != nil {
		t.Fatal(err)
	}

	env := "AWS_ACCESS_KEY_ID=key\nAWS_SECRET_ACCESS_KEY=secret\n"
	s3 := filepath.Join(root, "s3")
	writeNonRcloneBundle(t, s3, "s3:s3.example.com/bucket", "repository_env_file: /etc/homelab-backup/repository.env\n", &env)
	if err := PreflightBundle(s3); err != nil {
		t.Fatal(err)
	}

	missingEnv := filepath.Join(root, "missing-env")
	writeNonRcloneBundle(t, missingEnv, "s3:s3.example.com/bucket", "repository_env_file: /etc/homelab-backup/repository.env\n", nil)
	wantExit(t, PreflightBundle(missingEnv), 1, "bundle has none")

	badEnv := "RESTIC_PASSWORD=x\n"
	reserved := filepath.Join(root, "reserved-env")
	writeNonRcloneBundle(t, reserved, "s3:s3.example.com/bucket", "repository_env_file: /etc/homelab-backup/repository.env\n", &badEnv)
	wantExit(t, PreflightBundle(reserved), 1, "invalid repository.env")

	otherPath := filepath.Join(root, "other-env-path")
	writeNonRcloneBundle(t, otherPath, "s3:s3.example.com/bucket", "repository_env_file: /etc/homelab-backup/s3.env\n", &env)
	wantExit(t, PreflightBundle(otherPath), 1, "must name the bundled repository.env")

	rcloneRepo := filepath.Join(root, "rclone-without-config")
	writeNonRcloneBundle(t, rcloneRepo, "rclone:onedrive:restic", "", nil)
	wantExit(t, PreflightBundle(rcloneRepo), 1, "sets no rclone_config")

	missingConf := filepath.Join(root, "missing-rclone-conf")
	writeNonRcloneBundle(t, missingConf, "rclone:onedrive:restic", "rclone_config: /etc/homelab-backup/rclone/rclone.conf\n", nil)
	wantExit(t, PreflightBundle(missingConf), 1, "bundle has none")
}

func TestBundlePublicationWithoutOptionalMembers(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	env := "B2_ACCOUNT_ID=id\n"
	writeNonRcloneBundle(t, source, "b2:bucket:restic", "repository_env_file: /etc/homelab-backup/repository.env\n", &env)
	writeLiveBundle(t, target, oldValues)
	if err := PublishBundle(source, target, ownerOpts()); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(target, "repository.env")); got != env {
		t.Errorf("repository.env %q", got)
	}
	if _, err := os.Lstat(filepath.Join(target, "rclone", "rclone.conf")); !os.IsNotExist(err) {
		t.Errorf("rclone.conf from the old generation kept: %v", err)
	}
	if info, err := os.Stat(filepath.Join(target, "rclone")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("rclone dir: %v %v", info, err)
	}
}
