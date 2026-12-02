package restore

// Ports homelab_backup/restore_inventory.py.

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

// Inventory is the parsed _meta/inventory.json of a downloaded snapshot.
type Inventory = inventory.RestoreInventoryModel

// LoadRestoreInventory ports load_restore_inventory. expectedService ""
// is Python's None (no service check).
func LoadRestoreInventory(root, expectedService string) (*Inventory, error) {
	path := pyJoin(root, "_meta", "inventory.json")
	payload, err := security.ReadControlText(path, security.ControlFileOptions{AllowUnprotected: true})
	if errs.Is(err, errs.FileNotFoundError) {
		return nil, errs.Errorf(errs.RuntimeError, "restore inventory is missing: %s: %w", path, err)
	}
	if err != nil {
		return nil, errs.Errorf(errs.RuntimeError, "cannot read restore inventory %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(payload)))
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		return nil, errs.Errorf(errs.RuntimeError, "cannot read restore inventory %s: %w", path, err)
	}
	object, ok := data.(map[string]any)
	if !ok {
		return nil, errs.Runtime("restore inventory must be a JSON object: %s", path)
	}
	if expectedService != "" && object["service"] != expectedService {
		return nil, errs.Runtime("restore inventory belongs to service %s, expected %s",
			reprAny(object["service"]), errs.PyRepr(expectedService))
	}
	model, err := inventory.Parse([]byte(payload))
	if err != nil {
		return nil, errs.Errorf(errs.RuntimeError, "cannot read restore inventory %s: restore inventory is invalid: %w", path, err)
	}
	return model, nil
}

// reprAny is a short repr() of a decoded JSON value for messages.
func reprAny(v any) string {
	if s, ok := v.(string); ok {
		return errs.PyRepr(s)
	}
	if v == nil {
		return "None"
	}
	return str(v)
}

// RestoreInventoryServiceDirectory ports
// restore_inventory_service_directory: the service directory, relative to
// services_root, that the snapshot recorded (the service ID for older
// snapshots).
func RestoreInventoryServiceDirectory(inv *Inventory, service string) (string, error) {
	if !manifest.ValidServiceName(service) {
		return "", errs.Value("invalid service ID: %s", errs.PyRepr(service))
	}
	if inv == nil {
		return "", errs.Runtime("restore inventory must be a JSON object")
	}
	if inv.Version != 1 {
		return "", errs.Runtime("restore inventory version must be 1")
	}
	if inv.Service != service {
		return "", errs.Runtime("restore inventory belongs to service %s, expected %s",
			errs.PyRepr(inv.Service), errs.PyRepr(service))
	}
	var value any = service
	if inv.ServiceRelativeDirectorySet {
		value = nil
		if inv.ServiceRelativeDirectory != nil {
			value = *inv.ServiceRelativeDirectory
		}
	}
	return manifest.ValidateServiceRelativeDirectory(value, "restore inventory service directory")
}

func sourceIDs(items []map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any, len(items))
	for _, item := range items {
		out[str(item["id"])] = item
	}
	return out
}

func sameKeys[A, B any](a map[string]A, b map[string]B) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if _, ok := b[key]; !ok {
			return false
		}
	}
	return true
}

