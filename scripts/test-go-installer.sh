#!/usr/bin/env bash
# Unit checks of neodesk.sh: reading the units, writing the one unit, the
# settings, the update and its way back, the commands it installs. Runs
# without systemd: the functions work on files in a temporary folder.
set -euo pipefail

SCRIPT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}

# load: the installer's functions with every path in a temporary folder.
load() {
    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    TEST_DIR=$(mktemp -d)
    SERVER_UNIT="$TEST_DIR/neodesk-server.service"
    OFFSITE_UNIT="$TEST_DIR/neodesk-offsite-backup.service"
    OFFSITE_TIMER="$TEST_DIR/neodesk-offsite-backup.timer"
    LEGACY_CONSOLE_UNIT="$TEST_DIR/neodesk-console.service"
    RUSTDESK_PATH="$TEST_DIR/opt-neodesk"
    CONSOLE_PATH="$TEST_DIR/console"
    mkdir -p "$RUSTDESK_PATH" "$CONSOLE_PATH"
    KNOWN_BINARIES="$TEST_DIR/setup/known-binaries"
    LOG_FILE=/dev/null
    print_info() { :; }
    # The installed binary is its release's (test_installed_binary_is_compared_with_its_release)
    compare_installed_binary() { :; }
    # No account is made on the machine that runs the tests
    prepare_service_account() { :; }
    ensure_service_user() { :; }
}

# fake_current_binary: an installed binary that checks release signatures
# itself (it names verify-release in its help), as this release's does.
fake_current_binary() {
    printf '#!/bin/sh\n# verify-release --manifest FILE (the commands it has)\nexit 0\n' > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
}

# fake_handing_binary: an installed binary whose command line hands the
# installer's options to neodesk-setup (it names it), as 3.6.0-rc.5's does.
fake_handing_binary() {
    printf '#!/bin/sh\n# verify-release --manifest FILE; the options of neodesk-setup\nexit 0\n' > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
}

# commands_in_test_dir: the installer's manager (neodesk-setup), its old
# place (/usr/local/sbin/neodesk up to 3.6.0-rc.4) and the command line
# (neodesk) in the temporary folder.
commands_in_test_dir() {
    MANAGER_COMMAND="$TEST_DIR/sbin/neodesk-setup"
    OLD_MANAGER_COMMAND="$TEST_DIR/sbin/neodesk"
    CLI_COMMAND="$TEST_DIR/bin/neodesk"
    # The installed binary counts as checked (test_command_line_is_a_checked_binary)
    checked_server_binary() { cp "$(server_binary_path)" "$1" && chmod 755 "$1"; }
}

# as_marked: what runs as the service account sees AS_SERVICE=1.
as_marked() {
    run_as_service_user() { AS_SERVICE=1 "$@"; }
}

# The units an install with the Node.js console has (neodesk.sh 3.5.221).
write_node_era_units() {
    cat > "$SERVER_UNIT" <<'UNIT'
[Service]
Type=simple
User=root
EnvironmentFile=-/opt/NeoDeskConsole/.env
Environment=AUTH_DB_PATH=/opt/NeoDeskConsole/data/auth.db
Environment=MESH_ENABLED=Y
Environment=SIGNAL_PORT=21116
Environment=GO_API_PORT=21114
Environment=CONSOLE_PORT=0
Environment="P2P_FIRST=Y"
Environment=P2P_FALLBACK_MS=2000 SAME_NAT_RELAY=Y
ExecStart=/opt/neodesk/neodesk-server -mode all -relay-servers 203.0.113.7 -db "postgres://u:p$$w%%d@localhost:5432/bd" -key-file /opt/neodesk/id_ed25519 -api-port 21121 -signal-rate-limit-per-ip 20 -init-admin-pass S3cr$$t -tls-cert /opt/neodesk/ssl/neodesk.crt -tls-key /opt/neodesk/ssl/neodesk.key -tls-signal -tls-relay -tls-api
UNIT
    cat > "$LEGACY_CONSOLE_UNIT" <<'UNIT'
[Service]
User=neodesk
EnvironmentFile=-/opt/NeoDeskConsole/.env
ExecStart=/usr/bin/node server.js
Environment=NODE_ENV=production
Environment=PORT=8080
Environment=HOST=0.0.0.0
Environment=NODE_EXTRA_CA_CERTS=/opt/neodesk/ssl/neodesk.crt
Environment=NEODESK_SERVER_BINARY=/usr/local/bin/neodesk-server
UNIT
}

test_unit_environment() (
    load
    write_node_era_units
    local got
    got=$(unit_environment "$SERVER_UNIT" | tr '\n' ' ')
    [ "$got" = "AUTH_DB_PATH=/opt/NeoDeskConsole/data/auth.db MESH_ENABLED=Y SIGNAL_PORT=21116 GO_API_PORT=21114 CONSOLE_PORT=0 P2P_FIRST=Y P2P_FALLBACK_MS=2000 SAME_NAT_RELAY=Y " ] \
        || fail "unit_environment: $got"
    [ "$(unit_env_value "$LEGACY_CONSOLE_UNIT" PORT)" = 8080 ] || fail "unit_env_value PORT"
    [ -z "$(unit_env_value "$LEGACY_CONSOLE_UNIT" MISSING)" ] || fail "unit_env_value of a missing key"
    rm -rf "$TEST_DIR"
)

test_exec_args() (
    load
    write_node_era_units
    local args
    args=$(unit_exec_args "$SERVER_UNIT")
    [ "$args" = "-mode all -relay-servers 203.0.113.7 -key-file /opt/neodesk/id_ed25519 -api-port 21114 -signal-rate-limit-per-ip 20 -tls-cert /opt/neodesk/ssl/neodesk.crt -tls-key /opt/neodesk/ssl/neodesk.key -tls-signal -tls-relay" ] \
        || fail "unit_exec_args: $args"
    [ "$(unit_exec_flag_value "$SERVER_UNIT" -db)" = 'postgres://u:p$w%d@localhost:5432/bd' ] || fail "-db value"
    [ "$(unit_exec_flag_value "$SERVER_UNIT" -init-admin-pass)" = 'S3cr$t' ] || fail "-init-admin-pass value"
    rm -rf "$TEST_DIR"
)

test_write_server_unit() (
    load
    write_server_unit "-mode all -api-port 21114" ""
    local unit="$SERVER_UNIT"
    grep -qx "User=neodesk" "$unit" || fail "unit user"
    grep -qx "Environment=NEODESK_SUPERVISOR=systemd" "$unit" || fail "NEODESK_SUPERVISOR"
    grep -qx "Environment=NEODESK_ENV_FILE=$CONSOLE_PATH/.env" "$unit" || fail "NEODESK_ENV_FILE"
    grep -qx "SuccessExitStatus=3" "$unit" || fail "SuccessExitStatus"
    if grep -q 'ENROLLMENT_MODE' "$unit"; then fail "the unit sets the enrollment mode"; fi
    grep -qx "Restart=always" "$unit" || fail "Restart"
    grep -qx "ExecStart=$RUSTDESK_PATH/neodesk-server -mode all -api-port 21114" "$unit" || fail "ExecStart"
    if grep -q 'CONSOLE_PORT\|EnvironmentFile\|__EMPTY__\|AmbientCapabilities' "$unit"; then
        fail "unexpected line in the unit: $(grep 'CONSOLE_PORT\|EnvironmentFile\|__EMPTY__\|AmbientCapabilities' "$unit")"
    fi
    is_go_only_install || fail "is_go_only_install on the written unit"

    # A console port below 1024 needs the capability; extra settings stay
    printf 'CONSOLE_PORT=80\n' > "$CONSOLE_PATH/.env"
    write_server_unit "-mode all" "Environment=TRUST_PROXY=Y"
    grep -qx "AmbientCapabilities=CAP_NET_BIND_SERVICE" "$unit" || fail "AmbientCapabilities for port 80"
    grep -qx "Environment=TRUST_PROXY=Y" "$unit" || fail "extra environment"
    [ "$(server_unit_extra_environment)" = "Environment=TRUST_PROXY=Y" ] || fail "server_unit_extra_environment: $(server_unit_extra_environment)"
    rm -rf "$TEST_DIR"
)

# #702: the installer writes the off-site backup's service and timer with
# its own paths (the console's .env, the server binary and folder), on an
# install and on each update; the timer is left as it is (off until the
# admin turns it on), and the uninstall removes both.
test_offsite_backup_units() (
    load
    systemctl() { echo "systemctl $*" >> "$TEST_DIR/systemctl.log"; }
    RUSTDESK_PATH=/srv/nd/server
    CONSOLE_PATH=/srv/nd/console
    write_offsite_units
    grep -qx 'Environment=NEODESK_ENV_FILE=/srv/nd/console/.env' "$OFFSITE_UNIT" || fail "the unit does not read the console's .env: $(cat "$OFFSITE_UNIT")"
    grep -qx 'ExecStart=/srv/nd/server/neodesk-server backup --offsite /etc/neodesk/offsite.json' "$OFFSITE_UNIT" || fail "the unit runs another binary: $(grep ExecStart "$OFFSITE_UNIT")"
    grep -qx 'WorkingDirectory=/srv/nd/server' "$OFFSITE_UNIT" || fail "the unit's folder"
    grep -qx 'User=neodesk' "$OFFSITE_UNIT" || fail "the unit's user"
    grep -qx 'OnCalendar=\*-\*-\* 02:00:00 UTC' "$OFFSITE_TIMER" || fail "the timer: $(cat "$OFFSITE_TIMER")"
    # The repository's copy reads the env file the installer writes
    grep -qx 'Environment=NEODESK_ENV_FILE=/opt/NeoDeskConsole/.env' "$SCRIPT_ROOT/deploy/systemd/neodesk-offsite-backup.service" \
        || fail "deploy/systemd/neodesk-offsite-backup.service names another env file"
    # Written where the server's unit is, the timer never turned on; gone with the uninstall
    local fn
    for fn in setup_services maybe_update_services; do
        declare -f "$fn" | grep -q 'write_offsite_units' || fail "$fn does not write the off-site units"
    done
    if declare -f write_offsite_units setup_services maybe_update_services | grep -q 'enable.*offsite'; then fail "the installer turns the off-site timer on"; fi
    declare -f do_uninstall | grep -q 'rm -f "$OFFSITE_UNIT" "$OFFSITE_TIMER"' || fail "the uninstall leaves the off-site units"
    rm -rf "$TEST_DIR"
)

# L68: the signal and relay ports live in .env, where the admin changes
# them; the unit does not set them, and an update moves the ports an older
# unit set into .env instead of setting 21116 and 21117 again.
test_update_keeps_the_admins_ports() (
    load
    systemctl() { :; }
    print_info() { :; }
    write_server_unit "-mode all -api-port 21114" ""
    if grep -q 'SIGNAL_PORT\|RELAY_PORT' "$SERVER_UNIT"; then fail "the unit sets $(grep 'SIGNAL_PORT\|RELAY_PORT' "$SERVER_UNIT")"; fi
    sed -i '/^Environment=NEODESK_SUPERVISOR=/a Environment=SIGNAL_PORT=31116\nEnvironment=RELAY_PORT=31117' "$SERVER_UNIT"
    printf 'SIGNAL_PORT=21116\nRELAY_PORT=21117\nSESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    maybe_update_services
    if grep -q 'SIGNAL_PORT\|RELAY_PORT' "$SERVER_UNIT"; then fail "the updated unit sets $(grep 'SIGNAL_PORT\|RELAY_PORT' "$SERVER_UNIT")"; fi
    grep -qx 'SIGNAL_PORT=31116' "$CONSOLE_PATH/.env" && grep -qx 'RELAY_PORT=31117' "$CONSOLE_PATH/.env" \
        || fail "the update lost the unit's ports: $(grep '_PORT=' "$CONSOLE_PATH/.env" | tr '\n' ' ')"
    grep -qx 'SESSION_SECRET=kept' "$CONSOLE_PATH/.env" || fail "the update lost a line of .env"

    # A repair puts the ports into .env when it has none, and leaves the
    # admin's alone
    ensure_go_server_signal_ports || true
    grep -qx 'SIGNAL_PORT=31116' "$CONSOLE_PATH/.env" || fail "a repair changed the admin's signal port"
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    ensure_go_server_signal_ports || true
    grep -qx 'SIGNAL_PORT=21116' "$CONSOLE_PATH/.env" && grep -qx 'RELAY_PORT=21117' "$CONSOLE_PATH/.env" \
        || fail "a repair left .env without ports: $(cat "$CONSOLE_PATH/.env")"
    if grep -q 'SIGNAL_PORT\|RELAY_PORT' "$SERVER_UNIT"; then fail "a repair pinned $(grep 'SIGNAL_PORT\|RELAY_PORT' "$SERVER_UNIT")"; fi
    rm -rf "$TEST_DIR"
)

test_node_era_detection() (
    load
    write_node_era_units
    if is_go_only_install; then fail "a Node-era unit counts as the server with its console"; fi
    is_node_era_install || fail "is_node_era_install"
    rm -rf "$TEST_DIR"
)

# NeoDesk has no way from the old Node.js console: the options of the
# upgrade's rollback and clean-up are gone, and an install or an update on
# a server that still runs the Node.js console stops with what to do and
# changes nothing.
test_no_upgrade_from_the_node_console() (
    local opt out code
    for opt in --rollback-go --cleanup-node; do
        code=0
        out=$(bash "$SCRIPT_ROOT/install/neodesk.sh" "$opt" 2>&1 < /dev/null) || code=$?
        [ "$code" = 1 ] && [ "$out" = "Unknown option: $opt" ] || fail "$opt: exit $code: $out"
    done
    load
    write_node_era_units
    printf 'PORT=5000\nSESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    : > "$CONSOLE_PATH/server.js"
    print_header() { :; }
    print_error() { echo "$1"; }
    print_info() { echo "$1"; }
    detect_installation() { INSTALL_STATUS=partial; }
    press_enter() { :; }
    systemctl() { echo "systemctl $*" >> "$TEST_DIR/calls"; }
    SERVER_BINARY_FILE="$TEST_DIR/no-binary"
    local before
    before=$(cat "$SERVER_UNIT" "$LEGACY_CONSOLE_UNIT" "$CONSOLE_PATH/.env" | sha256sum)
    AUTO_MODE=true
    UPDATE_MODE=true
    for action in do_update do_install; do
        code=0
        out=$("$action" 2>&1) || code=$?
        [ "$code" != 0 ] || fail "$action on an install with the Node.js console reported success: $out"
        case "$out" in *"does not upgrade"*"install NeoDesk on a clean server"*) ;; *) fail "$action does not say what to do: $out" ;; esac
    done
    [ "$(cat "$SERVER_UNIT" "$LEGACY_CONSOLE_UNIT" "$CONSOLE_PATH/.env" | sha256sum)" = "$before" ] || fail "a refused install changed the units or .env"
    [ ! -e "$CONSOLE_PATH/.env.pre-go" ] && [ ! -e "$TEST_DIR/calls" ] || fail "a refused install started on the upgrade: $(cat "$TEST_DIR/calls" 2>/dev/null)"
    [ "$(auto_action)" = install ] || fail "a run without questions on it does $(auto_action)"
    rm -rf "$TEST_DIR"
)

# The update's way back: a new binary that does not come up is replaced by
# the one from before (kept as neodesk-server.prev), which starts again.
test_failed_update_puts_the_previous_binary_back() (
    load
    printf '#!/bin/sh\n# upgrade-env --from FILE; verify-release (the release before)\necho before\n' > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    printf '#!/bin/sh\n# upgrade-env --from FILE; verify-release (a release that does not start)\necho broken\n' > "$TEST_DIR/broken"
    SERVER_BINARY_FILE="$TEST_DIR/broken"
    print_step() { :; }
    print_error() { echo "$1"; }
    print_success() { :; }
    print_warning() { :; }
    do_backup_silent() { :; }
    merge_console_env() { :; }
    maybe_update_services() { :; }
    set_server_folder_permissions() { :; }
    wait_for_service_stop() { :; }
    install_manager_command() { echo "the commands were installed" >> "$TEST_DIR/calls"; }
    systemctl() { echo "systemctl $*" >> "$TEST_DIR/calls"; }
    # The service comes up only with the binary from before
    verify_go_install() { [ "$("$RUSTDESK_PATH/neodesk-server")" = before ]; }
    local out code=0
    out=$(update_go_install 2>&1) || code=$?
    [ "$code" != 0 ] || fail "an update to a binary that does not come up reported success: $out"
    [ "$("$RUSTDESK_PATH/neodesk-server")" = before ] || fail "the binary from before is not back: $("$RUSTDESK_PATH/neodesk-server")"
    case "$out" in *"putting the previous one back"*) ;; *) fail "the update does not say it went back: $out" ;; esac
    grep -q '^systemctl start neodesk-server' "$TEST_DIR/calls" || fail "the service was not started again: $(cat "$TEST_DIR/calls")"
    if grep -q 'the commands were installed' "$TEST_DIR/calls"; then fail "a failed update replaced the installer's commands"; fi
    rm -rf "$TEST_DIR"
)

