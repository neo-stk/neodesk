"""Check the pack's endpoint rules on a Wazuh 4.x manager the way agents
reach it. check.sh runs it in the test manager:

    /var/ossec/framework/python/bin/python3 endpoint.py \
        --sequences neodesk_sequences.jsonl --base 117000

The endpoint rules that hang on Wazuh's own rules (a new administrator,
a cleared log, protection switched off soon after a session the device
let in) can't be checked with logtest: logtest has no way to send a
Windows event, which the manager decodes from the queue an agent sends
it on. So each sequence of those rules (the ones marked queue) goes
through analysisd's own event socket, step by step, as the events of
agents: a line of the device audit file on the queue of a file, a
Windows event on the queue of an event channel, a Linux log line on the
queue of a file. Each sequence gets agent ids of its own, so sequences
can't see each other's sessions, and a step's agent "b" is another agent
than its "a". After each step the script waits for that agent's next
alert in alerts.json and checks it: the pack's rule by id, level, groups
and MITRE ids, or Wazuh's own rule by its id. It reads alerts.json across
the day change (alerts.py).

Before the first sequence, and after each restart or reload, a canary
event goes into the queue the way the steps do, and the sequences start
only once its alert is in alerts.json. When a step gets no alert, the
script prints, once, what the manager shows: its clock, alerts.json and
the day's files, analysisd's state and process, the event socket and the
end of ossec.log.

A sequence that names lists (the unknown-server rules) runs with exactly
those lists: the script writes them, has analysisd load them (a reload
from 4.13, a restart before) and puts the lists back at the end.

With --absent it checks a manager whose ruleset leaves out the Wazuh
rules some endpoint rules hang on: those rules must never answer, and
every other sequence still passes. A rule whose sequences name a
min_wazuh newer than the manager is treated the same way: that Wazuh
lacks the rules it hangs on.

Exit status 0 when every check passed, 1 otherwise.
"""

import argparse
import glob
import itertools
import json
import os
import re
import socket
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
from alerts import Reader  # noqa: E402

QUEUE = "/var/ossec/queue/sockets/queue"
LISTS = "/var/ossec/etc/lists"
STATE = "/var/ossec/var/run/wazuh-analysisd.state"
OSSEC_LOG = "/var/ossec/logs/ossec.log"
# Wazuh's own sshd rules (5710 and the rules on it) answer this line on
# every 4.x manager; the canary agents' ids are below the sequences' ones.
CANARY = "Dec 10 00:00:00 neodesk-canary sshd[4711]: Invalid user neodesk-canary from 192.0.2.10 port 4711"
CANARY_TIMEOUT = 300
TIMEOUT = 30
# How long to wait for an alert a rule that must never answer could raise
QUIET_TIMEOUT = 8


def load_lists(reader, canaries):
    """Have analysisd read the lists again: a reload from 4.13, else a
    restart; then wait until it raises alerts again."""
    reload = subprocess.run([sys.executable, os.path.join(HERE, "neodesk_pack.py"), "reload"],
                            capture_output=True, text=True, timeout=300)
    if reload.returncode != 0:
        subprocess.run(["/var/ossec/bin/wazuh-control", "restart"], capture_output=True, timeout=600)
    wait_ready(reader, canaries, "after loading the lists")


def wait_ready(reader, canaries, when):
    """Send a canary event into analysisd's queue, as the steps go, until
    its alert is in alerts.json; exit when none comes."""
    agent = "%03d" % (100 + next(canaries))
    message = ("1:[%s] (neodesk-canary-%s) any->/var/log/auth.log:%s" % (agent, agent, CANARY)).encode()
    end = time.monotonic() + CANARY_TIMEOUT
    while time.monotonic() < end:
        try:
            s = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
            s.connect(QUEUE)
            s.send(message)
            s.close()
        except OSError:
            time.sleep(2)
            continue
        a = wait_for(reader, agent, 10)
        if a is not None:
            return
    evidence(reader, "the canary %s" % when)
    raise SystemExit("endpoint: the manager never came back %s: analysisd raised no alert for a canary "
                     "event sent to its queue in %ds" % (when, CANARY_TIMEOUT))


