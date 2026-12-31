#!/bin/bash
#
# Boots the NeoDesk VM appliance qcow2 in QEMU on an +8G overlay and verifies:
#   - serial console shows HTTPS URL + first-run setup code
#   - port 80 redirects to HTTPS, plain port 3375 is closed, HTTPS /api/health answers
#   - first-run setup refuses wrong code, accepts valid code, signs in
#   - /api/server/status includes appliance_health
#   - SSH closed -> enable with test key -> yes on the VM's screen -> admin SSH + passwordless sudo + root/wrong-key refused -> disable
#   - root filesystem grew to the bigger overlay disk
#   - OS update settings update systemd timer drop-in
#   - clean ACPI shutdown and reboot: admin still signs in, setup code gone
#
#   appliance/test/boot.sh IMAGE.qcow2 [VERSION]

set -Eeuo pipefail

image=$(readlink -f "${1:?usage: boot.sh IMAGE.qcow2 [VERSION]}")
want_version=${2:-}
port=${APPLIANCE_TEST_PORT:-18000}
P_HTTP80=$port
P_PLAIN3375=$((port + 1))
P_HTTPS=$((port + 2))
P_SSH=$((port + 3))
P_MON=$((port + 4))
HTTP80=http://127.0.0.1:$P_HTTP80
PLAIN3375=http://127.0.0.1:$P_PLAIN3375
HTTPS=https://127.0.0.1:$P_HTTPS
work=$(mktemp -d "${TMPDIR:-/tmp}/neodesk-vm-boot-test.XXXXXX")
run=0
pid=""

step() { printf '\n=== %s\n' "$*"; }
pass() { printf 'ok   %s\n' "$*"; }
fail() {
	printf 'FAIL %s\n' "$*" >&2
	for f in "$work"/serial-*.log; do
		[ -f "$f" ] || continue
		printf -- '--- last lines of %s\n' "${f##*/}" >&2
		tail -n 50 "$f" | tr -d '\r' >&2
	done
	exit 1
}

cleanup() {
	[ -z "$pid" ] || kill "$pid" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT

accel=(-accel tcg -cpu max)
[ -w /dev/kvm ] && accel=(-accel kvm -cpu host)

start_vm() {
	run=$((run + 1))
	qemu-system-x86_64 -machine q35 "${accel[@]}" -smp 2 -m 3072 -display none \
		-serial "file:$work/serial-$run.log" \
		-monitor "tcp:127.0.0.1:$P_MON,server=on,wait=off" \
		-drive "file=$work/disk.qcow2,if=virtio,format=qcow2" \
		-nic "user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:$P_HTTP80-:80,hostfwd=tcp:127.0.0.1:$P_PLAIN3375-:3375,hostfwd=tcp:127.0.0.1:$P_HTTPS-:443,hostfwd=tcp:127.0.0.1:$P_SSH-:22" \
		-pidfile "$work/qemu.pid" -daemonize
	pid=$(cat "$work/qemu.pid")
}

stop_vm() {
	local i
	for i in $(seq 0 179); do
		if [ $((i % 15)) = 0 ]; then
			exec 3<>"/dev/tcp/127.0.0.1/$P_MON"
			printf 'system_powerdown\n' >&3
			sleep 1
			exec 3>&-
		fi
		kill -0 "$pid" 2>/dev/null || {
			pid=""
			return 0
		}
		sleep 1
	done
	fail "VM did not shut down within 3 minutes"
}

wait_for() {
	local what=$1 seconds=$2 i
	shift 2
	for ((i = 0; i < seconds; i++)); do
		"$@" >/dev/null 2>&1 && return 0
		kill -0 "$pid" 2>/dev/null || fail "VM stopped while waiting: $what"
		sleep 1
	done
	fail "$what (waited $seconds s)"
}

# screen_keys NAME...: keys pressed on the VM's screen, by QEMU's names
screen_keys() {
	local k
	for k in "$@"; do
		exec 3<>"/dev/tcp/127.0.0.1/$P_MON"
		printf 'sendkey %s\n' "$k" >&3
		sleep 1
		exec 3>&-
		sleep 3
	done
}

# wait_quietly SECONDS COMMAND...: whether the command succeeds in time
wait_quietly() {
	local seconds=$1 i
	shift
	for ((i = 0; i < seconds; i++)); do
		"$@" >/dev/null 2>&1 && return 0
		sleep 1
	done
	return 1
}

health() { curl -fsSk --max-time 5 "$HTTPS/api/health"; }
serial() { tr -d '\r' <"$work/serial-$run.log"; }
setup_code() { serial | sed -n 's/^Setup code for the first admin: \([A-Z0-9-]*\).*/\1/p' | tail -n 1; }
login_page() { curl -fsSk --max-time 5 -c "$work/jar" -b "$work/jar" "$HTTPS/api/auth/login-page"; }
csrf() { sed -n 's/.*"csrf_token":"\([^"]*\)".*/\1/p' <<<"$(login_page)"; }
req_json() {
	local method=$1 path=$2 body=$3
	curl -sSk --max-time 30 -o "$work/answer" -w '%{http_code}' -c "$work/jar" -b "$work/jar" \
		-X "$method" -H 'Content-Type: application/json' -H "X-CSRF-Token: $(csrf)" \
		--data-binary "$body" "$HTTPS$path"
}
ssh_banner() { timeout 5 bash -c "exec 3<>/dev/tcp/127.0.0.1/$P_SSH && head -c 4 <&3" 2>/dev/null || true; }
ssh_open() { [ "$(ssh_banner)" = "SSH-" ]; }
ssh_closed() { [ "$(ssh_banner)" != "SSH-" ]; }
run_ssh() {
	local key=$1 user=$2
	shift 2
	ssh -i "$key" -p "$P_SSH" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
		-o BatchMode=yes -o ConnectTimeout=5 -o LogLevel=ERROR "$user@127.0.0.1" "$@"
}

step "Creating +8G overlay disk and booting VM"
qemu-img create -q -f qcow2 -F qcow2 -b "$image" "$work/disk.qcow2"
qemu-img resize -q "$work/disk.qcow2" +8G
start_vm

step "Checking HTTPS health, port 80 redirect, and closed plain port 3375"
wait_for "HTTPS /api/health answers" 600 health
h=$(health)
grep -q '"status":"ok"' <<<"$h" || fail "/api/health unexpected: $h"
if [ -n "$want_version" ]; then
	grep -q "\"version\":\"$want_version\"" <<<"$h" || fail "/api/health version mismatch (want $want_version): $h"
fi
pass "HTTPS /api/health answers: $h"

redir=$(curl -sS --max-time 5 -o /dev/null -w '%{http_code} %{redirect_url}' "$HTTP80/login")
case "$redir" in
30[1278]\ https://*) pass "port 80 redirects to HTTPS ($redir)" ;;
*) fail "port 80 did not redirect to HTTPS: $redir" ;;
esac

