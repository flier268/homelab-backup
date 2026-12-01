package security

// Cases Python's suite lacks, each pinning behaviour read from
// homelab_backup/security.py.

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestMountBoundarySortOrderDiffersLikePython(t *testing.T) {
	// sorted() of Path objects puts /a/b first; sorted() of str puts /a-b
	// first.
	records := []MountRecord{record("/", "ext4", 1), record("/a-b", "ext4", 2), record("/a/b", "ext4", 3)}
	_, err := ValidateMountBoundary("/", records)
	wantExactError(t, err, errs.ValueError, "nested mount is not supported: /a/b")
	err = ValidateDataMountBoundary("/", records)
	wantExactError(t, err, errs.ValueError, "nested mount is not supported: /a-b")
}

func TestEmptyRecordsReadMountinfoExceptForDataBoundary(t *testing.T) {
	// FINDINGS.md item 3: "records or mount_records()" vs "is None".
	previous := mountInfoPath
	mountInfoPath = filepath.Join(tempDir(t), "mountinfo")
	t.Cleanup(func() { mountInfoPath = previous })
	writeFile(t, mountInfoPath, "1 0 8:1 / / rw - ext4 /dev/x rw\n2 1 8:2 / /srv/n rw - ext4 /dev/y rw\n", 0o644)
	got, err := ContainingMount("/srv", []MountRecord{})
	if err != nil || got.MountID != 1 {
		t.Fatalf("ContainingMount: %+v, %v", got, err)
	}
	_, err = ValidateMountBoundary("/srv", []MountRecord{})
	wantExactError(t, err, errs.ValueError, "nested mount is not supported: /srv/n")
	if err := ValidateDataMountBoundary("/srv", []MountRecord{}); err != nil {
		t.Fatal(err)
	}
	wantExactError(t, ValidateDataMountBoundary("/srv", nil), errs.ValueError, "nested mount is not supported: /srv/n")
}

func TestMountRecordsDecodeErrorsAndLineBreaks(t *testing.T) {
	dir := tempDir(t)
	path := filepath.Join(dir, "mountinfo")
	writeFile(t, path, "1 0 8:1 / / rw - ext4 /dev/x rw\r\n2 1 8:2 / /a rw - ext4 /dev/y rw", 0o644)
	records, err := MountRecords(path)
	if err != nil || len(records) != 2 || records[1].MountPoint != "/a" {
		t.Fatalf("%+v, %v", records, err)
	}
	writeFile(t, path, "1 0 8:1 / /\xff rw - ext4 /dev/x rw\n", 0o644)
	_, err = MountRecords(path)
	wantError(t, err, errs.UnicodeDecodeError, "invalid start byte")
}

func TestLexicalAbsoluteUnknownUser(t *testing.T) {
	_, err := LexicalAbsolute("~no-such-user-x/y")
	wantExactError(t, err, errs.RuntimeError, "Could not determine home directory.")
}

