package inventory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
)

// The models mirror the pydantic models (strict, extra='forbid'): no
// coercion, unknown keys rejected, floats such as 1.0 rejected for integers.
// Field tags drive the decoder:
//
//	inv:"nullable"  null or missing is accepted and gives the zero value
//	inv:"default"   missing is accepted, null is rejected
//	(none)          required, null rejected
//	enum:"a,b"      string must be one of the values
//
// A *string is "str | None"; Type and CaptureMethod use "" for None.
// json.Marshal(model) omits the defaults Python omits (to_snapshot_dict).

// InventoryAncestorModel ports InventoryAncestorModel.
type InventoryAncestorModel struct {
	Path string `json:"path"`
	UID  int64  `json:"uid"`
	GID  int64  `json:"gid"`
	Mode int64  `json:"mode"`
}

// InventoryPathModel ports InventoryPathModel.
type InventoryPathModel struct {
	ID            string                   `json:"id"`
	Path          string                   `json:"path"`
	Type          string                   `json:"type,omitempty" inv:"nullable" enum:"file,directory,symlink"`
	Present       bool                     `json:"present"`
	Ancestors     []InventoryAncestorModel `json:"ancestors,omitempty" inv:"default"`
	CaptureMethod string                   `json:"capture_method,omitempty" inv:"nullable" enum:"btrfs-snapshot,quiesced-copy,best-effort"`
	Writers       []string                 `json:"writers,omitempty" inv:"default"`
}

// InventoryVolumeModel ports InventoryVolumeModel.
type InventoryVolumeModel struct {
	ID            string   `json:"id"`
	Name          *string  `json:"name,omitempty" inv:"nullable"`
	ComposeVolume *string  `json:"compose_volume,omitempty" inv:"nullable"`
	ActualName    string   `json:"actual_name"`
	Present       bool     `json:"present"`
	CaptureMethod string   `json:"capture_method,omitempty" inv:"nullable" enum:"btrfs-snapshot,quiesced-copy,best-effort"`
	Writers       []string `json:"writers,omitempty" inv:"default"`
}

// ComposeVolumeIdentityModel ports ComposeVolumeIdentityModel.
type ComposeVolumeIdentityModel struct {
	ID          string  `json:"id"`
	LogicalName *string `json:"logical_name,omitempty" inv:"nullable"`
	ActualName  string  `json:"actual_name"`
}

// ComposeIdentityModel ports ComposeIdentityModel.
type ComposeIdentityModel struct {
	ProjectName  string                       `json:"project_name"`
	ComposeFiles []string                     `json:"compose_files"`
	Services     []string                     `json:"services"`
	Volumes      []ComposeVolumeIdentityModel `json:"volumes"`
}

// OptionalActionFailureModel ports OptionalActionFailureModel.
type OptionalActionFailureModel struct {
	Phase  string `json:"phase" enum:"before,after,finally,on_success,on_failure"`
	Name   string `json:"name"`
	Result string `json:"result" enum:"failed,timeout"`
}

// ConsistencyMetadataModel ports ConsistencyMetadataModel.
type ConsistencyMetadataModel struct {
	Mode                   string                       `json:"mode" enum:"stop,hooks,external,live,snapshot,files"`
	Guarantee              string                       `json:"guarantee" enum:"btrfs-snapshot,quiesced-copy,best-effort"`
	OptionalActionFailures []OptionalActionFailureModel `json:"optional_action_failures"`
	Writers                []string                     `json:"writers"`
}

// RestoreInventoryModel ports RestoreInventoryModel. Compose and Consistency
// are nil where Python has None. ServiceRelativeDirectorySet ports
// 'service_relative_directory' in model_fields_set (an explicit null counts).
type RestoreInventoryModel struct {
	Version                  int64                     `json:"version"`
	Service                  string                    `json:"service"`
	ServiceDirectory         *string                   `json:"service_directory,omitempty" inv:"nullable"`
	ServiceRelativeDirectory *string                   `json:"service_relative_directory,omitempty" inv:"nullable"`
	Paths                    []InventoryPathModel      `json:"paths"`
	Volumes                  []InventoryVolumeModel    `json:"volumes"`
	Compose                  *ComposeIdentityModel     `json:"compose,omitempty" inv:"nullable"`
	Consistency              *ConsistencyMetadataModel `json:"consistency,omitempty" inv:"nullable"`

	ServiceRelativeDirectorySet bool `json:"-"`
}

