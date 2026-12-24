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

installed() {
    "$pw" install-deps --dry-run chromium firefox 2>/dev/null | grep -qF 'All system dependencies are installed'
}

if installed; then
    echo "The runner has every system package"
    exit 0
fi
if compgen -G "$debs/*.deb" >/dev/null; then
    # dpkg, not apt-get: apt-get prefers the mirror's copy of the same version
    # and downloads what lies here
    if sudo dpkg -i --refuse-downgrade "$debs"/*.deb && installed; then
        echo "The system packages came from the cache"
        exit 0
    fi
    echo "The cached packages don't fit this runner; fetching them"
    sudo timeout "$limit" apt-get install -f -y --no-install-recommends || true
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
