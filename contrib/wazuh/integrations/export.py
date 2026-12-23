#!/usr/bin/env python3
"""Lay the content pack out as a folder for github.com/wazuh/integrations.

    export.py export --out DIR    write the folder (integrations/neodesk_wazuh_v4 in a clone)
    export.py check DIR           exit 1 when DIR differs from what export writes now
    export.py logtest DIR         run the folder's test files through the manager's logtest
    export.py warnings DIR        sort new warnings of wazuh-analysisd -t (stdin) into expected and not
    export.py selftest            the script's own tests, without Wazuh

Everything comes from ../pack (the files `neodesk-server wazuh pack export`
writes), ../dashboards, ../localfile.xml and .github/test-wazuh/versions.txt,
so the folder for a new pack version is one `export` and a commit in the fork.
The output depends on nothing else: no date, no commit, no host.

logtest runs on a manager with Wazuh's own Python, like ../neodesk_pack.py,
whose logtest client it uses.
"""

import argparse
import configparser
import re
import filecmp
import json
import os
import shutil
import sys
import tempfile
import xml.etree.ElementTree as ET

HERE = os.path.dirname(os.path.abspath(__file__))
WAZUH_DIR = os.path.dirname(HERE)
REPO = os.path.dirname(os.path.dirname(WAZUH_DIR))
NAME = "neodesk_wazuh_v4"
TITLE = "# NeoDesk-Wazuh Integration"
JSON_LOCATION = "/var/lib/neodesk/wazuh/neodesk.json"
SYSLOG_HEADER = "Dec  5 10:15:00 desk-01 "
SYSLOG_LOCATION = "198.51.100.10"
REPO_URL = "https://github.com/neo-stk/neodesk"
CONTRIB_URL = REPO_URL + "/tree/main/contrib/wazuh"
README_URL = REPO_URL + "/blob/main/contrib/wazuh/README.md"

# Where a pack file that goes to the manager (its "dir" in the manifest)
# goes in the folder
DIRS = {"etc/decoders": "ruleset/decoders", "etc/rules": "ruleset/rules", "etc/lists": "ruleset/lists"}

# The commands of "Using the Integration Files", run as they stand by check.sh
INSTALL_COMMANDS = """\
sudo install -m 0660 -o wazuh -g wazuh ruleset/decoders/*.xml /var/ossec/etc/decoders/
sudo install -m 0660 -o wazuh -g wazuh ruleset/rules/*.xml /var/ossec/etc/rules/
for f in ruleset/lists/neodesk-*; do
    [ -e "/var/ossec/etc/lists/${f##*/}" ] || sudo install -m 0660 -o wazuh -g wazuh "$f" /var/ossec/etc/lists/
done
"""


# Wazuh's own rules an endpoint rule hangs on that a tested version lacks:
# analysisd warns (7617, then 7619 once no parent is left) and leaves the
# endpoint rule out there
MISSING_STOCK = {2946: "4.10"}
MISSING_PARENT = re.compile(r"\(7617\): Signature ID '(\d+)' was not found .* of rule '(\d+)'")
NO_PARENT_LEFT = re.compile(r"\(7619\): Empty 'if_sid' value\. Rule '(\d+)' will be ignored")


class Problem(Exception):
    pass


def read(path, mode="r"):
    with open(path, mode) as f:
        return f.read()


def xml_body(text):
    """The elements of a Wazuh XML file, which has several roots."""
    if text.startswith("<?xml"):
        text = text.split("?>", 1)[1]
    return ET.fromstring("<root>" + text + "</root>")


def rules_of(path):
    out = []
    for r in xml_body(read(path)).iter("rule"):
        mitre = [i.text.strip() for i in r.findall("mitre/id")]
        desc = (r.findtext("description") or "").strip()
        parents = [int(x) for x in re.split(r"[\s,]+", r.findtext("if_sid") or "") if x]
        out.append({"id": int(r.get("id")), "level": int(r.get("level")), "description": desc, "mitre": mitre,
                    "if_sid": parents})
    return out


def folder_rules(folder):
    d = os.path.join(folder, "ruleset", "rules")
    return [r for name in sorted(os.listdir(d)) for r in rules_of(os.path.join(d, name))]


def sort_warnings(lines, rules):
    """(expected, unexpected) among new warnings of wazuh-analysisd -t: a
    rule of the folder whose if_sid names a rule of Wazuh's own that isn't
    there (7617) is expected, and so is the 7619 for such a rule; anything
    else isn't."""
    ids = {r["id"] for r in rules}
    gone, expected, unexpected = set(), [], []
    for line in lines:
        m = MISSING_PARENT.search(line)
        if m and int(m.group(2)) in ids and int(m.group(1)) not in ids:
            gone.add(int(m.group(2)))
            expected.append(line)
    for line in lines:
        if line in expected:
            continue
        m = NO_PARENT_LEFT.search(line)
        if m and int(m.group(1)) in gone:
            expected.append(line)
        else:
            unexpected.append(line)
    return expected, unexpected


