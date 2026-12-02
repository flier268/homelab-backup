#!/usr/bin/env bash
# Build the release archive that GitHub Releases publish and that
# `backupctl upgrade` downloads, plus its SHA256SUMS:
#
#   scripts/build-release-archive.sh VERSION REV GUIDE_HTML BIN_DIR OUT_DIR
#
#   VERSION     X.Y.Z; must equal internal/version/version.go at REV
#   REV         the commit to archive (git archive REV)
#   GUIDE_HTML  the built single-file guide (docs/dist/GUIDE.html)
#   BIN_DIR     directory with backupctl-linux-amd64 and backupctl-linux-arm64
#               (scripts/go-test.sh build)
#   OUT_DIR     receives homelab-backup-VERSION.tar.gz and SHA256SUMS
#
# Layout of homelab-backup-VERSION.tar.gz (every member below one root
# directory, which `backupctl upgrade` requires along with its install.sh):
#
#   homelab-backup-VERSION/                 the tracked files at REV
#   homelab-backup-VERSION/GUIDE.html       0644
#   homelab-backup-VERSION/dist/backupctl-linux-amd64   0755, static
#   homelab-backup-VERSION/dist/backupctl-linux-arm64   0755, static
#
# install.sh picks dist/backupctl-linux-<arch> for the host. Needs GNU tar,
# git, gzip and sha256sum; runs on the release CI runner (Linux, amd64, so
# the amd64 binary's --version is checked too).
set -euo pipefail

if (($# != 5)); then
  sed -n '2,25p' "$0" >&2
  exit 2
fi
version=$1 rev=$2 guide=$3 bin_dir=$4 out_dir=$5
root="homelab-backup-$version"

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
fi
[[ -f "$guide" ]] || { echo "ERROR: missing $guide" >&2; exit 1; }

mkdir -p "$out_dir"
archive="$out_dir/$root.tar"
rm -f -- "$archive" "$archive.gz" "$out_dir/SHA256SUMS"
git -c tar.umask=0022 archive \
  --format=tar \
  --prefix="$root/" \
  --output="$archive" \
  "$rev" \
  .
stage="$(mktemp -d)"
trap 'rm -rf -- "$stage"' EXIT
install -m 0644 "$guide" "$stage/GUIDE.html"
install -d -m 0755 "$stage/dist"
for arch in amd64 arm64; do
  install -m 0755 "$bin_dir/backupctl-linux-$arch" "$stage/dist/backupctl-linux-$arch"
done
tar --append \
  --file="$archive" \
  --owner=0 --group=0 --numeric-owner --no-recursion \
  --transform="s|^|$root/|" \
  -C "$stage" \
  GUIDE.html dist dist/backupctl-linux-amd64 dist/backupctl-linux-arm64
gzip --no-name "$archive"
(cd "$out_dir" && sha256sum "$root.tar.gz" > SHA256SUMS)
echo "wrote $archive.gz and $out_dir/SHA256SUMS"
