#!/bin/bash
# Unit tests for neodesk-docker.sh host updater (run-update-request, rollback,
# symlink safety, version validation, auto-rollback on health failure).
set -Eeuo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT/install/neodesk-docker.sh"

PASS=0
FAIL=0
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

ok_test() { PASS=$((PASS + 1)); printf 'PASS: %s\n' "$1"; }
fail_test() { FAIL=$((FAIL + 1)); printf 'FAIL: %s (%s)\n' "$1" "$2" >&2; }

# 1. Compose files bind-mount host-updater and never mount docker.sock on the neodesk service.
for f in "$ROOT/install/docker-compose.quick.single.yml" "$ROOT/install/docker-compose.quick.single.macvlan.yml"; do
    neodesk_block=$(awk '/^  neodesk:/{flag=1} /^  [a-z]/ && !/^  neodesk:/{flag=0} flag && !/^[[:space:]]*#/' "$f")
    if printf '%s\n' "$neodesk_block" | grep -q ':/app/data/host-updater' && ! printf '%s\n' "$neodesk_block" | grep -q 'docker\.sock'; then
        ok_test "compose $(basename "$f") mounts host-updater without docker.sock"
    else
        fail_test "compose $(basename "$f")" "missing host-updater mount or contains docker.sock"
    fi
done

# Helper to run a test subshell with neodesk-docker.sh sourced and docker/compose stubbed.
run_case() {
    local name="$1" body="$2"
    local dir="$TMP/$name"
    mkdir -p "$dir/install/updater" "$dir/backups"
    printf 'NEODESK_IMAGE_TAG=4.1.0\n' > "$dir/install/.env"
    printf 'services:\n  neodesk:\n    image: ghcr.io/neo-stk/neodesk:4.1.0\n' > "$dir/install/docker-compose.yml"
    if bash -Eeuo pipefail -c "
        export NEODESK_DOCKER_SOURCED=1
        export NEODESK_DIR='$dir/install'
        source '$SCRIPT'
        $body
    "; then
        ok_test "$name"
    else
        fail_test "$name" "assertion failed"
    fi
}

# 2. Symlink request.json is refused and removed.
run_case "symlink-request-refused" '
    target="$NEODESK_DIR/outside.json"
    printf "{\"action\":\"install\",\"version\":\"4.2.0\"}\n" > "$target"
    ln -s "$target" "$NEODESK_DIR/updater/request.json"
    if ( do_run_update_request ) 2>/dev/null; then
        echo "expected failure on symlink request.json" >&2
        exit 1
    fi
    [ ! -L "$NEODESK_DIR/updater/request.json" ]
    [ -f "$target" ]
'

# 3. Symlink updater dir is refused.
run_case "symlink-dir-refused" '
    rm -rf "$NEODESK_DIR/updater"
    mkdir -p "$NEODESK_DIR/real-updater"
    ln -s "$NEODESK_DIR/real-updater" "$NEODESK_DIR/updater"
    if ( do_run_update_request ) 2>/dev/null; then
        echo "expected failure on symlink updater dir" >&2
        exit 1
    fi
'

# 4. Oversized request.json (> 4096 bytes) is refused and removed.
run_case "oversized-request-refused" '
    python3 -c "print(\"{\\\"action\\\":\\\"install\\\",\\\"pad\\\":\\\"\" + \"a\"*5000 + \"\\\"}\")" > "$NEODESK_DIR/updater/request.json"
    if ( do_run_update_request ) 2>/dev/null; then
        echo "expected failure on oversized request" >&2
        exit 1
    fi
    [ ! -f "$NEODESK_DIR/updater/request.json" ]
    grep -q "\"outcome\":\"failed\"" "$NEODESK_DIR/updater/result.json"
'

# 5. Version validation rejects bad strings and dev on stable channel, accepts semver and dev on dev channel.
run_case "version-validation" '
    validate_update_version "4.2.0"
    validate_update_version "4.2.0-rc.1"
    ! validate_update_version "latest"
    ! validate_update_version "4.2.0;id"
    ! validate_update_version "../evil"
    ! validate_update_version "dev"
    printf "UPDATE_GITHUB_BRANCH=dev\n" >> "$NEODESK_DIR/.env"
    validate_update_version "dev"
'