// optional is a str | None model field.
func optional(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// ValidateRestoreInventory ports validate_restore_inventory
// (authorize_inventory_against_manifest): the inventory must describe
// exactly the sources, volume identities and Compose files that the
// manifest m authorises. It returns inv.
func ValidateRestoreInventory(m types.ServiceManifest, inv *Inventory) (*Inventory, error) {
	if _, err := RestoreInventoryServiceDirectory(inv, str(m["service"])); err != nil {
		return nil, err
	}
	declaredPaths := sourceIDs(sources(m, "paths"))
	declaredVolumes := sourceIDs(sources(m, "volumes"))
	inventoryPaths := inv.PathsByID()
	inventoryVolumes := inv.VolumesByID()
	if !sameKeys(declaredPaths, inventoryPaths) {
		return nil, errs.Runtime("restore inventory path source IDs do not match manifest")
	}
	if !sameKeys(declaredVolumes, inventoryVolumes) {
		return nil, errs.Runtime("restore inventory volume source IDs do not match manifest")
	}
	for _, source := range sources(m, "paths") {
		id := str(source["id"])
		entry := inventoryPaths[id]
		if entry.Path != source["path"] {
			return nil, errs.Runtime("restore inventory path differs for source %s", errs.PyRepr(id))
		}
		if required(source) && !entry.Present {
			return nil, errs.Runtime("required path is marked absent: %s", errs.PyRepr(id))
		}
	}
	if !manifest.RequiresDocker(m) {
		if len(inv.Volumes) > 0 {
			return nil, errs.Runtime("files restore inventory must not contain volumes")
		}
		if inv.Compose != nil {
			return nil, errs.Runtime("files restore inventory must not contain Compose identity")
		}
		if inv.Consistency == nil || inv.Consistency.Mode != "files" {
			return nil, errs.Runtime("files restore inventory consistency mode is invalid")
		}
		return inv, nil
	}
	if inv.Compose == nil {
		return nil, errs.Runtime("restore inventory has no Compose identity")
	}
	byIdentityID := inv.ComposeVolumesByID()
	if !sameKeys(byIdentityID, declaredVolumes) {
		return nil, errs.Runtime("restore inventory Compose volume mapping differs from sources")
	}
	for _, source := range sources(m, "volumes") {
		id := str(source["id"])
		entry := inventoryVolumes[id]
		if required(source) && !entry.Present {
			return nil, errs.Runtime("required volume is marked absent: %s", errs.PyRepr(id))
		}
		actualName, err := manifest.ValidateDockerVolumeName(entry.ActualName, "inventory volume "+errs.PyRepr(id)+" actual_name")
		if err != nil {
			return nil, err
		}
		name, composeVolume := optional(entry.Name), optional(entry.ComposeVolume)
		fields := 0
		for _, v := range []any{name, composeVolume} {
			if truthy(v) {
				fields++
			}
		}
		if fields != 1 {
			return nil, errs.Runtime("restore inventory volume declaration differs: %s", errs.PyRepr(id))
		}
		if truthy(name) && actualName != name {
			return nil, errs.Runtime("restore inventory volume target differs: %s", errs.PyRepr(id))
		}
		identity := byIdentityID[id]
		if identity.ActualName != actualName || optional(identity.LogicalName) != composeVolume {
			return nil, errs.Runtime("restore inventory volume identity differs: %s", errs.PyRepr(id))
		}
		if truthy(source["name"]) {
			if actualName != source["name"] {
				return nil, errs.Runtime("restore inventory volume target differs: %s", errs.PyRepr(id))
			}
		} else if name != nil || composeVolume != source["compose_volume"] {
			return nil, errs.Runtime("restore inventory volume declaration differs: %s", errs.PyRepr(id))
		}
	}
	if !slices.Equal(inv.Compose.ComposeFiles, composeFileNames(m)) {
		return nil, errs.Runtime("restore inventory Compose file list differs from manifest")
	}
	return inv, nil
}

// pathEntry is the inventory entry of a path source, or nil.
func pathEntry(inv *Inventory, id string) *inventory.InventoryPathModel {
	if inv == nil {
		return nil
	}
	return inv.PathsByID()[id]
}

// RestoredPathDetails ports restored_path_details: the artifact type
// ("missing", "file", "symlink" or "directory"), the staged artifact in
// the restore directory root and the live target of source.
func RestoredPathDetails(m types.ServiceManifest, root string, source map[string]any, inv *Inventory) (kind, staged, target string, err error) {
	id := str(source["id"])
	staged = pyJoin(root, "paths", id)
	target = manifest.SourcePath(m, source)
	entry := pathEntry(inv, id)
	if entry == nil {
		return "", "", "", errs.Runtime("restore inventory has no path source %s", errs.PyRepr(id))
	}
	switch {
	case !entry.Present:
		return "missing", staged, target, nil
	case entry.Type == "file" || entry.Type == "symlink":
		if name := pyName(entry.Path); name != "" {
			staged = pyJoin(staged, name)
		}
		return entry.Type, staged, target, nil
	case entry.Type != "directory":
		typ := "None"
		if entry.Type != "" {
			typ = errs.PyRepr(entry.Type)
		}
		return "", "", "", errs.Runtime("restore inventory has invalid type for path source %s: %s", errs.PyRepr(id), typ)
	}
	return "directory", staged, target, nil
}

// ValidateRestoreSources ports validate_restore_sources: every present
// source has its artifact, of the recorded type, in the restore directory.
func ValidateRestoreSources(m types.ServiceManifest, root string, inv *Inventory) error {
	for _, source := range sources(m, "paths") {
		kind, restored, _, err := RestoredPathDetails(m, root, source, inv)
		if err != nil {
			return err
		}
		if kind == "missing" {
			continue
		}
		var exists bool
		switch kind {
		case "file":
			exists = isRegular(restored)
		case "directory":
			exists = isRealDir(restored)
		case "symlink":
			exists = isSymlink(restored)
		}
		if !exists {
			return errs.Runtime("restored %s artifact is missing: %s", kind, restored)
		}
	}
	volumes := inv.VolumesByID()
	for _, source := range sources(m, "volumes") {
		entry := volumes[str(source["id"])]
		if entry == nil {
			return errs.New(errs.KeyError, errs.PyRepr(str(source["id"])))
		}
		if !entry.Present {
			continue
		}
		restored := pyJoin(root, "volumes", str(source["id"]))
		if !isRealDir(restored) {
			return errs.Runtime("restored volume artifact is missing or not a real directory: %s", restored)
		}
	}
	return nil
}

// ValidateRestorePathSeparation ports validate_restore_path_separation:
// neither the restore directory nor a staged artifact may overlap a live
// path target.
func ValidateRestorePathSeparation(m types.ServiceManifest, root string, inv *Inventory) error {
	root, err := security.LexicalAbsolute(root)
	if err != nil {
		return err
	}
	var staged []string
	for _, source := range sources(m, "paths") {
		_, artifact, _, err := RestoredPathDetails(m, root, source, inv)
		if err != nil {
			return err
		}
		if artifact, err = security.LexicalAbsolute(artifact); err != nil {
			return err
		}
		staged = append(staged, artifact)
	}
	for _, source := range sources(m, "paths") {
		target, err := security.LexicalAbsolute(manifest.SourcePath(m, source))
		if err != nil {
			return err
		}
		if overlap, err := security.PathsOverlap(root, target); err != nil {
			return err
		} else if overlap {
			return errs.Value("restore directory %s overlaps live path target %s", root, target)
		}
		for _, artifact := range staged {
			if overlap, err := security.PathsOverlap(artifact, target); err != nil {
				return err
			} else if overlap {
				return errs.Value("restored source %s overlaps live path target %s", artifact, target)
			}
		}
	}
	return nil
}
