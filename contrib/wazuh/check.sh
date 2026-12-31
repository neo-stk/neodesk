#!/usr/bin/env bash
# Prove the content pack for Wazuh 4.x on real Wazuh services. CI's
# contrib job runs it; it runs the same way by hand (Docker, Go, git and Python).
#
# 1. The installer and test scripts pass shellcheck.
# 2. The pack package's tests pass, pack/ is what the generator writes
#    now, and the server binary's `wazuh pack export` writes the same files.
# 3. The catalogue's ledger of rule ids and its field table keep
#    everything main has: no offset moved or gone, no field retyped; and
#    the vector file has exactly the catalogue's vectors, so the proof
#    can't get shorter with the generator (cmd/wazuh-compare).
# 4. For each version in .github/test-wazuh/versions.txt, a manager from
#    Wazuh's image:
#    - install.sh installs the pack (every vector through logtest, then a
#      reload or a restart), wazuh-analysisd -t passes, every vector raises
#      its rule through logtest as a JSON line and in a syslog frame
#      (neodesk_pack.py), and every row's event raises its rule when the
#      manager reads it from a file and from its syslog receiver, with the
#      same decoded data both ways (deliver.py);
#    - a site decoder that is a child of the pack's decoder stays loaded
#      for all of the above, and a line meant for it reaches it;
#    - a site's rules in local_rules.xml on one of the pack's ids load (the
#      pack's files load first), the install passes and names the site rule
#      as an override, --uninstall refuses while it is there; a site rule
#      that takes one of the pack's ids (warning 7612) stops the install;
#    - a pack file edited by hand, a file under a pack name the pack didn't
#      write and a pack file without a record are refused by install and
#      uninstall and stay as they were; a pack with another base than the
#      installed one is refused;
#    - packs with a manifest that has an unknown key or a key twice, lacks a
#      file, has a wrong hash, or a pack folder that is a link are refused;
#    - a restart that times out and a record that can't be saved put the
#      previous files and record back (faults injected through
#      NEODESK_PACK_TEST_FAULT);
#    - install.sh --uninstall removes the pack. On the first version also
#      a pack exported with --base 101000, at the moved ids;
#    - main's pack, installed with main's install.sh, is updated by this
#      one; a record that can't be saved during that update puts main's
#      files back and leaves ossec.conf as it was;
#    - the endpoint rules on Wazuh's own rules go through analysisd's event
#      socket as the events of agents (endpoint.py): a Windows event, a
#      Linux log line and a line of the device audit file, each sequence
#      with agents of its own; with Wazuh's Windows security rules left out
#      (rule_exclude) the rules on them never answer, the rest load and
#      pass; the sequences start once a canary event sent the same way has
#      raised its alert;
#    - a real agent of Wazuh's image reads the device audit file at the
#      app's Linux path (agent-check.sh): a direct session raises 117094 on
#      that agent through the device decoder, a session through an unknown
#      ID server 117908, a session and then gpasswd 117915; the output holds
#      no agent key. Wazuh has agent images only for some versions; the
#      check fails when no version had one;
#    - every sequence of the correlation rules goes through logtest, each
#      in a session of its own, as a JSON line and in a syslog frame, with
#      the lists each needs written for it and put back after, and the
#      sequences of rules 117900 to 117902 also through the file and
#      syslog, read back from alerts.json;
#    - the pack's lines in ossec.conf are added inside the ruleset
#      section; edited, removed or doubled by hand they make install and
#      uninstall refuse; a list with entries survives an update and an
#      uninstall; a successful uninstall leaves ossec.conf as it was before
#      the first install, no list it shipped unchanged and no state folder;
#    - the correlation rules replaced by a site's own rules (overwrite) take
#      other hours, days and time frames, and one switched off stays quiet
#      (overrides.py), whatever the clock of the run;
#    - the generated time rules answer on both sides of their hours and
#      days on a clock test-clock.c and clock.py move to a weekday and a
#      weekend, by day and at night, whatever the day of the run;
#    - the scripts that read alerts.json (alerts.py) get every alert across
#      the day change, when analysisd links alerts.json to the new day's
#      file and monitord compresses the old one (daychange.py, on a clock
#      moved to just before midnight);
#    - a rollback leaves a list and ossec.conf that someone changed after
#      the install wrote them, and takes back only the pack's lines;
#    - faults and shortcuts go through check_install.py, never through the
#      shipped installer;
#    - no rule description of the pack is one of Wazuh's own.
# 5. The folder integrations/export.py writes for github.com/wazuh/integrations
#    installs as its README says and passes its own cases on each version
#    (integrations/check.sh).
# 6. The dashboards match the generator and pass dashboards/check.sh on
#    both versions, using the manager, indexer, dashboard and Chromium.
#
# A failed step doesn't stop the others; the script exits 1 at the end
# and lists what failed. WAZUH_VERSIONS="4.14.11" runs only the versions
# named; WAZUH_AGENT_REQUIRED=no lets a run whose versions have no agent
# image pass without the real agent check.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
here="$PWD"
repo="$(cd ../.. && pwd)"
server="$repo/neodesk-server"
tmp="$(mktemp -d)"
run="${WAZUH_CHECK_PREFIX:-wz-pack}-$(basename "$tmp" | tr -dc '[:alnum:]' | tr '[:upper:]' '[:lower:]' | tail -c 7)"
moved_base=101000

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

