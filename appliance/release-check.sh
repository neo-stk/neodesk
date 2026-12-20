#!/bin/bash
#
# Verifies vm-release's artifact before publish signs a bundle or uploads it:
#
#   SUMS="..." appliance/release-check.sh DIR SERVER_BINARY
#
# - Every file in DIR matches the SHA-256 sums vm-release emitted (no missing or extra files).
# - DIR/layout/neodesk-server-*-linux-amd64 is byte-identical to SERVER_BINARY.

set -Eeuo pipefail

dir=${1:?usage: SUMS=... release-check.sh DIR SERVER_BINARY}
binary=${2:?usage: SUMS=... release-check.sh DIR SERVER_BINARY}

fail() {
	printf 'release-check: %s\n' "$*" >&2
	exit 1
}

[ -n "${SUMS:-}" ] || fail "vm-release printed no sums, so nothing can be checked."
got=$(cd "$dir" && find . -type f | sort | xargs sha256sum)
if [ "$got" != "$SUMS" ]; then
	diff <(printf '%s\n' "$SUMS") <(printf '%s\n' "$got") >&2 || true
	fail "$dir is not what vm-release checked."
fi

servers=("$dir"/layout/neodesk-server-*-linux-amd64)
[ ${#servers[@]} -eq 1 ] && [ -f "${servers[0]}" ] || fail "$dir/layout has not exactly one neodesk-server-VERSION-linux-amd64."
cmp -s "${servers[0]}" "$binary" ||
	fail "the server binary in the images ($(basename "${servers[0]}")) is not the release's $(basename "$binary")."

echo "release-check: vm-release files match checked sums and release binary"
