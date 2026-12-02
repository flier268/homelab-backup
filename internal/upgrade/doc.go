// Package upgrade implements the self-upgrade from the latest stable
// release: SHA256SUMS names the archive and its digest, the archive is
// downloaded and verified, unpacked by a short strict extractor
// (extract.go) and handed to the install.sh it contains (the entry point
// every release archive provides, which releases up to 1.1.0 also run when
// upgrading). UpgradeError is errs.NewKind("UpgradeError",
// errs.RuntimeError).
//
// Allowed internal imports: errs, runner, shlex, stdio, version.
package upgrade