# On a disk of its own that is too small, an update stops before it writes or
# stops anything, whether the binaries or the backup don't fit. When the disk
# fills up all the same, the installed binary and the earlier copy stay, no
# part of a file does, and the server starts again.
test_update_on_a_small_disk() (
    load
    local disk="$TEST_DIR/disk" out before as_root=()
    [ "$(id -u)" = 0 ] || as_root=(sudo -n)
    mkdir "$disk"
    if ! "${as_root[@]}" mount -t tmpfs -o "size=160m,uid=$(id -u),mode=755" tmpfs "$disk" 2>/dev/null; then
        [ -z "${CI:-}" ] || fail "no small disk could be made"
        echo "test_update_on_a_small_disk skipped: it needs root for a small disk"
        exit 0
    fi
    # shellcheck disable=SC2064
    trap "${as_root[*]} umount '$disk'; rm -rf '$TEST_DIR'" EXIT
    RUSTDESK_PATH="$disk/neodesk"
    BACKUP_DIR="$disk/backups"
    DB_PATH="$RUSTDESK_PATH/db_v2.sqlite3"
    UPDATE_RESERVE_MB=5
    mkdir "$RUSTDESK_PATH"
    printf 'DB_TYPE=sqlite\n' > "$CONSOLE_PATH/.env"
    # A binary of 20 MB. Its backup has a copy of the database and the
    # archive in the folder at the same time, as the server's
    server() {
        printf '#!/bin/sh\n# upgrade-env --from FILE; verify-release --manifest FILE; backup [--out DIR]\n'
        printf 'case "$1" in backup) cp "%s" "$3/copy" && cat "$3/copy" > "$3/archive.tar.gz" && rm "$3/copy" || { rm -f "$3"/*; echo "neodesk-server backup: no space left on device" >&2; exit 1; } ;; *) echo %s ;; esac\nexit\n' "$DB_PATH" "$1"
        head -c 20971520 /dev/urandom
    }
    server before > "$RUSTDESK_PATH/neodesk-server"
    server new > "$TEST_DIR/new"
    chmod +x "$RUSTDESK_PATH/neodesk-server" "$TEST_DIR/new"
    printf 'earlier\n' > "$RUSTDESK_PATH/neodesk-server.prev"
    obtain_server_binary() {
        STAGED_SERVER_DIR=$(mktemp -d "$TEST_DIR/staged.XXXXXX")
        STAGED_SERVER_BINARY="$STAGED_SERVER_DIR/neodesk-server"
        cp "$TEST_DIR/new" "$STAGED_SERVER_BINARY"
    }
    SERVER_BINARY_FILE="$TEST_DIR/new"
    LOG_FILE="$TEST_DIR/log"
    print_info() { echo "$1"; }
    merge_console_env() { :; }
    maybe_update_services() { :; }
    set_server_folder_permissions() { :; }
    wait_for_service_stop() { :; }
    install_manager_command() { :; }
    # The server answers when it could write to its folder at the start
    systemctl() {
        echo "$1" >> "$TEST_DIR/calls"
        rm -f "$TEST_DIR/answers"
        case "$1" in
            start|restart) head -c 1048576 /dev/zero > "$RUSTDESK_PATH/started" && "$RUSTDESK_PATH/neodesk-server" > "$TEST_DIR/answers"
                rm -f "$RUSTDESK_PATH/started" ;;
        esac
    }
    verify_go_install() { [ "$(cat "$TEST_DIR/answers" 2>/dev/null)" = new ]; }
    # leave MB: a file takes all but that much of the disk
    leave() {
        rm -f "$disk/fill"
        head -c "$((($(df -Pm "$disk" | awk 'NR == 2 { print $4 }') - $1) * 1048576))" /dev/zero > "$disk/fill"
    }
    state() { (cd "$disk" && find . -type f -printf '%p %s\n' | sort && sha256sum neodesk/*); }
    systemctl start neodesk-server

    # small MB_OF_THE_DATABASE FREE WHAT
    small() {
        rm -f "$disk/fill"
        head -c "$(($1 * 1048576))" /dev/urandom > "$DB_PATH"
        leave "$2"
        rm -f "$TEST_DIR/calls"
        before=$(state)
        out=$(update_go_install 2>&1) && fail "$3: an update without room reported success: $out"
        case "$out" in *"Not enough room in $RUSTDESK_PATH, $BACKUP_DIR: up to "*" MB are needed there and $2 MB are free, so "*" MB are missing"*"Nothing was changed"*) ;; *) fail "$3: the update doesn't say what is missing: $out" ;; esac
        [ "$(state)" = "$before" ] || fail "$3: the disk isn't as before: $(diff <(echo "$before") <(state))"
        [ ! -e "$TEST_DIR/calls" ] || fail "$3: the server was touched: $(cat "$TEST_DIR/calls")"
        [ "$(cat "$TEST_DIR/answers")" = before ] || fail "$3: the server doesn't answer"
    }
    local hint="start the update again with SKIP_ROOM_CHECK=1"
    small 1 30 "a small database and no room for the binaries"
    case "$out" in *"$hint"*) fail "the way around the check is named where the binaries don't fit: $out" ;; esac
    small 25 60 "room for one copy of the database"
    case "$out" in *"Most databases need much less"*"$hint"*"sudo SKIP_ROOM_CHECK=1 "*" --update"*) ;; *) fail "the way around the check is not named: $out" ;; esac
    # With it the backup may try, the binaries still have to fit
    export SKIP_ROOM_CHECK=1
    small 25 30 "the way around the check and no room for the binaries"
    case "$out" in *"up to 46 MB"*) ;; *) fail "the backup counts with SKIP_ROOM_CHECK=1: $out" ;; esac
    rm -f "$disk/fill" "$TEST_DIR/calls"
    head -c 36700160 /dev/urandom > "$DB_PATH"
    leave 60
    before=$(cd "$RUSTDESK_PATH" && sha256sum -- *)
    out=$(update_go_install 2>&1) && fail "an update whose backup didn't fit reported success: $out"
    case "$out" in *"Nothing was updated: the backup before the update failed"*) ;; *) fail "the backup that didn't fit is not said: $out" ;; esac
    [ "$(cd "$RUSTDESK_PATH" && sha256sum -- * && ls -A | grep -c '^\.')" = "$before
0" ] || fail "a backup that didn't fit changed the server's folder: $(ls -A "$RUSTDESK_PATH")"
    [ ! -e "$TEST_DIR/calls" ] || fail "a backup that didn't fit stopped the server: $(cat "$TEST_DIR/calls")"
    unset SKIP_ROOM_CHECK
    rm -rf "$BACKUP_DIR"
    # This much is refused without it, and goes in with it
    small 10 55 "a database that may not fit"
    rm -rf "$TEST_DIR/tried" && cp -a "$disk" "$TEST_DIR/tried"
    out=$(SKIP_ROOM_CHECK=1 update_go_install 2>&1) || fail "SKIP_ROOM_CHECK=1 didn't let the update try: $out"
    [ "$(cat "$TEST_DIR/answers")" = new ] || fail "the update with SKIP_ROOM_CHECK=1 isn't in: $out"
    rm -rf "$disk/fill" "$BACKUP_DIR" "$RUSTDESK_PATH" && cp -a "$TEST_DIR/tried/neodesk" "$RUSTDESK_PATH"
    rm -rf "$TEST_DIR/tried"
    systemctl start neodesk-server
    # The server's own updater wants its 512 MB before the backup too
    (
        SERVER_BINARY_FILE=""
        server_cmd() { [ "$*" = "update --check" ] || fail "the server's updater ran: $*"; echo "A new release"; }
        small 1 60 "no room for the server's own updater"
    )

    # The disk fills up after the check, at the copy of the installed binary
    # (15 MB) and at the new one (30 MB)
    local free
    for free in 15 30; do
        rm -f "$disk/fill"
        head -c 1048576 /dev/urandom > "$DB_PATH"
        leave "$free"
        before=$(state)
        out=$(room_for_update() { :; }; do_backup_silent() { :; }; update_go_install 2>&1) && fail "$free MB: an update that didn't fit reported success: $out"
        case "$out" in *"Could not install $RUSTDESK_PATH/neodesk-server"*) ;; *) fail "$free MB: the update doesn't say that it failed: $out" ;; esac
        [ "$(state)" = "$before" ] || fail "$free MB: the disk isn't as before: $(diff <(echo "$before") <(state))"
        [ "$(tail -n 1 "$TEST_DIR/calls")" = start ] && [ "$(cat "$TEST_DIR/answers")" = before ] || fail "$free MB: the server from before doesn't answer: $(cat "$TEST_DIR/calls")"
    done

    # With room it goes through and keeps the installed binary
    leave 60
    out=$(update_go_install 2>&1) || fail "an update with room failed: $out"
    [ "$(cat "$TEST_DIR/answers")" = new ] && [ "$("$RUSTDESK_PATH/neodesk-server.prev")" = before ] || fail "the update isn't in: $out"
    [ "$(cd "$RUSTDESK_PATH" && echo *)" = "db_v2.sqlite3 neodesk-server neodesk-server.prev" ] || fail "the update left files: $(ls -A "$RUSTDESK_PATH")"

    # A binary that doesn't come up goes back on a full disk too
    server broken > "$TEST_DIR/new"
    leave 45
    out=$(verify_go_install() { rm -f "$disk/more"; [ "$(cat "$TEST_DIR/answers")" = new ] || { cat /dev/zero > "$disk/more" 2>/dev/null; return 1; }; }; update_go_install 2>&1) && fail "a broken binary counts as updated: $out"
    rm -f "$disk/more"
    [ "$("$RUSTDESK_PATH/neodesk-server")" = new ] || fail "the binary from before isn't back: $out"
)

# Stopping stale servers ends a running neodesk-server, never a process
# that only names the binary in its arguments (the installer run with
# --binary /dist/neodesk-server-linux-amd64).
test_kill_stale_processes() (
    load
    print_warning() { :; }
    mkdir -p "$TEST_DIR/bin"
    # A copy of bash runs under any name, one of Ubuntu's sleep does not
    cp "$(command -v bash)" "$TEST_DIR/bin/neodesk-server"
    "$TEST_DIR/bin/neodesk-server" -c 'sleep 60; :' &
    local server=$!
    bash -c 'sleep 60; : --binary /dist/neodesk-server-linux-amd64' &
    local installer=$!
    # A relay node on the same machine is a neodesk-server too
    NODE_INSTALL_DIR="$TEST_DIR/relay-node"
    mkdir "$NODE_INSTALL_DIR"
    cp "$TEST_DIR/bin/neodesk-server" "$NODE_INSTALL_DIR/"
    "$NODE_INSTALL_DIR/neodesk-server" -c 'sleep 60; :' &
    local node=$!
    sleep 0.5
    kill -0 "$server" && kill -0 "$node" || fail "the stand-ins for the server and the relay node don't run"
    kill_stale_processes "neodesk-server"
    if kill -0 "$server" 2>/dev/null; then
        kill "$server" "$installer" "$node" 2>/dev/null || true
        fail "the stale neodesk-server kept running"
    fi
    if ! kill -0 "$installer" 2>/dev/null; then
        fail "a process that only names neodesk-server in its arguments was killed"
    fi
    kill -0 "$node" 2>/dev/null || { kill "$installer"; fail "the relay node was killed as a stale server"; }
    if is_neodesk_process "$node"; then
        kill "$installer" "$node"
        fail "the relay node counts as a leftover of the server"
    fi
    kill "$installer" "$node" 2>/dev/null || true
    wait 2>/dev/null || true
    rm -rf "$TEST_DIR"
)

# The folders given for a first install are used, a later run finds them by
# the unit, and a wrong one does not hide the install that is there.
test_given_folders_are_used() (
    load
    COMMON_RUSTDESK_PATHS=("$TEST_DIR/usual")
    COMMON_CONSOLE_PATHS=("$TEST_DIR/usual-console")
    local server="$TEST_DIR/srv" console="$TEST_DIR/srv-console"
    RUSTDESK_PATH="$server" CONSOLE_PATH="$console"
    auto_detect_paths > /dev/null
    [ "$RUSTDESK_PATH $CONSOLE_PATH $DB_PATH" = "$server $console $server/db_v2.sqlite3" ] || fail "a first install goes to $RUSTDESK_PATH and $CONSOLE_PATH"
    mkdir "$server" "$console"
    : > "$server/neodesk-server"
    : > "$console/.env"
    write_server_unit "-mode all" ""
    RUSTDESK_PATH="" CONSOLE_PATH=""
    auto_detect_paths > /dev/null
    [ "$RUSTDESK_PATH $CONSOLE_PATH" = "$server $console" ] || fail "the next run looks in $RUSTDESK_PATH and $CONSOLE_PATH"
    RUSTDESK_PATH="$TEST_DIR/typo" CONSOLE_PATH="$TEST_DIR/typo"
    auto_detect_paths > /dev/null
    [ "$RUSTDESK_PATH $CONSOLE_PATH" = "$server $console" ] || fail "a wrong folder hides the install: $RUSTDESK_PATH and $CONSOLE_PATH"
    rm -rf "$TEST_DIR"
)

# The installer hands the files in its folders to the service account and the
# uninstall removes the folders, so one that holds other files is refused, as
# is a path that isn't whole; an empty folder and one with an install are taken.
test_a_folder_with_other_files_is_refused() (
    load
    COMMON_RUSTDESK_PATHS=("$TEST_DIR/usual")
    COMMON_CONSOLE_PATHS=("$TEST_DIR/usual-console")
    local other="$TEST_DIR/srv" bad
    mkdir "$other" "$TEST_DIR/empty"
    : > "$other/photos"
    : > "$TEST_DIR/a-file"
    for bad in "$other" "$TEST_DIR/a-file" / /etc/.. srv/neodesk; do
        if (RUSTDESK_PATH="$bad" CONSOLE_PATH="" auto_detect_paths) > "$TEST_DIR/out" 2>&1; then
            fail "a first install goes into $bad: $(cat "$TEST_DIR/out")"
        fi
        grep -q "RUSTDESK_PATH ($bad) can't be used" "$TEST_DIR/out" || fail "$bad is refused without a word: $(cat "$TEST_DIR/out")"
        if (RUSTDESK_PATH="" CONSOLE_PATH="$bad" auto_detect_paths) > "$TEST_DIR/out" 2>&1; then
            fail "a first install puts the console into $bad: $(cat "$TEST_DIR/out")"
        fi
    done
    own_folder "$TEST_DIR/empty" || fail "an empty folder is refused"
    : > "$other/neodesk-server"
    own_folder "$other" || fail "a folder with the server is refused"
    # Somebody else's project has a .env and a server.js too
    local shop="$TEST_DIR/shop" entry kind asked
    mkdir "$shop"
    printf 'PORT=3000\nSESSION_SECRET=x\nDATABASE_URL=postgres://shop\n' > "$shop/.env"
    printf '{\n  "name": "shop"\n}\n' > "$shop/package.json"
    : > "$shop/server.js"
    rm "$other/neodesk-server"
    for bad in "$other" "$shop"; do
        if (RUSTDESK_PATH="$bad" CONSOLE_PATH="" auto_detect_paths) > /dev/null 2>&1; then
            fail "a first install goes into $bad"
        fi
        if (RUSTDESK_PATH="" CONSOLE_PATH="$bad" auto_detect_paths) > /dev/null 2>&1; then
            fail "a first install puts the console into $bad"
        fi
        # The menu asks for both folders
        for entry in 2 3; do
            menu_choose() { asked=$((asked + 1)); [ "$asked" = 1 ] && MENU_CHOICE=$entry || MENU_CHOICE=0; }
            press_enter() { :; }
            asked=0 RUSTDESK_PATH=/opt/neodesk CONSOLE_PATH=/opt/NeoDeskConsole
            configure_paths <<< "$bad" > "$TEST_DIR/out" 2>&1 || true
            [ "$RUSTDESK_PATH $CONSOLE_PATH" = "/opt/neodesk /opt/NeoDeskConsole" ] || fail "the menu takes $bad: $(cat "$TEST_DIR/out")"
        done
    done
    # Ours are taken: the .env of the first versions and of today's, and the
    # Node.js console
    for kind in old new node; do mkdir "$TEST_DIR/$kind"; : > "$TEST_DIR/$kind/other"; done
    printf 'PORT=5000\nRUSTDESK_PATH=/opt/rustdesk\nAPI_PORT=21114\n' > "$TEST_DIR/old/.env"
    printf 'PORT=3375\nRUSTDESK_DIR=/opt/neodesk\n' > "$TEST_DIR/new/.env"
    printf '{\n  "name": "betterdesk-console"\n}\n' > "$TEST_DIR/node/package.json"
    : > "$TEST_DIR/node/server.js"
    for kind in old new node; do
        own_folder "$TEST_DIR/$kind" || fail "the folder of our $kind console is refused"
        (
            RUSTDESK_PATH="" CONSOLE_PATH="$TEST_DIR/$kind"
            auto_detect_paths > "$TEST_DIR/out" 2>&1
            [ "$CONSOLE_PATH" = "$TEST_DIR/$kind" ] && holds_console "$CONSOLE_PATH"
        ) || fail "the $kind console is not found in the folder given: $(cat "$TEST_DIR/out")"
    done
    rm -rf "$TEST_DIR"
)

# q or Esc in a menu goes back, and a menu without Back says so to its caller.
# The SSL menu changes nothing then, and not after Enter alone either.
test_cancel_in_a_menu_goes_back() (
    load
    tui_available() { return 0; }
    tui_select() { TUI_RESULT=""; return 2; }
    local _menu_items=(One Back) _menu_returns=( 1 0 )
    menu_choose Title ""
    [ "$MENU_CHOICE" = 0 ] || fail "q in a menu gives $MENU_CHOICE"
    _menu_returns=( 1 2 )
    if menu_choose Title ""; then fail "q in a menu without Back chose $MENU_CHOICE"; fi
    print_header() { :; }
    press_enter() { :; }
    do_configure_reverse_proxy() { fail "q in the SSL menu sets up the reverse proxy"; }
    confirm() { fail "q in the SSL menu goes on: $1"; }
    : > "$CONSOLE_PATH/.env"
    do_configure_ssl > /dev/null
    tui_available() { return 1; }
    do_configure_ssl > /dev/null <<< ""
    rm -rf "$TEST_DIR"
)

# Where iptables can't add rules (a container without NET_ADMIN) the install
# goes on and names the ports.
test_refused_iptables_rules_do_not_end_the_install() (
    load
    ufw_active() { return 1; }
    firewall-cmd() { :; }
    systemctl() { return 3; }
    iptables_is_the_firewall() { return 0; }
    iptables() { return 4; }
    iptables-save() { return 4; }
    firewall_ports() { printf '21116/tcp\n21116/udp\n'; }
    node_forward_ports() { firewall_ports; }
    configure_firewall_rules > "$TEST_DIR/out" 2>&1
    open_node_forward_ports >> "$TEST_DIR/out" 2>&1
    [ "$(grep -c 'refused the rules for 21116/tcp 21116/udp' "$TEST_DIR/out")" = 2 ] || fail "the ports are not named: $(cat "$TEST_DIR/out")"
    rm -rf "$TEST_DIR"
)

# The network check before a build asks the proxy GOPROXY names.
test_module_check_asks_the_given_proxy() (
    load
    _go_probe_https() { echo "$1" >> "$TEST_DIR/asked"; case "$1" in *golang.org*) return 1 ;; esac; }
    curl() { echo "${!#}" >> "$TEST_DIR/asked"; }
    export GOPROXY GOSUMDB=sum.golang.org
    GOPROXY='https://me:secret@mirror.example/go/|direct'
    _go_module_network_preflight > "$TEST_DIR/out" 2>&1 || fail "a build with a mirror stops: $(cat "$TEST_DIR/out")"
    if grep -q golang.org "$TEST_DIR/asked" || grep -q secret "$TEST_DIR/out"; then fail "asked: $(cat "$TEST_DIR/asked" "$TEST_DIR/out")"; fi
    GOPROXY=off _go_module_network_preflight > /dev/null 2>&1 || fail "a build without a proxy stops"
    if GOPROXY=https://proxy.golang.org,direct _go_module_network_preflight > /dev/null 2>&1; then fail "an unreachable proxy.golang.org is not noticed"; fi
    rm -rf "$TEST_DIR"
)

# A download that is stopped puts IPv6 back as it was.
test_stopped_download_restores_ipv6() (
    load
    echo 0 > "$TEST_DIR/all"
    echo 0 > "$TEST_DIR/default"
    sysctl() {
        local key="${2#net.ipv6.conf.}"
        case "$1" in
            -n) cat "$TEST_DIR/${key%%.*}" ;;
            -w) echo "${2#*=}" > "$TEST_DIR/${key%%.*}" ;;
        esac
    }
    _go_clear_stale_module_partials() { :; }
    mkdir "$TEST_DIR/path"
    printf '#!/bin/sh\nexec sleep 20\n' > "$TEST_DIR/path/go"
    chmod +x "$TEST_DIR/path/go"
    PATH="$TEST_DIR/path:$PATH"
    GO_FORCE_IPV4=1
    _run_go_mod_download_bounded > /dev/null 2>&1 &
    local run=$! waited=0
    until [ "$(cat "$TEST_DIR/default")" = 1 ] || [ "$waited" -ge 50 ]; do sleep 0.1; waited=$((waited + 1)); done
    [ "$(cat "$TEST_DIR/all" "$TEST_DIR/default" | tr '\n' ' ')" = "1 1 " ] || fail "IPv6 was not switched off"
    kill -TERM "$run"
    wait "$run" 2>/dev/null || true
    [ "$(cat "$TEST_DIR/all" "$TEST_DIR/default" | tr '\n' ' ')" = "0 0 " ] || fail "IPv6 stays off after a stopped download"
    rm -rf "$TEST_DIR"
)

# A rebuilt server that does not come up gives way to the one before.
test_failed_rebuild_goes_back() (
    load
    print_header() { :; }
    press_enter() { :; }
    detect_installation() { INSTALL_STATUS=complete; }
    detect_architecture() { :; }
    graceful_stop_services() { :; }
    journalctl() { :; }
    systemctl() { :; }
    room_for_binary() { :; }
    put_binary_back() { mv "$1" "$RUSTDESK_PATH/neodesk-server"; }
    install_staged_binary() { mv "$RUSTDESK_PATH/neodesk-server" "$RUSTDESK_PATH/neodesk-server$1"; cp "$STAGED_SERVER_BINARY" "$RUSTDESK_PATH/neodesk-server"; }
    start_services_with_verification() { [ "$(cat "$RUSTDESK_PATH/neodesk-server")" = before ]; }
    GO_SERVER_SOURCE="$TEST_DIR/source"
    mkdir "$GO_SERVER_SOURCE"
    compile_go_server() { echo broken > "$GO_SERVER_SOURCE/neodesk-server"; }
    echo before > "$RUSTDESK_PATH/neodesk-server"
    do_rebuild_go_server > "$TEST_DIR/out" 2>&1
    [ "$(cat "$RUSTDESK_PATH/neodesk-server")" = before ] || fail "the broken server stays: $(cat "$TEST_DIR/out")"
    grep -q 'Rollback successful' "$TEST_DIR/out" || fail "the way back is not reported: $(cat "$TEST_DIR/out")"
    rm -rf "$TEST_DIR"
)

# A repair step that fails leaves the next ones and the menu running; a
# mistyped update channel changes nothing.
test_menu_goes_on_after_a_failure() (
    load
    print_header() { :; }
    print_status() { :; }
    press_enter() { :; }
    detect_installation() { INSTALL_STATUS=complete; }
    check_le_folder() { :; }
    check_management_capabilities() { :; }
    preserve_database_config() { :; }
    local step
    for step in binaries services permissions https_tls; do eval "repair_$step() { echo $step >> '$TEST_DIR/steps'; }"; done
    repair_database() { echo database >> "$TEST_DIR/steps"; return 1; }
    menu_choose() { MENU_CHOICE=6; }
    do_repair > "$TEST_DIR/out" 2>&1
    [ "$(tr '\n' ' ' < "$TEST_DIR/steps")" = "binaries database services permissions https_tls " ] || fail "the full repair ran $(tr '\n' ' ' < "$TEST_DIR/steps")"
    grep -q 'steps failed: database\.' "$TEST_DIR/out" || fail "the failed step is not named: $(cat "$TEST_DIR/out")"
    menu_choose() { MENU_CHOICE=2; }
    do_repair > /dev/null 2>&1

    for step in devel ""; do
        echo UPDATE_GITHUB_BRANCH=dev > "$CONSOLE_PATH/.env"
        menu_choose() { MENU_CHOICE="$step"; }
        switch_update_channel > /dev/null 2>&1
        grep -qx UPDATE_GITHUB_BRANCH=dev "$CONSOLE_PATH/.env" || fail "the answer '$step' switched the update channel"
    done
    rm -rf "$TEST_DIR"
)

# With other signal and relay ports in .env the checks look at those.
test_checks_take_the_given_ports() (
    load
    printf 'SIGNAL_PORT=22116\nRELAY_PORT=22117\nHTTPS_ENABLED=false\n' > "$CONSOLE_PATH/.env"
    printf '[Service]\nEnvironment=NEODESK_SUPERVISOR=systemd\n' > "$SERVER_UNIT"
    systemctl() { :; }
    journalctl() { :; }
    curl() { return 7; }
    ss() { printf 'LISTEN 0 1 *:22116 *:*\nLISTEN 0 1 *:22117 *:*\n'; }
    verify_service_health() { [ "$2" = 22116 ]; }
    run_protocol_tests > "$TEST_DIR/out" 2>&1 || true
    grep -q 'listening on signal port :22116' "$TEST_DIR/out" && grep -q 'Listener present on TCP :22117' "$TEST_DIR/out" \
        && grep -q 'go_signal=22116 go_relay=22117' "$TEST_DIR/out" || fail "the protocol tests look at other ports: $(cat "$TEST_DIR/out")"
    rm -rf "$TEST_DIR"
)

# Enterprise TLS makes a self-signed certificate, which RustDesk clients
# refuse, so the client API port stays on HTTP.
test_enterprise_tls_keeps_the_client_api_on_http() (
    load
    print_header() { :; }
    press_enter() { :; }
    menu_choose() { MENU_CHOICE=5; }
    get_public_ip() { echo 203.0.113.7; }
    ip() { :; }
    openssl() { :; }
    run_as_service_user() { "$@"; }
    deploy_ssl_material_to_rustdesk_dir() { :; }
    sync_go_server_signal_relay_tls() { :; }
    maybe_offer_standard_https_port() { :; }
    confirm() { return 1; }
    : > "$CONSOLE_PATH/.env"
    do_configure_ssl > "$TEST_DIR/out" 2>&1 <<< "" || fail "Enterprise TLS failed: $(cat "$TEST_DIR/out")"
    grep -qx 'RUSTDESK_API_TLS=false' "$CONSOLE_PATH/.env" || fail "the client API port takes the self-signed certificate: $(cat "$CONSOLE_PATH/.env")"
    rm -rf "$TEST_DIR"
)

# An option without its value is named, and --from finds the 32-bit ARM file.
test_options_without_a_value() (
    load
    local option out
    for option in --relay-servers --relay --pg-uri; do
        out=$(bash -c 'installer="$1"; set -- "$2"; source "$installer"' _ "$SCRIPT_ROOT/install/neodesk.sh" "$option" 2>&1) && fail "$option without a value is taken"
        case "$out" in *"ERROR: $option needs"*) ;; *) fail "$option without a value says: $out" ;; esac
    done
    FROM_DIR="$TEST_DIR/files" ARCH=armv7l
    mkdir "$FROM_DIR"
    printf '#!/bin/sh\n# upgrade-env --from FILE\necho neodesk-server 4.3.4\n' > "$FROM_DIR/neodesk-server-linux-armv7"
    (cd "$FROM_DIR" && sha256sum neodesk-server-linux-armv7 > neodesk-server-linux-armv7.sha256)
    out=$(obtain_server_binary 2>&1) || fail "--from on 32-bit ARM: $out"
    rm -rf "$TEST_DIR"
)

# A fresh .env gives the server the admin password the console shows
# (INIT_ADMIN_PASS): the server makes the first admin before the console
# starts, and the console keeps an admin it did not make.
test_fresh_env_admin_password() (
    load
    cat > "$RUSTDESK_PATH/neodesk-server" <<'FAKE'
#!/bin/bash
# Stands in for the binary: upgrade-env --from FILE (the commands it has)
if [ "$1 $2" = "env merge" ]; then
    printf 'DEFAULT_ADMIN_PASSWORD=%s\nDB_TYPE=sqlite\n' "$ND_SUBST_DEFAULT_ADMIN_PASSWORD" > "$4"
    echo '{"success":true,"mode":"fresh","added":[]}'
fi
exit 0
FAKE
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    ADMIN_PASSWORD='Fresh-Admin-Pass-1'
    USE_POSTGRESQL=false
    merge_console_env true >/dev/null
    grep -qx 'INIT_ADMIN_PASS=Fresh-Admin-Pass-1' "$CONSOLE_PATH/.env" \
        || fail "a fresh .env has no INIT_ADMIN_PASS of the admin password: $(grep -c INIT_ADMIN_PASS "$CONSOLE_PATH/.env") lines"
    # The binary stands in for an older one, which reads DB_URL
    grep -qx "DB_URL=$RUSTDESK_PATH/db_v2.sqlite3" "$CONSOLE_PATH/.env" || fail "DB_URL of a fresh SQLite install on an older binary"
    # L65: a fresh install starts in Managed; .env is only the first
    # default, a mode saved in the console wins
    grep -qx 'ENROLLMENT_MODE=managed' "$CONSOLE_PATH/.env" || fail "a fresh .env does not start in Managed"
    rm -rf "$TEST_DIR"
)

# database_lines FILE: the lines of an env file that name the database.
database_lines() {
    grep -E '^(DATABASE_URL|DB_URL|DB_TYPE|DB_PATH)=' "$1" | tr '\n' ' '
}

# L70: the installer writes the database once, as DATABASE_URL, for a
# binary that reads it; older env files are read as the server reads them.
test_database_url_only() (
    load
    cat > "$RUSTDESK_PATH/neodesk-server" <<'FAKE'
#!/bin/bash
# Stands in for the binary: upgrade-env --from FILE (the commands it has),
# and the server's warning "Remove DB_TYPE to use DATABASE_URL". env merge
# writes the template's lines, or appends those the file lacks
if [ "$1 $2" = "env merge" ]; then
    case " $* " in *" --fresh "*) : > "$4" ;; esac
    grep -q '^DEFAULT_ADMIN_PASSWORD=' "$4" 2>/dev/null || printf 'DEFAULT_ADMIN_PASSWORD=%s\n' "$ND_SUBST_DEFAULT_ADMIN_PASSWORD" >> "$4"
    grep -q '^DATABASE_URL=' "$4" 2>/dev/null || printf 'DATABASE_URL=%s\n' "$ND_SUBST_DATABASE_URL" >> "$4"
    echo '{"success":true,"mode":"merge","added":[]}'
fi
exit 0
FAKE
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    ADMIN_PASSWORD='Database-Url-Pass-1'
    USE_POSTGRESQL=false
    merge_console_env true >/dev/null
    [ "$(database_lines "$CONSOLE_PATH/.env")" = "DATABASE_URL=$RUSTDESK_PATH/db_v2.sqlite3 " ] \
        || fail "a fresh SQLite install names its database as: $(database_lines "$CONSOLE_PATH/.env")"
    local pg='postgres://bd:p&w|d@127.0.0.1:5432/bd?sslmode=disable'
    rm -f "$CONSOLE_PATH/.env"
    USE_POSTGRESQL=true
    POSTGRESQL_URI="$pg"
    merge_console_env true >/dev/null
    [ "$(database_lines "$CONSOLE_PATH/.env")" = "DATABASE_URL=$pg " ] \
        || fail "a fresh PostgreSQL install names its database as: $(database_lines "$CONSOLE_PATH/.env")"

    # A move between databases leaves DATABASE_URL alone, also in an older
    # file (one without its last line end)
    printf 'SESSION_SECRET=kept\nDB_TYPE=sqlite\nDB_PATH=/old/db.sqlite3\nDATABASE_URL=\nDB_URL=/old/db.sqlite3' > "$CONSOLE_PATH/.env"
    use_database_in_env postgres "$pg"
    [ "$(database_lines "$CONSOLE_PATH/.env")" = "DATABASE_URL=$pg " ] \
        || fail "the move to PostgreSQL names the database as: $(database_lines "$CONSOLE_PATH/.env")"
    grep -qx 'SESSION_SECRET=kept' "$CONSOLE_PATH/.env" || fail "the move lost another line of .env"
    use_database_in_env sqlite /data/db_v2.sqlite3
    [ "$(database_lines "$CONSOLE_PATH/.env")" = "DATABASE_URL=/data/db_v2.sqlite3 " ] \
        || fail "the move back to SQLite names the database as: $(database_lines "$CONSOLE_PATH/.env")"

    # An update keeps an older file as it is, and preserves its database
    printf 'DB_TYPE=postgres\nDATABASE_URL=%s\nDB_URL=%s\n' "$pg" "$pg" > "$CONSOLE_PATH/.env"
    USE_POSTGRESQL=false
    POSTGRESQL_URI=""
    preserve_database_config
    [ "$USE_POSTGRESQL" = true ] && [ "$POSTGRESQL_URI" = "$pg" ] || fail "an older PostgreSQL install is not seen as one"
    merge_console_env false >/dev/null
    [ "$(database_lines "$CONSOLE_PATH/.env")" = "DB_TYPE=postgres DATABASE_URL=$pg DB_URL=$pg " ] \
        || fail "an update changed an older file's database: $(database_lines "$CONSOLE_PATH/.env")"
    # A file of this installer names PostgreSQL by its address alone
    printf 'DATABASE_URL=%s\n' "$pg" > "$CONSOLE_PATH/.env"
    USE_POSTGRESQL=false
    preserve_database_config
    [ "$USE_POSTGRESQL" = true ] && [ "$POSTGRESQL_URI" = "$pg" ] || fail "DATABASE_URL alone is not seen as PostgreSQL"
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    USE_POSTGRESQL=false
    merge_console_env false >/dev/null
    [ "$(database_lines "$CONSOLE_PATH/.env")" = "DATABASE_URL=$RUSTDESK_PATH/db_v2.sqlite3 " ] \
        || fail "an update of a file that names no database writes: $(database_lines "$CONSOLE_PATH/.env")"

    # Read as the server reads them (envvar.DatabaseFrom)
    local file="$TEST_DIR/read.env" want text
    while IFS='|' read -r want text; do
        printf '%b' "$text" > "$file"
        [ "$(env_database_type "$file") $(env_database_url "$file")" = "$want" ] \
            || fail "$text is read as '$(env_database_type "$file") $(env_database_url "$file")', want '$want'"
    done <<'CASES'
postgres postgres://a@h/d|DB_TYPE=postgres\nDATABASE_URL=postgres://a@h/d\nDB_URL=postgres://a@h/d\n
sqlite /old/db|DB_TYPE=sqlite\nDATABASE_URL=\nDB_URL=/old/db\n
sqlite /old/db|DB_TYPE=sqlite\nDATABASE_URL=postgres://a@h/d\nDB_URL=/old/db\n
sqlite |DB_TYPE=SQLite\nDATABASE_URL=postgres://a@h/d\nDB_URL=postgresql://a@h/d\n
postgres postgresql://a@h/d|DATABASE_URL=postgresql://a@h/d\n
postgres postgres://a@h/d|DATABASE_URL=\nDB_URL=postgres://a@h/d\n
sqlite /srv/db.sqlite3|DATABASE_URL=sqlite:///srv/db.sqlite3\nDB_URL=/other\n
sqlite /srv/db.sqlite3|DATABASE_URL=SQLite:/srv/db.sqlite3\n
sqlite |SESSION_SECRET=x\n
CASES
    rm -rf "$TEST_DIR"
)

# UP8: an update channel given to the installer (install.sh passes its
# --channel) goes into .env over the template's main, on a fresh
# install and on an update; without one .env keeps what it has.
test_update_channel_in_env() (
    export UPDATE_GITHUB_BRANCH=dev
    load
    cat > "$RUSTDESK_PATH/neodesk-server" <<'FAKE'
#!/bin/bash
# Stands in for the binary: upgrade-env --from FILE (the commands it has)
if [ "$1 $2" = "env merge" ]; then
    grep -q '^UPDATE_GITHUB_BRANCH=' "$4" 2>/dev/null || printf 'UPDATE_GITHUB_BRANCH=main\n' >> "$4"
    echo '{"success":true,"mode":"merge","added":[]}'
fi
exit 0
FAKE
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    ADMIN_PASSWORD='Channel-Test-1'
    USE_POSTGRESQL=false
    merge_console_env true >/dev/null
    grep -qx 'UPDATE_GITHUB_BRANCH=dev' "$CONSOLE_PATH/.env" \
        || fail "a fresh install from dev writes $(grep '^UPDATE_GITHUB_BRANCH=' "$CONSOLE_PATH/.env")"

    # An update reads the channel before it downloads the binary
    printf 'UPDATE_GITHUB_BRANCH=main\n' > "$CONSOLE_PATH/.env"
    read_update_github_branch_from_env
    [ "$UPDATE_GITHUB_BRANCH" = dev ] || fail "the given channel lost to the main in .env: $UPDATE_GITHUB_BRANCH"
    merge_console_env false >/dev/null
    [ "$(grep -c '^UPDATE_GITHUB_BRANCH=' "$CONSOLE_PATH/.env")" = 1 ] || fail "the key is in .env twice"
    grep -qx 'UPDATE_GITHUB_BRANCH=dev' "$CONSOLE_PATH/.env" \
        || fail "an update with a given channel keeps $(grep '^UPDATE_GITHUB_BRANCH=' "$CONSOLE_PATH/.env")"
    rm -rf "$TEST_DIR"
)

# The server's own updater reads the channel from .env, so a given channel
# is in .env before neodesk-server update runs
test_update_channel_before_server_update() (
    export UPDATE_GITHUB_BRANCH=dev
    load
    printf 'UPDATE_GITHUB_BRANCH=main\n' > "$CONSOLE_PATH/.env"
    do_backup_silent() { :; }
    print_step() { :; }
    print_error() { :; }
    SERVER_BINARY_FILE=""
    FROM_SOURCE=false
    unset RELEASE_BASE_URL
    fake_current_binary
    server_cmd() {
        grep '^UPDATE_GITHUB_BRANCH=' "$CONSOLE_PATH/.env" > "$TEST_DIR/seen"
        return 1
    }
    update_go_install >/dev/null 2>&1 || true
    [ "$(cat "$TEST_DIR/seen" 2>/dev/null)" = "UPDATE_GITHUB_BRANCH=dev" ] \
        || fail "neodesk-server update ran with $(cat "$TEST_DIR/seen" 2>/dev/null || echo 'no channel') in .env"
    rm -rf "$TEST_DIR"
)

test_update_channel_kept_without_one() (
    unset UPDATE_GITHUB_BRANCH
    load
    cat > "$RUSTDESK_PATH/neodesk-server" <<'FAKE'
#!/bin/bash
# Stands in for the binary: upgrade-env --from FILE (the commands it has)
[ "$1 $2" = "env merge" ] && echo '{"success":true,"mode":"merge","added":[]}'
exit 0
FAKE
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    USE_POSTGRESQL=false
    printf 'UPDATE_GITHUB_BRANCH=dev\nDEFAULT_ADMIN_PASSWORD=x\n' > "$CONSOLE_PATH/.env"
    merge_console_env false >/dev/null
    grep -qx 'UPDATE_GITHUB_BRANCH=dev' "$CONSOLE_PATH/.env" || fail "an update without a channel changed .env"
    if grep -q '^ENROLLMENT_MODE' "$CONSOLE_PATH/.env"; then fail "an update added an enrollment mode to .env"; fi
    read_update_github_branch_from_env
    [ "$UPDATE_GITHUB_BRANCH" = dev ] || fail "the channel of .env was not read: $UPDATE_GITHUB_BRANCH"
    rm -rf "$TEST_DIR"
)

# The server folder holds the database and the keys: the service's group
# may write it, nobody else may list or read it (upstream audit C3).
test_server_folder_mode() (
    load
    SERVICE_USER=$(id -un)
    printf 'x' > "$RUSTDESK_PATH/db_v2.sqlite3"
    set_server_folder_permissions
    mode=$(stat -c %a "$RUSTDESK_PATH")
    [ "$mode" = 2770 ] || fail "the server folder has mode $mode, want 2770"
    rm -rf "$TEST_DIR"
)

# On the VM image the binary root's units run is root's own, in a folder
# where the service account can replace only its own files; the database and
# the keys stay the service account's.
test_appliance_binary_is_roots() (
    load
    local owned="$TEST_DIR/owned" mode
    SERVICE_USER=neodesk
    APPLIANCE_MODE=true
    chown() { printf '%s\n' "chown $*" >> "$owned"; }
    own_by_service_user() { printf 'service %s\n' "$@" >> "$owned"; }
    printf 'x' | tee "$RUSTDESK_PATH/db_v2.sqlite3" "$RUSTDESK_PATH/neodesk-server" "$RUSTDESK_PATH/neodesk-server.prev" >/dev/null
    set_server_folder_permissions
    grep -qxF "chown -h root:root $RUSTDESK_PATH/neodesk-server" "$owned" || fail "the binary is not root's: $(cat "$owned")"
    grep -qxF "chown -h root:root $RUSTDESK_PATH/neodesk-server.prev" "$owned" || fail "the binary's copy is not root's: $(cat "$owned")"
    grep -qxF "service $RUSTDESK_PATH/db_v2.sqlite3" "$owned" || fail "the database is not the service account's: $(cat "$owned")"
    if grep -q '^service .*neodesk-server' "$owned"; then fail "the binary goes to the service account: $(cat "$owned")"; fi
    mode=$(stat -c %a "$RUSTDESK_PATH")
    [ "$mode" = 3770 ] || fail "the server folder has mode $mode, want 3770"
    rm -rf "$TEST_DIR"
)

# The console's language files, themes and images come from the binary:
# an update copies none from a web-nodejs folder an older release left in
# the checkout, and the console folder keeps its .env, data, installed
# fonts and language files.
test_console_home_copies_no_console_files() (
    load
    SCRIPT_DIR="$TEST_DIR/checkout"
    mkdir -p "$SCRIPT_DIR/web-nodejs/lang" "$SCRIPT_DIR/web-nodejs/themes"
    printf '{"old":true}\n' > "$SCRIPT_DIR/web-nodejs/lang/en.json"
    printf 'old\n' > "$SCRIPT_DIR/web-nodejs/themes/dark.css"
    mkdir -p "$CONSOLE_PATH/data/transfers" "$CONSOLE_PATH/public/fonts" "$CONSOLE_PATH/lang"
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    printf 'file\n' > "$CONSOLE_PATH/data/transfers/a.bin"
    printf 'font\n' > "$CONSOLE_PATH/public/fonts/inter.woff2"
    printf '{"custom":true}\n' > "$CONSOLE_PATH/lang/xx.json"
    SERVICE_USER=$(id -un)
    MINIMAL_MODE=false
    STORE_ADMIN_CREDENTIALS=false
    print_step() { :; }
    print_success() { :; }
    ensure_service_user() { :; }
    merge_console_env() { [ "$1" = false ] || fail "an install with .env counted as fresh"; }
    setup_console_home >/dev/null
    [ ! -e "$CONSOLE_PATH/lang/en.json" ] || fail "the update copied the checkout's web-nodejs/lang into the console folder"
    [ ! -e "$CONSOLE_PATH/themes" ] || fail "the update copied the checkout's web-nodejs/themes into the console folder"
    [ "$(cat "$CONSOLE_PATH/.env")" = SESSION_SECRET=kept ] || fail "the update changed .env"
    [ -f "$CONSOLE_PATH/data/transfers/a.bin" ] || fail "the update lost a file of data/"
    [ -f "$CONSOLE_PATH/public/fonts/inter.woff2" ] || fail "the update lost an installed font"
    [ -f "$CONSOLE_PATH/lang/xx.json" ] || fail "the update lost a language file of the console folder"
    rm -rf "$TEST_DIR"
)

# L31: releases, the update channel and the unit's documentation link
# name the fork's repository.
test_releases_come_from_the_fork() (
    unset UPDATE_GITHUB_OWNER UPDATE_GITHUB_REPO UPDATE_GITHUB_BRANCH RELEASE_BASE_URL
    load
    local base
    base=$(release_base_url)
    [ "$base" = "https://github.com/neo-stk/neodesk/releases/latest/download" ] \
        || fail "the stable channel downloads from $base"
    UPDATE_GITHUB_BRANCH=dev
    base=$(release_base_url)
    [ "$base" = "https://github.com/neo-stk/neodesk/releases/download/dev" ] \
        || fail "the development channel downloads from $base"
    write_server_unit "-mode all" ""
    grep -qx "Documentation=https://github.com/neo-stk/neodesk" "$SERVER_UNIT" \
        || fail "the unit's documentation link: $(grep '^Documentation=' "$SERVER_UNIT")"
    rm -rf "$TEST_DIR"
)

# L140: --channel picks the update channel, and a failed download says
# what to do: no stable release yet, or no way out to the internet.
test_channel_and_download_errors() (
    unset UPDATE_GITHUB_BRANCH RELEASE_BASE_URL UPDATE_GITHUB_OWNER UPDATE_GITHUB_REPO
    set -- --channel dev
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    [ "$UPDATE_GITHUB_BRANCH" = dev ] && [ "$UPDATE_GITHUB_BRANCH_GIVEN" = dev ] \
        || fail "--channel dev gives the channel '$UPDATE_GITHUB_BRANCH' (given '$UPDATE_GITHUB_BRANCH_GIVEN')"
    load
    print_info() { echo "$1"; }
    unset UPDATE_GITHUB_BRANCH_GIVEN
    UPDATE_GITHUB_BRANCH=main
    local out
    curl() { printf '404'; }
    out=$(download_release_binary "$TEST_DIR" 2>&1) && fail "a download that found nothing succeeded"
    case "$out" in
        *"no stable release"*"--channel dev"*"--binary"*) ;;
        *) fail "a missing stable release says: $out" ;;
    esac
    curl() { printf '000'; return 6; }
    out=$(download_release_binary "$TEST_DIR" 2>&1) && fail "a download without network succeeded"
    case "$out" in
        *"Could not reach"*"--binary"*) ;;
        *) fail "a download without network says: $out" ;;
    esac
    if bash "$SCRIPT_ROOT/install/neodesk.sh" --channel nightly >/dev/null 2>&1; then fail "--channel nightly was taken"; fi
    rm -rf "$TEST_DIR"
)

# L141: the installer runs piped from curl, takes no answers from a pipe,
# and leaves the neodesk command behind for updates and the uninstall.
test_one_command_install() (
    local out
    # main runs: it asks for root, or as root it looks for an install
    out=$(cd "$(mktemp -d)" && timeout 60 bash -s -- --check-permissions < "$SCRIPT_ROOT/install/neodesk.sh" 2>&1 || true)
    case "$out" in
        *"requires root"*|*"Detecting installation"*) ;;
        *) fail "neodesk.sh piped into bash did not start: $out" ;;
    esac
    load
    AUTO_MODE=false
    default_to_auto_without_terminal < /dev/null
    [ "$AUTO_MODE" = true ] || fail "without a terminal the installer would ask questions"
    out=$( (press_enter; confirm "Go on?" && echo yes || echo no) < /dev/null 2>/dev/null)
    case "$out" in
        *no) ;;
        *) fail "without a terminal a question did not take its default: $out" ;;
    esac
    commands_in_test_dir
    install_manager_command >/dev/null
    [ -x "$MANAGER_COMMAND" ] || fail "no neodesk-setup command was left behind"
    cmp -s "$MANAGER_COMMAND" "$SCRIPT_ROOT/install/neodesk.sh" || fail "the neodesk-setup command is not this installer"
    rm -rf "$TEST_DIR"
)

# A250: the console's default port is 3375. An install whose settings name
# a port (CONSOLE_PORT or PORT in .env or the unit) keeps it; one that
# names none followed the old default, 5000, and moves to 3375 at its
# update: the update says so at the end, with how to keep 5000, and opens
# 3375 in the firewall the installer manages.
test_update_moves_the_default_console_port() (
    load
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    : > "$SERVER_UNIT"
    console_port_named && fail "an install without a port counts as one that names one"
    [ "$(resolve_panel_http_port)" = 3375 ] || fail "the default console port is $(resolve_panel_http_port)"
    configure_firewall_rules() { echo "firewall $(firewall_ports | tr '\n' ' ')" >> "$TEST_DIR/calls"; }
    local out
    out=$(note_console_port_move false 2>&1)
    case "$out" in
        *"The console now answers on port 3375; it was 5000"*"CONSOLE_PORT=5000"*"$CONSOLE_PATH/.env"*) ;;
        *) fail "the update does not say the console moved: $out" ;;
    esac
    grep -q 'firewall .*3375/tcp' "$TEST_DIR/calls" || fail "the update did not open 3375 in the firewall: $(cat "$TEST_DIR/calls" 2>&1)"
    : > "$TEST_DIR/calls"
    out=$(note_console_port_move true 2>&1)
    [ -z "$out" ] || fail "an install that names its port was told it moved: $out"
    [ ! -s "$TEST_DIR/calls" ] || fail "an install that names its port got firewall changes"
    for setting in 'CONSOLE_PORT=5000' 'CONSOLE_PORT=5080' 'PORT=5080'; do
        printf '%s\n' "$setting" > "$CONSOLE_PATH/.env"
        console_port_named || fail "$setting in .env does not count as a port the install names"
    done
    [ "$(resolve_panel_http_port)" = 5080 ] || fail "a configured port does not win: $(resolve_panel_http_port)"
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    printf '[Service]\nEnvironment=CONSOLE_PORT=5000\n' > "$SERVER_UNIT"
    console_port_named || fail "CONSOLE_PORT in the unit does not count as a port the install names"
    rm -rf "$TEST_DIR"
)

# Piped from curl, and as the installed neodesk-setup, the installer takes
# neodesk.sh from the release it installs, never from a branch's raw
# files: the release folder this run downloaded from, else the release of
# the installed binary's version, or the "dev" release on the development
# channel. The release's SHA256SUMS and its signature (SHA256SUMS.sig)
# check the file; one that fails, or a release without neodesk.sh
# (3.6.0-rc.4 and older), leaves neodesk-setup as it is.
test_installer_comes_from_the_release() (
    load
    if ! command -v openssl >/dev/null || ! openssl pkeyutl -help 2>&1 | grep -q -- -rawin; then
        echo "skipped: no OpenSSL 3"
        exit 0
    fi
    commands_in_test_dir
    mkdir -p "$TEST_DIR/sbin" "$TEST_DIR/bin"
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/key.pem" 2>/dev/null
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/other.pem" 2>/dev/null
    RELEASE_PUBLIC_KEY_PEM=$(openssl pkey -in "$TEST_DIR/key.pem" -pubout 2>/dev/null)
    local rel="$TEST_DIR/release"
    mkdir -p "$rel"
    { cat "$SCRIPT_ROOT/install/neodesk.sh"; echo "# the release's copy"; } > "$rel/neodesk.sh"
    # sign_list KEY: the release's SHA256SUMS and its signature by KEY
    sign_list() {
        (cd "$rel" && sha256sum neodesk.sh > SHA256SUMS)
        { printf 'neodesk-release-files-v1\n'; cat "$rel/SHA256SUMS"; } > "$TEST_DIR/payload"
        openssl pkeyutl -sign -inkey "$1" -rawin -in "$TEST_DIR/payload" | base64 -w0 > "$rel/SHA256SUMS.sig"
    }
    sign_list "$TEST_DIR/key.pem"
    printf '#!/bin/sh\n[ "$1" = -version ] && echo "neodesk-server 3.6.0-rc.5 (built 2026-11-25T10:00:00Z, commit abc1234)"\nexit 0\n' \
        > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    # curl answers from the release folder by the file's name
    curl() {
        local a prev="" dest="" url=""
        for a in "$@"; do [ "$prev" = -o ] && dest="$a"; prev="$a"; url="$a"; done
        printf '%s\n' "$url" >> "$TEST_DIR/fetched"
        if [ -f "$rel/${url##*/}" ]; then cp "$rel/${url##*/}" "$dest"; printf 200; else printf 404; fi
    }
    # from URL WHAT: piped from curl, neodesk-setup is the release's
    # neodesk.sh, fetched from URL
    from() {
        : > "$TEST_DIR/fetched"
        rm -f "$MANAGER_COMMAND"
        install_manager_command >/dev/null 2>&1
        grep -qxF -- "$1/neodesk.sh" "$TEST_DIR/fetched" || fail "$2: neodesk.sh came from $(tr '\n' ' ' < "$TEST_DIR/fetched")"
        cmp -s "$MANAGER_COMMAND" "$rel/neodesk.sh" || fail "$2: neodesk-setup is not the release's neodesk.sh"
        if grep -q githubusercontent "$TEST_DIR/fetched"; then fail "$2: a raw file was fetched"; fi
    }
    NEODESK_SELF=""
    UPDATE_GITHUB_BRANCH=main
    from https://github.com/neo-stk/neodesk/releases/download/v3.6.0-rc.5 "the installed binary's release"
    UPDATE_GITHUB_BRANCH=dev
    from https://github.com/neo-stk/neodesk/releases/download/dev "the development channel"
    RELEASE_FOLDER_USED=https://example.test/releases/x
    from https://example.test/releases/x "the folder this run installed from"
    unset RELEASE_FOLDER_USED
    UPDATE_GITHUB_BRANCH=main

    # kept WHAT: as the installed neodesk-setup, it stays as it is
    NEODESK_SELF="$MANAGER_COMMAND"
    kept() {
        install -m 0755 "$SCRIPT_ROOT/install/neodesk.sh" "$MANAGER_COMMAND"
        install_manager_command >/dev/null 2>&1
        cmp -s "$MANAGER_COMMAND" "$SCRIPT_ROOT/install/neodesk.sh" || fail "$1 replaced neodesk-setup"
    }
    printf '# changed\n' >> "$rel/neodesk.sh"
    kept "a neodesk.sh the release's SHA256SUMS does not name"
    sign_list "$TEST_DIR/other.pem"
    kept "a neodesk.sh whose list another key signed"
    rm -f "$rel/SHA256SUMS.sig"
    kept "a neodesk.sh without the list's signature"
    sign_list "$TEST_DIR/key.pem"
    install -m 0755 "$SCRIPT_ROOT/install/neodesk.sh" "$MANAGER_COMMAND"
    install_manager_command >/dev/null 2>&1
    cmp -s "$MANAGER_COMMAND" "$rel/neodesk.sh" || fail "the installed neodesk-setup did not update itself from the release"
    sed -i 's/^VERSION=".*"/VERSION="3.6.0"/' "$rel/neodesk.sh"
    sign_list "$TEST_DIR/key.pem"
    kept "a neodesk.sh older than this one"
    rm -f "$rel/neodesk.sh" "$rel/SHA256SUMS" "$rel/SHA256SUMS.sig"
    kept "a release without neodesk.sh"
    unset -f curl
    rm -rf "$TEST_DIR"
)

