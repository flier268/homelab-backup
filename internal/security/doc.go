// Package security holds the filesystem safety checks.
//
// Mount checks (mountinfo parsing, nested-mount refusal), control files and
// directories (owner and mode policy, no symlink in any component), the
// fd-pinned walkers for payload data (per-component openat with
// O_DIRECTORY|O_NOFOLLOW from "/"; os.Root is not used because it follows
// symlinks inside its root, and openat2 because of its kernel floor), atomic publication (temporary file,
// fsync, renameat/linkat, fsync of the parent) and Docker mount-user
// checks. RemediableValidationError lives in package errs.
//
// Descriptors are plain ints owned by the caller: close them with
// unix.Close and pass them to children through runner.Options.PassFDs.
// Every descriptor is opened O_CLOEXEC.
//
// OS errors are wrapped *os.PathError / *os.SyscallError values; errs.Is
// classifies them by errno (NotFound, Exists, ...).
//
// The geteuid() != 0 relaxations (which let the checks run as an
// unprivileged user in tests) go through the geteuid test seam;
// production runs as root.
//
// Allowed internal imports: errs, runner, shlex, stdio.
package security
