// Package manifest replaces homelab_backup/manifest.py.
//
// backup.yaml discovery under services_root (Manifests, FindManifest,
// Manifest), validation (ValidateManifest and its sub-validators), service
// and Docker volume name rules, source_path and the protected-control
// overlap check, and the Compose helpers (ComposeCmd, ComposeRun,
// ComposeModel, ActualVolumeName). The retired create_snapshot_if_unchanged
// field is accepted and ignored. A manifest is a types.ServiceManifest:
// the raw mapping from config.LoadYAML plus the private _path, _dir and
// _relative_dir entries added by discovery.
//
// Commands that call docker go through the runner; their argv and
// environment are fixed (see ComposeCmd and ComposeEnv).
//
// Allowed internal imports: config, errs, identity, runner, schedule, security, stdio, types.
package manifest
