# Findings from recording the Python behaviour

The parity goldens record what Python does today, including the items below.
The Go port reproduces all of them (rule 1 in `docs/go-port/PLAN.md`); fixing
any of them is a separate change made to both implementations or after cutover.

## Probable bugs

1. **Relative root in config escapes as an uncaught error.** A relative
   `staging_root` or `password_file` makes `_validate_root_separation` →
   `paths_overlap` → `lexical_absolute` raise `ValueError` that is not
   converted to `die()`. The CLI prints
   `ERROR: ValueError: path must be absolute: staging` plus the
   `BACKUPCTL_DEBUG` hint. Scenario `validate-config-relative-root`,
   fixtures `roots-relative-staging`, `roots-relative-password`.
2. **`~` in configured roots depends on HOME.** It is expanded with the
   process HOME and accepted (fixture `roots-tilde-staging`).
3. **An empty `records` argument is handled inconsistently.**
   `containing_mount(records=())` and `validate_mount_boundary(records=())`
   treat `()` as "not given" and read the real mountinfo, while
   `validate_data_mount_boundary` checks `is None` and uses the empty list.
4. **A Compose volume whose model entry is `{}` is "not found".**
   `actual_volume_name` checks truthiness instead of presence (scenario
   `backup-compose-volume-empty-definition`). Mostly latent: real Compose
   fills in `name`.

## Inconsistencies operators can see

5. **Mixed time zones in schedule reasons.** `retry at …` and
   `attempted at …` print UTC, while `due since`, `next at` and `missed`
   print local time (scenario `list-mixed`).
6. **ALERT lines can span several journal lines**: they embed the raw
   multi-line `last_error`; the ping body uses only its first line.

## Python-isms in stable output (Go must reproduce these)

7. **Exception class names** in state `last_error`
   (`"CommandError: command failed with exit code 7"`), in
   `BACKUPCTL_FAILURE_TYPE`, in `ERROR: … cleanup also failed: RuntimeError: …`,
   in the `cli.py` catch-all `ERROR: <Class>: …`, and in
   `WARNING: notification delivery failed: HTTPError`.
8. **Library text**: urllib's `HTTP Error 404: Not Found`, cronsim's
   `Bad day-of-month`, PyYAML parser messages in config and manifest errors.
9. **Python reprs** in messages: sorted lists like `['alpha', 'zeta']`,
   `'name'` quoting, `[True]` for a YAML `on:` key.
10. **Formatting**: `shlex.quote` quoting in `+` echoes, `json.dumps`
    spacing in `status`, `indent=2` plus trailing newline in state and
    inventory files, `isoformat()` timestamps with microseconds and offset.

## YAML 1.1 behaviour (PyYAML `safe_load`) to reproduce

- **Booleans**: yes/no/on/off/true/false in lower, Capitalised and UPPER
  spellings. `y` and `n` are not booleans.
- **Integers**: `010` is octal 8; `0x1F` hex; `0b11` binary; `1_000` is
  1000; `+1` is 1; `1:30` is base-60 (90); `1000:1000` stays a string;
  `08` and `0o10` are strings.
- **Keys**: `on:` and `yes:` keys become `True`; `mode: off` reports
  `invalid consistency.mode False`.
- **Dates**: `2026-01-01` becomes a date.
- **Structure**: duplicate keys, last wins; empty and comment-only
  documents load as `{}`; multi-document streams are an error; anchors,
  aliases and `<<` merges work; tab indentation is an error; BOM and CRLF
  are fine.

## Not bugs, noted for the port

- Live and snapshot modes run `docker ps -q` and `docker inspect` once per
  source plus once per service; the order is in the goldens.
- A snapshot reported writable is left on disk with its journal entry and
  automatic deletion is refused, by design.
- `cleanup-restores` prints `Removed N restore artifact(s).` before the
  failure summary.

## Not covered by the harness

Interactive TTY paths, blocking lock waits, Docker rebuild restores and
mid-restore rollback, GitHub's redirect to its object host during upgrade,
the `docs` success path, the installed-release launcher, exit code 130 on
interrupt, and `config_ops`.
