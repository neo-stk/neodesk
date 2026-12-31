#!/usr/bin/env bash
# The installer's commands on a real install (L431): neodesk-setup is the
# installer's manager, and neodesk is the command line, a copy of the
# server binary that is root's own and that every user may run (the
# server folder stays closed), and that hands the installer's options to
# neodesk-setup. A local stand-in for neode.sk and the GitHub releases
# serves the installers: a fresh install by the public command (curl
# https://neode.sk/install.sh | sudo bash -s -- --native) with the server
# built from this checkout,
# the command line as a normal user (its help, a list of devices with an
# API token, and what --update says), the installer's options and a bare
# `sudo neodesk` through the new name, an update by neodesk-setup of an
# install whose neodesk is still the link of an earlier build, the update
# of an install whose /usr/local/sbin/neodesk is the old manager
# (3.6.0-rc.4) by that manager, which finds main's raw files gone after
# they moved into install/ and keeps itself, and by the one manual step
# its release notes give (the new neodesk.sh once, from neode.sk), an
# update whose binary does not start (it goes back to the binary from
# before), who runs the server's program and reads the files in its folders,
# and the uninstall. neodesk-setup comes from the release each
# run installs, never from main's raw files. The backups go to
# /opt/neodesk-backups, and the old manager's backups in
# /opt/rustdesk-backups move there, with nothing left at the old place
# (L446).
#
# It installs NeoDesk on this machine and removes it again, so it runs as
# root on a machine that can be thrown away (CI, a sandbox), with systemd
# and the network for the packages:
#
#   sudo bash scripts/test-setup-command.sh
#
# NEODESK_TEST_BINARY: a neodesk-server built from this checkout (else go
# builds one). OLD_MANAGER: the old manager's file (else 3.6.0-rc.4's
# neodesk.sh is downloaded).
set -euo pipefail

SCRIPT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SETUP=/usr/local/sbin/neodesk-setup
CLI=/usr/local/bin/neodesk
OLD=/usr/local/sbin/neodesk
BIN=/opt/neodesk/neodesk-server
BACKUPS=/opt/neodesk-backups
OLD_BACKUPS=/opt/rustdesk-backups
OLD_MANAGER_URL=https://raw.githubusercontent.com/neo-stk/neodesk/v3.6.0-rc.4/neodesk.sh
# A user without root, for the command line
TEST_USER=neodesk-cli-test

fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}

[ "$(id -u)" = 0 ] || fail "run this as root, on a machine that can be thrown away"
[ -d /run/systemd/system ] || fail "this needs systemd"
if [ -e "$BIN" ] || [ -e "$SETUP" ] || [ -e "$OLD" ] || [ -e "$BACKUPS" ] || [ -e "$OLD_BACKUPS" ]; then
    fail "NeoDesk is installed here already; this test needs a machine without it"
fi

WORK=$(mktemp -d)
export NO_COLOR=1

# The server binary of this checkout
if [ -n "${NEODESK_TEST_BINARY:-}" ]; then
    cp "$NEODESK_TEST_BINARY" "$WORK/neodesk-server"
else
    (cd "$SCRIPT_ROOT/neodesk-server" && CGO_ENABLED=0 go build -o "$WORK/neodesk-server" .) \
        || fail "neodesk-server did not build"
fi
chmod 755 "$WORK/neodesk-server"

# The old manager: neodesk.sh of 3.6.0-rc.4, which installed itself as
# /usr/local/sbin/neodesk
if [ -n "${OLD_MANAGER:-}" ]; then
    cp "$OLD_MANAGER" "$WORK/old-manager"
else
    curl -fsSL --retry 3 -o "$WORK/old-manager" "$OLD_MANAGER_URL" || fail "could not download $OLD_MANAGER_URL"
fi
grep -qx 'MANAGER_COMMAND="/usr/local/sbin/neodesk"' "$WORK/old-manager" || fail "$WORK/old-manager is not the old manager"

# What the next release has as neodesk.sh: this checkout's with its top
# made longer, so a copy written over a running script would break that
# script's run
{
    head -n 1 "$SCRIPT_ROOT/install/neodesk.sh"
    for _ in $(seq 1 300); do printf '# The newest installer, as the update fetches it\n'; done
    tail -n +2 "$SCRIPT_ROOT/install/neodesk.sh"
} > "$WORK/newest.sh"

