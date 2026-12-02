package errs

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"testing"

	"github.com/flier268/homelab-backup/internal/stdio"
)

func TestKindHierarchy(t *testing.T) {
	cases := []struct {
		kind, target *Kind
		want         bool
	}{
		{ValueError, Exception, true},
		{JSONDecodeError, ValueError, true},
		{RemediableValidationErrorKind, ValueError, true},
		{FileNotFoundError, OSError, true},
		{KeyError, LookupError, true},
		{TimeoutExpired, SubprocessError, true},
		{RuntimeError, ValueError, false},
		{SystemExit, Exception, false},
		{KeyboardInterrupt, Exception, false},
		{SystemExit, BaseException, true},
	}
	for _, c := range cases {
		if got := c.kind.Is(c.target); got != c.want {
			t.Errorf("%s.Is(%s) = %v, want %v", c.kind.Name(), c.target.Name(), got, c.want)
		}
	}
}

func TestCustomKind(t *testing.T) {
	docsError := NewKind("DocsError", RuntimeError)
	err := New(docsError, "cannot open guide")
	if KindOf(err).Name() != "DocsError" || !Is(err, RuntimeError) || Is(err, ValueError) {
		t.Fatalf("custom kind not matched: %v", KindOf(err).Name())
	}
}

func TestErrorfKeepsCauseButTakesOuterKind(t *testing.T) {
	cause := Value("bad value")
	err := Errorf(RuntimeError, "cannot read state: %w", cause)
	if err.Error() != "cannot read state: bad value" {
		t.Fatalf("message %q", err.Error())
	}
	if KindOf(err) != RuntimeError || Is(err, ValueError) {
		t.Fatal("outer kind must win, like except on the raised object")
	}
	if !errors.Is(err, cause) {
		t.Fatal("cause not reachable")
	}
	// A kind-less wrapper is transparent.
	if KindOf(fmt.Errorf("context: %w", cause)) != ValueError {
		t.Fatal("fmt wrapper hid the kind")
	}
}

func TestKindOfFallbacks(t *testing.T) {
	if KindOf(nil) != nil || Is(nil, Exception) {
		t.Fatal("nil error has a kind")
	}
	if KindOf(errors.New("plain")) != Exception {
		t.Fatal("plain error is not Exception")
	}
	_, err := os.Open("/nonexistent/x")
	if KindOf(err) != FileNotFoundError || !Is(err, OSError) {
		t.Fatalf("os error kind %s", KindOf(err).Name())
	}
}

func TestErrnoClasses(t *testing.T) {
	// Python's errno -> OSError subclass table (PEP 3151).
	cases := map[syscall.Errno]string{
		syscall.ENOENT: "FileNotFoundError", syscall.EEXIST: "FileExistsError",
		syscall.EACCES: "PermissionError", syscall.EPERM: "PermissionError",
		syscall.ENOTDIR: "NotADirectoryError", syscall.EISDIR: "IsADirectoryError",
		syscall.EAGAIN: "BlockingIOError", syscall.ECHILD: "ChildProcessError",
		syscall.EPIPE: "BrokenPipeError", syscall.ESHUTDOWN: "BrokenPipeError",
		syscall.ECONNABORTED: "ConnectionAbortedError", syscall.ECONNREFUSED: "ConnectionRefusedError",
		syscall.ECONNRESET: "ConnectionResetError", syscall.EINTR: "InterruptedError",
		syscall.ESRCH: "ProcessLookupError", syscall.ETIMEDOUT: "TimeoutError",
		syscall.EXDEV: "OSError",
	}
	for errno, want := range cases {
		if got := KindOf(errno).Name(); got != want {
			t.Errorf("errno %d: %s, want %s", int(errno), got, want)
		}
	}
	if !Is(syscall.EPIPE, ConnectionError) || !Is(syscall.EPIPE, OSError) {
		t.Fatal("BrokenPipeError hierarchy")
	}
}

