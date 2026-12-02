package upgrade

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// extractCase extracts the entries into <tmp>/dest.
func extractCase(t *testing.T, entries ...entry) (string, error) {
	t.Helper()
	root := t.TempDir()
	dest := filepath.Join(root, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "release.tar.gz")
	if err := os.WriteFile(archive, tarGz(t, entries...), 0o644); err != nil {
		t.Fatal(err)
	}
	return dest, extractAll(archive, dest)
}

func mustExtract(t *testing.T, entries ...entry) string {
	t.Helper()
	dest, err := extractCase(t, entries...)
	if err != nil {
		t.Fatal(err)
	}
	return dest
}

func mustReject(t *testing.T, entries ...entry) string {
	t.Helper()
	dest, err := extractCase(t, entries...)
	if err == nil {
		t.Fatal("extraction succeeded, want an error")
	}
	return dest
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestAbsoluteMemberIsRejected(t *testing.T) {
	mustReject(t, file("/abs/file", "x"))
	mustReject(t, dir("/abs/dir/"))
}

func TestTraversalIsRejected(t *testing.T) {
	for _, name := range []string{"../escape", "a/../../escape", ".."} {
		dest := mustReject(t, file(name, "x"))
		if exists(filepath.Join(filepath.Dir(dest), "escape")) {
			t.Fatalf("%s was written outside the destination", name)
		}
	}
}

func TestNameInsideTheTreeIsCleaned(t *testing.T) {
	dest := mustExtract(t, file("a/../b", "x"), file("./c//d", "y"))
	for _, name := range []string{"b", "c/d"} {
		if !exists(filepath.Join(dest, name)) {
			t.Fatalf("%s missing", name)
		}
	}
}

func TestSymlinkTargetsMustStayInside(t *testing.T) {
	mustReject(t, symlink("link", "/etc/passwd"))
	mustReject(t, symlink("link", "../outside"))
	mustReject(t, dir("sub"), symlink("sub/link", "../.."))
	dest := mustExtract(t, file("dir/target", "x"), symlink("dir/link", "./sub/../target"), symlink("up", "dir/.."))
	if got, _ := os.Readlink(filepath.Join(dest, "dir/link")); got != "./sub/../target" {
		t.Fatalf("readlink %q", got)
	}
}

func TestHardlinkTargetsMustStayInside(t *testing.T) {
	mustReject(t, file("a", "x"), hardlink("b", "/etc/passwd"))
	mustReject(t, file("a", "x"), hardlink("b", "../a"))
	mustReject(t, hardlink("b", "missing"))
	dest := mustExtract(t, file("a", "x"), dir("d"), hardlink("d/b", "a"))
	a, _ := os.Stat(filepath.Join(dest, "a"))
	b, _ := os.Stat(filepath.Join(dest, "d/b"))
	if !os.SameFile(a, b) {
		t.Fatal("not a hard link")
	}
}

func TestOnlyRegularFilesDirectoriesAndLinksAreAccepted(t *testing.T) {
	for name, typ := range map[string]byte{"fifo": tar.TypeFifo, "chr": tar.TypeChar, "blk": tar.TypeBlock, "unknown": 'Z'} {
		dest := mustReject(t, file("ok", "x"), special(name, typ))
		if exists(filepath.Join(dest, name)) {
			t.Fatalf("%s was created", name)
		}
	}
}

func TestNothingIsWrittenThroughAnEarlierSymlink(t *testing.T) {
	// A symlink to a directory inside the tree, then a member below it.
	dest := mustReject(t, dir("sub"), symlink("link", "sub"), file("link/f", "x"))
	if exists(filepath.Join(dest, "sub/f")) {
		t.Fatal("wrote through a symlink")
	}
	dest = mustReject(t, symlink("self", "."), file("self/f", "x"))
	if exists(filepath.Join(dest, "f")) {
		t.Fatal("wrote through a symlink")
	}
	mustReject(t, dir("sub"), symlink("link", "sub"), dir("link/inner"))
}

func TestFileMemberReplacesAnEarlierSymlinkWithoutFollowingIt(t *testing.T) {
	dest := mustExtract(t, file("target", "keep"), symlink("x", "target"), file("x", "new"))
	if info, _ := os.Lstat(filepath.Join(dest, "x")); info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("x is still a symlink")
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "target")); string(got) != "keep" {
		t.Fatalf("target was overwritten: %q", got)
	}
}

