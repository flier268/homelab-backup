package security

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
)

// Descriptors returned by this file are plain ints owned by the caller,
// who must close them with unix.Close (Python returns raw os.open fds).
// They are close-on-exec; pass them to children through
// runner.Options.PassFDs.

// missingFunc is _walk_directories' missing(parent_fd, name, relative): it
// may create and return a descriptor for an absent component (ok true), or
// stop the walk (ok false).
type missingFunc func(parentFD int, name string, relative pyPath) (fd int, ok bool, err error)

// visitFunc is _walk_directories' visit(relative, fd).
type visitFunc func(relative pyPath, fd int) error

// walkDirectories ports security._walk_directories: open
// /parts[0]/.../parts[-1] one component at a time with
// O_DIRECTORY|O_NOFOLLOW relative to the previous descriptor. ok is false
// when missing stopped the walk.
func walkDirectories(parts []string, missing missingFunc, visit visitFunc) (fd int, ok bool, err error) {
	currentFD, err := openat(unix.AT_FDCWD, "/", dirFlags, 0)
	if err != nil {
		return -1, false, osError(err, "/")
	}
	defer func() { closeFD(currentFD) }()
	for index, component := range parts {
		relative := pyPath{parts: parts[: index+1 : index+1]}
		nextFD, err := openat(currentFD, component, dirFlags, 0)
		if err != nil {
			switch err {
			case unix.ENOENT:
				if missing == nil {
					return -1, false, osError(err, component)
				}
				var created bool
				nextFD, created, err = missing(currentFD, component, relative)
				if err != nil {
					return -1, false, err
				}
				if !created {
					return -1, false, nil
				}
			case unix.ELOOP, unix.ENOTDIR:
				return -1, false, errs.Value("data path component is not a real directory: /%s", relative)
			default:
				return -1, false, osError(err, component)
			}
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

// AncestorMetadata is one entry of the ancestor chain recorded by
// OpenDataPathWithParentMetadata and consumed by OpenDataParent: Python's
// {'path', 'uid', 'gid', 'mode'} dict. Path is relative to "/" ("srv/data").
type AncestorMetadata struct {
	Path string
	UID  int
	GID  int
	Mode int
}

// dataPathParts splits a lexically absolute data path into the components
// of its parent (path.parts[1:-1]) and its name.
func dataPathParts(p pyPath) ([]string, string) {
	if len(p.parts) == 0 {
		return nil, ""
	}
	return p.parts[: len(p.parts)-1 : len(p.parts)-1], p.name()
}

var filesystemRoot = pyPath{root: "/"}

func openDataPath(path string, captureParentMetadata bool) (int, unix.Stat_t, []AncestorMetadata, error) {
	var none unix.Stat_t
	p, err := lexicalAbsolute(path)
	if err != nil {
		return -1, none, nil, err
	}
	if p.equal(filesystemRoot) {
		return -1, none, nil, errs.Value("data path must not be the filesystem root: /")
	}
	ancestors := []AncestorMetadata{}
	var visit visitFunc
	if captureParentMetadata {
		visit = func(relative pyPath, fd int) error {
			opened, err := fstat(fd)
			if err != nil {
				return err
			}
			ancestors = append(ancestors, AncestorMetadata{
				Path: relative.String(),
				UID:  int(opened.Uid),
				GID:  int(opened.Gid),
				Mode: int(sIMODE(opened.Mode)),
			})
			return nil
		}
	}
	parentParts, name := dataPathParts(p)
	parentFD, _, err := walkDirectories(parentParts, nil, visit)
	if err != nil {
		return -1, none, nil, err
	}
	metadata, err := fstatat(parentFD, name)
	if err != nil {
		closeFD(parentFD)
		return -1, none, nil, err
	}
	var flags int
	switch metadata.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		flags = dirFlags
	case unix.S_IFREG:
		flags = unix.O_RDONLY | unix.O_NOFOLLOW
	case unix.S_IFLNK:
		flags = unix.O_PATH | unix.O_NOFOLLOW
	default:
		closeFD(parentFD)
		return -1, none, nil, errs.Value("unsupported payload object: %s", p)
	}
	fd, err := openat(parentFD, name, flags, 0)
	closeFD(parentFD)
	if err != nil {
		return -1, none, nil, osError(err, name)
	}
	opened, err := fstat(fd)
	if err != nil {
		closeFD(fd)
		return -1, none, nil, err
	}
	if opened.Mode&unix.S_IFMT != metadata.Mode&unix.S_IFMT {
		closeFD(fd)
		return -1, none, nil, errs.Runtime("data path changed while being opened: %s", p)
	}
	return fd, opened, ancestors, nil
}

// OpenDataPath ports security.open_data_path: open an absolute payload
// path without following a symlink in any component (the leaf may itself be
// a symlink, opened with O_PATH). It returns the descriptor and its fstat.
func OpenDataPath(path string) (int, unix.Stat_t, error) {
	fd, metadata, _, err := openDataPath(path, false)
	return fd, metadata, err
}

// OpenDataPathWithParentMetadata ports
// security.open_data_path_with_parent_metadata: OpenDataPath plus the
// owner and mode of every pinned ancestor below "/", outermost first.
func OpenDataPathWithParentMetadata(path string) (int, unix.Stat_t, []AncestorMetadata, error) {
	return openDataPath(path, true)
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

// ObjectMetadataState is the tuple data_object_metadata_state returns:
// (st_dev, st_ino, S_IFMT, st_uid, st_gid, S_IMODE, st_size, st_mtime_ns,
// st_ctime_ns). It is comparable with ==.
type ObjectMetadataState struct {
	Dev     uint64
	Ino     uint64
	Type    uint32
	UID     uint32
	GID     uint32
	Mode    uint32
	Size    int64
	MtimeNs int64
	CtimeNs int64
}

func metadataState(st unix.Stat_t) ObjectMetadataState {
	return ObjectMetadataState{
		Dev:     uint64(st.Dev),
		Ino:     uint64(st.Ino),
		Type:    st.Mode & unix.S_IFMT,
		UID:     st.Uid,
		GID:     st.Gid,
		Mode:    sIMODE(st.Mode),
		Size:    st.Size,
		MtimeNs: st.Mtim.Sec*1_000_000_000 + st.Mtim.Nsec,
		CtimeNs: st.Ctim.Sec*1_000_000_000 + st.Ctim.Nsec,
	}
}

// DataObjectMetadataState ports security.data_object_metadata_state.
func DataObjectMetadataState(fd int) (ObjectMetadataState, error) {
	st, err := fstat(fd)
	if err != nil {
		return ObjectMetadataState{}, err
	}
	return metadataState(st), nil
}

// ObjectState is the recursive state data_object_state returns:
// (own_state, ((name, child_state), ...)). Children are sorted by name and
// empty for non-directories. Compare states with Equal.
type ObjectState struct {
	Metadata ObjectMetadataState
	Children []ObjectChild
}

// ObjectChild is one (name, state) entry of ObjectState.Children.
type ObjectChild struct {
	Name  string
	State ObjectState
}

// Equal is Python's tuple ==. A nil and an empty Children compare equal.
func (s ObjectState) Equal(other ObjectState) bool {
	if s.Metadata != other.Metadata || len(s.Children) != len(other.Children) {
		return false
	}
	for i := range s.Children {
		if s.Children[i].Name != other.Children[i].Name || !s.Children[i].State.Equal(other.Children[i].State) {
			return false
		}
	}
	return true
}

// DataObjectState ports security.data_object_state.
func DataObjectState(fd int) (ObjectState, error) {
	metadata, err := fstat(fd)
	if err != nil {
		return ObjectState{}, err
	}
	own, err := DataObjectMetadataState(fd)
	if err != nil {
		return ObjectState{}, err
	}
	if !isMode(metadata.Mode, unix.S_IFDIR) {
		return ObjectState{Metadata: own}, nil
	}
	entries, err := scandir(fd)
	if err != nil {
		return ObjectState{}, err
	}
	slices.SortFunc(entries, func(a, b dirEntry) int { return strings.Compare(a.name, b.name) })
	children := []ObjectChild{}
	for _, entry := range entries {
		isDirectory, err := entry.isDir(fd)
		if err != nil {
			return ObjectState{}, err
		}
		flags := unix.O_PATH | unix.O_NOFOLLOW
		if isDirectory {
			flags = dirFlags
		}
		childFD, err := openat(fd, entry.name, flags, 0)
		if err != nil {
			return ObjectState{}, osError(err, entry.name)
		}
		state, err := childState(childFD, isDirectory)
		closeFD(childFD)
		if err != nil {
			return ObjectState{}, err
		}
		children = append(children, ObjectChild{Name: entry.name, State: state})
	}
	return ObjectState{Metadata: own, Children: children}, nil
}

func childState(childFD int, isDirectory bool) (ObjectState, error) {
	st, err := fstat(childFD)
	if err != nil {
		return ObjectState{}, err
	}
	if isMode(st.Mode, unix.S_IFDIR) != isDirectory {
		return ObjectState{}, errs.Runtime("data object changed while capturing state")
	}
	return DataObjectState(childFD)
}

// dirEntry is an os.DirEntry from os.scandir(fd).
type dirEntry struct {
	name  string
	dtype uint8
}

// isDir is DirEntry.is_dir(follow_symlinks=False): d_type when the
// filesystem reports it, otherwise lstat relative to the directory (a
// vanished entry is not a directory).
func (e dirEntry) isDir(dirFD int) (bool, error) {
	if e.dtype != unix.DT_UNKNOWN {
		return e.dtype == unix.DT_DIR, nil
	}
	st, err := fstatat(dirFD, e.name)
	if err != nil {
		if isFileNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return isMode(st.Mode, unix.S_IFDIR), nil
}

// scandir is os.scandir(fd): it lists the directory through a duplicate of
// fd, skipping "." and "..", and rewinds the shared offset afterwards, as
// CPython does before closing its duplicate. The caller's fd stays open.
func scandir(fd int) ([]dirEntry, error) {
	dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, osError(err)
	}
	defer closeFD(dup)
	var entries []dirEntry
	buf := make([]byte, 32*1024)
	for {
		n, err := unix.Getdents(dup, buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, osError(err)
		}
		if n <= 0 {
			break
		}
		entries = appendDirents(entries, buf[:n])
	}
	_, _ = unix.Seek(dup, 0, 0)
	return entries, nil
}

// appendDirents parses struct linux_dirent64 records: d_ino (8 bytes),
// d_off (8), d_reclen (2), d_type (1), then the NUL-terminated name.
func appendDirents(entries []dirEntry, buf []byte) []dirEntry {
	for len(buf) >= 19 {
		reclen := int(binary.NativeEndian.Uint16(buf[16:18]))
		if reclen < 19 || reclen > len(buf) {
			break
		}
		record := buf[:reclen]
		buf = buf[reclen:]
		name := record[19:]
		if i := bytes.IndexByte(name, 0); i >= 0 {
			name = name[:i]
		}
		if string(name) == "." || string(name) == ".." {
			continue
		}
		entries = append(entries, dirEntry{name: string(name), dtype: record[18]})
	}
	return entries
}

// ValidateDataParent ports security.validate_data_parent: every existing
// ancestor of path must be reachable without following a symlink. With
// allowMissing, a missing ancestor ends the check successfully. Python
// returns Path('/'), which carries no information; Go returns only the
// error.
func ValidateDataParent(path string, allowMissing bool) error {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return err
	}
	if p.equal(filesystemRoot) {
		return errs.Value("data path must not be the filesystem root: /")
	}
	var missing missingFunc
	if allowMissing {
		missing = func(int, string, pyPath) (int, bool, error) { return -1, false, nil }
	}
	parentParts, _ := dataPathParts(p)
	fd, ok, err := walkDirectories(parentParts, missing, nil)
	if err != nil {
		return err
	}
	if ok {
		closeFD(fd)
	}
	return nil
}

// FileIdentity is (st_dev, st_ino).
type FileIdentity struct {
	Dev uint64
	Ino uint64
}

func identityOf(st unix.Stat_t) FileIdentity {
	return FileIdentity{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
}

// OpenDataParentOptions are open_data_parent's keyword arguments.
type OpenDataParentOptions struct {
	// CreateMetadata is create_metadata: the recorded ancestor chain used
	// to recreate missing ancestors. With none recorded, a missing ancestor
	// is an error ("snapshot lacks metadata ...").
	CreateMetadata []AncestorMetadata
	// OnCreate is on_create(path, (st_dev, st_ino)), called for every
	// recreated ancestor after it was made durable. An error aborts the
	// walk; the directory stays created.
	OnCreate func(path string, identity FileIdentity) error
}

// OpenDataParent ports security.open_data_parent: pin the parent of a
// payload path, recreating missing ancestors from the recorded metadata
// (owner, group and mode via fchown/fchmod on the new descriptor, then
// fsync of it and its parent). It returns the parent descriptor, owned by
// the caller, and the leaf name.
func OpenDataParent(path string, opts OpenDataParentOptions) (int, string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return -1, "", err
	}
	if p.equal(filesystemRoot) {
		return -1, "", errs.Value("data path must not be the filesystem root: /")
	}
	records := opts.CreateMetadata

	expectedRecord := func(relative pyPath) (AncestorMetadata, bool) {
		// Recorded ancestor paths may be relative to a different root, so
		// fall back to the longest recorded path that is a suffix.
		relativeParts := relative.allParts()
		var best AncestorMetadata
		bestLen, found := 0, false
		for _, item := range records {
			itemParts := parsePath(item.Path).allParts()
			if !slices.Equal(pySuffix(relativeParts, len(itemParts)), itemParts) {
				continue
			}
			if !found || len(itemParts) > bestLen {
				best, bestLen, found = item, len(itemParts), true
			}
		}
		return best, found
	}

	create := func(parentFD int, component string, relative pyPath) (int, bool, error) {
		record, ok := expectedRecord(relative)
		if !ok {
			return -1, false, errs.Runtime("snapshot lacks metadata for missing data ancestor: /%s", relative)
		}
		if err := mkdirat(parentFD, component, 0o700); err != nil {
			return -1, false, osError(err, component)
		}
		fd, err := openat(parentFD, component, dirFlags, 0)
		if err != nil {
			return -1, false, osError(err, component)
		}
		if err := finishCreatedAncestor(fd, parentFD, record, relative, opts.OnCreate); err != nil {
			closeFD(fd)
			return -1, false, err
		}
		return fd, true, nil
	}

	parentParts, name := dataPathParts(p)
	fd, _, err := walkDirectories(parentParts, create, nil)
	if err != nil {
		return -1, "", err
	}
	return fd, name, nil
}

func finishCreatedAncestor(fd, parentFD int, record AncestorMetadata, relative pyPath, onCreate func(string, FileIdentity) error) error {
	if err := retryEINTR(func() error { return unix.Fchown(fd, record.UID, record.GID) }); err != nil {
		return osError(err)
	}
	if err := retryEINTR(func() error { return unix.Fchmod(fd, uint32(record.Mode)) }); err != nil {
		return osError(err)
	}
	if err := syncFD(fd); err != nil {
		return err
	}
	if err := syncFD(parentFD); err != nil {
		return err
	}
	if onCreate != nil {
		metadata, err := fstat(fd)
		if err != nil {
			return err
		}
		return onCreate("/"+relative.String(), identityOf(metadata))
	}
	return nil
}

// pySuffix is parts[-n:] (n 0 or larger than len(parts) gives all parts).
func pySuffix(parts []string, n int) []string {
	if n == 0 || n > len(parts) {
		return parts
	}
	return parts[len(parts)-n:]
}

func retryEINTR(call func() error) error {
	for {
		err := call()
		if err != unix.EINTR {
			return err
		}
	}
}

// RemoveDataEntry ports security.remove_data_entry: remove one payload
// entry (recursively, never crossing a device boundary) relative to a
// pinned parent, then fsync the parent. A missing entry is not an error.
func RemoveDataEntry(parentFD int, name string) error {
	parentMetadata, err := fstat(parentFD)
	if err == nil {
		err = removeEntryAt(parentFD, name, parentMetadata.Dev)
	}
	if err != nil && !isFileNotFound(err) {
		return err
	}
	return syncFD(parentFD)
}

// removeEntryAt ports security._remove_entry_at.
func removeEntryAt(parentFD int, name string, device uint64) error {
	metadata, err := fstatat(parentFD, name)
	if err != nil {
		return err
	}
	if !isMode(metadata.Mode, unix.S_IFDIR) {
		return unlinkat(parentFD, name, 0)
	}
	if uint64(metadata.Dev) != device {
		return errs.Value("refusing to remove cross-device directory: %s", name)
	}
	childFD, err := openat(parentFD, name, dirFlags, 0)
	if err != nil {
		return osError(err, name)
	}
	entries, err := scandir(childFD)
	if err == nil {
		for _, entry := range entries {
			if err = removeEntryAt(childFD, entry.name, device); err != nil {
				break
			}
		}
	}
	closeFD(childFD)
	if err != nil {
		return err
	}
	return unlinkat(parentFD, name, unix.AT_REMOVEDIR)
}

func unlinkat(dirFD int, name string, flags int) error {
	if err := retryEINTR(func() error { return unix.Unlinkat(dirFD, name, flags) }); err != nil {
		return osError(err, name)
	}
	return nil
}

// ValidateSourceTree ports security.validate_source_tree: reject nested
// mounts and, on Btrfs as root, nested subvolumes below a pinned source.
// Both would be left out of the copy without any error. filesystemType ""
// is Python's None. runFn nil uses the package runner; like Python's direct
// subprocess.run, the btrfs call is not echoed, its output is captured and
// a non-zero exit is checked here.
func ValidateSourceTree(fd int, displayPath string, filesystemType string, runFn runner.Func) error {
	display := parsePath(displayPath).String()
	if err := ValidateDataMountBoundary(display, nil); err != nil {
		return err
	}
	metadata, err := fstat(fd)
	if err != nil {
		return err
	}
	if !isMode(metadata.Mode, unix.S_IFDIR) {
		return nil
	}
	if filesystemType == "btrfs" && geteuid() == 0 {
		if runFn == nil {
			runFn = run
		}
		result, err := runFn(
			[]string{"btrfs", "subvolume", "list", "-o", fmt.Sprintf("/proc/self/fd/%d", fd)},
			runner.Options{Quiet: true, Capture: true, NoCheck: true, PassFDs: []int{fd}},
		)
		if err != nil {
			return err
		}
		if result.ReturnCode != 0 {
			return errs.Runtime("cannot inspect Btrfs subvolumes below %s", display)
		}
		if strings.TrimFunc(result.Stdout, pyIsSpace) != "" {
			return errs.Value("nested Btrfs subvolume is not supported: %s; "+
				"declare each nested subvolume as a separate source", display)
		}
	}
	return nil
}
