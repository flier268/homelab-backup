"""Optional healthchecks pings (healthchecks.io or a self-hosted instance).

The ping URL is a secret (the UUID grants access), so it is never stored in
config.yaml. ``alert.notify_url_file`` names a root-owned file holding a
single https URL.

Nothing is remembered locally: backupctl only sends a success ping or a
``/fail`` ping with a text body. healthchecks itself notifies on up/down
transitions and when pings stop arriving.
"""
import sys
import urllib.parse
import urllib.request

from .security import read_control_text

NOTIFY_TIMEOUT_SECONDS = 10


def is_healthchecks_url(url):
    parsed = urllib.parse.urlsplit(url)
    host = parsed.hostname or ''
    return host == 'hc-ping.com' or host.endswith('.hc-ping.com') \
        or '/ping/' in parsed.path


def notification_url(c):
    path = (c.get('alert') or {}).get('notify_url_file')
    if not path:
        return None
    try:
        # private=True: the URL is a secret, so the file must be mode 0600
        # (or stricter), checked on the same descriptor that is read.
        text = read_control_text(path, private=True)
    except FileNotFoundError:
        print(f'WARNING: notification URL file is missing: {path}', file=sys.stderr)
        return None
    except (OSError, ValueError) as err:
        # The error text names only the path and mode, never the content.
        print(
            f'WARNING: notification URL file is unusable: {path}: {err}',
            file=sys.stderr,
        )
        return None
    lines = [line.strip() for line in text.splitlines() if line.strip()]
    url = lines[0] if lines else ''
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme != 'https' or not parsed.netloc:
        print(
            f'WARNING: notification URL file does not contain an https URL: '
            f'{path}',
            file=sys.stderr,
        )
        return None
    if not is_healthchecks_url(url):
        print(
            f'WARNING: notification URL file does not contain a healthchecks '
            f'ping URL: {path}; only healthchecks ping URLs (hc-ping.com, or a '
            'self-hosted path containing /ping/) are supported, nothing is sent',
            file=sys.stderr,
        )
        return None
    return url


def _request(url, data, headers):
    request = urllib.request.Request(
        url, data=data, headers=headers, method='POST',
    )
    with urllib.request.urlopen(request, timeout=NOTIFY_TIMEOUT_SECONDS) as response:
        return response.status


def notify(c, text, *, ok=False, opener=None):
    """Send one healthchecks ping; returns True when delivered.

    ``ok=True`` is a success ping; otherwise ``text`` goes to ``<url>/fail``.
    Callers keep ``text`` within the body cap. Delivery problems are
    warnings, never exceptions.
    """
    url = notification_url(c)
    if url is None:
        return False
    target = url.rstrip('/') + ('' if ok else '/fail')
    try:
        (opener or _request)(
            target, text.encode('utf-8', 'replace'),
            {'Content-Type': 'text/plain; charset=utf-8'},
        )
        return True
    except Exception as err:  # noqa: BLE001 - delivery must never raise
        # Only the type name: messages may embed the secret URL.
        print(
            f'WARNING: notification delivery failed: {type(err).__name__}',
            file=sys.stderr,
        )
        return False
