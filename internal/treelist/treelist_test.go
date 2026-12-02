package treelist

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func mustWrite(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func list(t *testing.T, root string) string {
	t.Helper()
	var out bytes.Buffer
	if err := Write(&out, root); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestWriteNestedTreeOrderSymlinkAndSpecialFiles(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"b/inner", "a", "ünï"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(root, "b", "inner", "f.txt"))
	mustWrite(t, filepath.Join(root, "b", "z"))
	mustWrite(t, filepath.Join(root, "a", "x"))
	mustWrite(t, filepath.Join(root, "top"))
	mustWrite(t, filepath.Join(root, OutputName))
	// A symlink to a directory is listed but not entered; a dangling one too.
	if err := os.Symlink("a", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := Header + "\n" +
		`{"path": "a", "type": "directory"}` + "\n" +
		`{"path": "b", "type": "directory"}` + "\n" +
		`{"path": "dangling", "type": "symlink"}` + "\n" +
		`{"path": "link", "type": "symlink"}` + "\n" +
		`{"path": "top", "type": "file"}` + "\n" +
		`{"path": "ünï", "type": "directory"}` + "\n" +
		`{"path": "a/x", "type": "file"}` + "\n" +
		`{"path": "b/inner", "type": "directory"}` + "\n" +
		`{"path": "b/z", "type": "file"}` + "\n" +
		`{"path": "b/inner/f.txt", "type": "file"}` + "\n"
	if got := list(t, root); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteOnlySkipsTopLevelOutputName(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "sub", OutputName))
	got := list(t, root)
	if !strings.Contains(got, `"sub/`+OutputName+`"`) {
		t.Fatal(got)
	}
}

func TestWriteEscapesNamesLikePythonJSON(t *testing.T) {
	root := t.TempDir()
	names := []string{"a b", "tab\there", "line\nbreak", "q\"uote", `back\slash`, "bell\x07", "esc\x1b", "del\x7f", "u s", "世界", "cr\rff\fbs\b"}
	for _, name := range names {
		mustWrite(t, filepath.Join(root, name))
	}
	got := list(t, root)
	for _, want := range []string{
		`"path": "a b"`, `"path": "tab\there"`, `"path": "line\nbreak"`, `"path": "q\"uote"`,
		`"path": "back\\slash"`, `"path": "bell\u0007"`, `"path": "esc\u001b"`, "\"path\": \"del\x7f\"",
		"\"path\": \"u s\"", `"path": "世界"`, `"path": "cr\rff\fbs\b"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
	// Every entry stays on one line.
	if n := strings.Count(got, "\n"); n != len(names)+1 {
		t.Fatalf("%d lines for %d names", n, len(names))
	}
}

func TestWriteRejectsNonUTF8NameWithoutPartialOutput(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "good"))
	if err := os.WriteFile(filepath.Join(root, "bad\xff"), nil, 0o644); err != nil {
		t.Skip("filesystem rejects non-UTF-8 names:", err)
	}
	var out bytes.Buffer
	err := Write(&out, root)
	if err == nil || !strings.Contains(err.Error(), "UTF-8") || out.Len() != 0 {
		t.Fatalf("err %v, output %q", err, out.String())
	}
}

func TestWriteSkipsNonUTF8SpecialFile(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe\xff"), 0o644); err != nil {
		t.Skip("filesystem rejects non-UTF-8 names:", err)
	}
	if got := list(t, root); got != Header+"\n" {
		t.Fatal(got)
	}
}

func TestWriteListsUnreadableDirectoryWithoutChildren(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "after"))
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	want := Header + "\n" +
		`{"path": "after", "type": "file"}` + "\n" +
		`{"path": "locked", "type": "directory"}` + "\n"
	if got := list(t, root); got != want {
		t.Fatalf("got:\n%s", got)
	}
}

func TestWriteRootMustBeAReadableDirectory(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "f")
	mustWrite(t, file)
	for _, bad := range []string{file, filepath.Join(root, "missing")} {
		var out bytes.Buffer
		if err := Write(&out, bad); err == nil || out.Len() != 0 {
			t.Errorf("%s: err %v, output %q", bad, err, out.String())
		}
	}
}

func TestWriteEmptyDirectoryIsHeaderOnly(t *testing.T) {
	if got := list(t, t.TempDir()); got != Header+"\n" {
		t.Fatal(got)
	}
}
