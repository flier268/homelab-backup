// Package restic prepares the environment for restic and clears stale
// restic locks.
//
// Env builds the environment handed to restic (and rclone, for rclone:
// repositories) after validating the credential files as protected control
// files. Any restic backend works: rclone_config is used only when set, and
// repository_env_file supplies backend credentials such as S3 keys. ClearStaleLocks runs
// plain "restic unlock" once the global lock is held.
//
// Allowed internal imports: errs, runner, security, stdio, types.
package restic
