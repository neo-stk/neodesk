#!/bin/bash
#
# Installs one version of the NeoDesk VM appliance, as root:
#
#   apply.sh DIR                update: native installer, then appliance files
#   apply.sh --files-only DIR   appliance files alone (called by provision.sh)

set -Eeuo pipefail

files_only=false
if [ "${1:-}" = --files-only ]; then
	files_only=true
	shift
fi
dir=${1:?usage: apply.sh [--files-only] DIR}
rootfs=$dir/appliance/rootfs
LIB=/usr/lib/neodesk-appliance

install_files() {
	local f rel
	install -d -m 0755 "$LIB"
	install -m 0755 "$rootfs$LIB/neodesk-appliance" "$rootfs$LIB/neodesk-console" "$LIB/"
	install -m 0644 "$rootfs$LIB/texts.sh" "$LIB/"
	ln -sf "$LIB/neodesk-appliance" /usr/local/sbin/neodesk-appliance
	while IFS= read -r -d '' f; do
		rel=${f#"$rootfs"}
		case "$rel" in
		/etc/neodesk/* | "$LIB"/*) continue ;;
		esac
		install -D -m 0644 "$f" "$rel"
	done < <(find "$rootfs" -type f -print0)
	systemctl daemon-reload
	systemctl enable --now neodesk-appliance-update.path neodesk-appliance-ssh.path \
		neodesk-appliance-os.path neodesk-appliance-os-status.timer \
		neodesk-appliance-os-restart.timer neodesk-appliance-os-restart-now.path 2>/dev/null || true
}

if [ "$files_only" = true ]; then
	install_files
	exit 0
fi

status=0
bash "$dir/install/neodesk.sh" --update --from "$dir/dist" --appliance || status=$?
if [ "$status" = 0 ]; then
	install_files
	# The screen runs on with the script it started with
	systemctl try-restart neodesk-console.service 2>/dev/null || true
fi
exit "$status"
