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

// CommandFailed is the failure kind of CommandError. It is a
// Failed kind, so errs.Is(err, errs.Failed) matches command
// failures.
var CommandFailed = errs.NewKind("CommandError", errs.Failed)

// CommandError is a command that exited non-zero while its exit status was
// being checked. Always handle it as a pointer; Reported is set by
// PrintCommandFailure so the top level does not print it twice.
type CommandError struct {
	Cmd        []string
	ReturnCode int
	Cwd        string // "" when the command ran in the inherited directory
	Stdout     string
	Stderr     string
	Reported   bool
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("command failed with exit code %d", e.ReturnCode)
}

// Kind implements errs.Kinded.
func (e *CommandError) Kind() *errs.Kind { return CommandFailed }

// AsCommandError returns the CommandError if err is one. It looks only at
// the outermost error carrying a kind, not at a CommandError that is merely
// the cause of, say, a Failed error.
func AsCommandError(err error) (*CommandError, bool) {
	var kinded errs.Kinded
	if errs.Is(err, errs.UserInterrupt) || !errors.As(err, &kinded) {
		return nil, false
	}
	ce, ok := kinded.(*CommandError)
	return ce, ok
}

// PrintCommandFailure writes the multi-line failure report to stdio.Err.
// An empty context omits the leading context line.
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

// splitLines splits s at "\n" and the other line separators that can occur
// in tool output. An empty s yields no lines.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n",
		"\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n",
		"\u2028", "\n", "\u2029", "\n").Replace(s)
	return strings.Split(s, "\n")
}

// RunCleanup runs a cleanup action without replacing an error already in
// flight. primary points at the caller's
// in-flight error (usually its named return value); *primary == nil means
// no error is in flight. Typical use, as a deferred call:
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
// is an exit request or an interrupt (not Recoverable) always replaces *primary.
func RunCleanup(primary *error, context string, action func() error) {
	// A SIGINT that arrived during Go-only work in the protected block
	// becomes the error in flight instead of stopping the cleanup's first
	// command.
	if interrupt := errs.TakeInterrupt(); interrupt != nil {
		*primary = interrupt
	}
	cleanupErr := action()
	if cleanupErr == nil {
		return
	}
	if *primary == nil || !errs.Is(cleanupErr, errs.Recoverable) {
		*primary = cleanupErr
		return
	}
	message := context + " cleanup also failed"
	if ce, ok := AsCommandError(cleanupErr); ok {
		PrintCommandFailure(ce, message)
	} else {
		fmt.Fprintf(stdio.Err, "ERROR: %s: %s\n", message, cleanupErr)
	}
	*primary = errs.AddNote(*primary, fmt.Sprintf("%s: %s", message, cleanupErr))
}

// Failure is one FailureSummary entry: an operation and str(error).
// Detail, set by RecordException, is DescribeFailure of the error for
// notifications; the printed summary never shows it.
type Failure struct {
	Operation string
	Error     string
	Detail    string
}

// FailureSummary collects per-item failures and reports them together at
// the end of a multi-service command.
type FailureSummary struct {
	Items []Failure
}

// Append records a failure; the error is kept as its text.
func (s *FailureSummary) Append(operation, errorText string) {
	s.Items = append(s.Items, Failure{Operation: operation, Error: errorText})
}

// RecordOptions configure RecordException.
type RecordOptions struct {
	// Message is printed to stderr with "{error}" replaced by the error
	// text.
	Message string
	// CommandContext, when non-empty and err is a CommandError, prints the
	// full command failure report with this context instead of Message.
	CommandContext string
	// SummaryError, when non-empty, is stored instead of err's text.
	SummaryError string
}

// RecordException reports err on stderr and records it under operation.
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
	s.Items = append(s.Items, Failure{Operation: operation, Error: text, Detail: DescribeFailure(err)})
}

// HasFailures reports whether anything was recorded.
func (s *FailureSummary) HasFailures() bool { return len(s.Items) > 0 }

// RaiseIfAny prints the summary under title and returns an exit request with status 1 when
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

// DescribeFailure is err for a notification: its message and, for a
// failed command anywhere in its chain, the program and subcommand (not
// the full argv), the exit status and the last lines of its stderr (or
// stdout when stderr is empty).
func DescribeFailure(err error) string {
	text := err.Error()
	var ce *CommandError
	if !errors.As(err, &ce) {
		return text
	}
	name := ""
	if len(ce.Cmd) > 0 {
		name = ce.Cmd[0]
		if len(ce.Cmd) > 1 && !strings.HasPrefix(ce.Cmd[1], "-") {
			name += " " + ce.Cmd[1]
		}
	}
	text += fmt.Sprintf("\ncommand: %s (exit status %d)", name, ce.ReturnCode)
	output := strings.TrimRightFunc(ce.Stderr, unicode.IsSpace)
	if strings.TrimSpace(output) == "" {
		output = strings.TrimRightFunc(ce.Stdout, unicode.IsSpace)
	}
	if lines := splitLines(output); len(lines) > 0 {
		const keep = 15
		if len(lines) > keep {
			lines = append([]string{"…"}, lines[len(lines)-keep:]...)
		}
		text += "\n" + strings.Join(lines, "\n")
	}
	return text
}
