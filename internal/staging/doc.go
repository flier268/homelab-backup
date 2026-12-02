// Package staging replaces homelab_backup/staging.py: StageService builds
// <staging_root>/<service> for one backup.
//
// Order: legacy-action warnings, manifest validation, recovery of a stale
// Btrfs snapshot journal, the overlap checks, then the stage is recreated
// empty (a symlink is refused, never followed). Before actions, Docker and
// source preflight, capture (package capture) and after actions follow; the
// finally actions always run once that far, and when something already
// failed their own failure is reported without hiding the first error. Only
// then is _meta written: backup.yaml copied verbatim and inventory.json
// (sources, consistency mode and guarantee, optional action failures,
// writers, Compose identity) validated through package inventory.
//
// stdio is used by the tests only.
//
// Allowed internal imports: actions, btrfs, capture, errs, inventory, manifest, runner, security, stdio, storage, types.
package staging
