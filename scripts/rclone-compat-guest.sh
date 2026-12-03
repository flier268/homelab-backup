#!/bin/sh
# Runs inside the rclone image for scripts/rclone-compat.sh: starts the web
# UI and drives the rclone wizard API with curl.
set -eu

fail() {
	echo "FAIL: $*" >&2
	echo "--- web log" >&2
	cat /tmp/web.log >&2 || true
	exit 1
}

apk add --quiet curl jq >/dev/null
rclone version | head -n 1

mkdir -p /etc/homelab-backup/rclone /etc/homelab-backup-web
chmod 700 /etc/homelab-backup /etc/homelab-backup/rclone /etc/homelab-backup-web
mkdir -p /srv/stacks
printf 'version: 1\nhost_id: compat\nrepository: rclone:nas:restic\nrclone_config: /etc/homelab-backup/rclone/rclone.conf\n' >/etc/homelab-backup/config.yaml
chmod 600 /etc/homelab-backup/config.yaml
echo 'correct horse battery' | backupctl web passwd --stdin >/dev/null
backupctl web serve --task-backend=child >/tmp/web.log 2>&1 &
base=http://127.0.0.1:8765
for _ in $(seq 1 50); do
	curl -fs "$base/api/healthz" >/dev/null 2>&1 && break
	sleep 0.2
done

csrf=$(curl -fs -c /tmp/jar -H 'Content-Type: application/json' -d '{"password":"correct horse battery"}' "$base/api/login" | jq -r .csrf)
[ -n "$csrf" ] || fail "cannot sign in"

# api ARGS...: an authenticated request; prints the body, then the status
# on its own last line.
api() {
	curl -s -b /tmp/jar -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' -w '\n%{http_code}' "$@"
}
body() { sed '$d'; }
code() { tail -n 1; }

# answer STEP RESULT: answers the step's question.
answer() {
	api -d "$(printf '%s' "$1" | jq -c --arg r "$2" '{state: .state, result: $r}')" "$base/api/rclone/wizard/answer"
}

providers=$(api "$base/api/rclone/providers")
[ "$(echo "$providers" | code)" = 200 ] || fail "providers: $providers"
for want in sftp onedrive drive s3; do
	echo "$providers" | body | jq -e --arg n "$want" 'any(.[]; .name == $n)' >/dev/null || fail "provider $want missing"
done
echo "ok: providers"

# sftp: every question, a password among them.
res=$(api -d '{"name":"nas","backend":"sftp"}' "$base/api/rclone/wizard")
if [ "$(echo "$res" | code)" = 503 ] && echo "$res" | grep -q '1.56 or later'; then
	echo "ok: this rclone is too old for the wizard and is refused"
	echo "PASS (refusal only)"
	exit 0
fi
[ "$(echo "$res" | code)" = 200 ] || fail "start sftp: $res"
step=$(echo "$res" | body)
asked=""
for _ in $(seq 1 60); do
	[ "$(echo "$step" | jq -r .done)" = true ] && break
	q=$(echo "$step" | jq -r .question.name)
	asked="$asked $q"
	case $q in
	host) a=nas.example ;;
	user) a=backup ;;
	pass)
		[ "$(echo "$step" | jq -r .question.password)" = true ] || fail "pass is not a password question"
		a='pw 123'
		;;
	*) a=$(echo "$step" | jq -r .question.default) ;;
	esac
	res=$(answer "$step" "$a")
	[ "$(echo "$res" | code)" = 200 ] || fail "answer $q: $res"
	step=$(echo "$res" | body)
	err=$(echo "$step" | jq -r .error)
	[ -z "$err" ] || fail "rclone rejected $q: $err"
done
[ "$(echo "$step" | jq -r .done)" = true ] || fail "sftp never finished; asked:$asked"
for q in host user pass; do
	case " $asked " in *" $q "*) ;; *) fail "sftp did not ask $q (asked:$asked)" ;; esac
done
version=$(api "$base/api/storage" | body | jq -r .rclone_config.version)
res=$(api -X POST -H "If-Match: \"$version\"" "$base/api/rclone/wizard/finish")
[ "$(echo "$res" | code)" = 200 ] || fail "finish: $res"
conf=/etc/homelab-backup/rclone/rclone.conf
grep -qx 'host = nas.example' "$conf" || fail "host not written: $(cat "$conf")"
grep -q '^pass = pw 123$' "$conf" && fail "the password was written in the clear"
[ "$(rclone reveal -- "$(sed -n 's/^pass = //p' "$conf")")" = 'pw 123' ] || fail "the password does not reveal"
echo "ok: sftp remote written, password obscured"

# OneDrive: up to a real login link, then an invalid code.
res=$(api -d '{"name":"od","backend":"onedrive"}' "$base/api/rclone/wizard")
[ "$(echo "$res" | code)" = 200 ] || fail "start onedrive: $res"
step=$(echo "$res" | body)
for _ in $(seq 1 30); do
	[ "$(echo "$step" | jq -r .question.name)" = config_token ] && break
	[ "$(echo "$step" | jq -r .done)" = true ] && fail "onedrive finished without a login"
	res=$(answer "$step" "$(echo "$step" | jq -r .question.default)")
	[ "$(echo "$res" | code)" = 200 ] || fail "onedrive answer: $res"
	step=$(echo "$res" | body)
done
login=$(echo "$step" | jq -r .login_url)
callback=$(echo "$step" | jq -r .callback_url)
case $login in https://login.microsoftonline.com/*) ;; *) fail "no Microsoft login link: $step" ;; esac
case $callback in http://localhost:* | http://127.0.0.1:*) ;; *) fail "callback $callback" ;; esac
echo "ok: login link, callback $callback"
state=$(printf '%s' "$login" | sed 's/.*[?&]state=\([^&]*\).*/\1/')
res=$(api -d "$(jq -nc --arg u "${callback}?state=${state}&code=compat-invalid-code" '{url: $u}')" "$base/api/rclone/wizard/callback")
[ "$(echo "$res" | code)" = 502 ] || fail "invalid code: $res"
# The wording depends on the rclone release ("invalid_grant", "AADSTS…",
# or "cannot fetch token: 400 Bad Request" before 1.65).
echo "$res" | body | grep -q 'failed to get token' || fail "Microsoft did not see the code: $res"
step=$(api "$base/api/rclone/wizard" | body)
[ "$(echo "$step" | jq -r '.login_url != null')" = true ] || fail "no new login link after a failed login: $step"
echo "ok: the redirect reached rclone (Microsoft rejected the invalid code); a new login link is ready"

[ "$(api -X DELETE "$base/api/rclone/wizard" | code)" = 204 ] || fail "cancel"
sleep 1
if pgrep -f 'rclone (rcd|authorize)' >/dev/null; then fail "rclone processes left after cancel"; fi
[ ! -e /var/lib/homelab-backup/web/rclone-wizard ] || fail "scratch directory left after cancel"
echo "ok: cancel stops rclone"
echo "PASS"
