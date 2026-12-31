#!/usr/bin/env bash
# Prints the notes of a release: release-notes/<tag>.md, the line on how to
# check the downloads and the one on the source archive, then every commit since the release before, folded,
# and the compare link.
#   bash release-notes/body.sh <tag> [<previous tag>]
# The previous tag defaults to the newest v* tag before <tag>; for a full
# release that is the full release before it, not one of its own pre-releases.
# The commits that only bump the version of the development builds stay out.
set -euo pipefail
tag=$1
dir=$(dirname "$0")
skip=()
[[ "${tag}" == *-* ]] || skip=(--exclude '*-*')
prev=${2:-$(git describe --tags --abbrev=0 --match 'v[0-9]*' ${skip[@]+"${skip[@]}"} "${tag}^" 2>/dev/null || true)}
repo="${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY:-neo-stk/neodesk}"

cat "${dir}/${tag}.md"
printf '\n**Check the downloads:** in the folder with the files, `sha256sum -c --ignore-missing SHA256SUMS`, and the signature of `SHA256SUMS` as in [Check a download yourself](https://neode.sk/docs/getting-started/linux#check-a-download).\n'
printf '\n**Building from source:** `neodesk-%s-source.tar.gz` holds the source with the shared UI kit (`web-ui/kit`) at the commit this release pins, and its `SOURCE_COMMITS` names both commits. GitHub'"'"'s own source archives leave the kit out.\n' "${tag#v}"
[ -n "${prev}" ] || exit 0
printf '\n<details>\n<summary>All changes since %s</summary>\n\n' "${prev}"
git log --no-merges --fixed-strings --invert-grep --grep='[version-bump]' --format='- %s (%h)' "${prev}..${tag}"
printf '\n**Full Changelog**: %s/compare/%s...%s\n\n</details>\n' "${repo}" "${prev}" "${tag}"
