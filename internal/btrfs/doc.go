// Package btrfs replaces homelab_backup/btrfs_snapshot.py: the Btrfs
// read-only snapshot transaction of the "snapshot" consistency mode and its
// crash-recovery journal.
//
// A path source that is a Btrfs subvolume is snapshotted read-only into
// <anchor>/.homelab-backup-snapshots, where the anchor is the nearest
// protected parent on the same filesystem, and staged from there. Each step
// is journalled in <state_root>/.<service>.btrfs-snapshots.json before and
// after the btrfs command runs, so CleanupSnapshotState can finish or refuse
// an interrupted transaction on the next run. The journal is shared with
// the Python implementation.
//
// stdio is used by the tests only (runner.RunCleanup output).
//
// Allowed internal imports: errs, manifest, runner, security, stdio, types.
package btrfs