# The stand-in: https://127.0.0.1:8443 answers /install.sh and the like
# with a redirect to the newest release's file, as neode.sk does, and
# serves two releases as GitHub does under /releases/download/<tag>/:
# v9.9.9 with this checkout's installers and binary, v9.9.10 with the
# next neodesk.sh. Each has a SHA256SUMS; the binary of this checkout
# does not carry the key a test could sign with, so the runs take
# --skip-verify (the signature checks have tests of their own). curl
# trusts the stand-in's certificate through CURL_CA_BUNDLE.
STANDIN=https://127.0.0.1:8443
FIRST="$STANDIN/releases/download/v9.9.9"
NEXT="$STANDIN/releases/download/v9.9.10"
mkdir -p "$WORK/www/releases/download/v9.9.9" "$WORK/www/releases/download/v9.9.10"
cp "$SCRIPT_ROOT/install/install.sh" "$SCRIPT_ROOT/install/neodesk.sh" "$WORK/www/releases/download/v9.9.9/"
cp "$WORK/neodesk-server" "$WORK/www/releases/download/v9.9.9/neodesk-server-linux-amd64"
cp "$WORK/newest.sh" "$WORK/www/releases/download/v9.9.10/neodesk.sh"
for d in "$WORK"/www/releases/download/*; do (cd "$d" && sha256sum -- * > SHA256SUMS); done
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=127.0.0.1 \
    -addext subjectAltName=IP:127.0.0.1 -keyout "$WORK/standin.key" -out "$WORK/standin.crt" >/dev/null 2>&1 \
    || fail "could not make the stand-in's certificate"
cat /etc/ssl/certs/ca-certificates.crt "$WORK/standin.crt" > "$WORK/ca-bundle.crt"
export CURL_CA_BUNDLE="$WORK/ca-bundle.crt"
cat > "$WORK/standin.py" <<'PY'
import http.server, os, ssl, sys
root, log, cert, key = sys.argv[1:5]
class Handler(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *a, **k):
        super().__init__(*a, directory=root, **k)
    def log_message(self, fmt, *args):
        with open(log, 'a') as f:
            f.write(self.path + '\n')
    def do_GET(self):
        name = self.path.lstrip('/')
        if name in ('install.sh', 'neodesk.sh', 'neodesk.ps1', 'neodesk-docker.sh') or name.startswith('install/'):
            self.send_response(302)
            self.send_header('Location', '/releases/download/v9.9.9/' + name.split('/')[-1])
            self.end_headers()
            self.log_message('')
            return
        super().do_GET()
server = http.server.ThreadingHTTPServer(('127.0.0.1', 8443), Handler)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(cert, key)
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()
PY
python3 "$WORK/standin.py" "$WORK/www" "$WORK/served" "$WORK/standin.crt" "$WORK/standin.key" &
STANDIN_PID=$!
trap 'kill "$STANDIN_PID" 2>/dev/null || true' EXIT
for _ in $(seq 1 50); do curl -fsS -o /dev/null "$FIRST/SHA256SUMS" 2>/dev/null && break; sleep 0.2; done
curl -fsS -o /dev/null "$FIRST/SHA256SUMS" || fail "the stand-in for neode.sk does not answer"

# curl: main's raw files are gone since they moved into install/, so
# GitHub answers 404 for the address 3.6.0-rc.4's manager fetches itself
# from; the real curl for everything else
mkdir -p "$WORK/stub"
cat > "$WORK/stub/curl" <<EOF
#!/bin/bash
url="\${!#}"
case "\$url" in
    https://raw.githubusercontent.com/*)
        printf '%s\n' "\$url" >> "$WORK/fetched"
        echo "curl: (22) The requested URL returned error: 404" >&2
        exit 22
        ;;
esac
exec "$(command -v curl)" "\$@"
EOF
chmod 755 "$WORK/stub/curl"
export PATH="$WORK/stub:$PATH"

# console_address: the console's address on this machine, HTTPS or HTTP
console_address() {
    local a
    for a in https://127.0.0.1:5443 http://127.0.0.1:3375; do
        if curl -ksf -o /dev/null --max-time 5 "$a/health"; then
            printf '%s\n' "$a"
            return 0
        fi
    done
    return 1
}

# make_token CONSOLE: prints a new API token that may list devices. The
# admin gets a password of the test's own (--reset-password), signs in to
# the console and makes the token there. Neither shows in an output.
make_token() {
    local console=$1 pw jar csrf
    pw=$(openssl rand -hex 16)
    ADMIN_PASSWORD="$pw" neodesk --reset-password < /dev/null > /dev/null 2>&1 || { echo "the password reset failed" >&2; return 1; }
    jar="$WORK/cookies"
    rm -f "$jar"
    curl -ksf -c "$jar" -b "$jar" -o /dev/null "$console/api/auth/login-page" || { echo "no login page" >&2; return 1; }
    csrf=$(awk '$6 ~ /^__csrf/ { print $7 }' "$jar" | head -n 1 | sed 's/%7C.*//; s/|.*//')
    printf '{"username":"admin","password":"%s"}' "$pw" > "$WORK/login.json"
    curl -ksf -c "$jar" -b "$jar" -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
        --data @"$WORK/login.json" -o /dev/null "$console/api/auth/login" || { echo "the admin could not sign in" >&2; return 1; }
    rm -f "$WORK/login.json"
    curl -ksf -c "$jar" -b "$jar" -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
        --data '{"name":"installer test","permissions":["device.view"],"expires_in_days":1}' \
        -o "$WORK/token.json" "$console/api/panel/api-tokens" || { echo "the console made no token" >&2; return 1; }
    sed -n 's/.*"token":"\([^"]*\)".*/\1/p' "$WORK/token.json"
    rm -f "$WORK/token.json" "$jar"
}