def ini_value(s):
    """A value configparser reads back unchanged: one line, no leading or
    trailing blanks (a vector event never has either)."""
    if "\n" in s or "\r" in s or s != s.strip():
        raise Problem("a test event can't go into an ini file as it is: %r" % s[:80])
    return s


def section_name(name, seen):
    n = "NeoDesk: " + name.replace("[", "(").replace("]", ")")
    if n in seen:
        raise Problem("two test cases are named %r" % n)
    seen.add(n)
    return n


def case_input(v):
    """(log_format, line, location) a vector goes through logtest with:
    the JSON line where the vector allows it, else its syslog line."""
    modes = v.get("modes") or ["json", "syslog"]
    if "json" in modes:
        return "json", v["event"], v.get("location") or JSON_LOCATION
    return "syslog", SYSLOG_HEADER + (v.get("program") or "neodesk") + ": " + v["event"], SYSLOG_LOCATION


def expected_decoder(v, log_format):
    if v.get("any_decoder"):
        return None
    if log_format == "syslog":
        return "neodesk"
    return v.get("decoder") or "json"


def row_cases(vectors, base):
    """One case per catalogue row: the event a rule is written for."""
    cases, seen = [], set()
    for v in vectors:
        if v["case"] != "row" or v["offset"] < 0:
            continue
        fmt, line, location = case_input(v)
        cases.append({"section": section_name(v["name"], seen), "log_format": fmt, "log": ini_value(line),
                      "location": location, "rule": base + v["offset"], "level": v["level"],
                      "decoder": expected_decoder(v, fmt)})
    return cases


def logtest_only(seq):
    """Whether a correlation test runs in one logtest session as it is: no
    list entries, no agent's events through analysisd's queue, no clock and
    no Wazuh version of its own."""
    if seq.get("lists") or seq.get("queue") or seq.get("min_wazuh"):
        return False
    if seq.get("modes") and "json" not in seq["modes"]:
        return False
    for s in seq["steps"]:
        if s.get("agent") or s.get("queue_type") or s.get("clocks") or s.get("stock_rule"):
            return False
    return True


def sequence_cases(sequences, base):
    cases, seen = [], set()
    for seq in sequences:
        if not logtest_only(seq):
            continue
        steps = []
        for s in seq["steps"]:
            steps.append({"log": ini_value(s["event"]), "location": s.get("location") or JSON_LOCATION,
                          "rule": base + s["offset"] if s["offset"] >= 0 else None, "level": s["level"],
                          "decoder": s.get("decoder") or "json"})
        cases.append({"section": section_name(seq["name"], seen), "steps": steps})
    return cases


def write_ini(path, header, sections):
    lines = ["; " + h if h else ";" for h in header]
    for name, items in sections:
        lines.append("")
        lines.append("[%s]" % name)
        for k, val in items:
            lines.append("%s = %s" % (k, val))
    with open(path, "w", newline="\n") as f:
        f.write("\n".join(lines) + "\n")


ROW_HEADER = [
    "NeoDesk: one wazuh-logtest case per rule of an event type or audit action.",
    "Generated from NeoDesk's event catalogue by contrib/wazuh/integrations/export.py",
    "in " + REPO_URL + "; don't edit by hand.",
    "",
    "Each section is one event, with the rule id, alert level and decoder it",
    "raises, alone or after the others in one logtest session. The JSON lines",
    "are what NeoDesk writes to its file and sends to the API; location is the",
    "file a line comes from where a rule depends on it (the device audit file),",
    "log_format where it isn't json.",
]

SEQUENCE_HEADER = [
    "NeoDesk: tests of the correlation rules.",
    "Generated from NeoDesk's event catalogue by contrib/wazuh/integrations/export.py",
    "in " + REPO_URL + "; don't edit by hand.",
    "",
    "Each section is one logtest session: the logs go in order, and after log N",
    "Wazuh answers rule N at alert N with decoder N (rule N = none: no rule of the",
    "pack). location N is the file log N comes from. The tests that need list",
    "entries, an agent's events or Wazuh's own rules run in NeoDesk's CI only.",
]


def row_sections(cases):
    out = []
    for c in cases:
        items = [("log 1 pass", c["log"]), ("rule", c["rule"]), ("alert", c["level"])]
        if c["decoder"]:
            items.append(("decoder", c["decoder"]))
        if c["log_format"] != "json":
            items.append(("log_format", c["log_format"]))
        if c["location"] != JSON_LOCATION:
            items.append(("location", c["location"]))
        out.append((c["section"], items))
    return out


def seq_sections(cases):
    out = []
    for c in cases:
        items = []
        for i, s in enumerate(c["steps"], 1):
            items += [("log %d pass" % i, s["log"]), ("rule %d" % i, s["rule"] if s["rule"] is not None else "none"),
                      ("alert %d" % i, s["level"]), ("decoder %d" % i, s["decoder"])]
            if s["location"] != JSON_LOCATION:
                items.append(("location %d" % i, s["location"]))
        out.append((c["section"], items))
    return out


