// Package tasks runs backupctl commands for the web UI.
//
// A task is a directory below Root named by its ID:
//
//	spec.json     what to run (Spec), written by the web server
//	output.log    stdout and stderr of the command
//	state.json    written by "web task-exec" when it starts (its PID)
//	cancel        present once a cancel was requested
//	result.json   written by "web task-exec" when the command exits
//
// The command line is never stored or accepted: Argv builds it from the
// closed set of Kinds and the validated Spec fields, both when the task is
// created and again in task-exec, which runs as root.
//
// Two executors start "backupctl web task-exec ID": Systemd (systemd-run, a
// transient unit that outlives a restart of the web server; cancel sends
// SIGINT to its whole cgroup) and Child (a child process group of the web
// server, for development and hosts without systemd).
//
// Allowed internal imports: errs, manifest, runner, security.
package tasks
