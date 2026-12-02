// Package backupstate handles the per-service state files under state_root
// and the scheduling decisions made from them (DueStatus,
// SuccessAgeThreshold, SuccessStaleness).
//
// State documents are types.BackupState maps decoded with security.ReadJSON,
// so numbers stay json.Number and survive load, modify and save unchanged.
// The file format is the one written by releases up to 1.0.x (Python): key
// names, value types and ISO-8601 timestamps with an offset. The retired
// last_snapshot_fingerprint and last_snapshot_context keys are dropped on
// load.
//
// Allowed internal imports: errs, manifest, schedule, security, types.
package backupstate