check_pack_version() {
    local main_pack="$1" this_pack="$2" rc main_version this_version
    if diff -qr "$main_pack" "$this_pack" >/dev/null; then
        return 0
    else
        rc=$?
    fi
    if [ "$rc" -ne 1 ]; then
        fail "comparing this pack with main's"
        return
    fi
    main_version="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$main_pack/manifest.json")"
    this_version="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$this_pack/manifest.json")"
    [ "$this_version" -gt "$main_version" ] ||
        fail "the pack's version $this_version is not higher than main's $main_version (go test ./console/wazuh/pack -run TestPackIsCheckedIn -update)"
}

if [ -n "${WAZUH_VERSIONS:-}" ]; then
    read -r -a versions <<<"$WAZUH_VERSIONS"
else
    mapfile -t versions < <(grep -Ev '^[[:space:]]*(#|$)' "$repo/.github/test-wazuh/versions.txt")
fi
[ "${#versions[@]}" -gt 0 ] || { echo "no Wazuh versions to check" >&2; exit 1; }

# The images are large: pull them while the other checks run
pulls=()
for v in "${versions[@]}"; do
    docker pull -q "wazuh/wazuh-manager:$v" >"$tmp/pull-$v.log" 2>&1 &
    pulls+=("$!")
done

echo "Checking the pack and dashboard scripts with shellcheck"
shellcheck_image=koalaman/shellcheck:v0.10.0
shellcheck_digest=sha256:2097951f02e735b613f4a34de20c40f937a6c8f18ecb170612c88c34517221fb
docker run --rm --name "$run-shellcheck" --network none --mount "type=bind,source=$repo,target=/mnt,readonly" \
    "$shellcheck_image@$shellcheck_digest" /mnt/contrib/wazuh/{install,check,agent-check}.sh \
    /mnt/contrib/wazuh/dashboards/{import,check}.sh /mnt/contrib/wazuh/integrations/check.sh \
    /mnt/.github/test-wazuh/up.sh || fail "shellcheck"

echo "Running the installer's own tests"
python3 "$here/neodesk_pack.py" selftest || fail "neodesk_pack.py selftest"

echo "Running the pack package's tests (pack/ is what the generator writes)"
(cd "$server" && go test -mod=readonly ./console/wazuh/pack -count=1) ||
    fail "the pack package's tests (pack/ differs from the generator? go test ./console/wazuh/pack -run TestPackIsCheckedIn -update)"

echo "Checking the generated dashboard file"
(cd "$server" && go test -mod=readonly ./console/wazuh/dashboards -count=1) ||
    fail "the dashboards package's tests"

echo "Building the server to export the pack"
if (cd "$server" && go build -mod=readonly -o "$tmp/neodesk-server" .); then
    if ! "$tmp/neodesk-server" wazuh pack export --out "$tmp/default" >/dev/null || ! diff -r "$here/pack" "$tmp/default"; then
        fail "neodesk-server wazuh pack export writes other files than pack/"
    fi
    "$tmp/neodesk-server" wazuh pack export --base "$moved_base" --out "$tmp/moved" >/dev/null ||
        fail "neodesk-server wazuh pack export --base $moved_base"
else
    fail "building the server"
fi

echo "Comparing the ledger and the field table with main, and the vectors with the catalogue"
# Main's catalogue, without changing the repository this runs in: CI's
# checkout is a shallow throwaway, so a shallow fetch there is fine; on a
# developer's machine origin/main is read as it is, and without one main is
# fetched into a throwaway repository in the temp folder
main_ref=""
if [ "${GITHUB_ACTIONS:-}" = true ]; then
    git -C "$repo" fetch --quiet --no-tags --depth=1 origin main && main_ref=FETCH_HEAD && main_git=(git -C "$repo")
elif git -C "$repo" rev-parse --verify --quiet refs/remotes/origin/main >/dev/null; then
    main_ref=refs/remotes/origin/main && main_git=(git -C "$repo")
else
    git init --quiet --bare "$tmp/main.git" &&
        git -C "$tmp/main.git" fetch --quiet --no-tags --depth=1 "$(git -C "$repo" remote get-url origin)" main &&
        main_ref=FETCH_HEAD && main_git=(git -C "$tmp/main.git")
fi
if [ -n "$main_ref" ]; then
    echo "  main's catalogue from $main_ref"
    mkdir -p "$tmp/main"
    "${main_git[@]}" archive "$main_ref" neodesk-server/console/wazuh/catalogue contrib/wazuh | tar -x -C "$tmp/main"
    (cd "$server" && go run -mod=readonly ./cmd/wazuh-compare -main "$tmp/main/neodesk-server/console/wazuh/catalogue" \
        -vectors "$here/pack/neodesk_vectors.jsonl") ||
        fail "the ledger or the field table breaks what main has, or the vectors are not the catalogue's"
    if [ -d "$tmp/main/contrib/wazuh/pack" ]; then
        check_pack_version "$tmp/main/contrib/wazuh/pack" "$here/pack"
    fi
