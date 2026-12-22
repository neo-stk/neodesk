#!/usr/bin/env bash
# The command line's sign-in in Docker (#604): `neodesk login` in the
# container is kept in the volume neodesk-cli, so it survives the
# container being made new (an update, the move to PostgreSQL) and
# `docker compose down` followed by `up`. Root owns it, readable by root
# only; another user's sign-in is saved with a note that it won't last.
# The Docker manager's backup does not take it.
#
#   NEODESK_IMAGE_TAG=local bash scripts/test-docker-cli-signin.sh
#
# The image ghcr.io/neo-stk/neodesk:$NEODESK_IMAGE_TAG has to be there
# (scripts/build-test-image.sh). It runs install/docker-compose.quick.single.yml
# with its container and volume names; NEODESK_TEST_OVERRIDE names a
# compose file read after it, for other names and ports on a machine that
# runs NeoDesk already.
set -euo pipefail

SCRIPT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export NEODESK_IMAGE_TAG="${NEODESK_IMAGE_TAG:-local}"
ADMIN_PASSWORD="CliSignin-$(openssl rand -hex 8)"
export ADMIN_PASSWORD
export RELAY_SERVERS=127.0.0.1
export NEODESK_CONSOLE_BIND="${NEODESK_CONSOLE_BIND:-}"

fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}

WORK=$(mktemp -d)
cp "$SCRIPT_ROOT/install/docker-compose.quick.single.yml" "$WORK/docker-compose.yml"
files=(-f "$WORK/docker-compose.yml")
if [ -n "${NEODESK_TEST_OVERRIDE:-}" ]; then files+=(-f "$NEODESK_TEST_OVERRIDE"); fi
dc() { docker compose --project-directory "$WORK" "${files[@]}" "$@"; }

cleanup() {
    dc --profile postgres down -v --remove-orphans >/dev/null 2>&1 || true
    rm -rf "$WORK"
}
trap cleanup EXIT

config=$(dc config --format json)
CONTAINER=$(jq -r '.services.neodesk.container_name' <<< "$config")
DATA_VOLUME=$(jq -r '.volumes["neodesk-data"].name' <<< "$config")
CONSOLE_VOLUME=$(jq -r '.volumes["console-data"].name' <<< "$config")

echo "== start"
dc up -d --wait --pull never >/dev/null 2>&1 || { dc logs --tail 80 neodesk >&2; fail "the stack did not start"; }
console="http://$(dc port neodesk 3375 | sed 's/^0\.0\.0\.0/127.0.0.1/; s/^\[::\]/127.0.0.1/')"

# make_token: a new API token of the admin, made in the console
make_token() {
    local jar="$WORK/cookies" csrf
    curl -sf -c "$jar" -b "$jar" -o /dev/null --retry 20 --retry-delay 2 --retry-connrefused "$console/api/auth/login-page" \
        || fail "no login page at $console"
    csrf=$(awk '$6 ~ /^__csrf/ { print $7 }' "$jar" | head -n 1 | sed 's/%7C.*//; s/|.*//')
    jq -n --arg p "$ADMIN_PASSWORD" '{username: "admin", password: $p}' > "$WORK/login.json"
    curl -sf -c "$jar" -b "$jar" -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
        --data @"$WORK/login.json" -o /dev/null "$console/api/auth/login" || fail "the admin could not sign in"
    curl -sf -c "$jar" -b "$jar" -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
        --data '{"name":"cli sign-in test","permissions":["device.view"],"expires_in_days":1}' \
        -o "$WORK/token.json" "$console/api/panel/api-tokens" || fail "the console made no token"
    jq -r '.token // .data.token' "$WORK/token.json" > "$WORK/token"
    rm -f "$WORK/login.json" "$WORK/token.json" "$jar"
    grep -q '^ndt_' "$WORK/token" || fail "the console's answer has no token"
}
make_token
TOKEN=$(cat "$WORK/token")

# signed_in WHEN: the command line in the container, as root, still has
# its sign-in
signed_in() {
    local out
    out=$(docker exec "$CONTAINER" neodesk whoami 2>&1) || fail "$1: the command line is not signed in: $out"
    grep -q '^Account: *admin' <<< "$out" || fail "$1: whoami says: $out"
}

echo "== sign in as root, the default user of docker exec"
err=$(docker exec -i "$CONTAINER" neodesk login --url http://127.0.0.1:3375 < "$WORK/token" 2>&1 >/dev/null) \
    || fail "login as root failed: $err"
[ -z "$err" ] || fail "login on the volume printed a note: $err"
signed_in "after the login"
perms=$(docker exec "$CONTAINER" stat -c '%a %U' /root/.config/neodesk /root/.config/neodesk/config.json | tr '\n' ' ')
[ "$perms" = "700 root 600 root " ] || fail "the sign-in's folder and file are: $perms"
docker exec -u neodesk "$CONTAINER" sh -c 'cat /root/.config/neodesk/config.json' >/dev/null 2>&1 \
    && fail "the neodesk user can read root's sign-in"

echo "== another user's sign-in says it won't last"
err=$(docker exec -i -u neodesk "$CONTAINER" neodesk login --url http://127.0.0.1:3375 < "$WORK/token" 2>&1 >/dev/null) \
    || fail "login as neodesk failed: $err"
grep -q 'Sign in as root instead' <<< "$err" || fail "login as neodesk does not say to sign in as root: $err"

echo "== the container is made new, as at an update"
dc up -d --force-recreate --wait >/dev/null 2>&1 || fail "the container did not start again"
signed_in "after the container was made new"

echo "== docker compose down, then up"
dc down >/dev/null 2>&1
dc up -d --wait >/dev/null 2>&1 || fail "the stack did not start after down"
signed_in "after down and up"

echo "== the Docker manager's backup has no token"
mkdir -p "$WORK/install"
cp "$WORK/docker-compose.yml" "$WORK/install/docker-compose.yml"
archive=$(NEODESK_DOCKER_SOURCED=1 NEODESK_DIR="$WORK/install" bash -c '
    source "$1"
    CONTAINER=$2 DATA_VOLUME=$3 CONSOLE_VOLUME=$4
    backup_volumes' _ "$SCRIPT_ROOT/install/neodesk-docker.sh" "$CONTAINER" "$DATA_VOLUME" "$CONSOLE_VOLUME") \
    || fail "the backup failed"
[ -s "$archive" ] || fail "no backup archive: $archive"
# The archive's files belong to the container's users, so a container
# unpacks and searches it
found=$(docker run --rm --entrypoint sh -v "$(dirname "$archive"):/in:ro" "ghcr.io/neo-stk/neodesk:$NEODESK_IMAGE_TAG" -c '
    mkdir /tmp/r && tar xzf "/in/$1" -C /tmp/r || exit 2
    [ -f /tmp/r/neodesk/db_v2.sqlite3 ] || exit 3
    find /tmp/r -name config.json -path "*neodesk*" -print
    grep -rlF "$2" /tmp/r || true' _ "$(basename "$archive")" "$TOKEN") \
    || fail "the backup archive could not be read, or has no database (exit $?)"
[ -z "$found" ] || fail "the backup holds the sign-in: $found"
if grep -rlF "$TOKEN" "$(dirname "$archive")"; then fail "a file next to the backup holds the token"; fi

echo "Docker sign-in checks passed"
