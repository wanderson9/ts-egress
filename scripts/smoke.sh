#!/bin/sh
# Exercise a fresh installation and the documented restore path without
# publishing a public port, using an existing volume or joining a tailnet.
set -eu
umask 077
work=$(mktemp -d)
project="ts-egress-smoke-$(basename "$work" | tr -cd '[:alnum:]' | tr '[:upper:]' '[:lower:]')"
name="$project-app"
cookie="$work/cookie"
override="$work/override.yaml"
printf 'services:\n  ts-egress:\n    image: ts-egress:%s\n' "$project" > "$override"

smoke_compose() {
    compose_project=$1
    shift
    # COMPOSE may be either "docker compose" or the standalone "docker-compose".
    # shellcheck disable=SC2086
    ${COMPOSE:-docker compose} -p "$compose_project" -f compose.yaml -f "$override" "$@"
}

cleanup_smoke() {
    docker rm -f "$name" "$name-restore" >/dev/null 2>&1 || :
    smoke_compose "$project-restore" down --volumes --remove-orphans || :
    smoke_compose "$project" down --volumes --remove-orphans || :
    docker image rm --no-prune "ts-egress:$project" >/dev/null 2>&1 || :
    rm -f "$override" "$cookie" "$work/state.tgz" "$work/state.tgz.manifest.json" \
        "$work/check.log" "$work/verified.json" "$work/recovery.log"
    rmdir "$work"
}
trap cleanup_smoke EXIT
trap 'exit 1' HUP INT TERM

smoke_compose "$project" config --quiet
smoke_compose "$project" build "$@"
start_smoke() {
    smoke_compose "$1" run -d --name "$2" \
        -p 127.0.0.1::8080 -p 127.0.0.1::80 -p 127.0.0.1::443 ts-egress
}
wait_for_console() {
    port=$(docker port "$1" 8080/tcp | sed 's/.*://')
    origin="http://127.0.0.1:$port"
    for _ in $(seq 1 30); do
        if curl --max-time 2 -fs "$origin/api/setup/session" | grep -q "\"claimed\":$2"; then
            return
        fi
        sleep 1
    done
    echo "Setup console did not report the expected claim state" >&2
    exit 1
}
expect_http() {
    expected=$1
    path=$2
    shift 2
    actual=$(curl --max-time 10 -sS -o /dev/null -w '%{http_code}' "$@" "$origin$path")
    if [ "$actual" != "$expected" ]; then
        echo "Expected HTTP $expected on $path, got $actual" >&2
        exit 1
    fi
}
post_setup() {
    expect_http "$1" "/api/setup/$2" -H 'Content-Type: application/json' \
        -H "Origin: $origin" -H 'X-TS-Egress: 1' --data-binary @- --cookie-jar "$cookie"
}

echo "Checking isolated startup and setup token rotation"
start_smoke "$project" "$name"
wait_for_console "$name" false
test "$(docker exec "$name" id -u)" = 10001
docker exec "$name" test -s /usr/share/doc/ts-egress/LICENSE
docker exec "$name" grep -qF 'tailscale.com (LICENSE)' /usr/share/doc/ts-egress/THIRD_PARTY_NOTICES.txt
docker exec "$name" grep -qF 'react (LICENSE)' /usr/share/doc/ts-egress/THIRD_PARTY_NOTICES.txt
docker exec "$name" grep -Eq '^CapEff:[[:space:]]+0+$' /proc/self/status
test "$(docker exec "$name" stat -c %a /data)" = 700
test "$(docker exec "$name" stat -c %a /data/setup-token)" = 600
expect_http 403 /api/setup/session -H 'Host: setup.example.test'
expect_http 403 /api/setup/session -H 'Sec-Fetch-Site: cross-site'
expect_http 401 /api/setup/status
printf '%s' '{"password":"smoke-test-password"}' | post_setup 403 claim
old=$(docker exec "$name" cat /data/setup-token)
test -n "$old"
docker restart "$name" >/dev/null
wait_for_console "$name" false
token=$(docker exec "$name" cat /data/setup-token)
test -n "$token" && test "$token" != "$old" || exit 1
if docker logs "$name" 2>&1 | grep -qF -e "$token" -e "$old"; then
    echo "Setup token appeared in logs" >&2
    exit 1
