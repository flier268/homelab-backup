// Package maintenance will replace homelab_backup/maintenance.py.
//
// list, status, run-due, notify-failure, maintenance, check, snapshots,
// unlock. security and config are allowed for restic_env, GlobalLock and the
// GlobalConfig type, which Python reaches through common.py and types.py.
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: alerting, backup, backupstate, btrfs, config, errs, manifest, runner, schedule, security, shlex, stdio.
package maintenance
