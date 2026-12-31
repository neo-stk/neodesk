#!/usr/bin/env bash
# Check the folder export.py writes for github.com/wazuh/integrations on
# real managers, installed the way its README says:
#
# 1. export.py's own tests pass.
# 2. For each version (arguments, else .github/test-wazuh/versions.txt), in a
#    manager from Wazuh's image: the README's install commands copy the
#    files, its <list> lines go into the <ruleset> section of ossec.conf,
#    wazuh-analysisd -t passes with no warning it didn't give before (but
#    for a rule on a rule of Wazuh's own the version lacks, which the
#    README names), and
#    after a restart every case of neodesk.ini and neodesk_correlation.ini
#    raises its rule, level and decoder through logtest.
#
# WZ_INTEGRATIONS_DIR checks that folder (a clone's
# integrations/neodesk_wazuh_v4) instead of a fresh export, after
# `export.py check` compared it with the export. Needs Docker and Python 3.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
here="$PWD"
wazuh_dir="$(cd .. && pwd)"
repo="$(cd ../../.. && pwd)"
tmp="$(mktemp -d)"
run="wz-integ-$(basename "$tmp" | tr -dc '[:alnum:]' | tr '[:upper:]' '[:lower:]' | tail -c 7)"
containers=()
cleanup() {
    local c
    for c in "${containers[@]}"; do
        docker rm -f -v "$c" >/dev/null 2>&1 || true
    done
    rm -rf -- "$tmp"
}
trap cleanup EXIT

failures=()
fail() {
    failures+=("$1")
    echo "FAILED: $1"
}

if [ "$#" -gt 0 ]; then
    versions=("$@")
else
    mapfile -t versions < <(grep -Ev '^[[:space:]]*(#|$)' "$repo/.github/test-wazuh/versions.txt")
fi
[ "${#versions[@]}" -gt 0 ] || { echo "no Wazuh versions to check" >&2; exit 1; }

echo "Running export.py's own tests"
python3 "$here/export.py" selftest || fail "export.py selftest"

folder="$tmp/neodesk_wazuh_v4"
if [ -n "${WZ_INTEGRATIONS_DIR:-}" ]; then
    python3 "$here/export.py" check "$WZ_INTEGRATIONS_DIR" || fail "$WZ_INTEGRATIONS_DIR is not what export.py writes"
    cp -r "$WZ_INTEGRATIONS_DIR" "$folder"
else
    python3 "$here/export.py" export --out "$folder" || { fail "export.py export"; folder=""; }
fi

# The README's commands, with sudo as a no-op (the image has none; they run
# as root), and the README's <list> lines
python3 -c 'import sys; sys.path.insert(0, sys.argv[1]); import export; print(export.INSTALL_COMMANDS, end="")' \
    "$here" >"$tmp/install.sh"
grep '^<list>etc/lists/' "$folder/README.md" >"$tmp/lists.xml" 2>/dev/null || true
[ -s "$tmp/lists.xml" ] || fail "the README names no <list> line"

# Before Wazuh starts: no vulnerability feed (gigabytes nothing here reads,
# and its scan keeps analysisd busy)
mkdir -p "$tmp/scripts"
cat >"$tmp/scripts/10-no-vulnerability-feed.sh" <<'EOF'
#!/bin/bash
sed -i '/<vulnerability-detection>/,/<\/vulnerability-detection>/ s|<enabled>yes</enabled>|<enabled>no</enabled>|' /var/ossec/etc/ossec.conf
EOF
chmod 0755 "$tmp/scripts/10-no-vulnerability-feed.sh"

py=/var/ossec/framework/python/bin/python3

# shellcheck disable=SC1091
. "$wazuh_dir/ready.sh"

