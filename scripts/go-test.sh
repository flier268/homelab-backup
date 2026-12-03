#!/usr/bin/env bash
# Build and test the Go port inside a pinned Linux container.
#
#   scripts/go-test.sh                 gofmt check, go vet ./... and go test ./...
#   scripts/go-test.sh ARGS...         go test ARGS...   (e.g. -run TestRun -v ./internal/runner)
#   scripts/go-test.sh build [DIR]     static linux/amd64 and linux/arm64 binaries in dist/ (or DIR)
#                                      embedding webui/ (webui/dist when pnpm run build in web/ wrote it,
#                                      else the placeholder); HOMELAB_REQUIRE_WEBUI=1 requires webui/dist
#   scripts/go-test.sh fmt             gofmt -w the Go sources in place
#   scripts/go-test.sh deps            go get -u ./... && go mod tidy; updates go.mod and go.sum
#
# Exits non-zero when formatting, vet, tests or the build fail.
#
# Works the same on the macOS dev machine (Docker, no Go) and on a Linux CI
# runner with Docker. The source tree goes into the container through a tar
# pipe on stdin, never a bind mount (bind mounts were unreliable on the dev
# machine). Tests run as an unprivileged user with a private TMPDIR. Module
# and build caches live in a named Docker volume so repeated runs are fast.
set -euo pipefail

