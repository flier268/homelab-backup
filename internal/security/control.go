package security

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
)

// reviewDirectory is the suggestion for a control directory with a wrong
// owner or mode: never a chown/chmod command, because the directory may be
// shared (/tmp, a home directory).
func reviewDirectory(message, path string) error {
	return errs.NewRemediableAction(message,
		"review this directory manually or relocate the configured path; "+
			"do not automatically modify directory permissions: "+path)
}

// ValidateControlDirectory checks that every
// existing component from "/" must be a real directory (lstat, no symlink
// followed), owned by root and not group/world writable. With allowMissing
// the check stops at the first missing component. It returns the lexically
// absolute path.
//
// When not running as root (tests), the effective uid and the owner of "/"
// are also accepted as owners, and a root-owned sticky directory such as
// /tmp may be group/world writable. Production runs as root.
func ValidateControlDirectory(path string, allowMissing bool) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	euid := geteuid()
	comps, err := components(p.String())
	if err != nil {
		return "", err
	}
	for _, component := range comps {
		metadata, err := lstatPath(component)
		if errs.Is(err, errs.NotFound) {
			if allowMissing {
				break
			}
			return "", errs.Invalidf("control directory does not exist: %s", component)
		}
		if err != nil {
			return "", err
		}
		if !isMode(metadata.Mode, unix.S_IFDIR) {
			return "", errs.Invalidf("control path component is not a real directory: %s", component)
		}
		if !rootOrSelf(metadata.Uid) && !(euid != 0 && int(metadata.Uid) == rootDirectoryUID) {
			return "", reviewDirectory("control directory is not owned by root: "+component, component)
		}
		sticky := euid != 0 && metadata.Uid == 0 && metadata.Mode&unix.S_ISVTX != 0
		if groupOrWorldWritable(metadata.Mode) && !sticky {
			return "", reviewDirectory("control directory is group/world writable: "+component, component)
		}
	}
	return p.String(), nil
}

// openControlFile opens a regular file
// without following its leaf symlink and check it with fstat on the
// returned descriptor.
func openControlFile(path string, requireProtected, private bool) (int, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return -1, err
	}
	parent := p.parent().String()
	if requireProtected {
		if _, err := ValidateControlDirectory(parent, false); err != nil {
			return -1, err
		}
	}
	parentFD, err := openat(unix.AT_FDCWD, parent, dirFlags, 0)
	if err != nil {
		return -1, pathError("open", parent, err)
	}
	fd, err := openat(parentFD, p.name(), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	closeFD(parentFD)
	switch {
	case err == unix.ENOENT:
		return -1, pathError("open", p.String(), err)
	case err == unix.ELOOP:
		return -1, errs.Invalidf("control file must be a regular file: %s", p)
	case err != nil:
		return -1, errs.Invalidf("control file could not be opened: %w", pathError("open", p.String(), err))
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
		return errs.Invalidf("control file must be a regular file: %s", path)
	}
	if requireProtected && !rootOrSelf(metadata.Uid) {
		return errs.NewRemediableCommand("control file is not owned by root: "+path,
			"sudo", "chown", "root", "--", path)
	}
	if requireProtected && groupOrWorldWritable(metadata.Mode) {
		return errs.NewRemediableCommand("control file is group/world writable: "+path,
			"sudo", "chmod", "go-w", "--", path)
	}
	if private && metadata.Mode&0o077 != 0 {
		return errs.NewRemediableCommand(
			fmt.Sprintf("control file must not be accessible by group/others (mode %04o): %s", metadata.Mode&0o7777, path),
			"sudo", "chmod", "600", "--", path)
	}
	return nil
}

// ControlFileOptions tune ReadControlText; the zero value requires a
// protected file and does not require private mode.
type ControlFileOptions struct {
	// AllowUnprotected skips the parent
	// directory and the file owner/mode checks. The file must still be a
	// regular file reached without following its leaf symlink.
	AllowUnprotected bool
	// Private also refuses any group/other permission bit.
	Private bool
}

// ReadControlText returns the content of a control file. The content must
// be UTF-8 (an Invalid otherwise); "\r\n" and "\r" become "\n".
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
	if !utf8.Valid(data) {
		return "", errs.Invalidf("%s is not valid UTF-8", path)
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"), nil
}

func readAll(fd int) ([]byte, error) {
	var data []byte
	buf := make([]byte, 64*1024)
	for {
		var n int
		err := retry(func() (err error) { n, err = unix.Read(fd, buf); return err })
		if err != nil || n == 0 {
			return data, pathError("read", "", err)
		}
		data = append(data, buf[:n]...)
	}
}

// ValidateControlFile checks a protected control file (parent directory,
// owner and mode) and returns the lexically absolute path.
func ValidateControlFile(path string) (string, error) {
	fd, err := openControlFile(path, true, false)
	if err != nil {
		return "", err
	}
	closeFD(fd)
	return LexicalAbsolute(path)
}

// ValidatePrivateControlFile is ValidateControlFile for a file holding
// secrets: it also refuses any group/other permission bit, so only root
// can read it.
func ValidatePrivateControlFile(path string) (string, error) {
	fd, err := openControlFile(path, true, true)
	if err != nil {
		return "", err
	}
	closeFD(fd)
	return LexicalAbsolute(path)
}

// ValidateControlRoot checks that path (or with
// allowMissing and path absent, its parent) must be a valid control
// directory, and no other mount may sit below path.
func ValidateControlRoot(path string, allowMissing bool) (string, error) {
	return validateControlRoot(path, allowMissing, nil)
}

