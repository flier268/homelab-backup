package btrfs

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

const (
	// SnapshotDirectory is the workspace name below the anchor.
	SnapshotDirectory = ".homelab-backup-snapshots"
	stateVersion      = 1

	phaseCreating = "creating"
	phaseReady    = "ready"
	phaseDeleting = "deleting"
)

var (
	uuidRE        = regexp.MustCompile(`^[0-9a-fA-F-]{16,}$`)
	sourceIDRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	operationIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	stateFileRE   = regexp.MustCompile(`^\.([A-Za-z0-9][A-Za-z0-9_.-]*)\.btrfs-snapshots\.json$`)

	journalFields = []string{"version", "service", "operation_id", "snapshots"}
	entryFields   = []string{
		"phase", "source_id", "source_path", "source_subvolume_id",
		"source_uuid", "filesystem_uuid", "workspace_anchor", "workspace_path",
		"snapshot_path", "snapshot_subvolume_id", "snapshot_uuid",
	}
	entryStrings = []string{
		"source_id", "source_path", "source_uuid", "filesystem_uuid",
		"workspace_anchor", "workspace_path", "snapshot_path",
	}
)

// journal is the on-disk document .<service>.btrfs-snapshots.json.
type journal struct {
	Version     int     `json:"version"`
	Service     string  `json:"service"`
	OperationID string  `json:"operation_id"`
	Snapshots   []entry `json:"snapshots"`
}

// entry is one snapshot. The snapshot identity is null while "creating".
type entry struct {
	Phase               string  `json:"phase"`
	SourceID            string  `json:"source_id"`
	SourcePath          string  `json:"source_path"`
	SourceSubvolumeID   int64   `json:"source_subvolume_id"`
	SourceUUID          string  `json:"source_uuid"`
	FilesystemUUID      string  `json:"filesystem_uuid"`
	WorkspaceAnchor     string  `json:"workspace_anchor"`
	WorkspacePath       string  `json:"workspace_path"`
	SnapshotPath        string  `json:"snapshot_path"`
	SnapshotSubvolumeID *int64  `json:"snapshot_subvolume_id"`
	SnapshotUUID        *string `json:"snapshot_uuid"`
}

func stateRoot(c types.GlobalConfig) string {
	root, _ := c["state_root"].(string)
	return root
}

// statePath returns the journal path of service.
func statePath(c types.GlobalConfig, service string) (string, error) {
	root, err := security.LexicalAbsolute(stateRoot(c))
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(root, "/") + "/." + service + ".btrfs-snapshots.json"
	inside, err := security.PathContains(root, path)
	if err != nil {
		return "", err
	}
	if !inside {
		return "", errs.Value("Btrfs snapshot state escapes state_root: %s", path)
	}
	return path, nil
}

// loadState reads and validates the journal: nil when there is no journal.
func loadState(c types.GlobalConfig, service string) (*journal, error) {
	path, err := statePath(c, service)
	if err != nil {
		return nil, err
	}
	text, err := security.ReadControlText(path, security.ControlFileOptions{})
	var data any
	if err == nil {
		err = security.ReadJSON([]byte(text), &data)
	}
	if errs.Is(err, errs.FileNotFoundError) {
		return nil, nil
	}
	if err != nil {
		if errs.Is(err, errs.OSError) || errs.Is(err, errs.ValueError) {
			return nil, errs.Errorf(errs.RuntimeError, "cannot load Btrfs snapshot state %s: %w", path, err)
		}
		return nil, err
	}
	state, ok := parseJournal(data, service)
	if !ok {
		return nil, errs.Runtime("invalid Btrfs snapshot state: %s", path)
	}
	return state, nil
}

// parseJournal validates the decoded document,
// after renaming the legacy "trusted_root" key to "workspace_anchor".
func parseJournal(data any, service string) (*journal, bool) {
	doc, ok := data.(map[string]any)
	if !ok {
		return nil, false
	}
	raw, isList := doc["snapshots"].([]any)
	if isList {
		for _, item := range raw {
			if e, ok := item.(map[string]any); ok {
				_, hasAnchor := e["workspace_anchor"]
				legacy, hasLegacy := e["trusted_root"]
				if !hasAnchor && hasLegacy {
					e["workspace_anchor"] = legacy
					delete(e, "trusted_root")
				}
			}
		}
	}
	operationID, _ := doc["operation_id"].(string)
	name, _ := doc["service"].(string)
	if !isList || !exactKeys(doc, journalFields) || !equalsOne(doc["version"]) ||
		name != service || !operationIDRE.MatchString(operationID) {
		return nil, false
	}
	state := &journal{Version: stateVersion, Service: service, OperationID: operationID, Snapshots: []entry{}}
	for _, item := range raw {
		e, ok := parseEntry(item)
		if !ok {
			return nil, false
		}
		state.Snapshots = append(state.Snapshots, e)
	}
	for _, e := range state.Snapshots {
		if pathName(e.SnapshotPath) != snapshotName(service, operationID, e.SourceID) {
			return nil, false
		}
	}
	return state, true
}

