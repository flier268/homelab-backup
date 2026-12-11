package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/version"
)

// The command line is parsed by a small table-driven parser instead of the
// flag package, because the command line accepts options after
// positional arguments ("backup demo --allow-low-space") and unambiguous
// prefixes of long options ("--allow" for "--allow-low-space").

// option is one "--name" flag. Value options take one argument
// ("--snapshot ID" or "--snapshot=ID"); the others are boolean flags.
type option struct {
	name     string
	short    string
	value    bool
	metavar  string
	help     string
	required bool
}

// positional is one positional argument. nargs is "1", "?", "+" or "*".
type positional struct {
	name  string
	nargs string
	help  string
}

type command struct {
	name        string
	hidden      bool
	help        string
	description string
	options     []option
	positionals []positional
	// exclusive lists groups of options that may not be combined
	// (reported as "not allowed with argument").
	exclusive [][]string
}

// args is a parsed command line.
type args struct {
	cmd     string
	options map[string]string // option name (without "--") -> value; "" for boolean flags
	values  map[string][]string
}

// flag reports whether the boolean option name was given.
func (a *args) flag(name string) bool {
	_, ok := a.options[name]
	return ok
}

// value returns the value option name, or def when it was not given.
func (a *args) value(name, def string) string {
	if v, ok := a.options[name]; ok {
		return v
	}
	return def
}

// list returns the positional values of name (nil when none were given).
func (a *args) list(name string) []string { return a.values[name] }

