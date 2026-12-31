#!/usr/bin/env bash
set -euo pipefail

SCRIPT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}

# run_script FILE CODE [NAME=value...]: CODE after FILE is sourced, with
# the variables given and without NO_COLOR, COLORTERM or
# NEODESK_HEADER_SHOWN from outside; its output goes to a pipe
run_script() {
    local file=$1 code=$2 run
    shift 2
    run=$(mktemp)
    printf 'set --\nsource %q\n%s\n' "$file" "$code" > "$run"
    env -u NO_COLOR -u COLORTERM -u NEODESK_HEADER_SHOWN TERM=xterm "$@" bash "$run" < /dev/null 2>&1 | cat
    rm -f "$run"
}

# in_terminal FILE CODE [NAME=value...]: as run_script, in a terminal of
# its own (script(1)); prints what the terminal showed
in_terminal() {
    local file=$1 code=$2 run
    shift 2
    run=$(mktemp)
    printf 'set --\nsource %q\n%s\n' "$file" "$code" > "$run"
    env -u NO_COLOR -u COLORTERM -u NEODESK_HEADER_SHOWN TERM=xterm "$@" script -qec "bash $run" /dev/null < /dev/null | tr -d '\r'
    rm -f "$run"
}

# sgr_colours: the colours in the escape codes of stdin, one per line:
# "basic N" for the 16 colours, "rgb R G B MIN" for a 24-bit text colour,
# MIN being its lowest contrast on black, on PowerShell's blue (#012456)
# and on white
sgr_colours() {
    awk -v esc=$'\033' '
        function lin(c) { c /= 255; return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ^ 2.4 }
        function lum(r, g, b) { return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b) }
        function ratio(a, b) { return a > b ? (a + 0.05) / (b + 0.05) : (b + 0.05) / (a + 0.05) }
        {
            s = $0
            while (match(s, esc "\\[[0-9;]*m")) {
                n = split(substr(s, RSTART + 2, RLENGTH - 3), p, ";")
                s = substr(s, RSTART + RLENGTH)
                for (i = 1; i <= n; i++) {
                    if ((p[i] == 38 || p[i] == 48) && p[i + 1] == 2) {
                        if (p[i] == 38) {
                            l = lum(p[i + 2], p[i + 3], p[i + 4])
                            m = ratio(l, lum(12, 12, 12))
                            if (ratio(l, lum(1, 36, 86)) < m) m = ratio(l, lum(1, 36, 86))
                            if (ratio(l, lum(255, 255, 255)) < m) m = ratio(l, lum(255, 255, 255))
                            printf "rgb %s %s %s %.2f\n", p[i + 2], p[i + 3], p[i + 4], m
                        }
                        i += 4
                    } else if (p[i] != "" && p[i] + 0 >= 30) {
                        print "basic", p[i] + 0
                    }
                }
            }
        }'
}

# blue_or_magenta: stdin (from sgr_colours) has a blue or magenta of the
# 16 colours (34, 35, 44, 45, 94, 95, 104, 105)
blue_or_magenta() {
    awk '$1 == "basic" && ($2 % 10 == 4 || $2 % 10 == 5) { found = 1 } END { exit !found }'
}

# check_header NAME OUT TITLE: OUT is NAME's header drawn in a terminal:
# the logo in 15 lines of half blocks with TITLE on its 13th, under the
# wordmark, no box characters, no blue or magenta, no line wider than 119 columns or
# ending in spaces
check_header() {
    local name=$1 out=$2 title=$3 text line box LC_ALL=C.UTF-8
    text=$(printf '%s\n' "$out" | sed $'s/\033\\[[0-9;?]*[A-Za-z]//g')
    for box in ═ ║ ╔ ╗ ╚ ╝ ─ │ ┌ ┐ └ ┘ ╭ ╮ ╯ ╰; do
        case "$text" in *"$box"*) fail "$name's header draws a box: $text" ;; esac
    done
    [ "$(printf '%s\n' "$text" | grep -cF -e ▀ -e ▄ -e █)" = 15 ] || fail "$name's header has no logo of 15 lines: $text"
    [ "$(printf '%s\n' "$text" | grep -F -e ▀ -e ▄ -e █ | sed -n 13p | sed 's/^[▀▄█]* *//')" = "$title" ] \
        || fail "$name's header does not have $title beside the mark under the wordmark: $text"
    while IFS= read -r line; do
        [ "${#line}" -le 119 ] || fail "$name's header has a line of ${#line} columns: $line"
        case "$line" in *' ') fail "$name's header has a line that ends in spaces: '$line'" ;; esac
    done <<< "$text"
    if printf '%s\n' "$out" | sgr_colours | blue_or_magenta; then
        fail "$name's header uses blue or magenta: $(printf '%q' "$out")"
    fi
}

# check_output NAME TITLE HELPERS [NAME=value...]: NAME's header is the
# logo with TITLE in a terminal of 120 columns, "NeoDesk TITLE" on one
# line in a terminal narrower than the logo, and one plain line "NeoDesk
# TITLE" without a terminal or with NO_COLOR, with no escape codes at all
# then. The status helpers (HELPERS, code that calls each) use no blue or
# magenta, and their 24-bit colours keep 3.5:1 on black, on PowerShell's
# blue and on white.
check_output() {
    local name=$1 title=$2 helpers=$3 file="$SCRIPT_ROOT/install/$1" out colours
    shift 3
    out=$(run_script "$file" "print_header; $helpers" "$@")
    case "$out" in *$'\033'*) fail "$name has escape codes without a terminal: $(printf '%q' "$out")" ;; esac
    [ "$(printf '%s\n' "$out" | head -1)" = "NeoDesk $title" ] || fail "without a terminal $name's header is not one plain line: $out"
    out=$(in_terminal "$file" "print_header; $helpers" NO_COLOR=1 "$@")
    case "$out" in *$'\033'*) fail "$name has escape codes with NO_COLOR: $(printf '%q' "$out")" ;; esac
    [ "$(printf '%s\n' "$out" | head -1)" = "NeoDesk $title" ] || fail "with NO_COLOR $name's header is not one plain line: $out"

    out=$(in_terminal "$file" print_header COLUMNS=120 "$@")
    check_header "$name" "$out" "$title"
    out=$(in_terminal "$file" "$helpers" "$@")
    if printf '%s\n' "$out" | sgr_colours | blue_or_magenta; then
        fail "a status helper of $name uses blue or magenta: $(printf '%q' "$out")"
    fi

    out=$(in_terminal "$file" print_header COLORTERM=truecolor COLUMNS=120 "$@")
    check_header "$name" "$out" "$title"
    case "$out" in *$'\033[38;2;88;166;255m'*) ;; *) fail "$name's mark is not in its 24-bit colours: $(printf '%q' "$out")" ;; esac
    out=$(in_terminal "$file" print_header COLUMNS=118 "$@")
    [ "$(printf '%s\n' "$out" | sed $'s/\033\\[[0-9;?]*[A-Za-z]//g' | grep -v '^$')" = "NeoDesk $title" ] \
        || fail "in a terminal of 118 columns $name's header is not one line: $(printf '%q' "$out")"
    out=$(in_terminal "$file" "$helpers" COLORTERM=truecolor "$@")
    colours=$(printf '%s\n' "$out" | sgr_colours)
    [ "$(printf '%s\n' "$colours" | grep -c '^rgb ')" -ge 4 ] || fail "the status helpers of $name have no 24-bit colours: $(printf '%q' "$out")"
    if printf '%s\n' "$colours" | blue_or_magenta || printf '%s\n' "$colours" | awk '$1 == "rgb" && $5 < 3.5 { found = 1 } END { exit !found }'; then
        fail "a status colour of $name is blue, magenta or hard to read: $colours"
    fi
}

