//go:build linux

package archive

import (
	"archive/tar"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func publishArchive(temporary, output string) error {
	return unix.Renameat2(unix.AT_FDCWD, temporary, unix.AT_FDCWD, output, unix.RENAME_NOREPLACE)
}

func makeSpecial(fd int, name string, h *tar.Header) error {
	switch h.Typeflag {
	case tar.TypeFifo:
		return unix.Mkfifoat(fd, name, 0600)
	case tar.TypeChar, tar.TypeBlock:
		if uint64(h.Devmajor) > 0xfff || uint64(h.Devminor) > 0xfffff {
			return fmt.Errorf("invalid Linux device number %d,%d", h.Devmajor, h.Devminor)
		}
		mode := uint32(unix.S_IFCHR)
		if h.Typeflag == tar.TypeBlock {
			mode = unix.S_IFBLK
		}
		return unix.Mknodat(fd, name, mode|0600, int(unix.Mkdev(uint32(h.Devmajor), uint32(h.Devminor))))
	}
	return fmt.Errorf("unsupported special member type %q", h.Typeflag)
}

func setMode(fd int, name string, mode uint32) error {
	// O_PATH pins the inode without opening a device or blocking on a FIFO.
	file, err := unix.Openat(fd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(file)
	var info unix.Stat_t
	if err := unix.Fstat(file, &info); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT == unix.S_IFLNK {
		return unix.ELOOP
	}
	return unix.Chmod(fmt.Sprintf("/proc/self/fd/%d", file), mode)
}

// Linux lacks fd-relative l*xattr calls. Resolve only the parent through the
// pinned descriptor so these operations never dereference the member itself.
func fdChild(fd int, base string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", fd, base)
}

func readXattrs(parent *os.Root, base string, h *tar.Header) error {
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	name := fdChild(int(dir.Fd()), base)
	names, err := readXattrBytes(func(buf []byte) (int, error) { return unix.Llistxattr(name, buf) })
	if errors.Is(err, unix.ENOTSUP) {
		return nil // This filesystem has no attributes to save.
	}
	if err != nil {
		return fmt.Errorf("list extended attributes: %w", err)
	}
	for attr := range strings.SplitSeq(string(names), "\x00") {
		if attr == "" {
			continue
		}
		value, err := readXattrBytes(func(buf []byte) (int, error) { return unix.Lgetxattr(name, attr, buf) })
		if err != nil {
			return fmt.Errorf("read extended attribute %q: %w", attr, err)
		}
		if h.PAXRecords == nil {
			h.PAXRecords = map[string]string{}
		}
		h.PAXRecords[xattrPrefix+attr] = string(value)
	}
	return nil
}

func readXattrBytes(read func([]byte) (int, error)) ([]byte, error) {
	size, err := read(nil)
	if err != nil {
		return nil, err
	}
	// A nonempty buffer makes a growing empty value report ERANGE.
	buf := make([]byte, max(size, 1))
	n, err := read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func setXattr(fd int, base, attr, value string) error {
	return unix.Lsetxattr(fdChild(fd, base), attr, []byte(value), 0)
}