else
    fail "fetching main"
fi

# What runs in the manager before Wazuh starts: no vulnerability feed
# (gigabytes nothing here reads), a syslog receiver and two files the
# manager reads with log_format json (NeoDesk's own and the device audit
# file), for deliver.py
mkdir -p "$tmp/scripts"
cat > "$tmp/scripts/10-neodesk-pack.sh" <<'EOF'
#!/bin/bash
set -e
sed -i '/<vulnerability-detection>/,/<\/vulnerability-detection>/ s|<enabled>yes</enabled>|<enabled>no</enabled>|' /var/ossec/etc/ossec.conf
# Four logtest sessions side by side: the sequences take a session each
sed -i '/<rule_test>/,/<\/rule_test>/ s|<threads>1</threads>|<threads>4</threads>|' /var/ossec/etc/ossec.conf
mkdir -p /var/lib/neodesk /var/lib/neodesk-audit
touch /var/lib/neodesk/neodesk.json /var/lib/neodesk-audit/device-audit.json
cat >> /var/ossec/etc/ossec.conf <<'XML'
<ossec_config>
  <remote>
    <connection>syslog</connection>
    <port>514</port>
    <protocol>tcp</protocol>
    <allowed-ips>127.0.0.0/8</allowed-ips>
  </remote>
  <localfile>
    <log_format>json</log_format>
    <location>/var/lib/neodesk/neodesk.json</location>
  </localfile>
  <localfile>
    <log_format>json</log_format>
    <location>/var/lib/neodesk-audit/device-audit.json</location>
  </localfile>
</ossec_config>
XML
EOF
chmod 0755 "$tmp/scripts/10-neodesk-pack.sh"

py=/var/ossec/framework/python/bin/python3

# The test clock (test-clock.c): preloaded into the test managers, it does
# nothing until clock.py moves the clock at the end of a version's checks
mkdir -p "$tmp/clock"
if cc -shared -fPIC -O2 -fno-stack-protector -o "$tmp/clock/test-clock.so" "$here/test-clock.c"; then
    clock_env=(-e LD_PRELOAD=/neodesk-test-clock/test-clock.so)
else
    fail "building the test clock (test-clock.c needs a C compiler)"
    clock_env=()
fi

# ready <container> <seconds>: analysisd, remoted and logcollector run and
# the logtest socket answers
ready() {
    local c="$1" end=$((SECONDS + $2))
    # wazuh-control status exits 1 while any daemon is off, also the ones
    # this setup never starts. The logtest socket can exist while analysisd
    # still refuses connections (seen on 4.10.5 right after a restart), so
    # the last test is a real logtest request
    until docker exec "$c" sh -c 'test -S /var/ossec/queue/sockets/logtest || exit 1
            st="$(/var/ossec/bin/wazuh-control status || true)"
            for d in analysisd remoted logcollector; do echo "$st" | grep -q "wazuh-$d is running" || exit 1; done' \
            >/dev/null 2>&1 &&
        docker exec "$c" "$py" -c 'import sys
sys.path.insert(0, "/neodesk")
import neodesk_pack as n
s = n.Session("/var/ossec/queue/sockets/logtest")
s.process("Dec  5 10:15:00 desk-01 check: ready", "syslog", "check")
s.close()' >/dev/null 2>&1; do
        if [ "$SECONDS" -ge "$end" ]; then
            docker logs --tail 80 "$c" 2>&1 || true
            echo "  the manager's logtest didn't answer within $2 s"
            return 1
        fi
        sleep 3
    done
}

rules=/var/ossec/etc/rules
decoders=/var/ossec/etc/decoders
lists=/var/ossec/etc/lists
conf=/var/ossec/etc/ossec.conf
state=/var/ossec/var/neodesk-pack
record=$state/installed.json
pack_lists="neodesk-servers neodesk-critical-devices neodesk-operators neodesk-device-agents neodesk-work-hours"
begin_mark='<!-- neodesk-content-pack lists: begin'

# installed <container>: whether a file of the pack is on the manager
installed() {
    docker exec "$1" sh -c "test -e $rules/0011-neodesk_rules.xml || test -e $decoders/0011-neodesk_decoders.xml || test -e $rules/0012-neodesk_correlation.xml ||
        test -e $rules/1000-neodesk_endpoint.xml || test -e $decoders/0005-neodesk_device_decoders.xml"
}

# put <container> <path> <text>: write a file in the manager as Wazuh's own
put() {
    printf '%s\n' "$3" | docker exec -i "$1" sh -c "cat > '$2' && chown wazuh:wazuh '$2' && chmod 0660 '$2'"
}

# fingerprint <container>: the hashes of the pack's files, its lists,
# ossec.conf and the record
fingerprint() {
    docker exec "$1" sh -c "cd $lists && sha256sum $rules/0011-neodesk_rules.xml $rules/0012-neodesk_correlation.xml \
        $rules/1000-neodesk_endpoint.xml $decoders/0005-neodesk_device_decoders.xml $decoders/0011-neodesk_decoders.xml $pack_lists $conf $record 2>&1" || true
}

