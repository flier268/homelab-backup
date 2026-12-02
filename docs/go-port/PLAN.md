# Go port plan

> **Status: complete.** The Go binary is the only implementation; the Python
> implementation (`homelab_backup/`, the root `backupctl` launcher,
> `requirements.in`/`requirements.txt`) and its tests (`tests/`) have been
> removed. Their test cases were ported to Go (`internal/shelltest` for the
> scripts, units, Dockerfile and docs contract; opt-in `TestIntegration*`
> tests for Btrfs and Docker). The parity goldens and fixtures under
> `parity/` remain as frozen reference data (`parity/README.md`). This plan
> and `NOTES.md`/`CONVENTIONS.md` are kept as the record of how the port was
> done; references in them to Python files describe the tree at that time.
>
> **Current developer documentation:** `DEVELOPMENT.md` (conventions: tests,
> package boundaries, output, errors, fakes), `TESTING.md` (test suites, the
> parity harness, VM end-to-end tests) and `parity/README.md`. The part of
> `CONVENTIONS.md` that remains true was moved into `DEVELOPMENT.md`; the
> rest of it describes the porting process.

Port `backupctl` from Python to Go so hosts no longer need a Python runtime,
then use the single binary to simplify installation.

## Parity level: behaviour, not text (decided after phase 1)

Phase 1 showed that reproducing Python's output text byte for byte makes the
Go code about five times the size of the Python it replaces. The owner chose
behaviour parity instead. **This section overrides any later sentence in
this plan, in `CONVENTIONS.md`, in `parity/README.md` or in
`parity/FINDINGS.md` that asks for exact text.**

Must match Python:

- CLI surface: subcommands, flags, exit codes.
- Every external command: argv, order, working directory, environment
  additions, identity it runs as, and which fds it receives.
- Accept/reject decisions for config, manifest, state and inventory
  documents, including the retired-field shims.
- On-disk data that outlives one run or is read by the other
  implementation: key names, value types and meaning in state JSON and
  `_meta/inventory.json`; the staging layout; restic tags; the Btrfs
  journal. A file written by Go must load in Python and the reverse.
- Scheduling results (previous/next occurrence, due decisions).
- Which output lines carry the `ALERT:`, `SKIP:`, `WARNING:` and `ERROR:`
  prefixes, how many, and in what order, plus the `+ cmd` echo lines.
- YAML: booleans written as yes/no/on/off/true/false (any of the three
  PyYAML spellings) are booleans; duplicate keys, last wins. Other YAML 1.1
  oddities (octal `010`, base-60 `1:30`, bare dates) follow the Go library.

- `BACKUPCTL_FAILURE_TYPE` passed to `on_failure` actions keeps the Python
  class names (`CommandError`, `ActionTimeoutError`, `RuntimeError`,
  `ValueError`, ...), because user scripts may branch on it. This is the
  one place a kind name still leaves the process.
  `BACKUPCTL_FAILURE_REASON` is free text.

Free to differ:

- Wording of every message after its prefix. Write clear messages; do not
  imitate Python reprs, exception class names, `[Errno N]` formats, or the
  text of urllib, tarfile, pydantic, cronsim or PyYAML.
- Free-text fields such as `last_error` (keep it a string; no class-name
  prefix needed).
- JSON whitespace and key order in files and in `status` output.
- How a library-provided behaviour is achieved, as long as the outcome is
  the same: for example extracting an archive safely, or opening a browser
  with `xdg-open`. Prefer the short idiomatic Go solution.

Error *kinds* in `internal/errs` stay, because control flow and exit codes
depend on them; their names no longer appear in output.

## Rules for every phase

1. **Port behaviour 1:1.** No redesign, no feature changes, no "while I am
   here" cleanups. The parity harness cannot tell a bug from an intended
   change. Simplifications found along the way go in `docs/go-port/NOTES.md`.
