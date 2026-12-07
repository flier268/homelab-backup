#!/bin/sh
# Runs inside the database container: list | dump NAME | wait | restore NAME
set -eu
SQLCMDPASSWORD=${MSSQL_SA_PASSWORD:-${SA_PASSWORD:-}}
export SQLCMDPASSWORD
# tools18 encrypts by default; -C accepts the server's own certificate.
if [ -x /opt/mssql-tools18/bin/sqlcmd ]; then
  sql() { /opt/mssql-tools18/bin/sqlcmd -C -S localhost -U sa -b -x "$@"; }
else
  sql() { /opt/mssql-tools/bin/sqlcmd -S localhost -U sa -b -x "$@"; }
fi
file=${2:-}
db=${file%.bak}
if [ "$1" = dump ] || [ "$1" = restore ]; then
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
fi
case "$1" in
  list)
    echo logins.sql
    names=$(sql -h -1 -W -w 8000 -Q "SET NOCOUNT ON; SELECT name + '.bak' FROM sys.databases WHERE database_id > 4 AND source_database_id IS NULL ORDER BY name")
    printf '%s\n' "$names" | sed '/^[[:space:]]*$/d'
    ;;
  dump)
    if [ "$file" = logins.sql ]; then
      echo '-- logins'
      sql -h -1 -W -w 8000 -Q "SET NOCOUNT ON; SELECT 'IF SUSER_ID(N' + QUOTENAME(name, '''') + ') IS NULL CREATE LOGIN ' + QUOTENAME(name) + ' WITH PASSWORD = ' + CONVERT(nvarchar(600), password_hash, 1) + ' HASHED, SID = ' + CONVERT(nvarchar(200), sid, 1) + ', CHECK_POLICY = OFF;' FROM sys.sql_logins WHERE name <> 'sa' AND name NOT LIKE '##%'"
      exit
    fi
    sql -Q "BACKUP DATABASE [$db] TO DISK = N'$work/db.bak' WITH COPY_ONLY, FORMAT, CHECKSUM" >&2
    cat "$work/db.bak"
    ;;
  wait)
    i=0
    until sql -l 3 -Q 'SELECT 1' >/dev/null 2>&1; do
      i=$((i + 1))
      [ "$i" -lt 300 ] || exit 1
      sleep 1
    done
    ;;
  restore)
    cat >"$work/input"
    if [ "$file" = logins.sql ]; then
      sql -i "$work/input"
      exit
    fi
    sql -Q "IF DATABASEPROPERTYEX(N'$db', 'Status') = 'ONLINE' ALTER DATABASE [$db] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; RESTORE DATABASE [$db] FROM DISK = N'$work/input' WITH REPLACE, CHECKSUM; ALTER DATABASE [$db] SET MULTI_USER;"
    ;;
esac
