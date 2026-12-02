#!/usr/bin/env bash
set -euo pipefail
ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd -- "$ROOT_DIR"
# backupctl is one static Go binary per architecture; nothing here needs a
# Python interpreter.
case "$(uname -m)" in
  x86_64) GOARCH=amd64 ;;
  aarch64) GOARCH=arm64 ;;
  *)
    echo "ERROR: unsupported architecture: $(uname -m) (homelab-backup ships linux/amd64 and linux/arm64 only)" >&2
    exit 1
    ;;
esac
EXPECTED_VERSION="$(sed -n 's/^const Version = "\([0-9][0-9.]*\)"$/\1/p' internal/version/version.go)"
if [[ ! "$EXPECTED_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo 'ERROR: cannot read the release version from internal/version/version.go' >&2
  exit 1
fi
apt-get update
apt-get install -y rsync restic rclone age ca-certificates curl openssl btrfs-progs util-linux
LIB_ROOT=/usr/local/lib/homelab-backup
RELEASES_ROOT="$LIB_ROOT/releases"
CURRENT_ROOT="$LIB_ROOT/current"
PREVIOUS_ROOT="$LIB_ROOT/previous"
install -d -m 0755 "$LIB_ROOT" "$RELEASES_ROOT"
exec 9>"$LIB_ROOT/install.lock"
if ! flock -n 9; then
  echo "ERROR: another homelab-backup installation is already running." >&2
  exit 1
fi

# Select the binary. A release archive ships prebuilt binaries in dist/. A
# Git checkout is always built fresh (a dist/ left over from before a
# `git pull` would install old code); scripts/go-test.sh builds in a pinned
# Go container, so it needs Docker, which the helper image needs anyway.
BUILD_DIR=
cleanup_build_dir() {
  [[ -z "$BUILD_DIR" ]] || rm -rf -- "$BUILD_DIR"
}
trap cleanup_build_dir EXIT
if [[ -e .git ]]; then
  if [[ ! -x scripts/go-test.sh ]]; then
    echo 'ERROR: this Git checkout has no scripts/go-test.sh to build backupctl' >&2
    exit 1
  fi
  BUILD_DIR="$(mktemp -d "$LIB_ROOT/.build.XXXXXX")"
  echo 'Building backupctl from this Git checkout with scripts/go-test.sh (needs Docker)...'
  if ! scripts/go-test.sh build "$BUILD_DIR"; then
    echo 'ERROR: building backupctl failed; install from a release archive or fix the build.' >&2
    exit 1
  fi
  BINARY="$BUILD_DIR/backupctl-linux-$GOARCH"
else
  BINARY="$ROOT_DIR/dist/backupctl-linux-$GOARCH"
fi
if [[ ! -f "$BINARY" || -L "$BINARY" ]]; then
  echo "ERROR: prebuilt binary is missing: $BINARY" >&2
  echo 'Install from a release archive (homelab-backup-X.Y.Z.tar.gz), or from a Git checkout with Docker available.' >&2
  exit 1
fi
# Run from here the binary is a development run: it neither looks for nor
# leases an installed release.
BINARY_VERSION="$("$BINARY" --version)" || {
  echo "ERROR: $BINARY does not run on this host" >&2
  exit 1
}
if [[ "$BINARY_VERSION" != "backupctl $EXPECTED_VERSION" ]]; then
  echo "ERROR: $BINARY reports '$BINARY_VERSION', expected 'backupctl $EXPECTED_VERSION'" >&2
  exit 1
fi

# Assemble the binary and its runtime files in one immutable release. The
# launcher symlink and the current symlink are switched to it only after
# every runtime artifact is ready.
OLD_RELEASE=
if [[ -e "$CURRENT_ROOT" || -L "$CURRENT_ROOT" ]]; then
  if [[ ! -L "$CURRENT_ROOT" ]]; then
    echo "ERROR: current release is not a symbolic link: $CURRENT_ROOT" >&2
    exit 1
  fi
  OLD_RELEASE="$(readlink -f -- "$CURRENT_ROOT")"
  if [[ "$(dirname -- "$OLD_RELEASE")" != "$RELEASES_ROOT" ||
        "$(basename -- "$OLD_RELEASE")" != release.* ]]; then
    echo "ERROR: current release points outside $RELEASES_ROOT" >&2
    exit 1
  fi
  if [[ ! -d "$OLD_RELEASE" ]]; then
    echo "ERROR: current release does not exist: $OLD_RELEASE" >&2
    exit 1
  fi
fi
RELEASE_NEXT="$(mktemp -d "$RELEASES_ROOT/release.XXXXXX")"
RELEASE_NAME="$(basename -- "$RELEASE_NEXT")"
HELPER_IMAGE="homelab/volume-rsync:$RELEASE_NAME"
CURRENT_NEXT="$LIB_ROOT/.current.next.$$"
PREVIOUS_NEXT="$LIB_ROOT/.previous.next.$$"
LAUNCHER_NEXT="/usr/local/sbin/.backupctl.next.$$"
INSTALL_BACKUP="$(mktemp -d "$LIB_ROOT/.install-backup.XXXXXX")"
UNIT_NAMES=(
  homelab-backup.service
  homelab-backup.timer
  homelab-backup-maintenance.service
  homelab-backup-maintenance.timer
  homelab-backup-check.service
  homelab-backup-check.timer
  homelab-backup-status.service
  homelab-backup-status.timer
  homelab-backup-notify@.service
)
UNIT_NEXT_PATHS=()
CURRENT_PUBLISHED=0
PREVIOUS_PUBLISHED=0
LAUNCHER_PUBLISHED=0
UNITS_PUBLISHED=0
HAD_PREVIOUS=0
HAD_LAUNCHER=0
restore_install_path() {
  source_path=$1
  destination_path=$2
  description=$3
  rollback_path="${destination_path}.rollback.$$"
  rm -f -- "$rollback_path"
  if cp -a -- "$source_path" "$rollback_path" &&
     mv -Tf -- "$rollback_path" "$destination_path"; then
    return 0
  fi
  rm -f -- "$rollback_path"
  echo "WARNING: could not roll back $description" >&2
  return 1
}
# Print the helper image tag recorded in a release's volume-helper-image:
# the JSON object every installer wrote ({"tag":"...","image_id":"..."},
# with or without spaces), or the bare tag of releases installed before
# image-ID pinning. The caller validates the tag against the strict
# homelab/volume-rsync:release.* pattern before using it.
helper_tag_from_metadata() {
  local raw
  raw="$(<"$1")" || return 1
  raw="${raw#"${raw%%[![:space:]]*}"}"
  raw="${raw%"${raw##*[![:space:]]}"}"
  if [[ "$raw" == \{* ]]; then
    [[ "$raw" =~ (^\{|,)[[:space:]]*\"tag\"[[:space:]]*:[[:space:]]*\"([^\"\\]*)\" ]] || return 1
    printf '%s\n' "${BASH_REMATCH[2]}"
  else
    printf '%s\n' "$raw"
  fi
}
cleanup_release_install() {
  status=$?
  trap - EXIT
  set +e
  if (( CURRENT_PUBLISHED )); then
    rollback_current="$LIB_ROOT/.current.rollback.$$"
    if [[ -n "$OLD_RELEASE" ]]; then
      if ln -s -- "releases/$(basename -- "$OLD_RELEASE")" "$rollback_current" &&
         mv -Tf -- "$rollback_current" "$CURRENT_ROOT"; then
        CURRENT_PUBLISHED=0
      else
        echo "WARNING: could not roll back current release; retaining new release" >&2
      fi
    elif rm -f -- "$CURRENT_ROOT"; then
      CURRENT_PUBLISHED=0
    else
      echo "WARNING: could not remove newly published current release" >&2
    fi
  fi
  if (( LAUNCHER_PUBLISHED )); then
    if (( HAD_LAUNCHER )); then
      restore_install_path \
        "$INSTALL_BACKUP/backupctl" /usr/local/sbin/backupctl launcher
    else
      rm -f -- /usr/local/sbin/backupctl ||
        echo "WARNING: could not remove newly published launcher" >&2
    fi
  fi
  if (( PREVIOUS_PUBLISHED )); then
    if (( HAD_PREVIOUS )); then
      restore_install_path \
        "$INSTALL_BACKUP/previous" "$PREVIOUS_ROOT" "previous release link"
    else
      rm -f -- "$PREVIOUS_ROOT" ||
        echo "WARNING: could not remove newly published previous release link" >&2
    fi
  fi
  if (( UNITS_PUBLISHED )); then
    for unit in "${UNIT_NAMES[@]}"; do
      unit_path="/etc/systemd/system/$unit"
      if [[ -e "$INSTALL_BACKUP/$unit" || -L "$INSTALL_BACKUP/$unit" ]]; then
        restore_install_path \
          "$INSTALL_BACKUP/$unit" "$unit_path" "systemd unit: $unit"
      else
        rm -f -- "$unit_path" ||
          echo "WARNING: could not remove newly published systemd unit: $unit" >&2
      fi
    done
    systemctl daemon-reload ||
      echo "WARNING: systemd daemon-reload failed during rollback" >&2
  fi
  if [[ -n "${CURRENT_NEXT:-}" && ( -e "$CURRENT_NEXT" || -L "$CURRENT_NEXT" ) ]]; then
    rm -f -- "$CURRENT_NEXT"
  fi
  if [[ -n "${PREVIOUS_NEXT:-}" && ( -e "$PREVIOUS_NEXT" || -L "$PREVIOUS_NEXT" ) ]]; then
    rm -f -- "$PREVIOUS_NEXT"
  fi
  if [[ -n "${LAUNCHER_NEXT:-}" && ( -e "$LAUNCHER_NEXT" || -L "$LAUNCHER_NEXT" ) ]]; then
    rm -f -- "$LAUNCHER_NEXT"
  fi
  for unit_next in "${UNIT_NEXT_PATHS[@]}"; do
    rm -f -- "$unit_next"
  done
  if [[ -n "${RELEASE_NEXT:-}" && -e "$RELEASE_NEXT" ]] &&
     (( ! CURRENT_PUBLISHED )); then
    rm -rf -- "$RELEASE_NEXT"
  fi
  if [[ -n "${HELPER_IMAGE:-}" ]] && (( ! CURRENT_PUBLISHED )); then
    docker image rm "$HELPER_IMAGE" >/dev/null 2>&1 || true
  fi
  rm -rf -- "$INSTALL_BACKUP"
  cleanup_build_dir
  exit "$status"
}
trap cleanup_release_install EXIT
chmod 0755 "$RELEASE_NEXT"
install -m 0644 /dev/null "$RELEASE_NEXT/.lease"
install -m 0755 "$BINARY" "$RELEASE_NEXT/backupctl"
if [[ -f GUIDE.html ]]; then
  install -m 0644 GUIDE.html "$RELEASE_NEXT/GUIDE.html"
fi

# Prepare every shared runtime dependency before publishing the new
# release. A failure here leaves the existing current release active.
if [[ -e "$LAUNCHER_NEXT" || -L "$LAUNCHER_NEXT" ]]; then
  echo "ERROR: temporary launcher already exists: $LAUNCHER_NEXT" >&2
  exit 1
fi
# The launcher is a symlink to this release's binary, not to current: the
# binary pins the release it belongs to, so a process started at any moment
# of an upgrade runs one consistent release, and the previous release (also
# a Python one) stays usable until this link is switched.
ln -s -- "$RELEASES_ROOT/$RELEASE_NAME/backupctl" "$LAUNCHER_NEXT"
install -d -o root -g root -m 0700 \
  /etc/homelab-backup /etc/homelab-backup/rclone
install -d -o root -g root -m 0700 \
  /var/lib/homelab-backup/{staging,restores,state}
install -d -o root -g root -m 0700 /run/homelab-backup
install -d -o root -g root -m 0700 /var/cache/homelab-backup/restic
install -d -o root -g root -m 0755 /srv/stacks /srv/data
if [[ ! -f /etc/homelab-backup/restic-password ]]; then
  umask 077; openssl rand -base64 48 > /etc/homelab-backup/restic-password
fi
chown root:root /etc/homelab-backup/restic-password
chmod 0600 /etc/homelab-backup/restic-password
if [[ -f /etc/homelab-backup/rclone/rclone.conf ]]; then
  chown root:root /etc/homelab-backup/rclone/rclone.conf
  chmod 0600 /etc/homelab-backup/rclone/rclone.conf
fi
if [[ ! -f /etc/homelab-backup/config.yaml ]]; then
  install -m 0600 config.yaml.example /etc/homelab-backup/config.yaml
fi
docker build -t "$HELPER_IMAGE" -f Dockerfile.volume-rsync .
# Bundled so backupctl can rebuild the helper after `docker image prune -a`.
install -m 0644 Dockerfile.volume-rsync "$RELEASE_NEXT/Dockerfile.volume-rsync"
HELPER_IMAGE_ID="$(docker image inspect --format '{{.Id}}' "$HELPER_IMAGE")"
if [[ ! "$HELPER_IMAGE_ID" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "ERROR: Docker returned an invalid helper image ID: $HELPER_IMAGE_ID" >&2
  exit 1
fi
docker run --rm --network none "$HELPER_IMAGE_ID" rsync --version >/dev/null
install -m 0644 /dev/null "$RELEASE_NEXT/volume-helper-image"
# Both values are checked above ([A-Za-z0-9] release name, sha256 hex), so
# they need no JSON escaping. image_id is ignored by backupctl but kept so
# the format stays the one every earlier release wrote.
printf '{"tag":"%s","image_id":"%s"}\n' \
  "$HELPER_IMAGE" "$HELPER_IMAGE_ID" > "$RELEASE_NEXT/volume-helper-image"
# The installed binary pins its release (lease, helper image tag), so this
# also checks the release layout it will run with.
if [[ "$("$RELEASE_NEXT/backupctl" --version)" != "backupctl $EXPECTED_VERSION" ]]; then
  echo "ERROR: the release binary does not run from $RELEASE_NEXT" >&2
  exit 1
fi

if [[ -e "$CURRENT_NEXT" || -L "$CURRENT_NEXT" ]]; then
  echo "ERROR: temporary release link already exists: $CURRENT_NEXT" >&2
  exit 1
fi
if [[ -e "$PREVIOUS_NEXT" || -L "$PREVIOUS_NEXT" ]]; then
  echo "ERROR: temporary previous link already exists: $PREVIOUS_NEXT" >&2
  exit 1
fi
if [[ -e "$PREVIOUS_ROOT" || -L "$PREVIOUS_ROOT" ]]; then
  HAD_PREVIOUS=1
  cp -a -- "$PREVIOUS_ROOT" "$INSTALL_BACKUP/previous"
fi
if [[ -e /usr/local/sbin/backupctl || -L /usr/local/sbin/backupctl ]]; then
  HAD_LAUNCHER=1
  cp -a -- /usr/local/sbin/backupctl "$INSTALL_BACKUP/backupctl"
fi
for unit in "${UNIT_NAMES[@]}"; do
  unit_path="/etc/systemd/system/$unit"
  unit_next="$unit_path.next.$$"
  if [[ -e "$unit_next" || -L "$unit_next" ]]; then
    echo "ERROR: temporary systemd unit already exists: $unit_next" >&2
    exit 1
  fi
  if [[ -e "$unit_path" || -L "$unit_path" ]]; then
    cp -a -- "$unit_path" "$INSTALL_BACKUP/$unit"
  fi
  install -m 0644 "systemd/$unit" "$unit_next"
  UNIT_NEXT_PATHS+=("$unit_next")
done

UNITS_PUBLISHED=1
for index in "${!UNIT_NAMES[@]}"; do
  mv -Tf -- "${UNIT_NEXT_PATHS[$index]}" \
    "/etc/systemd/system/${UNIT_NAMES[$index]}"
done
UNIT_NEXT_PATHS=()
systemctl daemon-reload

LAUNCHER_PUBLISHED=1
mv -Tf -- "$LAUNCHER_NEXT" /usr/local/sbin/backupctl
LAUNCHER_NEXT=

if [[ -n "$OLD_RELEASE" ]]; then
  ln -s -- "releases/$(basename -- "$OLD_RELEASE")" "$PREVIOUS_NEXT"
  PREVIOUS_PUBLISHED=1
  mv -Tf -- "$PREVIOUS_NEXT" "$PREVIOUS_ROOT"
  PREVIOUS_NEXT=
fi
ln -s -- "releases/$(basename -- "$RELEASE_NEXT")" "$CURRENT_NEXT"
CURRENT_PUBLISHED=1
mv -Tf -- "$CURRENT_NEXT" "$CURRENT_ROOT"
CURRENT_NEXT=
NEW_RELEASE="$RELEASE_NEXT"
RELEASE_NEXT=
HELPER_IMAGE=
trap - EXIT
rm -rf -- "$INSTALL_BACKUP" ||
  echo "WARNING: could not remove installer rollback data: $INSTALL_BACKUP" >&2
cleanup_build_dir

# Publication is complete. Cleanup is deliberately best-effort so a pruning
# problem cannot turn a successful activation into a reported failed install.
for release in "$RELEASES_ROOT"/release.*; do
  [[ -e "$release" ]] || continue
  if [[ "$release" != "$NEW_RELEASE" && "$release" != "$OLD_RELEASE" ]]; then
    if [[ ! -f "$release/.lease" || -L "$release/.lease" ]]; then
      echo "WARNING: release lease is missing or unsafe; retaining release: $release" >&2
      continue
    fi
    exec {release_lease_fd}<"$release/.lease"
    if ! flock -n -x "$release_lease_fd"; then
      echo "WARNING: active process still uses release; retaining it: $release" >&2
      exec {release_lease_fd}<&-
      continue
    fi
    obsolete_helper=
    if [[ -f "$release/volume-helper-image" ]]; then
      if ! obsolete_helper="$(helper_tag_from_metadata "$release/volume-helper-image")"; then
        echo "WARNING: invalid obsolete helper image metadata; retaining release for inspection: $release" >&2
        exec {release_lease_fd}<&-
        continue
      fi
    fi
    if [[ -n "$obsolete_helper" &&
          ! "$obsolete_helper" =~ ^homelab/volume-rsync:release\.[A-Za-z0-9]+$ ]]; then
      echo "WARNING: invalid obsolete helper image metadata; retaining release for inspection: $release" >&2
      exec {release_lease_fd}<&-
      continue
    fi
    if [[ -n "$obsolete_helper" ]]; then
      obsolete_image_id=
      if ! obsolete_image_id="$(
        docker image ls --quiet --no-trunc "$obsolete_helper"
      )"; then
        echo "WARNING: could not inspect obsolete helper image; retaining release metadata for retry: $obsolete_helper" >&2
        exec {release_lease_fd}<&-
        continue
      fi
      if [[ -n "$obsolete_image_id" ]] &&
         ! docker image rm "$obsolete_helper" >/dev/null 2>&1; then
        echo "WARNING: could not remove obsolete helper image; retaining release metadata for retry: $obsolete_helper" >&2
        exec {release_lease_fd}<&-
        continue
      fi
    fi
    if ! rm -rf -- "$release"; then
      echo "WARNING: could not remove obsolete release: $release" >&2
    fi
    exec {release_lease_fd}<&-
  fi
done
echo 'Installed. Timers are not enabled yet.'
