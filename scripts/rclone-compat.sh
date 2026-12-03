#!/usr/bin/env bash
# Check the web UI's rclone wizard against a real rclone release.
#
#   scripts/rclone-compat.sh BINARY [IMAGE]
#
# BINARY is a linux/amd64 backupctl (scripts/go-test.sh build writes
# dist/backupctl-linux-amd64); IMAGE defaults to rclone/rclone:latest. The
# wizard relies on rclone internals that may change between releases: the
# config questions (--non-interactive --all through rclone rcd on a unix
# socket), the config_is_local and config_token questions, and how
# "rclone authorize" prints its login link and token. CI runs this twice
# a year (.github/workflows/rclone-compat.yml); run it by hand after an
# rclone upgrade.
#
# The OneDrive part needs network access to login.microsoftonline.com: it
# goes as far as a real login link and a deliberately invalid code, which
# Microsoft must reject (proving the redirect reached rclone).
#
# Supported: rclone 1.56 and later (1.61 and later use a unix socket for
# rclone rcd, older ones 127.0.0.1 with credentials in the environment).
# With an older IMAGE only the refusal is checked.
#
# Exits non-zero when any check fails.
set -euo pipefail

binary=${1:?usage: scripts/rclone-compat.sh BINARY [IMAGE]}
image=${2:-rclone/rclone:latest}
here=$(cd "$(dirname "$0")" && pwd)
name=hb-rclone-compat-$$

docker pull --quiet "$image" >/dev/null
docker run -d --name "$name" --entrypoint sleep "$image" infinity >/dev/null
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT
docker cp "$binary" "$name:/usr/local/bin/backupctl"
docker cp "$here/rclone-compat-guest.sh" "$name:/tmp/rclone-compat-guest.sh"
docker exec "$name" sh /tmp/rclone-compat-guest.sh
