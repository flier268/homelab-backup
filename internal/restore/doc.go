// Package restore replaces homelab_backup/restore.py,
// homelab_backup/restore_apply.py, homelab_backup/restore_inventory.py and
// homelab_backup/restore_plan.py.
//
// Restore inventory authorisation (inventory.go), the restore plan
// (plan.go), applying a downloaded restore with rollback (apply.go) and the
// restore, apply, cleanup-restores and delete-snapshot commands
// (restore.go).
//
// Allowed internal imports: actions, config, errs, inventory, lock, manifest, restic, runner, security, shlex, stdio, storage, types.
package restore
