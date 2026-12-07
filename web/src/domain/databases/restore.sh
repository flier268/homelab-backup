#!/bin/bash
# shellcheck disable=SC2154 # databases.ts puts compose, service, dump_dir and engine_script in front
in_db() { "${compose[@]}" exec -T "$service" sh -c "$engine_script" sh "$@"; }
test -s "$dump_dir/files"
while IFS= read -r file; do test -s "$dump_dir/$file"; done <"$dump_dir/files"
while read -r owner mode dir; do
  if [ ! -e "$dir" ]; then
    mkdir -p -- "$dir"
    chown "$owner" -- "$dir"
    chmod "$mode" -- "$dir"
  fi
done <"$dump_dir/owners"
"${compose[@]}" up -d --no-deps "$service"
in_db wait </dev/null
while IFS= read -r file; do
  echo "restoring $file"
  in_db restore "$file" <"$dump_dir/$file"
done <"$dump_dir/files"