# backup_complete WHEN: the server's own account can read all that a backup
# holds, so Back up now in the console is complete and stops no update
backup_complete() {
    local dir
    dir=$(mktemp -d)
    chown neodesk:neodesk "$dir"
    runuser -u neodesk -- env NEODESK_ENV_FILE=/opt/NeoDeskConsole/.env "$BIN" backup --out "$dir" > "$WORK/own-backup.log" 2>&1 \
        || fail "$1 the server can't make a complete backup: $(tail -n 5 "$WORK/own-backup.log")"
    rm -rf "$dir"
}

# ran_cleanly NAME LOG: LOG has no sign of a script that broke while it ran
ran_cleanly() {
    if grep -nE 'syntax error|unexpected end of file|command not found|line [0-9]+: .*: No such file' "$2"; then
        fail "$1 did not run cleanly (lines above); its log: $2"
    fi
}

# new_layout WHEN NEWEST: neodesk-setup is NEWEST, neodesk is a copy of
# the server binary, 0755 and root's own, and nothing is at
# /usr/local/sbin/neodesk
new_layout() {
    [ -x "$SETUP" ] || fail "$1: no $SETUP"
    cmp -s "$SETUP" "$2" || fail "$1: $SETUP is not $2"
    [ -f "$CLI" ] && [ ! -L "$CLI" ] || fail "$1: $CLI is no file of its own: $(ls -l "$CLI" 2>&1)"
    [ "$(stat -c '%U:%G %a' "$CLI")" = "root:root 755" ] || fail "$1: $CLI is $(stat -c '%U:%G %a' "$CLI")"
    cmp -s "$CLI" "$BIN" || fail "$1: $CLI is not the server binary $BIN"
    [ ! -e "$OLD" ] || fail "$1: $OLD is still there: $(head -c 300 "$OLD")"
    [ "$(command -v neodesk)" = "$CLI" ] || fail "$1: neodesk is $(command -v neodesk)"
}

echo "== fresh install by the public command, through the stand-in for neode.sk"
curl -fsSL "$STANDIN/install.sh" | RELEASE_BASE_URL="$FIRST" RELAY_SERVERS=127.0.0.1 bash -s -- --native --skip-verify \
    > "$WORK/install.log" 2>&1 || fail "the install failed: $(tail -n 40 "$WORK/install.log")"
ran_cleanly "the install" "$WORK/install.log"
hash -r
new_layout "after a fresh install" "$SCRIPT_ROOT/install/neodesk.sh"
for f in /install.sh /releases/download/v9.9.9/install.sh /releases/download/v9.9.9/neodesk.sh /releases/download/v9.9.9/neodesk-server-linux-amd64; do
    grep -qxF "$f" "$WORK/served" || fail "the install did not fetch $f: $(tr '\n' ' ' < "$WORK/served")"
