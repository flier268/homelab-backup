package configops

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// fsync is the test seam for os.fsync.
var fsync = unix.Fsync

// configMember is one file of the configuration bundle: its archive member
// name and its path below /etc/homelab-backup. An optional member is
// bundled only when the live file exists (rclone.conf is needed only for
// rclone: repositories, repository.env only for credential-taking backends).
type configMember struct {
	archive, installed string
	optional           bool
}

var configMembers = []configMember{
	{"configs/restic-password", "restic-password", false},
	{"configs/rclone.conf", "rclone/rclone.conf", true},
	{"configs/config.yaml", "config.yaml", false},
	{"configs/repository.env", "repository.env", true},
}

// exists reports whether path exists without following a leaf symlink.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func osErr(op, path string, err error) error {
	return errs.FromOS(&os.PathError{Op: op, Path: path, Err: err})
}

// PublishArchive installs the ciphertext at source as
// archive, mode "create" (must not exist) or "replace" (must be a regular
// file of the effective user). The new file is written beside the archive,
// fsynced and linked or renamed into place; a hard link keeps the old
// archive so a failed directory sync can be rolled back. If the rollback
// itself fails the state is uncertain and the exit status is 75.
// failAfterPublish injects a late failure for tests.
func PublishArchive(source, archive, mode string, failAfterPublish bool) (err error) {
	dir, name := filepath.Dir(archive), filepath.Base(archive)
	dirFD, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return osErr("open", dir, err)
	}
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	token := hex.EncodeToString(random)
	temporary := "." + name + ".next." + token
	rollback := "." + name + ".rollback." + token
	defer func() {
		for _, candidate := range []string{temporary, rollback} {
			if e := unix.Unlinkat(dirFD, candidate, 0); e != nil && e != unix.ENOENT && err == nil {
				err = osErr("unlink", candidate, e)
			}
		}
		unix.Close(dirFD)
	}()

	switch mode {
	case "replace":
		if err := checkExisting(dirFD, name, archive); err != nil {
			return err
		}
	case "create":
		var st unix.Stat_t
		if e := unix.Fstatat(dirFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); e == nil {
			return exit("output already exists: %s", archive)
		} else if e != unix.ENOENT {
			return osErr("stat", name, e)
		}
	default:
		return exit("invalid archive publication mode: %s", mode)
	}

	if err := copyInto(dirFD, temporary, source); err != nil {
		return err
	}
	if mode == "replace" {
		if e := unix.Linkat(dirFD, name, dirFD, rollback, 0); e != nil {
			return osErr("link", name, e)
		}
		if e := unix.Renameat(dirFD, temporary, dirFD, name); e != nil {
			return osErr("rename", temporary, e)
		}
	} else {
		if e := unix.Linkat(dirFD, temporary, dirFD, name, 0); e != nil {
			return osErr("link", temporary, e)
		}
		if e := unix.Unlinkat(dirFD, temporary, 0); e != nil {
			return osErr("unlink", temporary, e)
		}
	}
	publicationErr := errs.New(errs.OS, "injected late publication failure")
	if !failAfterPublish {
		if publicationErr = fsyncErr(dirFD); publicationErr == nil {
			return nil
		}
	}
	var rollbackErr error
	if mode == "replace" {
		if e := unix.Renameat(dirFD, rollback, dirFD, name); e != nil {
			rollbackErr = osErr("rename", rollback, e)
		}
	} else if e := unix.Unlinkat(dirFD, name, 0); e != nil {
		rollbackErr = osErr("unlink", name, e)
	}
	if rollbackErr == nil {
		rollbackErr = fsyncErr(dirFD)
	}
	if rollbackErr != nil {
		fmt.Fprintf(stdio.Err, "ERROR: archive publication state is uncertain: %v\n", rollbackErr)
		return errs.Exit(75)
	}
	return publicationErr
}

func fsyncErr(fd int) error {
	if err := fsync(fd); err != nil {
		return errs.FromOS(os.NewSyscallError("fsync", err))
	}
	return nil
}

func checkExisting(dirFD int, name, archive string) error {
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return osErr("open", name, err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return osErr("fstat", name, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return exit("encrypted archive is not a regular file: %s", archive)
	}
	if int(st.Uid) != geteuid() {
		return exit("encrypted archive is not owned by the output user: %s", archive)
	}
	return nil
}

func copyInto(dirFD int, temporary, source string) error {
	in, err := os.Open(source)
	if err != nil {
		return errs.FromOS(err)
	}
	defer in.Close()
	fd, err := unix.Openat(dirFD, temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return osErr("open", temporary, err)
	}
	// The *os.File owns fd: closing it with unix.Close as well would let
	// the File's finalizer close the number again later, by then possibly
	// another file of this process (config backup runs publication
	// in-process).
	out := os.NewFile(uintptr(fd), temporary)
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return errs.FromOS(err)
	}
	return fsyncErr(fd)
}

// BundleOptions are publish_bundle's keyword arguments. FailAfter and
// FailAfterCommit inject failures for tests.
type BundleOptions struct {
	OwnerUID, OwnerGID int
	FailAfter          bool
	FailAfterCommit    bool
}

func validateBundleDirectory(path string, o BundleOptions) error {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return osErr("lstat", path, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return exit("config control path is not a real directory: %s", path)
	}
	if int(st.Uid) != o.OwnerUID || int(st.Gid) != o.OwnerGID {
		return exit("config control directory has the wrong owner: %s", path)
	}
	if st.Mode&0o022 != 0 {
		return exit("config control directory is writable by other users: %s", path)
	}
	return nil
}

