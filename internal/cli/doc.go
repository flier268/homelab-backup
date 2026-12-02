// Package cli replaces homelab_backup/cli.py: argument parsing, dispatch,
// the global-lock loop and the exception-to-exit-code mapping of cli.main
// (see docs/go-port/CONVENTIONS.md, "Errors and exit codes"). cmd/backupctl
// calls HandleInterrupt and Main.
//
// The hidden "config-ops" subcommand forwards its arguments to
// configops.Main, replacing "python -m homelab_backup.config_ops".
//
// Allowed internal imports: backup, config, configops, docs, errs, lock, maintenance, restore, runner, stdio, types, upgrade, version.
package cli
