package security

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
)

// Descriptors returned here are plain ints owned by the caller, who closes
// them with unix.Close (Python returns raw os.open fds).

// missingFunc is _walk_directories' missing(parent_fd, name, relative): it
// creates and returns a descriptor for an absent component, or returns
// ok false to stop the walk.
type missingFunc func(parentFD int, name, relative string) (fd int, ok bool, err error)

// walkDirectories ports security._walk_directories: open
// /parts[0]/.../parts[-1] one component at a time with
// O_DIRECTORY|O_NOFOLLOW relative to the previous descriptor, so no
// component may be a symlink. visit sees every opened component. ok is
// false when missing stopped the walk.
func walkDirectories(parts []string, missing missingFunc, visit func(relative string, fd int) error) (fd int, ok bool, err error) {
	currentFD, err := openat(unix.AT_FDCWD, "/", dirFlags, 0)
	if err != nil {
		return -1, false, pathError("open", "/", err)
	}
	defer func() { closeFD(currentFD) }()
	for index, component := range parts {
		relative := strings.Join(parts[:index+1], "/")
		nextFD, err := openat(currentFD, component, dirFlags, 0)
		switch {
		case err == unix.ENOENT && missing != nil:
			var created bool
			if nextFD, created, err = missing(currentFD, component, relative); err != nil || !created {
				return -1, false, err
			}
		case err == unix.ELOOP || err == unix.ENOTDIR:
			return -1, false, errs.Value("data path component is not a real directory: /%s", relative)
		case err != nil:
			return -1, false, pathError("open", "/"+relative, err)
		}
		closeFD(currentFD)
		currentFD = nextFD
		if visit != nil {
			if err := visit(relative, currentFD); err != nil {
				return -1, false, err
			}
		}
	}
	result := currentFD
	currentFD = -1
	return result, true, nil
}

// AncestorMetadata is one recorded ancestor of a payload path: Python's
// {'path', 'uid', 'gid', 'mode'} dict. Path is relative to "/".
type AncestorMetadata struct {
	Path string
	UID  int
	GID  int
	Mode int
}

// dataPath is the lexically absolute payload path split into its parent's
// components (path.parts[1:-1]) and its name; "/" is refused.
func dataPath(path string) ([]string, string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return nil, "", err
	}
	if p.equal(pyPath{root: "/"}) {
		return nil, "", errs.Value("data path must not be the filesystem root: /")
	}
	return p.parent().parts, p.name(), nil
}

// OpenDataPath ports security.open_data_path: open an absolute payload
// without following a symlink in any component. Directories are opened
// O_DIRECTORY, regular files O_RDONLY, a symlink leaf O_PATH; other types
// are refused. It returns the descriptor and its fstat.
func OpenDataPath(path string) (int, unix.Stat_t, error) {
	fd, st, _, err := openDataPath(path, false)
	return fd, st, err
}

// OpenDataPathWithParentMetadata ports
// security.open_data_path_with_parent_metadata: OpenDataPath plus owner and
// mode of every pinned ancestor below "/", outermost first.
func OpenDataPathWithParentMetadata(path string) (int, unix.Stat_t, []AncestorMetadata, error) {
	return openDataPath(path, true)
}

func openDataPath(path string, captureParents bool) (int, unix.Stat_t, []AncestorMetadata, error) {
	var none unix.Stat_t
	parts, name, err := dataPath(path)
	if err != nil {
		return -1, none, nil, err
	}
	ancestors := []AncestorMetadata{}
	var visit func(string, int) error
	if captureParents {
		visit = func(relative string, fd int) error {
			st, err := fstat(fd)
			ancestors = append(ancestors, AncestorMetadata{
				Path: relative, UID: int(st.Uid), GID: int(st.Gid), Mode: int(st.Mode & 0o7777),
			})
			return err
		}
	}
	parentFD, _, err := walkDirectories(parts, nil, visit)
	if err != nil {
		return -1, none, nil, err
	}
	defer closeFD(parentFD)
	listed, err := fstatat(parentFD, name)
	if err != nil {
		return -1, none, nil, err
	}
	var flags int
	switch listed.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		flags = dirFlags
	case unix.S_IFREG:
		flags = unix.O_RDONLY | unix.O_NOFOLLOW
	case unix.S_IFLNK:
		flags = unix.O_PATH | unix.O_NOFOLLOW
	default:
		return -1, none, nil, errs.Value("unsupported payload object: %s", path)
	}
	fd, err := openat(parentFD, name, flags, 0)
	if err != nil {
		return -1, none, nil, pathError("open", path, err)
	}
	opened, err := fstat(fd)
	if err == nil && opened.Mode&unix.S_IFMT != listed.Mode&unix.S_IFMT {
		err = errs.Runtime("data path changed while being opened: %s", path)
	}
	if err != nil {
		closeFD(fd)
		return -1, none, nil, err
	}
	return fd, opened, ancestors, nil
}

