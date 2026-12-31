#!/usr/bin/env bash
# The next Wazuh for the weekly check (.github/workflows/wazuh-next.yml):
# find the newest Wazuh 5 image and start its manager and indexer, as
# far as the images of a release candidate allow. up.sh starts 4.x; 5.0
# moved the manager to /var/wazuh-manager, takes its passwords from a
# credentials file, names its certificates differently and installs no
# agent with the manager, so it starts here, apart from the 4.x path.
#
#   next.sh find                  print tag=, release= and github= lines:
#                                 the newest 5.x tag both wazuh/wazuh-manager
#                                 and wazuh/wazuh-indexer have on Docker
#                                 Hub, whether it is a release, and the
#                                 newest v5 tag of github.com/wazuh/wazuh
#   next.sh start <tag> <dir>     start the manager and the indexer and
#                                 write <dir>/env (the keys up.sh writes)
#   next.sh stop <dir>            remove the containers, the network and <dir>
#   next.sh logs                  print the containers' logs
#   next.sh report <table> <baseline> <tag> <release> <github>
#                                 print the issue's text for a table of
#                                 next_live_test.go: the differences to the
#                                 baseline first, then the table; exit 3
#                                 when nothing differs
#
# Everything is throwaway, as in up.sh: the certificates are made here
# with openssl, the passwords are random per run and only in <dir>.
set -euo pipefail
# shellcheck disable=SC1091
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

cmd="${1:?find, start, stop or logs}"
prefix="${WZ_PREFIX:-wz-next}"
subnet="${WZ_SUBNET:-10.214.0.0/24}"
net_base="${subnet%.*}"
manager_ip="$net_base.10"
indexer_ip="$net_base.11"
network="$prefix-net"
manager="$prefix-manager"
indexer="$prefix-indexer"

