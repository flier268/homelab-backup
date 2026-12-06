package configops

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// run is replaced by tests; see package runner. It runs git and the
// user-side directory creation.
var run runner.Func = runner.Run

// Backup is "backupctl config export": encrypt restic-password,
// rclone.conf and config.yaml of the live configuration for a pasted SSH
// public key, and either commit the archive into the Git checkout in the
// working directory or write a timestamped archive there; with --rotate,
// re-encrypt an existing archive for a new key without reading the live
// configuration.
func Backup(args []string) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdio.Out, backupUsage)
		return nil
	}
	if !isRoot() {
		return errs.ExitMessage("ERROR: backupctl config export must be run as root; use sudo backupctl config export.")
	}
	if err := requireAge(); err != nil {
		return err
	}
	timestamp := now().Format("20060102-150405")
	if err := requireRuntimeTmpfs(runtimeDir); err != nil {
		return err
	}
	s := &session{}
	defer s.cleanup()
	var err error
	if s.work, err = privateDir("homelab-backup-configs."); err != nil {
		return err
	}

	if len(args) > 0 && args[0] == "--rotate" {
		if len(args) != 2 {
			fmt.Fprint(stdio.Err, backupUsage)
			return errs.Exit(2)
		}
		return s.rotateKey(args[1])
	}
	if len(args) > 0 {
		fmt.Fprint(stdio.Err, backupUsage)
		return errs.Exit(2)
	}

	if err := checkConfigSources(); err != nil {
		return err
	}
	if !isTerminal(stdin) {
		return die("an interactive terminal is required to choose the output and paste a public key.")
	}
	root, err := getwd()
	if err != nil {
		return errs.FromOS(err)
	}
	fmt.Fprintln(stdio.Out, "How should the encrypted recovery archive be preserved?")
	fmt.Fprintln(stdio.Out, "  1) Replace configs/homelab-backup-configs.zip.age and commit it")
	fmt.Fprintln(stdio.Out, "  2) Create a timestamped .zip.age file")
	fmt.Fprintln(stdio.Out, "  q) Cancel")
	choice, err := prompt("Choose [1/2/q]: ")
	if err != nil {
		return err
	}
	switch choice {
	case "1":
		return s.gitBackup(root, timestamp)
	case "2":
		return s.timestampedBackup(root, timestamp)
	case "q", "Q":
		fmt.Fprintln(stdio.Out, "Cancelled.")
		return nil
	}
	return die("invalid choice.")
}

// configSources returns the live file of every config member to bundle:
// the required ones always, the optional ones when they exist.
func configSources() []configMember {
	var sources []configMember
	for _, m := range configMembers {
		if m.optional && !exists(filepath.Join(configDir, m.installed)) {
			continue
		}
		sources = append(sources, m)
	}
	return sources
}

// checkConfigSources verifies that every live config file to bundle is a
// regular non-symlink file.
func checkConfigSources() error {
	for _, member := range configSources() {
		if source := filepath.Join(configDir, member.installed); !regularNoSymlink(source) {
			return die("required source is missing or is a symlink: %s", source)
		}
	}
	return nil
}

// snapshotPlainArchive acquires the live global lock only while checking and
// archiving the configuration files, so interactive prompts and Git pushes do
// not hold the global lock.
func (s *session) snapshotPlainArchive() (string, error) {
	lock, err := acquireConsistentGlobalLock()
	if err != nil {
		return "", err
	}
	defer lock.release()
	if err := checkConfigSources(); err != nil {
		return "", err
	}
	return s.createPlainArchive()
}

// acquireConsistentGlobalLock takes the global operation lock named by the
// live config.yaml, then reads the config again: if the lock path changed
// meanwhile, it releases the lock and starts over.
func acquireConsistentGlobalLock() (*lockFile, error) {
	config := filepath.Join(configDir, "config.yaml")
	for {
		selected, err := configLockPath(config)
		if err != nil {
			return nil, err
		}
		lock, err := acquireLock(selected)
		if err != nil {
			return nil, err
		}
		confirmed, err := configLockPath(config)
		if err != nil {
			lock.release()
			return nil, err
		}
		if confirmed == selected {
			return lock, nil
		}
		lock.release()
	}
}