func TestValidateControlDirectoryRefusals(t *testing.T) {
	root := tempDir(t)
	missing := filepath.Join(root, "missing", "deeper")
	_, err := ValidateControlDirectory(missing, ControlDirectoryOptions{})
	wantExactError(t, err, errs.ValueError, "control directory does not exist: "+filepath.Join(root, "missing"))
	if got, err := ValidateControlDirectory(missing, ControlDirectoryOptions{AllowMissing: true}); err != nil || got != missing {
		t.Fatalf("allow_missing: %q, %v", got, err)
	}
	file := filepath.Join(root, "file")
	writeFile(t, file, "", 0o600)
	_, err = ValidateControlDirectory(filepath.Join(file, "x"), ControlDirectoryOptions{AllowMissing: true})
	wantExactError(t, err, errs.ValueError, "control path component is not a real directory: "+file)
	link := filepath.Join(root, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	_, err = ValidateControlDirectory(filepath.Join(link, "x"), ControlDirectoryOptions{AllowMissing: true})
	wantExactError(t, err, errs.ValueError, "control path component is not a real directory: "+link)
}

func TestNonRootRelaxations(t *testing.T) {
	skipIfRoot(t)
	// A root-owned sticky world-writable directory is accepted when not
	// root, refused as root.
	sticky := unix.Stat_t{Mode: unix.S_IFDIR | 0o1777, Uid: 0}
	patchComponents(t, "/tmp")
	patchLstat(t, sticky)
	if _, err := ValidateControlDirectory("/tmp", ControlDirectoryOptions{}); err != nil {
		t.Fatalf("non-root: %v", err)
	}
	patchGeteuid(t, 0)
	_, err := ValidateControlDirectory("/tmp", ControlDirectoryOptions{})
	wantExactError(t, err, errs.RemediableValidationErrorKind, "control directory is group/world writable: /tmp")

	// The owner of "/" counts as root only when not root.
	patchGeteuid(t, 4242)
	previous := RootDirectoryUID
	RootDirectoryUID = 777
	t.Cleanup(func() { RootDirectoryUID = previous })
	patchLstat(t, unix.Stat_t{Mode: unix.S_IFDIR | 0o755, Uid: 777})
	if _, err := ValidateControlDirectory("/tmp", ControlDirectoryOptions{}); err != nil {
		t.Fatalf("overflow uid: %v", err)
	}
	_, err = ValidateControlDirectory("/tmp", ControlDirectoryOptions{OwnerUID: 5})
	wantExactError(t, err, errs.RemediableValidationErrorKind, "control directory is not owned by root: /tmp")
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
	wantExactError(t, err, errs.RemediableValidationErrorKind,
		"control file must not be accessible by group/others (mode 0640): "+path)
	if r := remediable(t, err); strings.Join(r.SuggestedCommand, " ") != "sudo chmod 600 -- "+path {
		t.Errorf("command %q", r.SuggestedCommand)
	}

	writeFile(t, path, "\xffbad", 0o600)
	_, err = ReadControlText(path, ControlFileOptions{})
	wantExactError(t, err, errs.UnicodeDecodeError, "'utf-8' codec can't decode byte 0xff in position 0: invalid start byte")

	_, err = ReadControlText(filepath.Join(dir, "absent"), ControlFileOptions{})
	wantExactError(t, err, errs.FileNotFoundError, "[Errno 2] No such file or directory: 'absent'")

	fifo := filepath.Join(dir, "fifo")
	mkfifo(t, fifo)
	_, err = ReadControlText(fifo, ControlFileOptions{AllowUnprotected: true})
	wantExactError(t, err, errs.ValueError, "control file must be a regular file: "+fifo)

	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = ReadControlText(sub, ControlFileOptions{AllowUnprotected: true})
	wantExactError(t, err, errs.ValueError, "control file must be a regular file: "+sub)

	// require_protected=False skips owner and mode, not the type check.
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
	wantExactError(t, err, errs.ValueError, "unsupported payload object: "+fifo)
	_, _, err = OpenDataPath(filepath.Join(dir, "absent"))
	wantExactError(t, err, errs.FileNotFoundError, "[Errno 2] No such file or directory: 'absent'")
	_, _, err = OpenDataPath(filepath.Join(file, "x"))
	wantExactError(t, err, errs.ValueError, "data path component is not a real directory: "+file)
	_, _, err = OpenDataPath(filepath.Join(dir, "absent", "x"))
	wantExactError(t, err, errs.FileNotFoundError, "[Errno 2] No such file or directory: 'absent'")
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
		OnCreate:       func(string, FileIdentity) error { return errs.Runtime("claim failed") },
	})
	wantExactError(t, err, errs.RuntimeError, "claim failed")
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
	wantExactError(t, err, errs.ValueError, "refusing to remove cross-device directory: proc")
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
	wantExactError(t, err, errs.ValueError, "control path component is not a real directory: "+link)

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
	wantExactError(t, err, errs.ValueError, "workspace must not be a symbolic link: "+linked)
	file := filepath.Join(root, "file-work")
	writeFile(t, file, "", 0o600)
	_, err = EnsurePrivateDirectory(file, false)
	// validate_control_root rejects the file before mkdir is attempted.
	wantExactError(t, err, errs.ValueError, "control path component is not a real directory: "+file)

	_, err = ValidateControlRoot(filepath.Join(root, "absent"), ControlRootOptions{})
	wantExactError(t, err, errs.ValueError, "control root does not exist: "+filepath.Join(root, "absent"))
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
	wantError(t, err, errs.FileExistsError, "[Errno 17] File exists: '.target.")
	_, err = AtomicCopyFile(root, target, AtomicCopyOptions{})
	wantExactError(t, err, errs.ValueError, "atomic source is not a regular file: "+root)
	if leftovers, _ := filepath.Glob(filepath.Join(root, ".*.tmp")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %q", leftovers)
	}
}

