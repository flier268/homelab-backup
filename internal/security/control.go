package security

import (
	"fmt"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
)

// permissionError ports security._permission_error. ownerUID 0 suggests
// "root"; commandAllowed false suggests a manual review instead of a
// command.
func permissionError(message, operation, path string, ownerUID int, commandAllowed bool) error {
	if !commandAllowed {
		return errs.NewRemediableAction(message,
			"review this directory manually or relocate the configured "+
				"path; do not automatically modify directory permissions: "+path)
	}
	if operation == "chown" {
		owner := "root"
		if ownerUID != 0 {
			owner = strconv.Itoa(ownerUID)
		}
		return errs.NewRemediableCommand(message, "sudo", "chown", owner, "--", path)
	}
	return errs.NewRemediableCommand(message, "sudo", "chmod", "go-w", "--", path)
}

// ControlDirectoryOptions are validate_control_directory's keyword
// arguments. OwnerUID 0 is Python's default (owner_uid=None means root).
type ControlDirectoryOptions struct {
	AllowMissing bool
	OwnerUID     int
}

// ValidateControlDirectory ports security.validate_control_directory: every
// existing component from "/" must be a real directory (lstat, no symlink
// followed), owned by the expected owner and not group/world writable. It
// returns the lexically absolute path.
//
// When not running as root (tests), the effective uid is also an allowed
// owner, an owner_uid of 0 also accepts the owner of "/"
// (RootDirectoryUID), and a root-owned sticky directory such as /tmp may be
// group/world writable. Production runs as root and gets none of these.
func ValidateControlDirectory(path string, opts ControlDirectoryOptions) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	effectiveUID := geteuid()
	ownerUID := opts.OwnerUID
	allowedOwners := map[int]bool{ownerUID: true}
	if ownerUID == 0 && effectiveUID != 0 {
		// Sandboxed/user-namespace hosts may expose the host root as an
		// unmapped overflow UID while the process itself remains unprivileged.
		allowedOwners[RootDirectoryUID] = true
	}
	if effectiveUID != 0 {
		// Unit tests call library functions without the root-only CLI
		// boundary. Production always has effective_uid == 0.
		allowedOwners[effectiveUID] = true
	}
	comps, err := components(p.String())
	if err != nil {
		return "", err
	}
	for _, component := range comps {
		metadata, err := lstat(component)
		if err != nil {
			err = osError(err, component)
			if isFileNotFound(err) {
				if opts.AllowMissing {
					break
				}
				return "", errs.Value("control directory does not exist: %s", component)
			}
			return "", err
		}
		if !isMode(metadata.Mode, unix.S_IFDIR) {
			return "", errs.Value("control path component is not a real directory: %s", component)
		}
		if !allowedOwners[int(metadata.Uid)] {
			return "", permissionError(
				"control directory is not owned by root: "+component,
				"chown", component, ownerUID, false)
		}
		if metadata.Mode&(unix.S_IWGRP|unix.S_IWOTH) != 0 {
			if !(effectiveUID != 0 && metadata.Uid == 0 && metadata.Mode&unix.S_ISVTX != 0) {
				return "", permissionError(
					"control directory is group/world writable: "+component,
					"chmod", component, 0, false)
			}
		}
	}
	return p.String(), nil
}

// openControlFile ports security._open_control_file: open a regular file
// without following its leaf symlink and check it with fstat on the
// returned descriptor. private additionally refuses any group/other
// permission bit.
func openControlFile(path string, requireProtected, private bool) (int, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return -1, err
	}
	parent := p.parent().String()
	if requireProtected {
		if _, err := ValidateControlDirectory(parent, ControlDirectoryOptions{}); err != nil {
			return -1, err
		}
	}
	parentFD, err := openat(unix.AT_FDCWD, parent, dirFlags, 0)
	if err != nil {
		return -1, osError(err, parent)
	}
	name := p.name()
	fd, err := openat(parentFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	closeFD(parentFD)
	if err != nil {
		switch err {
		case unix.ENOENT:
			return -1, osError(err, name)
		case unix.ELOOP:
			return -1, errs.Value("control file must be a regular file: %s", p)
		}
		return -1, errs.Value("control file could not be opened: %s: %s", p, osError(err, name))
	}
	if err := checkControlFile(fd, p.String(), requireProtected, private); err != nil {
		closeFD(fd)
		return -1, err
	}
	return fd, nil
}

func checkControlFile(fd int, path string, requireProtected, private bool) error {
	metadata, err := fstat(fd)
	if err != nil {
		return err
	}
	if !isMode(metadata.Mode, unix.S_IFREG) {
		return errs.Value("control file must be a regular file: %s", path)
	}
	if requireProtected {
		allowedOwners := map[int]bool{0: true}
		if euid := geteuid(); euid != 0 {
			allowedOwners[euid] = true
		}
		if !allowedOwners[int(metadata.Uid)] {
			return permissionError("control file is not owned by root: "+path, "chown", path, 0, true)
		}
		if metadata.Mode&(unix.S_IWGRP|unix.S_IWOTH) != 0 {
			return permissionError("control file is group/world writable: "+path, "chmod", path, 0, true)
		}
	}
	if private && metadata.Mode&0o077 != 0 {
		return errs.NewRemediableCommand(
			fmt.Sprintf("control file must not be accessible by group/others (mode %04o): %s",
				sIMODE(metadata.Mode), path),
			"sudo", "chmod", "600", "--", path)
	}
	return nil
}

