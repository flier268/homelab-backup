#!/bin/sh
# Runs inside the Redis or Valkey container: writes dump.rdb to the data
# directory, which is backed up as a normal source.
set -eu
cli=$(command -v valkey-cli || command -v redis-cli)
REDISCLI_AUTH=${REDISCLI_AUTH:-${VALKEY_PASSWORD:-${REDIS_PASSWORD:-}}}
if [ -n "$REDISCLI_AUTH" ]; then export REDISCLI_AUTH; else unset REDISCLI_AUTH; fi
reply=$("$cli" BGSAVE 2>&1)
case "$reply" in
  *"saving started"* | *"already in progress"*) ;;
  *) echo "BGSAVE: $reply" >&2; exit 1 ;;
esac
while info=$("$cli" INFO persistence); do
  case "$info" in
    *rdb_bgsave_in_progress:1*) sleep 1 ;;
    *rdb_last_bgsave_status:ok*) exit 0 ;;
    *) break ;;
  esac
done
echo 'BGSAVE failed' >&2
exit 1
