// Package version holds the backupctl release version. It is its own leaf
// package because both cli (--version) and upgrade (newer-release check)
// need it.
//
// This constant is the single source of truth for the version. The release
// workflow refuses a vX.Y.Z tag that differs from it, and the built
// binary's --version output is checked against the tag. While the Python
// implementation still exists, tests/test_cli.py checks that
// homelab_backup.VERSION follows this constant.
//
// Allowed internal imports: none.
package version

// Version is the release version, without a leading "v".
const Version = "1.0.11"