// parseEntry validates one journal entry.
func parseEntry(item any) (entry, bool) {
	m, ok := item.(map[string]any)
	if !ok || !exactKeys(m, entryFields) {
		return entry{}, false
	}
	text := map[string]string{}
	for _, field := range entryStrings {
		s, ok := m[field].(string)
		if !ok || s == "" {
			return entry{}, false
		}
		text[field] = s
	}
	phase, _ := m["phase"].(string)
	sourceID, ok := jsonInteger(m["source_subvolume_id"])
	if (phase != phaseCreating && phase != phaseReady && phase != phaseDeleting) ||
		!sourceIDRE.MatchString(text["source_id"]) ||
		!uuidRE.MatchString(text["source_uuid"]) ||
		!uuidRE.MatchString(text["filesystem_uuid"]) ||
		!ok || sourceID <= 0 {
		return entry{}, false
	}
	e := entry{
		Phase:             phase,
		SourceID:          text["source_id"],
		SourcePath:        text["source_path"],
		SourceSubvolumeID: sourceID,
		SourceUUID:        text["source_uuid"],
		FilesystemUUID:    text["filesystem_uuid"],
		WorkspaceAnchor:   text["workspace_anchor"],
		WorkspacePath:     text["workspace_path"],
		SnapshotPath:      text["snapshot_path"],
	}
	if phase == phaseCreating {
		return e, m["snapshot_subvolume_id"] == nil && m["snapshot_uuid"] == nil
	}
	snapshotID, ok := jsonInteger(m["snapshot_subvolume_id"])
	snapshotUUID, isString := m["snapshot_uuid"].(string)
	if !ok || snapshotID <= 0 || !isString || !uuidRE.MatchString(snapshotUUID) {
		return entry{}, false
	}
	e.SnapshotSubvolumeID, e.SnapshotUUID = &snapshotID, &snapshotUUID
	return e, true
}

func exactKeys(m map[string]any, keys []string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, ok := m[key]; !ok {
			return false
		}
	}
	return true
}

// jsonInteger returns the integer value of a ReadJSON value: an integer
// literal, or a boolean as journals written by earlier releases may hold
// one (true and false count as 1 and 0). Integers beyond int64 are refused.
func jsonInteger(value any) (int64, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case json.Number:
		if strings.ContainsAny(string(v), ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(string(v), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// equalsOne reports whether value is true, 1 or 1.0, the spellings of the
// journal version that earlier releases accepted.
func equalsOne(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case json.Number:
		f, err := strconv.ParseFloat(string(v), 64)
		return err == nil && f == 1
	}
	return false
}

// pathName returns the last component of p other than "." and empty ones.
func pathName(p string) string {
	parts := strings.Split(p, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" && parts[i] != "." {
			return parts[i]
		}
	}
	return ""
}

func snapshotName(service, operationID, sourceID string) string {
	return service + "-" + operationID + "-" + sourceID
}

// saveState writes the journal.
func saveState(c types.GlobalConfig, state *journal) error {
	if _, err := security.EnsureControlDirectory(stateRoot(c)); err != nil {
		return err
	}
	path, err := statePath(c, state.Service)
	if err != nil {
		return err
	}
	return security.AtomicWriteJSON(path, state)
}

// clearState removes the journal of service.
func clearState(c types.GlobalConfig, service string) error {
	path, err := statePath(c, service)
	if err != nil {
		return err
	}
	if exists, err := lexists(path); err != nil || !exists {
		return err
	}
	return security.ClearControlLeaf(path)
}

// lexists reports whether path exists, counting a dangling symlink: false
// for a missing entry or a non-directory parent, an error for anything else.
func lexists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) || errs.Is(err, errs.NotADirectoryError) {
		return false, nil
	}
	return err == nil, errs.FromOS(err)
}

// SnapshotStateServices returns the services that
// have a journal under state_root, sorted.
func SnapshotStateServices(c types.GlobalConfig) ([]string, error) {
	root, err := security.LexicalAbsolute(stateRoot(c))
	if err != nil {
		return nil, err
	}
	services := []string{}
	if exists, err := lexists(root); err != nil || !exists {
		return services, err
	}
	if _, err := security.ValidateControlDirectory(root, false); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, errs.FromOS(err)
	}
	for _, item := range entries {
		if match := stateFileRE.FindStringSubmatch(item.Name()); match != nil {
			services = append(services, match[1])
		}
	}
	slices.Sort(services) // by service name, not by file name
	return services, nil
}
