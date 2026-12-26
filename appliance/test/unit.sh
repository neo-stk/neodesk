#!/bin/bash
#
# Unit tests for NeoDesk VM appliance scripts without booting a VM:
# validates neodesk-appliance input checks, network config generation,
# timezone validation, setup code generation, texts.sh, release-dist.sh,
# and release-check.sh.

set -Eeuo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
agent=$here/../rootfs/usr/lib/neodesk-appliance/neodesk-appliance
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failures=0

pass() { printf 'ok   %s\n' "$*"; }
fail() {
	printf 'FAIL %s\n' "$*" >&2
	failures=$((failures + 1))
}

mkdir -p "$work/bin" "$work/root/usr/share/zoneinfo/Europe" "$work/root/etc/neodesk"
: >"$work/root/usr/share/zoneinfo/Europe/Berlin"
printf 'SESSION_SECRET=\nREMOTE_TARGET_VAULT_KEY=\n' >"$work/root/etc/neodesk/neodesk.env"
for p in networkctl timedatectl systemctl agetty chown; do
	printf '#!/bin/sh\necho "%s $*" >>"%s/calls"\n' "$p" "$work" >"$work/bin/$p"
	chmod +x "$work/bin/$p"
done
printf '#!/bin/sh\nexit 7\n' >"$work/bin/curl"
chmod +x "$work/bin/curl"
cli=$work/bin/no-server
printf '#!/bin/sh\nexit 1\n' >"$cli"
chmod +x "$cli"

run() {
	PATH=$work/bin:$PATH NEODESK_APPLIANCE_ROOT=$work/root NEODESK_APPLIANCE_CLI=$cli bash "$agent" "$@"
}

net=$work/root/etc/systemd/network/10-neodesk.network

refused() {
	local what=$1
	shift
	rm -f "$net"
	if run "$@" >/dev/null 2>&1; then
		fail "accepted $what: $*"
	elif [ -f "$net" ]; then
		fail "wrote network file for $what"
	else
		pass "refuses $what"
	fi
}

refused "address without prefix" network static 192.168.1.20 192.168.1.1 192.168.1.1
refused "prefix 33" network static 192.168.1.20/33 192.168.1.1 192.168.1.1
refused "prefix 0" network static 192.168.1.20/0 192.168.1.1 192.168.1.1
refused "octet above 255" network static 192.168.1.256/24 192.168.1.1 192.168.1.1
refused "hostname as gateway" network static 192.168.1.20/24 router.local 192.168.1.1
refused "empty DNS" network static 192.168.1.20/24 192.168.1.1 ""
refused "hostname in DNS" network static 192.168.1.20/24 192.168.1.1 "192.168.1.1,dns.example"
refused "newline injection" network static $'192.168.1.20/24\nDNS=1.1.1.1' 192.168.1.1 192.168.1.1
refused "unknown timezone" timezone set Mars/Olympus
refused "path traversal timezone" timezone set ../../etc/passwd
refused "username with space" new-password "ad min"
refused "empty username" new-password ""

if run network static 192.168.1.20/24 192.168.1.1 "192.168.1.1, 9.9.9.9" >/dev/null 2>&1 && grep -q '^DNS=9.9.9.9$' "$net"; then
	pass "accepts DNS list with spaces"
else
	fail "DNS list with spaces"
fi

if run network static 192.168.1.20/24 192.168.1.1 192.168.1.1,2001:db8::53 && [ -f "$net" ]; then
	if [ "$(run network show)" = "$(printf '%s\n' "mode static" "address 192.168.1.20/24" "gateway 192.168.1.1" "dns 192.168.1.1" "dns 2001:db8::53")" ]; then
		pass "writes and reads static network config"
	else
		fail "network show: $(run network show)"
	fi
else
	fail "static network config"
fi

if run network dhcp && grep -q '^DHCP=yes$' "$net" && ! grep -q '^Address=' "$net" && [ "$(run network show)" = "mode dhcp" ]; then
	pass "DHCP replaces static network config"
else
	fail "DHCP network config"
fi

if [ "$(stat -c %a "$net")" = 644 ]; then
	pass "network file has mode 0644"
else
	fail "network file mode $(stat -c %a "$net")"
fi

