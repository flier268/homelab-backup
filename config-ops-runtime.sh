#!/usr/bin/env bash
# Sourced by backup-configs.sh and restore-configs.sh. Runs the hidden
# "backupctl config-ops" helper of one pinned backupctl binary:
#
#   - installed: the binary of the release /usr/local/lib/homelab-backup/current
#     points to when the script first needs it. The script holds a shared
#     lease on that release until it exits, so install.sh and uninstall.sh
#     neither prune nor remove it mid-run, and every call uses that release
#     even if an upgrade switches current meanwhile;
#   - otherwise (a Git checkout for development): the checkout's
#     dist/backupctl-linux-<arch> from `scripts/go-test.sh build`.

CONFIG_OPS_BINARY=""
CONFIG_OPS_RELEASE_FDS=()
# The checkout this file belongs to (callers may point ROOT_DIR elsewhere).
CONFIG_OPS_SOURCE_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

config_ops_checkout_binary() {
  case "$(uname -m)" in
    x86_64) printf '%s\n' "$CONFIG_OPS_SOURCE_DIR/dist/backupctl-linux-amd64" ;;
    aarch64) printf '%s\n' "$CONFIG_OPS_SOURCE_DIR/dist/backupctl-linux-arm64" ;;
    *)
      printf 'ERROR: unsupported architecture for backupctl: %s\n' "$(uname -m)" >&2
      return 1
      ;;
  esac
}

resolve_config_ops_runtime() {
  local release lease_fd checkout
  [[ -z "$CONFIG_OPS_BINARY" ]] || return 0
  if [[ -x /usr/local/lib/homelab-backup/current/backupctl ]]; then
    release="$(readlink -f -- /usr/local/lib/homelab-backup/current)"
    [[ "$release" == /usr/local/lib/homelab-backup/releases/release.* &&
       -f "$release/backupctl" && ! -L "$release/backupctl" &&
       -x "$release/backupctl" ]] || {
      printf 'ERROR: installed config helper release is invalid: %s\n' "$release" >&2
      return 1
    }
    [[ -f "$release/.lease" && ! -L "$release/.lease" ]] || {
      printf 'ERROR: installed config helper release lease is invalid: %s\n' "$release/.lease" >&2
      return 1
    }
    exec {lease_fd}<"$release/.lease"
    flock -s "$lease_fd"
    CONFIG_OPS_RELEASE_FDS+=("$lease_fd")
    CONFIG_OPS_BINARY="$release/backupctl"
  else
    checkout="$(config_ops_checkout_binary)" || return 1
    [[ -f "$checkout" && -x "$checkout" ]] || {
      printf 'ERROR: backupctl is not installed and %s is missing; run install.sh, or scripts/go-test.sh build in this checkout.\n' "$checkout" >&2
      return 1
    }
    CONFIG_OPS_BINARY="$checkout"
  fi
}

run_config_ops() {
  resolve_config_ops_runtime || return
  "$CONFIG_OPS_BINARY" config-ops "$@"
}

run_config_ops_as_user() {
  local user=$1 uid=$2
  shift 2
  resolve_config_ops_runtime || return
  if ((EUID == uid)); then
    "$CONFIG_OPS_BINARY" config-ops "$@"
  else
    runuser --user "$user" -- "$CONFIG_OPS_BINARY" config-ops "$@"
  fi
}