// configLockPath is ConfigLockPath; tests replace it.
var configLockPath = ConfigLockPath

// createPlainArchive copies the three live files into the private work
// directory and packs them into a validated ZIP.
func (s *session) createPlainArchive() (string, error) {
	source := filepath.Join(s.work, "plain", "configs")
	if err := os.MkdirAll(source, 0o700); err != nil {
		return "", errs.FromOS(err)
	}
	for _, dir := range []string{filepath.Dir(source), source} {
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", errs.FromOS(err)
		}
	}
	for _, member := range configSources() {
		target := filepath.Join(source, path.Base(member.archive))
		if err := copyFile(filepath.Join(configDir, member.installed), target); err != nil {
			return "", err
		}
		if err := os.Chown(target, bundleOwner[0], bundleOwner[1]); err != nil {
			return "", errs.FromOS(err)
		}
		if err := os.Chmod(target, 0o600); err != nil {
			return "", errs.FromOS(err)
		}
	}
	archive := filepath.Join(s.work, "configs.zip")
	if err := CreateArchive(filepath.Dir(source), archive); err != nil {
		return "", err
	}
	return archive, ValidateArchive(archive)
}

// exitIf turns a non-zero status of a user-side step into a failure exit.
func exitIf(status int, err error) error {
	if err != nil {
		return err
	}
	if status != 0 {
		return errs.Exit(status)
	}
	return nil
}

func (s *session) timestampedBackup(root, timestamp string) error {
	recipient, err := readRecipient()
	if err != nil {
		return err
	}
	plain, err := s.snapshotPlainArchive()
	if err != nil {
		return err
	}
	archive := filepath.Join(root, "homelab-backup-configs-"+timestamp+".zip.age")
	if _, err := os.Lstat(archive); err == nil {
		return die("output already exists: %s", archive)
	}
	encrypted := filepath.Join(s.work, "configs.zip.age")
	if err := encryptArchive(recipient, plain, encrypted); err != nil {
		return err
	}
	owner := outputUser{name: "root"}
	if name := invokingUser(root); name != "" {
		if uid, gid, ok := userIDs(name); ok && uid != 0 {
			owner = outputUser{name, uid, gid}
		}
	}
	if err := exitIf(s.publishCiphertextForUser(encrypted, owner, archive, "create")); err != nil {
		return err
	}
	fmt.Fprintf(stdio.Out, "Created encrypted recovery archive: %s\n", archive)
	return nil
}

// rotateKey re-encrypts archive for a new key. The user-provided pathname
// is both read and replaced with that user's privileges; root only
// handles the copied ciphertext and the plaintext inside the private
// tmpfs work directory, so swapping an ancestor symlink cannot redirect a
// root write into /etc or another protected directory.
func (s *session) rotateKey(archive string) error {
	name := invokingUser(archive)
	uid, gid, ok := userIDs(name)
	if !ok || uid == 0 {
		return die("key rotation requires a non-root invoking user or archive owner.")
	}
	if _, err := lookPath("runuser"); err != nil {
		return die("runuser is required to rotate an archive without root path access.")
	}
	owner := outputUser{name, uid, gid}
	encrypted := filepath.Join(s.work, "rotation.zip.age")
	plain := filepath.Join(s.work, "rotation.zip")
	if status, err := copyArchiveAsUser(archive, owner, encrypted); err != nil {
		return err
	} else if status != 0 {
		return die("encrypted archive is not a readable regular non-symlink file for %s: %s", name, archive)
	}
	if status, err := decryptWithPastedIdentity("old SSH private key", encrypted, plain); err != nil {
		return err
	} else if status != 0 {
		return die("decryption failed; the old archive was not changed.")
	}
	if err := ValidateArchive(plain); err != nil {
		return err
	}
	recipient, err := readRecipient()
	if err != nil {
		return err
	}
	replacement := filepath.Join(s.work, "replacement.zip.age")
	if err := encryptArchive(recipient, plain, replacement); err != nil {
		return err
	}
	if status, err := s.publishCiphertextForUser(replacement, owner, archive, "replace"); err != nil {
		return err
	} else if status != 0 {
		return die("re-encryption succeeded, but publication failed; keep the matching new private key and inspect or retry the archive.")
	}
	fmt.Fprintf(stdio.Out, "Re-encrypted with the new key: %s\n", archive)
	return nil
}

