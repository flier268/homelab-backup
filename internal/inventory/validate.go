package inventory

import (
	"math"
	"slices"
	"sort"
	"strings"
)

// The validator mirrors pydantic-core for these models, in the order it
// reports problems:
//
//   - a model first reports every unknown key (extra='forbid'), in input
//     order, then validates its fields in declaration order;
//   - field validators run only when the field itself validated;
//   - a model's "after" validator runs only when nothing inside that model
//     (nested models included) failed, and its error is located at the model;
//   - validation continues after an error, so errors() can hold several
//     entries; restore_inventory._model_error reads only the first.
//
// Strict mode: no coercion at all. A JSON integer is an int, a float (even
// 1.0) is not; booleans are not ints and ints are not booleans; arrays are
// accepted for tuples.

type loc []any

func (l loc) with(item any) loc {
	out := make(loc, len(l)+1)
	copy(out, l)
	out[len(l)] = item
	return out
}

type validator struct {
	details []ErrorDetail
}

func (v *validator) add(l loc, typ, msg string) {
	v.details = append(v.details, ErrorDetail{Loc: append([]any{}, l...), Type: typ, Msg: msg})
}

func (v *validator) valueError(l loc, msg string) {
	v.add(l, "value_error", "Value error, "+msg)
}

func validateTree(tree any) (*RestoreInventoryModel, error) {
	v := &validator{}
	model, ok := v.restore(tree, loc{})
	if !ok || len(v.details) > 0 {
		return nil, &ValidationError{Details: v.details}
	}
	return model, nil
}

// object checks that value is a mapping and reports unknown keys.
func (v *validator) object(value any, l loc, fields ...string) (*object, bool) {
	obj, ok := value.(*object)
	if !ok {
		v.add(l, "model_type", "Input should be an object")
		return nil, false
	}
	for _, key := range obj.keys {
		if !slices.Contains(fields, key) {
			v.add(l.with(key), "extra_forbidden", "Extra inputs are not permitted")
		}
	}
	return obj, true
}

// field returns the raw value of a required field.
func (v *validator) field(obj *object, name string, l loc) (any, bool) {
	value, present := obj.vals[name]
	if !present {
		v.add(l.with(name), "missing", "Field required")
		return nil, false
	}
	return value, true
}

func (v *validator) stringValue(value any, l loc) (string, bool) {
	text, ok := value.(string)
	if !ok {
		v.add(l, "string_type", "Input should be a valid string")
	}
	return text, ok
}

func (v *validator) str(obj *object, name string, l loc) (string, bool) {
	value, ok := v.field(obj, name, l)
	if !ok {
		return "", false
	}
	return v.stringValue(value, l.with(name))
}

// optStr is "str | None = None".
func (v *validator) optStr(obj *object, name string, l loc) (*string, bool) {
	value, present := obj.vals[name]
	if !present || value == nil {
		return nil, true
	}
	text, ok := v.stringValue(value, l.with(name))
	if !ok {
		return nil, false
	}
	return &text, true
}

func (v *validator) boolean(obj *object, name string, l loc) (bool, bool) {
	value, ok := v.field(obj, name, l)
	if !ok {
		return false, false
	}
	flag, isBool := value.(bool)
	if !isBool {
		v.add(l.with(name), "bool_type", "Input should be a valid boolean")
	}
	return flag, isBool
}

// integer validates a strict int. Integers beyond int64 are clamped
// (negative ones to MinInt64, positive ones to MaxInt64) and reported through
// big; Python accepts them, see the callers.
func (v *validator) integer(obj *object, name string, l loc) (value int64, big, ok bool) {
	raw, present := v.field(obj, name, l)
	if !present {
		return 0, false, false
	}
	n, isNumber := raw.(number)
	if !isNumber || !n.isInt {
		v.add(l.with(name), "int_type", "Input should be a valid integer")
		return 0, false, false
	}
	if n.fits {
		return n.value, false, true
	}
	if n.negative {
		return math.MinInt64, false, true
	}
	return math.MaxInt64, true, true
}

func (v *validator) array(value any, l loc) ([]any, bool) {
	items, ok := value.([]any)
	if !ok {
		v.add(l, "tuple_type", "Input should be a valid array")
	}
	return items, ok
}

