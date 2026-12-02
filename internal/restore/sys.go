package restore

import (
	"crypto/rand"
	"encoding/hex"
	"os"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/security"
)

const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// osErr wraps a failed system call so errs.Is classifies its errno.
func osErr(op, name string, err error) error {
	if err == nil {
		return nil
	}
	return &os.PathError{Op: op, Path: name, Err: err}
}

func retry(call func() error) error {
	for {
		if err := call(); err != unix.EINTR {
			return err
		}
	}
}

func openat(dirfd int, name string, flags int, mode uint32) (int, error) {
	var fd int
	err := retry(func() (err error) {
		fd, err = unix.Openat(dirfd, name, flags|unix.O_CLOEXEC, mode)
		return err
	})
	return fd, osErr("open", name, err)
}

func mkdirat(dirfd int, name string) error {
	return osErr("mkdir", name, retry(func() error { return unix.Mkdirat(dirfd, name, 0o700) }))
}

func fstatat(dirfd int, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := retry(func() error { return unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) })
	return st, osErr("stat", name, err)
}

func fstat(fd int) (unix.Stat_t, error) {
	var st unix.Stat_t
	return st, osErr("fstat", "", retry(func() error { return unix.Fstat(fd, &st) }))
}

func fsync(fd int) error {
	return osErr("fsync", "", retry(func() error { return unix.Fsync(fd) }))
}

func renameat(fromFD int, from string, toFD int, to string) error {
	return osErr("rename", from, retry(func() error { return unix.Renameat(fromFD, from, toFD, to) }))
}

func rmdirat(dirfd int, name string) error {
	return osErr("rmdir", name, retry(func() error { return unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR) }))
}

func closeFD(fd int) {
	if fd >= 0 {
		_ = unix.Close(fd)
	}
}

func identityOf(st unix.Stat_t) security.FileIdentity {
	return security.FileIdentity{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
}

func isType(st unix.Stat_t, kind uint32) bool { return st.Mode&unix.S_IFMT == kind }

// tokenHex returns n random bytes as 2n hex characters.
func tokenHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
