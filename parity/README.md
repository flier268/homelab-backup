# Parity harness

This directory tests whether a `backupctl` implementation behaves like the
Python one did. It treats `backupctl` purely as an executable and has two
parts:

- **CLI scenarios** (`scenarios/*.yaml` → `golden/*.txt`). Each one runs a
  command line in a prepared sandbox, with fake external tools, and records
  what the command did.
- **Golden fixtures** (`fixtures/*.json`). Table-driven cases for pure logic,
  computed by Python, that a Go test can load directly.

## Frozen reference data

The goldens and fixtures were recorded from the Python implementation. Go
reproduces every golden byte for byte (`record --binary` from the Go binary
writes identical files), and the Go tests load the fixtures directly. With
the Python implementation gone they are the regression reference for the Go
binary, maintained like this:

- **Goldens.** `verify --binary` must keep reporting 0 failed. A deliberate
  behaviour change is made by changing the code, re-recording the affected
  scenarios from the Go binary with
  `parity/run.sh record --binary dist/backupctl-linux-amd64 NAME...`,
  reviewing the golden diff like code, and committing the code, the scenario
  and the golden together. A diff you cannot explain is a regression, not a
  golden to update. `expect_exit` and `expect_text` are still checked at
  record time.
- **Fixtures.** `fixtures/generate.py` imports `homelab_backup` and cannot
  run any more; `fixtures` and `check-fixtures` stop with an error when the
  Python implementation is absent. The JSON files are edited only by hand,
  for a deliberate change, with the reason in the commit message.
- `record` and `verify` without `--binary` run the Python implementation and
  also stop with an error when it is absent. The harness itself
  (`harness/*.py`) is still Python and runs only inside the throwaway
  container, which installs its PyYAML from `requirements-harness.txt`.

Everything runs in one throwaway container, `parity/Dockerfile`, as root.
That way the sandbox can sit at the real paths backupctl insists on:
`/etc/homelab-backup`, `/var/lib/homelab-backup`, `/run/homelab-backup` and
`/srv/parity`. Both implementations run through the same entry script,
`harness/entry.sh`, in the same environment.

## Commands

| Command | What it does |
|---|---|
| `parity/run.sh verify --binary PATH [NAME...]` | Verify any Linux binary. |
| `parity/run.sh record --binary PATH [NAME...]` | Re-record goldens from a binary (see "Frozen reference data"). |
| `parity/run.sh record [NAME...]` | Record goldens from Python (only while it is in the tree). |
| `parity/run.sh verify [NAME...]` | Verify Python against the goldens (only while it is in the tree). |
| `parity/run.sh fixtures` | Regenerate `fixtures/*.json` (only while Python is in the tree). |
| `parity/run.sh check-fixtures` | Regenerate the fixtures and diff them against the checked-in files (only while Python is in the tree). |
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
3. **HTTP requests seen by the stub:** method, URL and Content-Type, plus
   whether there was a body and which subjects it names (see below).
4. **Selected stdout and stderr lines, kept as separate streams:**
   - lines starting with `ALERT:`, `SKIP:`, `WARNING:`, `ERROR:` or `+ `
     (command echoes, including `+ [backup.before 'x' as 0:0]`);
   - JSON lines (status);
   - `... FAILURES` / `VALIDATION FAILED` headers and `  - ` summary items;
   - extra per-scenario regexes (`capture:`).

   Other free-form text, such as argparse usage or tracebacks, is not
   compared. How each selected line is compared is in "Comparison levels".
5. **The files under the sandbox roots afterwards:** type, mode, owner and
   path for every entry; content for regular files up to 16 KiB. Entries
   equal to the state before the run are printed as `(unchanged)` with no
   content. Removed entries are printed as `deleted:`. Leftover `/tmp`
   entries are listed.

## Comparison levels

