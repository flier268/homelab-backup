package install

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// Installed paths (before root is prepended).
const (
	libRoot      = "/usr/local/lib/homelab-backup"
	releasesRoot = libRoot + "/releases"
	currentRoot  = libRoot + "/current"
	previousRoot = libRoot + "/previous"
	installLock  = libRoot + "/install.lock"
	launcherPath = "/usr/local/sbin/backupctl"
	unitRoot     = "/etc/systemd/system"
)

// Seams replaced by tests.
var (
	// run is replaced by tests; see package runner.
	run runner.Func = runner.Run
	// root is prepended to every installed path, so tests install into a
	// temporary directory.
	root = "/"
	// rootUID and rootGID own the directories and secrets install creates.
	rootUID, rootGID = 0, 0
	// selfExecutable is the file install copies into the new release:
	// the running binary, even if its path was replaced or removed since
	// it started.
	selfExecutable = "/proc/self/exe"
	getpid         = os.Getpid
)

// at returns an installed path below root.
func at(path string) string { return filepath.Join(root, path) }

// UnitNames are the systemd units install ships and uninstall removes:
// every file of systemd/ in the repository.
var UnitNames = []string{
	"homelab-backup.service",
	"homelab-backup.timer",
	"homelab-backup-maintenance.service",
	"homelab-backup-maintenance.timer",
	"homelab-backup-check.service",
	"homelab-backup-check.timer",
	"homelab-backup-status.service",
	"homelab-backup-status.timer",
	"homelab-backup-notify@.service",
}

// TimerNames are the timers uninstall disables first.
var TimerNames = []string{
	"homelab-backup.timer",
	"homelab-backup-maintenance.timer",
	"homelab-backup-check.timer",
	"homelab-backup-status.timer",
}

// ServiceNames are the services uninstall stops after the timers.
var ServiceNames = []string{
	"homelab-backup.service",
	"homelab-backup-maintenance.service",
	"homelab-backup-check.service",
	"homelab-backup-status.service",
}

var (
	helperTagRE    = regexp.MustCompile(`^homelab/volume-rsync:release\.[A-Za-z0-9]+$`)
	metadataTagRE  = regexp.MustCompile(`(^\{|,)[[:space:]]*"tag"[[:space:]]*:[[:space:]]*"([^"\\]*)"`)
	imageIDRE      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	asciiSpaceTrim = " \t\n\r\v\f"
)

// helperTagFromMetadata reads the helper image tag recorded in a
// release's volume-helper-image: the JSON object every installer wrote
// ({"tag":"...","image_id":"..."}, with or without spaces), or the bare
// tag of releases installed before image-ID pinning. It is deliberately
// lenient (internal/launcher's reader is strict JSON) because it must read
// every release any earlier installer left behind; callers validate the
// tag against helperTagRE before using it.
func helperTagFromMetadata(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	raw := strings.Trim(string(data), asciiSpaceTrim)
	if !strings.HasPrefix(raw, "{") {
		return raw, nil
	}
	m := metadataTagRE.FindStringSubmatch(raw)
	if m == nil {
		return "", fmt.Errorf("no tag in %s", path)
	}
	return m[2], nil
}

// exists is [[ -e path || -L path ]].
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// isRealDir is [[ -d path && ! -L path ]].
func isRealDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// isRegular is [[ -f path && ! -L path ]].
func isRegular(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// releases lists releases/release.* (sorted).
func releases() ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(at(releasesRoot), "release.*"))
	sort.Strings(matches)
	return matches, err
}

// lockExclusive opens path read-only and takes a non-blocking exclusive
// flock, as `exec {fd}<path; flock -n -x $fd` does. It returns the open
// file (the lock lives as long as it is open), or nil when another
// process holds a lock on it.
func lockExclusive(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := flockRetry(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if err == unix.EWOULDBLOCK {
			return nil, nil
		}
		return nil, err
	}
	return f, nil
}

func flockRetry(fd, how int) error {
	for {
		if err := unix.Flock(fd, how); err != unix.EINTR {
			return err
		}
	}
}

// takeInstallLock creates (truncating) and locks install.lock without
// waiting, as `exec 9>install.lock; flock -n 9` does. It returns nil, nil
// when another installer holds it.
func takeInstallLock() (*os.File, error) {
	f, err := os.OpenFile(at(installLock), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return nil, errs.FromOS(err)
	}
	if err := flockRetry(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if err == unix.EWOULDBLOCK {
			return nil, nil
		}
		return nil, errs.FromOS(err)
	}
	return f, nil
}

// copyPreserving is `cp -a source destination` for what install backs up
// and restores (units, the launcher, the previous link): a symlink is
// copied as a symlink, a regular file with its mode and owner.
func copyPreserving(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(target, destination)
	case info.Mode().IsRegular():
		in, err := os.Open(source)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if st, ok := info.Sys().(*unix.Stat_t); ok {
			if err := os.Lchown(destination, int(st.Uid), int(st.Gid)); err != nil && !os.IsPermission(err) {
				return err
			}
		}
		return os.Chmod(destination, info.Mode().Perm())
	}
	return fmt.Errorf("cannot back up %s: not a regular file or symbolic link", source)
}

// writeFile creates path (replacing nothing) with content and an explicit
// mode, so the umask does not matter.
func writeFile(path string, content []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// ensureDirs is `install -d -o root -g root -m MODE DIR...`: missing
// parents are created 0755, and every named directory, new or existing,
// gets the owner and mode.
func ensureDirs(mode os.FileMode, dirs ...string) error {
	for _, dir := range dirs {
		path := at(dir)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return errs.FromOS(err)
		}
		if err := os.Mkdir(path, mode); err != nil && !os.IsExist(err) {
			return errs.FromOS(err)
		}
		if err := os.Chown(path, rootUID, rootGID); err != nil {
			return errs.FromOS(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			return errs.FromOS(err)
		}
	}
	return nil
}

func warn(format string, args ...any) {
	fmt.Fprintf(stdio.Err, "WARNING: "+format+"\n", args...)
}

// fail returns an exit-1 error that prints "ERROR: ..." to stderr.
func fail(format string, args ...any) error {
	return errs.ExitMessage("ERROR: " + fmt.Sprintf(format, args...))
}

// quiet runs a command without the "+ cmd" echo line, output
// inherited, a failure is a CommandError.
func quiet(argv ...string) error {
	_, err := run(argv, runner.Options{Quiet: true})
	return err
}

// capture runs a command quietly and returns its stdout.
func capture(argv ...string) (string, error) {
	result, err := run(argv, runner.Options{Quiet: true, Capture: true})
	return result.Stdout, err
}

// succeeds runs a probe quietly (output discarded, a non-zero exit is not
// an error) and reports whether it exited 0. Only an interrupt is returned
// as an error; a probe that cannot start counts as failed.
func succeeds(argv ...string) (bool, error) {
	result, err := run(argv, runner.Options{Quiet: true, Capture: true, NoCheck: true})
	if err != nil {
		if errs.Is(err, errs.KeyboardInterrupt) {
			return false, err
		}
		return false, nil
	}
	return result.ReturnCode == 0, nil
}

// bestEffort runs a command quietly and ignores its failure
// (`cmd >/dev/null 2>&1 || true`); only an interrupt is returned.
func bestEffort(argv ...string) error {
	_, err := succeeds(argv...)
	return err
}