fi
printf '{"password":"smoke-test-password","setupToken":"%s"}' "$old" | post_setup 403 claim
sleep 1
printf '{"password":"smoke-test-password","setupToken":"%s"}' "$token" | post_setup 204 claim
unset token old
docker exec "$name" test ! -e /data/setup-token
test "$(docker exec "$name" stat -c %a /data/settings.json)" = 600
expect_http 200 /api/setup/status --cookie "$cookie"
expect_http 403 /api/setup/status --cookie "$cookie" -H 'Origin: https://other.example.test'
expect_http 403 /api/routes --cookie "$cookie"
public_port=$(docker port "$name" 80/tcp | sed 's/.*://')
test "$(curl --max-time 10 -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:$public_port/api/routes")" = 404

echo "Checking exclusive state lock, password and session persistence"
if printf 'new-smoke-test-password\n' | smoke_compose "$project" run --rm --no-deps -T ts-egress \
    -state-dir /data -recover-admin >"$work/recovery.log" 2>&1; then
    echo "Recovered the administrator while the gateway was running" >&2
    exit 1
fi
grep -q 'cannot lock state directory' "$work/recovery.log"
docker restart "$name" >/dev/null
wait_for_console "$name" true
expect_http 401 /api/setup/status --cookie "$cookie"
printf '%s' '{"password":"wrong-password"}' | post_setup 403 login
sleep 1
printf '%s' '{"password":"smoke-test-password"}' | post_setup 204 login

echo "Checking stopped backup, integrity, empty restore and offline recovery"
state_archive() {
    COMPOSE_FILE="$PWD/compose.yaml:$override" COMPOSE_PROJECT_NAME="$1" \
        python3 scripts/state-archive.py "$2" "$work/state.tgz"
}
reject_archive() {
    if state_archive "$1" "$2" >"$work/check.log" 2>&1; then
        echo "Unexpected $2 success for $1" >&2
        exit 1
    fi
    grep -qF "$3" "$work/check.log" || { cat "$work/check.log" >&2; exit 1; }
}
reject_archive "$project" backup "Stop all containers"
docker stop "$name" >/dev/null
smoke_compose "$project-restore" run --rm --no-deps -T --entrypoint true ts-egress
reject_archive "$project-restore" backup "Missing claimed settings.json"
test ! -e "$work/state.tgz"
state_archive "$project" backup
mv "$work/state.tgz.manifest.json" "$work/verified.json"
printf '{"files":{},"sha256":"incorrect"}' > "$work/state.tgz.manifest.json"
reject_archive "$project-restore" restore "differs from the manifest"
mv "$work/verified.json" "$work/state.tgz.manifest.json"
state_archive "$project-restore" restore
reject_archive "$project-restore" restore "Restore volume is not empty"
start_smoke "$project-restore" "$name-restore"
wait_for_console "$name-restore" true
printf '%s' '{"password":"smoke-test-password"}' | post_setup 204 login
docker stop "$name-restore" >/dev/null
printf 'new-smoke-test-password\n' | smoke_compose "$project-restore" run --rm --no-deps -T ts-egress \
    -state-dir /data -recover-admin
docker start "$name-restore" >/dev/null
wait_for_console "$name-restore" true
expect_http 401 /api/setup/status --cookie "$cookie"
printf '%s' '{"password":"smoke-test-password"}' | post_setup 403 login
sleep 1
printf '%s' '{"password":"new-smoke-test-password"}' | post_setup 204 login
expect_http 200 /api/setup/status --cookie "$cookie"
echo "Container checks passed"
