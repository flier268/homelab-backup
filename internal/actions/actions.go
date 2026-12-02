package actions

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// ActionOperations and ActionPhases list the operations and phases that
// actions can be declared for.
var (
	ActionOperations = []string{"backup", "restore"}
	ActionPhases     = []string{"before", "after", "finally", "on_success", "on_failure"}
)

var legacyActionPhases = []string{"before", "finally", "on_success", "on_failure"}

// Failure is one optional action that did not succeed: an entry of the
// inventory's consistency.optional_action_failures. Result is "failed" or
// "timeout".
type Failure struct {
	Phase  string `json:"phase"`
	Name   string `json:"name"`
	Result string `json:"result"`
}

// ActionTimeoutErrorKind is the kind of ActionTimeoutError. Its name is the
// BACKUPCTL_FAILURE_TYPE value on_failure actions see, as in earlier
// releases.
var ActionTimeoutErrorKind = errs.NewKind("ActionTimeoutError", errs.RuntimeError)

// ActionTimeoutError is the error of an action that ran out of time. Its message reaches
// on_failure actions as BACKUPCTL_FAILURE_REASON.
type ActionTimeoutError struct {
	Name    string
	Timeout int
}

func (e *ActionTimeoutError) Error() string {
	return fmt.Sprintf("action %s timed out after %d seconds", errs.Quote(e.Name), e.Timeout)
}

// Kind implements errs.Kinded.
func (e *ActionTimeoutError) Kind() *errs.Kind { return ActionTimeoutErrorKind }

// Test seam for running one action.
var runAction = runOneAction

// ActionStyle returns "nested" when actions has a backup or
// restore key, otherwise "legacy".
func ActionStyle(m types.ServiceManifest) string {
	actions := mapping(m["actions"])
	for _, key := range ActionOperations {
		if _, ok := actions[key]; ok {
			return "nested"
		}
	}
	return "legacy"
}

// ActionEntries returns the actions of one operation and
// phase. Legacy flat actions only exist for backup.
func ActionEntries(m types.ServiceManifest, operation, phase string) []map[string]any {
	actions := mapping(m["actions"])
	if ActionStyle(m) == "nested" {
		return entries(mapping(actions[operation])[phase])
	}
	if operation == "backup" && slices.Contains(legacyActionPhases, phase) {
		return entries(actions[phase])
	}
	return nil
}

// LegacyActionMessages returns the deprecation messages for the legacy flat
// actions form and its related settings.
func LegacyActionMessages(m types.ServiceManifest) []string {
	var messages []string
	if len(mapping(m["actions"])) > 0 && ActionStyle(m) == "legacy" {
		messages = append(messages, "legacy flat actions are deprecated; migrate to actions.backup")
	}
	consistency := mapping(m["consistency"])
	_, before := consistency["before"]
	_, after := consistency["after"]
	if before || after {
		messages = append(messages, "consistency.before/after are deprecated; migrate to actions.backup.before/finally scripts")
	}
	return messages
}

// WarnLegacyActions prints the LegacyActionMessages as warnings.
func WarnLegacyActions(m types.ServiceManifest) {
	for _, message := range LegacyActionMessages(m) {
		fmt.Fprintf(stdio.Err, "WARNING: %s: %s\n", text(m["service"]), message)
	}
}

// RunActions runs the actions of one operation and phase
// in manifest order. A failing required action stops the phase and its
// error is returned; an optional one is reported and recorded, and so is
// an action skipped by skip_if_not_running.
func RunActions(m types.ServiceManifest, operation, phase string, extraEnv map[string]string) ([]Failure, error) {
	failures := []Failure{}
	for _, action := range ActionEntries(m, operation, phase) {
		name := text(action["name"])
		stopped, err := stoppedContainers(action)
		if err != nil {
			return nil, err
		}
		if len(stopped) > 0 {
			fmt.Fprintf(stdio.Err, "WARNING: skipping %s action %s for %s: container not running: %s\n",
				phase, errs.Quote(name), text(m["service"]), strings.Join(stopped, ", "))
			// Recorded like an optional failure so the snapshot is marked
			// best-effort; "failed" keeps inventories readable by older
			// releases.
			failures = append(failures, Failure{Phase: phase, Name: name, Result: "failed"})
			continue
		}
		err = runAction(action, m, operation, phase, extraEnv)
		if err == nil {
			continue
		}
		if required, ok := action["required"].(bool); !errs.Is(err, errs.Exception) || !ok || required {
			return nil, err
		}
		result := "failed"
		if errs.Is(err, ActionTimeoutErrorKind) {
			result = "timeout"
		}
		if ce, ok := runner.AsCommandError(err); ok {
			runner.PrintCommandFailure(ce, fmt.Sprintf("Optional %s action %s failed", phase, errs.Quote(name)))
		}
		fmt.Fprintf(stdio.Err, "WARNING: optional %s action %s %s: %s\n", phase, errs.Quote(name), result, err)
		failures = append(failures, Failure{Phase: phase, Name: name, Result: result})
	}
	return failures, nil
}

