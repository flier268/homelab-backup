package restore

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/restic"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// MinRestoreFreeBytes is the free space a restore
// must leave on restore_root.
const MinRestoreFreeBytes = runner.MinFreeBytes

// Test seams for the collaborators of the download and cleanup commands.
var (
	resticEnv                 = restic.Env
	ensurePrivateDirectory    = func(path string) (string, error) { return security.EnsurePrivateDirectory(path, false) }
	checkRestoreSpaceFn       = CheckRestoreSpace
	prepareRestoredManifestFn = PrepareRestoredManifest
	restoreOneFn              = RestoreOne
	repositoryServicesFn      = RepositoryServices
	validatedApplyWorkspaceFn = validatedApplyWorkspace
	clearControlLeaf          = security.ClearControlLeaf
	lockAcquire               = lock.Acquire
	applyOneFn                = ApplyOne
	validateDockerEnvironment = storage.ValidateDockerEnvironment
	ensureVolumeHelperImage   = storage.EnsureVolumeHelperImage
	newRestoreID              = func() string {
		now := time.Now()
		return now.Format("20060102-150405") + fmt.Sprintf("-%09d", now.Nanosecond())
	}
	diskFree = func(path string) (int64, error) {
		var st unix.Statfs_t
		if err := unix.Statfs(path, &st); err != nil {
			return 0, osErr("statvfs", path, err)
		}
		return int64(st.Bavail) * st.Frsize, nil
	}
	isTTY = func(f *os.File) bool {
		_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
		return err == nil
	}
	stdin  io.Reader = os.Stdin
	stdout           = os.Stdout
)

