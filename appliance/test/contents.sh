#!/bin/bash
#
# Inspects a built NeoDesk VM qcow2 image offline using debugfs to ensure no
# machine-specific state, credentials, keys, database, certs, logs, or snapshot
# apt sources remain inside the shipped disk image.
#
#   appliance/test/contents.sh IMAGE.qcow2

set -Eeuo pipefail

image=${1:?usage: contents.sh IMAGE.qcow2}
work=$(mktemp -d "${TMPDIR:-/tmp}/neodesk-vm-image-contents.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0

pass() { printf 'ok   %s\n' "$*"; }
fail() {
	printf 'FAIL %s\n' "$*" >&2
	failures=$((failures + 1))
}

qemu-img convert -q -O raw "$image" "$work/disk.raw"
read -r start sectorsize < <(sfdisk -J "$work/disk.raw" | python3 -c '
import json, sys
t = json.load(sys.stdin)["partitiontable"]
p = max(t["partitions"], key=lambda p: p["size"])
print(p["start"], t.get("sectorsize", 512))')
fs="$work/disk.raw?offset=$((start * sectorsize))"
debugfs -R "stats" "$fs" 2>/dev/null | grep 'Filesystem magic number:  0xEF53' >/dev/null ||
	{ echo "contents.sh: no ext4 filesystem at sector $start of $image" >&2; exit 1; }

dbg() { debugfs -R "$1" "$fs" 2>/dev/null; }
exists() { dbg "stat $1" | grep '^Inode:' >/dev/null; }
size() { dbg "stat $1" | sed -n 's/.*Size: \([0-9]*\).*/\1/p' | head -n 1; }
files() {
	local dir=$1 line name type
	while read -r line; do
		IFS=/ read -r _ _ type _ _ name _ <<<"$line"
		case "$name" in . | .. | '') continue ;; esac
		if [ "${type:0:2}" = "04" ]; then
			files "$dir/$name"
		else
			printf '%s\n' "$dir/$name"
		fi
	done < <(dbg "ls -p $dir")
}

if [ "$(size /etc/machine-id)" = 0 ]; then
	pass "machine-id is empty"
else
	fail "/etc/machine-id is non-empty"
fi

for absent in /etc/neodesk/setup-code /opt/neodesk/db_v2.sqlite3 /opt/neodesk/id_ed25519 \
	/opt/neodesk/id_ed25519.pub /opt/neodesk/.api_key /opt/neodesk/.admin_credentials \
	/var/lib/systemd/random-seed /var/lib/cloud /etc/cloud; do
	if exists "$absent"; then
		fail "$absent exists in image"
	else
		pass "$absent absent"
	fi
done

if exists /etc/neodesk/appliance; then
	pass "/etc/neodesk/appliance marker present"
else
	fail "/etc/neodesk/appliance marker missing"
fi

# Root's units run the server's binary, so it is root's, in a folder where
# the server's account replaces only its own files (sticky)
bin=$(dbg "stat /opt/neodesk/neodesk-server")
folder=$(dbg "stat /opt/neodesk")
if grep -qE 'Mode: +0755' <<<"$bin" && grep -qE 'User: +0 ' <<<"$bin"; then
	pass "the server's binary belongs to root"
else
	fail "/opt/neodesk/neodesk-server: $(grep -E 'Mode:|User:' <<<"$bin" | tr '\n' ' ')"
fi
if grep -qE 'Mode: +03770' <<<"$folder" && grep -qE 'User: +0 ' <<<"$folder"; then
	pass "the server's folder is root's and sticky"
else
	fail "/opt/neodesk: $(grep -E 'Mode:|User:' <<<"$folder" | tr '\n' ' ')"
fi

# Verify no baked secrets in /etc/neodesk/neodesk.env
dbg "dump /etc/neodesk/neodesk.env $work/neodesk.env" >/dev/null
if grep -qE '^(SESSION_SECRET|REMOTE_TARGET_VAULT_KEY|DEFAULT_ADMIN_PASSWORD|INIT_ADMIN_PASS)=.+' "$work/neodesk.env"; then
	fail "/etc/neodesk/neodesk.env contains a non-empty per-machine secret"
else
	pass "/etc/neodesk/neodesk.env has no baked secrets"
fi

for d in /etc/ssh /opt/neodesk/ssl /opt/NeoDeskConsole/data /var/lib/systemd/network /var/lib/dhcp /home; do
	left=$(files "$d" | grep -v '^/etc/ssh/\(ssh_config\|sshd_config\|moduli\|ssh_import_id\)$' |
		grep -v '^/etc/ssh/\(ssh_config\|sshd_config\)\.d/' || true)
	if [ -n "$left" ]; then
		fail "$d holds per-machine files: $(tr '\n' ' ' <<<"$left")"
	else
		pass "$d holds no per-machine files"
	fi
done

journal=$(files /var/log/journal)
if [ -z "$journal" ]; then pass "no journal files"; else fail "journal files: $(tr '\n' ' ' <<<"$journal")"; fi

logs=""
while read -r f; do
	dbg "stat $f" | grep 'Type: regular' >/dev/null || continue
	[ "$(size "$f")" = 0 ] || logs+="$f "
done < <(files /var/log | grep -v '^/var/log/journal/')
if [ -z "$logs" ]; then pass "every log file is empty"; else fail "log files with content: $logs"; fi

dbg "dump /etc/shadow $work/shadow" >/dev/null
[ -s "$work/shadow" ] || fail "/etc/shadow unreadable"
root=$(awk -F: '$1 == "root" {print $2}' "$work/shadow")
case "$root" in
'!'* | '*'*) pass "root is locked" ;;
*) fail "root has a password" ;;
esac
users=$(awk -F: '$1 != "root" && $2 ~ /^\$/ {print $1}' "$work/shadow")
if [ -z "$users" ]; then pass "no account has a password"; else fail "accounts with a password: $users"; fi

if dbg "stat /etc/systemd/system/ssh.socket" | grep 'Fast link dest: "/dev/null"' >/dev/null; then
	pass "ssh.socket is masked"
else
	fail "ssh.socket is not masked"
fi

if exists /etc/apt/sources.list.d/neodesk-snapshot.sources; then
	fail "snapshot apt source still present"
elif ! exists /etc/apt/sources.list.d/debian.sources && ! exists /etc/apt/sources.list; then
	fail "live Debian apt sources missing"
else
	pass "live Debian apt sources restored"
fi

if [ "$failures" -gt 0 ]; then
	echo "$failures failed"
	exit 1
fi
echo "all passed"