func validateControlRoot(path string, allowMissing bool, records []MountRecord) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	exists, err := exists(p.String())
	if err != nil {
		return "", err
	}
	switch {
	case exists:
		_, err = ValidateControlDirectory(p.String(), false)
	case allowMissing:
		_, err = ValidateControlDirectory(p.parent().String(), false)
	default:
		err = errs.Invalidf("control root does not exist: %s", p)
	}
	if err != nil {
		return "", err
	}
	if _, err := validateMountBoundary(p.String(), records); err != nil {
		return "", err
	}
	return p.String(), nil
}

// exists reports whether path exists, counting a dangling symlink: errors
// that mean "no such path" give false, other errors are returned.
func exists(path string) (bool, error) {
	var st unix.Stat_t
	for _, call := range []func() error{
		func() error { return unix.Stat(path, &st) },
		func() error { return unix.Lstat(path, &st) },
	} {
		switch err := retry(call); err {
		case nil:
			return true, nil
		case unix.ENOENT, unix.ENOTDIR, unix.EBADF, unix.ELOOP:
		default:
			return false, pathError("stat", path, err)
		}
	}
	return false, nil
}

// ClearControlLeaf removes path (a whole
// tree if it is a directory, never crossing a device boundary) relative to
// its opened parent. A missing entry is not an error.
func ClearControlLeaf(path string) error {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return err
	}
	parentFD, err := openat(unix.AT_FDCWD, p.parent().String(), dirFlags, 0)
	if err != nil {
		return pathError("open", p.parent().String(), err)
	}
	defer closeFD(parentFD)
	return RemoveDataEntry(parentFD, p.name())
}

// EnsurePrivateDirectory creates
// (or with replace, recreate) a root-owned 0700 directory inside a validated
// control root.
func EnsurePrivateDirectory(path string, replace bool) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	target := p.String()
	refuseSymlink := func() error {
		st, err := lstatPath(target)
		if err != nil && !errs.Is(err, errs.NotFound) {
			return err
		}
		if err == nil && isMode(st.Mode, unix.S_IFLNK) {
			return errs.Invalidf("workspace must not be a symbolic link: %s", target)
		}
		return nil
	}
	if err := refuseSymlink(); err != nil {
		return "", err
	}
	if _, err := ValidateControlRoot(target, true); err != nil {
		return "", err
	}
	if replace {
		if err := refuseSymlink(); err != nil {
			return "", err
		}
		if err := ClearControlLeaf(target); err != nil {
			return "", err
		}
	}
	if err := retry(func() error { return unix.Mkdir(target, 0o700) }); err == unix.EEXIST {
		metadata, err := lstatPath(target)
		if err != nil {
			return "", err
		}
		if isMode(metadata.Mode, unix.S_IFLNK) {
			return "", errs.Invalidf("workspace must not be a symbolic link: %s", target)
		}
		if !isMode(metadata.Mode, unix.S_IFDIR) || !rootOrSelf(metadata.Uid) {
			return "", errs.Invalidf("workspace is not a root-owned real directory: %s", target)
		}
		if err := retry(func() error { return unix.Chmod(target, 0o700) }); err != nil {
			return "", pathError("chmod", target, err)
		}
	} else if err != nil {
		return "", pathError("mkdir", target, err)
	}
	return ValidateControlRoot(target, false)
}

// EnsureControlDirectory creates (mode 0o700) the missing tail of a control
// directory chain one component at a time relative to the opened parent,
// refuses a created directory that is not root-owned and protected, then
// validates the chain.
func EnsureControlDirectory(path string) (string, error) {
	return ensureControlDirectory(path, 0o700)
}

// EnsureControlParent is EnsureControlDirectory with mode 0o755.
func EnsureControlParent(path string) (string, error) {
	return ensureControlDirectory(path, 0o755)
}

func ensureControlDirectory(path string, mode uint32) (string, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return "", err
	}
	target := p.String()
	if _, err := ValidateControlDirectory(target, true); err != nil {
		return "", err
	}
	existing := p
	var missing []string
	for {
		metadata, err := lstatPath(existing.String())
		if errs.Is(err, errs.NotFound) {
			missing = append(missing, existing.name())
			existing = existing.parent()
			continue
		}
		if err != nil {
			return "", err
		}
		if !isMode(metadata.Mode, unix.S_IFDIR) {
			return "", errs.Invalidf("control path component is not a real directory: %s", existing)
		}
		break
	}
	currentFD, err := openat(unix.AT_FDCWD, existing.String(), dirFlags, 0)
	if err != nil {
		return "", pathError("open", existing.String(), err)
	}
	defer func() { closeFD(currentFD) }()
	for i := len(missing) - 1; i >= 0; i-- {
		component := missing[i]
		switch err := retry(func() error { return unix.Mkdirat(currentFD, component, mode) }); err {
		case nil:
			if err := syncFD(currentFD); err != nil {
				return "", err
			}
		case unix.EEXIST:
		default:
			return "", pathError("mkdir", component, err)
		}
		nextFD, err := openat(currentFD, component, dirFlags, 0)
		if err != nil {
			return "", pathError("open", component, err)
		}
		closeFD(currentFD)
		currentFD = nextFD
		metadata, err := fstat(currentFD)
		if err != nil {
			return "", err
		}
		if !rootOrSelf(metadata.Uid) || groupOrWorldWritable(metadata.Mode) {
			return "", errs.Invalidf("created control directory is not protected: %s", target)
		}
	}
	if err := syncFD(currentFD); err != nil {
		return "", err
	}
	return ValidateControlDirectory(target, false)
}
