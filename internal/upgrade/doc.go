// Package upgrade implements the self-upgrade from the latest stable
// release: VERSION names the release, SHA256SUMS holds the digests of the
// bare binaries, and the binary for this architecture is downloaded,
// verified, checked against VERSION with --version and run as
// `backupctl install`, which installs itself. Releases up to 1.3.1 upgraded
// through a tar.gz archive that is no longer published, so their upgrade
// fails and they are reinstalled from the bare binary. UpgradeFailed is
// errs.NewKind("UpgradeError", errs.Failed).
//
// Allowed internal imports: errs, runner, shlex, stdio, version.
package upgrade