if curl -sS -o /dev/null --max-time 3 "$PLAIN3375/health" 2>/dev/null; then
	fail "plain HTTP port 3375 answered outside the VM"
fi
pass "plain HTTP port 3375 is closed"

if ! ssh_closed; then
	fail "SSH port 22 is open before enabling"
fi
pass "SSH is off by default"

step "Checking serial console URL and first-run setup code"
wait_for "serial console shows setup code" 120 grep -a -q '^Setup code for the first admin: ' "$work/serial-$run.log"
grep -a -q 'NeoDesk: open https://' "$work/serial-$run.log" || fail "serial console missing URL"
code=$(setup_code)
[ -n "$code" ] || fail "empty setup code"
pass "serial console shows HTTPS URL and setup code"

password="Nd!$(od -An -N10 -tx1 /dev/urandom | tr -d ' \n')9A"
c=$(req_json POST /api/setup "{\"username\":\"admin\",\"password\":\"$password\",\"setup_code\":\"WRONG-CODE\"}")
[ "$c" = 403 ] || fail "wrong setup code answered $c (want 403): $(cat "$work/answer")"
pass "wrong setup code rejected (403)"

c=$(req_json POST /api/setup "{\"username\":\"admin\",\"password\":\"$password\",\"setup_code\":\"$code\"}")
[ "$c" = 201 ] || fail "valid setup answered $c (want 201): $(cat "$work/answer")"
pass "first admin created over HTTPS"

rm -f "$work/jar"
c=$(req_json POST /api/auth/login "{\"username\":\"admin\",\"password\":\"$password\"}")
[ "$c" = 200 ] || fail "sign-in answered $c: $(cat "$work/answer")"
pass "admin signed in over HTTPS"

step "Checking Admin Home appliance health and /api/settings/updates/appliance"
status_json=$(curl -fsSk --max-time 10 -b "$work/jar" "$HTTPS/api/server/status")
grep -q '"appliance_health"' <<<"$status_json" || fail "/api/server/status missing appliance_health: $status_json"
grep -q '"self_signed":true' <<<"$status_json" || fail "appliance_health missing self_signed TLS status: $status_json"
pass "/api/server/status exposes appliance_health"

app_json=$(curl -fsSk --max-time 10 -b "$work/jar" "$HTTPS/api/settings/updates/appliance")
grep -q '"appliance":true' <<<"$app_json" || fail "appliance view not appliance:true: $app_json"
pass "/api/settings/updates/appliance reports appliance:true"

