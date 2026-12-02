// Package errs maps the Python exception classes that homelab_backup raises
// and catches onto Go errors. It replaces the error-related leaves of
// homelab_backup/common.py (die, add_exception_note, format_remediable_error)
// and holds RemediableValidationError from homelab_backup/security.py, which
// format_remediable_error needs and which is itself a leaf.
//
// Why this exists: backupctl's observable behaviour depends on the Python
// class of an exception. cli.main prints "ERROR: <ClassName>: <message>" for
// unexpected errors, run_cleanup and clear_stale_restic_locks print
// type(err).__name__, and many call sites catch by class
// (except (OSError, ValueError, RuntimeError)), relying on subclassing
// (CommandError is a RuntimeError, RemediableValidationError and
// json.JSONDecodeError are ValueErrors). Every error that the Python code
// would raise as a specific class must therefore carry a *Kind, and matching
// must follow the same hierarchy.
//
// Rules (see docs/go-port/CONVENTIONS.md):
//
//   - raise ValueError(msg)            -> return errs.Value("...")
//   - raise RuntimeError(msg) from err -> return errs.Errorf(errs.RuntimeError, "...: %w", err)
//   - except ValueError as err          -> if errs.Is(err, errs.ValueError) { ... }
//   - type(err).__name__                -> errs.KindOf(err).Name()
//   - raise SystemExit(n) / die(msg)    -> return errs.Exit(n) / return errs.Die(msg)
//
// Kind matching looks at the outermost error in the chain that carries a
// kind, which mirrors Python, where "except X" inspects the raised object and
// not its __cause__. The exception is KeyboardInterrupt (SIGINT, see
// interrupt.go): a chain that contains one is a KeyboardInterrupt, because
// Python never catches it in order to wrap it.
//
// Allowed internal imports: shlex, stdio.
package errs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/shlex"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// Kind is a Python exception class: a name and a parent class.
type Kind struct {
	name   string
	parent *Kind
}

// NewKind declares a Python exception class. Packages that port a custom
// exception class (DocsError, UpgradeError, ActionTimeoutError, ...) declare
// it once as a package-level variable:
//
//	var DocsError = errs.NewKind("DocsError", errs.RuntimeError)
func NewKind(name string, parent *Kind) *Kind {
	if parent == nil {
		panic("errs.NewKind: parent is required")
	}
	return &Kind{name: name, parent: parent}
}

// Name returns the Python class name, as printed by type(err).__name__.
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

// The built-in Python classes the code base raises or catches.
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
	// The Connection* classes and BrokenPipeError are ConnectionError
	// subclasses, as in Python.
	BrokenPipeError        = NewKind("BrokenPipeError", ConnectionError)
	ConnectionAbortedError = NewKind("ConnectionAbortedError", ConnectionError)
	ConnectionRefusedError = NewKind("ConnectionRefusedError", ConnectionError)
	ConnectionResetError   = NewKind("ConnectionResetError", ConnectionError)

	// SubprocessError and TimeoutExpired come from Python's subprocess
	// module; runner.Run returns TimeoutExpired when Options.Timeout fires.
	SubprocessError = NewKind("SubprocessError", Exception)
	TimeoutExpired  = NewKind("TimeoutExpired", SubprocessError)
)

// Kinded is implemented by every error type that carries a Python class.
// Custom error types with extra fields (runner.CommandError,
// RemediableValidationError) implement it so KindOf and Is see them.
type Kinded interface {
	error
	Kind() *Kind
}

// Error is a plain Python exception: a class, the str(err) message, and an
// optional cause (Python's "raise ... from cause").
type Error struct {
	kind  *Kind
	msg   string
	cause error
}

func (e *Error) Error() string { return e.msg }
func (e *Error) Kind() *Kind   { return e.kind }
func (e *Error) Unwrap() error { return e.cause }

// New returns an exception of class k whose str() is msg.
func New(k *Kind, msg string) error { return &Error{kind: k, msg: msg} }

// Errorf formats like fmt.Errorf. A %w verb records the cause, so
// errors.Is/As still reach it, but the class of the result is k.
func Errorf(k *Kind, format string, args ...any) error {
	wrapped := fmt.Errorf(format, args...)
	return &Error{kind: k, msg: wrapped.Error(), cause: errors.Unwrap(wrapped)}
}

// Value is shorthand for Errorf(ValueError, ...).
func Value(format string, args ...any) error { return Errorf(ValueError, format, args...) }

// Runtime is shorthand for Errorf(RuntimeError, ...).
func Runtime(format string, args ...any) error { return Errorf(RuntimeError, format, args...) }

// KindOf returns the Python class of err: KeyboardInterrupt when one is
// anywhere in the chain (see containsInterrupt); else the kind of the
// outermost error in the chain that has one; for bare OS errors the OSError
// subclass Python would pick from the errno; otherwise Exception.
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