# conf_edit <container> <label> <python expression on text>: change
# ossec.conf by hand, check that install and uninstall refuse and change
# nothing, then put it back
conf_edit() {
    local c="$1" label="$2" expr="$3"
    docker exec "$c" cp -p "$conf" /tmp/ossec.conf.keep
    docker exec "$c" "$py" -c "
import sys
p = '$conf'
text = open(p).read()
new = $expr
assert new != text, 'the edit changed nothing'
open(p, 'w').write(new)" || { fail "$v: editing ossec.conf for $label"; return; }
    refused "$c" "an install with $label" "conf-$label" --yes
    refused "$c" "--uninstall with $label" "conf-$label-uninstall" --uninstall --yes
    docker exec "$c" cp -p /tmp/ossec.conf.keep "$conf"
}

# install <container> <label> <args...>: run install.sh, keep its output in
# $out and return its status. FAULT injects a fault into the run.
out=""
install() {
    local c="$1" label="$2" status=0
    shift 2
    if [ -n "${FAULT:-}" ]; then
        # Faults and shortcuts live in the test's own wrapper; the shipped
        # installer has none
        out="$(docker exec -e NEODESK_PACK_TEST_FAULT="$FAULT" "$c" "$py" -I /neodesk/check_install.py "$@" 2>&1)" || status=$?
    else
        out="$(docker exec "$c" bash /neodesk/install.sh "$@" 2>&1)" || status=$?
    fi
    printf '%s\n' "$out" | sed "s/^/  [$label] /"
    return "$status"
}

# refused <container> <what> <label> <args...>: install.sh must refuse and
# change nothing
refused() {
    local c="$1" label="$2" before
    shift 2
    before="$(fingerprint "$c")"
    if install "$c" "$@"; then
        fail "$v: $label was taken"
    fi
    [ "$(fingerprint "$c")" = "$before" ] || fail "$v: $label changed the pack's files or the record"
}

site_rules='<group name="local,">
  <rule id="104211" level="12">
    <if_sid>117575</if_sid>
    <description>Site rule on the pack rule for role_changed</description>
  </rule>
  <rule id="104213" level="13">
    <if_sid>104211</if_sid>
    <description>Site rule on the site rule</description>
  </rule>
</group>'
site_duplicate='<group name="local,">
  <rule id="117575" level="12">
    <if_sid>5716</if_sid>
    <description>Site rule that takes one of the pack ids</description>
  </rule>
</group>'
site_decoder='<decoder name="site-neodesk-child">
  <parent>neodesk</parent>
  <prematch type="pcre2">^site-marker </prematch>
  <regex type="pcre2">^site-marker (\S+)</regex>
  <order>site_value</order>
</decoder>'

# Packs the installer must refuse, and a variant of the pack that differs
# from it, all made from pack/ (on the host, mounted into the manager)
mkdir -p "$tmp/packs"
python3 - "$here/pack" "$tmp/packs" <<'PY'
import hashlib, json, os, shutil, sys
src, out = sys.argv[1:]
def make(name, change=None, raw=None):
    d = os.path.join(out, name)
    shutil.copytree(src, d)
    m = json.load(open(os.path.join(d, "manifest.json")))
    if change:
        change(d, m)
    text = json.dumps(m, indent=2)
    if raw:
        text = raw(text)
    open(os.path.join(d, "manifest.json"), "w").write(text)
def rehash(d, m):
    for f in m["files"]:
        data = open(os.path.join(d, f["name"]), "rb").read()
        f["sha256"], f["size"] = hashlib.sha256(data).hexdigest(), len(data)
def variant(d, m):
    p = os.path.join(d, "0011-neodesk_rules.xml")
    text = open(p).read()
    assert "NeoDesk: Role changed<" in text
    open(p, "w").write(text.replace("NeoDesk: Role changed<", "NeoDesk: Role changed (variant)<"))
    rehash(d, m)
make("variant", variant)
make("extra-key", lambda d, m: m.update(extra=True))
make("duplicate-key", raw=lambda t: t.replace('"name": ', '"name": "neodesk-wazuh-content-pack", "name": ', 1))
make("missing-file", lambda d, m: os.remove(os.path.join(d, "neodesk_vectors.jsonl")))
make("wrong-hash", lambda d, m: m["files"][1].update(sha256="0" * 64))
os.symlink("variant", os.path.join(out, "linked-folder"))
PY

