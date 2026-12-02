// Package maintenance implements the operator and timer commands.
//
// Each command is a Cmd function taking the loaded config and, where it has
// flags, a small args struct. They return nil on success, a
// *runner.CommandError when restic fails (the CLI exits with its status), or
// an errs.Exit error (see below); other errors are ordinary failures that the
// CLI reports as "ERROR: ..." with status 1.
//
//	CmdList          exit status 1 after "LIST FAILURES"
//	CmdStatus        exit status 1 after "STATUS FAILURES" or for an invalid
//	                 --max-age; exit status StaleExitCode (2) when a service
//	                 is stale or the global lock is stalled
//	CmdNotifyFailure always nil; the CLI prints the ALERT line first through
//	                 PrintUnitFailureAlert and sets AlertPrinted
//	CmdRunDue        exit status 1 after "SCHEDULED BACKUP FAILURES"; a busy
//	                 lock prints SKIP and returns nil
//	CmdSnapshots     restic's CommandError
//	CmdMaintenance   exit status 1 after "MAINTENANCE FAILURES"
//	CmdCheck         restic's CommandError
//	CmdUnlock        exit status 1 ("ERROR: another backupctl process is
//	                 running") when the lock is held elsewhere
//
// The collaborators tests replace are package variables (run.go). Tests that
// replace them must not call t.Parallel().
//
// Allowed internal imports: alerting, backup, backupstate, btrfs, errs, lock, manifest, restic, runner, schedule, stdio, types.
package maintenance
