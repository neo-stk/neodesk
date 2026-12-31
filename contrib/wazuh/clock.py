"""Prove the pack's rules on the manager's clock on both sides of their
conditions, whatever the day and hour of the run. check.sh runs it in a
test manager whose processes have test-clock.so preloaded, with the pack
installed:

    /var/ossec/framework/python/bin/python3 clock.py

It moves the manager's clock (the offset file test-clock.so reads) to a
Wednesday and a Saturday, at noon, at three in the night and on the
minutes around 07:00 and 19:00, and sends a session to a device in
neodesk-work-hours and not in neodesk-critical-devices through a new
logtest session each time. The rules answer as their catalogue rows say:
rule 904 before 07:00 and after 19:00 on any day, rule 905 on a weekend by day,
the session's own rule otherwise. The rules are the generated ones,
unchanged: a wrong time or weekday in them fails a case on any day.

The weekday rule doesn't look at the event's time: analysisd takes the
weekday from the time it last received anything on its queue socket,
refreshed once a second by its log rotation thread (src/analysisd/
analysisd.c at v4.14.11, __crt_wday from c_timespec), and logtest events
don't arrive there. So after moving the clock each case sends one plain
line into the queue socket and waits a second. The time rule takes the
event's own hour, and Wazuh counts both ends of "07:00 - 19:00" as
inside (OS_IsonTime compares hh:mm with >= and <=).

It writes the two lists for the run and puts them back. Exit status 0
when every case raised the rule it should.
"""

import calendar
import json
import os
import socket
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import neodesk_pack as n  # noqa: E402

OFFSET = ("/tmp/neodesk-test-clock", "/var/ossec/tmp/neodesk-test-clock")
LISTS = "/var/ossec/etc/lists"
DEVICE = "vector-clock-device"


def current_offset():
    try:
        return int(open(OFFSET[0]).read().strip() or 0)
    except (OSError, ValueError):
        return 0


def set_offset(seconds):
    for p in OFFSET:
        if seconds is None:
            if os.path.exists(p):
                os.unlink(p)
        else:
            with open(p, "w") as f:
                f.write(str(int(seconds)))
    time.sleep(1.2)  # test-clock.so reads the file at most once a second


def nudge():
    """One plain line into analysisd's queue, so it takes the moved clock's
    weekday; the log rotation thread copies it within a second."""
    s = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
    try:
        s.sendto(b"1:neodesk-test-clock:clock moved", "/var/ossec/queue/sockets/queue")
    finally:
        s.close()
    time.sleep(1.5)


def write(path, data):
    with open(path, "w") as f:
        f.write(data)
    os.chown(path, 0, os.stat(os.path.dirname(path)).st_gid)
    os.chmod(path, 0o660)


def event():
    nd = {"schema": 1, "event": {"id": "x", "type": "session.started", "category": "session", "action": "session_started",
                                 "outcome": "success", "severity": "info", "time": "2026-12-05T10:15:00.123Z",
                                 "origin": "server", "source": "neodesk"},
          "server": {"url": "https://desk.example.com", "instance": "nd-1"},
          "device": {"id": DEVICE}, "actor": {"name": "vector-clock"}}
    return json.dumps({"integration": "neodesk", "neodesk": nd})


def main():
    b = 117000
    real_now = time.time() - current_offset()
    # The local time zone's offset, as the manager sees it (TZ of the
    # container): a target local time is turned into epoch seconds with it
    tz = calendar.timegm(time.localtime(real_now)) - int(real_now)

    def target(weekday, hour, minute):
        lt = time.localtime(real_now)
        days = (weekday - lt.tm_wday) % 7 or 7
        midnight = calendar.timegm((lt.tm_year, lt.tm_mon, lt.tm_mday, 0, 0, 0, 0, 0, 0)) - tz
        return midnight + days * 86400 + hour * 3600 + minute * 60 + 20

    def answer():
        s = n.Session("/var/ossec/queue/sockets/logtest")
        try:
            return int(s.process(event(), "json", "/var/lib/neodesk/wazuh/neodesk.json").get("rule", {}).get("id", 0))
        finally:
            s.close()

    wed, sat = 2, 5
    cases = [
        ("Wednesday 12:00", target(wed, 12, 0), b + 63),
        ("Wednesday 03:00", target(wed, 3, 0), b + 904),
        ("Wednesday 06:59", target(wed, 6, 59), b + 904),
        ("Wednesday 07:00", target(wed, 7, 0), b + 63),
        ("Wednesday 19:00", target(wed, 19, 0), b + 63),
        ("Wednesday 19:01", target(wed, 19, 1), b + 904),
        ("Saturday 12:00", target(sat, 12, 0), b + 905),
        ("Saturday 03:00", target(sat, 3, 0), b + 904),
        ("Sunday 15:00", target(6, 15, 0), b + 905),
    ]
    keep = {}
    for name in ("neodesk-work-hours", "neodesk-critical-devices"):
        path = os.path.join(LISTS, name)
        keep[path] = open(path).read() if os.path.exists(path) else None
    failed = 0
    try:
        write(os.path.join(LISTS, "neodesk-work-hours"), DEVICE + ":Front desk\n")
        # the list as shipped: its placeholder alone
        write(os.path.join(LISTS, "neodesk-critical-devices"),
              open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "pack", "neodesk-critical-devices")).read())
        for f in ("neodesk-work-hours.cdb", "neodesk-critical-devices.cdb"):
            if os.path.exists(os.path.join(LISTS, f)):
                os.unlink(os.path.join(LISTS, f))
        for name, when, want in cases:
            set_offset(when - time.time() + current_offset())
            nudge()
            got = answer()
            seen = time.strftime("%a %H:%M", time.localtime(time.time()))
            if got != want:
                failed += 1
                print("FAIL %s (the manager's clock said %s): want rule %d, Wazuh answered %d" % (name, seen, want, got))
            else:
                print("ok   %s (the manager's clock said %s): rule %d" % (name, seen, got))
    finally:
        set_offset(None)
        for path, data in keep.items():
            if data is None:
                if os.path.exists(path):
                    os.unlink(path)
            else:
                write(path, data)
        for f in ("neodesk-work-hours.cdb", "neodesk-critical-devices.cdb"):
            if os.path.exists(os.path.join(LISTS, f)):
                os.unlink(os.path.join(LISTS, f))
    print("clock: %d of %d cases passed" % (len(cases) - failed, len(cases)))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
