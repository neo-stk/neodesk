#!/usr/bin/env bash
# Start a Wazuh manager and indexer of one version from Wazuh's official
# images, for the Wazuh tests: CI runs it once per line of
# versions.txt, and it runs the same way on a developer's machine.
#
#   up.sh start <version> <dir> [--dashboard] [--cluster | --agent [--state]]
#                                 start the manager and indexer, optionally
#                                 a dashboard, a manager worker, or an
#                                 agent that carries the label
#                                 neodesk.device_id, and write <dir>/env
#   up.sh stop <dir>              remove the containers, the network and <dir>
#   up.sh logs <dir>              print the containers' logs
#   up.sh device-agent <dir> <name> <version>
#                                 install the agent package of <version> in
#                                 a container <prefix>-device-<name> on the
#                                 network, without starting or enrolling it
#   up.sh device-agent-keys <dir> <name>
#                                 write the client.keys line read from
#                                 stdin into that agent, with enrolment
#                                 off, as NeoDesk's job does, and start it
#   up.sh device-agent-enrol <dir> <name>
#                                 start that agent enrolling by itself
#                                 through the manager's port 1515, as a
#                                 hand install does
#   up.sh device-agent-remove <dir> <name>
#                                 stop that agent and purge its package
#                                 with its configuration, as NeoDesk's
#                                 remove does
#   up.sh device-agent-policy <dir> <name> <file>
#                                 place the policy read from stdin next to
#                                 that agent's ossec.conf under <file>
#                                 (neodesk-client-<8 hex>.yml), name it in
#                                 a second <sca> element and restart the
#                                 agent, as NeoDesk's job does
#   up.sh device-file <dir> <name> <path>
#                                 write stdin to <path> in that container,
#                                 root's alone: a stand-in for a file the
#                                 NeoDesk client keeps
#
# Everything is throwaway: a root CA and the certificates of the manager,
# the API and the indexer are made here with openssl, and the passwords of
# the API's admin (wazuh-wui) and the indexer's admin are random per run.
# They are in <dir>/env and <dir>/certs only.
#
# The containers get fixed addresses on a network of their own (WZ_SUBNET,
# 10.213.0.0/24 by default), and the certificates name those addresses: the
# test connects to them as NeoDesk connects to a Wazuh server on the LAN,
# through the integrations' address guard, with the root CA as the
# connection's CA certificates. WZ_PREFIX (wz-conn) names the containers
# and the network, so two runs on one machine don't meet.
#
set -euo pipefail

# Ubuntu's mirrors are sometimes mid-sync ("File has unexpected size ...
# Mirror sync in progress?", for an hour and more) or unreachable from a
# runner for a moment: apt then installs nothing and the step after it
# fails on a missing curl. So the agent containers judge a step by its
# install, not by the index refresh before it (one index that didn't
# refresh doesn't stop a package of another), and try it again six times,
# 20 s apart.
# shellcheck disable=SC2016
apt_retry='again() { local n; for n in 1 2 3 4 5 6; do "$@" && return 0; echo "up.sh: apt failed (try $n), again in 20 s" >&2; sleep 20; done; return 1; }'

cmd="${1:?start, stop or logs}"
prefix="${WZ_PREFIX:-wz-conn}"
subnet="${WZ_SUBNET:-10.213.0.0/24}"
net_base="${subnet%.*}"
manager_ip="$net_base.10"
indexer_ip="$net_base.11"
dashboard_ip="$net_base.12"
worker_ip="$net_base.13"
agent_ip="$net_base.14"
network="$prefix-net"
manager="$prefix-manager"
indexer="$prefix-indexer"
dashboard="$prefix-dashboard"
worker="$prefix-worker"
agent="$prefix-agent"
agent_name="nd-live-agent"
agent_device="${WZ_AGENT_DEVICE_ID:-990000001}"

logs() {
    for c in "$indexer" "$manager"; do
        echo "=== $c"
        docker logs --tail 200 "$c" 2>&1 || true
    done
    for c in "$worker" "$dashboard"; do
        if docker inspect "$c" >/dev/null 2>&1; then
            echo "=== $c"
            docker logs --tail 200 "$c" 2>&1 || true
        fi
    done
    # The API's own log: each request with the time it took, and the ones
    # Wazuh gave up. Wazuh writes no passwords into it.
    for c in "$manager" "$worker"; do
        if docker inspect "$c" >/dev/null 2>&1; then
            echo "=== $c, api.log"
            docker exec "$c" tail -n 80 /var/ossec/logs/api.log 2>&1 || true
        fi
    done
    if docker inspect "$agent" >/dev/null 2>&1; then
        echo "=== $agent"
        docker logs --tail 100 "$agent" 2>&1 || true
        docker exec "$agent" tail -50 /var/ossec/logs/ossec.log 2>&1 || true
    fi
}

