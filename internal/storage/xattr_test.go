package storage

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// allXattrs reads every extended attribute of path (ACLs included) without
// following a symlink.
func allXattrs(t *testing.T, path string) map[string]string {
	t.Helper()
	names, err := listXattrs(path)
	must(t, err)
	out := map[string]string{}
	for _, name := range names {
		value, err := getXattr(path, name)
		must(t, err)
		out[name] = string(value)
	}
	return out
}

// setXattr sets a test attribute, skipping the test where the test
// filesystem cannot store it.
func setXattr(t *testing.T, path, name, value string) {
	t.Helper()
	if err := unix.Lsetxattr(path, name, []byte(value), 0); err == unix.ENOTSUP || err == unix.EOPNOTSUPP {
		t.Skipf("filesystem of %s does not support %s xattrs (covered by the VM e2e files-svc/single check)", path, name)
	} else {
		must(t, err)
	}
}

// setACL grants uid 1500 read access with setfacl, skipping where the tool
// or the filesystem does not support it.
func setACL(t *testing.T, path string) {
	t.Helper()
	if _, err := exec.LookPath("setfacl"); err != nil {
		t.Skip("setfacl is not installed (covered by the VM e2e files-svc/single check)")
	}
	if out, err := exec.Command("setfacl", "-m", "u:1500:r--", path).CombinedOutput(); err != nil {
		t.Skipf("setfacl failed, no ACL support here (covered by the VM e2e files-svc/single check): %s", out)
	}
}

// stageBothWays stages file as a single-file source and its directory as a
// directory source, with real rsync, and returns both staged copies.
func stageBothWays(t *testing.T, root, file string) (single, inDirectory string) {
	t.Helper()
	quiet(t)
	fd, st := openSource(t, file)
	stage := filepath.Join(root, "stage", "paths", "single")
	kind, err := copyOpenPathSource(file, stage, src("id", "single"), fd, st, "")
	must(t, err)
	if kind != "file" {
		t.Fatal(kind)
	}
	dir := filepath.Dir(file)
	dirFD, dirST := openSource(t, dir)
	dirStage := filepath.Join(root, "stage", "paths", "data")
	if _, err := copyOpenPathSource(dir, dirStage, src("id", "data"), dirFD, dirST, ""); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(stage, filepath.Base(file)), filepath.Join(dirStage, filepath.Base(file))
}

func statT(t *testing.T, path string) unix.Stat_t {
	t.Helper()
	var st unix.Stat_t
	must(t, unix.Lstat(path, &st))
	return st
}

// A single-file source goes to rsync as the /proc/self/fd/N magic link;
// rsync reads xattrs from the link itself and lost every user.* (and, as
// root, trusted.* and security.*) attribute. The staged single file must
// carry what the same file gets inside a directory source.
func TestFileSourceKeepsXattrsAndACLsLikeADirectorySource(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	file := filepath.Join(data, "single.conf")
	write(t, file, "single=1\n")
	must(t, os.Chmod(file, 0o640))
	setXattr(t, file, "user.single", "one")
	setXattr(t, file, "user.second", "two\x00binary")
	setXattr(t, file, "user.rsync.%stat", "rsync record")
	if os.Geteuid() == 0 {
		setXattr(t, file, "trusted.single", "root-only")
	}
	setACL(t, file)
	// A second link: the single-file copy is a plain file either way.
	must(t, os.Link(file, filepath.Join(root, "other-link")))
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 600, time.UTC)
	must(t, os.Chtimes(file, mtime, mtime))

	single, inDirectory := stageBothWays(t, root, file)
	got, want := allXattrs(t, single), allXattrs(t, inDirectory)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("single-file xattrs %q, directory-source xattrs %q", got, want)
	}
	if got["user.single"] != "one" || got["user.second"] != "two\x00binary" || got["system.posix_acl_access"] == "" {
		t.Fatalf("staged xattrs %q", got)
	}
	if _, ok := got["user.rsync.%stat"]; ok {
		t.Fatalf("rsync's own record was copied: %q", got)
	}
	if os.Geteuid() == 0 && got["trusted.single"] != "root-only" {
		t.Fatalf("trusted.* lost as root: %q", got)
	}
	a, b := statT(t, single), statT(t, inDirectory)
	if a.Mode != b.Mode || a.Mode&0o7777 != 0o640 || a.Mtim != b.Mtim || a.Mtim.Nano() != mtime.UnixNano() ||
		a.Uid != b.Uid || a.Gid != b.Gid || a.Nlink != 1 || read(t, single) != "single=1\n" {
		t.Fatalf("single %+v, in directory %+v", a, b)
	}
}

// A source filesystem without xattr support still backs up: there is
// nothing to copy (1.1.0 behaviour, and rsync's for a directory source).
func TestFileSourceOnFilesystemWithoutXattrs(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "data", "plain.conf")
	write(t, file, "plain\n")
	previous := flistxattr
	flistxattr = func(int, []byte) (int, error) { return 0, unix.EOPNOTSUPP }
	t.Cleanup(func() { flistxattr = previous })
	single, _ := stageBothWays(t, root, file)
	if read(t, single) != "plain\n" {
		t.Fatal("not staged")
	}
	flistxattr = func(int, []byte) (int, error) { return 0, unix.EIO }
	fd, st := openSource(t, file)
	_, err := copyOpenPathSource(file, filepath.Join(root, "stage2"), src("id", "single"), fd, st, "")
	if !errors.Is(err, unix.EIO) {
		t.Fatalf("want EIO, got %v", err)
	}
}

// Without root, setting user.* needs write permission; rsync has already
// made the staged copy of a read-only file read-only.
func TestReadOnlyFileSourceKeepsXattrsAndMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("tests the non-root write-permission path")
	}
	root := t.TempDir()
	file := filepath.Join(root, "data", "readonly.conf")
	write(t, file, "ro\n")
	setXattr(t, file, "user.ro", "kept")
	must(t, os.Chmod(file, 0o444))
	mtime := time.Date(2021, 5, 6, 7, 8, 9, 0, time.UTC)
	must(t, os.Chtimes(file, mtime, mtime))
	single, inDirectory := stageBothWays(t, root, file)
	if got, want := allXattrs(t, single), allXattrs(t, inDirectory); !reflect.DeepEqual(got, want) || got["user.ro"] != "kept" {
		t.Fatalf("single-file xattrs %q, directory-source xattrs %q", got, want)
	}
	st := statT(t, single)
	if st.Mode&0o7777 != 0o444 || st.Mtim.Nano() != mtime.UnixNano() {
		t.Fatalf("mode %o mtime %v", st.Mode&0o7777, st.Mtim)
	}
}