func fsyncPath(path string, directory bool) error {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return osErr("open", path, err)
	}
	defer unix.Close(fd)
	return fsyncErr(fd)
}

// PublishBundle installs the three config members of
// sourceRoot/configs as a complete new generation of targetRoot. The new
// directory is built beside the target, then swapped in with an atomic
// rename (RENAME_EXCHANGE when a target exists, so the old generation is the
// retired directory afterwards). Stale ".NAME.restore.next.*" and
// ".NAME.restore.retired.*" directories are removed first. Any failure
// before the swap leaves the old target untouched; a failed sync after the
// swap only warns on stderr.
func PublishBundle(sourceRoot, targetRoot string, o BundleOptions) (err error) {
	parent, base := filepath.Dir(targetRoot), filepath.Base(targetRoot)
	if err := validateBundleDirectory(parent, o); err != nil {
		return err
	}
	nextPrefix := "." + base + ".restore.next."
	retiredPrefix := "." + base + ".restore.retired."
	entries, err := os.ReadDir(parent)
	if err != nil {
		return errs.FromOS(err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), nextPrefix) && !strings.HasPrefix(e.Name(), retiredPrefix) {
			continue
		}
		stale := filepath.Join(parent, e.Name())
		var st unix.Stat_t
		if err := unix.Lstat(stale, &st); err != nil {
			return osErr("lstat", stale, err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || int(st.Uid) != o.OwnerUID {
			return exit("unsafe stale config generation: %s", stale)
		}
		if err := os.RemoveAll(stale); err != nil {
			return errs.FromOS(err)
		}
	}
	if err := fsyncPath(parent, true); err != nil {
		return err
	}

	generation, err := os.MkdirTemp(parent, nextPrefix+"*")
	if err != nil {
		return errs.FromOS(err)
	}
	committed := false
	defer func() {
		if _, e := os.Lstat(generation); e != nil {
			return
		}
		if !committed {
			if e := os.RemoveAll(generation); e != nil && err == nil {
				err = errs.FromOS(e)
			} else if e := fsyncPath(parent, true); e != nil && err == nil {
				err = e
			}
			return
		}
		if e := os.RemoveAll(generation); e != nil {
			fmt.Fprintf(stdio.Err, "WARNING: could not remove retired plaintext config generation %s: %v\n", generation, e)
		} else if e := fsyncPath(parent, true); e != nil {
			fmt.Fprintf(stdio.Err, "WARNING: could not remove retired plaintext config generation %s: %v\n", generation, e)
		}
	}()

	if err := os.MkdirAll(filepath.Join(generation, "rclone"), 0o700); err != nil {
		return errs.FromOS(err)
	}
	for _, member := range configMembers {
		source := filepath.Join(sourceRoot, member.archive)
		if member.optional && !exists(source) {
			continue
		}
		staged := filepath.Join(generation, member.installed)
		if err := copyFile(source, staged); err != nil {
			return err
		}
		if err := os.Chown(staged, o.OwnerUID, o.OwnerGID); err != nil {
			return errs.FromOS(err)
		}
		if err := os.Chmod(staged, 0o600); err != nil {
			return errs.FromOS(err)
		}
		if err := fsyncPath(staged, false); err != nil {
			return err
		}
	}
	for _, dir := range []string{filepath.Join(generation, "rclone"), generation} {
		if err := os.Chown(dir, o.OwnerUID, o.OwnerGID); err != nil {
			return errs.FromOS(err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return errs.FromOS(err)
		}
		if err := fsyncPath(dir, true); err != nil {
			return err
		}
	}
	if o.FailAfter {
		return errs.Failedf("injected configuration publication failure")
	}

	if _, e := os.Lstat(targetRoot); e == nil {
		if err := validateBundleDirectory(targetRoot, o); err != nil {
			return err
		}
		if err := validateBundleDirectory(filepath.Join(targetRoot, "rclone"), o); err != nil {
			return err
		}
		for _, member := range configMembers {
			target := filepath.Join(targetRoot, member.installed)
			var st unix.Stat_t
			if err := unix.Lstat(target, &st); err != nil {
				if member.optional && errors.Is(err, unix.ENOENT) {
					continue
				}
				return osErr("lstat", target, err)
			}
			if st.Mode&unix.S_IFMT != unix.S_IFREG {
				return errs.Failedf("refusing non-regular config target: %s", target)
			}
		}
		retired := filepath.Join(parent, retiredPrefix+strings.TrimPrefix(filepath.Base(generation), nextPrefix))
		if err := os.Rename(generation, retired); err != nil {
			return errs.FromOS(err)
		}
		generation = retired
		if err := fsyncPath(parent, true); err != nil {
			return err
		}
		if e := unix.Renameat2(unix.AT_FDCWD, generation, unix.AT_FDCWD, targetRoot, unix.RENAME_EXCHANGE); e != nil {
			return errs.FromOS(os.NewSyscallError("renameat2", e))
		}
	} else if err := os.Rename(generation, targetRoot); err != nil {
		return errs.FromOS(err)
	}
	committed = true
	e := error(nil)
	if o.FailAfterCommit {
		e = errs.New(errs.OS, "injected post-commit directory sync failure")
	} else {
		e = fsyncPath(parent, true)
	}
	if e != nil {
		fmt.Fprintf(stdio.Err, "WARNING: config generation was published, but its parent directory could not be synced: %v\n", e)
	}
	return nil
}

func copyFile(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return errs.FromOS(err)
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return errs.FromOS(err)
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return errs.FromOS(err)
}