# stop removes the containers, their volumes and the network, and <dir>
# when up.sh made it (its marker is the first file written), also after a
# start that failed half way.
stop() {
    local dir="$1"
    docker rm -f -v "$agent" "$dashboard" "$worker" "$manager" "$indexer" >/dev/null 2>&1 || true
    docker ps -aq --filter "name=^$prefix-device-" | xargs -r docker rm -f -v >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
    if [ -n "$dir" ] && [ -f "$dir/.wz-up" ]; then
        rm -rf "$dir"
    fi
}

# password prints a random password Wazuh's API takes: 8 to 64
# characters with upper and lower case, a digit and a symbol.
password() {
    printf '%s%s' "$(openssl rand -base64 24 | tr -dc 'A-Za-z0-9' | cut -c1-24)" 'Aa1.'
}

# cert <name> <subject> <subjectAltName>: a key and a certificate signed
# by the run's root CA, the key in PKCS#8 as OpenSearch wants it.
cert() {
    local name="$1" subject="$2" san="$3"
    openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$certs/$name-key.pem" 2>/dev/null
    openssl req -new -key "$certs/$name-key.pem" -subj "$subject" -out "$certs/$name.csr"
    printf 'basicConstraints=CA:FALSE\nkeyUsage=digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth,clientAuth\n%s\n' \
        "${san:+subjectAltName=$san}" > "$certs/$name.ext"
    openssl x509 -req -in "$certs/$name.csr" -CA "$certs/root-ca.pem" -CAkey "$certs/root-ca-key.pem" -CAcreateserial \
        -days 7 -sha256 -extfile "$certs/$name.ext" -out "$certs/$name.pem" 2>/dev/null
    rm -f "$certs/$name.csr" "$certs/$name.ext"
}

wait_for() {
    local what="$1" seconds="$2"
    shift 2
    local end=$((SECONDS + seconds))
    until "$@" >/dev/null 2>&1; do
        if [ "$SECONDS" -ge "$end" ]; then
            echo "up.sh: $what not ready after ${seconds}s" >&2
            logs >&2
            return 1
        fi
        sleep 5
    done
    echo "up.sh: $what ready after $((SECONDS - start))s"
}

# Docker Hub refuses a pull now and then
pull() {
    local image wait
    for image in "$@"; do
        for wait in 5 30 0; do
            docker image inspect "$image" >/dev/null 2>&1 || docker pull -q "$image" >/dev/null && break
            sleep "$wait"
        done
    done
}

indexer_hash() {
    docker run --rm --name "$prefix-password" -e JAVA_HOME=/usr/share/wazuh-indexer/jdk \
        -e WZ_PASSWORD="$2" --entrypoint /usr/share/wazuh-indexer/plugins/opensearch-security/tools/hash.sh \
        "wazuh/wazuh-indexer:$1" -env WZ_PASSWORD | tail -n1
}

start_dashboard() {
    local version="$1" dir="$2" dashboard_password="$3"
    local install=/usr/share/wazuh-dashboard
    cat > "$dir/opensearch_dashboards.yml" <<YML
server.host: "0.0.0.0"
server.port: 5601
server.ssl.enabled: true
server.ssl.key: $install/certs/wazuh-dashboard-key.pem
server.ssl.certificate: $install/certs/wazuh-dashboard.pem
opensearch.hosts: ["https://wazuh.indexer:9200"]
opensearch.ssl.verificationMode: full
opensearch.ssl.certificateAuthorities: [$install/certs/root-ca.pem]
opensearch.requestHeadersWhitelist: [authorization, securitytenant]
opensearch_security.multitenancy.enabled: false
YML
    chmod 0644 "$dir/opensearch_dashboards.yml"
    {
        echo "DASHBOARD_USERNAME=kibanaserver"
        echo "DASHBOARD_PASSWORD=$dashboard_password"
        echo "WAZUH_API_URL=https://wazuh.manager"
        echo "API_USERNAME=wazuh-wui"
        echo "API_PASSWORD=$api_password"
        echo "INDEXER_USERNAME=admin"
        echo "INDEXER_PASSWORD=$indexer_password"
    } > "$dir/dashboard.env"
    docker run -d --name "$dashboard" --hostname wazuh.dashboard --network "$network" --ip "$dashboard_ip" \
        --env-file "$dir/dashboard.env" \
        -v "$certs/root-ca.pem:$install/certs/root-ca.pem:ro" \
        -v "$certs/dashboard.pem:$install/certs/wazuh-dashboard.pem:ro" \
        -v "$certs/dashboard-key.pem:$install/certs/wazuh-dashboard-key.pem:ro" \
        -v "$dir/opensearch_dashboards.yml:$install/config/opensearch_dashboards.yml:ro" \
        "wazuh/wazuh-dashboard:$version" >/dev/null
    wait_for "dashboard saved objects API" 300 curl -sf --cacert "$certs/root-ca.pem" -u "admin:$indexer_password" \
        -H 'osd-xsrf: true' "https://$dashboard_ip:5601/api/saved_objects/_find?type=index-pattern"
}

