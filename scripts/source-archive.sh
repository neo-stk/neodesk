#!/usr/bin/env bash
# Writes neodesk-<version>-source.tar.gz into <out dir>: the repository at
# HEAD with the shared UI kit (web-ui/kit, neo-stk/ui) at the commit HEAD
# pins, and SOURCE_COMMITS, which names both commits. GitHub's own source
# archives of a tag leave the submodule out, so a build from them has no kit.
#
#   bash scripts/source-archive.sh <version> <out dir>
#
# scripts/check-source-archive.sh builds the console and the server from it.
set -euo pipefail

version=${1:?usage: source-archive.sh <version> <out dir>}
out=${2:?usage: source-archive.sh <version> <out dir>}
cd "$(git rev-parse --show-toplevel)"
name="neodesk-${version}-source"

pinned=$(git rev-parse HEAD:web-ui/kit)
have=$(git -C web-ui/kit rev-parse HEAD 2>/dev/null || true)
if [ "${have}" != "${pinned}" ]; then
    echo "source-archive.sh: web-ui/kit is at ${have:-nothing}, HEAD pins ${pinned}: run git submodule update --init web-ui/kit" >&2
    exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "${tmp}"' EXIT
git archive --format=tar --prefix="${name}/" -o "${tmp}/source.tar" HEAD
git -C web-ui/kit archive --format=tar --prefix="${name}/web-ui/kit/" -o "${tmp}/kit.tar" HEAD
tar --concatenate -f "${tmp}/source.tar" "${tmp}/kit.tar"
mkdir -p "${tmp}/extra/${name}"
printf 'neo-stk/neodesk %s\nneo-stk/ui %s web-ui/kit\n' "$(git rev-parse HEAD)" "${pinned}" \
    > "${tmp}/extra/${name}/SOURCE_COMMITS"
tar -rf "${tmp}/source.tar" -C "${tmp}/extra" --owner=0 --group=0 --numeric-owner \
    --mtime="@$(git log -1 --format=%ct HEAD)" "${name}/SOURCE_COMMITS"
mkdir -p "${out}"
gzip -n -9 < "${tmp}/source.tar" > "${out}/${name}.tar.gz"
echo "${out}/${name}.tar.gz"
