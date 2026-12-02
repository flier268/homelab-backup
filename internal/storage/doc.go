// Package storage covers everything between the sources and the staging
// tree.
//
// Docker environment and helper-image checks, volume inspection, creation
// and identity, container-writer detection, the path-source policy, rsync
// filters, size estimates and the copies into the staging tree (SyncPaths,
// SyncVolumes), plus ComposeIdentity, Hooks and RunningServices.
//
// Path sources are opened once through security.OpenDataPath*, checked
// with security.ValidateSourceTree, copied by rsync through the pinned
// descriptor (/proc/self/fd/N in argv, the descriptor in
// runner.Options.PassFDs), re-verified afterwards and checked again for
// nested mounts. Every descriptor is closed on every path.
//
// The inventory entries returned by SyncPaths and SyncVolumes carry the
// JSON names and omission rules of _meta/inventory.json (see package
// inventory), so staging can pass them to inventory.FromSnapshotData.
//
// Where a caller could leave a value for the package to work out, it is
// explicit here: callers pass the resolved volumes and the Compose model.
//
// inventory is imported by the tests only, to check that the entries load
// as inventory models.
//
// Allowed internal imports: errs, inventory, manifest, runner, security, stdio, types.
package storage