start_manager() {
    local version="$1" dir="$2" container="$3" name="$4" ip="$5" certificate="$6"
    shift 6
    docker run -d --name "$container" --hostname "$name" --network "$network" --ip "$ip" \
        --network-alias "$name" --env-file "$dir/manager.env" "$@" \
        -v "$certs/root-ca.pem:/etc/ssl/neodesk/root-ca.pem:ro" \
        -v "$certs/$certificate.pem:/etc/ssl/neodesk/manager.pem:ro" \
        -v "$certs/$certificate-key.pem:/etc/ssl/neodesk/manager-key.pem:ro" \
        -v "$dir/scripts:/entrypoint-scripts:ro" \
        "wazuh/wazuh-manager:$version" >/dev/null
}

cluster_ready() {
    local token url="https://$manager_ip:55000"
    token="$(curl -sf --max-time 10 --cacert "$certs/root-ca.pem" -u "wazuh-wui:$api_password" \
        -X POST "$url/security/user/authenticate?raw=true")" || return 1
    curl -sf --max-time 10 --cacert "$certs/root-ca.pem" -H "Authorization: Bearer $token" "$url/cluster/nodes" |
        jq -e '[.data.affected_items[] | {name, type}] | sort_by(.name) ==
            [{"name":"master","type":"master"},{"name":"worker","type":"worker"}]'
}

# answers_requests is true once the API at the address answers ordinary
# requests: its version and the security settings, which a worker node
# leaves to the master. Wazuh runs those in a worker process that starts
# with the first of them, on each node, and gives a request up after 10
# seconds (error 3021). On a busy machine the first ones run into that. A
# sign-in and the list of nodes don't use that process, so they say nothing
# about it.
answers_requests() {
    local token url="$1" path
    token="$(curl -sf --max-time 15 --cacert "$certs/root-ca.pem" -u "wazuh-wui:$api_password" \
        -X POST "$url/security/user/authenticate?raw=true")" || return 1
    for path in / "/security/policies?limit=1"; do
        curl -sf --max-time 15 -o /dev/null --cacert "$certs/root-ca.pem" -H "Authorization: Bearer $token" "$url$path" || return 1
    done
}

# agent_connected, add_label and start_agent run a Wazuh agent of the
# manager's version that enrols with the manager and carries the label
# neodesk.device_id, for the agent sync's live test. Wazuh publishes agent
# images from 4.13 on; for an older version the agent package from
# Wazuh's apt repository goes into a plain Ubuntu container. The label is
# in the agent's own ossec.conf, as NeoDesk's rollout writes it: the API
# can't set labels.
agent_connected() {
    docker exec "$agent" grep -q "status='connected'" /var/ossec/var/run/wazuh-agentd.state
}

add_label() {
    docker exec "$agent" sed -i "0,/<\/client>/s|</client>|</client>\n  <labels>\n    <label key=\"neodesk.device_id\">$agent_device</label>\n  </labels>|" \
        /var/ossec/etc/ossec.conf
    docker exec "$agent" grep -q "neodesk.device_id" /var/ossec/etc/ossec.conf
}

start_agent() {
    local version="$1"
    if docker manifest inspect "wazuh/wazuh-agent:$version" >/dev/null 2>&1; then
        # The image starts the agent itself: the label comes with a restart
        docker run -d --name "$agent" --hostname "$agent_name" --network "$network" --ip "$agent_ip" \
            -e WAZUH_MANAGER_SERVER="$manager_ip" -e WAZUH_AGENT_NAME="$agent_name" "wazuh/wazuh-agent:$version" >/dev/null
        wait_for "agent $agent_name" 300 agent_connected
        add_label
        # wazuh-control exits 1 while any daemon is still coming up: the state
        # file is what tells
        docker exec "$agent" /var/ossec/bin/wazuh-control restart >/dev/null 2>&1 || true
        sleep 5
    else
        # The package doesn't start the agent in a container: the label goes
        # in before the first start (a restart there doesn't reload it)
        # Reap the daemon children if the first group configuration
        # makes the agent restart during its initial SCA scan.
        docker run -d --init --name "$agent" --hostname "$agent_name" --network "$network" --ip "$agent_ip" ubuntu:22.04 sleep infinity >/dev/null
        docker exec -e DEBIAN_FRONTEND=noninteractive "$agent" bash -c '
            set -e
            '"$apt_retry"'
            again sh -c "apt-get update -qq; apt-get install -y -qq curl gnupg ca-certificates >/dev/null"
            curl -fsS https://packages.wazuh.com/key/GPG-KEY-WAZUH | gpg --dearmor -o /usr/share/keyrings/wazuh.gpg
            echo "deb [signed-by=/usr/share/keyrings/wazuh.gpg] https://packages.wazuh.com/4.x/apt/ stable main" > /etc/apt/sources.list.d/wazuh.list
            WAZUH_MANAGER='"$manager_ip"' WAZUH_AGENT_NAME='"$agent_name"' again sh -c "apt-get update -qq; apt-get install -y -qq wazuh-agent='"$version"'-1 >/dev/null"'
        docker exec "$agent" /var/ossec/bin/wazuh-control stop >/dev/null 2>&1 || true
        add_label
        docker exec "$agent" /var/ossec/bin/wazuh-control start >/dev/null 2>&1 || true
    fi
    wait_for "agent $agent_name with its label" 300 agent_connected
}

