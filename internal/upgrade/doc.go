// Package upgrade replaces homelab_backup/upgrade.py.
//
// Self-upgrade from the latest stable release: SHA256SUMS names the archive
// and its digest, the archive is downloaded and verified, unpacked by a
// short strict extractor (extract.go) that replaces tarfile's "data" filter and handed to the
// install.sh it contains. UpgradeError is errs.NewKind("UpgradeError",
// errs.RuntimeError).
//
// Allowed internal imports: errs, runner, shlex, stdio, version.
package upgrade
