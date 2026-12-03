// Package install implements "backupctl install", which turns the running
// binary into the active release, and "backupctl uninstall [--purge]", which
// removes every installed release again.
//
// The installed layout is the one internal/launcher documents. Install
// copies the running executable (/proc/self/exe) and the files embedded in
// the module root package (systemd units, helper Dockerfile, example
// config.yaml and, in release builds, GUIDE.html) into a new
// releases/release.XXXXXX, builds and smoke-tests that release's helper
// image, then publishes the units, the /usr/local/sbin/backupctl symlink,
// previous and current in that order, rolling every published step back
// when a later one fails. Afterwards it prunes releases that are neither
// current nor previous and whose .lease no process holds. Uninstall stops
// and disables the units, refuses while any release lease is held, and
// removes the units, launcher, releases and their helper images; --purge
// also removes the configuration, state and cache. Both serialise on the
// same install.lock (flock) as the shell scripts of 1.1.0 and earlier, and
// test leases with the same flock(LOCK_EX|LOCK_NB), so they interoperate
// with those releases.
//
// The module root package (github.com/flier268/homelab-backup) holds the
// embedded files; it is outside internal/ and imports nothing.
//
// Allowed internal imports: errs, runner, stdio, units, version.
package install