def md_cell(s):
    return s.replace("|", "\\|")


def versions_tested():
    out = []
    for line in read(os.path.join(REPO, ".github", "test-wazuh", "versions.txt")).splitlines():
        line = line.strip()
        if line and not line.startswith("#"):
            out.append(line)
    if not out:
        raise Problem(".github/test-wazuh/versions.txt names no Wazuh version")
    return out


def and_list(items):
    items = list(items)
    return items[0] if len(items) == 1 else ", ".join(items[:-1]) + " and " + items[-1]


def readme(m, rules, files, row_count, seq_count, untested, versions, sample_rule):
    base = m["base"]
    v = m["version"]
    tested = and_list(versions)
    xml_files = [f for f in files if f["dir"] != "etc/lists"]
    lists = m["lists"]
    out = []
    w = out.append
    w(TITLE)
    w("")
    w("## Table of Contents")
    w("")
    w("* [Introduction](#introduction)")
    w("* [Prerequisites](#prerequisites)")
    w("* [Installation and Configuration](#installation-and-configuration)")
    w("    * [Installing NeoDesk](#installing-neodesk)")
    w("    * [Initial NeoDesk Configuration](#initial-neodesk-configuration)")
    w("    * [Installing Wazuh (if applicable)](#installing-wazuh-if-applicable)")
    w("    * [Initial Wazuh Configuration (if applicable)](#initial-wazuh-configuration-if-applicable)")
    w("    * [Using the Integration Files](#using-the-integration-files)")
    w("* [Integration Steps](#integration-steps)")
    w("* [Integration Testing](#integration-testing)")
    w("* [Rules](#rules)")
    w("* [Sources](#sources)")
    w("* [Provenance and Maintenance](#provenance-and-maintenance)")
    w("")
    w("---")
    w("")
    w("### Introduction")
    w("")
    w("NeoDesk is open-source remote support software: a self-hosted server with a")
    w("web console, and an app on Windows, macOS and Linux devices for remote")
    w("sessions, file transfers and fleet tasks.")
    w("")
    w("This folder has the rules, decoders and CDB lists for the events NeoDesk")
    w("sends to Wazuh 4.x, and five dashboards. Every NeoDesk event (a remote")
    w("session, a sign-in, a changed role, an audit log entry, a device report)")
    w("raises a rule of its own with a level, groups, compliance tags (PCI DSS,")
    w("GDPR, HIPAA, NIST 800-53, TSC) and, where it looks like an attack, a MITRE")
    w("ATT&CK technique. Correlation rules raise their own alert when several")
    w("events together look like an attack: failed sign-ins followed by one that")
    w("works, many devices deleted in a short time, a session outside working")
    w("hours. Endpoint rules join the NeoDesk app's device audit file with Wazuh's")
    w("own Windows and Linux rules on the same agent, for example an administrator")
    w("added on a device soon after a remote session was let in there.")
    w("")
    w("This is content pack version %d. Rule ids %d to %d." % (v, m["rule_ids"]["first"], m["rule_ids"]["last"]))
    w("")
    w("---")
    w("")
    w("### Prerequisites")
    w("")
    w("* Wazuh manager %s or later, below %s. Tested with %s." % (m["wazuh"]["min"], m["wazuh"]["below"], tested))
    w("* A NeoDesk server of version 4.0 or later, with events to Wazuh switched on.")
    w("* For the endpoint rules: a Wazuh agent on the devices that reads the NeoDesk")
    w("  app's device audit file, and for the rules on Wazuh's own rules the Windows")
    w("  Security, System, Defender and Firewall channels or the Linux authentication log.")
    w("* The rule ids %d to %d free on the manager. Where they are taken, NeoDesk" % (m["rule_ids"]["first"], m["rule_ids"]["last"]))
    w("  exports the same files at another base: `neodesk-server wazuh pack export --base 101000 --out DIR`.")
    w("")
    w("---")
    w("")
    w("### Installation and Configuration")
    w("")
    w("#### Installing NeoDesk")
    w("")
    w("See NeoDesk's documentation: <https://docs.neode.sk/getting-started/>.")
    w("")
    w("#### Initial NeoDesk Configuration")
    w("")
    w("NeoDesk sends each event as one line of JSON that starts with")
    w("`{\"integration\":\"neodesk\",\"neodesk\":{...}}`; Wazuh shows the fields under")
    w("`data.neodesk.*`. Connect NeoDesk to Wazuh and switch the events on, in the")
    w("console or with NeoDesk's command line:")
    w("")
    w("```sh")
    w("neodesk wazuh events-update <connection> -F enabled=true")
    w("```")
    w("")
    w("NeoDesk can send the events three ways, and the rules work with each:")
    w("")
    w("* A file a Wazuh agent reads (the default): NeoDesk appends the lines to")
    w("  `wazuh/neodesk.json` in its data folder.")
    w("* Wazuh's API (`POST /events`).")
    w("* The manager's syslog receiver, with the program name `neodesk`. Wazuh's own")
    w("  JSON decoder doesn't take such a line, so this folder brings a decoder for it.")
    w("")
    w("The pages on Wazuh in NeoDesk's documentation (<https://docs.neode.sk/operations/wazuh/>)")
    w("and the README of the pack (<%s>) have the details." % README_URL)
    w("")
    w("#### Installing Wazuh (if applicable)")
    w("")
    w("A standard Wazuh installation: <https://documentation.wazuh.com/current/installation-guide/index.html>.")
    w("")
    w("#### Initial Wazuh Configuration (if applicable)")
    w("")
    w("For the file, add this block inside `<ossec_config>` on the agent of the")
    w("NeoDesk server's host, with the path NeoDesk shows for the target:")
    w("")
    w("```xml")
    w(localfile_block())
    w("```")
    w("")
    w("For syslog, the manager needs a `<remote>` block with `<connection>syslog</connection>`")
    w("that allows the NeoDesk server's address.")
    w("")
    w("For the endpoint rules, add the device audit file on each device's agent")
    w("(`log_format` `json`): `/var/lib/neodesk-audit/device-audit.json` on Linux,")
    w("`C:\\Program Files\\NeoDesk Audit\\device-audit.json` on Windows and")
    w("`/Library/Logs/NeoDesk Audit/device-audit.json` on macOS. The device rules")
    w("take a line only from these paths.")
    w("")
    w("#### Using the Integration Files")
    w("")
    w("| File | Goes to |")
    w("|---|---|")
    for f in sorted(xml_files, key=lambda f: (f["dir"], f["name"])):
        w("| `%s/%s` | `/var/ossec/%s/` |" % (DIRS[f["dir"]], f["name"], f["dir"]))
    w("| `ruleset/lists/neodesk-*` | `/var/ossec/etc/lists/`, declared in `ossec.conf` |")
    w("| `dashboards/neodesk-dashboards.ndjson` | Dashboard Management → Saved objects → Import |")
    w("| `neodesk.ini`, `neodesk_correlation.ini`, `sample_logs.txt` | Tests, stay here |")
    w("")
    w("The numbers in front of the file names set the load order: the rules load")
    w("after Wazuh's rule templates and before `local_rules.xml`, the endpoint rules")
    w("after Wazuh's last rule file, and the device decoder before Wazuh's JSON")
    w("decoder. Keep the names.")
    w("")
    w("On the manager, as root, from this folder:")
    w("")
    w("```sh")
    out.extend(INSTALL_COMMANDS.rstrip("\n").split("\n"))
    w("```")
    w("")
    w("A list that is already there keeps its entries. Declare the lists inside the")
    w("existing `<ruleset>` section of `/var/ossec/etc/ossec.conf`; Wazuh reads only")
    w("declared lists:")
    w("")
    w("```xml")
    for l in lists:
        w("<list>%s</list>" % l["path"])
    w("```")
    w("")
    w("Then check the configuration and restart the manager:")
    w("")
    w("```sh")
    w("sudo /var/ossec/bin/wazuh-analysisd -t")
    w("sudo systemctl restart wazuh-manager")
    w("```")
    w("")
    w("On a cluster, install on the master, which copies the files to the workers,")
    w("and declare the lists in each worker's `ossec.conf`.")
    w("")
    w("NeoDesk can also install and update these files itself through Wazuh's API,")
    w("and `install.sh` in NeoDesk's repository does it on the manager with a")
    w("check of every test event and a rollback when one fails: <%s>." % CONTRIB_URL)
    w("")
    w("The dashboards (NeoDesk overview, remote sessions, sign-ins and accounts,")
    w("administration and fleet, security events) use the existing `wazuh-alerts-*`")
    w("index pattern. Import `dashboards/neodesk-dashboards.ndjson` after the first")
    w("NeoDesk event reached Wazuh, under **Dashboard Management → Saved objects →")
    w("Import**, with overwrite for updates.")
    w("")
    w("---")
    w("")
    w("### Integration Steps")
    w("")
    w("1. Install the files above and restart the manager.")
    w("2. Connect NeoDesk to Wazuh and switch the events on.")
    w("3. Point the agent on the NeoDesk server's host at NeoDesk's file (or use the API or syslog).")
    w("4. For the endpoint rules, add the device audit file on the devices' agents.")
    w("5. Fill the lists you use, then restart the manager.")
    w("")
    w("The lists ship with one placeholder line each (`_neodesk_none:no entries yet`),")
    w("which never matches, so the rules that use a list stay quiet until it has")
    w("entries. Once NeoDesk is connected to Wazuh it keeps them in sync through")
    w("Wazuh's API. By hand: one line per entry, the key, a colon and the value;")
    w("a key with a colon (an IPv6 address) goes in double quotes.")
    w("")
    w("| List | Key | Value | What it is for |")
    w("|---|---|---|---|")
    for l in lists:
        w("| `%s` | %s | %s | %s |" % (l["name"], md_cell(l["key"]), md_cell(l["value"]), md_cell(l["description"])))
    w("")
    maintained = [l["name"] for l in lists if l.get("maintained")]
    if maintained:
        w("The rules that look for a missing entry in %s stay quiet until the list" % and_list("`%s`" % n for n in maintained))
        w("also holds the line `neodesk:maintained`, which says someone keeps it.")
        w("")
    w("A session started on a device, as NeoDesk sends it:")
    w("")
    w("```json")
    w(SAMPLE_EVENT)
    w("```")
    w("")
    w("---")
    w("")
    w("### Integration Testing")
    w("")
    w("Paste an event into `wazuh-logtest` on the manager:")
    w("")
    w("```sh")
    w("echo '%s' | sudo /var/ossec/bin/wazuh-logtest" % SAMPLE_EVENT)
    w("```")
    w("")
    w("The end of the output names the rule:")
    w("")
    w("```")
    w("**Phase 3: Completed filtering (rules).")
    w("\tid: '%d'" % sample_rule["id"])
    w("\tlevel: '%d'" % sample_rule["level"])
    w("\tdescription: '%s'" % sample_rule["description"])
    w("```")
    w("")
    w("`neodesk.ini` has %d cases, one per rule of an event type or audit action, and" % row_count)
    w("`neodesk_correlation.ini` %d tests of the correlation rules, each a sequence of" % seq_count)
    w("events in one logtest session. `sample_logs.txt` has the events of `neodesk.ini`,")
    w("one per line. On %s, with the files installed as above, every case raises" % tested)
    w("its rule at its level with its decoder, and `wazuh-analysisd -t` passes;")
    w("NeoDesk's CI checks that for every change to the pack, as well as the tests")
    w("that need list entries, an agent's events or Wazuh's own rules, and the")
    w("delivery through a file, the API and syslog.")
    if untested:
        w("")
        w("Rules without a test in this folder, because a single logtest session can't")
        w("raise them: %s." % and_list(str(i) for i in untested))
    for stock, version in sorted(MISSING_STOCK.items()):
        on = [r["id"] for r in rules if stock in r["if_sid"]]
        if on:
            w("")
            w("Wazuh %s has no rule %d. There `wazuh-analysisd -t` warns (7617, 7619) that it" % (version, stock))
            w("leaves out %s, which hangs on it; the other rules load." % and_list(str(i) for i in on))
    w("")
    w("---")
    w("")
    w("### Rules")
    w("")
    w("| Id | Level | Description | MITRE |")
    w("|---|---|---|---|")
    for r in rules:
        w("| %d | %d | %s | %s |" % (r["id"], r["level"], md_cell(r["description"]), ", ".join(r["mitre"])))
    w("")
    w("Level 0 rules group the events and raise no alert. MITRE techniques are only")
    w("on rules for something that looks like an attack.")
    w("")
    w("---")
    w("")
    w("### Sources")
    w("")
    w("* NeoDesk: <%s>" % REPO_URL)
    w("* The pack, its installer and its checks: <%s>" % CONTRIB_URL)
    w("* NeoDesk's documentation: <https://docs.neode.sk/>")
    w("")
    w("## Provenance and Maintenance")
    w("")
    w("* Original source: NeoDesk's repository, `contrib/wazuh`. The rules, decoders,")
    w("  lists and dashboards are generated from NeoDesk's event catalogue and were")
    w("  written from scratch; no other ruleset was adapted. The endpoint rules refer")
    w("  to Wazuh's own rules by id only.")
    w("* Adapted by: the NeoDesk maintainers (GitHub: neo-stk).")
    w("* Tested versions: Wazuh manager %s; NeoDesk content pack version %d." % (tested, v))
    w("* Maintainer: the NeoDesk maintainers (GitHub: neo-stk). Issues: <%s/issues>." % REPO_URL)
    w("* Support boundary: vendor-maintained, provided as is. Changes are made in")
    w("  NeoDesk's repository; this folder is regenerated from it for each pack version.")
    return "\n".join(out) + "\n"