// ValidateDataPath ports security.validate_data_path and returns the
// lexically absolute path.
func ValidateDataPath(path string) (string, error) {
	fd, _, err := OpenDataPath(path)
	if err != nil {
		return "", err
	}
	closeFD(fd)
	return LexicalAbsolute(path)
}

// ObjectMetadataState is data_object_metadata_state's tuple (st_dev,
// st_ino, S_IFMT, st_uid, st_gid, S_IMODE, st_size, st_mtime_ns,
// st_ctime_ns). It is comparable with ==.
type ObjectMetadataState struct {
	Dev, Ino         uint64
	Type, UID, GID   uint32
	Mode             uint32
	Size             int64
	MtimeNs, CtimeNs int64
}

// DataObjectMetadataState ports security.data_object_metadata_state.
func DataObjectMetadataState(fd int) (ObjectMetadataState, error) {
	st, err := fstat(fd)
	return ObjectMetadataState{
		Dev: uint64(st.Dev), Ino: uint64(st.Ino), Type: st.Mode & unix.S_IFMT,
		UID: st.Uid, GID: st.Gid, Mode: st.Mode & 0o7777, Size: st.Size,
		MtimeNs: st.Mtim.Nano(), CtimeNs: st.Ctim.Nano(),
	}, err
}

// ObjectState is data_object_state's recursive state: the object's own
// metadata and, for a directory, its children sorted by name. Compare
// states with Equal.
type ObjectState struct {
	Metadata ObjectMetadataState
	Children []ObjectChild
}

// ObjectChild is one (name, state) entry of ObjectState.Children.
type ObjectChild struct {
	Name  string
	State ObjectState
}

// Equal reports whether two states are the same (nil and empty Children
// are equal).
func (s ObjectState) Equal(other ObjectState) bool {
	return s.Metadata == other.Metadata && slices.EqualFunc(s.Children, other.Children, func(a, b ObjectChild) bool {
		return a.Name == b.Name && a.State.Equal(b.State)
	})
}

// DataObjectState ports security.data_object_state. A child that changes
// between type (directory or not) and open is a RuntimeError.
func DataObjectState(fd int) (ObjectState, error) {
	own, err := DataObjectMetadataState(fd)
	if err != nil || own.Type != unix.S_IFDIR {
		return ObjectState{Metadata: own}, err
	}
	names, err := listDir(fd)
	if err != nil {
		return ObjectState{}, err
	}
	slices.Sort(names)
	state := ObjectState{Metadata: own}
	for _, name := range names {
		listed, err := fstatat(fd, name)
		if errs.Is(err, errs.FileNotFoundError) {
			// os.DirEntry.is_dir() is False for a vanished entry; the open
			// below then fails.
			listed, err = unix.Stat_t{}, nil
		}
		if err != nil {
			return ObjectState{}, err
		}
		isDir := isMode(listed.Mode, unix.S_IFDIR)
		flags := unix.O_PATH | unix.O_NOFOLLOW
		if isDir {
			flags = dirFlags
		}
		childFD, err := openat(fd, name, flags, 0)
		if err != nil {
			return ObjectState{}, pathError("open", name, err)
		}
		child, err := DataObjectMetadataState(childFD)
		if err == nil && (child.Type == unix.S_IFDIR) != isDir {
			err = errs.Runtime("data object changed while capturing state")
		}
		var childState ObjectState
		if err == nil {
			childState, err = DataObjectState(childFD)
		}
		closeFD(childFD)
		if err != nil {
			return ObjectState{}, err
		}
		state.Children = append(state.Children, ObjectChild{Name: name, State: childState})
	}
	return state, nil
}