# newest reads version tags on stdin and prints the newest 5.x one:
# alpha, beta and rc before the release of the same number
newest() {
    jq -R 'select(test("^v?5\\.[0-9]+\\.[0-9]+(-(alpha|beta|rc)[0-9]+)?$"))' |
        jq -sr 'map({t: ., k: (ltrimstr("v") | capture("^(?<a>[0-9]+)\\.(?<b>[0-9]+)\\.(?<c>[0-9]+)(-(?<s>[a-z]+)(?<n>[0-9]+))?$")
            | [(.a | tonumber), (.b | tonumber), (.c | tonumber),
               (if .s then {alpha: 0, beta: 1, rc: 2}[.s] else 3 end), ((.n // "0") | tonumber)])})
            | sort_by(.k) | last | .t // empty'
}

hub_tags() {
    local url="https://hub.docker.com/v2/repositories/wazuh/$1/tags?page_size=100&name=5."
    while [ -n "$url" ] && [ "$url" != null ]; do
        local page
        page="$(curl -fsS --retry 3 "$url")"
        jq -r '.results[].name' <<<"$page"
        url="$(jq -r '.next' <<<"$page")"
    done
}

find_newest() {
    local tag github
    tag="$(comm -12 <(hub_tags wazuh-manager | sort -u) <(hub_tags wazuh-indexer | sort -u) | newest)"
    github="$(git ls-remote --tags --refs https://github.com/wazuh/wazuh 'v5.*' | sed 's|.*refs/tags/||' | newest)"
    if [ -z "$tag" ]; then
        echo "next.sh: no Wazuh 5 image of both the manager and the indexer on Docker Hub" >&2
        return 1
    fi
    echo "tag=$tag"
    if [[ "$tag" == *-* ]]; then echo "release=false"; else echo "release=true"; fi
    echo "github=$github"
}

logs() {
    for c in "$indexer" "$manager"; do
        echo "=== $c"
        docker logs --tail 300 "$c" 2>&1 || true
    done
}

stop() {
    local dir="${1:-}"
    docker rm -f -v "$manager" "$indexer" >/dev/null 2>&1 || true
    docker volume rm "$indexer-certs" "$manager-ca" "$manager-certs" >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
    if [ -n "$dir" ] && [ -f "$dir/.wz-next" ]; then
        rm -rf "$dir"
    fi
}

# certs_volume <image> <volume> <owner> <dir mode> <file mode>
# <source=target>...: 5.0 trusts a certificate, a key or its CA only when
# it is root's, in the group its rule names, with exactly the modes the
# rule gives. A bind mount keeps the runner's owner, so the files go into
# a volume, copied there by the image itself as root.
certs_volume() {
    local image="$1" volume="$2"
    shift 2
    docker volume create "$volume" >/dev/null
    docker run --rm --name "$prefix-certs" --user 0 --entrypoint sh -v "$volume:/out" -v "$certs:/in:ro" "$image" -c '
        set -e
        owner="$1" dir_mode="$2" file_mode="$3"
        shift 3
        for pair in "$@"; do cp "/in/${pair%%=*}" "/out/${pair#*=}"; done
        chown -R "$owner" /out
        chmod "$dir_mode" /out
        chmod "$file_mode" /out/*' sh "$@"
}

wait_for() {
    local what="$1" seconds="$2"
    shift 2
    local end=$((SECONDS + seconds))
    until "$@" >/dev/null 2>&1; do
        if [ "$SECONDS" -ge "$end" ]; then
            echo "next.sh: $what not ready after ${seconds}s" >&2
            return 1
        fi
        # A container that stopped won't get ready: say so at once
        local c
        for c in "$indexer" "$manager"; do
            if [ "$(docker inspect -f '{{.State.Status}}' "$c" 2>/dev/null)" = exited ]; then
                echo "next.sh: $c stopped while waiting for the $what" >&2
                return 1
            fi
        done
        sleep 5
    done
    echo "next.sh: $what ready after $((SECONDS - start))s"
}

start() {
    local version="$1" dir="$2"
    start=$SECONDS
    stop "$dir"
    umask 077
    install -d -m 0700 "$dir"
    : > "$dir/.wz-next"
    dir="$(cd "$dir" && pwd)"
    certs="$dir/certs"
    install -d -m 0700 "$certs"

    openssl req -x509 -new -newkey rsa:2048 -nodes -keyout "$certs/root-ca-key.pem" -out "$certs/root-ca.pem" \
        -days 7 -sha256 -subj "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=NeoDesk Wazuh next root" 2>/dev/null
    cert admin "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=admin" ""
    cert indexer "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=wazuh.indexer" "DNS:wazuh.indexer,IP:$indexer_ip"
    cert manager "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=wazuh.manager" "DNS:wazuh.manager,IP:$manager_ip"
    chmod 0644 "$certs"/*.pem

    local admin_password kibanaserver_password manager_password api_password wui_password
    admin_password="$(password)"
    kibanaserver_password="$(password)"
    manager_password="$(password)"
    api_password="$(password)"
    wui_password="$(password)"
    # Each container reads its own file as root, as the credentials secret
    # of Wazuh's compose files
    printf 'WAZUH_INDEXER_ADMIN_PASSWORD=%s\nWAZUH_INDEXER_KIBANASERVER_PASSWORD=%s\nWAZUH_INDEXER_MANAGER_PASSWORD=%s\n' \
        "$admin_password" "$kibanaserver_password" "$manager_password" > "$dir/indexer.env"
    printf 'WAZUH_INDEXER_MANAGER_PASSWORD=%s\nWAZUH_MANAGER_API_PASSWORD=%s\nWAZUH_MANAGER_WUI_PASSWORD=%s\n' \
        "$manager_password" "$api_password" "$wui_password" > "$dir/manager.env"

    docker network create --subnet "$subnet" "$network" >/dev/null

    local conf=/usr/share/wazuh-indexer/config
    certs_volume "wazuh/wazuh-indexer:$version" "$indexer-certs" root:wazuh-indexer 0750 0640 \
        root-ca.pem=root-ca.pem indexer.pem=indexer.pem indexer-key.pem=indexer-key.pem admin.pem=admin.pem admin-key.pem=admin-key.pem
    docker run -d --name "$indexer" --hostname wazuh.indexer --network "$network" --ip "$indexer_ip" \
        --network-alias wazuh.indexer \
        -e OPENSEARCH_JAVA_OPTS="-Xms1g -Xmx1g" -e network.host=0.0.0.0 -e node.name=wazuh.indexer \
        -e cluster.initial_cluster_manager_nodes=wazuh.indexer -e discovery.seed_hosts=wazuh.indexer \
        -e node.max_local_storage_nodes=1 -e plugins.security.allow_default_init_securityindex=true \
        -e cluster.routing.allocation.disk.threshold_enabled=false \
        -e NODES_DN="CN=wazuh.indexer,OU=Wazuh,O=Wazuh,L=California,C=US" \
        --ulimit memlock=-1:-1 --ulimit nofile=65536:65536 \
        -v "$dir/indexer.env:/run/secrets/wazuh-credentials:ro" \
        -v "$indexer-certs:$conf/certs" \
        "wazuh/wazuh-indexer:$version" >/dev/null
    wait_for "indexer sign-in" 420 curl -sf --cacert "$certs/root-ca.pem" -u "admin:$admin_password" \
        "https://$indexer_ip:9200/_cluster/health"

    local etc=/etc/wazuh-manager
    certs_volume "wazuh/wazuh-manager:$version" "$manager-ca" root:root 0700 0644 root-ca.pem=root-ca.pem
    certs_volume "wazuh/wazuh-manager:$version" "$manager-certs" root:wazuh-manager 0750 0640 \
        root-ca.pem=root-ca.pem root-ca.pem=indexer-ca.pem manager.pem=indexer-connector.pem \
        manager-key.pem=indexer-connector-key.pem manager.pem=remoted.pem manager-key.pem=remoted-key.pem \
        manager.pem=apid.pem manager-key.pem=apid-key.pem
    docker run -d --name "$manager" --hostname wazuh.manager --network "$network" --ip "$manager_ip" \
        --network-alias wazuh.manager \
        -e WAZUH_INDEXER_HOSTS=wazuh.indexer:9200 -e WAZUH_NODE_NAME=manager \
        -e WAZUH_CLUSTER_NODES=wazuh.manager -e WAZUH_CLUSTER_BIND_ADDR=wazuh.manager \
        --ulimit memlock=-1:-1 --ulimit nofile=655360:655360 \
        -v "$dir/manager.env:/run/secrets/wazuh-credentials:ro" \
        -v "$manager-ca:$etc/ca" \
        -v "$manager-certs:$etc/certs" \
        "wazuh/wazuh-manager:$version" >/dev/null
    wait_for "manager API" 600 curl -sf --cacert "$certs/root-ca.pem" -u "wazuh:$api_password" -X POST \
        "https://$manager_ip:55000/security/user/authenticate"

    {
        echo "WAZUH_VERSION=$version"
        echo "WAZUH_MANAGER_CONTAINER=$manager"
        echo "WAZUH_API_URL=https://$manager_ip:55000"
        echo "WAZUH_INDEXER_URL=https://$indexer_ip:9200"
        echo "WAZUH_CA_FILE=$certs/root-ca.pem"
        echo "WAZUH_API_ADMIN_USER=wazuh"
        echo "WAZUH_API_ADMIN_PASSWORD=$api_password"
        echo "WAZUH_INDEXER_ADMIN_USER=admin"
        echo "WAZUH_INDEXER_ADMIN_PASSWORD=$admin_password"
        echo "WAZUH_PREFIX=$prefix"
        echo "WAZUH_SUBNET=$subnet"
    } > "$dir/env"
    chmod 0600 "$dir/env"
    echo "next.sh: Wazuh $version is up; settings in $dir/env"
}

# marker finds the one issue of the check
marker='<!-- neodesk:wazuh-next-check -->'

report() {
    local table="$1" baseline="$2" tag="$3" release="$4" github="$5" changes
    [ -f "$baseline" ] || baseline=/dev/null
    changes="$(diff -u --label next-baseline.tsv --label "Wazuh $tag" "$baseline" "$table" || true)"
    if [ "$release" = true ]; then
        echo "Wazuh $tag is released: NeoDesk still refuses it, and the 5.x work can start."
    else
        echo "The newest Wazuh 5 release candidate with images is $tag (newest tag on GitHub: ${github:-none})."
    fi
    echo
    echo "$marker"
    echo
    echo "The weekly check made every read-only call of NeoDesk's Wazuh client against it, through the 4.x client and through the Wazuh 5 one. To quiet this issue until the next change, put the table into .github/test-wazuh/next-baseline.tsv (it is the run's artifact)."
    echo
    if [ -n "$changes" ]; then
        echo "Differences to the baseline in the repo:"
        echo
        echo '```diff'
        echo "$changes"
        echo '```'
    else
        echo "No differences to the baseline in the repo."
    fi
    echo
    echo "| Client | Call | Result | Detail |"
    echo "| - | - | - | - |"
    grep -v '^#' "$table" | sed 's/|/\\|/g' | awk -F'\t' '{printf "| %s | %s | %s | %s |\n", $1, $2, $3, $4}'
    [ -n "$changes" ] || return 3
}

case "$cmd" in
    find) find_newest ;;
    report) report "${2:?table}" "${3:?baseline}" "${4:?tag}" "${5:?release}" "${6-}" ;;
    start) start "${2:?tag}" "${3:?dir}" ;;
    stop) stop "${2:-}" ;;
    logs) logs ;;
    *) echo "next.sh: find, start, stop, logs or report" >&2; exit 2 ;;
esac