SAMPLE_EVENT = ('{"integration":"neodesk","neodesk":{"schema":1,"event":'
                '{"type":"session.started","category":"session","action":"session_started"}}}')


def localfile_block():
    text = read(os.path.join(WAZUH_DIR, "localfile.xml"))
    lines = [l for l in text.splitlines() if l.strip() and not l.strip().startswith("<!--")]
    return "\n".join(lines)


def export(out, pack_dir=None, dashboards=None):
    pack_dir = pack_dir or os.path.join(WAZUH_DIR, "pack")
    dashboards = dashboards or os.path.join(WAZUH_DIR, "dashboards", "neodesk-dashboards.ndjson")
    m = json.loads(read(os.path.join(pack_dir, "manifest.json")))
    base = m["base"]
    versions = versions_tested()
    files = [f for f in m["files"] if f.get("dir")]
    for f in files:
        if f["dir"] not in DIRS:
            raise Problem("the manifest puts %s into %s, which this script doesn't know" % (f["name"], f["dir"]))
    if not files:
        raise Problem("the manifest names no rule, decoder or list file")

    stage = tempfile.mkdtemp(prefix="neodesk-integrations-")
    try:
        rules = []
        for f in files:
            src = os.path.join(pack_dir, f["name"])
            dst = os.path.join(stage, DIRS[f["dir"]], f["name"])
            os.makedirs(os.path.dirname(dst), exist_ok=True)
            shutil.copyfile(src, dst)
            if f["dir"] == "etc/rules":
                rules += rules_of(src)
        rules.sort(key=lambda r: r["id"])
        ids = [r["id"] for r in rules]
        if len(ids) != len(set(ids)):
            raise Problem("a rule id is in the pack twice")
        os.makedirs(os.path.join(stage, "dashboards"))
        shutil.copyfile(dashboards, os.path.join(stage, "dashboards", "neodesk-dashboards.ndjson"))

        vectors = [json.loads(l) for l in read(os.path.join(pack_dir, "neodesk_vectors.jsonl")).splitlines() if l.strip()]
        sequences = [json.loads(l) for l in read(os.path.join(pack_dir, "neodesk_sequences.jsonl")).splitlines() if l.strip()]
        rows = row_cases(vectors, base)
        seqs = sequence_cases(sequences, base)
        write_ini(os.path.join(stage, "neodesk.ini"), ROW_HEADER, row_sections(rows))
        write_ini(os.path.join(stage, "neodesk_correlation.ini"), SEQUENCE_HEADER, seq_sections(seqs))
        with open(os.path.join(stage, "sample_logs.txt"), "w", newline="\n") as f:
            f.write("".join(c["log"] + "\n" for c in rows))

        covered = {c["rule"] for c in rows} | {s["rule"] for c in seqs for s in c["steps"] if s["rule"] is not None}
        untested = [r["id"] for r in rules if r["level"] > 0 and r["id"] not in covered]
        sample = [r for r in rules if r["id"] == base + sample_offset(vectors)]
        if not sample:
            raise Problem("no rule for the README's sample event")
        with open(os.path.join(stage, "README.md"), "w", newline="\n") as f:
            f.write(readme(m, rules, files, len(rows), len(seqs), untested, versions, sample[0]))

        if os.path.lexists(out):
            if os.path.islink(out) or not os.path.isdir(out):
                raise Problem("%s is there and is not a folder" % out)
            if os.listdir(out):
                first = ""
                try:
                    first = read(os.path.join(out, "README.md")).split("\n", 1)[0]
                except OSError:
                    pass
                if first != TITLE:
                    raise Problem("%s holds files that are not an earlier export (its README.md doesn't start with %r)"
                                  % (out, TITLE))
            shutil.rmtree(out)
        shutil.copytree(stage, out)
    finally:
        shutil.rmtree(stage, ignore_errors=True)
    return {"version": m["version"], "rows": len(rows), "sequences": len(seqs), "untested": untested}


