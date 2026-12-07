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

func setFDTimes(fd int, mtime unix.Timespec) error {
	return unix.UtimesNano(fmt.Sprintf("/proc/self/fd/%d", fd), []unix.Timespec{mtime, mtime})
}

func setFDXattr(fd int, attr, value string) error {
	return unix.Fsetxattr(fd, attr, []byte(value), 0)
}

func expectedSpecialKind(typeflag byte) uint32 {
	switch typeflag {
	case tar.TypeFifo:
		return unix.S_IFIFO
	case tar.TypeChar:
		return unix.S_IFCHR
	case tar.TypeBlock:
		return unix.S_IFBLK
	default:
		return 0
	}
}

func setSpecialMetadata(parentFD int, base, name string, h *tar.Header, chown bool, onXattrErr func(attr, name string, err error) error) error {
	// O_PATH pins the inode without opening a device or blocking on a FIFO.
	file, err := unix.Openat(parentFD, base, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(file)
	var info unix.Stat_t
	if err := unix.Fstat(file, &info); err != nil {
		return err
	}
	if want := expectedSpecialKind(h.Typeflag); want == 0 || info.Mode&unix.S_IFMT != want {
		return fmt.Errorf("special member %q changed before metadata was restored", name)
	}
	if chown {
		if uint64(h.Uid) >= 1<<32-1 || uint64(h.Gid) >= 1<<32-1 {
			return fmt.Errorf("invalid numeric owner %d/%d", h.Uid, h.Gid)
		}
		if err := unix.Fchownat(file, "", h.Uid, h.Gid, unix.AT_EMPTY_PATH); err != nil {
			return err
		}
	}
	mtime, err := unix.TimeToTimespec(h.ModTime)
	if err != nil {
		return err
	}
	fdPath := fmt.Sprintf("/proc/self/fd/%d", file)
	if err := unix.UtimesNano(fdPath, []unix.Timespec{mtime, mtime}); err != nil {
		return fmt.Errorf("restore modification time: %w", err)
	}
	for key, value := range h.PAXRecords {
		attr, ok := strings.CutPrefix(key, xattrPrefix)
		if !ok {
			continue
		}
		if err := unix.Setxattr(fdPath, attr, []byte(value), 0); err != nil {
			if err := onXattrErr(attr, name, err); err != nil {
				return err
			}
		}
	}
	if err := unix.Chmod(fdPath, uint32(h.Mode&07777)); err != nil {
		return fmt.Errorf("restore mode: %w", err)
	}
	return nil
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