# L431: the installer's manager is neodesk-setup, and neodesk is the
# command line: a copy of the server binary (mode 755, root's own), which
# any user may run while the server folder stays closed, and which hands
# the installer's options to neodesk-setup. Nothing stays at the manager's
# old place, where it would come first in root's PATH.
test_install_places_neodesk_setup_and_the_command_line() (
    load
    [ "$MANAGER_COMMAND" = /usr/local/sbin/neodesk-setup ] || fail "the manager is installed as $MANAGER_COMMAND"
    [ "${CLI_COMMAND:-}" = /usr/local/bin/neodesk ] || fail "the command line is not /usr/local/bin/neodesk: ${CLI_COMMAND:-none}"
    [ "${OLD_MANAGER_COMMAND:-}" = /usr/local/sbin/neodesk ] || fail "the manager's old place is ${OLD_MANAGER_COMMAND:-unknown}"
    commands_in_test_dir
    fake_handing_binary
    install_manager_command >/dev/null
    [ -x "$MANAGER_COMMAND" ] || fail "no neodesk-setup"
    cmp -s "$MANAGER_COMMAND" "$SCRIPT_ROOT/install/neodesk.sh" || fail "neodesk-setup is not this installer"
    [ -f "$CLI_COMMAND" ] && [ ! -L "$CLI_COMMAND" ] && cmp -s "$CLI_COMMAND" "$RUSTDESK_PATH/neodesk-server" \
        || fail "neodesk is not a copy of the server binary: $(ls -l "$CLI_COMMAND" 2>&1)"
    [ "$(stat -c %a "$CLI_COMMAND")" = 755 ] || fail "neodesk has mode $(stat -c %a "$CLI_COMMAND")"
    [ ! -e "$OLD_MANAGER_COMMAND" ] || fail "something is at the manager's old place"
    local out
    out=$(print_install_summary 2>&1)
    for want in "sudo neodesk-setup --update" "sudo neodesk-setup --uninstall" "neodesk --help"; do
        case "$out" in *"$want"*) ;; *) fail "the summary does not name $want: $out" ;; esac
    done
    rm -rf "$TEST_DIR"
)

# L431: an install whose /usr/local/sbin/neodesk is the old manager
# (3.6.0-rc.4 or older) moves to neodesk-setup and the command line neodesk
# at its update, and so does one whose neodesk is the link into the server
# folder that builds before 3.6.0-rc.5 placed. Each update copies the new
# binary to neodesk.
# Until the server binary hands the installer's options over, neodesk
# stays the manager; a neodesk of someone else stays, and so does the old
# manager then. neodesk-setup is replaced by a new file, never written
# over: a copy that runs reads on from the file it opened.
test_update_moves_the_old_manager() (
    load
    commands_in_test_dir
    mkdir -p "$TEST_DIR/sbin"
    install -m 0755 "$SCRIPT_ROOT/install/neodesk.sh" "$OLD_MANAGER_COMMAND"
    fake_current_binary
    install_manager_command >/dev/null 2>&1
    [ -x "$MANAGER_COMMAND" ] || fail "no neodesk-setup next to an older binary"
    [ -x "$OLD_MANAGER_COMMAND" ] || fail "next to an older binary, neodesk is no longer the manager"
    [ ! -e "$CLI_COMMAND" ] && [ ! -L "$CLI_COMMAND" ] || fail "neodesk links to a binary that takes --update for a command of its own"

    fake_handing_binary
    install_manager_command >/dev/null 2>&1
    [ ! -L "$CLI_COMMAND" ] && cmp -s "$CLI_COMMAND" "$RUSTDESK_PATH/neodesk-server" || fail "the update placed no copy of the binary as neodesk"
    [ ! -e "$OLD_MANAGER_COMMAND" ] || fail "the old manager is still at /usr/local/sbin/neodesk"
    printf '# the next release\n' >> "$RUSTDESK_PATH/neodesk-server"
    install_manager_command >/dev/null 2>&1
    cmp -s "$CLI_COMMAND" "$RUSTDESK_PATH/neodesk-server" || fail "the update did not copy the new binary to neodesk"
    rm -f "$CLI_COMMAND"
    ln -s "$RUSTDESK_PATH/neodesk-server" "$CLI_COMMAND"
    install_manager_command >/dev/null 2>&1
    [ ! -L "$CLI_COMMAND" ] && cmp -s "$CLI_COMMAND" "$RUSTDESK_PATH/neodesk-server" \
        || fail "the link of an earlier build did not become the copy: $(ls -l "$CLI_COMMAND" 2>&1)"
    local inode
    inode=$(stat -c %i "$MANAGER_COMMAND")
    install_manager_command >/dev/null 2>&1
    [ "$(stat -c %i "$MANAGER_COMMAND")" != "$inode" ] || fail "neodesk-setup was written over in place"

    rm -f "$CLI_COMMAND"
    printf '#!/bin/sh\necho mine\n' > "$CLI_COMMAND"
    chmod 755 "$CLI_COMMAND"
    install -m 0755 "$SCRIPT_ROOT/install/neodesk.sh" "$OLD_MANAGER_COMMAND"
    local out
    out=$(install_manager_command 2>&1)
    grep -qx 'echo mine' "$CLI_COMMAND" || fail "a neodesk of someone else was replaced"
    [ -x "$OLD_MANAGER_COMMAND" ] || fail "the old manager went although neodesk is not the command line"
    case "$out" in *"$CLI_COMMAND"*) ;; *) fail "no word about the neodesk that stays: $out" ;; esac
    rm -rf "$TEST_DIR"
)

# L446: the installer's backups go to /opt/neodesk-backups. The backups of
# an install from before (in /opt/rustdesk-backups) move there at the
# installer's next run, and nothing is left at the old place, also not the
# link an earlier build left there. A BACKUP_DIR given stays as it is.
test_backups_move_to_the_neodesk_folder() (
    load
    [ "$BACKUP_DIR" = /opt/neodesk-backups ] || fail "the backups go to $BACKUP_DIR"
    [ "${OLD_BACKUP_DIR:-}" = /opt/rustdesk-backups ] || fail "the old backup folder is ${OLD_BACKUP_DIR:-unknown}"
    BACKUP_DIR="$TEST_DIR/neodesk-backups"
    OLD_BACKUP_DIR="$TEST_DIR/rustdesk-backups"
    mkdir -p "$OLD_BACKUP_DIR/pre-go-20260101-000000/units"
    printf 'old\n' > "$OLD_BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz"
    chmod 700 "$OLD_BACKUP_DIR"
    move_backup_folder >/dev/null
    [ "$(cat "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz" 2>/dev/null)" = old ] || fail "the old backup did not move"
    [ -d "$BACKUP_DIR/pre-go-20260101-000000/units" ] || fail "the upgrade's backup did not move"
    [ ! -e "$OLD_BACKUP_DIR" ] && [ ! -L "$OLD_BACKUP_DIR" ] || fail "something is left at the old place: $(ls -ld "$OLD_BACKUP_DIR" 2>&1)"
    [ "$(stat -c %a "$BACKUP_DIR")" = 700 ] || fail "the new folder has mode $(stat -c %a "$BACKUP_DIR"), the old one had 700"
    move_backup_folder >/dev/null || fail "a second run failed"
    [ ! -e "$OLD_BACKUP_DIR" ] && [ ! -L "$OLD_BACKUP_DIR" ] || fail "a second run left something at the old place"

    # The link an earlier build left at the old place goes; another link stays
    ln -s "$BACKUP_DIR" "$OLD_BACKUP_DIR"
    move_backup_folder >/dev/null || fail "a run with the earlier build's link failed"
    [ ! -L "$OLD_BACKUP_DIR" ] || fail "the earlier build's link at the old place stayed"
    [ -f "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz" ] || fail "the backups went with the link"
    ln -s "$TEST_DIR/elsewhere" "$OLD_BACKUP_DIR"
    move_backup_folder >/dev/null || fail "a run with a link of someone else failed"
    [ "$(readlink "$OLD_BACKUP_DIR")" = "$TEST_DIR/elsewhere" ] || fail "a link that leads elsewhere was removed"
    rm -f "$OLD_BACKUP_DIR"

    # Both folders there: the old one's backups join the new ones, a name
    # in both stays in the old folder
    mkdir -p "$OLD_BACKUP_DIR"
    printf 'second\n' > "$OLD_BACKUP_DIR/neodesk_backup_20260202_000000.tar.gz"
    printf 'clash\n' > "$OLD_BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz"
    move_backup_folder >/dev/null 2>&1
    [ -f "$BACKUP_DIR/neodesk_backup_20260202_000000.tar.gz" ] || fail "a backup of the old folder did not join the new one"
    [ ! -L "$OLD_BACKUP_DIR" ] || fail "the old folder became a link"
    [ "$(cat "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz")" = old ] || fail "a backup of the new folder was written over"
    [ "$(cat "$OLD_BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz" 2>/dev/null)" = clash ] || fail "a backup whose name is taken is gone"

    # A BACKUP_DIR given to the installer is used as it is
    local given="$TEST_DIR/given"
    rm -rf "$OLD_BACKUP_DIR" && mkdir -p "$OLD_BACKUP_DIR"
    BACKUP_DIR_GIVEN="$given" BACKUP_DIR="$given" move_backup_folder >/dev/null
    [ -d "$OLD_BACKUP_DIR" ] && [ ! -L "$OLD_BACKUP_DIR" ] && [ ! -e "$given" ] || fail "a given BACKUP_DIR moved the old folder"
    rm -rf "$TEST_DIR"
)

# The installers write no settings into the service of the old Node.js
# console (neodesk-console.service, NeoDeskConsole on Windows): no install
# makes it, and an install that still has it is not upgraded. Its unit is
# only read to recognise such an install and removed at the uninstall.
test_no_settings_go_to_the_old_console_service() {
    local hits
    hits=$(grep -nE '_(upsert|remove)_systemd_env "\$svc_file"|grep .*NEODESK_API_URL=.*neodesk-console\.service|local svc_file="/etc/systemd/system/neodesk-console\.service"' \
        "$SCRIPT_ROOT/install/neodesk.sh" || true)
    [ -z "$hits" ] || fail "neodesk.sh still writes or reads settings of neodesk-console.service:
$hits"
    hits=$(grep -nE '\$svcName = \$script:CONSOLE_SERVICE|"NeoDeskConsole" \}' "$SCRIPT_ROOT/install/neodesk.ps1" || true)
    [ -z "$hits" ] || fail "neodesk.ps1 still writes settings into the NeoDeskConsole service:
$hits"
}

# L201: a run without a terminal or TERM (cloud-init, CI, ssh host cmd)
# gets past the header instead of stopping at clear under set -e.
test_runs_without_term() (
    load
    local out
    # A shell of its own: set -e is in force there as in a run of the script
    out=$(env -u TERM bash -c 'script=$1; set --; source "$script"; print_header; echo "after the header"' \
        test "$SCRIPT_ROOT/install/neodesk.sh" 2>&1 < /dev/null) || true
    case "$out" in *"after the header"*) ;; *) fail "the header stopped a run without TERM: $out" ;; esac
    rm -rf "$TEST_DIR"
)

# L207: a package source that fails in apt-get update (a third-party
# repository, a mirror in sync) does not stop the install: the packages are
# installed from the lists there are, and the run says so.
test_apt_source_failure_goes_on() (
    local out log
    log=$(mktemp)
    out=$(bash -c 'script=$1 log=$2; set --; source "$script"
        LOG_FILE=$log
        apt-get() { if [ "$1" = update ]; then echo "E: Failed to fetch https://packages.example.org/Packages.xz" >&2; return 100; fi; echo "apt-get $* ($DEBIAN_FRONTEND, needrestart $NEEDRESTART_MODE)"; }
        install_dependencies; echo "after the dependencies"' test "$SCRIPT_ROOT/install/neodesk.sh" "$log" 2>&1 < /dev/null) || true
    case "$out" in *"after the dependencies"*) ;; *) fail "a failing package source stopped the install: $out" ;; esac
    case "$out" in *"apt-get update failed for a package source"*) ;; *) fail "the failing package source is not said: $out" ;; esac
    # LINUX-NATIVE-9: apt's output goes to the log, without questions, without
    # upgrading what is installed and without restarting other services
    case "$out" in *"Failed to fetch"*|*"apt-get install"*) fail "apt's output reached the screen: $out" ;; esac
    grep -q 'apt-get install --no-upgrade -y -qq sqlite3 .* (noninteractive, needrestart l)' "$log" \
        || fail "apt-get did not install quietly: $(cat "$log")"
    rm -f "$log"
)

# LINUX-NATIVE-15: --set-config names the keys that changed and restarts
# the server once; a value that is set already restarts nothing, and a
# refusal shows the server's reason.
test_set_config_says_what_changed() (
    load
    print_step() { :; }
    print_success() { echo "$1"; }
    print_error() { echo "$1"; }
    systemctl() { echo "systemctl $*" >> "$TEST_DIR/calls"; }
    start_services_with_verification() { echo "restart" >> "$TEST_DIR/calls"; }
    server_cmd() {
        case "$*" in
            *LOG_LEVEL=info*) printf 'LOG_LEVEL=info\nTRUST_PROXY=Y\n' >> "$CONSOLE_PATH/.env"
                printf '{\n  "env_path": "/x/.env",\n  "backup_path": "/x/.env.bak",\n  "changed": [\n    "LOG_LEVEL",\n    "TRUST_PROXY"\n  ],\n  "values": {}\n}\n' ;;
            # The server lists every key it set, also one that had the value
            *LOG_LEVEL=same*) printf '{\n  "env_path": "/x/.env",\n  "changed": [\n    "LOG_LEVEL"\n  ],\n  "values": {}\n}\n' ;;
            *) echo "FOO is not a setting this command changes" >&2; return 1 ;;
        esac
    }
    local out
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    MANAGED_CONFIG_CHANGES=(LOG_LEVEL=info TRUST_PROXY=Y)
    out=$(apply_managed_config 2>&1) || fail "the change failed: $out"
    case "$out" in *"Changed in $CONSOLE_PATH/.env: LOG_LEVEL, TRUST_PROXY"*) ;; *) fail "the run does not name the changed keys: $out" ;; esac
    case "$out" in *env_path*|*backup_path*) fail "the server's report reached the screen: $out" ;; esac
    [ "$(grep -c '^restart$' "$TEST_DIR/calls")" = 1 ] || fail "not one restart: $(cat "$TEST_DIR/calls")"
    if grep -q 'systemctl restart' "$TEST_DIR/calls"; then fail "the server was restarted twice: $(cat "$TEST_DIR/calls")"; fi

    : > "$TEST_DIR/calls"
    MANAGED_CONFIG_CHANGES=(LOG_LEVEL=same)
    out=$(apply_managed_config 2>&1) || fail "a change to the same value failed: $out"
    case "$out" in *"Nothing changed"*) ;; *) fail "a change to the same value says: $out" ;; esac
    if grep -q '^restart$' "$TEST_DIR/calls"; then fail "a change to the same value restarted the server"; fi

    MANAGED_CONFIG_CHANGES=(FOO=bar)
    out=$(apply_managed_config 2>&1) && fail "a refused change reported success"
    case "$out" in *"FOO is not a setting"*) ;; *) fail "the refusal does not give the reason: $out" ;; esac
    rm -rf "$TEST_DIR"
)

# --reset-two-factor: --reset-password passes it to the server's
# reset-password when the binary has it, says that two-factor sign-in is
# off, and refuses with an update hint when the binary is older. Without it
# the reset says how to turn two-factor sign-in off too. --help names it,
# and alone it is a password reset too.
test_reset_password_can_reset_two_factor() (
    load
    print_header() { :; }
    print_error() { echo "$1"; }
    print_info() { echo "$1"; }
    auto_detect_paths() { CONSOLE_TYPE=go; }
    forget_first_admin_password() { :; }
    server_cmd() { cat >/dev/null; echo "$*" > "$TEST_DIR/args"; echo "Password updated for admin"; }
    AUTO_MODE=true
    ADMIN_PASSWORD=Reset-Pass-123
    printf '#!/bin/sh\n# reset-password [--reset-two-factor] [--verbose] [username]\n' > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    local out
    RESET_TWO_FACTOR=true
    out=$(do_reset_password 2>&1) || fail "the reset with --reset-two-factor failed: $out"
    [ "$(cat "$TEST_DIR/args")" = "reset-password --reset-two-factor admin" ] \
        || fail "the server's reset ran as: $(cat "$TEST_DIR/args")"
    case "$out" in *"Two-factor sign-in is off for admin"*) ;; *) fail "the reset does not say two-factor sign-in is off: $out" ;; esac

    RESET_TWO_FACTOR=false
    out=$(do_reset_password 2>&1) || fail "the reset failed: $out"
    [ "$(cat "$TEST_DIR/args")" = "reset-password admin" ] || fail "a plain reset ran as: $(cat "$TEST_DIR/args")"
    case "$out" in *"--reset-password --reset-two-factor"*) ;; *) fail "a plain reset does not name --reset-two-factor: $out" ;; esac

    # An older binary does not have it
    printf '#!/bin/sh\n# reset-password [username]\n' > "$RUSTDESK_PATH/neodesk-server"
    rm -f "$TEST_DIR/args"
    RESET_TWO_FACTOR=true
    out=$(do_reset_password 2>&1) && fail "an older binary was asked to reset two-factor sign-in: $out"
    [ ! -e "$TEST_DIR/args" ] || fail "the reset ran on an older binary: $(cat "$TEST_DIR/args")"
    case "$out" in *"--update"*) ;; *) fail "the refusal does not say to update: $out" ;; esac
    rm -rf "$TEST_DIR"

    out=$(bash "$SCRIPT_ROOT/install/neodesk.sh" --help 2>&1)
    case "$out" in *"--reset-two-factor"*) ;; *) fail "--help does not name --reset-two-factor" ;; esac
    out=$(bash -c 'script=$1; source "$script" --reset-two-factor; echo "$RESET_PASSWORD_MODE $RESET_TWO_FACTOR"' test "$SCRIPT_ROOT/install/neodesk.sh" 2>&1 < /dev/null)
    [ "$out" = "true true" ] || fail "--reset-two-factor alone: $out"
)

# LINUX-NATIVE-10: --protocol did nothing; it is no longer in --help and
# says so instead of being taken silently.
test_protocol_flag_says_it_does_nothing() (
    local out
    out=$(bash "$SCRIPT_ROOT/install/neodesk.sh" --protocol https --help 2>&1) || fail "--protocol stopped the run: $out"
    case "$out" in *"--protocol does nothing"*) ;; *) fail "--protocol is taken silently: $out" ;; esac
    case "$out" in *"--protocol MODE"*) fail "--help still offers --protocol: $out" ;; esac
)

# LINUX-NATIVE-18: the installer's screens use NeoDesk's names, and the
# password reset shows its own result, not the server's details.
test_installer_uses_neodesk_names() (
    local hits
    hits=$(grep -nE 'HBBS \(Signal\)|HBBR \(Relay\)|RustDesk path|Detected RustDesk installation|RustDesk directory|Local Flutter/Cargo|Option 5 in SSL menu|^ *echo -e "  RustDesk:' \
        "$SCRIPT_ROOT/install/neodesk.sh" || true)
    [ -z "$hits" ] || fail "neodesk.sh still shows old names:
$hits"
    load
    print_header() { :; }
    auto_detect_paths() { CONSOLE_TYPE=go; }
    forget_first_admin_password() { :; }
    server_cmd() { cat >/dev/null; printf 'Auth database (SQLite): /x\nHash type: pbkdf2-sha256, length: 118\nDone\n'; }
    AUTO_MODE=true
    ADMIN_PASSWORD=Reset-Pass-123
    local out
    out=$(do_reset_password 2>&1) || fail "the reset failed: $out"
    case "$out" in *Reset-Pass-123*) ;; *) fail "the reset does not show the new password: $out" ;; esac
    case "$out" in *"Hash type"*|*"Auth database"*) fail "the reset shows the server's details: $out" ;; esac
    rm -rf "$TEST_DIR"
)

