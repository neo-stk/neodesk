#!/usr/bin/env bash
# What web-ui/e2e/remote-targets.spec.ts connects to, beside a test
# instance that up.sh started: guacd in the instance's network, as
# install/docker-compose.quick.single.yml runs it, and the container
# ndgo-desktop with an RDP server (xrdp, port 3389, a self-signed
# certificate) and a VNC server (TigerVNC, port 5900).
#
#   targets.sh <instance name>
#
# Both desktops show one colour and a window that writes what is typed to
# /tmp/typed-<user>. The accounts are rdp (over RDP) and vnc, both with the
# password in REMOTE_TARGET_PASSWORD.
set -euo pipefail
name="${1:?instance name}"
: "${REMOTE_TARGET_PASSWORD:?}"
repo="$(cd "$(dirname "$0")/../.." && pwd)"
guacd="$(sed -n 's/^ *image: \(guacamole\/guacd:.*\)$/\1/p' "$repo/install/docker-compose.quick.single.yml")"

docker run -d --name ndgo-guacd --network "container:ndgo-$name" "$guacd" \
    /opt/guacamole/sbin/guacd -b 127.0.0.1 -L info -f >/dev/null
docker run -d --init --name ndgo-desktop --network ndgo -e REMOTE_TARGET_PASSWORD ubuntu:24.04 bash -c '
    set -e
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    apt-get install -y -qq --no-install-recommends tigervnc-standalone-server tigervnc-tools xrdp xorgxrdp \
        openbox xterm x11-xserver-utils x11-utils locales >/dev/null
    locale-gen en_US.UTF-8 >/dev/null
    cat > /usr/local/bin/desk <<"DESK"
#!/bin/bash
export LANG=en_US.UTF-8 LC_ALL=en_US.UTF-8
xsetroot -solid "$1"
openbox &
sleep 1
exec xterm -u8 -title typing -geometry 60x10+60+60 -e "stty -echo; cat > /tmp/typed-$(id -un)"
DESK
    printf "#!/bin/sh\nexec /usr/local/bin/desk \"#226644\"\n" > /etc/xrdp/startwm.sh
    chmod +x /usr/local/bin/desk /etc/xrdp/startwm.sh
    for user in rdp vnc; do useradd -m -s /bin/bash "$user"; printf "%s:%s\n" "$user" "$REMOTE_TARGET_PASSWORD" | chpasswd; done
    printf "%s" "$REMOTE_TARGET_PASSWORD" | vncpasswd -f > /home/vnc/passwd
    chown vnc /home/vnc/passwd
    mkdir -p /run/xrdp
    xrdp-sesman -n &
    xrdp -n &
    su vnc -c "Xtigervnc :0 -geometry 1000x700 -SecurityTypes VncAuth -PasswordFile /home/vnc/passwd -localhost=0 -rfbport 5900" &
    sleep 3
    su vnc -c "DISPLAY=:0 /usr/local/bin/desk \"#884422\"" &
    sleep 3
    touch /tmp/ready
    wait' >/dev/null
for _ in $(seq 1 100); do
    if docker exec ndgo-desktop test -f /tmp/ready 2>/dev/null; then
        echo "ndgo-desktop is ready"
        exit 0
    fi
    [ "$(docker inspect -f '{{.State.Running}}' ndgo-desktop)" = true ] || break
    sleep 3
done
echo "ndgo-desktop did not become ready:"
docker logs --tail 40 ndgo-desktop
exit 1
