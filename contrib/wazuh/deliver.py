"""Deliver every row vector of the pack to a Wazuh 4.x manager the real
way and check the alerts it writes. check.sh runs it in the test manager:

    /var/ossec/framework/python/bin/python3 deliver.py \
        --vectors neodesk_vectors.jsonl --base 117000 \
        --file /var/lib/neodesk/neodesk.json --syslog 127.0.0.1:514

Each event goes in twice:

- file: appended to a file the manager's logcollector reads with
  log_format json, as the Wazuh agent on a NeoDesk host reads NeoDesk's
  file.
- syslog: sent over TCP to the manager's syslog receiver in the frame
  NeoDesk's syslog target writes, <PRI> and RFC 3164 header included,
  one event per line.

Then it reads the new lines of alerts.json and checks that each event
raised its rule (id, level, groups, compliance tags, MITRE ids) through
Wazuh's JSON decoder (the pack's device decoder for a line of a device
audit file) for the file and the pack's decoder for syslog, and
that the decoded data.neodesk is the same both ways. Logtest
(neodesk_pack.py) checks more cases; this checks that the two ways of
arrival reach analysisd as logtest assumes.

With --sequences and --rules it delivers the sequences of those
correlation rules instead, each through the file and through syslog, in
order, one step after the other's alert arrived, and checks the alert
after every step: analysisd's own state counts the events here, not a
logtest session. Each delivery gets
addresses and accounts of its own (the sequences' values with a number
for the delivery), so deliveries can't count each other's events, and
each step an event id of its own to find its alert.

Exit status 0 when every check passed, 1 otherwise.
"""

import argparse
import json
import os
import socket
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from alerts import Reader  # noqa: E402
COMPLIANCE = ("pci_dss", "gdpr", "hipaa", "nist_800_53", "tsc")
# The device audit file the manager reads with log_format json
DEVICE_FILE = "/var/lib/neodesk-audit/device-audit.json"
TIMEOUT = 120
MAX_FAILURES = 40


def flatten(obj, prefix=""):
    """{dotted path: value} of a decoded object."""
    out = {}
    if isinstance(obj, dict):
        for k, val in obj.items():
            out.update(flatten(val, prefix + k + "."))
    else:
        out[prefix.rstrip(".")] = obj
    return out
FRAME = "<134>Dec  5 10:15:00 desk-01 neodesk: "


