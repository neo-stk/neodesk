#!/usr/bin/env bash
# The line for Linux under Add a computer, as a person runs it (#1477): a
# server from the image of this checkout, an invite made in its console, and
# the line on clean systems with systemd, in containers side by side. It
# installs NeoDesk Desktop from the system's package. Every system has to join
# and show up online in the console, and its folders stay as they were. The
# line runs once more over folders of another owner. Debian and Ubuntu have no
# package lists yet, as a new computer.
#
# A second system of each kind has the files the line unpacked until server
# 4.3.5, with that NeoDesk running: the package has to come over them, and the
# computer keeps its ID and settings and is online, also after a restart. The server fetches
# the newest release itself, so a package the line can't install fails here too.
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

# The archive the line unpacked until server 4.3.5
OLD_ARCHIVE=https://github.com/neo-stk/neodesk-client/releases/download/companion-v1.7.2/NeoDesk-Companion-1.7.2-Linux-x64.tar.gz
OLD_SHA256=41be1506a5153a18074d6a7d5602f8fadf4b44995c14871feb615b0230a2b890

# sign_in NAME: a person signs in to the computer. NeoDesk is online while
# someone is, or a login screen is up; a container has neither.
sign_in() {
    docker exec "$1" sh -c 'id person >/dev/null 2>&1 || useradd -m person
        # On Fedora nobody may read it, and AppArmor on an Ubuntu host holds root to that
        chmod u+r /etc/shadow
        systemctl is-active --quiet person.service || systemd-run --quiet --unit=person -p PAMName=login -p User=person sleep infinity
        sleep 2
        systemctl is-active --quiet person.service'
}

