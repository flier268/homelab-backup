#!/bin/sh
# In-container entry point shared by every implementation under test.
# Usage: entry.sh scenarios|fixtures ARGS...
# Expects the repository at /w, root, and PARITY_CONTAINER=1.
set -eu
if [ "$(id -u)" != 0 ] || [ "${PARITY_CONTAINER:-}" != 1 ]; then
    echo 'entry.sh: refusing to run outside a throwaway root container' >&2
    exit 2
fi
W=/w
H=$W/parity/harness

# The tree arrives over tar from a developer machine: fix owner and modes so
# control-path checks see a root-owned, non-writable tree.
chown -R 0:0 "$W"
chmod -R go-w "$W"

# Fake tools first on PATH (/usr/local/sbin precedes everything in the fixed
# PATH that backupctl uses for Compose and actions).
# Each fake is a copy of fake.py run directly by its shebang (no shell in
# between, so no shell-added PWD/SHLVL in the logged environment); the tool
# name is the basename of argv[0].
install -d -m 0755 /opt/parity
for tool in restic rclone docker btrfs systemctl journalctl findmnt du rsync; do
    install -m 0755 "$H/fake.py" "/usr/local/sbin/$tool"
done
install -m 0755 "$H/fake.py" /usr/local/bin/parity-action

# Local HTTPS stub for healthchecks pings and GitHub release downloads,
# trusted through the system store (used by both Python urllib and Go).
if [ ! -f /opt/parity/ca.crt ]; then
    cd /opt/parity
    # Python 3.13+ verifies with VERIFY_X509_STRICT, which rejects a CA
    # certificate without a key usage extension.
    openssl req -x509 -newkey rsa:2048 -nodes -days 3 -subj '/CN=parity CA' \
        -addext 'keyUsage=critical,keyCertSign,cRLSign' \
        -keyout ca.key -out ca.crt >/dev/null 2>&1
    openssl req -newkey rsa:2048 -nodes -subj '/CN=hc-ping.com' \
        -keyout leaf.key -out leaf.csr >/dev/null 2>&1
    printf 'subjectAltName=DNS:hc-ping.com,DNS:github.com,DNS:localhost,IP:127.0.0.1\n' > leaf.ext
    openssl x509 -req -in leaf.csr -CA ca.crt -CAkey ca.key -CAcreateserial \
        -days 3 -extfile leaf.ext -out leaf.crt >/dev/null 2>&1
    install -m 0644 ca.crt /usr/local/share/ca-certificates/parity.crt
    update-ca-certificates >/dev/null 2>&1
    cd /
fi
grep -q 'parity-stub' /etc/hosts || \
    printf '127.0.0.1 hc-ping.com github.com # parity-stub\n' >> /etc/hosts
python3 -I "$H/httpstub.py" /opt/parity/leaf.crt /opt/parity/leaf.key &
STUB=$!
trap 'kill $STUB 2>/dev/null || true' EXIT
python3 -I - <<'EOF'
import socket, time
for _ in range(100):
    try:
        socket.create_connection(('127.0.0.1', 443), timeout=0.2).close()
        break
    except OSError:
        time.sleep(0.05)
else:
    raise SystemExit('HTTPS stub did not start')
EOF

mode=$1
shift
case "$mode" in
    scenarios) python3 -I "$H/runner.py" "$@" ;;
    fixtures) python3 -I "$W/parity/fixtures/generate.py" "$@" ;;
    shell) sh ;;
    *) echo "entry.sh: unknown mode $mode" >&2; exit 2 ;;
esac