done
[ ! -e /opt/neodesk/source ] || fail "the install cloned the repository"
# A fresh install's console is on 3375 (A250), and nothing on 5000
curl -ksf -o /dev/null --retry 30 --retry-delay 2 --retry-connrefused http://127.0.0.1:3375/health \
    || curl -ksf -o /dev/null https://127.0.0.1:5443/health || fail "a fresh install's console answers on neither 3375 nor 5443"
if curl -ksf -o /dev/null --max-time 3 http://127.0.0.1:5000/health; then fail "a fresh install answers on 5000"; fi
backup_complete "after a fresh install"
grep -qx 'CONSOLE_PORT=3375' /opt/NeoDeskConsole/.env || fail "a fresh install's .env does not name 3375: $(grep PORT /opt/NeoDeskConsole/.env 2>&1)"

echo "== the command line for every user"
# The server folder stays closed; the command line is outside it
[ "$(stat -c '%a' "$(dirname "$BIN")")" = 2770 ] || fail "the server folder has mode $(stat -c '%a' "$(dirname "$BIN")")"
id "$TEST_USER" >/dev/null 2>&1 || useradd -m "$TEST_USER" || fail "could not add the user $TEST_USER"
# The user's own HOME, without a config folder of the account that ran
# this script (a runner keeps XDG_CONFIG_HOME through sudo and runuser)
as_user() { runuser -u "$TEST_USER" -- env -u XDG_CONFIG_HOME HOME="/home/$TEST_USER" PATH=/usr/local/bin:/usr/bin:/bin "$@"; }
out=$(as_user neodesk --help 2>&1) || fail "neodesk --help as a normal user: $out"
case "$out" in *"neodesk devices list"*) ;; *) fail "neodesk --help as a normal user is not the command line's: $out" ;; esac
code=0
out=$(as_user neodesk --update < /dev/null 2>&1) || code=$?
[ "$code" != 0 ] || fail "neodesk --update as a normal user reported success: $out"
case "$out" in *"sudo neodesk --update"*) ;; *) fail "neodesk --update as a normal user does not say to run it with sudo: $out" ;; esac
# An API token, made as the console makes them, signed in with a password
console=$(console_address) || fail "the console answers neither on https://127.0.0.1:5443 nor on http://127.0.0.1:3375"
make_token "$console" > "$WORK/token" || fail "no API token"
install -o "$TEST_USER" -m 600 "$WORK/token" "/home/$TEST_USER/token"
code=0
out=$(as_user neodesk --url "$console" --insecure --token-file "/home/$TEST_USER/token" devices list 2>&1) || code=$?
[ "$code" = 0 ] || fail "neodesk devices list as a normal user with a token: exit $code: $out"
if grep -qF -f "$WORK/token" <<< "$out"; then fail "neodesk devices list printed the token"; fi
# The same when XDG_CONFIG_HOME still names a folder of another account
# that the user can't read, as sudo and runuser leave it: the address and
# the token are given, so no config file is needed
mkdir -p "$WORK/closed-config" && chmod 700 "$WORK/closed-config"
code=0
out=$(runuser -u "$TEST_USER" -- env XDG_CONFIG_HOME="$WORK/closed-config" HOME="/home/$TEST_USER" PATH=/usr/local/bin:/usr/bin:/bin \
    neodesk --url "$console" --insecure --token-file "/home/$TEST_USER/token" devices list 2>&1) || code=$?
[ "$code" = 0 ] || fail "neodesk devices list as a normal user whose XDG_CONFIG_HOME it can't read: exit $code: $out"
rm -f "$WORK/token" "/home/$TEST_USER/token"

