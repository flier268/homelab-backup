package security

// Edge cases beyond the fixture and ported cases, each pinning behaviour of
// the package.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
)

func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMountRecordsDecodeErrorsAndLineBreaks(t *testing.T) {
	dir := tempDir(t)
	path := filepath.Join(dir, "mountinfo")
	writeFile(t, path, "1 0 8:1 / / rw - ext4 /dev/x rw\r\n2 1 8:2 / /a rw - ext4 /dev/y rw", 0o644)
	records, err := mountRecords(path)
	if err != nil || len(records) != 2 || records[1].MountPoint != "/a" {
		t.Fatalf("%+v, %v", records, err)
	}
	writeFile(t, path, "1 0 8:1 / /\xff rw - ext4 /dev/x rw\n", 0o644)
	_, err = mountRecords(path)
	wantError(t, err, errs.Invalid, "not valid UTF-8")
}

func TestLexicalAbsoluteUnknownUser(t *testing.T) {
	_, err := LexicalAbsolute("~no-such-user-x/y")
	wantError(t, err, errs.Failed, "")
}

func TestValidateControlDirectoryRefusals(t *testing.T) {
	root := tempDir(t)
	missing := filepath.Join(root, "missing", "deeper")
	_, err := ValidateControlDirectory(missing, false)
	wantError(t, err, errs.Invalid, "does not exist")
	if got, err := ValidateControlDirectory(missing, true); err != nil || got != missing {
		t.Fatalf("allow_missing: %q, %v", got, err)
	}
	file := filepath.Join(root, "file")
	writeFile(t, file, "", 0o600)
	_, err = ValidateControlDirectory(filepath.Join(file, "x"), true)
	wantError(t, err, errs.Invalid, "not a real directory")
	link := filepath.Join(root, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	_, err = ValidateControlDirectory(filepath.Join(link, "x"), true)
	wantError(t, err, errs.Invalid, "not a real directory")
}

func TestNonRootRelaxations(t *testing.T) {
	skipIfRoot(t)
	// A root-owned sticky world-writable directory is accepted when not
	// root, refused as root.
	sticky := unix.Stat_t{Mode: unix.S_IFDIR | 0o1777, Uid: 0}
	patchComponents(t, "/tmp")
	patchLstat(t, sticky)
	if _, err := ValidateControlDirectory("/tmp", false); err != nil {
		t.Fatalf("non-root: %v", err)
	}
	patchGeteuid(t, 0)
	_, err := ValidateControlDirectory("/tmp", false)
	wantError(t, err, errs.RemediableInvalid, "group/world writable")

	// The owner of "/" counts as root only when not root.
	patchGeteuid(t, 4242)
	previous := rootDirectoryUID
	rootDirectoryUID = 777
	t.Cleanup(func() { rootDirectoryUID = previous })
	patchLstat(t, unix.Stat_t{Mode: unix.S_IFDIR | 0o755, Uid: 777})
	if _, err := ValidateControlDirectory("/tmp", false); err != nil {
		t.Fatalf("overflow uid: %v", err)
	}
	patchGeteuid(t, 0)
	_, err = ValidateControlDirectory("/tmp", false)
	wantError(t, err, errs.RemediableInvalid, "not owned by root")
}

func TestReadControlTextModes(t *testing.T) {
	skipIfRoot(t)
	dir := tempDir(t)
	path := filepath.Join(dir, "url")
	writeFile(t, path, "a\r\nb\rc\n", 0o640)
	text, err := ReadControlText(path, ControlFileOptions{})
	if err != nil || text != "a\nb\nc\n" {
		t.Fatalf("%q, %v", text, err)
	}
	_, err = ReadControlText(path, ControlFileOptions{Private: true})
	wantError(t, err, errs.RemediableInvalid, "must not be accessible")
	if r := remediable(t, err); strings.Join(r.SuggestedCommand, " ") != "sudo chmod 600 -- "+path {
		t.Errorf("command %q", r.SuggestedCommand)
	}

	writeFile(t, path, "\xffbad", 0o600)
	_, err = ReadControlText(path, ControlFileOptions{})
	wantError(t, err, errs.Invalid, "not valid UTF-8")

	_, err = ReadControlText(filepath.Join(dir, "absent"), ControlFileOptions{})
	wantError(t, err, errs.NotFound, "")

	fifo := filepath.Join(dir, "fifo")
	mkfifo(t, fifo)
	_, err = ReadControlText(fifo, ControlFileOptions{AllowUnprotected: true})
	wantError(t, err, errs.Invalid, "regular file")

	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = ReadControlText(sub, ControlFileOptions{AllowUnprotected: true})
	wantError(t, err, errs.Invalid, "regular file")

	// AllowUnprotected skips owner and mode, not the type check.
	writeFile(t, path, "x", 0o666)
	if text, err := ReadControlText(path, ControlFileOptions{AllowUnprotected: true}); err != nil || text != "x" {
		t.Fatalf("unprotected: %q, %v", text, err)
	}
}

func TestOpenDataPathObjects(t *testing.T) {
	dir := tempDir(t)
	file := filepath.Join(dir, "file")
	writeFile(t, file, "x", 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink("file", link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	mkfifo(t, fifo)

	fd, st, err := OpenDataPath(file)
	if err != nil || !isMode(st.Mode, unix.S_IFREG) {
		t.Fatalf("file: %v", err)
	}
	unix.Close(fd)
	fd, st, err = OpenDataPath(link)
	if err != nil || !isMode(st.Mode, unix.S_IFLNK) {
		t.Fatalf("symlink leaf is opened with O_PATH: %o, %v", st.Mode, err)
	}
	unix.Close(fd)
	_, _, err = OpenDataPath(fifo)
	wantError(t, err, errs.Invalid, "unsupported payload")
	_, _, err = OpenDataPath(filepath.Join(dir, "absent"))
	wantError(t, err, errs.NotFound, "")
	_, _, err = OpenDataPath(filepath.Join(file, "x"))
	wantError(t, err, errs.Invalid, "not a real directory")
	_, _, err = OpenDataPath(filepath.Join(dir, "absent", "x"))
	wantError(t, err, errs.NotFound, "")
	if err := ValidateDataParent(filepath.Join(dir, "absent", "x", "y"), true); err != nil {
		t.Fatalf("allow_missing: %v", err)
	}

	fd, _, ancestors, err := OpenDataPathWithParentMetadata(file)
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(fd)
	parts := strings.Split(strings.TrimPrefix(dir, "/"), "/")
	if len(ancestors) != len(parts) || ancestors[len(ancestors)-1].Path != strings.TrimPrefix(dir, "/") ||
		ancestors[0].Path != parts[0] || uint32(ancestors[len(ancestors)-1].Mode) != stat(t, dir).Mode&0o7777 ||
		ancestors[len(ancestors)-1].UID != os.Geteuid() {
		t.Fatalf("ancestors %+v", ancestors)
	}
}

func TestOpenDataParentSuffixMatchAndOnCreateFailure(t *testing.T) {
	base := tempDir(t)
	target := filepath.Join(base, "a", "b", "leaf")
	uid, gid := os.Geteuid(), os.Getegid()
	// Recorded paths may be relative to another root: the longest recorded
	// path that is a suffix wins ("x/a/b" is longer but not a suffix).
	fd, name, err := OpenDataParent(target, OpenDataParentOptions{CreateMetadata: []AncestorMetadata{
		{Path: "a", UID: uid, GID: gid, Mode: 0o711},
		{Path: "x/a/b", UID: uid, GID: gid, Mode: 0o777},
		{Path: "b", UID: uid, GID: gid, Mode: 0o701},
		{Path: "a/b", UID: uid, GID: gid, Mode: 0o750},
	}})
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(fd)
	if name != "leaf" {
		t.Errorf("name %q", name)
	}
	if mode := stat(t, filepath.Join(base, "a")).Mode & 0o7777; mode != 0o711 {
		t.Errorf("a mode %o", mode)
	}
	if mode := stat(t, filepath.Join(base, "a", "b")).Mode & 0o7777; mode != 0o750 {
		t.Errorf("a/b mode %o", mode)
	}

	target = filepath.Join(base, "c", "leaf")
	_, _, err = OpenDataParent(target, OpenDataParentOptions{
		CreateMetadata: []AncestorMetadata{{Path: "c", UID: uid, GID: gid, Mode: 0o700}},
		OnCreate:       func(string, FileIdentity) error { return errs.Failedf("claim failed") },
	})
	wantError(t, err, errs.Failed, "claim failed")
	if _, err := os.Lstat(filepath.Join(base, "c")); err != nil {
		t.Errorf("the created ancestor stays: %v", err)
	}
}

func TestRemoveDataEntryAndClearControlLeaf(t *testing.T) {
	dir := tempDir(t)
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(tree, "a", "b", "f"), "x", 0o644)
	if err := os.Symlink("/etc", filepath.Join(tree, "a", "etc")); err != nil {
		t.Fatal(err)
	}
	mkfifo(t, filepath.Join(tree, "fifo"))
	parentFD, err := unix.Open(dir, dirFlags|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(parentFD)
	if err := RemoveDataEntry(parentFD, "tree"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatalf("tree still there: %v", err)
	}
	if _, err := os.Stat("/etc"); err != nil {
		t.Fatal("followed the symlink")
	}
	if err := RemoveDataEntry(parentFD, "tree"); err != nil {
		t.Fatalf("missing entry: %v", err)
	}

	leaf := filepath.Join(dir, "leaf")
	writeFile(t, leaf, "x", 0o600)
	if err := ClearControlLeaf(leaf); err != nil {
		t.Fatal(err)
	}
	if err := ClearControlLeaf(leaf); err != nil {
		t.Fatalf("missing leaf: %v", err)
	}
}

func TestRemoveRefusesCrossDeviceDirectory(t *testing.T) {
	// /proc is a different device from the temporary directory's
	// filesystem; removing relative to "/" must refuse it before opening.
	rootFD, err := unix.Open("/", dirFlags|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(rootFD)
	var rootSt, procSt unix.Stat_t
	if unix.Fstat(rootFD, &rootSt) != nil || unix.Lstat("/proc", &procSt) != nil || rootSt.Dev == procSt.Dev {
		t.Skip("/proc is not a separate device here")
	}
	err = removeEntryAt(rootFD, "proc", uint64(rootSt.Dev))
	wantError(t, err, errs.Invalid, "cross-device")
}

func TestDataObjectStateDetectsChangesAndRewinds(t *testing.T) {
	dir := tempDir(t)
	if err := os.MkdirAll(filepath.Join(dir, "d", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "d", "b"), "1", 0o644)
	if err := os.Symlink("b", filepath.Join(dir, "d", "a")); err != nil {
		t.Fatal(err)
	}
	fd, _, err := OpenDataPath(filepath.Join(dir, "d"))
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	first, err := DataObjectState(fd)
	if err != nil {
		t.Fatal(err)
	}
	second, err := DataObjectState(fd) // the shared offset was rewound
	if err != nil || !first.Equal(second) {
		t.Fatalf("second scan differs: %v", err)
	}
	var names []string
	for _, child := range first.Children {
		names = append(names, child.Name)
	}
	if strings.Join(names, ",") != "a,b,sub" {
		t.Fatalf("children %q", names)
	}
	if first.Children[0].State.Metadata.Type != unix.S_IFLNK || len(first.Children[2].State.Children) != 0 {
		t.Fatalf("child states %+v", first.Children)
	}
	writeFile(t, filepath.Join(dir, "d", "sub", "new"), "", 0o644)
	third, err := DataObjectState(fd)
	if err != nil || third.Equal(first) {
		t.Fatalf("change not detected: %v", err)
	}
	empty := ObjectState{Metadata: first.Metadata}
	withEmpty := ObjectState{Metadata: first.Metadata, Children: []ObjectChild{}}
	if !empty.Equal(withEmpty) {
		t.Error("nil and empty children must compare equal")
	}
}

func TestEnsureDirectories(t *testing.T) {
	skipIfRoot(t)
	root := tempDir(t)
	chain := filepath.Join(root, "a", "b", "c")
	if got, err := EnsureControlDirectory(chain); err != nil || got != chain {
		t.Fatalf("%q, %v", got, err)
	}
	for _, dir := range []string{"a", "a/b", "a/b/c"} {
		if mode := stat(t, filepath.Join(root, dir)).Mode & 0o7777; mode != 0o700 {
			t.Errorf("%s mode %o", dir, mode)
		}
	}
	parent := filepath.Join(root, "p", "q")
	if _, err := EnsureControlParent(parent); err != nil {
		t.Fatal(err)
	}
	if mode := stat(t, parent).Mode & 0o7777; mode != 0o755&^currentUmask() {
		t.Errorf("parent mode %o", mode)
	}

	link := filepath.Join(root, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	_, err := EnsureControlDirectory(filepath.Join(link, "x"))
	wantError(t, err, errs.Invalid, "not a real directory")

	workspace := filepath.Join(root, "work")
	if got, err := EnsurePrivateDirectory(workspace, false); err != nil || got != workspace {
		t.Fatalf("%q, %v", got, err)
	}
	writeFile(t, filepath.Join(workspace, "stale"), "x", 0o600)
	if err := os.Chmod(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsurePrivateDirectory(workspace, false); err != nil {
		t.Fatal(err)
	}
	if mode := stat(t, workspace).Mode & 0o7777; mode != 0o700 {
		t.Errorf("existing workspace mode %o", mode)
	}
	if _, err := os.Stat(filepath.Join(workspace, "stale")); err != nil {
		t.Errorf("without replace the content stays: %v", err)
	}
	if _, err := EnsurePrivateDirectory(workspace, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "stale")); !os.IsNotExist(err) {
		t.Errorf("replace keeps content: %v", err)
	}
	linked := filepath.Join(root, "linked-work")
	if err := os.Symlink(workspace, linked); err != nil {
		t.Fatal(err)
	}
	_, err = EnsurePrivateDirectory(linked, false)
	wantError(t, err, errs.Invalid, "symbolic link")
	file := filepath.Join(root, "file-work")
	writeFile(t, file, "", 0o600)
	_, err = EnsurePrivateDirectory(file, false)
	// Control root validation rejects the file before mkdir is attempted.
	wantError(t, err, errs.Invalid, "not a real directory")

	_, err = ValidateControlRoot(filepath.Join(root, "absent"), false)
	wantError(t, err, errs.Invalid, "does not exist")
}

func currentUmask() uint32 {
	mask := unix.Umask(0)
	unix.Umask(mask)
	return uint32(mask)
}

func TestAtomicCopyFile(t *testing.T) {
	root := tempDir(t)
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	writeFile(t, source, "payload", 0o644)
	identity, err := AtomicCopyFile(source, target, AtomicCopyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	st := stat(t, target)
	if identity != (FileIdentity{Dev: uint64(st.Dev), Ino: st.Ino}) || st.Mode&0o7777 != 0o600 {
		t.Fatalf("identity %+v, mode %o", identity, st.Mode)
	}
	if content, _ := os.ReadFile(target); string(content) != "payload" {
		t.Fatalf("content %q", content)
	}
	_, err = AtomicCopyFile(source, target, AtomicCopyOptions{RequireAbsent: true})
	wantError(t, err, errs.Exists, "")
	_, err = AtomicCopyFile(root, target, AtomicCopyOptions{})
	wantError(t, err, errs.Invalid, "not a regular file")
	if leftovers, _ := filepath.Glob(filepath.Join(root, ".*.tmp")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %q", leftovers)
	}
}

// In a setgid control directory the published file still gets the
// process's group, not the directory's.
func TestAtomicCopyFileProtectedSourceModeIgnoresSetgidParent(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to give the directory a foreign group (runs in vm-guest-e2e.sh gounit)")
	}
	root := tempDir(t)
	dir := filepath.Join(root, "sgid")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 0, 4321); err != nil {
		t.Fatal(err)
	}
	if err := unix.Chmod(dir, 0o2755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source")
	writeFile(t, source, "payload", 0o640)
	target := filepath.Join(dir, "compose.env")
	if _, err := AtomicCopyFile(source, target, AtomicCopyOptions{ProtectedSourceMode: true}); err != nil {
		t.Fatal(err)
	}
	if st := stat(t, target); st.Uid != 0 || st.Gid != uint32(os.Getegid()) || st.Mode&0o7777 != 0o640 {
		t.Fatalf("owner %d:%d mode %o", st.Uid, st.Gid, st.Mode&0o7777)
	}
}

// ValidatePrivateControlFile refuses any group/other bit.
func TestValidatePrivateControlFile(t *testing.T) {
	root := tempDir(t)
	path := filepath.Join(root, "compose.env")
	writeFile(t, path, "TOKEN=secret\n", 0o600)
	if got, err := ValidatePrivateControlFile(path); err != nil || got != path {
		t.Fatalf("%q %v", got, err)
	}
	if err := unix.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateControlFile(path); err != nil {
		t.Fatalf("protected check: %v", err)
	}
	if _, err := ValidatePrivateControlFile(path); err == nil || !strings.Contains(err.Error(), "group/others") {
		t.Fatalf("want a private error, got %v", err)
	}
}

// ProtectedSourceMode keeps the source's mode without group/other write
// and special bits, and its mtime, for both publication kinds.
func TestAtomicCopyFileProtectedSourceMode(t *testing.T) {
	root := tempDir(t)
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 600, time.UTC)
	for i, c := range []struct{ source, want uint32 }{{0o2775, 0o755}, {0o666, 0o644}, {0o640, 0o640}, {0o400, 0o400}} {
		for _, absent := range []bool{false, true} {
			source := filepath.Join(root, fmt.Sprintf("source-%d-%t", i, absent))
			target := filepath.Join(root, fmt.Sprintf("target-%d-%t", i, absent))
			writeFile(t, source, "payload", 0o600)
			if err := unix.Chmod(source, c.source); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(source, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			identity, err := AtomicCopyFile(source, target, AtomicCopyOptions{ProtectedSourceMode: true, RequireAbsent: absent})
			if err != nil {
				t.Fatal(err)
			}
			st := stat(t, target)
			if st.Mode&0o7777 != c.want || st.Mtim.Nano() != mtime.UnixNano() || identity != (FileIdentity{Dev: uint64(st.Dev), Ino: st.Ino}) {
				t.Fatalf("%o: mode %o, mtime %v", c.source, st.Mode&0o7777, st.Mtim)
			}
			if content, _ := os.ReadFile(target); string(content) != "payload" {
				t.Fatalf("content %q", content)
			}
		}
	}
}

func TestValidateSourceTreeChecks(t *testing.T) {
	skipIfRoot(t)
	dir := tempDir(t)
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	fake := runnertest.Install(t, &run)
	// Not root: no btrfs call at all.
	if err := ValidateSourceTree(fd, dir, "btrfs"); err != nil || len(fake.Calls) != 0 {
		t.Fatalf("%v, calls %d", err, len(fake.Calls))
	}
	patchGeteuid(t, 0)
	fake.Push(runner.Result{ReturnCode: 1}, nil)
	err = ValidateSourceTree(fd, dir+"/", "btrfs")
	wantError(t, err, errs.Failed, "cannot inspect Btrfs")
	fake.Push(runner.Result{ReturnCode: 0, Stdout: " \n"}, nil)
	if err := ValidateSourceTree(fd, dir, "btrfs"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSourceTree(fd, dir, "ext4"); err != nil || fake.Remaining() != 0 {
		t.Fatal(err)
	}
}

func TestDockerMountUsersEdgeCases(t *testing.T) {
	if users, err := DockerMountUsers(nil, nil, DockerMountUsersOptions{}); err != nil || users != nil {
		t.Fatalf("%q, %v", users, err)
	}
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{ReturnCode: 1}, nil)
	_, err := DockerMountUsers([]string{"/srv"}, nil, DockerMountUsersOptions{IncludeStopped: true})
	wantError(t, err, errs.Failed, "cannot enumerate")
	if fake.Calls[0].Argv[2] != "-aq" {
		t.Errorf("argv %q", fake.Calls[0].Argv)
	}
	fake.Push(runner.Result{Stdout: "\n"}, nil)
	if users, err := DockerMountUsers([]string{"relative"}, nil, DockerMountUsersOptions{}); err != nil || users != nil {
		t.Fatalf("no containers: %q, %v", users, err)
	}
	fake.Push(runner.Result{Stdout: "a b\n"}, nil)
	fake.Push(runner.Result{ReturnCode: 1}, nil)
	_, err = DockerMountUsers([]string{"/srv"}, nil, DockerMountUsersOptions{})
	wantError(t, err, errs.Failed, "cannot inspect Docker")
	// Targets are checked only after the docker calls.
	fake.Push(runner.Result{Stdout: "a\n"}, nil)
	fake.Push(runner.Result{Stdout: "[]"}, nil)
	_, err = DockerMountUsers([]string{"relative"}, nil, DockerMountUsersOptions{})
	wantError(t, err, errs.Invalid, "must be absolute")
	// Read-only mounts count with IncludeReadOnly; Name is the
	// fallback for a missing Id.
	fake.Push(runner.Result{Stdout: "a\n"}, nil)
	fake.Push(runner.Result{Stdout: `[{"Name": "/web", "Mounts": [{"Type": "volume", "Name": "v", "RW": false}]},
		{"Id": "", "Name": "x", "Mounts": null}]`}, nil)
	users, err := DockerMountUsers(nil, []string{"v"}, DockerMountUsersOptions{IncludeReadOnly: true})
	if err != nil || strings.Join(users, ",") != "/web" {
		t.Fatalf("%q, %v", users, err)
	}
}

func TestNoDescriptorLeaks(t *testing.T) {
	skipIfRoot(t)
	dir := tempDir(t)
	file := filepath.Join(dir, "file")
	writeFile(t, file, "x", 0o600)
	writable := filepath.Join(dir, "writable")
	writeFile(t, writable, "x", 0o666)
	fifo := filepath.Join(dir, "fifo")
	mkfifo(t, fifo)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tree", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "tree", "a", "f"), "x", 0o644)
	expectErr := func(err error) {
		if err == nil {
			t.Error("expected an error")
		}
	}
	cases := map[string]func(){
		"open symlinked component": func() { _, _, err := OpenDataPath(filepath.Join(link, "file")); expectErr(err) },
		"open fifo":                func() { _, _, err := OpenDataPath(fifo); expectErr(err) },
		"open missing leaf":        func() { _, _, err := OpenDataPath(filepath.Join(dir, "absent")); expectErr(err) },
		"open below file":          func() { _, _, err := OpenDataPath(filepath.Join(file, "x")); expectErr(err) },
		"parent symlinked":         func() { expectErr(ValidateDataParent(filepath.Join(link, "a", "b"), false)) },
		"parent missing allowed":   func() { _ = ValidateDataParent(filepath.Join(dir, "absent", "a", "b"), true) },
		"open parent lacks meta": func() {
			_, _, err := OpenDataParent(filepath.Join(dir, "absent", "x"), OpenDataParentOptions{})
			expectErr(err)
		},
		"read fifo":     func() { _, err := ReadControlText(fifo, ControlFileOptions{}); expectErr(err) },
		"read symlink":  func() { _, err := ReadControlText(link, ControlFileOptions{}); expectErr(err) },
		"read writable": func() { _, err := ReadControlText(writable, ControlFileOptions{}); expectErr(err) },
		"read private": func() {
			_, err := ReadControlText(writable, ControlFileOptions{Private: true, AllowUnprotected: true})
			expectErr(err)
		},
		"read ok": func() { _, _ = ReadControlText(file, ControlFileOptions{}) },
		"state of tree": func() {
			fd, _, _ := OpenDataPath(filepath.Join(dir, "tree"))
			_, _ = DataObjectState(fd)
			unix.Close(fd)
		},
		"json unencodable": func() { expectErr(AtomicWriteJSON(filepath.Join(dir, "j"), func() {})) },
		"json ok":          func() { _ = AtomicWriteJSON(filepath.Join(dir, "j"), map[string]any{}) },
		"copy require absent": func() {
			_, err := AtomicCopyFile(file, writable, AtomicCopyOptions{RequireAbsent: true})
			expectErr(err)
		},
		"copy source missing": func() {
			_, err := AtomicCopyFile(filepath.Join(dir, "absent"), filepath.Join(dir, "c"), AtomicCopyOptions{})
			expectErr(err)
		},
		"ensure through symlink":    func() { _, err := EnsureControlDirectory(filepath.Join(link, "x")); expectErr(err) },
		"ensure ok":                 func() { _, _ = EnsureControlDirectory(filepath.Join(dir, "e", "f")) },
		"clear missing":             func() { _ = ClearControlLeaf(filepath.Join(dir, "absent")) },
		"source tree not a mount":   func() { _ = ValidateSourceTree(0, "relative", "") },
		"remove cross missing path": func() { expectErr(ClearControlLeaf(filepath.Join(dir, "absent", "x"))) },
	}
	for name, fn := range cases {
		checkNoFDLeak(t, name, fn)
	}
}

func TestControlFileSuggestions(t *testing.T) {
	skipIfRoot(t)
	path := filepath.Join(tempDir(t), "secret")
	writeFile(t, path, "x", 0o600)
	// As root, a file owned by the test user is not owned by root.
	patchComponents(t)
	patchGeteuid(t, 0)
	_, err := ValidateControlFile(path)
	wantError(t, err, errs.RemediableInvalid, "not owned by root")
	if got := remediable(t, err).SuggestedCommand; strings.Join(got, " ") != "sudo chown root -- "+path {
		t.Errorf("command %q", got)
	}
}

func TestExportedMountChecksReadMountinfo(t *testing.T) {
	previous := mountInfoPath
	mountInfoPath = filepath.Join(tempDir(t), "mountinfo")
	t.Cleanup(func() { mountInfoPath = previous })
	writeFile(t, mountInfoPath, "1 0 8:1 / / rw - ext4 /dev/x rw\n2 1 8:2 / /srv/n rw - btrfs /dev/y rw\n", 0o644)
	if got, err := ContainingMount("/srv/n/x"); err != nil || got.FilesystemType != "btrfs" {
		t.Fatalf("ContainingMount: %+v, %v", got, err)
	}
	wantError(t, ValidateDataMountBoundary("/srv"), errs.Invalid, "nested mount")
	if err := ValidateDataMountBoundary("/srv/n"); err != nil {
		t.Fatal(err)
	}
	_, err := validateMountBoundary("/srv", nil)
	wantError(t, err, errs.Invalid, "nested mount")
}

func TestJSONKeepsIntegersThroughLoadModifySave(t *testing.T) {
	path := filepath.Join(tempDir(t), "state.json")
	writeFile(t, path, `{"id": 9007199254740993, "duration": 12.0, "name": "a<b>&c"}`+"\n", 0o600)
	data, _ := os.ReadFile(path)
	var state map[string]any
	if err := ReadJSON(data, &state); err != nil {
		t.Fatal(err)
	}
	state["extra"] = 1
	if err := AtomicWriteJSON(path, state); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(path)
	for _, want := range []string{`"id": 9007199254740993`, `"duration": 12.0`, `"name": "a<b>&c"`, `"extra": 1`} {
		if !strings.Contains(string(written), want) {
			t.Errorf("%s lacks %s", written, want)
		}
	}
	if !strings.HasSuffix(string(written), "}\n") || stat(t, path).Mode&0o7777 != 0o600 {
		t.Errorf("format or mode: %q", written)
	}
	wantError(t, ReadJSON([]byte(`{} {}`), &state), errs.InvalidJSON, "")
	wantError(t, ReadJSON([]byte(`{`), &state), errs.Invalid, "")
}

func TestAtomicWriteFileReplacesContentWithAPrivateFile(t *testing.T) {
	dir := tempDir(t)
	path := filepath.Join(dir, "config.yaml")
	writeFile(t, path, "old\n", 0o644)
	if err := AtomicWriteFile(path, []byte("new: 1\n")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new: 1\n" || stat(t, path).Mode&0o7777 != 0o600 {
		t.Fatalf("content %q mode %o", got, stat(t, path).Mode&0o7777)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temporary file left behind: %v", entries)
	}
	if err := AtomicWriteFile(filepath.Join(dir, "missing", "x"), nil); err == nil {
		t.Fatal("write into a missing directory succeeded")
	}
}

func TestAtomicCreateFileNeverReplacesAFile(t *testing.T) {
	dir := tempDir(t)
	path := filepath.Join(dir, "backup.yaml")
	if err := AtomicCreateFile(path, []byte("service: a\n")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "service: a\n" || stat(t, path).Mode&0o7777 != 0o600 {
		t.Fatalf("content %q mode %o", got, stat(t, path).Mode&0o7777)
	}
	wantError(t, AtomicCreateFile(path, []byte("service: b\n")), errs.Exists, "")
	if got, _ := os.ReadFile(path); string(got) != "service: a\n" {
		t.Fatalf("existing file replaced: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temporary file left behind: %v", entries)
	}
}
