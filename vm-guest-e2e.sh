#!/usr/bin/env bash
# End-to-end test of the Python and Go backupctl implementations on a real
# host: real Docker Compose services, a local restic repository, real Btrfs,
# systemd and root. Runs as root inside the vm-test.sh guest.
#
#   sudo ./vm-guest-e2e.sh [PHASE...]
#
# Phases (default: all, in this order):
#   setup        install Python (install.sh) and Go (backupctl-go), build the
#                fixture, start the Compose services
#   readonly     check 1 on the current state
#   backup       checks 2, 3 and 8 (and check 1 after each backup)
#   crossrestore check 4: existing-deployment restore across implementations
#   rebuild      check 4: two-step rebuild restore across implementations
#   lock         check 5: lock interoperability
#   sched        check 6: run-due picks the same services
#   maint        check 7: maintenance commands with Go, then restic check
#   interrupt    check 9: SIGINT during a stop-mode copy
#   systemd      check 10: backup unit and OnFailure= through systemd
#   configops    check 11: backup-configs.sh / restore-configs.sh with Go
#   launcher     the bare Go binary without the launcher environment
#   gounit       Go unit tests as real root (and as tester, for comparison)
#
# Every assertion prints PASS/FAIL and is appended to $E2E/results.txt; the
# script exits non-zero if any assertion of this run failed. Phases depend on
# the state that earlier phases left in $E2E/vars, so a later phase can be
# rerun alone on a VM where the earlier ones already ran.
set -uo pipefail

if [[ "$(id -u)" -ne 0 ]]; then
  printf 'ERROR: vm-guest-e2e.sh must run as root.\n' >&2
  exit 1
fi

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
HELPER=(python3 -I "$ROOT_DIR/vm-e2e-helper.py")
E2E=/var/tmp/e2e
LOGS=$E2E/logs
VARS=$E2E/vars
ACTION_OUT=/var/tmp/e2e-actions
BTRFS_DEVICE=/dev/disk/by-id/virtio-homelab-btrfs
BTRFS_ROOT=/mnt/homelab-backup-btrfs
CFG=/etc/homelab-backup/config.yaml
REPO_DIR=/var/lib/homelab-backup-e2e-repo
STATE=/var/lib/homelab-backup/state
STAGING=/var/lib/homelab-backup/staging
RESTORES=/var/lib/homelab-backup/restores
LOCK=/run/homelab-backup/backupctl.lock
STACKS=/srv/stacks
DATA=/srv/data
PY=/usr/local/sbin/backupctl
GO=/usr/local/sbin/backupctl-go
GO_HOME=/usr/local/lib/homelab-backup-go
GO_BIN=$GO_HOME/backupctl
GO_SOURCE="${HOMELAB_E2E_GO_BINARY:-$ROOT_DIR/dist/backupctl-linux-amd64}"
IMAGE=alpine:3.22
SERVICES=(files-svc hookssvc intsvc livesvc slowsvc snapsvc stopsvc)

mkdir -p "$E2E" "$LOGS" "$VARS"
RUN_FAILS=0
CHECK=setup
STEP=$(find "$LOGS" -maxdepth 1 -type f -name '*.rc' | wc -l)

# ---------------------------------------------------------------- reporting

ok() {
  printf 'PASS [%s] %s\n' "$CHECK" "$*"
  printf 'PASS [%s] %s\n' "$CHECK" "$*" >>"$E2E/results.txt"
}
bad() {
  printf 'FAIL [%s] %s\n' "$CHECK" "$*"
  printf 'FAIL [%s] %s\n' "$CHECK" "$*" >>"$E2E/results.txt"
  RUN_FAILS=$((RUN_FAILS + 1))
}
note() {
  printf 'NOTE [%s] %s\n' "$CHECK" "$*"
  printf 'NOTE [%s] %s\n' "$CHECK" "$*" >>"$E2E/results.txt"
}
known() {
  printf 'KNOWN [%s] %s\n' "$CHECK" "$*"
  printf 'KNOWN [%s] %s\n' "$CHECK" "$*" >>"$E2E/results.txt"
}

# Differences both implementations share, recorded as findings against the
# Python behaviour that Go reproduces. A tree diff whose every line matches
# the pattern for that source is reported as KNOWN instead of FAIL; any other
# difference still fails.
declare -A KNOWN_DIFF=(
  # A regular-file source is copied with
  # rsync -aHAX --numeric-ids --copy-unsafe-links /proc/self/fd/N DST.
  # With --copy-unsafe-links rsync 3.2.8 keeps the ACL but drops the file's
  # user.* xattrs (verified: the same copy without that flag keeps them).
  [files-svc.single]="^  \.: xattrs differs: "
  # Restore publishes Compose control files with atomic_copy_file (root 0600)
  # instead of the snapshot's mode and mtime.
  [stopsvc.compose]="^  \.: (mode differs: '0o644' != '0o600'|mtime differs: )"
)
report_tree_diff() {
  # KEY DESCRIPTION PROBLEMS
  local key=$1 description=$2 problems=$3 pattern=${KNOWN_DIFF[$1]:-}
  if [[ -n "$pattern" ]] && ! grep -qvE "$pattern" <<<"$problems"; then
    known "$description (shared Python/Go behaviour):"
  else
    bad "$description:"
  fi
  printf '%s\n' "$problems" | head -30
}

expect() {
  local description=$1
  shift
  if "$@"; then ok "$description"; else bad "$description"; fi
}
expect_rc() {
  local want=$1 description=$2
  if [[ "$RC" == "$want" ]]; then
    ok "$description (exit $RC)"
  else
    bad "$description (exit $RC, expected $want; see $OUT $ERR)"
  fi
}
section() {
  CHECK=$1
  printf '\n================ %s: %s ================\n' "$1" "$2"
}
die() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

setvar() { printf '%s\n' "$2" >"$VARS/$1"; }
getvar() {
  [[ -f "$VARS/$1" ]] || die "missing state $1; run the earlier phases first"
  cat -- "$VARS/$1"
}

impl_bin() {
  case "$1" in
    py) printf '%s\n' "$PY" ;;
    go) printf '%s\n' "$GO" ;;
    *) die "unknown implementation $1" ;;
  esac
}
other_impl() { [[ "$1" == py ]] && echo go || echo py; }

# run IMPL LABEL ARGS...: run one backupctl command; sets RC, OUT and ERR.
run() {
  local impl=$1 label=$2 base bin
  shift 2
  bin="$(impl_bin "$impl")"
  STEP=$((STEP + 1))
  base="$LOGS/$(printf '%03d' "$STEP")-$label-$impl"
  printf '\n### [%s] backupctl %s\n' "$impl" "$*"
  "$bin" "$@" >"$base.out" 2>"$base.err" </dev/null
  RC=$?
  OUT=$base.out
  ERR=$base.err
  printf '%s\n' "$RC" >"$base.rc"
  printf '    exit=%s\n' "$RC"
  tail -n 12 -- "$OUT" | sed 's/^/    out| /'
  tail -n 12 -- "$ERR" | sed 's/^/    err| /'
}

restic_() {
  RESTIC_REPOSITORY="$REPO_DIR" \
  RESTIC_PASSWORD_FILE=/etc/homelab-backup/restic-password \
  RESTIC_CACHE_DIR="$E2E/restic-cache" \
    restic --no-lock "$@"
}
restic_locking() {
  RESTIC_REPOSITORY="$REPO_DIR" \
  RESTIC_PASSWORD_FILE=/etc/homelab-backup/restic-password \
  RESTIC_CACHE_DIR="$E2E/restic-cache" \
    restic "$@"
}

latest_snapshot() {
  restic_ snapshots --json --tag "service:$1" | python3 -c '
import json, sys
items = sorted(json.load(sys.stdin) or [], key=lambda s: s["time"])
print(items[-1]["id"] if items else "")'
}

