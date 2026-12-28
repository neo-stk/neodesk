#!/usr/bin/env bash
# The line for Linux under Add a computer, as a person runs it (#1477): a
# server from the image of this checkout, an invite made in its console, and
# the line on clean systems with systemd, in containers side by side. Every
# one has to join and show up online in the console, and the system's folders
# stay as they were. The line runs once more over folders of another owner,
# for the Companion and for NeoDesk Desktop. Debian and Ubuntu have no package
# lists yet, as a new computer, and get NeoDesk Desktop on a clean system of
# its own too. The server fetches the newest
# releases itself, so an archive the script can't install fails here too.
#
#   NEODESK_IMAGE_TAG=local bash scripts/test-one-line-install.sh [image ...]
#
# The image ghcr.io/neo-stk/neodesk:$NEODESK_IMAGE_TAG has to be there
# (scripts/build-test-image.sh). It runs install/docker-compose.quick.single.yml
# with its container and volume names; NEODESK_TEST_OVERRIDE names a compose
# file read after it, for other names on a machine that runs NeoDesk already.
# NEODESK_GITHUB_TOKEN raises GitHub's limit for the server's requests.
set -euo pipefail

SCRIPT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [ $# -gt 0 ]; then systems=("$@"); else systems=(debian:stable fedora:latest opensuse/leap:latest); fi
export NEODESK_IMAGE_TAG="${NEODESK_IMAGE_TAG:-local}"
ADMIN_PASSWORD="OneLine-$(openssl rand -hex 8)"
export ADMIN_PASSWORD
# The clean systems are in the server's network and know it by its name.
# Each has an address of its own, as the limit for codes counts by address.
export RELAY_SERVERS=neodesk
CONSOLE=http://neodesk:3375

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
    docker ps -aq --filter label=neodesk-one-line-install | xargs -r docker rm -f >/dev/null 2>&1 || true
    dc down -v --remove-orphans >/dev/null 2>&1 || true
    rm -rf "$WORK"
}
trap cleanup EXIT

# api METHOD PATH [JSON]: a request to the console as the admin
api() {
    curl -sSf --connect-to neodesk:3375:127.0.0.1:3375 -c "$WORK/cookies" -b "$WORK/cookies" -X "$1" -H "X-CSRF-Token: ${CSRF:-}" -H 'Content-Type: application/json' \
        ${3:+--data "$3"} "$CONSOLE$2"
}

# system IMAGE NAME: a clean system with systemd, and what every installed
# one has and its container image lacks, but without apt's package lists
system() {
    local setup
    case "$1" in
        *debian*|*ubuntu*) setup='apt-get update && apt-get install -y systemd systemd-sysv sudo curl ca-certificates procps && rm -rf /var/lib/apt/lists/*' ;;
        *suse*) setup='zypper --non-interactive install --no-recommends systemd sudo curl tar gzip findutils procps' ;;
        *) setup='dnf install -y systemd sudo curl tar gzip findutils procps-ng util-linux' ;;
    esac
    printf 'FROM %s\nRUN %s\nCMD ["/sbin/init"]\n' "$1" "$setup" | docker build -q --pull -t "neodesk-one-line-install:$2" - >/dev/null
    docker run -d --name "$2" --hostname "$2" --network "$NETWORK" --add-host "neodesk:$ADDRESS" --label neodesk-one-line-install --privileged --tmpfs /run --tmpfs /tmp:exec \
        "neodesk-one-line-install:$2" >/dev/null
    for _ in $(seq 1 30); do
        # A container has units that can't start: "degraded" is fine
        case "$(docker exec "$2" systemctl is-system-running --wait 2>/dev/null)" in running | degraded) return 0 ;; esac
        sleep 1
    done
    return 1
}

# sign_in NAME: a person signs in to the computer. NeoDesk is online while
# someone is, or a login screen is up; a container has neither.
sign_in() {
    docker exec "$1" useradd -m person &&
        docker exec "$1" systemd-run --quiet --unit=person -p PAMName=login -p User=person sleep infinity
}

# online NAME: the computer is in the console, and online
online() {
    api GET /api/devices | jq -e --arg name "$1" 'any(.data.devices[]; .hostname == $name and .online)' >/dev/null
}

# folders NAME: the system's folders that the archive has files in, with
# owner, group and mode
folders() {
    docker exec -i "$1" sh -c 'while read -r f; do if [ -d "$f" ]; then stat -c "%n %U:%G %a" "$f"; fi; done' < "$WORK/folders"
}

# kept NAME FILE: they are as FILE has them, and all of them belong to root
kept() {
    folders "$1" > "$2.now"
    if grep -v ' root:root ' "$2.now"; then echo "these folders don't belong to root"; return 1; fi
    if grep -vxFf "$2.now" "$2"; then echo "the system's folders changed, they are now:"; cat "$2.now"; return 1; fi
    cp "$2.now" "$2"
    echo "the system's folders are as they were"
}

# run NAME LINE: what a person pastes
run() {
    echo "\$ $2"
    docker exec "$1" sh -c "$2" > "$WORK/$1.out" 2>&1 || { echo "the line ended with exit code $?:"; tail -n 40 "$WORK/$1.out"; return 1; }
    tail -n 6 "$WORK/$1.out"
}

