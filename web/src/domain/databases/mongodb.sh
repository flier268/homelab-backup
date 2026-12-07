#!/bin/sh
# Runs inside the database container: list | dump NAME | wait | restore NAME
set -eu
secret() { if [ -n "$1" ]; then printf %s "$1"; elif [ -n "$2" ]; then cat "$2"; fi; }
user=$(secret "${MONGO_INITDB_ROOT_USERNAME:-}" "${MONGO_INITDB_ROOT_USERNAME_FILE:-}")
password=$(secret "${MONGO_INITDB_ROOT_PASSWORD:-}" "${MONGO_INITDB_ROOT_PASSWORD_FILE:-}")
# run TOOL ARG...: the password goes through a private file, not argv.
run() {
  if [ -z "$user" ]; then "$@"; return; fi
  config=$(mktemp)
  trap 'rm -f "$config"' EXIT
  printf "password: '%s'\n" "$(printf %s "$password" | sed "s/'/''/g")" >"$config"
  "$@" --config="$config" --username="$user" --authenticationDatabase=admin
}
case "$1" in
  list) echo all.archive ;;
  dump) run mongodump --archive ;;
  wait)
    # The temporary server of a first start only listens on 127.0.0.1.
    shell=$(command -v mongosh || command -v mongo)
    i=0
    until "$shell" --quiet --host "$(hostname)" --eval 'quit(db.isMaster().ismaster ? 0 : 1)' >/dev/null 2>&1; do
      i=$((i + 1))
      [ "$i" -lt 300 ] || exit 1
      sleep 1
    done
    ;;
  restore) run mongorestore --drop --stopOnError --nsExclude='config.*' --archive ;;
esac