# warnings <container>: the warnings and errors of wazuh-analysisd -t, and
# its status as the last line
warnings() {
    local status=0 out
    out="$(docker exec "$1" /var/ossec/bin/wazuh-analysisd -t 2>&1)" || status=$?
    printf '%s\n' "$out" | grep -E 'WARNING|ERROR|CRITICAL' | sed -E 's/^[0-9\/: ]+//' | sort -u || true
    echo "exit $status"
}

for v in "${versions[@]}"; do
    [ -n "$folder" ] || break
    started=$SECONDS
    echo "Wazuh $v: the folder installed as its README says"
    c="$run-${v//./-}"
    containers+=("$c")
    if ! docker run -d --name "$c" \
        --mount "type=bind,source=$folder,target=/integ,readonly" \
        --mount "type=bind,source=$wazuh_dir,target=/neodesk,readonly" \
        --mount "type=bind,source=$tmp,target=/integ-check,readonly" \
        --mount "type=bind,source=$tmp/scripts,target=/entrypoint-scripts,readonly" \
        "wazuh/wazuh-manager:$v" >/dev/null; then
        fail "$v: starting the manager"
        continue
    fi
    if ! ready "$c" 300; then
        fail "$v: the manager didn't start"
        continue
    fi
    warnings "$c" >"$tmp/before-$v.txt"

    # Copy as the README says, from the folder, then declare the lists in
    # the one <ruleset> section
    if ! docker exec "$c" bash -c 'set -e; sudo() { "$@"; }; cp -r /integ /tmp/neodesk_wazuh_v4; cd /tmp/neodesk_wazuh_v4
            . /integ-check/install.sh'; then
        fail "$v: the README's install commands"
        continue
    fi
    docker exec "$c" "$py" -c '
import sys
conf = "/var/ossec/etc/ossec.conf"
text = open(conf).read()
lines = open("/integ-check/lists.xml").read()
assert text.count("</ruleset>") == 1, "ossec.conf has not exactly one <ruleset> section"
open(conf, "w").write(text.replace("</ruleset>", lines + "</ruleset>"))' || { fail "$v: declaring the lists"; continue; }
    docker exec "$c" sh -c 'for f in /var/ossec/etc/rules/*neodesk* /var/ossec/etc/decoders/*neodesk* /var/ossec/etc/lists/neodesk-*; do
            [ "$(stat -c %a "$f")" = 660 ] && [ "$(stat -c %G "$f")" = wazuh ] || { echo "  $f: $(stat -c "%U:%G %a" "$f")"; exit 1; }
        done' || fail "$v: a file isn't group wazuh with mode 0660 after the README's commands"

    warnings "$c" >"$tmp/after-$v.txt"
    if [ "$(tail -n 1 "$tmp/after-$v.txt")" != "exit 0" ]; then
        cat "$tmp/after-$v.txt"
        fail "$v: wazuh-analysisd -t"
    fi
    # New warnings: only a rule that hangs on a rule of Wazuh's own this
    # version lacks may be left out, as the README says
    grep -vxFf "$tmp/before-$v.txt" "$tmp/after-$v.txt" >"$tmp/new-$v.txt" || true
    python3 "$here/export.py" warnings "$folder" <"$tmp/new-$v.txt" | sed 's/^/  /' ||
        fail "$v: wazuh-analysisd -t warns about the installed files"

    docker exec "$c" /var/ossec/bin/wazuh-control restart >/dev/null 2>&1 || true
    if ! ready "$c" 180; then
        fail "$v: the manager didn't come back after the restart"
        continue
    fi
    docker exec "$c" "$py" /neodesk/integrations/export.py logtest /integ || fail "$v: logtest of the folder's cases"

    docker rm -f -v "$c" >/dev/null 2>&1 || true
    echo "  Wazuh $v took $((SECONDS - started))s"
done

if [ "${#failures[@]}" -gt 0 ]; then
    echo
    echo "The check of the folder for wazuh/integrations failed:"
    printf '  %s\n' "${failures[@]}"
    exit 1
fi
echo "The folder for wazuh/integrations passed on ${versions[*]}"