# 6. Bad version in request.json writes failed result and deletes request.json.
run_case "bad-version-request-refused" '
    server_version() { echo "neodesk-server 4.1.0"; }
    printf "{\"action\":\"install\",\"version\":\"4.2.0;rm -rf /\"}\n" > "$NEODESK_DIR/updater/request.json"
    if do_run_update_request 2>/dev/null; then
        echo "expected failure on bad version" >&2
        exit 1
    fi
    [ ! -f "$NEODESK_DIR/updater/request.json" ]
    grep -q "\"outcome\":\"failed\"" "$NEODESK_DIR/updater/result.json"
'

# 6b. The answer files replace what has their name in the shared folder, are
# made outside it, and say nothing of a request that was refused.
run_case "answers-replace-what-is-there" '
    server_version() { echo "neodesk-server 4.1.0"; }
    kept="$NEODESK_DIR/kept.txt"
    printf "kept\n" > "$kept"
    ln -s "$kept" "$NEODESK_DIR/updater/result.json"
    # The folder stays busy while the answers are written
    busy() { ln -sfn "$kept" "$NEODESK_DIR/updater/.result.json.tmp.$$"; ln -sfn "$kept" "$NEODESK_DIR/updater/.progress.json.tmp.$$"; }
    rm() { command rm "$@"; busy; }
    chmod() { command chmod "$@"; busy; }
    busy
    printf "{\"action\":\"say /tmp/x here\"}\n" > "$NEODESK_DIR/updater/request.json"
    if do_run_update_request 2>/dev/null; then
        echo "expected failure on an unknown action" >&2
        exit 1
    fi
    write_progress_json "install" "4.2.0" "download" "now"
    [ "$(cat "$kept")" = kept ]
    [ -f "$NEODESK_DIR/updater/result.json" ] && [ ! -L "$NEODESK_DIR/updater/result.json" ]
    grep -q "\"outcome\":\"failed\"" "$NEODESK_DIR/updater/result.json"
    grep -q "\"step\":\"download\"" "$NEODESK_DIR/updater/progress.json"
    ! grep -q "/tmp/x" "$NEODESK_DIR/updater/result.json"
    [ -z "$(find "$NEODESK_DIR" -maxdepth 1 -name ".updater*" -o -maxdepth 1 -name ".update-request*")" ]
'

# 6c. A request that is a folder is taken away, so it does not come up again.
run_case "folder-request-refused" '
    mkdir "$NEODESK_DIR/updater/request.json"
    if ( do_run_update_request ) 2>/dev/null; then
        echo "expected failure on a folder as request.json" >&2
        exit 1
    fi
    [ ! -e "$NEODESK_DIR/updater/request.json" ]
'

# 6d. A host without python3 reads the request too, with any awk.
run_case "request-without-python" '
    command() { [ "$*" != "-v python3" ] && builtin command "$@"; }
    if awk --posix "BEGIN { exit }" 2>/dev/null; then awk() { builtin command awk --posix "$@"; }; fi
    f="$NEODESK_DIR/request"
    printf "{\n  \"action\": \"install\",\n  \"version\": \"4.2.0\",\n  \"by\": \"admin\"\n}\n" > "$f"
    [ "$(parse_request_field "$f" action)" = install ]
    [ "$(parse_request_field "$f" version)" = 4.2.0 ]
    [ "$(parse_request_field "$f" nothing)" = "" ]
'

# 6e. An update to a release older than this manager, or to a candidate of its
# release, runs that image and leaves the manager as it is.
run_case "older-release-keeps-the-manager" '
    VERSION=4.2.0
    CALLED="$NEODESK_DIR/manager.log"
    server_version() { echo "neodesk-server 4.1.0"; }
    keep_settings() { mkdir -p "$NEODESK_DIR/before"; echo "$NEODESK_DIR/before"; }
    container_image_id() { echo "sha256:oldimg"; }
    docker() { echo "ghcr.io/neo-stk/neodesk:4.1.0"; }
    write_settings() { printf "NEODESK_IMAGE_TAG=%s\n" "$NEODESK_IMAGE_TAG_SET" > "$NEODESK_DIR/.env"; }
    write_compose_file() { return 0; }
    pull_image() { return 0; }
    set_data_path() { return 0; }
    image_id() { echo "sha256:newimg"; }
    compose() { return 0; }
    compose_quiet() { return 0; }
    backup_volumes() { echo "$NEODESK_DIR/backups/pre.tar.gz"; }
    wait_healthy() { return 0; }
    remember_applied() { return 0; }
    update_manager_copy() { echo "$NEODESK_IMAGE_TAG_SET" >> "$CALLED"; }
    for ver in 4.1.9 4.2.0-rc.1 4.2.0 4.3.0-rc.1; do
        printf "{\"action\":\"install\",\"version\":\"%s\"}\n" "$ver" > "$NEODESK_DIR/updater/request.json"
        do_run_update_request
        grep -qx "NEODESK_IMAGE_TAG=$ver" "$NEODESK_DIR/.env"
        grep -q "\"to\":\"$ver\",\"outcome\":\"updated\"" "$NEODESK_DIR/updater/result.json"
    done
    [ "$(tr "\n" " " < "$CALLED")" = "4.2.0 4.3.0-rc.1 " ]