def sample_offset(vectors):
    """The offset the README's sample event raises: the row of session.started."""
    for v in vectors:
        if v["case"] == "row" and v["name"] == "event session.started":
            return v["offset"]
    raise Problem("the vectors have no row for session.started")


def tree(root):
    out = set()
    for d, dirs, files in os.walk(root):
        for name in files:
            out.add(os.path.relpath(os.path.join(d, name), root))
    return out


def differences(want, got):
    a, b = tree(want), tree(got)
    out = ["missing: " + p for p in sorted(a - b)] + ["not from the export: " + p for p in sorted(b - a)]
    for p in sorted(a & b):
        if not filecmp.cmp(os.path.join(want, p), os.path.join(got, p), shallow=False):
            out.append("differs: " + p)
    return out


def check(folder, **kw):
    tmp = tempfile.mkdtemp(prefix="neodesk-integrations-check-")
    try:
        want = os.path.join(tmp, NAME)
        export(want, **kw)
        return differences(want, folder)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


# ------------------------------------------------------------- logtest

def read_ini(path):
    cp = configparser.RawConfigParser(delimiters=("=",), comment_prefixes=(";",), strict=True)
    cp.optionxform = str
    with open(path) as f:
        cp.read_file(f)
    return cp


def answer_problem(out, rule, level, decoder, first, last):
    got_rule = out.get("rule") or {}
    got_decoder = (out.get("decoder") or {}).get("name")
    rid = int(got_rule.get("id", 0)) if got_rule else None
    if rule is None:
        if rid is not None and first <= rid <= last:
            return "want no rule from %d to %d; got rule %s" % (first, last, rid)
        return None
    if rid != rule or int(got_rule.get("level", -1)) != level or (decoder and got_decoder != decoder):
        return "want rule %d level %d decoder %s; got rule %s level %s decoder %s" % (
            rule, level, decoder or "any", rid, got_rule.get("level"), got_decoder)
    return None