func TestAtomicWriteJSONMatchesPythonBytes(t *testing.T) {
	// testdata/atomic_write_json.golden was written by Python's
	// json.dumps(d, ensure_ascii=False, indent=2) + '\n' for this data,
	// built in the same insertion order (including a reassignment, which
	// keeps its position, and a delete followed by a re-add, which moves
	// the key to the end).
	want, err := os.ReadFile("testdata/atomic_write_json.golden")
	if err != nil {
		t.Fatal(err)
	}
	tenth, fifth := 0.1, 0.2 // runtime addition: Go constants are exact
	d := &JSONObject{}
	d.Set("service", "demo")
	d.Set("last_result", "failure")
	d.Set("first_seen_at", "2026-01-01T00:00:00.123456+08:00")
	d.Set("last_duration_seconds", 12.0)
	d.Set("floats", []any{1.0, 1e16, 1e-05, 0.0001, 1e15, 123456789.123, math.Copysign(0, -1), tenth + fifth, 5e-324,
		1.7976931348623157e308, math.NaN(), math.Inf(1), math.Inf(-1), 2.5,
		100.0, 1e22, 1.5e-7, 0.5, 1234567890123456.7, 12345678901234567.0, 3.0e-5})
	d.Set("ints", []any{0, -1, int64(1<<53 + 1), int64(math.MaxInt64)})
	d.Set("text", "quote \" backslash \\ nl \n cr \r tab \t bs \b ff \f nul \x00 us \x1f "+
		"del \x7f é 中文     emoji \U0001f600 <>&'")
	d.Set("empty_list", []any{})
	d.Set("empty_obj", &JSONObject{})
	d.Set("nested", NewJSONObject("z", 1, "a", []any{NewJSONObject("k", nil, "b", false), []string{}, [][]any{{}}}, "m", JSONObject{}))
	d.Set("last_result", "success")
	d.Set("tuple", [2]any{1, "two"})
	d.Delete("first_seen_at")
	d.Set("first_seen_at", "later")
	d.Set("ключ", true)

	got, err := dumpJSON(d)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		t.Fatalf("encoder output differs from Python at byte %d: got %q, want %q", i, got[i:min(i+40, len(got))], want[i:min(i+40, len(want))])
	}

	path := filepath.Join(tempDir(t), "state.json")
	if err := AtomicWriteJSON(path, d); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(path)
	if string(written) != string(want) {
		t.Fatal("AtomicWriteJSON bytes differ from Python")
	}
	if mode := stat(t, path).Mode & 0o7777; mode != 0o600 {
		t.Errorf("mode %o", mode)
	}

	// Round trip: a decoded Python file is written back unchanged. Python's
	// json.loads cannot read NaN back from Go's decoder either way, so drop
	// the non-finite values first.
	decodable := strings.NewReplacer("    NaN,\n", "", "    Infinity,\n", "", "    -Infinity,\n", "").Replace(string(want))
	var loaded JSONObject
	if err := json.Unmarshal([]byte(decodable), &loaded); err != nil {
		t.Fatal(err)
	}
	again, err := dumpJSON(&loaded)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != decodable {
		t.Fatalf("round trip differs:\n%s\nwant:\n%s", again, decodable)
	}
}

func TestAtomicWriteJSONRefusesGoMaps(t *testing.T) {
	dir := tempDir(t)
	path := filepath.Join(dir, "state.json")
	err := AtomicWriteJSON(path, NewJSONObject("inner", map[string]any{"a": 1}))
	wantError(t, err, errs.TypeError, "Go maps have no key order")
	if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
		t.Fatal("target written")
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".*.tmp")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %q", leftovers)
	}
}

func TestPythonFloatRepr(t *testing.T) {
	cases := map[float64]string{
		1: "1.0", 0.1: "0.1", 1e16: "1e+16", 9999999999999998: "9999999999999998.0",
		1e-4: "0.0001", 1e-5: "1e-05", 123e300: "1.23e+302", -1.5: "-1.5", 1e100: "1e+100",
	}
	for value, want := range cases {
		if got := pyFloatRepr(value); got != want {
			t.Errorf("repr(%v) = %q, want %q", value, got, want)
		}
	}
	for text, want := range map[string]string{"10": "10", "-0": "0", "1.0": "1.0", "1e2": "100.0", "1E400": "Infinity", "007": "7"} {
		if got, err := pyNumberText(json.Number(text)); err != nil || got != want {
			t.Errorf("%s -> %q, %v; want %q", text, got, err, want)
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
	if err := ValidateSourceTree(fd, dir, "btrfs", nil); err != nil || len(fake.Calls) != 0 {
		t.Fatalf("%v, calls %d", err, len(fake.Calls))
	}
	patchGeteuid(t, 0)
	fake.Push(runner.Result{ReturnCode: 1}, nil)
	err = ValidateSourceTree(fd, dir+"/", "btrfs", nil)
	wantExactError(t, err, errs.RuntimeError, "cannot inspect Btrfs subvolumes below "+dir)
	fake.Push(runner.Result{ReturnCode: 0, Stdout: " \n"}, nil)
	if err := ValidateSourceTree(fd, dir, "btrfs", nil); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSourceTree(fd, dir, "ext4", nil); err != nil || fake.Remaining() != 0 {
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
	wantExactError(t, err, errs.RuntimeError, "cannot enumerate Docker containers")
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
	wantExactError(t, err, errs.RuntimeError, "cannot inspect Docker containers")
	// Targets are checked only after the docker calls, as in Python.
	fake.Push(runner.Result{Stdout: "a\n"}, nil)
	fake.Push(runner.Result{Stdout: "[]"}, nil)
	_, err = DockerMountUsers([]string{"relative"}, nil, DockerMountUsersOptions{})
	wantExactError(t, err, errs.ValueError, "path must be absolute: relative")
	// Read-only mounts count with writable_only=False; Name is the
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
		"json map refused": func() { expectErr(AtomicWriteJSON(filepath.Join(dir, "j"), map[string]any{})) },
		"json ok":          func() { _ = AtomicWriteJSON(filepath.Join(dir, "j"), NewJSONObject()) },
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
		"source tree not a mount":   func() { _ = ValidateSourceTree(0, "relative", "", nil) },
		"remove cross missing path": func() { expectErr(ClearControlLeaf(filepath.Join(dir, "absent", "x"))) },
	}
	for name, fn := range cases {
		checkNoFDLeak(t, name, fn)
	}
}