def run(cmd):
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
        return (r.stdout + r.stderr).strip() or "(no output, exit %d)" % r.returncode
    except (OSError, subprocess.SubprocessError) as e:
        return "(%s)" % e


def evidence(reader, what):
    """What the manager shows when an alert didn't come."""
    out = ["endpoint: evidence for %s" % what,
           "  manager clock: %s" % time.strftime("%Y-%m-%d %H:%M:%S %Z"),
           "  alerts.json: %s, read up to %s" % (run(["stat", "-c", "inode %i, %s bytes, changed %y", reader.path]),
                                                 reader.mark())]
    days = sorted(glob.glob(reader.daily), key=os.path.getmtime)[-2:]
    out.append("  latest daily files: %s" % ", ".join(
        "%s (inode %d, %d bytes)" % (p, os.stat(p).st_ino, os.path.getsize(p)) for p in days))
    for line in reader.tail(3):
        out.append("  alerts.json: %s" % line[:300])
    out.append("  analysisd: %s" % run(["pgrep", "-a", "wazuh-analysisd"]).replace("\n", "; "))
    try:
        state = [line for line in open(STATE) if line.strip() and not line.startswith("#")]
        out += ["  state: %s" % line.strip() for line in state]
    except OSError as e:
        out.append("  state: %s" % e)
    try:
        s = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
        s.connect(QUEUE)
        s.close()
        out.append("  event socket %s takes messages" % QUEUE)
    except OSError as e:
        out.append("  event socket %s: %s" % (QUEUE, e))
    try:
        with open(OSSEC_LOG, "rb") as f:
            f.seek(0, 2)
            f.seek(max(0, f.tell() - 16384))
            out += ["  ossec.log: %s" % line.decode("utf-8", "replace") for line in f.read().splitlines()[-30:]]
    except OSError as e:
        out.append("  ossec.log: %s" % e)
    print("\n".join(out), flush=True)


def write_lists(lists):
    """Write each named list with exactly its lines and drop its .cdb."""
    for name, lines in lists.items():
        with open(os.path.join(LISTS, name), "w") as f:
            f.write("".join(line + "\n" for line in lines))
        try:
            os.remove(os.path.join(LISTS, name + ".cdb"))
        except FileNotFoundError:
            pass


def wait_for(reader, agent, timeout):
    """The first alert of an agent the reader gets, or None after timeout.
    The alerts read past it are dropped: each step has agents of its own."""
    end = time.monotonic() + timeout
    while True:
        for a in reader.read():
            if a.get("agent", {}).get("id") == agent:
                return a
        if time.monotonic() > end:
            return None
        time.sleep(0.2)


def manager_version():
    """The manager's version as a tuple, (0,) when it can't be read."""
    try:
        out = subprocess.run(["/var/ossec/bin/wazuh-control", "info", "-v"], capture_output=True, text=True, timeout=30).stdout
    except (OSError, subprocess.SubprocessError):
        return (0,)
    m = re.search(r"(\d+)\.(\d+)\.(\d+)", out)
    return tuple(int(x) for x in m.groups()) if m else (0,)


def describe(a):
    if a is None:
        return "no alert"
    r = a.get("rule", {})
    return "rule %s level %s groups %s mitre %s, decoder %s" % (
        r.get("id"), r.get("level"), r.get("groups"), r.get("mitre", {}).get("id", []), a.get("decoder", {}).get("name"))