lock_free() { flock -n "$LOCK" true; }
container_running() {
  [[ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" == true ]]
}
wait_running() {
  local _i
  for _i in $(seq 1 30); do
    container_running "$1" && return 0
    sleep 1
  done
  return 1
}
volume_dir() { docker volume inspect -f '{{.Mountpoint}}' "$1"; }
tree() { "${HELPER[@]}" tree "$@"; }
tree_diff() { "${HELPER[@]}" tree-diff "$@"; }
json_diff() { "${HELPER[@]}" json-diff "$@"; }
dir_empty() { [[ ! -e "$1" ]] || [[ -z "$(find "$1" -mindepth 1 -print -quit)" ]]; }

# ------------------------------------------------------------------- setup

write_config() {
  local services_root=$1 state_root=$2
  install -m 0600 /dev/stdin "$CFG" <<EOF
version: 1
host_id: e2e-host
services_root: $services_root
repository: $REPO_DIR
password_file: /etc/homelab-backup/restic-password
rclone_config: /etc/homelab-backup/rclone/rclone.conf
staging_root: $STAGING
restore_root: $RESTORES
state_root: $state_root
cache_root: /var/cache/homelab-backup/restic
lock_file: $LOCK
volume_helper_image: homelab/volume-rsync:1
rclone:
  bwlimit: ""
check:
  read_data_subset: 5%
# No notify_url_file: notify-failure and status --notify only log.
alert:
  max_success_age: 36h
  max_lock_age: 13h
EOF
}

common_manifest_head() {
  # SERVICE NAME MODE
  cat <<EOF
version: 1
service: $1
name: "$2"
enabled: true
schedule:
  cron: "0 4 1 1 *"
retention:
  keep_last: 10
consistency:
  mode: $3
EOF
}

write_manifest() {
  # SERVICE: reads YAML from stdin into $STACKS/SERVICE/backup.yaml
  install -d -o root -g root -m 0755 "$STACKS/$1"
  install -o root -g root -m 0600 /dev/stdin "$STACKS/$1/backup.yaml"
}

write_compose() {
  install -o root -g root -m 0644 /dev/stdin "$STACKS/$1/compose.yaml"
}

compose() {
  local service=$1
  shift
  (cd "$STACKS/$service" && docker compose --env-file /dev/null -f compose.yaml "$@")
}

make_socket() {
  python3 -c 'import socket, sys; s = socket.socket(socket.AF_UNIX); s.bind(sys.argv[1])' "$1"
}

remove_fixture() {
  local service
  for service in "${SERVICES[@]}" failsvc; do
    if [[ -f "$STACKS/$service/compose.yaml" ]]; then
      compose "$service" down --volumes --remove-orphans >/dev/null 2>&1 || true
    fi
  done
  docker rm -f e2e-stop-app e2e-hooks-db e2e-live-writer e2e-snap-writer e2e-int-app \
    >/dev/null 2>&1 || true
  docker volume rm -f stopsvc_appdata hookssvc_dbdata livesvc_livevol intsvc_bigvol \
    >/dev/null 2>&1 || true
  rm -rf -- "${STACKS:?}"/* /srv/sched-stacks "$DATA"/e2e-* "$REPO_DIR" \
    "$STATE" /var/lib/homelab-backup/sched-state "$STAGING" "$RESTORES" \
    "$ACTION_OUT" "$E2E"
  if mountpoint -q "$BTRFS_ROOT"; then
    if [[ -d "$BTRFS_ROOT/.homelab-backup-snapshots" ]]; then
      find "$BTRFS_ROOT/.homelab-backup-snapshots" -mindepth 1 -maxdepth 1 \
        -exec btrfs subvolume delete {} \; >/dev/null 2>&1 || true
      rmdir "$BTRFS_ROOT/.homelab-backup-snapshots" 2>/dev/null || true
    fi
    if [[ -d "$BTRFS_ROOT/e2e-snap" ]]; then
      btrfs subvolume delete "$BTRFS_ROOT/e2e-snap" >/dev/null 2>&1 || true
    fi
  fi
  mkdir -p "$E2E" "$LOGS" "$VARS"
  install -d -o root -g root -m 0700 "$STATE" "$STAGING" "$RESTORES"
  STEP=0
}

install_implementations() {
  if [[ ! -x "$PY" || ! -L /usr/local/lib/homelab-backup/current ]]; then
    printf 'Installing the Python release with install.sh...\n'
    (cd "$ROOT_DIR" && ./install.sh) || die 'install.sh failed'
  fi
  [[ -f "$GO_SOURCE" ]] || die "Go binary not found: $GO_SOURCE (run scripts/go-test.sh build)"
  install -d -o root -g root -m 0755 "$GO_HOME"
  install -o root -g root -m 0755 "$GO_SOURCE" "$GO_BIN"
  # The Go binary has no launcher of its own yet. This wrapper gives it what
  # the Python launcher gives homelab_backup: the release root, the helper
  # image tag install.sh built, the bundled helper Dockerfile, and a shared
  # lease on the release so install.sh does not prune it mid-run.
  install -o root -g root -m 0755 /dev/stdin "$GO" <<'EOF'
#!/bin/bash
set -euo pipefail
release="$(readlink -f -- /usr/local/lib/homelab-backup/current)"
exec {lease_fd}<"$release/.lease"
flock -s "$lease_fd"
tag="$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["tag"])' \
  "$release/volume-helper-image")"
export HOMELAB_BACKUP_RELEASE_ROOT="$release"
export HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE="$tag"
export HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_DOCKERFILE="$release/Dockerfile.volume-rsync"
exec /usr/local/lib/homelab-backup-go/backupctl "$@"
EOF
  printf 'Python: %s\nGo:     %s\n' "$("$PY" --version)" "$("$GO" --version)"
}

build_fixture() {
  getent group e2egrp >/dev/null || groupadd -g 1550 e2egrp
  id e2euser >/dev/null 2>&1 || useradd -u 1500 -U -m -s /bin/bash e2euser
  usermod -aG e2egrp e2euser
  install -d -m 1777 "$ACTION_OUT"
  install -d -o root -g root -m 0700 /etc/homelab-backup/rclone
  # restic_env validates rclone_config even for a local repository, and the
  # config archive preflight requires at least one remote.
  printf '[e2e-local]\ntype = local\n' |
    install -o root -g root -m 0600 /dev/stdin /etc/homelab-backup/rclone/rclone.conf
  write_config "$STACKS" "$STATE"
  docker pull -q "$IMAGE" >/dev/null || die "docker pull $IMAGE failed"

  # files-svc: files mode, include/exclude, special files, privilege drop.
  local tree=$DATA/e2e-files/tree
  install -d -m 0755 "$DATA/e2e-files" "$tree" "$tree/keep" "$tree/other" "$tree/keep/cache"
  install -d -m 0750 -o 1234 -g 2345 "$tree/keep/sub"
  printf 'alpha\n' >"$tree/keep/a.txt"
  chown 1234:2345 "$tree/keep/a.txt"
  chmod 0640 "$tree/keep/a.txt"
  setfattr -n user.e2e -v hello "$tree/keep/a.txt"
  setfacl -m u:1500:r--,g:1550:rw- "$tree/keep/a.txt"
  setfacl -d -m u:1500:rx "$tree/keep/sub"
  head -c 65536 /dev/urandom >"$tree/keep/sub/b.bin"
  chmod 0600 "$tree/keep/sub/b.bin"
  printf 'hard\n' >"$tree/keep/hard1"
  ln "$tree/keep/hard1" "$tree/keep/sub/hard2"
  ln -s a.txt "$tree/keep/link"
  chown -h 1234:2345 "$tree/keep/link"
  ln -s /etc/hostname "$tree/keep/sub/abslink"
  mkfifo -m 0620 "$tree/keep/fifo"
  chown 1234:2345 "$tree/keep/fifo"
  make_socket "$tree/keep/sock"
  printf 'junk\n' >"$tree/keep/cache/junk.tmp"
  printf 'not included\n' >"$tree/other/ignored.txt"
  printf 'not included\n' >"$tree/top.log"
  printf 'single=1\n' >"$DATA/e2e-files/single.conf"
  chown 1234:2345 "$DATA/e2e-files/single.conf"
  chmod 0600 "$DATA/e2e-files/single.conf"
  setfattr -n user.single -v one "$DATA/e2e-files/single.conf"
  setfacl -m u:1500:r-- "$DATA/e2e-files/single.conf"
  local who='{ echo "id=$(id)"; echo "pwd=$(pwd)"; grep -E "^(Uid|Gid|Groups):" /proc/self/status; echo "umask=$(umask)"; env | sort; } > "/var/tmp/e2e-actions/$BACKUPCTL_ACTION_PHASE-$(id -u).txt"'
  {
    common_manifest_head files-svc "Files Service" files
    cat <<EOF
actions:
  backup:
    before:
      - name: who-name
        script: '$who'
        run_as: e2euser
        timeout: 30
        required: true
    after:
      - name: who-numeric
        script: '$who'
        run_as: "1600:1700"
        timeout: 30
        required: true
      - name: optional-fails
        command: [/usr/bin/false]
        run_as: root
        timeout: 30
        required: false
    finally:
      - name: finally-marker
        script: 'echo finally >> /var/tmp/e2e-actions/finally.log'
        run_as: root
    on_success:
      - name: success-marker
        script: 'echo ok >> /var/tmp/e2e-actions/success.log'
        run_as: root
sources:
  paths:
    - id: tree
      path: $tree
      include: ["keep/**"]
      exclude: ["cache/"]
    - id: single
      path: $DATA/e2e-files/single.conf
  volumes: []
EOF
  } | write_manifest files-svc

  # stopsvc: stop mode, bind-mounted path, named volume, compose file source.
  local bind=$DATA/e2e-stop/bind
  install -d -m 0755 "$DATA/e2e-stop" "$bind" "$bind/sub"
  printf 'one\n' >"$bind/f1"
  printf 'two\n' >"$bind/sub/f2"
  chown -R 1000:1000 "$bind/sub"
  ln "$bind/f1" "$bind/f1-hard"
  ln -s sub/f2 "$bind/f2-link"
  setfattr -n user.bind -v yes "$bind/f1"
  {
    common_manifest_head stopsvc "Stop Service" stop
    cat <<EOF
  timeout: 10
sources:
  paths:
    - id: compose
      path: compose.yaml
    - id: bind
      path: $bind
  volumes:
    - id: appdata
      compose_volume: appdata
EOF
  } | write_manifest stopsvc
  write_compose stopsvc <<EOF
services:
  app:
    image: $IMAGE
    container_name: e2e-stop-app
    init: true
    command: ["sleep", "infinity"]
    volumes:
      - $bind:/data
      - appdata:/vol
volumes:
  appdata: {}
EOF

  # hookssvc: hooks mode; the before hook dumps from a running container.
  {
    common_manifest_head hookssvc "Hooks Service" hooks
    cat <<'EOF'
  timeout: 10
  before:
    - install -d -m 0700 dump && docker exec e2e-hooks-db cat /db/data.txt > dump/db.txt
  after:
    - echo after >> /var/tmp/e2e/hooks-after.log
sources:
  paths:
    - id: dump
      path: dump
  volumes: []
EOF
  } | write_manifest hookssvc
  write_compose hookssvc <<EOF
services:
  db:
    image: $IMAGE
    container_name: e2e-hooks-db
    init: true
    command: ["sh", "-c", "echo rows=42 > /db/data.txt && exec sleep infinity"]
    volumes:
      - dbdata:/db
volumes:
  dbdata: {}
EOF

  # livesvc: live mode with a writer; skip_if_not_running actions.
  install -d -m 0755 "$DATA/e2e-live" "$DATA/e2e-live/static"
  printf 'static\n' >"$DATA/e2e-live/static/s1"
  {
    common_manifest_head livesvc "Live Service" live
    cat <<EOF
actions:
  backup:
    before:
      - name: skip-absent
        command: [/usr/bin/true]
        run_as: root
        skip_if_not_running: e2e-absent-container
      - name: run-present
        script: 'echo ran >> /var/tmp/e2e-actions/live-present.log'
        run_as: root
        skip_if_not_running: [e2e-live-writer]
sources:
  paths:
    - id: data
      path: $DATA/e2e-live
      exclude: [writer.log]
  volumes:
    - id: livevol
      compose_volume: livevol
      exclude: [tick]
EOF
  } | write_manifest livesvc
  write_compose livesvc <<EOF
services:
  writer:
    image: $IMAGE
    container_name: e2e-live-writer
    init: true
    command: ["sh", "-c", "echo static > /vol/static.txt; while true; do date +%s%N >> /data/writer.log; date +%s%N > /vol/tick; sleep 1; done"]
    volumes:
      - $DATA/e2e-live:/data
      - livevol:/vol
volumes:
  livevol: {}
EOF

  # snapsvc: snapshot mode on a Btrfs subvolume with a writer.
  btrfs subvolume create "$BTRFS_ROOT/e2e-snap" >/dev/null
  install -d -m 0755 "$BTRFS_ROOT/e2e-snap/world"
  printf 'level.dat\n' >"$BTRFS_ROOT/e2e-snap/world/level.dat"
  chown -R 1000:1000 "$BTRFS_ROOT/e2e-snap/world"
  {
    common_manifest_head snapsvc "Snapshot Service" snapshot
    cat <<EOF
sources:
  paths:
    - id: world
      path: $BTRFS_ROOT/e2e-snap
      exclude: [tick]
  volumes: []
EOF
  } | write_manifest snapsvc
  write_compose snapsvc <<EOF
services:
  writer:
    image: $IMAGE
    container_name: e2e-snap-writer
    init: true
    command: ["sh", "-c", "while true; do date +%s%N > /data/tick; sleep 1; done"]
    volumes:
      - $BTRFS_ROOT/e2e-snap:/data
EOF

  # slowsvc: files mode; the before action sleeps for ./delay seconds.
  install -d -m 0755 "$DATA/e2e-slow"
  printf 'slow\n' >"$DATA/e2e-slow/data.txt"
  {
    common_manifest_head slowsvc "Slow Service" files
    cat <<EOF
actions:
  backup:
    before:
      - name: sleep-delay
        script: 'sleep "\$(cat delay)"'
        run_as: root
        timeout: 120
sources:
  paths:
    - id: data
      path: $DATA/e2e-slow
  volumes: []
EOF
  } | write_manifest slowsvc
  printf '0\n' >"$STACKS/slowsvc/delay"

  # intsvc: stop mode with one volume; the interrupt phase makes it large.
  {
    common_manifest_head intsvc "Interrupt Service" stop
    cat <<EOF
  timeout: 10
sources:
  paths: []
  volumes:
    - id: big
      compose_volume: bigvol
EOF
  } | write_manifest intsvc
  write_compose intsvc <<EOF
services:
  app:
    image: $IMAGE
    container_name: e2e-int-app
    init: true
    command: ["sleep", "infinity"]
    volumes:
      - bigvol:/big
volumes:
  bigvol: {}
EOF

  local service
  for service in stopsvc hookssvc livesvc snapsvc intsvc; do
    compose "$service" up -d --quiet-pull >/dev/null 2>&1 || die "compose up failed for $service"
  done
  # Named volume content, written on the host as root.
  local vol
  vol="$(volume_dir stopsvc_appdata)"
  install -d -m 0755 "$vol/conf"
  head -c 262144 /dev/urandom >"$vol/db.dat"
  printf 'key=value\n' >"$vol/conf/app.ini"
  chown 70:70 "$vol/conf/app.ini"
  chmod 0600 "$vol/conf/app.ini"
  ln "$vol/db.dat" "$vol/db.hard"
  ln -s conf/app.ini "$vol/app-link"
  setfattr -n user.vol -v yes "$vol/db.dat"
  setfacl -m u:1500:r-- "$vol/db.dat"
  vol="$(volume_dir intsvc_bigvol)"
  printf 'small\n' >"$vol/small.txt"
  sleep 2
}

phase_setup() {
  section setup "install both implementations and build the fixture"
  if ! blkid -p -s TYPE -o value "$BTRFS_DEVICE" 2>/dev/null | grep -qx btrfs; then
    wipefs --all "$BTRFS_DEVICE"
    mkfs.btrfs -q -f -L homelab-backup-test "$BTRFS_DEVICE"
  fi
  install -d -o root -g root -m 0700 "$BTRFS_ROOT"
  mountpoint -q "$BTRFS_ROOT" || mount -t btrfs -o noatime "$BTRFS_DEVICE" "$BTRFS_ROOT"
  chmod 0755 "$BTRFS_ROOT"
  systemctl is-active --quiet docker || systemctl start docker
  # Ubuntu's docker.io has no Compose v2 plugin; install.sh assumes Docker.
  if ! docker compose version >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y -q docker-compose-v2 >/dev/null ||
      die 'could not install docker-compose-v2'
  fi
  install_implementations
  remove_fixture
  build_fixture
  local timer
  for timer in homelab-backup.timer homelab-backup-maintenance.timer \
      homelab-backup-check.timer homelab-backup-status.timer; do
    expect "$timer is not active (no scheduled run can interfere)" \
      bash -c "! systemctl is-active --quiet $timer"
  done
  run go init init
  expect_rc 0 'Go init creates the local repository'
  run py init init-again
  expect "Python init on the Go-initialised repository fails" test "$RC" -ne 0
}

# ---------------------------------------------------------------- check 1

list_keys() {
  # label|cron|DUE-or-not|path for every "label: cron X; reason; path" line
  sed -nE 's/^(.*): cron (.*); (.*); (\/.*)$/\1|\2|\3|\4/p' "$1" |
    awk -F'|' '{ print $1 "|" $2 "|" ($3 == "DUE" ? "DUE" : "not-due") "|" $4 }' | sort
}
snapshot_ids() { grep -oE '\b[0-9a-f]{8}\b' "$1" | sort -u; }
prefixed_count() { grep -cE "^$2" "$1" || true; }

compare_readonly() {
  local when=$1 a b
  section check1 "read-only commands agree ($when)"
  run py validate validate; local py_rc=$RC py_out=$OUT py_err=$ERR
  run go validate validate; local go_rc=$RC go_out=$OUT go_err=$ERR
  expect "validate exit codes agree ($py_rc/$go_rc)" test "$py_rc" = "$go_rc"
  expect "validate OK lines agree" diff <(grep '^OK' "$py_out" | sort) <(grep '^OK' "$go_out" | sort)
  expect "validate ERROR/WARNING line counts agree" test \
    "$(prefixed_count "$py_err" 'ERROR:')/$(prefixed_count "$py_err" 'WARNING:')" = \
    "$(prefixed_count "$go_err" 'ERROR:')/$(prefixed_count "$go_err" 'WARNING:')"

  run py list list; py_rc=$RC py_out=$OUT
  run go list list; go_rc=$RC go_out=$OUT
  expect "list exit codes agree ($py_rc/$go_rc)" test "$py_rc" = "$go_rc"
  expect "list services, schedules, due flags and paths agree" \
    diff <(list_keys "$py_out") <(list_keys "$go_out")
  if ! diff -q "$py_out" "$go_out" >/dev/null; then
    note "list text differs (wording is free to differ):"
    diff "$py_out" "$go_out" | sed 's/^/      /' | head -20
  fi

  run py status status; py_rc=$RC py_out=$OUT py_err=$ERR
  run go status status; go_rc=$RC go_out=$OUT go_err=$ERR
  expect "status exit codes agree ($py_rc/$go_rc)" test "$py_rc" = "$go_rc"
  a=$E2E/status-py.json b=$E2E/status-go.json
  "${HELPER[@]}" status-norm "$py_out" >"$a"
  "${HELPER[@]}" status-norm "$go_out" >"$b"
  expect "status JSON agrees (ignoring last_success_age_seconds)" json_diff "$a" "$b"
  expect "status ALERT line counts agree" test \
    "$(prefixed_count "$py_err" 'ALERT:')" = "$(prefixed_count "$go_err" 'ALERT:')"

  run py snapshots snapshots; py_rc=$RC py_out=$OUT
  run go snapshots snapshots; go_rc=$RC go_out=$OUT
  expect "snapshots exit codes agree ($py_rc/$go_rc)" test "$py_rc" = "$go_rc"
  expect "snapshots list the same snapshot IDs" diff <(snapshot_ids "$py_out") <(snapshot_ids "$go_out")
  run py snapshots-svc snapshots files-svc; py_rc=$RC py_out=$OUT
  run go snapshots-svc snapshots files-svc; go_rc=$RC go_out=$OUT
  expect "snapshots files-svc exit codes agree ($py_rc/$go_rc)" test "$py_rc" = "$go_rc"
  expect "snapshots files-svc list the same IDs (incl. retention preview)" \
    diff <(snapshot_ids "$py_out") <(snapshot_ids "$go_out")
}

phase_readonly() { compare_readonly "current state"; }

# ----------------------------------------------------------- checks 2, 3, 8

# describe_sources TAG: record the source trees as they are now.
describe_sources() {
  local dir=$E2E/src-$1
  rm -rf -- "$dir"
  mkdir -p "$dir"
  tree "$DATA/e2e-files/tree" --only keep --drop keep/cache >"$dir/files-svc.tree.json"
  tree "$DATA/e2e-files/single.conf" >"$dir/files-svc.single.json"
  tree "$STACKS/stopsvc/compose.yaml" >"$dir/stopsvc.compose.json"
  tree "$DATA/e2e-stop/bind" >"$dir/stopsvc.bind.json"
  tree "$(volume_dir stopsvc_appdata)" >"$dir/stopsvc.appdata.json"
  tree "$STACKS/hookssvc/dump" >"$dir/hookssvc.dump.json"
  tree "$DATA/e2e-live" --drop writer.log >"$dir/livesvc.data.json"
  tree "$(volume_dir livesvc_livevol)" --drop tick >"$dir/livesvc.livevol.json"
  tree "$BTRFS_ROOT/e2e-snap" --drop tick >"$dir/snapsvc.world.json"
  tree "$DATA/e2e-slow" >"$dir/slowsvc.data.json"
  tree "$(volume_dir intsvc_bigvol)" >"$dir/intsvc.big.json"
}

# Which restored subtree corresponds to which source description.
SOURCE_MAP=(
  "files-svc tree paths/tree"
  "files-svc single paths/single/single.conf"
  "stopsvc compose paths/compose/compose.yaml"
  "stopsvc bind paths/bind"
  "stopsvc appdata volumes/appdata"
  "hookssvc dump paths/dump"
  "livesvc data paths/data"
  "livesvc livevol volumes/livevol"
  "snapsvc world paths/world"
  "slowsvc data paths/data"
  "intsvc big volumes/big"
)

verify_snapshot_contents() {
  local impl=$1 entry service source subpath snap target restored_json problems
  for entry in "${SOURCE_MAP[@]}"; do
    read -r service source subpath <<<"$entry"
    snap="$(getvar "snap-$impl-$service")"
    target=$E2E/restored-$impl/$service
    if [[ ! -d "$target" ]]; then
      mkdir -p "$target"
      if ! restic_ restore "$snap" --target "$target" >"$LOGS/restic-restore-$impl-$service.log" 2>&1; then
        bad "plain restic restore of $impl snapshot $snap ($service) failed"
        continue
      fi
    fi
    restored_json=$E2E/restored-$impl/$service.$source.json
    tree "$target/$subpath" >"$restored_json"
    if problems="$(tree_diff "$E2E/src-$impl/$service.$source.json" "$restored_json" --ignore-types socket)"; then
      ok "$impl snapshot of $service/$source matches the source (content, modes, owners, links, xattrs, ACLs)"
    else
      report_tree_diff "$service.$source" "$impl snapshot of $service/$source differs from the source" "$problems"
    fi
  done
  # The FIFO must be in the snapshot. restic itself skips Unix sockets, so the
  # socket that rsync staged never reaches the repository.
  snap="$(getvar "snap-$impl-files-svc")"
  restic_ ls --json "$snap" 2>/dev/null | python3 -c '
import json, sys
for line in sys.stdin:
    node = json.loads(line)
    if "path" in node:
        print(node["path"], node.get("type"))' >"$E2E/ls-$impl-files-svc.txt"
  expect "$impl snapshot records the FIFO keep/fifo" \
    grep -qx '/paths/tree/keep/fifo fifo' "$E2E/ls-$impl-files-svc.txt"
  if grep -q '^/paths/tree/keep/sock ' "$E2E/ls-$impl-files-svc.txt"; then
    note "$impl snapshot records the Unix socket keep/sock"
    setvar "socket-in-snapshot-$impl" yes
  else
    note "$impl snapshot has no keep/sock (restic skips sockets)"
    setvar "socket-in-snapshot-$impl" no
  fi
  expect "$impl snapshot excludes keep/cache and non-included files" bash -c "
    [[ ! -e '$E2E/restored-$impl/files-svc/paths/tree/keep/cache' &&
       ! -e '$E2E/restored-$impl/files-svc/paths/tree/other' &&
       ! -e '$E2E/restored-$impl/files-svc/paths/tree/top.log' ]]"
  for service in "${SERVICES[@]}"; do
    expect "$impl snapshot of $service carries _meta/backup.yaml equal to the manifest" \
      cmp -s "$STACKS/$service/backup.yaml" "$E2E/restored-$impl/$service/_meta/backup.yaml"
  done
}

verify_states() {
  local impl=$1 service
  for service in "${SERVICES[@]}"; do
    expect "$impl backup state of $service is success with no error" python3 -c '
import json, sys
state = json.load(open(sys.argv[1]))
allowed = {"service", "first_seen_at", "last_result", "last_success_at",
           "last_attempt_at", "last_finished_at", "last_duration_seconds",
           "last_error", "last_retention_error"}
assert state.get("last_result") == "success", state
assert state.get("last_error") is None, state
assert set(state) <= allowed, sorted(set(state) - allowed)
assert state.get("service") in (None, sys.argv[2]), state
' "$STATE/$service.json" "$service"
  done
}

verify_service_state() {
  local impl=$1 hooks_before=$2
  section check3 "service state after the $impl backup"
  expect "stop-mode container e2e-stop-app is running again" container_running e2e-stop-app
  expect "stop-mode container e2e-int-app is running again" container_running e2e-int-app
  expect "hooks after hook ran exactly once" \
    test "$(wc -l <"$E2E/hooks-after.log" 2>/dev/null || echo 0)" -eq $((hooks_before + 1))
  expect "hooks-mode container e2e-hooks-db kept running" container_running e2e-hooks-db
  expect "live writer and snapshot writer kept running" bash -c \
    '[[ "$(docker inspect -f "{{.State.Running}}" e2e-live-writer e2e-snap-writer | sort -u)" == true ]]'
  expect "staging root is empty" dir_empty "$STAGING"
  expect "Btrfs snapshot workspace is empty or absent" dir_empty "$BTRFS_ROOT/.homelab-backup-snapshots"
  expect "no Btrfs snapshot subvolume left behind" bash -c \
    "! btrfs subvolume list -o '$BTRFS_ROOT' | grep -q homelab-backup-snapshots"
  expect "Btrfs snapshot journal is gone" test ! -e "$STATE/.snapsvc.btrfs-snapshots.json"
  expect "global lock is released" lock_free
  expect "no helper container left" bash -c \
    "[[ -z \"\$(docker ps -aq --filter label=io.homelab-backup.operation 2>/dev/null)\" &&
       -z \"\$(docker ps -a --format '{{.Image}}' | grep homelab/volume-rsync)\" ]]"
}

collect_actions() {
  local impl=$1
  rm -rf -- "$E2E/actions-$impl"
  mkdir -p "$E2E/actions-$impl"
  find "$ACTION_OUT" -mindepth 1 -maxdepth 1 -exec mv -t "$E2E/actions-$impl" {} +
}

backup_all_with() {
  local impl=$1 hooks_before service
  section check2 "back up every service with $impl"
  hooks_before="$(wc -l <"$E2E/hooks-after.log" 2>/dev/null || echo 0)"
  run "$impl" backup-all backup
  expect_rc 0 "$impl backup of every service"
  # The optional failing action is reported with ERROR: lines by design.
  expect "$impl backup printed no ERROR line other than the optional action" bash -c \
    "! grep '^ERROR:' '$ERR' | grep -vE \"optional-fails|^ERROR: command exited with status 1\$\" | grep -q ."
  expect "$impl backup warned that skip-absent was skipped (skip_if_not_running)" \
    grep -q 'skip-absent' "$ERR"
  expect "$impl backup echoed + command lines" grep -q '^+ ' "$OUT"
  cp -- "$OUT" "$E2E/backup-all-$impl.out"
  cp -- "$ERR" "$E2E/backup-all-$impl.err"
  for service in "${SERVICES[@]}"; do
    setvar "snap-$impl-$service" "$(latest_snapshot "$service")"
  done
  describe_sources "$impl"
  collect_actions "$impl"
  verify_states "$impl"
  verify_snapshot_contents "$impl"
  verify_service_state "$impl" "$hooks_before"
}

compare_inventories() {
  section check2 "inventory.json agrees between the Python and Go snapshots"
  local service problems
  for service in "${SERVICES[@]}"; do
    if problems="$(json_diff "$E2E/restored-py/$service/_meta/inventory.json" \
        "$E2E/restored-go/$service/_meta/inventory.json")"; then
      ok "inventory.json of $service agrees"
    else
      bad "inventory.json of $service differs:"
      printf '%s\n' "$problems" | head -30
    fi
  done
  expect "backup line prefixes (ALERT/SKIP/WARNING/ERROR) agree in count" bash -c '
    for p in ALERT: SKIP: WARNING: ERROR:; do
      a=$(cat "$1/backup-all-py.out" "$1/backup-all-py.err" | grep -c "^$p")
      b=$(cat "$1/backup-all-go.out" "$1/backup-all-go.err" | grep -c "^$p")
      [[ "$a" == "$b" ]] || { echo "$p python=$a go=$b"; exit 1; }
    done' _ "$E2E"
  # Agreement alone would also pass if both fell back to the same thing.
  local impl inv
  for impl in py go; do
    inv=$E2E/restored-$impl
    expect "$impl: snapsvc was captured from a read-only Btrfs snapshot" python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))
assert [p["capture_method"] for p in d["paths"]] == ["btrfs-snapshot"], d["paths"]
assert d["consistency"]["guarantee"] == "btrfs-snapshot", d["consistency"]
' "$inv/snapsvc/_meta/inventory.json"
    expect "$impl: backup ran btrfs subvolume snapshot -r and deleted it again" bash -c "
      grep -qE '^\+ btrfs subvolume snapshot -r /proc/self/fd/[0-9]+ $BTRFS_ROOT/.homelab-backup-snapshots/snapsvc-' '$E2E/backup-all-$impl.out' &&
      grep -qE '^\+ btrfs subvolume delete $BTRFS_ROOT/.homelab-backup-snapshots/snapsvc-' '$E2E/backup-all-$impl.out'"
    expect "$impl: livesvc inventory names the writer container and is best-effort" python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))
assert d["consistency"]["writers"] == [sys.argv[2]], d["consistency"]
assert all(s["capture_method"] == "best-effort" and s["writers"] == [sys.argv[2]]
           for s in d["paths"] + d["volumes"]), d
assert d["consistency"]["guarantee"] == "best-effort"
assert {"phase": "before", "name": "skip-absent", "result": "failed"} in d["consistency"]["optional_action_failures"]
' "$inv/livesvc/_meta/inventory.json" "$(docker inspect -f '{{.Id}}' e2e-live-writer)"
    expect "$impl: files-svc inventory records the optional action failure" python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))
assert {"phase": "after", "name": "optional-fails", "result": "failed"} in d["consistency"]["optional_action_failures"], d
' "$inv/files-svc/_meta/inventory.json"
    expect "$impl: stopsvc inventory is quiesced-copy" python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))
assert d["consistency"]["guarantee"] == "quiesced-copy", d["consistency"]
' "$inv/stopsvc/_meta/inventory.json"
  done
  # The KNOWN pattern for this source accepts xattr differences, so make sure
  # Go loses exactly what Python loses and nothing more.
  expect "py and go snapshots of files-svc/single are identical (KNOWN difference is shared)" \
    tree_diff "$E2E/restored-py/files-svc.single.json" "$E2E/restored-go/files-svc.single.json"
  expect "socket handling in the snapshot agrees" \
    test "$(getvar socket-in-snapshot-py)" = "$(getvar socket-in-snapshot-go)"
  expect "backup + command lines agree in count" test \
    "$(grep -c '^+ ' "$E2E/backup-all-py.out")" = "$(grep -c '^+ ' "$E2E/backup-all-go.out")"
}

verify_privilege_drop() {
  section check8 "privilege drop of run_as actions"
  local impl file
  for impl in py go; do
    file=$E2E/actions-$impl/before-1500.txt
    expect "$impl: run_as e2euser ran as uid/gid 1500 with no supplementary groups" bash -c "
      grep -qx 'id=uid=1500(e2euser) gid=1500(e2euser) groups=1500(e2euser)' '$file' &&
      grep -qP '^Groups:\s*$' '$file' && grep -qP '^Uid:\t1500\t1500\t1500\t1500$' '$file'"
    expect "$impl: e2euser action has HOME=/home/e2euser, fixed PATH, cwd = service dir" bash -c "
      grep -qx 'HOME=/home/e2euser' '$file' &&
      grep -qx 'PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin' '$file' &&
      grep -qx 'pwd=$STACKS/files-svc' '$file' &&
      grep -qx 'BACKUPCTL_SERVICE=files-svc' '$file' && grep -qx 'BACKUPCTL_OPERATION=backup' '$file'"
    file=$E2E/actions-$impl/after-1600.txt
    expect "$impl: run_as 1600:1700 ran as uid 1600 gid 1700 with no supplementary groups, HOME=/" bash -c "
      grep -qx 'id=uid=1600 gid=1700 groups=1700' '$file' && grep -qP '^Groups:\s*$' '$file' &&
      grep -qx 'HOME=/' '$file' && grep -qx 'BACKUPCTL_ACTION_PHASE=after' '$file'"
    expect "$impl: finally and on_success actions ran once" bash -c "
      [[ \$(wc -l < '$E2E/actions-$impl/finally.log') == 1 && \$(wc -l < '$E2E/actions-$impl/success.log') == 1 ]]"
    expect "$impl: live run-present action ran (container running)" \
      test -s "$E2E/actions-$impl/live-present.log"
  done
  for file in before-1500.txt after-1600.txt; do
    if diff "$E2E/actions-py/$file" "$E2E/actions-go/$file" >"$E2E/actions-$file.diff"; then
      ok "action identity and environment agree between Python and Go ($file)"
    else
      bad "action identity or environment differs ($file):"
      sed 's/^/      /' "$E2E/actions-$file.diff"
    fi
  done
}

phase_backup() {
  compare_readonly "before any backup"
  backup_all_with py
  compare_readonly "after the Python backup (Go reads Python state)"
  backup_all_with go
  compare_readonly "after the Go backup (Python reads Go state)"
  compare_inventories
  verify_privilege_drop
}

# ----------------------------------------------------------------- check 4

mutate_stopsvc() {
  local vol
  vol="$(volume_dir stopsvc_appdata)"
  printf 'changed\n' >"$DATA/e2e-stop/bind/f1"
  rm -f -- "$DATA/e2e-stop/bind/sub/f2"
  printf 'new\n' >"$DATA/e2e-stop/bind/new-file"
  rm -f -- "$vol/conf/app.ini"
  printf 'x' >>"$vol/db.dat"
}

mutate_files_svc() {
  local tree=$DATA/e2e-files/tree
  printf 'changed\n' >"$tree/keep/a.txt"
  setfattr -x user.e2e "$tree/keep/a.txt"
  setfacl -b "$tree/keep/a.txt"
  chmod 0777 "$tree/keep/sub/b.bin"
  chown 0:0 "$tree/keep/sub/b.bin"
  rm -f -- "$tree/keep/sub/hard2" "$tree/keep/link"
  printf 'extra\n' >"$tree/keep/extra.txt"
  printf 'changed single\n' >"$DATA/e2e-files/single.conf"
}

verify_live_against() {
  # TAG SERVICE... : live trees must equal the source descriptions of TAG
  local tag=$1 service source live problems
  shift
  for service in "$@"; do
    case "$service" in
      stopsvc)
        tree "$STACKS/stopsvc/compose.yaml" >"$E2E/live.json"
        verify_one "$tag" stopsvc compose
        tree "$DATA/e2e-stop/bind" >"$E2E/live.json"
        verify_one "$tag" stopsvc bind
        tree "$(volume_dir stopsvc_appdata)" >"$E2E/live.json"
        verify_one "$tag" stopsvc appdata
        ;;
      files-svc)
        tree "$DATA/e2e-files/tree" --only keep --drop keep/cache >"$E2E/live.json"
        verify_one "$tag" files-svc tree
        tree "$DATA/e2e-files/single.conf" >"$E2E/live.json"
        verify_one "$tag" files-svc single
        ;;
    esac
  done
}

verify_one() {
  local tag=$1 service=$2 source=$3 problems
  if problems="$(tree_diff "$E2E/src-$tag/$service.$source.json" "$E2E/live.json" --ignore-types socket)"; then
    ok "live $service/$source equals the $tag snapshot source"
  else
    report_tree_diff "$service.$source" "live $service/$source differs from the $tag snapshot source" "$problems"
  fi
}

cross_restore() {
  local restorer=$1 maker
  maker="$(other_impl "$restorer")"
  section check4 "$restorer restores snapshots made by $maker (existing deployment)"
  mutate_stopsvc
  run "$restorer" restore-stop restore stopsvc --snapshot "$(getvar "snap-$maker-stopsvc")" \
    --apply --start --yes --keep-manifest
  expect_rc 0 "$restorer restore --apply --start of the $maker stopsvc snapshot"
  verify_live_against "$maker" stopsvc
  expect "stopsvc container runs after the restore" wait_running e2e-stop-app
  expect "no restore workspace left for stopsvc" dir_empty "$RESTORES/stopsvc"
  expect "lock released after restore" lock_free

  mutate_files_svc
  run "$restorer" restore-files restore files-svc --snapshot "$(getvar "snap-$maker-files-svc")" \
    --apply --yes --keep-manifest
  expect_rc 0 "$restorer restore --apply of the $maker files-svc snapshot"
  verify_live_against "$maker" files-svc
  if [[ -e "$DATA/e2e-files/tree/keep/sock" ]]; then
    note "$restorer: keep/sock exists after the files restore"
  else
    note "$restorer: keep/sock is absent after the files restore (sockets are not rebuilt)"
  fi
  local survivors=""
  for path in other/ignored.txt top.log keep/cache/junk.tmp; do
    [[ -e "$DATA/e2e-files/tree/$path" ]] && survivors+="$path "
  done
  setvar "survivors-$restorer" "$survivors"
  note "$restorer: files outside the include/exclude filter after restore: ${survivors:-none}"
}

phase_crossrestore() {
  cross_restore go
  cross_restore py
  section check4 "filtered-out files are treated the same by both restores"
  expect "the same files outside the filter survive a Python and a Go restore" \
    test "$(getvar survivors-go)" = "$(getvar survivors-py)"
  # Bring the fixture back to the state the later phases expect.
  if [[ ! -S "$DATA/e2e-files/tree/keep/sock" ]]; then
    rm -f -- "$DATA/e2e-files/tree/keep/sock"
    make_socket "$DATA/e2e-files/tree/keep/sock"
  fi
}

remove_stop_deployment() {
  compose stopsvc down --volumes >/dev/null 2>&1
  docker volume rm -f stopsvc_appdata >/dev/null 2>&1
  rm -rf -- "$STACKS/stopsvc" "$DATA/e2e-stop/bind"
}

rebuild_restore() {
  local restorer=$1 maker dir
  maker="$(other_impl "$restorer")"
  section check4 "$restorer rebuilds stopsvc from a $maker snapshot (two-step flow)"
  remove_stop_deployment
  expect "stopsvc deployment, bind data and volume are gone" bash -c "
    [[ ! -e '$STACKS/stopsvc' && ! -e '$DATA/e2e-stop/bind' ]] && ! docker volume inspect stopsvc_appdata >/dev/null 2>&1"
  run "$restorer" rebuild-download restore stopsvc --snapshot "$(getvar "snap-$maker-stopsvc")" --yes
  expect_rc 0 "$restorer restore (download only) of the $maker snapshot"
  dir="$(grep -oE "$RESTORES/stopsvc/[0-9]{8}-[0-9]{6}-[0-9]{9}" "$OUT" | tail -n 1)"
  if [[ -z "$dir" || ! -f "$dir/_meta/backup.yaml" ]]; then
    bad "$restorer: no restore directory with _meta/backup.yaml in the output"
    return
  fi
  ok "$restorer downloaded to $dir"
  install -d -o root -g root -m 0755 "$STACKS/stopsvc"
  install -o root -g root -m 0600 "$dir/_meta/backup.yaml" "$STACKS/stopsvc/backup.yaml"
  run py rebuild-validate validate; local py_rc=$RC
  run go rebuild-validate validate; local go_rc=$RC
  expect "validate agrees on the half-rebuilt service ($py_rc/$go_rc)" test "$py_rc" = "$go_rc"
  run "$restorer" rebuild-apply apply stopsvc "$dir" --start --yes
  expect_rc 0 "$restorer apply --start of the downloaded $maker snapshot"
  verify_live_against "$maker" stopsvc
  expect "stopsvc container runs after the rebuild" wait_running e2e-stop-app
  expect "rebuilt volume carries the Compose labels" bash -c \
    "[[ \"\$(docker volume inspect -f '{{index .Labels \"com.docker.compose.project\"}}/{{index .Labels \"com.docker.compose.volume\"}}' stopsvc_appdata)\" == stopsvc/appdata ]]"
  if [[ -e "$dir" ]]; then
    note "$restorer: apply leaves the downloaded workspace $dir in place"
  else
    note "$restorer: apply removed the downloaded workspace"
  fi
  [[ -e "$dir" ]] && setvar "rebuild-left-$restorer" yes || setvar "rebuild-left-$restorer" no
  expect "lock released after the rebuild" lock_free
}

phase_rebuild() {
  rebuild_restore go
  rebuild_restore py
  section check4 "rebuild workspace handling agrees"
  expect "both implementations treat the applied workspace the same" \
    test "$(getvar rebuild-left-go)" = "$(getvar rebuild-left-py)"
}

# ----------------------------------------------------------------- check 5

lock_interop() {
  local holder=$1 other pid i rc holder_bin
  other="$(other_impl "$holder")"
  holder_bin="$(impl_bin "$holder")"
  section check5 "$other while $holder holds the global lock"
  printf '25\n' >"$STACKS/slowsvc/delay"
  "$holder_bin" backup slowsvc >"$LOGS/lock-$holder.out" 2>&1 </dev/null &
  pid=$!
  for i in $(seq 1 100); do
    lock_free || break
    sleep 0.2
  done
  expect "$holder backup slowsvc holds the lock" bash -c "! flock -n '$LOCK' true"
  run "$other" run-due-locked run-due
  expect_rc 0 "$other run-due while $holder holds the lock"
  expect "$other run-due printed SKIP:" grep -q '^SKIP:' "$OUT"
  run "$other" maintenance-locked maintenance --no-wait
  expect "$other maintenance --no-wait printed SKIP: and exited 0" bash -c \
    "[[ $RC == 0 ]] && grep -q '^SKIP:' '$OUT'"
  run "$other" status-locked status
  expect "$other status reports the $holder lock holder pid=$pid" python3 -c '
import json, sys
rows = [json.loads(l) for l in open(sys.argv[1]) if l.startswith("{")]
holders = [r["lock_holder"] for r in rows if "lock_holder" in r]
assert holders and holders[0]["pid"] == int(sys.argv[2]), holders
' "$ERR" "$pid"
  # A manual backup waits for the lock (blocking flock) and then runs.
  run "$other" backup-locked backup slowsvc
  expect "$other backup waits until $holder releases the lock, then succeeds" bash -c \
    "[[ $RC == 0 ]] && ! kill -0 $pid 2>/dev/null"
  wait "$pid"
  rc=$?
  expect "$holder slow backup finished successfully (exit $rc)" test "$rc" -eq 0
  printf '0\n' >"$STACKS/slowsvc/delay"
  expect "lock released" lock_free
  run "$other" list-after list
  expect "$other list reads the state $holder wrote (slowsvc not due)" \
    grep -qE '^Slow Service \[slowsvc\]: cron .*; next at ' "$OUT"
}

phase_lock() {
  lock_interop py
  lock_interop go
  compare_readonly "after the lock tests"
}

# ----------------------------------------------------------------- check 6

plant_sched_state() {
  local root=/var/lib/homelab-backup/sched-state
  rm -rf -- "$root"
  install -d -o root -g root -m 0700 "$root"
  python3 - "$root" <<'EOF'
import datetime as dt, json, os, sys
root = sys.argv[1]
now = dt.datetime.now(dt.timezone.utc)
old = now - dt.timedelta(days=2)
def state(service, when):
    return {"service": service, "first_seen_at": (now - dt.timedelta(days=30)).isoformat(),
            "last_result": "success", "last_success_at": when.isoformat(),
            "last_attempt_at": when.isoformat(), "last_finished_at": when.isoformat(),
            "last_duration_seconds": 1.5, "last_error": None}
for service, when in (("sched-due", old), ("sched-notdue", now)):
    path = os.path.join(root, service + ".json")
    with open(path, "w") as out:
        json.dump(state(service, when), out)
    os.chmod(path, 0o600)
EOF
}

due_lines() { sed -nE 's/^(.*): (DUE|skip) \(.*\)$/\1 \2/p' "$1" | sort; }

phase_sched() {
  section check6 "run-due picks the same services"
  local root=/srv/sched-stacks name
  rm -rf -- "$root"
  install -d -o root -g root -m 0755 "$root"
  for name in sched-due sched-notdue sched-missed; do
    install -d -m 0755 "$DATA/e2e-sched/$name"
    printf '%s\n' "$name" >"$DATA/e2e-sched/$name/data.txt"
    install -d -o root -g root -m 0755 "$root/$name"
  done
  install -o root -g root -m 0600 /dev/stdin "$root/sched-due/backup.yaml" <<EOF
version: 1
service: sched-due
schedule: {cron: "*/5 * * * *"}
retention: {keep_last: 3}
consistency: {mode: files}
sources: {paths: [{id: data, path: $DATA/e2e-sched/sched-due}]}
EOF
  install -o root -g root -m 0600 /dev/stdin "$root/sched-notdue/backup.yaml" <<EOF
version: 1
service: sched-notdue
schedule: {cron: "0 4 1 1 *"}
retention: {keep_last: 3}
consistency: {mode: files}
sources: {paths: [{id: data, path: $DATA/e2e-sched/sched-notdue}]}
EOF
  install -o root -g root -m 0600 /dev/stdin "$root/sched-missed/backup.yaml" <<EOF
version: 1
service: sched-missed
schedule: {cron: "0 4 1 1 *", max_lateness: 1h}
retention: {keep_last: 3}
consistency: {mode: files}
sources: {paths: [{id: data, path: $DATA/e2e-sched/sched-missed}]}
EOF
  cp -- "$CFG" "$E2E/config.yaml.main"
  write_config "$root" /var/lib/homelab-backup/sched-state
  local impl
  for impl in py go; do
    plant_sched_state
    run "$impl" list-sched list
    cp -- "$OUT" "$E2E/sched-list-$impl.out"
    run "$impl" run-due-sched run-due
    expect_rc 0 "$impl run-due with one due and two not-due services"
    due_lines "$OUT" >"$E2E/sched-$impl.txt"
    expect "$impl run-due marks exactly sched-due as DUE" bash -c \
      "[[ \"\$(grep ' DUE$' '$E2E/sched-$impl.txt')\" == 'sched-due DUE' && \$(wc -l < '$E2E/sched-$impl.txt') == 3 ]]"
    expect "$impl run-due backed up sched-due (fresh success state)" python3 -c '
import datetime as dt, json, sys
s = json.load(open(sys.argv[1]))
when = dt.datetime.fromisoformat(s["last_success_at"])
assert s["last_result"] == "success" and (dt.datetime.now(dt.timezone.utc) - when).total_seconds() < 300, s
' /var/lib/homelab-backup/sched-state/sched-due.json
    expect "$impl run-due did not touch sched-missed" test ! -e /var/lib/homelab-backup/sched-state/sched-missed.json
  done
  expect "Python and Go run-due agree on DUE/skip for every service" \
    diff "$E2E/sched-py.txt" "$E2E/sched-go.txt"
  expect "Python and Go list agree on the scheduling set" \
    diff <(list_keys "$E2E/sched-list-py.out") <(list_keys "$E2E/sched-list-go.out")
  install -m 0600 "$E2E/config.yaml.main" "$CFG"
}

# ----------------------------------------------------------------- check 7

phase_maint() {
  section check7 "maintenance commands with Go"
  run go maint-dry maintenance --dry-run
  expect_rc 0 "Go maintenance --dry-run"
  run go maint maintenance
  expect_rc 0 "Go maintenance"
  run go check check
  expect_rc 0 "Go check"
  local victim
  victim="$(restic_ snapshots --json --tag service:slowsvc | python3 -c '
import json, sys
items = sorted(json.load(sys.stdin), key=lambda s: s["time"])
print(items[0]["id"] if len(items) > 1 else "")')"
  if [[ -n "$victim" ]]; then
    run go delete-snapshot delete-snapshot slowsvc "${victim:0:8}" --yes
    expect_rc 0 "Go delete-snapshot slowsvc ${victim:0:8} --yes"
    # Compare IDs: later snapshots still name the deleted one as "parent".
    expect "the deleted snapshot is gone from the repository" bash -c \
      "! RESTIC_REPOSITORY='$REPO_DIR' RESTIC_PASSWORD_FILE=/etc/homelab-backup/restic-password RESTIC_CACHE_DIR='$E2E/restic-cache' restic --no-lock snapshots --json |
         python3 -c 'import json, sys; print(*(s[\"id\"] for s in json.load(sys.stdin)), sep=\"\\n\")' | grep -qx '$victim'"
  else
    bad "no slowsvc snapshot to delete"
  fi
  run go restore-download restore files-svc --yes --keep-manifest
  expect_rc 0 "Go restore files-svc (download only)"
  expect "a restore workspace exists before cleanup" bash -c \
    "[[ -n \"\$(find '$RESTORES' -mindepth 2 -maxdepth 2 -type d)\" ]]"
  run go cleanup-restores cleanup-restores --all --yes
  expect_rc 0 "Go cleanup-restores --all --yes"
  expect "no restore workspace remains" bash -c "[[ -z \"\$(find '$RESTORES' -mindepth 2 -maxdepth 2)\" ]]"
  run go unlock unlock
  expect_rc 0 "Go unlock"
  expect "lock released after maintenance" lock_free
  if restic_locking check >"$LOGS/restic-check.log" 2>&1; then
    ok "restic check passes after the Go maintenance commands"
  else
    bad "restic check failed (see $LOGS/restic-check.log)"
  fi
  run py maint-dry-py maintenance --dry-run
  expect_rc 0 "Python maintenance --dry-run on the Go-maintained repository"
}

# ----------------------------------------------------------------- check 9

interrupt_backup() {
  local impl=$1 bin pid rc i vol state
  bin="$(impl_bin "$impl")"
  section check9 "SIGINT to a $impl stop-mode backup during the copy"
  vol="$(volume_dir intsvc_bigvol)"
  [[ -f "$vol/big.bin" ]] || head -c 3G /dev/urandom >"$vol/big.bin"
  rm -rf -- "$STAGING/intsvc"
  # A background job of a non-interactive shell starts with SIGINT ignored,
  # and CPython then never raises KeyboardInterrupt; restore the default so
  # this behaves like Ctrl-C on a terminal (sent to the whole process group).
  setsid env --default-signal=INT "$bin" backup intsvc >"$LOGS/interrupt-$impl.out" 2>&1 </dev/null &
  pid=$!
  for i in $(seq 1 600); do
    if ! container_running e2e-int-app && [[ -d "$STAGING/intsvc/volumes/big" ]]; then
      break
    fi
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
  done
  sleep 1
  if ! kill -0 "$pid" 2>/dev/null; then
    bad "$impl backup finished before it could be interrupted"
    return
  fi
  expect "$impl: container is stopped while the copy runs" bash -c '! docker inspect -f "{{.State.Running}}" e2e-int-app | grep -q true'
  kill -INT -- "-$pid"
  wait "$pid"
  rc=$?
  sed 's/^/    | /' "$LOGS/interrupt-$impl.out" | tail -n 15
  expect "$impl: interrupted backup exits 130 (exit $rc)" test "$rc" -eq 130
  expect "$impl: prints ERROR: interrupted" grep -q '^ERROR: .*interrupt' "$LOGS/interrupt-$impl.out"
  expect "$impl: container e2e-int-app is started again" wait_running e2e-int-app
  expect "$impl: global lock released" lock_free
  state="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("last_result"))' "$STATE/intsvc.json" 2>/dev/null)"
  note "$impl: state after the interrupt: last_result=$state; staging left: $(find "$STAGING" -mindepth 1 -maxdepth 2 | tr '\n' ' ')"
  sleep 2
  note "$impl: helper containers after the interrupt: $(docker ps -a --format '{{.Image}} {{.Status}}' | grep volume-rsync | tr '\n' ';')"
  setvar "interrupt-state-$impl" "$state"
}

phase_interrupt() {
  interrupt_backup go
  interrupt_backup py
  section check9 "recovery after the interrupts"
  expect "Python and Go leave the same backup state after SIGINT" \
    test "$(getvar interrupt-state-go)" = "$(getvar interrupt-state-py)"
  rm -f -- "$(volume_dir intsvc_bigvol)/big.bin"
  local i
  for i in $(seq 1 30); do
    [[ -z "$(docker ps -q --filter ancestor="$(python3 -c 'import json; print(json.load(open("/usr/local/lib/homelab-backup/current/volume-helper-image"))["tag"])')")" ]] && break
    sleep 1
  done
  run go backup-after-interrupt backup intsvc
  expect_rc 0 "Go backup intsvc after the interrupts"
  expect "staging root is empty after the recovery backup" dir_empty "$STAGING"
  expect "intsvc state is success again" grep -q '"last_result": *"success"' "$STATE/intsvc.json"
}

# ---------------------------------------------------------------- check 10

phase_systemd() {
  section check10 "systemd units running the Go binary"
  install -d -m 0755 /etc/systemd/system/homelab-backup.service.d \
    /etc/systemd/system/homelab-backup-notify@.service.d
  printf '[Service]\nExecStart=\nExecStart=%s run-due\n' "$GO" \
    >/etc/systemd/system/homelab-backup.service.d/e2e-go.conf
  printf '[Service]\nExecStart=\nExecStart=%s notify-failure %%i\n' "$GO" \
    >/etc/systemd/system/homelab-backup-notify@.service.d/e2e-go.conf
  systemctl daemon-reload
  systemctl reset-failed homelab-backup.service 'homelab-backup-notify@*' 2>/dev/null || true
  local since rc
  since="$(date '+%Y-%m-%d %H:%M:%S')"
  systemctl start homelab-backup.service
  rc=$?
  expect "systemctl start homelab-backup.service (Go run-due) succeeds (exit $rc)" test "$rc" -eq 0
  expect "unit result is success" bash -c \
    "[[ \$(systemctl show -p Result --value homelab-backup.service) == success ]]"
  journalctl -u homelab-backup.service --since "$since" --no-pager -o cat >"$LOGS/systemd-ok.journal"
  expect "journal shows the Go run-due planning lines" grep -q 'No backups are due.' "$LOGS/systemd-ok.journal"
  expect "journal shows the backupctl-go ExecStart" bash -c \
    "systemctl show -p ExecStart --value homelab-backup.service | grep -q backupctl-go"

  # A due service whose required action fails makes run-due fail.
  install -d -m 0755 "$STACKS/failsvc" "$DATA/e2e-fail"
  printf 'x\n' >"$DATA/e2e-fail/x"
  write_manifest failsvc <<EOF
version: 1
service: failsvc
schedule: {cron: "*/5 * * * *"}
retention: {keep_last: 1}
consistency: {mode: files}
actions:
  backup:
    before:
      - {name: always-fails, command: [/usr/bin/false], run_as: root}
    on_failure:
      - name: record-failure
        script: 'env | grep ^BACKUPCTL_FAILURE_ | sort > /var/tmp/e2e-actions/failure-env.txt'
        run_as: root
sources: {paths: [{id: x, path: $DATA/e2e-fail}]}
EOF
  since="$(date '+%Y-%m-%d %H:%M:%S')"
  systemctl start homelab-backup.service
  rc=$?
  expect "systemctl start fails when a due backup fails (exit $rc)" test "$rc" -ne 0
  expect "unit result is exit-code" bash -c \
    "[[ \$(systemctl show -p Result --value homelab-backup.service) == exit-code ]]"
  local unit='homelab-backup-notify@homelab-backup.service.service' i
  for i in $(seq 1 60); do
    [[ "$(systemctl show -p ActiveState --value "$unit")" =~ ^(inactive|failed)$ ]] &&
      [[ -n "$(journalctl -u "$unit" --since "$since" --no-pager -o cat)" ]] && break
    sleep 1
  done
  journalctl -u homelab-backup.service --since "$since" --no-pager -o cat >"$LOGS/systemd-fail.journal"
  journalctl -u "$unit" --since "$since" --no-pager -o cat >"$LOGS/systemd-notify.journal"
  sed 's/^/    | /' "$LOGS/systemd-notify.journal" | tail -n 10
  expect "journal shows the scheduled backup failure" grep -q 'ERROR: scheduled backup failed' "$LOGS/systemd-fail.journal"
  expect "OnFailure= ran the Go notify-failure unit" bash -c \
    "systemctl show -p ExecStart --value '$unit' | grep -q backupctl-go"
  expect "notify-failure logged its ALERT: line" grep -q '^ALERT: systemd unit failed: homelab-backup.service' "$LOGS/systemd-notify.journal"
  expect "notify unit result is success" bash -c "[[ \$(systemctl show -p Result --value '$unit') == success ]]"
  mv -- "$ACTION_OUT/failure-env.txt" "$E2E/failure-env-go.txt" 2>/dev/null
  # The same failure through the Python implementation, for BACKUPCTL_FAILURE_*.
  run py failsvc-py backup failsvc
  expect "Python backup of failsvc fails" test "$RC" -ne 0
  mv -- "$ACTION_OUT/failure-env.txt" "$E2E/failure-env-py.txt" 2>/dev/null
  expect "on_failure sees the same BACKUPCTL_FAILURE_TYPE/PHASE/SERVICE in Python and Go" diff \
    <(grep -E '^BACKUPCTL_FAILURE_(TYPE|PHASE|SERVICE|SECONDARY)=' "$E2E/failure-env-py.txt") \
    <(grep -E '^BACKUPCTL_FAILURE_(TYPE|PHASE|SERVICE|SECONDARY)=' "$E2E/failure-env-go.txt")
  sed 's/^/    failure-env py| /' "$E2E/failure-env-py.txt"
  sed 's/^/    failure-env go| /' "$E2E/failure-env-go.txt"

  rm -rf -- "$STACKS/failsvc" "$DATA/e2e-fail" "$STATE/failsvc.json"
  rm -f -- /etc/systemd/system/homelab-backup.service.d/e2e-go.conf \
    /etc/systemd/system/homelab-backup-notify@.service.d/e2e-go.conf
  rmdir /etc/systemd/system/homelab-backup.service.d \
    /etc/systemd/system/homelab-backup-notify@.service.d 2>/dev/null
  systemctl daemon-reload
  systemctl reset-failed homelab-backup.service "$unit" 2>/dev/null || true
}

# ---------------------------------------------------------------- check 11

config_ops_round_trip() {
  local label=$1 binary=$2 archive rc before after
  section check11 "backup-configs.sh / restore-configs.sh with the $label helper"
  rm -f -- "$ROOT_DIR"/homelab-backup-configs-*.zip.age
  [[ -f "$E2E/age-key" ]] || ssh-keygen -q -t ed25519 -N '' -C e2e -f "$E2E/age-key"
  (cd "$ROOT_DIR" && HOMELAB_BACKUP_CONFIG_OPS_BINARY="$binary" \
    "${HELPER[@]}" pty-run --timeout 120 --input "2
$(cat "$E2E/age-key.pub")" -- ./backup-configs.sh) >"$LOGS/configops-backup-$label.log" 2>&1
  rc=$?
  tail -n 8 "$LOGS/configops-backup-$label.log" | sed 's/^/    | /'
  expect "$label: backup-configs.sh (timestamped archive) succeeds (exit $rc)" test "$rc" -eq 0
  archive="$(find "$ROOT_DIR" -maxdepth 1 -name 'homelab-backup-configs-*.zip.age' | head -n 1)"
  if [[ -z "$archive" ]]; then
    bad "$label: no encrypted archive was created"
    return
  fi
  ok "$label: created $(basename "$archive") owned by $(stat -c %U "$archive")"
  before="$(sha256sum "$CFG" | cut -d' ' -f1)"
  printf '# e2e mutation\n' >>"$CFG"
  (cd "$ROOT_DIR" && HOMELAB_BACKUP_CONFIG_OPS_BINARY="$binary" \
    ./restore-configs.sh --yes "$archive" <"$E2E/age-key") >"$LOGS/configops-restore-$label.log" 2>&1
  rc=$?
  tail -n 8 "$LOGS/configops-restore-$label.log" | sed 's/^/    | /'
  expect "$label: restore-configs.sh --yes succeeds (exit $rc)" test "$rc" -eq 0
  after="$(sha256sum "$CFG" | cut -d' ' -f1)"
  expect "$label: config.yaml is back to the archived content" test "$before" = "$after"
  expect "$label: restored config files are root-owned 0600" bash -c "
    [[ \$(stat -c '%U %a' '$CFG') == 'root 600' && \$(stat -c '%U %a' /etc/homelab-backup/restic-password) == 'root 600' ]]"
  rm -f -- "$archive"
  expect "lock released after config-ops" lock_free
}

phase_configops() {
  config_ops_round_trip go "$GO_BIN"
  config_ops_round_trip python ""
  run go validate-after-configops validate
  expect_rc 0 "Go validate after the config restore"
}

# ------------------------------------------------------------ launcher env

phase_launcher() {
  section launcher "the Go binary without the launcher environment"
  # vm-guest-test.sh tags homelab/volume-rsync:1, the config default; drop
  # that tag so only the release image install.sh built exists.
  if docker image inspect homelab/volume-rsync:1 >/dev/null 2>&1; then
    docker image rm homelab/volume-rsync:1 >/dev/null
    note "removed the homelab/volume-rsync:1 tag left by vm-guest-test.sh"
  fi
  STEP=$((STEP + 1))
  local base=$LOGS/$(printf '%03d' "$STEP")-bare-validate
  env -u HOMELAB_BACKUP_RELEASE_ROOT -u HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE \
    -u HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_DOCKERFILE "$GO_BIN" validate \
    >"$base.out" 2>"$base.err" </dev/null
  RC=$?
  sed 's/^/    | /' "$base.err" | tail -n 8
  note "bare Go validate exits $RC; missing-helper lines: $(grep -c 'helper image' "$base.err")"
  STEP=$((STEP + 1))
  base=$LOGS/$(printf '%03d' "$STEP")-bare-backup
  "$GO_BIN" backup stopsvc >"$base.out" 2>"$base.err" </dev/null
  RC=$?
  sed 's/^/    | /' "$base.err" | tail -n 8
  note "bare Go backup stopsvc exits $RC"
  expect "stopsvc container is running after the bare backup attempt" wait_running e2e-stop-app
  expect "lock released" lock_free
}

# --------------------------------------------------------- Go unit tests

GO_VERSION=1.27.4
phase_gounit() {
  section gounit "Go unit tests as real root"
  local goroot=/opt/e2e-go root_tree=/var/tmp/e2e-gotest-root user_tree=/var/tmp/e2e-gotest-tester rc
  if [[ ! -x "$goroot/go/bin/go" ]]; then
    mkdir -p "$goroot"
    curl -fsSL "https://go.dev/dl/go$GO_VERSION.linux-amd64.tar.gz" | tar -xz -C "$goroot" ||
      { bad "could not download Go $GO_VERSION"; return; }
  fi
  # Whole tree: some tests read homelab_backup/, parity/ and other repo files.
  rm -rf -- "$root_tree" "$user_tree"
  mkdir -p "$root_tree" "$user_tree"
  local tree
  for tree in "$root_tree" "$user_tree"; do
    tar -C "$ROOT_DIR" --exclude=./dist --exclude=./docs/node_modules \
      --exclude=./backupctl-go.e2e -cf - . | tar -C "$tree" -xf -
  done
  chmod 0700 "$root_tree"
  chown -R tester:tester "$user_tree"
  # The tests put control directories under t.TempDir(). As root every
  # ancestor must be root-owned and not group/world writable, so /tmp (1777)
  # is refused; give root a TMPDIR under /root. t.TempDir() subdirectories
  # follow the umask, so use 022 as scripts/go-test.sh's container does
  # (Ubuntu users default to 002, which makes them group-writable).
  local root_tmp user_tmp
  root_tmp="$(mktemp -d /root/e2e-gotmp.XXXXXX)"
  (cd "$root_tree" && umask 022 && GOTOOLCHAIN=local GOFLAGS=-trimpath HOME=/root TMPDIR="$root_tmp" \
    "$goroot/go/bin/go" test -count=1 -v ./... >"$E2E/gounit-root.log" 2>&1)
  rc=$?
  grep -E '^(ok|FAIL|---)' "$E2E/gounit-root.log" | grep -vE '^--- (PASS|SKIP)' | tail -n 60
  expect "go test ./... as root passes (exit $rc; log $E2E/gounit-root.log)" test "$rc" -eq 0
  user_tmp="$(sudo -u tester mktemp -d)"
  (cd "$user_tree" && sudo -u tester bash -c 'umask 022 && exec "$@"' _ \
    env GOTOOLCHAIN=local GOFLAGS=-trimpath HOME=/home/tester TMPDIR="$user_tmp" \
    "$goroot/go/bin/go" test -count=1 -v ./... >"$E2E/gounit-tester.log" 2>&1)
  rc=$?
  rm -rf -- "$root_tmp" "$user_tmp"
  grep -E '^(FAIL|---)' "$E2E/gounit-tester.log" | grep -vE '^--- (PASS|SKIP)' | tail -n 30
  expect "go test ./... as tester passes (exit $rc; log $E2E/gounit-tester.log)" test "$rc" -eq 0
  note "skips as root: $(grep -c -- '--- SKIP' "$E2E/gounit-root.log"); as tester: $(grep -c -- '--- SKIP' "$E2E/gounit-tester.log")"
  diff <(grep -- '--- SKIP' "$E2E/gounit-root.log" | sed 's/ (.*//' | sort) \
       <(grep -- '--- SKIP' "$E2E/gounit-tester.log" | sed 's/ (.*//' | sort) >"$E2E/gounit-skip.diff"
  sed 's/^/    skip-diff| /' "$E2E/gounit-skip.diff" | head -60
}

# ----------------------------------------------------------------- driver

summary() {
  printf '\n================ SUMMARY (this run) ================\n'
  printf 'failed assertions in this run: %s\n' "$RUN_FAILS"
  printf 'all results so far (%s):\n' "$E2E/results.txt"
  awk '{ split($2, a, /[][]/); key = a[2]; count[key, $1]++; keys[key] = 1 }
       END { for (k in keys) printf "  %-12s pass=%d fail=%d known=%d note=%d\n", k,
             count[k, "PASS"], count[k, "FAIL"], count[k, "KNOWN"], count[k, "NOTE"] }' \
    "$E2E/results.txt" | sort
  grep -E '^(FAIL|KNOWN)' "$E2E/results.txt" | sed 's/^/  /'
}

ALL_PHASES=(setup readonly backup crossrestore rebuild lock sched maint interrupt systemd configops launcher)
phases=("$@")
((${#phases[@]})) || phases=("${ALL_PHASES[@]}")
[[ " ${phases[*]} " == *" setup "* ]] && rm -f -- "$E2E/results.txt"
for phase in "${phases[@]}"; do
  declare -F "phase_$phase" >/dev/null || die "unknown phase: $phase"
done
for phase in "${phases[@]}"; do
  "phase_$phase"
done
summary
((RUN_FAILS == 0))
