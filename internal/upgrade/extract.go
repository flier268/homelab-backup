package upgrade

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"syscall"

	"github.com/flier268/homelab-backup/internal/errs"
)

// This file ports what upgrade._extract relies on:
//
//	tarfile.open(path, mode='r:gz').extractall(dest, filter='data')
//
// Go's archive/tar only parses archives, so the "data" filter
// (tarfile.data_filter -> _get_filtered_attrs with for_data=True) and the
// extraction behaviour of TarFile._extract_member are reproduced here from
// the CPython 3.15 sources. Names of Python entities are given in comments.

// The tarfile exception classes extraction can raise. TarError is what
// "except (OSError, tarfile.TarError)" in upgrade() catches; FilterError and
// its subclasses are the data filter's rejections.
var (
	TarError     = errs.NewKind("TarError", errs.Exception)
	ReadError    = errs.NewKind("ReadError", TarError)
	FilterError  = errs.NewKind("FilterError", TarError)
	ExtractError = errs.NewKind("ExtractError", TarError)

	AbsolutePathError           = errs.NewKind("AbsolutePathError", FilterError)
	OutsideDestinationError     = errs.NewKind("OutsideDestinationError", FilterError)
	SpecialFileError            = errs.NewKind("SpecialFileError", FilterError)
	AbsoluteLinkError           = errs.NewKind("AbsoluteLinkError", FilterError)
	LinkOutsideDestinationError = errs.NewKind("LinkOutsideDestinationError", FilterError)
)

// memberKind is the part of the tar type flag the filter distinguishes.
type memberKind int

const (
	kindRegular memberKind = iota // REGULAR_TYPES: '0', '\0', '7', 'S'
	kindDir
	kindSymlink
	kindHardlink
	kindOther // fifo, devices, anything else
)

func kindOf(typeflag byte) memberKind {
	switch typeflag {
	case tar.TypeReg, tar.TypeRegA, tar.TypeCont, tar.TypeGNUSparse:
		return kindRegular
	case tar.TypeDir:
		return kindDir
	case tar.TypeSymlink:
		return kindSymlink
	case tar.TypeLink:
		return kindHardlink
	}
	return kindOther
}

// memberName is TarInfo.name: tarfile strips trailing slashes from the
// names of directories.
func memberName(hdr *tar.Header) string {
	if kindOf(hdr.Typeflag) == kindDir {
		return strings.TrimRight(hdr.Name, "/")
	}
	return hdr.Name
}

// filtered is the TarInfo the data filter returns: the (possibly adjusted)
// name and linkname and the mode to apply. hasMode is false where the
// filter sets mode None (directories, symlinks): nothing is chmod'ed then.
type filtered struct {
	kind     memberKind
	name     string
	linkname string
	mode     os.FileMode
	hasMode  bool
}