func quoteChoices(choices []string) string {
	quoted := make([]string, len(choices))
	for i, choice := range choices {
		quoted[i] = "'" + choice + "'"
	}
	if len(quoted) == 1 {
		return quoted[0]
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
}

func (v *validator) literalValue(value any, l loc, choices []string) (string, bool) {
	if text, ok := value.(string); ok && slices.Contains(choices, text) {
		return text, true
	}
	v.add(l, "literal_error", "Input should be "+quoteChoices(choices))
	return "", false
}

func (v *validator) literal(obj *object, name string, l loc, choices []string) (string, bool) {
	value, ok := v.field(obj, name, l)
	if !ok {
		return "", false
	}
	return v.literalValue(value, l.with(name), choices)
}

// optLiteral is "Literal[...] | None = None"; None comes back as "".
func (v *validator) optLiteral(obj *object, name string, l loc, choices []string) (string, bool) {
	value, present := obj.vals[name]
	if !present || value == nil {
		return "", true
	}
	return v.literalValue(value, l.with(name), choices)
}

// stringTuple validates "tuple[str, ...]". check is the field validator; it
// returns an error message or "". required=false gives the default ().
func (v *validator) stringTuple(
	obj *object, name string, l loc, required bool, check func([]string) string,
) ([]string, bool) {
	value, present := obj.vals[name]
	if !present {
		if required {
			v.add(l.with(name), "missing", "Field required")
			return nil, false
		}
		return []string{}, true
	}
	fl := l.with(name)
	items, ok := v.array(value, fl)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	allOK := true
	for i, item := range items {
		text, itemOK := v.stringValue(item, fl.with(i))
		if !itemOK {
			allOK = false
			continue
		}
		out = append(out, text)
	}
	if !allOK {
		return nil, false
	}
	if check != nil {
		if msg := check(out); msg != "" {
			v.valueError(fl, msg)
			return nil, false
		}
	}
	return out, true
}

// uniqueNonEmpty ports _unique_nonempty; "" means valid.
func uniqueNonEmpty(values []string, label string) string {
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			return label + " must contain unique non-empty strings"
		}
		seen[value] = true
	}
	return ""
}

var (
	captureMethods   = []string{"btrfs-snapshot", "quiesced-copy", "best-effort"}
	pathTypes        = []string{"file", "directory", "symlink"}
	actionPhases     = []string{"before", "after", "finally", "on_success", "on_failure"}
	actionResults    = []string{"failed", "timeout"}
	consistencyModes = []string{"stop", "hooks", "external", "live", "snapshot", "files"}
)

