# Go port notes

This file records deliberate deviations, open parity items and layout
proposals. Behaviour changes are out of scope (`PLAN.md` rule 1). Add entries
here instead.

## Deliberate deviations (phase 0a, `internal/runner`)

- **Invalid UTF-8 in captured output** is kept as raw bytes. Python's
  `text=True` raises `UnicodeDecodeError` and the command crashes.
- **The `+ cmd` line is written unbuffered.** Python's stdout is
  block-buffered when it is a pipe, so under systemd the line could appear in
  the journal after the child's own output. Go keeps the order.
- **fd numbers.** The `+` line and `CommandError.Cmd` show `/proc/self/fd/N`
  with the parent's descriptor number, as Python does, and the child gets the
  renumbered path. Go and Python open different numbers of descriptors, so
  the parity harness has to normalise `/proc/self/fd/<n>` in recorded argv
  and output.
- **Environment order.** When `Env` is set it is passed sorted. Python passes
  dict order. Nothing depends on it.

## Open parity items

- **OS error text.** `errs.FromOS` and `errs.OSErrorFor` produce Python's
  `[Errno N] Strerror: 'path'`, with strerror approximated by capitalising
  Go's glibc-derived text. Python errors raised without an errno (for
  example `OSError('lease is not a protected regular file')`) must be built
  with `errs.New(errs.OSError, ...)` by the porting phase.
- **`TimeoutExpired` text** follows CPython's
  `Command '[...]' timed out after N seconds`. Fractional seconds are printed
  as Go's shortest float form.

## Layout proposals (not applied)

1. **`types.py` has no Go home.** Python keeps `GlobalConfig`,
   `ServiceManifest` and `BackupState` in a leaf module. In Go they cannot go
   into `config`/`manifest`/`state` without a cycle:
   - `schedule.validate_schedule` reads the manifest, and `manifest` imports
     `schedule`.
   - `alerting.notification_url` reads the global config, and `alerting` is
     a phase 1 leaf.

   Proposal: add a leaf `internal/types` package (structs only, no logic)
   once phase 1/2 decides how YAML is decoded (raw maps for validation
   messages, structs after validation). Until then, validation functions
   take the raw decoded mapping.
2. **`GlobalLock` cannot live in `cli`.** `backup`, `maintenance` and
   `restore` use `GlobalLock`, and `maintenance` uses `global_lock_holder`;
   `cli` imports all of them. `GlobalLock` also needs
   `security.ensure_control_directory`. Proposal: a new `internal/lock`
   package (imports `security`) with `GlobalLock` and `global_lock_holder`,
   ported together so the `pid=... started=...` format is defined once.
3. **`restic_env` and `clear_stale_restic_locks`** (`common.py`, both need
   `security`, used by `backup`, `maintenance` and `restore`). Proposal: a
   new `internal/restic` package (imports `runner`, `security`), or put them
   into `config`, which those packages already import.
4. **`load_yaml`** (`common.py`, used by `config` and `config_ops`) belongs
   in `config`, since `configops` already imports `config`. It must be ported
   with the YAML library decision.
5. **The `backupctl` launcher script** (release-root resolution, the
   `.lease` flock, helper image metadata, environment variables for the
   helper image and Dockerfile) has no package in the layout. Proposal:
   phase 6 ports it into `cmd/backupctl` or an `internal/launcher` package,
   because it is part of the release layout (`PLAN.md` rule 2).
6. **New leaves added in phase 0a**: `errs`, `stdio`, `shlex` and
   `version`, plus the test-only `layering` and `runner/runnertest`. Every
   package needs them, and `version` must be importable by both `cli` and
   `upgrade`, as `homelab_backup.VERSION` is in Python.

## Deviations recorded during phase 1

- **`run_as` names resolve from `/etc/passwd` only.** Python uses
  `pwd.getpwnam` (NSS). The static Go binary uses `os/user` without cgo,
  which ignores `/etc/nsswitch.conf`, so a user that exists only in LDAP,
  SSSD or systemd-homed is reported as `local user does not exist`. The
  numeric `"UID:GID"` form is unaffected.
- **`ParseDuration` overflow.** A number too large for int64 seconds is
  rejected immediately with `<field> is too large`; Python fails later.
- **Inventory integers beyond int64** in `uid`/`gid` are rejected; pydantic
  accepts them. Lone surrogate escapes in inventory JSON are accepted
  (replaced with U+FFFD); pydantic rejects them.
- **Actions change directory after switching user.** Go's `exec` applies
  the credential before `chdir`; CPython does the reverse. An action whose
  `run_as` user cannot enter the service directory (or a parent) fails to
  start in Go, where Python ran it.

## Deviations recorded during phase 5 (`internal/cli`)

- **SIGINT is delivered at the next blocking point.** Python raises
  `KeyboardInterrupt` wherever the main thread is. Go's signal handler only
  records the signal (`errs.Interrupt`). The blocking point in flight
  returns a `KeyboardInterrupt` error, which unwinds through the deferred
  cleanups like any other error, and `cli.Main` prints `ERROR: interrupted
  by user` and exits 130. Every cleanup that Python runs in a `finally`
  also runs in Go: the stop-mode restart, the hooks-mode after hook, the
  Btrfs snapshot transaction cleanup and the lock release. Handlers written
  as `except Exception` do not run in either implementation:
  - the failed-state save and on_failure actions of a backup (the state
    stays `running`);
  - restore apply's finally/on_failure actions, rebuild rollback and
    restart (an interrupted restore leaves the services stopped, in Python
    too).

  A SIGINT taken by no blocking point before a `runner.RunCleanup` becomes
  the error in flight there, so the cleanup's first command still runs.
  Blocking points:
  - **`runner.Run`** refuses to start a command while an interrupt is
    pending. During a command it does what `subprocess.run` does: it waits
    0.25 s for the child (which normally got the terminal's SIGINT too),
    SIGKILLs it, and does not reap it. The error is the interrupt whatever
    the child's exit status. A failed child waits up to 50 ms for a
    SIGINT that may still be on its way, because Go receives signals
    through a goroutine.
  - **Actions** wait 0.25 s and are then left running in their own
    session, unkilled and with no output echoed, as `communicate()` leaves
    them.
  - **Other points:** the `flock` wait, the lock retry sleep, y/N and
    selector prompts, and the alerting and upgrade HTTP requests (body
    reads included).

  The interrupt is delivered once; cleanup commands after it run normally.
  A second Ctrl-C interrupts the cleanup in flight and propagates, because
  `run_cleanup` catches only `Exception`.

  `errs.KindOf` reports `KeyboardInterrupt` for any chain that contains
  one, so wrappers cannot turn it into a catchable class. `notify`,
  `systemctl is-failed` and `restic unlock`, which return no error, record
  the interrupt again (`errs.KeepPending`) and stay silent.

  Remaining differences:
  - A SIGINT during Go-only work (file walks and copies done in-process,
    JSON or YAML work) takes effect at the next blocking point, or in
    `cli.Main` if there is none, so Go may do a little more work first.
  - An interrupt during `flock` leaves the blocked goroutine and its
    descriptor behind until exit, as Python leaks the handle.
  - Every failing command waits up to 50 ms longer (the SIGINT race
    window above), including probes such as `systemctl is-failed` and
    `docker inspect`, which normally fail.
  - SIGTERM is not handled in either implementation. The default action
    kills the process with no cleanup, as when systemd stops a unit or
    `TimeoutStartSec` expires; the units set no `KillSignal`.
- **`BACKUPCTL_DEBUG=1`** prints the wrapped causes and notes of the error
  instead of a Python traceback; the exit status stays 1.
