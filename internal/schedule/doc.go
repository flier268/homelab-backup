// Package schedule parses durations and cron expressions, finds the
// previous and next cron occurrence, and validates a manifest's schedule.
//
// cron.go implements cron matching with the semantics of cronsim 2.7, which
// earlier releases used, including forward and reverse iteration and the
// Debian-cron handling of DST transitions. walltime.go models a wall-clock
// time with a zone and a fold flag (which side of a DST overlap), which that
// algorithm depends on. ValidateSchedule reads the raw manifest mapping
// (types.ServiceManifest).
//
// Production code never loads zone data by name: it reads /etc/localtime,
// which is self-contained, so the binary does not embed time/tzdata. Tests
// embed it themselves.
//
// Allowed internal imports: errs, types.
package schedule
