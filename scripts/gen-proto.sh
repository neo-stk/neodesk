#!/usr/bin/env bash
# Generates the Go code in neodesk-server/proto from neodesk-server/protos
# with the pinned protoc and protoc-gen-go (protos/README.md).
#
#   scripts/gen-proto.sh           write the generated files
#   scripts/gen-proto.sh --check   fail when the committed files differ
#
# Needs curl, unzip or python3, and Go. Runs on Linux x86_64.
set -euo pipefail

PROTOC_VERSION=35.1
PROTOC_SHA256=6930ebf62bd4ea607b98fff052596c6ee564b9835b4ce172c75a3f53ae9d91b7
PROTOC_GEN_GO_VERSION=v1.36.11
MODULE=github.com/neo-stk/neodesk/neodesk-server

check=false
case "${1:-}" in
  --check) check=true ;;
  "") ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac
if [ "$(uname -s)-$(uname -m)" != "Linux-x86_64" ]; then
  echo "gen-proto.sh runs on Linux x86_64 only" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/.." && pwd)
server="$root/neodesk-server"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

curl -fsSL -o "$work/protoc.zip" \
  "https://github.com/protocolbuffers/protobuf/releases/download/v${PROTOC_VERSION}/protoc-${PROTOC_VERSION}-linux-x86_64.zip"
echo "$PROTOC_SHA256  $work/protoc.zip" | sha256sum -c --quiet -
if command -v unzip >/dev/null; then
  unzip -q "$work/protoc.zip" -d "$work/protoc"
else
  python3 -I -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "$work/protoc.zip" "$work/protoc"
fi
chmod +x "$work/protoc/bin/protoc"
GOBIN="$work/bin" go install "google.golang.org/protobuf/cmd/protoc-gen-go@${PROTOC_GEN_GO_VERSION}"

mkdir -p "$work/out"
(cd "$server" && PATH="$work/bin:$PATH" "$work/protoc/bin/protoc" -I protos \
  --go_out="$work/out" --go_opt=module="$MODULE" protos/*.proto)

if $check; then
  if ! diff -ru "$server/proto" "$work/out/proto"; then
    echo "neodesk-server/proto is not what protos/*.proto generate; run scripts/gen-proto.sh" >&2
    exit 1
  fi
  echo "neodesk-server/proto matches protos/*.proto"
else
  cp "$work/out/proto/"*.pb.go "$server/proto/"
fi