// one returns the single positional value of name ("" when an optional one
// was not given).
func (a *args) one(name string) string {
	if v := a.values[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// parserCommands lists the subcommands in the order the help shows them.
// A two-word name ("repo init") is a command of a group; the group word
// alone is not a command unless listed itself ("snapshots", "restore").
var parserCommands = []command{
	{name: "status", help: "show each service's last backup, next run and staleness as JSON lines",
		options: []option{
			{name: "max-age", value: true, metavar: "DURATION",
				help: "alert when the last success is older than this (e.g. 36h); default: alert.max_success_age or two schedule periods + 1h"},
			{name: "notify", help: "ping the healthchecks URL in alert.notify_url_file: success when everything is healthy, otherwise /fail with the problems"},
		}},
	{name: "services", help: "list the services found under services_root"},
	{name: "validate", help: "check config.yaml, every backup.yaml and the host before a backup"},
	{name: "backup", help: "back up the named services now (all enabled services when none are named)",
		positionals: []positional{{name: "services", nargs: "*"}},
		options: []option{
			{name: "allow-low-space", help: "continue even if staging would leave less than 1 GiB free"},
		}},
	{name: "snapshots", help: "list the snapshots in the repository, with retention reasons for one service",
		positionals: []positional{{name: "service", nargs: "?"}},
		options: []option{
			{name: "from-host", value: true, metavar: "HOST", help: "list snapshots written by HOST (default: this host's host_id)"},
			{name: "missing-manifest", help: "list only the snapshots of services without a backup.yaml under services_root (disaster recovery)"},
		}},
	{name: "snapshots delete", help: "delete one snapshot of a service",
		positionals: []positional{
			{name: "service", nargs: "1"},
			{name: "snapshot", nargs: "1", help: "8-64 character snapshot ID or prefix"},
		},
		options: []option{
			{name: "prune", help: "immediately reclaim repository space after deleting the snapshot"},
			{name: "yes", help: "confirm deletion; required whenever stdin is not a TTY"},
		}},
	{name: "restore", help: "download services from a snapshot into restore_root (and apply them with --apply)",
		positionals: []positional{{name: "services", nargs: "*"}},
		options: []option{
			{name: "all", help: "restore all services without the selector"},
			{name: "snapshot", value: true, metavar: "SNAPSHOT", help: "latest, or one snapshot ID when restoring exactly one service"},
			{name: "from-host", value: true, metavar: "HOST", help: "read snapshots written by HOST (default: this host's host_id)"},
			{name: "apply", help: "apply restored data after downloading it"},
			{name: "start", help: "start selected Compose stacks after apply"},
			{name: "yes", help: "confirm restore; required whenever stdin is not a TTY"},
			{name: "allow-low-space", help: "continue even if the restore would leave less than 1 GiB free"},
			{name: "restore-manifest", help: "replace local backup.yaml from snapshot"},
			{name: "keep-manifest", help: "keep an existing local backup.yaml"},
		},
		exclusive: [][]string{{"restore-manifest", "keep-manifest"}}},
	{name: "restore apply", help: "put a downloaded restore in place of the service's data",
		positionals: []positional{{name: "service", nargs: "1"}, {name: "restore_dir", nargs: "1"}},
		options:     []option{{name: "start"}, {name: "yes"}}},
	{name: "restore install-manifest", help: "install a downloaded restore's reviewed _meta/backup.yaml as the service's missing local manifest",
		positionals: []positional{{name: "service", nargs: "1"}, {name: "restore_dir", nargs: "1"}},
		options: []option{
			{name: "sha256", value: true, metavar: "HEX", help: "refuse unless _meta/backup.yaml still has this SHA-256 (the reviewed content)"},
			{name: "yes", help: "confirm the installation"},
		}},
	{name: "restore clean", help: "delete downloaded restores from restore_root",
		positionals: []positional{{name: "targets", nargs: "*", help: "SERVICE/RESTORE_ID"}},
		options: []option{
			{name: "all", help: "remove every downloaded restore"},
			{name: "yes", help: "confirm deletion"},
		}},
	{name: "repo init", help: "create a new restic repository at the configured location"},
	{name: "repo test", help: "check that the repository is reachable and initialised (exit 10: run repo init)"},
	{name: "repo check", help: "verify the repository's integrity (restic check)",
		options: []option{{name: "no-wait"}}},
	{name: "repo maintain", help: "apply each service's retention, then prune the repository",
		options: []option{{name: "dry-run"}, {name: "no-wait"}}},
	{name: "repo unlock", help: "remove stale restic locks"},
	{name: "notify test", help: "send a test notification to the webhooks in alert.webhooks",
		description: "Send a test notification to WEBHOOK (every webhook when omitted), ignoring its min_level, events and enabled. " +
			"Exits 1 when any webhook did not accept it.",
		positionals: []positional{{name: "webhook", nargs: "?", help: "name of one alert.webhooks entry"}}},
	{name: "inventory",
		help: "list a directory tree as versioned JSON Lines for the config editor (names and types only; no root needed)",
		description: "Print the directory tree under PATH (default: the current directory) as versioned JSON Lines for the offline config editor. " +
			"Only names and types are read, never file contents. Symlinks are listed but not followed; sockets, FIFOs and devices are left out.",
		positionals: []positional{{name: "path", nargs: "?", help: "directory to list (default: .)"}}},
	{name: "archive create", help: "create a passphrase-encrypted tar.gz archive",
		positionals: []positional{{name: "path", nargs: "+", help: "file or directory to archive"}},
		options:     []option{{name: "output", short: "-o", value: true, metavar: "FILE", required: true, help: "write a new archive to FILE"}}},
	{name: "archive extract", help: "extract a passphrase-encrypted tar.gz archive into an empty directory",
		positionals: []positional{{name: "archive", nargs: "1", help: "archive file to extract"}},
		options:     []option{{name: "to", value: true, metavar: "DIR", required: true, help: "extract into a new or empty directory"}}},
	{name: "archive list", help: "list the members of a passphrase-encrypted tar.gz archive",
		positionals: []positional{{name: "archive", nargs: "1", help: "archive file to list"}}},
	// Listed for the help; cli.Main hands "config ..." to configops.Command.
	{name: "config",
		help:        "export or import the age-encrypted disaster-recovery configs (config export, config import)",
		positionals: []positional{{name: "action", nargs: "1", help: "export or import; see backupctl config --help"}}},
	// Listed for the help; cli.Main hands "web ..." to web.Command.
	{name: "web",
		help:        "run the web UI or manage its sign-in settings (web serve, web passwd, web 2fa, web url)",
		positionals: []positional{{name: "action", nargs: "1", help: "serve, passwd, 2fa or url; see backupctl web --help"}}},
	{name: "upgrade", help: "install the latest stable GitHub release if it is newer"},
	{name: "install",
		help: "install this binary as the active release with its systemd units (run as root)",
		description: "Install the running backupctl binary as a new release under /usr/local/lib/homelab-backup, " +
			"with the systemd units and helper Dockerfile. Builds the helper image when the container engine is available. " +
			"Requires systemd. Installs missing rsync, restic and recommended tools with apt-get, dnf, zypper or pacman. " +
			"Creates /etc/homelab-backup with a new Restic password and an " +
			"example config.yaml when they are missing, and switches the release only after everything is ready. " +
			"Timers are not enabled."},
	{name: "uninstall",
		help: "remove the systemd units, launcher, releases and helper images (run as root)",
		description: "Stop and disable the timers and services, then remove the systemd units, /usr/local/sbin/backupctl, " +
			"every installed release and its helper image. Refuses while a backupctl process uses a release. " +
			"/etc/homelab-backup, /etc/homelab-backup-web, /var/lib/homelab-backup and /var/cache/homelab-backup are preserved unless --purge is given; " +
			"Restic repositories, data below /srv and system packages are never removed.",
		options: []option{
			{name: "purge", help: "also remove /etc/homelab-backup, /etc/homelab-backup-web, /var/lib/homelab-backup and /var/cache/homelab-backup"},
		}},
	// Run by the systemd units, not by hand: parsed but left out of the help.
	{name: "run-due", hidden: true},
	{name: "notify-failure", hidden: true,
		help: "report a failed systemd unit (OnFailure=): log an ALERT line and send a healthchecks /fail ping with the last 30 journal lines of the unit",
		description: "Log an ALERT line for UNIT and send a /fail ping with the unit name and the last 30 journal lines of the unit " +
			"to the healthchecks URL in alert.notify_url_file. Every call pings; nothing is throttled or remembered, because " +
			"healthchecks only notifies when the check changes state. Success pings come only from \"status --notify\".",
		positionals: []positional{{name: "unit", nargs: "1"}}},
}

// RemovedIn is the release that drops the deprecated command names.
const RemovedIn = "1.5"

// deprecatedCommands maps a command name of 1.2 and earlier to the words of
// its replacement. The old name still works until RemovedIn: it prints one
// WARNING line and runs the new command.
var deprecatedCommands = map[string][]string{
	"list":             {"services"},
	"init":             {"repo", "init"},
	"repo-test":        {"repo", "test"},
	"check":            {"repo", "check"},
	"maintenance":      {"repo", "maintain"},
	"unlock":           {"repo", "unlock"},
	"delete-snapshot":  {"snapshots", "delete"},
	"apply":            {"restore", "apply"},
	"cleanup-restores": {"restore", "clean"},
	// The offline GUIDE.html is gone; the guide is part of the web UI.
	"docs": {"web", "url"},
}

// Replacement returns argv with a deprecated command name replaced by its
// new words, and the deprecation warning to print ("" when argv[0] is not
// deprecated).
func Replacement(argv []string) ([]string, string) {
	if len(argv) == 0 {
		return argv, ""
	}
	words, ok := deprecatedCommands[argv[0]]
	if !ok {
		return argv, ""
	}
	replaced := append(append([]string{}, words...), argv[1:]...)
	return replaced, fmt.Sprintf("WARNING: \"backupctl %s\" is deprecated and will be removed in %s; use \"backupctl %s\"",
		argv[0], RemovedIn, strings.Join(words, " "))
}

// groupCommands returns the visible commands whose first word is group.
func groupCommands(group string) []string {
	var names []string
	for _, c := range commandNames() {
		if strings.HasPrefix(c, group+" ") {
			names = append(names, c)
		}
	}
	return names
}

func findCommand(name string) *command {
	for i := range parserCommands {
		if parserCommands[i].name == name {
			return &parserCommands[i]
		}
	}
	return nil
}

func commandNames() []string {
	var names []string
	for _, c := range parserCommands {
		if !c.hidden {
			names = append(names, c.name)
		}
	}
	return names
}

// groupNames are the first words of the visible commands, for the usage
// line: {status,services,...,repo,...}.
func groupNames() []string {
	var names []string
	seen := map[string]bool{}
	for _, c := range commandNames() {
		first, _, _ := strings.Cut(c, " ")
		if !seen[first] {
			seen[first] = true
			names = append(names, first)
		}
	}
	return names
}

// errHelp is returned by parse after --help or --version was printed: the
// caller exits 0.
var errHelp = errs.Exit(0)

// usageError prints a usage error and returns an exit request with status 2.
func usageError(usage, prog, format string, a ...any) error {
	fmt.Fprintf(stdio.Err, "%s%s: error: %s\n", usage, prog, fmt.Sprintf(format, a...))
	return errs.Exit(2)
}

func mainUsage() string {
	return fmt.Sprintf("usage: backupctl [-h] [--version] {%s} ...\n", strings.Join(groupNames(), ","))
}

func (c *command) usage() string {
	var b strings.Builder
	fmt.Fprintf(&b, "usage: backupctl %s [-h]", c.name)
	inGroup := map[string]bool{}
	for _, group := range c.exclusive {
		for _, name := range group {
			inGroup[name] = true
		}
	}
	for _, o := range c.options {
		if inGroup[o.name] {
			continue
		}
		value := "--" + o.name
		if o.short != "" {
			value = o.short
		}
		if o.value {
			value += " " + o.metavarName()
		}
		if !o.required {
			value = "[" + value + "]"
		}
		fmt.Fprint(&b, " ", value)
	}
	for _, group := range c.exclusive {
		parts := make([]string, len(group))
		for i, name := range group {
			parts[i] = "--" + name
		}
		fmt.Fprintf(&b, " [%s]", strings.Join(parts, " | "))
	}
	for _, p := range c.positionals {
		switch p.nargs {
		case "?":
			fmt.Fprintf(&b, " [%s]", p.name)
		case "*":
			fmt.Fprintf(&b, " [%s ...]", p.name)
		case "+":
			fmt.Fprintf(&b, " %s [%s ...]", p.name, p.name)
		default:
			fmt.Fprintf(&b, " %s", p.name)
		}
	}
	b.WriteString("\n")
	return b.String()
}

func (o option) metavarName() string {
	if o.metavar != "" {
		return o.metavar
	}
	return strings.ToUpper(strings.ReplaceAll(o.name, "-", "_"))
}

func printMainHelp(w io.Writer) {
	fmt.Fprint(w, mainUsage())
	fmt.Fprint(w, "\ncommands:\n")
	for _, c := range parserCommands {
		if !c.hidden {
			fmt.Fprintf(w, "  %-18s %s\n", c.name, c.help)
		}
	}
	fmt.Fprint(w, "\noptions:\n  -h, --help            show this help message and exit\n  --version             show program's version number and exit\n")
}

func (c *command) printHelp(w io.Writer) {
	fmt.Fprint(w, c.usage())
	if c.description != "" {
		fmt.Fprintf(w, "\n%s\n", c.description)
	}
	if len(c.positionals) > 0 {
		fmt.Fprint(w, "\npositional arguments:\n")
		for _, p := range c.positionals {
			fmt.Fprintf(w, "  %-20s %s\n", p.name, p.help)
		}
	}
	fmt.Fprint(w, "\noptions:\n  -h, --help           show this help message and exit\n")
	for _, o := range c.options {
		name := "--" + o.name
		if o.value {
			name += " " + o.metavarName()
		}
		if o.short != "" {
			name = o.short + ", " + name
		}
		fmt.Fprintf(w, "  %-20s %s\n", name, o.help)
	}
}

// parse parses the command line. Usage errors print their message and
// return an exit request with status 2; --help and --version print to stdout and return
// errHelp.
func parse(argv []string) (*args, error) {
	usage := mainUsage()
	// Options before the subcommand: only -h/--help and --version.
	i := 0
	for ; i < len(argv); i++ {
		arg := argv[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		if arg == "--" {
			i++
			break
		}
		switch {
		case arg == "-h" || isPrefixOf(arg, "--help", 3):
			printMainHelp(stdio.Out)
			return nil, errHelp
		case isPrefixOf(arg, "--version", 3):
			fmt.Fprintf(stdio.Out, "backupctl %s\n", version.Version)
			return nil, errHelp
		default:
			if i+1 >= len(argv) {
				return nil, usageError(usage, "backupctl", "the following arguments are required: cmd")
			}
			return nil, usageError(usage, "backupctl", "unrecognized arguments: %s", arg)
		}
	}
	if i >= len(argv) {
		return nil, usageError(usage, "backupctl", "the following arguments are required: cmd")
	}
	if i+1 < len(argv) {
		if c := findCommand(argv[i] + " " + argv[i+1]); c != nil {
			return c.parse(argv[i+2:])
		}
	}
	c := findCommand(argv[i])
	if c == nil {
		if group := groupCommands(argv[i]); len(group) > 0 {
			return nil, usageError(usage, "backupctl", "%s needs a command: %s", argv[i], strings.Join(group, ", "))
		}
		return nil, usageError(usage, "backupctl", "argument cmd: invalid choice: %s (choose from %s)",
			errs.Quote(argv[i]), strings.Join(commandNames(), ", "))
	}
	return c.parse(argv[i+1:])
}

// isPrefixOf reports whether arg is a prefix of name at least min bytes
// long (unambiguous abbreviations of long options are accepted).
func isPrefixOf(arg, name string, min int) bool {
	return len(arg) >= min && strings.HasPrefix(name, arg)
}

func (c *command) parse(argv []string) (*args, error) {
	usage := c.usage()
	prog := "backupctl " + c.name
	a := &args{cmd: c.name, options: map[string]string{}, values: map[string][]string{}}
	// chunks are the runs of positional arguments between options. Each
	// run is matched against the positionals still open, so
	// "restore a --yes b" is an error (services took "a" and is done) while
	// "delete-snapshot demo --yes 01234567" is fine.
	var chunks [][]string
	var extra []string
	onlyPositionals := false
	lastWasPositional := false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if onlyPositionals || !strings.HasPrefix(arg, "-") || arg == "-" {
			if !lastWasPositional {
				chunks = append(chunks, nil)
			}
			chunks[len(chunks)-1] = append(chunks[len(chunks)-1], arg)
			lastWasPositional = true
			continue
		}
		lastWasPositional = false
		if arg == "--" {
			onlyPositionals = true
			lastWasPositional = true
			if len(chunks) == 0 {
				chunks = append(chunks, nil)
			}
			continue
		}
		if arg == "-h" {
			c.printHelp(stdio.Out)
			return nil, errHelp
		}
		if !strings.HasPrefix(arg, "--") {
			for _, o := range c.options {
				if o.short == arg {
					arg = "--" + o.name
					break
				}
			}
			if !strings.HasPrefix(arg, "--") {
				extra = append(extra, arg)
				continue
			}
		}
		name, value, hasValue := strings.Cut(arg[2:], "=")
		o, err := c.lookup(name, usage, prog)
		if err != nil {
			return nil, err
		}
		if o == nil {
			extra = append(extra, arg)
			continue
		}
		if o.name == "help" {
			c.printHelp(stdio.Out)
			return nil, errHelp
		}
		if !o.value {
			if hasValue {
				return nil, usageError(usage, prog, "argument --%s: ignored explicit argument %s", o.name, errs.Quote(value))
			}
			a.options[o.name] = ""
			continue
		}
		if !hasValue {
			if i+1 >= len(argv) || (strings.HasPrefix(argv[i+1], "-") && argv[i+1] != "-") {
				return nil, usageError(usage, prog, "argument --%s: expected one argument", o.name)
			}
			i++
			value = argv[i]
		}
		a.options[o.name] = value
	}
	for _, group := range c.exclusive {
		var seen []string
		for _, name := range group {
			if _, ok := a.options[name]; ok {
				seen = append(seen, name)
			}
		}
		if len(seen) > 1 {
			return nil, usageError(usage, prog, "argument --%s: not allowed with argument --%s", seen[1], seen[0])
		}
	}
	open := c.positionals
	for _, chunk := range chunks {
		for len(chunk) > 0 && len(open) > 0 {
			p := open[0]
			open = open[1:]
			n := 1
			if p.nargs == "*" || p.nargs == "+" {
				n = len(chunk)
			}
			a.values[p.name] = chunk[:n]
			chunk = chunk[n:]
		}
		extra = append(extra, chunk...)
	}
	var missing []string
	for _, p := range open {
		if p.nargs == "1" || p.nargs == "+" {
			missing = append(missing, p.name)
		}
	}
	for _, o := range c.options {
		if o.required && a.value(o.name, "") == "" {
			missing = append(missing, "--"+o.name)
		}
	}
	if len(missing) > 0 {
		return nil, usageError(usage, prog, "the following arguments are required: %s", strings.Join(missing, ", "))
	}
	if len(extra) > 0 {
		return nil, usageError(mainUsage(), "backupctl", "unrecognized arguments: %s", strings.Join(extra, " "))
	}
	return a, nil
}

// lookup resolves a long option name, exact or an unambiguous prefix. It
// returns nil (and no error) for an unknown option, which the caller reports
// with the other unrecognized arguments.
func (c *command) lookup(name, usage, prog string) (*option, error) {
	all := append([]option{{name: "help"}}, c.options...)
	for i := range all {
		if all[i].name == name {
			return &all[i], nil
		}
	}
	var matches []*option
	for i := range all {
		if name != "" && strings.HasPrefix(all[i].name, name) {
			matches = append(matches, &all[i])
		}
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return matches[0], nil
	}
	names := make([]string, len(matches))
	for i, m := range matches {
		names[i] = "--" + m.name
	}
	sort.Strings(names)
	return nil, usageError(usage, prog, "ambiguous option: --%s could match %s", name, strings.Join(names, ", "))
}