# The installers' header and status colours (check_output). install.sh's
# header stands for the managers it runs: neodesk-docker.sh leaves its
# own out then.
test_headers_and_colours() (
    local version out
    version=$(sed -n 's/^VERSION="\(.*\)"$/\1/p' "$SCRIPT_ROOT/install/neodesk.sh")
    check_output neodesk.sh "Server installer $version" \
        'print_success s; print_error e; print_warning w; print_info i; print_step p'
    version=$(sed -n 's/^VERSION="\(.*\)"$/\1/p' "$SCRIPT_ROOT/install/neodesk-docker.sh")
    check_output neodesk-docker.sh "Docker installer $version" \
        'step s; ok o; warn w; (die e) || true' NEODESK_DOCKER_SOURCED=1
    version=$(sed -n 's/^NEODESK_VERSION="${NEODESK_VERSION:-\(.*\)}"$/\1/p' "$SCRIPT_ROOT/install/install.sh")
    check_output install.sh "Installer $version" 'log l; ok o; warn w; (die e) || true'

    out=$(run_script "$SCRIPT_ROOT/install/install.sh" 'print_header > /dev/null; printenv NEODESK_HEADER_SHOWN')
    [ "$out" = 1 ] || fail "install.sh does not tell the managers it showed the header: $out"
    out=$(in_terminal "$SCRIPT_ROOT/install/neodesk-docker.sh" print_header NEODESK_DOCKER_SOURCED=1 NEODESK_HEADER_SHOWN=1)
    [ -z "$out" ] || fail "neodesk-docker.sh shows its header after install.sh's: $out"
)

test_bounded_go_commands() (
    export GO_COMMAND_HEARTBEAT_INTERVAL=1
    export GO_COMMAND_KILL_AFTER=1
    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"

    if ! _run_go_command_bounded "successful test command" 5 sh -c 'exit 0'; then
        fail "successful bounded command returned non-zero"
    fi

    if _run_go_command_bounded "failed test command" 5 sh -c 'exit 7'; then
        fail "failed bounded command returned success"
    else
        status=$?
    fi
    [ "$status" -eq 7 ] || fail "expected exit code 7, got ${status}"

    if _run_go_command_bounded "timed test command" 1 sh -c 'sleep 10'; then
        fail "timed bounded command returned success"
    else
        status=$?
    fi
    [ "$status" -eq 124 ] || fail "expected timeout code 124, got ${status}"
)

test_dirty_native_clone() (
    local temp_dir fake_bin install_dir repo_dir
    temp_dir=$(mktemp -d)
    trap 'rm -rf "$temp_dir"' EXIT
    fake_bin="$temp_dir/bin"
    install_dir="$temp_dir/install"
    repo_dir="$install_dir/source"
    mkdir -p "$fake_bin" "$repo_dir/.git" "$repo_dir/neodesk-server/data"
    printf 'local edit\n' > "$repo_dir/neodesk.sh"
    printf 'runtime state\n' > "$repo_dir/neodesk-server/data/state.txt"

    cat > "$fake_bin/git" <<'FAKE_GIT'
#!/usr/bin/env bash
set -euo pipefail

if [ "${1:-}" = "-C" ]; then
    shift 2
    case "${1:-}" in
        remote|fetch)
            exit 0
            ;;
        status)
            printf ' M neodesk.sh\n'
            exit 0
            ;;
        checkout)
            printf 'error: local changes would be overwritten\n' >&2
            exit 1
            ;;
        rev-parse)
            printf 'abc123\n'
            exit 0
            ;;
    esac
fi

if [ "${1:-}" = "clone" ]; then
    if [ "${FAKE_GIT_FAIL_CLONE:-0}" = "1" ]; then
        printf 'simulated clone failure\n' >&2
        exit 1
    fi
    destination="${!#}"
    mkdir -p "$destination/.git" "$destination/neodesk-server"
    printf '#!/usr/bin/env bash\nexit 0\n' > "$destination/neodesk.sh"
    exit 0
fi

printf 'unexpected fake git invocation: %s\n' "$*" >&2
exit 1
FAKE_GIT
    chmod +x "$fake_bin/git"
    cat > "$fake_bin/id" <<'FAKE_ID'
#!/usr/bin/env bash
if [ "${1:-}" = "-u" ]; then
    printf '0\n'
    exit 0
fi
exec /usr/bin/id "$@"
FAKE_ID
    chmod +x "$fake_bin/id"

    export PATH="$fake_bin:$PATH"
    export INSTALL_DIR="$install_dir"
    export RELAY_SERVERS="127.0.0.1:21117"
    export NEODESK_REPO="example/NeoDesk"
    export NEODESK_BRANCH="main"
    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/install.sh"

    install_native_mode

    [ -d "$repo_dir/.git" ] || fail "fresh clone was not installed"
    [ -f "$repo_dir/neodesk-server/data/state.txt" ] \
        || fail "runtime Go data was not preserved"
    compgen -G "$install_dir/source.backup.*" > /dev/null \
        || fail "dirty source backup was not preserved"
    backup_dir=""
    for path in "$install_dir"/source.backup.*; do
        if [ -e "$path" ]; then
            backup_dir="$path"
            break
        fi
    done
    [ -f "$backup_dir/neodesk.sh" ] || fail "original dirty source was not backed up"

    if (
        export FAKE_GIT_FAIL_CLONE=1
        set --
        # shellcheck disable=SC1091
        source "$SCRIPT_ROOT/install/install.sh"
        install_native_mode
    ); then
        fail "failed clone returned success"
    fi
    [ -d "$repo_dir/.git" ] || fail "original source was not restored after clone failure"

    local piped_output
    if ! piped_output=$(cat "$SCRIPT_ROOT/install/install.sh" | bash -s -- --native); then
        fail "piped native installer invocation failed: ${piped_output}"
    fi
    [[ "$piped_output" == *"Native installation finished."* ]] \
        || fail "piped native installer did not reach main: ${piped_output}"
)

