#!/bin/bash
#
# Builds the NeoDesk VM appliance image:
#
#   appliance/build.sh --from DIST --out DIR [--formats qcow2,raw,ova,vhdx]
#                      [--cache DIR] [--timeout SECONDS] [--keep-work]
#
# DIST holds neodesk-server-VERSION-linux-amd64 and its .sha256 file.
# Boots the pinned Debian cloud image from base.env in QEMU with a CIDATA seed
# disk running provision.sh once, then converts the clean disk into:
#
#   neodesk-VERSION-amd64.qcow2        Proxmox VE and KVM
#   neodesk-VERSION-amd64.raw.xz       raw disk compressed with xz
#   neodesk-VERSION-amd64.ova          VMware and VirtualBox
#   neodesk-VERSION-amd64.vhdx         Hyper-V (generation 2)
#   neodesk-VERSION-amd64.packages.txt installed Debian packages
#   SHA256SUMS                         SHA-256 of every output file

set -Eeuo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/.." && pwd)
# shellcheck source=appliance/base.env
. "$here/base.env"

FROM="" OUT="" FORMATS=qcow2,raw,ova,vhdx CACHE="" TIMEOUT=1800 KEEP=false

die() {
	printf 'build.sh: %s\n' "$*" >&2
	exit 1
}
step() { printf '==> %s\n' "$*"; }

usage() {
	sed -n '3,16s/^# \{0,1\}//p' "$0"
	exit 2
}

while [ $# -gt 0 ]; do
	case "$1" in
	--from) FROM=${2:?} && shift ;;
	--out) OUT=${2:?} && shift ;;
	--formats) FORMATS=${2:?} && shift ;;
	--cache) CACHE=${2:?} && shift ;;
	--timeout) TIMEOUT=${2:?} && shift ;;
	--keep-work) KEEP=true ;;
	-h | --help) usage ;;
	*) die "unknown argument $1" ;;
	esac
	shift
done
[ -n "$FROM" ] && [ -n "$OUT" ] || usage
[ -d "$FROM" ] || die "$FROM is not a folder."
[[ $TIMEOUT =~ ^[0-9]+$ ]] || die "--timeout takes seconds."
IFS=, read -r -a formats <<<"$FORMATS"
for f in "${formats[@]}"; do
	case "$f" in qcow2 | raw | ova | vhdx) ;; *) die "unknown format $f" ;; esac
done
for t in qemu-system-x86_64 qemu-img mkfs.vfat mcopy xz curl sha256sum sha512sum tar; do
	command -v "$t" >/dev/null 2>&1 || die "$t is missing."
done

FROM=$(cd "$FROM" && pwd)
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
CACHE=${CACHE:-$OUT/cache}
mkdir -p "$CACHE"

