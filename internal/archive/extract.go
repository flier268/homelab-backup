package archive

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// geteuid is replaced by tests.
var geteuid = os.Geteuid

// Extract restores an archive into a new or empty directory.
func Extract(filename, destination string) error {
	if destination == "" {
		return errors.New("archive extract requires a destination directory")
	}
	destination = filepath.Clean(destination)
	info, err := os.Lstat(destination)
	if errors.Is(err, os.ErrNotExist) {
		return extractToNewDirectory(filename, destination)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("extraction destination %q is not a directory", destination)
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := checkExtractRoot(root, destination, info, false); err != nil {
		return err
	}
	return extractIntoRoot(filename, root)
}

func extractToNewDirectory(filename, destination string) error {
	stage, err := os.MkdirTemp(filepath.Dir(destination), ".backupctl-extract-*")
	if err != nil {
		return err
	}
	var root *os.Root
	published := false
	defer func() {
		if root != nil {
			_ = root.Close()
		}
		if !published {
			removeTree(stage)
		}
	}()
	root, err = os.OpenRoot(stage)
	if err != nil {
		return err
	}
	if err := checkExtractRoot(root, stage, nil, true); err != nil {
		return err
	}
	if err := extractIntoRoot(filename, root); err != nil {
		return err
	}
	if err := root.Close(); err != nil {
		root = nil
		return err
	}
	root = nil
	if err := publishArchive(stage, destination); err != nil {
		return err
	}
	published = true
	return nil
}

func checkExtractRoot(root *os.Root, displayPath string, expected os.FileInfo, requirePrivate bool) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	current, err := dir.Stat()
	if err != nil {
		return err
	}
	if expected != nil && !os.SameFile(expected, current) {
		return fmt.Errorf("extraction destination %q changed while opening it", displayPath)
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("extraction destination %q is not a directory", displayPath)
	}
	uid := geteuid()
	if int(st.Uid) != uid {
		return errs.NewRemediableAction(
			fmt.Sprintf("extraction destination %q is owned by uid %d, expected uid %d", displayPath, st.Uid, uid),
			"extract into a new directory or one owned by the current user that others cannot write to",
		)
	}
	if requirePrivate && st.Mode&0o077 != 0 {
		return fmt.Errorf("extraction stage %q has unexpected mode %04o", displayPath, st.Mode&0o7777)
	}
	if st.Mode&0o022 != 0 {
		cmd := []string{"chmod", "go-w", "--", displayPath}
		if uid == 0 {
			cmd = append([]string{"sudo"}, cmd...)
		}
		return errs.NewRemediableCommand(
			fmt.Sprintf("extraction destination %q is group/world writable (mode %04o)", displayPath, st.Mode&0o7777),
			cmd...,
		)
	}
	names, readErr := dir.Readdirnames(1)
	if len(names) != 0 {
		return fmt.Errorf("extraction destination %q is not empty", displayPath)
	}
	if readErr != io.EOF {
		return fmt.Errorf("read extraction destination %q: %w", displayPath, readErr)
	}
	return nil
}

func removeTree(path string) {
	if err := os.RemoveAll(path); err == nil {
		return
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0700)
		}
		return nil
	})
	_ = os.RemoveAll(path)
}

func extractIntoRoot(filename string, root *os.Root) error {
	x := extractor{
		root: root, dirs: map[string]bool{".": true}, entries: map[string]byte{},
		warnings: map[error]bool{},
	}
	if err := readArchive(filename, x.add); err != nil {
		return err
	}
	// Children need working parent permissions until extraction is finished.
	slices.SortFunc(x.dirHeaders, func(a, b tar.Header) int {
		if a.Name == b.Name {
			return 0
		}
		if a.Name == "." {
			return 1
		}
		if b.Name == "." {
			return -1
		}
		return len(b.Name) - len(a.Name)
	})
	for _, h := range x.dirHeaders {
		d, err := x.root.Open(h.Name)
		if err != nil {
			return fmt.Errorf("restore directory %q: %w", h.Name, err)
		}
		var st unix.Stat_t
		if err := unix.Fstat(int(d.Fd()), &st); err != nil {
			_ = d.Close()
			return fmt.Errorf("restore directory %q: %w", h.Name, err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			_ = d.Close()
			return fmt.Errorf("restore directory %q: not a directory", h.Name)
		}
		metaErr := x.applyFDMetadata(int(d.Fd()), h.Name, &h)
		if err := errors.Join(metaErr, d.Close()); err != nil {
			return fmt.Errorf("restore directory %q: %w", h.Name, err)
		}
	}
	return nil
}

type extractor struct {
	root       *os.Root
	dirs       map[string]bool
	entries    map[string]byte
	dirHeaders []tar.Header
	warnings   map[error]bool
}

func memberName(name string) (string, error) {
	if name == "" || path.IsAbs(name) || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("unsafe archive path %q", name)
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("unsafe archive path %q", name)
		}
	}
	return path.Clean(name), nil
}

func (x *extractor) ensureDir(name string) error {
	if x.dirs[name] {
		return nil
	}
	if err := x.ensureDir(path.Dir(name)); err != nil {
		return err
	}
	// Requiring a real directory here keeps subsequent members from using an
	// archived symlink as a parent, even if it points within the destination.
	if err := x.root.Mkdir(name, 0700); err != nil {
		return fmt.Errorf("create parent directory %q: %w", name, err)
	}
	x.dirs[name] = true
	return nil
}