// ModelDump ports model_dump() on an ancestor.
func (a InventoryAncestorModel) ModelDump() map[string]any {
	return map[string]any{"path": a.Path, "uid": a.UID, "gid": a.GID, "mode": a.Mode}
}

// ModelDump ports model_dump(mode='json') on the Compose identity: every
// field present, None as nil.
func (c ComposeIdentityModel) ModelDump() map[string]any {
	toAny := func(values []string) []any {
		out := make([]any, len(values))
		for i, value := range values {
			out[i] = value
		}
		return out
	}
	volumes := make([]any, len(c.Volumes))
	for i, item := range c.Volumes {
		var logical any
		if item.LogicalName != nil {
			logical = *item.LogicalName
		}
		volumes[i] = map[string]any{"id": item.ID, "logical_name": logical, "actual_name": item.ActualName}
	}
	return map[string]any{
		"project_name":  c.ProjectName,
		"compose_files": toAny(c.ComposeFiles),
		"services":      toAny(c.Services),
		"volumes":       volumes,
	}
}

// PathsByID ports paths_by_id. The pointers address the model's own slice.
func (m *RestoreInventoryModel) PathsByID() map[string]*InventoryPathModel {
	out := make(map[string]*InventoryPathModel, len(m.Paths))
	for i := range m.Paths {
		out[m.Paths[i].ID] = &m.Paths[i]
	}
	return out
}

// VolumesByID ports volumes_by_id.
func (m *RestoreInventoryModel) VolumesByID() map[string]*InventoryVolumeModel {
	out := make(map[string]*InventoryVolumeModel, len(m.Volumes))
	for i := range m.Volumes {
		out[m.Volumes[i].ID] = &m.Volumes[i]
	}
	return out
}

// ComposeVolumesByID ports compose_volumes_by_id.
func (m *RestoreInventoryModel) ComposeVolumesByID() map[string]*ComposeVolumeIdentityModel {
	out := map[string]*ComposeVolumeIdentityModel{}
	if m.Compose != nil {
		for i := range m.Compose.Volumes {
			out[m.Compose.Volumes[i].ID] = &m.Compose.Volumes[i]
		}
	}
	return out
}

// Parse ports model_validate_json: it decodes and validates an inventory
// document. The error (a ValueError) names the first offending field. Unlike
// Python, integers beyond int64 are rejected.
func Parse(payload []byte) (*RestoreInventoryModel, error) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, errs.Value("invalid JSON: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errs.Value("invalid JSON: trailing data")
	}
	model := &RestoreInventoryModel{}
	if err := fill(reflect.ValueOf(model).Elem(), raw, ""); err != nil {
		return nil, errs.Value("%v", err)
	}
	if obj, ok := raw.(map[string]any); ok {
		_, model.ServiceRelativeDirectorySet = obj["service_relative_directory"]
	}
	if err := model.validate(); err != nil {
		return nil, errs.Value("%v", err)
	}
	return model, nil
}

// FromSnapshotData ports from_snapshot_data for callers that hold Go data
// (staging): the value is marshalled and parsed. A model passes through.
func FromSnapshotData(data any) (*RestoreInventoryModel, error) {
	if model, ok := data.(*RestoreInventoryModel); ok {
		return model, nil
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, errs.Value("%v", err)
	}
	return Parse(payload)
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

// fill copies the decoded JSON value into v with strict types.
func fill(v reflect.Value, raw any, path string) error {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return fill(v.Elem(), raw, path)
	case reflect.Struct:
		obj, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", orRoot(path))
		}
		known := map[string]bool{}
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			known[name] = true
			value, present := obj[name]
			mode := f.Tag.Get("inv")
			switch {
			case !present && mode == "":
				return fmt.Errorf("%s is required", join(path, name))
			case !present, value == nil && mode == "nullable":
				continue
			case value == nil:
				return fmt.Errorf("%s must not be null", join(path, name))
			}
			if err := fill(v.Field(i), value, join(path, name)); err != nil {
				return err
			}
			if enum := f.Tag.Get("enum"); enum != "" && !slices.Contains(strings.Split(enum, ","), v.Field(i).String()) {
				return fmt.Errorf("%s must be one of %s", join(path, name), enum)
			}
		}
		keys := make([]string, 0, len(obj))
		for key := range obj {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if !known[key] {
				return fmt.Errorf("unknown field %s", join(path, key))
			}
		}
	case reflect.String:
		s, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", path)
		}
		v.SetString(s)
	case reflect.Bool:
		b, ok := raw.(bool)
		if !ok {
			return fmt.Errorf("%s must be a boolean", path)
		}
		v.SetBool(b)
	case reflect.Int64:
		n, ok := raw.(json.Number)
		if !ok || strings.ContainsAny(string(n), ".eE") {
			return fmt.Errorf("%s must be an integer", path)
		}
		value, err := strconv.ParseInt(string(n), 10, 64)
		if err != nil {
			return fmt.Errorf("%s is out of range", path)
		}
		v.SetInt(value)
	case reflect.Slice:
		items, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("%s must be an array", path)
		}
		v.Set(reflect.MakeSlice(v.Type(), len(items), len(items)))
		for i, item := range items {
			if err := fill(v.Index(i), item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func orRoot(path string) string {
	if path == "" {
		return "inventory"
	}
	return path
}

func uniqueNonEmpty(values []string, label string) error {
	seen := map[string]bool{}
	for _, value := range values {
		if value == "" || seen[value] {
			return fmt.Errorf("%s must contain unique non-empty strings", label)
		}
		seen[value] = true
	}
	return nil
}

func ids[T any](items []T, id func(T) string) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = id(item)
	}
	return out
}