first=yes
agent_checked=()
for i in "${!versions[@]}"; do
    v="${versions[$i]}"
    started=$SECONDS
    echo "Wazuh $v"
    if ! wait "${pulls[$i]}"; then
        cat "$tmp/pull-$v.log"
        fail "$v: pulling wazuh/wazuh-manager:$v"
        continue
    fi
    c="$run-${v//./-}"
    containers+=("$c")
    mounts=(--mount "type=bind,source=$tmp/scripts,target=/entrypoint-scripts,readonly"
        --mount "type=bind,source=$here,target=/neodesk,readonly"
        --mount "type=bind,source=$tmp/packs,target=/packs,readonly")
    [ -d "$tmp/moved" ] && mounts+=(--mount "type=bind,source=$tmp/moved,target=/neodesk-moved,readonly")
    mounts+=(--mount "type=bind,source=$tmp/clock,target=/neodesk-test-clock,readonly")
    docker run -d --name "$c" "${clock_env[@]}" "${mounts[@]}" "wazuh/wazuh-manager:$v" >/dev/null
    if ! ready "$c" 300; then
        fail "$v: the manager didn't start"
        continue
    fi
    echo "  manager up after $((SECONDS - started))s"
    conf_before="$(docker exec "$c" sha256sum "$conf")"

    # main's pack with main's install.sh, then the update to this one; a
    # failure while saving the record puts main's files back and leaves
    # ossec.conf alone
    if [ -d "$tmp/main/contrib/wazuh/pack" ]; then
        echo "  main's pack, then the update"
        docker cp "$tmp/main/contrib/wazuh" "$c:/neodesk-main" >/dev/null
        if docker exec "$c" bash /neodesk-main/install.sh --yes >"$tmp/main-install.log" 2>&1; then
            FAULT=record-save,skip-checks refused "$c" "an update over main's pack whose record can't be saved" update-record-save --yes
            ready "$c" 180 || fail "$v: logtest didn't answer after the failed update over main's pack"
        else
            sed 's/^/  [main] /' "$tmp/main-install.log"
            fail "$v: main's install.sh"
        fi
    fi

    # install.sh runs every vector and the sequences that need no list
    # entries through logtest and names each one that fails; without the
    # pack installed the steps below have nothing to check
    if ! install "$c" install --yes; then
        fail "$v: install.sh"
        docker rm -f -v "$c" >/dev/null 2>&1 || true
        continue
    fi
    ready "$c" 180 || fail "$v: the manager didn't come back after the install"
    grep -q 'pack version [0-9]* is installed' <<<"$out" || fail "$v: install.sh didn't say the pack is installed"
    docker exec "$c" grep -q '"schema": 3' "$record" || fail "$v: the record isn't of schema 3 after the update"
    docker exec "$c" grep -qF "$begin_mark" "$conf" || fail "$v: ossec.conf lacks the pack's lines"
    for l in $pack_lists; do
        docker exec "$c" grep -qF "<list>etc/lists/$l</list>" "$conf" || fail "$v: ossec.conf doesn't declare $l"
        docker exec "$c" test -f "$lists/$l" || fail "$v: $l isn't installed"
    done

    echo "  the lists as shipped pass the validator of Wazuh's API"
    docker exec "$c" "$py" -c '
import glob, sys
from wazuh.core.cdb_list import validate_cdb_list
bad = 0
for f in sorted(glob.glob("/neodesk/pack/neodesk-*")):
    try:
        validate_cdb_list(open(f).read())
    except Exception as e:
        bad += 1
        print("  %s: %s" % (f, e))
sys.exit(1 if bad else 0)' || fail "$v: Wazuh's API (PUT /lists/files) would refuse a list the pack ships"

    echo "  every sequence of the correlation rules, with the lists each needs"
    docker exec "$c" "$py" /neodesk/neodesk_pack.py logtest --sequences /neodesk/pack/neodesk_sequences.jsonl \
        --set-lists --threads 4 --quiet || fail "$v: the sequences of the correlation rules through logtest"
    docker exec "$c" "$py" /neodesk/deliver.py --sequences /neodesk/pack/neodesk_sequences.jsonl --rules 900,901,902 \
        --file /var/lib/neodesk/neodesk.json --syslog 127.0.0.1:514 || fail "$v: the sequences of rules 117900 to 117902 through the file and syslog"

    echo "  the endpoint rules through analysisd's event socket, as agents' events"
    docker exec "$c" "$py" /neodesk/endpoint.py --sequences /neodesk/pack/neodesk_sequences.jsonl ||
        fail "$v: the endpoint rules through the manager's event socket"
    echo "  the endpoint rules with Wazuh's Windows security rules left out"
    docker exec "$c" cp -p "$conf" /tmp/ossec.conf.endpoint
    docker exec "$c" sed -i '0,/<rule_dir>etc\/rules<\/rule_dir>/s//<rule_dir>etc\/rules<\/rule_dir>\n    <rule_exclude>0580-win-security_rules.xml<\/rule_exclude>/' "$conf"
    if docker exec "$c" sh -c '/var/ossec/bin/wazuh-analysisd -t >/tmp/analysisd-t.log 2>&1'; then
        docker exec "$c" /var/ossec/bin/wazuh-control restart >/dev/null 2>&1 || true
        if ready "$c" 180; then
            docker exec "$c" "$py" /neodesk/endpoint.py --sequences /neodesk/pack/neodesk_sequences.jsonl --absent 910 ||
                fail "$v: the endpoint rules with rule 60154 left out"
            docker exec "$c" "$py" /neodesk/neodesk_pack.py logtest --vectors /neodesk/pack/neodesk_vectors.jsonl --quiet ||
                fail "$v: the vectors with Wazuh's Windows security rules left out"
        else
            fail "$v: the manager didn't come back with Wazuh's Windows security rules left out"
        fi
    else
        docker exec "$c" cat /tmp/analysisd-t.log | grep -v INFO | tail -5
        fail "$v: wazuh-analysisd -t refuses the pack with Wazuh's Windows security rules left out"
    fi
    docker exec "$c" cp -p /tmp/ossec.conf.endpoint "$conf"
    docker exec "$c" /var/ossec/bin/wazuh-control restart >/dev/null 2>&1 || true
    ready "$c" 180 || fail "$v: the manager didn't come back after the endpoint checks"

    echo "  a real agent reading the device audit file"
    agent_status=0
    bash "$here/agent-check.sh" "$c" "$v" "$c" || agent_status=$?
    case "$agent_status" in
        0) agent_checked+=("$v") ;;
        2) ;;
        *) fail "$v: the device audit file through a real agent" ;;
    esac

    echo "  correlation rules replaced by a site's own: other hours and days, one switched off, a short time frame"
    docker exec "$c" "$py" /neodesk/overrides.py --pack /neodesk/pack || fail "$v: the correlation rules with a site's overrides"

    echo "  no rule description is one of Wazuh's own"
    docker exec "$c" "$py" -c '
