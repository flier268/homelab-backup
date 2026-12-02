package restore

// Ports homelab_backup/restore_apply.py.

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// Workflow steps, replaced by tests as Python's RestoreApplyDependencies
// and the mock.patch targets of restore_apply are.
var (
	prepareRestorePlanFn      = PrepareRestorePlan
	stopRunningServicesFn     = stopRunningServices
	dynamicPreflightFn        = dynamicPreflight
	restoreDataFn             = restoreData
	publishControlsFn         = publishControls
	restartServicesFn         = restartServices
	runRestoreActionsFn       = runRestoreActions
	stopHookStartedServicesFn = stopHookStartedServices
	restorePathSourceFn       = restorePathSource
	rollbackFn                = func(l *rollbackLedger, primary *error) error { l.rollback(primary); return nil }
	newOperationID            = func() string { return tokenHex(16) }
)

// publishFunc receives the identity and state of a published path target;
// state nil means "read it from the target".
type publishFunc func(identity security.FileIdentity, state *security.ObjectState) error

// pathRestoreOptions are restore_path_source's keyword arguments. Direct
// is Python's c=None (a library call that tolerates a missing target).
type pathRestoreOptions struct {
	Direct    bool
	Rebuild   bool
	OnPublish publishFunc
}

// normalizeRestoreTarget ports normalize_restore_target: remove a target
// of another type so the restored type can take its place.
func normalizeRestoreTarget(parentFD int, name, kind string) error {
	st, err := fstatat(parentFD, name)
	if errs.Is(err, errs.FileNotFoundError) {
		return nil
	}
	if err != nil {
		return err
	}
	compatible := kind == "directory" && isType(st, unix.S_IFDIR) ||
		kind == "file" && isType(st, unix.S_IFREG) ||
		kind == "symlink" && isType(st, unix.S_IFLNK)
	if compatible {
		return nil
	}
	return security.RemoveDataEntry(parentFD, name)
}

// reserveTemporary creates and opens a private .backupctl-restore-* sibling
// of the target, checking that the opened directory is the one created.
func reserveTemporary(parentFD int) (string, int, security.FileIdentity, error) {
	for range 16 {
		candidate := ".backupctl-restore-" + tokenHex(8)
		if err := mkdirat(parentFD, candidate); errs.Is(err, errs.FileExistsError) {
			continue
		} else if err != nil {
			return "", -1, security.FileIdentity{}, err
		}
		initial, err := fstatat(parentFD, candidate)
		if err != nil {
			return "", -1, security.FileIdentity{}, err
		}
		fd, err := openat(parentFD, candidate, dirFlags, 0)
		if err != nil {
			return "", -1, security.FileIdentity{}, err
		}
		opened, err := fstat(fd)
		if err == nil && identityOf(initial) != identityOf(opened) {
			err = errs.Runtime("restore publication directory changed while being opened")
		}
		if err != nil {
			closeFD(fd)
			return "", -1, security.FileIdentity{}, err
		}
		return candidate, fd, identityOf(opened), nil
	}
	return "", -1, security.FileIdentity{}, errs.Runtime("cannot reserve a restore publication directory")
}

// removeTemporary removes the reserved directory if it is still the one
// this restore created; errors are ignored.
func removeTemporary(parentFD int, name string, identity security.FileIdentity, remove func(int, string) error) {
	st, err := fstatat(parentFD, name)
	if err == nil && isType(st, unix.S_IFDIR) && identityOf(st) == identity {
		_ = remove(parentFD, name)
	}
}