// pathParts ports PurePosixPath(path).parts: empty and "." components are
// dropped. absolute ports is_absolute().
func pathParts(path string) (parts []string, absolute bool) {
	absolute = strings.HasPrefix(path, "/")
	for _, part := range strings.Split(path, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return parts, absolute
}

func posix(parts []string) string {
	if len(parts) == 0 {
		return "."
	}
	return strings.Join(parts, "/")
}

func (v *validator) ancestor(value any, l loc) (InventoryAncestorModel, bool) {
	start := len(v.details)
	var out InventoryAncestorModel
	obj, ok := v.object(value, l, "path", "uid", "gid", "mode")
	if !ok {
		return out, false
	}
	out.Path, _ = v.str(obj, "path", l)
	var uidBig, gidBig bool
	out.UID, uidBig, _ = v.integer(obj, "uid", l)
	out.GID, gidBig, _ = v.integer(obj, "gid", l)
	out.Mode, _, _ = v.integer(obj, "mode", l)
	if len(v.details) > start {
		return out, false
	}
	if uidBig || gidBig {
		// Python accepts integers of any size here; this port stores int64.
		which := "uid"
		if !uidBig {
			which = "gid"
		}
		v.add(l.with(which), "int_too_large", "Input should be a valid integer below 2**63")
		return out, false
	}
	parts, absolute := pathParts(out.Path)
	validPath := out.Path != "" && !absolute && len(parts) > 0 && !slices.Contains(parts, "..")
	if !validPath || out.UID < 0 || out.GID < 0 {
		v.valueError(l, "ancestor path and ownership must be valid")
		return out, false
	}
	if out.Mode < 0 || out.Mode > 0o7777 {
		v.valueError(l, "ancestor mode must be between 0 and 07777")
		return out, false
	}
	return out, true
}

func (v *validator) pathEntry(value any, l loc) (InventoryPathModel, bool) {
	start := len(v.details)
	var out InventoryPathModel
	obj, ok := v.object(value, l, "id", "path", "type", "present", "ancestors", "capture_method", "writers")
	if !ok {
		return out, false
	}
	out.ID, _ = v.str(obj, "id", l)
	out.Path, _ = v.str(obj, "path", l)
	out.Type, _ = v.optLiteral(obj, "type", l, pathTypes)
	out.Present, _ = v.boolean(obj, "present", l)
	out.Ancestors = []InventoryAncestorModel{}
	if raw, present := obj.vals["ancestors"]; present {
		al := l.with("ancestors")
		if items, ok := v.array(raw, al); ok {
			for i, item := range items {
				ancestor, ok := v.ancestor(item, al.with(i))
				if ok {
					out.Ancestors = append(out.Ancestors, ancestor)
				}
			}
		}
	}
	out.CaptureMethod, _ = v.optLiteral(obj, "capture_method", l, captureMethods)
	out.Writers, _ = v.stringTuple(obj, "writers", l, false, func(values []string) string {
		return uniqueNonEmpty(values, "path writers")
	})
	if len(v.details) > start {
		return out, false
	}
	if out.Present != (out.Type != "") {
		v.valueError(l, "present path entries require a type and absent entries forbid it")
		return out, false
	}
	previous, havePrevious := "", false
	for _, ancestor := range out.Ancestors {
		parts, _ := pathParts(ancestor.Path)
		if havePrevious && posix(parts[:len(parts)-1]) != previous {
			v.valueError(l, "ancestor entries must form one ordered chain")
			return out, false
		}
		previous, havePrevious = posix(parts), true
	}
	return out, true
}

func (v *validator) volumeEntry(value any, l loc) (InventoryVolumeModel, bool) {
	start := len(v.details)
	var out InventoryVolumeModel
	obj, ok := v.object(value, l, "id", "name", "compose_volume", "actual_name", "present", "capture_method", "writers")
	if !ok {
		return out, false
	}
	out.ID, _ = v.str(obj, "id", l)
	out.Name, _ = v.optStr(obj, "name", l)
	out.ComposeVolume, _ = v.optStr(obj, "compose_volume", l)
	out.ActualName, _ = v.str(obj, "actual_name", l)
	out.Present, _ = v.boolean(obj, "present", l)
	out.CaptureMethod, _ = v.optLiteral(obj, "capture_method", l, captureMethods)
	out.Writers, _ = v.stringTuple(obj, "writers", l, false, func(values []string) string {
		return uniqueNonEmpty(values, "volume writers")
	})
	return out, len(v.details) == start
}

func (v *validator) composeVolume(value any, l loc) (ComposeVolumeIdentityModel, bool) {
	start := len(v.details)
	var out ComposeVolumeIdentityModel
	obj, ok := v.object(value, l, "id", "logical_name", "actual_name")
	if !ok {
		return out, false
	}
	out.ID, _ = v.str(obj, "id", l)
	out.LogicalName, _ = v.optStr(obj, "logical_name", l)
	out.ActualName, _ = v.str(obj, "actual_name", l)
	return out, len(v.details) == start
}

func (v *validator) compose(value any, l loc) (*ComposeIdentityModel, bool) {
	start := len(v.details)
	out := &ComposeIdentityModel{}
	obj, ok := v.object(value, l, "project_name", "compose_files", "services", "volumes")
	if !ok {
		return nil, false
	}
	out.ProjectName, _ = v.str(obj, "project_name", l)
	out.ComposeFiles, _ = v.stringTuple(obj, "compose_files", l, true, nil)
	out.Services, _ = v.stringTuple(obj, "services", l, true, func(values []string) string {
		if msg := uniqueNonEmpty(values, "Compose services"); msg != "" {
			return msg
		}
		if !sort.StringsAreSorted(values) {
			return "Compose services must be sorted"
		}
		return ""
	})
	out.Volumes = []ComposeVolumeIdentityModel{}
	if raw, ok := v.field(obj, "volumes", l); ok {
		vl := l.with("volumes")
		if items, ok := v.array(raw, vl); ok {
			for i, item := range items {
				volume, ok := v.composeVolume(item, vl.with(i))
				if ok {
					out.Volumes = append(out.Volumes, volume)
				}
			}
		}
	}
	if len(v.details) > start {
		return nil, false
	}
	ids := make([]string, len(out.Volumes))
	for i, item := range out.Volumes {
		ids[i] = item.ID
	}
	if msg := uniqueNonEmpty(ids, "Compose volume IDs"); msg != "" {
		v.valueError(l, msg)
		return nil, false
	}
	return out, true
}

func (v *validator) actionFailure(value any, l loc) (OptionalActionFailureModel, bool) {
	start := len(v.details)
	var out OptionalActionFailureModel
	obj, ok := v.object(value, l, "phase", "name", "result")
	if !ok {
		return out, false
	}
	out.Phase, _ = v.literal(obj, "phase", l, actionPhases)
	if name, ok := v.str(obj, "name", l); ok {
		if name == "" {
			v.valueError(l.with("name"), "action failure name must not be empty")
		}
		out.Name = name
	}
	out.Result, _ = v.literal(obj, "result", l, actionResults)
	return out, len(v.details) == start
}

func (v *validator) consistency(value any, l loc) (*ConsistencyMetadataModel, bool) {
	start := len(v.details)
	out := &ConsistencyMetadataModel{}
	obj, ok := v.object(value, l, "mode", "guarantee", "optional_action_failures", "writers")
	if !ok {
		return nil, false
	}
	out.Mode, _ = v.literal(obj, "mode", l, consistencyModes)
	out.Guarantee, _ = v.literal(obj, "guarantee", l, captureMethods)
	out.OptionalActionFailures = []OptionalActionFailureModel{}
	if raw, ok := v.field(obj, "optional_action_failures", l); ok {
		fl := l.with("optional_action_failures")
		if items, ok := v.array(raw, fl); ok {
			for i, item := range items {
				failure, ok := v.actionFailure(item, fl.with(i))
				if ok {
					out.OptionalActionFailures = append(out.OptionalActionFailures, failure)
				}
			}
		}
	}
	out.Writers, _ = v.stringTuple(obj, "writers", l, true, func(values []string) string {
		if msg := uniqueNonEmpty(values, "consistency writers"); msg != "" {
			return msg
		}
		if !sort.StringsAreSorted(values) {
			return "consistency writers must be sorted"
		}
		return ""
	})
	if len(v.details) > start {
		return nil, false
	}
	return out, true
}

func (v *validator) restore(value any, l loc) (*RestoreInventoryModel, bool) {
	start := len(v.details)
	out := &RestoreInventoryModel{}
	obj, ok := v.object(value, l, "version", "service", "service_directory",
		"service_relative_directory", "paths", "volumes", "compose", "consistency")
	if !ok {
		return nil, false
	}
	// version: a "before" validator rejects anything but a JSON integer, then
	// Literal[1] applies.
	if raw, ok := v.field(obj, "version", l); ok {
		vl := l.with("version")
		n, isNumber := raw.(number)
		switch {
		case !isNumber || !n.isInt:
			v.valueError(vl, "version must be an integer")
		case !n.fits || n.value != 1:
			v.add(vl, "literal_error", "Input should be 1")
		default:
			out.Version = 1
		}
	}
	out.Service, _ = v.str(obj, "service", l)
	out.ServiceDirectory, _ = v.optStr(obj, "service_directory", l)
	out.ServiceRelativeDirectory, _ = v.optStr(obj, "service_relative_directory", l)
	_, out.ServiceRelativeDirectorySet = obj.vals["service_relative_directory"]
	out.Paths = []InventoryPathModel{}
	if raw, ok := v.field(obj, "paths", l); ok {
		pl := l.with("paths")
		if items, ok := v.array(raw, pl); ok {
			for i, item := range items {
				entry, ok := v.pathEntry(item, pl.with(i))
				if ok {
					out.Paths = append(out.Paths, entry)
				}
			}
		}
	}
	out.Volumes = []InventoryVolumeModel{}
	if raw, ok := v.field(obj, "volumes", l); ok {
		vl := l.with("volumes")
		if items, ok := v.array(raw, vl); ok {
			for i, item := range items {
				entry, ok := v.volumeEntry(item, vl.with(i))
				if ok {
					out.Volumes = append(out.Volumes, entry)
				}
			}
		}
	}
	if raw, present := obj.vals["compose"]; present && raw != nil {
		out.Compose, _ = v.compose(raw, l.with("compose"))
	}
	if raw, present := obj.vals["consistency"]; present && raw != nil {
		out.Consistency, _ = v.consistency(raw, l.with("consistency"))
	}
	if len(v.details) > start {
		return nil, false
	}
	pathIDs := make([]string, len(out.Paths))
	for i, item := range out.Paths {
		pathIDs[i] = item.ID
	}
	volumeIDs := make([]string, len(out.Volumes))
	for i, item := range out.Volumes {
		volumeIDs[i] = item.ID
	}
	if msg := uniqueNonEmpty(pathIDs, "path source IDs"); msg != "" {
		v.valueError(l, msg)
		return nil, false
	}
	if msg := uniqueNonEmpty(volumeIDs, "volume source IDs"); msg != "" {
		v.valueError(l, msg)
		return nil, false
	}
	return out, true
}