def deliver_sequences(args):
    """Deliver the sequences of the rules named, each step through the file
    and syslog, and check the alert after every step."""
    rules = {int(x) for x in args.rules.split(",") if x.strip()}
    with open(args.sequences, encoding="utf-8") as f:
        seqs = [s for s in (json.loads(line) for line in f if line.strip()) if s["rule"] in rules]
    if {s["rule"] for s in seqs} != rules:
        print("deliver.py: no sequences for rules %s" % sorted(rules - {s["rule"] for s in seqs}), file=sys.stderr)
        return 2
    plan = []  # (way, sequence name, step name, event id, event line, step)
    k = 0
    for s in seqs:
        if s.get("lists") is not None or any(st.get("clocks") for st in s["steps"]):
            print("deliver.py: %s needs lists or a clock; deliver it by hand" % s["name"], file=sys.stderr)
            return 2
        for way in ("file", "syslog"):
            k += 1
            values = {}
            for i, st in enumerate(s["steps"]):
                e = json.loads(st["event"])
                actor = e["neodesk"].get("actor", {})
                for key in ("ip", "id", "name"):
                    if key in actor:
                        orig = actor[key]
                        if (key, orig) not in values:
                            values[(key, orig)] = ("198.18.%d.%d" % (k, len(values) + 1)) if key == "ip" else "%s-delivery-%d" % (orig, k)
                        actor[key] = values[(key, orig)]
                event_id = "delivery-%d-step-%d" % (k, i + 1)
                e["neodesk"]["event"]["id"] = event_id
                plan.append((way, s["name"], st["name"], event_id, json.dumps(e, separators=(",", ":")), st))
    # Step by step: analysisd decodes in several threads, so events sent in
    # one burst can reach the rules in another order (seen on 4.14.11).
    # Step n of every delivery goes out together, and step n+1 only after
    # their alerts are there.
    reader = Reader()
    began = time.monotonic()
    host, port = args.syslog.rsplit(":", 1)
    got = {}
    by_step = {}
    for p in plan:
        by_step.setdefault(int(p[2].split()[-1]), []).append(p)
    with open(args.file, "a", encoding="utf-8") as f, socket.create_connection((host, int(port)), timeout=30) as sock:
        for n in sorted(by_step):
            for way, _, _, _, line, _ in by_step[n]:
                if way == "file":
                    f.write(line + "\n")
                    f.flush()
                else:
                    sock.sendall((FRAME + line + "\n").encode())
            want = {p[3] for p in by_step[n]}
            deadline = time.monotonic() + TIMEOUT
            while want - got.keys() and time.monotonic() < deadline:
                time.sleep(0.2)
                for a in reader.read():
                    event_id = a.get("data", {}).get("neodesk", {}).get("event", {}).get("id")
                    if event_id is not None:
                        got.setdefault(event_id, []).append(a)
    # A last look for alerts written twice
    time.sleep(1)
    for a in reader.read():
        event_id = a.get("data", {}).get("neodesk", {}).get("event", {}).get("id")
        if event_id is not None:
            got.setdefault(event_id, []).append(a)
    failed = 0
    for way, name, step, event_id, _, st in plan:
        alerts = got.get(event_id)
        want_id = args.base + st["offset"]
        if not alerts or len(alerts) != 1 or str(alerts[0]["rule"]["id"]) != str(want_id) \
                or int(alerts[0]["rule"]["level"]) != st["level"] or list(alerts[0]["rule"].get("groups", [])) != st["groups"]:
            failed += 1
            if failed <= MAX_FAILURES:
                got_rule = alerts[0]["rule"] if alerts else {}
                print("FAIL [%s] %s, %s: want rule %d level %d; Wazuh wrote %d alert(s), the first rule %s level %s"
                      % (way, name, step, want_id, st["level"], len(alerts or []), got_rule.get("id"), got_rule.get("level")))
    print("deliver: %d failures over %d steps of %d sequences of rules %s, through the file and syslog, in %.1fs"
          % (failed, len(plan), len(seqs), ", ".join(str(args.base + r) for r in sorted(rules)), time.monotonic() - began))
    return 1 if failed else 0


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    p.add_argument("--vectors")
    p.add_argument("--sequences")
    p.add_argument("--rules", help="correlation rule offsets whose sequences --sequences delivers, comma-separated")
    p.add_argument("--base", type=int, default=117000)
    p.add_argument("--file", required=True, help="the file the manager reads with log_format json")
    p.add_argument("--syslog", required=True, help="host:port of the manager's TCP syslog receiver")
    args = p.parse_args()
    if args.sequences:
        if not args.rules:
            p.error("--sequences needs --rules")
        return deliver_sequences(args)
    if not args.vectors:
        p.error("--vectors or --sequences")

    with open(args.vectors, encoding="utf-8") as f:
        vectors = [v for v in (json.loads(line) for line in f if line.strip()) if v["case"] == "row"]
    by_id = {}
    for v in vectors:
        event_id = json.loads(v["event"])["neodesk"]["event"]["id"]
        if event_id in by_id:
            print("deliver.py: event id %s twice (%s, %s)" % (event_id, by_id[event_id]["name"], v["name"]), file=sys.stderr)
            return 2
        by_id[event_id] = v

    reader = Reader()
    began = time.monotonic()
    # A line of the device audit file comes only from that file
    def file_of(v):
        return DEVICE_FILE if v.get("location") else args.file

    def ways(v):
        modes = v.get("modes") or ["json", "syslog"]
        return [w for w, m in (("file", "json"), ("syslog", "syslog")) if m in modes]
    for path in sorted({file_of(v) for v in vectors}):
        with open(path, "a", encoding="utf-8") as f:
            for v in vectors:
                if file_of(v) == path and "file" in ways(v):
                    f.write(v["event"] + "\n")
    host, port = args.syslog.rsplit(":", 1)
    with socket.create_connection((host, int(port)), timeout=30) as s:
        for v in vectors:
            if "syslog" in ways(v):
                s.sendall((FRAME + v["event"] + "\n").encode())

    want = {(way, i) for i, v in by_id.items() for way in ways(v)}
    got = {}
    deadline = time.monotonic() + TIMEOUT
    while want - got.keys() and time.monotonic() < deadline:
        time.sleep(1)
        for a in reader.read():
            event_id = a.get("data", {}).get("neodesk", {}).get("event", {}).get("id")
            if event_id not in by_id:
                continue
            way = "file" if a.get("location") in (args.file, DEVICE_FILE) else "syslog"
            got.setdefault((way, event_id), []).append(a)

    failed = 0
    lines_out = []
    for way, event_id in sorted(want):
        v = by_id[event_id]
        alerts = got.get((way, event_id))
        decoder = (v.get("decoder") or "json") if way == "file" else "neodesk"
        expected = "rule %d level %d, decoder %s" % (args.base + v["offset"], v["level"], decoder)
        if not alerts:
            failed += 1
            lines_out.append("FAIL [%s] %s: want %s; no alert arrived" % (way, v["name"], expected))
            continue
        a = alerts[0]
        rule, dec = a.get("rule", {}), a.get("decoder", {}).get("name")
        if (len(alerts) != 1 or str(rule.get("id")) != str(args.base + v["offset"])
                or int(rule.get("level", -1)) != v["level"] or dec != decoder
                or list(rule.get("groups", [])) != v["groups"]):
            failed += 1
            lines_out.append("FAIL [%s] %s: want %s, groups %s; Wazuh wrote %d alert(s), the first rule %s level %s groups %s, decoder %s"
                  % (way, v["name"], expected, v["groups"], len(alerts), rule.get("id"), rule.get("level"),
                     rule.get("groups"), dec))
            continue
        for key in COMPLIANCE:
            if list(rule.get(key, [])) != v.get(key, []):
                failed += 1
                lines_out.append("FAIL [%s] %s: want %s %s; the alert has %s" % (way, v["name"], key, v.get(key, []), rule.get(key, [])))
                break
        else:
            if list(rule.get("mitre", {}).get("id", [])) != v.get("mitre", []):
                failed += 1
                lines_out.append("FAIL [%s] %s: want mitre %s; the alert has %s"
                                 % (way, v["name"], v.get("mitre", []), rule.get("mitre", {}).get("id", [])))

    # The decoded event must be the same whichever way it came
    for event_id, v in sorted(by_id.items()):
        f, sl = got.get(("file", event_id)), got.get(("syslog", event_id))
        if not f or not sl:
            continue
        a, b = f[0].get("data", {}).get("neodesk"), sl[0].get("data", {}).get("neodesk")
        if a != b:
            failed += 1
            diff = sorted(k for k in set(flatten(a)) | set(flatten(b)) if flatten(a).get(k) != flatten(b).get(k))
            lines_out.append("FAIL [file/syslog] %s: data.neodesk differs between the file and syslog at %s" % (v["name"], ", ".join(diff[:5])))
    for line in lines_out[:MAX_FAILURES]:
        print(line)
    if len(lines_out) > MAX_FAILURES:
        print("FAIL and %d more" % (len(lines_out) - MAX_FAILURES))
    print("deliver: %d failures over %d events through the file and syslog (rule, level, groups, compliance, MITRE, "
          "decoder, the same data.neodesk both ways) in %.1fs" % (failed, len(want), time.monotonic() - began))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