// restoreNonDirectory ports _restore_non_directory: rsync the file or
// symlink into a private sibling directory, then rename it over the target.
func restoreNonDirectory(restored string, parentFD int, name string, onPublish publishFunc) (err error) {
	temporary, fd, temporaryID, err := reserveTemporary(parentFD)
	if err != nil {
		return err
	}
	defer func() {
		removeErr := security.RemoveDataEntry(fd, "payload")
		closeFD(fd)
		if removeErr != nil {
			err = removeErr
			return
		}
		removeTemporary(parentFD, temporary, temporaryID, rmdirat)
	}()
	if _, err := run([]string{"rsync", runner.RsyncArchive, "--numeric-ids", restored,
		fmt.Sprintf("/proc/self/fd/%d/payload", fd)}, runner.Options{PassFDs: []int{fd}}); err != nil {
		return err
	}
	payloadFD, err := openat(fd, "payload", unix.O_PATH|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer closeFD(payloadFD)
	published, err := fstat(payloadFD)
	if err != nil {
		return err
	}
	if err := renameat(fd, "payload", parentFD, name); err != nil {
		return err
	}
	if onPublish != nil {
		state, err := security.DataObjectState(payloadFD)
		if err != nil {
			return err
		}
		if err := onPublish(identityOf(published), &state); err != nil {
			return err
		}
	}
	return fsync(parentFD)
}

// restoreRebuildDirectory ports _restore_rebuild_directory: rsync into a
// private sibling directory and rename it over the (empty, claimed) target
// only once the copy is complete.
func restoreRebuildDirectory(restored string, parentFD int, name string, onPublish publishFunc) error {
	temporary, fd, temporaryID, err := reserveTemporary(parentFD)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		closeFD(fd)
		if !published {
			removeTemporary(parentFD, temporary, temporaryID, security.RemoveDataEntry)
		}
	}()
	if _, err := run([]string{"rsync", runner.RsyncArchive, "--numeric-ids", "--delete",
		restored + "/", fmt.Sprintf("/proc/self/fd/%d/", fd)}, runner.Options{PassFDs: []int{fd}}); err != nil {
		return err
	}
	prepared, err := security.DataObjectState(fd)
	if err != nil {
		return err
	}
	if err := renameat(parentFD, temporary, parentFD, name); err != nil {
		return err
	}
	published = true
	metadata, err := security.DataObjectMetadataState(fd)
	if err != nil {
		return err
	}
	if onPublish != nil {
		state := security.ObjectState{Metadata: metadata, Children: prepared.Children}
		if err := onPublish(temporaryID, &state); err != nil {
			return err
		}
	}
	return fsync(parentFD)
}

func ancestorMetadata(entry *inventory.InventoryPathModel) []security.AncestorMetadata {
	if entry == nil {
		return nil
	}
	var out []security.AncestorMetadata
	for _, a := range entry.Ancestors {
		out = append(out, security.AncestorMetadata{Path: a.Path, UID: int(a.UID), GID: int(a.GID), Mode: int(a.Mode)})
	}
	return out
}

// restorePathSource ports restore_path_source: restore one path source of
// the downloaded restore in root onto its live target.
func restorePathSource(m types.ServiceManifest, root string, source map[string]any, inv *Inventory, opts pathRestoreOptions) error {
	kind, restored, target, err := RestoredPathDetails(m, root, source, inv)
	if err != nil {
		return err
	}
	switch {
	case kind == "missing":
		if required(source) {
			return errs.Runtime("restored path source is missing: %s", restored)
		}
		return nil
	case kind == "file" && !isRegular(restored), kind == "symlink" && !isSymlink(restored),
		kind == "directory" && !isRealDir(restored):
		return errs.Runtime("restored %s artifact is missing: %s", kind, restored)
	}
	switch {
	case opts.Direct:
		if _, err := security.ValidateDataPath(target); err != nil && !errs.Is(err, errs.FileNotFoundError) {
			return err
		}
	case opts.Rebuild:
		err = security.ValidateDataParent(target, true)
	default:
		_, err = security.ValidateDataPath(target)
	}
	if err != nil {
		return err
	}
	if err := validateDataMountBoundary(target); err != nil {
		return err
	}
	entry := pathEntry(inv, str(source["id"]))
	if entry == nil {
		return errs.New(errs.KeyError, errs.PyRepr(str(source["id"])))
	}
	var metadata []security.AncestorMetadata
	if opts.Rebuild {
		metadata = ancestorMetadata(entry)
	}
	parentFD, name, err := security.OpenDataParent(target, security.OpenDataParentOptions{CreateMetadata: metadata})
	if err != nil {
		return err
	}
	err = func() error {
		defer closeFD(parentFD)
		if err := normalizeRestoreTarget(parentFD, name, kind); err != nil {
			return err
		}
		switch {
		case kind == "file" || kind == "symlink":
			return restoreNonDirectory(restored, parentFD, name, opts.OnPublish)
		case opts.Rebuild:
			return restoreRebuildDirectory(restored, parentFD, name, opts.OnPublish)
		}
		if err := mkdirat(parentFD, name); err != nil && !errs.Is(err, errs.FileExistsError) {
			return err
		}
		targetFD, err := openat(parentFD, name, dirFlags, 0)
		if err != nil {
			return err
		}
		defer closeFD(targetFD)
		command := []string{"rsync", runner.RsyncArchive, "--numeric-ids", "--delete", "--one-file-system"}
		command = append(command, storage.BuildPathFilterArgs(source, true)...)
		command = append(command, restored+"/", fmt.Sprintf("/proc/self/fd/%d/", targetFD))
		if _, err := run(command, runner.Options{PassFDs: []int{targetFD}}); err != nil {
			return err
		}
		st, err := fstat(targetFD)
		if err != nil || opts.OnPublish == nil {
			return err
		}
		state, err := security.DataObjectState(targetFD)
		if err != nil {
			return err
		}
		return opts.OnPublish(identityOf(st), &state)
	}()
	if err != nil {
		return err
	}
	// A mount that appeared during the restore was skipped by rsync.
	return validateDataMountBoundary(target)
}

