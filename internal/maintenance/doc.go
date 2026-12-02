// Package maintenance replaces homelab_backup/maintenance.py: the operator
// and timer commands.
//
// Each command is a Cmd function taking the loaded config and, where it has
// flags, a small args struct. They return nil on success, a
// *runner.CommandError when restic fails (the CLI exits with its status), or
// an errs.Exit error (see below); other errors are ordinary failures that the
// CLI reports as "ERROR: ..." with status 1.
//
//	CmdList          SystemExit(1) after "LIST FAILURES"
//	CmdStatus        SystemExit(1) after "STATUS FAILURES" or for an invalid
//	                 --max-age; SystemExit(StaleExitCode = 2) when a service
//	                 is stale or the global lock is stalled
//	CmdNotifyFailure always nil; the CLI prints the ALERT line first through
//	                 PrintUnitFailureAlert and sets AlertPrinted
//	CmdRunDue        SystemExit(1) after "SCHEDULED BACKUP FAILURES"; a busy
//	                 lock prints SKIP and returns nil
//	CmdSnapshots     restic's CommandError
//	CmdMaintenance   SystemExit(1) after "MAINTENANCE FAILURES"
//	CmdCheck         restic's CommandError
//	CmdUnlock        SystemExit(1) ("ERROR: another backupctl process is
//	                 running") when the lock is held elsewhere
//
// Python's mock.patch targets are package variables (run.go). Tests that
// replace them must not call t.Parallel().
//
// Allowed internal imports: alerting, backup, backupstate, btrfs, errs, lock, manifest, restic, runner, schedule, stdio, types.
package maintenance
