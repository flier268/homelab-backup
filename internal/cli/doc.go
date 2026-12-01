// Package cli will replace homelab_backup/cli.py: argument parsing,
// dispatch, the global-lock loop and the exception-to-exit-code mapping of
// cli.main (see docs/go-port/CONVENTIONS.md, "Errors and exit codes").
// cmd/backupctl calls Main.
//
// Phase 0a only implements --version; every other invocation reports that
// it is not implemented in the Go port yet.
//
// Allowed internal imports: backup, config, docs, errs, maintenance, restore, runner, shlex, stdio, upgrade, version.
package cli
