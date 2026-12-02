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
		{Invalid, Recoverable, true},
		{InvalidJSON, Invalid, true},
		{RemediableInvalid, Invalid, true},
		{NotFound, OS, true},
		{MissingKey, Recoverable, true},
		{TimedOut, Recoverable, true},
		{Exists, OS, true},
		{Permission, OS, true},
		{NotDir, OS, true},
		{WrongType, Recoverable, true},
		{Recoverable, Any, true},
		{Any, Recoverable, false},
		{Failed, Invalid, false},
		{ExitRequest, Recoverable, false},
		{UserInterrupt, Recoverable, false},
		{ExitRequest, Any, true},
	}
	for _, c := range cases {
		if got := c.kind.Is(c.target); got != c.want {
			t.Errorf("%s.Is(%s) = %v, want %v", c.kind.Name(), c.target.Name(), got, c.want)
		}
	}
}

// The external names are a compatibility contract: they reach user scripts in
// BACKUPCTL_FAILURE_TYPE and the BACKUPCTL_DEBUG=1 output, and parity fixtures
// record them. Renaming a Go identifier must never change this table.
func TestExternalNames(t *testing.T) {
	cases := []struct {
		kind *Kind
		name string
	}{
		{Any, "BaseException"},
		{ExitRequest, "SystemExit"},
		{UserInterrupt, "KeyboardInterrupt"},
		{Recoverable, "Exception"},
		{Invalid, "ValueError"},
		{InvalidJSON, "JSONDecodeError"},
		{Failed, "RuntimeError"},
		{WrongType, "TypeError"},
		{MissingKey, "KeyError"},
		{OS, "OSError"},
		{NotFound, "FileNotFoundError"},
		{Exists, "FileExistsError"},
		{Permission, "PermissionError"},
		{NotDir, "NotADirectoryError"},
		{TimedOut, "TimeoutExpired"},
		{RemediableInvalid, "RemediableValidationError"},
	}
	for _, c := range cases {
		if got := c.kind.Name(); got != c.name {
			t.Errorf("external name %q, want %q", got, c.name)
		}
	}
	// Errnos that only get an unexported kind still report the old name.
	for errno, name := range map[syscall.Errno]string{
		syscall.EISDIR: "IsADirectoryError", syscall.EAGAIN: "BlockingIOError",
		syscall.ECHILD: "ChildProcessError", syscall.EPIPE: "BrokenPipeError",
		syscall.ECONNABORTED: "ConnectionAbortedError", syscall.ECONNREFUSED: "ConnectionRefusedError",
		syscall.ECONNRESET: "ConnectionResetError", syscall.EINTR: "InterruptedError",
		syscall.ESRCH: "ProcessLookupError", syscall.ETIMEDOUT: "TimeoutError",
	} {
		if got := KindOf(errno).Name(); got != name {
			t.Errorf("errno %d: external name %q, want %q", int(errno), got, name)
		}
	}
	if got := KindOf(interruptError{}).Name(); got != "KeyboardInterrupt" {
		t.Errorf("interrupt: %q", got)
	}
}

func TestCustomKind(t *testing.T) {
	docsError := NewKind("DocsError", Failed)
	err := New(docsError, "cannot open guide")
	if KindOf(err).Name() != "DocsError" || !Is(err, Failed) || Is(err, Invalid) {
		t.Fatalf("custom kind not matched: %v", KindOf(err).Name())
	}
}

func TestErrorfKeepsCauseButTakesOuterKind(t *testing.T) {
	cause := Invalidf("bad value")
	err := Errorf(Failed, "cannot read state: %w", cause)
	if err.Error() != "cannot read state: bad value" {
		t.Fatalf("message %q", err.Error())
	}
	if KindOf(err) != Failed || Is(err, Invalid) {
		t.Fatal("outer kind must win, like except on the raised object")
	}
	if !errors.Is(err, cause) {
		t.Fatal("cause not reachable")
	}
	// A kind-less wrapper is transparent.
	if KindOf(fmt.Errorf("context: %w", cause)) != Invalid {
		t.Fatal("fmt wrapper hid the kind")
	}
}

func TestKindOfFallbacks(t *testing.T) {
	if KindOf(nil) != nil || Is(nil, Recoverable) {
		t.Fatal("nil error has a kind")
	}
	if KindOf(errors.New("plain")) != Recoverable {
		t.Fatal("plain error is not Exception")
	}
	_, err := os.Open("/nonexistent/x")
	if KindOf(err) != NotFound || !Is(err, OS) {
		t.Fatalf("os error kind %s", KindOf(err).Name())
	}
}

func TestErrnoClasses(t *testing.T) {
	// Each errno maps to the matching OS subkind.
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
	if !Is(syscall.EPIPE, OS) || !Is(syscall.EPIPE, Recoverable) {
		t.Fatal("BrokenPipeError hierarchy")
	}
}

func TestOSErrorMessages(t *testing.T) {
	cases := []struct {
		err  error
		kind *Kind
		msg  string
	}{
		{FromErrno(syscall.ENOENT, "restic"), NotFound, "restic: no such file or directory"},
		{FromErrno(syscall.EACCES, "./x"), Permission, "./x: permission denied"},
		{FromErrno(syscall.EXDEV, "a", "b"), OS, "a -> b: invalid cross-device link"},
		{FromErrno(syscall.ENOTDIR), NotDir, "not a directory"},
		{FromOS(&fs.PathError{Op: "open", Path: "/srv/a", Err: syscall.EEXIST}), Exists, "open /srv/a: file exists"},
		{FromOS(&os.LinkError{Op: "rename", Old: "x", New: "y", Err: syscall.ENOTEMPTY}), OS, "rename x y: directory not empty"},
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

func TestQuote(t *testing.T) {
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
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q) = %s, want %s", in, got, want)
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
	if Is(err, Recoverable) || !Is(err, ExitRequest) {
		t.Fatal("SystemExit must not be an Exception")
	}
	if Exit(75).Error() != "75" || ExitMessage("ERROR: x").(*ExitError).Code != 1 {
		t.Fatal("exit formatting")
	}
}

func TestAddNote(t *testing.T) {
	primary := Failedf("primary failure")
	noted := AddNote(primary, "first")
	noted = AddNote(noted, "second")
	if noted.Error() != "primary failure" || KindOf(noted) != Failed {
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
	if !Is(cmd, Invalid) || KindOf(cmd).Name() != "RemediableValidationError" {
		t.Fatal("remediable error kind")
	}
	want := "directory is group writable: /srv/a b\n    suggested fix: sudo chmod go-w -- '/srv/a b'"
	if got := cmd.Error() + Suggestion(cmd); got != want {
		t.Fatalf("got %q", got)
	}
	action := NewRemediableAction("bad owner", "review this directory manually")
	if got := FormatRemediable("config", action); got != "config: bad owner\n    suggested action: review this directory manually" {
		t.Fatalf("got %q", got)
	}
	if got := FormatRemediable("context", Invalidf("plain")); got != "context: plain" {
		t.Fatalf("got %q", got)
	}
	// Only the raised error counts, not one in its cause chain.
	wrapped := Errorf(Failed, "outer: %w", cmd)
	if got := FormatRemediable("context", wrapped); got != "context: outer: directory is group writable: /srv/a b" {
		t.Fatalf("got %q", got)
	}
}
