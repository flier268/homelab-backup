// Package backupstate will replace homelab_backup/backup_state.py, BackupState
// from homelab_backup/types.py (unless a types package is added).
//
// Per-service backup state JSON, including the last_snapshot_fingerprint /
// last_snapshot_context shims. config is allowed for the GlobalConfig type
// (Python: types.py).
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: config, errs, manifest, runner, schedule, security, shlex, stdio.
package backupstate