def run_logtest(folder, socket_path):
    sys.path.insert(0, WAZUH_DIR)
    import neodesk_pack as n  # noqa: E402  (Wazuh's Python on the manager)

    m_first, m_last = None, None
    for name in os.listdir(os.path.join(folder, "ruleset", "rules")):
        for r in rules_of(os.path.join(folder, "ruleset", "rules", name)):
            m_first = r["id"] if m_first is None else min(m_first, r["id"])
            m_last = r["id"] if m_last is None else max(m_last, r["id"])
    first, last = m_first - m_first % 1000, m_first - m_first % 1000 + 999

    failed, total = 0, 0
    # The row cases in one session, as install.sh sends them: a case that
    # passes after all the others passes alone, and a session costs a second
    rows = read_ini(os.path.join(folder, "neodesk.ini"))
    s = n.Session(socket_path)
    try:
        for sec in rows.sections():
            c = rows[sec]
            out = s.process(c["log 1 pass"], c.get("log_format", "json"), c.get("location", JSON_LOCATION))
            total += 1
            p = answer_problem(out, int(c["rule"]), int(c["alert"]), c.get("decoder"), first, last)
            if p:
                failed += 1
                print("FAIL %s: %s" % (sec, p))
    finally:
        s.close()
    seqs = read_ini(os.path.join(folder, "neodesk_correlation.ini"))
    for sec in seqs.sections():
        c = seqs[sec]
        s = n.Session(socket_path)
        total += 1
        try:
            i = 1
            while "log %d pass" % i in c:
                out = s.process(c["log %d pass" % i], "json", c.get("location %d" % i, JSON_LOCATION))
                rule = None if c["rule %d" % i] == "none" else int(c["rule %d" % i])
                p = answer_problem(out, rule, int(c["alert %d" % i]), c.get("decoder %d" % i), first, last)
                if p:
                    failed += 1
                    print("FAIL %s, log %d: %s" % (sec, i, p))
                    break
                i += 1
        finally:
            s.close()
    print("logtest: %d of %d cases passed (%d in neodesk.ini, %d in neodesk_correlation.ini)"
          % (total - failed, total, len(rows.sections()), len(seqs.sections())))
    return failed


