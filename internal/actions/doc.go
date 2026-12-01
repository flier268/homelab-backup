// Package actions replaces homelab_backup/actions.py: the user-declared
// actions of backup.yaml (actions.backup / actions.restore, or the legacy
// flat form), run as root or as another user.
//
// Python starts actions with subprocess.Popen, not common.run, so this
// package spawns them itself (exec.go); only the docker inspect queries of
// skip_if_not_running go through runner (run.go). An action:
//
//   - runs its command argv without a shell, or an inline script as
//     /bin/bash -euo pipefail -c <script>; the script body is never printed
//     and never part of an error;
//   - must pass ActionExecutable (absolute or found on the fixed PATH; for
//     root, a root-owned regular file not writable by group or others, in
//     root-owned directories with the same property up to /);
//   - runs in the service directory with identity.FixedEnvironment plus the
//     BACKUPCTL_* variables, and with the credential from
//     identity.SubprocessIdentity (setgroups to an empty list, setgid,
//     setuid in the child before exec);
//   - starts in its own session (start_new_session=True). On timeout the
//     whole process group gets SIGTERM, then SIGKILL two seconds later, and
//     the output collected so far is echoed before ActionTimeoutError;
//   - has its stdout and stderr captured; they are echoed after a success
//     or a timeout and carried in the CommandError after a non-zero exit.
//
// Known difference: Go's forkExec changes directory after dropping the
// credential; CPython's _posixsubprocess child_exec does it before (as read
// from the CPython source, not verified on a host). An action whose user cannot search the
// service directory fails to start here and ran in Python.
//
// Allowed internal imports: errs, identity, runner, shlex, stdio, types.
package actions
