// Package shlex ports the two functions of Python's shlex module that
// homelab_backup uses: quote and join. Every "+ cmd" echo line, every
// "command:" line of a failure report and every "suggested fix:" line is
// built with them, so the output must match Python byte for byte.
//
// Allowed internal imports: none.
package shlex

import "strings"

// isSafe reports whether b is in Python's shlex safe set,
// re.compile(r'[^\w@%+=:,./-]', re.ASCII).
func isSafe(b byte) bool {
	switch {
	case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		return true
	}
	return strings.IndexByte("_@%+=:,./-", b) >= 0
}

// Quote returns a shell-escaped version of s, exactly like shlex.quote.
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

// Join quotes each argument and joins them with spaces, like shlex.join.
func Join(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = Quote(arg)
	}
	return strings.Join(quoted, " ")
}
