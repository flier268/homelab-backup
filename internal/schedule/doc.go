// Package schedule will replace homelab_backup/schedule.py.
//
// Durations, cron previous/next with cronsim semantics, schedule validation.
// validate_schedule reads the raw manifest mapping and cannot import
// manifest (manifest imports schedule); see the types proposal in
// docs/go-port/NOTES.md.
//
// Not ported yet; this file fixes the package boundary only.
//
// Allowed internal imports: errs, runner, shlex, stdio.
package schedule