// Is reports whether err would be caught by "except k".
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

// OSErrorFor builds the error Python raises for a failed system call:
// class from the errno and str() "[Errno N] Strerror: 'filename'" (or
// "... 'filename' -> 'filename2'" for two-path calls such as rename).
// Pass no filename for errors without one.
func OSErrorFor(errno syscall.Errno, filenames ...string) error {
	msg := fmt.Sprintf("[Errno %d] %s", int(errno), strerror(errno))
	if len(filenames) > 0 {
		msg += ": " + PyRepr(filenames[0])
	}
	if len(filenames) > 1 {
		msg += " -> " + PyRepr(filenames[1])
	}
	return &Error{kind: errnoKind(errno), msg: msg, cause: errno}
}

// FromOS converts Go's *fs.PathError, *os.LinkError and syscall.Errno into
// the Python OSError form (see OSErrorFor). Other errors, including those
// that already carry a kind, are returned unchanged.
func FromOS(err error) error {
	var kinded Kinded
	if err == nil || errors.As(err, &kinded) {
		return err
	}
	var link *os.LinkError
	if errors.As(err, &link) {
		var errno syscall.Errno
		if errors.As(link.Err, &errno) {
			return OSErrorFor(errno, link.Old, link.New)
		}
		return err
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		var errno syscall.Errno
		if errors.As(pathErr.Err, &errno) {
			return OSErrorFor(errno, pathErr.Path)
		}
		return err
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return OSErrorFor(errno)
	}
	return err
}

// strerror approximates glibc strerror: Go's table is glibc's text with the
// first letter lower-cased.
func strerror(errno syscall.Errno) string {
	text := errno.Error()
	r, size := utf8.DecodeRuneInString(text)
	if r == utf8.RuneError {
		return text
	}
	return string(unicode.ToUpper(r)) + text[size:]
}

// PyRepr returns Python's repr() of a str, for messages that embed {x!r}.
// It handles quotes, backslashes and the common escapes; non-printable
// characters become \xNN, \uNNNN or \UNNNNNNNN like CPython.
func PyRepr(s string) string {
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
			// Invalid UTF-8 cannot occur in a Python str; keep it visible.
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

// ExitError is Python's SystemExit. It must be returned up the stack to
// cmd/backupctl, never handled by os.Exit deep in the code, so deferred
// cleanup (lock release, rollbacks) still runs. "Catch everything" handlers
// use errs.Is(err, errs.Exception), which is false for ExitError, just as
// "except Exception" does not catch SystemExit.
type ExitError struct {
	// Code is the process exit status.
	Code int
	// Message, when non-empty, is printed to stderr on exit, like
	// SystemExit('ERROR: ...'), which exits with status 1.
	Message string
}

func (e *ExitError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprint(e.Code)
}
func (e *ExitError) Kind() *Kind { return SystemExit }

// Exit is raise SystemExit(code).
func Exit(code int) error { return &ExitError{Code: code} }

// ExitMessage is raise SystemExit('message'): exit status 1, message on
// stderr.
func ExitMessage(message string) error { return &ExitError{Code: 1, Message: message} }

// Die ports common.die: print "ERROR: msg" to stderr and return
// SystemExit(1). Use it as "return errs.Die(...)".
func Die(msg string) error {
	fmt.Fprintf(stdio.Err, "ERROR: %s\n", msg)
	return Exit(1)
}

// Notes returns the notes attached with AddNote, outermost first in
// attachment order (Python's err.__notes__).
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

// AddNote ports common.add_exception_note. Python mutates the exception;
// Go returns the error to use from now on. The message and class of err do
// not change (notes only appear in Python tracebacks).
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

// RemediableValidationErrorKind is security.RemediableValidationError, a
// ValueError subclass.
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
// command. Python rejects a missing or doubled suggestion with ValueError;
// here the constructors make that impossible except for an empty command,
// which panics as a programming error.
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

// FormatRemediable ports common.format_remediable_error:
// "context: err", plus a "suggested fix:" or "suggested action:" line when
// err is a RemediableValidationError.
func FormatRemediable(context string, err error) string {
	message := context + ": " + err.Error()
	// Like Python's getattr(error, ...): only the raised error itself counts,
	// not a RemediableValidationError somewhere in its cause chain.
	var kinded Kinded
	if !errors.As(err, &kinded) {
		return message
	}
	r, ok := kinded.(*RemediableValidationError)
	if !ok {
		return message
	}
	if len(r.SuggestedCommand) > 0 {
		message += "\n    suggested fix: " + shlex.Join(r.SuggestedCommand)
	} else if r.SuggestedAction != "" {
		message += "\n    suggested action: " + r.SuggestedAction
	}
	return message
}