'

# 7. Successful install updates helper.json previous_version, writes result.json updated, cleans progress.json.
run_case "install-success" '
    VERSION=4.1.0
    STEPS_LOG="$NEODESK_DIR/steps.log"
    server_version() { echo "neodesk-server 4.1.0"; }
    keep_settings() { local d="$NEODESK_DIR/before"; mkdir -p "$d"; cp "$NEODESK_DIR/.env" "$d/"; cp "$NEODESK_DIR/docker-compose.yml" "$d/"; echo "$d"; }
    container_image_id() { echo "sha256:oldimg"; }
    docker() { echo "ghcr.io/neo-stk/neodesk:4.1.0"; }
    write_settings() { printf "NEODESK_IMAGE_TAG=%s\n" "$NEODESK_IMAGE_TAG_SET" > "$NEODESK_DIR/.env"; }
    write_compose_file() { return 0; }
    pull_image() { echo "pull:$SKIP_VERIFY:$NEODESK_IMAGE_TAG_SET" >> "$STEPS_LOG"; }
    set_data_path() { return 0; }
    image_id() { echo "sha256:newimg"; }
    compose() { echo "compose:$*" >> "$STEPS_LOG"; }
    compose_quiet() { echo "compose_quiet:$*" >> "$STEPS_LOG"; }
    backup_volumes() { local b="$NEODESK_DIR/backups/pre.tar.gz"; mkdir -p "$(dirname "$b")"; touch "$b"; echo "$b"; }
    wait_healthy() { return 0; }
    remember_applied() { return 0; }
    # The manager of the release comes with it, before the answer is there
    update_manager_copy() { [ ! -f "$NEODESK_DIR/updater/result.json" ] && echo "manager:$NEODESK_IMAGE_TAG_SET" >> "$STEPS_LOG"; }

    printf "{\"action\":\"install\",\"version\":\"4.2.0\"}\n" > "$NEODESK_DIR/updater/request.json"
    do_run_update_request
    grep -qx "manager:4.2.0" "$STEPS_LOG"
    [ ! -f "$NEODESK_DIR/updater/request.json" ]
    [ ! -f "$NEODESK_DIR/updater/progress.json" ]
    grep -q "pull:false:4.2.0" "$STEPS_LOG"
    grep -q "\"outcome\":\"updated\"" "$NEODESK_DIR/updater/result.json"
    grep -q "\"previous_version\":\"4.1.0\"" "$NEODESK_DIR/updater/helper.json"
'

# 7b. A release that is refused leaves the settings as they were, and the
# answer says why.
run_case "install-refused-says-why" '
    server_version() { echo "neodesk-server 4.1.0"; }
    container_image_id() { echo "sha256:oldimg"; }
    docker() { echo "ghcr.io/neo-stk/neodesk:4.1.0"; }
    write_settings() { printf "NEODESK_IMAGE_TAG=%s\n" "$NEODESK_IMAGE_TAG_SET" > "$NEODESK_DIR/.env"; }
    write_compose_file() { return 0; }
    pull_image() { die "The list of the images is \"wrong\"." "Try again."; }
    printf "{\"action\":\"install\",\"version\":\"4.2.0\"}\n" > "$NEODESK_DIR/updater/request.json"
    if do_run_update_request 2>/dev/null; then
        echo "expected failure on a refused release" >&2
        exit 1
    fi
    grep -qx "NEODESK_IMAGE_TAG=4.1.0" "$NEODESK_DIR/.env"
    [ ! -f "$NEODESK_DIR/updater/progress.json" ]
    grep -qF "\"outcome\":\"failed\"" "$NEODESK_DIR/updater/result.json"
    grep -qF "Could not fetch or verify release 4.2.0. The list of the images is \\\"wrong\\\"." "$NEODESK_DIR/updater/result.json"
    [ -z "$(find "$NEODESK_DIR" -maxdepth 1 -name ".updater*")" ]
'