# UP8: the native install passes the release channel it was given
# (--channel) to neodesk.sh. The branch only names the installer's
# files: every branch, main included, passes no channel, and neodesk.sh
# keeps its default.
test_native_update_channel() (
    local temp_dir fake_bin
    temp_dir=$(mktemp -d)
    trap 'rm -rf "$temp_dir"' EXIT
    fake_bin="$temp_dir/bin"
    mkdir -p "$fake_bin"
    cat > "$fake_bin/git" <<'FAKE_GIT'
#!/usr/bin/env bash
if [ "${1:-}" = "-C" ]; then
    [ "${3:-}" = rev-parse ] && printf 'abc123\n'
    exit 0
fi
if [ "${1:-}" = "clone" ]; then
    destination="${!#}"
    mkdir -p "$destination/.git"
    printf '#!/usr/bin/env bash\nprintf "%%s" "${UPDATE_GITHUB_BRANCH:-}" > "%s/channel"\n' "$CHANNEL_DIR" > "$destination/neodesk.sh"
    exit 0
fi
exit 1
FAKE_GIT
    chmod +x "$fake_bin/git"
    printf '#!/usr/bin/env bash\n[ "${1:-}" = "-u" ] && { printf "0\\n"; exit 0; }\nexec /usr/bin/id "$@"\n' > "$fake_bin/id"
    chmod +x "$fake_bin/id"
    export PATH="$fake_bin:$PATH" RELAY_SERVERS="127.0.0.1:21117" NEODESK_REPO="example/NeoDesk"
    export CHANNEL_DIR="$temp_dir"
    unset UPDATE_GITHUB_BRANCH

    local branch expected got
    for branch in main dev feature-x; do
        expected=""
        rm -f "$temp_dir/channel"
        (
            export INSTALL_DIR="$temp_dir/install-$branch" NEODESK_BRANCH="$branch"
            set --
            # shellcheck disable=SC1091
            source "$SCRIPT_ROOT/install/install.sh"
            install_native_mode
        ) >/dev/null
        got=$(cat "$temp_dir/channel" 2>/dev/null || echo "(neodesk.sh did not run)")
        [ "$got" = "$expected" ] \
            || fail "native install from $branch passes update channel '$got', expected '$expected'"
    done

    # Without --branch nothing is cloned: the release's neodesk.sh (here
    # the one next to install.sh, as in a downloaded release) runs and
    # picks the channel (stable, or dev while there is no stable release);
    # --channel names one
    local args
    mkdir -p "$temp_dir/release"
    cp "$SCRIPT_ROOT/install/install.sh" "$temp_dir/release/install.sh"
    printf '#!/usr/bin/env bash\nNEODESK_SH_REVISION=test\nprintf "%%s" "${UPDATE_GITHUB_BRANCH:-}" > "%s/channel"\n' "$temp_dir" > "$temp_dir/release/neodesk.sh"
    for args in "" "--channel dev" "--channel stable"; do
        case "$args" in
            *dev) expected=dev ;;
            *stable) expected=main ;;
            *) expected="" ;;
        esac
        rm -f "$temp_dir/channel"
        (
            unset NEODESK_BRANCH NEODESK_RAW_BASE
            export INSTALL_DIR="$temp_dir/install-default"
            # shellcheck disable=SC2086
            set -- $args
            # shellcheck disable=SC1091
            source "$temp_dir/release/install.sh"
            [ -z "$NEODESK_BRANCH" ] || fail "install.sh installs the files of the branch $NEODESK_BRANCH"
            install_native_mode
        ) >/dev/null
        [ ! -e "$temp_dir/install-default/source" ] || fail "install.sh $args cloned the repository"
        got=$(cat "$temp_dir/channel" 2>/dev/null || echo "(neodesk.sh did not run)")
        [ "$got" = "$expected" ] || fail "install.sh $args passes update channel '$got', expected '$expected'"
    done
)

# #787: the native install passes neodesk.sh the relay address or mode
# the run was given, and neither when it was given none, so neodesk.sh
# keeps the address an earlier install had. It never detects an address
# of its own and passes it as a fixed one. Same for --branch.
test_native_relay_arguments() (
    local temp_dir fake_bin
    temp_dir=$(mktemp -d)
    trap 'rm -rf "$temp_dir"' EXIT
    fake_bin="$temp_dir/bin"
    mkdir -p "$fake_bin" "$temp_dir/release"
    # An address detection would find this one
    printf '#!/usr/bin/env bash\nprintf "198.51.100.20\\n"\n' > "$fake_bin/curl"
    printf '#!/usr/bin/env bash\n[ "${1:-}" = "-u" ] && { printf "0\\n"; exit 0; }\nexec /usr/bin/id "$@"\n' > "$fake_bin/id"
    cat > "$fake_bin/git" <<'FAKE_GIT'
#!/usr/bin/env bash
if [ "${1:-}" = "-C" ]; then
    [ "${3:-}" = rev-parse ] && printf 'abc123\n'
    exit 0
fi
if [ "${1:-}" = "clone" ]; then
    destination="${!#}"
    mkdir -p "$destination/.git"
    cp "$RELEASE_DIR/neodesk.sh" "$destination/neodesk.sh"
    exit 0
fi
exit 1
FAKE_GIT
    chmod +x "$fake_bin/curl" "$fake_bin/id" "$fake_bin/git"
    cp "$SCRIPT_ROOT/install/install.sh" "$temp_dir/release/install.sh"
    # neodesk.sh writes down its arguments and the relay settings it got
    printf '#!/usr/bin/env bash\nNEODESK_SH_REVISION=test\nprintf "args=%%s mode=%%s servers=%%s" "$*" "${RELAY_MODE-unset}" "${RELAY_SERVERS-unset}" > "%s/got"\n' "$temp_dir" > "$temp_dir/release/neodesk.sh"
    export PATH="$fake_bin:$PATH" RELEASE_DIR="$temp_dir/release"

    local branch args env expected got
    for branch in "" main; do
        while IFS='|' read -r args env expected; do
            rm -f "$temp_dir/got"
            (
                unset NEODESK_BRANCH NEODESK_RAW_BASE RELAY_MODE RELAY_SERVERS
                [ -z "$env" ] || export "${env?}"
                export INSTALL_DIR="$temp_dir/install-${branch:-release}"
                [ -z "$branch" ] || export NEODESK_BRANCH="$branch" NEODESK_REPO="example/NeoDesk"
                # shellcheck disable=SC2086
                set -- $args
                # shellcheck disable=SC1091
                source "$temp_dir/release/install.sh"
                install_native_mode
            ) >/dev/null 2>&1
            got=$(cat "$temp_dir/got" 2>/dev/null || echo "(neodesk.sh did not run)")
            [ "$got" = "$expected" ] \
                || fail "install.sh ${args:-(no relay options)} ${env} ${branch:+--branch $branch}: neodesk.sh got '$got', expected '$expected'"
        done <<'CASES'
||args=--auto mode=unset servers=unset
--relay-mode local||args=--auto --relay-mode local mode=local servers=unset
|RELAY_MODE=public|args=--auto --relay-mode public mode=public servers=unset
--relay-servers relay.example.com:21117||args=--auto --relay-servers relay.example.com:21117 mode=unset servers=relay.example.com:21117
--relay-mode local --relay-servers 203.0.113.5||args=--auto --relay-servers 203.0.113.5 mode=unset servers=203.0.113.5
CASES
    done
)

