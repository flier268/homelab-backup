#!/usr/bin/env bash
# Install from an unpacked release archive: run the archive's prebuilt
# backupctl for this host's architecture as `backupctl install`, which does
# all of the work. The binary is also a complete installer on its own
# (sudo ./backupctl-linux-amd64 install).
#
# Kept because `backupctl upgrade` (in 1.1.0 and later) unpacks the release
# archive and runs `/bin/bash install.sh` in its root. Arguments are passed
# through.
set -euo pipefail
ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
case "$(uname -m)" in
  x86_64) GOARCH=amd64 ;;
  aarch64) GOARCH=arm64 ;;
  *)
    echo "ERROR: unsupported architecture: $(uname -m) (homelab-backup ships linux/amd64 and linux/arm64 only)" >&2
    exit 1
    ;;
esac
BINARY="$ROOT_DIR/dist/backupctl-linux-$GOARCH"
if [[ -e "$ROOT_DIR/.git" ]]; then
  # A dist/ left over from before a `git pull` would install old code.
  echo 'ERROR: this is a Git checkout; build and install explicitly:' >&2
  echo "  scripts/go-test.sh build && sudo dist/backupctl-linux-$GOARCH install" >&2
  exit 1
fi
if [[ ! -f "$BINARY" || -L "$BINARY" ]]; then
  echo "ERROR: prebuilt binary is missing: $BINARY" >&2
  exit 1
fi
exec "$BINARY" install "$@"
