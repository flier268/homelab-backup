package runner

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/shlex"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// CommandErrorKind is the Python class of CommandError, a RuntimeError
// subclass, so errs.Is(err, errs.RuntimeError) matches command failures as
// "except RuntimeError" does.
var CommandErrorKind = errs.NewKind("CommandError", errs.RuntimeError)

// CommandError ports common.CommandError: a command that exited non-zero
// while check was on. Always handle it as a pointer; Reported is set by
// PrintCommandFailure so the top level does not print it twice.
type CommandError struct {
	Cmd        []string
	ReturnCode int
	Cwd        string // "" is Python's None
	Stdout     string
	Stderr     string
	Reported   bool
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("command failed with exit code %d", e.ReturnCode)
}

// Kind implements errs.Kinded.
func (e *CommandError) Kind() *errs.Kind { return CommandErrorKind }

// AsCommandError returns the CommandError if err is one, the Go form of
// isinstance(err, CommandError). Like isinstance it looks only at the
// raised error itself (the outermost error carrying a Python class), not at
// a CommandError that is merely the cause of, say, a RuntimeError.
func AsCommandError(err error) (*CommandError, bool) {
	var kinded errs.Kinded
	if errs.Is(err, errs.KeyboardInterrupt) || !errors.As(err, &kinded) {
		return nil, false
	}
	ce, ok := kinded.(*CommandError)
	return ce, ok
}

// PrintCommandFailure ports common._print_command_failure: the multi-line
// report on stdio.Err. context "" is Python's None.
func PrintCommandFailure(err *CommandError, context string) {
	err.Reported = true
	w := stdio.Err
	if context != "" {
		fmt.Fprintf(w, "ERROR: %s\n", context)
	}
	fmt.Fprintf(w, "ERROR: command exited with status %d\n", err.ReturnCode)
	if err.Cwd != "" {
		fmt.Fprintf(w, "  working directory: %s\n", err.Cwd)
	}
	fmt.Fprintf(w, "  command: %s\n", shlex.Join(err.Cmd))
	printBlock("stderr", err.Stderr)
	printBlock("stdout", err.Stdout)
}

func printBlock(name, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	fmt.Fprintf(stdio.Err, "  %s:\n", name)
	for _, line := range splitLines(strings.TrimRightFunc(text, unicode.IsSpace)) {
		fmt.Fprintf(stdio.Err, "    %s\n", line)
	}
}

// splitLines is Python's str.splitlines for the separators that survive
// universal-newline translation and are common in tool output.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n",
		"\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n",
		"\u2028", "\n", "\u2029", "\n").Replace(s)
	return strings.Split(s, "\n")
}

// RunCleanup ports common.run_cleanup: run a cleanup action without
// replacing an error already in flight. primary points at the caller's
// in-flight error (usually its named return value); *primary == nil means
// no error is in flight. Typical use, replacing Python's try/finally:
//
//	func capture(...) (err error) {
//		defer runner.RunCleanup(&err, "Btrfs snapshot", transaction.Cleanup)
//		...
//	}
//
// If action fails and nothing is in flight, its error becomes *primary.
// If something is in flight, the cleanup failure is printed (a
// CommandError as a full failure report) and attached as a note to
// *primary, whose message and class stay unchanged. A cleanup failure that
// is not an Exception (SystemExit) always replaces *primary, as in Python,
// where "except Exception" does not catch it.
func RunCleanup(primary *error, context string, action func() error) {
	// A SIGINT that arrived during Go-only work in the protected block was
	// raised there in Python, before the finally: it becomes the error in
	// flight instead of stopping the cleanup's first command.
	if interrupt := errs.TakeInterrupt(); interrupt != nil {
		*primary = interrupt
	}
	cleanupErr := action()
	if cleanupErr == nil {
		return
	}
	if *primary == nil || !errs.Is(cleanupErr, errs.Exception) {
		*primary = cleanupErr
		return
	}
	message := context + " cleanup also failed"
	typeName := errs.KindOf(cleanupErr).Name()
	if ce, ok := AsCommandError(cleanupErr); ok {
		PrintCommandFailure(ce, message)
	} else {
		fmt.Fprintf(stdio.Err, "ERROR: %s: %s: %s\n", message, typeName, cleanupErr)
	}
	*primary = errs.AddNote(*primary, fmt.Sprintf("%s: %s: %s", message, typeName, cleanupErr))
}

// Failure is one FailureSummary entry: an operation and str(error).
type Failure struct {
	Operation string
	Error     string
}

// FailureSummary ports common.FailureSummary, which collects per-item
// failures and reports them together at the end of a multi-service
// command.
type FailureSummary struct {
	Items []Failure
}

// Append records a failure. Python stores the exception and prints
// str(error) later; Go stores the string.
func (s *FailureSummary) Append(operation, errorText string) {
	s.Items = append(s.Items, Failure{Operation: operation, Error: errorText})
}

// RecordOptions are record_exception's keyword arguments.
type RecordOptions struct {
	// Message is printed to stderr with "{error}" replaced by the error
	// text (Python's message.format(error=error)).
	Message string
	// CommandContext, when non-empty and err is a CommandError, prints the
	// full command failure report with this context instead of Message.
	CommandContext string
	// SummaryError, when non-empty, is stored instead of err's text.
	SummaryError string
}

// RecordException ports FailureSummary.record_exception.
func (s *FailureSummary) RecordException(operation string, err error, opts RecordOptions) {
	ce, isCommand := AsCommandError(err)
	if opts.CommandContext != "" && isCommand {
		PrintCommandFailure(ce, opts.CommandContext)
	} else {
		fmt.Fprintln(stdio.Err, strings.ReplaceAll(opts.Message, "{error}", err.Error()))
	}
	text := opts.SummaryError
	if text == "" {
		text = err.Error()
	}
	s.Append(operation, text)
}

// HasFailures reports whether anything was recorded.
func (s *FailureSummary) HasFailures() bool { return len(s.Items) > 0 }

// RaiseIfAny prints the summary under title and returns SystemExit(1) when
// there are failures; otherwise it returns nil.
func (s *FailureSummary) RaiseIfAny(title string) error {
	if len(s.Items) == 0 {
		return nil
	}
	fmt.Fprintf(stdio.Err, "\n%s\n", title)
	for _, item := range s.Items {
		fmt.Fprintf(stdio.Err, "  - %s: %s\n", item.Operation, item.Error)
	}
	return errs.Exit(1)
}
