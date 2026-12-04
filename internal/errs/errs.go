// Package errs defines the error categories ("kinds") that backupctl's
// control flow depends on, and the helpers that attach them to Go errors.
//
// A Kind is a stable external name plus a parent kind. Call sites return
// errors of a kind (Invalid for bad input or configuration, Failed for an
// operation that could not complete, NotFound for a missing file, ...) and
// callers decide what to do with Is(err, kind), which follows the parent
// chain: CommandFailed (package runner) is a Failed, RemediableInvalid and
// InvalidJSON are Invalid, NotFound and Exists are OS, and so on. Kind
// matching looks at the outermost error in the chain that carries a kind, so
// wrapping an error with a different kind changes how callers treat it; a
// plain fmt.Errorf with %w is transparent and keeps the inner kind.
//
// # Two roots
//
// Every kind descends from Any. Below it there are two families that batch
// loops and cleanup code must tell apart:
//
//   - Recoverable is the root of ordinary errors: invalid input, failed
//     operations, OS errors, command failures. Loops that process many
//     services collect such an error, report it and continue with the next
//     item. An error that carries no kind at all is Recoverable.
//   - ExitRequest and UserInterrupt are requests rather than failures: a
//     deliberate exit with a status (ExitError, Exit, Die) and a user
//     interrupt (SIGINT, see interrupt.go). They are not Recoverable, so a
//     handler written as errs.Is(err, errs.Recoverable) never swallows them;
//     they must propagate up to cmd/backupctl, which exits accordingly.
//
// # External names are a compatibility contract
//
// Go identifiers may be renamed freely; the name string given to NewKind
// may not. Kind.Name is part of two interfaces outside this process: the
// BACKUPCTL_FAILURE_TYPE variable that on_failure actions receive (user
// scripts may branch on it), and the kind line of BACKUPCTL_DEBUG=1 output.
// The names are those of the Python-based releases that preceded the Go
// port ("ValueError" for Invalid, "RuntimeError" for Failed, and so on), and
// parity fixtures record them as expected error types. TestExternalNames
// pins the whole table. Kind names are not printed in operator-facing
// messages.
//
// Common constructors:
//
//   - invalid input                     -> errs.Invalidf("...")
//   - failed operation with a cause     -> errs.Errorf(errs.Failed, "...: %w", err)
//   - OS error from a Go call           -> errs.FromOS(err)
//   - test for a category               -> errs.Is(err, errs.Invalid)
//   - name of the category              -> errs.KindOf(err).Name()
//   - exit with a status / message      -> errs.Exit(n) / errs.Die(msg)
//
// Interrupts are special: a chain that contains one is a UserInterrupt, so
// cleanup code never swallows it by wrapping.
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

// NewKind declares an error category. name is the kind's external name
// (see the package comment): it is what BACKUPCTL_FAILURE_TYPE carries, so
// it must not change when the Go identifier does. Packages with their own
// category declare it once as a package-level variable:
//
//	var DocsFailed = errs.NewKind("DocsError", errs.Failed)
func NewKind(name string, parent *Kind) *Kind {
	if parent == nil {
		panic("errs.NewKind: parent is required")
	}
	return &Kind{name: name, parent: parent}
}

// Name returns the external name of the kind, the value of
// BACKUPCTL_FAILURE_TYPE. It is a compatibility contract, not the Go
// identifier.
func (k *Kind) Name() string { return k.name }

// Is reports whether k is target or a descendant of target.
func (k *Kind) Is(target *Kind) bool {
	for c := k; c != nil; c = c.parent {
		if c == target {
			return true
		}
	}
	return false
}

// The kinds the code base returns and tests for. The string in each
// declaration is the external name, see the package comment.
var (
	// Any is the root of all kinds.
	Any = &Kind{name: "BaseException"}
	// ExitRequest is a deliberate request to exit (ExitError). It is not
	// Recoverable and must propagate to cmd/backupctl.
	ExitRequest = NewKind("SystemExit", Any)
	// UserInterrupt is a SIGINT delivered as an error (interrupt.go). It is
	// not Recoverable and must propagate to cmd/backupctl.
	UserInterrupt = NewKind("KeyboardInterrupt", Any)
	// Recoverable is the root of ordinary errors that batch loops collect
	// and continue past. Errors without a kind are Recoverable.
	Recoverable = NewKind("Exception", Any)

	// Invalid is bad input, configuration or on-disk data.
	Invalid = NewKind("ValueError", Recoverable)
	// InvalidJSON is a document that is not valid JSON.
	InvalidJSON = NewKind("JSONDecodeError", Invalid)
	// Failed is an operation that could not complete.
	Failed = NewKind("RuntimeError", Recoverable)
	// WrongType is a value of the wrong type in a decoded document or
	// action result.
	WrongType = NewKind("TypeError", Recoverable)
	// MissingKey is a required entry that is not present in a lookup.
	MissingKey = NewKind("KeyError", Recoverable)

	// OS is a failed system call or file operation; see FromOS. The kinds
	// below are the subkinds the code base matches on.
	OS = NewKind("OSError", Recoverable)
	// NotFound is a file or directory that does not exist (ENOENT).
	NotFound = NewKind("FileNotFoundError", OS)
	// Exists is a path that already exists (EEXIST).
	Exists = NewKind("FileExistsError", OS)
	// Permission is a refused operation (EACCES, EPERM).
	Permission = NewKind("PermissionError", OS)
	// NotDir is a path component that is not a directory (ENOTDIR).
	NotDir = NewKind("NotADirectoryError", OS)

	// TimedOut is a command that exceeded runner.Options.Timeout.
	TimedOut = NewKind("TimeoutExpired", Recoverable)
)