var (
	restoreIDRE  = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9]{9}$`)
	snapshotIDRE = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
	endOfInput   = errs.NewKind("EOFError", errs.Recoverable)
	lineReader   *bufio.Reader
	lineSource   io.Reader
	pendingLine  chan lineRead
)

type lineRead struct {
	line string
	err  error
}

// RestoreArgs are the arguments of "backupctl restore". Snapshot is
// "latest" or a snapshot ID prefix.
type RestoreArgs struct {
	Services                      []string
	All, Yes, Apply, Start        bool
	RestoreManifest, KeepManifest bool
	AllowLowSpace                 bool
	Snapshot, FromHost            string
}

// ApplyArgs are the arguments of "backupctl restore apply".
type ApplyArgs struct {
	Service, RestoreDir string
	Start, Yes          bool
}

// CleanupRestoresArgs are the arguments of "backupctl restore clean".
type CleanupRestoresArgs struct {
	Targets  []string
	All, Yes bool
}

// DeleteSnapshotArgs are the arguments of "backupctl snapshots delete".
type DeleteSnapshotArgs struct {
	Service, Snapshot string
	Prune, Yes        bool
}

// readLine reads one line from stdin without its newline; EOF is an
// endOfInput.
func readLine() (string, error) {
	if lineSource != stdin {
		lineSource, lineReader, pendingLine = stdin, bufio.NewReader(stdin), nil
	}
	// The read runs in a goroutine so that a SIGINT ends the prompt with an
	// interrupt; an abandoned read is picked up by the next prompt.
	if pendingLine == nil {
		ch, reader := make(chan lineRead, 1), lineReader
		go func() {
			line, err := reader.ReadString('\n')
			ch <- lineRead{line, err}
		}()
		pendingLine = ch
	}
	read, interrupt := errs.Await(pendingLine)
	if interrupt != nil {
		return "", interrupt
	}
	pendingLine = nil
	line, err := read.line, read.err
	if err != nil && (line == "" || err != io.EOF) {
		if err == io.EOF {
			return "", errs.New(endOfInput, "EOF when reading a line")
		}
		return "", errs.FromOS(err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// PromptYesNo asks until the answer is y/yes/n/no; an
// empty answer or a non-TTY stdin gives def.
func PromptYesNo(question string, def bool) (bool, error) {
	if !isTTY(os.Stdin) {
		return def, nil
	}
	suffix := " [y/N] "
	if def {
		suffix = " [Y/n] "
	}
	for {
		fmt.Fprint(stdio.Out, question+suffix)
		line, err := readLine()
		if err != nil {
			return false, err
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		fmt.Fprintln(stdio.Out, "Please answer y or n.")
	}
}

// repositorySnapshots lists the requested host's restic snapshots, optionally
// narrowed by the extra restic arguments in filters.
func repositorySnapshots(c types.GlobalConfig, host string, filters ...string) ([]map[string]any, error) {
	env, err := resticEnv(c)
	if err != nil {
		return nil, err
	}
	result, err := run(append([]string{"restic", "snapshots", "--json", "--host", host}, filters...),
		runner.Options{Env: env, Capture: true})
	if err != nil {
		return nil, err
	}
	output := result.Stdout
	if output == "" {
		output = "[]"
	}
	var data any
	if err := json.Unmarshal([]byte(output), &data); err != nil {
		return nil, errs.Failedf("invalid JSON from restic snapshots: %v", err)
	}
	items, ok := data.([]any)
	if !ok {
		return nil, errs.Failedf("invalid JSON structure from restic snapshots")
	}
	snapshots := make([]map[string]any, 0, len(items))
	for _, item := range items {
		snapshot, ok := item.(map[string]any)
		if !ok {
			return nil, errs.Failedf("invalid JSON structure from restic snapshots")
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots, nil
}

func tags(snapshot map[string]any) []any {
	items, _ := snapshot["tags"].([]any)
	return items
}

// RepositoryServices returns the sorted service names in the host's snapshot tags.
func RepositoryServices(c types.GlobalConfig, host string) ([]string, error) {
	snapshots, err := repositorySnapshots(c, host)
	if err != nil {
		return nil, err
	}
	var services []string
	for _, snapshot := range snapshots {
		for _, item := range tags(snapshot) {
			tag, ok := item.(string)
			if !ok || !strings.HasPrefix(tag, "service:") || len(tag) <= 8 {
				continue
			}
			if !manifest.ValidServiceName(tag[8:]) {
				return nil, errs.Failedf("invalid service tag in repository: %s", errs.Quote(tag))
			}
			services = append(services, tag[8:])
		}
	}
	slices.Sort(services)
	return slices.Compact(services), nil
}

// ResolveExplicitSnapshot returns the full ID of
// the one snapshot of service on host that starts with selector.
func ResolveExplicitSnapshot(c types.GlobalConfig, host, service, selector string) (string, error) {
	if !snapshotIDRE.MatchString(selector) {
		return "", errs.Die("snapshot ID must be an 8-64 character lowercase hexadecimal ID")
	}
	expectedTag := "service:" + service
	snapshots, err := repositorySnapshots(c, host, "--tag", expectedTag)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, snapshot := range snapshots {
		id, ok := snapshot["id"].(string)
		if !ok || !strings.HasPrefix(id, selector) || snapshot["hostname"] != host ||
			!slices.Contains(tags(snapshot), any(expectedTag)) {
			continue
		}
		matches = append(matches, id)
	}
	switch {
	case len(matches) == 0:
		return "", errs.Die(fmt.Sprintf("snapshot %s does not belong to service %s on host %s", errs.Quote(selector), errs.Quote(service), errs.Quote(host)))
	case len(matches) > 1:
		return "", errs.Die(fmt.Sprintf("snapshot prefix %s is ambiguous for service %s on host %s", errs.Quote(selector), errs.Quote(service), errs.Quote(host)))
	}
	return matches[0], nil
}

// CmdDeleteSnapshot deletes one snapshot of a service from the repository.
func CmdDeleteSnapshot(c types.GlobalConfig, args DeleteSnapshotArgs) error {
	if !manifest.ValidServiceName(args.Service) {
		return errs.Die("invalid service name: " + errs.Quote(args.Service))
	}
	snapshot, err := ResolveExplicitSnapshot(c, str(c["host_id"]), args.Service, args.Snapshot)
	if err != nil {
		return err
	}
	if !args.Yes {
		if !isTTY(os.Stdin) {
			return errs.Die("non-interactive snapshot deletion requires --yes")
		}
		ok, err := PromptYesNo(fmt.Sprintf("Delete snapshot %s for service %s?", snapshot, args.Service), false)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(stdio.Out, "Snapshot deletion cancelled.")
			return nil
		}
	}
	env, err := resticEnv(c)
	if err != nil {
		return err
	}
	if _, err := run([]string{"restic", "forget", snapshot}, runner.Options{Env: env}); err != nil {
		return err
	}
	fmt.Fprintf(stdio.Out, "Deleted snapshot %s for %s.\n", snapshot, args.Service)
	if !args.Prune {
		return nil
	}
	if _, err := run([]string{"restic", "prune"}, runner.Options{Env: env}); err != nil {
		context := fmt.Sprintf("Snapshot %s for %s was deleted, but repository prune failed", snapshot, args.Service)
		if ce, ok := runner.AsCommandError(err); ok {
			runner.PrintCommandFailure(ce, context)
		} else if errs.Is(err, errs.Recoverable) {
			fmt.Fprintf(stdio.Err, "ERROR: %s: %s\n", context, err)
		}
		return err
	}
	fmt.Fprintln(stdio.Out, "Reclaimed unreferenced repository data.")
	return nil
}

// EstimateRestoreSize returns restic's expanded size
// of one service snapshot.
func EstimateRestoreSize(c types.GlobalConfig, host, service, snapshot string) (int64, error) {
	env, err := resticEnv(c)
	if err != nil {
		return 0, err
	}
	result, err := run([]string{"restic", "stats", "--json", "--mode", "restore-size",
		"--host", host, "--tag", "service:" + service, snapshot}, runner.Options{Env: env, Capture: true})
	if err != nil {
		return 0, err
	}
	dec := json.NewDecoder(strings.NewReader(result.Stdout))
	dec.UseNumber()
	var stats any
	if err := dec.Decode(&stats); err != nil {
		return 0, errs.Failedf("invalid JSON from restic restore size: %v", err)
	}
	object, _ := stats.(map[string]any)
	number, ok := object["total_size"].(json.Number)
	size, err := strconv.ParseInt(string(number), 10, 64)
	if !ok || err != nil || size < 0 {
		return 0, errs.Failedf("invalid restore size returned by restic stats")
	}
	return size, nil
}

// CheckRestoreSpace requires that the restore leaves
// MinRestoreFreeBytes free on restore_root unless allowLowSpace is set or
// the operator confirms on a TTY.
func CheckRestoreSpace(c types.GlobalConfig, host, service, snapshot string, allowLowSpace bool) error {
	restoreRoot, err := ensurePrivateDirectory(str(c["restore_root"]))
	if err != nil {
		return err
	}
	size, err := EstimateRestoreSize(c, host, service, snapshot)
	if err != nil {
		return err
	}
	free, err := diskFree(restoreRoot)
	if err != nil {
		return err
	}
	required := size + MinRestoreFreeBytes
	if free >= required {
		return nil
	}
	warn("restore for %s is estimated at %s, but only %s is free on %s; the required 1.00 GiB reserve would be short by %s.",
		service, runner.FormatBytes(float64(size)), runner.FormatBytes(float64(free)), restoreRoot,
		runner.FormatBytes(float64(required-free)))
	if allowLowSpace {
		warn("continuing because --allow-low-space was specified.")
		return nil
	}
	if isTTY(os.Stdin) {
		ok, err := PromptYesNo("Continue despite insufficient restore space?", false)
		if err != nil || ok {
			return err
		}
	}
	return errs.Failedf("insufficient restore space; free additional space or explicitly use --allow-low-space")
}

// selectServicesInteractively is a line prompt for choosing services:
// every service starts selected, numbers toggle entries, "a" toggles all,
// an empty line confirms and "q"
// cancels. It returns nil, false on cancel.
func selectServicesInteractively(services []string) ([]string, bool, error) {
	if len(services) == 0 {
		return []string{}, true, nil
	}
	if !isTTY(os.Stdin) || !isTTY(stdout) {
		return nil, false, errs.Die("interactive service selection requires a TTY; specify service names or use --all")
	}
	selected := make([]bool, len(services))
	for i := range selected {
		selected[i] = true
	}
	for {
		fmt.Fprintln(stdio.Out, "Which services should be restored? (all selected by default)")
		for i, service := range services {
			mark := " "
			if selected[i] {
				mark = "x"
			}
			fmt.Fprintf(stdio.Out, "  [%s] %d. %s\n", mark, i+1, service)
		}
		fmt.Fprint(stdio.Out, "Numbers toggle, a toggles all, Enter confirms, q cancels: ")
		line, err := readLine()
		if errs.Is(err, endOfInput) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		answer := strings.ToLower(strings.TrimSpace(line))
		switch answer {
		case "":
			var out []string
			for i, service := range services {
				if selected[i] {
					out = append(out, service)
				}
			}
			return out, true, nil
		case "q":
			return nil, false, nil
		case "a":
			all := !slices.Contains(selected, false)
			for i := range selected {
				selected[i] = !all
			}
			continue
		}
		for _, field := range strings.FieldsFunc(answer, func(r rune) bool { return r == ',' || r == ' ' }) {
			if n, err := strconv.Atoi(field); err == nil && n >= 1 && n <= len(services) {
				selected[n-1] = !selected[n-1]
			} else {
				fmt.Fprintf(stdio.Out, "Ignoring %q: not a number from the list.\n", field)
			}
		}
	}
}

func restoredManifestPath(root string) string { return joinPath(root, "_meta", "backup.yaml") }

// restoredManifestLocation returns the service's local manifest (nil when
// it has none) and the service directory, absolute and relative to
// services_root, that the restore in root belongs to: the local
// manifest's, else the one recorded in the restore's inventory.
func restoredManifestLocation(c types.GlobalConfig, service, root string) (types.ServiceManifest, string, string, error) {
	if !manifest.ValidServiceName(service) {
		return nil, "", "", errs.Invalidf("invalid service name from repository: %s", errs.Quote(service))
	}
	// A new host may not have services_root yet: the snapshot then
	// supplies the manifest and the service directory.
	local, err := manifest.FindManifestAllowMissingRoot(c, service, true)
	if err != nil {
		return nil, "", "", err
	}
	servicesRoot, err := security.LexicalAbsolute(str(c["services_root"]))
	if err != nil {
		return nil, "", "", err
	}
	var serviceDir, relativeDir string
	if local != nil {
		if serviceDir, err = security.LexicalAbsolute(str(local["_dir"])); err != nil {
			return nil, "", "", err
		}
		relativeDir = joinPath(str(local["_relative_dir"]))
	} else {
		inv, err := LoadRestoreInventory(root, "")
		if err != nil {
			return nil, "", "", err
		}
		if relativeDir, err = RestoreInventoryServiceDirectory(inv, service); err != nil {
			return nil, "", "", err
		}
		if serviceDir, err = security.LexicalAbsolute(joinPath(servicesRoot, relativeDir)); err != nil {
			return nil, "", "", err
		}
	}
	if inside, err := security.PathContains(servicesRoot, serviceDir); err != nil {
		return nil, "", "", err
	} else if !inside {
		return nil, "", "", errs.Invalidf("restored service directory escapes services_root: %s", serviceDir)
	}
	return local, serviceDir, relativeDir, nil
}

// PrepareRestoredManifest returns the manifest an
// apply of the restore in root uses, either the local one or (by policy
// "restore", "keep" or "ask") the snapshot's _meta/backup.yaml placed at the
// local service directory.
func PrepareRestoredManifest(c types.GlobalConfig, service, root, policy string) (types.ServiceManifest, error) {
	source := restoredManifestPath(root)
	_, serviceDir, relativeDir, err := restoredManifestLocation(c, service, root)
	if err != nil {
		return nil, err
	}
	target := joinPath(serviceDir, "backup.yaml")
	_, statErr := os.Stat(target)
	restoreIt := statErr != nil
	if statErr == nil {
		switch policy {
		case "restore":
			restoreIt = true
		case "keep":
			restoreIt = false
		default:
			if restoreIt, err = PromptYesNo(target+" already exists. Restore backup.yaml from the snapshot?", false); err != nil {
				return nil, err
			}
		}
	}
	manifestSource := target
	if restoreIt {
		manifestSource = source
	}
	text, err := security.ReadControlText(manifestSource, security.ControlFileOptions{AllowUnprotected: true})
	if errs.Is(err, errs.NotFound) {
		return nil, errs.Errorf(errs.Failed, "restored snapshot does not contain %s; cannot reconstruct backup manifest: %w", manifestSource, err)
	}
	if err != nil {
		return nil, err
	}
	m, err := parseRestoredManifest(text, manifestSource, service, serviceDir, relativeDir)
	if err != nil {
		return nil, err
	}
	m["_snapshot_manifest"] = source
	m["_restore_manifest_requested"] = restoreIt
	if !restoreIt {
		fmt.Fprintf(stdio.Out, "Keeping local manifest: %s\n", target)
	}
	return m, nil
}

// parseRestoredManifest parses and validates the manifest text read from
// origin as the manifest of service at serviceDir/backup.yaml.
func parseRestoredManifest(text, origin, service, serviceDir, relativeDir string) (types.ServiceManifest, error) {
	target := joinPath(serviceDir, "backup.yaml")
	value, err := config.ParseYAML(text)
	if err != nil {
		return nil, errs.Errorf(errs.Invalid, "%s: invalid manifest YAML: %w", origin, err)
	}
	m, ok := value.(map[string]any)
	if !ok {
		return nil, errs.Invalidf("%s: manifest must be a mapping", origin)
	}
	m["_path"] = target
	m["_dir"] = serviceDir
	m["_relative_dir"] = relativeDir
	if m["service"] != service {
		return nil, errs.Invalidf("%s: service is %s, expected %s", target, reprAny(m["service"]), errs.Quote(service))
	}
	if err := manifest.ValidateManifest(m); err != nil {
		return nil, err
	}
	return m, nil
}

// RestoreOne downloads one service snapshot into a new restore directory
// under restore_root and prepares its manifest. It returns the manifest and
// the directory.
func RestoreOne(c types.GlobalConfig, host, service, snapshot, policy string, allowLowSpace bool) (types.ServiceManifest, string, error) {
	if !manifest.ValidServiceName(service) {
		return nil, "", errs.Invalidf("invalid service name from repository: %s", errs.Quote(service))
	}
	if err := checkRestoreSpaceFn(c, host, service, snapshot, allowLowSpace); err != nil {
		return nil, "", err
	}
	restoreRoot, err := ensurePrivateDirectory(str(c["restore_root"]))
	if err != nil {
		return nil, "", err
	}
	serviceRoot, err := ensurePrivateDirectory(joinPath(restoreRoot, service))
	if err != nil {
		return nil, "", err
	}
	root := joinPath(serviceRoot, newRestoreID())
	if _, err := ensurePrivateDirectory(root); err != nil {
		return nil, "", err
	}
	env, err := resticEnv(c)
	if err != nil {
		return nil, "", err
	}
	if _, err := run([]string{"restic", "restore", snapshot, "--host", host,
		"--tag", "service:" + service, "--target", root}, runner.Options{Env: env}); err != nil {
		return nil, "", err
	}
	m, err := prepareRestoredManifestFn(c, service, root, policy)
	if err != nil {
		return nil, "", err
	}
	fmt.Fprintf(stdio.Out, "Restored snapshot for %s: %s\n", manifest.ServiceLabel(m), root)
	return m, root, nil
}

// parseRestoreTarget splits a SERVICE/RESTORE_ID target.
func parseRestoreTarget(value string) ([2]string, error) {
	invalid := errs.Invalidf("invalid restore target %s; expected SERVICE/RESTORE_ID", errs.Quote(value))
	parts := strings.Split(joinPath(value), "/")
	if strings.HasPrefix(value, "/") || value == "" || len(parts) != 2 {
		return [2]string{}, invalid
	}
	if !manifest.ValidServiceName(parts[0]) || !restoreIDRE.MatchString(parts[1]) {
		return [2]string{}, invalid
	}
	return [2]string{parts[0], parts[1]}, nil
}

func sortedNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, errs.FromOS(err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names, nil
}

// allRestoreTargets lists every SERVICE/RESTORE_ID directory under
// restoreRoot.
func allRestoreTargets(restoreRoot string) ([][2]string, error) {
	if !lexists(restoreRoot) {
		return nil, nil
	}
	if _, err := security.ValidateControlRoot(restoreRoot, false); err != nil {
		return nil, err
	}
	services, err := sortedNames(restoreRoot)
	if err != nil {
		return nil, err
	}
	var targets [][2]string
	for _, service := range services {
		serviceRoot := joinPath(restoreRoot, service)
		if !manifest.ValidServiceName(service) {
			return nil, errs.Invalidf("invalid service directory in restore root: %s", serviceRoot)
		}
		if _, err := security.ValidateControlRoot(serviceRoot, false); err != nil {
			return nil, err
		}
		ids, err := sortedNames(serviceRoot)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			target := joinPath(serviceRoot, id)
			if !restoreIDRE.MatchString(id) {
				return nil, errs.Invalidf("invalid restore directory: %s", target)
			}
			if _, err := security.ValidateControlRoot(target, false); err != nil {
				return nil, err
			}
			targets = append(targets, [2]string{service, id})
		}
	}
	return targets, nil
}

// acquire takes the global lock (blocking, as GlobalLock does by default).
func acquire(c types.GlobalConfig) (*lock.Lock, error) {
	l, err := lockAcquire(str(c["lock_file"]), lock.Options{})
	if errors.Is(err, lock.ErrBusy) {
		return nil, errs.Die("another backupctl process is running")
	}
	return l, err
}

// CmdCleanupRestores removes the named restore directories, or all of them.
func CmdCleanupRestores(c types.GlobalConfig, args CleanupRestoresArgs) error {
	if !args.Yes {
		return errs.Die("restore clean requires --yes")
	}
	if args.All == (len(args.Targets) > 0) {
		return errs.Die("specify restore targets or --all, but not both")
	}
	restoreRoot := joinPath(str(c["restore_root"]))
	var targets [][2]string
	var err error
	if args.All {
		targets, err = allRestoreTargets(restoreRoot)
	} else {
		for _, value := range args.Targets {
			var target [2]string
			if target, err = parseRestoreTarget(value); err != nil {
				break
			}
			targets = append(targets, target)
		}
		targets = unique(targets)
	}
	if err != nil {
		if errs.Is(err, errs.OS) || errs.Is(err, errs.Invalid) || errs.Is(err, errs.Failed) {
			return errs.Die(err.Error())
		}
		return err
	}
	var failures runner.FailureSummary
	removed := 0
	l, err := acquire(c)
	if err != nil {
		return err
	}
	for _, target := range targets {
		label := target[0] + "/" + target[1]
		path := joinPath(restoreRoot, target[0], target[1])
		_, err := security.ValidateControlRoot(path, false)
		if err == nil {
			err = clearControlLeaf(path)
		}
		if err == nil {
			removed++
			fmt.Fprintf(stdio.Out, "Removed restore: %s\n", label)
		} else if errs.Is(err, errs.Recoverable) {
			failures.RecordException(label, err, runner.RecordOptions{Message: "ERROR: cannot remove restore " + label + ": {error}"})
		} else {
			l.Release()
			return err
		}
	}
	l.Release()
	fmt.Fprintf(stdio.Out, "Removed %d restore artifact(s).\n", removed)
	return failures.RaiseIfAny("RESTORE CLEANUP FAILURES")
}

type restoredItem struct{ label, result string }

// CmdRestore selects services and a snapshot, downloads
// each service into restore_root and, with Apply, apply and remove it.
// One service failing does not stop the others; failures are summarised
// at the end.
func CmdRestore(c types.GlobalConfig, args RestoreArgs) error {
	if args.Start && !args.Apply {
		return errs.Die("--start requires --apply")
	}
	if len(args.Services) > 0 && args.All {
		return errs.Die("specify services or --all, but not both")
	}
	host := args.FromHost
	if host == "" {
		host = str(c["host_id"])
	}
	available, err := repositoryServicesFn(c, host)
	if err != nil {
		return err
	}
	if len(available) == 0 {
		return errs.Die(fmt.Sprintf("no service snapshots found for host %s", errs.Quote(host)))
	}
	var selected []string
	switch {
	case len(args.Services) > 0:
		var unknown []string
		for _, service := range args.Services {
			if !slices.Contains(available, service) {
				unknown = append(unknown, service)
			}
		}
		if len(unknown) > 0 {
			slices.Sort(unknown)
			return errs.Die(fmt.Sprintf("services not found on host %s: %s", errs.Quote(host), strings.Join(slices.Compact(unknown), ", ")))
		}
		selected = unique(args.Services)
	case args.All:
		selected = available
	default:
		var ok bool
		if selected, ok, err = selectServicesInteractively(available); err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(stdio.Out, "Restore cancelled.")
			return nil
		}
		if len(selected) == 0 {
			return errs.Die("no services selected")
		}
	}
	if args.Snapshot != "latest" && len(selected) != 1 {
		return errs.Die("an explicit snapshot ID can restore exactly one service")
	}
	if args.Apply && truthy(c["services_root"]) {
		var missing []string
		for _, service := range selected {
			found, err := manifest.FindManifestAllowMissingRoot(c, service, false)
			if err != nil {
				return err
			}
			if found == nil {
				missing = append(missing, service)
			}
		}
		if len(missing) > 0 {
			return errs.Die("restore --apply requires a protected local manifest for: " + strings.Join(missing, ", ") +
				"; run restore without --apply, review and install _meta/backup.yaml under services_root, " +
				"run backupctl validate, then run backupctl restore apply")
		}
	}
	fmt.Fprintln(stdio.Out, "Selected services: "+strings.Join(selected, ", "))
	if !args.Yes {
		if !isTTY(os.Stdin) {
			return errs.Die("non-interactive restore requires --yes")
		}
		ok, err := PromptYesNo("Continue with restore?", false)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(stdio.Out, "Restore cancelled.")
			return nil
		}
	}
	snapshot := args.Snapshot
	if snapshot != "latest" {
		if snapshot, err = ResolveExplicitSnapshot(c, host, selected[0], snapshot); err != nil {
			return err
		}
	}
	policy := "ask"
	if args.RestoreManifest {
		policy = "restore"
	} else if args.KeepManifest {
		policy = "keep"
	}
	var restored []restoredItem
	var failures runner.FailureSummary
	if err := restoreSelected(c, args, selected, host, snapshot, policy, &restored, &failures); err != nil {
		return err
	}
	fmt.Fprintln(stdio.Out, "\nRESTORE SUMMARY")
	for _, item := range restored {
		fmt.Fprintf(stdio.Out, "  - %s: %s\n", item.label, item.result)
	}
	return failures.RaiseIfAny("RESTORE FAILURES")
}

// restoreSelected is the locked part of CmdRestore. Failures of one
// service are recorded in failures; it returns only errors outside
// errs.Recoverable, which end the command.
func restoreSelected(c types.GlobalConfig, args RestoreArgs, selected []string, host, snapshot, policy string,
	restored *[]restoredItem, failures *runner.FailureSummary) error {
	l, err := acquire(c)
	if err != nil {
		return err
	}
	defer l.Release()
	var dockerEndpoint string
	helperReady := false
	for _, service := range selected {
		fmt.Fprintf(stdio.Out, "\n== Restore: %s ==\n", service)
		err := func() error {
			m, root, err := restoreOneFn(c, host, service, snapshot, policy, args.AllowLowSpace)
			if err != nil {
				return err
			}
			label := service
			if m != nil {
				label = manifest.ServiceLabel(m)
			}
			if !args.Apply {
				*restored = append(*restored, restoredItem{label, root})
				return nil
			}
			if manifest.RequiresDocker(m) {
				if dockerEndpoint == "" {
					dockerEndpoint, err = validateDockerEnvironment()
					if err != nil {
						return err
					}
				}
				if !helperReady && len(sources(m, "volumes")) > 0 {
					if _, err := ensureVolumeHelperImage(c, dockerEndpoint); err != nil {
						return err
					}
					helperReady = true
				}
			}
			if err := applyOneFn(c, m, root, args.Start); err != nil {
				return err
			}
			if err := clearControlLeaf(root); err != nil {
				if !errs.Is(err, errs.Recoverable) {
					return err
				}
				failures.RecordException(label+" cleanup", err, runner.RecordOptions{
					Message: "ERROR: " + label + " was applied, but its temporary restore could not be removed: {error}",
				})
				*restored = append(*restored, restoredItem{label, "applied; cleanup failed; retained at " + root})
				return nil
			}
			fmt.Fprintf(stdio.Out, "Applied restore for %s; temporary restore removed\n", label)
			*restored = append(*restored, restoredItem{label, "applied; temporary restore removed"})
			return nil
		}()
		if err == nil {
			continue
		}
		if !errs.Is(err, errs.Recoverable) {
			return err
		}
		failures.RecordException(service, err, runner.RecordOptions{
			Message:        "ERROR: restore failed for " + service + ": {error}",
			CommandContext: "Restore failed for " + service,
		})
	}
	return nil
}

// validatedApplyWorkspace checks that value is
// restore_root/SERVICE/RESTORE_ID, each level a valid control root.
func validatedApplyWorkspace(c types.GlobalConfig, service, value string) (string, error) {
	if !manifest.ValidServiceName(service) {
		return "", errs.Invalidf("invalid service name: %s", errs.Quote(service))
	}
	restoreRoot, err := security.LexicalAbsolute(str(c["restore_root"]))
	if err != nil {
		return "", err
	}
	candidate, err := security.LexicalAbsolute(value)
	if err != nil {
		return "", err
	}
	restoreID := baseName(candidate)
	if !restoreIDRE.MatchString(restoreID) {
		return "", errs.Invalidf("invalid restore directory %s; expected %s/RESTORE_ID", errs.Quote(value), joinPath(restoreRoot, service))
	}
	expected := joinPath(restoreRoot, service, restoreID)
	if candidate != expected {
		return "", errs.Invalidf("restore directory must be under configured restore root: %s", expected)
	}
	for _, path := range []string{restoreRoot, parentDir(expected), candidate} {
		if _, err := security.ValidateControlRoot(path, false); err != nil {
			return "", err
		}
	}
	return candidate, nil
}

// CmdApply applies a downloaded restore directory.
func CmdApply(c types.GlobalConfig, args ApplyArgs) error {
	if !args.Yes {
		return errs.Die("restore apply requires --yes")
	}
	l, err := acquire(c)
	if err != nil {
		return err
	}
	defer l.Release()
	root, err := validatedApplyWorkspaceFn(c, args.Service, args.RestoreDir)
	if err != nil {
		return err
	}
	m, err := loadManifest(c, args.Service)
	if err != nil {
		return err
	}
	if manifest.RequiresDocker(m) {
		endpoint, err := validateDockerEnvironment()
		if err != nil {
			return err
		}
		if len(sources(m, "volumes")) > 0 {
			if _, err := ensureVolumeHelperImage(c, endpoint); err != nil {
				return err
			}
		}
	}
	return applyOneFn(c, m, root, args.Start)
}