import glob, re, sys
def descriptions(paths):
    out = set()
    for p in paths:
        for d in re.findall(r"<description>([^<]*)</description>", open(p, errors="replace").read()):
            out.add(re.sub(r"\s+", " ", d).strip().lower())
    return out
ours = {d[len("neodesk: "):] if d.startswith("neodesk: ") else d for d in descriptions(glob.glob("/neodesk/pack/*.xml"))}
same = sorted(ours & descriptions(glob.glob("/var/ossec/ruleset/rules/*.xml")))
for d in same:
    print("same description as a stock rule:", d)
print("%d descriptions of the pack, %d the same as a stock rule" % (len(ours), len(same)))
sys.exit(1 if same else 0)' || fail "$v: a rule description of the pack is one of Wazuh's"

    # A site's own child of the pack's decoder, loaded for the checks of both
    # ways of arrival: it must not take NeoDesk's lines away from the pack's
    # JSON child. The install again loads it and runs the vectors with it.
    put "$c" "$decoders/local_decoder.xml" "$site_decoder"
    FAULT=skip-checks install "$c" with-site-decoder --yes || fail "$v: install.sh with a site child decoder loaded"
    ready "$c" 180 || fail "$v: logtest didn't answer after the install with a site's child decoder"
    docker exec "$c" sh -c '/var/ossec/bin/wazuh-analysisd -t 2>&1 | grep -v INFO: || true; /var/ossec/bin/wazuh-analysisd -t >/dev/null 2>&1' ||
        fail "$v: wazuh-analysisd -t"
    docker exec "$c" "$py" /neodesk/neodesk_pack.py logtest --vectors /neodesk/pack/neodesk_vectors.jsonl --quiet ||
        fail "$v: logtest with a site child decoder loaded"
    docker exec "$c" "$py" /neodesk/deliver.py --vectors /neodesk/pack/neodesk_vectors.jsonl \
        --file /var/lib/neodesk/neodesk.json --syslog 127.0.0.1:514 || fail "$v: delivery through the file and syslog"
    # A line meant for the site's decoder reaches it, and none of the pack's rules
    docker exec "$c" "$py" -c '