The harness checks behaviour, not text (`docs/go-port/PLAN.md`, "Parity
level: behaviour, not text"). Each part of the output is reduced to the form
below before the golden is written. Verify compares that form exactly, so
every rule here is either "exact" or a documented reduction.

| What | Compared as |
|---|---|
| Exit code | Exact. |
| Fake-tool calls | Exact, after the normalisation rules: argv, order, cwd, uid:gid and groups, env diff, fd targets, recorded trees. The one exception is `BACKUPCTL_FAILURE_REASON` (free text for `on_failure` actions): it becomes `+BACKUPCTL_FAILURE_REASON=<TEXT>`, or stays `+BACKUPCTL_FAILURE_REASON=` when empty. `BACKUPCTL_FAILURE_TYPE` stays exact, because scripts may branch on the Python class name. |
| `+ ` echo lines | Exact, after the normalisation rules. |
| `ALERT:` `SKIP:` `WARNING:` `ERROR:` lines | `PREFIX: [subjects]`. The prefix, the number of lines and their order per stream are compared. The text after the prefix is reduced to its subject keys. |
| `  - ` summary items | `  - [subjects]`. Presence, count, order and subjects. |
| `... FAILURES` and `VALIDATION FAILED` headers | `<summary header>`. Presence, count and position only. |
| `capture:` lines | `<capture I: REGEX> (GROUPS) [subjects]`. The index of the first scenario regex that matched, the text of its capture groups and the subjects. See the note below. |
| JSON lines on stdout (`status --json`, lock holder) | Parsed, masked (see below) and re-serialised with sorted keys on one line. Whitespace and key order are not compared. Lines that do not parse are compared as text. |
| JSON documents on disk | Same, printed with `indent=2`: files named `*.json` directly under a `state/` or `_meta/` directory. That covers state files, the Btrfs journal (`state/.SERVICE.btrfs-snapshots.json`) and `_meta/inventory.json` in staging trees and restores. `(unchanged)` is decided on type, mode, owner and the parsed data. |
| Other files, including `_meta/backup.yaml`, config, manifests and user data named `*.json` elsewhere | Byte-exact content, after the normalisation rules. |
| HTTP requests | Method, URL and Content-Type exact. The body becomes `body: <TEXT> [subjects]` or `body: (empty)`. |

**JSON masking.** These rules apply at any depth to the parsed data:

- `last_error` and `last_retention_error`: `null` stays `null`, `""` stays
  `""`, and any other string becomes `"<TEXT>"`. A non-string value is kept
  as it is, so a type change still shows.
- `last_duration_seconds`: a number becomes `"<INT>"` or `"<FLOAT>"`.
- `held_seconds` and `last_success_age_seconds`: an int becomes
  `"<SECONDS>"` and a float `"<SECONDS:float>"`.
- Everything else is compared as data. That includes number types (`1` is
  not `1.0`), `true` vs `1`, and `schedule_status`, which is the only place
  `status --json` reports the next, missed or retry time. Its timestamps are
  normalised like any other.

**Subject keys.** A free-form line is reduced to the sorted, de-duplicated
set of identifiers it mentions, so one `ERROR:` about service A cannot stand
in for one about service B. The identifiers come from the scenario inputs
only, never from the output:

- service IDs: each manifest's `service:`, the service directory names and
  the names in `state:`;
- action names from the manifests' `actions` (for example `dump-stopped`);
- the config `host_id`;
- every command argument after the subcommand that does not start with `-`
  (unknown service names, snapshot IDs, restore paths);
- any systemd unit name `homelab-backup*.service` or `.timer`.

Identifiers shorter than 3 characters are ignored. A match must be a whole
token: not preceded by a word character, `.` or `-`, and not followed by a
word character, `-` or `.word`. `demo` therefore matches in
`/srv/parity/services/demo/backup.yaml` but not in `demo-db` or `demox`.

**`capture:` lines pin wording.** A scenario regex such as
`'^Already up to date'` only matches if the implementation prints those
words. That is a deliberate check of a specific line, not part of the
general rule. If a Go message is reworded, relax the regex in the scenario
(for example to a capture group on the part that carries behaviour) and
re-record. Do not change the golden by hand.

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

All rules are in `harness/normalize.py`. They are applied line by line, in
this order, to the rendered golden text, after the reductions in "Comparison
levels":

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
   `(Ns > ` in the stalled-lock text become `<SECONDS>`. In JSON this is now
   done by the masking above, and the text rules only catch leftovers.
8. **Free-space figures** from statvfs become `only <BYTES> is free` and
   `short by <BYTES>`. The estimate side is kept. These appear only in
   message text, which is now reduced to subjects, so the rule rarely fires.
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
| `capture` | Extra stdout/stderr regexes to compare, as `<capture I: REGEX> (GROUPS) [subjects]`. Put the part that carries behaviour in a capture group, for example `(DUE\|skip)`. |
| `expect_exit`, `expect_text` | Checked at record time so a scenario cannot silently test the wrong thing. |

Then run `parity/run.sh record --binary dist/backupctl-linux-amd64 NAME`
(or `record NAME` while the Python implementation is still in the tree),
read the golden, and commit both files.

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

### Enforced level

`meta.enforcement` in every file holds the rule. Every case is enforced at
the **`outcome`** level:

- `ok` (accept or reject) must match;
- when `ok` is true, `result` must match exactly after decoding the tags.

Rejection text is not enforced: `error`, `error_prefix`, `error_type` and
`match` are kept for information. A Go port may word its errors however it
likes, but it must reject the same inputs. On accepted inputs, it must
return the same value. That includes returned strings such as
`due_status`'s `"next at 2026-07-15T03:00+08:00"`.

**Waived cases** have a non-empty `waived` list. Skip them. `generate.py`
tags a case when a plain YAML scalar in its input text (config `input.text`,
manifest `input.files`) resolves differently under PyYAML (YAML 1.1) than
under the YAML 1.2 core schema. The plan leaves those oddities to the Go
YAML library.

| Tag | Example |
|---|---|
| `yaml11-octal-int` | `010` is 8 in YAML 1.1, 10 in 1.2 |
| `yaml11-base60` | `1:30` is 90 |
| `yaml11-underscore-number` | `1_000` |
| `yaml11-binary-int` | `0b11` |
| `yaml11-date` | bare `2026-01-01` is a date |
| `yaml12-number-string` | `08`, `0o10`, `1e3` are strings in PyYAML, numbers in 1.2 |

Two YAML 1.1 behaviours are **not** waived, and a Go port must reproduce
them:

- `yes`/`no`/`on`/`off` (and `true`/`false`) are booleans;
- duplicate keys: the last one wins.

Waived counts: `config` 2 (`version-0o1`, `version-underscore`), `manifest`
11. No other area has waived cases.

## What a Go port has to pass

1. `parity/run.sh verify --binary ./backupctl-linux-ARCH` reports 0 failed.
   On a host whose Docker volumes are not on Btrfs, the 3 `requires: btrfs`
   scenarios are skipped; run them on a Btrfs host before calling it done.
2. A Go test loads every `fixtures/*.json` and, for each case without
   `waived`, checks `ok` and (when `ok`) `result` at the level in
   `meta.enforcement`.
3. Neither the goldens nor the fixtures are edited to make a port pass. If
   a difference is not behaviour, change the comparison rule in
   `harness/normalize.py` or `runner.py`, document it here, re-record (from
   Python while it existed; now with `record --binary`) and show that the
   mutation checks below still fail. The mutation checks were run against
   the Python code; after its removal, repeat them with wrappers around the
   Go binary or with a patched Go build.

**Mutation checks.** A comparison rule is only trustworthy if it still
catches real changes. These were run with `verify --binary` wrappers that
copy the Python code and apply one `sed`. Each wrapper exits 97 if its `sed`
did not apply.

| Mutation | Expected | Result |
|---|---|---|
| extra rsync flag `--sparse` | diff | 19 scenarios fail |
| extra state key `zz` | diff | 19 fail |
| `VALIDATION FAILED` exit 1 → 3 | diff | 21 fail |
| dropped `ERROR: Backup failed for X` line | diff | 9 fail |
| `last_error` text → `null` | diff | 13 fail |
| `ERROR:` naming `demox` instead of `demo` | diff | 11 fail (`ERROR: [demo]` → `ERROR: []`) |
| reworded `ERROR:` messages (`die()` and per-service backup failure) | no diff | 176 pass; the raw stderr of 52 scenarios shows the new wording |
| all `json.dumps` output with sorted keys | no diff | 176 pass |
| different `last_error` text | no diff | 176 pass |
| `BACKUPCTL_FAILURE_TYPE` gets an `X` suffix | diff | 3 fail |
| `BACKUPCTL_FAILURE_REASON` emptied | diff | 3 fail (`=<TEXT>` → `=`) |
| `BACKUPCTL_FAILURE_REASON` reworded (`why: ` prefix) | no diff | 176 pass |