// dataFilter ports tarfile._get_filtered_attrs(member, dest_path,
// for_data=True). dest must already be a real path (dest_path =
// os.path.realpath(dest_path, strict=ALLOW_MISSING)).
func dataFilter(hdr *tar.Header, dest string) (*filtered, error) {
	orig := memberName(hdr)
	kind := kindOf(hdr.Typeflag)
	out := &filtered{kind: kind, name: orig, linkname: hdr.Linkname}

	// Strip leading / from names: absolute members are confined, not
	// rejected. (The os.path.isabs check after stripping can only fire on
	// Windows drive paths.)
	name := orig
	if strings.HasPrefix(name, "/") {
		name = strings.TrimLeft(name, "/")
	}
	// A name that leaves the destination part-way through would create
	// directories outside it even if the resolved path stays inside, so
	// names containing ".." are replaced by their normalised form.
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			if normalized := normpath(name); normalized != name {
				name = normalized
			}
			break
		}
	}
	out.name = name

	targetPath, err := realpathAllowMissing(pathJoin(dest, name))
	if err != nil {
		return nil, err
	}
	if !within(targetPath, dest) {
		return nil, errs.Errorf(OutsideDestinationError,
			"%s would be extracted to %s, which is outside the destination",
			errs.PyRepr(orig), errs.PyRepr(targetPath))
	}

	// Limit permissions: no high bits, no group/other write.
	mode := os.FileMode(hdr.Mode & 0o755)
	switch kind {
	case kindRegular, kindHardlink:
		if mode&0o100 == 0 {
			mode &^= 0o111 // not executable by the owner: clear all x bits
		}
		mode |= 0o600 // the owner can always read and write
		out.mode, out.hasMode = mode, true
	case kindDir, kindSymlink:
		// mode is ignored (None)
	default:
		return nil, errs.Errorf(SpecialFileError, "%s is a special file", errs.PyRepr(orig))
	}
	// Ownership is ignored for "data" (uid/gid/uname/gname None), so no
	// chown is ever performed.

	if kind == kindHardlink || kind == kindSymlink {
		if strings.HasPrefix(hdr.Linkname, "/") {
			return nil, errs.Errorf(AbsoluteLinkError,
				"%s is a link to an absolute path", errs.PyRepr(orig))
		}
		// A link that resolves to the destination itself would replace it
		// with a (sym)link and redirect every later member.
		if targetPath == dest {
			return nil, errs.Errorf(OutsideDestinationError,
				"%s would be extracted to %s, which is outside the destination",
				errs.PyRepr(orig), errs.PyRepr(targetPath))
		}
		normalized := normpath(hdr.Linkname)
		out.linkname = normalized
		var linkTarget string
		if kind == kindSymlink {
			// The symlink is created at name with trailing separators
			// stripped, so its target is relative to the directory
			// containing that path.
			linkDir := dirname(strings.TrimRight(name, "/"))
			linkTarget = pathJoin(dest, linkDir, normalized)
		} else {
			linkTarget = pathJoin(dest, normalized)
		}
		linkTarget, err = realpathAllowMissing(linkTarget)
		if err != nil {
			return nil, err
		}
		if !within(linkTarget, dest) {
			return nil, errs.Errorf(LinkOutsideDestinationError,
				"%s would link to %s, which is outside the destination",
				errs.PyRepr(orig), errs.PyRepr(linkTarget))
		}
	}
	return out, nil
}

// within is os.path.commonpath([target, dest]) == dest for real paths.
func within(target, dest string) bool {
	if target == dest {
		return true
	}
	return strings.HasPrefix(target, strings.TrimRight(dest, "/")+"/")
}

// extractAll ports tarfile.open(archive, 'r:gz').extractall(dest,
// filter='data') with the default errorlevel 1: filter rejections and OS
// errors abort the extraction (members before the bad one stay on disk),
// failures to set modes and times are ignored.
func extractAll(archivePath, destination string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return errs.FromOS(err)
	}
	defer file.Close()
	zr, err := gzip.NewReader(file)
	if err != nil {
		return errs.New(ReadError, "not a gzip file")
	}
	tr := tar.NewReader(zr)

	destReal, err := realpathAllowMissing(destination)
	if err != nil {
		return err
	}
	var directories []*tar.Header
	first := true
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if (errors.Is(err, tar.ErrHeader) || errors.Is(err, io.ErrUnexpectedEOF)) && !first {
				// next() stops quietly at an invalid or truncated header
				// that is not the first.
				break
			}
			return readFailure(err, first)
		}
		first = false
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue // consumed by tarfile, never returned as a member
		}
		member, err := dataFilter(hdr, destReal)
		if err != nil {
			return err
		}
		if member.kind == kindDir {
			directories = append(directories, hdr)
		}
		if err := extractMember(member, hdr, tr, destination); err != nil {
			return err
		}
	}

	// Set mtime on directories afterwards, deepest (by name) first,
	// re-applying the filter against the current file system.
	sort.SliceStable(directories, func(i, j int) bool {
		return memberName(directories[i]) > memberName(directories[j])
	})
	for _, hdr := range directories {
		member, err := dataFilter(hdr, destReal)
		if err != nil {
			continue // _log_no_directory_fixup
		}
		dirpath := pathJoin(destination, member.name)
		info, err := os.Lstat(dirpath)
		if err != nil || !info.IsDir() {
			continue
		}
		// chown is a no-op for data; chmod has mode None.
		_ = os.Chtimes(dirpath, hdr.ModTime, hdr.ModTime) // utime; ExtractError is non-fatal
	}
	return nil
}

