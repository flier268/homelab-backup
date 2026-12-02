package configops

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// The hidden "backupctl config-ops" commands are the steps of "config
// backup" that must run as the output user, in a process of their own
// (runuser --user USER -- backupctl config-ops ...), so that root never
// opens a pathname the user chose: copying the archive to be rotated or
// rolled back out of a user directory, and publishing or removing an
// archive there. Everything else runs in the config command itself.
const usage = `usage: config-ops copy-archive INPUT MAX_BYTES        (to stdout)
       config-ops publish-archive SOURCE ARCHIVE {create,replace}
       config-ops remove-archive ARCHIVE
`

func usageError(format string, args ...any) error {
	fmt.Fprintf(stdio.Err, "%serror: %s\n", usage, fmt.Sprintf(format, args...))
	return errs.Exit(2)
}

// positionals is the number of arguments of each command.
var positionals = map[string]int{
	"copy-archive":    2,
	"publish-archive": 3,
	"remove-archive":  1,
}

// byteLimit parses a MAX_BYTES argument.
func byteLimit(value string) (int64, error) {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return 0, usageError("invalid byte limit: %q", value)
	}
	return n, nil
}

// Main runs one hidden config-ops command line (the arguments after
// "backupctl config-ops"). Every command prints nothing on success except
// copy-archive, which writes the archive to stdout. Failures are
// errs.ExitMessage errors (status 1, message on stderr), errs.Exit(75)
// when an archive publication ends in an uncertain state, errs.Exit(2) for
// a bad command line, or other errors for unexpected I/O failures.
func Main(args []string) error {
	if len(args) == 0 {
		return usageError("a command is required")
	}
	name := args[0]
	n, ok := positionals[name]
	if !ok {
		return usageError("invalid command: %q", name)
	}
	rest := args[1:]
	for _, arg := range rest {
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError("unrecognized argument: %s", arg)
		}
	}
	if len(rest) != n {
		return usageError("wrong number of arguments for %s", name)
	}
	switch name {
	case "copy-archive":
		limit, err := byteLimit(rest[1])
		if err != nil {
			return err
		}
		return CopyArchive(rest[0], stdio.Out, limit)
	case "publish-archive":
		if m := rest[2]; m != "create" && m != "replace" {
			return usageError("argument mode: invalid choice: %q (choose from 'create', 'replace')", m)
		}
		return PublishArchive(rest[0], rest[1], rest[2], false)
	}
	return RemoveArchive(rest[0])
}