import sys
sys.path.insert(0, "/neodesk")
import neodesk_pack as n
s = n.Session("/var/ossec/queue/sockets/logtest")
o = s.process("Dec  5 10:15:00 desk-01 neodesk: site-marker hello", "syslog", "198.51.100.10")
s.close()
rid = int(o.get("rule", {}).get("id", 0))
ok = o.get("data", {}).get("site_value") == "hello" and not 117000 <= rid < 118000
print("site decoder: %s (data %s, rule %s)" % ("reached" if ok else "NOT reached", o.get("data"), rid or "none"))
sys.exit(0 if ok else 1)' || fail "$v: a line for the site's child decoder didn't reach it"
    # Without the pack the site decoder has no parent; it goes before the
    # removals below
    docker exec "$c" rm -f "$decoders/local_decoder.xml"

    echo "  a site's own rules on the pack's ids"
    put "$c" "$rules/local_rules.xml" "$site_rules"
    # A pack rule whose stock parent this Wazuh lacks (117911 on 4.10) is
    # left out by design; any other 7617 is a dropped rule
    if docker exec "$c" /var/ossec/bin/wazuh-analysisd -t 2>&1 | grep -E '\(7617\)' |
        grep -vE "Signature ID '[0-9]{1,5}' .* of rule '117[0-9]{3}'"; then
        fail "$v: Wazuh drops a site rule in local_rules.xml that hangs on the pack (the pack doesn't load first)"
    fi
    if install "$c" site --yes; then
        grep -q 'override \[json\] audit_action role_changed: your rule 104213 hangs on 117575' <<<"$out" ||
            fail "$v: the install didn't name the site's rule 104213 as an override"
    else
        fail "$v: install.sh with a site rule on the pack's ids"
    fi
    ready "$c" 180 || fail "$v: logtest didn't answer after the install with a site's rules"
    refused "$c" "--uninstall while a site rule hangs on the pack" uninstall-with-site-rules --uninstall --yes
    docker exec "$c" rm -f "$rules/local_rules.xml"

    echo "  packs the installer refuses"
    for bad in extra-key duplicate-key missing-file wrong-hash linked-folder; do
        refused "$c" "the pack with $bad" "$bad" --pack "/packs/$bad" --yes
    done
    if [ -d "$tmp/moved" ]; then
        refused "$c" "a pack with another base than the installed one" other-base --pack /neodesk-moved --yes
    fi

    echo "  faults after the first write"
    FAULT=restart-timeout,skip-checks refused "$c" "a restart that times out" restart-timeout --pack /packs/variant --yes --restart
    ready "$c" 180 || fail "$v: the manager didn't come back after the rollback's restart"
    FAULT=record-save,skip-checks refused "$c" "a record that can't be saved" record-save --pack /packs/variant --yes

    echo "  the pack's lines in ossec.conf edited by hand"
    conf_edit "$c" "a pack line edited" "text.replace('<list>etc/lists/neodesk-servers</list>', '<list>etc/lists/neodesk-servers</list> ', 1)"
    conf_edit "$c" "the pack lines removed" "text[:text.index('    $begin_mark')] + text[text.index('lists: end -->') + len('lists: end -->') + 1:]"
    conf_edit "$c" "a pack list declared twice" "text.replace('<rule_dir>etc/rules</rule_dir>', '<rule_dir>etc/rules</rule_dir>\n    <list>etc/lists/neodesk-servers</list>', 1)"
    conf_edit "$c" "a pack list declared as its .cdb" "text.replace('<rule_dir>etc/rules</rule_dir>', '<rule_dir>etc/rules</rule_dir>\n    <list>etc/lists/neodesk-critical-devices.cdb</list>', 1)"
    conf_edit "$c" "a second ruleset section" "text + '<ossec_config>\n  <ruleset>\n    <rule_dir>etc/rules</rule_dir>\n  </ruleset>\n</ossec_config>\n'"

    echo "  a list with entries stays through an update and an uninstall"
    docker exec "$c" sh -c "echo 'vector-kept-device:Kept by the site' >> $lists/neodesk-critical-devices"
    FAULT=skip-checks install "$c" variant --pack /packs/variant --yes || fail "$v: installing a changed pack over the installed one"
    docker exec "$c" grep -q vector-kept-device "$lists/neodesk-critical-devices" || fail "$v: the update replaced a list with entries"
    grep -q 'keeping etc/lists/neodesk-critical-devices' <<<"$out" || fail "$v: the update didn't say it keeps the list with entries"
    ready "$c" 180 || fail "$v: logtest didn't answer after installing a changed pack"

    echo "  files the record doesn't confirm"
    docker exec "$c" sh -c "echo '<!-- edited -->' >> $rules/0011-neodesk_rules.xml"
    refused "$c" "an install over a pack file edited by hand" edited --yes
    refused "$c" "--uninstall of a pack file edited by hand" edited-uninstall --uninstall --yes
    docker exec "$c" sh -c "sed -i '\$d' $rules/0011-neodesk_rules.xml"
    docker exec "$c" mv "$record" /tmp/record.json
    refused "$c" "an install without a record" no-record --yes
    docker exec "$c" mv /tmp/record.json "$record"
    install "$c" uninstall --uninstall --yes || fail "$v: install.sh --uninstall"
    ! installed "$c" || fail "$v: the pack's files are still there after --uninstall"
    grep -q 'kept etc/lists/neodesk-critical-devices' <<<"$out" || fail "$v: --uninstall didn't say it keeps the list with entries"
    docker exec "$c" grep -q vector-kept-device "$lists/neodesk-critical-devices" || fail "$v: --uninstall removed a list with entries"
    docker exec "$c" rm -f "$lists/neodesk-critical-devices" "$lists/neodesk-critical-devices.cdb"
    for l in $pack_lists; do
        docker exec "$c" test ! -e "$lists/$l" || fail "$v: --uninstall left $l behind"
        if docker exec "$c" test -e "$lists/$l.cdb"; then
            grep -q "left etc/lists/$l.cdb" <<<"$out" || fail "$v: --uninstall left $l.cdb without saying so"
        fi
    done
    docker exec "$c" sh -c "rm -f $lists/neodesk-*.cdb"
    docker exec "$c" test ! -e "$state" || fail "$v: --uninstall left $state behind"
    [ "$(docker exec "$c" sha256sum "$conf")" = "$conf_before" ] || fail "$v: ossec.conf after --uninstall differs from before the first install"

    echo "  a rollback leaves what others changed meanwhile"
    if FAULT=change-during-check install "$c" change-during-check --yes; then
        fail "$v: an install whose checks failed was taken"
    fi
    docker exec "$c" grep -q vector-changed-meanwhile "$lists/neodesk-critical-devices" ||
        fail "$v: the rollback put back a list someone changed after the install wrote it"
    grep -q 'neodesk-critical-devices changed since this run wrote it' <<<"$out" ||
        fail "$v: the rollback didn't say it left the changed list"
    docker exec "$c" grep -q 'added by someone else while the install checked' "$conf" ||
        fail "$v: the rollback dropped a change made to ossec.conf meanwhile"
    if docker exec "$c" grep -qF "$begin_mark" "$conf"; then
        fail "$v: the rollback left the pack's lines in ossec.conf"
    fi
    ! installed "$c" || fail "$v: the rollback left the pack's files"
    docker exec "$c" test ! -e "$record" || fail "$v: the rollback left a record"
    for l in $pack_lists; do
        [ "$l" = neodesk-critical-devices ] && continue
        docker exec "$c" test ! -e "$lists/$l" || fail "$v: the rollback left $l, which nobody changed"
    done
    docker exec "$c" sh -c "rm -f $lists/neodesk-*; sed -i '/added by someone else while the install checked/d' $conf"
    [ "$(docker exec "$c" sha256sum "$conf")" = "$conf_before" ] || fail "$v: ossec.conf isn't back to how it was after the rollback test"
    ready "$c" 180 || fail "$v: logtest didn't answer after the uninstall and the rollback test"
    put "$c" "$rules/local_rules.xml" "$site_duplicate"
    refused "$c" "an install while a site rule takes one of the pack's ids" duplicate-id --yes
    grep -q '(7612)' <<<"$out" || fail "$v: the refusal of a duplicate id doesn't name warning 7612"
    docker exec "$c" rm -f "$rules/local_rules.xml"
    put "$c" "$rules/0011-neodesk_rules.xml" '<group name="site,"></group>'
    refused "$c" "an install over a file the pack didn't write" foreign --yes
    refused "$c" "--uninstall of a file the pack didn't write" foreign-uninstall --uninstall --yes
    docker exec "$c" rm -f "$rules/0011-neodesk_rules.xml"

    if [ "$first" = yes ] && [ -d "$tmp/moved" ]; then
        echo "  the pack at base $moved_base"
        FAULT=skip-checks install "$c" moved --pack /neodesk-moved --yes --restart || fail "$v: the pack exported with --base $moved_base"
        ready "$c" 180 || fail "$v: the manager didn't come back after a restart"
        docker exec "$c" "$py" /neodesk/neodesk_pack.py logtest --vectors /neodesk-moved/neodesk_vectors.jsonl \
            --sequences /neodesk-moved/neodesk_sequences.jsonl --set-lists --threads 4 --modes json \
            --base "$moved_base" --quiet || fail "$v: logtest at base $moved_base"
        install "$c" moved-uninstall --uninstall --yes || fail "$v: install.sh --uninstall at base $moved_base"
    fi
    first=no

    # Last, because moving the clock disturbs the manager's daemons: the
    # generated time rules on a clock clock.py moves to a weekday and a
    # weekend, by day and at night
    if [ "${#clock_env[@]}" -gt 0 ]; then
        echo "  the time rules on a moved clock"
        FAULT=skip-checks install "$c" clock-install --yes || fail "$v: installing the pack for the clock test"
        ready "$c" 180 || fail "$v: logtest didn't answer after installing the pack for the clock test"
        docker exec "$c" "$py" /neodesk/clock.py || fail "$v: the time rules on a moved clock"
        echo "  alerts.json read across the day change on a moved clock"
        docker exec "$c" "$py" /neodesk/daychange.py || fail "$v: reading alerts.json across the day change"
    fi

    docker rm -f -v "$c" >/dev/null 2>&1 || true
    echo "  Wazuh $v took $((SECONDS - started))s"
