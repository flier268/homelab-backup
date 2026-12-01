package inventory

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
)

// The model structs are the pydantic models. They are immutable by
// convention (Python: frozen=True); the validators build them and nothing in
// this package mutates them afterwards.
//
// The json tags reproduce to_snapshot_dict() (model_dump(mode='json',
// exclude_none=True, exclude_defaults=True)): fields in declaration order,
// None and default values (empty tuples, None) omitted. Fields that are
// "str | None" in Python are pointers (nil is None; a pointer to "" is a
// real empty string); the Literal-or-None fields (Type, CaptureMethod) use
// the empty string for None, which no Literal allows.
//
// Slices are never nil in a validated model, so json.Marshal writes "[]" for
// the tuples that have no default.

// InventoryAncestorModel ports InventoryAncestorModel.
type InventoryAncestorModel struct {
	Path string `json:"path"`
	UID  int64  `json:"uid"`
	GID  int64  `json:"gid"`
	Mode int64  `json:"mode"`
}

// ModelDump ports model_dump() on an ancestor (restore_apply.py).
func (a InventoryAncestorModel) ModelDump() map[string]any {
	return map[string]any{"path": a.Path, "uid": a.UID, "gid": a.GID, "mode": a.Mode}
}

// InventoryPathModel ports InventoryPathModel. Type and CaptureMethod are ""
// where Python has None.
type InventoryPathModel struct {
	ID            string                   `json:"id"`
	Path          string                   `json:"path"`
	Type          string                   `json:"type,omitempty"`
	Present       bool                     `json:"present"`
	Ancestors     []InventoryAncestorModel `json:"ancestors,omitempty"`
	CaptureMethod string                   `json:"capture_method,omitempty"`
	Writers       []string                 `json:"writers,omitempty"`
}

// InventoryVolumeModel ports InventoryVolumeModel. CaptureMethod is "" where
// Python has None.
type InventoryVolumeModel struct {
	ID            string   `json:"id"`
	Name          *string  `json:"name,omitempty"`
	ComposeVolume *string  `json:"compose_volume,omitempty"`
	ActualName    string   `json:"actual_name"`
	Present       bool     `json:"present"`
	CaptureMethod string   `json:"capture_method,omitempty"`
	Writers       []string `json:"writers,omitempty"`
}

// ComposeVolumeIdentityModel ports ComposeVolumeIdentityModel.
type ComposeVolumeIdentityModel struct {
	ID          string  `json:"id"`
	LogicalName *string `json:"logical_name,omitempty"`
	ActualName  string  `json:"actual_name"`
}

// ComposeIdentityModel ports ComposeIdentityModel.
type ComposeIdentityModel struct {
	ProjectName  string                       `json:"project_name"`
	ComposeFiles []string                     `json:"compose_files"`
	Services     []string                     `json:"services"`
	Volumes      []ComposeVolumeIdentityModel `json:"volumes"`
}