state_sca_ready() {
    local ca="$1" token="$2" api="$3" id="$4"
    curl -fsS --max-time 10 --cacert "$ca" -H "Authorization: Bearer $token" "$api/sca/$id" |
        jq -e 'any(.data.affected_items[]; .end_scan != null and .score != null)' >/dev/null
}

# The vulnerability feed is off in these isolated test stacks. Write a
# synthetic finding as the fixture's admin, in a state index with the
# field types Wazuh uses. NeoDesk reads it with its own read-only login.
seed_state() (
    local dir="$1" id token index detected
    # shellcheck disable=SC1091
    source "$dir/env"
    id="$(docker exec "$agent" awk 'NR == 1 {print $1}' /var/ossec/etc/client.keys)"
    if ! [[ "$id" =~ ^[0-9]{3,9}$ ]] || [[ "$id" == 000 ]]; then
        echo "up.sh: the state fixture needs an enrolled agent" >&2
        return 1
    fi
    token="$(curl -fsS --cacert "$WAZUH_CA_FILE" -u "$WAZUH_API_ADMIN_USER:$WAZUH_API_ADMIN_PASSWORD" \
        -X POST "$WAZUH_API_URL/security/user/authenticate?raw=true")"
    wait_for "agent configuration scan" 180 state_sca_ready "$WAZUH_CA_FILE" "$token" "$WAZUH_API_URL" "$id"

    # The scanner normally installs this template itself. The test stops
    # the scanner before its feed download and installs its shipped
    # template if it is absent. Documents use the resulting mappings.
    local templates manager_name other_manager
    templates="$(curl -fsS --cacert "$WAZUH_CA_FILE" -u "$WAZUH_INDEXER_ADMIN_USER:$WAZUH_INDEXER_ADMIN_PASSWORD" \
        "$WAZUH_INDEXER_URL/_index_template?filter_path=index_templates.index_template.index_patterns")"
    if ! jq -e 'any(.index_templates[]?; any(.index_template.index_patterns[]?; . == "wazuh-states-vulnerabilities-*"))' >/dev/null <<<"$templates"; then
        docker exec "$WAZUH_MANAGER_CONTAINER" cat /var/ossec/templates/vd_states_template.json |
            curl -fsS --cacert "$WAZUH_CA_FILE" -u "$WAZUH_INDEXER_ADMIN_USER:$WAZUH_INDEXER_ADMIN_PASSWORD" \
                -X PUT -H 'Content-Type: application/json' "$WAZUH_INDEXER_URL/_index_template/neodesk-fixture-wazuh-vulnerabilities" --data-binary @- >/dev/null
    fi
    manager_name="$(curl -fsS --cacert "$WAZUH_CA_FILE" -H "Authorization: Bearer $token" "$WAZUH_API_URL/" |
        jq -er '.data.hostname | select(test("^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$"))')"
    other_manager="$manager_name-neodesk-other-manager"
    detected="$(date -u +%FT%TZ)"
    # The second source has the same agent ID and finding. The query
    # must count and return only the connection's own source.
    for manager_name in "$manager_name" "$other_manager"; do
        index="$WAZUH_INDEXER_URL/wazuh-states-vulnerabilities-${manager_name,,}"
        jq -nc --arg id "$id" --arg detected "$detected" --arg manager "$manager_name" '{
          agent:{id:$id}, package:{name:"neodesk-test-package",version:"1"},
          wazuh:{cluster:{name:$manager}},
          vulnerability:{id:"CVE-2099-0001",severity:"Critical",score:{base:9.8},detected_at:$detected,
            reference:"https://example.com/neodesk-test",description:"Synthetic vulnerability finding for the NeoDesk test"}
        }' |
            curl -fsS --cacert "$WAZUH_CA_FILE" -u "$WAZUH_INDEXER_ADMIN_USER:$WAZUH_INDEXER_ADMIN_PASSWORD" \
                -X PUT -H 'Content-Type: application/json' "$index/_doc/neodesk-fixture?refresh=wait_for" --data-binary @- >/dev/null
    done
    echo "WAZUH_STATE_FIXTURE=1" >> "$dir/env"
)

