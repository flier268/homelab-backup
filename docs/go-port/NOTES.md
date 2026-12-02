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

## Decisions recorded during phase 6 (packaging)

- **No launcher script.** `/usr/local/sbin/backupctl` is a symlink straight
  to `releases/release.X/backupctl`, not through `current`. A process that
  starts while `install.sh` runs resolves either the old release or the new
  one, never a half-switched `current`, so the switch from a Python launcher
  to the Go binary has no failure window. `install.sh` replaces the symlink
  atomically before it switches `current`.
- **The binary pins its own release** (`internal/launcher`). When the
  resolved executable is `releases/release.[A-Za-z0-9]+/backupctl`, it takes
  `LOCK_SH` on that release's `.lease` for its whole life, validates
  `volume-helper-image` (owner root or the euid, not group/other writable,
  `O_NOFOLLOW`, keys a subset of `tag`/`image_id`, tag
  `homelab/volume-rsync:release.*`), and sets the
  `HOMELAB_BACKUP_RELEASE_*` variables the Python launcher set, overwriting
  inherited values. The helper Dockerfile variable is set only when the
  release has the Dockerfile, so the pruned-image rebuild works as before.
  Any other path is a development run (`dist/`, `go run`) and the
  environment is left alone. `current` is never read, so a binary that
  outlives an upgrade keeps its own release and lease, as the Python
  launcher's re-exec did.
- **Binary selection.** A release archive ships
  `dist/backupctl-linux-{amd64,arm64}`; `install.sh` maps `uname -m`
  (`x86_64`, `aarch64`) and refuses anything else. A Git checkout (`.git`
  present) is always rebuilt with `scripts/go-test.sh build` into a
  temporary directory under the library root, because a `dist/` left from
  an earlier checkout would silently install old code. The chosen binary's
  `--version` must match `internal/version/version.go`.
- **Helper metadata is parsed in bash** in `install.sh` and `uninstall.sh`
  (`helper_tag_from_metadata`). It reads every format any release wrote:
  the Python installer's JSON with `tag` and `image_id`, and the tag-only
  form.
- **Config scripts call the binary only.** They pin the release once
  (`readlink -f current`, `flock -s` on its lease) and run
  `release/backupctl config-ops`. From a checkout without an installation
  they use `dist/backupctl-linux-<arch>` next to the script. The inline
  Python snippets became hidden `config-ops` commands: `copy-archive`,
  `copy-untrusted`, `remove-archive`, `create-archive`, `validate-archive`
  and `extract-archive`, with the same whitelist, 16 MiB member limit,
  CRC check and regular-file checks.
- **Extracted config files are created 0600 (directories 0700).** Python's
  `zipfile` extraction used the umask default. The files are written into
  a private 0700 workspace and copied into place with explicit modes, so
  only the intermediate copies are affected.
- **Release archive layout.** `scripts/build-release-archive.sh` writes the
  `git archive` tree under `homelab-backup-X.Y.Z/`, plus `GUIDE.html`
  (0644) and the two binaries in `dist/` (0755, owner 0:0), and a
  single-record `SHA256SUMS` as `internal/upgrade` expects. The release job
  uses no Python.
- **Version source of truth** is `internal/version/version.go`. The workflow
  rejects a tag that differs from it or from the binary's `--version`.
  `homelab_backup/__init__.py` must stay equal until Python is removed; a
  test checks this. `backupctl upgrade` installs only a strictly higher
  version, so the first Go release must be above 1.0.11 for a Python 1.0.11
  install to pick it up.
- **Parity image on Python 3.14.** Python 3.13+ sets `VERIFY_X509_STRICT`,
  which rejects the harness's stub CA without key usage, so `entry.sh` now
  adds `keyUsage=critical,keyCertSign,cRLSign`. 3.15 was not used because
  the locked `pydantic-core` has no cp315 wheel.
- **Helper image on Alpine 3.24** (`rsync~3.5`, `coreutils~9.11`). The
  `origin/master` tree pins `rsync~3.4`, which Alpine no longer has, so a
  fresh install of that tree fails to build its helper; the VM upgrade test
  patches that one line in the old tree.