// readFailure maps a failure to read the next header to tarfile's
// ReadError texts.
func readFailure(err error, first bool) error {
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errs.New(ReadError, "unexpected end of data")
	case errors.Is(err, tar.ErrHeader):
		return errs.New(ReadError, "invalid header")
	}
	return errs.New(ReadError, err.Error())
}

// extractMember ports TarFile._extract_one/_extract_member for a filtered
// member. Errors from the OS are fatal (OSError); chmod and utime failures
// are not.
func extractMember(member *filtered, hdr *tar.Header, data io.Reader, destination string) error {
	targetPath := strings.TrimRight(pathJoin(destination, member.name), "/")
	if targetPath == "" {
		targetPath = "/"
	}
	// Create all upper directories with default permissions.
	if upper := dirname(targetPath); upper != "" {
		if _, err := os.Stat(upper); err != nil {
			if err := os.MkdirAll(upper, 0o777); err != nil {
				return errs.FromOS(err)
			}
		}
	}

	switch member.kind {
	case kindRegular:
		if err := makeFile(targetPath, hdr.Size, data); err != nil {
			return err
		}
	case kindDir:
		// makedir: mode None, so the default mode (umask applies).
		if err := os.Mkdir(targetPath, 0o777); err != nil {
			if info, statErr := os.Stat(targetPath); !(errors.Is(err, os.ErrExist) && statErr == nil && info.IsDir()) {
				return errs.FromOS(err)
			}
		}
	case kindSymlink:
		if _, err := os.Lstat(targetPath); err == nil {
			if err := os.Remove(targetPath); err != nil {
				return errs.FromOS(err)
			}
		}
		if err := os.Symlink(member.linkname, targetPath); err != nil {
			return errs.FromOS(err)
		}
	case kindHardlink:
		if err := makeHardlink(member, destination, targetPath); err != nil {
			return err
		}
	}

	if member.kind != kindDir {
		// chown: a no-op (uid/gid None). Symlinks get neither chmod nor
		// utime. ExtractError from either is ignored (errorlevel 1).
		if member.kind != kindSymlink {
			if member.hasMode {
				_ = os.Chmod(targetPath, member.mode)
			}
			_ = os.Chtimes(targetPath, hdr.ModTime, hdr.ModTime)
		}
	}
	return nil
}

// makeFile ports TarFile.makefile: open(path, "wb") (which follows a
// symlink at path) and copy size bytes.
func makeFile(targetPath string, size int64, data io.Reader) (err error) {
	output, err := os.OpenFile(targetPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return errs.FromOS(err)
	}
	defer func() {
		if closeErr := output.Close(); err == nil && closeErr != nil {
			err = errs.FromOS(closeErr)
		}
	}()
	copied, copyErr := io.Copy(output, io.LimitReader(data, size))
	if copyErr != nil {
		if errors.Is(copyErr, io.ErrUnexpectedEOF) {
			return errs.New(ReadError, "unexpected end of data")
		}
		var pathErr *os.PathError
		if errors.As(copyErr, &pathErr) {
			return errs.FromOS(copyErr)
		}
		var errno syscall.Errno
		if errors.As(copyErr, &errno) {
			return errs.OSErrorFor(errno)
		}
		return errs.New(ReadError, copyErr.Error())
	}
	if copied < size {
		return errs.New(ReadError, "unexpected end of data")
	}
	return nil
}

