#!/usr/bin/env bash
set -Eeuo pipefail

if [[ "$(id -u)" -ne 0 ]]; then
  printf 'ERROR: vm-guest-test.sh must run as root.\n' >&2
  exit 1
fi

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
BTRFS_DEVICE=/dev/disk/by-id/virtio-homelab-btrfs
BTRFS_ROOT=/mnt/homelab-backup-btrfs
HELPER_IMAGE=homelab/volume-rsync:1
VENV=/opt/homelab-backup-test-venv
GO_VERSION="$(sed -n 's/^GO_IMAGE=golang:\([0-9.]*\)-.*/\1/p' "$ROOT_DIR/scripts/go-test.sh")"
GO_ROOT=/opt/homelab-backup-test-go
SCRIPTS=(
  "$ROOT_DIR/install.sh"
  "$ROOT_DIR/uninstall.sh"
  "$ROOT_DIR/backup-configs.sh"
  "$ROOT_DIR/restore-configs.sh"
  "$ROOT_DIR/config-ops-runtime.sh"
  "$ROOT_DIR/scripts/build-release-archive.sh"
  "$ROOT_DIR/scripts/go-test.sh"
)
# Tests that must run (not skip) as root.
ROOT_ONLY_TESTS=(
  TestIntegrationPlainDirectoryIsNotASnapshotSource
  TestIntegrationReadonlySnapshotExcludesLaterWritesAndCleansState
  TestIntegrationNestedSubvolumeIsRejected
  TestIntegrationVolumeEstimateUsesApparentSizeForSparseFiles
  TestIntegrationLocalBindAndNamedVolumeRoundTrip
  TestArchivePublicationIsTraversableByOutputUser
  TestKeyRotationCannotFollowASwappedAncestorSymlink
)

for command in age btrfs curl docker mkfs.btrfs mountpoint rsync runuser shellcheck ssh-keygen; do
  command -v "$command" >/dev/null 2>&1 || {
    printf 'ERROR: missing guest command: %s\n' "$command" >&2
    exit 1
  }
done

[[ -b "$BTRFS_DEVICE" ]] || {
  printf 'ERROR: dedicated Btrfs test disk is missing: %s\n' "$BTRFS_DEVICE" >&2
  exit 1
}

if ! blkid -p -s TYPE -o value "$BTRFS_DEVICE" 2>/dev/null | grep -qx btrfs; then
  wipefs --all "$BTRFS_DEVICE"
  mkfs.btrfs -q -f -L homelab-backup-test "$BTRFS_DEVICE"
fi
install -d -o root -g root -m 0700 "$BTRFS_ROOT"
if ! mountpoint -q "$BTRFS_ROOT"; then
  mount -t btrfs -o noatime "$BTRFS_DEVICE" "$BTRFS_ROOT"
fi

systemctl is-active --quiet docker || systemctl start docker
docker build -q -t "$HELPER_IMAGE" -f "$ROOT_DIR/Dockerfile.volume-rsync" "$ROOT_DIR" >/dev/null

bash -n "${SCRIPTS[@]}"
shellcheck "${SCRIPTS[@]}"

[[ "$GO_VERSION" =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ ]] || {
  printf 'ERROR: cannot read the Go version from scripts/go-test.sh\n' >&2
  exit 1
}
if [[ ! -x "$GO_ROOT/go/bin/go" || "$("$GO_ROOT/go/bin/go" env GOVERSION 2>/dev/null)" != "go$GO_VERSION" ]]; then
  rm -rf -- "$GO_ROOT"
  install -d -m 0755 "$GO_ROOT"
  curl -fsSL "https://go.dev/dl/go$GO_VERSION.linux-amd64.tar.gz" | tar -xz -C "$GO_ROOT"
fi