// ControlFileOptions are the keyword arguments of read_control_text.
// The zero value is Python's default (require_protected=True,
// private=False).
type ControlFileOptions struct {
	// AllowUnprotected is require_protected=False: skip the parent
	// directory and the file owner/mode checks. The file must still be a
	// regular file reached without following its leaf symlink.
	AllowUnprotected bool
	// Private is private=True: refuse any group/other permission bit.
	Private bool
}

// ReadControlText ports security.read_control_text. Python's encoding
// parameter is not ported: every caller uses UTF-8. The text is read as
// Python's text mode does: strict UTF-8 (a UnicodeDecodeError, which is a
// ValueError) and universal newlines ("\r\n" and "\r" become "\n").
func ReadControlText(path string, opts ControlFileOptions) (string, error) {
	fd, err := openControlFile(path, !opts.AllowUnprotected, opts.Private)
	if err != nil {
		return "", err
	}
	data, err := readAll(fd)
	closeFD(fd)
	if err != nil {
		return "", err
	}
	text, err := errs.DecodeUTF8(data)
	if err != nil {
		return "", err
	}
	return universalNewlines(text), nil
}

func readAll(fd int) ([]byte, error) {
	var data []byte
	buf := make([]byte, 64*1024)
	for {
		n, err := unix.Read(fd, buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, osError(err)
		}
		if n == 0 {
			return data, nil
		}
		data = append(data, buf[:n]...)
	}
}

// ValidateControlFileOptions are validate_control_file's keyword
// arguments; the zero value is require_protected=True.
type ValidateControlFileOptions struct {
	AllowUnprotected bool
}

// ValidateControlFile ports security.validate_control_file and returns the
// lexically absolute path.
func ValidateControlFile(path string, opts ValidateControlFileOptions) (string, error) {
	fd, err := openControlFile(path, !opts.AllowUnprotected, false)
	if err != nil {
		return "", err
	}
	closeFD(fd)
	return LexicalAbsolute(path)
}

// ControlRootOptions are validate_control_root's keyword arguments. Records
// follows ValidateMountBoundary: nil or empty reads MOUNTINFO_PATH.
type ControlRootOptions struct {
	AllowMissing bool
	Records      []MountRecord
}

// ValidateControlRoot ports security.validate_control_root.
func ValidateControlRoot(path string, opts ControlRootOptions) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	exists, err := pathExists(p.String())
	if err != nil {
		return "", err
	}
	if !exists {
		exists, err = pathIsSymlink(p.String())
		if err != nil {
			return "", err
		}
	}
	switch {
	case exists:
		_, err = ValidateControlDirectory(p.String(), ControlDirectoryOptions{})
	case opts.AllowMissing:
		_, err = ValidateControlDirectory(p.parent().String(), ControlDirectoryOptions{})
	default:
		err = errs.Value("control root does not exist: %s", p)
	}
	if err != nil {
		return "", err
	}
	if _, err := ValidateMountBoundary(p.String(), opts.Records); err != nil {
		return "", err
	}
	return p.String(), nil
}

// ignoredStatError is pathlib's _ignore_error: these errnos make exists()
// and is_symlink() return False instead of raising.
func ignoredStatError(err error) bool {
	return err == unix.ENOENT || err == unix.ENOTDIR || err == unix.EBADF || err == unix.ELOOP
}

// pathExists is Path.exists() (follows symlinks).
func pathExists(path string) (bool, error) {
	var st unix.Stat_t
	for {
		err := unix.Stat(path, &st)
		switch {
		case err == unix.EINTR:
			continue
		case err == nil:
			return true, nil
		case ignoredStatError(err):
			return false, nil
		default:
			return false, osError(err, path)
		}
	}
}

// pathIsSymlink is Path.is_symlink().
func pathIsSymlink(path string) (bool, error) {
	st, err := rawLstat(path)
	switch {
	case err == nil:
		return isMode(st.Mode, unix.S_IFLNK), nil
	case ignoredStatError(err):
		return false, nil
	default:
		return false, osError(err, path)
	}
}

// ClearControlLeaf ports security.clear_control_leaf: remove path (a whole
// tree if it is a directory, never crossing a device boundary) relative to
// its opened parent. A missing entry is not an error.
func ClearControlLeaf(path string) error {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return err
	}
	parent := p.parent().String()
	parentFD, err := openat(unix.AT_FDCWD, parent, dirFlags, 0)
	if err != nil {
		return osError(err, parent)
	}
	defer closeFD(parentFD)
	parentMetadata, err := fstat(parentFD)
	if err == nil {
		err = removeEntryAt(parentFD, p.name(), parentMetadata.Dev)
	}
	if err != nil && !isFileNotFound(err) {
		return err
	}
	return syncFD(parentFD)
}

