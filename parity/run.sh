#!/usr/bin/env bash
# Host-side entry point for the parity harness. Everything runs inside one
# throwaway container image (parity/Dockerfile) as root, so the sandbox lives
# at the real paths backupctl insists on (/etc/homelab-backup, /var/lib/...).
#
#   parity/run.sh verify --binary PATH [NAME...]
#                                             verify a backupctl binary (linux,
#                                             matching the docker server arch)
#   parity/run.sh record --binary PATH [NAME...]
#                                             re-record CLI goldens from a binary
#                                             (only for a deliberate behaviour
#                                             change; review the golden diff)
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
[ -n "$mode" ] || { sed -n '2,15p' "$0"; exit 2; }
shift

binary=
names=()
while [ $# -gt 0 ]; do
    case "$1" in
        --binary) binary=$2; shift 2 ;;
        *) names+=("$1"); shift ;;
    esac
done

case "$mode" in
    record | verify)
        [ -n "$binary" ] || { echo "parity/run.sh $mode: --binary PATH is required" >&2; exit 2; } ;;
esac

export COPYFILE_DISABLE=1
stage=$(mktemp -d)
mkdir "$stage/context"
cp "$ROOT/parity/Dockerfile" "$ROOT/parity/requirements-harness.txt" "$stage/context/"
docker build -q -t "$IMAGE" "$stage/context" >/dev/null 2>&1 || \
    docker build -t "$IMAGE" "$stage/context" >&2

btrfs_volume="parity-btrfs-$$"
# shellcheck disable=SC2317,SC2329 # invoked by the EXIT trap (code by shellcheck version)
cleanup() {
    rm -rf "$stage"
    docker volume rm -f "$btrfs_volume" >/dev/null 2>&1 || true
}
trap cleanup EXIT

impl=
if [ -n "$binary" ]; then
    mkdir -p "$stage/parity-bin"
    cp "$binary" "$stage/parity-bin/backupctl"
    chmod 0755 "$stage/parity-bin/backupctl"
    impl=/w/parity-bin/backupctl
fi

case "$mode" in
    record) inner=(scenarios record --impl "$impl") ;;
    verify) inner=(scenarios verify --impl "$impl") ;;
    list) inner=(scenarios list) ;;
    shell) inner=(shell) ;;
    *) echo "unknown mode: $mode" >&2; exit 2 ;;
esac
inner+=("${names[@]+"${names[@]}"}")

input() {
    (cd "$ROOT" && tar -c --exclude .git --exclude node_modules --exclude .venv \
        --exclude parity/out --exclude '__pycache__' .)
    if [ -n "$binary" ]; then
        tar -c -C "$stage" parity-bin
    fi
}

# shellcheck disable=SC2016 # expanded by the container's shell
script='
set -u
mkdir /w && tar -x -i -C /w --no-same-owner 2>/dev/null
sh /w/parity/harness/entry.sh "$@" >&2
rc=$?
cd /w && tar -c parity/golden parity/out 2>/dev/null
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
esac
exit $rc