// ModelDump ports model_dump(mode='json') on the Compose identity
// (restore_plan.compose_authorization_projection): every field is present,
// None as nil, tuples as []any, nested models as map[string]any.
func (c ComposeIdentityModel) ModelDump() map[string]any {
	volumes := make([]any, len(c.Volumes))
	for i, item := range c.Volumes {
		var logical any
		if item.LogicalName != nil {
			logical = *item.LogicalName
		}
		volumes[i] = map[string]any{
			"id": item.ID, "logical_name": logical, "actual_name": item.ActualName,
		}
	}
	return map[string]any{
		"project_name":  c.ProjectName,
		"compose_files": stringsToAny(c.ComposeFiles),
		"services":      stringsToAny(c.Services),
		"volumes":       volumes,
	}
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

// OptionalActionFailureModel ports OptionalActionFailureModel.
type OptionalActionFailureModel struct {
	Phase  string `json:"phase"`
	Name   string `json:"name"`
	Result string `json:"result"`
}

// ConsistencyMetadataModel ports ConsistencyMetadataModel.
type ConsistencyMetadataModel struct {
	Mode                   string                       `json:"mode"`
	Guarantee              string                       `json:"guarantee"`
	OptionalActionFailures []OptionalActionFailureModel `json:"optional_action_failures"`
	Writers                []string                     `json:"writers"`
}

// RestoreInventoryModel ports RestoreInventoryModel. Compose and Consistency
// are nil where Python has None.
//
// ServiceRelativeDirectorySet ports 'service_relative_directory' in
// model_fields_set: true when the key was present in the input, even as null.
type RestoreInventoryModel struct {
	Version                  int                       `json:"version"`
	Service                  string                    `json:"service"`
	ServiceDirectory         *string                   `json:"service_directory,omitempty"`
	ServiceRelativeDirectory *string                   `json:"service_relative_directory,omitempty"`
	Paths                    []InventoryPathModel      `json:"paths"`
	Volumes                  []InventoryVolumeModel    `json:"volumes"`
	Compose                  *ComposeIdentityModel     `json:"compose,omitempty"`
	Consistency              *ConsistencyMetadataModel `json:"consistency,omitempty"`

	ServiceRelativeDirectorySet bool `json:"-"`
}

// PathsByID ports the paths_by_id property. The pointers address the model's
// own slice elements.
func (m *RestoreInventoryModel) PathsByID() map[string]*InventoryPathModel {
	out := make(map[string]*InventoryPathModel, len(m.Paths))
	for i := range m.Paths {
		out[m.Paths[i].ID] = &m.Paths[i]
	}
	return out
}

// VolumesByID ports the volumes_by_id property.
func (m *RestoreInventoryModel) VolumesByID() map[string]*InventoryVolumeModel {
	out := make(map[string]*InventoryVolumeModel, len(m.Volumes))
	for i := range m.Volumes {
		out[m.Volumes[i].ID] = &m.Volumes[i]
	}
	return out
}

// ComposeVolumesByID ports the compose_volumes_by_id property.
func (m *RestoreInventoryModel) ComposeVolumesByID() map[string]*ComposeVolumeIdentityModel {
	if m.Compose == nil {
		return map[string]*ComposeVolumeIdentityModel{}
	}
	out := make(map[string]*ComposeVolumeIdentityModel, len(m.Compose.Volumes))
	for i := range m.Compose.Volumes {
		out[m.Compose.Volumes[i].ID] = &m.Compose.Volumes[i]
	}
	return out
}

// FromSnapshotData ports from_snapshot_data: a *RestoreInventoryModel is
// returned as is; anything else is validated as the JSON that json.dumps(data)
// would produce. data is a decoded JSON tree (map[string]any, []any, string,
// bool, nil, ints, floats or json.Number). Go maps carry no order, so with
// several problems in one object the reported first error may differ from
// Python's; ValidateJSON keeps key order.
func FromSnapshotData(data any) (*RestoreInventoryModel, error) {
	if model, ok := data.(*RestoreInventoryModel); ok {
		return model, nil
	}
	tree, err := normalize(data)
	if err != nil {
		return nil, err
	}
	return validateTree(tree)
}

// ValidateJSON ports RestoreInventoryModel.model_validate_json(payload).
func ValidateJSON(payload []byte) (*RestoreInventoryModel, error) {
	tree, err := decodeJSON(payload)
	if err != nil {
		return nil, err
	}
	return validateTree(tree)
}

// SnapshotJSON returns the bytes atomic_write_json(path,
// model.to_snapshot_dict()) writes: json.dumps(..., ensure_ascii=False,
// indent=2) plus a newline.
func (m *RestoreInventoryModel) SnapshotJSON() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return nil, errs.New(errs.TypeError, err.Error())
	}
	return unescapeLineSeparators(buf.Bytes()), nil
}

// unescapeLineSeparators undoes the one escape Go adds that Python's
// ensure_ascii=False does not: U+2028 and U+2029 are written raw.
func unescapeLineSeparators(data []byte) []byte {
	if !bytes.Contains(data, []byte(`\u202`)) {
		return data
	}
	var out bytes.Buffer
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' || i+1 >= len(data) {
			out.WriteByte(data[i])
			continue
		}
		if rest := data[i+1:]; len(rest) >= 5 && rest[0] == 'u' {
			switch string(rest[1:5]) {
			case "2028":
				out.WriteString(" ")
				i += 5
				continue
			case "2029":
				out.WriteString(" ")
				i += 5
				continue
			}
		}
		out.WriteByte(data[i])
		out.WriteByte(data[i+1])
		i++
	}
	return out.Bytes()
}

// ErrorDetail is one entry of pydantic's ValidationError.errors(). Loc holds
// strings and ints; Type is pydantic's error type ("missing",
// "extra_forbidden", "string_type", "literal_error", "value_error", ...).
type ErrorDetail struct {
	Loc  []any
	Type string
	Msg  string
}

// ValidationErrorKind is pydantic_core.ValidationError, a ValueError.
var ValidationErrorKind = errs.NewKind("ValidationError", errs.ValueError)

// ValidationError ports pydantic.ValidationError for these models. Details is
// errors() in pydantic's order, so Details[0] is what
// restore_inventory._model_error looks at.
type ValidationError struct {
	Details []ErrorDetail
}

// Kind makes errs.KindOf report ValidationError.
func (e *ValidationError) Kind() *errs.Kind { return ValidationErrorKind }

// Error approximates str(ValidationError) without the input_value part.
// Only its first line is stable; pydantic's text is outcome-only in the
// parity fixtures.
func (e *ValidationError) Error() string {
	var b strings.Builder
	count := len(e.Details)
	noun := "errors"
	if count == 1 {
		noun = "error"
	}
	b.WriteString(strconv.Itoa(count) + " validation " + noun + " for RestoreInventoryModel")
	for _, detail := range e.Details {
		b.WriteString("\n" + LocString(detail.Loc) + "\n  " + detail.Msg + " [type=" + detail.Type + "]")
	}
	return b.String()
}

// LocString renders a location the way pydantic prints it: dotted.
func LocString(loc []any) string {
	parts := make([]string, len(loc))
	for i, item := range loc {
		switch x := item.(type) {
		case int:
			parts[i] = strconv.Itoa(x)
		case string:
			parts[i] = x
		}
	}
	return strings.Join(parts, ".")
}