# RV83: the migrate command replaces an existing SQLite destination only
# with -overwrite. The menus pass it after the user agreed, and nothing
# when the user declined; a file it wrote goes to the service account.
# L71: the installed binary's migrate command is the tool; without one the
# menu says to update first.
test_migration_menus() (
    local temp_dir calls owned
    temp_dir=$(mktemp -d)
    trap 'rm -rf "$temp_dir"' EXIT
    calls="$temp_dir/calls"
    owned="$temp_dir/owned"
    mkdir -p "$temp_dir/rustdesk"
    cat > "$temp_dir/rustdesk/neodesk-server" <<FAKE_SERVER
#!/usr/bin/env bash
# Stands in for the binary: migrate -mode sqlite2pg|pg2sqlite (its commands)
[ "\${1:-}" = migrate ] && shift
printf '%s\n' "\$*" >> "$calls"
if [[ "\$*" == *"-mode backup"* ]]; then
    [ ! -f "$temp_dir/no-backup" ] || exit 1
    echo "Backup created: \${*: -1}.backup"
fi
exit 0
FAKE_SERVER
    chmod +x "$temp_dir/rustdesk/neodesk-server"

    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    SCRIPT_DIR="$temp_dir"
    RUSTDESK_PATH="$temp_dir/rustdesk"
    CONSOLE_PATH="$temp_dir/console"
    BACKUP_DIR="$temp_dir/backups"
    LOG_FILE="$temp_dir/log"
    print_header() { :; }
    press_enter() { :; }
    menu_choose() { MENU_CHOICE="$TEST_MENU_CHOICE"; printf '%s\n' "${_menu_items[@]}" > "$temp_dir/items"; }
    own_by_service_user() { printf '%s\n' "$*" >> "$owned"; }
    prepare_service_account() { :; }

    local src="$RUSTDESK_PATH/db_v2.sqlite3" dst="$RUSTDESK_PATH/neodesk.sqlite3"
    printf 'db' > "$src"
    printf 'old' > "$dst"

    # run_menu CHOICE INPUT: runs the migration menu with the answers given.
    run_menu() {
        : > "$calls"
        : > "$owned"
        TEST_MENU_CHOICE="$1" do_migrate_database <<< "$2" > /dev/null 2>&1
    }
    migrations() { grep -E -- '-mode (rust2go|pg2sqlite|sqlite2pg)' "$calls" || true; }

    # RV81: sqlite2pg and pg2sqlite move the whole install, and the menu
    # says so. sqlite2pg replaces a PostgreSQL database with data in it
    # only after the user agreed.
    run_menu 2 $'\npostgres://u@h/db\n\ny'
    [ "$(cut -f1 "$temp_dir/items" | paste -sd '|')" = "Rust -> Go|SQLite -> PostgreSQL|PostgreSQL -> SQLite|Backup|Back" ] \
        || fail "the migration menu offers: $(cut -f1 "$temp_dir/items" | paste -sd '|')"
    grep -q $'^SQLite -> PostgreSQL\tMove the whole install' "$temp_dir/items" \
        || fail "the menu does not say SQLite -> PostgreSQL moves the whole install: $(cat "$temp_dir/items")"
    grep -q $'^PostgreSQL -> SQLite\tMove the whole install' "$temp_dir/items" \
        || fail "the menu does not say PostgreSQL -> SQLite moves the whole install: $(cat "$temp_dir/items")"
    [ "$(migrations)" = "-mode sqlite2pg -src $src -dst postgres://u@h/db -overwrite" ] \
        || fail "sqlite2pg after an agreed replace ran as: $(migrations)"
    run_menu 2 $'\npostgres://u@h/db\n\nn'
    [ "$(migrations)" = "-mode sqlite2pg -src $src -dst postgres://u@h/db" ] \
        || fail "sqlite2pg after a declined replace ran as: $(migrations)"

    # L72: a move of the install's own database points .env at the new one
    # and restarts the server
    mkdir -p "$CONSOLE_PATH"
    printf 'SESSION_SECRET=kept\nDB_TYPE=sqlite\nDATABASE_URL=\nDB_URL=%s\n' "$src" > "$CONSOLE_PATH/.env"
    systemctl() { printf 'systemctl %s\n' "$*" >> "$calls"; }
    run_menu 2 $'\npostgres://u@h/db\n\nn'
    grep -qx 'DB_TYPE=postgres' "$CONSOLE_PATH/.env" && grep -qx 'DATABASE_URL=postgres://u@h/db' "$CONSOLE_PATH/.env" \
        && grep -qx 'DB_URL=postgres://u@h/db' "$CONSOLE_PATH/.env" || fail "after the menu's move .env does not point at PostgreSQL: $(cat "$CONSOLE_PATH/.env")"
    grep -qx 'SESSION_SECRET=kept' "$CONSOLE_PATH/.env" || fail "the menu's move lost a line of .env"
    grep -q 'systemctl restart neodesk-server' "$calls" || fail "the server was not restarted after the move"
    # Not when the file it replaces could not be backed up
    touch "$temp_dir/no-backup"
    run_menu 3 $'postgres://u@h/db\n\n\ny'
    [ -z "$(migrations)" ] && grep -qx 'DB_TYPE=postgres' "$CONSOLE_PATH/.env" \
        || fail "the move back went on without a backup: $(migrations) $(cat "$CONSOLE_PATH/.env")"
    rm "$temp_dir/no-backup"
    run_menu 3 $'postgres://u@h/db\n\n\ny'
    grep -qx 'DB_TYPE=sqlite' "$CONSOLE_PATH/.env" && grep -qxF "DB_URL=$src" "$CONSOLE_PATH/.env" \
        || fail "after the menu's move back .env does not point at SQLite: $(cat "$CONSOLE_PATH/.env")"
    rm -f "$CONSOLE_PATH/.env"
    unset -f systemctl

    # pg2sqlite into the existing default file: agreed, then declined
    run_menu 3 $'postgres://u@h/db\n\n\ny'
    [[ "$(migrations)" == *"-mode pg2sqlite -src postgres://u@h/db -dst $src -overwrite"* ]] \
        || fail "pg2sqlite after an agreed overwrite ran as: $(migrations)"
    grep -qx "$src" "$owned" || fail "pg2sqlite's new file was not handed to the service account"
    run_menu 3 $'postgres://u@h/db\n\n\nn'
    [ -z "$(migrations)" ] || fail "pg2sqlite ran although the overwrite was declined: $(migrations)"

    # rust2go into the existing file next to the source
    run_menu 1 $'\n\ny'
    [[ "$(migrations)" == *"-mode rust2go -src $src -dst $dst -overwrite"* ]] \
        || fail "rust2go after an agreed overwrite ran as: $(migrations)"
    grep -qx "$dst" "$owned" || fail "rust2go's new file was not handed to the service account"
    run_menu 1 $'\n\nn'
    [ -z "$(migrations)" ] || fail "rust2go ran although the overwrite was declined: $(migrations)"

    # a new file needs no -overwrite, and a PostgreSQL destination no chown
    rm -f "$dst"
    run_menu 1 $'\n\n'
    [[ "$(migrations)" == *"-mode rust2go -src $src -dst $dst" ]] \
        || fail "rust2go into a new file ran as: $(migrations)"
    run_menu 1 $'\npostgres://u@h/db\n\n'
    [[ "$(migrations)" == *"-dst postgres://u@h/db" ]] || fail "rust2go to PostgreSQL ran as: $(migrations)"
    [ ! -s "$owned" ] || fail "a PostgreSQL destination was chowned: $(cat "$owned")"

    # without the migrate command (a binary older than it), nothing runs
    printf '#!/bin/sh\nprintf "%%s\\n" "$*" >> "%s"\n' "$calls" > "$RUSTDESK_PATH/neodesk-server"
    printf 'old' > "$dst"
    run_menu 1 $'\n\ny'
    [ ! -s "$calls" ] || fail "a binary without the migrate command ran: $(cat "$calls")"
)

