package upgrade

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// The tests below pin the behaviour of tarfile's extractall(filter='data')
// (CPython 3.15 tarfile.data_filter), one test per rule. Expected messages
// and modes were checked against CPython by extracting the same archives.

// extractCase extracts the entries into <tmp>/dest and returns the real
// destination path and the error.
func extractCase(t *testing.T, entries ...entry) (string, error) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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

func wantFilterError(t *testing.T, err error, kind *errs.Kind, message string) {
	t.Helper()
	if err == nil {
		t.Fatalf("extraction succeeded, want %s: %s", kind.Name(), message)
	}
	if !errs.Is(err, kind) || !errs.Is(err, FilterError) || !errs.Is(err, TarError) {
		t.Fatalf("error is %s (%v), want %s", errs.KindOf(err).Name(), err, kind.Name())
	}
	if err.Error() != message {
		t.Fatalf("message %q, want %q", err.Error(), message)
	}
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}

func TestAbsoluteNamesAreConfinedNotRejected(t *testing.T) {
	dest := mustExtract(t,
		file("/abs/path/file", "x"),
		dir("/abs/dir/"),
		file("//double/slash", "y"),
	)
	for _, name := range []string{"abs/path/file", "abs/dir", "double/slash"} {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTraversalIsRejected(t *testing.T) {
	dest, err := extractCase(t, file("../escape.sh", "x"))
	wantFilterError(t, err, OutsideDestinationError,
		"'../escape.sh' would be extracted to '"+filepath.Dir(dest)+"/escape.sh', which is outside the destination")
	if _, statErr := os.Lstat(filepath.Join(filepath.Dir(dest), "escape.sh")); statErr == nil {
		t.Fatal("file was written outside the destination")
	}

	dest, err = extractCase(t, file("a/../../escape.sh", "x"))
	wantFilterError(t, err, OutsideDestinationError,
		"'a/../../escape.sh' would be extracted to '"+filepath.Dir(dest)+"/escape.sh', which is outside the destination")
}

func TestTraversalNameInsideTheTreeIsNormalised(t *testing.T) {
	// "a/../b" stays inside, so it is extracted as "b" (and no "a" is
	// created: directories are made from the normalised name).
	dest := mustExtract(t, file("a/../b", "x"))
	if _, err := os.Stat(filepath.Join(dest, "b")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "a")); err == nil {
		t.Fatal("directory a must not be created")
	}
}

func TestDirectoryNameTrailingSlashIsStrippedInMessages(t *testing.T) {
	dest, err := extractCase(t, dir("../outdir/"))
	wantFilterError(t, err, OutsideDestinationError,
		"'../outdir' would be extracted to '"+filepath.Dir(dest)+"/outdir', which is outside the destination")
}

func TestNameThroughSymlinkLeavingTheTreeIsRejected(t *testing.T) {
	// The check uses the real path, so a symlink already on disk that
	// points outside redirects a later member out of the tree.
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	dest := filepath.Join(root, "dest")
	for _, d := range []string{outside, dest} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dest, "pre")); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "a.tar.gz")
	if err := os.WriteFile(archive, tarGz(t, file("pre/file", "x")), 0o644); err != nil {
		t.Fatal(err)
	}
	realOutside, _ := filepath.EvalSymlinks(outside)
	realDest, _ := filepath.EvalSymlinks(dest)
	_ = realDest
	err := extractAll(archive, dest)
	wantFilterError(t, err, OutsideDestinationError,
		"'pre/file' would be extracted to '"+realOutside+"/file', which is outside the destination")
}

func TestAbsoluteSymlinkTargetIsRejected(t *testing.T) {
	_, err := extractCase(t, symlink("link", "/etc/passwd"))
	wantFilterError(t, err, AbsoluteLinkError, "'link' is a link to an absolute path")
	_, err = extractCase(t, hardlink("link", "/etc/passwd"))
	wantFilterError(t, err, AbsoluteLinkError, "'link' is a link to an absolute path")
}

func TestSymlinkLeavingTheTreeIsRejected(t *testing.T) {
	dest, err := extractCase(t, symlink("link", "../../outside"))
	wantFilterError(t, err, LinkOutsideDestinationError,
		"'link' would link to '"+filepath.Dir(filepath.Dir(dest))+"/outside', which is outside the destination")

	// The target is relative to the directory containing the link.
	dest, err = extractCase(t, dir("sub"), symlink("sub/link", "../.."))
	wantFilterError(t, err, LinkOutsideDestinationError,
		"'sub/link' would link to '"+filepath.Dir(dest)+"', which is outside the destination")
}

func TestSymlinkInsideTheTreeIsCreatedWithNormalisedTarget(t *testing.T) {
	dest := mustExtract(t,
		file("dir/target", "x"),
		symlink("dir/link", "./sub/../target"),
		symlink("up", "dir/../dir"),
	)
	got, err := os.Readlink(filepath.Join(dest, "dir/link"))
	if err != nil || got != "target" {
		t.Fatalf("readlink %q %v, want the normpath'd target", got, err)
	}
	got, _ = os.Readlink(filepath.Join(dest, "up"))
	if got != "dir" {
		t.Fatalf("readlink %q", got)
	}
}