echo "== the command line and the installer's options through neodesk"
out=$(neodesk --version 2>&1) || fail "neodesk --version: $out"
case "$out" in "neodesk "*) ;; *) fail "neodesk --version is not the command line's: $out" ;; esac
out=$(neodesk --update --help 2>&1) || fail "neodesk --update --help: $out"
case "$out" in *"Usage: sudo neodesk-setup"*"--reset-password"*) ;; *) fail "neodesk --update --help is not the installer's help: $out" ;; esac
out=$(neodesk --check-permissions < /dev/null 2>&1) || fail "neodesk --check-permissions failed: $out"
case "$out" in *"management capabilities are ready"*) ;; *) fail "neodesk --check-permissions did not reach the installer: $out" ;; esac
code=0
out=$(neodesk --set-config 2>&1) || code=$?
[ "$code" = 1 ] && [ "$out" = "ERROR: --set-config requires KEY=VALUE" ] || fail "neodesk --set-config: exit $code: $out"
code=0
out=$(neodesk < /dev/null 2>&1) || code=$?
case "$code $out" in "2 "*"neodesk-setup"*) ;; *) fail "a bare neodesk without a terminal: exit $code: $out" ;; esac
out=$(printf '0\n' | NEODESK_CLASSIC_MENU=1 script -qec neodesk /dev/null 2>&1 | tr -d '\r') || true
case "$out" in *"MAIN MENU"*"Goodbye"*) ;; *) fail "a bare sudo neodesk on a terminal did not open the menu: $out" ;; esac

echo "== update by neodesk-setup, from the link of an earlier build"
# neodesk as the link into the server folder that builds before
# 3.6.0-rc.5 placed, and a newer binary: the update copies it to neodesk
ln -sfn "$BIN" "$CLI"
cp "$WORK/neodesk-server" "$WORK/neodesk-server-next"
printf 'the next release\n' >> "$WORK/neodesk-server-next"
inode=$(stat -c %i "$SETUP")
: > "$WORK/served"
RELEASE_BASE_URL="$NEXT" neodesk --update --binary "$WORK/neodesk-server-next" --skip-verify < /dev/null > "$WORK/update.log" 2>&1 \
    || fail "neodesk --update failed: $(tail -n 40 "$WORK/update.log")"
grep -qxF /releases/download/v9.9.10/neodesk.sh "$WORK/served" || fail "neodesk-setup did not come from the release: $(tr '\n' ' ' < "$WORK/served")"
ran_cleanly "neodesk --update" "$WORK/update.log"
grep -qE 'neodesk-server is up to date|Updated to' "$WORK/update.log" || fail "the update did not finish: $(tail -n 20 "$WORK/update.log")"
[ "$(stat -c %i "$SETUP")" != "$inode" ] || fail "neodesk-setup was written over while it ran"
new_layout "after neodesk --update" "$WORK/newest.sh"
cmp -s "$CLI" "$WORK/neodesk-server-next" || fail "the update did not copy the new binary to $CLI"
ls "$BACKUPS"/neodesk_backup_*.tar.gz >/dev/null 2>&1 || fail "the update left no backup in $BACKUPS"
backup_complete "after neodesk --update"
[ ! -e "$OLD_BACKUPS" ] || fail "$OLD_BACKUPS is there after a fresh install and an update"

echo "== files in the server's folders are read as its account"
# in_installer CODE: CODE with the installer's functions, for this install
in_installer() {
    { printf 'set --\nsource %q\nRUSTDESK_PATH=/opt/neodesk CONSOLE_PATH=/opt/NeoDeskConsole\n' "$SCRIPT_ROOT/install/neodesk.sh"; printf '%s\n' "$1"; } > "$WORK/in-installer.sh"
    bash "$WORK/in-installer.sh" < /dev/null 2>&1
}
SECRET=/root/nd-only-root-reads
printf 'DATABASE_URL=only root reads this\n' > "$SECRET"
chmod 600 "$SECRET"
# not_shown WHAT: the text of $SECRET is in no file below the server's folders
not_shown() {
    if grep -rlsa 'only root reads this' /opt/neodesk /opt/NeoDeskConsole; then fail "$1 (files above)"; fi
}
as_account() { runuser -u neodesk -- "$@"; }
as_account cp -p /opt/neodesk/ssl/neodesk.key /opt/neodesk/ssl/key.kept
as_account ln -sfn "$SECRET" /opt/neodesk/ssl/neodesk.key
out=$(in_installer 'deploy_ssl_material_to_rustdesk_dir "$RUSTDESK_PATH/ssl/neodesk.crt" "$RUSTDESK_PATH/ssl/neodesk.key"') \
    && fail "a key the account can't read was put in: $out"