# L73: the installers' backup is the server's own (a consistent database
# copy, PostgreSQL too, the env file, the console's data and certificates)
# plus the server's keys; a binary without the backup command gets a copy of
# the SQLite file, and so does one whose backup fails, which stops an update.
test_backup_uses_the_servers_backup() (
    load
    print_info() { echo "$1"; }
    print_warning() { echo "$1"; }
    print_success() { echo "$1"; }
    BACKUP_DIR="$TEST_DIR/backups"
    DB_PATH="$RUSTDESK_PATH/db_v2.sqlite3"
    printf 'sqlite file\n' > "$DB_PATH"
    printf 'private key\n' > "$RUSTDESK_PATH/id_ed25519"
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    cat > "$RUSTDESK_PATH/neodesk-server" <<FAKE
#!/bin/bash
# Stands in for the binary: upgrade-env --from FILE, backup [--out DIR],
# verify-release --manifest FILE (its commands)
# The question before old backups go has a file of its own
[ "\$1" != repair-database ] || { printf '%s|%s\n' "\$*" "\$NEODESK_ENV_FILE" > "$TEST_DIR/args-rows"; exit 0; }
printf '%s|%s\n' "\$*" "\$NEODESK_ENV_FILE" > "$TEST_DIR/args"
[ -f "$TEST_DIR/backup-fails" ] && { cat "$TEST_DIR/backup-fails" >&2; exit 1; }
printf 'archive\n' > "\$3/neodesk-full-backup.zip"
echo "\$3/neodesk-full-backup.zip"
FAKE
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    local out list
    out=$(do_backup_silent 2>&1) || fail "the backup failed: $out"
    case "$out" in *"Backup saved: $BACKUP_DIR/neodesk_backup_"*) ;; *) fail "the backup does not say where it is: $out" ;; esac
    [ "$(cut -d'|' -f2 "$TEST_DIR/args")" = "$CONSOLE_PATH/.env" ] || fail "the server's backup did not get the env file: $(cat "$TEST_DIR/args")"
    case "$(cut -d'|' -f1 "$TEST_DIR/args")" in "backup --out $RUSTDESK_PATH/.backup."*) ;; *) fail "the server's backup ran as: $(cat "$TEST_DIR/args")" ;; esac
    [ "$(cat "$TEST_DIR/args-rows")" = "repair-database --rows-before|$CONSOLE_PATH/.env" ] \
        || fail "the server was not asked which backup has to stay: $(cat "$TEST_DIR/args-rows" 2>&1)"
    [ -z "$(find "$RUSTDESK_PATH" -name '.backup.*')" ] || fail "the backup left its folder: $(ls -A "$RUSTDESK_PATH")"
    list=$(tar -tzf "$BACKUP_DIR"/neodesk_backup_*.tar.gz)
    case "$list" in *neodesk-full-backup.zip*) ;; *) fail "the backup has no archive of the server: $list" ;; esac
    case "$list" in *id_ed25519*) ;; *) fail "the backup has no server key: $list" ;; esac
    case "$list" in *db_v2.sqlite3*) fail "the backup copied the live SQLite file beside the server's backup: $list" ;; esac

    # Without room for it in the server's folder, what is missing is said
    rm -f "$BACKUP_DIR"/*.tar.gz "$TEST_DIR/args"
    out=$(df() { printf 'Filesystem 1M Used Available\n/dev/x 9 9 100\n'; }; stat() { case "$*" in *.sqlite3) echo 314572800 ;; *) return 1 ;; esac; }; do_backup_silent 2>&1) \
        && fail "a backup without room for the server's own counts as complete: $out"
    case "$out" in *"up to 600 MB in $RUSTDESK_PATH and 100 MB are free: 500 MB are missing"*"no complete copy of the database"*) ;; *) fail "the missing room is not said: $out" ;; esac
    [ ! -e "$TEST_DIR/args" ] || fail "the server's backup ran without room for it"

    rm -f "$BACKUP_DIR"/*.tar.gz
    echo "neodesk-server backup: the backup is incomplete, it lacks users (read table users: ERROR: permission denied (SQLSTATE 42501)), audit_log (damaged). It is kept as /tmp/x-incomplete.tar.gz" > "$TEST_DIR/backup-fails"
    LOG_FILE="$TEST_DIR/log"
    out=$(do_backup_silent 2>&1) && fail "a backup without two tables counts as complete: $out"
    case "$out" in *"The backup is incomplete, it lacks: users, audit_log. Saved as $BACKUP_DIR/neodesk_backup_"*-incomplete.tar.gz*) ;; *) fail "the backup does not say what it lacks: $out" ;; esac
    case "$out" in *"Backup saved"*) fail "an incomplete backup is reported as saved: $out" ;; esac
    rm -f "$BACKUP_DIR"/*.tar.gz
    out=$(NEODESK_INCOMPLETE_BACKUP=accepted do_backup_silent 2>&1) || fail "an accepted incomplete backup stops the update: $out"
    case "$out" in *"it lacks: users, audit_log."*) ;; *) fail "an accepted backup does not say what it lacks: $out" ;; esac
    rm -f "$BACKUP_DIR"/*.tar.gz
    echo "open PostgreSQL: refused" > "$TEST_DIR/backup-fails"
    out=$(do_backup_silent 2>&1) && fail "a backup without the server's backup counts as complete: $out"
    case "$out" in *"neodesk-server backup failed: open PostgreSQL: refused"*"it lacks: a complete copy of the database. Saved as "*) ;; *) fail "the failed server backup is not said: $out" ;; esac
    # Listed to a file first: grep -q stops at its first match, and with
    # pipefail tar's broken pipe would fail the check
    tar -tzf "$BACKUP_DIR"/neodesk_backup_*-incomplete.tar.gz > "$TEST_DIR/backup.list" || fail "the backup isn't there as an incomplete one: $(ls "$BACKUP_DIR")"
    grep -q 'db_v2.sqlite3$' "$TEST_DIR/backup.list" || fail "without the server's backup the database file is not in the backup"

    cp "$RUSTDESK_PATH/neodesk-server" "$TEST_DIR/before"
    SERVER_BINARY_FILE="$TEST_DIR/new"
    obtain_server_binary() { STAGED_SERVER_DIR="$TEST_DIR/staged"; STAGED_SERVER_BINARY="$STAGED_SERVER_DIR/new"; }
    systemctl() { fail "the update went on without a backup: systemctl $*"; }
    out=$(update_go_install 2>&1) && fail "an update without a backup reported success: $out"
    case "$out" in *"Nothing was updated: the backup before the update failed"*) ;; *) fail "the update does not say why it stopped: $out" ;; esac
    case "$out" in *"without a backup: sudo neodesk-setup, Repair installation, Repair binaries"*) ;; *) fail "the update does not name the way around: $out" ;; esac
    cmp -s "$TEST_DIR/before" "$RUSTDESK_PATH/neodesk-server" || fail "an update without a backup replaced the server"

    # An update that stops for lack of room leaves no copy of the database
    rm -f "$BACKUP_DIR"/*.tar.gz
    out=$(df() { printf 'Filesystem 1M Used Available\n/dev/x 9 9 100\n'; }; stat() { case "$*" in *.sqlite3) echo 314572800 ;; *) return 1 ;; esac; }; update_go_install 2>&1) \
        && fail "an update without room for its backup reported success: $out"
    case "$out" in *"600 MB are missing"*) ;; *) fail "the update without room does not say why it stopped: $out" ;; esac
    [ -z "$(ls -A "$BACKUP_DIR")" ] || fail "an update without room left something in the backup folder: $(ls -A "$BACKUP_DIR")"
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-1: the installer's backups hold the server's private key and
# every secret of .env, so only root reads them: the folder is 0700, each
# backup 0600, also inside the archive, and backups an older installer left
# readable are closed at the next run. A BACKUP_DIR given keeps its mode.
test_backups_are_for_root_only() (
    load
    print_step() { :; }
    print_success() { :; }
    print_warning() { :; }
    BACKUP_DIR="$TEST_DIR/backups"
    DB_PATH="$RUSTDESK_PATH/db_v2.sqlite3"
    printf 'sqlite file\n' > "$DB_PATH"
    printf 'private key\n' > "$RUSTDESK_PATH/id_ed25519"
    printf 'api key\n' > "$RUSTDESK_PATH/.api_key"
    chmod 644 "$DB_PATH" "$RUSTDESK_PATH/id_ed25519" "$RUSTDESK_PATH/.api_key"
    mkdir -p "$BACKUP_DIR" "$BACKUP_DIR/pre-go-20260101-000000"
    printf 'older\n' > "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz"
    chmod 755 "$BACKUP_DIR" "$BACKUP_DIR/pre-go-20260101-000000"
    chmod 644 "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz"
    umask 022
    do_backup_silent >/dev/null 2>&1 || fail "the backup failed"
    [ "$(umask)" = 0022 ] || fail "the backup left the umask at $(umask)"
    [ "$(stat -c %a "$BACKUP_DIR")" = 700 ] || fail "the backup folder has mode $(stat -c %a "$BACKUP_DIR")"
    local f
    for f in "$BACKUP_DIR"/neodesk_backup_*.tar.gz; do
        [ "$(stat -c %a "$f")" = 600 ] || fail "$(basename "$f") has mode $(stat -c %a "$f")"
    done
    [ "$(stat -c %a "$BACKUP_DIR/pre-go-20260101-000000")" = 700 ] || fail "the upgrade's backup folder has mode $(stat -c %a "$BACKUP_DIR/pre-go-20260101-000000")"
    f=$(ls "$BACKUP_DIR"/neodesk_backup_2*.tar.gz | tail -n 1)
    tar -tvzf "$f" > "$TEST_DIR/list" || fail "the backup can't be listed"
    grep -q 'id_ed25519$' "$TEST_DIR/list" || fail "the backup has no key: $(cat "$TEST_DIR/list")"
    if awk '{ print $1 }' "$TEST_DIR/list" | grep -v -- '------$'; then
        fail "an entry in the backup is readable by others: $(cat "$TEST_DIR/list")"
    fi
    [ ! -e "$BACKUP_DIR/$(basename "$f" .tar.gz)" ] || fail "the backup's folder stayed beside its archive"

    # A BACKUP_DIR given to the installer keeps its mode; its backups don't
    local given="$TEST_DIR/given"
    mkdir -p "$given" && chmod 755 "$given"
    printf 'older\n' > "$given/neodesk_backup_20260101_000000.tar.gz" && chmod 644 "$given/neodesk_backup_20260101_000000.tar.gz"
    BACKUP_DIR_GIVEN="$given" BACKUP_DIR="$given" secure_backup_folder
    [ "$(stat -c %a "$given")" = 755 ] || fail "a given BACKUP_DIR got mode $(stat -c %a "$given")"
    [ "$(stat -c %a "$given/neodesk_backup_20260101_000000.tar.gz")" = 600 ] || fail "a backup in a given BACKUP_DIR stayed readable"
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-16: the newest BACKUP_KEEP (5) of the installer's backups
# stay, older ones go; BACKUP_KEEP=0 keeps every one, and other files in the
# folder stay. Incomplete ones don't count, and only the newest of them stays.
test_old_backups_are_pruned() (
    load
    print_step() { :; }
    print_success() { :; }
    print_warning() { :; }
    BACKUP_DIR="$TEST_DIR/backups"
    DB_PATH="$RUSTDESK_PATH/db_v2.sqlite3"
    mkdir -p "$BACKUP_DIR"
    local day
    for day in 01 02 03 04 05 06; do
        printf 'old\n' > "$BACKUP_DIR/neodesk_backup_202601${day}_000000.tar.gz"
    done
    for day in 07 08; do
        printf 'short\n' > "$BACKUP_DIR/neodesk_backup_202601${day}_000000-incomplete.tar.gz"
    done
    printf 'mine\n' > "$BACKUP_DIR/notes.txt"
    do_backup_silent >/dev/null 2>&1 || fail "the backup failed"
    [ "$(ls "$BACKUP_DIR" | grep -- -incomplete)" = neodesk_backup_20260108_000000-incomplete.tar.gz ] \
        || fail "not only the newest incomplete backup stays: $(ls "$BACKUP_DIR")"
    rm "$BACKUP_DIR"/*-incomplete.tar.gz
    [ "$(ls "$BACKUP_DIR"/neodesk_backup_*.tar.gz | wc -l)" = 5 ] || fail "not five backups stay: $(ls "$BACKUP_DIR")"
    [ ! -e "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz" ] && [ ! -e "$BACKUP_DIR/neodesk_backup_20260102_000000.tar.gz" ] \
        || fail "the oldest backups stayed: $(ls "$BACKUP_DIR")"
    [ -e "$BACKUP_DIR/neodesk_backup_20260106_000000.tar.gz" ] || fail "a newer backup was removed: $(ls "$BACKUP_DIR")"
    [ -e "$BACKUP_DIR/notes.txt" ] || fail "a file that is no backup was removed"
    sleep 1
    BACKUP_KEEP=0 do_backup_silent >/dev/null 2>&1 || fail "the backup with BACKUP_KEEP=0 failed"
    sleep 1
    BACKUP_KEEP=0 do_backup_silent >/dev/null 2>&1 || fail "the backup with BACKUP_KEEP=0 failed"
    [ "$(ls "$BACKUP_DIR"/neodesk_backup_*.tar.gz | wc -l)" = 7 ] || fail "BACKUP_KEEP=0 removed backups: $(ls "$BACKUP_DIR")"

    printf 'short\n' > "$BACKUP_DIR/neodesk_backup_20260108_000000-incomplete.tar.gz"
    printf '#!/bin/bash\n# backup [--out DIR]\nexit 1\n' > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    LOG_FILE="$TEST_DIR/log"
    sleep 1
    BACKUP_KEEP=7 do_backup_silent >/dev/null 2>&1 && fail "an incomplete backup counts as complete"
    [ "$(ls "$BACKUP_DIR"/neodesk_backup_*.tar.gz | wc -l)" = 8 ] && [ ! -e "$BACKUP_DIR/neodesk_backup_20260108_000000-incomplete.tar.gz" ] \
        || fail "not the seven complete backups and the new incomplete one stay: $(ls "$BACKUP_DIR")"

    # The last one from before a repair emptied a table stays, and all of them
    # while a table is damaged
    rm -f "$BACKUP_DIR"/neodesk_backup_*
    for day in 01 02 03 04 05; do
        printf 'old\n' > "$BACKUP_DIR/neodesk_backup_202601${day}_000000.tar.gz"
        touch -d "2026-01-${day}T00:00:00Z" "$BACKUP_DIR/neodesk_backup_202601${day}_000000.tar.gz"
    done
    server_cmd() { [ "$*" = "repair-database --rows-before" ] && echo "$answer"; }
    local answer=0
    BACKUP_KEEP=1 prune_backups > /dev/null
    [ "$(ls "$BACKUP_DIR"/neodesk_backup_* | wc -l)" = 5 ] || fail "a backup went while a table is damaged: $(ls "$BACKUP_DIR")"
    answer=$(date -d 2026-01-02T12:00:00Z +%s)
    BACKUP_KEEP=1 prune_backups > /dev/null
    [ "$(cd "$BACKUP_DIR" && echo neodesk_backup_*)" = "neodesk_backup_20260102_000000.tar.gz neodesk_backup_20260105_000000.tar.gz" ] \
        || fail "not the newest and the last one before the repair stay: $(ls "$BACKUP_DIR")"
    rm -rf "$TEST_DIR"
)

# workflow_step NAME|ID: the run script of a step of release-go.yml, as
# bash runs it (the block below its run: |, without the YAML indent)
workflow_step() {
    awk -v want="$1" '
        /^      - (id|name): / { inside = (index($0, want) > 0); next }
        inside && /^        run: \|/ { body = 1; next }
        body && /^          / { print substr($0, 11); next }
        body && !/^[[:space:]]*$/ { exit }
        body { print "" }
    ' "$SCRIPT_ROOT/.github/workflows/release-go.yml"
}

# release-go.yml, which signs, runs on main and on v* tags that sit on a
# commit of main, and stops anywhere else.
test_releases_come_from_main() (
    local dir check
    dir=$(mktemp -d)
    check=$(workflow_step 'name: Check where this run comes from')
    [ -n "$check" ] || fail "release-go.yml does not check where a run comes from"
    export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@localhost GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@localhost
    git init -q -b main "$dir/origin"
    git -C "$dir/origin" commit -q --allow-empty -m one
    git -C "$dir/origin" commit -q --allow-empty -m two
    git clone -q "$dir/origin" "$dir/run"
    git -C "$dir/run" checkout -q --detach main~1
    git -C "$dir/run" commit -q --allow-empty -m side
    # from REF COMMIT: a run on REF at COMMIT goes on
    from() { (cd "$dir/run" && GITHUB_REF="$1" GITHUB_SHA=$(git rev-parse "$2") bash -c "$check" > /dev/null 2>&1); }
    from refs/heads/main origin/main || fail "a run on main stops"
    from refs/tags/v9.9.9 origin/main~1 || fail "a tag on a commit of main stops"
    if from refs/tags/v9.9.9 HEAD; then fail "a tag beside main goes on"; fi
    if from refs/heads/feature origin/main; then fail "a run on another branch goes on"; fi
    rm -rf "$dir"
)

# L210 (A183): release-go.yml publishes a v* tag with a suffix
# (v3.6.0-rc.1) as a GitHub pre-release, never the latest release; a
# version without one is the latest release.
test_release_workflow_publishes_candidates_as_prereleases() (
    local dir version plan publish
    dir=$(mktemp -d)
    plan=$(workflow_step 'id: plan' | sed 's/\${{ inputs.channel }}//')
    publish=$(workflow_step 'name: Publish')
    [ -n "$plan" ] && [ -n "$publish" ] || fail "release-go.yml has no plan or Publish step"
    for version in 3.6.0-rc.1 3.6.0; do
        mkdir -p "$dir/$version/neodesk-server/internal/productversion" "$dir/$version/dist"
        printf '%s\n' "$version" > "$dir/$version/neodesk-server/internal/productversion/VERSION"
        touch "$dir/$version/dist/neodesk-server-linux-amd64" "$dir/$version/dist/manifest.json" "$dir/$version/dist/SHA256SUMS"
        (
            cd "$dir/$version"
            SERVER_DIR=neodesk-server GITHUB_REF_TYPE=tag GITHUB_REF_NAME="v$version" GITHUB_OUTPUT="$dir/$version/out" \
                bash -c "$plan" >/dev/null
            # The outputs reach the Publish step as its env does
            export GH_LOG="$dir/$version/gh"
            gh() { printf '%s\n' "$*" >> "$GH_LOG"; [ "$1 $2" != "release view" ]; }
            export -f gh
            TAG=$(sed -n 's/^tag=//p' out) VERSION=$(sed -n 's/^version=//p' out) PRERELEASE=$(sed -n 's/^prerelease=//p' out) \
                GITHUB_SHA=0123456789abcdef0123456789abcdef01234567 bash -c "$publish"
        ) || fail "the release steps failed for $version"
    done
    grep -q -- '^release create v3.6.0-rc.1 .*--prerelease' "$dir/3.6.0-rc.1/gh" || fail "v3.6.0-rc.1 is not made a pre-release: $(cat "$dir/3.6.0-rc.1/gh")"
    if grep -q -- '--latest' "$dir/3.6.0-rc.1/gh"; then fail "v3.6.0-rc.1 is marked the latest release: $(cat "$dir/3.6.0-rc.1/gh")"; fi
    grep -q -- '^release edit v3.6.0 --draft=false --latest$' "$dir/3.6.0/gh" || fail "v3.6.0 is not the latest release: $(cat "$dir/3.6.0/gh")"
    if grep -q -- '--prerelease' "$dir/3.6.0/gh"; then fail "v3.6.0 is made a pre-release: $(cat "$dir/3.6.0/gh")"; fi
    rm -rf "$dir"
)

# A tag with release-notes/<tag>.md is published with that file, then every
# commit since the release before, folded, and the compare link; a tag
# without one gets GitHub's generated notes.
test_release_workflow_takes_the_notes_file() (
    local dir publish tag
    dir=$(mktemp -d)
    publish=$(workflow_step 'name: Publish')
    [ -n "$publish" ] || fail "release-go.yml has no Publish step"
    mkdir -p "$dir/repo/release-notes" "$dir/repo/dist" "$dir/tmp"
    cp "$SCRIPT_ROOT/release-notes/body.sh" "$dir/repo/release-notes/"
    (
        cd "$dir/repo"
        export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@localhost GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@localhost
        git init -q .
        git commit -q --allow-empty -m 'chore: release 3.6.0-rc.1' && git tag v3.6.0-rc.1
        git commit -q --allow-empty -m 'chore: bump version to 3.6.0-dev.2 [version-bump]'
        git commit -q --allow-empty -m 'fix: keep the console signed in' && git tag v3.6.0-rc.2
        printf 'What this release is.\n' > release-notes/v3.6.0-rc.2.md
        touch dist/neodesk-server-linux-amd64 dist/manifest.json dist/SHA256SUMS dist/neodesk-3.6.0-rc.2-source.tar.gz
        export GH_LOG="$dir/gh"
        gh() {
            printf '%s\n' "$*" >> "$GH_LOG"
            local a
            for a in "$@"; do case "$a" in *.md) cp "$a" "$GH_LOG.notes" ;; esac; done
            [ "$1 $2" != "release view" ]
        }
        export -f gh
        for tag in v3.6.0-rc.2 v3.6.0-rc.1; do
            TAG=$tag VERSION=${tag#v} PRERELEASE=true RUNNER_TEMP="$dir/tmp" GITHUB_REPOSITORY=neo-stk/neodesk \
                GITHUB_SHA=0123456789abcdef0123456789abcdef01234567 bash -c "$publish" || exit 1
        done
    ) || fail "the release steps failed"
    grep -q -- "^release create v3.6.0-rc.2 .*--notes-file $dir/tmp/release-notes.md\$" "$dir/gh" \
        || fail "v3.6.0-rc.2 is not published with its notes file: $(cat "$dir/gh")"
    if grep -q -- '^release create v3.6.0-rc.2 .*--generate-notes' "$dir/gh"; then fail "v3.6.0-rc.2 also gets generated notes: $(cat "$dir/gh")"; fi
    [ "$(head -n 1 "$dir/gh.notes")" = 'What this release is.' ] || fail "the notes do not start with the file: $(cat "$dir/gh.notes")"
    grep -q '^- fix: keep the console signed in (' "$dir/gh.notes" || fail "the notes lack the commits since v3.6.0-rc.1: $(cat "$dir/gh.notes")"
    if grep -q 'chore: release 3.6.0-rc.1' "$dir/gh.notes"; then fail "the notes list a commit of the release before: $(cat "$dir/gh.notes")"; fi
    grep -q '^<summary>All changes since v3.6.0-rc.1</summary>$' "$dir/gh.notes" || fail "the commits are not folded: $(cat "$dir/gh.notes")"
    if grep -q 'version-bump' "$dir/gh.notes"; then fail "the notes list a commit that only bumps the version: $(cat "$dir/gh.notes")"; fi
    # A full release counts from the full release before it
    (
        cd "$dir/repo"
        export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@localhost GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@localhost
        git tag v3.5.9 v3.6.0-rc.1
        git commit -q --allow-empty -m 'chore: release 3.6.0' && git tag v3.6.0
        printf 'The full one.\n' > release-notes/v3.6.0.md
        bash release-notes/body.sh v3.6.0 > "$dir/full"
    ) || fail "the notes of a full release failed"
    grep -q '^<summary>All changes since v3.5.9</summary>$' "$dir/full" && grep -q '^- fix: keep the console signed in (' "$dir/full" \
        || fail "a full release counts from its own pre-release: $(cat "$dir/full")"
    # #765: every release's notes say how to check its downloads, the signature too
    grep -qF '`sha256sum -c --ignore-missing SHA256SUMS`' "$dir/gh.notes" && grep -qF 'https://neode.sk/docs/getting-started/linux#check-a-download' "$dir/gh.notes" \
        || fail "the notes do not say how to check the downloads: $(cat "$dir/gh.notes")"
    grep -q 'https://github.com/neo-stk/neodesk/compare/v3.6.0-rc.1...v3.6.0-rc.2' "$dir/gh.notes" || fail "the notes lack the compare link: $(cat "$dir/gh.notes")"
    # W113: the source archive with the shared UI kit is a release file, and
    # the notes tell packagers about it
    grep -q -- "^release create v3.6.0-rc.2 .*dist/neodesk-3.6.0-rc.2-source.tar.gz " "$dir/gh" \
        || fail "v3.6.0-rc.2 is published without its source archive: $(cat "$dir/gh")"
    grep -qF '`neodesk-3.6.0-rc.2-source.tar.gz` holds the source with the shared UI kit' "$dir/gh.notes" \
        || fail "the notes do not name the source archive: $(cat "$dir/gh.notes")"
    grep -q -- '^release create v3.6.0-rc.1 .*--generate-notes$' "$dir/gh" || fail "a tag without a notes file does not get generated notes: $(cat "$dir/gh")"
    rm -rf "$dir"
)

# L210 (A183): while the repository has no stable release, the stable
# channel installs the newest pre-release that is not the rolling dev one
# (a release candidate), also with --channel stable or the channel saved in
# .env, and stays on the stable channel; the run says which release it took.
test_no_stable_release_installs_the_newest_prerelease() (
    unset UPDATE_GITHUB_OWNER UPDATE_GITHUB_REPO RELEASE_BASE_URL
    load
    print_info() { echo "$1"; }
    print_warning() { echo "$1"; }
    print_error() { echo "$1"; }
    release_asset_name() { echo neodesk-server-linux-amd64; }
    SKIP_VERIFY=true
    # curl: no stable release; the list of releases, newest first: the dev
    # pre-release, a draft, two release candidates
    curl() {
        local a prev="" dest="" url="${!#}"
        for a in "$@"; do [ "$prev" = -o ] && dest="$a"; prev="$a"; done
        case "$url" in
            https://api.github.com/repos/neo-stk/neodesk/releases?per_page=50)
                printf '[\n  {\n    "url": "x",\n    "author": {"login": "bot"},\n    "tag_name": "dev",\n    "draft": false,\n    "prerelease": true,\n    "assets": [{"name": "manifest.json"}]\n  },\n'
                printf '  {"tag_name": "v3.7.0-rc.1", "draft": true, "prerelease": true, "assets": []},\n'
                printf '  {"tag_name": "v3.6.0-rc.2", "name": "NeoDesk 3.6.0-rc.2", "draft": false, "prerelease": true, "assets": []},\n'
                printf '  {"tag_name": "v3.6.0-rc.1", "draft": false, "prerelease": true, "assets": []}\n]\n' ;;
            */releases/download/v3.6.0-rc.2/SHA256SUMS)
                printf '%s  neodesk-server-linux-amd64\n' "$(printf 'candidate\n' | sha256sum | cut -d' ' -f1)" > "$dest"
                printf '200' ;;
            */releases/download/v3.6.0-rc.2/neodesk-server-linux-amd64) printf 'candidate\n' > "$dest"; printf '200' ;;
            *) printf '404' ;;
        esac
    }
    local given
    for given in "" main saved; do
        rm -f "$TEST_DIR/neodesk-server" "$CONSOLE_PATH/.env"
        unset UPDATE_GITHUB_BRANCH_GIVEN
        UPDATE_GITHUB_BRANCH=main
        case "$given" in
            main) UPDATE_GITHUB_BRANCH_GIVEN=main ;;
            saved) printf 'UPDATE_GITHUB_BRANCH=main\n' > "$CONSOLE_PATH/.env" ;;
        esac
        download_release_binary "$TEST_DIR" > "$TEST_DIR/out" 2>&1 || fail "no stable release and the candidate was not installed ($given): $(cat "$TEST_DIR/out")"
        [ "$(cat "$TEST_DIR/neodesk-server")" = candidate ] || fail "the newest pre-release is not staged ($given)"
        grep -q 'no stable release yet: installing the newest pre-release v3.6.0-rc.2' "$TEST_DIR/out" \
            || fail "the run does not say which release it took ($given): $(cat "$TEST_DIR/out")"
        [ "$UPDATE_GITHUB_BRANCH" = main ] || fail "the install left the stable channel for $UPDATE_GITHUB_BRANCH ($given)"
    done
    rm -rf "$TEST_DIR"
)

# A fresh install from the one-liner without --channel takes the stable
# channel, and while the repository has no stable release and no
# pre-release it installs the development build, says so and keeps that
# channel. A channel given (--channel stable) or saved in .env gets no
# fallback but the error.
test_no_stable_release_installs_dev() (
    unset UPDATE_GITHUB_OWNER UPDATE_GITHUB_REPO RELEASE_BASE_URL
    load
    print_info() { echo "$1"; }
    print_warning() { echo "$1"; }
    print_error() { echo "$1"; }
    release_asset_name() { echo neodesk-server-linux-amd64; }
    unset UPDATE_GITHUB_BRANCH_GIVEN
    UPDATE_GITHUB_BRANCH=main
    SKIP_VERIFY=true
    # curl: no stable release, a development build
    curl() {
        local a prev="" dest="" url="${!#}"
        for a in "$@"; do [ "$prev" = -o ] && dest="$a"; prev="$a"; done
        case "$url" in
            */releases/latest/download/*) printf '404' ;;
            */releases/download/dev/SHA256SUMS)
                printf '%s  neodesk-server-linux-amd64\n' "$(printf 'dev build\n' | sha256sum | cut -d' ' -f1)" > "$dest"
                printf '200' ;;
            */releases/download/dev/neodesk-server-linux-amd64) printf 'dev build\n' > "$dest"; printf '200' ;;
            *) printf '404' ;;
        esac
    }
    download_release_binary "$TEST_DIR" > "$TEST_DIR/out" 2>&1 || fail "no stable release and no fallback: $(cat "$TEST_DIR/out")"
    [ -f "$TEST_DIR/neodesk-server" ] || fail "the development build is not staged"
    grep -q 'no stable release or pre-release yet: installing the development build' "$TEST_DIR/out" || fail "the fallback is not said: $(cat "$TEST_DIR/out")"
    grep -q -- '--update --channel stable' "$TEST_DIR/out" || fail "the fallback does not say how to go back to stable: $(cat "$TEST_DIR/out")"
    [ "$UPDATE_GITHUB_BRANCH" = dev ] && [ "$UPDATE_GITHUB_BRANCH_GIVEN" = dev ] \
        || fail "the fallback does not keep the development channel ($UPDATE_GITHUB_BRANCH, given ${UPDATE_GITHUB_BRANCH_GIVEN:-none})"
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    save_given_update_channel
    grep -qx 'UPDATE_GITHUB_BRANCH=dev' "$CONSOLE_PATH/.env" || fail "the development channel does not reach .env"

    local out
    rm -f "$TEST_DIR/neodesk-server"
    UPDATE_GITHUB_BRANCH=main
    UPDATE_GITHUB_BRANCH_GIVEN=main
    out=$(download_release_binary "$TEST_DIR" 2>&1) && fail "--channel stable installed the development build: $out"
    case "$out" in *"no stable release yet"*"--channel dev"*) ;; *) fail "--channel stable without a release says: $out" ;; esac
    case "$out" in *"installing the development build"*) fail "--channel stable fell back: $out" ;; esac
    unset UPDATE_GITHUB_BRANCH_GIVEN
    printf 'UPDATE_GITHUB_BRANCH=main\n' > "$CONSOLE_PATH/.env"
    out=$(download_release_binary "$TEST_DIR" 2>&1) && fail "the channel saved in .env fell back: $out"
    rm -rf "$TEST_DIR"
)

# L143: a second run updates instead of installing again, the password
# shows only when the install made it, and after the first start .env and
# its copies keep no admin password.
test_rerun_updates_and_forgets_the_password() (
    load
    [ "$(auto_action)" = install ] || fail "a machine without NeoDesk gets $(auto_action)"
    write_server_unit "-mode all" ""
    printf '#!/bin/sh\n' > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    printf 'DEFAULT_ADMIN_PASSWORD=First-Pass-1\nINIT_ADMIN_PASS=First-Pass-1\nSESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    cp "$CONSOLE_PATH/.env" "$CONSOLE_PATH/.env.pre-go"
    [ "$(auto_action)" = update ] || fail "a second run on an install gets $(auto_action)"
    USE_POSTGRESQL=true
    [ "$(auto_action)" = install ] || fail "--postgresql on a SQLite install gets $(auto_action), not the move"
    USE_POSTGRESQL=false
    UNINSTALL_MODE=true
    [ "$(auto_action)" = uninstall ] || fail "--uninstall on an install gets $(auto_action)"
    UNINSTALL_MODE=false

    local out
    FRESH_CONSOLE_ENV=false
    ADMIN_PASSWORD=""
    out=$(create_admin_user 2>&1)
    case "$out" in *First-Pass-1*) fail "a run that kept .env showed the admin password again" ;; esac
    FRESH_CONSOLE_ENV=true
    out=$(create_admin_user 2>&1)
    case "$out" in *First-Pass-1*) ;; *) fail "a fresh install did not show the admin password" ;; esac

    forget_first_admin_password
    for f in "$CONSOLE_PATH/.env" "$CONSOLE_PATH/.env.pre-go"; do
        if grep -q 'First-Pass-1' "$f"; then fail "$(basename "$f") keeps the admin password after the first start"; fi
    done
    grep -qx 'DEFAULT_ADMIN_PASSWORD=' "$CONSOLE_PATH/.env" || fail "DEFAULT_ADMIN_PASSWORD is not left empty"
    grep -qx 'SESSION_SECRET=kept' "$CONSOLE_PATH/.env" || fail "forgetting the password lost a line of .env"
    rm -rf "$TEST_DIR"
)

# L69: the host clients get becomes PANEL_PUBLIC_HOST, so the HTTP port
# redirects to HTTPS there; a value the admin set stays.
test_panel_public_host() (
    load
    systemctl() { :; }
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    set_panel_public_host "203.0.113.7:21117"
    grep -qx 'PANEL_PUBLIC_HOST=203.0.113.7' "$CONSOLE_PATH/.env" || fail "PANEL_PUBLIC_HOST from host:port: $(grep PANEL_PUBLIC_HOST "$CONSOLE_PATH/.env")"
    set_panel_public_host "198.51.100.1"
    grep -qx 'PANEL_PUBLIC_HOST=203.0.113.7' "$CONSOLE_PATH/.env" || fail "a second address replaced PANEL_PUBLIC_HOST"
    printf 'PANEL_PUBLIC_HOST=\n' > "$CONSOLE_PATH/.env"
    write_server_unit "-mode all -relay-servers desk.example.org -api-port 21114" ""
    maybe_update_services >/dev/null
    grep -qx 'PANEL_PUBLIC_HOST=desk.example.org' "$CONSOLE_PATH/.env" || fail "an update set no PANEL_PUBLIC_HOST: $(cat "$CONSOLE_PATH/.env")"
    rm -rf "$TEST_DIR"
)

# L149: the end of an install names the console's address, the first
# sign-in, the client settings with the whole key, the log, the settings
# file and the commands for update and uninstall, and shows no password.
test_install_summary() (
    load
    printf '[Service]
Environment=NEODESK_SUPERVISOR=systemd
' > "$SERVER_UNIT"
    printf 'PANEL_PUBLIC_HOST=desk.example.org\nHTTPS_ENABLED=true\nHTTPS_PORT=5443\nCONSOLE_PORT=5000\nDEFAULT_ADMIN_PASSWORD=\n' > "$CONSOLE_PATH/.env"
    printf 'AAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHIIIIJJJJ=\n' > "$RUSTDESK_PATH/id_ed25519.pub"
    ADMIN_PASSWORD='Summary-Pass-1'
    local out
    # L76: clients get the client API port, plain HTTP while the
    # certificate is self-signed (RustDesk refuses it)
    printf 'API_PORT=21121\nRUSTDESK_API_TLS=false\n' >> "$CONSOLE_PATH/.env"
    out=$(print_install_summary 2>&1)
    case "$out" in *"API server:    "*"http://desk.example.org:21121"*) ;; *) fail "the summary gives clients another API address: $out" ;; esac
    for want in "https://desk.example.org:5443" "admin" "ID server" "desk.example.org" \
        "AAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHIIIIJJJJ=" "journalctl -u neodesk-server" "$CONSOLE_PATH/.env" \
        "neodesk-setup --update" "neodesk-setup --uninstall"; do
        case "$out" in *"$want"*) ;; *) fail "the summary does not name $want: $out" ;; esac
    done
    case "$out" in *Summary-Pass-1*) fail "the summary shows the password" ;; esac
    # LINUX-NATIVE-19: the relay with its port, as the console shows it
    case "$out" in *"Relay server:  desk.example.org:21117"*) ;; *) fail "the summary gives the relay without its port: $out" ;; esac
    # LINUX-NATIVE-8: the first sign-in says how to get a new password
    FRESH_CONSOLE_ENV=true
    out=$(print_install_summary 2>&1)
    case "$out" in *"First sign-in"*"neodesk-setup --reset-password"*) ;; *) fail "the first sign-in does not say how to get a new password: $out" ;; esac
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-8: the password box names the command that gives a new
# password, its right border stays in line, and the run does not talk about
# STORE_ADMIN_CREDENTIALS.
test_password_box() (
    load
    local LC_ALL=C.UTF-8
    FRESH_CONSOLE_ENV=true
    ADMIN_PASSWORD=0123456789abcdef0123456789abcdef
    local out widths
    out=$(create_admin_user 2>&1)
    case "$out" in *"$ADMIN_PASSWORD"*) ;; *) fail "the box does not show the password: $out" ;; esac
    case "$out" in *"Lost it? sudo neodesk-setup --reset-password"*) ;; *) fail "the box does not say how to get a new password: $out" ;; esac
    case "$out" in *STORE_ADMIN_CREDENTIALS*|*"not persisted"*) fail "the run talks about storing the credentials: $out" ;; esac
    widths=$(printf '%s\n' "$out" | grep '[║╔╚╠]' | while IFS= read -r line; do printf '%s\n' "${#line}"; done | sort -u)
    [ "$(printf '%s\n' "$widths" | wc -l)" = 1 ] || fail "the box's lines differ in width: $widths