func compose(m types.ServiceManifest, args ...string) error {
	_, err := composeRun(m, args, runner.Options{}, run)
	return err
}

// stopRunningServices ports _stop_running_services.
func stopRunningServices(plan *RestorePlan) error {
	if len(plan.RunningServices) == 0 {
		return nil
	}
	timeout := get(section(plan.Manifest, "consistency"), "timeout", 120)
	return compose(plan.Manifest, append([]string{"stop", "-t", str(timeout)}, plan.RunningServices...)...)
}

// dynamicPreflight ports _dynamic_preflight: repeat the plan's checks after
// the services were stopped, immediately before the first write.
func dynamicPreflight(_ types.GlobalConfig, plan *RestorePlan) error {
	m := plan.Manifest
	filesMode := !manifest.RequiresDocker(m)
	rebuild := plan.Mode == "rebuild"
	var targets []string
	for _, source := range sources(m, "paths") {
		targets = append(targets, manifest.SourcePath(m, source))
	}
	if !filesMode {
		conflicts, err := mountConflicts(targets, plan)
		if err != nil {
			return err
		}
		if len(conflicts) > 0 {
			return errs.Runtime("restore targets are used by containers: %s", strings.Join(conflicts, ", "))
		}
		remaining, err := dockerProjectContainers(plan.ProjectName, rebuild)
		if err != nil {
			return err
		}
		if len(remaining) > 0 {
			return errs.Runtime("Compose project still has running containers after stop: %s", strings.Join(remaining, ", "))
		}
	}
	for _, source := range sources(m, "paths") {
		target := manifest.SourcePath(m, source)
		var err error
		if rebuild {
			err = security.ValidateDataParent(target, true)
		} else {
			_, err = security.ValidateDataPath(target)
		}
		if err == nil {
			err = validateDataMountBoundary(target)
		}
		if err != nil {
			return err
		}
		entry := pathEntry(plan.Inventory, str(source["id"]))
		if entry == nil {
			return errs.New(errs.KeyError, errs.PyRepr(str(source["id"])))
		}
		exists := lexists(target)
		if rebuild && exists {
			return errs.Runtime("rebuild target appeared during preflight: %s", target)
		}
		if !rebuild && entry.Present && !exists {
			return errs.Runtime("existing target disappeared during preflight: %s", target)
		}
	}
	if rebuild && !filesMode {
		composeNames := map[string]bool{}
		for _, v := range plan.Volumes {
			if truthy(v.Source["compose_volume"]) {
				composeNames[v.Name] = true
			}
		}
		for _, name := range plan.AllVolumeNames {
			if composeNames[name] {
				continue
			}
			exists, err := dockerVolumeExists(name)
			if err != nil {
				return err
			}
			if exists {
				return errs.Runtime("rebuild volume appeared during preflight: %s", name)
			}
		}
	}
	for _, v := range plan.Volumes {
		exists, err := dockerVolumeExists(v.Name)
		if err != nil {
			return err
		}
		if plan.Mode == "existing" {
			if !exists {
				return errs.Runtime("existing volume disappeared during preflight: %s", v.Name)
			}
			if _, err := validateVolumeIdentity(v.Name, plan.ProjectName, str(v.Source["compose_volume"])); err != nil {
				return err
			}
		}
	}
	if rebuild {
		var controls []string
		if !filesMode {
			var err error
			if controls, err = ComposeTargets(m); err != nil {
				return err
			}
		}
		if truthy(m["_restore_manifest_requested"]) {
			target, err := manifest.ManifestTarget(m)
			if err != nil {
				return err
			}
			controls = append(controls, target)
		}
		if slices.ContainsFunc(controls, lexists) {
			return errs.Runtime("rebuild control target appeared during preflight")
		}
	}
	return nil
}

// A claim is one object a rebuild restore created. Its rollback removes
// the object only while it is still exactly what this restore left there.
type claim interface {
	label() string
	rollback() error
}

func warn(format string, args ...any) {
	fmt.Fprintf(stdio.Err, "WARNING: "+format+"\n", args...)
}

// volumeClaim ports VolumeClaim: a Docker volume this operation creates.
type volumeClaim struct {
	name, operationID string
	owned             bool
}

func (c *volumeClaim) label() string { return c.name }

func (c *volumeClaim) rollback() error {
	if !c.owned {
		return nil
	}
	owned, err := volumeOwnedByOperation(c.name, c.operationID)
	if err != nil {
		return err
	}
	if !owned {
		warn("preserving rebuild volume whose ownership changed: %s", c.name)
		return nil
	}
	_, err = run([]string{"docker", "volume", "rm", c.name}, runner.Options{})
	return err
}

// dataAncestorClaim ports DataAncestorClaim: a missing data ancestor this
// operation recreated.
type dataAncestorClaim struct {
	path     string
	identity security.FileIdentity
}