func TestOSErrorMessages(t *testing.T) {
	cases := []struct {
		err  error
		kind *Kind
		msg  string
	}{
		{OSErrorFor(syscall.ENOENT, "restic"), FileNotFoundError, "[Errno 2] No such file or directory: 'restic'"},
		{OSErrorFor(syscall.EACCES, "./x"), PermissionError, "[Errno 13] Permission denied: './x'"},
		{OSErrorFor(syscall.EXDEV, "a", "b"), OSError, "[Errno 18] Invalid cross-device link: 'a' -> 'b'"},
		{OSErrorFor(syscall.ENOTDIR), NotADirectoryError, "[Errno 20] Not a directory"},
		{FromOS(&fs.PathError{Op: "open", Path: "/srv/a", Err: syscall.EEXIST}), FileExistsError, "[Errno 17] File exists: '/srv/a'"},
		{FromOS(&os.LinkError{Op: "rename", Old: "x", New: "y", Err: syscall.ENOTEMPTY}), OSError, "[Errno 39] Directory not empty: 'x' -> 'y'"},
	}
	for _, c := range cases {
		if KindOf(c.err) != c.kind || c.err.Error() != c.msg {
			t.Errorf("got %s %q, want %s %q", KindOf(c.err).Name(), c.err.Error(), c.kind.Name(), c.msg)
		}
	}
	plain := errors.New("x")
	if FromOS(plain) != plain {
		t.Fatal("FromOS changed a non-OS error")
	}
}

func TestPyRepr(t *testing.T) {
	cases := map[string]string{
		"abc":   `'abc'`,
		"a'b":   `"a'b"`,
		`a'b"c`: `'a\'b"c'`,
		"a\\b":  `'a\\b'`,
		"l\n\t": `'l\n\t'`,
		"\x01":  `'\x01'`,
		"é":     `'é'`,
		"":      `''`,
	}
	for in, want := range cases {
		if got := PyRepr(in); got != want {
			t.Errorf("PyRepr(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestExitAndDie(t *testing.T) {
	var errOut bytes.Buffer
	t.Cleanup(stdio.Swap(nil, &errOut))
	err := Die("config missing")
	if errOut.String() != "ERROR: config missing\n" {
		t.Fatalf("stderr %q", errOut.String())
	}
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatalf("Die returned %#v", err)
	}
	if Is(err, Exception) || !Is(err, SystemExit) {
		t.Fatal("SystemExit must not be an Exception")
	}
	if Exit(75).Error() != "75" || ExitMessage("ERROR: x").(*ExitError).Code != 1 {
		t.Fatal("exit formatting")
	}
}

func TestAddNote(t *testing.T) {
	primary := Runtime("primary failure")
	noted := AddNote(primary, "first")
	noted = AddNote(noted, "second")
	if noted.Error() != "primary failure" || KindOf(noted) != RuntimeError {
		t.Fatal("note changed message or kind")
	}
	if got := Notes(noted); len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("notes %v", got)
	}
	if !errors.Is(noted, primary) {
		t.Fatal("noted error does not unwrap")
	}
	if Notes(primary) != nil || AddNote(nil, "x") != nil {
		t.Fatal("unexpected notes")
	}
}

func TestFormatRemediable(t *testing.T) {
	cmd := NewRemediableCommand("directory is group writable: /srv/a b", "sudo", "chmod", "go-w", "--", "/srv/a b")
	if !Is(cmd, ValueError) || KindOf(cmd).Name() != "RemediableValidationError" {
		t.Fatal("remediable error kind")
	}
	want := "RemediableValidationError: directory is group writable: /srv/a b\n    suggested fix: sudo chmod go-w -- '/srv/a b'"
	if got := FormatRemediable(KindOf(cmd).Name(), cmd); got != want {
		t.Fatalf("got %q", got)
	}
	action := NewRemediableAction("bad owner", "review this directory manually")
	if got := FormatRemediable("config", action); got != "config: bad owner\n    suggested action: review this directory manually" {
		t.Fatalf("got %q", got)
	}
	if got := FormatRemediable("ValueError", Value("plain")); got != "ValueError: plain" {
		t.Fatalf("got %q", got)
	}
	// Only the raised error counts, not one in its cause chain.
	wrapped := Errorf(RuntimeError, "outer: %w", cmd)
	if got := FormatRemediable("RuntimeError", wrapped); got != "RuntimeError: outer: directory is group writable: /srv/a b" {
		t.Fatalf("got %q", got)
	}
}