func TestLaterMemberOverwritesEarlierFile(t *testing.T) {
	dest := mustExtract(t, file("f", "first"), file("f", "second"))
	if got, _ := os.ReadFile(filepath.Join(dest, "f")); string(got) != "second" {
		t.Fatalf("%q", got)
	}
}

func TestFileModesAreLimited(t *testing.T) {
	previous := syscall.Umask(0o077) // modes must not depend on umask
	defer syscall.Umask(previous)
	for in, want := range map[int64]os.FileMode{
		0o7777: 0o755, 0o666: 0o644, 0o755: 0o755, 0o000: 0o600, 0o100: 0o700, 0o751: 0o751,
	} {
		dest := mustExtract(t, file("f", "x").withMode(in))
		info, err := os.Lstat(filepath.Join(dest, "f"))
		if err != nil || info.Mode() != want {
			t.Fatalf("mode %o -> %v (%v), want %v", in, info.Mode(), err, want)
		}
	}
}

func TestOwnershipIsIgnored(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "a.tar.gz")
	if err := os.WriteFile(archive, tarGzOwned(t, "f", 12345, 54321, "nobody", "nogroup"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "dest")
	os.Mkdir(dest, 0o755)
	if err := extractAll(archive, dest); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(filepath.Join(dest, "f"))
	if uid := info.Sys().(*syscall.Stat_t).Uid; int(uid) != os.Geteuid() {
		t.Fatalf("owner %d, want %d", uid, os.Geteuid())
	}
}

func TestPaxGlobalHeaderIsSkipped(t *testing.T) {
	dest := mustExtract(t, entry{name: "pax_global_header", typ: tar.TypeXGlobalHeader}, file("root/install.sh", "#!/bin/bash\n"))
	if !exists(filepath.Join(dest, "root/install.sh")) || exists(filepath.Join(dest, "pax_global_header")) {
		t.Fatal("global header handled wrongly")
	}
}

func TestDirectoriesAndImplicitParents(t *testing.T) {
	dest := mustExtract(t, dir("d/"), file("a/b/c/f", "x"))
	for _, name := range []string{"d", "a/b/c/f"} {
		if !exists(filepath.Join(dest, name)) {
			t.Fatalf("%s missing", name)
		}
	}
}

func TestNotAGzipArchive(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.tar.gz")
	os.WriteFile(path, []byte("this is not gzip"), 0o644)
	if err := extractAll(path, root); err == nil || !strings.Contains(err.Error(), "gzip") {
		t.Fatalf("%v", err)
	}
}

// The layout scripts/build-release-archive.sh produces: the git archive
// tree plus GUIDE.html and the prebuilt binaries in dist/, which install.sh
// runs, so they must stay executable.
func TestReleaseArchiveLayoutWithBinaries(t *testing.T) {
	root := "homelab-backup-9.9.9"
	tmp := t.TempDir()
	archive := filepath.Join(tmp, root+".tar.gz")
	data := tarGz(t,
		dir(root+"/"),
		file(root+"/install.sh", "#!/bin/bash\n").withMode(0o755),
		file(root+"/GUIDE.html", "<html>").withMode(0o644),
		dir(root+"/dist/"),
		file(root+"/dist/backupctl-linux-amd64", "ELF").withMode(0o755),
		file(root+"/dist/backupctl-linux-arm64", "ELF").withMode(0o755),
	)
	if err := os.WriteFile(archive, data, 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(tmp, "dest")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	source, err := extract(archive, dest, root)
	if err != nil || source != filepath.Join(dest, root) {
		t.Fatalf("source %q, err %v", source, err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		info, err := os.Stat(filepath.Join(source, "dist", "backupctl-linux-"+arch))
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %v %v", arch, info, err)
		}
	}
}
