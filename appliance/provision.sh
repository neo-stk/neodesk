#!/bin/bash
#
# Runs once inside the temporary QEMU build VM to install NeoDesk and prepare
# a clean, machine-independent VM appliance image.

set -Eeuo pipefail

payload=${1:?usage: provision.sh PAYLOAD}
export DEBIAN_FRONTEND=noninteractive
APT=(apt-get -y -q -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold)

step() { printf '\n==> %s\n' "$*"; }

# shellcheck source=/dev/null
. /etc/os-release
echo "Provisioning on $PRETTY_NAME, kernel $(uname -r)"

rootfs=$payload/appliance/rootfs
work=$(mktemp -d /var/tmp/neodesk-provision.XXXXXX)
cp -R "$payload/install" "$payload/dist" "$payload/appliance" "$work/"

# shellcheck source=appliance/base.env
. "$payload/appliance/base.env"

step "Installing packages from Debian snapshot $DEBIAN_SNAPSHOT"
for _ in $(seq 1 60); do
	fuser /var/lib/dpkg/lock-frontend >/dev/null 2>&1 || break
	sleep 2
done

sources=$work/apt-sources
mkdir -p "$sources"
[ ! -f /etc/apt/sources.list ] || mv /etc/apt/sources.list "$sources/"
mv /etc/apt/sources.list.d "$sources/"
mkdir -p /etc/apt/sources.list.d
cat >/etc/apt/sources.list.d/neodesk-snapshot.sources <<EOF
Types: deb
URIs: http://snapshot.debian.org/archive/debian/$DEBIAN_SNAPSHOT/
Suites: $DEBIAN_RELEASE $DEBIAN_RELEASE-updates
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
Check-Valid-Until: no

Types: deb
URIs: http://snapshot.debian.org/archive/debian-security/$DEBIAN_SNAPSHOT/
Suites: $DEBIAN_RELEASE-security
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
Check-Valid-Until: no
EOF

APT+=(-o Acquire::Retries=5)
"${APT[@]}" update
"${APT[@]}" full-upgrade
"${APT[@]}" install --no-install-recommends \
	unattended-upgrades cloud-guest-utils whiptail console-setup sudo \
	systemd-resolved systemd-timesyncd openssh-server curl ca-certificates \
	openssl iproute2 sqlite3 logrotate procps psmisc lsof

step "Installing NeoDesk natively in appliance mode"
install -d -m 0755 /etc/neodesk
: >/etc/neodesk/appliance
install -m 0640 "$rootfs/etc/neodesk/neodesk.env" /etc/neodesk/neodesk.env
bash "$work/install/neodesk.sh" --auto --appliance --from "$work/dist"

step "Installing appliance rootfs files"
bash "$work/appliance/apply.sh" --files-only "$work"

# Keep /etc/neodesk/neodesk.env clean of any per-machine secret or relay host
# from the build VM. First boot fills SESSION_SECRET and REMOTE_TARGET_VAULT_KEY.
sed -i -E \
	-e 's/^SESSION_SECRET=.*/SESSION_SECRET=/' \
	-e 's/^REMOTE_TARGET_VAULT_KEY=.*/REMOTE_TARGET_VAULT_KEY=/' \
	-e 's/^DEFAULT_ADMIN_PASSWORD=.*/DEFAULT_ADMIN_PASSWORD=/' \
	-e 's/^INIT_ADMIN_PASS=.*/INIT_ADMIN_PASS=/' \
	-e '/^PANEL_PUBLIC_HOST=/d' \
	-e '/^RELAY_SERVERS=/d' \
	/etc/neodesk/neodesk.env
chown root:neodesk /etc/neodesk/neodesk.env
chmod 0640 /etc/neodesk/neodesk.env
ln -sf /etc/neodesk/neodesk.env /opt/NeoDeskConsole/.env

step "Configuring systemd-networkd with DHCP on Ethernet interfaces"
"${APT[@]}" purge netplan.io ifupdown isc-dhcp-client dhcpcd-base 2>/dev/null || true
rm -rf /etc/netplan /etc/network/interfaces.d
[ ! -f /etc/network/interfaces ] || printf 'source /etc/network/interfaces.d/*\n' >/etc/network/interfaces
systemctl enable systemd-networkd.service systemd-resolved.service systemd-timesyncd.service
ln -sf ../run/systemd/resolve/stub-resolv.conf /etc/resolv.conf

