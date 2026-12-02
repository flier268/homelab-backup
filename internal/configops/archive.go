package configops

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
)

// The commands in this file replace the inline python3 snippets that
// backup-configs.sh and restore-configs.sh used to run, so a host needs no
// Python interpreter. Each keeps the snippet's checks and ERROR: messages.

const (
	mib = 1024 * 1024
	// memberLimit is the per-member cap of a config archive.
	memberLimit = 16 * mib
)

// openLimited opens the regular file input, refusing anything that is not
// a regular file (the final component is not followed and a FIFO does not
// block) or that is larger than maximum.
func openLimited(input string, maximum int64, notRegular, tooLarge func() error) (*os.File, error) {
	fd, err := unix.Open(input, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, osErr("open", input, err)
	}
	source := os.NewFile(uintptr(fd), input)
	info, err := source.Stat()
	if err != nil {
		source.Close()
		return nil, errs.FromOS(err)
	}
	if !info.Mode().IsRegular() {
		source.Close()
		return nil, notRegular()
	}
	if info.Size() > maximum {
		source.Close()
		return nil, tooLarge()
	}
	return source, nil
}

// copyLimited copies source to out and fails when it grows beyond maximum
// while being read.
func copyLimited(source io.Reader, out io.Writer, maximum int64, tooLarge func() error) error {
	copied, err := io.Copy(out, io.LimitReader(source, maximum+1))
	if err != nil {
		return errs.FromOS(err)
	}
	if copied > maximum {
		return tooLarge()
	}
	return nil
}

// CopyArchive is backup-configs.sh's copy_file_as_user snippet: write the
// encrypted archive at input to out (the script redirects stdout into its
// private work directory), at most maximum bytes.
func CopyArchive(input string, out io.Writer, maximum int64) error {
	tooLarge := func() error { return exit("input file exceeds the %d MiB limit", maximum/mib) }
	source, err := openLimited(input, maximum,
		func() error { return exit("encrypted archive is not a regular file: %s", input) }, tooLarge)
	if err != nil {
		return err
	}
	defer source.Close()
	return copyLimited(source, out, maximum, tooLarge)
}

// CopyUntrusted is restore-configs.sh's copy_untrusted_regular_file
// snippet: copy the regular file input to the new file output (created
// 0600, never through a symlink), at most maximum bytes, and fsync it. As
// in the snippet, a source that grows past the limit while being copied
// leaves a partial output; the script removes its work directory on exit.
func CopyUntrusted(input, output string, maximum int64) (err error) {
	tooLarge := func() error { return exit("input exceeds its size limit") }
	source, err := openLimited(input, maximum,
		func() error { return exit("input is not a regular file: %s", input) }, tooLarge)
	if err != nil {
		return err
	}
	defer source.Close()
	fd, err := unix.Open(output, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return osErr("open", output, err)
	}
	out := os.NewFile(uintptr(fd), output)
	defer func() {
		if closeErr := out.Close(); err == nil && closeErr != nil {
			err = errs.FromOS(closeErr)
		}
	}()
	if err := copyLimited(source, out, maximum, tooLarge); err != nil {
		return err
	}
	if e := fsync(int(out.Fd())); e != nil {
		return osErr("fsync", output, e)
	}
	return nil
}

