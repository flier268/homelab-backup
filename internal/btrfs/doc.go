// Package btrfs will replace homelab_backup/btrfs_snapshot.py.
//
// Btrfs snapshot transaction and journal. Python imports manifest lazily;
// the direction is the same. config is allowed for the GlobalConfig type.
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: config, errs, manifest, runner, security, shlex, stdio.
package btrfs
