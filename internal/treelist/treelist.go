package treelist

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// Header is the first output line. The editor's parser requires exactly
// these format, version and root values.
const Header = `{"format": "homelab-backup-inventory", "version": 1, "root": "."}`

// OutputName is the file the old Python command wrote in the listed
// directory. A top-level entry with this name is never listed, so a saved
// listing does not describe itself.
const OutputName = "homelab-backup-inventory.jsonl"

// Write lists the tree under root (the Python script's "."), one JSON
// object per line after Header, and writes it to w only when the whole walk
// succeeded, as the Python script published its file only at the end.
//
// Order matches os.walk(topdown=True, followlinks=False): the sorted names
// of a directory (by code point, which for valid UTF-8 is byte order), then
// each real subdirectory in that order, depth first. Symlinks are listed but
// not entered, entries that are neither regular files, directories nor
// symlinks (FIFOs, sockets, devices) are left out, and a directory that
// cannot be read is listed but contributes no children (os.walk ignores
// scandir errors). A name that is not valid UTF-8 aborts with an error, as
// the Python script died with UnicodeEncodeError when writing it.
func Write(w io.Writer, root string) error {
	info, err := os.Stat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", root)
	}
	var buf bytes.Buffer
	buf.WriteString(Header + "\n")
	if err := walk(&buf, root, ""); err != nil {
		return err
	}
	_, err = w.Write(buf.Bytes())
	return err
}

// walk lists directory dir (a real path) whose path relative to the root is
// rel ("" for the root itself).
func walk(buf *bytes.Buffer, dir, rel string) error {
	entries, err := os.ReadDir(dir) // sorted by name, bytewise
	if err != nil {
		if rel == "" {
			return err
		}
		return nil
	}
	var subdirs []string
	for _, entry := range entries {
		name := entry.Name()
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		mode := info.Mode()
		kind := ""
		switch {
		case mode&os.ModeSymlink != 0:
			kind = "symlink"
		case mode.IsDir():
			kind = "directory"
			subdirs = append(subdirs, name)
		case mode.IsRegular():
			kind = "file"
		}
		relative := join(rel, name)
		if kind == "" || relative == OutputName {
			continue
		}
		if !utf8.ValidString(relative) {
			return fmt.Errorf("name is not valid UTF-8: %q", relative)
		}
		buf.WriteString(`{"path": `)
		appendString(buf, relative)
		buf.WriteString(`, "type": "` + kind + "\"}\n")
	}
	for _, name := range subdirs {
		if err := walk(buf, filepath.Join(dir, name), join(rel, name)); err != nil {
			return err
		}
	}
	return nil
}

func join(rel, name string) string {
	if rel == "" {
		return name
	}
	return rel + "/" + name
}

// appendString writes s as Python's json.dumps(s, ensure_ascii=False) does:
// only the quote, the backslash and C0 control characters are escaped, and
// everything else (including DEL and U+2028) is written as is.
func appendString(buf *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	buf.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			buf.WriteString(`\"`)
		case c == '\\':
			buf.WriteString(`\\`)
		case c == '\n':
			buf.WriteString(`\n`)
		case c == '\r':
			buf.WriteString(`\r`)
		case c == '\t':
			buf.WriteString(`\t`)
		case c == '\b':
			buf.WriteString(`\b`)
		case c == '\f':
			buf.WriteString(`\f`)
		case c < 0x20:
			buf.WriteString(`\u00`)
			buf.WriteByte(hex[c>>4])
			buf.WriteByte(hex[c&15])
		default:
			buf.WriteByte(c)
		}
	}
	buf.WriteByte('"')
}
