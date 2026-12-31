# shellcheck shell=bash
# check.sh and integrations/check.sh read this file; $py is the managers'
# Python.

# ready <container> <seconds>: analysisd, remoted and logcollector run and
# the logtest socket answers
# shellcheck disable=SC2154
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
