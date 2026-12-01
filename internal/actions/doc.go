// Package actions will replace homelab_backup/actions.py.
//
// Action runner: privilege drop, fixed environment, process group, timeout
// kill. Python uses subprocess.Popen here, not common.run, so this package
// has its own exec code. ActionTimeoutError is
// errs.NewKind("ActionTimeoutError", errs.RuntimeError).
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: errs, identity, runner, shlex, stdio.
package actions
