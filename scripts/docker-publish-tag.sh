#!/usr/bin/env bash
# Checks which image tag a run of docker-publish.yml may publish: a release's
# (RELEASE=true, called by release-go.yml) only on its v* tag, dev only from
# main, and by hand otherwise only a tag that starts with dev- or test-. The
# version tags and latest come with a release alone.
#
#   GITHUB_EVENT_NAME=... GITHUB_REF=... RELEASE=... TAG=... scripts/docker-publish-tag.sh
set -euo pipefail

refuse() {
    echo "::error::$1"
    exit 1
}

if [ "${RELEASE:-}" = true ]; then
    [[ "$GITHUB_REF" == refs/tags/v* ]] || refuse "The images of a release are built on its v* tag, not on $GITHUB_REF."
    exit 0
fi
case "$GITHUB_REF" in
    refs/heads/*) ;;
    *) refuse "A release's images come with the release: run release-go.yml on the tag." ;;
esac
[ "$GITHUB_EVENT_NAME" = workflow_dispatch ] || exit 0
if [ "${TAG:-}" = dev ]; then
    [ "$GITHUB_REF" = refs/heads/main ] || refuse "The tag dev is published from main only. For a branch use a tag such as dev-mybranch."
elif ! [[ "${TAG:-}" =~ ^(dev|test)-[A-Za-z0-9._-]{1,100}$ ]]; then
    refuse "By hand only the tag dev, or one that starts with dev- or test-, is published."
fi
