package restore

import (
	"reflect"
	"slices"
	"strings"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// RestorePlan is what an apply will do,
// decided before anything is written. Mode is "existing" or "rebuild".
type RestorePlan struct {
	Root      string
	Inventory *Inventory
	// Manifest is the manifest that authorises the restore: the protected
	// local one when a services_root is configured.
	Manifest        types.ServiceManifest
	Mode            string
	Volumes         []storage.ResolvedVolume // present volumes only
	AllVolumeNames  []string
	RunningServices []string
	DeferredSources []string
	ProjectName     string
}

// restoredVolume is one inventory volume: its manifest source, the actual
// Docker volume name and whether it was present in the snapshot.
type restoredVolume struct {
	Source  map[string]any
	Name    string
	Present bool
}

// ComposeTargets returns the Compose file paths of m.
func ComposeTargets(m types.ServiceManifest) ([]string, error) {
	return manifest.ComposeFilePaths(m)
}

// inventoryVolumes returns the volumes of inv matched to m's volume
// sources, in inventory order.
func inventoryVolumes(m types.ServiceManifest, inv *Inventory) ([]restoredVolume, error) {
	declared := sourceIDs(sources(m, "volumes"))
	var out []restoredVolume
	for _, entry := range inv.Volumes {
		source, ok := declared[entry.ID]
		if !ok {
			return nil, errs.Errorf(errs.MissingKey, "restore inventory entry %s is not declared in the snapshot manifest", errs.Quote(entry.ID))
		}
		out = append(out, restoredVolume{source, entry.ActualName, entry.Present})
	}
	return out, nil
}

// DeferredComposeSources returns the IDs of the path sources
// whose target is a Compose file or env file. They are published with the
// control files instead of the data.
func DeferredComposeSources(m types.ServiceManifest) ([]string, error) {
	controls, err := manifest.ComposeControlPaths(m)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, source := range sources(m, "paths") {
		target, err := security.LexicalAbsolute(manifest.SourcePath(m, source))
		if err != nil {
			return nil, err
		}
		if slices.Contains(controls, target) {
			out = append(out, str(source["id"]))
		}
	}
	return out, nil
}

func get(m map[string]any, key string, fallback any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return fallback
}

func restoreActionsProjection(m types.ServiceManifest) map[string]any {
	restore, _ := section(m, "actions")["restore"].(map[string]any)
	projection := map[string]any{}
	for _, phase := range []string{"before", "after", "finally", "on_success", "on_failure"} {
		entries := []any{}
		items, _ := restore[phase].([]any)
		for _, item := range items {
			action, _ := item.(map[string]any)
			entry := map[string]any{
				"name":     action["name"],
				"timeout":  get(action, "timeout", 30),
				"required": get(action, "required", true),
				"run_as":   action["run_as"],
			}
			if command, ok := action["command"]; ok {
				entry["command"] = stringList(command)
			} else {
				entry["script"] = action["script"]
			}
			entries = append(entries, entry)
		}
		projection[phase] = entries
	}
	return projection
}

func pick(source map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, key := range keys {
		out[key] = source[key]
	}
	return out
}

// RestoreAuthorizationProjection returns
// the manifest settings that a requested snapshot manifest must not change
// against the protected local one.
func RestoreAuthorizationProjection(m types.ServiceManifest) map[string]any {
	files := []any{}
	for _, f := range composeFileNames(m) {
		files = append(files, f)
	}
	paths, volumes := []any{}, []any{}
	for _, source := range sources(m, "paths") {
		paths = append(paths, pick(source, "id", "path", "required", "include", "exclude"))
	}
	for _, source := range sources(m, "volumes") {
		volumes = append(volumes, pick(source, "id", "name", "compose_volume", "required", "exclude"))
	}
	return map[string]any{
		"service":         m["service"],
		"compose_files":   files,
		"consistency":     map[string]any{"mode": get(section(m, "consistency"), "mode", "stop")},
		"restore_actions": restoreActionsProjection(m),
		"paths":           paths,
		"volumes":         volumes,
	}
}

// RestoreFilterProjection maps each path source ID of m to its include and
// exclude filters.
func RestoreFilterProjection(m types.ServiceManifest) map[string]any {
	out := map[string]any{}
	for _, source := range sources(m, "paths") {
		out[str(source["id"])] = map[string]any{
			"include": stringList(source["include"]),
			"exclude": stringList(source["exclude"]),
		}
	}
	return out
}

// snapshotManifest returns the snapshot's backup.yaml
// (m's _snapshot_manifest, else root/_meta/backup.yaml when root is set),
// validated as a manifest of the same service, or m itself.
func snapshotManifest(m types.ServiceManifest, root string) (types.ServiceManifest, error) {
	path := str(m["_snapshot_manifest"])
	if path == "" && root != "" {
		path = joinPath(root, "_meta", "backup.yaml")
	}
	if path == "" {
		return m, nil
	}
	text, err := security.ReadControlText(path, security.ControlFileOptions{AllowUnprotected: true})
	if errs.Is(err, errs.NotFound) {
		return nil, errs.Errorf(errs.Failed, "snapshot manifest is missing: %s: %w", path, err)
	}
	if err != nil {
		return nil, err
	}
	value, err := config.ParseYAML(text)
	if err != nil {
		return nil, errs.Errorf(errs.Failed, "snapshot manifest is invalid: %s: %w", path, err)
	}
	snapshot, ok := value.(map[string]any)
	if !ok {
		return nil, errs.Failedf("snapshot manifest must be a mapping: %s", path)
	}
	snapshot["_path"] = path
	snapshot["_dir"] = m["_dir"]
	snapshot["_relative_dir"] = get(m, "_relative_dir", baseName(str(m["_dir"])))
	if err := manifest.ValidateManifest(snapshot); err != nil {
		return nil, err
	}
	if snapshot["service"] != m["service"] {
		return nil, errs.Failedf("snapshot manifest belongs to %s, expected %s", reprAny(snapshot["service"]), reprAny(m["service"]))
	}
	return snapshot, nil
}

// composeProjection is the authorisation projection of the snapshot's
// Compose identity model.
func composeProjection(identity *inventory.ComposeIdentityModel) map[string]any {
	if identity == nil {
		return nil
	}
	volumes := []any{}
	for _, v := range identity.Volumes {
		volumes = append(volumes, map[string]any{"id": v.ID, "logical_name": optional(v.LogicalName), "actual_name": v.ActualName})
	}
	files := []any{}
	for _, f := range identity.ComposeFiles {
		files = append(files, f)
	}
	return map[string]any{"project_name": identity.ProjectName, "compose_files": files, "volumes": volumes}
}

// localComposeProjection is composeProjection for the local deployment's
// identity (storage.ComposeIdentityOf).
func localComposeProjection(identity storage.ComposeIdentity) map[string]any {
	model := inventory.ComposeIdentityModel{ProjectName: identity.ProjectName, ComposeFiles: identity.ComposeFiles}
	for _, v := range identity.Volumes {
		model.Volumes = append(model.Volumes, inventory.ComposeVolumeIdentityModel{ID: v.ID, LogicalName: v.LogicalName, ActualName: v.ActualName})
	}
	return composeProjection(&model)
}

func loadAndValidateRestoreInput(m types.ServiceManifest, root string) (*Inventory, error) {
	if err := manifest.ValidateManifest(m); err != nil {
		return nil, err
	}
	if !isDirFollow(root) {
		return nil, errs.Failedf("restore directory does not exist: %s", root)
	}
	inv, err := LoadRestoreInventory(root, str(m["service"]))
	if err != nil {
		return nil, err
	}
	if _, err := ValidateRestoreInventory(m, inv); err != nil {
		return nil, err
	}
	if err := ValidateRestoreSources(m, root, inv); err != nil {
		return nil, err
	}
	return inv, ValidateRestorePathSeparation(m, root, inv)
}

// deploymentMode returns "existing" when every target is
// in place, "rebuild" when none is, and an error for anything in between.
func deploymentMode(m types.ServiceManifest, inv *Inventory, requireLocalManifest bool) (string, []string, error) {
	manifestTarget, err := manifest.ManifestTarget(m)
	if err != nil {
		return "", nil, err
	}
	if requireLocalManifest && !isRegular(manifestTarget) {
		return "", nil, errs.Failedf("restore apply requires a protected local manifest; download the restore, " +
			"review and install _meta/backup.yaml, run backupctl validate, then run backupctl restore apply")
	}
	if !manifest.RequiresDocker(m) {
		if !requireLocalManifest && !lexists(manifestTarget) {
			return "rebuild", nil, nil
		}
		declared := sourceIDs(sources(m, "paths"))
		var states []bool
		for _, entry := range inv.Paths {
			if !entry.Present {
				continue
			}
			source, ok := declared[entry.ID]
			if !ok {
				return "", nil, errs.Errorf(errs.MissingKey, "restore inventory entry %s is not declared in the snapshot manifest", errs.Quote(entry.ID))
			}
			states = append(states, lexists(manifest.SourcePath(m, source)))
		}
		switch {
		case !slices.Contains(states, false):
			return "existing", nil, nil
		case !slices.Contains(states, true):
			return "rebuild", nil, nil
		}
		return "", nil, errs.Failedf("mixed existing/missing path target state is not supported")
	}
	composeFiles, err := ComposeTargets(m)
	if err != nil {
		return "", nil, err
	}
	controls, err := manifest.ComposeControlPaths(m)
	if err != nil {
		return "", nil, err
	}
	allRegular, anyPresent := true, false
	for _, path := range controls {
		allRegular = allRegular && isRegular(path)
		anyPresent = anyPresent || lexists(path)
	}
	if !requireLocalManifest {
		if isRegular(manifestTarget) && allRegular {
			return "existing", composeFiles, nil
		}
		if !lexists(manifestTarget) && !anyPresent {
			return "rebuild", composeFiles, nil
		}
		return "", nil, errs.Failedf("mixed local manifest/Compose state is not supported")
	}
	if allRegular {
		return "existing", composeFiles, nil
	}
	if !slices.ContainsFunc(composeFiles, lexists) {
		return "rebuild", composeFiles, nil
	}
	return "", nil, errs.Failedf("mixed local manifest/Compose state is not supported")
}

// validateRebuildComposeSources returns the deferred Compose sources of m
// and, in rebuild mode, checks that every Compose file and env file is a
// required snapshot path source.
func validateRebuildComposeSources(m types.ServiceManifest, mode string) ([]string, error) {
	deferred, err := DeferredComposeSources(m)
	if err != nil {
		return nil, err
	}
	byID := sourceIDs(sources(m, "paths"))
	targets := map[string]bool{}
	for _, source := range byID {
		target, err := security.LexicalAbsolute(manifest.SourcePath(m, source))
		if err != nil {
			return nil, err
		}
		targets[target] = true
	}
	if mode != "rebuild" {
		return deferred, nil
	}
	controls, err := manifest.ComposeControlPaths(m)
	if err != nil {
		return nil, err
	}
	for _, control := range controls {
		if !targets[control] {
			return nil, errs.Failedf("every Compose file and env file must be a required snapshot path source")
		}
	}
	for _, id := range deferred {
		if !required(byID[id]) {
			return nil, errs.Failedf("Compose file and env file path sources must be required for rebuild")
		}
	}
	return deferred, nil
}

// validatePathTargets checks that every path target passes the
// source policy and matches the deployment mode.
func validatePathTargets(c types.GlobalConfig, m types.ServiceManifest, inv *Inventory, mode string) ([]string, error) {
	var targets []string
	for _, source := range sources(m, "paths") {
		target, err := storage.ValidatePathSourcePolicy(c, m, source)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	entries := inv.PathsByID()
	for _, source := range sources(m, "paths") {
		entry := entries[str(source["id"])]
		if entry == nil {
			return nil, errs.Errorf(errs.MissingKey, "restore inventory has no entry for source %s", errs.Quote(str(source["id"])))
		}
		target, err := storage.ValidatePathSourcePolicy(c, m, source)
		if err != nil {
			return nil, err
		}
		if mode == "rebuild" {
			err = security.ValidateDataParent(target, true)
		} else {
			_, err = security.ValidateDataPath(target)
		}
		if err != nil {
			return nil, err
		}
		exists := lexists(target)
		if !entry.Present {
			if mode == "rebuild" && exists {
				return nil, errs.Failedf("snapshot-absent path already exists during rebuild: %s", target)
			}
			continue
		}
		if mode == "existing" && !exists {
			return nil, errs.Failedf("existing deployment target is missing: %s", target)
		}
		if mode == "rebuild" && exists {
			return nil, errs.Failedf("rebuild target already exists: %s", target)
		}
	}
	return targets, nil
}

// authorizeAgainstLocal is the part of authorizing an existing restore
// shared by the full and the files-only mode: the protected local
// manifest authorises the inventory, and the snapshot manifest must not
// change its filters (nor, when it was requested, its security settings).
func authorizeAgainstLocal(c types.GlobalConfig, m types.ServiceManifest, inv *Inventory) (types.ServiceManifest, error) {
	local := m
	if truthy(c["services_root"]) {
		var err error
		if local, err = loadManifest(c, str(m["service"])); err != nil {
			return nil, err
		}
	}
	if err := manifest.ValidateManifest(local); err != nil {
		return nil, err
	}
	if _, err := ValidateRestoreInventory(local, inv); err != nil {
		return nil, err
	}
	snapshot, err := snapshotManifest(m, "")
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(RestoreFilterProjection(snapshot), RestoreFilterProjection(local)) {
		return nil, errs.Failedf("snapshot path filters differ from local authorization")
	}
	if truthy(m["_restore_manifest_requested"]) &&
		!reflect.DeepEqual(RestoreAuthorizationProjection(m), RestoreAuthorizationProjection(local)) {
		return nil, errs.Failedf("snapshot manifest security settings differ from local authorization")
	}
	return local, nil
}

// authorizeExistingRestore authorizes a restore over an existing
// deployment. It returns
// the authorising manifest, the Compose project name and the running
// services.
func authorizeExistingRestore(c types.GlobalConfig, m types.ServiceManifest, inv *Inventory, restored []restoredVolume) (types.ServiceManifest, string, []string, error) {
	local, err := authorizeAgainstLocal(c, m, inv)
	if err != nil {
		return nil, "", nil, err
	}
	var identity map[string]any
	var resolved []storage.ResolvedVolume
	if truthy(c["services_root"]) {
		model, err := composeModel(local)
		if err != nil {
			return nil, "", nil, err
		}
		if resolved, err = storage.ResolvedVolumeSources(local, model); err != nil {
			return nil, "", nil, err
		}
		identity = localComposeProjection(storage.ComposeIdentityOf(local, model, resolved))
	} else {
		identity = composeProjection(inv.Compose)
		for _, v := range restored {
			resolved = append(resolved, storage.ResolvedVolume{Source: v.Source, Name: v.Name})
		}
	}
	if identity == nil || !reflect.DeepEqual(identity, composeProjection(inv.Compose)) {
		return nil, "", nil, errs.Failedf("snapshot Compose identity does not match local deployment")
	}
	project := str(identity["project_name"])
	expected := map[string]string{}
	for _, r := range resolved {
		expected[str(r.Source["id"])] = r.Name
	}
	for _, v := range restored {
		id := str(v.Source["id"])
		if name, ok := expected[id]; !ok || name != v.Name {
			return nil, "", nil, errs.Failedf("inventory volume differs from local deployment: %s", id)
		}
		if !v.Present {
			continue
		}
		exists, err := dockerVolumeExists(v.Name)
		if err != nil {
			return nil, "", nil, err
		}
		if !exists {
			return nil, "", nil, errs.Failedf("existing deployment volume is missing: %s", v.Name)
		}
		if _, err := validateVolumeIdentity(v.Name, project, str(v.Source["compose_volume"])); err != nil {
			return nil, "", nil, err
		}
	}
	running, err := runningServices(local)
	if err != nil {
		return nil, "", nil, err
	}
	return local, project, running, nil
}

// authorizeRebuildRestore authorizes a restore that rebuilds the
// deployment from the snapshot and returns the Compose project name.
func authorizeRebuildRestore(m types.ServiceManifest, inv *Inventory, restored []restoredVolume) (string, error) {
	if inv.Compose == nil || inv.Compose.ProjectName == "" {
		return "", errs.Failedf("snapshot has no Compose project identity")
	}
	for _, v := range restored {
		if truthy(v.Source["compose_volume"]) {
			// The protected manifest authorizes the logical Compose key. Its
			// actual name and creation options are resolved from the restored
			// Compose model immediately before Docker creates the volume.
			continue
		}
		exists, err := dockerVolumeExists(v.Name)
		if err != nil {
			return "", err
		}
		if exists {
			return "", errs.Failedf("rebuild volume already exists: %s", v.Name)
		}
	}
	containers, err := dockerProjectContainers(inv.Compose.ProjectName, true)
	if err != nil {
		return "", err
	}
	if len(containers) > 0 {
		return "", errs.Failedf("rebuild Compose project already has containers")
	}
	return inv.Compose.ProjectName, nil
}

// mountConflicts is storage.DockerMountConflicts as the plan and the preflight
// call it: in rebuild mode every volume name and stopped containers too.
func mountConflicts(targets []string, plan *RestorePlan) ([]string, error) {
	names := plan.AllVolumeNames
	if plan.Mode != "rebuild" {
		names = nil
		for _, v := range plan.Volumes {
			names = append(names, v.Name)
		}
	}
	return dockerMountConflicts(targets, names, storage.MountConflictOptions{
		IncludeStopped: plan.Mode == "rebuild", IncludeReadOnly: true,
	})
}

// PrepareRestorePlan validates the downloaded
// restore in root against m (and the protected local manifest when a
// services_root is configured) and decide the deployment mode.
func PrepareRestorePlan(c types.GlobalConfig, m types.ServiceManifest, root string) (*RestorePlan, error) {
	inv, err := loadAndValidateRestoreInput(m, root)
	if err != nil {
		return nil, err
	}
	servicesRoot := truthy(c["services_root"])
	authorized := m
	if servicesRoot {
		if authorized, err = loadManifest(c, str(m["service"])); err != nil {
			return nil, err
		}
	}
	if err := manifest.ValidateManifest(authorized); err != nil {
		return nil, err
	}
	if _, err := ValidateRestoreInventory(authorized, inv); err != nil {
		return nil, err
	}
	if servicesRoot {
		snapshot, err := snapshotManifest(m, root)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(RestoreFilterProjection(snapshot), RestoreFilterProjection(authorized)) {
			return nil, errs.Failedf("snapshot path filters differ from local authorization")
		}
	}
	filesMode := !manifest.RequiresDocker(authorized)
	mode, _, err := deploymentMode(authorized, inv, servicesRoot)
	if err != nil {
		return nil, err
	}
	deferred := []string{}
	if !filesMode {
		if deferred, err = validateRebuildComposeSources(authorized, mode); err != nil {
			return nil, err
		}
	}
	restored, err := inventoryVolumes(authorized, inv)
	if err != nil {
		return nil, err
	}
	targets, err := validatePathTargets(c, authorized, inv, mode)
	if err != nil {
		return nil, err
	}
	plan := &RestorePlan{Root: root, Inventory: inv, Manifest: authorized, Mode: mode, DeferredSources: deferred}
	if filesMode {
		plan.DeferredSources = nil
		if mode == "existing" {
			if plan.Manifest, err = authorizeAgainstLocal(c, m, inv); err != nil {
				return nil, err
			}
		}
		return plan, nil
	}
	if mode == "existing" {
		plan.Manifest, plan.ProjectName, plan.RunningServices, err = authorizeExistingRestore(c, m, inv, restored)
	} else {
		plan.ProjectName, err = authorizeRebuildRestore(authorized, inv, restored)
	}
	if err != nil {
		return nil, err
	}
	for _, v := range restored {
		if v.Present {
			plan.Volumes = append(plan.Volumes, storage.ResolvedVolume{Source: v.Source, Name: v.Name})
		}
		plan.AllVolumeNames = append(plan.AllVolumeNames, v.Name)
	}
	conflicts, err := mountConflicts(targets, plan)
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 && mode == "rebuild" {
		return nil, errs.Failedf("rebuild targets are referenced by containers: %s", strings.Join(conflicts, ", "))
	}
	return plan, nil
}