step "Checking SSH enable, admin sudo, key isolation, OS settings, disk growth, and SSH disable"
ssh-keygen -q -t ed25519 -N '' -f "$work/good_key" -C test@boot
ssh-keygen -q -t ed25519 -N '' -f "$work/other_key" -C other@boot
good_pub=$(cat "$work/good_key.pub")

c=$(req_json PUT /api/settings/updates/appliance/ssh "{\"enabled\":true,\"keys\":\"$good_pub\",\"password\":\"$password\"}")
[ "$c" = 202 ] || fail "SSH enable answered $c: $(cat "$work/answer")"
ssh_waits() { curl -fsSk --max-time 10 -b "$work/jar" "$HTTPS/api/settings/updates/appliance" | grep -q '"confirm":\[{'; }
wait_for "the new key waits for the VM's screen" 60 ssh_waits
ssh_closed || fail "SSH opened before the key was confirmed on the VM's screen"
pass "a new SSH key waits for the VM's screen"
# The menu, its first entry (Allow an SSH key), then Yes and OK
for _ in 1 2 3; do
	screen_keys esc esc ret ret tab ret ret
	wait_quietly 20 ssh_open && break
done
wait_for "SSH opens on port 22" 10 ssh_open
wait_for "SSH accepts good key as admin" 30 run_ssh "$work/good_key" admin true
pass "SSH enabled with authorized key for admin"

sudo_out=$(run_ssh "$work/good_key" admin "sudo id -u")
[ "$sudo_out" = "0" ] || fail "admin sudo did not return uid 0: $sudo_out"
pass "admin has passwordless sudo"

if run_ssh "$work/other_key" admin true 2>/dev/null; then
	fail "SSH accepted unauthorized key"
fi
if run_ssh "$work/good_key" root true 2>/dev/null; then
	fail "SSH allowed root login"
fi
pass "SSH refuses unauthorized keys and root"

# Root's units run the server's binary: the server's account can't replace it
if run_ssh "$work/good_key" admin "sudo runuser -u neodesk -- sh -c 'cp /bin/true /opt/neodesk/other && mv -f /opt/neodesk/other /opt/neodesk/neodesk-server'" 2>/dev/null; then
	fail "the account neodesk replaced the server's binary"
fi
run_ssh "$work/good_key" admin "sudo runuser -u neodesk -- rm /opt/neodesk/other" || fail "the account neodesk can't write its folder"
owner=$(run_ssh "$work/good_key" admin "sudo stat -c '%U %a' /opt/neodesk/neodesk-server")
[ "$owner" = "root 755" ] || fail "the server's binary is $owner, want root 755"
pass "the server's binary is root's own"

# Check root filesystem grew past 34 GiB (32G base + 8G overlay)
root_gb=$(run_ssh "$work/good_key" admin "df -BG --output=size / | tail -n 1 | tr -dc '0-9'")
[ "$root_gb" -ge 34 ] || fail "root filesystem did not grow to +8G overlay (${root_gb}G)"
pass "root filesystem grew to ${root_gb}G"

# Configure OS update window and verify systemd drop-in over SSH
c=$(req_json PUT /api/settings/updates/appliance/os '{"window_start_hours":5,"window_hours":4,"restart":false}')
[ "$c" = 202 ] || fail "OS update settings answered $c: $(cat "$work/answer")"
wait_for "systemd apt-daily-upgrade window updated to 05:00" 45 \
	run_ssh "$work/good_key" admin "grep -q 'OnCalendar=\*-\*-\* 05:00' /etc/systemd/system/apt-daily-upgrade.timer.d/zz-neodesk-window-set.conf"
pass "OS security update window applied to systemd drop-in"

# Disable SSH again and verify port closes
c=$(req_json PUT /api/settings/updates/appliance/ssh "{\"enabled\":false,\"password\":\"$password\"}")
[ "$c" = 202 ] || fail "SSH disable answered $c: $(cat "$work/answer")"
wait_for "SSH closes again" 45 ssh_closed
pass "SSH switched off cleanly"

step "Clean ACPI shutdown and second boot"
stop_vm
start_vm
wait_for "HTTPS /api/health answers after reboot" 600 health
rm -f "$work/jar"
c=$(req_json POST /api/auth/login "{\"username\":\"admin\",\"password\":\"$password\"}")
[ "$c" = 200 ] || fail "sign-in after reboot answered $c: $(cat "$work/answer")"
st=$(curl -fsSk --max-time 5 "$HTTPS/api/setup/status")
grep -q '"setup_needed":false' <<<"$st" || fail "setup_needed not false after reboot: $st"
pass "survived clean reboot, admin signs in, setup_needed is false"

step "all passed"
