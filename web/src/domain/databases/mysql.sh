#!/bin/sh
# Runs inside the database container: list | dump NAME | wait | restore NAME
# Serves MySQL and MariaDB.
set -eu
secret() { if [ -n "$1" ]; then printf %s "$1"; elif [ -n "$2" ]; then cat "$2"; fi; }
tool() { command -v "$1" || command -v "$2"; }
client=$(tool mariadb mysql)
user=root
MYSQL_PWD=$(secret "${MARIADB_ROOT_PASSWORD:-${MYSQL_ROOT_PASSWORD:-}}" "${MARIADB_ROOT_PASSWORD_FILE:-${MYSQL_ROOT_PASSWORD_FILE:-}}")
if [ -z "$MYSQL_PWD" ] && [ -n "${MARIADB_RANDOM_ROOT_PASSWORD:-${MYSQL_RANDOM_ROOT_PASSWORD:-}}" ]; then
  # Nobody knows the root password: use the application account.
  user=$(secret "${MARIADB_USER:-${MYSQL_USER:-}}" "${MARIADB_USER_FILE:-${MYSQL_USER_FILE:-}}")
  MYSQL_PWD=$(secret "${MARIADB_PASSWORD:-${MYSQL_PASSWORD:-}}" "${MARIADB_PASSWORD_FILE:-${MYSQL_PASSWORD_FILE:-}}")
fi
export MYSQL_PWD
query() { "$client" -u"$user" --default-character-set=utf8mb4 -NBr -e "$1"; }
import() { "$client" -u"$user" --default-character-set=utf8mb4 --max-allowed-packet=1G "$@"; }
file=${2:-}
case "$1" in
  list)
    # Views need their definers and those accounts' grants, while grants on
    # single tables need the tables: grants run before and after the data.
    if [ "$user" = root ]; then printf '%s\n' users.sql grants.sql; fi
    echo databases.sql
    if [ "$user" = root ]; then echo grants.sql; fi
    ;;
  dump)
    if [ "$file" = databases.sql ]; then
      names=$(query "SELECT schema_name FROM information_schema.schemata WHERE LOWER(schema_name) NOT IN ('information_schema', 'performance_schema', 'mysql', 'sys') AND schema_name NOT LIKE '#mysql50#%'")
      if [ -z "$names" ]; then echo '-- no databases'; exit; fi
      dump=$(tool mariadb-dump mysqldump)
      gtid=
      if "$dump" --help 2>/dev/null | grep -q set-gtid-purged; then gtid=--set-gtid-purged=OFF; fi
      IFS='
'
      set -f
      # shellcheck disable=SC2086 # one argument per line
      exec "$dump" -u"$user" --default-character-set=utf8mb4 --single-transaction --quick --max-allowed-packet=1G \
        --routines --events --triggers --hex-blob --no-tablespaces $gtid \
        --add-drop-database --databases $names
    fi
    # Accounts other than the ones the image manages itself.
    echo '-- accounts'
    accounts=$(query "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE user NOT IN ('', 'root', 'healthcheck', 'mariadb.sys') AND user NOT LIKE 'mysql.%' AND host <> ''")
    if [ -z "$accounts" ]; then exit; fi
    while IFS= read -r account; do
      if [ "$file" = users.sql ]; then
        echo "DROP USER IF EXISTS $account;"
        lines=$(query "/*!80017 SET print_identified_with_as_hex = ON */; SHOW CREATE USER $account" </dev/null)
      else
        lines=$(query "SHOW GRANTS FOR $account" </dev/null)
      fi
      printf '%s\n' "$lines" | sed 's/$/;/'
    done <<END
$accounts
END
    ;;
  wait)
    # The temporary server of a first start has no TCP listener.
    admin=$(tool mariadb-admin mysqladmin)
    i=0
    until "$admin" -u"$user" -h127.0.0.1 --silent ping >/dev/null 2>&1; do
      i=$((i + 1))
      [ "$i" -lt 300 ] || exit 1
      sleep 1
    done
    ;;
  restore)
    if [ "$file" != databases.sql ]; then
      import --force || echo "WARNING: some statements of $file failed (grants are applied again after the data)" >&2
    elif [ "$user" = root ]; then
      # A row's INSERT can be larger than the row was when it was written.
      packet=$(query 'SELECT @@GLOBAL.max_allowed_packet' </dev/null)
      query 'SET GLOBAL max_allowed_packet = 1073741824' </dev/null
      status=0
      import || status=$?
      query "SET GLOBAL max_allowed_packet = $packet" </dev/null
      exit "$status"
    else
      import
    fi
    ;;
esac
