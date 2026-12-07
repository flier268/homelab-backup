package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// Ancestor is one recorded ancestor of a path source, shaped like
// inventory.InventoryAncestorModel.
type Ancestor struct {
	Path string `json:"path"`
	UID  int64  `json:"uid"`
	GID  int64  `json:"gid"`
	Mode int64  `json:"mode"`
}

// PathEntry is one SyncPaths inventory entry, shaped like
// inventory.InventoryPathModel. Type "" is omitted (a missing source);
// Writers and Ancestors are present only when non-empty.
type PathEntry struct {
	ID            string     `json:"id"`
	Path          string     `json:"path"`
	Type          string     `json:"type,omitempty"`
	Present       bool       `json:"present"`
	CaptureMethod string     `json:"capture_method"`
	Writers       []string   `json:"writers,omitempty"`
	Ancestors     []Ancestor `json:"ancestors,omitempty"`
}

// VolumeEntry is one SyncVolumes inventory entry, shaped like
// inventory.InventoryVolumeModel. Name and ComposeVolume nil are written
// as JSON null.
type VolumeEntry struct {
	ID            string   `json:"id"`
	Name          *string  `json:"name"`
	ComposeVolume *string  `json:"compose_volume"`
	ActualName    string   `json:"actual_name"`
	Present       bool     `json:"present"`
	CaptureMethod string   `json:"capture_method"`
	Writers       []string `json:"writers,omitempty"`
}

// SyncOptions tune SyncPaths and SyncVolumes.
// Nil maps are empty.
type SyncOptions struct {
	// BeforeCopy runs before each source is copied (the low-space check).
	BeforeCopy func(source map[string]any) error
	// SourceOverrides maps a path source ID to the path actually copied
	// (a Btrfs snapshot); paths only.
	SourceOverrides map[string]string
	// CaptureMethods maps a source ID to its capture method; the default
	// is "quiesced-copy".
	CaptureMethods map[string]string
	// WriterMap maps a source ID to the containers writing it.
	WriterMap map[string][]string
}

func (o SyncOptions) method(id string) string {
	if method, ok := o.CaptureMethods[id]; ok {
		return method
	}
	return "quiesced-copy"
}

func (o SyncOptions) writers(id string) []string {
	if w := o.WriterMap[id]; len(w) > 0 {
		return append([]string(nil), w...)
	}
	return nil
}

// rsyncVanished is rsync's exit status when source files disappeared
// during the transfer; everything else was copied.
const rsyncVanished = 24

// runCopy runs an rsync copy. A best-effort copy of a running service
// accepts files that disappeared.
func runCopy(id, method string, cmd []string, opts runner.Options) error {
	_, err := run(cmd, opts)
	if ce, ok := runner.AsCommandError(err); ok && ce.ReturnCode == rsyncVanished && method == "best-effort" {
		fmt.Fprintf(stdio.Err, "WARNING: source %s: some files were deleted during the copy\n", errs.Quote(id))
		return nil
	}
	return err
}

// mkdirParents creates path with mode, and missing parents with the default
// mode; an existing path is fine.
func mkdirParents(path string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	if err := os.Mkdir(path, mode); err != nil && !os.IsExist(err) {
		return err
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return &os.PathError{Op: "mkdir", Path: path, Err: unix.EEXIST}
	}
	return nil
}

