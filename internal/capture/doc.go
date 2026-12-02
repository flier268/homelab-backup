// Package capture replaces homelab_backup/capture.py: the capture step of
// each consistency mode.
//
//   - files: best-effort copy of the path sources, no Docker.
//   - external: refuse while a container mounts a source writable, then copy.
//   - hooks: consistency.before, the external checks and copy, and
//     consistency.after even when before or the copy failed.
//   - stop: stop the running Compose services, require the project to be
//     stopped, copy, then start exactly the services that were running.
//   - live: copy while running; sources written by containers are recorded
//     as best-effort with their writers.
//   - snapshot: copy Btrfs subvolume sources from read-only snapshots (see
//     package btrfs), other sources as in live mode; the snapshot journal is
//     cleaned up afterwards.
//
// Every copy goes through storage.SyncPaths and storage.SyncVolumes, with a
// free-space check before the copy, before each source and after each
// phase. Cleanup steps (after hook, service restart, snapshot cleanup) run
// through runner.RunCleanup, so their failure never hides the capture
// error, and is returned when the capture itself succeeded.
//
// Allowed internal imports: btrfs, errs, manifest, runner, stdio, storage, types.
package capture
