// Package security will replace homelab_backup/security.py.
//
// Mount checks, control files, fd-pinned path walking (per-component
// O_NOFOLLOW, see PLAN.md "Path walking"), atomic writes, Docker mount-user
// checks. RemediableValidationError is already in package errs. Where Python
// calls subprocess.run directly (no "+" line) use runner.Options{Quiet:
// true}; where Python takes a run= parameter take a runner.Func parameter.
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: errs, runner, shlex, stdio.
package security