not_shown "the certificate made in place took a file the account can't read"
as_account ln -sfn "$SECRET" /opt/neodesk/ssl/given.key
out=$(in_installer 'deploy_ssl_material_to_rustdesk_dir "$RUSTDESK_PATH/ssl/neodesk.crt" "$RUSTDESK_PATH/ssl/given.key"') \
    && fail "a given key the account can't read was put in: $out"
not_shown "a given key below the server's folder was not read as the service account"
as_account rm -f /opt/neodesk/ssl/given.key
# The same behind a link above it, and with the folder ssl as one
mkdir -m 700 /root/nd-given
cp "$SECRET" /root/nd-given/neodesk.crt
cp "$SECRET" /root/nd-given/neodesk.key
as_account ln -s /root/nd-given /opt/neodesk/given
out=$(in_installer 'deploy_ssl_material_to_rustdesk_dir "$RUSTDESK_PATH/given/neodesk.crt" "$RUSTDESK_PATH/given/neodesk.key"') \
    && fail "a given certificate behind a link was put in: $out"
not_shown "a given certificate behind a link was not read as the service account"
as_account mv /opt/neodesk/ssl /opt/neodesk/ssl.kept
as_account ln -s /root/nd-given /opt/neodesk/ssl
out=$(in_installer 'deploy_ssl_material_to_rustdesk_dir "$RUSTDESK_PATH/ssl/neodesk.crt" "$RUSTDESK_PATH/ssl/neodesk.key"') \
    && fail "a certificate folder behind a link counts as put in: $out"
