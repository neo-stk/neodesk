#!/bin/bash
#
# Prepares the --from layout for a release VM image build:
#
#   appliance/release-dist.sh SERVER_BINARY OUT
#
# Verifies SERVER_BINARY runs and reports this checkout's VERSION, then writes
# neodesk-server-VERSION-linux-amd64 and its .sha256 file into OUT.

set -Eeuo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/.." && pwd)
binary=${1:?usage: release-dist.sh SERVER_BINARY OUT}
out=${2:?usage: release-dist.sh SERVER_BINARY OUT}

fail() {
	printf 'release-dist: %s\n' "$*" >&2
	exit 1
}

version=$(tr -d '[:space:]' <"$repo/VERSION")
said=$("$binary" -version 2>/dev/null) || fail "$binary does not run here, so it is no amd64 server binary."
[[ $said == "neodesk-server $version"* ]] || fail "$binary says \"$said\", not version $version."

mkdir -p "$out"
server=neodesk-server-$version-linux-amd64
install -m 0755 "$binary" "$out/$server"
(cd "$out" && sha256sum "$server" >"$server.sha256")
printf '%s\n' "$server"
