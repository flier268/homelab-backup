// Package schedule replaces homelab_backup/schedule.py.
//
// Durations, cron previous/next with cronsim 2.7 semantics, schedule
// validation. cron.go is a direct port of the parts of the Python library
// cronsim that schedule.py uses (CronSim, forward and reverse iteration, the
// Debian-cron DST handling); pytime.go models the Python aware datetime
// (wall clock, zone, PEP 495 fold) that cronsim's algorithm depends on.
// validate_schedule reads the raw manifest mapping (types.ServiceManifest).
//
// Production code never loads zone data by name: like Python it reads
// /etc/localtime, which is self-contained, so the binary does not embed
// time/tzdata. Tests embed it themselves.
//
// Allowed internal imports: errs, types.
package schedule
