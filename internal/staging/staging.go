package staging

import (
	"path/filepath"
	"slices"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/btrfs"
	"github.com/flier268/homelab-backup/internal/capture"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// Test seams for the collaborators that run commands or touch Docker and
// the disk. Tests that replace them must not call t.Parallel().
var (
	cleanupSnapshotState      = btrfs.CleanupSnapshotState
	ensurePrivateDirectory    = security.EnsurePrivateDirectory
	validateDockerEnvironment = storage.ValidateDockerEnvironment
	composeModel              = manifest.ComposeModel
	validateRuntimeSources    = storage.ValidateRuntimeSources
	resolvedVolumeSources     = storage.ResolvedVolumeSources
	ensureVolumeHelperImage   = storage.EnsureVolumeHelperImage
	composeIdentity           = storage.ComposeIdentityOf
	captureStage              = capture.CaptureStage
	runBeforeActions          = actions.RunBeforeActions
	runAfterActions           = actions.RunAfterActions
	runFinallyActions         = actions.RunFinallyActions
	atomicCopyFile            = func(source, target string) error {
		_, err := security.AtomicCopyFile(source, target, security.AtomicCopyOptions{})
		return err
	}
	atomicWriteJSON = security.AtomicWriteJSON
)

func str(v any) string {
	s, _ := v.(string)
	return s
}

// consistencyMode returns the consistency mode of m, "stop" by default.
func consistencyMode(m types.ServiceManifest) string {
	consistency, _ := m["consistency"].(map[string]any)
	if mode, ok := consistency["mode"]; ok {
		return str(mode)
	}
	return "stop"
}

// prepareStage validates, recovers the snapshot
// journal, refuses a stage overlapping the service directory or a path
// source, and recreates the stage empty.
func prepareStage(c types.GlobalConfig, m types.ServiceManifest) (stage, mode string, err error) {
	if err := manifest.ValidateManifest(m); err != nil {
		return "", "", err
	}
	// Recovery precedes every action even if the consistency mode changed.
	if err := cleanupSnapshotState(c, str(m["service"])); err != nil {
		return "", "", err
	}
	root := str(c["staging_root"])
	stage = filepath.Join(root, str(m["service"]))
	protected := []string{str(m["_dir"])}
	section, _ := m["sources"].(map[string]any)
	paths, _ := section["paths"].([]any)
	for _, item := range paths {
		source, _ := item.(map[string]any)
		protected = append(protected, manifest.SourcePath(m, source))
	}
	for _, target := range protected {
		overlap, err := security.PathsOverlap(stage, target)
		if err != nil {
			return "", "", err
		}
		if overlap {
			return "", "", errs.Invalidf("staging directory %s overlaps protected path %s", stage, target)
		}
	}
	if _, err := ensurePrivateDirectory(root, false); err != nil {
		return "", "", err
	}
	if _, err := ensurePrivateDirectory(stage, true); err != nil {
		return "", "", err
	}
	return stage, consistencyMode(m), nil
}

// buildStageContext builds the capture context: files mode needs no
// Docker; the other modes check the Docker environment, load the Compose
// model, check the sources (hooks may still create missing paths) and the
// helper image when there are volumes.
func buildStageContext(c types.GlobalConfig, m types.ServiceManifest, stage, mode string, allowLowSpace bool) (capture.StageContext, error) {
	ctx := capture.StageContext{Config: c, Manifest: m, Stage: stage, Mode: mode, AllowLowSpace: allowLowSpace}
	if !manifest.RequiresDocker(m) {
		return ctx, validateRuntimeSources(c, m, nil, false)
	}
	endpoint, err := validateDockerEnvironment()
	if err != nil {
		return ctx, err
	}
	model, err := composeModel(m)
	if err != nil {
		return ctx, err
	}
	if err := validateRuntimeSources(c, m, model, mode == "hooks"); err != nil {
		return ctx, err
	}
	resolved, err := resolvedVolumeSources(m, model)
	if err != nil {
		return ctx, err
	}
	if len(resolved) > 0 {
		if _, err := ensureVolumeHelperImage(c, endpoint); err != nil {
			return ctx, err
		}
	}
	identity := composeIdentity(m, model, resolved)
	ctx.ResolvedVolumes, ctx.Identity = resolved, &identity
	return ctx, nil
}

// guarantee returns the overall capture guarantee recorded in the
// inventory.
func guarantee(mode string, failures []actions.Failure, methods []string) string {
	switch {
	case mode == "files" || len(failures) > 0 || slices.Contains(methods, "best-effort"):
		return "best-effort"
	case len(methods) > 0 && !slices.ContainsFunc(methods, func(m string) bool { return m != "btrfs-snapshot" }):
		return "btrfs-snapshot"
	}
	return "quiesced-copy"
}

// writeStageMetadata writes _meta: backup.yaml is the
// manifest file copied verbatim (even when it is not a source), and
// _meta/inventory.json the validated inventory.
func writeStageMetadata(ctx capture.StageContext, captured capture.Result, failures []actions.Failure) (string, error) {
	var methods []string
	writers := []string{}
	add := func(present bool, method string, entryWriters []string) {
		if !present {
			return
		}
		if method == "" {
			method = "quiesced-copy"
		}
		methods = append(methods, method)
		for _, w := range entryWriters {
			if !slices.Contains(writers, w) {
				writers = append(writers, w)
			}
		}
	}
	for _, p := range captured.Paths {
		add(p.Present, p.CaptureMethod, p.Writers)
	}
	for _, v := range captured.Volumes {
		add(v.Present, v.CaptureMethod, v.Writers)
	}
	slices.Sort(writers)
	m := ctx.Manifest
	meta := filepath.Join(ctx.Stage, "_meta")
	if _, err := ensurePrivateDirectory(meta, false); err != nil {
		return "", err
	}
	if err := atomicCopyFile(str(m["_path"]), filepath.Join(meta, "backup.yaml")); err != nil {
		return "", err
	}
	relative, ok := m["_relative_dir"]
	if !ok {
		relative = filepath.Base(str(m["_dir"]))
	}
	paths, volumes := captured.Paths, captured.Volumes
	if paths == nil {
		paths = []storage.PathEntry{}
	}
	if volumes == nil {
		volumes = []storage.VolumeEntry{}
	}
	if failures == nil {
		failures = []actions.Failure{}
	}
	data := map[string]any{
		"version":                    1,
		"service":                    m["service"],
		"service_directory":          m["_dir"],
		"service_relative_directory": relative,
		"paths":                      paths,
		"volumes":                    volumes,
		"consistency": map[string]any{
			"mode":                     ctx.Mode,
			"guarantee":                guarantee(ctx.Mode, failures, methods),
			"optional_action_failures": failures,
			"writers":                  writers,
		},
	}
	if ctx.Identity != nil {
		data["compose"] = ctx.Identity
	}
	model, err := inventory.FromSnapshotData(data)
	if err != nil {
		return "", err
	}
	if err := atomicWriteJSON(filepath.Join(meta, "inventory.json"), model); err != nil {
		return "", err
	}
	return ctx.Stage, nil
}

// StageService builds the staging tree for m and
// returns its path. The finally actions run once the stage was prepared,
// also after a failure; their failure then only adds a note.
func StageService(c types.GlobalConfig, m types.ServiceManifest, allowLowSpace bool) (stage string, err error) {
	actions.WarnLegacyActions(m)
	stage, mode, err := prepareStage(c, m)
	if err != nil {
		return "", err
	}
	var failures []actions.Failure
	var ctx capture.StageContext
	var captured capture.Result
	err = func() (err error) {
		defer func() {
			finally := func() error {
				more, err := runFinallyActions(m)
				failures = append(failures, more...)
				return err
			}
			if err != nil {
				runner.RunCleanup(&err, "finally actions", finally)
			} else {
				err = finally()
			}
		}()
		more, err := runBeforeActions(m)
		if err != nil {
			return err
		}
		failures = append(failures, more...)
		if ctx, err = buildStageContext(c, m, stage, mode, allowLowSpace); err != nil {
			return err
		}
		if captured, err = captureStage(ctx); err != nil {
			return err
		}
		more, err = runAfterActions(m)
		failures = append(failures, more...)
		return err
	}()
	if err != nil {
		return "", err
	}
	return writeStageMetadata(ctx, captured, failures)
}
