# Parity harness

This directory tests whether a `backupctl` implementation behaves like the
Python one. It treats `backupctl` purely as an executable and has two parts:

- **CLI scenarios** (`scenarios/*.yaml` → `golden/*.txt`). Each one runs a
  command line in a prepared sandbox, with fake external tools, and records
  what the command did.
- **Golden fixtures** (`fixtures/*.json`). Table-driven cases for pure logic,
  computed by Python, that a Go test can load directly.

Everything runs in one throwaway container, `parity/Dockerfile`, as root.
That way the sandbox can sit at the real paths backupctl insists on:
`/etc/homelab-backup`, `/var/lib/homelab-backup`, `/run/homelab-backup` and
`/srv/parity`. Both implementations run through the same entry script,
`harness/entry.sh`, in the same environment.

## Commands

| Command | What it does |
|---|---|
| `parity/run.sh record [NAME...]` | Record goldens from Python. |
| `parity/run.sh verify [NAME...]` | Verify Python against the goldens. |
| `parity/run.sh verify --binary PATH [NAME...]` | Verify any Linux binary. |
| `parity/run.sh fixtures` | Regenerate `fixtures/*.json`. |
| `parity/run.sh check-fixtures` | Regenerate the fixtures and diff them against the checked-in files. |
| `parity/run.sh list` | List the scenarios. |
| `parity/run.sh shell` | Open a container shell. |

`--binary` must be a static Linux executable for the Docker server's
architecture (`docker version --format '{{.Server.Arch}}'`).

After a verify, `parity/out/` holds each scenario's actual normalised output
and its raw stdout/stderr. Inside a root container that already has the tree
at `/w`, run `PARITY_CONTAINER=1 sh /w/parity/harness/entry.sh scenarios
verify --impl /path/to/backupctl`. The runner refuses to start without
`PARITY_CONTAINER=1`, because it rewrites `/etc/homelab-backup` and `/tmp`.

## What a scenario records

The golden file is plain text with these parts:

1. **Exit code.**
2. **Every external tool call, in order:**
   - argv and cwd;
   - uid:gid, plus supplementary groups for action and installer calls;
   - environment differences from the environment backupctl started with
     (`+KEY=value` added or changed, `-KEY` removed);
   - for every `/proc/self/fd/N` argument, the object the fd points at in
     the child;
   - trees recorded by fake effects. Example: what `restic backup` was
     handed, which is the staging layout plus `_meta/inventory.json` and
     `_meta/backup.yaml`.
3. **HTTP requests seen by the stub:** method, URL, Content-Type and body.
4. **Selected stdout and stderr lines, kept as separate streams:**
   - lines starting with `ALERT:`, `SKIP:`, `WARNING:`, `ERROR:` or `+ `
     (command echoes, including `+ [backup.before 'x' as 0:0]`);
   - JSON lines (status);
   - `... FAILURES` / `VALIDATION FAILED` headers and `  - ` summary items;
   - extra per-scenario regexes (`capture:`).

   Other free-form text, such as argparse usage or tracebacks, is not
   compared.
5. **The files under the sandbox roots afterwards:** type, mode, owner and
   path for every entry; content for regular files up to 16 KiB. Entries
   identical to the state before the run are printed as `(unchanged)` with no
   content. Removed entries are printed as `deleted:`. Leftover `/tmp`
   entries are listed.

## Fake tools and real tools

These are fakes, copies of `harness/fake.py` installed in `/usr/local/sbin`,
which is first in backupctl's fixed PATH:

- `restic`, `rclone`, `docker`, `btrfs`, `systemctl`, `journalctl`,
  `findmnt` and `du`. A real restic, Docker daemon or Btrfs filesystem
  cannot be used hermetically, and the outcomes must be scriptable.
- `/usr/local/bin/parity-action`, used as the command in manifest actions.
  It logs its identity and environment.

`rsync` is real. The fake logs the call and then execs `/usr/bin/rsync`, so
filters, `--delete`, hard links, FIFOs, numeric ownership and the
`/proc/self/fd/N` source paths all act on real trees. Real `bash` runs the
action scripts and hooks.

