package configops

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

const usage = `usage: config-ops lock-path CONFIG
       config-ops validate-lock LOCK
       config-ops preflight-bundle SOURCE_ROOT
       config-ops publish-archive SOURCE ARCHIVE {create,replace} [--fail-after-publish]
       config-ops publish-bundle SOURCE_ROOT TARGET_ROOT [--owner-uid N] [--owner-gid N]
                                 [--fail-after] [--fail-after-commit]
       config-ops copy-archive INPUT MAX_BYTES        (to stdout)
       config-ops copy-untrusted INPUT OUTPUT MAX_BYTES
       config-ops remove-archive ARCHIVE
       config-ops create-archive SOURCE_ROOT ZIP
       config-ops validate-archive ZIP
       config-ops extract-archive ZIP DESTINATION
`

func usageError(format string, args ...any) error {
	fmt.Fprintf(stdio.Err, "%serror: %s\n", usage, fmt.Sprintf(format, args...))
	return errs.Exit(2)
}

// command describes one subcommand: its positional count and its options
// (true when the option takes a value).
type command struct {
	positional int
	options    map[string]bool
}

var commands = map[string]command{
	"lock-path":        {1, nil},
	"validate-lock":    {1, nil},
	"preflight-bundle": {1, nil},
	"publish-archive":  {3, map[string]bool{"--fail-after-publish": false}},
	"publish-bundle": {2, map[string]bool{
		"--owner-uid": true, "--owner-gid": true, "--fail-after": false, "--fail-after-commit": false,
	}},
	// Replacements for the scripts' inline python3 snippets (archive.go).
	"copy-archive":     {2, nil},
	"copy-untrusted":   {3, nil},
	"remove-archive":   {1, nil},
	"create-archive":   {2, nil},
	"validate-archive": {1, nil},
	"extract-archive":  {2, nil},
}

// byteLimit parses a MAX_BYTES argument.
func byteLimit(value string) (int64, error) {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return 0, usageError("invalid byte limit: %q", value)
	}
	return n, nil
}

// Main runs one config_ops command line (the arguments after
// "python -m homelab_backup.config_ops"). lock-path prints the lock file on
// stdout, which the shell scripts capture; every other command prints
// nothing on success. Failures are errs.ExitMessage errors (status 1,
// message on stderr), errs.Exit(75) when an archive publication ends in an
// uncertain state, errs.Exit(2) for a bad command line, or other errors for
// unexpected I/O failures.
func Main(args []string) error {
	if len(args) == 0 {
		return usageError("a command is required")
	}
	name := args[0]
	cmd, ok := commands[name]
	if !ok {
		return usageError("invalid command: %q", name)
	}
	var positional []string
	set := map[string]string{}
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		flag, value, hasValue := strings.Cut(rest[i], "=")
		takesValue, known := cmd.options[flag]
		switch {
		case known && takesValue && hasValue:
			set[flag] = value
		case known && takesValue:
			if i+1 >= len(rest) {
				return usageError("%s needs a value", flag)
			}
			i++
			set[flag] = rest[i]
		case known && !hasValue:
			set[flag] = "1"
		case strings.HasPrefix(rest[i], "-") && rest[i] != "-":
			return usageError("unrecognized argument: %s", rest[i])
		default:
			positional = append(positional, rest[i])
		}
	}
	if len(positional) != cmd.positional {
		return usageError("wrong number of arguments for %s", name)
	}
	var ids [2]int
	for i, flag := range []string{"--owner-uid", "--owner-gid"} {
		if v, ok := set[flag]; ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return usageError("argument %s: invalid int value: %q", flag, v)
			}
			ids[i] = n
		}
	}
	switch name {
	case "lock-path":
		lock, err := ConfigLockPath(positional[0])
		if err == nil {
			fmt.Fprintln(stdio.Out, lock)
		}
		return err
	case "validate-lock":
		return ValidateLockPath(positional[0])
	case "preflight-bundle":
		return PreflightBundle(positional[0])
	case "publish-archive":
		if m := positional[2]; m != "create" && m != "replace" {
			return usageError("argument mode: invalid choice: %q (choose from 'create', 'replace')", m)
		}
		return PublishArchive(positional[0], positional[1], positional[2], set["--fail-after-publish"] != "")
	case "copy-archive":
		limit, err := byteLimit(positional[1])
		if err != nil {
			return err
		}
		return CopyArchive(positional[0], stdio.Out, limit)
	case "copy-untrusted":
		limit, err := byteLimit(positional[2])
		if err != nil {
			return err
		}
		return CopyUntrusted(positional[0], positional[1], limit)
	case "remove-archive":
		return RemoveArchive(positional[0])
	case "create-archive":
		return CreateArchive(positional[0], positional[1])
	case "validate-archive":
		return ValidateArchive(positional[0])
	case "extract-archive":
		return ExtractArchive(positional[0], positional[1])
	}
	return PublishBundle(positional[0], positional[1], BundleOptions{
		OwnerUID: ids[0], OwnerGID: ids[1],
		FailAfter: set["--fail-after"] != "", FailAfterCommit: set["--fail-after-commit"] != "",
	})
}
