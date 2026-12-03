// Package restore implements the restore workflow: restore inventory
// authorisation (inventory.go), the restore plan
// (plan.go), applying a downloaded restore with rollback (apply.go) and the
// restore, restore apply, restore clean and snapshots delete commands
// (restore.go).
//
// Allowed internal imports: actions, config, errs, inventory, lock, manifest, restic, runner, security, shlex, stdio, storage, types.
package restore