# 8. Failed health check triggers automatic rollback and writes outcome rolled_back.
run_case "install-health-fail-auto-rollback" '
    RESTORED_FILE="$NEODESK_DIR/restored.log"
    server_version() { echo "neodesk-server 4.1.0"; }
    keep_settings() { local d="$NEODESK_DIR/before"; mkdir -p "$d"; cp "$NEODESK_DIR/.env" "$d/"; cp "$NEODESK_DIR/docker-compose.yml" "$d/"; echo "$d"; }
    container_image_id() { echo "sha256:oldimg"; }
    docker() { echo "docker:$*" >> "$RESTORED_FILE"; echo "ghcr.io/neo-stk/neodesk:4.1.0"; }
    write_settings() { printf "NEODESK_IMAGE_TAG=%s\n" "$NEODESK_IMAGE_TAG_SET" > "$NEODESK_DIR/.env"; }
    write_compose_file() { return 0; }
    pull_image() { return 0; }
    set_data_path() { return 0; }
    image_id() { echo "sha256:newimg"; }
    compose() { return 0; }
    compose_quiet() { return 0; }
    backup_volumes() { local b="$NEODESK_DIR/backups/pre.tar.gz"; mkdir -p "$(dirname "$b")"; touch "$b"; echo "$b"; }
    restore_volumes() { echo "restored:$1" >> "$RESTORED_FILE"; }
    HEALTH_CALLS=0
    wait_healthy() { HEALTH_CALLS=$((HEALTH_CALLS + 1)); [ "$HEALTH_CALLS" -gt 1 ]; }

    printf "{\"action\":\"install\",\"version\":\"4.2.0\"}\n" > "$NEODESK_DIR/updater/request.json"
    if do_run_update_request 2>/dev/null; then
        echo "expected non-zero exit on rollback" >&2
        exit 1
    fi
    [ ! -f "$NEODESK_DIR/updater/progress.json" ]
    grep -q "NEODESK_IMAGE_TAG=4.1.0" "$NEODESK_DIR/.env"
    grep -q "restored:" "$RESTORED_FILE"
    grep -q "\"outcome\":\"rolled_back\"" "$NEODESK_DIR/updater/result.json"
'

# 8b. What the way back could not do is in the answer: the previous version
# does not start either, or the data could not be put back.
WAY_BACK='
    server_version() { echo "neodesk-server 4.1.0"; }
    keep_settings() { local d="$NEODESK_DIR/before"; mkdir -p "$d"; cp "$NEODESK_DIR/.env" "$NEODESK_DIR/docker-compose.yml" "$d/"; echo "$d"; }
    container_image_id() { echo "sha256:oldimg"; }
    docker() { echo "ghcr.io/neo-stk/neodesk:4.1.0"; }
    write_settings() { return 0; }
    write_compose_file() { return 0; }
    pull_image() { return 0; }
    set_data_path() { return 0; }
    image_id() { echo "sha256:newimg"; }
    compose() { return 0; }
    compose_quiet() { return 0; }
    backup_volumes() { echo "$NEODESK_DIR/backups/pre.tar.gz"; }
    printf "{\"action\":\"install\",\"version\":\"4.2.0\"}\n" > "$NEODESK_DIR/updater/request.json"
'
run_case "way-back-does-not-start" "$WAY_BACK"'
    restore_data() { return 0; }
    wait_healthy() { return 1; }
    if do_run_update_request 2>/dev/null; then exit 1; fi
    [ ! -f "$NEODESK_DIR/updater/progress.json" ]
    grep -q "\"outcome\":\"failed\".*does not start either.*pre.tar.gz" "$NEODESK_DIR/updater/result.json"
'
run_case "way-back-without-the-data" "$WAY_BACK"'
    restore_data() { return 1; }
    HEALTH_CALLS=0
    wait_healthy() { HEALTH_CALLS=$((HEALTH_CALLS + 1)); [ "$HEALTH_CALLS" -gt 1 ]; }
    if do_run_update_request 2>/dev/null; then exit 1; fi
    grep -q "\"outcome\":\"rolled_back\".*could not be put back.*pre.tar.gz" "$NEODESK_DIR/updater/result.json"
'