func (c *dataAncestorClaim) label() string { return c.path }

func (c *dataAncestorClaim) rollback() error {
	parentFD, name, err := security.OpenDataParent(c.path, security.OpenDataParentOptions{})
	if errs.Is(err, errs.FileNotFoundError) {
		return nil
	}
	if err != nil {
		return err
	}
	defer closeFD(parentFD)
	st, err := fstatat(parentFD, name)
	if errs.Is(err, errs.FileNotFoundError) {
		return nil
	}
	if err != nil {
		return err
	}
	if identityOf(st) != c.identity {
		warn("preserving rebuild ancestor whose ownership changed: %s", c.path)
		return nil
	}
	if err := rmdirat(parentFD, name); err != nil {
		if errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
			warn("preserving non-empty rebuild ancestor: %s", c.path)
			return nil
		}
		return err
	}
	return fsync(parentFD)
}

// dataPathClaim ports DataPathClaim: a path target this operation created
// (owned) and, once published, the identity and state it left there.
type dataPathClaim struct {
	path     string
	identity security.FileIdentity
	state    security.ObjectState
	owned    bool
}

func (c *dataPathClaim) label() string { return c.path }

func (c *dataPathClaim) rollback() error {
	if !c.owned {
		return nil
	}
	parentFD, name, err := security.OpenDataParent(c.path, security.OpenDataParentOptions{})
	if errs.Is(err, errs.FileNotFoundError) {
		return nil
	}
	if err != nil {
		return err
	}
	defer closeFD(parentFD)
	st, err := fstatat(parentFD, name)
	if errs.Is(err, errs.FileNotFoundError) {
		return nil
	}
	if err != nil {
		return err
	}
	if identityOf(st) != c.identity {
		warn("preserving rebuild target whose ownership changed: %s", c.path)
		return nil
	}
	fd, _, err := security.OpenDataPath(c.path)
	if err != nil {
		return err
	}
	current, err := security.DataObjectState(fd)
	closeFD(fd)
	if err != nil {
		return err
	}
	if !current.Equal(c.state) {
		warn("preserving rebuild target modified after publication: %s", c.path)
		return nil
	}
	return security.RemoveDataEntry(parentFD, name)
}

// controlPathClaim ports ControlPathClaim: a Compose file, env file or
// manifest this operation published.
type controlPathClaim struct {
	path     string
	identity security.FileIdentity
	owned    bool
}

func (c *controlPathClaim) label() string { return c.path }

func (c *controlPathClaim) rollback() error {
	if !c.owned {
		return nil
	}
	var st unix.Stat_t
	err := osErr("lstat", c.path, retry(func() error { return unix.Lstat(c.path, &st) }))
	if errs.Is(err, errs.FileNotFoundError) {
		return nil
	}
	if err != nil {
		return err
	}
	if identityOf(st) != c.identity {
		warn("preserving rebuild target whose ownership changed: %s", c.path)
		return nil
	}
	return security.ClearControlLeaf(c.path)
}

// rollbackLedger ports RollbackLedger: the claims of one operation in the
// order they were made.
type rollbackLedger struct {
	claims []claim
}

func (l *rollbackLedger) add(c claim) { l.claims = append(l.claims, c) }

// rollback runs every claim's rollback in reverse order. Each failure is
// reported against the in-flight error *primary, as run_cleanup does, and
// the next claim still runs; with nothing in flight the first failure
// ends the rollback and becomes *primary.
func (l *rollbackLedger) rollback(primary *error) {
	for i := len(l.claims) - 1; i >= 0; i-- {
		c := l.claims[i]
		inFlight := *primary != nil
		runner.RunCleanup(primary, "remove rebuild target "+c.label(), c.rollback)
		if *primary != nil && (!inFlight || !errs.Is(*primary, errs.Exception)) {
			return
		}
	}
}

// restoreChanges ports RestoreChanges: what this operation created (for
// rollback) and which live objects it may have modified (for the report).
type restoreChanges struct {
	ledger        rollbackLedger
	liveMutations []string
}

// claimRebuildPath ports _claim_rebuild_path: recreate missing ancestors
// from the inventory metadata and create the (empty) target exclusively,
// recording every object in the ledger.
func claimRebuildPath(target, kind string, ancestors []security.AncestorMetadata, c *dataPathClaim, ledger *rollbackLedger) error {
	parentFD, name, err := security.OpenDataParent(target, security.OpenDataParentOptions{
		CreateMetadata: ancestors,
		OnCreate: func(path string, identity security.FileIdentity) error {
			ledger.add(&dataAncestorClaim{path: path, identity: identity})
			return nil
		},
	})
	if err != nil {
		return err
	}
	defer closeFD(parentFD)
	var fd int
	if kind == "directory" {
		if err := mkdirat(parentFD, name); err != nil {
			return err
		}
		fd, err = openat(parentFD, name, dirFlags, 0)
	} else {
		fd, err = openat(parentFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, 0o600)
	}
	if err != nil {
		return err
	}
	st, err := fstat(fd)
	if err == nil {
		c.owned = true
		c.identity = identityOf(st)
		c.state, err = security.DataObjectState(fd)
	}
	closeFD(fd)
	if err != nil {
		return err
	}
	return fsync(parentFD)
}

