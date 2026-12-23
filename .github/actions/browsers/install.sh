#!/usr/bin/env bash
# Installs Playwright's Chromium and Firefox and their system packages, from
# web-ui. The packages come from ~/.cache/playwright-debs without a network
# when the folder holds what the runner lacks. Otherwise apt fetches them
# from the runner's Ubuntu mirror, which now and then stalls (#605, #1022):
# each try gets TRY_LIMIT, the second without the Azure mirror, and what was
# fetched goes into the folder (downloaded=true in $GITHUB_OUTPUT).
set -euo pipefail

debs="$HOME/.cache/playwright-debs"
limit="${TRY_LIMIT:-4m}"
pw="$PWD/node_modules/.bin/playwright"

[ "${BROWSERS_CACHED:-}" = true ] || timeout "$limit" "$pw" install chromium firefox

# The packages Playwright names for this system; empty when its output
# changed, and then apt decides
packages=$("$pw" install-deps --dry-run chromium firefox | sed -n 's/.*--no-install-recommends \([^"]*\).*/\1/p')

installed() {
    [ -n "$packages" ] || return 1
    # shellcheck disable=SC2086 # a list of names
    ! dpkg-query -W -f '${db:Status-Status}\n' $packages 2>&1 | grep -qvx installed
}

if installed; then
    echo "The runner has every system package"
    exit 0
fi
if compgen -G "$debs/*.deb" >/dev/null; then
    if sudo timeout "$limit" apt-get install -y --no-download --no-install-recommends "$debs"/*.deb && installed; then
        echo "The system packages came from the cache"
        exit 0
    fi
    echo "The cached packages don't fit this runner; fetching them"
fi

sudo apt-get clean
for try in 1 2; do
    # timeout runs as root, so it can stop the apt-get it started
    if sudo env "PATH=$PATH" timeout "$limit" "$pw" install-deps chromium firefox; then
        rm -rf "$debs"
        mkdir -p "$debs"
        if compgen -G '/var/cache/apt/archives/*.deb' >/dev/null; then
            cp /var/cache/apt/archives/*.deb "$debs/"
            echo "downloaded=true" >> "$GITHUB_OUTPUT"
        fi
        exit 0
    fi
    echo "::warning::installing the browsers' system packages failed or took longer than $limit (try $try)"
    sudo dpkg --configure -a || true
    sudo sed -i '/azure\.archive\.ubuntu\.com/d' /etc/apt/apt-mirrors.txt 2>/dev/null || true
    sudo sed -i 's|//azure\.archive\.ubuntu\.com|//archive.ubuntu.com|g' /etc/apt/sources.list.d/*.sources /etc/apt/sources.list 2>/dev/null || true
done
exit 1
