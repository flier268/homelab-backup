#!/usr/bin/env bash
# End-to-end test of the installed backupctl on a real host: real Docker
# Compose services, a local restic repository, real Btrfs, systemd and root.
# Runs as root inside the vm-test.sh guest.
#
#   sudo ./vm-guest-e2e.sh [PHASE...]
#
# "backupctl install" installs the Go binary as /usr/local/sbin/backupctl,
# the implementation under test ("go"). The checks were written to compare
# two implementations; the second one ("py", the Python implementation
# before it was removed) is now the installed Go binary again, so every
# phase still runs and its absolute assertions still hold.
# By default the bare binary dist/backupctl-linux-amd64 of this tree is
# copied alone into an empty directory and installed with
# "./backupctl install" (the one-file install). HOMELAB_E2E_RELEASE_ARCHIVE
# names a release archive (scripts/build-release-archive.sh) to install
# through its install.sh shim instead.
#
# Phases (default: all but the upgrade phases, in this order):
#   setup        install the release (with a python3 tripwire on PATH),
#                build the fixture, start the Compose services
#   readonly     check 1 on the current state
#   backup       checks 2, 3 and 8 (and check 1 after each backup)
#   crossrestore check 4: existing-deployment restore across implementations
#   rebuild      check 4: two-step rebuild restore across implementations
#   lock         check 5: lock interoperability
#   sched        check 6: run-due picks the same services
#   maint        check 7: maintenance commands with Go, then restic check
#   interrupt    check 9: SIGINT during a stop-mode copy
#   systemd      check 10: backup unit and OnFailure= through systemd
#   configops    check 11: backupctl config export / restore / --rotate and a
#                tampered archive (tripwire)
#   launcher     the installed binary's release lease, helper image tag and
#                rebuild, docs and inventory as a non-root user
#   gounit       Go unit tests as real root (and as tester, for comparison)
#   uninstall    backupctl uninstall refuses while a backupctl holds the
#                lease, then removes everything but configuration and data
#                (tripwire); reinstall, then uninstall --purge
#   upgrade      (only when named; needs a clean VM) install the old Python
#                release from HOMELAB_E2E_OLD_TREE, back up, then install this
#                release over it twice and check timers, state, repository,
#                status, backup, restore and config import
#   upgradego    (only when named; needs a clean VM) install the published
#                Go release archive HOMELAB_E2E_OLD_TREE (1.1.0) with its
#                install.sh, back up, then run its "backupctl upgrade"
#                against a local stand-in for GitHub serving
#                HOMELAB_E2E_RELEASE_ARCHIVE (a higher version), while an
#                old backupctl holds its lease; check timers, state, backup,
#                restore and the config commands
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
GO=/usr/local/sbin/backupctl
PY=$GO
LIB_ROOT=/usr/local/lib/homelab-backup
RELEASE_ARCHIVE="${HOMELAB_E2E_RELEASE_ARCHIVE:-}"
OLD_TREE="${HOMELAB_E2E_OLD_TREE:-}"
# Where the installed release came from: the extracted archive, or this tree.
SOURCE_TREE=/home/tester/e2e-release
TRIPWIRE=/var/tmp/e2e-python-tripwire
IMAGE=alpine:3.24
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
report_tree_diff() {
  # DESCRIPTION PROBLEMS
  bad "$1:"
  printf '%s\n' "$2" | head -30
}

# xattr_is PATH NAME VALUE: PATH (not followed) has xattr NAME = VALUE.
xattr_is() {
  [[ "$(getfattr --absolute-names --no-dereference --only-values -n "$2" -- "$1" 2>/dev/null)" == "$3" ]]
}
# single_conf_attrs_ok PATH: the files-svc single-file source fixture's
# xattrs in every namespace and its ACL entry survived.
single_conf_attrs_ok() {
  xattr_is "$1" user.single one && xattr_is "$1" trusted.single root-only &&
    xattr_is "$1" security.e2e single &&
    getfacl --absolute-names --no-effective --numeric -cp -- "$1" 2>/dev/null | grep -qx 'user:1500:r--'
}
# compose_meta_ok: the stopsvc Compose file is root:root 0644 with the
# fixture's mtime (setup), not 0600 with the time of the restore.
compose_meta_ok() {
  [[ "$(stat -c '%u:%g %a %Y' -- "$STACKS/stopsvc/compose.yaml")" == "0:0 644 $(date -d '2020-01-02 03:04:05' +%s)" ]]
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
    # upgrade phase: whatever install.sh put there (the old Python launcher).
    py-installed) printf '%s\n' /usr/local/sbin/backupctl ;;
    *) die "unknown implementation $1" ;;
  esac
}
other_impl() { [[ "$1" == py ]] && echo go || echo py; }