def check(step, a, base, absent):
    """A problem with the alert of a step, or None."""
    if step.get("stock_rule"):
        want = step["stock_rule"]
        if a is None or int(a["rule"]["id"]) != want:
            return "want Wazuh's rule %d; Wazuh wrote %s" % (want, describe(a))
        return None
    want = base + step["offset"]
    if a is None:
        return "want rule %d; Wazuh wrote no alert" % want
    r = a["rule"]
    got = int(r["id"])
    if got != want or int(r.get("level", -1)) != step["level"] or list(r.get("groups", [])) != step["groups"] \
            or list(r.get("mitre", {}).get("id", [])) != step.get("mitre", []):
        return "want rule %d level %d groups %s mitre %s; Wazuh wrote %s" % (
            want, step["level"], step["groups"], step.get("mitre", []), describe(a))
    if step.get("decoder") and a.get("decoder", {}).get("name") != step["decoder"]:
        return "want decoder %s; Wazuh wrote %s" % (step["decoder"], describe(a))
    return None


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    p.add_argument("--sequences", required=True)
    p.add_argument("--base", type=int, default=117000)
    p.add_argument("--absent", default="",
                   help="offsets of endpoint rules whose Wazuh parents the ruleset leaves out, comma-separated: "
                        "they must never answer")
    args = p.parse_args()
    absent = {int(x) for x in args.absent.split(",") if x.strip()}
    seqs = [json.loads(l) for l in open(args.sequences, encoding="utf-8") if l.strip()]
    seqs = [s for s in seqs if s.get("queue")]
    version = manager_version()
    for s in seqs:
        need = tuple(int(x) for x in s.get("min_wazuh", "0.0.0").split("."))
        if version < need:
            absent.add(s["rule"])
    if absent:
        print("endpoint: rules %s must never answer (their Wazuh rules are left out or newer than %s)"
              % (", ".join(str(args.base + r) for r in sorted(absent)), ".".join(map(str, version))))
    if not seqs:
        print("endpoint: no sequences go through the queue")
        return 1
    # Sequences without lists first, then each set of lists in turn
    seqs.sort(key=lambda s: json.dumps(s.get("lists"), sort_keys=True) if s.get("lists") is not None else "")
    originals = {}
    current = None
    sock = None
    failed, began = 0, time.monotonic()
    reader = Reader()
    canaries = itertools.count()
    wait_ready(reader, canaries, "before the first sequence")
    reported = False
    for n, seq in enumerate(seqs):
        want = seq.get("lists")
        if want is not None and want != current:
            for name in want:
                if name not in originals:
                    originals[name] = open(os.path.join(LISTS, name)).read()
            write_lists(want)
            load_lists(reader, canaries)
            current = want
            sock = None
        if sock is None:
            sock = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
            sock.connect(QUEUE)
        agents = {"a": "%03d" % (200 + 2 * n), "b": "%03d" % (201 + 2 * n)}
        problem = None
        for i, step in enumerate(seq["steps"]):
            agent = agents[step["agent"]]
            location = "[%s] (vector-agent-%s) any->%s" % (agent, agent, step["location"])
            sock.send(("%s:%s:%s" % (step["queue_type"], location, step["event"])).encode("utf-8"))
            a = wait_for(reader, agent, QUIET_TIMEOUT if seq["rule"] in absent else TIMEOUT)
            if seq["rule"] in absent:
                # the rule's Wazuh parent is left out: nothing of the
                # endpoint rule may answer, whatever the step expects
                if a is not None and int(a["rule"]["id"]) == args.base + seq["rule"]:
                    problem = "step %d: rule %d answered, but its Wazuh parent is left out" % (i + 1, args.base + seq["rule"])
                    break
                continue
            problem = check(step, a, args.base, absent)
            if problem:
                problem = "step %d: %s" % (i + 1, problem)
                if a is None and not reported:
                    evidence(reader, "%s, step %d" % (seq["name"], i + 1))
                    reported = True
                break
        if problem:
            failed += 1
            print("FAIL %s, %s" % (seq["name"], problem))
        else:
            print("ok   %s" % seq["name"])
    if originals:
        write_lists({name: text.splitlines() for name, text in originals.items()})
        load_lists(reader, canaries)
    print("endpoint: %d of %d sequences passed through the manager's queue in %.1fs"
          % (len(seqs) - failed, len(seqs), time.monotonic() - began), flush=True)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