// resolvedRebuildVolumes ports _resolved_rebuild_volumes: the snapshot's
// volume targets must be what the restored Compose model resolves to.
func resolvedRebuildVolumes(plan *RestorePlan, model map[string]any) ([]storage.ResolvedVolume, error) {
	if model["name"] != plan.ProjectName {
		return nil, errs.Runtime("Compose project identity changed: expected %s, got %s",
			errs.PyRepr(plan.ProjectName), reprAny(model["name"]))
	}
	all, err := storage.ResolvedVolumeSources(plan.Manifest, model)
	if err != nil {
		return nil, err
	}
	byID := map[string]storage.ResolvedVolume{}
	for _, r := range all {
		byID[str(r.Source["id"])] = r
	}
	composeVolumes := section(model, "volumes")
	seen := map[string]string{}
	var resolved []storage.ResolvedVolume
	for _, v := range plan.Volumes {
		id := str(v.Source["id"])
		r, ok := byID[id]
		if !ok {
			return nil, errs.New(errs.KeyError, errs.PyRepr(id))
		}
		if r.Name != v.Name {
			return nil, errs.Runtime("restored volume target differs from the reviewed Compose model for %s: snapshot=%s, compose=%s",
				errs.PyRepr(id), errs.PyRepr(v.Name), errs.PyRepr(r.Name))
		}
		logical := str(v.Source["compose_volume"])
		if logical != "" && truthy(section(composeVolumes, logical)["external"]) {
			return nil, errs.Runtime("rebuild cannot restore external Compose volume %s; exclude it from rebuild "+
				"and restore it separately after reviewing its rollback requirements", errs.PyRepr(logical))
		}
		if previous, ok := seen[r.Name]; ok {
			return nil, errs.Runtime("duplicate rebuild volume target %s for %s and %s",
				errs.PyRepr(r.Name), errs.PyRepr(previous), errs.PyRepr(id))
		}
		seen[r.Name] = id
		resolved = append(resolved, storage.ResolvedVolume{Source: v.Source, Name: r.Name})
	}
	return resolved, nil
}

// createRebuildVolume creates one rebuild volume under a ledger claim that
// becomes owned as soon as Docker reports it created.
func createRebuildVolume(plan *RestorePlan, r storage.ResolvedVolume, changes *restoreChanges, opts storage.RestoreVolumeOptions) error {
	c := &volumeClaim{name: r.Name, operationID: opts.OperationID}
	changes.ledger.add(c)
	opts.ProjectName = plan.ProjectName
	opts.OnCreated = func(string) { c.owned = true }
	return createRestoreVolume(r.Name, str(plan.Manifest["service"]), r.Source, opts)
}

// createRebuildComposeVolumes ports _create_rebuild_compose_volumes.
func createRebuildComposeVolumes(plan *RestorePlan, model map[string]any, resolved []storage.ResolvedVolume, changes *restoreChanges, operationID string) error {
	composeVolumes := section(model, "volumes")
	for _, r := range resolved {
		logical := str(r.Source["compose_volume"])
		if logical == "" {
			continue
		}
		volume := section(composeVolumes, logical)
		exists, err := dockerVolumeExists(r.Name)
		if err != nil {
			return err
		}
		if exists {
			return errs.Runtime("rebuild Compose volume already exists: %s", r.Name)
		}
		labels := volume["labels"]
		if !truthy(labels) {
			labels = map[string]any{}
		}
		if err := createRebuildVolume(plan, r, changes, storage.RestoreVolumeOptions{
			OperationID: operationID, Driver: volume["driver"], DriverOpts: volume["driver_opts"], Labels: labels,
		}); err != nil {
			return err
		}
	}
	return nil
}

