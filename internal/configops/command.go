package configops

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// Seams of the config commands; tests replace them.
var (
	// isRoot reports whether the process runs as root.
	isRoot = func() bool { return os.Geteuid() == 0 }
	// runtimeDir holds the private plaintext work directories; it must be
	// on tmpfs.
	runtimeDir = "/run"
	// configDir is the live configuration the commands read and replace.
	configDir = "/etc/homelab-backup"
	// defaultLockFile is the global lock when the live config is unusable.
	defaultLockFile = "/run/homelab-backup/backupctl.lock"
	// bundleOwner owns the restored configuration (root:root).
	bundleOwner = [2]int{0, 0}
	// filesystemType is `stat -f -c %T`.
	filesystemType = statfsType
	now            = time.Now
	getwd          = os.Getwd
	// selfArgv is the command that runs this binary's hidden config-ops
	// commands in another process (as the output user).
	selfArgv = func() ([]string, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, errs.FromOS(err)
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		return []string{exe, "config-ops"}, nil
	}
	// readRecipient asks for the SSH public key to encrypt for.
	readRecipient = promptRecipient
)

const (
	gitArchiveRelative = "configs/homelab-backup-configs.zip.age"
	tmpfsMagic         = 0x01021994
)

// die returns an error that prints "ERROR: msg" on stderr and exits 1.
func die(format string, args ...any) error {
	return errs.ExitMessage("ERROR: " + fmt.Sprintf(format, args...))
}

func statfsType(path string) (string, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return "", err
	}
	if st.Type == tmpfsMagic {
		return "tmpfs", nil
	}
	return fmt.Sprintf("0x%x", st.Type), nil
}

// requireRuntimeTmpfs refuses a plaintext work directory that is not a
// real directory on tmpfs.
func requireRuntimeTmpfs(dir string) error {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return die("runtime directory is not a real directory: %s", dir)
	}
	fs, err := filesystemType(dir)
	if err != nil {
		return die("cannot inspect runtime filesystem: %s", dir)
	}
	if fs != "tmpfs" {
		return die("runtime directory must be on tmpfs, found %s: %s", fs, dir)
	}
	return nil
}

// session is one run of a config command: its private work directories,
// removed on every exit path.
type session struct {
	work    string
	publish string
}

func (s *session) cleanup() {
	if s.publish != "" {
		os.RemoveAll(s.publish)
	}
	if s.work != "" {
		os.RemoveAll(s.work)
	}
}

// privateDir creates a 0700 directory below runtimeDir.
func privateDir(prefix string) (string, error) {
	dir, err := os.MkdirTemp(runtimeDir, prefix)
	if err != nil {
		return "", errs.FromOS(err)
	}
	return dir, errs.FromOS(os.Chmod(dir, 0o700))
}

// Command runs "backupctl config ACTION ...": backup or restore. The
// working directory is the checkout the commands use: Git mode commits
// into its configs/, timestamped archives are written there, and restore
// reads its configs/homelab-backup-configs.zip.age by default.
func Command(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(stdio.Err, commandUsage)
		return errs.Exit(2)
	}
	switch args[0] {
	case "export":
		return Backup(args[1:])
	case "import":
		return Restore(args[1:])
	case "backup", "restore":
		// Names of 1.2 and earlier, removed in 1.5.
		replacement := map[string]string{"backup": "export", "restore": "import"}[args[0]]
		fmt.Fprintf(stdio.Err, "WARNING: \"backupctl config %s\" is deprecated and will be removed in 1.5; use \"backupctl config %s\"\n", args[0], replacement)
		return Command(append([]string{replacement}, args[1:]...))
	case "-h", "--help":
		fmt.Fprint(stdio.Out, commandUsage)
		return nil
	}
	fmt.Fprint(stdio.Err, commandUsage)
	return errs.Exit(2)
}