func TestSymlinkReplacesAnExistingEntry(t *testing.T) {
	dest := mustExtract(t, file("x", "old"), symlink("x", "y"), file("y", "new"))
	if got, err := os.Readlink(filepath.Join(dest, "x")); err != nil || got != "y" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestLinkToTheDestinationItselfIsRejected(t *testing.T) {
	// A member named "." that is a link would replace the destination.
	dest, err := extractCase(t, symlink(".", "x"))
	wantFilterError(t, err, OutsideDestinationError,
		"'.' would be extracted to '"+dest+"', which is outside the destination")
	dest, err = extractCase(t, symlink("a/..", "x"))
	wantFilterError(t, err, OutsideDestinationError,
		"'a/..' would be extracted to '"+dest+"', which is outside the destination")
}

func TestHardlinkRules(t *testing.T) {
	_, err := extractCase(t, file("a", "x"), hardlink("b", "../a"))
	if err == nil || !errs.Is(err, LinkOutsideDestinationError) {
		t.Fatalf("%v", err)
	}
	// Targets are relative to the destination, not to the link's directory.
	dest := mustExtract(t, file("a", "x"), dir("d"), hardlink("d/b", "a"))
	a, _ := os.Stat(filepath.Join(dest, "a"))
	b, _ := os.Stat(filepath.Join(dest, "d/b"))
	if !os.SameFile(a, b) {
		t.Fatal("not a hard link")
	}
}

func TestMissingHardlinkTargetIsAKeyError(t *testing.T) {
	// Deviation from CPython, which copies a not-yet-extracted earlier
	// member; see makeHardlink.
	_, err := extractCase(t, hardlink("b", "missing"))
	if err == nil || !errs.Is(err, errs.KeyError) || err.Error() != `"linkname 'missing' not found"` {
		t.Fatalf("%v", err)
	}
}

func TestSpecialFilesAreRejected(t *testing.T) {
	for name, typ := range map[string]byte{
		"fifo": tar.TypeFifo, "chr": tar.TypeChar, "blk": tar.TypeBlock, "unknown": 'Z',
	} {
		t.Run(name, func(t *testing.T) {
			dest, err := extractCase(t, file("ok", "x"), special(name, typ))
			wantFilterError(t, err, SpecialFileError, "'"+name+"' is a special file")
			// Members before the bad one stay on disk (no rollback).
			if _, statErr := os.Stat(filepath.Join(dest, "ok")); statErr != nil {
				t.Fatal("earlier member missing")
			}
			if _, statErr := os.Lstat(filepath.Join(dest, name)); statErr == nil {
				t.Fatal("special file was created")
			}
		})
	}
}

func TestFileModesAreLimited(t *testing.T) {
	cases := []struct {
		name string
		mode int64
		want os.FileMode
	}{
		{"setuid-setgid-sticky stripped", 0o7777, 0o755},
		{"group/other write stripped", 0o666, 0o644},
		{"owner exec kept", 0o755, 0o755},
		{"owner read/write forced", 0o000, 0o600},
		{"exec bits cleared without owner exec", 0o070, 0o640},
		{"group exec only", 0o010, 0o600},
		{"owner exec only", 0o100, 0o700},
		{"other exec follows owner exec", 0o751, 0o751},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dest := mustExtract(t, file("f", "x").withMode(tc.mode))
			if got := modeOf(t, filepath.Join(dest, "f")); got != tc.want {
				t.Fatalf("mode %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHardlinkModeUsesTheSameRules(t *testing.T) {
	// The hard link's own mode is applied to the shared inode.
	dest := mustExtract(t, file("a", "x").withMode(0o755), hardlink("b", "a").withMode(0o4666))
	if got := modeOf(t, filepath.Join(dest, "a")); got != 0o644 {
		t.Fatalf("mode %v, want 0644", got)
	}
}

func TestModesAreExplicitNotUmaskDependent(t *testing.T) {
	previous := syscall.Umask(0o077)
	defer syscall.Umask(previous)
	dest := mustExtract(t, file("f", "x").withMode(0o644))
	if got := modeOf(t, filepath.Join(dest, "f")); got != 0o644 {
		t.Fatalf("mode %v, want 0644 regardless of umask", got)
	}
}

func TestDirectoryAndSymlinkModesAreIgnored(t *testing.T) {
	// Directories are created with the default mode (mode None), so even
	// mode 0 or a setuid bit in the archive has no effect, and the tree
	// remains writable for extracting its contents.
	dest := mustExtract(t,
		dir("closed").withMode(0o000),
		file("closed/f", "x"),
		dir("setgid").withMode(0o2777),
		symlink("link", "closed").withMode(0o000),
	)
	if got := modeOf(t, filepath.Join(dest, "closed")); got&0o700 != 0o700 {
		t.Fatalf("directory mode %v", got)
	}
	if got := modeOf(t, filepath.Join(dest, "setgid")); got&(os.ModeSetgid|os.ModeSetuid|os.ModeSticky) != 0 {
		t.Fatalf("directory mode %v", got)
	}
	if got := modeOf(t, filepath.Join(dest, "link")); got&os.ModeSymlink == 0 {
		t.Fatalf("not a symlink: %v", got)
	}
}

func TestOwnershipIsIgnored(t *testing.T) {
	// uid/gid/uname/gname are None for "data": the extracted file belongs
	// to the extracting user even when the archive names another owner.
	root := t.TempDir()
	archivePath := filepath.Join(root, "a.tar.gz")
	data := tarGzOwned(t, "f", 12345, 54321, "nobody", "nogroup")
	if err := os.WriteFile(archivePath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractAll(archivePath, dest); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dest, "f"))
	if err != nil {
		t.Fatal(err)
	}
	if uid := info.Sys().(*syscall.Stat_t).Uid; int(uid) != os.Geteuid() {
		t.Fatalf("owner %d, want %d", uid, os.Geteuid())
	}
}

func TestPaxGlobalHeaderIsNotAMember(t *testing.T) {
	// git archive starts with a pax global header carrying the commit id;
	// tarfile consumes it silently.
	dest := mustExtract(t,
		entry{name: "pax_global_header", typ: tar.TypeXGlobalHeader},
		file("root/install.sh", "#!/bin/bash\n"),
	)
	if _, err := os.Stat(filepath.Join(dest, "root/install.sh")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "pax_global_header")); err == nil {
		t.Fatal("global header extracted as a file")
	}
}

func TestMtimesAreRestoredAndDirectoriesAreFinishedLast(t *testing.T) {
	stamp := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	dest := mustExtract(t,
		dir("d").withTime(stamp),
		file("d/f", "x").withTime(stamp.Add(time.Hour)),
	)
	for name, want := range map[string]time.Time{"d": stamp, "d/f": stamp.Add(time.Hour)} {
		info, err := os.Stat(filepath.Join(dest, name))
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(want) {
			t.Fatalf("%s mtime %v, want %v (directory times are set after their contents)", name, info.ModTime(), want)
		}
	}
}

func TestImplicitParentDirectoriesAreCreated(t *testing.T) {
	dest := mustExtract(t, file("a/b/c/f", "x"))
	if _, err := os.Stat(filepath.Join(dest, "a/b/c/f")); err != nil {
		t.Fatal(err)
	}
}

func TestExistingFileIsOverwritten(t *testing.T) {
	dest := mustExtract(t, file("f", "first"), file("f", "second"))
	got, _ := os.ReadFile(filepath.Join(dest, "f"))
	if string(got) != "second" {
		t.Fatalf("%q", got)
	}
}

func TestMembersBeforeARejectedMemberStayOnDisk(t *testing.T) {
	dest, err := extractCase(t, file("first", "x"), symlink("bad", "/etc"), file("never", "x"))
	if err == nil {
		t.Fatal("want error")
	}
	if _, statErr := os.Stat(filepath.Join(dest, "first")); statErr != nil {
		t.Fatal("earlier member missing")
	}
	if _, statErr := os.Stat(filepath.Join(dest, "never")); statErr == nil {
		t.Fatal("extraction continued after the error")
	}
}

func TestNotAGzipArchive(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.tar.gz")
	if err := os.WriteFile(path, []byte("this is not gzip"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := extractAll(path, root)
	if err == nil || !errs.Is(err, ReadError) || err.Error() != "not a gzip file" {
		t.Fatalf("%v", err)
	}
}

func TestTruncatedMemberIsAReadError(t *testing.T) {
	full := tarGz(t, file("big", strings.Repeat("x", 100000)))
	// Re-compress a tar cut inside the member data so gzip itself is valid.
	raw := gunzip(t, full)
	cut := tarGzRaw(t, raw[:2048])
	root := t.TempDir()
	path := filepath.Join(root, "a.tar.gz")
	if err := os.WriteFile(path, cut, 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "dest")
	_ = os.Mkdir(dest, 0o755)
	err := extractAll(path, dest)
	if err == nil || !errs.Is(err, ReadError) || err.Error() != "unexpected end of data" {
		t.Fatalf("%v", err)
	}
}

func TestPathHelpersMatchPosixpath(t *testing.T) {
	for in, want := range map[string]string{
		"": ".", ".": ".", "a//b": "a/b", "a/./b/": "a/b", "a/../b": "b", "../a": "../a",
		"a/../../b": "../b", "/..": "/", "//a": "//a", "///a": "/a", "./x/..": ".",
	} {
		if got := normpath(in); got != want {
			t.Errorf("normpath(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"a/b": "a", "a": "", "/a": "/", "a//b": "a", "a/": "a", "": "", "//": "//",
	} {
		if got := dirname(in); got != want {
			t.Errorf("dirname(%q) = %q, want %q", in, got, want)
		}
	}
}
