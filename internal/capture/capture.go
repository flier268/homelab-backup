package capture

import (
	"fmt"
	"slices"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// StageContext is everything a capture function needs. Identity is nil when the
// manifest does not require Docker (files mode).
type StageContext struct {
	Config          types.GlobalConfig
	Manifest        types.ServiceManifest
	Stage           string
	Mode            string
	ResolvedVolumes []storage.ResolvedVolume
	Identity        *storage.ComposeIdentity
	AllowLowSpace   bool
}

// Result holds the inventory entries of the copy.
type Result struct {
	Paths   []storage.PathEntry
	Volumes []storage.VolumeEntry
}

// CheckBackupSpace requires the staging filesystem to
// keep runner.MinFreeBytes free after estimated more bytes. A shortfall is
// a WARNING, and a RuntimeError unless allowLowSpace.
func CheckBackupSpace(c types.GlobalConfig, m types.ServiceManifest, stage string, estimated int64, allowLowSpace bool) error {
	free, err := diskFree(stage)
	if err != nil {
		return err
	}
	required := estimated + runner.MinFreeBytes
	if free >= required {
		return nil
	}
	fmt.Fprintf(stdio.Err, "WARNING: backup for %s is estimated at %s, but only %s is free on %s; "+
		"the required 1.00 GiB reserve would be short by %s.\n",
		manifest.ServiceLabel(m), runner.FormatBytes(float64(estimated)), runner.FormatBytes(float64(free)),
		stage, runner.FormatBytes(float64(required-free)))
	if allowLowSpace {
		fmt.Fprintln(stdio.Err, "WARNING: continuing because --allow-low-space was specified.")
		return nil
	}
	return errs.Runtime("insufficient backup staging space; free additional space or explicitly use --allow-low-space")
}

// syncOptions tune syncStage.
type syncOptions struct {
	overrides                  map[string]string
	pathMethods, volumeMethods map[string]string
	pathWriters, volumeWriters map[string][]string
}

// syncStage estimates, checks space, copies the path
// sources and (when Docker is required) the volumes, checking space before
// each source and after each phase.
func syncStage(ctx StageContext, o syncOptions) (Result, error) {
	c, m, stage := ctx.Config, ctx.Manifest, ctx.Stage
	space := func(estimated int64) error { return checkSpace(c, m, stage, estimated, ctx.AllowLowSpace) }
	estimated, err := estimateBackupSize(c, m, ctx.ResolvedVolumes, o.overrides, stage)
	if err != nil {
		return Result{}, err
	}
	if err := space(estimated); err != nil {
		return Result{}, err
	}
	beforeCopy := func(map[string]any) error { return space(0) }
	paths, err := syncPaths(c, m, stage, storage.SyncOptions{
		BeforeCopy: beforeCopy, SourceOverrides: o.overrides,
		CaptureMethods: o.pathMethods, WriterMap: o.pathWriters,
	})
	if err != nil {
		return Result{}, err
	}
	if err := space(0); err != nil {
		return Result{}, err
	}
	volumes := []storage.VolumeEntry{}
	if manifest.RequiresDocker(m) {
		synced, err := syncVolumes(c, stage, ctx.ResolvedVolumes, false, storage.SyncOptions{
			BeforeCopy: beforeCopy, CaptureMethods: o.volumeMethods, WriterMap: o.volumeWriters,
		})
		if err != nil {
			return Result{}, err
		}
		if synced != nil {
			volumes = synced
		}
	}
	if err := space(0); err != nil {
		return Result{}, err
	}
	return Result{Paths: paths, Volumes: volumes}, nil
}

// pathSourceIDs lists the IDs of the manifest's path sources.
func pathSourceIDs(m types.ServiceManifest) []string {
	section, _ := m["sources"].(map[string]any)
	items, _ := section["paths"].([]any)
	var ids []string
	for _, item := range items {
		source, _ := item.(map[string]any)
		id, _ := source["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

func volumeSourceID(r storage.ResolvedVolume) string {
	id, _ := r.Source["id"].(string)
	return id
}

// quiescedMethods records every source as a quiesced copy.
func quiescedMethods(ctx StageContext) (paths, volumes map[string]string) {
	paths, volumes = map[string]string{}, map[string]string{}
	for _, id := range pathSourceIDs(ctx.Manifest) {
		paths[id] = "quiesced-copy"
	}
	for _, r := range ctx.ResolvedVolumes {
		volumes[volumeSourceID(r)] = "quiesced-copy"
	}
	return paths, volumes
}

// warnWriters logs one WARNING per written source, path
// sources first, each kind sorted by source ID.
func warnWriters(pathWriters, volumeWriters map[string][]string) {
	for _, kind := range []struct {
		name    string
		writers map[string][]string
	}{{"path", pathWriters}, {"volume", volumeWriters}} {
		ids := make([]string, 0, len(kind.writers))
		for id := range kind.writers {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			fmt.Fprintf(stdio.Err, "WARNING: %s source %s is being written by containers: %s; using best-effort copy\n",
				kind.name, errs.Quote(id), strings.Join(kind.writers[id], ", "))
		}
	}
}

// writerMethods picks the capture methods: a snapshotted path is
// btrfs-snapshot, a written source best-effort, the rest quiesced-copy.
func writerMethods(ctx StageContext, pathWriters, volumeWriters map[string][]string, overrides map[string]string) (paths, volumes map[string]string) {
	paths, volumes = map[string]string{}, map[string]string{}
	for _, id := range pathSourceIDs(ctx.Manifest) {
		_, snapshotted := overrides[id]
		_, written := pathWriters[id]
		switch {
		case snapshotted:
			paths[id] = "btrfs-snapshot"
		case written:
			paths[id] = "best-effort"
		default:
			paths[id] = "quiesced-copy"
		}
	}
	for _, r := range ctx.ResolvedVolumes {
		id := volumeSourceID(r)
		if _, written := volumeWriters[id]; written {
			volumes[id] = "best-effort"
		} else {
			volumes[id] = "quiesced-copy"
		}
	}
	return paths, volumes
}

func projectName(ctx StageContext) string {
	if ctx.Identity == nil {
		return ""
	}
	return ctx.Identity.ProjectName
}

// captureQuiesced refuses while a container writes a source (and, when
// projectMustBeStopped, while the project runs), then copies.
func captureQuiesced(ctx StageContext, projectMustBeStopped bool) (Result, error) {
	if err := validateNoDockerWriters(ctx.Manifest, projectName(ctx), ctx.ResolvedVolumes, projectMustBeStopped); err != nil {
		return Result{}, err
	}
	if err := validatePathPayloads(ctx.Config, ctx.Manifest, false); err != nil {
		return Result{}, err
	}
	paths, volumes := quiescedMethods(ctx)
	return syncStage(ctx, syncOptions{pathMethods: paths, volumeMethods: volumes})
}

// captureFiles copies the path sources best-effort, without Docker.
func captureFiles(ctx StageContext) (Result, error) {
	if err := validatePathPayloads(ctx.Config, ctx.Manifest, false); err != nil {
		return Result{}, err
	}
	methods := map[string]string{}
	for _, id := range pathSourceIDs(ctx.Manifest) {
		methods[id] = "best-effort"
	}
	return syncStage(ctx, syncOptions{pathMethods: methods})
}

// captureHooks runs the before hook, the external capture and the after
// hook. The after hook runs even when the
// before hook or the copy failed.
func captureHooks(ctx StageContext) (result Result, err error) {
	m := ctx.Manifest
	defer runner.RunCleanup(&err, "after hook", func() error { return hooks(m, "after") })
	if err := hooks(m, "before"); err != nil {
		return Result{}, err
	}
	return captureQuiesced(ctx, false)
}

// captureStop stops the running services and copies. Exactly the services
// that were running are started again, also after a failed stop or copy.
func captureStop(ctx StageContext) (result Result, err error) {
	m := ctx.Manifest
	var targets []string
	defer func() {
		if len(targets) > 0 {
			runner.RunCleanup(&err, "service restart", func() error {
				_, err := manifest.ComposeRun(m, append([]string{"start"}, targets...), runner.Options{}, run)
				return err
			})
		}
	}()
	if targets, err = runningServices(m); err != nil {
		return Result{}, err
	}
	if len(targets) > 0 {
		consistency, _ := m["consistency"].(map[string]any)
		timeout, ok := consistency["timeout"]
		if !ok {
			timeout = 120
		}
		args := append([]string{"stop", "-t", fmt.Sprint(timeout)}, targets...)
		if _, err := manifest.ComposeRun(m, args, runner.Options{}, run); err != nil {
			return Result{}, err
		}
	}
	return captureQuiesced(ctx, true)
}

// captureExternal refuses while a container writes a source, then copies.
func captureExternal(ctx StageContext) (Result, error) {
	return captureQuiesced(ctx, false)
}

// captureLive copies while the services run, recording written sources as
// best-effort.
func captureLive(ctx StageContext) (Result, error) {
	m := ctx.Manifest
	if err := validatePathPayloads(ctx.Config, m, false); err != nil {
		return Result{}, err
	}
	pathWriters, volumeWriters, err := dockerWriterMaps(m, ctx.ResolvedVolumes)
	if err != nil {
		return Result{}, err
	}
	warnWriters(pathWriters, volumeWriters)
	paths, volumes := writerMethods(ctx, pathWriters, volumeWriters, nil)
	return syncStage(ctx, syncOptions{
		pathMethods: paths, volumeMethods: volumes, pathWriters: pathWriters, volumeWriters: volumeWriters,
	})
}

// captureSnapshot handles snapshot mode: Btrfs subvolume sources are
// copied from read-only snapshots, which are cleaned up afterwards.
func captureSnapshot(ctx StageContext) (result Result, err error) {
	c, m := ctx.Config, ctx.Manifest
	if err := validatePathPayloads(c, m, false); err != nil {
		return Result{}, err
	}
	tx := newSnapshotTransaction(c, m, func(path string) ([]string, error) {
		return dockerMountConflicts([]string{path}, nil, storage.MountConflictOptions{IncludeReadOnly: true})
	})
	defer runner.RunCleanup(&err, "Btrfs snapshot", tx.Cleanup)
	overrides, err := tx.Create()
	if err != nil {
		return Result{}, err
	}
	pathWriters, volumeWriters, err := dockerWriterMaps(m, ctx.ResolvedVolumes)
	if err != nil {
		return Result{}, err
	}
	unsnapshotted := map[string][]string{}
	for id, writers := range pathWriters {
		if _, ok := overrides[id]; !ok {
			unsnapshotted[id] = writers
		}
	}
	warnWriters(unsnapshotted, volumeWriters)
	paths, volumes := writerMethods(ctx, pathWriters, volumeWriters, overrides)
	return syncStage(ctx, syncOptions{
		overrides: overrides, pathMethods: paths, volumeMethods: volumes,
		pathWriters: pathWriters, volumeWriters: volumeWriters,
	})
}

// CaptureStage runs the capture function of ctx.Mode.
func CaptureStage(ctx StageContext) (Result, error) {
	handler, ok := modeHandlers[ctx.Mode]
	if !ok {
		return Result{}, errs.Runtime("unsupported consistency mode: %s", ctx.Mode)
	}
	return handler(ctx)
}