Fake rules are listed in `fakes:` and matched by `tool`, `prefix`,
`contains`, `regex` and an optional `times` limit. The scenario's own rules
are tried first, then the file defaults, then the built-in defaults in
`runner.py:default_rules`. A rule can set `exit`, `stdout`, `stderr`,
`stdout_arg`, `stdout_repeat` and `stdout_suffix`, and run these effects:

| Effect | What it does |
|---|---|
| `record_tree` | Records a tree into the golden. |
| `copy_tree` | Copies a named scripted tree. |
| `copy_path` | Copies a path; `snapshot -r` uses it with the passed fd. |
| `mkdir`, `remove`, `write` | Create a directory, delete a path, write a file. |

An effect's location is one of: `cwd`, `option:--target`, `bind:/dst`,
`arg:N`, or an absolute path.

## Seams: HTTP, clock, root, mounts

None of these needs a code seam.

- **HTTP.** `entry.sh` creates a throwaway CA, adds it to the system trust
  store (`update-ca-certificates`) and serves HTTPS on 127.0.0.1:443.
  `/etc/hosts` maps `hc-ping.com` and `github.com` to it. `localhost/ping/…`
  covers self-hosted healthchecks URLs. Upgrade scenarios generate a real
  release tarball and `SHA256SUMS` under
  `/flier268/homelab-backup/releases/latest/download/`.
- **Root and control paths.** Real root in the container. The tree is
  `chown -R 0:0` and `chmod -R go-w` on arrival. The sandbox follows the
  `install.sh` layout, and every file is created with an explicit mode and
  owner. Nothing lives under `/tmp`.
- **Mounts.** `/proc/self/mountinfo` is real (overlayfs).
  - `run.sh` mounts a fresh Docker volume at `/srv/parity-btrfs`. If the
    Docker host stores volumes on Btrfs (as on the dev machine), snapshot
    mode runs with a fake `btrfs`/`findmnt`.
  - Scenarios with `requires: btrfs` are reported as skipped on other hosts.
    Their goldens were recorded on a Btrfs-backed Docker host.
- **Clock.** There is no clock seam. State timestamps are templates relative
  to the real now (`{{now-3d}}`), and crons are chosen with wide margins.
  Exact cron and DST arithmetic is covered in `fixtures/schedule.json`.
- **Time zone.** `/etc/localtime` is Asia/Taipei (+08:00, no DST) and `TZ`
  is unset. Local-vs-UTC mix-ups therefore show up, and the zone is read the
  way Python reads it.
- **Environment.** backupctl runs under `env -i` with only `PATH`,
  `HOME=/root`, `LANG=C.UTF-8` and `PARITY_MARKER=1`. stdin is `/dev/null`
  and the cwd is `/`. `LANG` is set because CPython would otherwise inject
  `LC_CTYPE` into every child (PEP 538). `PARITY_MARKER` makes children that
  get a replaced environment (Compose, actions) visible as
  `-PARITY_MARKER`.

## Normalisation rules

All rules are in `harness/normalize.py` and applied line by line in this
order:

1. **ISO-8601 timestamps** become `<TS:shape offset>`, for example
   `<TS:sec.6+08:00>` or `<TS:min+00:00>`. Precision and offset are kept,
   so `Z` vs `+00:00`, dropped microseconds and naive timestamps still show
   as diffs.
2. **Runtime restore IDs** (`YYYYmmdd-HHMMSS-NNNNNNNNN`) become
   `<RESTORE_ID>`. Scripted IDs with an all-zero time part are kept.
3. **`/proc/self/fd/N`** becomes `/proc/self/fd/<FD>`. Go's `ExtraFiles`
   renumbers fds from 3. The fd's target is logged on a separate `fd:` line
   and is not normalised.
4. **Random temp-dir suffixes** `/tmp/homelab-backup-<kind>-XXXX` become
   `<RAND>`, and `/tmp/tmpXXXX` becomes `<TMP>`.
5. **Random 16-hex parts of atomic-write names** (`.name.<HEX16>.tmp`) and of
   `.backupctl-restore-<HEX16>` placeholders are replaced.
6. **Random 32-hex operation IDs** are replaced: Docker volume label
   `io.homelab-backup.operation=`, Btrfs journal `operation_id` and snapshot
   names `SERVICE-<HEX32>-SOURCE`.
