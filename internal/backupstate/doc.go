// Package backupstate replaces homelab_backup/backup_state.py: the
// per-service state files under state_root and the scheduling decisions
// made from them (due_status, success_age_threshold, success_staleness).
//
// State documents are types.BackupState maps decoded with security.ReadJSON,
// so numbers stay json.Number and survive load, modify and save unchanged.
// The file format is shared with the Python implementation: key names,
// value types and ISO-8601 timestamps with an offset. The retired
// last_snapshot_fingerprint and last_snapshot_context keys are dropped on
// load.
//
// Allowed internal imports: errs, manifest, schedule, security, types.
package backupstate