start() {
    local version="$1" dir="$2" with_dashboard="" with_cluster="" with_agent="" with_state=""
    shift 2
    for opt in "$@"; do
        case "$opt" in
            --dashboard) with_dashboard=1 ;;
            --cluster) with_cluster=1 ;;
            --agent) with_agent=1 ;;
            --state) with_state=1 ;;
            *) echo "up.sh: expected --dashboard, --cluster, --agent or --state, got $opt" >&2; return 2 ;;
        esac
    done
    # The agent test reads one manager's agents; nothing needs an agent on
    # a cluster
    if [[ -n "$with_state" && -z "$with_agent" ]]; then
        echo "up.sh: --state needs --agent" >&2
        return 2
    fi
    if [[ -n "$with_cluster" && -n "$with_agent" ]]; then
        echo "up.sh: --cluster and --agent don't go together: start one of them" >&2
        return 2
    fi
    start=$SECONDS
    stop "$dir"
    # Keys and passwords: nobody else on the machine reads the folder. The
    # files the containers read stay readable inside it, as the
    # containers' own users need.
    umask 077
    install -d -m 0700 "$dir"
    : > "$dir/.wz-up"
    dir="$(cd "$dir" && pwd)"
    certs="$dir/certs"
    install -d -m 0700 "$certs"
    install -d -m 0755 "$dir/scripts"

    # The indexer's admin and node subjects, as opensearch.yml below names them
    openssl req -x509 -new -newkey rsa:2048 -nodes -keyout "$certs/root-ca-key.pem" -out "$certs/root-ca.pem" \
        -days 7 -sha256 -subj "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=NeoDesk Wazuh test root" 2>/dev/null
    cert admin "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=admin" ""
    cert indexer "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=wazuh.indexer" "DNS:wazuh.indexer,IP:$indexer_ip"
    cert manager "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=wazuh.manager" "DNS:wazuh.manager,IP:$manager_ip"
    if [[ -n "$with_dashboard" ]]; then
        cert dashboard "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=wazuh.dashboard" "DNS:wazuh.dashboard,IP:$dashboard_ip"
    fi
    if [[ -n "$with_cluster" ]]; then
        cert worker "/C=US/L=California/O=Wazuh/OU=Wazuh/CN=wazuh.worker" "DNS:wazuh.worker,IP:$worker_ip"
    fi
    # The containers read the files as their own users
    chmod 0644 "$certs"/*.pem

    local api_password indexer_password dashboard_password
    api_password="$(password)"
    indexer_password="$(password)"

    # Give the dashboard service its own password and preserve its standard
    # security role mapping for kibanaserver.
    local hash
    hash="$(indexer_hash "$version" "$indexer_password")"
    cat > "$dir/internal_users.yml" <<EOF
_meta:
  type: "internalusers"
  config_version: 2

admin:
  hash: "$hash"
  reserved: true
  backend_roles:
  - "admin"
  description: "Admin of the test run"
EOF
    if [[ -n "$with_dashboard" ]]; then
        dashboard_password="$(password)"
        hash="$(indexer_hash "$version" "$dashboard_password")"
        cat >> "$dir/internal_users.yml" <<EOF

kibanaserver:
  hash: "$hash"
  reserved: true
  description: "Dashboard server of the test run"
EOF
    fi
    chmod 0644 "$dir/internal_users.yml"

    pull "wazuh/wazuh-indexer:$version" "wazuh/wazuh-manager:$version"
    # The image's settings folder: config/ in 4.14, the install folder itself
    # in 4.10
    local conf
    conf="$(docker run --rm --name "$prefix-config" --entrypoint sh "wazuh/wazuh-indexer:$version" -c \
        'if [ -f /usr/share/wazuh-indexer/config/opensearch.yml ]; then echo /usr/share/wazuh-indexer/config; else echo /usr/share/wazuh-indexer; fi')"
    cat > "$dir/opensearch.yml" <<YML
network.host: "0.0.0.0"
node.name: "wazuh.indexer"
cluster.name: "wazuh-cluster"
path.data: /var/lib/wazuh-indexer
path.logs: /var/log/wazuh-indexer
discovery.type: single-node
compatibility.override_main_response_version: true
plugins.security.ssl.http.pemcert_filepath: $conf/certs/indexer.pem
plugins.security.ssl.http.pemkey_filepath: $conf/certs/indexer-key.pem
plugins.security.ssl.http.pemtrustedcas_filepath: $conf/certs/root-ca.pem
plugins.security.ssl.transport.pemcert_filepath: $conf/certs/indexer.pem
plugins.security.ssl.transport.pemkey_filepath: $conf/certs/indexer-key.pem
plugins.security.ssl.transport.pemtrustedcas_filepath: $conf/certs/root-ca.pem
plugins.security.ssl.http.enabled: true
plugins.security.ssl.transport.enforce_hostname_verification: false
plugins.security.ssl.transport.resolve_hostname: false
plugins.security.authcz.admin_dn:
- "CN=admin,OU=Wazuh,O=Wazuh,L=California,C=US"
plugins.security.nodes_dn:
- "CN=wazuh.indexer,OU=Wazuh,O=Wazuh,L=California,C=US"
plugins.security.restapi.roles_enabled:
- "all_access"
- "security_rest_api_access"
plugins.security.system_indices.enabled: true
plugins.security.allow_default_init_securityindex: true
cluster.routing.allocation.disk.threshold_enabled: false
YML
    chmod 0644 "$dir/opensearch.yml"

    docker network create --subnet "$subnet" "$network" >/dev/null

    docker run -d --name "$indexer" --hostname wazuh.indexer --network "$network" --ip "$indexer_ip" \
        --network-alias wazuh.indexer -e OPENSEARCH_JAVA_OPTS="-Xms1g -Xmx1g" \
        --ulimit memlock=-1:-1 --ulimit nofile=65536:65536 \
        -v "$certs/root-ca.pem:$conf/certs/root-ca.pem:ro" \
        -v "$certs/indexer.pem:$conf/certs/indexer.pem:ro" \
        -v "$certs/indexer-key.pem:$conf/certs/indexer-key.pem:ro" \
        -v "$certs/admin.pem:$conf/certs/admin.pem:ro" \
        -v "$certs/admin-key.pem:$conf/certs/admin-key.pem:ro" \
        -v "$dir/internal_users.yml:$conf/opensearch-security/internal_users.yml:ro" \
        -v "$dir/opensearch.yml:$conf/opensearch.yml:ro" \
        "wazuh/wazuh-indexer:$version" >/dev/null

    # The security index comes from the files at the first start;
    # securityadmin.sh writes them again for an image that leaves it to the tool
    wait_for "indexer port" 300 curl -s --cacert "$certs/root-ca.pem" -o /dev/null "https://$indexer_ip:9200/"
    docker exec -e JAVA_HOME=/usr/share/wazuh-indexer/jdk "$indexer" bash \
        /usr/share/wazuh-indexer/plugins/opensearch-security/tools/securityadmin.sh \
        -cd "$conf/opensearch-security/" -nhnv -cacert "$conf/certs/root-ca.pem" \
        -cert "$conf/certs/admin.pem" -key "$conf/certs/admin-key.pem" -p 9200 -icl >/dev/null
    wait_for "indexer sign-in" 120 curl -sf --cacert "$certs/root-ca.pem" -u "admin:$indexer_password" \
        "https://$indexer_ip:9200/_cluster/health"
    # A full disk on the machine must not turn the indices read-only halfway
    # through a test
    curl -sf --cacert "$certs/root-ca.pem" -u "admin:$indexer_password" -X PUT -H 'Content-Type: application/json' \
        -d '{"persistent":{"cluster.routing.allocation.disk.threshold_enabled":false}}' \
        "https://$indexer_ip:9200/_cluster/settings" >/dev/null

    # The manager: its indexer and its API's certificate. The script runs in
    # the container before Wazuh starts.
    cat > "$dir/scripts/10-neodesk-test.sh" <<'EOF'
#!/bin/bash
set -e
sed -i 's|<host>https://0.0.0.0:9200</host>|<host>https://wazuh.indexer:9200</host>|' /var/ossec/etc/ossec.conf
# The vulnerability feed is several gigabytes; nothing here reads it
sed -i '/<vulnerability-detection>/,/<\/vulnerability-detection>/ s|<enabled>yes</enabled>|<enabled>no</enabled>|' /var/ossec/etc/ossec.conf
sed -i 's|/etc/filebeat/certs/root-ca.pem|/etc/ssl/neodesk/root-ca.pem|; s|/etc/filebeat/certs/filebeat.pem|/etc/ssl/neodesk/manager.pem|; s|/etc/filebeat/certs/filebeat-key.pem|/etc/ssl/neodesk/manager-key.pem|' /var/ossec/etc/ossec.conf
install -o wazuh -g wazuh -m 0400 /etc/ssl/neodesk/manager.pem /var/ossec/api/configuration/ssl/server.crt
install -o wazuh -g wazuh -m 0400 /etc/ssl/neodesk/manager-key.pem /var/ossec/api/configuration/ssl/server.key
EOF
    if [[ -n "$with_cluster" ]]; then
        cat > "$dir/scripts/20-neodesk-cluster.sh" <<'EOF'
#!/bin/bash
set -e
conf=/var/ossec/etc/ossec.conf
sed -i "/<cluster>/,/<\/cluster>/ {
    s|<name>[^<]*</name>|<name>neodesk-test</name>|
    s|<node_name>[^<]*</node_name>|<node_name>$WZ_NODE_TYPE</node_name>|
    s|<node_type>[^<]*</node_type>|<node_type>$WZ_NODE_TYPE</node_type>|
    s|<key>[^<]*</key>|<key>$WZ_CLUSTER_KEY</key>|
    s|<node>[^<]*</node>|<node>wazuh.manager</node>|
    s|<disabled>[^<]*</disabled>|<disabled>no</disabled>|
}" "$conf"
# The live test can send an event directly to the worker's analysisd via
# the manager's syslog input. Keep it on the fixture network.
if [[ "$WZ_NODE_TYPE" == worker ]] && ! grep -q '<port>5514</port>' "$conf"; then
    sed -i "0,/<ossec_config>/s||<ossec_config>\n  <remote><connection>syslog</connection><port>5514</port><protocol>tcp</protocol><allowed-ips>$WZ_CLUSTER_SUBNET</allowed-ips></remote>|" "$conf"
fi
EOF
    fi
    {
        echo "INDEXER_URL=https://wazuh.indexer:9200"
        echo "INDEXER_USERNAME=admin"
        echo "INDEXER_PASSWORD=$indexer_password"
        echo "FILEBEAT_SSL_VERIFICATION_MODE=full"
        echo "SSL_CERTIFICATE_AUTHORITIES=/etc/ssl/neodesk/root-ca.pem"
        echo "SSL_CERTIFICATE=/etc/ssl/neodesk/manager.pem"
        echo "SSL_KEY=/etc/ssl/neodesk/manager-key.pem"
        echo "API_USERNAME=wazuh-wui"
        echo "API_PASSWORD=$api_password"
    } > "$dir/manager.env"
    chmod 0600 "$dir/manager.env"
    if [[ -n "$with_cluster" ]]; then
        printf 'WZ_CLUSTER_KEY=%s\nWZ_CLUSTER_SUBNET=%s\n' "$(openssl rand -hex 16)" "$subnet" >> "$dir/manager.env"
        start_manager "$version" "$dir" "$manager" wazuh.manager "$manager_ip" manager -e WZ_NODE_TYPE=master
        start_manager "$version" "$dir" "$worker" wazuh.worker "$worker_ip" worker -e WZ_NODE_TYPE=worker
    else
        start_manager "$version" "$dir" "$manager" wazuh.manager "$manager_ip" manager
    fi

    wait_for "manager API" 420 curl -sf --cacert "$certs/root-ca.pem" -u "wazuh-wui:$api_password" -X POST \
        "https://$manager_ip:55000/security/user/authenticate"
    if [[ -n "$with_cluster" ]]; then
        wait_for "worker API" 420 curl -sf --cacert "$certs/root-ca.pem" -u "wazuh-wui:$api_password" -X POST \
            "https://$worker_ip:55000/security/user/authenticate"
        wait_for "two manager nodes" 120 cluster_ready
        wait_for "first answers of the worker" 180 answers_requests "https://$worker_ip:55000"
    fi
    wait_for "first answers of the manager" 180 answers_requests "https://$manager_ip:55000"
    # The manager's own alerts reach the indexer through Filebeat: the
    # alerts index exists from then on
    wait_for "alerts index" 420 sh -c "curl -sf --cacert '$certs/root-ca.pem' -u 'admin:$indexer_password' \
        'https://$indexer_ip:9200/_cat/indices/wazuh-alerts-*' | grep -q wazuh-alerts"

    if [[ -n "$with_dashboard" ]]; then
        start_dashboard "$version" "$dir" "$dashboard_password"
    fi
    if [[ -n "$with_agent" ]]; then
        start_agent "$version"
    fi
    {
        echo "WAZUH_VERSION=$version"
        echo "WAZUH_MANAGER_CONTAINER=$manager"
        echo "WAZUH_API_URL=https://$manager_ip:55000"
        echo "WAZUH_INDEXER_URL=https://$indexer_ip:9200"
        echo "WAZUH_CA_FILE=$certs/root-ca.pem"
        echo "WAZUH_API_ADMIN_USER=wazuh-wui"
        echo "WAZUH_API_ADMIN_PASSWORD=$api_password"
        echo "WAZUH_INDEXER_ADMIN_USER=admin"
        echo "WAZUH_INDEXER_ADMIN_PASSWORD=$indexer_password"
        echo "WAZUH_PREFIX=$prefix"
        echo "WAZUH_SUBNET=$subnet"
        if [[ -n "$with_dashboard" ]]; then
            echo "WAZUH_DASHBOARD_URL=https://$dashboard_ip:5601"
        fi
        if [[ -n "$with_agent" ]]; then
            echo "WAZUH_AGENT_NAME=$agent_name"
            echo "WAZUH_AGENT_IP=$agent_ip"
            echo "WAZUH_AGENT_DEVICE_ID=$agent_device"
        fi
        if [[ -n "$with_cluster" ]]; then
            echo "WAZUH_MASTER_NODE=master"
            echo "WAZUH_WORKER_NODE=worker"
            echo "WAZUH_WORKER_CONTAINER=$worker"
            echo "WAZUH_WORKER_API_URL=https://$worker_ip:55000"
            echo "WAZUH_WORKER_SYSLOG=$worker_ip:5514"
        fi
    } > "$dir/env"
    chmod 0600 "$dir/env"
    if [[ -n "$with_state" ]]; then
        seed_state "$dir"
    fi
    echo "up.sh: Wazuh $version is up; settings in $dir/env"
}

# device_agent installs the agent package of a version in a container of
# its own on the test network (an Ubuntu 22.04 like the CI runner), with
# the manager's address, without starting it: the live tests enrol it
# with NeoDesk's key (device_agent_keys) or by itself (device_agent_enrol).
device_agent() {
    local name="$prefix-device-$2" version="$3"
    docker rm -f -v "$name" >/dev/null 2>&1 || true
    docker run -d --init --name "$name" --hostname "$2" --network "$network" ubuntu:22.04 sleep infinity >/dev/null
    docker exec -e DEBIAN_FRONTEND=noninteractive "$name" bash -c '
        set -e
        '"$apt_retry"'
        again sh -c "apt-get update -qq; apt-get install -y -qq curl gnupg ca-certificates >/dev/null"
        curl -fsS https://packages.wazuh.com/key/GPG-KEY-WAZUH | gpg --dearmor -o /usr/share/keyrings/wazuh.gpg
        echo "deb [signed-by=/usr/share/keyrings/wazuh.gpg] https://packages.wazuh.com/4.x/apt/ stable main" > /etc/apt/sources.list.d/wazuh.list
        WAZUH_MANAGER='"$manager_ip"' again sh -c "apt-get update -qq; apt-get install -y -qq wazuh-agent='"$version"'-1 >/dev/null 2>&1"'
    echo "up.sh: agent $version installed in $name"
}

device_agent_keys() {
    local name="$prefix-device-$2"
    # The key comes on stdin and goes into the file only: never on a
    # command line, never printed
    docker exec -i "$name" bash -c 'umask 027; cat > /var/ossec/etc/client.keys && chown root:wazuh /var/ossec/etc/client.keys'
    docker exec "$name" /var/ossec/bin/wazuh-control start >/dev/null 2>&1 || true
    wait_for "agent $2 with NeoDesk's key" 300 device_connected "$name"
}

device_agent_enrol() {
    local name="$prefix-device-$2"
    docker exec "$name" /var/ossec/bin/wazuh-control start >/dev/null 2>&1 || true
    wait_for "agent $2 enrolled by itself" 300 device_connected "$name"
}

device_agent_remove() {
    local name="$prefix-device-$2"
    docker exec "$name" /var/ossec/bin/wazuh-control stop >/dev/null 2>&1 || true
    docker exec -e DEBIAN_FRONTEND=noninteractive "$name" bash -c 'apt-get purge -y -qq wazuh-agent >/dev/null 2>&1; rm -rf /var/ossec'
    echo "up.sh: agent removed from $name"
}

device_agent_policy() {
    local name="$prefix-device-$2" file="$3"
    if ! [[ "$file" =~ ^neodesk-client-[0-9a-f]{8}\.yml$ ]]; then
        echo "up.sh: the policy's file name is neodesk-client-<8 hex digits>.yml" >&2
        return 2
    fi
    docker exec -i "$name" bash -c 'umask 027; cat > "/var/ossec/etc/$1" && chown root:wazuh "/var/ossec/etc/$1" && chmod 0640 "/var/ossec/etc/$1"' _ "$file"
    docker exec "$name" bash -c 'printf "%s\n" "<ossec_config>" "  <sca><policies><policy>/var/ossec/etc/$1</policy></policies></sca>" "</ossec_config>" >> /var/ossec/etc/ossec.conf' _ "$file"
    docker exec "$name" /var/ossec/bin/wazuh-control restart >/dev/null 2>&1 || true
    wait_for "agent $2 with the policy $file" 300 device_connected "$name"
}

device_file() {
    local name="$prefix-device-$2" path="$3"
    docker exec -i "$name" bash -c 'umask 077; mkdir -p "$(dirname "$1")" && cat > "$1"' _ "$path"
}

device_connected() {
    docker exec "$1" grep -q "status='connected'" /var/ossec/var/run/wazuh-agentd.state
}

case "$cmd" in
    device-agent | device-agent-keys | device-agent-enrol | device-agent-remove | device-agent-policy | device-file)
        # the network and prefix of the run that wrote <dir>/env
        prefix="$(sed -n 's/^WAZUH_PREFIX=//p' "${2:?dir}/env")"
        network="$prefix-net"
        manager_ip="$(sed -n 's|^WAZUH_API_URL=https://\(.*\):55000$|\1|p' "$2/env")"
        start=$SECONDS
        "${cmd//-/_}" "$2" "${3:?name}" "${4:-}"
        ;;
    start) start "${2:?version}" "${3:?dir}" "${@:4}" ;;
    stop) stop "${2:-}" ;;
    logs) logs ;;
    seed-state) start=$SECONDS; seed_state "${2:?dir}" ;;
    *) echo "up.sh: start, stop, logs, seed-state, device-agent, device-agent-keys, device-agent-enrol, device-agent-remove, device-agent-policy or device-file" >&2; exit 2 ;;
esac