func (x *extractor) add(h *tar.Header, data io.Reader) error {
	name, err := memberName(h.Name)
	if err != nil {
		return err
	}
	if _, exists := x.entries[name]; exists {
		return fmt.Errorf("duplicate archive member %q", name)
	}
	if x.dirs[name] && h.Typeflag != tar.TypeDir {
		return fmt.Errorf("archive member %q conflicts with a directory", name)
	}
	if err := x.create(name, h, data); err != nil {
		return fmt.Errorf("extract member %q: %w", name, err)
	}
	x.entries[name] = h.Typeflag
	return nil
}

func (x *extractor) create(name string, h *tar.Header, data io.Reader) error {
	if h.Typeflag == tar.TypeDir {
		if err := x.ensureDir(name); err != nil {
			return err
		}
		dir := *h
		dir.Name = name
		x.dirHeaders = append(x.dirHeaders, dir)
		return nil
	}
	if err := x.ensureDir(path.Dir(name)); err != nil {
		return err
	}
	switch h.Typeflag {
	case tar.TypeReg:
		f, err := x.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, data)
		var metaErr error
		if copyErr == nil {
			metaErr = x.applyFDMetadata(int(f.Fd()), name, h)
		}
		if err := errors.Join(copyErr, metaErr, f.Close()); err != nil {
			return err
		}
		return nil
	case tar.TypeSymlink:
		if err := x.root.Symlink(h.Linkname, name); err != nil {
			return err
		}
		return x.applySymlinkMetadata(name, h)
	case tar.TypeLink:
		target, err := memberName(h.Linkname)
		if err != nil {
			return err
		}
		if kind, exists := x.entries[target]; !exists || kind == tar.TypeDir {
			return fmt.Errorf("hard link target %q must be a previously extracted non-directory member", target)
		}
		// Metadata belongs to the inode already restored at target.
		return x.root.Link(target, name)
	case tar.TypeFifo, tar.TypeChar, tar.TypeBlock:
		parent, err := x.root.Open(path.Dir(name))
		if err != nil {
			return err
		}
		defer parent.Close()
		if err := makeSpecial(int(parent.Fd()), path.Base(name), h); err != nil {
			return err
		}
		return setSpecialMetadata(int(parent.Fd()), path.Base(name), name, h, geteuid() == 0, x.handleXattrError)
	default:
		return fmt.Errorf("unsupported tar member type %q", h.Typeflag)
	}
}

const xattrPrefix = "SCHILY.xattr."

func (x *extractor) handleXattrError(attr, name string, err error) error {
	// EACCES and EINVAL come from attributes the target host's
	// security module rejects, such as another distro's SELinux
	// labels; the data itself is still restored.
	switch {
	case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EPERM),
		errors.Is(err, unix.EACCES), errors.Is(err, unix.EINVAL):
		if !x.warnings[err] {
			fmt.Fprintf(stdio.Err, "WARNING: some extended attributes could not be restored (%q on %q): %v\n", attr, name, err)
			x.warnings[err] = true
		}
		return nil
	default:
		return fmt.Errorf("restore extended attribute %q: %w", attr, err)
	}
}

func (x *extractor) applyFDMetadata(fd int, name string, h *tar.Header) error {
	if geteuid() == 0 {
		if uint64(h.Uid) >= 1<<32-1 || uint64(h.Gid) >= 1<<32-1 {
			return fmt.Errorf("invalid numeric owner %d/%d", h.Uid, h.Gid)
		}
		if err := unix.Fchown(fd, h.Uid, h.Gid); err != nil {
			return err
		}
	}
	mtime, err := unix.TimeToTimespec(h.ModTime)
	if err != nil {
		return err
	}
	if err := setFDTimes(fd, mtime); err != nil {
		return fmt.Errorf("restore modification time: %w", err)
	}
	// Use the PAX records for empty values and restore them while the
	// temporary mode still allows writes to otherwise read-only members.
	for key, value := range h.PAXRecords {
		attr, ok := strings.CutPrefix(key, xattrPrefix)
		if !ok {
			continue
		}
		if err := setFDXattr(fd, attr, value); err != nil {
			if err := x.handleXattrError(attr, name, err); err != nil {
				return err
			}
		}
	}
	if err := unix.Fchmod(fd, uint32(h.Mode&07777)); err != nil {
		return fmt.Errorf("restore mode: %w", err)
	}
	return nil
}

func (x *extractor) applySymlinkMetadata(name string, h *tar.Header) error {
	if geteuid() == 0 {
		if uint64(h.Uid) >= 1<<32-1 || uint64(h.Gid) >= 1<<32-1 {
			return fmt.Errorf("invalid numeric owner %d/%d", h.Uid, h.Gid)
		}
		if err := x.root.Lchown(name, h.Uid, h.Gid); err != nil {
			return err
		}
	}
	parent, err := x.root.Open(path.Dir(name))
	if err != nil {
		return err
	}
	defer parent.Close()
	fd, base := int(parent.Fd()), path.Base(name)
	mtime, err := unix.TimeToTimespec(h.ModTime)
	if err != nil {
		return err
	}
	if err := unix.UtimesNanoAt(fd, base, []unix.Timespec{mtime, mtime}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("restore modification time: %w", err)
	}
	for key, value := range h.PAXRecords {
		attr, ok := strings.CutPrefix(key, xattrPrefix)
		if !ok {
			continue
		}
		if err := setXattr(fd, base, attr, value); err != nil {
			if err := x.handleXattrError(attr, name, err); err != nil {
				return err
			}
		}
	}
	return nil
}