# The Go tests run on private copies of the tree, with umask 022 as in
# scripts/go-test.sh (Ubuntu users default to 002). root's TMPDIR must be
# root-owned and not group/world writable, so not /tmp.
copy_tree() {
  rm -rf -- "$1"
  install -d -m 0700 "$1"
  tar -C "$ROOT_DIR" --exclude=./dist --exclude=./docs/node_modules --exclude=./.vm-test -cf - . |
    tar -C "$1" -xf -
}
user_tree=/var/tmp/homelab-backup-gotest-tester
root_tree=/var/tmp/homelab-backup-gotest-root
root_log=/var/tmp/homelab-backup-gotest-root.log
copy_tree "$user_tree"
chown -R tester:tester "$user_tree"
copy_tree "$root_tree"

printf '\n== go test ./... as tester ==\n'
user_tmp="$(sudo -u tester mktemp -d)"
(cd "$user_tree" && sudo -u tester bash -c 'umask 022 && exec "$@"' _ \
  env GOTOOLCHAIN=local GOFLAGS=-trimpath HOME=/home/tester TMPDIR="$user_tmp" \
  PATH="$GO_ROOT/go/bin:$PATH" go test -count=1 ./...)
rm -rf -- "$user_tmp"

printf '\n== go test ./... as root, with the Docker and Btrfs integration tests ==\n'
root_tmp="$(mktemp -d /root/homelab-backup-gotmp.XXXXXX)"
status=0
(cd "$root_tree" && umask 022 && env GOTOOLCHAIN=local GOFLAGS=-trimpath HOME=/root TMPDIR="$root_tmp" \
  PATH="$GO_ROOT/go/bin:$PATH" \
  HOMELAB_BACKUP_INTEGRATION=1 \
  HOMELAB_BACKUP_BTRFS_ROOT="$BTRFS_ROOT" \
  HOMELAB_BACKUP_VOLUME_HELPER_IMAGE="$HELPER_IMAGE" \
  go test -count=1 -v ./... >"$root_log" 2>&1) || status=$?
rm -rf -- "$root_tmp"
grep -E '^(ok|FAIL|--- FAIL)' "$root_log"
if ((status != 0)); then
  printf 'ERROR: go test as root failed; see %s\n' "$root_log" >&2
  exit 1
fi
for name in "${ROOT_ONLY_TESTS[@]}"; do
  grep -q -- "^--- PASS: $name " "$root_log" || {
    printf 'ERROR: %s did not run and pass as root (%s)\n' "$name" "$root_log" >&2
    exit 1
  }
done

# The Python implementation, while it is still in the tree.
if [[ -d "$ROOT_DIR/homelab_backup" ]]; then
  command -v python3 >/dev/null 2>&1 || { printf 'ERROR: missing guest command: python3\n' >&2; exit 1; }
  if [[ ! -x "$VENV/bin/python" ]]; then
    python3 -m venv "$VENV"
  fi
  "$VENV/bin/python" -m pip install \
    --disable-pip-version-check --require-hashes -r "$ROOT_DIR/requirements.txt"
  sudo -u tester "$VENV/bin/python" -m py_compile \
    "$ROOT_DIR/backupctl" "$ROOT_DIR"/homelab_backup/*.py
  cd -- "$ROOT_DIR"
  # The Python shell-script tests run config-ops-runtime.sh, which runs the
  # Go binary's config-ops from dist/ when no release is installed.
  [[ -x "$ROOT_DIR/dist/backupctl-linux-amd64" ]] || {
    printf 'ERROR: dist/backupctl-linux-amd64 is missing; run scripts/go-test.sh build first.\n' >&2
    exit 1
  }
  sudo -u tester env PATH="$VENV/bin:$PATH" \
    "$VENV/bin/python" -m unittest discover -s tests -v
  PATH="$VENV/bin:$PATH" \
  HOMELAB_BACKUP_INTEGRATION=1 \
  HOMELAB_BACKUP_BTRFS_ROOT="$BTRFS_ROOT" \
  HOMELAB_BACKUP_VOLUME_HELPER_IMAGE="$HELPER_IMAGE" \
    "$VENV/bin/python" -m unittest tests.test_integration -v
fi

printf '\nVM integration tests completed successfully.\n'
