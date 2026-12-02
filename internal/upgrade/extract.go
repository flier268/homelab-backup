package upgrade

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

// extractAll unpacks a .tar.gz into destination (an existing private
// directory). Python used tarfile's "data" filter; this is a short strict
// equivalent. Any member that is absolute, escapes the destination, is not
// a regular file, directory, symlink or hardlink, or whose link target is
// absolute or leaves the destination, fails the whole extraction. Nothing
// is ever written through a symlink: parent directories are walked with
// Lstat and existing entries are removed before being replaced. Modes lose
// setuid/setgid/sticky and group/other write; ownership and times are
// ignored.
func extractAll(archivePath, destination string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	zr, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("release archive is not a gzip file: %w", err)
	}
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading release archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue // git archive's commit-id header
		}
		if err := extractMember(hdr, tr, destination); err != nil {
			return fmt.Errorf("unsafe or invalid archive member %q: %w", hdr.Name, err)
		}
	}
}

// cleanMember returns the destination-relative form of a member or link
// path, or an error if it is absolute or leaves the destination.
func cleanMember(name string) (string, error) {
	if path.IsAbs(name) {
		return "", errors.New("absolute path")
	}
	clean := path.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errors.New("path escapes the destination")
	}
	return clean, nil
}

func extractMember(hdr *tar.Header, data io.Reader, destination string) error {
	name, err := cleanMember(hdr.Name)
	if err != nil {
		return err
	}
	if name == "." {
		if hdr.Typeflag == tar.TypeDir {
			return nil
		}
		return errors.New("member names the destination itself")
	}
	if hdr.Typeflag == tar.TypeDir {
		return ensureDirs(destination, name)
	}
	if err := ensureDirs(destination, path.Dir(name)); err != nil {
		return err
	}
	target := filepath.Join(destination, filepath.FromSlash(name))

	var linkSource string
	switch hdr.Typeflag {
	case tar.TypeReg:
	case tar.TypeSymlink:
		// A symlink's target is relative to the link's directory.
		if path.IsAbs(hdr.Linkname) {
			return fmt.Errorf("symlink target %q is absolute", hdr.Linkname)
		}
		if _, err := cleanMember(path.Join(path.Dir(name), hdr.Linkname)); err != nil {
			return fmt.Errorf("symlink target %q: %w", hdr.Linkname, err)
		}
	case tar.TypeLink:
		// A hardlink's target is relative to the archive root.
		source, err := cleanMember(hdr.Linkname)
		if err != nil {
			return fmt.Errorf("hardlink target %q: %w", hdr.Linkname, err)
		}
		linkSource = filepath.Join(destination, filepath.FromSlash(source))
	default:
		return fmt.Errorf("unsupported member type %q", hdr.Typeflag)
	}
	// Replace, never follow, whatever is already there.
	if _, err := os.Lstat(target); err == nil {
		if err := os.Remove(target); err != nil {
			return err
		}
	}
	switch hdr.Typeflag {
	case tar.TypeSymlink:
		return os.Symlink(hdr.Linkname, target)
	case tar.TypeLink:
		return os.Link(linkSource, target)
	}
	return writeFile(target, hdr, data)
}

func writeFile(target string, hdr *tar.Header, data io.Reader) (err error) {
	// Mode: no setuid/setgid/sticky, no group/other write; the owner can
	// always read and write. Chmod explicitly so umask does not matter.
	mode := os.FileMode(hdr.Mode)&0o755 | 0o600
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
	}()
	if _, err := io.Copy(out, data); err != nil {
		return err
	}
	return out.Chmod(mode)
}

// ensureDirs creates the relative directory path below root one component
// at a time, refusing to pass through a symlink or a non-directory.
func ensureDirs(root, rel string) error {
	current := root
	for _, part := range strings.Split(rel, "/") {
		if part == "." || part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := os.Mkdir(current, 0o755); err != nil {
				return err
			}
		case err != nil:
			return err
		case !info.IsDir():
			return fmt.Errorf("%q is not a directory (symlinks are never followed)", part)
		}
	}
	return nil
}