step "Enabling appliance systemd units"
systemctl daemon-reload
systemctl enable neodesk-appliance-boot.service neodesk-appliance-ready.service neodesk-console.service
systemctl enable neodesk-appliance-update.path neodesk-appliance-ssh.path neodesk-appliance-os.path \
	neodesk-appliance-os-status.timer neodesk-appliance-os-restart.timer neodesk-appliance-os-restart-now.path
systemctl mask getty@tty1.service autovt@tty1.service
systemctl enable apt-daily.timer apt-daily-upgrade.timer unattended-upgrades.service

step "Locking accounts and disabling SSH"
passwd -l root
if id debian >/dev/null 2>&1; then
	userdel -r debian 2>/dev/null || userdel debian
fi
rm -f /etc/sudoers.d/90-cloud-init-users
systemctl disable ssh.service ssh.socket 2>/dev/null || true
systemctl mask ssh.socket 2>/dev/null || true
rm -f /etc/ssh/ssh_host_*

step "Removing cloud-init"
"${APT[@]}" purge cloud-init cloud-initramfs-growroot 2>/dev/null || true
rm -rf /etc/cloud /var/lib/cloud

step "Setting hostname"
echo neodesk >/etc/hostname
sed -i 's/^127\.0\.1\.1.*/127.0.1.1\tneodesk/' /etc/hosts
grep -q '^127\.0\.1\.1' /etc/hosts || printf '127.0.1.1\tneodesk\n' >>/etc/hosts

step "Removing per-machine state"
systemctl stop neodesk-server.service 2>/dev/null || true
rm -f /opt/neodesk/db_v2.sqlite3 /opt/neodesk/db_v2.sqlite3-wal /opt/neodesk/db_v2.sqlite3-shm
rm -f /opt/neodesk/id_ed25519 /opt/neodesk/id_ed25519.pub /opt/neodesk/.api_key /opt/neodesk/.admin_credentials
rm -rf /opt/neodesk/ssl/*
find /opt/NeoDeskConsole/data -mindepth 1 ! -type d -delete 2>/dev/null || true
rm -rf /opt/NeoDeskConsole/data/updates /opt/NeoDeskConsole/data/uploads /opt/NeoDeskConsole/data/backups
rm -f /etc/neodesk/setup-code
rm -rf /var/lib/neodesk-appliance
"${APT[@]}" autoremove --purge

step "Recording package list and restoring live Debian apt sources"
echo NEODESK-PACKAGES-BEGIN
dpkg-query -W -f '${binary:Package} ${Version}\n' | LC_ALL=C sort
echo NEODESK-PACKAGES-END
rm -rf /etc/apt/sources.list.d
mv "$sources/sources.list.d" /etc/apt/
[ ! -f "$sources/sources.list" ] || mv "$sources/sources.list" /etc/apt/
apt-get clean
rm -rf "$work" /var/lib/apt/lists/* /tmp/* /var/tmp/* /root/.bash_history /root/.cache /root/.ssh
rm -f /var/lib/systemd/random-seed /var/lib/systemd/credential.secret /var/lib/dhcp/*
rm -rf /var/lib/systemd/network/* /var/lib/systemd/timesync/*
journalctl --rotate >/dev/null 2>&1 || true
journalctl --vacuum-time=1s >/dev/null 2>&1 || true
rm -rf /var/log/journal/*
find /var/log -type f \( -name '*.gz' -o -name '*.[0-9]' -o -name '*.old' \) -delete
find /var/log -type f -exec truncate -s 0 {} +
truncate -s 0 /etc/machine-id
rm -f /var/lib/dbus/machine-id
ln -s /etc/machine-id /var/lib/dbus/machine-id 2>/dev/null || true

step "Stopping journald and final cleanup"
systemctl stop systemd-journald.socket systemd-journald-dev-log.socket \
	systemd-journald-audit.socket systemd-journald.service 2>/dev/null || true
rm -rf /var/log/journal/* /var/lib/systemd/random-seed /var/lib/cloud
find /var/log -type f -exec truncate -s 0 {} +

step "Trimming free blocks and freezing root filesystem"
fstrim -av || true
sync
echo "NEODESK-PROVISION-OK $(/opt/neodesk/neodesk-server -version)"
fsfreeze -f /
echo o >/proc/sysrq-trigger
