"""Normalisation of recorded scenario output.

Every rule replaces a value that legitimately differs between runs (or
between Python and Go for reasons that are not behaviour) with a
placeholder that still keeps the *shape* of the value, so a format change
(``Z`` instead of ``+08:00``, dropped microseconds, float vs int) is still a
diff. Rules are applied line by line in this order; README.md lists them.
"""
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


def normalize_text(text, *, version=None):
    lines = []
    for line in text.split('\n'):
        if version:
            line = line.replace(version, '<VERSION>')
        for _name, regex, replacement in RULES:
            line = regex.sub(replacement, line)
        lines.append(line)
    return '\n'.join(lines)