GO_IMAGE=golang:1.27.4-trixie
CACHE_VOLUME=homelab-backup-go-cache
BUILD_UID=10001

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# The derived image adds the tools later tests need (rsync copies real
# trees; acl and attr inspect ACLs and xattrs; internal/shelltest runs the
# config scripts with age, ssh-keygen, flock and runuser from util-linux,
# and checks the units with systemd-analyze) and a fixed non-root user
# that owns the cache mount point, so a fresh named volume is created with
# that owner.
dockerfile="FROM ${GO_IMAGE}
RUN apt-get update \\
 && apt-get install --yes --no-install-recommends rsync git acl attr \\
      age openssh-client util-linux systemd \\
 && rm -rf /var/lib/apt/lists/*
RUN useradd --uid ${BUILD_UID} --user-group --create-home --home-dir /home/builder builder \\
 && mkdir -p /cache /work \\
 && chown builder:builder /cache /work
ENV GOTOOLCHAIN=local GOCACHE=/cache/build GOMODCACHE=/cache/mod GOFLAGS=-trimpath HOME=/home/builder
USER builder
WORKDIR /work
"
# Tag by content so editing the Dockerfile above rebuilds the image.
image_tag="homelab-backup-go:$(printf '%s' "$dockerfile" | cksum | cut -d' ' -f1)"

ensure_image() {
    if ! docker image inspect "$image_tag" >/dev/null 2>&1; then
        echo "Building $image_tag from $GO_IMAGE" >&2
        printf '%s' "$dockerfile" | docker build --quiet --tag "$image_tag" - >&2
    fi
}

send_tree() {
    # COPYFILE_DISABLE and --no-xattrs keep macOS metadata (._* files,
    # LIBARCHIVE.xattr headers) out of the archive; both tars accept them.
    # The top-level build directories are excluded anchored: bsdtar matches
    # an unanchored ./dist anywhere, which would drop webui/dist too.
    local top=./
    if tar --version 2>/dev/null | grep -q bsdtar; then
        top='^./'
    fi
    (cd "$repo_root" && COPYFILE_DISABLE=1 tar -c --no-xattrs \
        --exclude=.git --exclude=node_modules --exclude=.venv --exclude=.claude \
        --exclude=__pycache__ --exclude="${top}dist" --exclude="${top}web/dist" --exclude="${top}.vm-test" \
        -f - .)
}

# Runs inside the container. $1 is the mode, the rest are go test args.
# shellcheck disable=SC2016 # expanded by the container's shell
container_script='
set -eu
tar -x --no-same-owner -C /work -f -
TMPDIR="$(mktemp -d)"
chmod 0700 "$TMPDIR"
export TMPDIR
cd /work
mode="$1"
shift
case "$mode" in
test)
    go version
    if [ "$#" -eq 0 ]; then
        echo "+ gofmt -l *.go cmd internal"
        unformatted="$(gofmt -l *.go cmd internal)"
        if [ -n "$unformatted" ]; then
            echo "gofmt needed:" >&2
            echo "$unformatted" >&2
            exit 1
        fi
        echo "+ go vet ./..."
        go vet ./...
        echo "+ go test ./..."
        go test ./...
    else
        echo "+ go test $*"
        go test "$@"
    fi
    ;;
build)
    # stdout carries the tar of the binaries; everything else goes to stderr.
    out="$(mktemp -d)"
    # webui/ is always embedded (assets.go): the built app when present.
    if [ -f webui/dist/index.html ]; then
        echo "embedding the web UI ($(du -sk webui/dist | cut -f1) KiB)" >&2
    elif [ "${HOMELAB_REQUIRE_WEBUI:-}" = 1 ]; then
        echo "ERROR: HOMELAB_REQUIRE_WEBUI=1 but webui/dist is missing; run pnpm run build in web/ first" >&2
        exit 1
    else
        echo "NOTE: webui/dist not found; the web UI will show a placeholder page" >&2
    fi
    for arch in amd64 arm64; do
        echo "+ GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -o backupctl-linux-$arch ./cmd/backupctl" >&2
        GOOS=linux GOARCH="$arch" CGO_ENABLED=0 \
            go build -ldflags="-s -w" -o "$out/backupctl-linux-$arch" ./cmd/backupctl >&2
    done
    tar -c -C "$out" -f - backupctl-linux-amd64 backupctl-linux-arm64
    ;;
fmt)
    # stdout carries a tar of the reformatted files.
    changed="$(gofmt -l *.go cmd internal)"
    for file in $changed; do
        echo "gofmt: $file" >&2
        gofmt -w "$file"
    done
    # An empty stdout means nothing changed (GNU tar refuses empty archives).
    if [ -n "$changed" ]; then
        tar -c -f - $changed
    fi
    ;;
deps)
    # Update every module dependency to its latest version; stdout carries
    # a tar of go.mod and go.sum.
    echo "+ go get -u ./..." >&2
    go get -u ./... >&2
    echo "+ go mod tidy" >&2
    go mod tidy >&2
    tar -c -f - go.mod go.sum
    ;;
*)
    echo "unknown mode: $mode" >&2
    exit 2
    ;;
esac
'

run_container() {
    docker run --rm -i \
        --env "HOMELAB_REQUIRE_WEBUI=${HOMELAB_REQUIRE_WEBUI:-}" \
        --mount "type=volume,source=${CACHE_VOLUME},target=/cache" \
        "$image_tag" sh -c "$container_script" sh "$@"
}

ensure_image

case "${1:-}" in
build | fmt | deps)
    mode="$1"
    shift
    out_dir="$repo_root/dist"
    if [ "$mode" = build ] && [ "$#" -eq 1 ]; then
        out_dir="$1"
        shift
    fi
    if [ "$#" -ne 0 ]; then
        if [ "$mode" = build ]; then
            echo "usage: $0 build [OUTPUT_DIR]" >&2
        else
            echo "usage: $0 $mode" >&2
        fi
        exit 2
    fi
    archive="$(mktemp)"
    trap 'rm -f "$archive"' EXIT
    send_tree | run_container "$mode" >"$archive"
    if [ "$mode" = build ]; then
        mkdir -p "$out_dir"
        tar -x --no-same-owner -C "$out_dir" -f "$archive"
        for arch in amd64 arm64; do
            echo "wrote $out_dir/backupctl-linux-$arch" >&2
        done
    elif [ -s "$archive" ]; then
        tar -x -C "$repo_root" -f "$archive"
    fi
    ;;
*)
    send_tree | run_container test "$@"
    ;;
esac