// copyOpenPathSource copies a source already opened
// as fd (described by st): dst is recreated and receives the directory's
// content, or dst/<name of src> for a file or symlink. It returns the
// inventory type.
func copyOpenPathSource(src, dst string, source map[string]any, fd int, st unix.Stat_t, method string) (string, error) {
	if err := validateDataMountBoundary(src); err != nil {
		return "", err
	}
	if err := mkdirParents(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	if err := security.ClearControlLeaf(dst); err != nil {
		return "", err
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return "", err
	}
	archived := filepath.Join(dst, filepath.Base(src))
	if err := validatePathFilterType(source, st, src); err != nil {
		return "", err
	}
	var sourceType string
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFLNK:
		if err := copySymlink(src, archived, fd, st); err != nil {
			return "", err
		}
		sourceType = "symlink"
	case unix.S_IFDIR:
		cmd := []string{"rsync", runner.RsyncArchive, "--numeric-ids", "--delete", "--one-file-system"}
		cmd = append(cmd, BuildPathFilterArgs(source, false)...)
		cmd = append(cmd, fmt.Sprintf("/proc/self/fd/%d/", fd), dst+"/")
		if err := runCopy(str(source["id"]), method, cmd, runner.Options{PassFDs: []int{fd}}); err != nil {
			return "", err
		}
		sourceType = "directory"
	case unix.S_IFREG:
		cmd := []string{"rsync", runner.RsyncArchive, "--numeric-ids", "--copy-unsafe-links",
			fmt.Sprintf("/proc/self/fd/%d", fd), archived}
		if _, err := run(cmd, runner.Options{PassFDs: []int{fd}}); err != nil {
			return "", err
		}
		if err := copyFileXattrs(fd, archived); err != nil {
			return "", err
		}
		sourceType = "file"
	default:
		return "", errs.Failedf("unsupported path source type: %s", src)
	}
	if err := verifyPathSource(src, st); err != nil {
		return "", err
	}
	// A mount that appeared during the copy was skipped by rsync.
	if err := validateDataMountBoundary(src); err != nil {
		return "", err
	}
	return sourceType, nil
}

// copySymlink recreates the symlink pinned by fd as archived, with its
// owner (tolerating EPERM when not root), timestamps and xattrs (read from
// src).
func copySymlink(src, archived string, fd int, st unix.Stat_t) error {
	target, err := readlinkFD(fd)
	if err != nil {
		return err
	}
	if err := os.Symlink(target, archived); err != nil {
		return err
	}
	if err := unix.Lchown(archived, int(st.Uid), int(st.Gid)); err != nil &&
		!((err == unix.EPERM || err == unix.EACCES) && geteuid() != 0) {
		return &os.PathError{Op: "lchown", Path: archived, Err: err}
	}
	times := []unix.Timespec{st.Atim, st.Mtim}
	if err := unix.UtimesNanoAt(unix.AT_FDCWD, archived, times, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return &os.PathError{Op: "utime", Path: archived, Err: err}
	}
	names, err := listXattrs(src)
	if err != nil {
		return err
	}
	for _, name := range names {
		value, err := getXattr(src, name)
		if err != nil {
			return err
		}
		if err := unix.Lsetxattr(archived, name, value, 0); err != nil {
			return &os.PathError{Op: "setxattr", Path: archived, Err: err}
		}
	}
	return nil
}

// copyFileXattrs copies the extended attributes of the regular file pinned
// by fd onto its staged copy archived, which rsync has just created.
//
// rsync reads xattrs with llistxattr/lgetxattr on the file-list name, and
// for a single-file source that name is the /proc/self/fd/N magic link:
// it gets the link's own (empty) set while content, stat and ACL follow
// the link, so user.* and the other namespaces were lost. The values are
// read here from the pinned descriptor itself, never through a path.
// The names are the ones rsync -X copies for a file inside a directory
// source: everything but system.* as root (POSIX ACLs are system.* and
// come from -A), user.* only otherwise, and never rsync's own
// user.rsync.% records (they need -XX).
func copyFileXattrs(fd int, archived string) (err error) {
	pinned := fmt.Sprintf("/proc/self/fd/%d", fd)
	names, err := xattrNames(pinned, func(buf []byte) (int, error) { return flistxattr(fd, buf) })
	if errors.Is(err, unix.ENOTSUP) {
		// A source filesystem without xattrs (some FUSE or CIFS mounts):
		// nothing to copy, as rsync treats it.
		return nil
	}
	if err != nil {
		return err
	}
	root := geteuid() == 0
	madeWritable := false
	for _, name := range names {
		if strings.HasPrefix(name, "system.") || !root && !strings.HasPrefix(name, "user.") ||
			strings.HasPrefix(name, "user.rsync.%") {
			continue
		}
		value, err := xattrValue(pinned, func(buf []byte) (int, error) { return unix.Fgetxattr(fd, name, buf) })
		if err != nil {
			return err
		}
		setErr := unix.Lsetxattr(archived, name, value, 0)
		if setErr == unix.EACCES && !root && !madeWritable {
			// Without root, setting user.* needs write permission, which
			// rsync has already removed from a read-only file.
			info, err := os.Lstat(archived)
			if err != nil {
				return err
			}
			if err := os.Chmod(archived, info.Mode()|0o200); err != nil {
				return err
			}
			madeWritable = true
			defer func() {
				if chmodErr := os.Chmod(archived, info.Mode()); err == nil {
					err = chmodErr
				}
			}()
			setErr = unix.Lsetxattr(archived, name, value, 0)
		}
		if setErr != nil {
			return &os.PathError{Op: "setxattr", Path: archived, Err: setErr}
		}
	}
	return nil
}