case "$out" in *"can't read /opt/neodesk/ssl/neodesk.crt"*) ;; *) fail "the link is not said: $out" ;; esac
as_account rm /opt/neodesk/ssl /opt/neodesk/given
as_account mv /opt/neodesk/ssl.kept /opt/neodesk/ssl
rm -rf /root/nd-given
as_account mv -fT /opt/neodesk/ssl/key.kept /opt/neodesk/ssl/neodesk.key
# The settings behind a link are what the account may read
as_account mv /opt/NeoDeskConsole/.env /opt/NeoDeskConsole/env.kept
as_account ln -s "$SECRET" /opt/NeoDeskConsole/.env
out=$(in_installer 'env_database_url "$CONSOLE_PATH/.env"')
case "$out" in *"only root reads this"*) fail "the settings were not read as the service account" ;; esac
as_account mv -fT /opt/NeoDeskConsole/env.kept /opt/NeoDeskConsole/.env
# Root's environment stays with root, the commands get their settings
out=$(ND_ROOTS_TOKEN=token UPDATE_GITHUB_BRANCH=dev in_installer 'run_as_service_user env')
case "$out" in *ND_ROOTS_TOKEN*) fail "root's environment went along: $out" ;; esac
case "$out" in *UPDATE_GITHUB_BRANCH=dev*HOME=/*|*HOME=/*UPDATE_GITHUB_BRANCH=dev*) ;; *) fail "the settings of the commands did not go along: $out" ;; esac
# The admin's sign-in goes into the data folder itself
as_account mv /opt/NeoDeskConsole/data /opt/NeoDeskConsole/data.kept
as_account ln -s /tmp /opt/NeoDeskConsole/data
in_installer 'save_admin_credentials "$CONSOLE_PATH/data/.admin_credentials" secret test' > /dev/null || true
[ ! -e /tmp/.admin_credentials ] || fail "the admin's sign-in went behind a link"
as_account rm /opt/NeoDeskConsole/data
as_account mv /opt/NeoDeskConsole/data.kept /opt/NeoDeskConsole/data
in_installer 'save_admin_credentials "$CONSOLE_PATH/data/.admin_credentials" secret test' > /dev/null
[ "$(stat -c '%U %a' /opt/NeoDeskConsole/data/.admin_credentials)" = "root 600" ] || fail "the admin's sign-in was not saved"
rm -f /opt/NeoDeskConsole/data/.admin_credentials
# Only a folder root alone may write counts as certbot's
in_installer 'only_root_writes /etc/ssl && ! only_root_writes /opt/neodesk/ssl && ! only_root_writes /tmp && ! only_root_writes /etc/../tmp' \
    || fail "the folders only root writes are told apart wrongly"

echo "== the server's program runs as its own account"
# One that notes who runs it, on which terminal, and goes on as the binary
printf '#!/bin/sh\n# upgrade-env --from FILE, backup [--out DIR], verify-release --manifest FILE, neodesk-setup\necho "$(id -u) $(ps -o tty= -p $$)" >> /var/lib/neodesk/ran\nexec /opt/neodesk/real/neodesk-server "$@"\n' > "$WORK/noting-server"
runuser -u neodesk -- sh -c 'cd /opt/neodesk && mkdir -p real && mv neodesk-server real/ && cat > neodesk-server && chmod 755 neodesk-server' < "$WORK/noting-server"
script -qec 'neodesk --check-permissions' /dev/null > /dev/null 2>&1 < /dev/null || fail "neodesk --check-permissions on a terminal failed"
RELEASE_BASE_URL="$NEXT" neodesk --update --binary "$WORK/neodesk-server-next" --skip-verify < /dev/null > "$WORK/noting-update.log" 2>&1 \
    || fail "the update failed: $(tail -n 40 "$WORK/noting-update.log")"
[ -s /var/lib/neodesk/ran ] || fail "the server's program did not run"
if grep -v "^$(id -u neodesk) ?$" /var/lib/neodesk/ran; then fail "the server's program ran as another account or on the terminal (lines above)"; fi
rm -rf /var/lib/neodesk/ran /opt/neodesk/real
new_layout "after the update of that program" "$WORK/newest.sh"
# The copy for the command line is read as the account, has an end, and is
# readable by others once it is checked
printf 'only root reads this\n' > "$SECRET"
chmod 600 "$SECRET"
as_account mv "$BIN" "$BIN.kept"
for target in "$SECRET" /dev/zero; do
    as_account ln -sfn "$target" "$BIN"
    out=$(in_installer "copy=$WORK/copy; : > \$copy; chmod 600 \$copy
        fetch_release_file() { stat -c 'mode %a' \$copy; head -c 100 \$copy | tr -d '\\0'; echo 404; }
        installed_version() { :; }
        fetch_release_file x y z
        checked_server_binary \$copy && echo checked
        stat -c 'size %s' \$copy") || true
    case "$out" in *"only root reads this"*|*checked*) fail "the copy took $target: $out" ;; esac
    case "$out" in *"mode 600"*) ;; *) fail "the copy was open before its check: $out" ;; esac
    [ "$(stat -c %a "$WORK/copy")" = 600 ] || fail "the copy is open before it is checked"
    [ "$(stat -c %s "$WORK/copy")" -le 419430400 ] || fail "the copy has no end"
    rm -f "$WORK/copy"
done
# A pipe in the program's place says nothing and holds nothing up
as_account rm -f "$BIN"
as_account mkfifo -m 755 "$BIN"
out=$(timeout 20 bash -c "$(declare -f in_installer); SCRIPT_ROOT='$SCRIPT_ROOT' WORK='$WORK'
    in_installer 'binary_has_subcommands || binary_verifies_releases || echo \"no program\"; echo \"sum \$(file_sum \"\$(server_binary_path)\")\"'") || fail "a pipe in the program's place held the installer up: $out"
case "$out" in *"no program"*"sum"*) ;; *) fail "a pipe in the program's place: $out" ;; esac
as_account rm -f "$BIN"
rm -f "$SECRET"
as_account mv -fT "$BIN.kept" "$BIN"

echo "== an update whose binary does not come up goes back"
# A binary that answers -version and names the commands of a release, but
# does not start a server
{
    printf '#!/bin/sh
'
    printf '# upgrade-env --from FILE; verify-release; neodesk-setup; migrate -mode sqlite2pg; backup [--out DIR]
'
    printf '[ "$1" = -version ] && { echo "neodesk-server 0.0.0 (does not start)"; exit 0; }
exit 1
'
} > "$WORK/broken-server"
chmod 755 "$WORK/broken-server"
code=0
neodesk --update --binary "$WORK/broken-server" < /dev/null > "$WORK/broken-update.log" 2>&1 || code=$?
ran_cleanly "the update to a binary that does not start" "$WORK/broken-update.log"
[ "$code" != 0 ] || fail "an update to a binary that does not start reported success"
grep -q 'putting the previous one back' "$WORK/broken-update.log" || fail "the failed update did not go back: $(tail -n 20 "$WORK/broken-update.log")"
cmp -s "$BIN" "$WORK/neodesk-server-next" || fail "the binary from before is not back"
systemctl is-active --quiet neodesk-server || fail "the server does not run after the way back"
out=$(neodesk --version 2>&1) || fail "neodesk --version after the way back: $out"

echo "== update of an install with the old manager (3.6.0-rc.4)"
rm -f "$SETUP" "$CLI"
install -m 0755 "$WORK/old-manager" "$OLD"
hash -r
[ "$(command -v neodesk)" = "$OLD" ] || fail "the old manager is not the neodesk command: $(command -v neodesk)"
: > "$WORK/fetched"
neodesk --update --binary "$WORK/neodesk-server" < /dev/null > "$WORK/old-update.log" 2>&1 \
    || fail "the old manager's update failed: $(tail -n 40 "$WORK/old-update.log")"
ran_cleanly "the old manager's update" "$WORK/old-update.log"
grep -qE 'neodesk-server is up to date|Updated to' "$WORK/old-update.log" || fail "the old manager's update did not finish"
# It asked for main's raw neodesk.sh, got the 404 and kept itself
grep -q '^https://raw.githubusercontent.com/neodeskapp/neodesk/main/neodesk.sh$' "$WORK/fetched" \
    || fail "the old manager did not ask for main's raw file: $(cat "$WORK/fetched")"
cmp -s "$OLD" "$WORK/old-manager" || fail "the old manager changed although main's raw file is gone"
systemctl is-active --quiet neodesk-server || fail "the server does not run after the old manager's update"
old_backup=$(ls -1t "$OLD_BACKUPS"/neodesk_backup_*.tar.gz 2>/dev/null | head -n 1)
[ -n "$old_backup" ] || fail "the old manager made no backup in $OLD_BACKUPS"
# The one manual step of the release notes: the new neodesk.sh once,
# from neode.sk. It takes neodesk-setup from the release and moves the
# old manager and its backups.
: > "$WORK/served"
curl -fsSL "$STANDIN/neodesk.sh" | RELEASE_BASE_URL="$NEXT" bash -s -- --update --binary "$WORK/neodesk-server" --skip-verify \
    > "$WORK/manual-step.log" 2>&1 || fail "the manual step failed: $(tail -n 40 "$WORK/manual-step.log")"
ran_cleanly "the manual step" "$WORK/manual-step.log"
grep -qxF /releases/download/v9.9.10/neodesk.sh "$WORK/served" || fail "the manual step did not take neodesk-setup from the release"
hash -r
new_layout "after the manual step" "$WORK/newest.sh"
backup_complete "after the update from 3.6.0-rc.4"
out=$(neodesk --check-permissions < /dev/null 2>&1) || fail "neodesk --check-permissions after the manual step: $out"
case "$out" in *"management capabilities are ready"*) ;; *) fail "the first call after the manual step: $out" ;; esac
# The old manager's backups moved, and nothing is left at the old place
[ ! -e "$OLD_BACKUPS" ] && [ ! -L "$OLD_BACKUPS" ] || fail "$OLD_BACKUPS is still there: $(ls -ld "$OLD_BACKUPS" 2>&1)"
[ -f "$BACKUPS/$(basename "$old_backup")" ] || fail "the old manager's backup did not move to $BACKUPS"
tar -tzf "$BACKUPS/$(basename "$old_backup")" >/dev/null || fail "the old manager's backup cannot be read at $BACKUPS"
# The command line's own calls work from then on
out=$(neodesk --version 2>&1) || fail "neodesk --version after the move: $out"
case "$out" in "neodesk "*) ;; *) fail "neodesk --version after the move: $out" ;; esac

echo "== uninstall"
neodesk --uninstall --purge < /dev/null > "$WORK/uninstall.log" 2>&1 \
    || fail "neodesk --uninstall --purge failed: $(tail -n 40 "$WORK/uninstall.log")"
ran_cleanly "the uninstall" "$WORK/uninstall.log"
for f in "$SETUP" "$CLI" "$OLD" "$BIN"; do
    [ ! -e "$f" ] && [ ! -L "$f" ] || fail "the uninstall left $f"
done
userdel -r "$TEST_USER" >/dev/null 2>&1 || true

rm -rf "$WORK"
echo "PASS: the installer's commands on a real install"
