#!/bin/sh
# Runs inside the database container: list | dump NAME | wait | restore NAME
set -eu
secret() { if [ -n "$1" ]; then printf %s "$1"; elif [ -n "$2" ]; then cat "$2"; fi; }
PGUSER=$(secret "${POSTGRES_USER:-}" "${POSTGRES_USER_FILE:-}")
PGUSER=${PGUSER:-postgres}
PGPASSWORD=$(secret "${POSTGRES_PASSWORD:-}" "${POSTGRES_PASSWORD_FILE:-}")
export PGUSER PGPASSWORD
file=${2:-}
case "$1" in
  list)
    echo globals.sql
    psql -XAtq -v ON_ERROR_STOP=1 -d template1 -c "SELECT datname || '.dump' FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY 1"
    ;;
  dump)
    if [ "$file" = globals.sql ]; then exec pg_dumpall --globals-only; fi
    exec pg_dump --format=custom --dbname="${file%.dump}"
    ;;
  wait)
    # The temporary server of a first start has no TCP listener.
    i=0
    until pg_isready -q -h 127.0.0.1 -d template1; do
      i=$((i + 1))
      [ "$i" -lt 300 ] || exit 1
      sleep 1
    done
    ;;
  restore)
    if [ "$file" = globals.sql ]; then
      # Existing roles report "already exists"; their settings still apply.
      exec psql -Xq -d template1 -o /dev/null
    fi
    db=${file%.dump}
    # --force needs PostgreSQL 13.
    dropdb --if-exists --force --maintenance-db=template1 "$db" 2>/dev/null ||
      dropdb --if-exists --maintenance-db=template1 "$db"
    exec pg_restore --create --exit-on-error --dbname=template1
    ;;
esac
