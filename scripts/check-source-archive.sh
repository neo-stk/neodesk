#!/usr/bin/env bash
# Builds the console and the server from a source archive of
# scripts/source-archive.sh the way a packager would from the tarball: in
# the Node and Go images of the archive's docker/Dockerfile, which have no
# git, so the kit must be in the archive and nothing is fetched.
#
#   bash scripts/check-source-archive.sh <neodesk-<version>-source.tar.gz>
set -euo pipefail

archive=$(realpath "${1:?usage: check-source-archive.sh <archive>}")
name=$(basename "${archive}" .tar.gz)
work=$(mktemp -d)
trap 'chmod -R u+w "${work}" 2>/dev/null; rm -rf "${work}"' EXIT
tar -xzf "${archive}" -C "${work}"
src="${work}/${name}"

fail() { echo "check-source-archive.sh: $*" >&2; exit 1; }
[ -f "${src}/web-ui/kit/package.json" ] || fail "the archive has no web-ui/kit"
[ -f "${src}/SOURCE_COMMITS" ] || fail "the archive has no SOURCE_COMMITS"
grep -q '^neo-stk/ui [0-9a-f]\{40\} web-ui/kit$' "${src}/SOURCE_COMMITS" || fail "SOURCE_COMMITS names no kit commit"
[ ! -e "${src}/.git" ] || fail "the archive holds a .git"

dockerfile="${src}/docker/Dockerfile"
node_version=$(sed -n 's/^ARG NODE_VERSION=//p' "${dockerfile}")
node_image=$(sed -n 's/^FROM \(node:[^ ]*\) AS web-ui-builder$/\1/p' "${dockerfile}")
node_image=${node_image//\$\{NODE_VERSION\}/${node_version}}
go_image=$(sed -n 's/^FROM \(golang:[^ ]*\) AS go-builder$/\1/p' "${dockerfile}")
if [ -z "${node_version}" ] || [ -z "${node_image}" ] || [ -z "${go_image}" ]; then
    fail "can't read the images from docker/Dockerfile"
fi

run() {
    local image=$1 dir=$2 script=$3
    docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e GOCACHE=/tmp/go-cache -e GOPATH=/tmp/go \
        -v "${src}:/src" -w "/src/${dir}" "${image}" sh -ec "
            if command -v git >/dev/null; then echo 'git is in ${image}' >&2; exit 1; fi
            ${script}"
}
echo "The console, in ${node_image}"
run "${node_image}" web-ui 'npx -y npm@11.6.2 ci --no-audit --no-fund && npm run build'
echo "The server with the console in it, in ${go_image}"
run "${go_image}" neodesk-server 'go run ./cmd/embed-webui -from ../web-ui/build && CGO_ENABLED=0 go build -trimpath -o /tmp/neodesk-server . && /tmp/neodesk-server -version'
echo "Built from ${name}.tar.gz without git"
