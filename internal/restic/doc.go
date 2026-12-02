// Package restic prepares the environment for restic and clears stale
// restic locks.
//
// Env builds the environment handed to restic and rclone after validating
// the credential files as protected control files. ClearStaleLocks runs
// plain "restic unlock" once the global lock is held.
//
// Allowed internal imports: errs, runner, security, stdio, types.
package restic