// RunBeforeActions runs the backup before actions.
func RunBeforeActions(m types.ServiceManifest) ([]Failure, error) {
	return RunActions(m, "backup", "before", nil)
}

// RunAfterActions runs the backup after actions.
func RunAfterActions(m types.ServiceManifest) ([]Failure, error) {
	return RunActions(m, "backup", "after", nil)
}

// RunFinallyActions runs the backup finally actions.
func RunFinallyActions(m types.ServiceManifest) ([]Failure, error) {
	return RunActions(m, "backup", "finally", nil)
}

// RunSuccessActions runs the backup on_success actions.
func RunSuccessActions(m types.ServiceManifest) ([]Failure, error) {
	return RunActions(m, "backup", "on_success", nil)
}

// RunFailureActions runs the backup on_failure actions for err in phase.
func RunFailureActions(m types.ServiceManifest, err error, phase string) ([]Failure, error) {
	return RunActions(m, "backup", "on_failure", FailureEnvironment(m, err, phase))
}

// FailureEnvironment returns the BACKUPCTL_FAILURE_*
// variables of on_failure actions. The reason is the error message without
// NUL bytes, its lines joined by spaces; reason and secondary (the error's
// notes) are cut to 4096 characters.
func FailureEnvironment(m types.ServiceManifest, err error, phase string) map[string]string {
	reason := strings.Join(splitLines(strings.ReplaceAll(err.Error(), "\x00", "")), " ")
	return map[string]string{
		"BACKUPCTL_FAILURE_PHASE":     phase,
		"BACKUPCTL_FAILURE_TYPE":      errs.KindOf(err).Name(),
		"BACKUPCTL_FAILURE_REASON":    truncate(reason, 4096),
		"BACKUPCTL_FAILURE_SERVICE":   text(m["service"]),
		"BACKUPCTL_FAILURE_SECONDARY": truncate(strings.Join(errs.Notes(err), " | "), 4096),
	}
}

var missingContainerMarkers = []string{"no such container", "no such object"}

// containerRunning reports whether a container is running. known is false when Docker
// gave no definite answer (daemon unreachable, docker missing, odd
// output): only a definite answer may skip an action.
func containerRunning(name string) (running, known bool, err error) {
	result, err := run([]string{"docker", "inspect", "--type", "container", "--format", "{{.State.Running}}", name},
		runner.Options{Capture: true})
	if ce, ok := runner.AsCommandError(err); ok {
		output := strings.ToLower(ce.Stderr + "\n" + ce.Stdout)
		for _, marker := range missingContainerMarkers {
			if strings.Contains(output, marker) {
				return false, true, nil
			}
		}
		return false, false, nil
	}
	if errs.Is(err, errs.OSError) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	switch strings.TrimSpace(result.Stdout) {
	case "true":
		return true, true, nil
	case "false":
		return false, true, nil
	}
	return false, false, nil
}

// stoppedContainers returns the skip_if_not_running
// containers that are certainly not running. Every listed container is
// queried.
func stoppedContainers(action map[string]any) ([]string, error) {
	var names []string
	switch value := action["skip_if_not_running"].(type) {
	case string:
		if value != "" {
			names = []string{value}
		}
	default:
		names = stringList(value)
	}
	var stopped []string
	for _, name := range names {
		running, known, err := containerRunning(name)
		if err != nil {
			return nil, err
		}
		if !known {
			fmt.Fprintf(stdio.Err, "WARNING: could not determine whether container %s is running; running action %s anyway\n",
				errs.Quote(name), errs.Quote(text(action["name"])))
		} else if !running {
			stopped = append(stopped, name)
		}
	}
	return stopped, nil
}

// Accessors for decoded YAML values. The YAML library is chosen elsewhere,
// so lists may arrive as []any or []string and integers as int or int64.

func mapping(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func entries(value any) []map[string]any {
	items, _ := value.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func stringList(value any) []string {
	switch items := value.(type) {
	case []string:
		return items
	case []any:
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, text(item))
		}
		return out
	}
	return nil
}

func text(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprint(value)
}

// integer reads an optional integer field; a value of another type is an
// error rather than a silent default (manifest validation rejects it).
func integer(value any, fallback int) (int, error) {
	switch n := value.(type) {
	case nil:
		return fallback, nil
	case int:
		return n, nil
	case int64:
		return int(n), nil
	case uint64:
		return int(n), nil
	}
	return 0, errs.Errorf(errs.TypeError, "expected an integer, got %T", value)
}

// splitLines splits s at line boundaries (\n, \r, \v, \f, the FS/GS/RS
// separators, NEL and the Unicode line and paragraph separators) with no
// trailing empty piece.
func splitLines(s string) []string {
	var lines []string
	for s != "" {
		i := strings.IndexAny(s, "\n\r\v\f\x1c\x1d\x1e\u0085  ")
		if i < 0 {
			lines = append(lines, s)
			break
		}
		lines = append(lines, s[:i])
		if strings.HasPrefix(s[i:], "\r\n") {
			s = s[i+2:]
		} else {
			_, size := utf8.DecodeRuneInString(s[i:])
			s = s[i+size:]
		}
	}
	return lines
}

// truncate keeps the first n characters (code points) of s.
func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