# online NAME: the computer is in the console, and online
online() {
    # Side by side: this only reads the cookies
    curl -sSf --connect-to neodesk:3375:127.0.0.1:3375 -b "$WORK/cookies" "$CONSOLE/api/devices" | jq -e --arg name "$1" '[.data.devices[] | select(.hostname == $name)] | length == 1 and .[0].online' >/dev/null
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

# forgotten: wait until the console has forgotten what it heard of a computer. A
# join alone shows it as online for a minute, also when it can't reach the server
forgotten() { sleep 75; }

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

# try IMAGE NAME: the line on a clean system, then once more over folders of
# another owner, with the app named. It is still online when the joins are long
# over
try() {
    system "$1" "$2" || { echo "the clean system did not start"; return 1; }
    folders "$2" > "$WORK/$2.folders"
    run "$2" "$LINE" && kept "$2" "$WORK/$2.folders" && whole "$2" && seen "$2" || return 1
    folders "$2" | cut -d' ' -f1 | docker exec -i "$2" xargs chown nobody
    docker exec "$2" chown -R nobody /usr/share/neodesk
    run "$2" "$DESKTOP_LINE" && kept "$2" "$WORK/$2.folders" && whole "$2" || return 1
    if docker exec "$2" find /usr/share/neodesk /usr/bin/neodesk ! -user root | grep .; then echo "these files don't belong to root"; return 1; fi
    forgotten
    seen "$2"
}

# whole NAME: NeoDesk is the package, all of it and nothing beside it, and
# every NeoDesk that runs is the installed one
whole() {
    docker exec -i "$1" bash -s <<'EOF'
# dpkg can't check a link, and the package lists one
if command -v dpkg >/dev/null; then changed=$(dpkg -V neodesk 2>&1 | grep -v ' /usr/lib/neodesk/libdrmtap.so.0$') list="dpkg -L neodesk"; else changed=$(rpm -V neodesk 2>&1) list="rpm -ql neodesk"; fi
if [ -n "$changed" ]; then echo "the package is not whole:"; echo "$changed"; exit 1; fi
if find /usr/share/neodesk /usr/lib/neodesk ! -type d | grep -vxFf <($list); then echo "these files are not the package's"; exit 1; fi
if ls -l /proc/[0-9]*/exe 2>/dev/null | grep 'neodesk.*(deleted)'; then echo "an old NeoDesk still runs"; exit 1; fi
if [ -e /etc/systemd/system/neodesk.service ]; then echo "an old service file is left"; exit 1; fi
echo "the package is whole"
EOF
}

# unpacked NAME: what the line left behind until server 4.3.5: the libraries,
# the files, the command and the service, joined
unpacked() {
    docker cp -q "$WORK/old.tar.gz" "$1:/root/old.tar.gz"
    docker exec "$1" sh -ec '
        if command -v apt-get; then
            apt-get update
            DEBIAN_FRONTEND=noninteractive apt-get satisfy -y --no-install-recommends "libgtk-3-0t64 | libgtk-3-0, libxcb-randr0, libxcb-shape0, libxcb-shm0, libxcb-xfixes0, libxdo3 | libxdo4, libxfixes3, libxtst6, libasound2t64 | libasound2, libpulse0, libva2, libva-drm2, libva-x11-2, libgstreamer-plugins-base1.0-0, gstreamer1.0-pipewire, libxkbcommon-x11-0"
        elif command -v zypper; then
            zypper --non-interactive install --no-recommends libgtk-3-0 libxcb-randr0 libxcb-shm0 libXfixes3 libXtst6 libasound2 libpulse0 libva2 libva-drm2 libva-x11-2 gstreamer-plugins-base libxkbcommon-x11-0
        else
            dnf install -y --setopt=install_weak_deps=False "libgtk-3.so.0()(64bit)" "libxcb-randr.so.0()(64bit)" "libxcb-shm.so.0()(64bit)" "libXfixes.so.3()(64bit)" "libXtst.so.6()(64bit)" "libasound.so.2()(64bit)" "libpulse-simple.so.0()(64bit)" "libva.so.2()(64bit)" "libva-drm.so.2()(64bit)" "libva-x11.so.2()(64bit)" "libgstapp-1.0.so.0()(64bit)" "libgstvideo-1.0.so.0()(64bit)" "libgstallocators-1.0.so.0()(64bit)" "libxkbcommon-x11.so.0()(64bit)"
            # Not every system has these under the same name
            for lib in "libxdo.so.3()(64bit)" "libxdo.so.4()(64bit)" "libEGL.so.1()(64bit)" "libGLESv2.so.2()(64bit)" "gstreamer1(element-pipewiresrc)()(64bit)"; do
                dnf install -y --setopt=install_weak_deps=False "$lib" || true
            done
        fi
        mkdir /root/old
        tar --no-same-owner -xzf /root/old.tar.gz -C /root/old
        cp -RP /root/old/root/usr/. /usr/
        ln -sf /usr/share/neodesk/neodesk /usr/bin/neodesk
        mkdir -p /usr/lib/systemd/system
        cp /usr/share/neodesk/files/systemd/neodesk.service /usr/lib/systemd/system/
        systemctl daemon-reload
        systemctl enable --now neodesk.service
        neodesk --join "$1" </dev/null' sh "$CONSOLE/join/$code" > "$WORK/$1.out" 2>&1 || { echo "the old files could not be put there:"; tail -n 20 "$WORK/$1.out"; return 1; }
}

# kept_of NAME: what the computer has to keep, its ID and a setting
kept_of() { docker exec "$1" sh -c 'neodesk --get-id | tail -n 1; neodesk --option allow-remote-config-modification | tail -n 1' | tr '\n' ' '; }

# try_over IMAGE NAME: the line over the old line's files, while that NeoDesk
# runs
try_over() {
    local before
    system "$1" "$2" || { echo "the clean system did not start"; return 1; }
    unpacked "$2" && seen "$2" || return 1
    docker exec "$2" neodesk --option allow-remote-config-modification Y >/dev/null
    before=$(kept_of "$2")
    grep -qE '^[0-9]+ Y $' <<< "$before" || { echo "the old NeoDesk took no setting: $before"; return 1; }
    folders "$2" > "$WORK/$2.folders"
    run "$2" "$LINE" && kept "$2" "$WORK/$2.folders" && whole "$2" || return 1
    if [ "$(kept_of "$2")" != "$before" ]; then echo "ID and setting were $before and are $(kept_of "$2")"; return 1; fi
    docker restart "$2" >/dev/null
    forgotten
    seen "$2" && whole "$2" || return 1
    if [ "$(kept_of "$2")" != "$before" ]; then echo "ID and setting were $before and are $(kept_of "$2") after the restart"; return 1; fi
    echo "still $before after a restart"
}

echo "== start the server"
dc up -d --wait --pull never >/dev/null 2>&1 || { dc logs --tail 80 neodesk >&2; fail "the server did not start"; }
read -r NETWORK ADDRESS < <(docker inspect -f '{{range $name, $net := .NetworkSettings.Networks}}{{$name}} {{println $net.IPAddress}}{{end}}' "$(dc ps -q neodesk)")
CSRF=$(api GET /api/auth/login-page | jq -r '.csrf_token // .csrfToken')
api POST /api/auth/login "$(jq -n --arg p "$ADMIN_PASSWORD" '{username: "admin", password: $p}')" >/dev/null || fail "the admin could not sign in"
CSRF=$(api GET /api/console/bootstrap | jq -r '.csrf_token // .csrfToken')
code=$(api POST /api/onboard/invites '{"name":"one-line install","uses":50,"lifetime_hours":1}' | jq -r '.link | split("/") | last')

echo "== wait for the release of NeoDesk Desktop"
# Every 5 seconds: the limit for codes is 20 requests a minute
for _ in $(seq 1 24); do
    offer=$(api GET "/api/onboard/public/$code")
    version=$(jq -r 'first(.downloads[] | select(.os == "linux" and .app == "desktop" and .format == "deb") | .version) // empty' <<< "$offer")
    [ -z "$version" ] || break
    sleep 5
done
[ -n "$version" ] || { dc logs --tail 80 neodesk >&2; fail "the server offers no NeoDesk Desktop for Linux: $(jq -c '.release_error, .downloads' <<< "$offer")"; }
LINE=$(jq -r .install_command <<< "$offer")
DESKTOP_LINE=$(api GET "/api/onboard/public/$code?app=desktop" | jq -r .install_command)
echo "NeoDesk Desktop $version"
curl -fsSL --retry 3 -o "$WORK/old.tar.gz" "$OLD_ARCHIVE"
echo "$OLD_SHA256  $WORK/old.tar.gz" | sha256sum -c --quiet || fail "the old archive is another file"
tar -tzf "$WORK/old.tar.gz" > "$WORK/files"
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
    start try_over "$image" "$name-over" "$image, over the old line's files"
done
failed=()
for i in "${!pids[@]}"; do
    wait "${pids[$i]}" || failed+=("${titles[$i]}")
    printf '\n-- %s\n' "${titles[$i]}"
    cat "$WORK/${names[$i]}.log"
done
[ ${#failed[@]} -eq 0 ] || fail "the one-line install does not work on $(printf '%s; ' "${failed[@]}")"
printf '\nthe one-line install works on %s\n' "${systems[*]}"
