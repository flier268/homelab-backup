package archive

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"filippo.io/age"
	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// workFactor is log2 of the scrypt cost of a new archive's passphrase: 18,
// age's default, takes about a second and 256 MiB of memory, also to open
// the archive. Tests lower it.
var workFactor = 18

// Create writes an archive beside output and publishes it only after every layer closes.
func Create(inputs []string, output string) error {
	if len(inputs) == 0 || output == "" {
		return errors.New("archive create requires input paths and an output file")
	}
	names := make([]string, len(inputs))
	for i, input := range inputs {
		if input == "" {
			return errors.New("invalid archive input \"\"")
		}
		name := filepath.Clean(input)
		if name == ".." || strings.HasPrefix(name, "../") {
			// "../photos" cannot be a member name; keep its absolute path
			// like any other absolute input.
			abs, err := filepath.Abs(name)
			if err != nil {
				return err
			}
			name = abs
		}
		name = strings.TrimPrefix(name, "/")
		if name == "" {
			return fmt.Errorf("invalid archive input %q", input)
		}
		names[i] = name
	}
	if _, err := os.Lstat(output); err == nil {
		return fmt.Errorf("archive output %q already exists", output)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	password, err := passphrase(true)
	if err != nil {
		return err
	}
	recipient, err := age.NewScryptRecipient(password)
	if err != nil {
		return err
	}
	recipient.SetWorkFactor(workFactor)
	outputDir := filepath.Dir(output)
	outputDirInfo, err := os.Stat(outputDir)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(outputDir, ".backupctl-archive-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	info, err := tmp.Stat()
	if err != nil {
		return err
	}
	encrypted, err := age.Encrypt(tmp, recipient)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(encrypted)
	tw := tar.NewWriter(gz)
	w := archiveWriter{
		tar: tw, temporary: info, outputDir: outputDirInfo,
		seen: map[string]os.FileInfo{}, links: map[inode]string{},
	}
	for i, input := range inputs {
		input = filepath.Clean(input)
		parent, err := os.OpenRoot(filepath.Dir(input))
		if err != nil {
			return err
		}
		err = w.add(parent, filepath.Base(input), names[i])
		parent.Close()
		if err != nil {
			return fmt.Errorf("archive input %q: %w", input, err)
		}
	}
	for _, layer := range []io.Closer{tw, gz, encrypted, tmp} {
		if err := layer.Close(); err != nil {
			return fmt.Errorf("finish writing archive: %w", err)
		}
	}
	if err := errs.TakeInterrupt(); err != nil {
		return err
	}
	if err := publishArchive(tmp.Name(), output); err != nil {
		return fmt.Errorf("publish archive %q: %w", output, err)
	}
	return nil
}

type inode struct{ dev, ino uint64 }

type archiveWriter struct {
	tar       *tar.Writer
	temporary os.FileInfo
	outputDir os.FileInfo
	seen      map[string]os.FileInfo
	links     map[inode]string
}

func (w *archiveWriter) add(parent *os.Root, base, name string) error {
	if err := errs.TakeInterrupt(); err != nil {
		return err
	}
	if err := w.addEntry(parent, base, name); err != nil {
		return fmt.Errorf("member %q: %w", name, err)
	}
	return nil
}

func (w *archiveWriter) addEntry(parent *os.Root, base, name string) error {
	info, err := parent.Lstat(base)
	if err != nil {
		return err
	}
	if os.SameFile(info, w.temporary) {
		return nil
	}
	if previous, exists := w.seen[name]; exists {
		if os.SameFile(info, previous) {
			return nil
		}
		return errors.New("different inputs have the same archive name")
	}
	w.seen[name] = info
	mode := info.Mode()
	if mode&os.ModeSocket != 0 {
		fmt.Fprintf(stdio.Err, "WARNING: skipping socket %q\n", name)
		return nil
	}

	var link string
	if mode&os.ModeSymlink != 0 {
		link, err = parent.Readlink(base)
		if err != nil {
			return err
		}
	}
	h, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return err
	}
	h.Name, h.Format = name, tar.FormatPAX
	h.Uname, h.Gname = "", ""
	h.AccessTime, h.ChangeTime = time.Time{}, time.Time{}
	if os.SameFile(info, w.outputDir) {
		// Creating the temporary output changed this directory's mtime.
		h.ModTime = w.outputDir.ModTime()
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !mode.IsDir() && stat.Nlink > 1 {
		key := inode{uint64(stat.Dev), uint64(stat.Ino)}
		if target, exists := w.links[key]; exists {
			h.Typeflag, h.Linkname, h.Size = tar.TypeLink, target, 0
			return w.tar.WriteHeader(h)
		}
		w.links[key] = name
	}
	if err := readXattrs(parent, base, h); err != nil {
		return err
	}
	if err := w.tar.WriteHeader(h); err != nil {
		return err
	}
	switch {
	case mode.IsDir():
		return w.addDirectory(parent, base, name, info)
	case mode.IsRegular():
		return w.addFile(parent, base, info)
	default:
		return nil
	}
}

func (w *archiveWriter) addDirectory(parent *os.Root, base, name string, info os.FileInfo) error {
	dir, err := parent.OpenRoot(base)
	if err != nil {
		return err
	}
	defer dir.Close()
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return errors.New("input directory changed during archive creation")
	}
	names, err := f.Readdirnames(-1)
	if err != nil {
		return err
	}
	slices.Sort(names)
	for _, child := range names {
		if err := w.add(dir, child, path.Join(name, child)); err != nil {
			return err
		}
	}
	return nil
}

func (w *archiveWriter) addFile(parent *os.Root, base string, info os.FileInfo) error {
	f, err := parent.OpenFile(base, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) || current.Size() != info.Size() {
		return errors.New("input file changed during archive creation")
	}
	_, err = io.Copy(w.tar, f)
	return err
}