# 9. go_back restores previous version and writes outcome went_back.
run_case "go-back-success" '
    RESTORED_FILE="$NEODESK_DIR/restored.log"
    require_install() { return 0; }
    server_version() { echo "neodesk-server 4.2.0"; }
    compose() { return 0; }
    compose_quiet() { return 0; }
    docker() { echo "docker:$*" >> "$RESTORED_FILE"; }
    restore_volumes() { echo "restored:$1" >> "$RESTORED_FILE"; }
    wait_healthy() { return 0; }
    remember_applied() { return 0; }
    setup_host_updater() { write_helper_json; }

    before="$NEODESK_DIR/before"
    mkdir -p "$before" "$NEODESK_DIR/backups"
    printf "NEODESK_IMAGE_TAG=4.1.0\n" > "$before/.env"
    cp "$NEODESK_DIR/docker-compose.yml" "$before/"
    touch "$NEODESK_DIR/backups/pre.tar.gz"
    save_rollback_state "4.1.0" "sha256:oldimg" "ghcr.io/neo-stk/neodesk:4.1.0" "$NEODESK_DIR/backups/pre.tar.gz" "$before"
    printf "NEODESK_IMAGE_TAG=4.2.0\n" > "$NEODESK_DIR/.env"

    printf "{\"action\":\"go_back\"}\n" > "$NEODESK_DIR/updater/request.json"
    do_run_update_request
    [ ! -f "$NEODESK_DIR/updater/progress.json" ]
    grep -q "NEODESK_IMAGE_TAG=4.1.0" "$NEODESK_DIR/.env"
    grep -q "restored:" "$RESTORED_FILE"
    grep -q "\"outcome\":\"went_back\"" "$NEODESK_DIR/updater/result.json"
    grep -q "\"previous_version\":\"\"" "$NEODESK_DIR/updater/helper.json"
'

# 9a. Going back without the data says so, and a failure names its reason.
GO_BACK='
    require_install() { return 0; }
    server_version() { echo "neodesk-server 4.2.0"; }
    compose() { return 0; }
    compose_quiet() { return 0; }
    docker() { return 0; }
    save_failed_log() { echo failed.log; }
    restore_data() { return 1; }
    remember_applied() { return 0; }
    setup_host_updater() { return 0; }
    mkdir -p "$NEODESK_DIR/before" "$NEODESK_DIR/backups"
    cp "$NEODESK_DIR/.env" "$NEODESK_DIR/docker-compose.yml" "$NEODESK_DIR/before/"
    touch "$NEODESK_DIR/backups/pre.tar.gz"
    save_rollback_state "4.1.0" "sha256:oldimg" "ghcr.io/neo-stk/neodesk:4.1.0" "$NEODESK_DIR/backups/pre.tar.gz" "$NEODESK_DIR/before"
    printf "{\"action\":\"go_back\"}\n" > "$NEODESK_DIR/updater/request.json"
'
run_case "go-back-without-the-data" "$GO_BACK"'
    wait_healthy() { return 0; }
    do_run_update_request 2>/dev/null
    grep -q "\"outcome\":\"went_back\".*could not be put back.*pre.tar.gz" "$NEODESK_DIR/updater/result.json"
    [ -z "$(find "$NEODESK_DIR" -maxdepth 1 -name ".updater*")" ]
'
run_case "go-back-fails" "$GO_BACK"'
    wait_healthy() { return 1; }
    if do_run_update_request 2>/dev/null; then exit 1; fi
    grep -q "\"outcome\":\"failed\".*did not get healthy after rollback" "$NEODESK_DIR/updater/result.json"
'

# 9b. After going back, the next update replaces a docker-compose.yml nobody
# changed, and leaves one changed by hand (#1501). A snapshot of an older
# manager has no record of the file.
COMPOSE_BACK='
    require_install() { return 0; }
    server_version() { echo "neodesk-server 4.2.0"; }
    compose() { return 0; }
    compose_quiet() { return 0; }
    docker() { return 0; }
    restore_volumes() { return 0; }
    wait_healthy() { return 0; }
    remember_applied() { return 0; }
    setup_host_updater() { return 0; }
    fetch_compose_file() { cp "$NEODESK_DIR/release.yml" "$1"; }
    release() { printf "services:\n  neodesk:\n    image: ghcr.io/neo-stk/neodesk:%s\n" "$1" > "$NEODESK_DIR/release.yml"; }
    file="$NEODESK_DIR/docker-compose.yml"
    ASSUME_YES=true
    update() {
        before=$(keep_settings)
        release "$1"
        write_compose_file 2>/dev/null
        save_rollback_state "4.1.0" "sha256:oldimg" "ghcr.io/neo-stk/neodesk:4.1.0" "" "$before"
        rm -rf "$before"
    }
    sha_of "$file" > "$NEODESK_DIR/.compose.sha256"