# run IMPL LABEL ARGS...: run one backupctl command; sets RC, OUT and ERR.
# web_smoke sets the web UI password, runs homelab-backup-web.service and
# signs in with curl: the session cookie, the dashboard (this host's
# services) and the snapshot list (restic in the service's sandbox).
web_smoke() {
  local base=$1 jar
  jar="$(mktemp)"
  printf '%s\n' 'e2e web password 1' | "$GO" web passwd --stdin >"$base.passwd" 2>&1
  expect "backupctl web passwd --stdin sets the password" test -s /etc/homelab-backup-web/admin-password
  systemctl start homelab-backup-web.service
  local up=0
  for _ in $(seq 1 30); do
    curl -fsS http://127.0.0.1:8765/api/healthz >/dev/null 2>&1 && { up=1; break; }
    sleep 1
  done
  expect "homelab-backup-web.service answers on 127.0.0.1:8765" test "$up" = 1
  expect "the web UI refuses a foreign Host header (421)" bash -c \
    "[[ \$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: evil.example:8765' http://127.0.0.1:8765/) == 421 ]]"
  expect "the web UI signs in" curl -fsS -c "$jar" -H 'Content-Type: application/json' \
    -d '{"password":"e2e web password 1"}' -o "$base.login" http://127.0.0.1:8765/api/login
  expect "the dashboard lists this host's services" bash -c \
    "curl -fsS -b '$jar' http://127.0.0.1:8765/api/dashboard | tee '$base.dashboard' | grep -q '\"service\":'"
  expect "the snapshot list works inside the web service's sandbox" bash -c \
    "curl -fsS -b '$jar' http://127.0.0.1:8765/api/snapshots | tee '$base.snapshots' | grep -q '\"snapshots\":'"
  # Tasks run as transient units outside the web service's sandbox.
  local csrf task status=""
  csrf="$(sed -n 's/.*"csrf":"\([^"]*\)".*/\1/p' "$base.login")"
  web_post() {
    curl -sS -b "$jar" -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' -d "$2" \
      -o "$base.post" -w '%{http_code}' "http://127.0.0.1:8765$1"
  }
  # wait_task: waits for the task created by the last web_post; sets
  # task and status.
  wait_task() {
    task="$(sed -n 's/.*"id":"\([^"]*\)".*/\1/p' "$base.post")"
    status=""
    for _ in $(seq 1 600); do
      status="$(curl -fsS -b "$jar" "http://127.0.0.1:8765/api/tasks/$task" | sed -n 's/.*"status":"\([a-z]*\)".*/\1/p')"
      [[ "$status" == starting || "$status" == running ]] || break
      sleep 1
    done
    curl -fsS -b "$jar" "http://127.0.0.1:8765/api/tasks/$task/log?offset=0" >>"$base.task-log" || true
  }
  expect "a web backup task starts" test "$(web_post /api/tasks '{"kind":"backup"}')" = 201
  wait_task
  expect "the web backup task $task succeeded (status $status)" test "$status" = succeeded
  expect "the task's transient unit was collected" bash -c \
    "! systemctl list-units --all --no-legend 'homelab-backup-task-$task.service' | grep -q ."
  local check_was_enabled=0
  systemctl is-enabled --quiet homelab-backup-check.timer && check_was_enabled=1
  expect "the web UI enables the check timer" test "$(web_post /api/timers/homelab-backup-check.timer '{"enabled":true}')" = 204
  expect "the check timer is enabled" systemctl is-enabled --quiet homelab-backup-check.timer
  expect "the web UI disables the check timer" test "$(web_post /api/timers/homelab-backup-check.timer '{"enabled":false}')" = 204
  expect "the check timer is disabled again" bash -c "! systemctl is-enabled --quiet homelab-backup-check.timer"
  ((check_was_enabled)) && systemctl enable --now homelab-backup-check.timer >/dev/null 2>&1

  # Writes from inside the hardened web unit: config.yaml in /etc, a
  # backup.yaml below services_root, the global lock in /run.
  web_put() {
    curl -sS -b "$jar" -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' -H "If-Match: \"$2\"" \
      -X PUT --data-binary "@$3" -o "$base.put" -w '%{http_code}' "http://127.0.0.1:8765$1"
  }
  # doc_body FILE [EXTRA]: {"content": FILE's content + EXTRA} for a PUT.
  doc_body() {
    python3 -c 'import json, sys; print(json.dumps({"content": open(sys.argv[1]).read() + (sys.argv[2] if len(sys.argv) > 2 else "")}))' "$@"
  }
  json_field() { python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$@"; }
  local etag original="$base.config-original"
  cp -- "$CFG" "$original"
  curl -fsS -b "$jar" http://127.0.0.1:8765/api/config >"$base.config"
  etag="$(json_field "$base.config" etag)"
  doc_body "$original" $'# written by the web UI e2e\n' >"$base.config-body"
  expect "the web UI saves config.yaml" test "$(web_put /api/config "$etag" "$base.config-body")" = 200
  expect "config.yaml has the web UI's change" grep -qx '# written by the web UI e2e' "$CFG"
  expect "config.yaml stays root:root 0600" test "$(stat -c '%U:%G %a' "$CFG")" = "root:root 600"
  expect "the previous config.yaml was kept as a .bak" bash -c "compgen -G '$CFG.bak.*' >/dev/null"
  local saved
  saved="$(json_field "$base.put" etag)"
  expect "a save with a stale If-Match is refused (412)" test "$(web_put /api/config "$etag" "$base.config-body")" = 412
  doc_body "$original" >"$base.config-body"
  expect "the web UI restores the original config.yaml" test "$(web_put /api/config "$saved" "$base.config-body")" = 200
  expect "config.yaml is the original again" cmp -s "$original" "$CFG"

  local manifest="$STACKS/stopsvc/backup.yaml" manifest_original="$base.manifest-original"
  cp -- "$manifest" "$manifest_original"
  curl -fsS -b "$jar" 'http://127.0.0.1:8765/api/manifest?dir=stopsvc' >"$base.manifest"
  printf '%s' '{"cron":"0 5 1 1 *","enabled":true,"retry_after":"","max_lateness":""}' >"$base.schedule-body"
  expect "the web UI edits the stopsvc schedule" \
    test "$(web_put '/api/manifest/schedule?dir=stopsvc' "$(json_field "$base.manifest" etag)" "$base.schedule-body")" = 200
  expect "the stopsvc schedule changed in place" grep -qx '  cron: "0 5 1 1 \*"' "$manifest"
  expect "the rest of stopsvc's backup.yaml is unchanged" bash -c \
    "diff <(sed '/^schedule:/,/^[a-z]/d' '$manifest_original') <(sed '/^schedule:/,/^[a-z]/d' '$manifest')"
  doc_body "$manifest_original" >"$base.manifest-body"
  expect "the web UI restores stopsvc's backup.yaml" \
    test "$(web_put '/api/manifest?dir=stopsvc' "$(json_field "$base.put" etag)" "$base.manifest-body")" = 200
  expect "stopsvc's backup.yaml is the original again" cmp -s "$manifest_original" "$manifest"
  rm -f -- "$CFG".bak.* "$manifest".bak.*

  expect "the web UI reads the backup service's journal" bash -c \
    "curl -fsS -b '$jar' http://127.0.0.1:8765/api/units/homelab-backup.service/log | grep -q '\"log\":'"
  expect "the storage page sees the restic password file" bash -c \
    "curl -fsS -b '$jar' http://127.0.0.1:8765/api/storage | python3 -c 'import json,sys; sys.exit(0 if json.load(sys.stdin)[\"password_file\"][\"exists\"] else 1)'"

  # A downloaded restore, then the destructive path: wrong password,
  # then a confirmed clean.
  expect "a web restore (download) task starts" test "$(web_post /api/tasks '{"kind":"restore","services":["stopsvc"]}')" = 201
  wait_task
  expect "the web restore task $task succeeded (status $status)" test "$status" = succeeded
  local restore_id
  restore_id="$(curl -fsS -b "$jar" http://127.0.0.1:8765/api/restores |
    python3 -c 'import json,sys; r=[x["id"] for x in json.load(sys.stdin)["restores"] if x["service"]=="stopsvc"]; print(r[0] if r else "")')"
  expect "the restores page lists the download ($restore_id)" test -n "$restore_id"
  expect "restore apply with a wrong password is refused (403) and nothing starts" test \
    "$(web_post /api/tasks "{\"kind\":\"restore-apply\",\"services\":[\"stopsvc\"],\"restore_id\":\"$restore_id\",\"confirm\":\"stopsvc\",\"admin_password\":\"not the password\"}")" = 403
  expect "restore clean without the confirmation word is refused (422)" test \
    "$(web_post /api/tasks "{\"kind\":\"restore-clean\",\"targets\":[\"stopsvc/$restore_id\"],\"confirm\":\"stopsvc\",\"admin_password\":\"e2e web password 1\"}")" = 422
  expect "a confirmed restore clean starts" test \
    "$(web_post /api/tasks "{\"kind\":\"restore-clean\",\"targets\":[\"stopsvc/$restore_id\"],\"confirm\":\"delete\",\"admin_password\":\"e2e web password 1\"}")" = 201
  wait_task
  expect "the web restore clean task $task succeeded (status $status)" test "$status" = succeeded
  expect "the downloaded restore is gone" test ! -e "$RESTORES/stopsvc/$restore_id"

  systemctl stop homelab-backup-web.service
  rm -f "$jar"
}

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

# python3 tripwire: stubs first on PATH that log every lookup of python by
# name (with the calling process) and then run the real interpreter, so a
# hidden Python dependency is reported without breaking anything. Programs
# with an absolute #!/usr/bin/python3 shebang (apt hooks) are not caught,
# which is the point: only our scripts look python3 up on PATH.
make_tripwire() {
  local name
  install -d -m 0755 "$TRIPWIRE/bin"
  for name in python python3 "python3.$(python3 -c 'import sys; print(sys.version_info[1])' 2>/dev/null || echo 12)"; do
    install -m 0755 /dev/stdin "$TRIPWIRE/bin/$name" <<EOF
#!/bin/bash
printf '%s %s <- %s\n' "\$(basename "\$0")" "\$*" "\$(ps -o args= -p "\$PPID")" >>"$TRIPWIRE/log"
exec /usr/bin/$name "\$@"
EOF
  done
  : >"$TRIPWIRE/log"
}
# with_tripwire DESCRIPTION CMD...: run CMD with the stubs first on PATH and
# assert that nothing looked up python.
with_tripwire() {
  local description=$1 rc
  shift
  make_tripwire
  PATH="$TRIPWIRE/bin:$PATH" "$@"
  rc=$?
  if [[ -s "$TRIPWIRE/log" ]]; then
    bad "$description used python:"
    sed 's/^/      /' "$TRIPWIRE/log" | head -20
  else
    ok "$description used no python"
  fi
  return "$rc"
}

# Python sentinel: the guest's real interpreter (/usr/bin/python3.N) is
# replaced, for the whole run, by a bind-mounted wrapper that logs every
# start with its process ancestry and then runs the real interpreter under
# the name it was started as (so venv interpreters keep their venv). Unlike
# the PATH tripwire it also sees absolute paths, systemd units and anything
# backupctl starts with its fixed PATH. A start counts against this project
# when the interpreter runs a project script, or when an ancestor below the
# test driver is backupctl or one of the shell scripts. Not counted: this
# driver's own python3 helpers (vm-e2e-helper.py, JSON one-liners), system
# services (cloud-init) and package-manager hooks (the walk stops at apt,
# apt-get and dpkg, which install.sh runs and which run Python hooks of
# their own).
SENTINEL=/var/tmp/e2e-python-sentinel
python_sentinel_on() {
  local real mark canary
  real="$(readlink -f -- /usr/bin/python3)" || die 'cannot resolve /usr/bin/python3'
  if ! findmnt --noheadings --target "$real" --output TARGET 2>/dev/null | grep -qx "$real"; then
    install -d -m 0755 "$SENTINEL"
    [[ -f "$SENTINEL/real-python" ]] || cp -p -- "$real" "$SENTINEL/real-python"
    touch "$SENTINEL/log"
    chmod 0666 "$SENTINEL/log"
    install -m 0755 /dev/stdin "$SENTINEL/wrapper" <<EOF
#!/bin/bash
{
  printf 'START %s\n' "\$*"
  p=\$PPID
  while [[ "\$p" =~ ^[0-9]+\$ ]] && ((p > 1)); do
    printf '  %s\n' "\$(tr '\0' ' ' <"/proc/\$p/cmdline" 2>/dev/null | cut -c1-300)"
    p=\$(awk '/^PPid:/ {print \$2}' "/proc/\$p/status" 2>/dev/null)
  done
} >>"$SENTINEL/log" 2>/dev/null
exec -a "\$0" "$SENTINEL/real-python" "\$@"
EOF
    mount --bind "$SENTINEL/wrapper" "$real" || die "cannot bind-mount the Python sentinel over $real"
  fi
  "$real" -I -c 'import sys' || die 'the Python sentinel breaks the interpreter'
  # Positive control: a script named like the binary that runs python3 must
  # be reported, or an empty report would prove nothing.
  canary="$SENTINEL/canary/backupctl"
  install -d -m 0755 "$SENTINEL/canary"
  printf '#!/bin/bash\npython3 -c pass\n' | install -m 0755 /dev/stdin "$canary"
  mark="$(python_sentinel_mark)"
  "$canary" || die 'the sentinel canary failed to run'
  [[ -n "$(python_sentinel_hits "$mark")" ]] ||
    die 'the Python sentinel did not report its canary; its checks would prove nothing'
  printf 'Python sentinel active on %s (log %s); canary detected\n' "$real" "$SENTINEL/log"
}
# python_sentinel_off: remove the wrapper again, so that dpkg can replace the
# interpreter (the old Python release's install.sh in the upgrade phase
# upgrades python3.12); the next python_sentinel_on copies it afresh.
python_sentinel_off() {
  local real
  real="$(readlink -f -- /usr/bin/python3)" || die 'cannot resolve /usr/bin/python3'
  while findmnt --noheadings --target "$real" --output TARGET 2>/dev/null | grep -qx "$real"; do
    umount "$real" || die "cannot remove the Python sentinel from $real"
  done
  rm -f -- "$SENTINEL/real-python"
}
python_sentinel_mark() { wc -l <"$SENTINEL/log" 2>/dev/null || echo 0; }
# python_sentinel_hits MARK: the log blocks since MARK (a line count) in
# which a project process started Python.
python_sentinel_hits() {
  tail -n "+$(($1 + 1))" "$SENTINEL/log" | awk '
    function base(word) { sub(/.*\//, "", word); return word }
    function project(line, first, last,   n, w, i) {
      n = split(line, w, " ")
      for (i = first; i <= last && i <= n; i++)
        if (base(w[i]) ~ /^(backupctl|backupctl-linux-(amd64|arm64)|install\.sh|uninstall\.sh|backup-configs\.sh|restore-configs\.sh)$/) return 1
      return 0
    }
    # The interpreter itself running a project script (a shebang launcher).
    /^START / { if (block != "" && hit) print block; block = $0; hit = project($0, 2, 4); done = 0; next }
    {
      block = block "\n" $0
      if (done) next
      split($0, w, " ")
      if ($0 ~ /vm-guest-e2e\.sh/ || base(w[1]) ~ /^(apt|apt-get|dpkg)$/) { done = 1; next }
      if (project($0, 1, 2)) hit = 1
    }
    END { if (block != "" && hit) print block }'
}
# python_sentinel_check DESCRIPTION MARK: no project process started Python
# since MARK.
python_sentinel_check() {
  local description=$1 mark=$2 hits
  [[ -f "$SENTINEL/log" ]] || { bad "$description: the Python sentinel is not active"; return; }
  hits="$(python_sentinel_hits "$mark")"
  if [[ -n "$hits" ]]; then
    bad "$description: a project process started Python:"
    printf '%s\n' "$hits" | head -40 | sed 's/^/      /'
  else
    ok "$description: nothing from this project started Python ($(tail -n "+$((mark + 1))" "$SENTINEL/log" | grep -c '^START') interpreter starts, all from the test driver, the system or package-manager hooks)"
  fi
}

# prepare_source_tree: the tree owned by tester that the config commands run
# in (they write their archives there): the extracted release archive, whose
# install.sh installs it, or a copy of this tree when none is given.
prepare_source_tree() {
  rm -rf -- "$SOURCE_TREE"
  if [[ -n "$RELEASE_ARCHIVE" ]]; then
    install -d -o tester -g tester -m 0755 "$SOURCE_TREE"
    sudo -u tester tar -xzf "$RELEASE_ARCHIVE" -C "$SOURCE_TREE" --strip-components=1 ||
      die "cannot extract $RELEASE_ARCHIVE"
  else
    install -d -o tester -g tester -m 0755 "$SOURCE_TREE"
    (cd "$ROOT_DIR" && tar --exclude=./backupctl-go.e2e -cf - .) |
      sudo -u tester tar -xf - -C "$SOURCE_TREE"
  fi
}

# The one-file install: the bare binary alone in an empty directory.
BARE_DIR=/home/tester/e2e-bin
install_release() {
  # install_release DESCRIPTION: run the release archive's install.sh from
  # $SOURCE_TREE, or "./backupctl install" with the bare binary.
  local rc
  if [[ -n "$RELEASE_ARCHIVE" ]]; then
    printf 'Installing %s with its install.sh...\n' "$SOURCE_TREE"
    (cd "$SOURCE_TREE" && with_tripwire "$1" ./install.sh) >"$LOGS/install-$STEP.log" 2>&1
    rc=$?
  else
    rm -rf -- "$BARE_DIR"
    install -d -o tester -g tester -m 0755 "$BARE_DIR"
    install -o tester -g tester -m 0755 "$ROOT_DIR/dist/backupctl-linux-amd64" "$BARE_DIR/backupctl"
    printf 'Installing the bare binary %s/backupctl...\n' "$BARE_DIR"
    (cd "$BARE_DIR" && with_tripwire "$1" ./backupctl install) >"$LOGS/install-$STEP.log" 2>&1
    rc=$?
    expect "the one-file install needed nothing but the binary" test "$(ls -A "$BARE_DIR")" = backupctl
  fi
  tail -n 5 "$LOGS/install-$STEP.log" | sed 's/^/    | /'
  grep -E '^(PASS|FAIL) ' "$LOGS/install-$STEP.log"
  STEP=$((STEP + 1))
  return "$rc"
}

# verify_no_python_installed [KEEP]: no venv, app or *.py in any release,
# except KEEP (an older Python release an upgrade retains as previous).
verify_no_python_installed() {
  local keep=${1:-} where="under $LIB_ROOT" skip=()
  if [[ -n "$keep" ]]; then
    where+=" outside the retained $keep"
    skip=(-not -path "$keep" -not -path "$keep/*")
  fi
  expect "no Python from this project is installed (no venv, app or *.py $where)" test -z \
    "$(find "$LIB_ROOT" -path "$LIB_ROOT/releases/*" "${skip[@]}" \
      \( -name venv -o -name app -o -name '*.py' \) -print -quit)"
}

# verify_installed_layout [KEEP]: see verify_no_python_installed.
verify_installed_layout() {
  local launcher release
  launcher="$(readlink -- "$GO")"
  release="$(readlink -f -- "$LIB_ROOT/current")"
  expect "/usr/local/sbin/backupctl is a symlink to the current release's binary ($launcher)" \
    test "$launcher" = "$release/backupctl"
  expect "the installed backupctl is a static ELF binary" bash -c \
    "head -c 4 '$release/backupctl' | od -An -c | grep -q 'E   L   F'"
  expect "installed backupctl --version matches the source version" test \
    "$("$GO" --version)" = "backupctl $(sed -n 's/^const Version = "\([0-9.]*\)"$/\1/p' "$SOURCE_TREE/internal/version/version.go")"
  local expected="./.lease ./Dockerfile.volume-rsync ./backupctl ./volume-helper-image"
  if ! "$GO" install --help | grep -q 'This build embeds the web UI.'; then
    note "this backupctl does not embed the web UI (placeholder page only)"
  fi
  if [[ -n "$RELEASE_ARCHIVE" ]]; then
    expect "the release archive's binary embeds the web UI" bash -c \
      "'$GO' install --help | grep -q 'This build embeds the web UI.'"
  fi
  expect "the installed units are the embedded copies of systemd/" bash -c \
    "for f in '$SOURCE_TREE'/systemd/*; do cmp -s \"\$f\" /etc/systemd/system/\$(basename \"\$f\") || exit 1; done"
  expect "the release's helper Dockerfile is the embedded copy" \
    cmp -s "$SOURCE_TREE/Dockerfile.volume-rsync" "$release/Dockerfile.volume-rsync"
  expect "the release holds only the binary, lease, helper metadata and Dockerfile" test \
    "$(cd "$release" && find . -mindepth 1 | sort | tr '\n' ' ')" = \
    "$(tr ' ' '\n' <<<"$expected" | sort | tr '\n' ' ')"
  verify_no_python_installed "${1:-}"
  expect "every unit runs /usr/local/sbin/backupctl" bash -c \
    "! grep -h '^ExecStart=' /etc/systemd/system/homelab-backup*.service | grep -v '^ExecStart=/usr/local/sbin/backupctl '"
}

install_implementations() {
  prepare_source_tree
  install_release "install on a clean host" || die 'install failed'
  verify_installed_layout
  printf 'py: %s (%s)\ngo: %s (%s)\n' "$PY" "$("$PY" --version)" "$GO" "$("$GO" --version)"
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
  setfattr -n trusted.single -v root-only "$DATA/e2e-files/single.conf"
  setfattr -n security.e2e -v single "$DATA/e2e-files/single.conf"
  setfacl -m u:1500:r-- "$DATA/e2e-files/single.conf"
  # shellcheck disable=SC2016 # expanded by the action's shell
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
  # An old mtime, so a restore that publishes the Compose file with the
  # current time cannot match it by accident.
  touch -d '2020-01-02 03:04:05' "$STACKS/stopsvc/compose.yaml"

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
  section setup "install the release, build the fixture"
  prepare_host
  remove_fixture
  install_implementations
  build_fixture
  local timer
  for timer in homelab-backup.timer homelab-backup-maintenance.timer \
      homelab-backup-check.timer homelab-backup-status.timer; do
    expect "$timer is not active (no scheduled run can interfere)" \
      bash -c "! systemctl is-active --quiet $timer"
  done
  run go init repo init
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
      report_tree_diff "$impl snapshot of $service/$source differs from the source" "$problems"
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
  # shellcheck disable=SC2016 # expanded by the inner bash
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
  # shellcheck disable=SC2016 # expanded by the inner bash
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
  expect "py and go snapshots of files-svc/single are identical" \
    tree_diff "$E2E/restored-py/files-svc.single.json" "$E2E/restored-go/files-svc.single.json"
  # A single-file source is staged through a pinned descriptor; rsync alone
  # dropped its xattrs there (it reads them from the /proc/self/fd link).
  for impl in py go; do
    expect "$impl snapshot of files-svc/single keeps user.*, trusted.*, security.* xattrs and the ACL (plain restic restore)" \
      single_conf_attrs_ok "$E2E/restored-$impl/files-svc/paths/single/single.conf"
  done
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
  setfattr -x user.single "$DATA/e2e-files/single.conf"
  setfattr -x trusted.single "$DATA/e2e-files/single.conf"
  setfacl -b "$DATA/e2e-files/single.conf"
}

verify_live_against() {
  # TAG SERVICE... : live trees must equal the source descriptions of TAG
  local tag=$1 service source problems
  shift
  for service in "$@"; do
    case "$service" in
      stopsvc)
        tree "$STACKS/stopsvc/compose.yaml" >"$E2E/live.json"
        verify_one "$tag" stopsvc compose
        expect "restored stopsvc compose.yaml is root:root 0644 with the snapshot's mtime" compose_meta_ok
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
        expect "restored files-svc single.conf has its user.*, trusted.*, security.* xattrs and ACL back" \
          single_conf_attrs_ok "$DATA/e2e-files/single.conf"
        ;;
    esac
  done
}

verify_one() {
  local tag=$1 service=$2 source=$3 problems
  if problems="$(tree_diff "$E2E/src-$tag/$service.$source.json" "$E2E/live.json" --ignore-types socket)"; then
    ok "live $service/$source equals the $tag snapshot source"
  else
    report_tree_diff "live $service/$source differs from the $tag snapshot source" "$problems"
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
  if [[ -e "$dir" ]]; then setvar "rebuild-left-$restorer" yes; else setvar "rebuild-left-$restorer" no; fi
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
  local holder=$1 other pid rc holder_bin
  other="$(other_impl "$holder")"
  holder_bin="$(impl_bin "$holder")"
  section check5 "$other while $holder holds the global lock"
  printf '25\n' >"$STACKS/slowsvc/delay"
  "$holder_bin" backup slowsvc >"$LOGS/lock-$holder.out" 2>&1 </dev/null &
  pid=$!
  for _ in $(seq 1 100); do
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
  run go maint-dry repo maintain --dry-run
  expect_rc 0 "Go maintenance --dry-run"
  run go maint repo maintain
  expect_rc 0 "Go maintenance"
  run go check repo check
  expect_rc 0 "Go check"
  local victim
  victim="$(restic_ snapshots --json --tag service:slowsvc | python3 -c '
import json, sys
items = sorted(json.load(sys.stdin), key=lambda s: s["time"])
print(items[0]["id"] if len(items) > 1 else "")')"
  if [[ -n "$victim" ]]; then
    run go delete-snapshot snapshots delete slowsvc "${victim:0:8}" --yes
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
  run go cleanup-restores restore clean --all --yes
  expect_rc 0 "Go cleanup-restores --all --yes"
  expect "no restore workspace remains" bash -c "[[ -z \"\$(find '$RESTORES' -mindepth 2 -maxdepth 2)\" ]]"
  run go unlock repo unlock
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
  local impl=$1 bin pid rc vol state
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
  for _ in $(seq 1 600); do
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
  for _ in $(seq 1 30); do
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
  section check10 "systemd units running the installed Go binary"
  systemctl daemon-reload
  systemctl reset-failed homelab-backup.service 'homelab-backup-notify@*' 2>/dev/null || true
  expect "/usr/local/sbin/backupctl, which every unit runs, is the release's Go binary" bash -c \
    "[[ \$(readlink -f /usr/local/sbin/backupctl) == $LIB_ROOT/releases/release.*/backupctl ]]"
  local since rc
  since="$(date '+%Y-%m-%d %H:%M:%S')"
  systemctl start homelab-backup.service
  rc=$?
  expect "systemctl start homelab-backup.service (run-due) succeeds (exit $rc)" test "$rc" -eq 0
  expect "unit result is success" bash -c \
    "[[ \$(systemctl show -p Result --value homelab-backup.service) == success ]]"
  journalctl -u homelab-backup.service --since "$since" --no-pager -o cat >"$LOGS/systemd-ok.journal"
  expect "journal shows the run-due planning lines" grep -q 'No backups are due.' "$LOGS/systemd-ok.journal"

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
  local unit='homelab-backup-notify@homelab-backup.service.service'
  for _ in $(seq 1 60); do
    [[ "$(systemctl show -p ActiveState --value "$unit")" =~ ^(inactive|failed)$ ]] &&
      [[ -n "$(journalctl -u "$unit" --since "$since" --no-pager -o cat)" ]] && break
    sleep 1
  done
  journalctl -u homelab-backup.service --since "$since" --no-pager -o cat >"$LOGS/systemd-fail.journal"
  journalctl -u "$unit" --since "$since" --no-pager -o cat >"$LOGS/systemd-notify.journal"
  sed 's/^/    | /' "$LOGS/systemd-notify.journal" | tail -n 10
  expect "journal shows the scheduled backup failure" grep -q 'ERROR: scheduled backup failed' "$LOGS/systemd-fail.journal"
  expect "OnFailure= ran notify-failure: it logged its ALERT: line" grep -q '^ALERT: systemd unit failed: homelab-backup.service' "$LOGS/systemd-notify.journal"
  expect "notify unit result is success" bash -c "[[ \$(systemctl show -p Result --value '$unit') == success ]]"
  mv -- "$ACTION_OUT/failure-env.txt" "$E2E/failure-env-go.txt" 2>/dev/null
  # The same failure through the "py" implementation, for BACKUPCTL_FAILURE_*.
  run py failsvc-py backup failsvc
  expect "py backup of failsvc fails" test "$RC" -ne 0
  mv -- "$ACTION_OUT/failure-env.txt" "$E2E/failure-env-py.txt" 2>/dev/null
  expect "on_failure sees the same BACKUPCTL_FAILURE_TYPE/PHASE/SERVICE in py and go" diff \
    <(grep -E '^BACKUPCTL_FAILURE_(TYPE|PHASE|SERVICE|SECONDARY)=' "$E2E/failure-env-py.txt") \
    <(grep -E '^BACKUPCTL_FAILURE_(TYPE|PHASE|SERVICE|SECONDARY)=' "$E2E/failure-env-go.txt")
  sed 's/^/    failure-env py| /' "$E2E/failure-env-py.txt"
  sed 's/^/    failure-env go| /' "$E2E/failure-env-go.txt"

  rm -rf -- "$STACKS/failsvc" "$DATA/e2e-fail" "$STATE/failsvc.json"
  systemctl reset-failed homelab-backup.service "$unit" 2>/dev/null || true
  start_other_units
}

# start_other_units: systemctl start of every other service and timer.
start_other_units() {
  local service rc want result timer status_rc
  run go status-before-units status
  status_rc=$RC
  for service in homelab-backup-maintenance.service homelab-backup-check.service \
      homelab-backup-status.service; do
    want=0
    [[ "$service" == homelab-backup-status.service ]] && want=$status_rc
    systemctl reset-failed "$service" 2>/dev/null || true
    systemctl start "$service"
    rc=$?
    result="$(systemctl show -p Result --value "$service")"
    journalctl -u "$service" -n 8 --no-pager -o cat | sed "s/^/    $service| /"
    if ((want == 0)); then
      expect "systemctl start $service succeeds (exit $rc, result $result)" test "$rc" -eq 0
    else
      expect "systemctl start $service fails as backupctl status exits $want (exit $rc, result $result)" \
        test "$result" = exit-code
    fi
    systemctl reset-failed "$service" 2>/dev/null || true
  done
  for timer in homelab-backup.timer homelab-backup-maintenance.timer \
      homelab-backup-check.timer homelab-backup-status.timer; do
    systemctl start "$timer"
    expect "systemctl start $timer activates it (next: $(systemctl show -p NextElapseUSecRealtime --value "$timer"))" \
      systemctl is-active --quiet "$timer"
    systemctl stop "$timer"
  done
  expect "lock released after the units" lock_free
}

# ---------------------------------------------------------------- check 11

# config_ops_backup LABEL TREE [CMD...]: create a timestamped archive in
# TREE with CMD (default: the installed "backupctl config export"; the
# upgrade phases pass an old release's ./backup-configs.sh) through a pty;
# sets ARCHIVE. TRIPWIRE_ON=0 drops the python tripwire from its PATH.
config_ops_backup() {
  local label=$1 tree=$2 rc path_prefix="" name
  shift 2
  (($#)) || set -- "$GO" config export
  name="$(basename "$1")${2:+ $2}${3:+ $3}"
  ARCHIVE=
  rm -f -- "$tree"/homelab-backup-configs-*.zip.age
  [[ -f "$E2E/age-key" ]] || ssh-keygen -q -t ed25519 -N '' -C e2e -f "$E2E/age-key"
  if [[ "${TRIPWIRE_ON:-1}" == 1 ]]; then
    make_tripwire
    path_prefix="$TRIPWIRE/bin:"
  fi
  (cd "$tree" && "${HELPER[@]}" pty-run --timeout 120 --input "2
$(cat "$E2E/age-key.pub")" -- env PATH="$path_prefix$PATH" "$@") >"$LOGS/configops-backup-$label.log" 2>&1
  rc=$?
  tail -n 8 "$LOGS/configops-backup-$label.log" | sed 's/^/    | /'
  expect "$label: $name (timestamped archive) succeeds (exit $rc)" test "$rc" -eq 0
  if [[ -n "$path_prefix" ]]; then
    expect "$label: $name used no python" test ! -s "$TRIPWIRE/log"
    sed 's/^/      python: /' "$TRIPWIRE/log" | head
  fi
  ARCHIVE="$(find "$tree" -maxdepth 1 -name 'homelab-backup-configs-*.zip.age' | head -n 1)"
  if [[ -z "$ARCHIVE" ]]; then
    bad "$label: no encrypted archive was created"
    return 1
  fi
  ok "$label: created $(basename "$ARCHIVE") owned by $(stat -c %U "$ARCHIVE")"
  expect "$label: the archive is owned by the tree's owner, not root" test \
    "$(stat -c %U "$ARCHIVE")" = "$(stat -c %U "$tree")"
}

# config_ops_restore LABEL TREE ARCHIVE [KEY]: restore ARCHIVE with the
# installed "backupctl config import --yes" in TREE (python tripwire on),
# the private KEY (default $E2E/age-key) on stdin, and check the config came
# back.
config_ops_restore() {
  local label=$1 tree=$2 archive=$3 key=${4:-$E2E/age-key} rc before after
  before="$(sha256sum "$CFG" | cut -d' ' -f1)"
  printf '# e2e mutation\n' >>"$CFG"
  make_tripwire
  (cd "$tree" && PATH="$TRIPWIRE/bin:$PATH" \
    "$GO" config import --yes "$archive" <"$key") >"$LOGS/configops-restore-$label.log" 2>&1
  rc=$?
  tail -n 8 "$LOGS/configops-restore-$label.log" | sed 's/^/    | /'
  expect "$label: backupctl config import --yes succeeds (exit $rc)" test "$rc" -eq 0
  expect "$label: backupctl config import used no python" test ! -s "$TRIPWIRE/log"
  sed 's/^/      python: /' "$TRIPWIRE/log" | head
  after="$(sha256sum "$CFG" | cut -d' ' -f1)"
  expect "$label: config.yaml is back to the archived content" test "$before" = "$after"
  expect "$label: restored config files are root-owned 0600" bash -c "
    [[ \$(stat -c '%U %a' '$CFG') == 'root 600' && \$(stat -c '%U %a' /etc/homelab-backup/restic-password) == 'root 600' ]]"
  expect "lock released after the config command" lock_free
}

# config_ops_rotate LABEL ARCHIVE: re-encrypt ARCHIVE for a new key with
# "backupctl config export --rotate" through a pty: paste the old private
# key, end it with Ctrl-D, then paste the new public key.
config_ops_rotate() {
  local label=$1 archive=$2 rc before
  rm -f -- "$E2E/age-key2" "$E2E/age-key2.pub"
  ssh-keygen -q -t ed25519 -N '' -C e2e2 -f "$E2E/age-key2"
  before="$(sha256sum "$archive" | cut -d' ' -f1)"
  make_tripwire
  (cd "$(dirname "$archive")" && "${HELPER[@]}" pty-run --timeout 120 --input "$(cat "$E2E/age-key")
$(printf '\004')
$(cat "$E2E/age-key2.pub")" -- env PATH="$TRIPWIRE/bin:$PATH" "$GO" config export --rotate "$archive") \
    >"$LOGS/configops-rotate-$label.log" 2>&1
  rc=$?
  tail -n 6 "$LOGS/configops-rotate-$label.log" | sed 's/^/    | /'
  expect "$label: backupctl config export --rotate succeeds (exit $rc)" bash -c \
    "[[ $rc == 0 ]] && grep -q 'Re-encrypted with the new key: $archive' '$LOGS/configops-rotate-$label.log'"
  expect "$label: --rotate used no python" test ! -s "$TRIPWIRE/log"
  expect "$label: the archive was replaced" test "$before" != "$(sha256sum "$archive" | cut -d' ' -f1)"
  expect "$label: the rotated archive is still owned by $(stat -c %U "$(dirname "$archive")")" test \
    "$(stat -c %U "$archive")" = "$(stat -c %U "$(dirname "$archive")")"
  expect "$label: the old key no longer decrypts it" bash -c \
    "! age --decrypt -i '$E2E/age-key' -o /dev/null '$archive' 2>/dev/null"
  expect "$label: the new key decrypts it" age --decrypt -i "$E2E/age-key2" -o /dev/null "$archive"
  # A wrong key leaves the archive alone.
  before="$(sha256sum "$archive" | cut -d' ' -f1)"
  (cd "$(dirname "$archive")" && "${HELPER[@]}" pty-run --timeout 120 --input "$(cat "$E2E/age-key")
$(printf '\004')" -- "$GO" config export --rotate "$archive") >"$LOGS/configops-rotate-wrong-$label.log" 2>&1
  rc=$?
  expect "$label: --rotate with the wrong key fails and keeps the archive (exit $rc)" bash -c \
    "[[ $rc != 0 ]] && grep -q 'decryption failed; the old archive was not changed' '$LOGS/configops-rotate-wrong-$label.log' &&
     [[ \$(sha256sum '$archive' | cut -d' ' -f1) == $before ]]"
}

phase_configops() {
  section check11 "backupctl config export / restore with the installed backupctl"
  config_ops_backup installed "$SOURCE_TREE" || return
  config_ops_restore installed "$SOURCE_TREE" "$ARCHIVE"
  config_ops_rotate installed "$ARCHIVE"
  config_ops_restore rotated "$SOURCE_TREE" "$ARCHIVE" "$E2E/age-key2"
  rm -f -- "$ARCHIVE"
  # The archive member whitelist rejects a tampered archive before /etc.
  local work=$E2E/tamper rc
  rm -rf -- "$work"
  mkdir -p "$work/configs"
  printf 'x\n' >"$work/configs/extra"
  (cd "$work" && zip -q bad.zip configs/extra 2>/dev/null) ||
    python3 -c 'import zipfile,sys; zipfile.ZipFile(sys.argv[1],"w").writestr("configs/extra","x")' "$work/bad.zip"
  age --encrypt -R "$E2E/age-key.pub" -o "$work/bad.zip.age" "$work/bad.zip"
  local before
  before="$(sha256sum "$CFG" | cut -d' ' -f1)"
  (cd "$SOURCE_TREE" && "$GO" config import --yes "$work/bad.zip.age" <"$E2E/age-key") >"$LOGS/configops-tamper.log" 2>&1
  rc=$?
  expect "backupctl config import rejects an archive with unexpected members (exit $rc)" bash -c \
    "[[ $rc != 0 ]] && grep -q 'unexpected or missing files' '$LOGS/configops-tamper.log'"
  expect "the rejected archive left config.yaml unchanged" test "$before" = "$(sha256sum "$CFG" | cut -d' ' -f1)"
  expect "the rejected archive left no plaintext workspace in /run" bash -c \
    "! compgen -G '/run/homelab-backup-restore.*' >/dev/null"
  # A non-tmpfs runtime is never used for plaintext: not testable without
  # remounting /run; covered by internal/configops.
  run go validate-after-configops validate
  expect_rc 0 "validate after the config import"
}

# ------------------------------------------------------------ launcher

release_tag() {
  # The helper image tag recorded in a release (JSON or legacy bare tag).
  local raw
  raw="$(<"$1/volume-helper-image")"
  if [[ "$raw" =~ \"tag\":\ ?\"([^\"]+)\" ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  else
    printf '%s\n' "$raw"
  fi
}

# start_lease_holder IMPL: start "IMPL backup slowsvc" with a delay so it
# runs (holding the global lock and its release lease) for a while; sets
# HOLDER_PID once the lock is taken.
start_lease_holder() {
  local bin
  bin="$(impl_bin "$1")"
  printf '%s\n' "${2:-30}" >"$STACKS/slowsvc/delay"
  "$bin" backup slowsvc >"$LOGS/lease-holder-$1.out" 2>&1 </dev/null &
  HOLDER_PID=$!
  for _ in $(seq 1 100); do
    lock_free || break
    sleep 0.2
  done
}
stop_lease_holder() {
  wait "$HOLDER_PID"
  HOLDER_RC=$?
  printf '0\n' >"$STACKS/slowsvc/delay"
}

phase_launcher() {
  section launcher "the installed binary pins its release"
  local release tag rc base
  release="$(readlink -f -- "$LIB_ROOT/current")"
  tag="$(release_tag "$release")"
  if docker image inspect homelab/volume-rsync:1 >/dev/null 2>&1; then
    docker image rm homelab/volume-rsync:1 >/dev/null
    note "removed the homelab/volume-rsync:1 tag left by vm-guest-test.sh"
  fi
  start_lease_holder go 20
  expect "a running backupctl holds a shared lease on its release" bash -c \
    "! flock -n -x '$release/.lease' true"
  expect "a second backupctl still runs meanwhile (shared lease)" "$GO" --version
  # Go's os.Setenv does not rewrite /proc/PID/environ, so the exported
  # release variables are checked through their effect below: an inherited
  # bogus tag, Dockerfile and root are overwritten, and the pruned helper is
  # rebuilt under the release's own tag from its bundled Dockerfile.
  stop_lease_holder
  expect "the lease holder's backup succeeded (exit $HOLDER_RC)" test "$HOLDER_RC" -eq 0
  expect "the lease is free once it exits" flock -n -x "$release/.lease" true

  docker image rm "$tag" >/dev/null 2>&1
  expect "the release helper image $tag was pruned" bash -c "! docker image inspect '$tag' >/dev/null 2>&1"
  HOMELAB_BACKUP_RELEASE_ROOT=/nonexistent \
  HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE=homelab/volume-rsync:release.bogus \
  HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_DOCKERFILE=/nonexistent/Dockerfile \
    run go backup-pruned-helper backup stopsvc
  expect_rc 0 "backup stopsvc with a pruned helper image (inherited release variables are overwritten)"
  expect "the inherited bogus helper tag was not used" bash -c "! grep -q 'release.bogus' '$ERR' '$OUT'"
  expect "backupctl announced the rebuild from the bundled Dockerfile" grep -q "WARNING: Docker helper image $tag is missing; rebuilding it" "$ERR"
  expect "the helper image $tag exists again" docker image inspect "$tag"
  expect "stopsvc container is running after the backup" wait_running e2e-stop-app

  STEP=$((STEP + 1))
  base=$LOGS/$(printf '%03d' "$STEP")-web-ui
  web_smoke "$base"
  STEP=$((STEP + 1))
  base=$LOGS/$(printf '%03d' "$STEP")-inventory-tester
  (cd /home/tester && sudo -u tester "$GO" inventory /home/tester/homelab-backup/systemd) >"$base.out" 2>"$base.err" </dev/null
  rc=$?
  expect "backupctl inventory runs as tester without root or config (exit $rc)" bash -c \
    "[[ $rc == 0 ]] && grep -q 'homelab-backup.service' '$base.out'"
  expect "lock released" lock_free
}

# ------------------------------------------------------------ uninstall

phase_uninstall() {
  section uninstall "backupctl uninstall with and without a running backupctl"
  local release tag rc unit
  release="$(readlink -f -- "$LIB_ROOT/current")"
  tag="$(release_tag "$release")"
  start_lease_holder go 25
  make_tripwire
  (cd /home/tester && PATH="$TRIPWIRE/bin:$PATH" "$GO" uninstall) >"$LOGS/uninstall-busy.log" 2>&1
  rc=$?
  sed 's/^/    | /' "$LOGS/uninstall-busy.log" | tail -n 4
  expect "backupctl uninstall refuses while a backupctl uses the release (exit $rc)" bash -c \
    "[[ $rc != 0 ]] && grep -q 'an active process still uses release' '$LOGS/uninstall-busy.log'"
  expect "the refused uninstall left the launcher, releases and units in place" bash -c \
    "[[ -L /usr/local/sbin/backupctl && -d '$release' && -f /etc/systemd/system/homelab-backup.service ]]"
  expect "the running backupctl was not disturbed" kill -0 "$HOLDER_PID"
  stop_lease_holder
  expect "the lease holder's backup succeeded (exit $HOLDER_RC)" test "$HOLDER_RC" -eq 0

  make_tripwire
  (cd /home/tester && PATH="$TRIPWIRE/bin:$PATH" "$GO" uninstall) >"$LOGS/uninstall.log" 2>&1
  rc=$?
  sed 's/^/    | /' "$LOGS/uninstall.log" | tail -n 4
  expect "backupctl uninstall succeeds once the release is free (exit $rc)" test "$rc" -eq 0
  expect "backupctl uninstall used no python" test ! -s "$TRIPWIRE/log"
  expect "launcher removed" test ! -e /usr/local/sbin/backupctl -a ! -L /usr/local/sbin/backupctl
  expect "$LIB_ROOT removed" test ! -e "$LIB_ROOT"
  for unit in homelab-backup.service homelab-backup.timer homelab-backup-notify@.service homelab-backup-web.service; do
    expect "$unit removed" test ! -e "/etc/systemd/system/$unit"
  done
  expect "the release helper image $tag was removed" bash -c "! docker image inspect '$tag' >/dev/null 2>&1"
  expect "configuration, state and the repository are preserved" bash -c \
    "[[ -f '$CFG' && -f /etc/homelab-backup/restic-password && -d '$STATE' && -d '$REPO_DIR' ]]"

  install_release "install after uninstall" || die 'reinstall failed'
  verify_installed_layout
  run go status-after-reinstall status
  expect "status works after uninstall and reinstall (exit $RC)" test "$RC" -eq 0 -o "$RC" -eq 2

  # --purge also removes the local configuration, state and cache, but never
  # /srv or the repository.
  tag="$(release_tag "$(readlink -f -- "$LIB_ROOT/current")")"
  make_tripwire
  (cd /home/tester && PATH="$TRIPWIRE/bin:$PATH" "$GO" uninstall --purge) >"$LOGS/uninstall-purge.log" 2>&1
  rc=$?
  sed 's/^/    | /' "$LOGS/uninstall-purge.log" | tail -n 4
  expect "backupctl uninstall --purge succeeds (exit $rc)" test "$rc" -eq 0
  expect "backupctl uninstall --purge used no python" test ! -s "$TRIPWIRE/log"
  expect "--purge removed the launcher, $LIB_ROOT and the units" bash -c \
    "[[ ! -e /usr/local/sbin/backupctl && ! -L /usr/local/sbin/backupctl && ! -e '$LIB_ROOT' && ! -e /etc/systemd/system/homelab-backup.service ]]"
  expect "--purge removed /etc/homelab-backup, /var/lib/homelab-backup and /var/cache/homelab-backup" bash -c \
    "[[ ! -e /etc/homelab-backup && ! -e /var/lib/homelab-backup && ! -e /var/cache/homelab-backup ]]"
  expect "--purge removed the release helper image $tag" bash -c "! docker image inspect '$tag' >/dev/null 2>&1"
  expect "--purge kept /srv/stacks, /srv/data and the repository" bash -c \
    "[[ -d '$STACKS' && -d '$DATA' && -d '$REPO_DIR' ]]"
}

# -------------------------------------------------------------- upgrade

prepare_host() {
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
}

TIMERS=(homelab-backup.timer homelab-backup-maintenance.timer homelab-backup-check.timer homelab-backup-status.timer)

phase_upgrade() {
  section upgrade "install this release over a Python release"
  [[ -f "$OLD_TREE" ]] || die "HOMELAB_E2E_OLD_TREE must name a tarball of the old (Python) tree"
  [[ ! -e "$LIB_ROOT/current" ]] || die 'upgrade needs a VM without an installation (use e2e-clean upgrade)'
  local old=/home/tester/e2e-old rc py_release py_tag snap_files snap_stop go1 go2 timer before
  prepare_host
  remove_fixture
  rm -rf -- "$old"
  install -d -o tester -g tester -m 0755 "$old"
  sudo -u tester tar -xzf "$OLD_TREE" -C "$old" || die "cannot extract $OLD_TREE"
  # The old install.sh upgrades python3.12 with apt; dpkg cannot replace the
  # interpreter under the sentinel's bind mount. It comes back at the mark.
  python_sentinel_off
  if grep -q 'rsync~3\.4' "$old/Dockerfile.volume-rsync"; then
    sed -i 's/rsync~3\.4/rsync~3.5/' "$old/Dockerfile.volume-rsync"
    note "applied the one-line helper fix rsync~3.4 -> rsync~3.5 to the old tree"
  fi
  (cd "$old" && ./install.sh) >"$LOGS/install-old.log" 2>&1
  rc=$?
  tail -n 3 "$LOGS/install-old.log" | sed 's/^/    | /'
  expect "the old tree's install.sh installs the Python release (exit $rc)" test "$rc" -eq 0
  ((rc == 0)) || return
  expect "/usr/local/sbin/backupctl is the Python launcher" bash -c \
    "head -n 1 /usr/local/sbin/backupctl | grep -q python3"
  py_release="$(readlink -f -- "$LIB_ROOT/current")"
  py_tag="$(release_tag "$py_release")"
  note "Python release $py_release, helper image $py_tag, $("$GO" --version)"

  build_fixture
  run py-installed init-old init
  expect_rc 0 "the Python release initialises the repository"
  run py-installed backup-old backup files-svc stopsvc
  expect_rc 0 "the Python release backs up files-svc and stopsvc"
  snap_files="$(latest_snapshot files-svc)"
  snap_stop="$(latest_snapshot stopsvc)"
  expect "Python snapshots exist ($snap_files, $snap_stop)" test -n "$snap_files" -a -n "$snap_stop"
  describe_sources pyold
  cp -a -- "$STATE" "$E2E/state-before"
  for timer in "${TIMERS[@]}"; do
    systemctl enable --now "$timer" >/dev/null 2>&1
  done
  expect "timers are enabled before the upgrade" bash -c \
    "systemctl is-enabled --quiet ${TIMERS[*]}"
  TRIPWIRE_ON=0 config_ops_backup python-scripts "$old" ./backup-configs.sh || return
  local py_archive=$E2E/python-configs.zip.age
  mv -- "$ARCHIVE" "$py_archive"

  # A Python backupctl keeps running across the upgrade.
  start_lease_holder py-installed 40
  expect "a Python backupctl runs and holds its release lease" bash -c \
    "kill -0 $HOLDER_PID && ! flock -n -x '$py_release/.lease' true"

  # From here on only the Go release and its scripts run (the Python holder
  # above started its interpreter before this mark).
  local sentinel_mark
  python_sentinel_on
  sentinel_mark="$(python_sentinel_mark)"
  prepare_source_tree
  install_release "install over the Python release"
  rc=$?
  expect "install.sh over the Python release succeeds (exit $rc)" test "$rc" -eq 0
  ((rc == 0)) || return
  verify_installed_layout "$py_release"
  go1="$(readlink -f -- "$LIB_ROOT/current")"
  expect "previous points to the Python release" test "$(readlink -f -- "$LIB_ROOT/previous")" = "$py_release"
  expect "the Python release is retained while its backupctl runs" test -d "$py_release/venv"
  expect "the running Python backupctl survived the upgrade" kill -0 "$HOLDER_PID"
  stop_lease_holder
  expect "the Python backup that ran across the upgrade succeeded (exit $HOLDER_RC)" test "$HOLDER_RC" -eq 0
  for timer in "${TIMERS[@]}"; do
    expect "$timer is still enabled and active after the upgrade" bash -c \
      "systemctl is-enabled --quiet $timer && systemctl is-active --quiet $timer"
  done
  expect "state files from before the upgrade are intact" bash -c \
    "for f in '$E2E/state-before'/*.json; do cmp -s \"\$f\" '$STATE'/\$(basename \"\$f\") || [[ \$(basename \"\$f\") == slowsvc.json ]] || exit 1; done"

  run go status-after-upgrade status
  expect "Go status after the upgrade exits 0 or 2 (exit $RC)" test "$RC" -eq 0 -o "$RC" -eq 2
  expect "status reports files-svc as successful" grep -q '"files-svc"' "$OUT"
  run go snapshots-after-upgrade snapshots files-svc
  expect_rc 0 "Go lists snapshots after the upgrade"
  expect "Go sees the Python snapshot ${snap_files:0:8}" grep -q "${snap_files:0:8}" "$OUT"
  run go backup-after-upgrade backup files-svc stopsvc
  expect_rc 0 "Go backs up after the upgrade"
  mutate_stopsvc
  run go restore-after-upgrade restore stopsvc --snapshot "$snap_stop" --apply --start --yes --keep-manifest
  expect_rc 0 "Go restores the Python stopsvc snapshot after the upgrade"
  verify_live_against pyold stopsvc
  expect "stopsvc container runs after the restore" wait_running e2e-stop-app
  config_ops_restore python-archive "$SOURCE_TREE" "$py_archive"

  # A second install prunes the Python release (no longer current or previous).
  install_release "second install (prunes the Python release)"
  rc=$?
  expect "the second install.sh succeeds (exit $rc)" test "$rc" -eq 0
  go2="$(readlink -f -- "$LIB_ROOT/current")"
  expect "previous is the first Go release" test "$(readlink -f -- "$LIB_ROOT/previous")" = "$go1"
  expect "the Python release (and its venv) was removed" test ! -e "$py_release"
  expect "the Python release's helper image $py_tag was removed" bash -c \
    "! docker image inspect '$py_tag' >/dev/null 2>&1"
  verify_no_python_installed
  expect "only the current and previous releases remain" test \
    "$(find "$LIB_ROOT/releases" -mindepth 1 -maxdepth 1 | sort | tr '\n' ' ')" = \
    "$(printf '%s\n' "$go1" "$go2" | sort | tr '\n' ' ')"
  run go backup-after-second-install backup files-svc
  expect_rc 0 "backup after the second install"
  for timer in "${TIMERS[@]}"; do
    systemctl disable --now "$timer" >/dev/null 2>&1
  done
  python_sentinel_check "upgrade from the Python release and everything after it" "$sentinel_mark"
}

# ----------------------------------------------------- upgrade from Go 1.1.0

# A local stand-in for GitHub: github.com resolves to 127.0.0.1 (/etc/hosts)
# and openssl s_server serves the release assets over HTTPS with a
# certificate of a throwaway CA. Only the processes given
# SSL_CERT_FILE=$STANDIN/bundle.pem (the system bundle plus that CA, so
# their children keep the system trust) trust it.
STANDIN=/var/tmp/e2e-github
STANDIN_HOSTS='127.0.0.1 github.com # homelab-backup e2e stand-in'
github_standin_off() {
  if [[ -f "$STANDIN/server.pid" ]]; then
    kill "$(<"$STANDIN/server.pid")" 2>/dev/null
    rm -f -- "$STANDIN/server.pid"
  fi
  sed -i "\|^$STANDIN_HOSTS\$|d" /etc/hosts
}
# github_standin_on ARCHIVE: serve ARCHIVE as the latest release, with the
# single-record SHA256SUMS that scripts/build-release-archive.sh writes.
github_standin_on() {
  local archive=$1 name download
  github_standin_off
  rm -rf -- "$STANDIN"
  download=$STANDIN/www/flier268/homelab-backup/releases/latest/download
  install -d -m 0755 "$download"
  name="$(tar -tzf "$archive" | head -n 1 | cut -d/ -f1).tar.gz"
  cp -- "$archive" "$download/$name"
  (cd "$download" && sha256sum "$name" >SHA256SUMS)
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj '/CN=e2e stand-in CA' \
    -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign' \
    -keyout "$STANDIN/ca.key" -out "$STANDIN/ca.pem" >/dev/null 2>&1 || die 'cannot create the stand-in CA'
  openssl req -newkey rsa:2048 -nodes -subj '/CN=github.com' \
    -keyout "$STANDIN/server.key" -out "$STANDIN/server.csr" >/dev/null 2>&1 || die 'cannot create the stand-in key'
  printf 'subjectAltName=DNS:github.com\nextendedKeyUsage=serverAuth\n' >"$STANDIN/server.ext"
  openssl x509 -req -in "$STANDIN/server.csr" -CA "$STANDIN/ca.pem" -CAkey "$STANDIN/ca.key" \
    -CAcreateserial -days 2 -extfile "$STANDIN/server.ext" -out "$STANDIN/server.pem" >/dev/null 2>&1 ||
    die 'cannot sign the stand-in certificate'
  cat /etc/ssl/certs/ca-certificates.crt "$STANDIN/ca.pem" >"$STANDIN/bundle.pem"
  printf '%s\n' "$STANDIN_HOSTS" >>/etc/hosts
  (cd "$STANDIN/www" && exec openssl s_server -quiet -WWW -accept 443 \
    -cert "$STANDIN/server.pem" -key "$STANDIN/server.key") >"$LOGS/github-standin.log" 2>&1 </dev/null &
  printf '%s\n' "$!" >"$STANDIN/server.pid"
  for _ in $(seq 1 50); do
    curl -fsS --cacert "$STANDIN/ca.pem" -o /dev/null \
      "https://github.com/flier268/homelab-backup/releases/latest/download/SHA256SUMS" 2>/dev/null && break
    sleep 0.2
  done
  expect "the GitHub stand-in serves $name and its SHA256SUMS" curl -fsS --cacert "$STANDIN/ca.pem" \
    -o "$STANDIN/check" "https://github.com/flier268/homelab-backup/releases/latest/download/SHA256SUMS"
}

# backupctl_upgrade LABEL: run the installed "backupctl upgrade" against the
# stand-in; sets RC and OUT.
backupctl_upgrade() {
  OUT=$LOGS/upgrade-$1.log
  make_tripwire
  SSL_CERT_FILE="$STANDIN/bundle.pem" PATH="$TRIPWIRE/bin:$PATH" "$GO" upgrade >"$OUT" 2>&1 </dev/null
  RC=$?
  sed 's/^/    | /' "$OUT" | tail -n 4
  expect "$1: backupctl upgrade used no python" test ! -s "$TRIPWIRE/log"
}

version_in() { sed -n 's/^const Version = "\([0-9.]*\)"$/\1/p' "$1/internal/version/version.go"; }

phase_upgradego() {
  section upgradego "backupctl upgrade from the published Go release"
  [[ -f "$OLD_TREE" ]] || die "HOMELAB_E2E_OLD_TREE must name the published Go release archive (homelab-backup-1.1.0.tar.gz)"
  [[ -n "$RELEASE_ARCHIVE" ]] || die "HOMELAB_E2E_RELEASE_ARCHIVE must name the newer release archive to upgrade to"
  [[ ! -e "$LIB_ROOT/current" ]] || die 'upgradego needs a VM without an installation (use e2e-clean upgradego)'
  local old=/home/tester/e2e-old rc old_release old_tag old_version new_version new_release timer snap_files snap_stop before
  prepare_host
  remove_fixture
  rm -rf -- "$old"
  install -d -o tester -g tester -m 0755 "$old"
  sudo -u tester tar -xzf "$OLD_TREE" -C "$old" --strip-components=1 || die "cannot extract $OLD_TREE"
  old_version="$(version_in "$old")"
  prepare_source_tree
  new_version="$(version_in "$SOURCE_TREE")"
  note "upgrading $old_version -> $new_version"

  (cd "$old" && with_tripwire "the $old_version install.sh" ./install.sh) >"$LOGS/install-old-go.log" 2>&1
  rc=$?
  tail -n 3 "$LOGS/install-old-go.log" | sed 's/^/    | /'
  expect "the published $old_version archive's install.sh installs it (exit $rc)" test "$rc" -eq 0
  ((rc == 0)) || return
  expect "the installed backupctl is $old_version" test "$("$GO" --version)" = "backupctl $old_version"
  old_release="$(readlink -f -- "$LIB_ROOT/current")"
  old_tag="$(release_tag "$old_release")"

  build_fixture
  run go init-old repo init
  expect_rc 0 "$old_version initialises the repository"
  run go backup-old backup files-svc stopsvc
  expect_rc 0 "$old_version backs up files-svc and stopsvc"
  snap_files="$(latest_snapshot files-svc)"
  snap_stop="$(latest_snapshot stopsvc)"
  expect "$old_version snapshots exist ($snap_files, $snap_stop)" test -n "$snap_files" -a -n "$snap_stop"
  describe_sources goold
  rm -rf -- "$E2E/state-before"
  cp -a -- "$STATE" "$E2E/state-before"
  for timer in "${TIMERS[@]}"; do
    systemctl enable --now "$timer" >/dev/null 2>&1
  done
  expect "timers are enabled before the upgrade" bash -c "systemctl is-enabled --quiet ${TIMERS[*]}"
  config_ops_backup old-scripts "$old" ./backup-configs.sh || return
  local old_archive=$E2E/old-configs.zip.age
  mv -- "$ARCHIVE" "$old_archive"

  github_standin_on "$RELEASE_ARCHIVE"
  # An old backupctl keeps running (and holding its lease) across the
  # upgrade, which itself runs as an old backupctl holding the same lease.
  start_lease_holder go 40
  expect "a $old_version backupctl runs and holds its release lease" bash -c \
    "kill -0 $HOLDER_PID && ! flock -n -x '$old_release/.lease' true"
  backupctl_upgrade "$old_version"
  expect "$old_version's backupctl upgrade installs $new_version (exit $RC)" bash -c \
    "[[ $RC == 0 ]] && grep -qF 'Upgraded homelab-backup $old_version -> $new_version.' '$OUT'"
  ((RC == 0)) || { github_standin_off; return; }
  verify_installed_layout
  new_release="$(readlink -f -- "$LIB_ROOT/current")"
  expect "previous points to the $old_version release" test "$(readlink -f -- "$LIB_ROOT/previous")" = "$old_release"
  expect "the running $old_version backupctl survived the upgrade" kill -0 "$HOLDER_PID"
  stop_lease_holder
  expect "the $old_version backup that ran across the upgrade succeeded (exit $HOLDER_RC)" test "$HOLDER_RC" -eq 0
  for timer in "${TIMERS[@]}"; do
    expect "$timer is still enabled and active after the upgrade" bash -c \
      "systemctl is-enabled --quiet $timer && systemctl is-active --quiet $timer"
  done
  expect "state files from before the upgrade are intact" bash -c \
    "for f in '$E2E/state-before'/*.json; do cmp -s \"\$f\" '$STATE'/\$(basename \"\$f\") || [[ \$(basename \"\$f\") == slowsvc.json ]] || exit 1; done"

  run go status-after-upgrade status
  expect "status after the upgrade exits 0 or 2 (exit $RC)" test "$RC" -eq 0 -o "$RC" -eq 2
  expect "status reports files-svc" grep -q '"files-svc"' "$OUT"
  run go snapshots-after-upgrade snapshots files-svc
  expect_rc 0 "$new_version lists snapshots after the upgrade"
  expect "$new_version sees the $old_version snapshot ${snap_files:0:8}" grep -q "${snap_files:0:8}" "$OUT"
  run go backup-after-upgrade backup files-svc stopsvc
  expect_rc 0 "$new_version backs up after the upgrade"
  mutate_stopsvc
  run go restore-after-upgrade restore stopsvc --snapshot "$snap_stop" --apply --start --yes --keep-manifest
  expect_rc 0 "$new_version restores the $old_version stopsvc snapshot"
  verify_live_against goold stopsvc
  expect "stopsvc container runs after the restore" wait_running e2e-stop-app

  # The config archive of the old scripts restores with the new command;
  # the old scripts no longer work against the new binary (NOTES.md).
  config_ops_restore old-archive "$SOURCE_TREE" "$old_archive"
  before="$(sha256sum "$CFG" | cut -d' ' -f1)"
  (cd "$old" && ./restore-configs.sh --yes "$old_archive" <"$E2E/age-key") >"$LOGS/configops-old-script.log" 2>&1
  rc=$?
  expect "the $old_version restore-configs.sh fails against $new_version and changes nothing (exit $rc)" bash -c \
    "[[ $rc != 0 && \$(sha256sum '$CFG' | cut -d' ' -f1) == $before ]]"
  config_ops_backup new-command "$SOURCE_TREE"
  rm -f -- "$ARCHIVE"

  backupctl_upgrade "$new_version"
  expect "$new_version's backupctl upgrade finds nothing newer (exit $RC)" bash -c \
    "[[ $RC == 0 ]] && grep -qF 'Already up to date: installed $new_version, latest stable $new_version.' '$OUT'"
  github_standin_off
  expect "the stand-in is gone from /etc/hosts" bash -c "! grep -q 'homelab-backup e2e stand-in' /etc/hosts"

  # Installing again through the archive's install.sh prunes the old release.
  install_release "install.sh of the $new_version archive (prunes $old_version)"
  rc=$?
  expect "the second install succeeds (exit $rc)" test "$rc" -eq 0
  expect "previous is the first $new_version release" test "$(readlink -f -- "$LIB_ROOT/previous")" = "$new_release"
  expect "the $old_version release was removed" test ! -e "$old_release"
  expect "the $old_version release's helper image $old_tag was removed" bash -c \
    "! docker image inspect '$old_tag' >/dev/null 2>&1"
  run go backup-after-second-install backup files-svc
  expect_rc 0 "backup after the second install"
  for timer in "${TIMERS[@]}"; do
    systemctl disable --now "$timer" >/dev/null 2>&1
  done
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
  # Whole tree: some tests read parity/, docs/ and other repo files.
  rm -rf -- "$root_tree" "$user_tree"
  mkdir -p "$root_tree" "$user_tree"
  local tree
  for tree in "$root_tree" "$user_tree"; do
    tar -C "$ROOT_DIR" --exclude=./dist --exclude=./web/node_modules --exclude=./web/dist \
      -cf - . | tar -C "$tree" -xf -
  done
  chmod 0700 "$root_tree"
  chown -R tester:tester "$user_tree"
  # The tests put control directories under t.TempDir(). As root every
  # ancestor must be root-owned and not group/world writable, so /tmp (1777)
  # is refused; give root a TMPDIR under /root. t.TempDir() subdirectories
  # follow the umask, so use 022 as scripts/go-test.sh's container does
  # (Ubuntu users default to 002, which makes them group-writable).
  # The opt-in integration tests (internal/btrfs, internal/security,
  # internal/storage) run as root on the dedicated Btrfs disk with the helper
  # image of the installed release, or one built from this tree. The shell
  # tests (internal/shelltest) build backupctl with the go on PATH.
  local helper_image
  prepare_host
  if [[ -e "$LIB_ROOT/current" ]]; then
    helper_image="$(release_tag "$(readlink -f -- "$LIB_ROOT/current")")"
  else
    helper_image=homelab/volume-rsync:e2e-gounit
    docker build -q -t "$helper_image" -f "$ROOT_DIR/Dockerfile.volume-rsync" "$ROOT_DIR" >/dev/null ||
      { bad "could not build the helper image for the integration tests"; return; }
  fi
  local root_tmp user_tmp
  root_tmp="$(mktemp -d /root/e2e-gotmp.XXXXXX)"
  (cd "$root_tree" && umask 022 && GOTOOLCHAIN=local GOFLAGS=-trimpath HOME=/root TMPDIR="$root_tmp" \
    PATH="$goroot/go/bin:$PATH" \
    HOMELAB_BACKUP_INTEGRATION=1 HOMELAB_BACKUP_BTRFS_ROOT="$BTRFS_ROOT" \
    HOMELAB_BACKUP_VOLUME_HELPER_IMAGE="$helper_image" \
    "$goroot/go/bin/go" test -count=1 -v ./... >"$E2E/gounit-root.log" 2>&1)
  rc=$?
  grep -E '^(ok|FAIL|---)' "$E2E/gounit-root.log" | grep -vE '^--- (PASS|SKIP)' | tail -n 60
  expect "go test ./... as root passes (exit $rc; log $E2E/gounit-root.log)" test "$rc" -eq 0
  user_tmp="$(sudo -u tester mktemp -d)"
  # The log is written by root on purpose.
  # shellcheck disable=SC2024
  (cd "$user_tree" && sudo -u tester bash -c 'umask 022 && exec "$@"' _ \
    env GOTOOLCHAIN=local GOFLAGS=-trimpath HOME=/home/tester TMPDIR="$user_tmp" \
    PATH="$goroot/go/bin:$PATH" \
    "$goroot/go/bin/go" test -count=1 -v ./... >"$E2E/gounit-tester.log" 2>&1)
  rc=$?
  rm -rf -- "$root_tmp" "$user_tmp"
  grep -E '^(FAIL|---)' "$E2E/gounit-tester.log" | grep -vE '^--- (PASS|SKIP)' | tail -n 30
  expect "go test ./... as tester passes (exit $rc; log $E2E/gounit-tester.log)" test "$rc" -eq 0
  local name
  for name in TestIntegrationPlainDirectoryIsNotASnapshotSource \
    TestIntegrationReadonlySnapshotExcludesLaterWritesAndCleansState \
    TestIntegrationNestedSubvolumeIsRejected \
    TestIntegrationVolumeEstimateUsesApparentSizeForSparseFiles \
    TestIntegrationLocalBindAndNamedVolumeRoundTrip \
    TestArchivePublicationIsTraversableByOutputUser \
    TestKeyRotationCannotFollowASwappedAncestorSymlink \
    TestKeyRotationRejectsWrongKeyAndPreservesArchive; do
    expect "$name ran and passed as root" grep -q -- "^--- PASS: $name " "$E2E/gounit-root.log"
  done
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
       END { for (k in keys) printf "  %-12s pass=%d fail=%d note=%d\n", k,
             count[k, "PASS"], count[k, "FAIL"], count[k, "NOTE"] }' \
    "$E2E/results.txt" | sort
  grep -E '^FAIL' "$E2E/results.txt" | sed 's/^/  /'
}

ALL_PHASES=(setup readonly backup crossrestore rebuild lock sched maint interrupt systemd configops launcher uninstall)
phases=("$@")
((${#phases[@]})) || phases=("${ALL_PHASES[@]}")
[[ " ${phases[*]} " == *" setup "* || " ${phases[*]} " == *" upgrade "* || " ${phases[*]} " == *" upgradego "* ]] &&
  rm -f -- "$E2E/results.txt"
note "py=$PY, go=$GO"
for phase in "${phases[@]}"; do
  declare -F "phase_$phase" >/dev/null || die "unknown phase: $phase"
done
python_sentinel_on
for phase in "${phases[@]}"; do
  mark="$(python_sentinel_mark)"
  "phase_$phase"
  # upgrade checks its own window (the old Python release runs before it).
  if [[ "$phase" != upgrade ]]; then
    CHECK=$phase python_sentinel_check "phase $phase" "$mark"
  fi
done
summary
((RUN_FAILS == 0))
