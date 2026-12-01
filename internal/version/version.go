// Package version holds the backupctl release version, the Go form of
// homelab_backup.VERSION (homelab_backup/__init__.py). It is its own leaf
// package because both cli (--version) and upgrade (newer-release check)
// need it, as in Python.
//
// Source of truth during the port: homelab_backup/__init__.py, because the
// release workflow checks the git tag against it and Python stays the
// released implementation until cutover. Bump both together;
// TestMatchesPython fails when they differ. At cutover this constant
// becomes the source of truth and the release workflow checks it instead.
//
// Allowed internal imports: none.
package version

// Version is the release version, without a leading "v".
const Version = "1.0.11"
