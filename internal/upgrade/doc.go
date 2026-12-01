// Package upgrade replaces homelab_backup/upgrade.py.
//
// Self-upgrade from the latest stable release: SHA256SUMS names the archive
// and its digest, the archive is downloaded and verified, unpacked with a
// port of tarfile's "data" extraction filter (extract.go) and handed to the
// install.sh it contains. UpgradeError is errs.NewKind("UpgradeError",
// errs.RuntimeError).
//
// Allowed internal imports: errs, runner, shlex, stdio, version.
package upgrade
