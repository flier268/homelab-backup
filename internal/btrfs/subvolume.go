package btrfs

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
)

var notSubvolumeRE = regexp.MustCompile(`(?i)\bnot (?:a )?(?:btrfs )?subvolume\b`)

// subvolume is what "btrfs subvolume show" reports. ParentUUID "" is None.
type subvolume struct {
	ID         int64
	UUID       string
	ParentUUID string
	ReadOnly   bool
}

// filesystemUUID ports filesystem_uuid.
func filesystemUUID(path string) (string, error) {
	result, err := run([]string{"findmnt", "--noheadings", "--output", "UUID", "--target", path},
		runner.Options{Capture: true})
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(result.Stdout)
	if !uuidRE.MatchString(value) {
		return "", errs.Runtime("cannot determine Btrfs filesystem UUID for %s", path)
	}
	return strings.ToLower(value), nil
}

func normaliseUUID(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "-" {
		return ""
	}
	return value
}

// splitLines is str.splitlines() without the empty lines.
func splitLines(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		switch r {
		case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', ' ', ' ':
			return true
		}
		return false
	})
}

// parseSubvolumeShow ports _parse_subvolume_show.
func parseSubvolumeShow(path, output string) (subvolume, error) {
	values := map[string]string{}
	for _, line := range splitLines(output) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			values[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
		}
	}
	idText, hasID := values["subvolume id"]
	uuidText, hasUUID := values["uuid"]
	id, err := strconv.ParseInt(idText, 10, 64)
	if !hasID || !hasUUID || err != nil {
		return subvolume{}, errs.Runtime("cannot parse Btrfs subvolume identity for %s", path)
	}
	details := subvolume{
		ID:         id,
		UUID:       normaliseUUID(uuidText),
		ParentUUID: normaliseUUID(values["parent uuid"]),
		ReadOnly:   slices.Contains(strings.Fields(strings.ToLower(values["flags"])), "readonly"),
	}
	if id <= 0 || !uuidRE.MatchString(details.UUID) ||
		(details.ParentUUID != "" && !uuidRE.MatchString(details.ParentUUID)) {
		return subvolume{}, errs.Runtime("invalid Btrfs subvolume identity for %s", path)
	}
	return details, nil
}

func commandDiagnostic(result runner.Result) string {
	var parts []string
	for _, value := range []string{result.Stderr, result.Stdout} {
		if value = strings.TrimSpace(value); value != "" {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, "\n")
}

// detailsOptions are subvolume_details' keyword arguments.
type detailsOptions struct {
	allowPlain bool
	// filesystemType "" looks the type up with containing_mount.
	filesystemType string
	passFDs        []int
	// opened is opened_metadata: the fstat of an already opened path,
	// which is then used as is (not made absolute, not lstat'ed).
	opened *unix.Stat_t
}

// subvolumeDetails ports subvolume_details. It returns nil, nil for a
// plain directory or a missing path when allowPlain is set.
func subvolumeDetails(target string, opts detailsOptions) (*subvolume, error) {
	display := target
	var mode uint32
	if opts.opened == nil {
		abs, err := security.LexicalAbsolute(target)
		if err != nil {
			return nil, err
		}
		target = abs
		st, err := lstat(target)
		if err != nil {
			if opts.allowPlain && errs.Is(err, errs.FileNotFoundError) {
				return nil, nil
			}
			return nil, err
		}
		mode = st.Mode
	} else {
		mode = opts.opened.Mode
	}
	fsType := opts.filesystemType
	if mode&unix.S_IFMT == unix.S_IFDIR && fsType == "" {
		mount, err := containingMount(target)
		if err != nil {
			return nil, err
		}
		fsType = mount.FilesystemType
	}
	if mode&unix.S_IFMT != unix.S_IFDIR || fsType != "btrfs" {
		if opts.allowPlain {
			return nil, nil
		}
		return nil, errs.Runtime("path is not a Btrfs subvolume: %s", display)
	}
	result, err := run([]string{"btrfs", "subvolume", "show", target},
		runner.Options{Capture: true, NoCheck: true, PassFDs: opts.passFDs})
	if err != nil {
		return nil, err
	}
	if result.ReturnCode != 0 {
		diagnostic := commandDiagnostic(result)
		if opts.allowPlain && notSubvolumeRE.MatchString(diagnostic) {
			return nil, nil
		}
		message := "cannot inspect Btrfs subvolume " + display
		if diagnostic != "" {
			message += ": " + diagnostic
		}
		return nil, errs.New(errs.RuntimeError, message)
	}
	details, err := parseSubvolumeShow(display, result.Stdout)
	if err != nil {
		return nil, err
	}
	return &details, nil
}

func lstat(name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Lstat(name, &st); err != nil {
		return st, errs.FromOS(&os.PathError{Op: "lstat", Path: name, Err: err})
	}
	return st, nil
}

// snapshotParent ports snapshot_parent: the workspace below an anchor.
func snapshotParent(anchor string) (string, error) {
	return security.LexicalAbsolute(path.Join(anchor, SnapshotDirectory))
}

// snapshotWorkspaceAnchor ports snapshot_workspace_anchor: the nearest
// parent of source (never "/") on the same Btrfs filesystem that passes
// the control-directory checks.
func snapshotWorkspaceAnchor(source string) (string, error) {
	source, err := security.LexicalAbsolute(source)
	if err != nil {
		return "", err
	}
	sourceUUID, err := filesystemUUID(source)
	if err != nil {
		return "", err
	}
	for candidate := filepath.Dir(source); candidate != "/"; candidate = filepath.Dir(candidate) {
		found, err := anchorCandidate(candidate, sourceUUID)
		if found {
			return candidate, nil
		}
		if err != nil && !errs.Is(err, errs.OSError) && !errs.Is(err, errs.ValueError) && !errs.Is(err, errs.RuntimeError) {
			return "", err
		}
	}
	return "", errs.Runtime("cannot place a protected Btrfs snapshot workspace outside %s; "+
		"mount the Btrfs top-level or a common parent subvolume at a root-protected path", source)
}

func anchorCandidate(candidate, sourceUUID string) (bool, error) {
	mount, err := containingMount(candidate)
	if err != nil || mount.FilesystemType != "btrfs" {
		return false, err
	}
	uuid, err := filesystemUUID(candidate)
	if err != nil || uuid != sourceUUID {
		return false, err
	}
	_, err = security.ValidateControlDirectory(candidate, false)
	return err == nil, err
}

// validateWorkspace ports _validate_workspace: create the workspace and
// require a root-owned (or, unprivileged, own) real directory of mode 0700.
func validateWorkspace(workspace string) (string, error) {
	workspace, err := security.EnsureControlDirectory(workspace)
	if err != nil {
		return "", err
	}
	if _, err := security.ValidateControlDirectory(workspace, false); err != nil {
		return "", err
	}
	st, err := lstat(workspace)
	if err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || !allowedOwner(st.Uid, st.Gid) || st.Mode&0o7777 != 0o700 {
		return "", errs.Value("Btrfs snapshot workspace must be root-only mode 0700: %s", workspace)
	}
	return workspace, nil
}
