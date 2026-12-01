package security

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
)

// tokenHex is secrets.token_hex(n).
func tokenHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("security: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// tempName is the ".NAME.<16 hex>.tmp" name used for atomic publication.
func tempName(name string) string { return "." + name + "." + tokenHex(8) + ".tmp" }

// cleanupTemp is the "finally" of atomic_copy_file and atomic_write_json:
// close the temporary descriptor if still open and unlink the temporary
// name, ignoring only FileNotFoundError. As in Python, an unlink failure
// replaces the result. Python then leaves the parent descriptor open; Go
// closes it.
func cleanupTemp(err *error, fd *int, parentFD int, tmpName string) {
	closeFD(*fd)
	if unlinkErr := unlinkat(parentFD, tmpName, 0); unlinkErr != nil && !isFileNotFound(unlinkErr) {
		*err = unlinkErr
	}
	closeFD(parentFD)
}

// fdWriter writes to a raw descriptor this package owns.
type fdWriter int

func (w fdWriter) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		n, err := unix.Write(int(w), p[written:])
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return written, osError(err)
		}
		written += n
	}
	return written, nil
}

// AtomicCopyOptions are atomic_copy_file's keyword arguments.
type AtomicCopyOptions struct {
	// Mode of the new file before the umask; 0 means Python's default
	// 0o600.
	Mode uint32
	// RequireAbsent publishes with linkat, so an existing (or racing)
	// target is never overwritten: FileExistsError instead.
	RequireAbsent bool
	// OnPublish is on_publish((st_dev, st_ino)), called right after the
	// target name appears and before the parent directory is fsynced.
	OnPublish func(FileIdentity) error
}

// AtomicCopyFile ports security.atomic_copy_file: copy source to a
// temporary file in target's validated control directory, fsync it, then
// publish it under target's name (renameat, or linkat with RequireAbsent)
// and fsync the directory. It returns the published file's identity.
// source is opened by path (following symlinks after an lstat check that
// it is a regular file), as in Python.
func AtomicCopyFile(source, target string, opts AtomicCopyOptions) (identity FileIdentity, err error) {
	mode := opts.Mode
	if mode == 0 {
		mode = 0o600
	}
	src := parsePath(source).String()
	t, err := lexicalAbsolute(target)
	if err != nil {
		return FileIdentity{}, err
	}
	sourceMetadata, err := lstatPath(src)
	if err != nil {
		return FileIdentity{}, err
	}
	if !isMode(sourceMetadata.Mode, unix.S_IFREG) {
		return FileIdentity{}, errs.Value("atomic source is not a regular file: %s", src)
	}
	parent := t.parent().String()
	if _, err := ValidateControlDirectory(parent, ControlDirectoryOptions{}); err != nil {
		return FileIdentity{}, err
	}
	parentFD, err := openat(unix.AT_FDCWD, parent, dirFlags, 0)
	if err != nil {
		return FileIdentity{}, osError(err, parent)
	}
	tmpName := tempName(t.name())
	fd := -1
	defer cleanupTemp(&err, &fd, parentFD, tmpName)

	fd, err = openat(parentFD, tmpName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, mode)
	if err != nil {
		fd = -1
		return FileIdentity{}, osError(err, tmpName)
	}
	if err := copyInto(fd, src); err != nil {
		return FileIdentity{}, err
	}
	if err := syncFD(fd); err != nil {
		return FileIdentity{}, err
	}
	metadata, err := fstat(fd)
	if err != nil {
		return FileIdentity{}, err
	}
	published := identityOf(metadata)
	closeFD(fd)
	fd = -1
	name := t.name()
	if opts.RequireAbsent {
		if err := retryEINTR(func() error { return linkat(parentFD, tmpName, parentFD, name, 0) }); err != nil {
			return FileIdentity{}, osError(err, tmpName, name)
		}
		if opts.OnPublish != nil {
			if err := opts.OnPublish(published); err != nil {
				return FileIdentity{}, err
			}
		}
		if err := unlinkat(parentFD, tmpName, 0); err != nil {
			return FileIdentity{}, err
		}
	} else {
		if err := retryEINTR(func() error { return renameat(parentFD, tmpName, parentFD, name) }); err != nil {
			return FileIdentity{}, osError(err, tmpName, name)
		}
		if opts.OnPublish != nil {
			if err := opts.OnPublish(published); err != nil {
				return FileIdentity{}, err
			}
		}
	}
	if err := syncFD(parentFD); err != nil {
		return FileIdentity{}, err
	}
	return published, nil
}

// copyInto is shutil.copyfileobj(source.open('rb'), output).
func copyInto(fd int, source string) error {
	input, err := os.Open(source)
	if err != nil {
		return errs.FromOS(err)
	}
	defer input.Close()
	if _, err := io.Copy(fdWriter(fd), struct{ io.Reader }{input}); err != nil {
		// Python's read and write errors carry no filename.
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return osError(pathErr.Err)
		}
		return osError(err)
	}
	return nil
}

// AtomicWriteJSON ports security.atomic_write_json: write
// json.dumps(data, ensure_ascii=False, indent=2) + "\n" to a 0600 temporary
// file in path's validated control directory, fsync it, rename it over
// path and fsync the directory.
//
// JSON objects must be *JSONObject (insertion-ordered); a Go map anywhere
// in data is refused with a TypeError, because its key order would differ
// from Python's. See JSONObject for the accepted values.
func AtomicWriteJSON(path string, data any) (err error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return err
	}
	parent := p.parent().String()
	if _, err := ValidateControlDirectory(parent, ControlDirectoryOptions{}); err != nil {
		return err
	}
	parentFD, err := openat(unix.AT_FDCWD, parent, dirFlags, 0)
	if err != nil {
		return osError(err, parent)
	}
	tmpName := tempName(p.name())
	fd := -1
	defer cleanupTemp(&err, &fd, parentFD, tmpName)

	fd, err = openat(parentFD, tmpName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		fd = -1
		return osError(err, tmpName)
	}
	payload, err := dumpJSON(data)
	if err != nil {
		return err
	}
	if _, err := fdWriter(fd).Write(payload); err != nil {
		return err
	}
	if err := syncFD(fd); err != nil {
		return err
	}
	closeFD(fd)
	fd = -1
	if err := retryEINTR(func() error { return renameat(parentFD, tmpName, parentFD, p.name()) }); err != nil {
		return osError(err, tmpName, p.name())
	}
	return syncFD(parentFD)
}