done

# WAZUH_AGENT_REQUIRED=no: a run of versions without agent images (CI runs
# each version on its own runner; the one with an image requires it)
if [ "${WAZUH_AGENT_REQUIRED:-yes}" != no ]; then
    [ "${#agent_checked[@]}" -gt 0 ] || fail "no version had a Wazuh agent image: the device audit file never went through a real agent"
fi

echo "The folder for github.com/wazuh/integrations, installed as its README says"
bash "$here/integrations/check.sh" "${versions[@]}" || fail "the folder for wazuh/integrations (integrations/check.sh)"

echo "Installing Playwright and headless Chromium for both dashboard checks"
export WZ_DASH_PYTHON="$tmp/dashboard-browser/bin/python"
if python3 -m venv "$tmp/dashboard-browser" &&
    "$WZ_DASH_PYTHON" -m pip install --quiet 'playwright==1.64.1' &&
    "$WZ_DASH_PYTHON" -m playwright install --only-shell chromium; then
    for v in "${versions[@]}"; do
        # The same saved objects must find correlation alerts at either base.
        dashboard_pack="$here/pack"
        if [[ "$v" == "${versions[0]}" && -f "$tmp/moved/manifest.json" ]]; then
            dashboard_pack="$tmp/moved"
        fi
        WZ_DASH_PACK="$dashboard_pack" WZ_DASH_PREVIOUS="$tmp/main/contrib/wazuh/dashboards" \
            bash "$here/dashboards/check.sh" "$v" || fail "$v: dashboards"
    done
else
    fail "installing Playwright and headless Chromium"
fi

if [ "${#failures[@]}" -gt 0 ]; then
    echo
    echo "The Wazuh pack check failed:"
    printf '  %s\n' "${failures[@]}"
    exit 1
fi
echo "The Wazuh pack passed on ${versions[*]}"
