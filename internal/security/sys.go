package security

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
)

// Test seams, one per Python mock.patch target (os.geteuid, os.lstat,
// os.fsync, os.link, os.replace, security._components, MOUNTINFO_PATH).
// Tests that replace them must not call t.Parallel().
var (
	geteuid    = os.Geteuid
	lstat      = rawLstat
	fsync      = unix.Fsync
	linkat     = unix.Linkat
	renameat   = unix.Renameat
	components = pathComponents
	// mountInfoPath is MOUNTINFO_PATH.
	mountInfoPath = MountInfoPath
)

// dirFlags is _DIR_FLAGS. Every descriptor this package opens also gets
// O_CLOEXEC, as Python's os.open makes descriptors non-inheritable; they
// reach children only through runner.Options.PassFDs.
const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW

// RootDirectoryUID is ROOT_DIRECTORY_UID: the owner of "/" when the package
// was loaded. A user-namespace sandbox may show host root as an unmapped
// overflow uid.
var RootDirectoryUID = rootDirectoryUID()

func rootDirectoryUID() int {
	var st unix.Stat_t
	if err := unix.Stat("/", &st); err != nil {
		// Python's import fails the same way (os.stat('/') at import).
		panic("security: cannot stat /: " + err.Error())
	}
	return int(st.Uid)
}

// The wrappers below retry EINTR, as CPython does for these calls
// (PEP 475), and return the raw unix.Errno so callers can attach the
// filename Python would report.

func openat(dirfd int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, flags|unix.O_CLOEXEC, mode)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

func fstat(fd int) (unix.Stat_t, error) {
	var st unix.Stat_t
	for {
		err := unix.Fstat(fd, &st)
		if err != unix.EINTR {
			if err != nil {
				return st, osError(err)
			}
			return st, nil
		}
	}
}

func fstatat(dirfd int, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	for {
		err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err != unix.EINTR {
			if err != nil {
				return st, osError(err, name)
			}
			return st, nil
		}
	}
}

func rawLstat(path string) (unix.Stat_t, error) {
	var st unix.Stat_t
	for {
		err := unix.Lstat(path, &st)
		if err != unix.EINTR {
			return st, err
		}
	}
}

// lstatPath is os.lstat(path): the OSError names the path.
func lstatPath(path string) (unix.Stat_t, error) {
	st, err := lstat(path)
	if err != nil {
		return st, osError(err, path)
	}
	return st, nil
}

func syncFD(fd int) error {
	for {
		err := fsync(fd)
		if err != unix.EINTR {
			return osError(err)
		}
	}
}

// closeFD closes a descriptor this package owns; negative values are
// ignored. close(2) is not retried on Linux (the descriptor is gone even on
// EINTR).
func closeFD(fd int) {
	if fd >= 0 {
		_ = unix.Close(fd)
	}
}

// osError converts a failed system call into the OSError Python raises:
// class from the errno and "[Errno N] Text: 'name'" with the names Python
// passes. Errors that already carry a class (for example from test seams)
// pass through unchanged.
func osError(err error, names ...string) error {
	if err == nil {
		return nil
	}
	var kinded errs.Kinded
	if errors.As(err, &kinded) {
		return err
	}
	var errno unix.Errno
	if errors.As(err, &errno) {
		return errs.OSErrorFor(errno, names...)
	}
	return errs.FromOS(err)
}

func isFileNotFound(err error) bool { return errs.Is(err, errs.FileNotFoundError) }

func isMode(mode uint32, kind uint32) bool { return mode&unix.S_IFMT == kind }

func sIMODE(mode uint32) uint32 { return mode & 0o7777 }
