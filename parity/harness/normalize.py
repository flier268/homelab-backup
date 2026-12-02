"""Normalisation of recorded scenario output.

Every rule replaces a value that legitimately differs between runs (or
between Python and Go for reasons that are not behaviour) with a
placeholder that still keeps the *shape* of the value, so a format change
(``Z`` instead of ``+08:00``, dropped microseconds, float vs int) is still a
diff. Rules are applied line by line in this order; README.md lists them.
"""
import json
import re

_TS = re.compile(
    r'\b(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})'
    r'(?::(\d{2})(?:\.(\d{1,9}))?)?'
    r'(Z|[+-]\d{2}:\d{2})?'
)


def _timestamp(match):
    seconds, fraction, offset = match.group(6), match.group(7), match.group(8)
    if seconds is None:
        shape = 'min'
    elif fraction is None:
        shape = 'sec'
    else:
        shape = f'sec.{len(fraction)}'
    return f'<TS:{shape}{offset or "naive"}>'


RULES = (
    # 1. ISO-8601 instants: value replaced, precision and offset kept.
    ('timestamp', _TS, _timestamp),
    # 2. Restore IDs (time.strftime + nanoseconds) and their directories.
    #    Scenario-scripted IDs (20260101-000000-00000000N style, time part
    #    all zero) are left alone so it stays visible which one was used.
    ('restore-id', re.compile(r'\b(?!\d{8}-000000-0{8}\d\b)\d{8}-\d{6}-\d{9}\b'),
     '<RESTORE_ID>'),
    # 3. fd numbers: Python passes fds with their own number, Go's
    #    ExtraFiles renumbers from 3. What the fd points at is logged
    #    separately ("fd: ... -> target") and is not normalised.
    ('fd', re.compile(r'/proc/self/fd/\d+'), '/proc/self/fd/<FD>'),
    # 4. Random temp directory suffixes (tempfile / os.MkdirTemp).
    ('tempdir', re.compile(r'(/tmp/homelab-backup-[a-z]+-)[A-Za-z0-9_]+'),
     r'\1<RAND>'),
    ('tempdir-generic', re.compile(r'/tmp/tmp[A-Za-z0-9_]{6,}'), '/tmp/<TMP>'),
    # 5. Random file names for atomic writes and restore placeholders.
    ('atomic-tmp', re.compile(r'(\.[^/\s]+?)\.[0-9a-f]{16}\.tmp\b'), r'\1.<HEX16>.tmp'),
    ('restore-tmp', re.compile(r'\.backupctl-restore-[0-9a-f]{16}'),
     '.backupctl-restore-<HEX16>'),
    # 6. Random 32-hex operation IDs (restore volume labels, Btrfs journal).
    ('operation-label', re.compile(r'(io\.homelab-backup\.operation=)[0-9a-f]{32}'),
     r'\1<HEX32>'),
    ('operation-id', re.compile(r'("operation_id": ")[0-9a-f]{32}"'), r'\1<HEX32>"'),
    ('btrfs-snapshot-name', re.compile(r'(-)[0-9a-f]{32}(-[A-Za-z0-9][A-Za-z0-9_.-]*)'),
     r'\1<HEX32>\2'),
    # 7. Elapsed-time values (depend on wall-clock run time). The number
    #    type is kept: <FLOAT> vs <INT>.
    ('duration', re.compile(r'("last_duration_seconds": )(-?\d+)(\.\d+(?:e-?\d+)?)?'),
     lambda m: f'{m.group(1)}<{"FLOAT" if m.group(3) else "INT"}>'),
    ('age-seconds', re.compile(r'("(?:held_seconds|last_success_age_seconds)": )\d+'),
     r'\1<SECONDS>'),
    ('lock-held-seconds', re.compile(r'\(\d+s > '), '(<SECONDS>s > '),
    # 8. Free-space figures from statvfs (the estimate side is not
    #    normalised; it is deterministic).
    ('free-bytes', re.compile(r'only [0-9.]+ [KMGTP]?i?B is free'), 'only <BYTES> is free'),
    ('shortfall', re.compile(r'short by [0-9.]+ [KMGTP]?i?B'), 'short by <BYTES>'),
)


# --------------------------------------------------------------------------
# Behaviour-level rendering (docs/go-port/PLAN.md "Parity level: behaviour,
# not text"). These run on the raw output *before* normalize_text and turn
# free-form text into the structure that is compared. README.md lists them.