// listDir lists the entries of an open directory (without "." and "..")
// through a duplicate descriptor and rewinds the shared offset afterwards,
// as Python's os.scandir(fd) does. fd stays open.
func listDir(fd int) ([]string, error) {
	dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, pathError("dup", "", err)
	}
	defer closeFD(dup)
	defer unix.Seek(dup, 0, 0)
	var names []string
	buf := make([]byte, 32*1024)
	for {
		var n int
		if err := retry(func() (err error) { n, err = unix.Getdents(dup, buf); return err }); err != nil {
			return nil, pathError("getdents", "", err)
		}
		if n <= 0 {
			return names, nil
		}
		_, _, names = unix.ParseDirent(buf[:n], -1, names)
	}
}

// ValidateDataParent ports security.validate_data_parent: every existing
// ancestor of path must be reachable without following a symlink; with
// allowMissing a missing ancestor ends the check successfully.
func ValidateDataParent(path string, allowMissing bool) error {
	parts, _, err := dataPath(path)
	if err != nil {
		return err
	}
	var missing missingFunc
	if allowMissing {
		missing = func(int, string, string) (int, bool, error) { return -1, false, nil }
	}
	fd, _, err := walkDirectories(parts, missing, nil)
	closeFD(fd)
	return err
}

// FileIdentity is (st_dev, st_ino).
type FileIdentity struct{ Dev, Ino uint64 }