$out"
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-3, -12: an interactive install asks every question before
# it installs anything, the self-signed certificate is made after the relay
# address is known, and the password and the summary come last.
test_interactive_install_asks_first() (
    load
    AUTO_MODE=false
    MINIMAL_MODE=false
    RELAY_SERVERS=""
    RELAY_MODE=auto
    FRESH_CONSOLE_ENV=true
    ADMIN_PASSWORD=Interactive-Pass-1
    print_header() { :; }
    print_step() { :; }
    print_success() { echo "$1"; }
    detect_installation() { INSTALL_STATUS=none; }
    is_node_era_install() { false; }
    menu_choose() { MENU_CHOICE=1; }
    get_local_ip() { echo 192.168.1.5; }
    graceful_stop_services() { :; }
    install_dependencies() { echo "INSTALLING"; }
    detect_architecture() { :; }
    install_binaries() { :; }
    setup_console_home() { :; }
    generate_ssl_certificates() { echo "CERTIFICATE for ${RELAY_SERVERS:-none}"; }
    setup_services() { :; }
    configure_firewall_rules() { :; }
    start_services_with_verification() { :; }
    forget_first_admin_password() { :; }
    do_configure_reverse_proxy() { echo "PROXY STEP"; }
    install_manager_command() { :; }
    print_install_summary() { echo "SUMMARY"; }
    local out
    # Relay: a custom address; P2P first; a reverse proxy: yes
    out=$(printf '3\nrd.example.net\n1\ny\n' | do_install 2>&1) || fail "the install failed: $out"
    printf '%s\n' "$out" > "$TEST_DIR/out"
    local relay_q conn_q tls_q install cert proxy box summary
    relay_q=$(grep -n 'Select relay mode' "$TEST_DIR/out" | head -1 | cut -d: -f1)
    conn_q=$(grep -n 'Select connection mode' "$TEST_DIR/out" | head -1 | cut -d: -f1)
    tls_q=$(grep -n 'reverse proxy' "$TEST_DIR/out" | head -1 | cut -d: -f1)
    install=$(grep -n '^INSTALLING$' "$TEST_DIR/out" | cut -d: -f1)
    cert=$(grep -n '^CERTIFICATE for rd.example.net$' "$TEST_DIR/out" | cut -d: -f1)
    proxy=$(grep -n '^PROXY STEP$' "$TEST_DIR/out" | cut -d: -f1)
    box=$(grep -n 'Interactive-Pass-1' "$TEST_DIR/out" | cut -d: -f1)
    summary=$(grep -n '^SUMMARY$' "$TEST_DIR/out" | cut -d: -f1)
    [ -n "$relay_q" ] && [ -n "$conn_q" ] && [ -n "$tls_q" ] && [ -n "$install" ] && [ -n "$cert" ] \
        && [ -n "$proxy" ] && [ -n "$box" ] && [ -n "$summary" ] || fail "a step is missing: $out"
    [ "$relay_q" -lt "$install" ] && [ "$conn_q" -lt "$install" ] && [ "$tls_q" -lt "$install" ] \
        || fail "a question came after the install started: $out"
    [ "$proxy" -lt "$box" ] && [ "$box" -lt "$summary" ] || fail "the proxy step came after the password or the summary: $out"
    [ "$(grep -v '^[[:space:]]*$' "$TEST_DIR/out" | tail -n 1)" = SUMMARY ] || fail "the summary is not the last thing: $out"
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-3: a relay address given by name goes into the self-signed
# certificate and becomes its common name.
test_certificate_names_the_relay_address() (
    load
    command -v openssl >/dev/null || return 0
    print_success() { :; }
    get_public_ip() { echo 203.0.113.7; }
    deploy_ssl_material_to_rustdesk_dir() { :; }
    RELAY_SERVERS=rd.example.net:21117
    unset SSL_DOMAIN
    generate_ssl_certificates >/dev/null 2>&1 || fail "the certificate was not made"
    local text subject
    text=$(openssl x509 -in "$RUSTDESK_PATH/ssl/neodesk.crt" -noout -text)
    case "$text" in *"DNS:rd.example.net"*) ;; *) fail "the certificate is not for the relay address: $text" ;; esac
    case "$text" in *"IP Address:203.0.113.7"*) ;; *) fail "the certificate lost the public IP: $text" ;; esac
    subject=$(openssl x509 -in "$RUSTDESK_PATH/ssl/neodesk.crt" -noout -subject)
    case "$subject" in *"CN = rd.example.net"*|*"CN=rd.example.net"*) ;; *) fail "the common name: $subject" ;; esac
    [ "$(san_entry 2001:db8::1)" = "IP:2001:db8::1" ] && [ "$(san_entry 198.51.100.4)" = "IP:198.51.100.4" ] \
        || fail "san_entry of an address"
    [ "$(address_host '[2001:db8::1]:21117')" = 2001:db8::1 ] && [ "$(address_host 'a.example:1,b.example')" = a.example ] \
        || fail "address_host"
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-13: a fixed relay address is reported as mode fixed.
test_fixed_relay_mode_is_said() (
    load
    systemctl() { :; }
    print_success() { :; }
    print_info() { echo "$1"; }
    remove_retired_units() { :; }
    AUTO_MODE=true
    RELAY_SERVERS=rd.example.net
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    local out
    out=$(setup_services 2>&1)
    case "$out" in *"Relay server IP: rd.example.net (mode: fixed)"*) ;; *) fail "the relay mode line: $out" ;; esac
    rm -rf "$TEST_DIR"
)

# #737: an install over an install, or on the .env an uninstall kept,
# keeps the relay address the install had (the unit's, else RELAY_SERVERS
# in .env, else the PANEL_PUBLIC_HOST an older install set from it) instead
# of the detected public IP; a mode or address given in the run wins.
test_reinstall_keeps_the_relay_address() (
    load
    systemctl() { :; }
    print_success() { :; }
    print_info() { echo "$1"; }
    remove_retired_units() { :; }
    get_public_ip() { echo 203.0.113.7; }
    get_local_ip() { echo 192.168.1.5; }
    AUTO_MODE=true
    relay_of_unit() { unit_exec_flag_value "$SERVER_UNIT" -relay-servers; }
    local out
    # The .env an uninstall of an older install kept: PANEL_PUBLIC_HOST only
    printf 'SESSION_SECRET=kept\nPANEL_PUBLIC_HOST=192.168.1.5\n' > "$CONSOLE_PATH/.env"
    out=$(RELAY_SERVERS="" RELAY_MODE=auto RELAY_MODE_SET="" FRESH_CONSOLE_ENV=false; setup_services 2>&1)
    [ "$(relay_of_unit)" = 192.168.1.5 ] || fail "the reinstall on kept data took $(relay_of_unit): $out"
    case "$out" in *"Relay server IP: 192.168.1.5 (mode: kept)"*) ;; *) fail "the relay mode line: $out" ;; esac
    [ "$(env_file_value "$CONSOLE_PATH/.env" RELAY_SERVERS)" = 192.168.1.5 ] || fail ".env does not keep the relay address: $(cat "$CONSOLE_PATH/.env")"
    # Over an install: the unit's address, before RELAY_SERVERS in .env
    printf 'ExecStart=%s -mode all -relay-servers 10.0.0.9:21117 -api-port 21114\n' "$RUSTDESK_PATH/neodesk-server" > "$SERVER_UNIT"
    out=$(RELAY_SERVERS="" RELAY_MODE=auto RELAY_MODE_SET="" FRESH_CONSOLE_ENV=false; setup_services 2>&1)
    [ "$(relay_of_unit)" = 10.0.0.9:21117 ] || fail "the install over an install took $(relay_of_unit): $out"
    # Without a unit: RELAY_SERVERS of .env
    rm -f "$SERVER_UNIT"
    out=$(RELAY_SERVERS="" RELAY_MODE=auto RELAY_MODE_SET="" FRESH_CONSOLE_ENV=false; setup_services 2>&1)
    [ "$(relay_of_unit)" = 10.0.0.9:21117 ] || fail "the reinstall did not take RELAY_SERVERS of .env: $(relay_of_unit)"
    # A mode given in the run wins
    rm -f "$SERVER_UNIT"
    out=$(RELAY_SERVERS="" RELAY_MODE=public RELAY_MODE_SET=true FRESH_CONSOLE_ENV=false; setup_services 2>&1)
    [ "$(relay_of_unit)" = 203.0.113.7 ] || fail "--relay-mode public on kept data took $(relay_of_unit)"
    # A fresh install detects it
    rm -f "$SERVER_UNIT"
    printf 'SESSION_SECRET=new\n' > "$CONSOLE_PATH/.env"
    out=$(RELAY_SERVERS="" RELAY_MODE=auto RELAY_MODE_SET="" FRESH_CONSOLE_ENV=true; setup_services 2>&1)
    [ "$(relay_of_unit)" = 203.0.113.7 ] || fail "a fresh install took $(relay_of_unit): $out"
    rm -rf "$TEST_DIR"
)

# #742: a binary given with --binary is checked like a download when its
# version names a release: its SHA-256 must be in the release's SHA256SUMS
# and the list's signature must verify. A version without a release, or no
# answer from GitHub, installs it unchecked with a line that says so and
# how to check it; --skip-verify checks nothing.
test_binary_file_is_checked() (
    load
    print_success() { echo "$1"; }
    print_warning() { echo "$1"; }
    print_error() { echo "$1"; }
    print_info() { echo "$1"; }
    local rel="$TEST_DIR/releases" bin="$TEST_DIR/given/neodesk-server" out
    mkdir -p "$rel/v4.0.0-rc.1" "$TEST_DIR/given"
    # A binary that runs, has the subcommands and says its version
    printf '#!/bin/sh\n# upgrade-env --from FILE\necho "neodesk-server ${FAKE_VERSION:-4.0.0-rc.1} (built 2026-12-03T03:53:07Z, commit x)"\n' > "$bin"
    chmod +x "$bin"
    printf '%s  neodesk-server-linux-amd64\n' "$(sha256sum "$bin" | awk '{ print $1 }')" > "$rel/v4.0.0-rc.1/SHA256SUMS"
    printf 'sig\n' > "$rel/v4.0.0-rc.1/SHA256SUMS.sig"
    # GitHub: the files under $rel, 404 for others; OFFLINE: no answer
    curl() {
        local dest="" url="" arg
        while [ $# -gt 0 ]; do
            case "$1" in -o) dest="$2"; shift ;; -w|--connect-timeout|--max-time|--retry) shift ;; -*) ;; *) url="$1" ;; esac
            shift
        done
        echo "$url" >> "$TEST_DIR/curl.log"
        [ -z "${OFFLINE:-}" ] || { printf '000'; return 6; }
        local path="${url#https://github.com/neo-stk/neodesk/releases/download/}"
        if [ -f "$rel/$path" ]; then cp "$rel/$path" "$dest"; printf '200'; else printf '404'; fi
    }
    verify_release_list() { echo "SIGNATURE $2 $(basename "$(ls "$1"/SHA256SUMS.sig)")" >> "$TEST_DIR/verify.log"; return "${SIGNATURE_RC:-0}"; }
    UPDATE_GITHUB_OWNER=neo-stk
    UPDATE_GITHUB_REPO=neodesk
    SERVER_BINARY_FILE="$bin"
    SKIP_VERIFY=false

    out=$(obtain_server_binary 2>&1) || fail "a binary of the release was refused: $out"
    grep -q 'releases/download/v4.0.0-rc.1/SHA256SUMS$' "$TEST_DIR/curl.log" || fail "the release's SHA256SUMS was not read: $(cat "$TEST_DIR/curl.log" 2>/dev/null)"
    grep -qx 'SIGNATURE neodesk-server-linux-amd64 SHA256SUMS.sig' "$TEST_DIR/verify.log" || fail "the signature of SHA256SUMS was not checked: $out"
    case "$out" in *"matches neodesk-server-linux-amd64 of the release v4.0.0-rc.1"*) ;; *) fail "the check is not named: $out" ;; esac

    # The signature refused
    if out=$(SIGNATURE_RC=1 obtain_server_binary 2>&1); then fail "a release whose signature does not verify was installed: $out"; fi
    # A binary that is not the release's
    printf 'ffff  neodesk-server-linux-amd64\n' > "$rel/v4.0.0-rc.1/SHA256SUMS"
    if out=$(obtain_server_binary 2>&1); then fail "a binary not in the release's SHA256SUMS was installed: $out"; fi
    case "$out" in *"not a file of the release v4.0.0-rc.1"*) ;; *) fail "the refusal: $out" ;; esac
    # --skip-verify: nothing is read
    : > "$TEST_DIR/curl.log"
    out=$(SKIP_VERIFY=true obtain_server_binary 2>&1) || fail "--skip-verify refused the binary: $out"
    [ ! -s "$TEST_DIR/curl.log" ] || fail "--skip-verify still read the release: $(cat "$TEST_DIR/curl.log")"
    # A build of main (no release of that version) and offline: unchecked, said so
    out=$(FAKE_VERSION=4.0.24 obtain_server_binary 2>&1) || fail "a build without a release was refused: $out"
    case "$out" in *"not checked against a release: 4.0.24 is not a release"*"sha256sum -c --ignore-missing SHA256SUMS"*) ;; *) fail "a build without a release: $out" ;; esac
    out=$(OFFLINE=1 obtain_server_binary 2>&1) || fail "an offline update was refused: $out"
    case "$out" in *"not checked against a release"*"could not be read"*) ;; *) fail "offline: $out" ;; esac
    rm -rf "$TEST_DIR" "${STAGED_SERVER_DIR:-}"
)

# #758: a file given with --binary is looked up by its SHA-256 in the
# releases' SHA256SUMS before it runs: a release's file runs only after
# the match and the list's signature; --release names the one release to
# look at; a file no release lists runs only after a warning that says so,
# and is then refused when its version names a release that does not list
# it. The lookup needs GitHub's API only after the releases it can name
# without it, and says when the API's limit is used up.
test_binary_is_looked_up_before_it_runs() (
    load
    print_success() { echo "$1"; }
    print_warning() { echo "$1"; }
    print_error() { echo "$1"; }
    print_info() { echo "$1"; }
    local rel="$TEST_DIR/releases" bin="$TEST_DIR/given/neodesk-server" events="$TEST_DIR/events" out
    mkdir -p "$rel/v4.0.0-rc.2" "$rel/v3.6.0" "$rel/v3.7.0-rc.1" "$TEST_DIR/given"
    # The given file writes down each run and says its version
    printf '#!/bin/sh\n# upgrade-env --from FILE\necho RUN >> "%s"\necho "neodesk-server ${FAKE_VERSION:-3.7.0-rc.1} (built 2026-12-03T03:53:07Z, commit x)"\n' "$events" > "$bin"
    chmod +x "$bin"
    sum=$(sha256sum "$bin" | awk '{ print $1 }')
    printf '%s  neodesk-server-linux-amd64\n' "$sum" > "$rel/v3.7.0-rc.1/SHA256SUMS"
    printf 'aaaa  neodesk-server-linux-amd64\n' > "$rel/v4.0.0-rc.2/SHA256SUMS"
    printf 'bbbb  neodesk-server-linux-amd64\n' > "$rel/v3.6.0/SHA256SUMS"
    for d in "$rel"/*/; do printf 'sig\n' > "$d/SHA256SUMS.sig"; done
    # GitHub: release files under $rel, releases/latest redirects to
    # v3.6.0, the API lists the releases in $rel/api.json unless LIMITED
    curl() {
        local dest="" url="" format="" headers=""
        while [ $# -gt 0 ]; do
            case "$1" in
                -o) dest="$2"; shift ;;
                -w) format="$2"; shift ;;
                -D) headers="$2"; shift ;;
                -H|--connect-timeout|--max-time|--retry) shift ;;
                -*) ;;
                *) url="$1" ;;
            esac
            shift
        done
        echo "GET $url" >> "$events"
        case "$url" in
            */releases/latest)
                [ "$format" = '%{redirect_url}' ] && printf 'https://github.com/neo-stk/neodesk/releases/tag/v3.6.0'
                return 0
                ;;
            https://api.github.com/*)
                if [ -n "${LIMITED:-}" ]; then
                    printf 'HTTP/2 403\r\nx-ratelimit-remaining: 0\r\nx-ratelimit-reset: 1796345427\r\n' > "$headers"
                    printf '403'
                    return 0
                fi
                printf 'HTTP/2 200\r\n' > "$headers"
                cp "$rel/api.json" "$dest"
                printf '200'
                return 0
                ;;
        esac
        local path="${url#https://github.com/neo-stk/neodesk/releases/download/}"
        if [ -f "$rel/$path" ]; then cp "$rel/$path" "$dest"; printf '200'; else printf '404'; fi
    }
    printf '[{"tag_name":"v4.0.0-rc.2","draft":false,"prerelease":true},{"tag_name":"v9.9.9","draft":true,"prerelease":false},{"tag_name":"v3.7.0-rc.1","draft":false,"prerelease":true},{"tag_name":"v3.6.0","draft":false,"prerelease":false}]' > "$rel/api.json"
    verify_release_list() { echo "SIGNATURE $(basename "$1") $2" >> "$events"; return "${SIGNATURE_RC:-0}"; }
    UPDATE_GITHUB_OWNER=neo-stk
    UPDATE_GITHUB_REPO=neodesk
    UPDATE_GITHUB_BRANCH=main
    SERVER_BINARY_FILE="$bin"
    SKIP_VERIFY=false
    VERSION=4.0.0-rc.2
    # first_run: the line of the file's first run
    first_run() { grep -n '^RUN$' "$events" | head -n 1 | cut -d: -f1; }

    # A release's file, found through the API: SHA256SUMS and the signature
    # before the first run
    : > "$events"
    out=$(obtain_server_binary 2>&1) || fail "a binary of the release was refused: $out"
    case "$out" in *"matches neodesk-server-linux-amd64 of the release v3.7.0-rc.1"*"Release signature of v3.7.0-rc.1 checked"*) ;; *) fail "the release is not named: $out" ;; esac
    sig=$(grep -n '^SIGNATURE .* neodesk-server-linux-amd64$' "$events" | head -n 1 | cut -d: -f1)
    [ -n "$sig" ] && [ -n "$(first_run)" ] && [ "$sig" -lt "$(first_run)" ] || fail "the file ran before its release was checked: $(cat "$events")"
    # The releases named without the API come first: this installer's, the newest
    head -n 3 "$events" | grep -q 'download/v4.0.0-rc.2/SHA256SUMS$' || fail "this installer's release was not looked at first: $(cat "$events")"
    grep -q 'download/v3.6.0/SHA256SUMS$' "$events" || fail "the newest release (releases/latest) was not looked at: $(cat "$events")"
    if grep -q 'v9.9.9' "$events"; then fail "a draft release was looked at"; fi

    # The signature refused: nothing ran
    : > "$events"
    if out=$(SIGNATURE_RC=1 obtain_server_binary 2>&1); then fail "a release whose signature does not verify was installed: $out"; fi
    [ -z "$(first_run)" ] || fail "the file ran although the signature was refused: $(cat "$events")"

    # --release names the one release: found there, or refused without a run
    : > "$events"
    out=$(BINARY_RELEASE_GIVEN=v3.7.0-rc.1 obtain_server_binary 2>&1) || fail "--release of the file's release refused it: $out"
    [ "$(grep -c '^GET ' "$events")" -le 2 ] || fail "--release looked at other releases: $(cat "$events")"
    : > "$events"
    if out=$(BINARY_RELEASE_GIVEN=v4.0.0-rc.2 obtain_server_binary 2>&1); then fail "a file --release does not list was installed: $out"; fi
    case "$out" in *"not a file of the release v4.0.0-rc.2"*) ;; *) fail "the refusal for --release: $out" ;; esac
    [ -z "$(first_run)" ] || fail "the file ran although --release does not list it"
    : > "$events"
    if out=$(BINARY_RELEASE_GIVEN=v4.0.7 obtain_server_binary 2>&1); then fail "--release of a release that does not exist went through: $out"; fi
    [ -z "$(first_run)" ] || fail "the file ran although --release names no release"

    # The binary for another machine is refused before it runs
    printf '%s  neodesk-server-linux-arm64\n' "$sum" > "$rel/v3.7.0-rc.1/SHA256SUMS"
    : > "$events"
    if out=$(obtain_server_binary 2>&1); then fail "another machine's binary was installed: $out"; fi
    case "$out" in *"neodesk-server-linux-arm64 of the release v3.7.0-rc.1, not neodesk-server-linux-amd64"*) ;; *) fail "the refusal of another machine's binary: $out" ;; esac
    [ -z "$(first_run)" ] || fail "another machine's binary ran"

    # A changed file: no release lists it, so it runs only after the
    # warning, and its version's release refuses it
    printf 'cccc  neodesk-server-linux-amd64\n' > "$rel/v3.7.0-rc.1/SHA256SUMS"
    : > "$events"
    if out=$(obtain_server_binary 2>&1); then fail "a changed binary was installed: $out"; fi
    case "$out" in *"No release lists the binary's SHA-256 (looked at v4.0.0-rc.2 v3.6.0 v3.7.0-rc.1)"*"--release VERSION"*"not a file of the release v3.7.0-rc.1"*) ;; *) fail "the changed binary: $out" ;; esac
    # GitHub's API limit used up: said, and the releases named without it
    # are still looked at
    : > "$events"
    if out=$(LIMITED=1 obtain_server_binary 2>&1); then fail "a changed binary was installed: $out"; fi
    case "$out" in *"looked at v4.0.0-rc.2 v3.6.0; the older releases were not looked at: GitHub's API limit for this address (60 requests an hour without a token) is used up until"*) ;; *) fail "the API limit is not named: $out" ;; esac
    # A build of its own: no release has its version, installed with the line that says so
    out=$(FAKE_VERSION=4.0.24 obtain_server_binary 2>&1) || fail "a build without a release was refused: $out"
    case "$out" in *"not checked against a release: 4.0.24 is not a release"*) ;; *) fail "a build without a release: $out" ;; esac
    # --skip-verify looks nothing up
    : > "$events"
    out=$(SKIP_VERIFY=true obtain_server_binary 2>&1) || fail "--skip-verify refused the binary: $out"
    if grep -q '^GET ' "$events"; then fail "--skip-verify still looked the file up: $(cat "$events")"; fi
    unset -f curl
    rm -rf "$TEST_DIR" "${STAGED_SERVER_DIR:-}"
)

# #766: an update by the installed neodesk-setup goes on in neodesk.sh of
# the release it installs (the --binary file's, found before the file
# runs, else the newest of the channel), once that file is the one the
# release's signed SHA256SUMS lists. Nothing runs before the hand-over.
# The installer goes on itself when it is the release's already, the
# release has no neodesk.sh or the file is in no release; a release whose
# neodesk.sh or signature does not check out changes nothing.
test_update_hands_over_to_the_releases_installer() (
    load
    if ! command -v openssl >/dev/null || ! openssl pkeyutl -help 2>&1 | grep -q -- -rawin; then
        echo "skipped: no OpenSSL 3"
        exit 0
    fi
    print_success() { echo "$1"; }
    print_warning() { echo "$1"; }
    print_error() { echo "$1"; }
    print_info() { echo "$1"; }
    print_header() { :; }
    detect_installation() { INSTALL_STATUS=go; }
    is_node_era_install() { return 1; }
    preserve_database_config() { :; }
    update_go_install() { echo "UPDATED BY THE INSTALLED SCRIPT"; }
    commands_in_test_dir
    mkdir -p "$TEST_DIR/sbin" "$TEST_DIR/bin"
    install -m 0755 "$SCRIPT_ROOT/install/neodesk.sh" "$MANAGER_COMMAND"
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/key.pem" 2>/dev/null
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/other.pem" 2>/dev/null
    RELEASE_PUBLIC_KEY_PEM=$(openssl pkey -in "$TEST_DIR/key.pem" -pubout 2>/dev/null)
    local rel="$TEST_DIR/releases" bin="$TEST_DIR/given/neodesk-server" out
    mkdir -p "$rel/v4.1.0" "$rel/v4.0.0-rc.2" "$TEST_DIR/given"
    # The release's neodesk.sh says how it was started
    stub='#!/bin/bash
VERSION="4.1.0"
NEODESK_SH_REVISION=stub
echo "RELEASE INSTALLER $* HANDED=$NEODESK_HANDED_OVER HINT=$NEODESK_BINARY_RELEASE_HINT SKIP=${SKIP_ROOM_CHECK:-}"'
    printf '%s\n' "$stub" > "$rel/v4.1.0/neodesk.sh"
    printf '%s\n' "$stub" | sed 's/^VERSION=.*/VERSION="4.0.0-rc.2"/' > "$rel/v4.0.0-rc.2/neodesk.sh"
    printf '#!/bin/sh\necho RUN >> "%s/ran"\n' "$TEST_DIR" > "$bin"
    chmod +x "$bin"
    # sign TAG KEY: the release's SHA256SUMS and its signature by KEY
    sign() {
        (cd "$rel/$1" && sha256sum neodesk.sh > SHA256SUMS)
        [ "$1" != v4.0.0-rc.2 ] || printf '%s  neodesk-server-linux-amd64\n' "$(sha256sum "$bin" | awk '{ print $1 }')" >> "$rel/$1/SHA256SUMS"
        { printf 'neodesk-release-files-v1\n'; cat "$rel/$1/SHA256SUMS"; } > "$TEST_DIR/payload"
        openssl pkeyutl -sign -inkey "$2" -rawin -in "$TEST_DIR/payload" | base64 -w0 > "$rel/$1/SHA256SUMS.sig"
    }
    sign v4.1.0 "$TEST_DIR/key.pem"
    sign v4.0.0-rc.2 "$TEST_DIR/key.pem"
    # GitHub: releases/latest is v4.1.0, release files under $rel, the API
    # lists v4.1.0 and v4.0.0-rc.2
    curl() {
        local dest="" url="" format=""
        while [ $# -gt 0 ]; do
            case "$1" in
                -o) dest="$2"; shift ;;
                -w) format="$2"; shift ;;
                -D|-H|--connect-timeout|--max-time|--retry) shift ;;
                -*) ;;
                *) url="$1" ;;
            esac
            shift
        done
        echo "GET $url" >> "$TEST_DIR/fetched"
        case "$url" in
            */releases/latest) [ "$format" = '%{redirect_url}' ] && printf 'https://github.com/neo-stk/neodesk/releases/tag/v4.1.0'; return 0 ;;
            https://api.github.com/*) printf '[{"tag_name":"v4.1.0","draft":false},{"tag_name":"v4.0.0-rc.2","draft":false}]' > "$dest"; printf '200'; return 0 ;;
        esac
        local path="${url#https://github.com/neo-stk/neodesk/releases/download/}"
        if [ -f "$rel/$path" ]; then cp "$rel/$path" "$dest"; printf '200'; else printf '404'; fi
    }
    UPDATE_GITHUB_OWNER=neo-stk
    UPDATE_GITHUB_REPO=neodesk
    UPDATE_GITHUB_BRANCH=main
    VERSION=4.0.0-rc.1
    SKIP_VERIFY=false
    FROM_SOURCE=false
    SERVER_BINARY_FILE=""
    NEODESK_SELF="$MANAGER_COMMAND"
    # update ARGS...: neodesk-setup ARGS, as far as do_update goes
    update() {
        NEODESK_ORIG_ARGV=("$@")
        : > "$TEST_DIR/fetched"
        rm -f "$TEST_DIR/ran"
        (AUTO_MODE=true; UPDATE_MODE=true; do_update 2>&1)
    }

    out=$(update --update) && rc=0 || rc=$?
    case "$out" in *"Handing the update over to neodesk.sh of the release v4.1.0"*"RELEASE INSTALLER --update HANDED=1 HINT="*) ;; *) fail "the update was not handed to the newest release's installer: $out" ;; esac
    out=$(SKIP_ROOM_CHECK=1 update --update) && rc=0 || rc=$?
    case "$out" in *"RELEASE INSTALLER --update HANDED=1"*"SKIP=1"*) ;; *) fail "SKIP_ROOM_CHECK=1 did not reach the release's installer: $out" ;; esac
    case "$out" in *UPDATED*) fail "the installed script updated after the hand-over: $out" ;; esac
    # From the menu: the release's installer gets --update
    out=$(update)
    case "$out" in *"RELEASE INSTALLER --update HANDED=1"*) ;; *) fail "the menu's update was not handed over with --update: $out" ;; esac

    # --binary: the file's release, found before the file runs
    SERVER_BINARY_FILE="$bin"
    out=$(update --update --binary "$bin")
    case "$out" in *"matches"*) fail "the hand-over checked the file itself: $out" ;; esac
    case "$out" in *"RELEASE INSTALLER --update --binary $bin HANDED=1 HINT=v4.0.0-rc.2"*) ;; *) fail "the update of a release's file was not handed to its release's installer: $out" ;; esac
    [ ! -e "$TEST_DIR/ran" ] || fail "the file ran before the hand-over"
    # --release goes on to the release's installer
    out=$(BINARY_RELEASE_GIVEN=v4.0.0-rc.2 update --update --binary "$bin" --release 4.0.0-rc.2)
    case "$out" in *"RELEASE INSTALLER --update --binary $bin --release 4.0.0-rc.2 HANDED=1"*) ;; *) fail "--release did not reach the release's installer: $out" ;; esac
    # A release older than this installer: it goes on itself
    out=$(VERSION=4.0.0 update --update --binary "$bin")
    case "$out" in *"UPDATED BY THE INSTALLED SCRIPT"*) ;; *) fail "the update was handed to an older release's installer: $out" ;; esac
    SERVER_BINARY_FILE=""
    out=$(VERSION=4.2.0 update --update)
    case "$out" in *"UPDATED BY THE INSTALLED SCRIPT"*) ;; *) fail "the update was handed to the older newest release: $out" ;; esac
    # A file in no release: the installed script goes on (and checks it)
    printf '#!/bin/sh\n# own build\n' > "$TEST_DIR/given/own"
    SERVER_BINARY_FILE="$TEST_DIR/given/own"
    out=$(update --update --binary "$TEST_DIR/given/own")
    case "$out" in *"UPDATED BY THE INSTALLED SCRIPT"*) ;; *) fail "a file in no release was not left to the installed script: $out" ;; esac
    case "$out" in *"RELEASE INSTALLER"*) fail "a file in no release was handed over: $out" ;; esac
    SERVER_BINARY_FILE=""

    # The installed script is the release's: it goes on itself
    cp "$rel/v4.1.0/neodesk.sh" "$MANAGER_COMMAND"
    out=$(update --update)
    case "$out" in *"UPDATED BY THE INSTALLED SCRIPT"*) ;; *) fail "the release's own installer handed over to itself: $out" ;; esac
    install -m 0755 "$SCRIPT_ROOT/install/neodesk.sh" "$MANAGER_COMMAND"

    # Not the installed neodesk-setup (a download, a checkout), or handed
    # over already: no hand-over
    NEODESK_SELF="$SCRIPT_ROOT/install/neodesk.sh"
    out=$(update --update)
    case "$out" in *"UPDATED BY THE INSTALLED SCRIPT"*) ;; *) fail "a downloaded installer handed over: $out" ;; esac
    NEODESK_SELF="$MANAGER_COMMAND"
    out=$(NEODESK_HANDED_OVER=1 update --update)
    case "$out" in *"UPDATED BY THE INSTALLED SCRIPT"*) ;; *) fail "an installer handed over to went on handing over: $out" ;; esac

    # Versions: x.y.z first, a release after its pre-releases
    version_newer 4.1.0 4.0.0-rc.1 && version_newer 4.0.0 4.0.0-rc.2 && version_newer 4.0.0-rc.10 4.0.0-rc.9 \
        && version_newer v4.0.10 4.0.9 && ! version_newer 4.0.0-rc.2 4.0.0 && ! version_newer 4.0.5 4.0.5 \
        && ! version_newer 3.6.0 4.0.0-rc.1 || fail "version_newer compares wrongly"
    # Development builds are pre-releases of the next patch (#1108)
    version_newer 4.0.1-dev.1 4.0.0 && version_newer 4.0.1 4.0.1-dev.7 && ! version_newer 4.0.1-dev.7 4.0.1 \
        && version_newer 4.0.1-dev.10 4.0.1-dev.9 && version_newer 4.0.2-dev.1 4.0.1 && ! version_newer 4.0.1 4.0.2-dev.1 \
        || fail "version_newer orders development builds wrongly"
    # Another key signed the list, or neodesk.sh is not the listed file:
    # nothing changes
    sign v4.1.0 "$TEST_DIR/other.pem"
    if out=$(update --update); then fail "a release whose signature does not verify went on: $out"; fi
    case "$out" in *"signature of the release v4.1.0 does not verify, so nothing was changed"*) ;; *) fail "the refused signature: $out" ;; esac
    case "$out" in *UPDATED*|*"RELEASE INSTALLER"*) fail "something ran after the refused signature: $out" ;; esac
    sign v4.1.0 "$TEST_DIR/key.pem"
    printf '# changed\n' >> "$rel/v4.1.0/neodesk.sh"
    if out=$(update --update); then fail "a changed neodesk.sh went on: $out"; fi
    case "$out" in *"is not the file its SHA256SUMS lists, so nothing was changed"*) ;; *) fail "the changed neodesk.sh: $out" ;; esac
    case "$out" in *UPDATED*|*"RELEASE INSTALLER"*) fail "something ran after the changed neodesk.sh: $out" ;; esac
    # A release without neodesk.sh (3.6.0-rc.4 and older): the installed script goes on
    rm -f "$rel/v4.1.0/neodesk.sh"
    (cd "$rel/v4.1.0" && : > SHA256SUMS)
    out=$(update --update)
    case "$out" in *"UPDATED BY THE INSTALLED SCRIPT"*) ;; *) fail "a release without neodesk.sh: $out" ;; esac
    unset -f curl
    rm -rf "$TEST_DIR"
)

# #735: the installer names the version it installs (the binary's), also
# when it is not the installer's own (neode.sk serves the newest release's
# installer, which installs the newest release of the channel).
test_installer_names_the_version_it_installs() (
    load
    print_success() { echo "$1"; }
    print_info() { echo "$1"; }
    local bin="$TEST_DIR/given/neodesk-server" out
    mkdir -p "$TEST_DIR/given"
    printf '#!/bin/sh\n# upgrade-env --from FILE\necho "neodesk-server 3.6.0 (built 2026-11-29T00:10:07Z, commit x)"\n' > "$bin"
    chmod +x "$bin"
    SERVER_BINARY_FILE="$bin"
    SKIP_VERIFY=true
    VERSION=4.0.0-rc.1
    out=$(obtain_server_binary 2>&1) || fail "the binary was refused: $out"
    case "$out" in *"Installing NeoDesk 3.6.0 (this installer is the one of 4.0.0-rc.1)"*) ;; *) fail "the installed version is not named: $out" ;; esac
    VERSION=3.6.0
    out=$(obtain_server_binary 2>&1) || fail "the binary was refused: $out"
    case "$out" in *"this installer is the one of"*) fail "the installer's own version is named twice: $out" ;; esac
    grep -q 'Starting NeoDesk v\$VERSION' "$SCRIPT_ROOT/install/neodesk.sh" && fail "the install still starts with the installer's version as NeoDesk's"
    rm -rf "$TEST_DIR" "${STAGED_SERVER_DIR:-}"
)

