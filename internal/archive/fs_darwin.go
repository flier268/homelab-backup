//go:build darwin

package archive

import (
	"archive/tar"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func publishArchive(temporary, output string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, temporary, unix.AT_FDCWD, output, unix.RENAME_EXCL)
}

func makeSpecial(_ int, _ string, h *tar.Header) error {
	return fmt.Errorf("extracting tar special member type %q is unsupported on macOS", h.Typeflag)
}

func setFDTimes(fd int, mtime unix.Timespec) error {
	tv := unix.NsecToTimeval(mtime.Nano())
	return unix.Futimes(fd, []unix.Timeval{tv, tv})
}

func setFDXattr(_ int, _, _ string) error { return unix.ENOTSUP }

func setSpecialMetadata(_ int, _, _ string, h *tar.Header, _ bool, _ func(string, string, error) error) error {
	return fmt.Errorf("extracting tar special member type %q is unsupported on macOS", h.Typeflag)
}

func readXattrs(_ *os.Root, _ string, _ *tar.Header) error { return nil }

func setXattr(_ int, _, _, _ string) error { return unix.ENOTSUP }
