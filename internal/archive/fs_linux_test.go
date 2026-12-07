//go:build linux

package archive

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLinuxMetadata(t *testing.T) {
	t.Chdir(t.TempDir())
	must(t, os.Mkdir("src", 0700))
	must(t, os.WriteFile("src/file", nil, 0600))
	must(t, unix.Mkfifo("src/pipe", 0620))
	must(t, os.Chmod("src/pipe", 0620))
	mtime := time.Unix(1_700_000_000, 123456000)
	attrs := map[string][]byte{
		"user.binary": {0, 255, '\n', '=', 10},
		"user.empty":  {},
	}
	for attr, value := range attrs {
		must(t, unix.Lsetxattr("src/file", attr, value, 0))
		must(t, unix.Lsetxattr("src", attr, value, 0))
	}
	ts, err := unix.TimeToTimespec(mtime)
	must(t, err)
	must(t, unix.UtimesNanoAt(unix.AT_FDCWD, "src/pipe", []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW))
	must(t, unix.UtimesNanoAt(unix.AT_FDCWD, "src", []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW))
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
	for _, target := range []string{"out/src/file", "out/src"} {
		for attr, want := range attrs {
			buf := make([]byte, 32)
			n, err := unix.Lgetxattr(target, attr, buf)
			must(t, err)
			if !bytes.Equal(buf[:n], want) {
				t.Errorf("%s %s: restored %v, want %v", target, attr, buf[:n], want)
			}
		}
	}
	dirInfo, err := os.Lstat("out/src")
	must(t, err)
	if !dirInfo.ModTime().Equal(mtime) {
		t.Errorf("dir mtime = %v, want %v", dirInfo.ModTime(), mtime)
	}
	pipe, err := os.Lstat(filepath.Join("out", "src", "pipe"))
	must(t, err)
	if want := os.ModeNamedPipe | 0620; pipe.Mode() != want || !pipe.ModTime().Equal(mtime) {
		t.Errorf("FIFO mode/mtime = %v/%v, want %v/%v", pipe.Mode(), pipe.ModTime(), want, mtime)
	}
}
