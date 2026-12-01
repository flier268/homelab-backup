// Package restic replaces restic_env and clear_stale_restic_locks from
// homelab_backup/common.py.
//
// Env builds the environment handed to restic and rclone after validating
// the credential files as protected control files. ClearStaleLocks runs
// plain "restic unlock" once the global lock is held.
//
// Allowed internal imports: errs, runner, security, stdio, types.
package restic