if run timezone set Europe/Berlin && grep -q '^timedatectl set-timezone Europe/Berlin$' "$work/calls"; then
	pass "sets valid timezone"
else
	fail "set valid timezone"
fi

codes=$work/root/etc/neodesk/setup-code
run boot
code=$(cat "$codes")
if [[ $code =~ ^[ACDEFGHJKMNPQRTUVWXY34679]{4}-[ACDEFGHJKMNPQRTUVWXY34679]{4}$ ]]; then
	pass "boot creates setup code with unambiguous alphabet"
else
	fail "setup code format: $code"
fi
if grep -qE '^SESSION_SECRET=[0-9a-f]{64}$' "$work/root/etc/neodesk/neodesk.env" &&
	grep -qE '^REMOTE_TARGET_VAULT_KEY=[0-9a-f]{64}$' "$work/root/etc/neodesk/neodesk.env"; then
	pass "boot generates per-VM env secrets when empty"
else
	fail "boot did not populate env secrets"
fi

# Verify syntax of every shell script in appliance/
for sh in "$here"/../*.sh "$here"/*.sh "$here"/../rootfs/usr/lib/neodesk-appliance/*; do
	if bash -n "$sh"; then
		pass "syntax $(basename "$sh")"
	else
		fail "syntax $sh"
	fi
done

# The menu is drawn on the screen: standard error goes to the journal
# shellcheck disable=SC2329,SC2034 # the sourced menu calls the stubs and reads the names
menu_entries() {
	(
		# shellcheck disable=SC1090 # the screen's menu alone, without its loop
		. <(sed -n '/^menu() {/,/^}/p' "$here/../rootfs/usr/lib/neodesk-appliance/neodesk-console")
		t() { printf '%s' "$2"; }
		box() { printf '%s\n' "$@"; return 1; }
		AGENT=/bin/false TITLE=NeoDesk
		exec 4>&1
		menu
	) 2>"$work/journal"
}
if grep -qx 'Switch SSH off' <<<"$(menu_entries)" && [ ! -s "$work/journal" ]; then
	pass "the screen's menu is drawn on the screen"
else
	fail "the screen's menu: $(menu_entries)"
fi

# whiptail gets the title by its option, then the text and the size
# shellcheck disable=SC2329 # the sourced function calls the stubs
box_arguments() {
	(
		# shellcheck disable=SC1090 # the function alone
		. <(sed -n '/^box() {/,/^}/p' "$here/../rootfs/usr/lib/neodesk-appliance/neodesk-console")
		t() { printf '%s' "$2"; }
		whiptail() { printf '[%s]' "$@"; }
		box msgbox "The title" "The text" 12 70
	)
}
case $(box_arguments) in
'[--title][The title]'*'[--msgbox][The text][12][70]') pass "the screen's dialogs have their title, text and size" ;;
*) fail "the screen's dialogs: $(box_arguments)" ;;
esac

# Verify release-dist.sh and release-check.sh with a fake binary matching VERSION
ver=$(tr -d '[:space:]' <"$repo/VERSION")
fake_bin="$work/neodesk-server-linux-amd64"
printf '#!/bin/sh\necho "neodesk-server %s (test)"\n' "$ver" >"$fake_bin"
chmod +x "$fake_bin"
if bash "$here/../release-dist.sh" "$fake_bin" "$work/rel-dist" >/dev/null &&
	[ -f "$work/rel-dist/neodesk-server-$ver-linux-amd64" ] &&
	(cd "$work/rel-dist" && sha256sum -c --quiet "neodesk-server-$ver-linux-amd64.sha256"); then
	pass "release-dist.sh packages binary and sha256"
else
	fail "release-dist.sh"
fi

mkdir -p "$work/rel-art"
cp -R "$work/rel-dist" "$work/rel-art/layout"
sums=$(cd "$work/rel-art" && find . -type f | sort | xargs sha256sum)
if SUMS="$sums" bash "$here/../release-check.sh" "$work/rel-art" "$fake_bin" >/dev/null; then
	pass "release-check.sh verifies checksums and binary identity"
else
	fail "release-check.sh"
fi

if [ "$failures" -gt 0 ]; then
	echo "$failures failed"
	exit 1
fi
echo "all passed"