# ------------------------------------------------------------- selftest

def selftest():
    bad = []
    tmp = tempfile.mkdtemp(prefix="neodesk-integrations-selftest-")
    try:
        a, b = os.path.join(tmp, "a"), os.path.join(tmp, "b")
        info = export(a)
        export(b)
        if differences(a, b):
            bad.append("two exports differ: %s" % differences(a, b))
        if check(a):
            bad.append("check finds differences in a fresh export: %s" % check(a))

        # Every file the manifest puts on the manager is in the folder, as it
        # is in the pack, under ruleset/ and the manager's folder name
        m = json.loads(read(os.path.join(WAZUH_DIR, "pack", "manifest.json")))
        for f in m["files"]:
            if not f.get("dir"):
                continue
            got = os.path.join(a, "ruleset", f["dir"].split("/")[-1], f["name"])
            if not os.path.isfile(got) or read(got, "rb") != read(os.path.join(WAZUH_DIR, "pack", f["name"]), "rb"):
                bad.append("%s is not in the folder as in the pack" % f["name"])

        # The ini files read back as written, and every row vector is a case
        rows = read_ini(os.path.join(a, "neodesk.ini"))
        vectors = [json.loads(l) for l in read(os.path.join(WAZUH_DIR, "pack", "neodesk_vectors.jsonl")).splitlines() if l.strip()]
        want = [v for v in vectors if v["case"] == "row" and v["offset"] >= 0]
        if len(rows.sections()) != len(want):
            bad.append("neodesk.ini has %d cases for %d rows" % (len(rows.sections()), len(want)))
        for sec, v in zip(rows.sections(), want):
            fmt, line, _ = case_input(v)
            if rows[sec]["log 1 pass"] != line or int(rows[sec]["rule"]) != m["base"] + v["offset"]:
                bad.append("%s doesn't read back as its vector" % sec)
                break
        if read(os.path.join(a, "sample_logs.txt")).splitlines() != [rows[s]["log 1 pass"] for s in rows.sections()]:
            bad.append("sample_logs.txt isn't the events of neodesk.ini")
        seqs = read_ini(os.path.join(a, "neodesk_correlation.ini"))
        if len(seqs.sections()) != info["sequences"] or not seqs.sections():
            bad.append("neodesk_correlation.ini has %d tests, the export counted %d" % (len(seqs.sections()), info["sequences"]))

        # The README names the pack version, every rule and the install commands
        text = read(os.path.join(a, "README.md"))
        if "content pack version %d." % m["version"] not in text:
            bad.append("the README doesn't name the pack version")
        for r in rules_of(os.path.join(a, "ruleset", "rules", "0011-neodesk_rules.xml")):
            if "\n| %d | %d |" % (r["id"], r["level"]) not in text:
                bad.append("the README's table lacks rule %d" % r["id"])
                break
        if INSTALL_COMMANDS not in text:
            bad.append("the README's install commands aren't INSTALL_COMMANDS")

        # A missing stock parent of a rule of the folder is expected, other
        # warnings aren't
        rules = folder_rules(a)
        on_stock = [r for r in rules if r["if_sid"] and not set(r["if_sid"]) & {x["id"] for x in rules}]
        if not on_stock:
            bad.append("no rule of the folder hangs on a rule of Wazuh's own")
        else:
            r = on_stock[0]
            lines = ["wazuh-analysisd: WARNING: (7617): Signature ID '%d' was not found and will be ignored in "
                     "the 'if_sid' option of rule '%d'." % (r["if_sid"][0], r["id"]),
                     "wazuh-analysisd: WARNING: (7619): Empty 'if_sid' value. Rule '%d' will be ignored." % r["id"],
                     "wazuh-analysisd: WARNING: (7612): Rule ID '%d' is duplicated. Only the first occurrence will "
                     "be considered." % r["id"],
                     "wazuh-analysisd: WARNING: (7619): Empty 'if_sid' value. Rule '%d' will be ignored." % rules[1]["id"]]
            exp, unexp = sort_warnings(lines, rules)
            if exp != lines[:2] or unexp != lines[2:]:
                bad.append("sort_warnings sorted %s as expected and %s as not" % (exp, unexp))

        # check sees a changed, a missing and an extra file
        with open(os.path.join(b, "ruleset", "rules", "0011-neodesk_rules.xml"), "a") as f:
            f.write("<!-- edited -->\n")
        os.remove(os.path.join(b, "sample_logs.txt"))
        with open(os.path.join(b, "extra.txt"), "w") as f:
            f.write("x\n")
        got = check(b)
        for line in ("differs: ruleset/rules/0011-neodesk_rules.xml", "missing: sample_logs.txt",
                     "not from the export: extra.txt"):
            if line not in got:
                bad.append("check doesn't report %r (it said %s)" % (line, got))

        # export refuses to replace a folder that isn't an export
        c = os.path.join(tmp, "c")
        os.makedirs(c)
        with open(os.path.join(c, "README.md"), "w") as f:
            f.write("# Something else\n")
        try:
            export(c)
            bad.append("export replaced a folder that isn't an export")
        except Problem:
            pass
        if not os.path.isfile(os.path.join(c, "README.md")):
            bad.append("export removed a file of a folder that isn't an export")
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    for b_ in bad:
        print("FAIL " + b_)
    print("selftest: %s" % ("failed" if bad else "passed"))
    return 1 if bad else 0


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    sub = p.add_subparsers(dest="cmd", required=True)
    e = sub.add_parser("export", help="write the folder")
    e.add_argument("--out", required=True, help="the folder to write, e.g. <clone>/integrations/%s" % NAME)
    c = sub.add_parser("check", help="compare a folder with what export writes now")
    c.add_argument("folder")
    lt = sub.add_parser("logtest", help="run the folder's test files through logtest (on a manager)")
    lt.add_argument("folder")
    lt.add_argument("--socket", default="/var/ossec/queue/sockets/logtest")
    wa = sub.add_parser("warnings", help="sort new warnings of wazuh-analysisd -t, one per line on stdin")
    wa.add_argument("folder")
    sub.add_parser("selftest", help="the script's own tests")
    args = p.parse_args()
    try:
        if args.cmd == "export":
            info = export(args.out)
            print("wrote %s: pack version %d, %d cases in neodesk.ini, %d in neodesk_correlation.ini"
                  % (args.out, info["version"], info["rows"], info["sequences"]))
            return 0
        if args.cmd == "check":
            diff = check(args.folder)
            for d in diff:
                print(d)
            if diff:
                print("%s is not what export.py writes now: run export.py export --out %s" % (args.folder, args.folder))
                return 1
            print("%s is what export.py writes" % args.folder)
            return 0
        if args.cmd == "warnings":
            lines = [l.rstrip("\n") for l in sys.stdin if l.strip()]
            expected, unexpected = sort_warnings(lines, folder_rules(args.folder))
            for l in expected:
                print("expected: " + l)
            for l in unexpected:
                print("unexpected: " + l)
            return 1 if unexpected else 0
        if args.cmd == "logtest":
            return 1 if run_logtest(args.folder, args.socket) else 0
        return selftest()
    except Problem as e:
        print("export.py: %s" % e, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