func listXattrs(path string) ([]string, error) {
	return xattrNames(path, func(buf []byte) (int, error) { return unix.Llistxattr(path, buf) })
}

func getXattr(path, name string) ([]byte, error) {
	return xattrValue(path, func(buf []byte) (int, error) { return unix.Lgetxattr(path, name, buf) })
}

// xattrNames calls list (a listxattr variant) until the buffer is large
// enough and splits the result; path names the object in errors.
func xattrNames(path string, list func([]byte) (int, error)) ([]string, error) {
	for {
		size, err := list(nil)
		if err != nil {
			return nil, &os.PathError{Op: "listxattr", Path: path, Err: err}
		}
		buf := make([]byte, size)
		n, err := list(buf)
		if err == unix.ERANGE {
			continue
		}
		if err != nil {
			return nil, &os.PathError{Op: "listxattr", Path: path, Err: err}
		}
		var names []string
		start := 0
		for i, b := range buf[:n] {
			if b == 0 {
				if i > start {
					names = append(names, string(buf[start:i]))
				}
				start = i + 1
			}
		}
		return names, nil
	}
}

// xattrValue calls get (a getxattr variant) until the buffer is large
// enough; path names the object in errors.
func xattrValue(path string, get func([]byte) (int, error)) ([]byte, error) {
	for {
		size, err := get(nil)
		if err != nil {
			return nil, &os.PathError{Op: "getxattr", Path: path, Err: err}
		}
		buf := make([]byte, size)
		n, err := get(buf)
		if err == unix.ERANGE {
			continue
		}
		if err != nil {
			return nil, &os.PathError{Op: "getxattr", Path: path, Err: err}
		}
		return buf[:n], nil
	}
}

// SyncPaths copies every path source into
// stage/paths/<id> through its pinned descriptor and return the inventory
// entries. A missing optional source clears its slot and is recorded as
// not present; a missing required one is an Invalid.
func SyncPaths(c types.GlobalConfig, m types.ServiceManifest, stage string, opts SyncOptions) ([]PathEntry, error) {
	inventory := []PathEntry{}
	for _, source := range sources(m, "paths") {
		src, err := ValidatePathSourcePolicy(c, m, source)
		if err != nil {
			return nil, err
		}
		id := str(source["id"])
		physical, overridden := opts.SourceOverrides[id]
		copySource := src
		if overridden {
			copySource = physical
		}
		dst := filepath.Join(stage, "paths", id)
		sourceType, ancestors, err := syncPath(src, copySource, overridden, dst, source, opts)
		if errs.Is(err, errs.NotFound) {
			if required(source) {
				return nil, errs.Invalidf("missing source %s", src)
			}
			if err := mkdirParents(filepath.Dir(dst), 0o700); err != nil {
				return nil, err
			}
			if err := security.ClearControlLeaf(dst); err != nil {
				return nil, err
			}
			inventory = append(inventory, PathEntry{
				ID: id, Path: str(source["path"]), Present: false,
				CaptureMethod: opts.method(id), Writers: opts.writers(id),
			})
			continue
		}
		if err != nil {
			return nil, err
		}
		entry := PathEntry{
			ID: id, Path: str(source["path"]), Type: sourceType, Present: true,
			CaptureMethod: opts.method(id), Writers: opts.writers(id),
		}
		for _, a := range ancestors {
			entry.Ancestors = append(entry.Ancestors, Ancestor{
				Path: a.Path, UID: int64(a.UID), GID: int64(a.GID), Mode: int64(a.Mode),
			})
		}
		inventory = append(inventory, entry)
	}
	return inventory, nil
}