- **`uninstall.sh` refused because a lease is held** has already stopped
  and disabled the timers. This is the existing behaviour and is kept.

## Behaviour fixes after 1.1.0

Both defects were inherited from the Python implementation and found by the
VM end-to-end test, which recorded them as `KNOWN` until these fixes.

- **Single-file path sources keep their xattrs.** The file is still staged
  with `rsync -aHAX --numeric-ids --copy-unsafe-links /proc/self/fd/N DST`
  from the pinned descriptor. rsync lists and reads xattrs with
  `llistxattr`/`lgetxattr` on the file-list name, which for this source is
  the `/proc/self/fd/N` magic link, so it read the link's own empty set,
  while content, stat and the ACL follow the link. Every non-ACL xattr was
  lost: `user.*`, and as root `trusted.*` and `security.*`. This was
  observed with rsync 3.2.8 (Ubuntu 24.04), 3.5.0 (Debian trixie) and
  3.5.2 (the helper image), and
  with `-L` or an ordinary symlink as well. A directory source is
  unaffected, because rsync names the files inside it by real path.
  `storage.copyFileXattrs` now copies the xattrs after rsync with
  `flistxattr`/`fgetxattr` on the pinned descriptor, onto the staged file
  rsync just created in the private stage (`lsetxattr`, no link following).
  It copies the names rsync `-X` copies for a file inside a directory:
  - everything but `system.*` as root (POSIX ACLs are `system.*` and come
    from `-A`);
  - `user.*` only without root;
  - never rsync's `user.rsync.%*` records.

  No path is resolved again, so the pinning is unchanged and the argv is
  unchanged. A source filesystem that cannot list xattrs (`ENOTSUP`, some
  FUSE or CIFS mounts) has nothing to copy and backs up as before. Restore rsyncs the restored file by its real path, so the
  attributes round-trip. Snapshots made before the fix simply lack those
  xattrs and restore as before.
- **Restored Compose control files keep the snapshot's mode and mtime.**
  `restore.publishControl` is the one place that publishes control files.
  It covers the deferred Compose and env file path sources in both
  existing and rebuild restores, and `--restore-manifest`. It publishes the
  Compose and env files with
  `security.AtomicCopyOptions{ProtectedSourceMode: true}`. The temporary
  file gets the opened source's mode masked with `0o755` (no group/other
  write, which control file validation refuses, and no setuid/setgid/sticky)
  and the source's mtime before it is renamed or linked into place. Owner
  and group are set to the process's effective IDs (root:root), so a setgid
  control directory cannot lend its group to a file that may now be
  group-readable. The claimed identity is unchanged,
  so the rebuild rollback still removes exactly the published files.
  The manifest stays `0600` with the publication time, as before. The
  snapshot's `_meta/backup.yaml` is written by staging's atomic copy (`0600`,
  backup time), so it carries no metadata of the live manifest to keep, and
  the manifest is the root of authorisation.
- No parity golden changed. No scenario has a single-file source with
  xattrs or a Compose file as a deferred path source, and
  `restore-replace-manifest` publishes only the manifest.

## Decisions recorded during phase 8 (single-file install)

- **One binary carries everything it installs.** The module-root package
  `homelabbackup` (`assets.go`) embeds `systemd/*.service`,
  `systemd/*.timer`, `Dockerfile.volume-rsync` and `config.yaml.example`.
  Only `internal/install` may import it (a layering test checks this).
  `GUIDE.html` is a pnpm build product and is not tracked, so it is embedded
  only with the build tag `embedguide` (`guide_embedded.go`); without the tag
  `guide_absent.go` leaves it nil. `scripts/go-test.sh build` adds the tag
  when `./GUIDE.html` exists and prints a NOTE otherwise;
  `HOMELAB_REQUIRE_GUIDE=1` turns a missing guide into an error. The CI
  `binaries` job downloads the tested guide artifact first and sets that
  variable. `backupctl install --help` ends with "This build embeds
  GUIDE.html." or says it does not, and installing a build without the guide
  warns that the release has no `backupctl docs`.
