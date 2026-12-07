#!/bin/bash
# shellcheck disable=SC2154 # databases.ts puts compose, service, dump_dir, data_dirs and engine_script in front
in_db() { "${compose[@]}" exec -T "$service" sh -c "$engine_script" sh "$@"; }
tmp_dir="$dump_dir.tmp"
umask 077
rm -rf -- "$tmp_dir"
trap 'rm -rf -- "$tmp_dir"' EXIT
mkdir -p -- "$tmp_dir"
in_db list </dev/null >"$tmp_dir/files"
test -s "$tmp_dir/files"
while IFS= read -r file; do
  case "$file" in
    '' | [.-]* | *[!A-Za-z0-9_.-]*) echo "unsupported database name: $file" >&2; exit 1 ;;
  esac
  in_db dump "$file" </dev/null >"$tmp_dir/$file"
  test -s "$tmp_dir/$file"
done <"$tmp_dir/files"
# A new host needs the owner of bind-mounted data directories.
while IFS= read -r dir; do
  if [ -d "$dir" ]; then echo "$(stat -c '%u:%g %a' -- "$dir") $dir"; fi
done <<<"$data_dirs" >"$tmp_dir/owners"
rm -rf -- "$dump_dir"
mv -- "$tmp_dir" "$dump_dir"
