// Package shlex quotes and joins command-line arguments for POSIX shells.
// Every "+ cmd" echo line, every "command:" line of a failure report and
// every "suggested fix:" line is built with it, and operators paste those
// lines into a shell, so the exact quoting matters.
//
// Allowed internal imports: none.
package shlex

import "strings"

// isSafe reports whether b needs no quoting: ASCII letters and digits and
// the characters _@%+=:,./-.
func isSafe(b byte) bool {
	switch {
	case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		return true
	}
	return strings.IndexByte("_@%+=:,./-", b) >= 0
}

// Quote returns s escaped for a POSIX shell: unchanged when every byte is
// safe, otherwise wrapped in single quotes with embedded single quotes
// written as '"'"'. The empty string becomes ”.
func Quote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		if !isSafe(s[i]) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// Join quotes each argument and joins them with spaces.
func Join(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = Quote(arg)
	}
	return strings.Join(quoted, " ")
}