PREFIX_RE = re.compile(r'^(ALERT|SKIP|WARNING|ERROR):')
ECHO_RE = re.compile(r'^\+ ')
JSON_LINE_RE = re.compile(r'^\{')
SUMMARY_HEADER_RE = re.compile(r'^(?:[A-Z][A-Z ]+ FAILURES|VALIDATION FAILED)$')
SUMMARY_ITEM_RE = re.compile(r'^  - ')
# systemd unit names are subjects wherever they appear.
UNIT_RE = re.compile(r'(?<![\w.-])homelab-backup[\w-]*\.(?:service|timer)(?![\w-]|\.\w)')

# JSON fields that hold free text: compared as null / "" / non-empty only.
FREE_TEXT_FIELDS = frozenset({'last_error', 'last_retention_error'})
# Elapsed-time fields: only the number type is compared.
DURATION_FIELDS = frozenset({'last_duration_seconds'})
AGE_FIELDS = frozenset({'held_seconds', 'last_success_age_seconds'})
# Files whose content is a JSON document backupctl writes (state files,
# the Btrfs snapshot journal, staging/restore _meta/*.json). Anything else,
# including user data that happens to be called *.json, stays byte-exact.
JSON_DOCUMENT_RE = re.compile(r'(?:^|/)(?:state|_meta)/[^/]+\.json$')


# Environment variables handed to children whose value is free text:
# compared as present-and-empty vs present-and-non-empty.
# BACKUPCTL_FAILURE_TYPE is deliberately not here (scripts branch on it).
FREE_TEXT_ENV = frozenset({'BACKUPCTL_FAILURE_REASON'})


def env_item(item):
    """The compared form of one fake-log env diff item (+KEY=value / -KEY)."""
    if item.startswith('+') and '=' in item:
        key, value = item[1:].split('=', 1)
        if key in FREE_TEXT_ENV:
            return f'+{key}=' + ('<TEXT>' if value else '')
    return item


def subjects(line, vocabulary):
    """Sorted, de-duplicated subject keys mentioned in a free-form line."""
    found = set(UNIT_RE.findall(line))
    for word in vocabulary:
        if re.search(rf'(?<![\w.-]){re.escape(word)}(?![\w-]|\.\w)', line):
            found.add(word)
    return '[' + ' '.join(sorted(found)) + ']'


def _mask(value, key=None):
    if isinstance(value, dict):
        return {name: _mask(item, name) for name, item in value.items()}
    if isinstance(value, list):
        return [_mask(item) for item in value]
    if key in FREE_TEXT_FIELDS and isinstance(value, str):
        return '<TEXT>' if value else ''
    is_number = isinstance(value, (int, float)) and not isinstance(value, bool)
    if key in DURATION_FIELDS and is_number:
        return '<FLOAT>' if isinstance(value, float) else '<INT>'
    if key in AGE_FIELDS and is_number:
        return '<SECONDS:float>' if isinstance(value, float) else '<SECONDS>'
    return value


def canonical_json(text, *, indent=None):
    """Parsed, masked and re-serialised with sorted keys; None if not JSON."""
    try:
        data = json.loads(text)
    except ValueError:
        return None
    return json.dumps(_mask(data), sort_keys=True, indent=indent, ensure_ascii=False)


def render_line(line, extra_patterns, vocabulary):
    """The compared form of one selected stdout/stderr line."""
    if ECHO_RE.search(line):
        return line                                   # exact
    match = PREFIX_RE.search(line)
    if match:
        return f'{match.group(1)}: {subjects(line[match.end():], vocabulary)}'
    if JSON_LINE_RE.search(line):
        canonical = canonical_json(line)
        return line if canonical is None else canonical
    if SUMMARY_HEADER_RE.search(line):
        return '<summary header>'
    if SUMMARY_ITEM_RE.search(line):
        return f'  - {subjects(line, vocabulary)}'
    for index, pattern in enumerate(extra_patterns):
        match = re.search(pattern, line)
        if match:
            groups = ' '.join(group for group in match.groups() if group is not None)
            return (f'<capture {index}: {pattern}>'
                    + (f' ({groups})' if groups else '')
                    + f' {subjects(line, vocabulary)}')
    return line


def normalize_text(text, *, version=None):
    lines = []
    for line in text.split('\n'):
        if version:
            line = line.replace(version, '<VERSION>')
        for _name, regex, replacement in RULES:
            line = regex.sub(replacement, line)
        lines.append(line)
    return '\n'.join(lines)