# #753: a PostgreSQL address is asked for without its password, and the
# password with hidden input, put in URL-encoded; it never shows in the
# output. An address typed with its password, or without a user, stays.
test_postgres_password_is_not_shown() (
    load
    local out
    out=$(printf 'postgres://nd@db.example.org:5432/desk?sslmode=disable\nP@ss w:rd/1\n' | read_postgres_address "URI: " 2> "$TEST_DIR/screen")
    [ "$out" = 'postgres://nd:P%40ss%20w%3Ard%2F1@db.example.org:5432/desk?sslmode=disable' ] || fail "the address with the password: $out"
    if grep -q 'P@ss' "$TEST_DIR/screen"; then fail "the password shows: $(cat "$TEST_DIR/screen")"; fi
    out=$(printf 'postgresql://nd:Given@db:5432/desk\n' | read_postgres_address "URI: " 2> "$TEST_DIR/screen")
    [ "$out" = postgresql://nd:Given@db:5432/desk ] || fail "an address with its password: $out"
    [ "$(printf 'postgresql://nd:Given@db:5432/desk\nnot-read\n' | { read_postgres_address "URI: " >/dev/null 2>&1; cat; })" = not-read ] || fail "a password was asked for an address that has one"
    out=$(printf 'postgres://db:5432/desk\n' | read_postgres_address "URI: " 2>/dev/null)
    [ "$out" = postgres://db:5432/desk ] || fail "an address without a user: $out"
    out=$(printf 'postgres://nd@db/desk\n\n' | read_postgres_address "URI: " 2>/dev/null)
    [ "$out" = postgres://nd@db/desk ] || fail "an empty password: $out"
    out=$(add_postgres_password /var/lib/neodesk/x.sqlite3 < /dev/null)
    [ "$out" = /var/lib/neodesk/x.sqlite3 ] || fail "a file path: $out"
    # The install's question for an existing database
    AUTO_MODE=false
    USE_POSTGRESQL=false
    POSTGRESQL_URI=""
    menu_choose() { MENU_CHOICE=2; }
    printf 'postgres://nd@db.example.org/desk\nSecret-1\n' > "$TEST_DIR/in"
    choose_database_type > "$TEST_DIR/screen" 2>&1 < "$TEST_DIR/in"
    [ "$POSTGRESQL_URI" = postgres://nd:Secret-1@db.example.org/desk ] || fail "the install's question took: $POSTGRESQL_URI"
    if grep -q 'Secret-1' "$TEST_DIR/screen"; then fail "the install's question shows the password: $(cat "$TEST_DIR/screen")"; fi
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-6: the PostgreSQL question offers this machine or an
# existing database by URI; a URI skips setting PostgreSQL up here, and a
# database host elsewhere without a URI stops instead of making the
# database on this machine.
test_postgresql_question() (
    load
    print_warning() { echo "$1"; }
    install_postgresql() { echo install_postgresql >> "$TEST_DIR/calls"; }
    setup_postgresql_database() { echo setup_postgresql_database >> "$TEST_DIR/calls"; }
    AUTO_MODE=false
    USE_POSTGRESQL=false
    POSTGRESQL_URI=""
    # The first menu: PostgreSQL; the second: an existing database
    menu_choose() { MENU_CHOICE=2; }
    printf 'db.example.org:5432\npostgresql://nd:Pass@db.example.org:5432/desk\n' > "$TEST_DIR/in"
    choose_database_type > "$TEST_DIR/out" 2>&1 < "$TEST_DIR/in"
    [ "$USE_POSTGRESQL" = true ] && [ "$POSTGRESQL_URI" = postgresql://nd:Pass@db.example.org:5432/desk ] \
        || fail "the URI was not taken: ${POSTGRESQL_URI:-none} $(cat "$TEST_DIR/out")"
    grep -q 'postgres:// or postgresql://' "$TEST_DIR/out" || fail "a line that is no URI was not refused: $(cat "$TEST_DIR/out")"
    if grep -qi 'host \[' "$TEST_DIR/out"; then fail "the question still asks for a host: $(cat "$TEST_DIR/out")"; fi
    prepare_postgresql >/dev/null 2>&1 || fail "the database given by URI failed"
    [ ! -s "$TEST_DIR/calls" ] || fail "a database given by URI was set up here: $(cat "$TEST_DIR/calls")"

    local out
    POSTGRESQL_URI=""
    POSTGRESQL_HOST=db.example.org
    out=$(prepare_postgresql 2>&1) && fail "a database host elsewhere without a URI was set up here"
    case "$out" in *--pg-uri*) ;; *) fail "the refusal does not name --pg-uri: $out" ;; esac
    [ ! -s "$TEST_DIR/calls" ] || fail "PostgreSQL was installed for a host elsewhere: $(cat "$TEST_DIR/calls")"
    rm -rf "$TEST_DIR"
)

# test_postgresql_without_sudo: the database, its user and its rules are
# made on a system that has no sudo.
test_postgresql_without_sudo() (
    load
    local bin="$TEST_DIR/bin" hba="$TEST_DIR/pg_hba.conf"
    mkdir -p "$bin"
    printf '# rules\nlocal all all peer\n' > "$hba"
    printf '#!/bin/sh\necho "sudo: command not found" >&2; exit 127\n' > "$bin/sudo"
    printf '#!/bin/sh\n[ "$1 $2 $3" = "-u postgres --" ] || exit 1\nshift 3; exec "$@"\n' > "$bin/runuser"
    printf '#!/bin/sh\ncase "$*" in *"SHOW hba_file"*) echo "%s" ;; *" -c "*) echo "$*" >> "%s/sql" ;; *) cat >> "%s/sql" ;; esac\n' \
        "$hba" "$TEST_DIR" "$TEST_DIR" > "$bin/psql"
    chmod +x "$bin"/*
    PATH="$bin:$PATH"
    systemctl() { :; }
    print_step() { :; }
    print_success() { :; }
    POSTGRESQL_HOST=localhost POSTGRESQL_PORT=5432 POSTGRESQL_DB=neodesk POSTGRESQL_USER=neodesk POSTGRESQL_PASS=example
    setup_postgresql_database || fail "the database is not set up without sudo"
    grep -q 'CREATE USER "neodesk"' "$TEST_DIR/sql" || fail "the database user was not made"
    grep -q 'CREATE DATABASE "neodesk"' "$TEST_DIR/sql" || fail "the database was not made"
    grep -Eq '^host +neodesk +neodesk +127.0.0.1/32' "$hba" || fail "the rule for this machine is missing: $(cat "$hba")"
    rm -rf "$TEST_DIR"
)

# L149: the uninstall says what it leaves on the machine, and --purge
# removes the data and the commands too: neodesk-setup, and neodesk when
# it is the copy of the server binary or an earlier build's link to it
# (L431), but not a neodesk of someone else.
test_uninstall_says_what_stays() (
    load
    systemctl() { :; }
    do_backup_silent() { :; }
    print_header() { :; }
    AUTO_MODE=true
    UNINSTALL_MODE=true
    commands_in_test_dir
    mkdir -p "$TEST_DIR/sbin" "$TEST_DIR/bin" && printf '#!/bin/sh\n' > "$MANAGER_COMMAND" && chmod +x "$MANAGER_COMMAND"
    fake_handing_binary
    cp "$RUSTDESK_PATH/neodesk-server" "$CLI_COMMAND"
    printf 'DB_TYPE=sqlite\n' > "$CONSOLE_PATH/.env"
    printf 'ExecStart=%s -mode all -relay-servers 192.168.1.5 -api-port 21114\n' "$RUSTDESK_PATH/neodesk-server" > "$SERVER_UNIT"
    local out
    out=$(do_uninstall 2>&1)
    # #737: the relay address stays with the data
    grep -qx 'RELAY_SERVERS=192.168.1.5' "$CONSOLE_PATH/.env" || fail "the uninstall did not keep the relay address in .env: $(cat "$CONSOLE_PATH/.env")"
    [ ! -e "$SERVER_UNIT" ] || fail "the uninstall left the unit"
    for want in "Left on this machine" "$RUSTDESK_PATH" "$CONSOLE_PATH" "--purge" "$MANAGER_COMMAND" "$CLI_COMMAND" \
        "neodesk-setup --uninstall --purge"; do
        case "$out" in *"$want"*) ;; *) fail "the uninstall does not name $want: $out" ;; esac
    done
    [ -d "$RUSTDESK_PATH" ] && [ -d "$CONSOLE_PATH" ] || fail "the uninstall without --purge removed the data"
    PURGE_MODE=true
    do_uninstall >/dev/null 2>&1
    [ ! -e "$RUSTDESK_PATH" ] && [ ! -e "$CONSOLE_PATH" ] && [ ! -e "$MANAGER_COMMAND" ] && [ ! -e "$CLI_COMMAND" ] \
        || fail "--purge left $(ls -d "$RUSTDESK_PATH" "$CONSOLE_PATH" "$MANAGER_COMMAND" "$CLI_COMMAND" 2>/dev/null | tr '\n' ' ')"
    mkdir -p "$RUSTDESK_PATH" "$CONSOLE_PATH"
    printf '#!/bin/sh\necho mine\n' > "$CLI_COMMAND"
    do_uninstall >/dev/null 2>&1
    grep -qx 'echo mine' "$CLI_COMMAND" || fail "--purge removed a neodesk of someone else"
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-1, LINUX-NATIVE-7: --uninstall --purge on a terminal offers
# to remove the backups and then makes none; without a terminal it keeps
# them and says so. The list names the PostgreSQL database the settings
# named, with the commands that remove it.
test_purge_handles_backups_and_the_database() (
    load
    systemctl() { :; }
    print_header() { :; }
    AUTO_MODE=true
    UNINSTALL_MODE=true
    PURGE_MODE=true
    commands_in_test_dir
    BACKUP_DIR="$TEST_DIR/backups"
    mkdir -p "$BACKUP_DIR"
    printf 'old\n' > "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz"
    printf 'DATABASE_URL=postgres://neodesk:secret@localhost:5432/neodesk?sslmode=disable\n' > "$CONSOLE_PATH/.env"
    do_backup_silent() { echo "a backup was made" >> "$TEST_DIR/calls"; }
    has_terminal() { true; }
    local out
    out=$(printf 'y\n' | do_uninstall 2>&1)
    [ ! -e "$BACKUP_DIR" ] || fail "purge with yes to the backups left $(ls -A "$BACKUP_DIR")"
    if grep -q 'a backup was made' "$TEST_DIR/calls" 2>/dev/null; then fail "a purge that removes the backups made one"; fi
    case "$out" in *"sudo -u postgres dropdb neodesk && sudo -u postgres dropuser neodesk"*) ;; *) fail "the purge does not name the PostgreSQL database: $out" ;; esac
    case "$out" in *secret*) fail "the uninstall shows the database password: $out" ;; esac

    # No terminal: the backups stay, a new one is made, the list says where
    mkdir -p "$RUSTDESK_PATH" "$CONSOLE_PATH" "$BACKUP_DIR"
    printf 'old\n' > "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz"
    printf 'DATABASE_URL=postgres://nd:secret@db.example.org/desk\n' > "$CONSOLE_PATH/.env"
    has_terminal() { false; }
    out=$(do_uninstall 2>&1 < /dev/null)
    [ -e "$BACKUP_DIR/neodesk_backup_20260101_000000.tar.gz" ] || fail "a purge without a terminal removed the backups"
    grep -q 'a backup was made' "$TEST_DIR/calls" || fail "a purge without a terminal made no backup"
    case "$out" in *"$BACKUP_DIR: the backups, readable by root only"*) ;; *) fail "the list does not name the backups: $out" ;; esac
    case "$out" in *"the PostgreSQL database desk on db.example.org"*) ;; *) fail "the list does not name the remote database: $out" ;; esac
    rm -rf "$TEST_DIR"
)

# LINUX-NATIVE-16, LINUX-NATIVE-17: an update that finds the release
# installed already makes no backup, and when the unit and .env stay as
# they were the running server is not restarted. A new release gets the
# backup first, the restart, and --no-restart-hint when the binary has it.
# The unit's description names no version.
test_update_without_a_new_release_changes_nothing() (
    load
    print_step() { :; }
    print_success() { :; }
    print_warning() { :; }
    print_error() { echo "$1"; }
    SERVER_BINARY_FILE=""
    FROM_SOURCE=false
    unset RELEASE_BASE_URL
    printf '#!/bin/sh\n# upgrade-env --from FILE; verify-release --manifest FILE; update [--no-restart-hint] (its commands)\necho neodesk-server 3.6.0\n' > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    write_server_unit "-mode all -api-port 21114" ""
    grep -qx 'Description=NeoDesk server and web console' "$SERVER_UNIT" || fail "the unit's description: $(grep '^Description=' "$SERVER_UNIT")"
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    do_backup_silent() { echo "backup" >> "$TEST_DIR/calls"; }
    merge_console_env() { :; }
    set_server_folder_permissions() { :; }
    install_manager_command() { :; }
    verify_go_install() { :; }
    systemctl() {
        case "$1" in
            is-active) return 0 ;;
            *) echo "systemctl $*" >> "$TEST_DIR/calls" ;;
        esac
    }
    server_cmd() {
        echo "server $*" >> "$TEST_DIR/calls"
        case "$*" in *"--check"*) echo "Already up to date (2222222)." ;; esac
    }
    update_go_install >/dev/null 2>&1 || fail "an update without a new release failed"
    if grep -q '^backup' "$TEST_DIR/calls"; then fail "an update without a new release made a backup: $(cat "$TEST_DIR/calls")"; fi
    if grep -q 'systemctl restart' "$TEST_DIR/calls"; then fail "an update that changed nothing restarted the server: $(cat "$TEST_DIR/calls")"; fi
    if grep -q -- '--yes' "$TEST_DIR/calls"; then fail "an update without a new release ran the install: $(cat "$TEST_DIR/calls")"; fi

    # A change to .env restarts it, still without a backup
    : > "$TEST_DIR/calls"
    merge_console_env() { printf 'NEW_KEY=1\n' >> "$CONSOLE_PATH/.env"; }
    update_go_install >/dev/null 2>&1 || fail "an update that changed .env failed"
    grep -q 'systemctl restart neodesk-server' "$TEST_DIR/calls" || fail "a changed .env did not restart the server: $(cat "$TEST_DIR/calls")"
    if grep -q '^backup' "$TEST_DIR/calls"; then fail "an update with the same binary made a backup"; fi

    # A new release: the backup first, then the install with --no-restart-hint
    : > "$TEST_DIR/calls"
    merge_console_env() { :; }
    server_cmd() {
        echo "server $*" >> "$TEST_DIR/calls"
        case "$*" in
            *"--check"*) echo "Release: neodesk-server 3.6.1" ;;
            *"--yes"*) printf '#!/bin/sh\n# upgrade-env --from FILE; verify-release --manifest FILE\necho neodesk-server 3.6.1\n' > "$RUSTDESK_PATH/neodesk-server" ;;
        esac
    }
    update_go_install >/dev/null 2>&1 || fail "the update to a new release failed"
    [ "$(grep -n '' "$TEST_DIR/calls" | grep -m1 -E 'backup|--yes' | cut -d: -f2-)" = backup ] || fail "the backup did not come before the install: $(cat "$TEST_DIR/calls")"
    grep -q -- 'update --yes --no-restart-hint' "$TEST_DIR/calls" || fail "the install did not get --no-restart-hint: $(cat "$TEST_DIR/calls")"
    grep -q 'systemctl restart neodesk-server' "$TEST_DIR/calls" || fail "a new release did not restart the server"

    # A failed check stops before the backup
    : > "$TEST_DIR/calls"
    server_cmd() { echo "server $*" >> "$TEST_DIR/calls"; echo "Update failed: GitHub API 404"; return 1; }
    local out
    out=$(update_go_install 2>&1) && fail "an update whose check failed reported success"
    case "$out" in *"GitHub API 404"*) ;; *) fail "the failed check is not shown: $out" ;; esac
    if grep -q '^backup' "$TEST_DIR/calls"; then fail "an update whose check failed made a backup"; fi
    rm -rf "$TEST_DIR"
)

# L155: the server's updater is told the repository of the releases, so an
# installed binary with an older default does not ask upstream; one named
# in .env stays.
test_update_asks_the_fork() (
    unset UPDATE_GITHUB_OWNER UPDATE_GITHUB_REPO
    load
    do_backup_silent() { :; }
    print_step() { :; }
    print_error() { :; }
    SERVER_BINARY_FILE=""
    FROM_SOURCE=false
    unset RELEASE_BASE_URL
    fake_current_binary
    server_cmd() { printf '%s/%s\n' "${UPDATE_GITHUB_OWNER:-}" "${UPDATE_GITHUB_REPO:-}" > "$TEST_DIR/seen"; return 1; }
    printf 'SESSION_SECRET=kept\n' > "$CONSOLE_PATH/.env"
    update_go_install >/dev/null 2>&1 || true
    [ "$(cat "$TEST_DIR/seen" 2>/dev/null)" = neo-stk/neodesk ] \
        || fail "neodesk-server update ran for $(cat "$TEST_DIR/seen" 2>/dev/null || echo 'no repository')"
    printf 'UPDATE_GITHUB_OWNER=acme\nUPDATE_GITHUB_REPO=desk\n' > "$CONSOLE_PATH/.env"
    update_go_install >/dev/null 2>&1 || true
    [ "$(cat "$TEST_DIR/seen" 2>/dev/null)" = acme/desk ] || fail "the repository of .env lost to the default: $(cat "$TEST_DIR/seen")"
    rm -rf "$TEST_DIR"
)

# L67: both installers open the same ports: the API port of stock RustDesk
# clients without an API server setting (21114), RustDesk's (21115 to 21117
# TCP, 21116 UDP), the client API port, 21122 while CDAP is on, the relay
# nodes' control port (21123, off with NODE_CONTROL_PORT=0), and the
# console's ports unless TLS ends at a reverse proxy.
test_firewall_ports() (
    load
    # An install of the server with its console: CONSOLE_PORT is the
    # console's port, and one set wins over the default (3375)
    printf '[Service]\nEnvironment=NEODESK_SUPERVISOR=systemd\n' > "$SERVER_UNIT"
    printf 'API_PORT=21121\nCONSOLE_PORT=5000\nHTTPS_ENABLED=true\nHTTPS_PORT=5443\nCDAP_ENABLED=Y\nTRUST_PROXY=false\n' > "$CONSOLE_PATH/.env"
    [ "$(firewall_ports | tr '\n' ' ')" = "21114/tcp 21115/tcp 21116/tcp 21116/udp 21117/tcp 21121/tcp 21122/tcp 21123/tcp 5000/tcp 5443/tcp " ] \
        || fail "the firewall ports: $(firewall_ports | tr '\n' ' ')"
    printf 'API_PORT=21121\nCONSOLE_PORT=5000\nHTTPS_ENABLED=false\nCDAP_ENABLED=N\nTRUST_PROXY=Y\nNODE_CONTROL_PORT=0\n' > "$CONSOLE_PATH/.env"
    [ "$(firewall_ports | tr '\n' ' ')" = "21114/tcp 21115/tcp 21116/tcp 21116/udp 21117/tcp 21121/tcp " ] \
        || fail "the firewall ports behind a reverse proxy without CDAP: $(firewall_ports | tr '\n' ' ')"
    rm -rf "$TEST_DIR"
)

# L225: the install opens the console's ports before it asks about a
# reverse proxy; when TLS then ends at a proxy on this machine, the
# console's ports are closed again. A proxy on another machine still needs
# them.
test_reverse_proxy_closes_the_console_ports() (
    load
    printf '[Service]
Environment=NEODESK_SUPERVISOR=systemd
' > "$SERVER_UNIT"
    printf 'CONSOLE_PORT=5000\nHTTPS_ENABLED=true\nHTTPS_PORT=5443\n' > "$CONSOLE_PATH/.env"
    ufw() { printf '%s\n' "$*" >> "$TEST_DIR/ufw"; [ "$1" != status ] || echo "Status: active"; }
    generate_reverse_proxy_config() { REVERSE_PROXY_PANEL_BIND="$BIND"; }
    apply_console_reverse_proxy_mode() { :; }
    print_success() { :; }
    print_step() { :; }
    BIND=127.0.0.1 do_configure_reverse_proxy <<< "console.example.com" > /dev/null 2>&1 || fail "the reverse proxy set-up failed"
    grep -qx 'delete allow 5000/tcp' "$TEST_DIR/ufw" && grep -qx 'delete allow 5443/tcp' "$TEST_DIR/ufw" \
        || fail "a proxy on this machine left the console's ports open: $(cat "$TEST_DIR/ufw" 2>/dev/null)"
    rm -f "$TEST_DIR/ufw"
    BIND=0.0.0.0 do_configure_reverse_proxy <<< "console.example.com" > /dev/null 2>&1 || fail "the reverse proxy set-up failed"
    if grep -q '^delete' "$TEST_DIR/ufw" 2>/dev/null; then fail "a proxy on another machine closed the console's ports: $(cat "$TEST_DIR/ufw")"; fi
    rm -rf "$TEST_DIR"
)

# A reverse proxy on another machine: the set-up asks for its address, takes
# addresses and networks only, and writes them for the server and into the
# snippet. Enter leaves it for later and says so; then a proxy that was on
# this machine before is not named any more.
test_remote_proxy_address_is_asked() (
    load
    command -v env_file_value > /dev/null || fail "neodesk.sh has no env_file_value"
    printf '[Service]\nEnvironment=NEODESK_SUPERVISOR=systemd\nExecStart=/opt/neodesk/neodesk-server -mode all\n' > "$SERVER_UNIT"
    ip() { :; }
    hostname() { echo 192.168.1.20; }
    systemctl() { :; }
    print_info() { echo "$1"; }
    # setup ADDRESS...: the answers: host name, not this machine, its LAN
    # address, the proxy's, Caddy, no WSS, the same name for the apps
    setup() {
        printf 'CONSOLE_PORT=3375\nTRUSTED_PROXIES=127.0.0.1/32,::1/128\n' > "$CONSOLE_PATH/.env"
        out=$({ printf 'console.example.com\nn\n192.168.1.20\n'; printf '%s\n' "$@"; printf '1\nn\nn\n'; } | do_configure_reverse_proxy 2>&1) \
            || fail "the reverse proxy set-up failed: $out"
    }
    local out
    setup proxy.local 192.168.1.500 0.0.0.0/0 "192.168.1.5, fd00::/64"
    grep -qx 'TRUSTED_PROXIES=192.168.1.5,fd00::/64' "$CONSOLE_PATH/.env" || fail "the proxy's address is not in .env: $(cat "$CONSOLE_PATH/.env") $out"
    grep -qx 'Environment=TRUSTED_PROXIES=192.168.1.5,fd00::/64' "$SERVER_UNIT" || fail "the proxy's address is not in the unit: $(cat "$SERVER_UNIT")"
    grep -qx 'TRUSTED_PROXIES=192.168.1.5,fd00::/64' "$RUSTDESK_PATH/reverse-proxy/neodesk.env.snippet" || fail "the snippet names another proxy"
    [ "$(printf '%s\n' "$out" | grep -c 'is no IP address or network')" = 3 ] || fail "wrong addresses are not refused: $out"
    setup ""
    if grep -q '^TRUSTED_PROXIES=' "$CONSOLE_PATH/.env"; then fail "without an address .env names $(grep '^TRUSTED' "$CONSOLE_PATH/.env")"; fi
    if grep -q 'TRUSTED_PROXIES' "$SERVER_UNIT"; then fail "without an address the unit names a proxy: $(cat "$SERVER_UNIT")"; fi
    printf '%s' "$out" | grep -q 'TRUSTED_PROXIES: set it to' || fail "the address left out is not said: $out"
    rm -rf "$TEST_DIR"
)

# L307: an installed ufw that is off is no active firewall: neodesk.sh
# writes no rules into it (they would go live with the next "ufw enable")
# and its diagnostics do not report it as active
test_inactive_ufw_is_left_alone() (
    load
    printf '[Service]
Environment=NEODESK_SUPERVISOR=systemd
' > "$SERVER_UNIT"
    printf 'CONSOLE_PORT=5000\nHTTPS_ENABLED=false\n' > "$CONSOLE_PATH/.env"
    ufw() { printf '%s\n' "$*" >> "$TEST_DIR/ufw"; [ "$1" != status ] || echo "Status: inactive"; }
    systemctl() { return 3; }
    # iptables has no rules: -C and -D find none
    iptables() { case "$1" in -C|-D) return 1 ;; esac; }
    print_success() { :; }
    configure_firewall_rules > /dev/null 2>&1 || fail "the firewall step failed"
    close_console_firewall_ports > /dev/null 2>&1 || fail "closing the console's ports failed"
    if grep -v '^status' "$TEST_DIR/ufw" | grep -q .; then
        fail "neodesk.sh changed an inactive ufw: $(tr '\n' ';' < "$TEST_DIR/ufw")"
    fi
    print_header() { :; }
    print_status() { :; }
    journalctl() { :; }
    ss() { :; }
    netstat() { :; }
    curl() { return 7; }
    menu_choose() { MENU_CHOICE=0; }
    DB_PATH="$TEST_DIR/missing.sqlite3"
    do_diagnostics > "$TEST_DIR/out" 2>&1 || fail "the diagnostics failed: $(cat "$TEST_DIR/out")"
    if grep -q 'UFW (active)' "$TEST_DIR/out"; then
        fail "the diagnostics call an inactive ufw active: $(grep -A3 'Firewall:' "$TEST_DIR/out")"
    fi
    grep -q 'No active firewall detected' "$TEST_DIR/out" || fail "the diagnostics name no firewall state: $(cat "$TEST_DIR/out")"
    rm -rf "$TEST_DIR"
)

# The diagnostics look at the ports the settings name, with the server as
# the program that should hold each of them, and at the firewall rules the
# installer makes, TCP and UDP apart.
test_diagnostics_take_the_ports_of_the_settings() (
    load
    printf '[Service]\nEnvironment=NEODESK_SUPERVISOR=systemd\n' > "$SERVER_UNIT"
    printf 'CONSOLE_PORT=5000\nHTTPS_ENABLED=false\nCDAP_ENABLED=N\nNODE_CONTROL_PORT=0\nSIGNAL_PORT=31116\nRELAY_PORT=31117\n' > "$CONSOLE_PATH/.env"
    print_header() { :; }
    print_status() { :; }
    journalctl() { :; }
    systemctl() { return 3; }
    netstat() { :; }
    curl() { return 7; }
    menu_choose() { MENU_CHOICE=0; }
    DB_PATH="$TEST_DIR/missing.sqlite3"
    # The relay's port is another program's, the signal port has no UDP
    ss() {
        [ "$1" = -tlnp ] || return 0
        local port
        for port in 31114 31115 31116 21121 5000; do
            echo "LISTEN 0 4096 *:$port *:* users:((\"neodesk-server\",pid=7,fd=9))"
        done
        echo 'LISTEN 0 4096 *:31117 *:* users:(("nginx",pid=8,fd=9))'
    }
    ufw() { printf 'Status: active\n\nTo Action From\n31116/tcp                  ALLOW       Anywhere\n5000                       ALLOW       Anywhere\n'; }
    do_diagnostics > "$TEST_DIR/out" 2>&1 || fail "the diagnostics failed: $(cat "$TEST_DIR/out")"
    local line
    for line in 'Port 31114/TCP (API .*OK - neodesk-server' 'Port 31115/TCP (NAT test .*OK' 'Port 31116/TCP (ID server (TCP) .*OK' \
        'Port 31116/UDP (ID server (UDP) .*NOT LISTENING' 'Port 31117/TCP (Relay server .*CONFLICT - used by nginx' \
        'Port 21121/TCP (API for the apps .*OK - neodesk-server' 'Port 5000/TCP (Web console .*OK' \
        'Port 31116/tcp: .*ALLOWED' 'Port 31116/udp: .*NO RULE' 'Port 5000/tcp : .*ALLOWED' '1 port conflict(s)'; do
        grep -q "$line" "$TEST_DIR/out" || fail "the diagnostics don't say \"$line\": $(grep -a 'Port\|conflict' "$TEST_DIR/out")"
    done
    if grep -q 'Port 2111[567]' "$TEST_DIR/out"; then
        fail "the diagnostics look at ports the server doesn't use: $(grep 'Port 2111' "$TEST_DIR/out")"
    fi
    rm -rf "$TEST_DIR"
)

# L343: a ufw or firewalld that is installed but switched off is left
# alone, also by the iptables fallback: no ACCEPT rules, nothing saved to
# rules.v4. iptables gets the rules only on a machine without either tool,
# where it is the firewall.
test_switched_off_firewall_gets_no_iptables_rules() (
    load
    printf '[Service]
Environment=NEODESK_SUPERVISOR=systemd
' > "$SERVER_UNIT"
    printf 'CONSOLE_PORT=5000
HTTPS_ENABLED=false
' > "$CONSOLE_PATH/.env"
    systemctl() { return 3; }
    iptables() { printf '%s\n' "$*" >> "$TEST_DIR/iptables"; case "$1" in -C|-D) return 1 ;; esac; }
    iptables-save() { echo saved >> "$TEST_DIR/iptables"; }
    print_success() { :; }
    ufw() { [ "$1" != status ] || echo "Status: inactive"; }
    configure_firewall_rules > /dev/null 2>&1 || fail "the firewall step failed"
    close_console_firewall_ports > /dev/null 2>&1 || fail "closing the console's ports failed"
    if [ -s "$TEST_DIR/iptables" ]; then
        fail "with ufw switched off, neodesk.sh wrote iptables rules: $(tr '
' ';' < "$TEST_DIR/iptables")"
    fi
    unset -f ufw
    firewall-cmd() { :; }
    configure_firewall_rules > /dev/null 2>&1 || fail "the firewall step failed"
    if [ -s "$TEST_DIR/iptables" ]; then
        fail "with firewalld switched off, neodesk.sh wrote iptables rules: $(tr '
' ';' < "$TEST_DIR/iptables")"
    fi
    unset -f firewall-cmd
    if ! command -v ufw >/dev/null 2>&1 && ! command -v firewall-cmd >/dev/null 2>&1; then
        configure_firewall_rules > /dev/null 2>&1 || fail "the firewall step failed"
        grep -q -- '-A INPUT -p tcp --dport 21116 -j ACCEPT' "$TEST_DIR/iptables"             || fail "without ufw and firewalld, iptables got no rules: $(tr '
' ';' < "$TEST_DIR/iptables" 2>/dev/null)"
    fi
    rm -rf "$TEST_DIR"
)

# L225: --pg-uri (or POSTGRESQL_URI with PostgreSQL chosen) is the
# database as given: the install asks no database question and sets up no
# PostgreSQL of its own, which made a new address and dropped the given
# one. Without an address it sets PostgreSQL up on this machine.
test_pg_uri_is_used_as_given() (
    load
    local uri='postgres://bd:Given-Pass@db.example:5433/desk?sslmode=require'
    menu_choose() { echo menu >> "$TEST_DIR/calls"; MENU_CHOICE=1; }
    install_postgresql() { echo install_postgresql >> "$TEST_DIR/calls"; }
    setup_postgresql_database() { echo setup_postgresql_database >> "$TEST_DIR/calls"; POSTGRESQL_URI=postgres://made-here; }
    AUTO_MODE=false USE_POSTGRESQL=true POSTGRESQL_URI="$uri"
    choose_database_type > /dev/null
    [ "$USE_POSTGRESQL" = true ] || fail "the database question dropped the given PostgreSQL address"
    prepare_postgresql > /dev/null || fail "the PostgreSQL step failed"
    [ ! -s "$TEST_DIR/calls" ] || fail "with an address given the install still ran: $(tr '\n' ' ' < "$TEST_DIR/calls")"
    [ "$POSTGRESQL_URI" = "$uri" ] || fail "the given address became $POSTGRESQL_URI"
    POSTGRESQL_URI=""
    prepare_postgresql > /dev/null || fail "the PostgreSQL step without an address failed"
    [ "$(tr '\n' ' ' < "$TEST_DIR/calls")" = "install_postgresql setup_postgresql_database " ] \
        || fail "without an address PostgreSQL was not set up here: $(tr '\n' ' ' < "$TEST_DIR/calls" 2>/dev/null)"
    rm -rf "$TEST_DIR"
)

# L76: a self-signed certificate keeps the client API port on HTTP, which
# RustDesk clients accept; the console gets HTTPS.
test_self_signed_keeps_the_client_api_on_http() (
    load
    command -v openssl >/dev/null || { echo "skipped: no openssl"; exit 0; }
    get_public_ip() { echo 203.0.113.7; }
    deploy_ssl_material_to_rustdesk_dir() { return 0; }
    print_success() { :; }
    printf 'HTTPS_ENABLED=false\nSSL_CERT_PATH=\nSSL_KEY_PATH=\nRUSTDESK_API_TLS=auto\n' > "$CONSOLE_PATH/.env"
    generate_ssl_certificates >/dev/null 2>&1 || fail "no certificate was made"
    grep -qx 'HTTPS_ENABLED=true' "$CONSOLE_PATH/.env" || fail "HTTPS is not on"
    grep -qx 'RUSTDESK_API_TLS=false' "$CONSOLE_PATH/.env" || fail "the client API port takes the self-signed certificate: $(grep RUSTDESK_API_TLS "$CONSOLE_PATH/.env")"

    # L66: a binary with the cert command makes the pair, no OpenSSL needed
    rm -rf "$RUSTDESK_PATH/ssl"
    cat > "$RUSTDESK_PATH/neodesk-server" <<'FAKE'
#!/bin/bash
# Stands in for the binary: cert --out DIR [--host NAME]... (the commands it has)
[ "$1" = cert ] || exit 2
printf '%s\n' "$*" > "$3/args"
printf 'crt\n' > "$3/neodesk.crt"
printf 'key\n' > "$3/neodesk.key"
FAKE
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    openssl() { echo "openssl was used" >> "$TEST_DIR/openssl"; command openssl "$@"; }
    generate_ssl_certificates >/dev/null 2>&1 || fail "the cert command made no certificate"
    [ ! -e "$TEST_DIR/openssl" ] || fail "OpenSSL made the certificate although the binary can"
    grep -q -- '--host 203.0.113.7' "$RUSTDESK_PATH/ssl/args" || fail "the cert command was not given the public address: $(cat "$RUSTDESK_PATH/ssl/args")"
    rm -rf "$TEST_DIR"
)

# L162: a port held by another program is named and left alone; only
# NeoDesk's own leftovers are stopped.
test_port_taken_by_another_program() (
    load
    command -v python3 >/dev/null && command -v ss >/dev/null || { echo "skipped: no python3 or ss"; exit 0; }
    printf 'SIGNAL_PORT=31116\nRELAY_PORT=31117\nCONSOLE_PORT=0\n' > "$CONSOLE_PATH/.env"
    python3 -m http.server 31116 --bind 127.0.0.1 >/dev/null 2>&1 &
    local other=$!
    local i
    for i in $(seq 1 50); do ss -ltnH "sport = :31116" | grep -q . && break; sleep 0.1; done
    local out
    kill_processes_holding_ports > "$TEST_DIR/out" 2>&1
    out=$(cat "$TEST_DIR/out")
    if ! kill -0 "$other" 2>/dev/null; then fail "the installer killed another program on port 31116"; fi
    kill "$other" 2>/dev/null; wait "$other" 2>/dev/null || true
    case "$out" in *31116*python3*) ;; *) fail "the port taken is not named with its program: $out" ;; esac
    [ -n "${FOREIGN_PORT_HOLDERS:-}" ] || fail "the install would go on with a port taken"
    rm -rf "$TEST_DIR"
)

# write_release DIR BRANCH: a release folder for BRANCH (main or dev) with
# two binaries, SHA256SUMS, and manifest.json as release-manifest writes it
# (json.MarshalIndent), its files out of order. RELEASE_COMMIT is the commit.
RELEASE_COMMIT=0123456789abcdef0123456789abcdef01234567
write_release() {
    local dir="$1" branch="$2" channel=stable amd arm
    [ "$branch" = dev ] && channel=development
    mkdir -p "$dir"
    [ -f "$dir/neodesk-server-linux-amd64" ] || printf 'the new amd64 server\n' > "$dir/neodesk-server-linux-amd64"
    printf 'the new arm64 server\n' > "$dir/neodesk-server-linux-arm64"
    amd=$(sha256sum "$dir/neodesk-server-linux-amd64" | cut -d' ' -f1)
    arm=$(sha256sum "$dir/neodesk-server-linux-arm64" | cut -d' ' -f1)
    cat > "$dir/manifest.json" <<JSON
{
  "schema_version": 1,
  "product": "neodesk-server",
  "version": "3.6.0",
  "channel": "$channel",
  "created": "2026-11-22T10:00:00Z",
  "owner": "neo-stk",
  "repo": "neodesk",
  "branch": "$branch",
  "sha": "$RELEASE_COMMIT",
  "files": [
    {
      "path": "neodesk-server-linux-arm64",
      "sha256": "$arm",
      "size": 21,
      "os": "linux",
      "arch": "arm64"
    },
    {
      "path": "neodesk-server-linux-amd64",
      "sha256": "$amd",
      "size": 21,
      "os": "linux",
      "arch": "amd64"
    }
  ]
}
JSON
    printf '%s  neodesk-server-linux-amd64\n%s  neodesk-server-linux-arm64\n' "$amd" "$arm" > "$dir/SHA256SUMS"
}

# sign_release DIR KEY BRANCH: manifest.sig with KEY over the text the
# release workflow signs (updater.CanonicalPayload), written out here.
sign_release() {
    local dir="$1" amd arm
    amd=$(sha256sum "$dir/neodesk-server-linux-amd64" | cut -d' ' -f1)
    arm=$(sha256sum "$dir/neodesk-server-linux-arm64" | cut -d' ' -f1)
    printf 'neodesk-update-manifest-v1\nowner=neo-stk\nrepo=neodesk\nbranch=%s\nsha=%s\nfiles=2\n%s  neodesk-server-linux-amd64\n%s  neodesk-server-linux-arm64\n' \
        "$3" "$RELEASE_COMMIT" "$amd" "$arm" > "$dir/.payload"
    openssl pkeyutl -sign -inkey "$2" -rawin -in "$dir/.payload" -out "$dir/.sig" 2>/dev/null || fail "openssl could not sign"
    { base64 -w0 "$dir/.sig"; echo; } > "$dir/manifest.sig"
    rm -f "$dir/.payload" "$dir/.sig"
}

# A152: a downloaded binary is installed only when the release's manifest
# carries a valid signature of the release key and names that binary for
# the channel. openssl checks it with the key in the script; one that
# cannot check ed25519 is said plainly, and the command line neodesk checks
# then (verify-release).
test_release_signature() (
    load
    if ! command -v openssl >/dev/null || ! openssl pkeyutl -help 2>&1 | grep -q -- -rawin; then
        echo "skipped: no OpenSSL 3"
        exit 0
    fi
    local rel="$TEST_DIR/release" asset=neodesk-server-linux-amd64 out rc
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/key.pem" 2>/dev/null
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/other.pem" 2>/dev/null
    RELEASE_PUBLIC_KEY_PEM=$(openssl pkey -in "$TEST_DIR/key.pem" -pubout 2>/dev/null)
    print_error() { echo "$1"; }
    print_success() { echo "$1"; }
    # check BRANCH: verify_release_files' status and output
    check() { rc=0; out=$(verify_release_files "$rel" "$asset" "$1" 2>&1) || rc=$?; }

    write_release "$rel" main
    sign_release "$rel" "$TEST_DIR/key.pem" main
    check main
    [ "$rc" = 0 ] || fail "a release signed with the release key was refused ($rc): $out"
    case "$out" in *openssl*) ;; *) fail "the check does not say openssl checked it: $out" ;; esac
    check dev
    [ "$rc" = 1 ] || fail "a stable release passed for the development channel ($rc): $out"

    printf 'another server\n' > "$rel/$asset"
    check main
    [ "$rc" = 1 ] || fail "a binary the manifest does not name passed ($rc): $out"
    rm -f "$rel/$asset"
    write_release "$rel" main
    sign_release "$rel" "$TEST_DIR/key.pem" main
    sed -i "s/$RELEASE_COMMIT/fedcba9876543210fedcba9876543210fedcba98/" "$rel/manifest.json"
    check main
    [ "$rc" = 1 ] || fail "a manifest changed after signing passed ($rc): $out"
    write_release "$rel" main
    sign_release "$rel" "$TEST_DIR/other.pem" main
    check main
    [ "$rc" = 1 ] || fail "a release signed with another key passed ($rc): $out"
    rm -f "$rel/manifest.sig"
    check main
    [ "$rc" = 1 ] || fail "a release without manifest.sig passed ($rc): $out"
    write_release "$rel" dev
    sign_release "$rel" "$TEST_DIR/key.pem" dev
    check dev
    [ "$rc" = 0 ] || fail "a development release signed with the release key was refused ($rc): $out"

    # OpenSSL 1.1 checks no ed25519 signature over raw data
    openssl() { if [ "$1 ${2:-}" = "pkeyutl -help" ]; then echo "Usage: pkeyutl [options] -in file -inkey file"; else echo "OpenSSL 1.1.1w  11 Sep 2023"; fi; }
    rc=0
    verify_release_files "$rel" "$asset" dev > "$TEST_DIR/out" 2>&1 || rc=$?
    unset -f openssl
    [ "$rc" = 2 ] || fail "an openssl without ed25519 gave $rc: $(cat "$TEST_DIR/out")"
    case "$RELEASE_CHECK_PROBLEM" in *"OpenSSL 1.1.1w"*) ;; *) fail "the reason names no OpenSSL version: $RELEASE_CHECK_PROBLEM" ;; esac

    # An openssl that knows the option and refuses ed25519 (FIPS mode) checks nothing
    openssl() { [ "$1 ${2:-}" != "pkeyutl -verify" ] || return 1; command openssl "$@"; }
    rc=0
    verify_release_files "$rel" "$asset" dev > "$TEST_DIR/out" 2>&1 || rc=$?
    unset -f openssl
    [ "$rc" = 2 ] || fail "an openssl that refuses ed25519 gave $rc: $(cat "$TEST_DIR/out")"
    case "$RELEASE_CHECK_PROBLEM" in *"refuses ed25519"*) ;; *) fail "the reason is: $RELEASE_CHECK_PROBLEM" ;; esac

    # Without OpenSSL 3 a binary with verify-release checks it, with the
    # release key it carries: the command line neodesk, when the release
    # neodesk-setup is of lists its SHA-256. The installed one is not asked.
    commands_in_test_dir
    mkdir -p "$TEST_DIR/bin" "$TEST_DIR/sbin"
    printf 'VERSION="4.3.4"\n' > "$MANAGER_COMMAND"
    cat > "$CLI_COMMAND" <<'FAKE'
#!/bin/sh
# Stands in for the binary: verify-release --sums FILE (the commands it has)
printf '%s\n' "$*" > "$(dirname "$0")/verify-args"
if [ -f "$(dirname "$0")/refuse" ]; then
    echo "neodesk-server verify-release: the signature of the manifest does not verify against the release key" >&2
    exit 1
fi
echo "verified: neodesk-server 3.6.0 (0123456), $7"
FAKE
    printf '#!/bin/sh\n# verify-release --sums FILE, --manifest FILE\necho asked > "%s/installed"\n' "$TEST_DIR" > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$CLI_COMMAND" "$RUSTDESK_PATH/neodesk-server"
    release_asset_name() { echo "$asset"; }
    fetch_release_file() {
        [ "$1/$2" = "https://github.com/neo-stk/neodesk/releases/download/v4.3.4/SHA256SUMS" ] || fail "asked for $1/$2"
        printf '%s  %s\n' "$listed" "$asset" > "$3"
    }
    old_openssl() { openssl_checks_releases() { RELEASE_CHECK_PROBLEM="OpenSSL 1.1.1w"; return 1; }; }
    sign_release "$rel" "$TEST_DIR/other.pem" dev
    check dev
    [ "$rc" = 1 ] || fail "with OpenSSL 3, openssl did not check the release ($rc): $out"
    old_openssl
    local listed
    listed=$(file_sum "$CLI_COMMAND")
    check dev
    [ "$rc" = 0 ] || fail "without OpenSSL 3 the command line did not check the release ($rc): $out"
    [ "$(cat "$TEST_DIR/bin/verify-args")" = "verify-release --manifest $rel/manifest.json --signature $rel/manifest.sig --name $asset $rel/$asset" ] \
        || fail "verify-release ran as: $(cat "$TEST_DIR/bin/verify-args")"
    case "$out" in *"$CLI_COMMAND"*"3.6.0"*) ;; *) fail "the check does not say who checked it: $out" ;; esac
    check main
    [ "$rc" = 1 ] || fail "the command line's check let another channel's release pass ($rc): $out"
    touch "$TEST_DIR/bin/refuse"
    check dev
    [ "$rc" = 1 ] || fail "a release the command line refused passed ($rc): $out"
    case "$out" in *"does not verify"*) ;; *) fail "the refusal does not say why: $out" ;; esac
    rm -f "$TEST_DIR/bin/refuse" "$TEST_DIR/bin/verify-args"
    listed=$(file_sum "$rel/$asset")
    check dev
    [ "$rc" = 2 ] && [ ! -e "$TEST_DIR/bin/verify-args" ] || fail "a command line its release does not list was asked ($rc): $out"
    verify_release_files "$rel" "$asset" dev >/dev/null 2>&1 || true
    case "$RELEASE_CHECK_PROBLEM" in *"$CLI_COMMAND can't stand in"*) ;; *) fail "the command line that was not accepted is not said: $RELEASE_CHECK_PROBLEM" ;; esac
    [ ! -e "$TEST_DIR/installed" ] || fail "another program than the command line checked the release"
    rm -rf "$TEST_DIR"
)

# The command line neodesk is a copy of a checked server binary: the
# installed one when this run put it in or a release's signed list has it,
# else the release's own. When no list can be checked, neodesk stays.
test_command_line_is_a_checked_binary() (
    load
    if ! command -v openssl >/dev/null || ! openssl pkeyutl -help 2>&1 | grep -q -- -rawin; then
        echo "skipped: no OpenSSL 3"
        exit 0
    fi
    print_warning() { echo "$1"; }
    MANAGER_COMMAND="$TEST_DIR/sbin/neodesk-setup"
    OLD_MANAGER_COMMAND="$TEST_DIR/sbin/neodesk"
    CLI_COMMAND="$TEST_DIR/bin/neodesk"
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/key.pem" 2>/dev/null
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/other.pem" 2>/dev/null
    RELEASE_PUBLIC_KEY_PEM=$(openssl pkey -in "$TEST_DIR/key.pem" -pubout 2>/dev/null)
    local rel="$TEST_DIR/releases/v4.3.4" bin="$RUSTDESK_PATH/neodesk-server" out tag
    VERSION=4.3.4
    release_asset_name() { echo neodesk-server-linux-amd64; }
    fetch_release_file() {
        case "$1" in "https://github.com/neo-stk/neodesk/releases/download/"*) ;; *) fail "asked $1" ;; esac
        echo "${1##*/}/$2" >> "$TEST_DIR/fetched"
        if [ -f "$TEST_DIR/releases/${1##*/}/$2" ]; then cp "$TEST_DIR/releases/${1##*/}/$2" "$3"; echo 200; else echo 404; fi
    }
    # server FILE VERSION TEXT: a binary whose command line hands over
    server() { printf '#!/bin/sh\n# neodesk-setup, %s\necho neodesk-server %s\n' "$3" "$2" > "$1"; chmod 755 "$1"; }
    # sign TAG KEY: the release's SHA256SUMS, signed with KEY
    sign() {
        (cd "$TEST_DIR/releases/$1" && sha256sum neodesk-server-linux-amd64 > SHA256SUMS)
        { printf 'neodesk-release-files-v1\n'; cat "$TEST_DIR/releases/$1/SHA256SUMS"; } > "$TEST_DIR/payload"
        openssl pkeyutl -sign -inkey "$2" -rawin -in "$TEST_DIR/payload" | base64 -w0 > "$TEST_DIR/releases/$1/SHA256SUMS.sig"
    }
    # place: neodesk before the run is another one
    place() { mkdir -p "$TEST_DIR/bin"; server "$CLI_COMMAND" 1.0.0 another; : > "$TEST_DIR/fetched"; out=$(install_manager_command 2>&1); }
    # is_from TAG WHAT: the command line is that release's file, open to all
    is_from() {
        cmp -s "$CLI_COMMAND" "$TEST_DIR/releases/$1/neodesk-server-linux-amd64" || fail "$2: the command line is not the one of $1: $out"
        [ "$(stat -c %a "$CLI_COMMAND")" = 755 ] || fail "$2: the command line has mode $(stat -c %a "$CLI_COMMAND")"
    }

    for tag in v4.0.0 v4.3.4 v4.4.0; do
        mkdir -p "$TEST_DIR/releases/$tag"
        server "$TEST_DIR/releases/$tag/neodesk-server-linux-amd64" "${tag#v}" "the release's"
        sign "$tag" "$TEST_DIR/key.pem"
    done
    cp -p "$rel/neodesk-server-linux-amd64" "$bin"
    place
    is_from v4.3.4 "the installed binary of a release"
    if grep -q neodesk-server-linux "$TEST_DIR/fetched"; then fail "a listed binary was downloaded again"; fi
    cp -p "$TEST_DIR/releases/v4.4.0/neodesk-server-linux-amd64" "$bin"
    place
    is_from v4.4.0 "an installed binary newer than the installer"
    # Never a release older than the installer, whatever .env names
    printf 'UPDATE_GITHUB_OWNER=another\n' > "$CONSOLE_PATH/.env"
    cp -p "$TEST_DIR/releases/v4.0.0/neodesk-server-linux-amd64" "$bin"
    place
    is_from v4.3.4 "an installed binary older than the installer"
    CHECKED_SERVER_SUM=$(file_sum "$bin") STAGED_SERVER_VERSION="neodesk-server 4.0.0"
    place
    is_from v4.3.4 "an older one this run put in"

    # The installer of a pre-release: the full release it put in, and that one
    # again in a later run. An older binary somebody else put there is none
    CHECKED_SERVER_SUM="" STAGED_SERVER_VERSION=""
    mkdir -p "$TEST_DIR/releases/v4.4.0-rc.1" "$TEST_DIR/releases/v4.3.0"
    server "$TEST_DIR/releases/v4.4.0-rc.1/neodesk-server-linux-amd64" 4.4.0-rc.1 "the candidate's"
    server "$TEST_DIR/releases/v4.3.0/neodesk-server-linux-amd64" 4.3.0 "an old one's"
    sign v4.4.0-rc.1 "$TEST_DIR/key.pem"
    sign v4.3.0 "$TEST_DIR/key.pem"
    VERSION=4.4.0-rc.1
    cp -p "$rel/neodesk-server-linux-amd64" "$bin"
    place
    is_from v4.4.0-rc.1 "a pre-release's installer beside a binary it did not put in"
    CHECKED_SERVER_SUM=$(file_sum "$bin") STAGED_SERVER_VERSION="neodesk-server 4.3.4"
    place
    is_from v4.3.4 "the full release a pre-release's installer put in"
    CHECKED_SERVER_SUM="" STAGED_SERVER_VERSION=""
    out=$(install_manager_command 2>&1)
    is_from v4.3.4 "a later run of that installer"
    cp -p "$TEST_DIR/releases/v4.3.0/neodesk-server-linux-amd64" "$bin"
    out=$(install_manager_command 2>&1)
    is_from v4.4.0-rc.1 "an old release somebody else put in the server's place"
    # The same file that says it is an older release
    cp -p "$rel/neodesk-server-linux-amd64" "$bin"
    cp -p "$bin" "$CLI_COMMAND"
    out=$(installed_version() { echo "neodesk-server 4.3.0"; }; install_manager_command 2>&1)
    is_from v4.4.0-rc.1 "a file whose version is another release's"
    # Put in without a release behind it, or with a list signed by another key
    server "$bin" 4.3.4 "in no list"
    CHECKED_SERVER_SUM=$(file_sum "$bin") STAGED_SERVER_VERSION="neodesk-server 4.3.4"
    place
    is_from v4.4.0-rc.1 "a full release's version on a binary in no list"
    cp -p "$rel/neodesk-server-linux-amd64" "$bin"
    sign v4.3.4 "$TEST_DIR/other.pem"
    CHECKED_SERVER_SUM=$(file_sum "$bin")
    place
    is_from v4.4.0-rc.1 "a full release signed with another key"
    sign v4.3.4 "$TEST_DIR/key.pem"
    VERSION=4.3.4 CHECKED_SERVER_SUM="" STAGED_SERVER_VERSION=""

    server "$bin" 4.3.4 "in no list"
    CHECKED_SERVER_SUM="" STAGED_SERVER_VERSION=""
    place
    is_from v4.3.4 "beside a binary in no list"
    CHECKED_SERVER_SUM=$(file_sum "$bin") STAGED_SERVER_VERSION="neodesk-server 4.3.4"
    place
    cmp -s "$CLI_COMMAND" "$bin" || fail "the binary this run put in is not the command line: $out"
    CHECKED_SERVER_SUM="" STAGED_SERVER_VERSION=""

    sign v4.3.4 "$TEST_DIR/other.pem"
    place
    grep -q another "$CLI_COMMAND" || fail "a list signed with another key changed the command line"
    case "$out" in *"$CLI_COMMAND stays as it is"*) ;; *) fail "the command line that stays is not said: $out" ;; esac
    [ -z "$(find "$TEST_DIR/bin" -name '.neodesk*')" ] || fail "something is left beside the command line: $(ls -A "$TEST_DIR/bin")"

    # Without OpenSSL 3 the list of this installer's own release counts by HTTPS
    openssl_checks_releases() { RELEASE_CHECK_PROBLEM="OpenSSL 1.1.1w"; return 1; }
    place
    is_from v4.3.4 "without OpenSSL 3"
    case "$out" in *"SHA-256 over HTTPS only"*) ;; *) fail "the check without a signature is not said: $out" ;; esac
    rm -rf "$TEST_DIR"
)

