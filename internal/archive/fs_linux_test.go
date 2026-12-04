//go:build linux

package archive

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLinuxMetadata(t *testing.T) {
	t.Chdir(t.TempDir())
	must(t, os.Mkdir("src", 0700))
	must(t, os.WriteFile("src/file", nil, 0600))
	must(t, unix.Mkfifo("src/pipe", 0620))
	must(t, os.Chmod("src/pipe", 0620))
	attrs := map[string][]byte{
		"user.binary": {0, 255, '\n', '=', 10},
		"user.empty":  {},
	}
	for attr, value := range attrs {
		must(t, unix.Lsetxattr("src/file", attr, value, 0))
	}
	mode := os.ModeSetuid | os.ModeSetgid | 0550
	must(t, os.Chmod("src/file", mode))
	before, err := os.Lstat("src/file")
	must(t, err)
	if before.Mode() != mode {
		t.Fatalf("source mode = %v, want %v", before.Mode(), mode)
	}
	usePassphrases(t, testPassword, testPassword, testPassword)
	must(t, Create([]string{"src"}, "archive.tar.gz.age"))
	must(t, Extract("archive.tar.gz.age", "out"))
	after, err := os.Lstat("out/src/file")
	must(t, err)
	if after.Mode() != mode {
		t.Errorf("restored mode = %v, want %v", after.Mode(), mode)
	}
	for attr, want := range attrs {
		buf := make([]byte, 32)
		n, err := unix.Lgetxattr("out/src/file", attr, buf)
		must(t, err)
		if !bytes.Equal(buf[:n], want) {
			t.Errorf("%s: restored %v, want %v", attr, buf[:n], want)
		}
	}
	pipe, err := os.Lstat(filepath.Join("out", "src", "pipe"))
	must(t, err)
	if want := os.ModeNamedPipe | 0620; pipe.Mode() != want {
		t.Errorf("FIFO mode = %v, want %v", pipe.Mode(), want)
	}
}
