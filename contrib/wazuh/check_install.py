"""check.sh's way to run the pack installer with faults and shortcuts.

Only check.sh uses this, in its test manager; install.sh never runs it,
and neodesk_pack.py has no switch of its own that skips a check or fakes a
failure. It takes install.sh's arguments and the comma-separated names in
NEODESK_PACK_TEST_FAULT:

    restart-timeout      the next restart of the manager reports a timeout
    record-save          saving the record fails once
    skip-checks          the vectors and sequences aren't sent through
                         logtest (for runs about refusals and rollback,
                         whose files check.sh checks with logtest itself)
    change-during-check  while the checks run, someone else adds an entry
                         to neodesk-critical-devices and a comment at the
                         end of ossec.conf; then the checks fail, so the
                         rollback meets files that changed after this run
                         wrote them

Each of the first three only makes a run fail or skips work in it; none of
them is reachable through install.sh or the environment of a manager.
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import neodesk_pack as n  # noqa: E402

FAULTS = set(filter(None, os.environ.get("NEODESK_PACK_TEST_FAULT", "").split(",")))


def once(name):
    if name in FAULTS:
        FAULTS.discard(name)
        return True
    return False


real_restart, real_put_record = n.Wazuh.restart, n.State.put_record
real_logtest, real_sequences = n.run_logtest, n.run_sequences


def restart(self):
    if once("restart-timeout"):
        return False, "the restart didn't finish within %d s (fault injected by the test)" % n.RESTART_TIMEOUT
    return real_restart(self)


def put_record(self, raw):
    if once("record-save"):
        raise OSError(5, "can't save the record (fault injected by the test)")
    return real_put_record(self, raw)


def run_logtest(wazuh, *a, **kw):
    if "skip-checks" in FAULTS:
        n.say("not sending the vectors through logtest (skip-checks, set by the test)")
        return 0
    if once("change-during-check"):
        lists = os.path.join(wazuh.root, "etc", "lists", "neodesk-critical-devices")
        with open(lists, "a") as f:
            f.write("vector-changed-meanwhile:Added while the install checked\n")
        with open(os.path.join(wazuh.root, "etc", "ossec.conf"), "a") as f:
            f.write("<!-- added by someone else while the install checked -->\n")
        n.say("changed neodesk-critical-devices and ossec.conf meanwhile, and failing the checks (change-during-check)")
        return 1
    return real_logtest(wazuh, *a, **kw)


def run_sequences(wazuh, *a, **kw):
    if "skip-checks" in FAULTS:
        return 0
    return real_sequences(wazuh, *a, **kw)


n.Wazuh.restart, n.State.put_record = restart, put_record
n.run_logtest, n.run_sequences = run_logtest, run_sequences

if __name__ == "__main__":
    args = sys.argv[1:]
    command = "install"
    if "--uninstall" in args:
        args.remove("--uninstall")
        command = "uninstall"
    sys.argv = [os.path.join(os.path.dirname(os.path.abspath(__file__)), "neodesk_pack.py"), command] + args
    sys.exit(n.main())
