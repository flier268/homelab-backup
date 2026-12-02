// Package errs defines the error categories ("kinds") that backupctl's
// control flow depends on, and the helpers that attach them to Go errors.
//
// A Kind is a name plus a parent kind. Call sites return errors of a kind
// (Value for invalid input, Runtime for a failed operation, ...) and callers
// decide what to do with Is(err, kind), which follows the parent chain:
// CommandError is a RuntimeError, RemediableValidationError and
// JSONDecodeError are ValueErrors, and so on. Kind matching looks at the
// outermost error in the chain that carries a kind, so wrapping an error with
// a different kind changes how callers treat it; a plain fmt.Errorf with %w
// is transparent and keeps the inner kind.
//
// The kind hierarchy is deliberately small and mirrors the error classes of
// earlier (Python-based) releases, because two things outside this process
// depend on those names: the BACKUPCTL_FAILURE_TYPE variable that on_failure
// actions receive (user scripts may branch on it), and the exit handling in
// cmd/backupctl, which treats an ExitError (SystemExit) and an interrupt
// (KeyboardInterrupt) differently from ordinary failures. Kind names are not
// printed in operator-facing messages; they appear only in
// BACKUPCTL_FAILURE_TYPE and in BACKUPCTL_DEBUG=1 output.
//
// Common constructors:
//
//   - invalid input                     -> errs.Value("...")
//   - failed operation with a cause     -> errs.Errorf(errs.RuntimeError, "...: %w", err)
//   - OS error from a Go call           -> errs.FromOS(err)
//   - test for a category               -> errs.Is(err, errs.ValueError)
//   - name of the category              -> errs.KindOf(err).Name()
//   - exit with a status / message      -> errs.Exit(n) / errs.Die(msg)
//
// Interrupts (SIGINT, see interrupt.go) are special: a chain that contains
// one is a KeyboardInterrupt, so cleanup code never swallows it by wrapping.
//
// Allowed internal imports: shlex, stdio.
package errs

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/shlex"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// Kind is an error category: a name and a parent category.
type Kind struct {
	name   string
	parent *Kind
}

// NewKind declares an error category. Packages with their own category
// (DocsError, UpgradeError, ActionTimeoutError, ...) declare it once as a
// package-level variable:
//
//	var DocsError = errs.NewKind("DocsError", errs.RuntimeError)
func NewKind(name string, parent *Kind) *Kind {
	if parent == nil {
		panic("errs.NewKind: parent is required")
	}
	return &Kind{name: name, parent: parent}
}

// Name returns the kind name used in BACKUPCTL_FAILURE_TYPE.
func (k *Kind) Name() string { return k.name }

// Is reports whether k is target or a subclass of target.
func (k *Kind) Is(target *Kind) bool {
	for c := k; c != nil; c = c.parent {
		if c == target {
			return true
		}
	}
	return false
}

// The kinds the code base returns and tests for. The names are kept for
// compatibility with earlier releases (see the package comment).
var (
	BaseException     = &Kind{name: "BaseException"}
	SystemExit        = NewKind("SystemExit", BaseException)
	KeyboardInterrupt = NewKind("KeyboardInterrupt", BaseException)
	Exception         = NewKind("Exception", BaseException)

	ValueError = NewKind("ValueError", Exception)
	// JSONDecodeError is json.JSONDecodeError, a ValueError subclass.
	JSONDecodeError = NewKind("JSONDecodeError", ValueError)
	RuntimeError    = NewKind("RuntimeError", Exception)
	TypeError       = NewKind("TypeError", Exception)
	LookupError     = NewKind("LookupError", Exception)
	KeyError        = NewKind("KeyError", LookupError)
	IndexError      = NewKind("IndexError", LookupError)

	OSError            = NewKind("OSError", Exception)
	FileNotFoundError  = NewKind("FileNotFoundError", OSError)
	FileExistsError    = NewKind("FileExistsError", OSError)
	PermissionError    = NewKind("PermissionError", OSError)
	NotADirectoryError = NewKind("NotADirectoryError", OSError)
	IsADirectoryError  = NewKind("IsADirectoryError", OSError)
	BlockingIOError    = NewKind("BlockingIOError", OSError)
	ChildProcessError  = NewKind("ChildProcessError", OSError)
	InterruptedError   = NewKind("InterruptedError", OSError)
	ProcessLookupError = NewKind("ProcessLookupError", OSError)
	TimeoutError       = NewKind("TimeoutError", OSError)
	ConnectionError    = NewKind("ConnectionError", OSError)
	// The Connection* kinds and BrokenPipeError are ConnectionError
	// subkinds.
	BrokenPipeError        = NewKind("BrokenPipeError", ConnectionError)
	ConnectionAbortedError = NewKind("ConnectionAbortedError", ConnectionError)
	ConnectionRefusedError = NewKind("ConnectionRefusedError", ConnectionError)
	ConnectionResetError   = NewKind("ConnectionResetError", ConnectionError)

	// SubprocessError and TimeoutExpired: runner.Run returns TimeoutExpired
	// when Options.Timeout fires.
	SubprocessError = NewKind("SubprocessError", Exception)
	TimeoutExpired  = NewKind("TimeoutExpired", SubprocessError)
)