const commandUsage = `Usage:
  sudo backupctl config export                  encrypt the recovery configs (Git commit or timestamped archive)
  sudo backupctl config export --rotate ARCHIVE.zip.age
                                                re-encrypt an archive for a new key
  sudo backupctl config import [--yes] [ARCHIVE.zip.age]
                                                decrypt an archive into /etc/homelab-backup
Run in the directory that holds (or should hold) the archives: Git mode uses
its configs/homelab-backup-configs.zip.age, which restore reads by default.
`

const backupUsage = `Usage:
  sudo backupctl config export
  sudo backupctl config export --rotate ARCHIVE.zip.age
`

const restoreUsage = "Usage: sudo backupctl config import [--yes] [ARCHIVE.zip.age]\n"

// userIDs resolves a user name as `id -u`/`id -g` did.
func userIDs(name string) (uid, gid int, ok bool) {
	if name == "" {
		return 0, 0, false
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, false
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	return uid, gid, err1 == nil && err2 == nil
}

// invokingUser is ${SUDO_USER:-$(stat -c %U PATH)}.
func invokingUser(path string) string {
	if name := os.Getenv("SUDO_USER"); name != "" {
		return name
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	u, err := user.LookupId(strconv.Itoa(int(st.Uid)))
	if err != nil {
		return "UNKNOWN"
	}
	return u.Username
}

// outputUser is a non-root user that the user-path steps run as.
type outputUser struct {
	name     string
	uid, gid int
}

// asUser runs a hidden config-ops command as u: in this process when u is
// the effective user, otherwise in a new process through runuser. stdout
// receives the command's standard output. It returns the exit status.
func (u outputUser) configOps(stdout io.Writer, args ...string) (int, error) {
	if u.uid == geteuid() {
		saved := stdio.Out
		stdio.Out = stdout
		err := Main(args)
		stdio.Out = saved
		return statusOf(err)
	}
	self, err := selfArgv()
	if err != nil {
		return 0, err
	}
	argv := append([]string{"runuser", "--user", u.name, "--"}, append(self, args...)...)
	return tool(argv, nil, stdout, stdio.Err)
}

// statusOf turns an in-process config-ops result into the exit status the
// separate process would have had, printing its message.
func statusOf(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	if errs.Is(err, errs.UserInterrupt) {
		return 0, err
	}
	if exit, ok := err.(*errs.ExitError); ok {
		if exit.Message != "" {
			fmt.Fprintln(stdio.Err, exit.Message)
		}
		return exit.Code, nil
	}
	fmt.Fprintf(stdio.Err, "ERROR: %v\n", err)
	return 1, nil
}

// copyArchiveAsUser copies the user's archive at input into output (a new
// file in the private work directory) with the user's privileges, so root
// never opens the user-chosen pathname. A failed copy leaves no output.
func copyArchiveAsUser(input string, u outputUser, output string) (int, error) {
	out, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return 0, errs.FromOS(err)
	}
	status, err := u.configOps(out, "copy-archive", input, strconv.Itoa(archiveLimit))
	if cerr := out.Close(); err == nil && cerr != nil {
		err = errs.FromOS(cerr)
	}
	if err != nil || status != 0 {
		os.Remove(output)
		return status, err
	}
	return 0, errs.FromOS(os.Chmod(output, 0o600))
}

// publishCiphertextForUser installs the ciphertext source as the user's
// archive (mode create or replace). The root-only work directory also
// holds plaintext and must never be traversable by the output user, so
// only the ciphertext is copied into a separate private directory that is
// then handed to the user, who publishes it.
func (s *session) publishCiphertextForUser(source string, u outputUser, archive, mode string) (int, error) {
	dir, err := privateDir("homelab-backup-publish.")
	if err != nil {
		return 0, err
	}
	s.publish = dir
	defer func() {
		os.RemoveAll(dir)
		s.publish = ""
	}()
	file := filepath.Join(dir, "archive.zip.age")
	if err := copyFile(source, file); err != nil {
		return 0, err
	}
	for _, step := range []error{os.Chown(file, u.uid, u.gid), os.Chmod(file, 0o600), os.Chown(dir, u.uid, u.gid)} {
		if step != nil {
			return 0, errs.FromOS(step)
		}
	}
	return u.configOps(stdio.Out, "publish-archive", file, archive, mode)
}

// promptRecipient is read_recipient.
func promptRecipient() (string, error) {
	if !isTerminal(stdin) {
		return "", die("an interactive terminal is required to paste the new SSH public key.")
	}
	fmt.Fprintln(stdio.Err, "Paste the SSH public key that should decrypt this archive.")
	recipient, err := prompt("SSH public key: ")
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(recipient, "ssh-ed25519 ") && !strings.HasPrefix(recipient, "ssh-rsa ") {
		return "", die("only ssh-ed25519 and ssh-rsa public keys are supported.")
	}
	return recipient, nil
}

// lockFile is one held global operation lock.
type lockFile struct{ f *os.File }

func (l *lockFile) release() {
	if l != nil && l.f != nil {
		_ = unix.Ftruncate(int(l.f.Fd()), 0)
		_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
		l.f.Close()
		l.f = nil
	}
}

// holderDetail describes who holds the lock at path, as " (PID n since t)",
// or "" when unknown.
func holderDetail(path string) string {
	holder, err := lock.Holder(path)
	if err != nil || holder == nil {
		return ""
	}
	switch {
	case holder.PID > 0 && holder.Started != "":
		return fmt.Sprintf(" (PID %d since %s)", holder.PID, holder.Started)
	case holder.PID > 0:
		return fmt.Sprintf(" (PID %d)", holder.PID)
	case holder.Started != "":
		return fmt.Sprintf(" (since %s)", holder.Started)
	}
	return ""
}

// acquireLock validates the lock path, opens (creating 0600) and takes an
// exclusive flock on it, waiting as `flock -x` does; an interrupt ends
// the wait. It interoperates with backupctl's own global lock and writes
// the same pid/started holder line. A missing lock directory is created, as
// lock.Acquire does: /run is empty after a reboot.
func acquireLock(path string) (*lockFile, error) {
	if dir := filepath.Dir(path); !exists(dir) {
		if _, err := security.EnsureControlDirectory(dir); err != nil {
			return nil, err
		}
	}
	if err := ValidateLockPath(path); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, osErr("open", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, errs.FromOS(err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err == unix.EWOULDBLOCK {
		fmt.Fprintf(stdio.Err, "Waiting for the global lock %s%s (a backup, check or maintenance is running)...\n", path, holderDetail(path))
	}
	result := make(chan error, 1)
	go func() {
		for {
			if err := unix.Flock(fd, unix.LOCK_EX); err != unix.EINTR {
				result <- err
				return
			}
		}
	}()
	flockErr, interrupt := errs.Await(result)
	if interrupt != nil {
		// The blocked flock still uses the descriptor; it is dropped at exit.
		return nil, interrupt
	}
	if flockErr != nil {
		f.Close()
		return nil, osErr("flock", path, flockErr)
	}
	line := fmt.Sprintf("pid=%d started=%s\n", unix.Getpid(), now().Format("2006-01-02T15:04:05.000000-07:00"))
	if err := unix.Ftruncate(fd, 0); err != nil {
		f.Close()
		return nil, errs.FromOS(err)
	}
	if _, err := unix.Pwrite(fd, []byte(line), 0); err != nil {
		f.Close()
		return nil, errs.FromOS(err)
	}
	return &lockFile{f: f}, nil
}

// regularNoSymlink is [[ -f path && ! -L path ]].
func regularNoSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// sortedUnique is `sort -u` in the C locale.
func sortedUnique(values ...string) []string {
	sort.Strings(values)
	var out []string
	for _, v := range values {
		if v != "" && (len(out) == 0 || out[len(out)-1] != v) {
			out = append(out, v)
		}
	}
	return out
}

// lookPath is `command -v`.
var lookPath = exec.LookPath