// pathParts ports PurePosixPath(path).parts (empty and "." dropped).
func pathParts(path string) []string {
	var parts []string
	for _, part := range strings.Split(path, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return parts
}

func posix(parts []string) string {
	if len(parts) == 0 {
		return "."
	}
	return strings.Join(parts, "/")
}

// validate runs the field and model validators of the Python models.
func (m *RestoreInventoryModel) validate() error {
	if m.Version != 1 {
		return fmt.Errorf("version must be 1")
	}
	for i := range m.Paths {
		if err := m.Paths[i].validate(fmt.Sprintf("paths[%d]", i)); err != nil {
			return err
		}
	}
	for i, volume := range m.Volumes {
		if err := uniqueNonEmpty(volume.Writers, "volume writers"); err != nil {
			return fmt.Errorf("volumes[%d]: %w", i, err)
		}
	}
	if c := m.Compose; c != nil {
		if err := uniqueNonEmpty(c.Services, "Compose services"); err != nil {
			return err
		}
		if !sort.StringsAreSorted(c.Services) {
			return fmt.Errorf("Compose services must be sorted")
		}
		if err := uniqueNonEmpty(ids(c.Volumes, func(v ComposeVolumeIdentityModel) string { return v.ID }), "Compose volume IDs"); err != nil {
			return err
		}
	}
	if c := m.Consistency; c != nil {
		for i, failure := range c.OptionalActionFailures {
			if failure.Name == "" {
				return fmt.Errorf("consistency.optional_action_failures[%d]: action failure name must not be empty", i)
			}
		}
		if err := uniqueNonEmpty(c.Writers, "consistency writers"); err != nil {
			return err
		}
		if !sort.StringsAreSorted(c.Writers) {
			return fmt.Errorf("consistency writers must be sorted")
		}
	}
	if err := uniqueNonEmpty(ids(m.Paths, func(p InventoryPathModel) string { return p.ID }), "path source IDs"); err != nil {
		return err
	}
	return uniqueNonEmpty(ids(m.Volumes, func(v InventoryVolumeModel) string { return v.ID }), "volume source IDs")
}

func (p *InventoryPathModel) validate(where string) error {
	var previous string
	for i, ancestor := range p.Ancestors {
		parts := pathParts(ancestor.Path)
		valid := ancestor.Path != "" && !strings.HasPrefix(ancestor.Path, "/") &&
			len(parts) > 0 && !slices.Contains(parts, "..") && ancestor.UID >= 0 && ancestor.GID >= 0
		if !valid {
			return fmt.Errorf("%s.ancestors[%d]: ancestor path and ownership must be valid", where, i)
		}
		if ancestor.Mode < 0 || ancestor.Mode > 0o7777 {
			return fmt.Errorf("%s.ancestors[%d]: ancestor mode must be between 0 and 07777", where, i)
		}
	}
	if err := uniqueNonEmpty(p.Writers, "path writers"); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if p.Present != (p.Type != "") {
		return fmt.Errorf("%s: present path entries require a type and absent entries forbid it", where)
	}
	for i, ancestor := range p.Ancestors {
		parts := pathParts(ancestor.Path)
		if i > 0 && posix(parts[:len(parts)-1]) != previous {
			return fmt.Errorf("%s: ancestor entries must form one ordered chain", where)
		}
		previous = posix(parts)
	}
	return nil
}
