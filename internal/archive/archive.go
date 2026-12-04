// Package archive creates and reads standalone passphrase-encrypted backups.
//
// Allowed internal imports: errs, stdio.
package archive

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode"
	"unicode/utf8"

	"filippo.io/age"
	"golang.org/x/term"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

var readPassphrase = func(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("archive passphrase requires an interactive terminal on stdin")
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", err
	}
	// Raw mode lets the password reader handle Ctrl-C while echo is disabled.
	defer term.Restore(fd, state)
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{os.Stdin, stdio.Err}, "")
	password, err := terminal.ReadPassword(prompt)
	if errors.Is(err, io.EOF) {
		// The terminal reports Ctrl-C and Ctrl-D as EOF.
		return "", errors.New("cancelled")
	}
	return password, err
}

func passphrase(confirm bool) (string, error) {
	password, err := readPassphrase("Archive passphrase: ")
	if err != nil {
		return "", fmt.Errorf("read archive passphrase: %w", err)
	}
	if password == "" {
		return "", errors.New("archive passphrase must not be empty")
	}
	if confirm {
		again, err := readPassphrase("Confirm archive passphrase: ")
		if err != nil {
			return "", fmt.Errorf("confirm archive passphrase: %w", err)
		}
		if again != password {
			return "", errors.New("archive passphrases do not match")
		}
	}
	return password, nil
}

func readArchive(filename string, visit func(*tar.Header, io.Reader) error) error {
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer f.Close()
	password, err := passphrase(false)
	if err != nil {
		return err
	}
	identity, err := age.NewScryptIdentity(password)
	if err != nil {
		return err
	}
	decrypted, err := age.Decrypt(f, identity)
	if err != nil {
		return fmt.Errorf("decrypt archive (wrong passphrase or damaged file): %w", err)
	}
	gz, err := gzip.NewReader(decrypted)
	if err != nil {
		return fmt.Errorf("read archive gzip stream: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		if err := errs.TakeInterrupt(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read archive tar stream: %w", err)
		}
		if err := visit(h, tr); err != nil {
			return err
		}
	}
	// Tar can stop before gzip's checksum and age's final authentication tag.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return fmt.Errorf("finish reading archive: %w", err)
	}
	return nil
}

// List prints the archive members and their metadata in tar-style columns.
func List(filename string) error {
	return readArchive(filename, func(h *tar.Header, _ io.Reader) error {
		mode := listMode(h)
		name := printable(h.Name)
		size := fmt.Sprint(h.Size)
		switch h.Typeflag {
		case tar.TypeSymlink:
			name += " -> " + printable(h.Linkname)
		case tar.TypeLink:
			name += " link to " + printable(h.Linkname)
		case tar.TypeChar, tar.TypeBlock:
			size = fmt.Sprintf("%d,%d", h.Devmajor, h.Devminor)
		}
		_, err := fmt.Fprintf(stdio.Out, "%s %d/%d %8s %s %s\n", mode, h.Uid, h.Gid, size,
			h.ModTime.Format("2006-01-02 15:04:05"), name)
		return err
	})
}

func listMode(h *tar.Header) string {
	mode := []byte(h.FileInfo().Mode().Perm().String())
	switch h.Typeflag {
	case tar.TypeDir:
		mode[0] = 'd'
	case tar.TypeSymlink:
		mode[0] = 'l'
	case tar.TypeLink:
		mode[0] = 'h'
	case tar.TypeChar:
		mode[0] = 'c'
	case tar.TypeBlock:
		mode[0] = 'b'
	case tar.TypeFifo:
		mode[0] = 'p'
	}
	for _, bit := range []struct {
		mask int64
		pos  int
		char byte
	}{{04000, 3, 's'}, {02000, 6, 's'}, {01000, 9, 't'}} {
		if h.Mode&bit.mask != 0 {
			c := bit.char
			if mode[bit.pos] != 'x' {
				c -= 'a' - 'A'
			}
			mode[bit.pos] = c
		}
	}
	return string(mode)
}

func printable(name string) string {
	if !utf8.ValidString(name) {
		return fmt.Sprintf("%q", name)
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return fmt.Sprintf("%q", name)
		}
	}
	return name
}