// Kinded is implemented by every error type that carries a kind.
// Custom error types with extra fields (runner.CommandError,
// RemediableValidationError) implement it so KindOf and Is see them.
type Kinded interface {
	error
	Kind() *Kind
}

// Error is a plain error of one kind: the message and an optional cause.
type Error struct {
	kind  *Kind
	msg   string
	cause error
}

func (e *Error) Error() string { return e.msg }
func (e *Error) Kind() *Kind   { return e.kind }
func (e *Error) Unwrap() error { return e.cause }

// New returns an error of kind k with message msg.
func New(k *Kind, msg string) error { return &Error{kind: k, msg: msg} }

// Errorf formats like fmt.Errorf. A %w verb records the cause, so
// errors.Is/As still reach it, but the kind of the result is k.
func Errorf(k *Kind, format string, args ...any) error {
	wrapped := fmt.Errorf(format, args...)
	return &Error{kind: k, msg: wrapped.Error(), cause: errors.Unwrap(wrapped)}
}

// Value is shorthand for Errorf(ValueError, ...).
func Value(format string, args ...any) error { return Errorf(ValueError, format, args...) }

// Runtime is shorthand for Errorf(RuntimeError, ...).
func Runtime(format string, args ...any) error { return Errorf(RuntimeError, format, args...) }

// KindOf returns the kind of err: KeyboardInterrupt when an interrupt is
// anywhere in the chain (see containsInterrupt); else the kind of the
// outermost error in the chain that has one; for bare OS errors the OSError
// subkind that matches the errno; otherwise Exception.
// KindOf(nil) is nil.
func KindOf(err error) *Kind {
	if err == nil {
		return nil
	}
	if containsInterrupt(err) {
		return KeyboardInterrupt
	}
	var kinded Kinded
	if errors.As(err, &kinded) {
		return kinded.Kind()
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errnoKind(errno)
	}
	return Exception
}

// Is reports whether err is of kind k or one of its subkinds.
func Is(err error, k *Kind) bool {
	kind := KindOf(err)
	return kind != nil && kind.Is(k)
}

func errnoKind(errno syscall.Errno) *Kind {
	switch errno {
	case syscall.ENOENT:
		return FileNotFoundError
	case syscall.EEXIST:
		return FileExistsError
	case syscall.EACCES, syscall.EPERM:
		return PermissionError
	case syscall.ENOTDIR:
		return NotADirectoryError
	case syscall.EISDIR:
		return IsADirectoryError
	case syscall.EAGAIN, syscall.EALREADY, syscall.EINPROGRESS:
		return BlockingIOError
	case syscall.ECHILD:
		return ChildProcessError
	case syscall.EPIPE, syscall.ESHUTDOWN:
		return BrokenPipeError
	case syscall.ECONNABORTED:
		return ConnectionAbortedError
	case syscall.ECONNREFUSED:
		return ConnectionRefusedError
	case syscall.ECONNRESET:
		return ConnectionResetError
	case syscall.EINTR:
		return InterruptedError
	case syscall.ESRCH:
		return ProcessLookupError
	case syscall.ETIMEDOUT:
		return TimeoutError
	}
	return OSError
}

// OSErrorFor builds the error for a failed system call: the kind follows the
// errno, and the message is "FILE: reason" (or "OLD -> NEW: reason" for
// two-path calls such as rename). Pass no filename for errors without one.
func OSErrorFor(errno syscall.Errno, filenames ...string) error {
	msg := errno.Error()
	if len(filenames) > 0 {
		prefix := filenames[0]
		if len(filenames) > 1 {
			prefix += " -> " + filenames[1]
		}
		msg = prefix + ": " + msg
	}
	return &Error{kind: errnoKind(errno), msg: msg, cause: errno}
}

// FromOS gives Go's *fs.PathError, *os.LinkError and syscall.Errno the OSError
// subkind that matches their errno (see errnoKind). The message stays Go's
// own ("open /x: no such file or directory"). Other errors, including those
// that already carry a kind, are returned unchanged.
func FromOS(err error) error {
	var kinded Kinded
	if err == nil || errors.As(err, &kinded) {
		return err
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return &Error{kind: errnoKind(errno), msg: err.Error(), cause: err}
	}
	return err
}