7. **`last_duration_seconds`** becomes `<FLOAT>` or `<INT>`, keeping the
   number type. `held_seconds`, `last_success_age_seconds` and the
   `(Ns > ` in the stalled-lock ALERT become `<SECONDS>`.
8. **Free-space figures** from statvfs become `only <BYTES> is free` and
   `short by <BYTES>`. The estimate side is kept.
9. **The version** printed by `backupctl --version` becomes `<VERSION>`.

What the fake logs is also limited:

- `PWD` is dropped from environment diffs. Go's `exec.Cmd` sets it when
  `Dir` is set and Python does not; the cwd is logged separately.
- mtimes are never recorded.
- File sizes are shown only when the content is not shown.

## Adding a scenario

Add an entry to a `scenarios/*.yaml` file. The file's `defaults:` are merged
into each scenario:

- mappings are deep-merged;
- `state`, `files` and `trees` are merged one level deep, so each entry is
  replaced whole;
- `null` deletes a key;
- `fakes` and `http` are concatenated, with the scenario's own rules first.

Scenario keys:

| Key | Meaning |
|---|---|
| `name`, `description`, `command` | Identify the scenario and the command line to run. Command items must be strings: quote YAML 1.1 words such as `"off"`. |
| `config` | Merged over the base config. |
| `config_text` | Raw config text; `null` means no file. |
| `config_mode` | Mode of the config file. |
| `services` | A list of `{dir, manifest, compose, compose_model, running, files, dir_mode}`. |
| `files` | Absolute paths mapped to a string, or to `{type: file\|dir\|symlink\|fifo\|hardlink, content, mode, owner, target}`. |
| `state` | Service mapped to a JSON object or raw text. |
| `trees` | Named trees used by fake effects. |
| `setup_trees` | Copies a tree into the sandbox before the run. |
| `docker` | `{volumes: {name: inspect fields}, containers: {name: running}}`. |
| `restic_snapshots`, `restore_size`, `volume_du` | Fake restic and docker outputs. |
| `fakes`, `http`, `release` | Fake rules, HTTP stub rules, and the generated upgrade release. |
| `lock` | `{content}`: hold the global flock during the run. |
| `env` | Extra environment variables. |
| `remove_tools` | Fake tools to remove from PATH. |
| `bare` | Skip the `install.sh` directory layout. |
| `requires: btrfs` | Run only when `/srv/parity-btrfs` is a Btrfs mount. |
| `capture` | Extra stdout/stderr regexes to compare. |
| `expect_exit`, `expect_text` | Checked at record time so a scenario cannot silently test the wrong thing. |

Then run `parity/run.sh record NAME`, read the golden, and commit both
files.

## Golden fixtures

`fixtures/generate.py` imports `homelab_backup` inside the container and
writes one file per area:

- `config`, `manifest`: raw YAML text through the real loaders at real paths.
- `schedule`: durations; cron parse, previous and next, including DST grids
  for New York, Berlin, Lord Howe and São Paulo; due, retry, lateness and
  staleness.
- `state`, `inventory`, `restore_plan` (files mode, pure parts only),
  `security` (mountinfo parsing, path helpers, mount boundaries) and
  `common` (byte formatting, notification body truncation, URL and name
  checks, `retention_cmd`, rsync filter arguments).

Each file is `{"meta", "cases"}`.

- **`meta`** holds the generator versions (Python, PyYAML and libyaml,
  cronsim, pydantic, tzdata), the case format, the tags and the policy.
- **A case** is `{id, function, input, expected}`:
  - `ok: true`: `result` must match exactly after decoding the tags.
  - `ok: false`: carries `error_type`, `error` and `match`.
- **`match`** is one of:
  - `exact`: text composed by backupctl, including Python reprs such as
    `['x']`, must match byte for byte;
  - `prefix`: the message embeds PyYAML, json, cronsim, pydantic or OS text,
    so only `error_prefix` must match;
  - `outcome`: only the rejection must match.

  `error_type`, the Python class, is informational only.
- **Tags:**
  - `$datetime` is a UTC instant plus zone. Build the input as that instant
    in that zone, which fixes the fold.
  - The others are `$naive`, `$date`, `$float` (repr, including
    `inf`/`nan`), `$map` (non-string keys such as YAML's `on:` → `True`),
    `$tuple`, `$bytes` and `$set`.