# #768: the migration menu never replaces the database the install runs
# on unless the user typed REPLACE for it. An install on PostgreSQL gets
# no SQLite file as the default source, and every message after a copy
# that did not happen names the database the install runs on, read from
# .env. The other way round the same holds for an install on SQLite.
test_migration_menu_keeps_the_live_database() (
    local temp_dir calls
    temp_dir=$(mktemp -d)
    trap 'rm -rf "$temp_dir"' EXIT
    calls="$temp_dir/calls"
    mkdir -p "$temp_dir/rustdesk" "$temp_dir/console"
    printf '0' > "$temp_dir/exit"
    cat > "$temp_dir/rustdesk/neodesk-server" <<FAKE_SERVER
#!/usr/bin/env bash
# Stands in for the binary: migrate -mode sqlite2pg|pg2sqlite (its commands)
[ "\${1:-}" = migrate ] && shift
printf '%s\n' "\$*" >> "$calls"
if [ "\${2:-}" = backup ]; then
    echo "2026/12/04 10:00:00 Backup created: \${4}_backup_20261204_100000.sqlite3" >&2
    exit 0
fi
exit "\$(cat "$temp_dir/exit")"
FAKE_SERVER
    chmod +x "$temp_dir/rustdesk/neodesk-server"

    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    SCRIPT_DIR="$temp_dir"
    RUSTDESK_PATH="$temp_dir/rustdesk"
    CONSOLE_PATH="$temp_dir/console"
    LOG_FILE="$temp_dir/log"
    AUTO_MODE=false
    print_header() { :; }
    press_enter() { :; }
    menu_choose() { MENU_CHOICE="$TEST_MENU_CHOICE"; }
    own_by_service_user() { :; }
    prepare_service_account() { :; }
    systemctl() { printf 'systemctl %s\n' "$*" >> "$calls"; }
    do_backup_silent() { printf 'full backup\n' >> "$calls"; }

    local old="$RUSTDESK_PATH/db_v2.sqlite3" env="$CONSOLE_PATH/.env" out
    local live="postgres://neodesk:s3cret@pg.example:5432/neodesk?sslmode=disable"
    local where="The install runs on PostgreSQL (pg.example:5432/neodesk)"
    printf 'left from before the move' > "$old"
    printf 'SESSION_SECRET=kept\nDATABASE_URL=%s\n' "$live" > "$env"
    local env_before
    env_before=$(cat "$env")

    # run_menu CHOICE INPUT [EXIT]: the migration menu with the answers
    # given and the tool exiting EXIT; its output is in $out.
    run_menu() {
        : > "$calls"
        printf '%s' "${3:-0}" > "$temp_dir/exit"
        out=$(TEST_MENU_CHOICE="$1" do_migrate_database <<< "$2" 2>&1)
    }
    migrations() { grep -E -- '-mode (rust2go|pg2sqlite|sqlite2pg)' "$calls" || true; }

    # The SQLite file left in the folder is no default source
    run_menu 2 $'\npostgres://neodesk@pg.example/neodesk\n\ny'
    [ -z "$(migrations)" ] || fail "Enter on an install on PostgreSQL copied: $(migrations)"
    [[ "$out" == *"$where"* ]] || fail "the menu does not say the install runs on PostgreSQL: $out"
    [[ "$out" != *"[$old]"* ]] || fail "the menu offers the old SQLite file as the source: $out"

    # One y does not replace the live database
    run_menu 2 "$old"$'\npostgres://neodesk@pg.example/neodesk\n\ny'
    [ -z "$(migrations)" ] || fail "y replaced the live PostgreSQL database: $(migrations)"
    ! grep -q 'systemctl' "$calls" || fail "the server stopped for a copy that did not happen: $(cat "$calls")"
    [[ "$out" == *"$where"* ]] || fail "after the refused copy the menu does not say where the install runs: $out"
    [[ "$out" != *"stays on $old"* ]] || fail "after the refused copy the menu says the install stays on SQLite: $out"
    [[ "$out" != *s3cret* ]] || fail "the menu showed the PostgreSQL password"
    [ "$(cat "$env")" = "$env_before" ] || fail "the refused copy changed .env: $(cat "$env")"

    # REPLACE does, after a full backup, with the server stopped, and the
    # install stays on its database
    run_menu 2 "$old"$'\npostgres://neodesk@pg.example/neodesk\n\nREPLACE'
    [ "$(migrations)" = "-mode sqlite2pg -src $old -dst postgres://neodesk@pg.example/neodesk -overwrite" ] \
        || fail "the copy after REPLACE ran as: $(migrations)"
    grep -qx 'full backup' "$calls" || fail "the live database was replaced without a backup of it"
    grep -q 'systemctl stop' "$calls" || fail "the server ran while its database was replaced"
    [ "$(cat "$env")" = "$env_before" ] || fail "the copy into the live database changed .env: $(cat "$env")"

    # Another PostgreSQL database: the usual question, the install stays
    run_menu 2 "$old"$'\npostgres://neodesk@pg.example/other\n\nn' 1
    [ "$(migrations)" = "-mode sqlite2pg -src $old -dst postgres://neodesk@pg.example/other" ] \
        || fail "the copy into another database ran as: $(migrations)"
    ! grep -q 'systemctl' "$calls" || fail "the server stopped for a copy into another database"
    [[ "$out" == *"$where"* ]] || fail "after the failed copy the menu does not say where the install runs: $out"
    [[ "$out" != *"stays on $old"* ]] || fail "after the failed copy the menu says the install stays on SQLite: $out"

    # The same database under another host name: y replaces nothing there
    # either, only the typed word does, after a full backup of the install
    run_menu 2 "$old"$'\npostgres://neodesk@pg-alias.example/neodesk\n\ny' 1
    [ "$(migrations)" = "-mode sqlite2pg -src $old -dst postgres://neodesk@pg-alias.example/neodesk" ] \
        || fail "y on an install on PostgreSQL let the copy replace another address: $(migrations)"
    ! grep -qx 'full backup' "$calls" || fail "a copy that replaces nothing made a full backup"
    run_menu 2 "$old"$'\npostgres://neodesk@pg-alias.example/neodesk\n\nREPLACE'
    [ "$(migrations)" = "-mode sqlite2pg -src $old -dst postgres://neodesk@pg-alias.example/neodesk -overwrite" ] \
        || fail "the copy after REPLACE for another address ran as: $(migrations)"
    grep -qx 'full backup' "$calls" || fail "data at another address was replaced without a backup of the install"
    run_menu 2 "$old"$'\npostgres://neodesk@pg.example/other\n\nn' 1

    # The backup before the copy says where it is and what it leaves out
    [[ "$out" == *"Backup of $old: ${old}_backup_20261204_100000.sqlite3"* ]] \
        || fail "the backup step does not say where the backup is: $out"
    [[ "$out" == *".device_vault_key, .integrations_key and recordings.key"* ]] \
        || fail "the backup step does not say it holds no keys: $out"

    # Rust -> Go never writes into the live database
    run_menu 1 "$old"$'\npostgres://neodesk@pg.example/neodesk\n\n'
    [ -z "$(migrations)" ] || fail "Rust -> Go wrote into the live database: $(migrations)"

    # An install on SQLite: PostgreSQL -> SQLite gets no default
    # destination, and its own file is replaced only after REPLACE
    printf 'SESSION_SECRET=kept\nDATABASE_URL=%s\n' "$old" > "$env"
    run_menu 3 $'postgres://neodesk@pg.example/neodesk\n\n\ny'
    [ -z "$(migrations)" ] || fail "Enter on an install on SQLite copied over its file: $(migrations)"
    run_menu 3 $'postgres://neodesk@pg.example/neodesk\n\n'"$old"$'\ny'
    [ -z "$(migrations)" ] || fail "y replaced the live SQLite file: $(migrations)"
    [[ "$out" == *"The install runs on SQLite ($old)"* ]] || fail "after the refused copy the menu does not say where the install runs: $out"
    run_menu 3 $'postgres://neodesk@pg.example/neodesk\n\n'"$old"$'\nREPLACE'
    [ "$(migrations)" = "-mode pg2sqlite -src postgres://neodesk@pg.example/neodesk -dst $old -overwrite" ] \
        || fail "the copy after REPLACE ran as: $(migrations)"
    grep -qx 'full backup' "$calls" && grep -q 'systemctl stop' "$calls" \
        || fail "the live SQLite file was replaced without a backup or with the server running: $(cat "$calls")"

    # A failed move of the install's own file says where it runs
    run_menu 2 $'\npostgres://neodesk@pg.example/neodesk\n\nn' 1
    [ "$(migrations)" = "-mode sqlite2pg -src $old -dst postgres://neodesk@pg.example/neodesk" ] \
        || fail "the move of the install's file ran as: $(migrations)"
    [[ "$out" == *"The install runs on SQLite ($old)"* ]] || fail "after the failed move the menu does not say where the install runs: $out"

    # A reinstall on PostgreSQL does not copy the old SQLite file over its
    # database, nor fall back to it
    printf 'SESSION_SECRET=kept\nDATABASE_URL=%s\n' "$live" > "$env"
    : > "$calls"
    printf '1' > "$temp_dir/exit"
    INSTALL_DATABASE_BEFORE="$live" USE_POSTGRESQL=true POSTGRESQL_URI="$live" POSTGRESQL_DB_CREATED=false
    migrate_sqlite_to_postgresql <<< $'y\ny' > /dev/null 2>&1
    ! grep -q -- '-mode sqlite2pg' "$calls" || fail "the reinstall copied the old SQLite file into the live database: $(cat "$calls")"
    [ "$(cat "$env")" = "$env_before" ] || fail "the reinstall pointed .env at the old SQLite file: $(cat "$env")"
)

