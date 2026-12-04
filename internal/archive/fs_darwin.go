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

func setMode(fd int, name string, mode uint32) error {
	return unix.Fchmodat(fd, name, mode, unix.AT_SYMLINK_NOFOLLOW)
}

func readXattrs(_ *os.Root, _ string, _ *tar.Header) error { return nil }

func setXattr(_ int, _, _, _ string) error { return unix.ENOTSUP }
