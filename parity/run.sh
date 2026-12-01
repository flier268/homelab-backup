#!/usr/bin/env bash
# Host-side entry point for the parity harness. Everything runs inside one
# throwaway container image (parity/Dockerfile) as root, so the sandbox lives
# at the real paths backupctl insists on (/etc/homelab-backup, /var/lib/...).
#
#   parity/run.sh record [NAME...]            record CLI goldens from Python
#   parity/run.sh verify [NAME...]            verify Python against goldens
#   parity/run.sh verify --binary PATH [NAME...]
#                                             verify a backupctl binary (linux,
#                                             matching the docker server arch)
#   parity/run.sh fixtures                    regenerate golden fixtures
#   parity/run.sh check-fixtures              regenerate and diff fixtures
#   parity/run.sh list                        list scenarios
#   parity/run.sh shell                       interactive container shell
#
# The tree goes in over a tar pipe (bind mounts were unreliable on the dev
# machine); results come back as a tar on stdout. Actual outputs of the last
# verify land in parity/out/ (git-ignored).
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
IMAGE=${PARITY_IMAGE:-homelab-backup-parity}
mode=${1:-}
[ -n "$mode" ] || { sed -n '2,17p' "$0"; exit 2; }
shift

binary=
names=()
while [ $# -gt 0 ]; do
    case "$1" in
        --binary) binary=$2; shift 2 ;;
        *) names+=("$1"); shift ;;
    esac
done

export COPYFILE_DISABLE=1
stage=$(mktemp -d)
mkdir "$stage/context"
cp "$ROOT/parity/Dockerfile" "$ROOT/requirements.txt" "$stage/context/"
docker build -q -t "$IMAGE" "$stage/context" >/dev/null 2>&1 || \
    docker build -t "$IMAGE" "$stage/context" >&2

btrfs_volume="parity-btrfs-$$"
cleanup() {
    rm -rf "$stage"
    docker volume rm -f "$btrfs_volume" >/dev/null 2>&1 || true
}
trap cleanup EXIT

impl=python
if [ -n "$binary" ]; then
    mkdir -p "$stage/parity-bin"
    cp "$binary" "$stage/parity-bin/backupctl"
    chmod 0755 "$stage/parity-bin/backupctl"
    impl=/w/parity-bin/backupctl
fi

case "$mode" in
    record) inner=(scenarios record) ;;
    verify) inner=(scenarios verify --impl "$impl") ;;
    list) inner=(scenarios list) ;;
    fixtures | check-fixtures) inner=(fixtures) ;;
    shell) inner=(shell) ;;
    *) echo "unknown mode: $mode" >&2; exit 2 ;;
esac
inner+=("${names[@]+"${names[@]}"}")

tty=()
[ "$mode" = shell ] && tty=(-t)

input() {
    (cd "$ROOT" && tar -c --exclude .git --exclude node_modules --exclude .venv \
        --exclude parity/out --exclude '__pycache__' .)
    if [ -n "$binary" ]; then
        tar -c -C "$stage" parity-bin
    fi
}

script='
set -u
mkdir /w && tar -x -i -C /w --no-same-owner 2>/dev/null
sh /w/parity/harness/entry.sh "$@" >&2
rc=$?
cd /w && tar -c parity/golden parity/fixtures parity/out 2>/dev/null
exit $rc
'
if [ "$mode" = shell ]; then
    script='mkdir /w && tar -x -i -C /w --no-same-owner 2>/dev/null; exec sh /w/parity/harness/entry.sh shell'
fi

set +e
if [ "$mode" = shell ]; then
    docker run --rm -i -e PARITY_CONTAINER=1 \
        --mount "type=volume,src=$btrfs_volume,dst=/srv/parity-btrfs" \
        "$IMAGE" sh -c "$script" sh "${inner[@]}"
    exit $?
fi
input | docker run --rm -i -e PARITY_CONTAINER=1 \
    --mount "type=volume,src=$btrfs_volume,dst=/srv/parity-btrfs" \
    "$IMAGE" sh -c "$script" sh "${inner[@]}" > "$stage/result.tar"
rc=$?
set -e

mkdir -p "$stage/result"
tar -x -C "$stage/result" -f "$stage/result.tar" 2>/dev/null || true
rm -rf "$ROOT/parity/out"
[ -d "$stage/result/parity/out" ] && cp -R "$stage/result/parity/out" "$ROOT/parity/out"
case "$mode" in
    record)
        if [ $rc -eq 0 ]; then
            rm -rf "$ROOT/parity/golden"
            cp -R "$stage/result/parity/golden" "$ROOT/parity/golden"
        fi
        ;;
    fixtures)
        if [ $rc -eq 0 ]; then
            find "$ROOT/parity/fixtures" -name '*.json' -delete
            cp "$stage/result/parity/fixtures/"*.json "$ROOT/parity/fixtures/"
        fi
        ;;
    check-fixtures)
        if [ $rc -eq 0 ]; then
            if diff -ru "$ROOT/parity/fixtures" "$stage/result/parity/fixtures" \
                    -x '*.py' -x '__pycache__'; then
                echo 'fixtures: regenerated output matches the checked-in files' >&2
            else
                echo 'fixtures: regenerated output differs (see diff above)' >&2
                rc=1
            fi
        fi
        ;;
esac
exit $rc