2. **On-disk formats are fixed**: `config.yaml`, `backup.yaml`, per-service
   state JSON, `_meta/inventory.json`, `_meta/backup.yaml`, the staging
   layout, restic tags, the Btrfs snapshot journal, the release/lease layout
   under `/usr/local/lib/homelab-backup`. Existing deployments and existing
   snapshots must keep working.
3. **Retired-field shims carry over**: `create_snapshot_if_unchanged`
   (manifest), `alert.renotify_after` and `trusted_data_roots` (config),
   `last_snapshot_fingerprint` / `last_snapshot_context` (state).
4. **CLI is fixed**: same subcommands, flags, exit codes, and the same
   stdout/stderr lines that tests or systemd units depend on (`ALERT:`,
   `SKIP:`, `WARNING:`, `ERROR:` prefixes).
5. **Python stays on `master` and stays the released implementation until
   the cutover phase.** Go lands beside it. Deleting Python is a separate,
   explicitly confirmed step.
6. **Report honestly**: each task lists every Python test it did not port
   and why, and anything it could not verify.

## Known traps

- **fd numbering.** `exec.Cmd.ExtraFiles[i]` becomes fd `3+i` in the child.
  Every `/proc/self/fd/N` argument passed to rsync or btrfs must use the
  child's number, not the parent's.
- **YAML.** PyYAML implements YAML 1.1 (`yes/no/on/off` booleans, octal-like
  integers, duplicate keys last-wins). Pick a maintained Go library, and
  fixture-diff its results against Python for the config and manifest
  schemas.
- **Cron.** `schedule.py` needs previous and next occurrence with cronsim's
  DST and day-of-month/day-of-week semantics. Many Go cron libraries only
  give next. Fixture-diff against Python across DST transitions.
- **Path walking.** The code refuses a symlink in any path component from
  `/`. `os.Root` does not do this (it confines to a root but follows
  symlinks inside it). Use `openat2` with `RESOLVE_NO_SYMLINKS` only if the
  kernel floor is acceptable; otherwise keep the per-component
  `O_NOFOLLOW` walk as in `security.py::_walk_directories`.
- **Privilege drop for actions** (`identity.py`, `actions.py`): uid, gid,
  supplementary groups, fixed environment, process group and timeout kill.
- **Root vs non-root.** Several Python functions relax checks when
  `geteuid() != 0` so tests can run unprivileged. Keep the same split.

## Toolchain

- Go 1.27 (current stable at planning time: 1.27.4). `CGO_ENABLED=0`, static
  `linux/amd64` and `linux/arm64` binaries.
- The dev machine is macOS without Go; the code is Linux-only. Everything
  builds and tests through `scripts/go-test.sh`, which runs a pinned
  `golang` container as a non-root user and receives the tree over a tar
  pipe (bind mounts were unreliable on this machine).
- Dependencies: as few as possible; each one justified in the PR.

## Layout

```
go.mod
cmd/backupctl/main.go        thin entry point
internal/
  cli/            argument parsing, dispatch, global lock, exit codes
  runner/         exec wrapper (common.run), CommandError, fake-able
  security/       mounts, control files, fd-pinned path walking, atomic writes
  config/         global config load and validation
  schedule/       durations, cron previous/next
  identity/       account lookup, subprocess identity
  manifest/       backup.yaml discovery and validation, compose helpers
  inventory/      snapshot inventory models
  actions/        action runner
  backupstate/    per-service backup state (not `state/`: that name is gitignored)
  storage/        path/volume sync, estimates, docker helpers
  btrfs/          snapshot transaction and journal
  capture/        consistency-mode capture
  staging/        stage_service
  backup/         backup_one, init, validate
  restore/        inventory, plan, apply, commands
  maintenance/    list, status, run-due, notify-failure, maintenance, check
  alerting/       healthchecks pings
  upgrade/        self-upgrade
  docs/           open GUIDE.html
  configops/      config archive operations used by the shell scripts
parity/           black-box harness and golden fixtures (see below)
```

One Go package per Python module group, same dependency direction as the
Python import graph. No cycles.

Decisions taken after Phase 0a (see `NOTES.md` for the reasoning):

