// Package alerting will replace homelab_backup/alerting.py.
//
// Healthchecks pings. notification_url reads the global config mapping; see
// the types proposal in docs/go-port/NOTES.md.
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: errs, runner, security, shlex, stdio.
package alerting
