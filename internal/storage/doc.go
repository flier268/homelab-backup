// Package storage will replace homelab_backup/storage.py.
//
// Path and volume sync, size estimates, Docker helpers. config is allowed
// for the GlobalConfig type (Python: types.py).
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: config, errs, manifest, runner, security, shlex, stdio.
package storage