func identityOf(st unix.Stat_t) FileIdentity {
	return FileIdentity{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
}

// OpenDataParentOptions are open_data_parent's keyword arguments.
type OpenDataParentOptions struct {
	// CreateMetadata is the recorded ancestor chain used to recreate
	// missing ancestors. A missing ancestor without a matching record is a
	// RuntimeError ("snapshot lacks metadata").
	CreateMetadata []AncestorMetadata
	// OnCreate is called with the absolute path and identity of every
	// recreated ancestor after it was made durable. An error aborts the
	// walk; the directory stays created.
	OnCreate func(path string, identity FileIdentity) error
}

// OpenDataParent ports security.open_data_parent: pin the parent of a
// payload path, recreating missing ancestors from the recorded metadata
// (fchown and fchmod on the new descriptor, then fsync of it and of its
// parent). It returns the parent descriptor, owned by the caller, and the
// leaf name.
func OpenDataParent(path string, opts OpenDataParentOptions) (int, string, error) {
	parts, name, err := dataPath(path)
	if err != nil {
		return -1, "", err
	}
	create := func(parentFD int, component, relative string) (int, bool, error) {
		record, ok := expectedRecord(opts.CreateMetadata, relative)
		if !ok {
			return -1, false, errs.Runtime("snapshot lacks metadata for missing data ancestor: /%s", relative)
		}
		if err := retry(func() error { return unix.Mkdirat(parentFD, component, 0o700) }); err != nil {
			return -1, false, pathError("mkdir", "/"+relative, err)
		}
		fd, err := openat(parentFD, component, dirFlags, 0)
		if err != nil {
			return -1, false, pathError("open", "/"+relative, err)
		}
		if err := finishAncestor(fd, parentFD, record, "/"+relative, opts.OnCreate); err != nil {
			closeFD(fd)
			return -1, false, err
		}
		return fd, true, nil
	}
	fd, _, err := walkDirectories(parts, create, nil)
	if err != nil {
		return -1, "", err
	}
	return fd, name, nil
}

// expectedRecord returns the record whose path is the longest suffix of
// relative: recorded paths may be relative to a different root.
func expectedRecord(records []AncestorMetadata, relative string) (AncestorMetadata, bool) {
	relativeParts := strings.Split(relative, "/")
	var best AncestorMetadata
	bestLen := 0
	for _, item := range records {
		itemParts := parsePath(item.Path)
		n := itemParts.depth()
		// Python compares relative_parts[-n:]; n == 0 or n > len compares
		// the whole relative path.
		suffix := relativeParts
		if n > 0 && n <= len(relativeParts) {
			suffix = relativeParts[len(relativeParts)-n:]
		}
		if itemParts.root == "" && slices.Equal(suffix, itemParts.parts) && n > bestLen {
			best, bestLen = item, n
		}
	}
	return best, bestLen > 0
}

func finishAncestor(fd, parentFD int, record AncestorMetadata, path string, onCreate func(string, FileIdentity) error) error {
	if err := retry(func() error { return unix.Fchown(fd, record.UID, record.GID) }); err != nil {
		return pathError("fchown", path, err)
	}
	if err := retry(func() error { return unix.Fchmod(fd, uint32(record.Mode)) }); err != nil {
		return pathError("fchmod", path, err)
	}
	if err := syncFD(fd); err != nil {
		return err
	}
	if err := syncFD(parentFD); err != nil {
		return err
	}
	if onCreate == nil {
		return nil
	}
	st, err := fstat(fd)
	if err != nil {
		return err
	}
	return onCreate(path, identityOf(st))
}

// RemoveDataEntry ports security.remove_data_entry: remove one entry
// (recursively, refusing to descend into another device) relative to a
// pinned parent, then fsync the parent. A missing entry is not an error.
func RemoveDataEntry(parentFD int, name string) error {
	st, err := fstat(parentFD)
	if err == nil {
		err = removeEntryAt(parentFD, name, uint64(st.Dev))
	}
	if err != nil && !errs.Is(err, errs.FileNotFoundError) {
		return err
	}
	return syncFD(parentFD)
}

// removeEntryAt ports security._remove_entry_at.
func removeEntryAt(parentFD int, name string, device uint64) error {
	st, err := fstatat(parentFD, name)
	if err != nil {
		return err
	}
	if !isMode(st.Mode, unix.S_IFDIR) {
		return unlinkat(parentFD, name, 0)
	}
	if uint64(st.Dev) != device {
		return errs.Value("refusing to remove cross-device directory: %s", name)
	}
	childFD, err := openat(parentFD, name, dirFlags, 0)
	if err != nil {
		return pathError("open", name, err)
	}
	names, err := listDir(childFD)
	for _, entry := range names {
		if err = removeEntryAt(childFD, entry, device); err != nil {
			break
		}
	}
	closeFD(childFD)
	if err != nil {
		return err
	}
	return unlinkat(parentFD, name, unix.AT_REMOVEDIR)
}

// ValidateSourceTree ports security.validate_source_tree: refuse mounts
// nested below displayPath and, for a directory on Btrfs when running as
// root, nested subvolumes below the pinned fd (rsync does not cross
// filesystems and a Btrfs snapshot is not recursive). filesystemType ""
// is Python's None. The btrfs call is not echoed, as Python calls
// subprocess.run directly.
func ValidateSourceTree(fd int, displayPath, filesystemType string) error {
	if err := ValidateDataMountBoundary(displayPath); err != nil {
		return err
	}
	st, err := fstat(fd)
	if err != nil || !isMode(st.Mode, unix.S_IFDIR) || filesystemType != "btrfs" || geteuid() != 0 {
		return err
	}
	result, err := run(
		[]string{"btrfs", "subvolume", "list", "-o", fmt.Sprintf("/proc/self/fd/%d", fd)},
		runner.Options{Quiet: true, Capture: true, NoCheck: true, PassFDs: []int{fd}},
	)
	switch {
	case err != nil:
		return err
	case result.ReturnCode != 0:
		return errs.Runtime("cannot inspect Btrfs subvolumes below %s", displayPath)
	case strings.TrimSpace(result.Stdout) != "":
		return errs.Value("nested Btrfs subvolume is not supported: %s; "+
			"declare each nested subvolume as a separate source", displayPath)
	}
	return nil
}