// makeHardlink ports the hard-link branch of TarFile.makelink_with_filter.
//
// Deviation: CPython falls back to extracting a copy of the earlier archive
// member when the link target does not exist on disk. Go has no random
// access to a gzip stream, so this reports the KeyError CPython raises when
// the member is not found instead (see the package tests and the port notes).
func makeHardlink(member *filtered, destination, targetPath string) error {
	linkTarget := pathJoin(destination, member.linkname)
	if _, err := os.Stat(linkTarget); err == nil {
		if _, err := os.Lstat(targetPath); err == nil {
			if err := os.Remove(targetPath); err != nil {
				return errs.FromOS(err)
			}
		}
		if err := os.Link(linkTarget, targetPath); err != nil {
			return errs.FromOS(err)
		}
		return nil
	}
	return errs.New(errs.KeyError, errs.PyRepr(fmt.Sprintf("linkname %s not found", errs.PyRepr(member.linkname))))
}

// realpathAllowMissing is os.path.realpath(path,
// strict=os.path.ALLOW_MISSING) for an absolute path: symlinks are
// followed, missing components are kept as they are, and any other lstat
// error (for example ENOTDIR) is raised.
func realpathAllowMissing(path string) (string, error) {
	pending := splitComponents(path)
	var resolved []string
	links := 0
	for len(pending) > 0 {
		component := pending[0]
		pending = pending[1:]
		switch component {
		case "", ".":
			continue
		case "..":
			if len(resolved) > 0 {
				resolved = resolved[:len(resolved)-1]
			}
			continue
		}
		candidate := "/" + strings.Join(append(append([]string(nil), resolved...), component), "/")
		info, err := os.Lstat(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				resolved = append(resolved, component)
				continue
			}
			return "", errs.FromOS(err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved = append(resolved, component)
			continue
		}
		links++
		if links > 40 {
			return "", errs.OSErrorFor(syscall.ELOOP, candidate)
		}
		target, err := os.Readlink(candidate)
		if err != nil {
			return "", errs.FromOS(err)
		}
		if strings.HasPrefix(target, "/") {
			resolved = nil
		}
		pending = append(splitComponents(target), pending...)
	}
	return "/" + strings.Join(resolved, "/"), nil
}

func splitComponents(path string) []string { return strings.Split(path, "/") }

// pathJoin is os.path.join for relative tails: empty parts are skipped and
// the result is not cleaned.
func pathJoin(base string, parts ...string) string {
	out := base
	for _, part := range parts {
		switch {
		case part == "":
		case strings.HasPrefix(part, "/"):
			out = part
		case out == "" || strings.HasSuffix(out, "/"):
			out += part
		default:
			out += "/" + part
		}
	}
	if len(parts) > 0 && parts[len(parts)-1] == "" && out != "" && !strings.HasSuffix(out, "/") {
		out += "/"
	}
	return out
}

// dirname is os.path.dirname.
func dirname(path string) string {
	head := path[:strings.LastIndex(path, "/")+1]
	if head != "" && strings.Trim(head, "/") != "" {
		head = strings.TrimRight(head, "/")
	}
	return head
}

// normpath is os.path.normpath (posixpath).
func normpath(path string) string {
	if path == "" {
		return "."
	}
	initialSlashes := 0
	if strings.HasPrefix(path, "/") {
		initialSlashes = 1
		if strings.HasPrefix(path, "//") && !strings.HasPrefix(path, "///") {
			initialSlashes = 2
		}
	}
	var comps []string
	for _, comp := range strings.Split(path, "/") {
		if comp == "" || comp == "." {
			continue
		}
		if comp != ".." || (initialSlashes == 0 && len(comps) == 0) ||
			(len(comps) > 0 && comps[len(comps)-1] == "..") {
			comps = append(comps, comp)
		} else if len(comps) > 0 {
			comps = comps[:len(comps)-1]
		}
	}
	out := strings.Join(comps, "/")
	if initialSlashes > 0 {
		out = strings.Repeat("/", initialSlashes) + out
	}
	if out == "" {
		return "."
	}
	return out
}
