// Package cli implements the backupctl command line: argument parsing,
// dispatch, the global-lock loop and the mapping of errors to exit codes
// (see DEVELOPMENT.md, "Errors and exit codes"). cmd/backupctl
// calls HandleInterrupt and Main.
//
// The hidden "config-ops" subcommand forwards its arguments to
// configops.Main.
//
// "web ..." goes to web.Command the same way.
//
// The "inventory" subcommand prints treelist's directory listing for the
// config editor and needs neither root, config nor the lock.
//
// The "archive" subcommands also run before the root check, config and lock.
//
// Allowed internal imports: archive, backup, config, configops, errs, install, lock, maintenance, restore, runner, stdio, treelist, types, upgrade, version, web.
package cli