'
run_case "update-after-rollback-replaces-compose" "$COMPOSE_BACK"'
    update 4.2.0
    do_rollback >/dev/null 2>&1
    grep -q "neodesk:4.1.0" "$file"
    update 4.2.0
    cmp "$file" "$NEODESK_DIR/release.yml"
    [ ! -e "$file.new" ]
'
run_case "update-after-rollback-old-snapshot" "$COMPOSE_BACK"'
    update 4.2.0
    rm "$NEODESK_DIR/.rollback/.compose.sha256"
    do_rollback >/dev/null 2>&1
    update 4.2.0
    cmp "$file" "$NEODESK_DIR/release.yml"
'
run_case "update-after-rollback-keeps-changes" "$COMPOSE_BACK"'
    printf "# mine\n" >> "$file"
    update 4.2.0
    do_rollback >/dev/null 2>&1
    update 4.2.0
    grep -q "# mine" "$file"
    cmp "$file.new" "$NEODESK_DIR/release.yml"
    rm "$NEODESK_DIR/.rollback/.compose.sha256"
    do_rollback >/dev/null 2>&1
    update 4.2.0
    grep -q "# mine" "$file"
'
# The release's file put in place by hand: later updates replace it again
run_case "release-compose-by-hand-is-replaced-later" "$COMPOSE_BACK"'
    printf "# old\n" >> "$file"
    update 4.2.0
    mv "$file.new" "$file"
    update 4.2.0
    update 4.3.0
    grep -q "neodesk:4.3.0" "$file"
    [ ! -e "$file.new" ]
'

# 10. Going back on PostgreSQL puts the database and the files back together:
# both from a whole dump, neither without one or when the database refuses it (#1320).
PG_BACK='
    LOG="$NEODESK_DIR/data.log"
    : > "$LOG"
    require_install() { return 0; }
    server_version() { echo "neodesk-server 4.2.0"; }
    wait_healthy() { return 0; }
    wait_postgres() { return 0; }
    remember_applied() { return 0; }
    setup_host_updater() { return 0; }
    docker() { return 0; }
    compose_quiet() { return 0; }
    compose() { case "$*" in *psql*) cat > "$NEODESK_DIR/sql"; [ "${PSQL_FAILS:-}" != true ] || return 3; echo database >> "$LOG" ;; esac; }
    restore_volumes() { echo volumes >> "$LOG"; }
    before="$NEODESK_DIR/before"
    mkdir -p "$before" "$NEODESK_DIR/backups"
    printf "NEODESK_IMAGE_TAG=4.1.0\nDATABASE_URL=postgres://neodesk:x@postgres:5432/neodesk\n" > "$before/.env"
    cp "$NEODESK_DIR/docker-compose.yml" "$before/"
    tar czf "$NEODESK_DIR/backups/pre.tar.gz" -C "$NEODESK_DIR" .env
    save_rollback_state "4.1.0" "sha256:oldimg" "ghcr.io/neo-stk/neodesk:4.1.0" "$NEODESK_DIR/backups/pre.tar.gz" "$before"
    dump() { printf "%s\n" "$@" | gzip > "$NEODESK_DIR/backups/pre.postgres.sql.gz"; }
    ASSUME_YES=true
'
run_case "rollback-postgres-database-and-files" "$PG_BACK"'
    dump "CREATE TABLE t (a int);" "-- PostgreSQL database dump complete"
    do_rollback >/dev/null 2>&1
    [ "$(tr "\n" " " < "$LOG")" = "database volumes " ]
    grep -q "DROP SCHEMA public CASCADE" "$NEODESK_DIR/sql"
    grep -q "CREATE TABLE t" "$NEODESK_DIR/sql"
'
run_case "rollback-postgres-without-a-dump" "$PG_BACK"'
    out=$(do_rollback 2>&1)
    [ ! -s "$LOG" ]
    printf "%s" "$out" | grep -q "the data stays as it is now"
    grep -q "NEODESK_IMAGE_TAG=4.1.0" "$NEODESK_DIR/.env"
'
run_case "rollback-postgres-half-a-dump" "$PG_BACK"'
    dump "CREATE TABLE t (a int);"
    do_rollback >/dev/null 2>&1
    [ ! -s "$LOG" ]
'
run_case "rollback-postgres-refused" "$PG_BACK"'
    dump "CREATE TABLE t (a int);" "-- PostgreSQL database dump complete"
    PSQL_FAILS=true
    do_rollback >/dev/null 2>&1
    [ ! -s "$LOG" ]
'

printf 'Docker host-updater tests: %d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