// EnsurePrivateDirectory ports security.ensure_private_directory: create
// (or with replace, recreate) a root-owned 0700 directory below a validated
// control root.
func EnsurePrivateDirectory(path string, replace bool) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	target := p.String()
	initial, err := lstatPath(target)
	if err != nil && !isFileNotFound(err) {
		return "", err
	}
	if err == nil && isMode(initial.Mode, unix.S_IFLNK) {
		return "", errs.Value("workspace must not be a symbolic link: %s", target)
	}
	if _, err := ValidateControlRoot(target, ControlRootOptions{AllowMissing: true}); err != nil {
		return "", err
	}
	if replace {
		existing, err := lstatPath(target)
		if err != nil && !isFileNotFound(err) {
			return "", err
		}
		if err == nil && isMode(existing.Mode, unix.S_IFLNK) {
			return "", errs.Value("workspace must not be a symbolic link: %s", target)
		}
		if err := ClearControlLeaf(target); err != nil {
			return "", err
		}
	}
	if err := mkdir(target, 0o700); err != nil {
		if err != unix.EEXIST {
			return "", osError(err, target)
		}
		metadata, err := lstatPath(target)
		if err != nil {
			return "", err
		}
		allowedOwners := map[int]bool{0: true}
		if euid := geteuid(); euid != 0 {
			allowedOwners[euid] = true
		}
		if isMode(metadata.Mode, unix.S_IFLNK) {
			return "", errs.Value("workspace must not be a symbolic link: %s", target)
		}
		if !isMode(metadata.Mode, unix.S_IFDIR) || !allowedOwners[int(metadata.Uid)] {
			return "", errs.Value("workspace is not a root-owned real directory: %s", target)
		}
		if err := chmod(target, 0o700); err != nil {
			return "", osError(err, target)
		}
	}
	if _, err := ValidateControlRoot(target, ControlRootOptions{}); err != nil {
		return "", err
	}
	return target, nil
}

func mkdir(path string, mode uint32) error {
	for {
		err := unix.Mkdir(path, mode)
		if err != unix.EINTR {
			return err
		}
	}
}

func chmod(path string, mode uint32) error {
	for {
		err := unix.Chmod(path, mode)
		if err != unix.EINTR {
			return err
		}
	}
}

func mkdirat(dirfd int, name string, mode uint32) error {
	for {
		err := unix.Mkdirat(dirfd, name, mode)
		if err != unix.EINTR {
			return err
		}
	}
}

// EnsureControlDirectory ports security.ensure_control_directory with its
// default mode 0o700: create the missing tail of a private control
// directory chain one component at a time below an opened parent, without
// following symlinks, then validate the whole chain.
func EnsureControlDirectory(path string) (string, error) {
	return ensureControlDirectory(path, 0o700)
}

// EnsureControlParent ports security.ensure_control_parent
// (ensure_control_directory with mode 0o755).
func EnsureControlParent(path string) (string, error) {
	return ensureControlDirectory(path, 0o755)
}

func ensureControlDirectory(path string, mode uint32) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	target := p.String()
	if _, err := ValidateControlDirectory(target, ControlDirectoryOptions{AllowMissing: true}); err != nil {
		return "", err
	}

	existing := p
	var missing []string
	for {
		metadata, err := lstatPath(existing.String())
		if err != nil {
			if isFileNotFound(err) {
				missing = append(missing, existing.name())
				existing = existing.parent()
				continue
			}
			return "", err
		}
		if !isMode(metadata.Mode, unix.S_IFDIR) {
			return "", errs.Value("control path component is not a real directory: %s", existing)
		}
		break
	}

	currentFD, err := openat(unix.AT_FDCWD, existing.String(), dirFlags, 0)
	if err != nil {
		return "", osError(err, existing.String())
	}
	defer func() { closeFD(currentFD) }()
	for i := len(missing) - 1; i >= 0; i-- {
		component := missing[i]
		if err := mkdirat(currentFD, component, mode); err != nil {
			if err != unix.EEXIST {
				return "", osError(err, component)
			}
		} else if err := syncFD(currentFD); err != nil {
			return "", err
		}
		nextFD, err := openat(currentFD, component, dirFlags, 0)
		if err != nil {
			return "", osError(err, component)
		}
		metadata, err := fstat(nextFD)
		if err != nil {
			closeFD(nextFD)
			return "", err
		}
		allowedOwners := map[int]bool{0: true}
		if euid := geteuid(); euid != 0 {
			allowedOwners[euid] = true
		}
		if !allowedOwners[int(metadata.Uid)] || metadata.Mode&(unix.S_IWGRP|unix.S_IWOTH) != 0 {
			closeFD(nextFD)
			return "", errs.Value("created control directory is not protected: %s", target)
		}
		closeFD(currentFD)
		currentFD = nextFD
	}
	if err := syncFD(currentFD); err != nil {
		return "", err
	}
	closeFD(currentFD)
	currentFD = -1

	if _, err := ValidateControlDirectory(target, ControlDirectoryOptions{}); err != nil {
		return "", err
	}
	return target, nil
}