server=$(find "$FROM" -maxdepth 1 -name 'neodesk-server-*-linux-amd64' -type f | head -n 1)
[ -n "$server" ] || die "$FROM has no neodesk-server-VERSION-linux-amd64."
version=${server##*/neodesk-server-}
version=${version%-linux-amd64}
name=neodesk-$version-amd64
work=$OUT/work-$name
rm -rf "$work"
mkdir -p "$work"
cleanup() {
	[ "$KEEP" = true ] || rm -rf "$work"
}
trap cleanup EXIT

step "Debian base image $DEBIAN_IMAGE"
base=$CACHE/$DEBIAN_IMAGE
if [ ! -f "$base" ] || ! echo "$DEBIAN_IMAGE_SHA512  $base" | sha512sum -c --status; then
	curl -fsSL --retry 3 -o "$base.part" "$DEBIAN_IMAGE_URL"
	mv "$base.part" "$base"
fi
echo "$DEBIAN_IMAGE_SHA512  $base" | sha512sum -c --status ||
	die "$DEBIAN_IMAGE does not have the SHA-512 base.env names."

step "Creating $DISK_SIZE disk"
qemu-img convert -q -O qcow2 "$base" "$work/disk.qcow2"
qemu-img resize -q "$work/disk.qcow2" "$DISK_SIZE"

step "Building CIDATA seed disk"
payload=$work/payload
mkdir -p "$payload/install" "$payload/appliance" "$payload/dist"
cp "$repo/install/neodesk.sh" "$payload/install/"
cp -RL "$here/provision.sh" "$here/apply.sh" "$here/base.env" "$here/rootfs" "$payload/appliance/"
cp "$FROM"/neodesk-server-*-linux-amd64 "$FROM"/neodesk-server-*-linux-amd64.sha256 "$payload/dist/"
kb=$(du -sk "$payload" | cut -f1)
mkfs.vfat -n CIDATA -C "$work/seed.img" $((kb + 65536)) >/dev/null
mcopy -i "$work/seed.img" "$here/seed/user-data" "$here/seed/meta-data" ::/
mcopy -s -i "$work/seed.img" "$payload" ::/

step "Provisioning in QEMU"
accel=(-accel tcg -cpu max)
if [ -w /dev/kvm ]; then
	accel=(-accel kvm -cpu host)
else
	echo "No /dev/kvm here: QEMU emulates the processor, which takes much longer."
fi
log=$OUT/$name.provision.log
start=$(date +%s)
timeout "$TIMEOUT" qemu-system-x86_64 -machine q35 "${accel[@]}" -smp 2 -m 2048 \
	-display none -serial "file:$work/console.log" -serial "file:$log" -monitor none -no-reboot \
	-drive "file=$work/disk.qcow2,if=virtio,format=qcow2,discard=unmap" \
	-drive "file=$work/seed.img,if=virtio,format=raw,readonly=on" \
	-nic user,model=virtio-net-pci ||
	die "QEMU stopped with an error or after $TIMEOUT seconds; the serial log is $log."
echo "Provisioned in $(($(date +%s) - start)) seconds."
if ! grep -a -q '^NEODESK-PROVISION-OK' "$log"; then
	tail -n 30 "$log" >&2 || true
	cp "$work/console.log" "$OUT/$name.console.log" 2>/dev/null || true
	die "provision.sh did not finish; its output is $log, the system's console $OUT/$name.console.log."
fi
grep -a '^NEODESK-PROVISION-OK' "$log"

step "Recording installed packages"
sed -n '/^NEODESK-PACKAGES-BEGIN/,/^NEODESK-PACKAGES-END/{//!p}' "$log" | tr -d '\r' >"$OUT/$name.packages.txt"
[ -s "$OUT/$name.packages.txt" ] || die "provision.sh listed no packages; its output is $log."
echo "$(wc -l <"$OUT/$name.packages.txt") packages, from Debian's archive at $DEBIAN_SNAPSHOT"

out_files=("$name.packages.txt")
for f in "${formats[@]}"; do
	case "$f" in
	qcow2)
		step "qcow2"
		qemu-img convert -q -c -O qcow2 "$work/disk.qcow2" "$OUT/$name.qcow2"
		out_files+=("$name.qcow2")
		;;
	raw)
		step "raw.xz"
		qemu-img convert -q -O raw "$work/disk.qcow2" "$work/$name.raw"
		xz -T0 -6 -c "$work/$name.raw" >"$OUT/$name.raw.xz"
		rm -f "$work/$name.raw"
		out_files+=("$name.raw.xz")
		;;
	vhdx)
		step "VHDX"
		qemu-img convert -q -O vhdx -o subformat=dynamic "$work/disk.qcow2" "$OUT/$name.vhdx"
		out_files+=("$name.vhdx")
		;;
	ova)
		step "OVA"
		"$here/ova.sh" "$work/disk.qcow2" "$OUT/$name.ova" "$name" "$version"
		out_files+=("$name.ova")
		;;
	esac
done

step "SHA256SUMS"
(cd "$OUT" && sha256sum "${out_files[@]}" >SHA256SUMS && cat SHA256SUMS)
