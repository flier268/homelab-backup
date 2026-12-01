// Package upgrade will replace homelab_backup/upgrade.py.
//
// Self-upgrade from the latest stable release. UpgradeError is
// errs.NewKind("UpgradeError", errs.RuntimeError).
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: errs, runner, shlex, stdio, version.
package upgrade