// errnoKinds maps the errno values the code base distinguishes to their
// kind. Errnos that nothing matches on get unexported OS subkinds, kept
// only so that Name (BACKUPCTL_FAILURE_TYPE) stays the same as in earlier
// releases; every other errno is plain OS.
var errnoKinds = func() map[syscall.Errno]*Kind {
	sub := func(name string) *Kind { return NewKind(name, OS) }
	blocking, brokenPipe := sub("BlockingIOError"), sub("BrokenPipeError")
	return map[syscall.Errno]*Kind{
		syscall.ENOENT:       NotFound,
		syscall.EEXIST:       Exists,
		syscall.EACCES:       Permission,
		syscall.EPERM:        Permission,
		syscall.ENOTDIR:      NotDir,
		syscall.EISDIR:       sub("IsADirectoryError"),
		syscall.EAGAIN:       blocking,
		syscall.EALREADY:     blocking,
		syscall.EINPROGRESS:  blocking,
		syscall.ECHILD:       sub("ChildProcessError"),
		syscall.EPIPE:        brokenPipe,
		syscall.ESHUTDOWN:    brokenPipe,
		syscall.ECONNABORTED: sub("ConnectionAbortedError"),
		syscall.ECONNREFUSED: sub("ConnectionRefusedError"),
		syscall.ECONNRESET:   sub("ConnectionResetError"),
		syscall.EINTR:        sub("InterruptedError"),
		syscall.ESRCH:        sub("ProcessLookupError"),
		syscall.ETIMEDOUT:    sub("TimeoutError"),
	}
}()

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

// Invalidf is shorthand for Errorf(Invalid, ...).
func Invalidf(format string, args ...any) error { return Errorf(Invalid, format, args...) }

// Failedf is shorthand for Errorf(Failed, ...).
func Failedf(format string, args ...any) error { return Errorf(Failed, format, args...) }

// KindOf returns the kind of err: UserInterrupt when an interrupt is
// anywhere in the chain (see containsInterrupt); else the kind of the
// outermost error in the chain that has one; for bare OS errors the OS
// subkind that matches the errno; otherwise Recoverable.
// KindOf(nil) is nil.
func KindOf(err error) *Kind {
	if err == nil {
		return nil
	}
	if containsInterrupt(err) {
		return UserInterrupt
	}
	var kinded Kinded
	if errors.As(err, &kinded) {
		return kinded.Kind()
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errnoKind(errno)
	}
	return Recoverable
}

// Is reports whether err is of kind k or one of its subkinds.
func Is(err error, k *Kind) bool {
	kind := KindOf(err)
	return kind != nil && kind.Is(k)
}

func errnoKind(errno syscall.Errno) *Kind {
	if k, ok := errnoKinds[errno]; ok {
		return k
	}
	return OS
}

// FromErrno builds the error for a failed system call: the kind follows the
// errno, and the message is "FILE: reason" (or "OLD -> NEW: reason" for
// two-path calls such as rename). Pass no filename for errors without one.
func FromErrno(errno syscall.Errno, filenames ...string) error {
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

// FromOS gives Go's *fs.PathError, *os.LinkError and syscall.Errno the OS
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

// ExitError asks the process to exit with a status (kind ExitRequest). It
// must be returned up the stack to cmd/backupctl, never handled by os.Exit
// deep in the code, so deferred cleanup (lock release, rollbacks) still
// runs. "Catch everything" handlers use errs.Is(err, errs.Recoverable), which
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
func (e *ExitError) Kind() *Kind { return ExitRequest }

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

// RemediableInvalid is the kind of RemediableValidationError, a
// Invalid subkind.
var RemediableInvalid = NewKind("RemediableValidationError", Invalid)

// RemediableValidationError is an Invalid that carries exactly one
// suggestion: a command the operator can run, or a free-text action.
type RemediableValidationError struct {
	Message          string
	SuggestedCommand []string // nil when SuggestedAction is set
	SuggestedAction  string   // "" when SuggestedCommand is set
}

func (e *RemediableValidationError) Error() string { return e.Message }
func (e *RemediableValidationError) Kind() *Kind   { return RemediableInvalid }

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

// Remediation returns the outermost typed error if it carries a suggestion.
func Remediation(err error) *RemediableValidationError {
	var kinded Kinded
	if !errors.As(err, &kinded) {
		return nil
	}
	r, _ := kinded.(*RemediableValidationError)
	return r
}

// Suggestion returns the "suggested fix:" or "suggested action:" line (with a
// leading newline) when err is a RemediableValidationError, else "".
func Suggestion(err error) string {
	r := Remediation(err)
	if r == nil {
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