# load_compare: load with the real comparison of the installed binary, and
# a release v4.3.4 whose list the test signs.
load_compare() {
    load
    # shellcheck disable=SC1091
    eval "$(set --; source "$SCRIPT_ROOT/install/neodesk.sh"; declare -f compare_installed_binary)"
    print_warning() { echo "$1"; }
    print_info() { echo "$1"; }
    print_error() { echo "$1"; }
    print_step() { :; }
    print_success() { :; }
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/key.pem" 2>/dev/null
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/other.pem" 2>/dev/null
    RELEASE_PUBLIC_KEY_PEM=$(openssl pkey -in "$TEST_DIR/key.pem" -pubout 2>/dev/null)
    unset UPDATE_GITHUB_OWNER_GIVEN UPDATE_GITHUB_REPO_GIVEN UPDATE_GITHUB_BRANCH_GIVEN RELEASE_BASE_URL
    UPDATE_GITHUB_OWNER=neo-stk UPDATE_GITHUB_REPO=neodesk UPDATE_GITHUB_BRANCH=main
    REL="$TEST_DIR/releases"
    BIN="$RUSTDESK_PATH/neodesk-server"
    release_asset_name() { echo neodesk-server-linux-amd64; }
    latest_release_tag() { echo v4.3.4; }
    fetch_release_file() {
        local from="$REL/${1##*/}/$2"
        echo "$1/$2" >> "$TEST_DIR/fetched"
        [ ! -e "$TEST_DIR/offline" ] || { echo 000; return 0; }
        if [ -f "$from" ]; then cp "$from" "$3"; echo 200; else echo 404; fi
    }
}

# release TAG VERSION KEY: a release with its binary, its list signed with KEY
release() {
    mkdir -p "$REL/$1"
    printf '#!/bin/sh\n# upgrade-env --from FILE; verify-release --manifest FILE; %s\necho "neodesk-server %s (built 2026-12-26T00:00:00Z, commit abc)"\n' "$1" "$2" > "$REL/$1/neodesk-server-linux-amd64"
    echo sig > "$REL/$1/manifest.sig"
    chmod 755 "$REL/$1/neodesk-server-linux-amd64"
    sign_files "$1" "$3"
}

# sign_files TAG KEY: SHA256SUMS of the release's files and its signature
sign_files() {
    (cd "$REL/$1" && rm -f SHA256SUMS* && sha256sum -- * > "$TEST_DIR/sums" && mv "$TEST_DIR/sums" SHA256SUMS)
    { printf 'neodesk-release-files-v1\n'; cat "$REL/$1/SHA256SUMS"; } > "$TEST_DIR/payload"
    openssl pkeyutl -sign -inkey "$2" -rawin -in "$TEST_DIR/payload" | base64 -w0 > "$REL/$1/SHA256SUMS.sig"
}

# The installed binary is compared with the signed list of the release it
# names. Only one that differs from it is another file; where there is
# nothing to compare with, a warning says why.
test_installed_binary_is_compared_with_its_release() (
    if ! command -v openssl >/dev/null || ! openssl pkeyutl -help 2>&1 | grep -q -- -rawin; then
        echo "skipped: no OpenSSL 3"
        exit 0
    fi
    load_compare
    local out rc
    # compared WANT TEXT WHAT: the comparison returns WANT and says TEXT (nothing when empty)
    compared() {
        : > "$TEST_DIR/fetched"
        rc=0
        out=$(compare_installed_binary "$(file_sum "$BIN")") || rc=$?
        [ "$rc" = "$1" ] || fail "$3: returned $rc: $out"
        case "$out" in *"$2"*) ;; *) fail "$3: says: $out" ;; esac
        [ -n "$2" ] || [ -z "$out" ] || fail "$3: says: $out"
        case "$1 $out" in "0 "|"1 "*|*"Repair installation, Repair binaries"*) ;; *) fail "$3: does not say what to do: $out" ;; esac
    }
    # other LINE: another file that answers LINE to -version
    other() { printf '#!/bin/sh\necho "%s"\n' "$1" > "$BIN"; chmod 755 "$BIN"; rm -f "$KNOWN_BINARIES"; }
    release v4.3.4 4.3.4 "$TEST_DIR/key.pem"
    release dev 4.3.5-dev.9 "$TEST_DIR/key.pem"

    cp -p "$REL/v4.3.4/neodesk-server-linux-amd64" "$BIN"
    compared 0 "" "the release's file"
    if grep -q neodesk-server-linux "$TEST_DIR/fetched"; then fail "the release's binary was downloaded to compare"; fi
    compared 0 "" "the release's file a second time"
    [ ! -s "$TEST_DIR/fetched" ] || fail "a known binary was looked up again"

    other "neodesk-server 4.3.4 (built 2026-12-26T00:00:00Z, commit abc)"
    compared 1 "is not the file of the release it names (4.3.4)" "another file"
    other ""
    compared 0 "gives no version" "a file without a version"
    printf '#!/bin/sh\necho "neodesk-server 4.3.4 (built 2026-12-26T00:00:00Z, commit abc)"\nexit 3\n' > "$BIN"
    compared 0 "ends with an error" "a file that ends with an error"

    other "neodesk-server 4.3.4 (built unknown, commit abc)"
    compared 0 "built from source" "a build from source"
    other "neodesk-server 4.3.5-dev.8 (built 2026-12-26T00:00:00Z, commit abc)"
    compared 0 "development channel" "an older development build"
    cp -p "$REL/dev/neodesk-server-linux-amd64" "$BIN"
    compared 0 "" "the newest development build"
    other "neodesk-server 4.3.4 (built 2026-12-26T00:00:00Z, commit abc)"
    printf 'UPDATE_GITHUB_BRANCH=dev\n' > "$CONSOLE_PATH/.env"
    compared 0 "development channel" "a build of the development channel at a release"
    rm -f "$CONSOLE_PATH/.env"
    UPDATE_GITHUB_BRANCH=main
    other "neodesk-server 9.9.9 (built 2026-12-26T00:00:00Z, commit abc)"
    compared 0 "there is no release v9.9.9" "a version without a release"

    other "neodesk-server 4.3.4 (built 2026-12-26T00:00:00Z, commit abc)"
    touch "$TEST_DIR/offline"
    compared 0 "GitHub gave no list" "a machine without a network"
    rm -f "$TEST_DIR/offline"
    release_asset_name() { echo neodesk-server-linux-armv7; }
    compared 0 "has no neodesk-server-linux-armv7" "a release without this architecture"
    release_asset_name() { echo neodesk-server-linux-amd64; }
    sign_files v4.3.4 "$TEST_DIR/other.pem"
    compared 0 "not signed with the release key" "a list signed with another key"
    remember_binary "$(file_sum "$BIN")"
    compared 0 "" "a binary the installer put in"

    # What goes in is the project's newest release, whatever .env names
    release v4.3.4 4.3.4 "$TEST_DIR/key.pem"
    other "neodesk-server 4.3.4 (built 2026-12-26T00:00:00Z, commit abc)"
    printf 'UPDATE_GITHUB_OWNER=another\n' > "$CONSOLE_PATH/.env"
    compare_installed_binary "$(file_sum "$BIN")" > /dev/null && fail "another file than the release's went on"
    [ "${RELEASE_BASE_URL:-}" = https://github.com/neo-stk/neodesk/releases/latest/download ] || fail "the release to put in is ${RELEASE_BASE_URL:-from .env}"
    rm -f "$CONSOLE_PATH/.env"
    unset RELEASE_BASE_URL
    # A release newer than the newest stable one stays the release to put in
    release v4.4.0-rc.1 4.4.0-rc.1 "$TEST_DIR/key.pem"
    other "neodesk-server 4.4.0-rc.1 (built 2026-12-26T00:00:00Z, commit abc)"
    compare_installed_binary "$(file_sum "$BIN")" > /dev/null && fail "another file than the release candidate's went on"
    [ "${RELEASE_BASE_URL:-}" = https://github.com/neo-stk/neodesk/releases/download/v4.4.0-rc.1 ] || fail "the release to put in is ${RELEASE_BASE_URL:-the newest}"
    rm -rf "$TEST_DIR"
)

# An update and a repair put the release in place of a binary that is not
# its file, without another word from that binary; the release makes the
# backup, and the file stays aside.
test_other_binary_makes_way_for_the_release() (
    if ! command -v openssl >/dev/null || ! openssl pkeyutl -help 2>&1 | grep -q -- -rawin; then
        echo "skipped: no OpenSSL 3"
        exit 0
    fi
    load_compare
    local out
    release v4.3.4 4.3.4 "$TEST_DIR/key.pem"
    obtain_server_binary() {
        STAGED_SERVER_DIR=$(mktemp -d "$TEST_DIR/staged.XXXXXX")
        STAGED_SERVER_BINARY="$STAGED_SERVER_DIR/neodesk-server"
        cp -p "$REL/v4.3.4/neodesk-server-linux-amd64" "$STAGED_SERVER_BINARY"
    }
    # The backup comes before the release goes in, and the release makes it
    do_backup_silent() { file_sum "$(server_binary_path)" > "$TEST_DIR/backed-up-by"; file_sum "$BIN" >> "$TEST_DIR/backed-up-by"; }
    local want
    merge_console_env() { :; }
    maybe_update_services() { :; }
    install_manager_command() { :; }
    note_console_port_move() { :; }
    graceful_stop_services() { :; }
    wait_for_service_stop() { :; }
    systemctl() { return 1; }
    verify_go_install() { :; }
    start_services_with_verification() { :; }
    other() {
        printf '#!/bin/sh\n# upgrade-env --from FILE; verify-release --manifest FILE\necho "$1" >> "%s/asked"\n[ "$1" = -version ] || { echo "Already up to date"; exit 0; }\necho "neodesk-server 4.3.4 (built 2026-12-26T00:00:00Z, commit abc)"\n' "$TEST_DIR" > "$BIN"
        chmod 755 "$BIN"
        rm -f "$BIN.replaced" "$TEST_DIR/asked"
        cp "$BIN" "$TEST_DIR/other"
    }
    # replaced WHAT: the release is in, the file is aside and was asked its version only
    replaced() {
        cmp -s "$BIN" "$REL/v4.3.4/neodesk-server-linux-amd64" || fail "$1 left the other binary in place: $out"
        cmp -s "$BIN.replaced" "$TEST_DIR/other" || fail "$1 did not keep the file"
        [ "$(sort -u "$TEST_DIR/asked")" = -version ] || fail "$1 asked it for: $(cat "$TEST_DIR/asked")"
    }
    other
    want=$(file_sum "$REL/v4.3.4/neodesk-server-linux-amd64"; file_sum "$BIN")
    printf 'an older one\n' > "$BIN.prev"
    # Without a backup nothing changes
    out=$(do_backup_silent() { return 1; }; systemctl() { fail "the update went on without a backup: systemctl $*"; }; update_go_install 2>&1) \
        && fail "an update without a backup reported success: $out"
    case "$out" in *"Nothing was updated: the backup before the update failed"*"Repair binaries"*) ;; *) fail "the update does not say why it stopped and what to do: $out" ;; esac
    cmp -s "$BIN" "$TEST_DIR/other" && [ ! -e "$BIN.release" ] && [ ! -e "$BIN.replaced" ] || fail "an update without a backup changed the server's folder"
    # A folder that has the name of the release's copy is not in the way
    mkdir "$BIN.release" && touch "$BIN.release/x"
    out=$(update_go_install 2>&1) || fail "the update failed: $out"
    replaced "the update"
    [ "$(cat "$TEST_DIR/backed-up-by")" = "$want" ] || fail "the update's backup was not made by the release before it went in"
    [ ! -e "$BIN.release" ] || fail "the update left the release beside the binary"
    # A release that does not start is not followed by the other file
    other
    if out=$(verify_go_install() { return 1; }; update_go_install 2>&1); then fail "an update that did not come up reported success"; fi
    cmp -s "$BIN" "$REL/v4.3.4/neodesk-server-linux-amd64" || fail "another binary came back"

    print_header() { :; }
    print_status() { :; }
    detect_installation() { :; }
    check_management_capabilities() { :; }
    preserve_database_config() { :; }
    repair_permissions() { touch "$TEST_DIR/repaired"; }
    menu_choose() { MENU_CHOICE=4; }
    other
    want=$(file_sum "$REL/v4.3.4/neodesk-server-linux-amd64"; file_sum "$BIN")
    out=$(do_repair 2>&1 < /dev/null) || fail "the repair failed: $out"
    replaced "the repair"
    [ "$(cat "$TEST_DIR/backed-up-by")" = "$want" ] || fail "the backup was not made by the release before it went in"
    [ ! -e "$BIN.release" ] || fail "the repair left the release beside the binary"
    [ -e "$TEST_DIR/repaired" ] || fail "the repair that was chosen did not run"
    # On a terminal it asks first
    has_terminal() { return 0; }
    confirm() { echo "asked: $1"; return "$answer"; }
    local answer=1
    other
    out=$(do_repair 2>&1 < /dev/null)
    cmp -s "$BIN" "$TEST_DIR/other" || fail "a no replaced the binary: $out"
    case "$out" in *"asked: Put the newest release in"*) ;; *) fail "the repair did not ask: $out" ;; esac
    answer=0
    out=$(do_repair 2>&1 < /dev/null)
    replaced "a yes at the repair"
    # Repair binaries compares nothing
    menu_choose() { MENU_CHOICE=1; }
    printf '#!/bin/sh\necho "neodesk-server 4.3.4 (built unknown)"\n' > "$BIN"
    out=$(do_repair 2>&1 < /dev/null)
    cmp -s "$BIN" "$REL/v4.3.4/neodesk-server-linux-amd64" || fail "Repair binaries left the other binary in place: $out"
    case "$out" in *compared*) fail "Repair binaries compared: $out" ;; esac
    # and takes NeoDesk's own release unless the other repository is confirmed
    printf 'UPDATE_GITHUB_OWNER=another\n' > "$CONSOLE_PATH/.env"
    FROM_DIR="" SERVER_BINARY_FILE="" FROM_SOURCE=false
    for answer in 1 0; do
        out=$(obtain_server_binary() { echo "from ${RELEASE_BASE_URL:-.env}"; return 1; }; repair_binaries 2>&1) && fail "a repair without a release went on"
        case "$answer $out" in
            "1 "*"asked: "*another/neodesk*"from https://github.com/neo-stk/neodesk/releases/latest/download"*|"0 "*"asked: "*another/neodesk*"from .env"*) ;;
            *) fail "with another repository in .env: $out" ;;
        esac
    done
    rm -f "$CONSOLE_PATH/.env"
    menu_choose() { MENU_CHOICE=4; }
    # What the installer put in itself stays
    other
    remember_binary "$(file_sum "$BIN")"
    out=$(do_repair 2>&1 < /dev/null)
    cmp -s "$BIN" "$TEST_DIR/other" || fail "a binary the installer put in was replaced: $out"
    rm -rf "$TEST_DIR"
)