- `internal/types` (leaf): `GlobalConfig`, `ServiceManifest` and
  `BackupState` are named `map[string]any` types with typed accessor
  helpers, mirroring the Python dicts. Validation in Python inspects raw
  YAML values (`type(value) is not int`, unknown keys, retired keys,
  private `_path` / `_dir` entries) and its error messages are part of the
  contract, so raw maps are the most direct port. Do not introduce structs
  for these three during the port.
- JSON documents that Go loads, modifies and saves (state files, the Btrfs
  journal) must be decoded with `security.ReadJSON` (numbers stay
  `json.Number`) or into typed structs, never with a plain decode into
  `map[string]any`: the Python side requires some fields to be integers,
  and float64 loses precision above 2**53. Write with
  `security.AtomicWriteJSON`.
- `internal/lock`: `GlobalLock`, `global_lock_holder` and the retry
  constants from `common.py`. May import `security`.
- `internal/restic`: `restic_env` and `clear_stale_restic_locks` from
  `common.py`. May import `security` and `runner`.
- `load_yaml` goes in `internal/config` next to the YAML library choice;
  `manifest` imports it from there.
- Each new package gets a `doc.go` with its `Allowed internal imports:`
  line when the phase that ports it creates it; `internal/layering`
  enforces the line.

## Verification

Three layers; all three gate the cutover.

1. **Go unit tests** per package, ported from the matching `tests/test_*.py`
   cases.
2. **Parity harness** (`parity/`), black-box, language-neutral:
   - *Golden fixtures* for pure logic, generated by the Python
     implementation and checked in: config accept/reject with messages,
     manifest accept/reject, cron previous/next and due decisions, state
     load/save, inventory parsing, restore plans. Go must reproduce them.
   - *CLI scenarios*: run `backupctl` with fake `restic`, `rclone`, `rsync`,
     `docker`, `btrfs`, `systemctl`, `journalctl` on `PATH` that log argv
     and return scripted results. Record the argv sequence, exit code,
     key output lines and the state/inventory files written by Python;
     the Go binary must match.
3. **End-to-end on a real host** (cannot run on the dev Mac; the owner runs
   these): `vm-test.sh`, `tests/test_integration.py` equivalents on real
   Btrfs as root, and a cross-restore where a snapshot made by the Python
   version is restored by the Go version and vice versa.

## Phases

| Phase | Content | Parallel | Model |
|---|---|---|---|
| 0a | Toolchain script, `go.mod`, skeleton packages, `runner`, CI job | with 0b | Opus |
| 0b | Parity harness, fake tools, golden fixtures recorded from Python | with 0a | Opus |
| 1 | Leaves: `security`, `schedule`, `identity`, `inventory`, `alerting`, `upgrade`, `docs` | 4 agents | Opus for `security`, Sonnet for the rest |
| 2 | `config`, `manifest`, `actions`, `state`, `configops` | 3-4 agents | Opus for `actions`, Sonnet for the rest |
| 3 | `storage`, `btrfs`, `capture`, `staging`, `backup` | 3 agents | Opus |
| 4 | `restore` (inventory, plan, apply, commands) | 2 agents | Opus |
| 5 | `maintenance`, `cli`, full parity run | 2 agents | Sonnet, Opus for review |
| 6 | Packaging: release workflow builds both binaries; `install.sh` installs the binary; no venv, no pip | 1 agent | Sonnet |
| 7 | **Cutover (needs owner confirmation and the end-to-end gate):** delete `homelab_backup/`, Python tests, `requirements*` | 1 agent | Sonnet |
| 8 | Single-file install: embed systemd units, helper Dockerfile and `GUIDE.html`; `backupctl install` / `uninstall`; retire the shell scripts | 2 agents | Opus |

Between phases the integrator merges every branch into `go-port`, runs the
Go tests and the parity harness, and only then starts the next phase.

## Not in scope

- Any behaviour change, including the simplifications discussed for restore
  rollback state tracking.
- Removing support for symlink sources.
- The config editor (`docs/`), which stays as it is.
