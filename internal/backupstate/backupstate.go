package backupstate

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

// retiredFields are dropped on load; the next save rewrites the file
// without them.
var retiredFields = []string{"last_snapshot_fingerprint", "last_snapshot_context"}

var allowedFields = map[string]bool{
	"service": true, "first_seen_at": true, "last_result": true,
	"last_success_at": true, "last_attempt_at": true, "last_finished_at": true,
	"last_duration_seconds": true, "last_error": true, "last_retention_error": true,
}

// StatePath ports backup_state.state_path: <state_root>/<service>.json.
func StatePath(c types.GlobalConfig, service string) (string, error) {
	if !manifest.ValidServiceName(service) {
		return "", errs.Value("invalid service name for backup state: %s", errs.PyRepr(service))
	}
	root, _ := c["state_root"].(string)
	root, err := security.LexicalAbsolute(root)
	if err != nil {
		return "", err
	}
	// The service name has no separator and does not start with a dot, so
	// the result cannot leave root (Python re-checks with path_contains).
	return filepath.Join(root, service+".json"), nil
}

// LoadState ports backup_state.load_state. A missing file is an empty state.
// Numbers stay json.Number so that load, modify and save keeps them as
// written.
func LoadState(c types.GlobalConfig, service string) (types.BackupState, error) {
	path, err := StatePath(c, service)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return types.BackupState{}, nil
	}
	if err != nil {
		return nil, errs.Value("%s: could not open backup state: %v", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, errs.Value("%s: could not load backup state: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, errs.Value("%s: backup state must be a regular file", path)
	}
	raw, err := io.ReadAll(file)
	var data any
	if err == nil && !utf8.Valid(raw) {
		err = errors.New("not valid UTF-8")
	}
	if err == nil {
		err = security.ReadJSON(raw, &data)
	}
	if err != nil {
		return nil, errs.Value("%s: could not load backup state: %v", path, err)
	}
	if m, ok := data.(map[string]any); ok {
		for _, field := range retiredFields {
			delete(m, field)
		}
	}
	return ValidateState(data, service, path)
}

// SaveState ports backup_state.save_state.
func SaveState(c types.GlobalConfig, service string, state types.BackupState) error {
	path, err := StatePath(c, service)
	if err != nil {
		return err
	}
	if _, err := ValidateState(state, service, path); err != nil {
		return err
	}
	root, _ := c["state_root"].(string)
	if _, err := security.EnsureControlDirectory(root); err != nil {
		return err
	}
	return security.AtomicWriteJSON(path, state)
}

// number returns v as a float64 when v is a JSON or Go number (not a bool).
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, _ := strconv.ParseFloat(x.String(), 64) // out of range gives +-Inf
		return f, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// ValidateState ports backup_state.validate_state. data is a decoded JSON
// document (numbers as json.Number or Go numbers); it is returned as the
// state when valid.
func ValidateState(data any, service, source string) (types.BackupState, error) {
	var m map[string]any
	switch x := data.(type) {
	case map[string]any:
		m = x
	case types.BackupState:
		m = x
	default:
		return nil, errs.Value("%s: backup state must be a JSON mapping", source)
	}
	var unknown []string
	for k := range m {
		if !allowedFields[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		for i, k := range unknown {
			unknown[i] = errs.PyRepr(k)
		}
		return nil, errs.Value("%s: unsupported backup state fields: [%s]", source, strings.Join(unknown, ", "))
	}
	if v, ok := m["service"]; ok && v != service {
		return nil, errs.Value("%s: service does not match %s", source, errs.PyRepr(service))
	}
	if v, ok := m["last_result"]; ok && v != "running" && v != "success" && v != "failed" {
		return nil, errs.Value("%s: last_result is invalid", source)
	}
	for _, field := range []string{"first_seen_at", "last_success_at", "last_attempt_at", "last_finished_at"} {
		if v, ok := m[field]; ok {
			if _, valid := ParseISO(v); !valid {
				return nil, errs.Value("%s: %s must be a timezone-aware timestamp", source, field)
			}
		}
	}
	if v, ok := m["last_duration_seconds"]; ok {
		if f, isNum := number(v); !isNum || math.IsInf(f, 0) || math.IsNaN(f) || f < 0 {
			return nil, errs.Value("%s: last_duration_seconds must be non-negative", source)
		}
	}
	for _, field := range []string{"last_error", "last_retention_error"} {
		if v, ok := m[field]; ok && v != nil {
			if _, isStr := v.(string); !isStr {
				return nil, errs.Value("%s: %s must be a string or null", source, field)
			}
		}
	}
	return m, nil
}
