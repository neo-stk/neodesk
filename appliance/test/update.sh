#!/bin/bash
#
# End-to-end QEMU/KVM appliance update, auto-rollback, and Go back test:
#
#   appliance/test/update.sh IMAGE.qcow2 OLD_VERSION NEW_VERSION GOOD.tar BROKEN.tar
#
# 1. Boots IMAGE.qcow2, completes first-run setup, signs in.
# 2. Uploads BROKEN.tar -> verifies automatic rollback (`outcome: rolled_back`),
#    OLD_VERSION answers again, and admin still signs in.
# 3. Uploads GOOD.tar -> observes live progress, NEW_VERSION answers, admin signs in,
#    `outcome: installed`, and `previous_version: OLD_VERSION` is offered.
# 4. Calls POST /api/settings/updates/appliance/go-back -> OLD_VERSION answers again,
#    admin signs in, and `outcome: went_back`.

set -Eeuo pipefail

image=$(readlink -f "${1:?usage: update.sh IMAGE.qcow2 OLD NEW GOOD.tar BROKEN.tar}")
old=${2:?}
new=${3:?}
good=$(readlink -f "${4:?}")
broken=$(readlink -f "${5:?}")

port=${APPLIANCE_UPDATE_PORT:-18100}
P_HTTPS=$port
P_MON=$((port + 1))
HTTPS=https://127.0.0.1:$P_HTTPS
work=$(mktemp -d "${TMPDIR:-/tmp}/neodesk-vm-update-test.XXXXXX")
pid=""

step() { printf '\n=== %s\n' "$*"; }
pass() { printf 'ok   %s\n' "$*"; }
fail() {
	printf 'FAIL %s\n' "$*" >&2
	if [ -f "$work/serial.log" ]; then
		printf -- '--- last lines of serial.log\n' >&2
		tail -n 50 "$work/serial.log" | tr -d '\r' >&2
	fi
	exit 1
}

