#!/bin/bash
#
# Packs and signs a NeoDesk VM appliance update bundle:
#
#   appliance/bundle.sh --from DIST --release-manifest BIN --out FILE [--commit SHA]
#
# DIST holds neodesk-server-VERSION-linux-amd64 and its .sha256 file.
# BIN is a build of neodesk-server/cmd/release-manifest; signs with
# NEODESK_RELEASE_SIGNING_KEY (or RELEASE_SIGNING_KEY).

set -Eeuo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/.." && pwd)
FROM="" BIN="" OUT="" COMMIT=""

die() {
	printf 'bundle.sh: %s\n' "$*" >&2
	exit 1
}

while [ $# -gt 0 ]; do
	case "$1" in
	--from) FROM=${2:?} && shift ;;
	--release-manifest) BIN=${2:?} && shift ;;
	--out) OUT=${2:?} && shift ;;
	--commit) COMMIT=${2:?} && shift ;;
	-h | --help) sed -n '3,10s/^# \{0,1\}//p' "$0" && exit 2 ;;
	*) die "unknown argument $1" ;;
	esac
	shift
done
[ -n "$FROM" ] && [ -n "$BIN" ] && [ -n "$OUT" ] || die "--from, --release-manifest and --out are needed."
key="${NEODESK_RELEASE_SIGNING_KEY:-${RELEASE_SIGNING_KEY:-}}"
[ -n "$key" ] || die "RELEASE_SIGNING_KEY is empty: a bundle is never made unsigned."

server=$(find "$FROM" -maxdepth 1 -name 'neodesk-server-*-linux-amd64' -type f | head -n 1)
[ -n "$server" ] || die "$FROM has no neodesk-server-VERSION-linux-amd64."
version=${server##*/neodesk-server-}
version=${version%-linux-amd64}

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/install" "$stage/dist" "$stage/appliance"
cp "$repo/install/neodesk.sh" "$stage/install/"
cp "$FROM"/neodesk-server-*-linux-amd64 "$FROM"/neodesk-server-*-linux-amd64.sha256 "$stage/dist/"
cp -R "$here/apply.sh" "$here/rootfs" "$stage/appliance/"
rm -f "$OUT"
NEODESK_RELEASE_SIGNING_KEY="$key" "$BIN" bundle -dir "$stage" -version "$version" -commit "$COMMIT" -arch amd64 -out "$OUT"
