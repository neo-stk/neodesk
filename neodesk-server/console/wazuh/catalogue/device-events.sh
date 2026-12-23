#!/usr/bin/env bash
# Copy the NeoDesk app's description of its device audit file into the
# catalogue. Its source is src/audit/device-events.json in
# neo-stk/hbb_common, the library the app's audit writer lives in.
#
#   ./device-events.sh                    hbb_common's main on GitHub
#   ./device-events.sh <ref>              a branch, tag or commit on GitHub
#   ./device-events.sh <ref> <checkout>   a commit of a local hbb_common clone
#
# It writes device-events.json and device-events.ref (the commit it came
# from). Then go test ./console/wazuh/catalogue names every row and field
# the catalogue has to follow with.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
ref="${1:-main}"
checkout="${2:-}"
path=src/audit/device-events.json

if [ -n "$checkout" ]; then
    commit="$(git -C "$checkout" rev-parse --verify "$ref^{commit}")"
    git -C "$checkout" show "$commit:$path" >device-events.json.new
else
    tmp="$(mktemp -d)"
    trap 'rm -rf -- "$tmp"' EXIT
    git init --quiet --bare "$tmp/hbb.git"
    git -C "$tmp/hbb.git" fetch --quiet --no-tags --depth=1 https://github.com/neo-stk/hbb_common.git "$ref"
    commit="$(git -C "$tmp/hbb.git" rev-parse FETCH_HEAD)"
    git -C "$tmp/hbb.git" show "FETCH_HEAD:$path" >device-events.json.new
fi
python3 -c 'import json, sys; json.load(open(sys.argv[1]))' device-events.json.new
mv device-events.json.new device-events.json
printf 'neo-stk/hbb_common %s %s\n' "$commit" "$path" >device-events.ref
echo "device-events.json from neo-stk/hbb_common $commit"