- **`backupctl install` is `install.sh`, `backupctl uninstall [--purge]` is
  `uninstall.sh`** (`internal/install`), step for step: the same APT
  packages through `apt-get update` and `apt-get install` (OS package
  behaviour is unchanged), the install lock (`O_TRUNC`, `LOCK_EX|LOCK_NB`),
  the release built in a `release.*` temporary directory, the helper image
  built from the release's Dockerfile with an empty context, inspected and
  smoke-tested with `rsync --version` under `--network none`, the release
  binary's `--version` checked, units and launcher published with `.next`
  files and renames, `previous` then `current` switched, the rollback of
  every shared asset on failure, and pruning that keeps releases with a
  held lease or unsafe metadata. The release binary is a copy of
  `/proc/self/exe`. Both commands skip the launcher's lease (`cli.
  ManagesReleases`), so an installed `backupctl uninstall` does not hold the
  lease it checks. SIGTERM and SIGHUP interrupt them like SIGINT, so the
  rollback runs.
- **`install.sh` stays as a shim.** `backupctl upgrade` of 1.1.0 (and of
  this release: the parity golden `upgrade-newer-release` records it) runs
  `/bin/bash install.sh` in the unpacked archive root, so every archive
  keeps a minimal `install.sh` that maps `uname -m` to
  `dist/backupctl-linux-<arch>` and runs its `install`. It refuses a Git
  checkout: build with `scripts/go-test.sh build` and run
  `dist/backupctl-linux-<arch> install`. The old installer rebuilt a
  checkout itself; that convenience is gone because the binary must embed
  the guide the developer chose to build. `internal/upgrade` is unchanged
  and still requires `install.sh` in the archive.
- **Release assets.** The archive and its single-record `SHA256SUMS` are
  unchanged, because the checksum parser of 1.1.0 accepts exactly one
  archive record. The bare `backupctl-linux-amd64` and
  `backupctl-linux-arm64` and their own `backupctl-SHA256SUMS` are new
  assets.
- **`backupctl config backup` and `backupctl config restore`** replace
  `backup-configs.sh`, `restore-configs.sh` and `config-ops-runtime.sh`
  with the same options, prompts, messages and exit codes, including 2 for
  usage, 75 for an uncertain publication and age's own status for a failed
  decryption. The steps that were hidden `config-ops` commands are function
  calls; only `copy-archive`, `publish-archive` and `remove-archive` remain,
  because they run as the output user through `runuser --user NAME --
  /proc/self/exe config-ops ...` (in-process when that user is the
  effective user). `--fail-after-publish` and the bundle fault-injection
  arguments became test seams.
- **The working directory replaces the script directory.** The scripts used
  their own directory (`ROOT_DIR`) as the Git repository, the output
  directory of timestamped archives and the base of the default restore
  archive `configs/homelab-backup-configs.zip.age`. The commands use the
  current directory for all three, and the invoking user falls back to its
  owner when `SUDO_USER` is unset.
- **Decryption output cap.** The scripts ran age under `ulimit -f 131072`.
  bash counts that in 1024-byte blocks, so the cap was 128 MiB, not the 64
  MiB a comment claimed. The Go code copies at most 128 MiB from age's
  stdout and kills age past that, returning 153 as bash did for SIGXFSZ.
- **Declining the push returns 0.** `backup-configs.sh` ended Git mode with
  `[[ $push == y ]] && git push`, so answering "no" made the script exit 1
  after a successful commit. The command exits 0.
- **Old extracted trees.** A 1.1.0 `backup-configs.sh` or
  `restore-configs.sh` run against a newer installed binary fails with a
  usage error, because the hidden commands it called are gone. Use the
  commands of the installed binary. A 1.1.0 `uninstall.sh` still works: the
  installed layout is unchanged.
- **Unchanged message.** `internal/storage` still tells the user to "rerun
  install.sh" when the helper image cannot be rebuilt; it is backup output
  and outside this phase. `backupctl install` is the current equivalent.
