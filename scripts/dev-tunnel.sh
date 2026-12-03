#!/usr/bin/env bash
# Forward the dev backend's ports (scripts/dev-backend.sh) from a remote
# Docker host to this machine: 8765 (web server) and 2345 (Delve).
#
#   scripts/dev-tunnel.sh
#
# The host comes from the current Docker context (an ssh:// endpoint). With
# a local Docker there is nothing to forward. Runs until stopped.
set -euo pipefail

host=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
case "$host" in
ssh://*)
  echo "forwarding 127.0.0.1:${HB_DEV_PORT:-8765} and 127.0.0.1:${HB_DEV_DLV_PORT:-2345} from the Docker host"
  exec ssh -N -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 \
    -L "${HB_DEV_PORT:-8765}:127.0.0.1:${HB_DEV_PORT:-8765}" \
    -L "${HB_DEV_DLV_PORT:-2345}:127.0.0.1:${HB_DEV_DLV_PORT:-2345}" "$host"
  ;;
*)
  echo "Docker is not reached over SSH ($host); no tunnel needed"
  ;;
esac