// git runs git as the Git user in the checkout.
type gitRepo struct {
	root string
	user outputUser
}

func (g gitRepo) argv(args ...string) []string {
	argv := append([]string{"git", "-C", g.root}, args...)
	if g.user.uid == geteuid() {
		return argv
	}
	return append([]string{"runuser", "--user", g.user.name, "--"}, argv...)
}

// status runs git with its output shown and returns the exit status.
func (g gitRepo) status(args ...string) (int, error) {
	result, err := run(g.argv(args...), runner.Options{Quiet: true, NoCheck: true})
	return result.ReturnCode, err
}

// output runs git quietly and returns its exit status and stdout.
func (g gitRepo) output(args ...string) (int, string, error) {
	result, err := run(g.argv(args...), runner.Options{Quiet: true, NoCheck: true, Capture: true})
	return result.ReturnCode, result.Stdout, err
}

func (s *session) gitBackup(root, timestamp string) error {
	name := invokingUser(root)
	uid, gid, ok := userIDs(name)
	if !ok || uid == 0 {
		return die("Git backup requires a non-root invoking user or repository owner.")
	}
	if _, err := lookPath("runuser"); err != nil {
		return die("runuser is required to execute Git without root privileges.")
	}
	configs := filepath.Join(root, "configs")
	archive := filepath.Join(root, gitArchiveRelative)
	if info, err := os.Lstat(configs); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return die("configs must not be a symlink.")
	}
	if info, err := os.Lstat(archive); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return die("the encrypted Git archive must not be a symlink.")
	}
	repo := gitRepo{root: root, user: outputUser{name, uid, gid}}
	if code, _, err := repo.output("rev-parse", "--is-inside-work-tree"); err != nil {
		return err
	} else if code != 0 {
		return die("%s is not inside a Git repository.", root)
	}
	fmt.Fprintln(stdio.Out, "\nConfigured Git remotes:")
	_, remotes, err := repo.output("remote")
	if err != nil {
		return err
	}
	if remotes != "" {
		if _, err := repo.status("remote", "-v"); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(stdio.Out, "  (none; this commit could still be pushed after a remote is added)")
	}
	fmt.Fprintln(stdio.Out, "\nThe commit contains an age-encrypted recovery archive.")
	fmt.Fprintln(stdio.Out, "Keep the repository private and retain the matching private key separately.")
	confirmation, err := prompt("Type PRIVATE to continue with Git: ")
	if err != nil {
		return err
	}
	if confirmation != "PRIVATE" {
		fmt.Fprintln(stdio.Out, "Git operation cancelled.")
		return nil
	}
	recipient, err := readRecipient()
	if err != nil {
		return err
	}
	plain, err := s.snapshotPlainArchive()
	if err != nil {
		return err
	}
	encrypted := filepath.Join(s.work, "configs.zip.age")
	if err := encryptArchive(recipient, plain, encrypted); err != nil {
		return err
	}
	// Root reads the system secrets, but never writes into the
	// user-controlled repository: only the ciphertext is handed over.
	mkdir := []string{"install", "-d", "-m", "0755", configs}
	if uid != geteuid() {
		mkdir = append([]string{"runuser", "--user", name, "--"}, mkdir...)
	}
	if _, err := run(mkdir, runner.Options{Quiet: true}); err != nil {
		return err
	}
	if err := exitIf(s.commitGitArchive(repo, encrypted, timestamp)); err != nil {
		return err
	}
	push, err := prompt("Push the current branch to its configured remote? [y/N]: ")
	if err != nil {
		return err
	}
	if push == "y" || push == "Y" {
		return exitIf(repo.status("push"))
	}
	return nil
}

var indexEntryRE = regexp.MustCompile(`^([0-7]{6}) ([0-9a-f]{40,64}) 0\t(.*)$`)