// Quote returns s in single quotes for messages and command echo lines. A
// name that contains a single quote but no double quote is wrapped in double
// quotes instead; backslashes and non-printable characters are escaped
// (\n, \xNN, \uNNNN, \UNNNNNNNN), so the result is always one printable
// line.
func Quote(s string) string {
	quote := byte('\'')
	if strings.IndexByte(s, '\'') >= 0 && strings.IndexByte(s, '"') < 0 {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == rune(quote) || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == utf8.RuneError:
			// Keep invalid UTF-8 visible.
			b.WriteString(`�`)
		case unicode.IsPrint(r) || r == ' ':
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// ExitError asks the process to exit with a status (kind SystemExit). It
// must be returned up the stack to cmd/backupctl, never handled by os.Exit
// deep in the code, so deferred cleanup (lock release, rollbacks) still
// runs. "Catch everything" handlers use errs.Is(err, errs.Exception), which
// is false for ExitError, so a requested exit is never treated as a failure.
type ExitError struct {
	// Code is the process exit status.
	Code int
	// Message, when non-empty, is printed to stderr on exit.
	Message string
}

func (e *ExitError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprint(e.Code)
}
func (e *ExitError) Kind() *Kind { return SystemExit }

// Exit asks for exit status code.
func Exit(code int) error { return &ExitError{Code: code} }

// ExitMessage asks for exit status 1 with message printed on stderr.
func ExitMessage(message string) error { return &ExitError{Code: 1, Message: message} }

// Die prints "ERROR: msg" to stderr and returns Exit(1). Use it as
// "return errs.Die(...)".
func Die(msg string) error {
	fmt.Fprintf(stdio.Err, "ERROR: %s\n", msg)
	return Exit(1)
}

// Notes returns the notes attached with AddNote, in attachment order.
func Notes(err error) []string {
	var n *notedError
	if errors.As(err, &n) {
		return n.notes
	}
	return nil
}

type notedError struct {
	err   error
	notes []string
}

func (n *notedError) Error() string { return n.err.Error() }
func (n *notedError) Unwrap() error { return n.err }

// AddNote attaches a note about a secondary failure to err and returns the
// error to use from now on. The message and kind of err do not change; the
// notes are shown only with BACKUPCTL_DEBUG=1.
func AddNote(err error, note string) error {
	if err == nil {
		return nil
	}
	if n, ok := err.(*notedError); ok {
		n.notes = append(n.notes, note)
		return n
	}
	return &notedError{err: err, notes: []string{note}}
}

// RemediableValidationErrorKind is the kind of RemediableValidationError, a
// ValueError subkind.
var RemediableValidationErrorKind = NewKind("RemediableValidationError", ValueError)

// RemediableValidationError is a ValueError that carries exactly one
// suggestion: a command the operator can run, or a free-text action.
type RemediableValidationError struct {
	Message          string
	SuggestedCommand []string // nil when SuggestedAction is set
	SuggestedAction  string   // "" when SuggestedCommand is set
}

func (e *RemediableValidationError) Error() string { return e.Message }
func (e *RemediableValidationError) Kind() *Kind   { return RemediableValidationErrorKind }

// NewRemediableCommand returns a RemediableValidationError suggesting a
// command. An empty command is a programming error and panics.
func NewRemediableCommand(message string, command ...string) error {
	if len(command) == 0 {
		panic("errs.NewRemediableCommand: a remediable validation error needs exactly one suggestion")
	}
	return &RemediableValidationError{Message: message, SuggestedCommand: append([]string(nil), command...)}
}

// NewRemediableAction returns a RemediableValidationError suggesting an
// action.
func NewRemediableAction(message, action string) error {
	if action == "" {
		panic("errs.NewRemediableAction: a remediable validation error needs exactly one suggestion")
	}
	return &RemediableValidationError{Message: message, SuggestedAction: action}
}

// FormatRemediable formats "context: err", plus the suggestion lines of
// Suggestion(err).
func FormatRemediable(context string, err error) string {
	return context + ": " + err.Error() + Suggestion(err)
}

// Suggestion returns the "suggested fix:" or "suggested action:" line (with a
// leading newline) when err is a RemediableValidationError, else "".
func Suggestion(err error) string {
	// Only the outermost error counts, not a RemediableValidationError
	// somewhere in its cause chain.
	var kinded Kinded
	if !errors.As(err, &kinded) {
		return ""
	}
	r, ok := kinded.(*RemediableValidationError)
	if !ok {
		return ""
	}
	if len(r.SuggestedCommand) > 0 {
		return "\n    suggested fix: " + shlex.Join(r.SuggestedCommand)
	}
	if r.SuggestedAction != "" {
		return "\n    suggested action: " + r.SuggestedAction
	}
	return ""
}