// syncPath copies one path source; every NotFound it returns means
// the source is missing.
func syncPath(src, copySource string, overridden bool, dst string, source map[string]any, opts SyncOptions) (string, []security.AncestorMetadata, error) {
	if opts.BeforeCopy != nil {
		if err := opts.BeforeCopy(source); err != nil {
			return "", nil, err
		}
	}
	fd, logical, ancestors, err := security.OpenDataPathWithParentMetadata(src)
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if fd >= 0 {
			unix.Close(fd)
		}
	}()
	mount, err := containingMount(copySource)
	if err != nil {
		return "", nil, err
	}
	st := logical
	if overridden {
		unix.Close(fd)
		if fd, st, err = openDataPath(copySource); err != nil {
			fd = -1
			return "", nil, err
		}
	}
	if err := security.ValidateSourceTree(fd, copySource, mount.FilesystemType); err != nil {
		return "", nil, err
	}
	sourceType, err := copyPathSource(copySource, dst, source, fd, st, opts.method(str(source["id"])))
	if err != nil {
		return "", nil, err
	}
	if err := verifyPathSource(src, logical); err != nil {
		return "", nil, err
	}
	return sourceType, ancestors, nil
}

// realDir reports whether path is a directory and not a symlink.
func realDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// SyncVolumes copies already resolved volumes. A backup
// copies each Docker volume into stage/volumes/<id> with the helper image
// and returns the inventory entries; with restore, each staged directory
// (which must be a real directory) is copied back into its volume and no
// entries are returned.
func SyncVolumes(c types.GlobalConfig, stage string, resolved []ResolvedVolume, restore bool, opts SyncOptions) ([]VolumeEntry, error) {
	inventory := []VolumeEntry{}
	image := str(c["volume_helper_image"])
	for _, r := range resolved {
		source := r.Source
		id := str(source["id"])
		name, err := manifest.ValidateDockerVolumeName(r.Name, "")
		if err != nil {
			return nil, err
		}
		dst := filepath.Join(stage, "volumes", id)
		entry := VolumeEntry{
			ID: id, Name: optString(source, "name"), ComposeVolume: optString(source, "compose_volume"),
			ActualName: name, CaptureMethod: opts.method(id),
		}
		var cmd []string
		if restore {
			if !realDir(filepath.Join(stage, "volumes")) || !realDir(dst) {
				return nil, errs.Failedf("restored volume artifact is missing or not a real directory: %s", dst)
			}
			cmd = []string{runner.DockerCommand(), "run", "--rm", "--network", "none",
				"--mount", "type=volume,src=" + name + ",dst=/dst",
				"--mount", "type=bind,src=" + dst + ",dst=/src,readonly",
				image, "rsync", runner.RsyncArchive, "--numeric-ids", "--ignore-times", "--delete"}
		} else {
			exists, err := DockerVolumeExists(name)
			if err != nil {
				return nil, err
			}
			if !exists {
				if required(source) {
					return nil, errs.Failedf("Docker volume does not exist or is inaccessible: %s", name)
				}
				fmt.Fprintf(stdio.Out, "SKIP: optional Docker volume is unavailable: %s\n", name)
				inventory = append(inventory, entry)
				continue
			}
			if opts.BeforeCopy != nil {
				if err := opts.BeforeCopy(source); err != nil {
					return nil, err
				}
			}
			if err := mkdirParents(filepath.Dir(dst), 0o700); err != nil {
				return nil, err
			}
			if _, err := os.Lstat(dst); err == nil {
				if err := security.ClearControlLeaf(dst); err != nil {
					return nil, err
				}
			}
			if err := os.Mkdir(dst, 0o700); err != nil {
				return nil, err
			}
			cmd = []string{runner.DockerCommand(), "run", "--rm", "--network", "none",
				"--mount", "type=volume,src=" + name + ",dst=/src,readonly",
				"--mount", "type=bind,src=" + dst + ",dst=/dst",
				image, "rsync", runner.RsyncArchive, "--numeric-ids", "--delete"}
		}
		for _, item := range stringList(source, "exclude") {
			cmd = append(cmd, "--exclude", item)
		}
		cmd = append(cmd, "/src/", "/dst/")
		method := entry.CaptureMethod
		if restore {
			method = ""
		}
		if err := runCopy(id, method, cmd, runner.Options{}); err != nil {
			return nil, err
		}
		if !restore {
			entry.Present = true
			entry.Writers = opts.writers(id)
			inventory = append(inventory, entry)
		}
	}
	return inventory, nil
}