// commitGitArchive publishes the ciphertext as configs/homelab-backup-
// configs.zip.age and commits only that path. Any failure after the
// publication restores the prior working-tree file and the exact prior
// index entry. It returns the exit status (0 on success).
func (s *session) commitGitArchive(repo gitRepo, source, timestamp string) (int, error) {
	archive := filepath.Join(repo.root, gitArchiveRelative)
	code, staged, err := repo.output("diff", "--cached", "--name-only", "-z", "--")
	if err != nil || code != 0 {
		return max(code, 1), err
	}
	var unrelated []string
	for _, path := range strings.Split(staged, "\x00") {
		if path != "" && path != gitArchiveRelative {
			unrelated = append(unrelated, path)
		}
	}
	if len(unrelated) > 0 {
		fmt.Fprintln(stdio.Err, "ERROR: refusing to include unrelated staged changes in the config backup commit:")
		for _, path := range unrelated {
			fmt.Fprintf(stdio.Err, "  - %s\n", path)
		}
		return 1, nil
	}
	code, priorIndex, err := repo.output("ls-files", "--stage", "--", gitArchiveRelative)
	if err != nil || code != 0 {
		return max(code, 1), err
	}
	priorIndex = strings.TrimRight(priorIndex, "\n")
	if priorIndex != "" {
		if m := indexEntryRE.FindStringSubmatch(priorIndex); m == nil || m[3] != gitArchiveRelative {
			fmt.Fprintln(stdio.Err, "ERROR: encrypted archive has an unsupported conflicted Git index entry")
			return 1, nil
		}
	}
	priorPresent := false
	mode := "create"
	before := filepath.Join(s.work, "git-archive.before")
	if info, err := os.Lstat(archive); err == nil {
		if !info.Mode().IsRegular() {
			fmt.Fprintln(stdio.Err, "ERROR: existing Git archive must be a real file")
			return 1, nil
		}
		priorPresent, mode = true, "replace"
		if status, err := copyArchiveAsUser(archive, repo.user, before); err != nil || status != 0 {
			return max(status, 1), err
		}
	}
	if status, err := s.publishCiphertextForUser(source, repo.user, archive, mode); err != nil || status != 0 {
		return max(status, 1), err
	}
	rollback := func() (bool, error) {
		failed := false
		var status int
		var err error
		if priorPresent {
			status, err = s.publishCiphertextForUser(before, repo.user, archive, "replace")
		} else {
			status, err = repo.user.configOps(stdio.Out, "remove-archive", archive)
		}
		if err != nil {
			return false, err
		}
		failed = status != 0
		if priorIndex != "" {
			m := indexEntryRE.FindStringSubmatch(priorIndex)
			code, err := repo.status("update-index", "--add", "--cacheinfo", m[1]+","+m[2]+","+gitArchiveRelative)
			if err != nil {
				return false, err
			}
			failed = failed || code != 0
		} else {
			code, err := repo.status("rm", "--cached", "-q", "--ignore-unmatch", "--", gitArchiveRelative)
			if err != nil {
				return false, err
			}
			failed = failed || code != 0
		}
		return !failed, nil
	}

	failure, err := repo.status("add", "-f", "--", gitArchiveRelative)
	if err != nil {
		return 0, err
	}
	if failure == 0 {
		unchanged, err := repo.status("diff", "--cached", "--quiet", "--", gitArchiveRelative)
		if err != nil {
			return 0, err
		}
		if unchanged == 0 {
			fmt.Fprintln(stdio.Out, "No encrypted configuration changes to commit.")
			ok, err := rollback()
			if err != nil {
				return 0, err
			}
			if !ok {
				fmt.Fprintln(stdio.Err, "ERROR: failed to restore the prior archive transaction state")
				return 1, nil
			}
			return 0, nil
		}
		failure, err = repo.status("commit", "--only", "-m", "Backup encrypted recovery configs "+timestamp, "--", gitArchiveRelative)
		if err != nil {
			return 0, err
		}
		if failure == 0 {
			return 0, nil
		}
	}
	if ok, err := rollback(); err != nil {
		return 0, err
	} else if !ok {
		fmt.Fprintln(stdio.Err, "ERROR: failed to restore the prior archive transaction state")
	}
	return max(failure, 1), nil
}