// restoreData ports _restore_data: create rebuild volumes, restore every
// path source that is not a deferred Compose control, then the volumes.
func restoreData(c types.GlobalConfig, plan *RestorePlan, changes *restoreChanges, operationID string) error {
	m := plan.Manifest
	rebuild := plan.Mode == "rebuild"
	resolved := plan.Volumes
	if rebuild {
		if slices.ContainsFunc(plan.Volumes, func(v storage.ResolvedVolume) bool { return truthy(v.Source["compose_volume"]) }) {
			model, err := composeModel(m)
			if err != nil {
				return err
			}
			if resolved, err = resolvedRebuildVolumes(plan, model); err != nil {
				return err
			}
			if err := createRebuildComposeVolumes(plan, model, resolved, changes, operationID); err != nil {
				return err
			}
		}
		for _, r := range resolved {
			if truthy(r.Source["compose_volume"]) {
				continue
			}
			if err := createRebuildVolume(plan, r, changes, storage.RestoreVolumeOptions{OperationID: operationID}); err != nil {
				return err
			}
		}
	}
	for _, source := range sources(m, "paths") {
		if slices.Contains(plan.DeferredSources, str(source["id"])) {
			continue
		}
		var pathClaim *dataPathClaim
		target := manifest.SourcePath(m, source)
		if rebuild {
			kind, _, t, err := RestoredPathDetails(m, plan.Root, source, plan.Inventory)
			if err != nil {
				return err
			}
			target = t
			if kind != "missing" {
				pathClaim = &dataPathClaim{path: target}
				entry := pathEntry(plan.Inventory, str(source["id"]))
				if entry == nil {
					return errs.New(errs.KeyError, errs.PyRepr(str(source["id"])))
				}
				if err := claimRebuildPath(target, kind, ancestorMetadata(entry), pathClaim, &changes.ledger); err != nil {
					return err
				}
				changes.ledger.add(pathClaim)
			}
		} else {
			changes.liveMutations = append(changes.liveMutations, target)
		}
		opts := pathRestoreOptions{Rebuild: rebuild}
		if pathClaim != nil {
			opts.OnPublish = func(identity security.FileIdentity, state *security.ObjectState) error {
				if state == nil {
					fd, _, err := security.OpenDataPath(target)
					if err != nil {
						return err
					}
					current, err := security.DataObjectState(fd)
					closeFD(fd)
					if err != nil {
						return err
					}
					state = &current
				}
				pathClaim.identity = identity
				pathClaim.state = *state
				return nil
			}
		}
		if err := restorePathSourceFn(m, plan.Root, source, plan.Inventory, opts); err != nil {
			return err
		}
	}
	if !rebuild {
		for _, v := range plan.Volumes {
			changes.liveMutations = append(changes.liveMutations, "volume:"+v.Name)
		}
	}
	if manifest.RequiresDocker(m) {
		return syncVolumes(c, plan.Root, resolved)
	}
	return nil
}

// publishControl copies one control file: in rebuild mode exclusively and
// under a ledger claim, otherwise over the live file. Compose and env
// files keep the snapshot's mode (without group/other write and special
// bits) and modification time; the manifest (keepMetadata false) is
// published 0600 with the current time, because the snapshot's
// _meta/backup.yaml carries staging's metadata, not the live file's.
func publishControl(plan *RestorePlan, changes *restoreChanges, source, target string, keepMetadata bool) error {
	if plan.Mode != "rebuild" {
		changes.liveMutations = append(changes.liveMutations, target)
		_, err := atomicCopyFile(source, target, security.AtomicCopyOptions{ProtectedSourceMode: keepMetadata})
		return err
	}
	if _, err := security.EnsureControlParent(pyParent(target)); err != nil {
		return err
	}
	c := &controlPathClaim{path: target}
	changes.ledger.add(c)
	_, err := atomicCopyFile(source, target, security.AtomicCopyOptions{
		RequireAbsent:       true,
		ProtectedSourceMode: keepMetadata,
		OnPublish: func(identity security.FileIdentity) error {
			c.identity = identity
			c.owned = true
			return nil
		},
	})
	return err
}

// publishControls ports _publish_controls: the deferred Compose sources,
// then the snapshot manifest when the operator asked for it.
func publishControls(_ types.GlobalConfig, requested types.ServiceManifest, plan *RestorePlan, changes *restoreChanges) error {
	for _, source := range sources(plan.Manifest, "paths") {
		if !slices.Contains(plan.DeferredSources, str(source["id"])) {
			continue
		}
		kind, restored, target, err := RestoredPathDetails(plan.Manifest, plan.Root, source, plan.Inventory)
		if err != nil {
			return err
		}
		if kind != "file" {
			return errs.Runtime("Compose source must be a regular file: %s", target)
		}
		if err := publishControl(plan, changes, restored, target, true); err != nil {
			return err
		}
	}
	if truthy(requested["_restore_manifest_requested"]) {
		return publishControl(plan, changes, str(requested["_snapshot_manifest"]), str(requested["_path"]), false)
	}
	return nil
}