cleanup() {
	[ -z "$pid" ] || kill "$pid" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT

accel=(-accel tcg -cpu max)
[ -w /dev/kvm ] && accel=(-accel kvm -cpu host)

qemu-img create -q -f qcow2 -F qcow2 -b "$image" "$work/disk.qcow2"
qemu-system-x86_64 -machine q35 "${accel[@]}" -smp 2 -m 3072 -display none \
	-serial "file:$work/serial.log" -monitor "tcp:127.0.0.1:$P_MON,server=on,wait=off" \
	-drive "file=$work/disk.qcow2,if=virtio,format=qcow2" \
	-nic "user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:$P_HTTPS-:443" \
	-pidfile "$work/qemu.pid" -daemonize
pid=$(cat "$work/qemu.pid")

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

health() { curl -fsSk --max-time 5 "$HTTPS/api/health"; }
runs() {
	local h
	h=$(health) || return 1
	grep -q "\"version\":\"$1\"" <<<"$h"
}
login_page() { curl -fsSk --max-time 5 -c "$work/jar" -b "$work/jar" "$HTTPS/api/auth/login-page"; }
csrf() { sed -n 's/.*"csrf_token":"\([^"]*\)".*/\1/p' <<<"$(login_page)"; }
post_json() {
	curl -sSk --max-time 60 -o "$work/answer" -w '%{http_code}' -c "$work/jar" -b "$work/jar" \
		-H 'Content-Type: application/json' -H "X-CSRF-Token: $(csrf)" --data-binary "$2" "$HTTPS$1"
}
appliance_view() { curl -fsSk --max-time 10 -b "$work/jar" "$HTTPS/api/settings/updates/appliance"; }
outcome_is() { grep -q "\"outcome\":\"$1\"" <<<"$(appliance_view)"; }

password="Nd!$(od -An -N10 -tx1 /dev/urandom | tr -d ' \n')9A"
sign_in() {
	rm -f "$work/jar"
	local c
	c=$(post_json /api/auth/login "{\"username\":\"admin\",\"password\":\"$password\"}")
	[ "$c" = 200 ] || fail "sign-in answered $c: $(cat "$work/answer")"
}
upload() {
	curl -sSk --max-time 600 -o "$work/answer" -w '%{http_code}' -c "$work/jar" -b "$work/jar" \
		-H 'Content-Type: application/x-tar' -H "X-CSRF-Token: $(csrf)" \
		-H "X-Confirm-Password: $password" --data-binary "@$1" "$HTTPS/api/settings/updates/appliance/upload"
}

step "Booting VM ($old) and completing first-run setup"
wait_for "$old answers /api/health" 600 runs "$old"
wait_for "serial shows setup code" 120 grep -a -q '^Setup code for the first admin: ' "$work/serial.log"
code=$(tr -d '\r' <"$work/serial.log" | sed -n 's/^Setup code for the first admin: \([A-Z0-9-]*\).*/\1/p' | tail -n 1)
c=$(post_json /api/setup "{\"username\":\"admin\",\"password\":\"$password\",\"setup_code\":\"$code\"}")
[ "$c" = 201 ] || fail "setup answered $c: $(cat "$work/answer")"
sign_in
appliance_view | grep -q '"appliance":true' || fail "not in appliance mode: $(appliance_view)"
appliance_view | grep -q '"can_upload":true' || fail "can_upload not true: $(appliance_view)"
pass "$old running in appliance mode, admin signed in"

step "Uploading broken bundle ($new) and verifying automatic rollback"
c=$(upload "$broken")
[ "$c" = 202 ] || fail "broken upload answered $c: $(cat "$work/answer")"
started=$(date +%s)
wait_for "outcome becomes rolled_back" 900 outcome_is rolled_back
wait_for "$old answers again" 300 runs "$old"
pass "auto-rolled back to $old after $(($(date +%s) - started))s"
sign_in
pass "admin signs in with same password after rollback"

step "Uploading good bundle ($new) and watching live progress"
prev_at=$(sed -n 's/.*"at":"\([^"]*\)".*/\1/p' <<<"$(appliance_view 2>/dev/null || true)")
c=$(upload "$good")
[ "$c" = 202 ] || fail "good upload answered $c: $(cat "$work/answer")"
started=$(date +%s)
seen=""
while ! runs "$new"; do
	if s=$(appliance_view 2>/dev/null); then
		st=$(sed -n 's/.*"step":"\([a-z_]*\)".*/\1/p' <<<"$s")
		[ -z "$st" ] || [[ " $seen " == *" $st "* ]] || seen+=" $st"
		if [[ "$s" != *'"progress":{'* ]]; then
			cur_at=$(sed -n 's/.*"at":"\([^"]*\)".*/\1/p' <<<"$s")
			if [ -n "$cur_at" ] && [ "$cur_at" != "$prev_at" ]; then
				if [[ "$s" == *'"outcome":"rolled_back"'* ]] || [[ "$s" == *'"outcome":"failed"'* ]]; then
					fail "$new update ended early after $(($(date +%s) - started))s (steps seen:$seen): $s"
				fi
			fi
		fi
	fi
	[ $(($(date +%s) - started)) -lt 900 ] || fail "$new did not answer within 15m; steps seen:$seen; last view: $(appliance_view 2>/dev/null || true)"
	kill -0 "$pid" 2>/dev/null || fail "VM stopped"
	sleep 1
done
pass "$new answers after $(($(date +%s) - started))s; steps seen:$seen"
sign_in
wait_for "outcome becomes installed" 120 outcome_is installed
appliance_view | grep -q "\"previous_version\":\"$old\"" || fail "previous_version $old not offered: $(appliance_view)"
pass "installed $new, admin signs in, Go back to $old offered"

step "Testing Go back to $old"
c=$(post_json /api/settings/updates/appliance/go-back "{\"password\":\"$password\"}")
[ "$c" = 202 ] || fail "go-back answered $c: $(cat "$work/answer")"
wait_for "$old answers after go-back" 600 runs "$old"
sign_in
wait_for "outcome becomes went_back" 120 outcome_is went_back
pass "went back to $old, admin signs in"

step "all passed"
