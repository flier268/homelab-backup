package security

import (
	"os"

	"golang.org/x/sys/unix"
)

// Test seams, one per Python mock.patch target. Tests that replace them must
// not call t.Parallel().
var (
	geteuid       = os.Geteuid
	lstat         = rawLstat
	fsync         = unix.Fsync
	linkat        = unix.Linkat
	renameat      = unix.Renameat
	components    = pathComponents
	mountInfoPath = "/proc/self/mountinfo"
	// rootDirectoryUID is ROOT_DIRECTORY_UID: the owner of "/" at start-up.
	// A user-namespace sandbox may show host root as an overflow uid.
	rootDirectoryUID = statUID("/")
)

// dirFlags is _DIR_FLAGS. openat adds O_CLOEXEC to every open, as Python's
// os.open does; descriptors reach children only through
// runner.Options.PassFDs.
const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW

func statUID(path string) int {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		panic("security: cannot stat " + path + ": " + err.Error())
	}
	return int(st.Uid)
}

// retry repeats a call interrupted by a signal, as CPython does (PEP 475).
func retry(call func() error) error {
	for {
		if err := call(); err != unix.EINTR {
			return err
		}
	}
}

// pathError wraps a failed call on name. errs.Is classifies the errno
// (ENOENT is FileNotFoundError, EEXIST FileExistsError, ...).
func pathError(op, name string, err error) error {
	if err == nil {
		return nil
	}
	return &os.PathError{Op: op, Path: name, Err: err}
}

func openat(dirfd int, name string, flags int, mode uint32) (int, error) {
	var fd int
	err := retry(func() (err error) {
		fd, err = unix.Openat(dirfd, name, flags|unix.O_CLOEXEC, mode)
		return err
	})
	return fd, err
}

func fstat(fd int) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := os.NewSyscallError("fstat", retry(func() error { return unix.Fstat(fd, &st) }))
	return st, err
}

// fstatat is os.stat(name, dir_fd=dirfd, follow_symlinks=False).
func fstatat(dirfd int, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := pathError("fstatat", name, retry(func() error {
		return unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	}))
	return st, err
}

func rawLstat(path string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := retry(func() error { return unix.Lstat(path, &st) })
	return st, err
}

func lstatPath(path string) (unix.Stat_t, error) {
	st, err := lstat(path)
	return st, pathError("lstat", path, err)
}

func syncFD(fd int) error {
	return os.NewSyscallError("fsync", retry(func() error { return fsync(fd) }))
}

func unlinkat(dirfd int, name string, flags int) error {
	return pathError("unlinkat", name, retry(func() error { return unix.Unlinkat(dirfd, name, flags) }))
}

// closeFD closes a descriptor this package owns; negative values are
// ignored. close(2) is not retried on Linux.
func closeFD(fd int) {
	if fd >= 0 {
		_ = unix.Close(fd)
	}
}

func isMode(mode, kind uint32) bool { return mode&unix.S_IFMT == kind }

func groupOrWorldWritable(mode uint32) bool { return mode&(unix.S_IWGRP|unix.S_IWOTH) != 0 }

// rootOrSelf reports whether uid is root or, when not running as root
// (tests), the effective uid.
func rootOrSelf(uid uint32) bool {
	euid := geteuid()
	return uid == 0 || (euid != 0 && int(uid) == euid)
}