// restartServices ports _restart_services.
func restartServices(plan *RestorePlan, targets []string, start bool) error {
	m := plan.Manifest
	if !manifest.RequiresDocker(m) {
		if start {
			return errs.Value("--start is not supported for files mode")
		}
		return nil
	}
	if start {
		if !composeFilesExist(m) {
			return errs.Runtime("cannot start %s: Compose files were not restored", str(m["service"]))
		}
		return compose(m, "up", "-d")
	}
	if hasRestoreActions(m) {
		if plan.Mode == "rebuild" {
			if err := compose(m, "down", "--remove-orphans"); err != nil {
				return err
			}
		} else {
			current, err := runningServices(m)
			if err != nil {
				return err
			}
			var extras []string
			for _, service := range unique(current) {
				if !slices.Contains(targets, service) {
					extras = append(extras, service)
				}
			}
			slices.Sort(extras)
			if len(extras) > 0 {
				if err := compose(m, append([]string{"stop"}, extras...)...); err != nil {
					return err
				}
			}
		}
	}
	if len(targets) > 0 {
		return compose(m, append([]string{"up", "-d", "--no-deps"}, targets...)...)
	}
	return nil
}

var restorePhases = []string{"before", "after", "finally", "on_success", "on_failure"}

func hasRestoreActions(m types.ServiceManifest) bool {
	return slices.ContainsFunc(restorePhases, func(phase string) bool {
		return len(actions.ActionEntries(m, "restore", phase)) > 0
	})
}

// runRestoreActions ports _run_restore_actions. failure is the error that
// triggers on_failure actions; failurePhase "" means phase.
func runRestoreActions(plan *RestorePlan, root, phase string, failure error, failurePhase string) ([]actions.Failure, error) {
	if len(actions.ActionEntries(plan.Manifest, "restore", phase)) == 0 {
		return nil, nil
	}
	extra := map[string]string{"BACKUPCTL_RESTORE_ROOT": root, "BACKUPCTL_RESTORE_MODE": plan.Mode}
	if failure != nil {
		if failurePhase == "" {
			failurePhase = phase
		}
		for key, value := range actions.FailureEnvironment(plan.Manifest, failure, failurePhase) {
			extra[key] = value
		}
	}
	return runActions(plan.Manifest, "restore", phase, extra)
}

func warnOptionalRestoreFailures(failures []actions.Failure) {
	if len(failures) == 0 {
		return
	}
	warn("%d optional restore action(s) did not succeed:", len(failures))
	for _, f := range failures {
		fmt.Fprintf(stdio.Err, "  - restore.%s %s: %s\n", f.Phase, errs.PyRepr(f.Name), f.Result)
	}
}

// stopHookStartedServices ports _stop_hook_started_services: stop what
// restore actions may have started.
func stopHookStartedServices(plan *RestorePlan) error {
	m := plan.Manifest
	if !manifest.RequiresDocker(m) || !hasRestoreActions(m) {
		return nil
	}
	if plan.Mode == "rebuild" {
		return compose(m, "down", "--remove-orphans")
	}
	current, err := runningServices(m)
	if err != nil || len(current) == 0 {
		return err
	}
	return compose(m, append([]string{"stop"}, current...)...)
}

func printPlan(plan *RestorePlan) error {
	fmt.Fprintf(stdio.Out, "RESTORE PLAN (%s)\n", plan.Mode)
	status := func(present bool) string {
		if present {
			return "restore"
		}
		return "snapshot absent"
	}
	for _, source := range sources(plan.Manifest, "paths") {
		entry := pathEntry(plan.Inventory, str(source["id"]))
		if entry == nil {
			return errs.New(errs.KeyError, errs.PyRepr(str(source["id"])))
		}
		fmt.Fprintf(stdio.Out, "  path %s: %s (%s)\n", str(source["id"]), manifest.SourcePath(plan.Manifest, source), status(entry.Present))
	}
	if plan.Inventory == nil {
		for _, v := range plan.Volumes {
			fmt.Fprintf(stdio.Out, "  volume %s: %s (restore)\n", str(v.Source["id"]), v.Name)
		}
		return nil
	}
	for _, entry := range plan.Inventory.Volumes {
		fmt.Fprintf(stdio.Out, "  volume %s: %s (%s)\n", entry.ID, entry.ActualName, status(entry.Present))
	}
	return nil
}

// recoverServices starts the services that were running before the
// restore stopped them.
func recoverServices(plan *RestorePlan, targets []string) error {
	return compose(plan.Manifest, append([]string{"up", "-d", "--no-deps"}, targets...)...)
}

// onFailure runs restore.on_failure actions for err in phase.
func onFailure(plan *RestorePlan, root string, err error, phase string) func() error {
	return func() error {
		_, actionErr := runRestoreActionsFn(plan, root, "on_failure", err, phase)
		return actionErr
	}
}

