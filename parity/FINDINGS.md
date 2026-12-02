# Findings from recording the Python behaviour

> Historical record, written while the Python implementation still existed.
> The Go binary has since replaced it; item 7 and its siblings say which
> parts of the Python text the harness still compares. File and function
> names below refer to the Python tree of that time.

The parity goldens record what Python does today, including the items below.
Whether the port has to reproduce an item depends on the parity level in
`docs/go-port/PLAN.md` ("Parity level: behaviour, not text") and on the
comparison rules in `README.md`. Behaviour is compared: exit codes, external
commands, accept/reject, on-disk data. Message wording is not. Fixing an item
is a separate change, made to both implementations or after cutover.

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

## Python-isms in output text

Python prints these today. The notes say which ones the harness still
compares.

7. **Exception class names** in state `last_error`
   (`"CommandError: command failed with exit code 7"`), in
   `BACKUPCTL_FAILURE_TYPE`, in `ERROR: … cleanup also failed: RuntimeError: …`,
   in the `cli.py` catch-all `ERROR: <Class>: …`, and in
   `WARNING: notification delivery failed: HTTPError`. `last_error` and the
   message lines are compared only as text present or absent (subjects for
   messages). `BACKUPCTL_FAILURE_TYPE` reaches failure actions through the
   environment and is compared exactly: scripts may branch on it, so the
   port keeps the Python class names. `BACKUPCTL_FAILURE_REASON` is compared
   only as empty or non-empty.
8. **Library text**: urllib's `HTTP Error 404: Not Found`, cronsim's
   `Bad day-of-month`, PyYAML parser messages in config and manifest errors.
   This appears only in message text and fixture error text, and neither is
   compared.
9. **Python reprs** in messages: sorted lists like `['alpha', 'zeta']`,
   `'name'` quoting, `[True]` for a YAML `on:` key. These appear in message
   text only.
10. **Formatting**:
    - `shlex.quote` quoting in `+` echoes. Echo lines are still compared
      exactly.
    - `json.dumps` spacing in `status`, and `indent=2` plus a trailing
      newline in state and inventory files. JSON is compared as parsed data.
    - `isoformat()` timestamps with microseconds and offset. The shape
      (precision, offset or naive) is still compared.

## YAML 1.1 behaviour (PyYAML `safe_load`)

Per the plan, YAML 1.1 booleans and last-wins duplicate keys are behaviour
that must match. The other YAML 1.1 number and date forms follow the Go
library. Fixture cases that depend on them carry a `waived` tag.

- **Booleans**: yes/no/on/off/true/false in lower, Capitalised and UPPER
  spellings. `y` and `n` are not booleans.
- **Integers**: `010` is octal 8; `0x1F` hex; `0b11` binary; `1_000` is
  1000; `+1` is 1; `1:30` is base-60 (90); `1000:1000` stays a string;
  `08` and `0o10` are strings. Octal, base-60, underscore, binary,
  `08`/`0o10` and `1e3` cases are waived.
- **Keys**: `on:` and `yes:` keys become `True`; `mode: off` reports
  `invalid consistency.mode False`.
- **Dates**: `2026-01-01` becomes a date. These cases are waived.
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
