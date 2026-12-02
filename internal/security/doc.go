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
// OS errors are wrapped *os.PathError / *os.SyscallError values; errs.Is
// classifies them by errno (FileNotFoundError, FileExistsError, ...).
//
// The geteuid() != 0 relaxations of the Python module are kept exactly
// (through the geteuid test seam); production runs as root.
//
// Allowed internal imports: errs, runner, shlex, stdio.
package security