// ApplyOne ports apply_one: apply the downloaded restore in root for
// manifest m. Phases run in the order stop, preflight, restore.before,
// data and control publication, restore.after, restore.finally, service
// restart, restore.on_success; restore.on_failure runs after finally (or
// after the failing stop, restart or on_success) and a failed rebuild is
// rolled back.
func ApplyOne(c types.GlobalConfig, m types.ServiceManifest, root string, startServices bool) error {
	plan, err := prepareRestorePlanFn(c, m, root)
	if err != nil {
		return err
	}
	if err := printPlan(plan); err != nil {
		return err
	}
	if startServices && !manifest.RequiresDocker(plan.Manifest) {
		return errs.Value("--start is not supported for files mode")
	}
	targets := slices.Clone(plan.RunningServices)
	if err := stopRunningServicesFn(plan); err != nil {
		if !errs.Is(err, errs.Exception) {
			return err
		}
		runner.RunCleanup(&err, "restore.on_failure actions", onFailure(plan, root, err, "stop"))
		runner.RunCleanup(&err, "stop services after failed restore stop", func() error { return stopHookStartedServicesFn(plan) })
		if len(targets) > 0 {
			runner.RunCleanup(&err, "service recovery after failed Compose stop", func() error { return recoverServices(plan, targets) })
		}
		return err
	}
	var optional []actions.Failure
	err = applyStopped(c, m, root, plan, targets, startServices, &optional)
	warnOptionalRestoreFailures(optional)
	return err
}

func applyStopped(c types.GlobalConfig, m types.ServiceManifest, root string, plan *RestorePlan, targets []string, start bool, optional *[]actions.Failure) error {
	rebuild := plan.Mode == "rebuild"
	mutationStarted := false
	changes := &restoreChanges{}
	phase := "preflight"
	runPhase := func(name string) error {
		failures, err := runRestoreActionsFn(plan, root, name, nil, "")
		if err == nil {
			*optional = append(*optional, failures...)
		}
		return err
	}
	primary := func() error {
		if err := dynamicPreflightFn(c, plan); err != nil {
			return err
		}
		phase = "before"
		if err := runPhase("before"); err != nil {
			return err
		}
		mutationStarted = true
		operationID := newOperationID()
		phase = "restore"
		if rebuild {
			if err := publishControlsFn(c, m, plan, changes); err != nil {
				return err
			}
			if err := restoreDataFn(c, plan, changes, operationID); err != nil {
				return err
			}
		} else {
			if err := restoreDataFn(c, plan, changes, operationID); err != nil {
				return err
			}
			if err := publishControlsFn(c, m, plan, changes); err != nil {
				return err
			}
		}
		phase = "after"
		return runPhase("after")
	}()
	if primary != nil && !errs.Is(primary, errs.Exception) {
		return primary
	}
	primaryPhase := phase
	if err := runPhase("finally"); err != nil {
		if !errs.Is(err, errs.Exception) {
			return err
		}
		if primary == nil {
			primary, primaryPhase = err, "finally"
		} else {
			primary = errs.AddNote(primary, fmt.Sprintf("restore.finally also failed: %s: %s", errs.KindOf(err).Name(), err))
		}
	}
	if primary != nil {
		runner.RunCleanup(&primary, "restore.on_failure actions", onFailure(plan, root, primary, primaryPhase))
		runner.RunCleanup(&primary, "stop services started by restore actions", func() error { return stopHookStartedServicesFn(plan) })
		switch {
		case !mutationStarted && len(targets) > 0:
			runner.RunCleanup(&primary, "service recovery after restore preflight", func() error { return recoverServices(plan, targets) })
		case mutationStarted && rebuild:
			runner.RunCleanup(&primary, "rebuild restore rollback", func() error { return rollbackFn(&changes.ledger, &primary) })
			fmt.Fprintln(stdio.Err, "ERROR: rebuild restore failed; rollback of new targets was attempted")
		case mutationStarted:
			message := "ERROR: restore failed after live mutation"
			if manifest.RequiresDocker(plan.Manifest) {
				message += "; services remain stopped"
			}
			fmt.Fprintln(stdio.Err, message)
			for _, target := range unique(changes.liveMutations) {
				fmt.Fprintf(stdio.Err, "  - possibly modified: %s\n", target)
			}
		}
		return primary
	}
	if err := restartServicesFn(plan, targets, start); err != nil {
		if !errs.Is(err, errs.Exception) {
			return err
		}
		runner.RunCleanup(&err, "restore.on_failure actions", onFailure(plan, root, err, "restart"))
		runner.RunCleanup(&err, "stop services after failed restore restart", func() error { return stopHookStartedServicesFn(plan) })
		return err
	}
	if err := runPhase("on_success"); err != nil {
		if !errs.Is(err, errs.Exception) {
			return err
		}
		runner.RunCleanup(&err, "restore.on_failure actions", onFailure(plan, root, err, "on_success"))
		runner.RunCleanup(&err, "service reconciliation after failed restore.on_success",
			func() error { return restartServicesFn(plan, targets, start) })
		return err
	}
	return nil
}