// RemoveArchive is backup-configs.sh's remove_archive_as_user snippet:
// unlink archive if it exists, but only when it is a regular file of the
// effective user, then fsync its directory.
func RemoveArchive(archive string) error {
	dir, name := filepath.Dir(archive), filepath.Base(archive)
	dirFD, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return osErr("open", dir, err)
	}
	defer unix.Close(dirFD)
	var st unix.Stat_t
	if err := unix.Fstatat(dirFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == unix.ENOENT {
		return nil
	} else if err != nil {
		return osErr("stat", archive, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != geteuid() {
		return exit("encrypted archive is not an owned regular file: %s", archive)
	}
	if err := unix.Unlinkat(dirFD, name, 0); err != nil {
		return osErr("unlink", archive, err)
	}
	return fsyncErr(dirFD)
}

// openConfigArchive is the validate_archive snippet shared by both
// scripts: exactly the three config members, none larger than 16 MiB, and
// every member readable with a matching CRC.
func openConfigArchive(path string) (*zip.ReadCloser, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return nil, exit("not a valid ZIP archive: %s: %v", path, err)
	}
	names := map[string]bool{}
	for _, f := range archive.File {
		names[f.Name] = true
	}
	expected := true
	for _, m := range configMembers {
		expected = expected && names[m[0]]
	}
	if len(archive.File) != len(configMembers) || len(names) != len(configMembers) || !expected {
		archive.Close()
		return nil, exit("archive contains unexpected or missing files")
	}
	for _, f := range archive.File {
		if f.UncompressedSize64 > memberLimit {
			archive.Close()
			return nil, exit("archive member exceeds the 16 MiB config limit")
		}
	}
	for _, f := range archive.File {
		if err := readMember(f, io.Discard); err != nil {
			archive.Close()
			return nil, exit("archive member is damaged: %s", f.Name)
		}
	}
	return archive, nil
}

// readMember copies one member to out. archive/zip fails the read with
// ErrChecksum on a CRC mismatch and ErrFormat when the data is longer than
// the recorded size.
func readMember(f *zip.File, out io.Writer) error {
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	_, err = io.Copy(out, io.LimitReader(r, memberLimit+1))
	return err
}

// ValidateArchive is backup-configs.sh's validate_archive snippet.
func ValidateArchive(path string) error {
	archive, err := openConfigArchive(path)
	if err != nil {
		return err
	}
	return archive.Close()
}

// ExtractArchive is restore-configs.sh's validate_and_extract_archive
// snippet: validate the archive, then write each known member below
// destination as a new file (never replacing or following anything).
// Files are created 0600 (the snippet used 0666 minus the umask, inside
// the private work directory).
func ExtractArchive(path, destination string) error {
	archive, err := openConfigArchive(path)
	if err != nil {
		return err
	}
	defer archive.Close()
	members := map[string]*zip.File{}
	for _, f := range archive.File {
		members[f.Name] = f
	}
	for _, m := range configMembers {
		target := filepath.Join(destination, filepath.FromSlash(m[0]))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return errs.FromOS(err)
		}
		fd, err := unix.Open(target, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return osErr("open", target, err)
		}
		out := os.NewFile(uintptr(fd), target)
		err = readMember(members[m[0]], out)
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return exit("cannot extract %s: %v", m[0], err)
		}
	}
	return nil
}

// CreateArchive is backup-configs.sh's create_plain_archive snippet: a
// deflated ZIP of sourceRoot/configs/{restic-password,rclone.conf,
// config.yaml} under the member names configs/NAME. The script validates
// the result with validate-archive afterwards.
func CreateArchive(sourceRoot, path string) (err error) {
	fd, err := unix.Open(path, unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return osErr("open", path, err)
	}
	out := os.NewFile(uintptr(fd), path)
	defer func() {
		if closeErr := out.Close(); err == nil && closeErr != nil {
			err = errs.FromOS(closeErr)
		}
	}()
	w := zip.NewWriter(out)
	for _, name := range []string{"restic-password", "rclone.conf", "config.yaml"} {
		if err := addMember(w, filepath.Join(sourceRoot, "configs", name), "configs/"+name); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return errs.FromOS(err)
	}
	return nil
}

func addMember(w *zip.Writer, source, name string) error {
	in, err := os.Open(source)
	if err != nil {
		return errs.FromOS(err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return errs.FromOS(err)
	}
	if !info.Mode().IsRegular() {
		return exit("config archive source is not a regular file: %s", source)
	}
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return errs.FromOS(err)
	}
	header.Name = name
	header.Method = zip.Deflate
	member, err := w.CreateHeader(header)
	if err != nil {
		return errs.FromOS(err)
	}
	if _, err := io.Copy(member, in); err != nil {
		return errs.FromOS(err)
	}
	return nil
}
