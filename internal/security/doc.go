// Package security replaces homelab_backup/security.py.
//
// Mount checks (mountinfo parsing, nested-mount refusal), control files and
// directories (owner and mode policy, no symlink in any component), the
// fd-pinned walkers for payload data (per-component openat with
// O_DIRECTORY|O_NOFOLLOW from "/", see PLAN.md "Path walking"; os.Root and
// openat2 are deliberately not used), atomic publication (temporary file,
// fsync, renameat/linkat, fsync of the parent) and Docker mount-user
// checks. RemediableValidationError lives in package errs.
//
// Descriptors are plain ints owned by the caller, as Python returns raw
// os.open descriptors: close them with unix.Close and pass them to children
// through runner.Options.PassFDs. Every descriptor is opened O_CLOEXEC.
//
// Path arguments are strings; results that Python returns as Path are the
// str() of that Path. Python's None for records= is a nil slice; see
// ContainingMount and ValidateDataMountBoundary for the difference between
// nil and empty that Python has.
//
// JSON written by AtomicWriteJSON must use *JSONObject for objects, so key
// order matches Python's dict order byte for byte; Go maps are refused.
//
// The geteuid() != 0 relaxations of the Python module are kept exactly
// (through the geteuid test seam); production runs as root.
//
// Allowed internal imports: errs, runner, shlex, stdio.
package security
