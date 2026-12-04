#!/usr/bin/env bash
# Build the release assets that GitHub Releases publish:
#
#   scripts/build-release-assets.sh VERSION REV BIN_DIR OUT_DIR
#
#   VERSION     X.Y.Z; must equal internal/version/version.go at REV
#   REV         the tagged commit
#   BIN_DIR     directory with backupctl-linux-amd64 and backupctl-linux-arm64
#               (HOMELAB_REQUIRE_WEBUI=1 scripts/go-test.sh build)
#   OUT_DIR     receives backupctl-linux-amd64, backupctl-linux-arm64 (each a
#               complete installer: sudo ./backupctl-linux-amd64 install),
#               SHA256SUMS (both binaries) and VERSION (X.Y.Z)
#
# `backupctl upgrade` reads VERSION, verifies the binary of its architecture
# against SHA256SUMS and runs its `install`. Needs sha256sum; on Linux amd64
# (the release CI runner) the amd64 binary's --version and embedded web UI
# are checked too.
set -euo pipefail

if (($# != 4)); then
  sed -n '2,17p' "$0" >&2
  exit 2
fi
version=$1 rev=$2 bin_dir=$3 out_dir=$4

[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "ERROR: version must be X.Y.Z: $version" >&2; exit 1; }
declared="$(git show "$rev:internal/version/version.go" |
  sed -n 's/^const Version = "\([0-9][0-9.]*\)"$/\1/p')"
if [[ "$declared" != "$version" ]]; then
  echo "ERROR: internal/version/version.go at $rev declares '$declared', not $version" >&2
  exit 1
fi
for arch in amd64 arm64; do
  [[ -f "$bin_dir/backupctl-linux-$arch" ]] || { echo "ERROR: missing $bin_dir/backupctl-linux-$arch" >&2; exit 1; }
done
if [[ "$(uname -s)/$(uname -m)" == Linux/x86_64 ]]; then
  chmod 0755 "$bin_dir/backupctl-linux-amd64"
  reported="$("$bin_dir/backupctl-linux-amd64" --version)"
  [[ "$reported" == "backupctl $version" ]] || {
    echo "ERROR: the amd64 binary reports '$reported', not 'backupctl $version'" >&2
    exit 1
  }
  help="$("$bin_dir/backupctl-linux-amd64" install --help)"
  if [[ "$help" != *'This build embeds the web UI.'* ]]; then
    echo 'ERROR: the amd64 binary does not embed the web UI (build with HOMELAB_REQUIRE_WEBUI=1 scripts/go-test.sh build)' >&2
    exit 1
  fi
fi

mkdir -p "$out_dir"
rm -f -- "$out_dir/SHA256SUMS" "$out_dir/VERSION"
for arch in amd64 arm64; do
  if [[ "$(cd "$bin_dir" && pwd -P)" != "$(cd "$out_dir" && pwd -P)" ]]; then
    install -m 0755 "$bin_dir/backupctl-linux-$arch" "$out_dir/backupctl-linux-$arch"
  fi
done
(cd "$out_dir" && sha256sum backupctl-linux-amd64 backupctl-linux-arm64 > SHA256SUMS)
printf '%s\n' "$version" > "$out_dir/VERSION"
echo "wrote the two binaries, SHA256SUMS and VERSION to $out_dir"
