#!/usr/bin/env bash
# Run backupctl's web backend in a throwaway Linux container, for working
# on the web app with `pnpm run dev` in web/ (which proxies /api to it).
#
#   scripts/dev-backend.sh [BINARY]
#
# BINARY defaults to dist/backupctl-linux-amd64 (scripts/go-test.sh build).
# The container gets restic, rclone, a local repository (initialised), one
# demo service and the administrator password HB_DEV_PASSWORD (default
# "dev password 123"). Tasks run as child processes (no systemd in the
# container). The server stays in the foreground; Ctrl-C (or stopping the
# VS Code task) removes the container.
#
# It listens on 127.0.0.1:HB_DEV_PORT (default 8765) of the Docker host.
# With a remote Docker host, forward that port first, e.g.
#   ssh -N -L 8765:127.0.0.1:8765 user@docker-host
#
# HB_DEV_IDLE_TIMEOUT (default 15m) is the web idle_timeout, e.g. 1m to try
# the automatic sign-out.
#
# HB_DEV_DLV=PATH runs the server under that Delve binary (linux/amd64,
# GOOS=linux GOARCH=amd64 go install github.com/go-delve/delve/cmd/dlv@latest)
# listening on 127.0.0.1:HB_DEV_DLV_PORT (default 2345) of the Docker host;
# use a binary built with -gcflags='all=-N -l' and without -trimpath so the
# source paths match this checkout. Forward that port too with a remote host.
#
# Development only: the server inside listens on 0.0.0.0 with
# allow_remote: insecure so that Docker can publish the port.
set -euo pipefail

binary=${1:-dist/backupctl-linux-amd64}
port=${HB_DEV_PORT:-8765}
password=${HB_DEV_PASSWORD:-dev password 123}
idle=${HB_DEV_IDLE_TIMEOUT:-15m}
dlv=${HB_DEV_DLV:-}
dlv_port=${HB_DEV_DLV_PORT:-2345}
name=hb-dev-backend

[[ -f "$binary" ]] || {
  echo "ERROR: $binary not found; run scripts/go-test.sh build first" >&2
  exit 1
}

[[ -z "$dlv" || -f "$dlv" ]] || {
  echo "ERROR: HB_DEV_DLV=$dlv not found" >&2
  exit 1
}

publish=(-p "127.0.0.1:$port:8765")
if [[ -n "$dlv" ]]; then
  publish+=(-p "127.0.0.1:$dlv_port:2345" --cap-add SYS_PTRACE)
fi
docker rm -f "$name" >/dev/null 2>&1 || true
docker run -d --name "$name" "${publish[@]}" debian:12-slim sleep infinity >/dev/null
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT INT TERM
docker cp "$binary" "$name:/usr/local/sbin/backupctl"

echo "setting up the container (restic, rclone, a demo service)..."
docker exec -i -e HB_DEV_PASSWORD="$password" -e HB_DEV_IDLE_TIMEOUT="$idle" "$name" bash -s <<'EOF'
set -euo pipefail
apt-get update -qq >/dev/null
DEBIAN_FRONTEND=noninteractive apt-get install -qq --yes --no-install-recommends restic rclone rsync ca-certificates >/dev/null
install -d -m 0700 /etc/homelab-backup /etc/homelab-backup/rclone /etc/homelab-backup-web
install -d -m 0755 /srv/stacks/demo /srv/demo/data /srv/repo
install -d -m 0700 /var/lib/homelab-backup /var/lib/homelab-backup/staging /var/lib/homelab-backup/restores
head -c 48 /dev/urandom | base64 >/etc/homelab-backup/restic-password
chmod 0600 /etc/homelab-backup/restic-password
cat >/etc/homelab-backup/config.yaml <<'YAML'
version: 1
host_id: dev
repository: /srv/repo
YAML
chmod 0600 /etc/homelab-backup/config.yaml
cat >/srv/stacks/demo/backup.yaml <<'YAML'
version: 1
service: demo
name: Demo
enabled: true

schedule:
  cron: "0 3 * * *"

retention:
  keep_last: 5

consistency:
  mode: files

sources:
  paths:
    - id: data
      path: /srv/demo/data
      required: true
YAML
chmod 0600 /srv/stacks/demo/backup.yaml
echo "hello from the demo service" >/srv/demo/data/hello.txt
cat >/etc/homelab-backup-web/web.yaml <<'YAML'
listen: 0.0.0.0:8765
allow_remote: insecure
trusted_hosts: [localhost:5173, 127.0.0.1:5173]
YAML
echo "idle_timeout: $HB_DEV_IDLE_TIMEOUT" >>/etc/homelab-backup-web/web.yaml
chmod 0600 /etc/homelab-backup-web/web.yaml
printf '%s\n' "$HB_DEV_PASSWORD" | backupctl web passwd --stdin >/dev/null
backupctl repo init >/dev/null
EOF

cat <<EOF
backend ready: http://127.0.0.1:$port (Docker host), password: $password
in web/: pnpm run dev, then open http://localhost:5173
EOF
if [[ -n "$dlv" ]]; then
  docker cp "$dlv" "$name:/usr/local/bin/dlv"
  echo "Delve on 127.0.0.1:$dlv_port (Docker host); attach a debugger, the server keeps running"
  docker exec "$name" dlv exec /usr/local/sbin/backupctl --headless --listen=:2345 \
    --api-version=2 --accept-multiclient --continue -- web serve --task-backend=child
else
  docker exec "$name" backupctl web serve --task-backend=child
fi