# neodesk-setup and neodesk are placed after an update that failed too.
test_failed_update_places_the_commands() (
    load
    print_header() { :; }
    print_error() { :; }
    detect_installation() { INSTALL_STATUS=complete; }
    preserve_database_config() { :; }
    hand_over_update() { :; }
    update_go_install() { return 1; }
    install_manager_command() { touch "$TEST_DIR/placed"; }
    AUTO_MODE=true
    if do_update > /dev/null; then fail "a failed update reported success"; fi
    [ -e "$TEST_DIR/placed" ] || fail "the commands were not placed after the failed update"
    rm -rf "$TEST_DIR"
)

# Every command of the installed binary runs as the service account, which
# the binary belongs to.
test_server_binary_runs_as_the_service_account() (
    load
    as_marked
    print_step() { :; }
    print_success() { :; }
    print_warning() { :; }
    BACKUP_DIR="$TEST_DIR/backups"
    DB_PATH="$RUSTDESK_PATH/db_v2.sqlite3"
    printf 'x' > "$DB_PATH"
    cat > "$RUSTDESK_PATH/neodesk-server" <<FAKE
#!/bin/bash
# upgrade-env --from FILE, backup [--out DIR], cert --out DIR, migrate -mode sqlite2pg, verify-release --manifest FILE, --no-restart-hint
printf '%s %s\n' "\${AS_SERVICE:-root}" "\$1" >> "$TEST_DIR/ran"
case "\$1" in
    -version) echo "neodesk-server 4.3.4" ;;
    env) touch "\$4"; echo '{"success":true}' ;;
    cert) touch "\$3/neodesk.crt" "\$3/neodesk.key" ;;
    backup) touch "\$3/a.zip"; echo "\$3/a.zip" ;;
    update) echo "Already up to date" ;;
esac
FAKE
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    curl() { :; }
    latest_release_tag() { :; }
    get_public_ip() { echo 203.0.113.7; }
    systemctl() { :; }
    verify_go_install() { :; }
    install_manager_command() { installer_release_base >/dev/null; }
    printf '[Service]\nEnvironment=NEODESK_SUPERVISOR=systemd\nExecStart=%s -mode all\n' "$RUSTDESK_PATH/neodesk-server" > "$SERVER_UNIT"
    USE_POSTGRESQL=false
    generate_ssl_certificates >/dev/null 2>&1 || fail "the certificate failed"
    merge_console_env true || fail "the settings failed"
    do_backup_silent
    server_migrate -mode backup -src "$DB_PATH"
    find_binary_release "$DB_PATH" || true
    update_go_install >/dev/null || fail "the update failed"
    local command
    for command in -version env upgrade-env cert backup migrate update; do
        grep -qx "1 $command" "$TEST_DIR/ran" || fail "$command did not run: $(cat "$TEST_DIR/ran")"
    done
    if grep '^root ' "$TEST_DIR/ran"; then fail "a command of the installed binary did not run as the service account"; fi
    rm -rf "$TEST_DIR"
)

# A machine that can't run programs as the service account, or not in the
# server's folder, keeps everything as it is.
test_nothing_changes_without_the_service_account() (
    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    TEST_DIR=$(mktemp -d)
    RUSTDESK_PATH="$TEST_DIR/server"
    CONSOLE_PATH="$TEST_DIR/console"
    LOG_FILE=/dev/null
    ensure_service_user() { :; }
    own_by_service_user() { touch "$TEST_DIR/changed"; }
    set_server_folder_permissions() { touch "$TEST_DIR/changed"; }
    mkdir -p "$RUSTDESK_PATH" "$CONSOLE_PATH"
    local out
    findmnt() { echo rw,nosuid,noexec; }
    out=$(prepare_service_account 2>&1) && fail "a folder mounted noexec went on"
    case "$out" in *noexec*"Nothing was changed"*) ;; *) fail "the noexec folder is not said: $out" ;; esac
    findmnt() { echo rw,relatime; }
    out=$(command() { [ "${2:-}" != runuser ] && [ "${2:-}" != setpriv ] && builtin command "$@"; }; prepare_service_account 2>&1) \
        && fail "a machine without runuser went on"
    case "$out" in *util-linux*"Nothing was changed"*|*"Nothing was changed"*util-linux*) ;; *) fail "the missing runuser is not said: $out" ;; esac
    out=$(run_as_service_user() { "$@" || true; }; prepare_service_account 2>&1) && fail "a machine that loses the exit status went on"
    case "$out" in *"exit status"*"Nothing was changed"*) ;; *) fail "the lost exit status is not said: $out" ;; esac
    [ ! -e "$TEST_DIR/changed" ] || fail "something changed before the check"
    prepare_service_account || fail "a machine that has all of it was refused"
    [ -e "$TEST_DIR/changed" ] || fail "the folders were not handed to the service account"
    rm -rf "$TEST_DIR"
)

# A program run as the service account is waited for, gives its exit status
# and output back and has no terminal, with a setsid that has -w and with an
# older one (util-linux 2.23).
test_service_account_programs_are_waited_for() (
    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    TEST_DIR=$(mktemp -d)
    local form rc out real forms="with without"
    real=$(command -v setsid)
    setsid -w true 2>/dev/null || forms=without
    # Stand-ins for root and runuser; setsid is the real one
    id() { [ "$1" != -u ] || echo 0; }
    mkdir -p "$TEST_DIR/with" "$TEST_DIR/without"
    printf '#!/bin/sh\nshift 3\nexec "$@"\n' > "$TEST_DIR/with/runuser"
    cp "$TEST_DIR/with/runuser" "$TEST_DIR/without/runuser"
    printf '#!/bin/sh\necho "$1" >> "%s/forms"\nexec %s "$@"\n' "$TEST_DIR" "$real" > "$TEST_DIR/with/setsid"
    printf '#!/bin/sh\n[ "$1" != -w ] || { echo "invalid option" >&2; exit 1; }\necho "$1" >> "%s/forms"\nexec %s "$@"\n' "$TEST_DIR" "$real" > "$TEST_DIR/without/setsid"
    chmod +x "$TEST_DIR"/with*/*
    for form in $forms; do
        rm -f "$TEST_DIR/forms"
        PATH="$TEST_DIR/$form:$PATH"
        for want in 0 3 143; do
            rc=0
            if [ "$want" = 143 ]; then out='kill -TERM $$'; else out="exit $want"; fi
            run_as_service_user sh -c "$out" || rc=$?
            [ "$rc" = "$want" ] || fail "$form -w: $out gave $rc"
        done
        rc=0
        out=$(echo in | run_as_service_user sh -c 'read -r x; sleep 1; echo "$x out"; [ "$(ps -o sid= -p $$ | tr -d " ")" != "$1" ] || echo same; exit 5' sh "$(ps -o sid= -p $$ | tr -d ' ')") || rc=$?
        [ "$rc $out" = "5 in out" ] || fail "$form -w: a program of a second gave $rc: $out"
        [ "$(sort -u "$TEST_DIR/forms" | tail -n 1)" = "$([ "$form" = with ] && echo -w || echo runuser)" ] || fail "$form -w ran as: $(sort -u "$TEST_DIR/forms")"
    done
    rm -rf "$TEST_DIR"
)

# What the installer writes into the server's folders it writes as the
# service account, and a name there is replaced, never written through.
# Root's own files (a relay node's settings, the admin's sign-in) stay so.
test_files_are_written_as_the_service_account() (
    load
    as_marked
    print_success() { :; }
    print_step() { :; }
    local real_sh ran="$TEST_DIR/ran" f
    # sh and tar say who ran them
    mkdir -p "$TEST_DIR/stub"
    real_sh=$(command -v sh)
    printf '#!%s\necho "${AS_SERVICE:-root}" >> "%s"\nexec %s "$@"\n' "$real_sh" "$ran" "$real_sh" > "$TEST_DIR/stub/sh"
    chmod +x "$TEST_DIR/stub/sh"
    PATH="$TEST_DIR/stub:$PATH"
    printf 'PORT=1\n' > "$CONSOLE_PATH/.env"
    _upsert_env_line "$CONSOLE_PATH/.env" PORT 'a\n|b'  2>/dev/null || true
    _upsert_env_line "$CONSOLE_PATH/.env" HOST 'c:\new'
    grep -qxF 'HOST=c:\new' "$CONSOLE_PATH/.env" || fail "a value changed on its way: $(cat "$CONSOLE_PATH/.env")"
    _remove_env_line "$CONSOLE_PATH/.env" HOST
    use_database_in_env postgres 'postgres://u:p&|@h/db'
    grep -qF 'postgres://u:p&|@h/db' "$CONSOLE_PATH/.env" || fail "the database did not reach .env: $(cat "$CONSOLE_PATH/.env")"
    if grep root "$ran"; then fail ".env was not written as the service account"; fi
    : > "$ran"
    NODE_ENV_FILE="$TEST_DIR/node.env"
    _upsert_env_line "$NODE_ENV_FILE" MODE node
    [ "$(cat "$ran")" = root ] && grep -qx MODE=node "$NODE_ENV_FILE" || fail "a relay node's settings were not written as root"

    # Links and files that have the names already
    local kept="$TEST_DIR/kept"
    STAGED_SERVER_BINARY="$TEST_DIR/staged"
    printf 'new server\n' > "$STAGED_SERVER_BINARY"
    printf 'cert\n' > "$TEST_DIR/cert"
    printf 'key\n' > "$TEST_DIR/key"
    printf 'old server\n' > "$RUSTDESK_PATH/neodesk-server"
    mkdir -p "$RUSTDESK_PATH/ssl"
    printf 'kept\n' > "$kept"
    chmod 644 "$kept"
    ln -s "$kept" "$RUSTDESK_PATH/neodesk-server.prev"
    install_staged_binary || fail "the binary was not installed"
    for f in .api_key .admin_credentials ssl/neodesk.crt ssl/neodesk.key; do ln -s "$kept" "$RUSTDESK_PATH/$f"; done
    printf 'api\n' | put_service_file "$RUSTDESK_PATH/.api_key" 600
    save_admin_credentials "$RUSTDESK_PATH/.admin_credentials" secret test
    deploy_ssl_material_to_rustdesk_dir "$TEST_DIR/cert" "$TEST_DIR/key" || fail "the certificate was not put in"
    # The same name twice: a link becomes a file with what the account reads there
    ln -sf "$TEST_DIR/key" "$RUSTDESK_PATH/ssl/neodesk.key"
    deploy_ssl_material_to_rustdesk_dir "$RUSTDESK_PATH/ssl/neodesk.crt" "$RUSTDESK_PATH/ssl/neodesk.key" || fail "a certificate made in place was refused"
    [ ! -L "$RUSTDESK_PATH/ssl/neodesk.key" ] || fail "the key is still a link"
    [ "$(cat "$kept") $(stat -c %a "$kept")" = "kept 644" ] || fail "the file behind the links changed: $(ls -l "$kept"; cat "$kept")"
    [ "$(cat "$RUSTDESK_PATH/neodesk-server" "$RUSTDESK_PATH/neodesk-server.prev" "$RUSTDESK_PATH/.api_key" "$RUSTDESK_PATH/ssl/neodesk.key" | tr '\n' ,)" = "new server,old server,api,key," ] \
        || fail "the files are not the ones written"
    for f in .api_key .admin_credentials; do
        [ "$(stat -c %a "$RUSTDESK_PATH/$f")" = 600 ] && [ ! -L "$RUSTDESK_PATH/$f" ] || fail "$f: $(ls -l "$RUSTDESK_PATH/$f")"
    done
    rm -rf "$TEST_DIR"
)

# Each entry of the server's folder is handed over under its whole name. A
# settings file and a file for the account that are below its folders are
# read as the account.
test_names_from_the_servers_folders() (
    load
    local got
    own_by_service_user() { for got in "$@"; do case "$got" in "$RUSTDESK_PATH"/*) ;; *) fail "handed over: $got" ;; esac; done; }
    touch "$RUSTDESK_PATH/a"$'\n'"b"
    set_server_folder_permissions
    mkdir -p "$TEST_DIR/elsewhere" "$RUSTDESK_PATH/own"
    printf 'cert\n' | tee "$TEST_DIR/elsewhere/x.pem" > "$RUSTDESK_PATH/own/x.pem"
    ln -s "$TEST_DIR/elsewhere" "$RUSTDESK_PATH/given"
    ln -s "$RUSTDESK_PATH/own" "$TEST_DIR/into"
    run_as_service_user() { echo "account"; }
    printf 'PORT=1\n' > "$TEST_DIR/other"
    printf 'PORT=2\n' > "$CONSOLE_PATH/.env"
    [ "$(env_file_value "$CONSOLE_PATH/.env" PORT)" = 2 ] || fail "the settings were not read"
    ln -sf "$TEST_DIR/other" "$CONSOLE_PATH/.env"
    [ "$(run_as_service_user() { echo PORT=account; }; env_file_value "$CONSOLE_PATH/.env" PORT)" = account ] || fail "a link was not read as the account"
    [ "$(read_for_service "$TEST_DIR/other")" = PORT=1 ] || fail "a file elsewhere was not read"
    [ "$(read_for_service "$RUSTDESK_PATH/x.pem")" = account ] && [ "$(read_for_service "$TEST_DIR/./opt-neodesk/x.pem")" = account ] \
        || fail "a file in the server's folder was not read as the account"
    for got in "$RUSTDESK_PATH/given/x.pem" "$TEST_DIR/./opt-neodesk//given/x.pem" "$TEST_DIR/into/x.pem"; do
        [ "$(read_for_service "$got")" = account ] || fail "$got was not read as the account"
    done
    [ "$(cd "$RUSTDESK_PATH" && read_for_service given/x.pem)" = account ] || fail "a relative path was not read as the account"
    [ "$(read_for_service "$TEST_DIR/elsewhere/x.pem")" = cert ] || fail "a file elsewhere was not read"
    truncate -s 3M "$TEST_DIR/elsewhere/large.pem"
    [ "$(read_for_service "$TEST_DIR/elsewhere/large.pem" | wc -c)" = 1048576 ] || fail "a large file has no end"
    print_error() { echo "$1"; }
    if _safe_cp_tls_file "$TEST_DIR/elsewhere/large.pem" "$RUSTDESK_PATH/ssl/neodesk.crt"; then fail "a file of 3 MB was taken for a certificate"; fi
    # The same name twice, behind a link the account can't follow
    run_as_service_user() { return 1; }
    if got=$(_safe_cp_tls_file "$RUSTDESK_PATH/own/x.pem" "$RUSTDESK_PATH/own/x.pem"); then fail "a file the account can't read counts as put in"; fi
    case "$got" in *"can't read $RUSTDESK_PATH/own/x.pem"*remove*) ;; *) fail "the link is not said: $got" ;; esac
    rm -rf "$TEST_DIR"
)

# Certificates are taken from the folder in root's note. An install without
# a note gets the one of .env noted once, when only root writes there;
# another one in .env is named with what to do. The hook copies when certbot
# renewed that folder.
test_certificate_folder_is_noted() (
    load
    local out hook run
    print_info() { echo "$1"; }
    print_warning() { echo "$1"; }
    LE_HOOK="$TEST_DIR/hooks/neodesk-reload.sh"
    LE_NOTE="$TEST_DIR/hooks/neodesk-reload.conf"
    mkdir -p "$TEST_DIR/hooks" "$TEST_DIR/live/a" "$TEST_DIR/live/b" "$RUSTDESK_PATH/ssl" "$TEST_DIR/stub"
    for f in a b; do printf 'crt %s\n' $f > "$TEST_DIR/live/$f/fullchain.pem"; printf 'key %s\n' $f > "$TEST_DIR/live/$f/privkey.pem"; done
    only_root_writes() { [ "$1" != "$TEST_DIR/live/open" ]; }
    in_env() { printf 'LE_CERT_LIVE_DIR=%s\n' "$1" > "$CONSOLE_PATH/.env"; }

    # Without a hook nothing is noted
    in_env "$TEST_DIR/live/a"
    out=$(check_le_folder)
    [ -z "$(resolve_le_cert_live_dir)" ] && [ ! -e "$LE_HOOK" ] || fail "a folder was noted without a hook"
    case "$out" in *"$TEST_DIR/live/a"*"LE_CERT_LIVE_DIR="*) ;; *) fail "the folder that isn't noted is not named: $out" ;; esac
    # The hook and the note of an older installer: once
    touch "$LE_HOOK"
    printf 'RUSTDESK_PATH=/x\nCONSOLE_PATH=/y\n' > "$LE_NOTE"
    out=$(check_le_folder)
    [ "$(resolve_le_cert_live_dir)" = "$TEST_DIR/live/a" ] || fail "the folder of .env was not noted"
    case "$out" in *"renewed from $TEST_DIR/live/a from now on"*"not this server's certificate?"*"LE_CERT_LIVE_DIR="*) ;; *) fail "the noted folder is not said: $out" ;; esac
    [ -z "$(check_le_folder)" ] || fail "the noted folder is said again"
    in_env "$TEST_DIR/live/b"
    out=$(check_le_folder)
    [ "$(resolve_le_cert_live_dir)" = "$TEST_DIR/live/a" ] || fail "the note follows .env"
    case "$out" in *"$TEST_DIR/live/b"*) ;; *) fail "the other folder in .env is not named: $out" ;; esac
    # A folder others may write is not noted, and not at the next run either
    printf 'RUSTDESK_PATH=/x\n' > "$LE_NOTE"
    in_env "$TEST_DIR/live/open"
    out=$(check_le_folder)
    in_env "$TEST_DIR/live/b"
    out+=$(check_le_folder)
    [ -z "$(resolve_le_cert_live_dir)" ] || fail "noted: $(resolve_le_cert_live_dir)"

    # The hook, with stand-ins for runuser and systemctl
    printf '#!/bin/sh\nshift 3\nexec "$@"\n' > "$TEST_DIR/stub/runuser"
    printf '#!/bin/sh\necho "$*" >> "%s/restarts"\n' "$TEST_DIR" > "$TEST_DIR/stub/systemctl"
    chmod +x "$TEST_DIR/stub/runuser" "$TEST_DIR/stub/systemctl"
    renew() { rm -f "$TEST_DIR/restarts"; run=$(PATH="$TEST_DIR/stub:$PATH" "$@" "$LE_HOOK" 2>&1) || fail "the hook failed: $run"; }
    in_env "$TEST_DIR/live/b"
    renew env
    case "$run" in *"$TEST_DIR/live/b is not there or not noted"*"LE_CERT_LIVE_DIR="*) ;; *) fail "the hook does not name the folder: $run" ;; esac
    [ ! -e "$RUSTDESK_PATH/ssl/neodesk.key" ] || fail "the hook copied from a folder that is not noted"
    install_le_certbot_renew_hook "$TEST_DIR/live/a"
    renew env RENEWED_LINEAGE=/etc/letsencrypt/live/other
    [ "$(cat "$RUSTDESK_PATH/ssl/neodesk.key" "$RUSTDESK_PATH/ssl/neodesk.crt" | tr '\n' ,)" = "key a,crt a," ] && [ -s "$TEST_DIR/restarts" ] \
        || fail "the hook did not copy from the noted folder outside /etc/letsencrypt: $run"
    # One of certbot's own is copied when certbot renewed that one
    sed -i "s#^case .*#case /etc/letsencrypt/live/a in#; s#{LE_CERT_LIVE_DIR%/}#{LE_CERT_LIVE_DIR\#\#*/}#; s#{RENEWED_LINEAGE%/}#{RENEWED_LINEAGE\#\#*/}#" "$LE_HOOK"
    rm -f "$RUSTDESK_PATH/ssl/neodesk.key"
    renew env RENEWED_LINEAGE=/etc/letsencrypt/live/b
    [ ! -e "$RUSTDESK_PATH/ssl/neodesk.key" ] && [ ! -e "$TEST_DIR/restarts" ] || fail "the hook ran for another certificate"
    renew env RENEWED_LINEAGE=/etc/letsencrypt/live/a
    [ -e "$RUSTDESK_PATH/ssl/neodesk.key" ] && [ -s "$TEST_DIR/restarts" ] || fail "the hook did not run for its certificate"
    rm -rf "$TEST_DIR"
)

# What a message shows has no control characters.
test_messages_are_plain_text() (
    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    LOG_FILE=/dev/null
    local got
    got=$(print_info $'a\033]0;t\007b \\033[2J ä \xc2\x9b1m\tz')
    [ "$got" = $'i a]0;tb \\033[2J ä 1m\tz' ] || fail "printed: $(printf '%q' "$got")"
    [ "$(print_info $'one\ntwo')" = $'i one\ntwo' ] || fail "a text of two lines changed"
)

# A152: the download checks SHA256SUMS and the signature, installs nothing
# when one fails or can't be checked and says so; --skip-verify takes a
# release without the signature, by its SHA-256.
test_download_checks_the_signature() (
    load
    if ! command -v openssl >/dev/null || ! openssl pkeyutl -help 2>&1 | grep -q -- -rawin; then
        echo "skipped: no OpenSSL 3"
        exit 0
    fi
    local rel="$TEST_DIR/release" out
    openssl genpkey -algorithm ed25519 -out "$TEST_DIR/key.pem" 2>/dev/null
    RELEASE_PUBLIC_KEY_PEM=$(openssl pkey -in "$TEST_DIR/key.pem" -pubout 2>/dev/null)
    print_info() { echo "$1"; }
    print_error() { echo "$1"; }
    print_warning() { echo "$1"; }
    release_asset_name() { echo neodesk-server-linux-amd64; }
    write_release "$rel" main
    sign_release "$rel" "$TEST_DIR/key.pem" main
    unset UPDATE_GITHUB_BRANCH_GIVEN RELEASE_BASE_URL
    UPDATE_GITHUB_BRANCH=main
    # curl: the stable release's files are the ones in $rel
    curl() {
        local a prev="" dest="" url="${!#}"
        for a in "$@"; do [ "$prev" = -o ] && dest="$a"; prev="$a"; done
        if [ -f "$rel/${url##*/}" ]; then cp "$rel/${url##*/}" "$dest"; printf '200'; else printf '404'; fi
    }
    mkdir -p "$TEST_DIR/stage"
    out=$(download_release_binary "$TEST_DIR/stage" 2>&1) || fail "a signed release was not installed: $out"
    [ -f "$TEST_DIR/stage/neodesk-server" ] || fail "the checked binary is not staged"
    case "$out" in *"SHA-256"*"signature checked"*) ;; *) fail "the download does not say what it checked: $out" ;; esac

    # OpenSSL 1.1 checks no ed25519 signature
    rm -rf "$TEST_DIR/stage" && mkdir -p "$TEST_DIR/stage"
    if out=$(openssl() { echo "OpenSSL 1.1.1w  11 Sep 2023"; }; download_release_binary "$TEST_DIR/stage" 2>&1); then
        fail "a release whose signature can't be checked was installed: $out"
    fi
    [ ! -f "$TEST_DIR/stage/neodesk-server" ] || fail "a binary whose signature can't be checked is staged"
    case "$out" in *"OpenSSL 1.1.1w"*"--skip-verify"*) ;; *) fail "the refusal does not say what to do: $out" ;; esac

    rm -rf "$TEST_DIR/stage" && mkdir -p "$TEST_DIR/stage"
    rm -f "$rel/manifest.sig"
    if out=$(download_release_binary "$TEST_DIR/stage" 2>&1); then fail "a release without a signature was installed: $out"; fi
    [ ! -f "$TEST_DIR/stage/neodesk-server" ] || fail "a binary without a signature is staged"
    case "$out" in *"no signed manifest"*"--skip-verify"*) ;; *) fail "the refusal does not say what to do: $out" ;; esac
    SKIP_VERIFY=true
    out=$(download_release_binary "$TEST_DIR/stage" 2>&1) || fail "--skip-verify did not install: $out"
    case "$out" in *"signature is not checked (--skip-verify)"*) ;; *) fail "--skip-verify does not say what it skipped: $out" ;; esac
    rm -rf "$TEST_DIR/stage" && mkdir -p "$TEST_DIR/stage"
    printf 'another server\n' > "$rel/neodesk-server-linux-amd64"
    if out=$(download_release_binary "$TEST_DIR/stage" 2>&1); then fail "--skip-verify took a file SHA256SUMS does not list: $out"; fi
    rm -rf "$TEST_DIR"
)

# A152: an update of an install whose binary is older than the release key
# (no verify-release) goes through this installer's own download and
# check, from the repository .env names, instead of the old updater, which
# would take a release without checking its signature.
test_older_binary_updates_through_the_installer() (
    unset UPDATE_GITHUB_OWNER UPDATE_GITHUB_REPO
    load
    do_backup_silent() { :; }
    print_step() { :; }
    print_error() { :; }
    SERVER_BINARY_FILE=""
    FROM_SOURCE=false
    unset RELEASE_BASE_URL
    printf '#!/bin/sh\n# upgrade-env --from FILE (an older binary)\n' > "$RUSTDESK_PATH/neodesk-server"
    chmod +x "$RUSTDESK_PATH/neodesk-server"
    printf 'UPDATE_GITHUB_OWNER=acme\nUPDATE_GITHUB_REPO=desk\n' > "$CONSOLE_PATH/.env"
    server_cmd() { echo "server's updater" > "$TEST_DIR/seen"; return 1; }
    curl() { printf '%s\n' "${!#}" >> "$TEST_DIR/urls"; printf '000'; }
    update_go_install >/dev/null 2>&1 || true
    [ ! -e "$TEST_DIR/seen" ] || fail "the older binary's updater ran"
    grep -q '^https://github.com/acme/desk/releases/' "$TEST_DIR/urls" \
        || fail "the installer's download did not ask the repository of .env: $(cat "$TEST_DIR/urls" 2>/dev/null)"
    rm -rf "$TEST_DIR"
)

test_appliance_auto_detect_console_path() (
    load
    fake_current_binary
    local etc_dir="$TEST_DIR/etc-neodesk"
    mkdir -p "$etc_dir" "$RUSTDESK_PATH/ssl"
    : > "$RUSTDESK_PATH/ssl/neodesk.crt"
    : > "$RUSTDESK_PATH/ssl/neodesk.key"
    cat > "$etc_dir/neodesk.env" <<EOF
HTTPS_ENABLED=true
HTTPS_PORT=443
CONSOLE_PORT=80
CONSOLE_DIR=$CONSOLE_PATH
SSL_CERT_PATH=$RUSTDESK_PATH/ssl/neodesk.crt
SSL_KEY_PATH=$RUSTDESK_PATH/ssl/neodesk.key
EOF
    ln -sf "$etc_dir/neodesk.env" "$CONSOLE_PATH/.env"
    cat > "$SERVER_UNIT" <<EOF
[Service]
Environment=NEODESK_ENV_FILE=$etc_dir/neodesk.env
Environment=NEODESK_SUPERVISOR=systemd
ExecStart=$RUSTDESK_PATH/neodesk-server -mode all
EOF
    local expected_console="$CONSOLE_PATH"
    CONSOLE_PATH=""
    COMMON_CONSOLE_PATHS=("$expected_console")
    auto_detect_paths
    [ "$CONSOLE_PATH" = "$expected_console" ] || fail "appliance CONSOLE_PATH detected as '$CONSOLE_PATH', want '$expected_console'"
    [ "$(console_health_url)" = "https://127.0.0.1:443/health" ] || fail "appliance console_health_url: $(console_health_url)"
    rm -rf "$TEST_DIR"
)

test_unit_environment
test_exec_args
test_write_server_unit
test_offsite_backup_units
test_node_era_detection
test_no_upgrade_from_the_node_console
test_failed_update_puts_the_previous_binary_back
test_update_on_a_small_disk
test_kill_stale_processes
test_given_folders_are_used
test_a_folder_with_other_files_is_refused
test_cancel_in_a_menu_goes_back
test_refused_iptables_rules_do_not_end_the_install
test_module_check_asks_the_given_proxy
test_stopped_download_restores_ipv6
test_failed_rebuild_goes_back
test_menu_goes_on_after_a_failure
test_checks_take_the_given_ports
test_enterprise_tls_keeps_the_client_api_on_http
test_options_without_a_value
test_fresh_env_admin_password
test_database_url_only
test_update_channel_in_env
test_update_channel_before_server_update
test_update_channel_kept_without_one
test_server_folder_mode
test_appliance_binary_is_roots
test_console_home_copies_no_console_files
test_releases_come_from_the_fork
test_update_keeps_the_admins_ports
test_channel_and_download_errors
test_one_command_install
test_installer_comes_from_the_release
test_update_moves_the_default_console_port
test_install_places_neodesk_setup_and_the_command_line
test_update_moves_the_old_manager
test_backups_move_to_the_neodesk_folder
test_no_settings_go_to_the_old_console_service
test_runs_without_term
test_apt_source_failure_goes_on
test_set_config_says_what_changed
test_protocol_flag_says_it_does_nothing
test_installer_uses_neodesk_names
test_reset_password_can_reset_two_factor
test_backup_uses_the_servers_backup
test_backups_are_for_root_only
test_old_backups_are_pruned
test_releases_come_from_main
test_release_workflow_publishes_candidates_as_prereleases
test_release_workflow_takes_the_notes_file
test_no_stable_release_installs_the_newest_prerelease
test_no_stable_release_installs_dev
test_rerun_updates_and_forgets_the_password
test_panel_public_host
test_install_summary
test_password_box
test_interactive_install_asks_first
test_certificate_names_the_relay_address
test_fixed_relay_mode_is_said
test_reinstall_keeps_the_relay_address
test_binary_file_is_checked
test_binary_is_looked_up_before_it_runs
test_update_hands_over_to_the_releases_installer
test_installer_names_the_version_it_installs
test_postgresql_question
test_postgres_password_is_not_shown
test_postgresql_without_sudo
test_uninstall_says_what_stays
test_purge_handles_backups_and_the_database
test_update_without_a_new_release_changes_nothing
test_update_asks_the_fork
test_firewall_ports
test_reverse_proxy_closes_the_console_ports
test_remote_proxy_address_is_asked
test_inactive_ufw_is_left_alone
test_diagnostics_take_the_ports_of_the_settings
test_switched_off_firewall_gets_no_iptables_rules
test_pg_uri_is_used_as_given
test_self_signed_keeps_the_client_api_on_http
test_port_taken_by_another_program
test_release_signature
test_command_line_is_a_checked_binary
test_installed_binary_is_compared_with_its_release
test_other_binary_makes_way_for_the_release
test_failed_update_places_the_commands
test_server_binary_runs_as_the_service_account
test_nothing_changes_without_the_service_account
test_service_account_programs_are_waited_for
test_files_are_written_as_the_service_account
test_names_from_the_servers_folders
test_certificate_folder_is_noted
test_messages_are_plain_text
test_download_checks_the_signature
test_older_binary_updates_through_the_installer
test_appliance_auto_detect_console_path
echo "Go installer unit checks passed"
