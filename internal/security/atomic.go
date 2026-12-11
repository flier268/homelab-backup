package security

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
)

// AtomicCopyOptions tune AtomicCopyFile.
type AtomicCopyOptions struct {
	// RequireAbsent publishes with linkat, so an existing (or racing)
	// target is never overwritten: Exists instead of renameat.
	RequireAbsent bool
	// OnPublish is called with the published file's identity right after
	// the target name appears and before the parent directory is fsynced.
	OnPublish func(FileIdentity) error
	// ProtectedSourceMode publishes the file with the opened source's
	// permission bits masked by ProtectedControlMode and with the source's
	// modification time, instead of 0600 and the current time. Both are
	// applied to the temporary file before it is published, so the target
	// name never shows other metadata. Owner and group are the process's
	// effective IDs (root:root for a root restore), even in a setgid
	// directory.
	ProtectedSourceMode bool
}

// ProtectedControlMode is the mask ProtectedSourceMode applies: no group or
// other write (control file validation refuses those) and no setuid,
// setgid or sticky bit.
const ProtectedControlMode = 0o755

// AtomicCopyFile copies source (a regular
// file, checked with lstat and then opened by path) to a 0600
// temporary file in target's validated control directory, fsync it,
// publish it under target's name and fsync the directory. It returns the
// published file's identity.
func AtomicCopyFile(source, target string, opts AtomicCopyOptions) (FileIdentity, error) {
	st, err := lstatPath(source)
	if err != nil {
		return FileIdentity{}, err
	}
	if !isMode(st.Mode, unix.S_IFREG) {
		return FileIdentity{}, errs.Invalidf("atomic source is not a regular file: %s", source)
	}
	var identity FileIdentity
	err = publish(target, func(fd int) error {
		input, err := os.Open(source)
		if err != nil {
			return err
		}
		defer input.Close()
		if _, err := io.Copy(fdWriter(fd), struct{ io.Reader }{input}); err != nil || !opts.ProtectedSourceMode {
			return err
		}
		// After the last write, which would update the mtime again.
		src, err := fstat(int(input.Fd()))
		if err != nil {
			return err
		}
		// The group too: a setgid parent would otherwise lend its group to
		// a file that may now be group-readable.
		if err := retry(func() error { return unix.Fchown(fd, os.Geteuid(), os.Getegid()) }); err != nil {
			return pathError("chown", target, err)
		}
		if err := retry(func() error { return unix.Fchmod(fd, src.Mode&ProtectedControlMode) }); err != nil {
			return pathError("chmod", target, err)
		}
		times := []unix.Timespec{{Nsec: unix.UTIME_OMIT}, src.Mtim}
		return pathError("utime", target, retry(func() error {
			return unix.UtimesNanoAt(unix.AT_FDCWD, "/proc/self/fd/"+strconv.Itoa(fd), times, 0)
		}))
	}, func(id FileIdentity) error {
		identity = id
		if opts.OnPublish != nil {
			return opts.OnPublish(id)
		}
		return nil
	}, opts.RequireAbsent)
	return identity, err
}

// AtomicWriteJSON writes data as indented
// JSON with a trailing newline (HTML characters not escaped) to a 0600
// temporary file in path's validated control directory, fsync it, rename
// it over path and fsync the directory. Key order and number spelling may
// differ from earlier releases. Integers
// must reach this function as Go integers or json.Number (see ReadJSON),
// not as float64 values of more than 2**53.
func AtomicWriteJSON(path string, data any) error {
	var payload bytes.Buffer
	encoder := json.NewEncoder(&payload)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(data); err != nil {
		return errs.Errorf(errs.WrongType, "cannot encode %s: %w", path, err)
	}
	return publish(path, func(fd int) error {
		_, err := fdWriter(fd).Write(payload.Bytes())
		return err
	}, nil, false)
}

// AtomicWriteFile writes data to a 0600 temporary file (owned by the
// effective user) in path's validated control directory, fsyncs it, renames
// it over path and fsyncs the directory, so readers see either the old or
// the new content.
func AtomicWriteFile(path string, data []byte) error {
	return publish(path, func(fd int) error {
		_, err := fdWriter(fd).Write(data)
		return err
	}, nil, false)
}

// AtomicCreateFile is AtomicWriteFile for a path that must not exist yet:
// it publishes with linkat, so an existing (or racing) file is never
// replaced and the error is Exists.
func AtomicCreateFile(path string, data []byte) error {
	return publish(path, func(fd int) error {
		_, err := fdWriter(fd).Write(data)
		return err
	}, nil, true)
}

// ReadJSON decodes one JSON document into v. Numbers decoded into
// interface values become json.Number, so integers keep their exact value
// and stay integers through a load-modify-save cycle (callers validate
// several fields as integers). Trailing data is an error.
// Errors are InvalidJSON (an Invalid).
func ReadJSON(data []byte, v any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(v); err != nil {
		return errs.Errorf(errs.InvalidJSON, "invalid JSON: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errs.New(errs.InvalidJSON, "invalid JSON: extra data after the document")
	}
	return nil
}

// publish is the shared core of AtomicCopyFile, AtomicWriteJSON and
// AtomicWriteFile:
// validate target's parent as a control directory, write a new
// ".NAME.<hex>.tmp" file there with O_EXCL|O_NOFOLLOW, fsync it, publish
// it by renameat (or linkat when requireAbsent), call published, and fsync
// the parent. The temporary name is always removed.
func publish(target string, write func(fd int) error, published func(FileIdentity) error, requireAbsent bool) (err error) {
	t, err := lexicalAbsolute(target)
	if err != nil {
		return err
	}
	parent, name := t.parent().String(), t.name()
	if _, err := ValidateControlDirectory(parent, false); err != nil {
		return err
	}
	parentFD, err := openat(unix.AT_FDCWD, parent, dirFlags, 0)
	if err != nil {
		return pathError("open", parent, err)
	}
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	tmpName := "." + name + "." + hex.EncodeToString(random) + ".tmp"
	defer func() {
		// Only NotFound is ignored; any other unlink failure
		// replaces the result.
		if unlinkErr := unlinkat(parentFD, tmpName, 0); unlinkErr != nil && !errs.Is(unlinkErr, errs.NotFound) {
			err = unlinkErr
		}
		closeFD(parentFD)
	}()

	fd, err := openat(parentFD, tmpName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return pathError("open", tmpName, err)
	}
	err = write(fd)
	if err == nil {
		err = syncFD(fd)
	}
	var st unix.Stat_t
	if err == nil {
		st, err = fstat(fd)
	}
	closeFD(fd)
	if err != nil {
		return err
	}
	if requireAbsent {
		err = pathError("link", target, retry(func() error { return linkat(parentFD, tmpName, parentFD, name, 0) }))
	} else {
		err = pathError("rename", target, retry(func() error { return renameat(parentFD, tmpName, parentFD, name) }))
	}
	if err != nil {
		return err
	}
	if published != nil {
		if err := published(identityOf(st)); err != nil {
			return err
		}
	}
	if requireAbsent {
		// Drop the second link before the parent fsync makes it durable.
		if err := unlinkat(parentFD, tmpName, 0); err != nil {
			return err
		}
	}
	return syncFD(parentFD)
}

// fdWriter writes to a raw descriptor this package owns.
type fdWriter int

func (w fdWriter) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		var n int
		if err := retry(func() (err error) { n, err = unix.Write(int(w), p[written:]); return err }); err != nil {
			return written, pathError("write", "", err)
		}
		written += n
	}
	return written, nil
}
