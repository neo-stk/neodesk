#!/bin/bash
#
# Checks build.sh output formats against the qcow2 disk:
# SHA256SUMS, OVA tar member order + manifest + OVF capacity/size, and
# qemu-img compare of VMDK, VHDX, and raw.xz against qcow2.
#
#   appliance/test/formats.sh OUT

set -Eeuo pipefail

out=$(cd "${1:?usage: formats.sh OUT}" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/neodesk-vm-image-formats.XXXXXX")
trap 'rm -rf "$work"' EXIT

pass() { printf 'ok   %s\n' "$*"; }
fail() {
	printf 'FAIL %s\n' "$*" >&2
	exit 1
}

cd "$out"
qcow2=$(find . -maxdepth 1 -name 'neodesk-*-amd64.qcow2' | head -n 1)
[ -n "$qcow2" ] || fail "$out has no qcow2"
name=$(basename "$qcow2" .qcow2)

[ -f SHA256SUMS ] || fail "no SHA256SUMS"
sha256sum -c --quiet SHA256SUMS || fail "SHA256SUMS does not match"
for f in "$name".*; do
	case "$f" in *.log) continue ;; esac
	grep -q "  $f\$" SHA256SUMS || fail "SHA256SUMS does not name $f"
done
pass "SHA256SUMS names every image and matches"

same() {
	qemu-img compare -q -f qcow2 -F "$1" "$qcow2" "$2" || fail "$2 does not hold the same disk as $qcow2"
}

if [ -f "$name.ova" ]; then
	order=$(tar -tf "$name.ova" | tr '\n' ' ')
	[ "$order" = "$name.ovf $name.mf $name-disk1.vmdk " ] || fail "OVA lists $order"
	tar -xf "$name.ova" -C "$work"
	(cd "$work" && while read -r line; do
		f=$(sed -n 's/^SHA256(\(.*\))= .*/\1/p' <<<"$line")
		want=${line##* }
		[ "$(sha256sum "$f" | cut -d' ' -f1)" = "$want" ] || exit 1
	done <"$name.mf") || fail "OVA manifest does not match its files"
	capacity=$(qemu-img info "$qcow2" | sed -n 's/^virtual size: .*(\([0-9]*\) bytes).*/\1/p')
	grep -q "ovf:capacity=\"$capacity\"" "$work/$name.ovf" || fail "OVF descriptor does not name disk capacity $capacity"
	grep -q "ovf:size=\"$(stat -c %s "$work/$name-disk1.vmdk")\"" "$work/$name.ovf" || fail "OVF descriptor does not name VMDK size"
	same vmdk "$work/$name-disk1.vmdk"
	rm -f "$work/$name-disk1.vmdk"
	pass "OVA: descriptor, manifest and VMDK valid and byte-identical"
fi
if [ -f "$name.vhdx" ]; then
	same vhdx "$name.vhdx"
	pass "VHDX matches qcow2"
fi
if [ -f "$name.raw.xz" ]; then
	# shellcheck disable=SC2216
	xz -d -c "$name.raw.xz" | cp --sparse=always /dev/stdin "$work/disk.raw"
	same raw "$work/disk.raw"
	rm -f "$work/disk.raw"
	pass "raw.xz matches qcow2"
fi
