// Package backup replaces homelab_backup/backup.py: BackupOne (one
// service: state, staging, restic commit and the post-commit steps),
// CmdBackup, CmdInit, CmdValidate and RetentionCmd.
//
// BackupOne records state "running", stages the service, commits the stage
// with "restic backup . --host H --tag service:S" and marks "success".
// Nothing reaches restic unless the whole stage was built. A failure before
// the commit runs the on_failure actions (phase "staging" or "restic"),
// removes the partial stage and records "failed"; their own failures only
// add notes to the error. After the commit the stage is removed, on_success
// runs and the state is saved; each failure there runs on_failure (phase
// "cleanup", "on_success" or "state"), and the first one is returned with
// the others as notes, while the state still says "success".
//
// Python's BackupDependencies is replaced by package-level variables (see
// seams.go). capture is imported for CheckBackupSpace, which Python's
// backup.py reaches through staging; lock and restic hold GlobalLock and
// restic_env / clear_stale_restic_locks from common.py. stdio is also used
// by the tests.
//
// Allowed internal imports: actions, backupstate, capture, errs, identity, lock, manifest, restic, runner, security, staging, stdio, storage, types.
package backup