# RV81: the install's switch to PostgreSQL moves the whole SQLite install
# with sqlite2pg, passes -overwrite only for a database it created itself
# or after the user agreed, and points .env at PostgreSQL only after the
# move succeeded; when it fails the install stays on its SQLite file.
test_postgresql_switch() (
    local temp_dir calls
    temp_dir=$(mktemp -d)
    trap 'rm -rf "$temp_dir"' EXIT
    calls="$temp_dir/calls"
    mkdir -p "$temp_dir/rustdesk" "$temp_dir/console"
    cat > "$temp_dir/rustdesk/neodesk-server" <<FAKE_SERVER
#!/usr/bin/env bash
# Stands in for the binary: migrate -mode sqlite2pg|pg2sqlite (its commands)
[ "\${1:-}" = migrate ] && shift
printf '%s\n' "\$*" >> "$calls"
case "\${1:-}\${2:-}" in
    -modesqlite2pg) exit "\$(cat "$temp_dir/exit")" ;;
esac
exit 0
FAKE_SERVER
    chmod +x "$temp_dir/rustdesk/neodesk-server"

    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    SCRIPT_DIR="$temp_dir"
    RUSTDESK_PATH="$temp_dir/rustdesk"
    CONSOLE_PATH="$temp_dir/console"
    LOG_FILE="$temp_dir/log"
    local src="$RUSTDESK_PATH/db_v2.sqlite3" env="$CONSOLE_PATH/.env"
    local uri="postgres://u:p&q@h/db?sslmode=disable"
    # the tool gets the password in the environment
    local dst="postgres://u@h/db?sslmode=disable"
    printf 'db' > "$src"

    # run_switch EXIT CREATED AUTO INPUT: the switch as the install runs it,
    # with the tool exiting EXIT and .env written for PostgreSQL by the
    # console folder's setup.
    run_switch() {
        : > "$calls"
        printf '%s' "$1" > "$temp_dir/exit"
        printf 'SESSION_SECRET=kept\nDB_TYPE=postgres\nDATABASE_URL=%s\nDB_URL=%s\n' "$uri" "$uri" > "$env"
        USE_POSTGRESQL=true POSTGRESQL_URI="$uri" POSTGRESQL_DB_CREATED="$2" AUTO_MODE="$3"
        migrate_sqlite_to_postgresql <<< "$4" > /dev/null 2>&1
    }
    moves() { grep -E -- '-mode sqlite2pg' "$calls" || true; }

    # a database the install just created
    run_switch 0 true true ""
    [ "$(moves)" = "-mode sqlite2pg -src $src -dst $dst -overwrite" ] \
        || fail "the switch into a database it created ran as: $(moves)"
    grep -q -- "-mode backup -src $src" "$calls" || fail "the switch made no backup first: $(cat "$calls")"
    [ "$USE_POSTGRESQL" = true ] || fail "after a move the install does not use PostgreSQL"
    grep -qxF "DB_URL=$uri" "$env" && grep -qx "DB_TYPE=postgres" "$env" && grep -qxF "DATABASE_URL=$uri" "$env" \
        || fail "after a move .env does not point at PostgreSQL: $(cat "$env")"
    grep -qx "SESSION_SECRET=kept" "$env" || fail "the switch lost a line of .env"

    # a database that was there: -overwrite only after a yes
    run_switch 0 false true ""
    [ "$(moves)" = "-mode sqlite2pg -src $src -dst $dst" ] \
        || fail "the unattended switch into an existing database ran as: $(moves)"
    run_switch 0 false false $'y\ny'
    [ "$(moves)" = "-mode sqlite2pg -src $src -dst $dst -overwrite" ] \
        || fail "the switch after an agreed replace ran as: $(moves)"
    run_switch 0 false false $'y\nn'
    [ "$(moves)" = "-mode sqlite2pg -src $src -dst $dst" ] \
        || fail "the switch after a declined replace ran as: $(moves)"

    # L60: a declined move keeps the install on SQLite
    run_switch 0 true false $'n'
    [ -z "$(moves)" ] || fail "the switch moved the data although the move was declined: $(moves)"
    [ "$USE_POSTGRESQL" = false ] && [ -z "$POSTGRESQL_URI" ] \
        || fail "after a declined move the install still uses PostgreSQL ($USE_POSTGRESQL, $POSTGRESQL_URI)"
    grep -qxF "DB_URL=$src" "$env" && grep -qx "DB_TYPE=sqlite" "$env" && grep -qx "DATABASE_URL=" "$env" \
        || fail "after a declined move .env does not point at the SQLite file: $(cat "$env")"

    # a failed move leaves the install on SQLite
    run_switch 1 true true ""
    [ "$USE_POSTGRESQL" = false ] && [ -z "$POSTGRESQL_URI" ] \
        || fail "after a failed move the install still uses PostgreSQL ($USE_POSTGRESQL, $POSTGRESQL_URI)"
    grep -qxF "DB_URL=$src" "$env" && grep -qx "DB_TYPE=sqlite" "$env" && grep -qx "DATABASE_URL=" "$env" \
        || fail "after a failed move .env does not point at the SQLite file: $(cat "$env")"

    # L71: a binary without the migrate command moves nothing, and the
    # install stays on SQLite
    printf '#!/bin/sh\nprintf "%%s\\n" "$*" >> "%s"\n' "$calls" > "$RUSTDESK_PATH/neodesk-server"
    run_switch 0 true true ""
    [ ! -s "$calls" ] || fail "a binary without the migrate command ran: $(cat "$calls")"
    [ "$USE_POSTGRESQL" = false ] || fail "without the migrate command the install uses PostgreSQL"
)