# seen NAME: a person signs in, and the computer comes online in the console
seen() {
    sign_in "$1" || { echo "nobody could sign in to the clean system"; return 1; }
    for _ in $(seq 1 30); do
        if online "$1"; then break; fi
        sleep 2
    done
    online "$1" || { echo "joined, but not online in the console after a minute"; docker exec "$1" journalctl -u neodesk --no-pager -n 30; return 1; }
    echo "online in the console"
}

# try_desktop IMAGE NAME: the line of NeoDesk Desktop on a clean system
try_desktop() {
    system "$1" "$2" || { echo "the clean system did not start"; return 1; }
    run "$2" "$DESKTOP_LINE" && seen "$2"
}

# try IMAGE NAME: the line on a clean system, then once more over folders of
# another owner, then the same for NeoDesk Desktop. The server's Desktop rpm
# is Fedora's, which openSUSE can't install.
try() {
    local app lines=("$LINE")
    case "$1" in *suse*) ;; *) lines+=("$DESKTOP_LINE") ;; esac
    system "$1" "$2" || { echo "the clean system did not start"; return 1; }
    folders "$2" > "$WORK/$2.folders"
    run "$2" "$LINE" && kept "$2" "$WORK/$2.folders" || return 1
    seen "$2" || return 1
    for app in "${lines[@]}"; do
        folders "$2" | cut -d' ' -f1 | docker exec -i "$2" xargs chown nobody
        docker exec "$2" chown -R nobody /usr/share/neodesk
        run "$2" "$app" && kept "$2" "$WORK/$2.folders" || return 1
        if docker exec "$2" find /usr/share/neodesk /usr/bin/neodesk ! -user root | grep .; then echo "these files don't belong to root"; return 1; fi
    done
}

echo "== start the server"
dc up -d --wait --pull never >/dev/null 2>&1 || { dc logs --tail 80 neodesk >&2; fail "the server did not start"; }
read -r NETWORK ADDRESS < <(docker inspect -f '{{range $name, $net := .NetworkSettings.Networks}}{{$name}} {{println $net.IPAddress}}{{end}}' "$(dc ps -q neodesk)")
CSRF=$(api GET /api/auth/login-page | jq -r '.csrf_token // .csrfToken')
api POST /api/auth/login "$(jq -n --arg p "$ADMIN_PASSWORD" '{username: "admin", password: $p}')" >/dev/null || fail "the admin could not sign in"
CSRF=$(api GET /api/console/bootstrap | jq -r '.csrf_token // .csrfToken')
code=$(api POST /api/onboard/invites '{"name":"one-line install","uses":10,"lifetime_hours":1}' | jq -r '.link | split("/") | last')

echo "== wait for the release of NeoDesk Companion"
# Every 5 seconds: the limit for codes is 20 requests a minute
for _ in $(seq 1 24); do
    offer=$(api GET "/api/onboard/public/$code")
    version=$(jq -r 'first(.downloads[] | select(.os == "linux" and .app == "companion" and .format == "tar.gz") | .version) // empty' <<< "$offer")
    [ -z "$version" ] || break
    sleep 5
done
[ -n "$version" ] || { dc logs --tail 80 neodesk >&2; fail "the server offers no Companion for Linux: $(jq -c '.release_error, .downloads' <<< "$offer")"; }
LINE=$(jq -r .install_command <<< "$offer")
DESKTOP_LINE=$(api GET "/api/onboard/public/$code?app=desktop" | jq -r .install_command)
echo "NeoDesk Companion $version"
api GET "/api/onboard/public/$code/download?os=linux&arch=x64&format=tar.gz" | tar -tz > "$WORK/files"
sed -n '/neodesk\//d; s|^root/|/|; s|\(.\)/$|\1|p; s|^/$|/|p' "$WORK/files" | sort -u > "$WORK/folders"
grep -qx /usr/bin "$WORK/folders" || { cat "$WORK/folders" >&2; fail "the archive's folders can't be read"; }

echo "== the line on ${systems[*]}"
pids=()
names=()
titles=()
# start TRY IMAGE NAME TITLE
start() {
    names+=("$3")
    titles+=("$4")
    "$1" "$2" "$3" > "$WORK/$3.log" 2>&1 &
    pids+=($!)
}
for image in "${systems[@]}"; do
    name="line-$(tr -c 'a-z0-9\n' - <<< "$image")"
    start try "$image" "$name" "$image"
    case "$image" in *debian*|*ubuntu*) start try_desktop "$image" "$name-desktop" "$image, NeoDesk Desktop" ;; esac
done
failed=()
for i in "${!pids[@]}"; do
    wait "${pids[$i]}" || failed+=("${titles[$i]}")
    printf '\n-- %s\n' "${titles[$i]}"
    cat "$WORK/${names[$i]}.log"
done
[ ${#failed[@]} -eq 0 ] || fail "the one-line install does not work on $(printf '%s; ' "${failed[@]}")"
printf '\nthe one-line install works on %s\n' "${systems[*]}"
