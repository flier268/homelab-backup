// Package manifest will replace homelab_backup/manifest.py, ServiceManifest
// and its nested types from homelab_backup/types.py (unless a types package
// is added).
//
// backup.yaml discovery and validation, compose helpers, the
// create_snapshot_if_unchanged shim.
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: errs, identity, runner, schedule, security, shlex, stdio.
package manifest