# L31: the one-line installer downloads from the fork. The installers
# take their files from the release they install (neodesk.sh, the Docker
# manager, the compose file), never from main's raw files; only a branch
# given for development names one.
test_install_sh_uses_the_fork() (
    unset NEODESK_REPO NEODESK_RAW_BASE NEODESK_BRANCH RELEASE_BASE_URL NEODESK_VERSION
    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/install.sh"
    [ "$NEODESK_REPO" = neo-stk/neodesk ] || fail "install.sh downloads from $NEODESK_REPO"
    [ -z "$NEODESK_RAW_BASE" ] || fail "install.sh takes a branch's files without --branch: $NEODESK_RAW_BASE"
    local own
    own=$(sed -n 's/^NEODESK_VERSION="${NEODESK_VERSION:-\(.*\)}"$/\1/p' "$SCRIPT_ROOT/install/install.sh")
    [ "$(release_base)" = "https://github.com/neo-stk/neodesk/releases/download/v$own" ] \
        || fail "install.sh takes the files of $(release_base), not of its own release v$own"
    NEODESK_VERSION=dev
    [ "$(release_base)" = https://github.com/neo-stk/neodesk/releases/download/dev ] || fail "--version dev takes $(release_base)"
    (
        set -- --branch feature-x
        # shellcheck disable=SC1091
        source "$SCRIPT_ROOT/install/install.sh"
        [ "$NEODESK_RAW_BASE" = https://raw.githubusercontent.com/neo-stk/neodesk/feature-x/install ] \
            || fail "--branch takes $NEODESK_RAW_BASE"
    )
    local docker_base
    docker_base=$(
        unset NEODESK_RAW_BASE NEODESK_BRANCH RELEASE_BASE_URL
        NEODESK_DOCKER_SOURCED=1
        NEODESK_IMAGE_TAG=3.6.0-rc.5
        # shellcheck disable=SC1091
        source "$SCRIPT_ROOT/install/neodesk-docker.sh"
        printf '%s|%s\n' "$NEODESK_RAW_BASE" "$(release_base)"
    )
    [ "$docker_base" = "|https://github.com/neo-stk/neodesk/releases/download/v3.6.0-rc.5" ] \
        || fail "neodesk-docker.sh takes its files from $docker_base"
    local hits
    hits=$(cd "$SCRIPT_ROOT" && grep -nE 'raw\.githubusercontent\.com/[^ "]*/(main|\$\{?INSTALLER_REF|\$\(\$script:INSTALLER_REF)|INSTALLER_REF' \
        install/install.sh install/neodesk.sh install/neodesk.ps1 install/neodesk-docker.sh || true)
    [ -z "$hits" ] || fail "an installer fetches main's raw files: $hits"
    hits=$(cd "$SCRIPT_ROOT" && grep -nE 'raw\.githubusercontent\.com/((neo-stk|neodeskapp)/neodesk/dev/|UNITRONIX/BetterDesk/)|github\.com/(neo-stk|neodeskapp)/neodesk/(blob|tree)/dev/' \
        install/install.sh install/neodesk.sh install/neodesk.ps1 install/neodesk-docker.sh install/docker-compose*.yml README.md || true)
    [ -z "$hits" ] || fail "one-liners name a branch without the current installers: $hits"
)

# The public addresses: neode.sk answers with the newest release's
# installers (/install.sh, /neodesk.sh, /neodesk.ps1, /neodesk-docker.sh)
# and compose files (/install/...). The docs, the compose files' comments
# and the installers' help name them, never main's raw files.
test_public_addresses() (
    local hits
    hits=$(cd "$SCRIPT_ROOT" && grep -nE 'raw\.githubusercontent\.com/(neo-stk|neodeskapp)/neodesk/main/' \
        README.md install/docker-compose*.yml .github/workflows/docker-publish.yml || true)
    [ -z "$hits" ] || fail "the docs name main's raw files: $hits"
    hits=$(cd "$SCRIPT_ROOT" && grep -nE '^#.*raw\.githubusercontent\.com/(neo-stk|neodeskapp)/neodesk/main/|echo .*raw\.githubusercontent\.com/(neo-stk|neodeskapp)/neodesk/main/' \
        install/*.sh || true)
    [ -z "$hits" ] || fail "the installers' help names main's raw files: $hits"
    local want
    for want in 'curl -fsSL https://neode.sk/install.sh | sudo bash' \
        'curl -fsSL https://neode.sk/install/docker-compose.quick.single.yml -o docker-compose.yml' \
        'curl -fsSL https://neode.sk/neodesk.sh | sudo bash' \
        'Invoke-WebRequest https://neode.sk/neodesk.ps1 -OutFile $env:TEMP\neodesk.ps1'; do
        grep -qF -- "$want" "$SCRIPT_ROOT/README.md" || fail "README.md does not show: $want"
    done
    grep -qF 'curl -fsSL https://neode.sk/neodesk.sh | sudo bash' "$SCRIPT_ROOT/install/neodesk.sh" \
        || fail "neodesk.sh's help does not show the install command"
    grep -qF 'curl -fsSL https://neode.sk/install.sh | sudo bash' "$SCRIPT_ROOT/install/install.sh" \
        || fail "install.sh's comment does not show the install command"
)

# The PostgreSQL password goes to psql and the migrate command in the
# environment and to CREATE USER on standard input, never in arguments.
test_postgresql_password_stays_out_of_the_arguments() (
    local temp_dir calls case_line address want_address want_password
    temp_dir=$(mktemp -d)
    trap 'rm -rf "$temp_dir"' EXIT
    calls="$temp_dir/calls"
    mkdir -p "$temp_dir/rustdesk" "$temp_dir/console"
    cat > "$temp_dir/rustdesk/neodesk-server" <<FAKE_SERVER
#!/usr/bin/env bash
# Stands in for the binary: migrate -mode sqlite2pg|pg2sqlite (its commands)
printf '%s|%s\n' "\$*" "\${PGPASSWORD-unset}" >> "$calls"
FAKE_SERVER
    chmod +x "$temp_dir/rustdesk/neodesk-server"

    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    SCRIPT_DIR="$temp_dir"
    RUSTDESK_PATH="$temp_dir/rustdesk"
    CONSOLE_PATH="$temp_dir/console"
    DB_PATH="$RUSTDESK_PATH/db_v2.sqlite3"
    LOG_FILE="$temp_dir/log"
    unset PGPASSWORD
    print_header() { :; }
    press_enter() { :; }
    menu_choose() { MENU_CHOICE="$TEST_MENU_CHOICE"; }
    own_by_service_user() { :; }
    prepare_service_account() { :; }
    systemctl() { :; }
    psql() { printf 'psql %s|%s\n' "$*" "${PGPASSWORD-unset}" >> "$calls"; }
    # no_password WHERE: no call has the password s3/cr@t in its arguments,
    # and at least one got it in the environment
    no_password() {
        if cut -d'|' -f1 "$calls" | grep -qE 's3|cr(@|%40)t'; then fail "$1 has the password in the arguments: $(cat "$calls")"; fi
        grep -qF '|s3/cr@t' "$calls" || fail "$1 did not get the password in the environment: $(cat "$calls")"
    }

    local uri='postgres://nd:s3%2Fcr%40t@db.example.com/nd?sslmode=disable'
    printf 'db' > "$DB_PATH"
    local choice
    for choice in 1 2 3; do
        : > "$calls"
        case "$choice" in
            1) TEST_MENU_CHOICE=1 do_migrate_database <<< $'\n'"$uri" > /dev/null 2>&1 ;;
            2) TEST_MENU_CHOICE=2 do_migrate_database <<< $'\n'"$uri"$'\nn' > /dev/null 2>&1 ;;
            3) TEST_MENU_CHOICE=3 do_migrate_database <<< "$uri"$'\n'"$temp_dir/new.sqlite3" > /dev/null 2>&1 ;;
        esac
        no_password "choice $choice of the migration menu"
        grep -qF 'postgres://nd@db.example.com/nd?sslmode=disable' "$calls" || fail "choice $choice lost a part of the address: $(cat "$calls")"
    done

    printf 'DATABASE_URL=%s\n' "$uri" > "$CONSOLE_PATH/.env"
    local command
    for command in detect_installation do_validate do_diagnostics; do
        : > "$calls"
        ("$command") > /dev/null 2>&1 < /dev/null || true
        no_password "$command"
    done

    while IFS=' ' read -r address want_address want_password; do
        : > "$calls"
        with_postgres "$address" psql {} || fail "$address was refused"
        [ "$(cat "$calls")" = "psql $want_address|$want_password" ] || fail "$address reached psql as $(cat "$calls")"
    done <<'CASES'
postgresql://nd@db/nd postgresql://nd@db/nd unset
postgres://db/nd?user=nd&password=s3&sslmode=require postgres://db/nd?user=nd&sslmode=require s3
postgres://nd:a:b@c@[::1]:5433/nd postgres://nd@[::1]:5433/nd a:b@c
postgres://nd:a\\nb%25@db postgres://nd@db a\\nb%
postgres://h:5432/db?user=me@corp&password=s3 postgres://h:5432/db?user=me@corp s3
postgres://[::1]/db?password=s3&user=me@corp postgres://[::1]/db?user=me@corp s3
postgres://h:5432,h2/db?user=me@corp postgres://h:5432,h2/db?user=me@corp unset
CASES
    : > "$calls"
    for address in 'postgres://nd:s3/x@db/nd' 'postgres://nd:s3?x@db/nd' 'postgres://nd:s3#x@db/nd' 'postgres://nd:12/x@db/nd' 'postgres://nd:12?x@db/nd'; do
        if with_postgres "$address" psql {} 2> /dev/null; then fail "$address can't be read, but was used"; fi
    done
    [ ! -s "$calls" ] || fail "an address that can't be read reached psql: $(cat "$calls")"

    # The database's own account
    : > "$calls"
    as_postgres() { printf 'as_postgres %s\n' "$*" >> "$calls"; [ -t 0 ] || cat >> "$temp_dir/sql"; }
    ensure_postgresql_local_hba_rules() { return 0; }
    POSTGRESQL_USER=nd POSTGRESQL_DB=nd POSTGRESQL_HOST=localhost POSTGRESQL_PORT=5432 POSTGRESQL_PASS="s3/cr@t"
    setup_postgresql_database > /dev/null 2>&1 < /dev/null || fail "setting up the database failed"
    no_password "setting up the database"
    grep -qF "CREATE USER \"nd\" WITH PASSWORD 's3/cr@t'" "$temp_dir/sql" || fail "CREATE USER did not reach psql: $(cat "$temp_dir/sql")"
)

# The Go toolchain is unpacked only when it has the SHA-256 Go publishes,
# from a folder of its own.
test_go_archive_is_checked() (
    local temp_dir sum
    temp_dir=$(mktemp -d)
    trap 'rm -rf "$temp_dir"' EXIT

    set --
    # shellcheck disable=SC1091
    source "$SCRIPT_ROOT/install/neodesk.sh"
    LOG_FILE="$temp_dir/log"
    ARCH_NAME=x86_64
    export TMPDIR="$temp_dir"
    check_go_installed() { return 1; }
    # wget [-q ...] URL -O FILE|-
    wget() {
        local url="" out="" previous="" arg
        for arg in "$@"; do
            [ "$previous" = -O ] && out="$arg"
            case "$arg" in https://*) url="$arg" ;; esac
            previous="$arg"
        done
        case "$url" in
            *.sha256) [ -n "$sum" ] || return 8; printf '%s' "$sum" ;;
            *) printf 'the archive' > "$out" ;;
        esac
    }
    rm() { case "$*" in */usr/local/go*) echo removed >> "$temp_dir/done" ;; *) command rm "$@" ;; esac; }
    tar() {
        local archive="${!#}"
        [ "$(cat "$archive")" = "the archive" ] && [ "$(stat -c %a "$(dirname "$archive")")" = 700 ] && echo unpacked >> "$temp_dir/done"
        exit 0
    }

    for sum in "" "<html>" "$(printf 'another archive' | sha256sum | cut -d' ' -f1)"; do
        if (install_golang) > /dev/null 2>&1; then fail "Go was installed with the sum '$sum'"; fi
        [ ! -e "$temp_dir/done" ] || fail "with the sum '$sum': $(cat "$temp_dir/done")"
        [ -z "$(find "$temp_dir" -name 'neodesk-go.*')" ] || fail "the refused archive stays behind"
    done
    sum=$(printf 'the archive' | sha256sum | cut -d' ' -f1)
    (install_golang) > /dev/null 2>&1 || true
    [ "$(paste -sd ' ' "$temp_dir/done")" = "removed unpacked" ] || fail "an archive with the published sum was not unpacked"
)

test_bounded_go_commands
test_dirty_native_clone
test_native_update_channel
test_native_relay_arguments
test_migration_menus
test_postgresql_switch
test_postgresql_password_stays_out_of_the_arguments
test_go_archive_is_checked
test_migration_menu_keeps_the_live_database
test_install_sh_uses_the_fork
test_public_addresses
test_headers_and_colours
printf 'PASS: native installer regression tests\n'
