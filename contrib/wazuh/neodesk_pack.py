"""Install, check and remove the NeoDesk content pack on a Wazuh 4.x manager.

Runs on the manager with Wazuh's own Python (standard library only);
install.sh starts it. As root:

    python3 neodesk_pack.py install   [--pack DIR] [--yes] [--no-reload] [--restart] [--wazuh-dir DIR]
    python3 neodesk_pack.py uninstall [--yes] [--no-reload] [--restart] [--wazuh-dir DIR]
    python3 neodesk_pack.py logtest   [--vectors FILE] [--sequences FILE] [--set-lists] [--threads N]
                                      [--base N] [--wazuh-dir DIR] [--quiet]
    python3 neodesk_pack.py reload    [--wazuh-dir DIR]
    python3 neodesk_pack.py selftest

What it guards against. Members of the wazuh group can already change
every rule, decoder and list of the manager, so this program doesn't
defend the contents of etc/rules, etc/decoders and etc/lists against them.
What it guarantees, running as root:

- It writes and deletes files only in etc/rules, etc/decoders, etc/lists
  and its own state folder var/neodesk-pack, and only under the pack's
  names there. It never follows a link inside the Wazuh folder.
- In etc/ossec.conf it changes only the lines between its two marks
  inside the one ruleset section. It never changes another line of that
  file, never adds a second ruleset section, and replaces the file in one
  step with its owner and mode kept.
- It replaces or removes a rule or decoder file, a list or the marked
  lines only when it can prove it put them there: the record of the last
  install (var/neodesk-pack/installed.json) names them with their hash.
- It never deletes a .cdb file: Wazuh compiles those from the lists, the
  record doesn't name them, and uninstall lists the ones it leaves.
- A rollback takes back only what this run wrote, and only while it still
  holds what this run wrote: a list or ossec.conf someone changed
  meanwhile stays as it is, and the run says so.

It reads, besides those, only the pack folder and what wazuh-analysisd
and logtest answer. Nothing in the environment can switch a check off:
check.sh's faults and shortcuts live in check_install.py, which wraps this
program in the test manager only.

Any rule or decoder file under one of the pack's names that the record
doesn't confirm (someone else's, or the pack's but edited since, or there
is no valid record) is refused by install and uninstall, and nothing is
changed. The state folder and its parents up to the Wazuh folder must be
root's and not writable by group or others. One base per installation: a
pack with another base than the installed one is refused until the
installed one is removed. A pack names the installer generation it needs
(manifest key installer); a pack for a newer one is refused with the
install.sh to use.

Lists are the site's data: NeoDesk, or people, fill them. install writes a
list from the pack only where none is, or where the one there is still
the pack's own as the record names it; any other list under the pack's
names is kept as it is. uninstall removes the lists the record says it
wrote and nobody changed since, and keeps the others with a note.

Wazuh 4.x reads only lists ossec.conf declares, and a second ruleset
section replaces the first one's lists (measured on 4.14.11), so install
adds the pack's <list> lines inside the one ruleset section, between two
marks, and uninstall takes them out. The record keeps the hash of those
lines; lines edited or removed by hand, marks without a record, a second
ruleset section or one of the pack's lists declared outside the marks
(also as its .cdb or by its full path, which Wazuh reads as the same list)
are refused. Before ossec.conf changes, its previous bytes are saved in
var/neodesk-pack/ossec.conf.backup, inside the same rollback.

install checks the pack folder's manifest and files (exact shape, sizes
and hashes), copies them into the state folder and installs those copies.
It runs wazuh-analysisd -t before and after writing (a new warning 7617,
a rule whose parent is missing, except a pack rule whose parent is a rule
of Wazuh's own the manager lacks, which Wazuh leaves out, 7612, an id twice, 7616, a list that
can't be loaded, 1103, a declared file that can't be opened, or 1104, a
value Wazuh cuts, fails the install), sends every vector and the sequences that need no list entries
through logtest, saves the record, then reloads analysisd (4.13 and
later, which also reads ossec.conf's lists again) or restarts the manager
(asked first unless --yes). Everything this run wrote is undone when a
later step fails, as far as nobody changed it meanwhile, and the manager
loads the previous files again. A successful uninstall leaves no state
folder behind.

logtest sends every vector through analysisd's logtest socket, the one
wazuh-logtest and the API's PUT /logtest use, with one session. A new
session reads the files on disk, so it checks a pack before analysisd
loads it. Each vector goes in as the JSON line (as a Wazuh agent reads it
from a file, or POST /events delivers it; Wazuh's JSON decoder) and in an
RFC 3164 frame of the program neodesk, as remoted hands it on after
taking off the <PRI> (the pack's decoder). It checks decoder, rule id
(base plus offset), level, groups, compliance tags and MITRE ids. A
site's own rule in etc/rules that hangs on the expected rule (if_sid,
directly or through other site rules there) counts as the expected rule
and is listed as an override, and so does a site rule that overwrites the
expected one (overwrite="yes").

Sequences test the correlation rules: each goes through a logtest session
of its own, so what one counts can't reach another, and every step must
raise its rule. A step whose rule depends on the manager's clock names
the rule for each clock condition, worked out from this machine's local
time, which is the manager's. A sequence that needs list entries is
skipped by install (it can't change a site's lists for a test) and run
by check.sh with --set-lists, which writes the lists for each sequence
and puts them back. --threads runs sessions side by side, as far as
analysisd's rule_test threads allow.

reload asks analysisd to load rules and decoders again
(queue/sockets/analysis, command reload-ruleset), as the API's
PUT /manager/analysisd/reload does.

Exit status 0 on success, 1 when a check failed or something was refused,
2 when the arguments were wrong.
"""

import argparse
import errno
import fcntl
import hashlib
import json
import os
import re
import signal
import socket
import stat
import struct
import subprocess
import sys
import time

MANIFEST_NAME = "neodesk-wazuh-content-pack"
MANIFEST = "manifest.json"
VECTORS = "neodesk_vectors.jsonl"
SEQUENCES = "neodesk_sequences.jsonl"
CORRELATION = "0012-neodesk_correlation.xml"
ENDPOINT = "1000-neodesk_endpoint.xml"
DEVICE_DECODERS = "0005-neodesk_device_decoders.xml"
# The pack's rule and decoder files and the folders under the Wazuh folder
# they go to
TARGETS = {
    DEVICE_DECODERS: ("etc", "decoders"),
    "0011-neodesk_decoders.xml": ("etc", "decoders"),
    "0011-neodesk_rules.xml": ("etc", "rules"),
    CORRELATION: ("etc", "rules"),
    ENDPOINT: ("etc", "rules"),
}
# The pack's lists, in etc/lists
LISTS = ("neodesk-servers", "neodesk-critical-devices", "neodesk-operators", "neodesk-device-agents", "neodesk-work-hours")
KINDS = {"0011-neodesk_decoders.xml": ("decoders", "etc/decoders"), DEVICE_DECODERS: ("decoders", "etc/decoders"),
         "0011-neodesk_rules.xml": ("rules", "etc/rules"), CORRELATION: ("correlation", "etc/rules"),
         ENDPOINT: ("correlation", "etc/rules"),
         VECTORS: ("vectors", None), SEQUENCES: ("sequences", None)}
KINDS.update({name: ("list", "etc/lists") for name in LISTS})
RECORD = "installed.json"
BACKUP = "ossec.conf.backup"
RECORD_SCHEMA = 3
# The generation of installer this is: a pack names the one it needs
INSTALLER = 3
# The files of a record of schema 1 (pack versions 3 and 4)
SCHEMA1_FILES = ("0011-neodesk_decoders.xml", "0011-neodesk_rules.xml")
# The files a record of schema 2 names (pack versions up to 22): without
# the device decoders and the endpoint rules
SCHEMA2_FILES = SCHEMA1_FILES + (CORRELATION,)
CONF_BEGIN = "<!-- neodesk-content-pack lists: begin. install.sh adds and removes the lines up to the end mark; don't edit them -->"
CONF_END = "<!-- neodesk-content-pack lists: end -->"
CONF_INDENT = "    "
SIZE = 1000
CUSTOM_FIRST, CUSTOM_LAST = 100000, 120000
SYSLOG_HEADER = "Dec  5 10:15:00 desk-01 "
COMPLIANCE = ("pci_dss", "gdpr", "hipaa", "nist_800_53", "tsc")
MAX_FILE = 64 << 20
MAX_MANIFEST = 1 << 20
RESTART_TIMEOUT = 600
HEX64 = re.compile(r"^[0-9a-f]{64}$")
VERSION = re.compile(r"^\d+\.\d+\.\d+$")


class Refused(Exception):
    """A check failed or something was refused; the message says what."""


def say(msg):
    print("install.sh: " + msg, flush=True)


def warn(msg):
    print("install.sh: " + msg, file=sys.stderr, flush=True)


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def version_tuple(v):
    return tuple(int(x) for x in re.findall(r"\d+", v)[:3])


# ---------------------------------------------------------------- files

def open_dir_at(parent_fd, name):
    """Open a folder below another without following a link."""
    return os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent_fd)


def read_at(dir_fd, name, limit=MAX_FILE):
    """(bytes, stat) of a regular file, None when it's missing. Refuses a
    link, anything not a regular file and more than limit bytes, counted
    while reading."""
    try:
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=dir_fd)
    except OSError as e:
        if e.errno == errno.ENOENT:
            return None
        if e.errno == errno.ELOOP:
            raise Refused("%s is a symbolic link; not touching it" % name)
        raise Refused("can't open %s: %s" % (name, e.strerror))
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise Refused("%s is not a regular file; not touching it" % name)
        chunks, total = [], 0
        while True:
            b = os.read(fd, 1 << 20)
            if not b:
                break
            total += len(b)
            if total > limit:
                raise Refused("%s is larger than %d bytes" % (name, limit))
            chunks.append(b)
        return b"".join(chunks), st
    finally:
        os.close(fd)


def write_at(dir_fd, name, data, mode, uid, gid):
    """Write through a temporary name in the same folder, with owner and
    mode set before it replaces the file."""
    tmp = ".%s.neodesk-%d-%s" % (name, os.getpid(), os.urandom(4).hex())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=dir_fd)
    try:
        try:
            view = memoryview(data)
            while view:
                view = view[os.write(fd, view):]
            os.fchown(fd, uid, gid)
            os.fchmod(fd, mode)
            os.fsync(fd)
        finally:
            os.close(fd)
        os.replace(tmp, name, src_dir_fd=dir_fd, dst_dir_fd=dir_fd)
    except BaseException:
        try:
            os.unlink(tmp, dir_fd=dir_fd)
        except OSError:
            pass
        raise
    os.fsync(dir_fd)


def remove_at(dir_fd, name):
    try:
        os.unlink(name, dir_fd=dir_fd)
    except FileNotFoundError:
        pass
    os.fsync(dir_fd)


# ---------------------------------------------------------------- strict JSON

def strict_json(data, what):
    """Parse JSON that has no key twice and no NaN or Infinity."""
    def pairs(items):
        out = {}
        for k, v in items:
            if k in out:
                raise ValueError("the key %r is there twice" % k)
            out[k] = v
        return out

    def constant(c):
        raise ValueError("%s is not a JSON number" % c)
    try:
        return json.loads(data.decode("utf-8"), object_pairs_hook=pairs, parse_constant=constant)
    except (ValueError, UnicodeDecodeError) as e:
        raise Refused("%s is not valid: %s" % (what, e))


def is_int(v):
    return type(v) is int


def shape(obj, keys, what, optional=()):
    """Refuse an object that is no object or has other keys than these."""
    if not isinstance(obj, dict):
        raise Refused("%s is not a JSON object" % what)
    missing = [k for k in keys if k not in obj]
    extra = [k for k in obj if k not in keys and k not in optional]
    if missing or extra:
        raise Refused("%s: %s" % (what, "; ".join(
            (["missing " + ", ".join(missing)] if missing else []) + (["unknown " + ", ".join(extra)] if extra else []))))


def check_manifest(m):
    """Refuse a manifest that isn't exactly the shape the export writes."""
    what = "the manifest"
    if isinstance(m, dict) and m.get("name") == MANIFEST_NAME:
        need = m.get("installer")
        if need is None:
            raise Refused("this pack (version %r) is for the install.sh that came with it, an older one; use that, or export "
                          "the pack from a newer NeoDesk server" % m.get("version"))
        if is_int(need) and need > INSTALLER:
            raise Refused("this pack (version %r) needs a newer install.sh (installer generation %d, this one is %d); use "
                          "the install.sh that came with the pack" % (m.get("version"), need, INSTALLER))
    shape(m, ("name", "version", "sha256", "event_schema", "wazuh", "base", "rule_ids", "rules", "vectors", "files",
              "correlation_rules", "sequences", "lists", "installer"), what)
    if not is_int(m["installer"]) or m["installer"] < 2:
        raise Refused("%s: installer %r is not a generation this install.sh knows" % (what, m["installer"]))
    if m["name"] != MANIFEST_NAME:
        raise Refused("%s names %r, not NeoDesk's content pack" % (what, m["name"]))
    if not is_int(m["version"]) or m["version"] < 1:
        raise Refused("%s: version %r is not a positive number" % (what, m["version"]))
    if not isinstance(m["sha256"], str) or not HEX64.match(m["sha256"]):
        raise Refused("%s: sha256 %r is not a SHA-256 in hex" % (what, m["sha256"]))
    for key in ("event_schema", "rules", "vectors"):
        if not is_int(m[key]) or m[key] < 1:
            raise Refused("%s: %s %r is not a positive number" % (what, key, m[key]))
    for key in ("correlation_rules", "sequences"):
        if not is_int(m[key]) or m[key] < 0:
            raise Refused("%s: %s %r is not a number" % (what, key, m[key]))
    shape(m["wazuh"], ("min", "below"), what + ": wazuh")
    for key in ("min", "below"):
        if not isinstance(m["wazuh"][key], str) or not VERSION.match(m["wazuh"][key]):
            raise Refused("%s: wazuh.%s %r is not a version" % (what, key, m["wazuh"][key]))
    base = m["base"]
    if not is_int(base) or not CUSTOM_FIRST <= base <= CUSTOM_LAST - SIZE + 1:
        raise Refused("%s: base %r is not a number from %d to %d" % (what, base, CUSTOM_FIRST, CUSTOM_LAST - SIZE + 1))
    shape(m["rule_ids"], ("first", "last"), what + ": rule_ids")
    if m["rule_ids"]["first"] != base or m["rule_ids"]["last"] != base + SIZE - 1:
        raise Refused("%s: rule_ids don't match the base" % what)
    files = m["files"]
    if not isinstance(files, list) or len(files) != len(KINDS):
        raise Refused("%s must list exactly %s" % (what, ", ".join(sorted(KINDS))))
    seen = set()
    for f in files:
        shape(f, ("name", "kind", "sha256", "size"), what + ": a file", optional=("dir", "needs_lists"))
        if "needs_lists" in f and (f.get("kind") not in ("rules", "correlation") or not isinstance(f["needs_lists"], list)
                                   or any(n not in LISTS for n in f["needs_lists"])):
            raise Refused("%s: %s names needs_lists %r" % (what, f.get("name"), f["needs_lists"]))
        name = f["name"]
        if name not in KINDS or name in seen:
            raise Refused("%s must list exactly %s, once each" % (what, ", ".join(sorted(KINDS))))
        seen.add(name)
        kind, folder = KINDS[name]
        if f["kind"] != kind or f.get("dir") != folder or (folder is None and "dir" in f):
            raise Refused("%s: %s has kind %r and folder %r" % (what, name, f["kind"], f.get("dir")))
        if not isinstance(f["sha256"], str) or not HEX64.match(f["sha256"]):
            raise Refused("%s: the hash of %s is not a SHA-256 in hex" % (what, name))
        if not is_int(f["size"]) or not 0 < f["size"] <= MAX_FILE:
            raise Refused("%s: the size of %s is not a number from 1 to %d" % (what, name, MAX_FILE))
    lists = m["lists"]
    if not isinstance(lists, list) or [l.get("name") if isinstance(l, dict) else None for l in lists] != list(LISTS):
        raise Refused("%s must describe exactly the lists %s, in that order" % (what, ", ".join(LISTS)))
    for l in lists:
        shape(l, ("name", "path", "key", "key_pattern", "value", "value_pattern", "maintained", "description", "used_by",
                  "placeholder"), what + ": the list " + l["name"])
        if l["path"] != "etc/lists/" + l["name"] or not isinstance(l["maintained"], bool):
            raise Refused("%s: the list %s has path %r" % (what, l["name"], l["path"]))
        for key in ("key", "key_pattern", "value", "value_pattern", "description", "placeholder"):
            if not isinstance(l[key], str):
                raise Refused("%s: the list %s: %s is not a text" % (what, l["name"], key))
        if not isinstance(l["used_by"], list) or not all(is_int(i) and base <= i < base + SIZE for i in l["used_by"]):
            raise Refused("%s: the list %s: used_by names rules outside the pack" % (what, l["name"]))


def check_record(r):
    """Refuse a record of an install that isn't exactly what this program,
    the one of pack versions 5 to 22 (schema 2) or the one of pack
    versions 3 and 4 (schema 1) writes, and return it in schema 3: a
    schema 1 record names two files, no lists and no lines in ossec.conf;
    a schema 2 record names three files. A file a record doesn't name
    was not installed."""
    what = "the record of the last install (var/neodesk-pack/%s)" % RECORD
    if not isinstance(r, dict) or "schema" not in r:
        raise Refused("%s has no schema" % what)
    if not is_int(r["schema"]):
        raise Refused("%s: schema %r is not a number" % (what, r["schema"]))
    if r["schema"] > RECORD_SCHEMA:
        raise Refused("%s comes from a newer install.sh (schema %d); use that one" % (what, r["schema"]))
    if r["schema"] == 1:
        shape(r, ("schema", "version", "base", "sha256", "files", "installed"), what)
        names = SCHEMA1_FILES
    elif r["schema"] in (2, RECORD_SCHEMA):
        shape(r, ("schema", "version", "base", "sha256", "files", "lists", "ossec_conf", "installed"), what)
        names = SCHEMA2_FILES if r["schema"] == 2 else tuple(TARGETS)
    else:
        raise Refused("%s has schema %d, which this install.sh doesn't know" % (what, r["schema"]))
    if not is_int(r["version"]) or r["version"] < 1:
        raise Refused("%s: version %r" % (what, r["version"]))
    if not is_int(r["base"]) or not CUSTOM_FIRST <= r["base"] <= CUSTOM_LAST - SIZE + 1:
        raise Refused("%s: base %r" % (what, r["base"]))
    if not isinstance(r["sha256"], str) or not HEX64.match(r["sha256"]) or not isinstance(r["installed"], str):
        raise Refused("%s: sha256 or installed is malformed" % what)
    shape(r["files"], tuple(sorted(names)), what + ": files")
    for name, h in r["files"].items():
        if not isinstance(h, str) or not HEX64.match(h):
            raise Refused("%s: the hash of %s is malformed" % (what, name))
    if r["schema"] == 1:
        out = dict(r)
        out["files"] = dict(r["files"])
        out["lists"] = {name: {"created": False, "sha256": None} for name in LISTS}
        out["ossec_conf"] = None
        return out
    shape(r["lists"], tuple(sorted(LISTS)), what + ": lists")
    for name, entry in r["lists"].items():
        shape(entry, ("created", "sha256"), what + ": the list " + name)
        if not isinstance(entry["created"], bool) or (entry["created"] != (entry["sha256"] is not None)) or \
                (entry["sha256"] is not None and not (isinstance(entry["sha256"], str) and HEX64.match(entry["sha256"]))):
            raise Refused("%s: the list %s is malformed" % (what, name))
    if r["ossec_conf"] is not None:
        shape(r["ossec_conf"], ("block_sha256",), what + ": ossec_conf")
        if not isinstance(r["ossec_conf"]["block_sha256"], str) or not HEX64.match(r["ossec_conf"]["block_sha256"]):
            raise Refused("%s: ossec_conf is malformed" % what)
    if r["schema"] == 2:
        out = dict(r)
        out["files"] = dict(r["files"])
        out["schema"] = RECORD_SCHEMA
        return out
    return r


# ---------------------------------------------------------------- ossec.conf

def comment_spans(text):
    """(start, end) of every XML comment of a text; an unclosed one runs
    to the end."""
    spans, i = [], 0
    while True:
        a = text.find("<!--", i)
        if a < 0:
            return spans
        b = text.find("-->", a + 4)
        b = len(text) if b < 0 else b + 3
        spans.append((a, b))
        i = b


def in_comment(spans, i):
    return any(a <= i < b for a, b in spans)


def tags_outside(text, tag, spans):
    """Positions of a literal tag outside comments."""
    out, i = [], 0
    while True:
        i = text.find(tag, i)
        if i < 0:
            return out
        if not in_comment(spans, i):
            out.append(i)
        i += len(tag)


def conf_block(lists=LISTS):
    """The lines install.sh puts into the ruleset section."""
    return "".join([CONF_INDENT + CONF_BEGIN + "\n"] + [CONF_INDENT + "<list>etc/lists/%s</list>\n" % n for n in lists] +
                   [CONF_INDENT + CONF_END + "\n"])


def list_path(path, root):
    """A <list> path as Wazuh resolves it: relative to its folder (root,
    which /var/ossec may link to), the compiled .cdb naming the same list."""
    p = path.strip()
    for folder in (root.rstrip("/") + "/", "/var/ossec/"):
        if p.startswith(folder):
            p = p[len(folder):]
            break
    p = os.path.normpath(p)
    if p.endswith(".cdb"):
        p = p[:-4]
    return p


def conf_find(text, root="/var/ossec"):
    """Where the pack's lines are in ossec.conf: (ruleset_close, block)
    with the position of the line of </ruleset> and (start, end) of the
    marked lines or None. root is Wazuh's folder. Refuses what it can't
    change safely."""
    spans = comment_spans(text)
    opens, closes = tags_outside(text, "<ruleset>", spans), tags_outside(text, "</ruleset>", spans)
    if len(opens) != 1 or len(closes) != 1 or closes[0] < opens[0]:
        raise Refused("etc/ossec.conf has %d ruleset sections; install.sh adds its lists only to a single one "
                      "(Wazuh takes the lists of the last section and drops the others)" % max(len(opens), len(closes)))
    line_start = text.rfind("\n", 0, closes[0]) + 1
    if text[line_start:closes[0]].strip():
        raise Refused("etc/ossec.conf: </ruleset> doesn't start its own line; install.sh adds its lines before it")
    begins, ends = text.count(CONF_BEGIN), text.count(CONF_END)
    if begins == 0 and ends == 0:
        block = None
    elif begins == 1 and ends == 1:
        b = text.rfind("\n", 0, text.index(CONF_BEGIN)) + 1
        e = text.find("\n", text.index(CONF_END))
        e = len(text) if e < 0 else e + 1
        if not opens[0] < b < e <= line_start:
            raise Refused("etc/ossec.conf: the NeoDesk lines are not inside the ruleset section; put them back as "
                          "install.sh wrote them, or remove them and the record, then run this again")
        block = (b, e)
    else:
        raise Refused("etc/ossec.conf has the NeoDesk marks %d and %d times; it was edited by hand. Put the lines back "
                      "as install.sh wrote them, then run this again" % (begins, ends))
    ours = {"etc/lists/" + n for n in LISTS}
    for m in re.finditer(r"<list>([^<]*)</list>", text):
        if in_comment(spans, m.start()) or (block is not None and block[0] <= m.start() < block[1]):
            continue
        if list_path(m.group(1), root) in ours:
            raise Refused("etc/ossec.conf declares %s outside the NeoDesk lines, which Wazuh reads as one of the pack's "
                          "lists; take that line out (install.sh declares the pack's lists itself), then run this again"
                          % m.group(1).strip())
    return line_start, block


def conf_change(text, record_block_sha, want, root="/var/ossec"):
    """ossec.conf with the pack's lines (want) or without them, after
    checking that what is there is what the record names. Returns the
    new text, or the same text when nothing changes."""
    line_start, block = conf_find(text, root)
    if block is None and record_block_sha is not None:
        raise Refused("etc/ossec.conf lacks the NeoDesk lines the last install added; they were removed by hand. "
                      "Put them back (%s) or remove the record, then run this again" % CONF_BEGIN)
    if block is not None:
        found = text[block[0]:block[1]]
        if record_block_sha is None:
            raise Refused("etc/ossec.conf has NeoDesk lines that no record of an install confirms; take them out, "
                          "then run this again")
        if sha256(found.encode()) != record_block_sha:
            raise Refused("the NeoDesk lines in etc/ossec.conf were edited by hand; put them back as install.sh wrote "
                          "them (the backup is in var/neodesk-pack/%s), then run this again" % BACKUP)
        text = text[:block[0]] + text[block[1]:]
        line_start -= block[1] - block[0]
    if want:
        text = text[:line_start] + conf_block() + text[line_start:]
    return text


class Conflict(Exception):
    """A file changed by someone else since this run wrote it."""


def block_of(text, root):
    """The marked lines of ossec.conf text, or None."""
    _, block = conf_find(text, root)
    return text[block[0]:block[1]] if block else None


class ConfTarget:
    """etc/ossec.conf. The run changes only the marked lines, and a
    rollback takes back only those: it reads the file again and puts the
    lines that were there back, as long as the lines this run wrote are
    still there; whatever else changed in the file meanwhile stays."""

    def __init__(self, wazuh):
        self.name = "ossec.conf"
        self.root = wazuh.root
        self.path = os.path.join(wazuh.root, "etc", "ossec.conf")
        self.dir_fd = wazuh.folder("etc")
        got = read_at(self.dir_fd, self.name)
        if got is None:
            raise Refused("there is no %s" % self.path)
        self.old, self.old_st = got
        self.text = self.decode(self.old)
        self.old_block = block_of(self.text, wazuh.root)
        self.new_block = None
        self.wrote = False

    def decode(self, data):
        try:
            return data.decode("utf-8")
        except UnicodeDecodeError:
            raise Refused("%s is not UTF-8; install.sh doesn't change it" % self.path)

    def write(self, data):
        st = self.old_st
        write_at(self.dir_fd, self.name, data, stat.S_IMODE(st.st_mode), st.st_uid, st.st_gid)
        self.new_block = block_of(data.decode("utf-8"), self.root)
        self.wrote = True

    def put_back(self):
        if not self.wrote:
            return
        got = read_at(self.dir_fd, self.name)
        if got is None:
            raise Conflict("%s is gone; not making a new one" % self.path)
        text = self.decode(got[0])
        try:
            line_start, block = conf_find(text, self.root)
        except Refused as e:
            raise Conflict("%s changed since this run wrote it (%s); the NeoDesk lines stay as they are" % (self.path, e))
        if (text[block[0]:block[1]] if block else None) != self.new_block:
            raise Conflict("the NeoDesk lines in %s changed since this run wrote them; they stay as they are" % self.path)
        if block:
            text = text[:block[0]] + text[block[1]:]
            line_start -= block[1] - block[0]
        if self.old_block:
            text = text[:line_start] + self.old_block + text[line_start:]
        st = got[1]
        write_at(self.dir_fd, self.name, text.encode("utf-8"), stat.S_IMODE(st.st_mode), st.st_uid, st.st_gid)
        self.wrote = False


# ---------------------------------------------------------------- sockets

class SocketError(Exception):
    pass


def ask(path, request, data_only=True):
    """One request on a socket of analysisd: a 4-byte little-endian length,
    then the JSON, both ways."""
    data = json.dumps(request).encode()
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
        s.settimeout(60)
        s.connect(path)
        s.sendall(struct.pack("<I", len(data)) + data)
        head = recv_exactly(s, 4)
        body = recv_exactly(s, struct.unpack("<I", head)[0])
    answer = json.loads(body.decode())
    if not isinstance(answer, dict):
        raise SocketError("an answer that is not a JSON object")
    if not data_only:
        return answer
    if answer.get("error", 0) != 0:
        raise SocketError("error %s: %s" % (answer.get("error"), answer.get("message")))
    return answer["data"]


def recv_exactly(s, n):
    out = b""
    while len(out) < n:
        chunk = s.recv(min(65536, n - len(out)))
        if not chunk:
            raise SocketError("the socket closed the connection")
        out += chunk
    return out


class Session:
    def __init__(self, path):
        self.path = path
        self.token = None

    def process(self, event, log_format, location):
        params = {"event": event, "log_format": log_format, "location": location}
        if self.token:
            params["token"] = self.token
        data = ask(self.path, {"version": 1, "origin": {"name": "neodesk", "module": "pack"},
                               "command": "log_processing", "parameters": params})
        self.token = data.get("token", self.token)
        return data.get("output", {})

    def close(self):
        if self.token:
            try:
                ask(self.path, {"version": 1, "origin": {"name": "neodesk", "module": "pack"},
                                "command": "remove_session", "parameters": {"token": self.token}})
            except (SocketError, OSError, ValueError):
                pass


# ---------------------------------------------------------------- systemd

def unit_executables(execstart, environment):
    """The programs a unit's ExecStart runs, from `systemctl show -p
    ExecStart --value` and `-p Environment --value`: the path of each
    command, or for /usr/bin/env the program env starts, with ${VAR} and
    $VAR of the unit's environment filled in."""
    env = {}
    for word in environment.split():
        k, sep, v = word.partition("=")
        if sep:
            env[k] = v

    def expand(word):
        return re.sub(r"\$\{(\w+)\}|\$(\w+)", lambda m: env.get(m.group(1) or m.group(2), ""), word)

    out = []
    # One command per line, "{ path=... ; argv[]=... ; ... }"; ${VAR} in
    # argv has braces of its own
    blocks = [l.strip()[1:-1] for l in execstart.splitlines() if l.strip().startswith("{") and l.strip().endswith("}")]
    for block in blocks:
        path = re.search(r"(?:^|;)\s*path=([^;]*?)\s*(?:;|$)", block)
        argv = re.search(r"(?:^|;)\s*argv\[\]=([^;]*?)\s*(?:;|$)", block)
        if not path:
            continue
        exe = expand(path.group(1).strip())
        if os.path.basename(exe) == "env" and argv:
            words = [expand(w) for w in argv.group(1).split()[1:]]
            words = [w for w in words if not w.startswith("-") and "=" not in w]
            exe = words[0] if words else exe
        out.append(os.path.normpath(exe))
    return out


# ---------------------------------------------------------------- Wazuh

WARNING = re.compile(r"\((7617|7612|7616|1103|1104)\): (.*)$")
MISSING_PARENT = re.compile(r"^\(7617\): \D*'(\d+)'\D*'(\d+)'")


SERVERS_LIST = "neodesk-servers"


def never_matching(text):
    """The keys of a neodesk-servers list that can never match a session's
    host, with how to write them: the device decoder hands the rules the
    host as the app writes it, in lower case and an IPv6 address in its
    short form, and a CDB lookup compares exactly."""
    import ipaddress
    out = []
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        if line.startswith('"'):
            key = line[1:].split('"', 1)[0]
        else:
            key = line.split(":", 1)[0]
        if key == "neodesk":
            continue
        try:
            short = ipaddress.IPv6Address(key).compressed
        except ValueError:
            short = None
        if short is not None and short != key:
            out.append((key, short))
        elif short is None and key != key.lower():
            out.append((key, key.lower()))
    return out


def stock_parent_gone(warnings, base):
    """The pack's rules whose if_sid names a rule of Wazuh's own this
    manager doesn't have (7617), as {rule: [those rules]}: an endpoint rule
    on a Wazuh version or ruleset without a stock parent. Wazuh drops such
    a rule once no parent is left and keeps it on the others; nothing of
    the site hangs on the pack's endpoint rules, so the warning doesn't
    stop the install. Base 0 (a removal) has none."""
    out = {}
    if not base:
        return out
    for w in sorted(warnings):
        m = MISSING_PARENT.match(w)
        if m:
            parent, rule = int(m.group(1)), int(m.group(2))
            if base <= rule < base + SIZE and not base <= parent < base + SIZE:
                out.setdefault(rule, []).append(parent)
    return out


class Wazuh:
    """One Wazuh installation: its folder, binaries, sockets and folders."""

    def __init__(self, root):
        self.root = os.path.normpath(os.path.abspath(root))
        self.analysisd = os.path.join(self.root, "bin", "wazuh-analysisd")
        self.control = os.path.join(self.root, "bin", "wazuh-control")
        self.logtest_socket = os.path.join(self.root, "queue", "sockets", "logtest")
        self.analysis_socket = os.path.join(self.root, "queue", "sockets", "analysis")
        self.root_fd = None

    def open(self):
        for p in (self.analysisd, self.control):
            if not os.access(p, os.X_OK):
                raise Refused("no Wazuh manager in %s (%s is missing); this runs on the manager" % (self.root, p))
        try:
            self.root_fd = os.open(self.root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        except OSError as e:
            raise Refused("can't open %s without following a link: %s" % (self.root, e.strerror))

    def folder(self, *parts):
        fd = self.root_fd
        opened = []
        try:
            for p in parts:
                fd = open_dir_at(fd, p)
                opened.append(fd)
        except OSError as e:
            for o in opened:
                os.close(o)
            raise Refused("can't open %s without following a link: %s" % (os.path.join(self.root, *parts), e.strerror))
        for o in opened[:-1]:
            os.close(o)
        return fd

    def version(self):
        try:
            out = subprocess.run([self.control, "info", "-v"], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                 universal_newlines=True, timeout=60).stdout.strip()
        except (OSError, subprocess.SubprocessError):
            out = ""
        v = out.lstrip("v")
        if not VERSION.match(v.split("-")[0]):
            raise Refused("can't tell the Wazuh version (%s info -v said %r)" % (self.control, out))
        return v

    def cluster_worker(self):
        fd = self.folder("etc")
        try:
            got = read_at(fd, "ossec.conf", limit=MAX_FILE)
        finally:
            os.close(fd)
        conf = re.sub(r"<!--.*?-->", "", got[0].decode("utf-8", "replace") if got else "", flags=re.S)
        for block in re.findall(r"<cluster>(.*?)</cluster>", conf, re.S):
            if re.search(r"<disabled>\s*no\s*</disabled>", block) and re.search(r"<node_type>\s*worker\s*</node_type>", block):
                return True
        return False

    def test_config(self):
        """wazuh-analysisd -t: (ok, lines worth showing, warnings 7617 and 7612)."""
        try:
            p = subprocess.run([self.analysisd, "-t"], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                               universal_newlines=True, timeout=300, cwd=self.root)
        except (OSError, subprocess.SubprocessError) as e:
            return False, ["wazuh-analysisd -t didn't run: %s" % e], set()
        lines = [l for l in p.stdout.splitlines() if "INFO:" not in l and l.strip()]
        warnings = set()
        for l in lines:
            m = WARNING.search(l)
            if m:
                warnings.add("(%s): %s" % (m.group(1), m.group(2).strip()))
        return p.returncode == 0, lines, warnings

    def reload(self):
        """(ok, message) of a reload-ruleset request to analysisd."""
        try:
            answer = ask(self.analysis_socket, {"version": 1, "origin": {"module": "neodesk-pack"},
                                                "command": "reload-ruleset"}, data_only=False)
        except (SocketError, OSError, ValueError) as e:
            return False, "can't ask analysisd to reload: %s" % e
        data = answer.get("data") or []
        if isinstance(data, str):
            data = [data]
        if answer.get("error", 1) != 0:
            return False, "analysisd refused to reload: %s" % ("; ".join(map(str, data)) or answer.get("message", "no reason given"))
        return True, "; ".join("warning: %s" % w for w in data)

    def systemd_unit(self):
        """Whether the wazuh-manager unit runs this folder's wazuh-control."""
        try:
            def show(prop):
                return subprocess.run(["systemctl", "show", "wazuh-manager", "-p", prop, "--value"],
                                      stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                      universal_newlines=True, timeout=30).stdout
            execstart, environment = show("ExecStart"), show("Environment")
        except (OSError, subprocess.SubprocessError):
            return False
        return self.control in unit_executables(execstart, environment)

    def restart(self):
        """(ok, message): restart this installation's manager, through its
        systemd unit when the unit runs this folder's wazuh-control."""
        try:
            if self.systemd_unit():
                p = subprocess.run(["systemctl", "restart", "wazuh-manager"], timeout=RESTART_TIMEOUT)
            else:
                p = subprocess.run([self.control, "restart"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                   timeout=RESTART_TIMEOUT)
        except subprocess.TimeoutExpired:
            return False, "the restart didn't finish within %d s" % RESTART_TIMEOUT
        except OSError as e:
            return False, "the restart didn't run: %s" % e
        return p.returncode == 0, "" if p.returncode == 0 else "the restart ended with status %d" % p.returncode


# ---------------------------------------------------------------- state

class State:
    """var/neodesk-pack: the lock, the record, the staging copies."""

    def __init__(self, wazuh):
        self.wazuh = wazuh
        self.fd = None
        self.lock_fd = None

    def open(self):
        w = self.wazuh
        var = w.folder("var")

        def safe(path, fd):
            st = os.fstat(fd)
            if st.st_uid != 0 or st.st_mode & 0o022:
                raise Refused("%s must be root's and not writable by group or others (owner %d, mode %o)"
                              % (path, st.st_uid, stat.S_IMODE(st.st_mode)))
        safe(w.root, w.root_fd)
        safe(w.root + "/var", var)
        try:
            os.mkdir("neodesk-pack", 0o700, dir_fd=var)
        except FileExistsError:
            pass
        try:
            self.fd = open_dir_at(var, "neodesk-pack")
        except OSError as e:
            raise Refused("can't open %s/var/neodesk-pack without following a link: %s" % (w.root, e.strerror))
        finally:
            os.close(var)
        safe(w.root + "/var/neodesk-pack", self.fd)
        self.lock_fd = os.open("lock", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600, dir_fd=self.fd)
        try:
            fcntl.flock(self.lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            raise Refused("another run of install.sh holds %s/var/neodesk-pack/lock; wait for it" % w.root)

    def record(self):
        """(record or None, raw bytes or None)."""
        got = read_at(self.fd, RECORD, limit=MAX_MANIFEST)
        if got is None:
            return None, None
        try:
            r = check_record(strict_json(got[0], "the record of the last install (var/neodesk-pack/%s)" % RECORD))
        except Refused as e:
            raise Refused("%s. Nothing was changed. If the files under the pack's names in etc/rules and "
                          "etc/decoders are the pack's, move them and %s/var/neodesk-pack/%s away, then run this again"
                          % (e, self.wazuh.root, RECORD))
        return r, got[0]

    def put_record(self, raw):
        """Write the record's bytes, or remove it for None."""
        if raw is None:
            remove_at(self.fd, RECORD)
        else:
            write_at(self.fd, RECORD, raw, 0o600, 0, 0)

    def remove(self):
        """After an uninstall: the lock, the backup and the folder. The
        lock goes while this run still holds it; a run that starts now
        makes a new one."""
        for name in (BACKUP, "lock"):
            remove_at(self.fd, name)
        os.close(self.fd)
        os.close(self.lock_fd)
        self.fd = self.lock_fd = None
        var = self.wazuh.folder("var")
        try:
            os.rmdir("neodesk-pack", dir_fd=var)
        except OSError as e:
            warn("%s/var/neodesk-pack stays: %s" % (self.wazuh.root, e.strerror))
        finally:
            os.close(var)

    def staging(self):
        name = "staging-%d-%s" % (os.getpid(), os.urandom(4).hex())
        os.mkdir(name, 0o700, dir_fd=self.fd)
        return name, open_dir_at(self.fd, name)

    def drop_staging(self, name, fd):
        for entry in os.listdir(fd):
            os.unlink(entry, dir_fd=fd)
        os.close(fd)
        os.rmdir(name, dir_fd=self.fd)


# ---------------------------------------------------------------- the pack

def load_pack(pack_dir, staging_fd):
    """Read the pack folder (no link, exact manifest, sizes and hashes),
    copy its files into the staging folder and return (manifest, files),
    the files read back from the copies."""
    try:
        pfd = os.open(pack_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    except OSError as e:
        if e.errno in (errno.ELOOP, errno.ENOTDIR):
            raise Refused("%s is a symbolic link or no folder; name the pack folder itself" % pack_dir)
        raise Refused("no pack folder %s: %s" % (pack_dir, e.strerror))
    try:
        got = read_at(pfd, MANIFEST, limit=MAX_MANIFEST)
        if got is None:
            raise Refused("there is no %s in %s" % (MANIFEST, pack_dir))
        m = strict_json(got[0], "the manifest in " + pack_dir)
        check_manifest(m)
        sizes = {f["name"]: f["size"] for f in m["files"]}
        for name in sorted(KINDS):
            got = read_at(pfd, name, limit=sizes[name])
            if got is None:
                raise Refused("%s is missing from the pack in %s" % (name, pack_dir))
            write_at(staging_fd, name, got[0], 0o600, 0, 0)
    finally:
        os.close(pfd)
    files = {}
    for f in m["files"]:
        data = read_at(staging_fd, f["name"], limit=f["size"])[0]
        if len(data) != f["size"] or sha256(data) != f["sha256"]:
            raise Refused("%s doesn't match the manifest's size and hash: export the pack again" % f["name"])
        files[f["name"]] = data
    return m, files


class Target:
    """One file the run may write, as it was before the run. A rollback
    puts back only a file this run wrote, and only while it still holds
    what this run wrote there: a list NeoDesk or someone changed meanwhile
    stays as it is."""

    def __init__(self, wazuh, name, folder=None, dir_fd=None, path=None):
        self.name = name
        if dir_fd is None:
            folder = folder or TARGETS[name]
            dir_fd = wazuh.folder(*folder)
            path = os.path.join(wazuh.root, *folder, name)
        self.path = path
        self.dir_fd = dir_fd
        got = read_at(self.dir_fd, name)
        self.old, self.old_st = got if got else (None, None)
        self.wrote = False
        self.written = None

    def write(self, data, mode=0o660, uid=0, gid=None):
        if data is None:
            remove_at(self.dir_fd, self.name)
        else:
            # The folder's group, as Wazuh's own files have it; read by analysisd
            write_at(self.dir_fd, self.name, data, mode, uid, os.fstat(self.dir_fd).st_gid if gid is None else gid)
        self.wrote, self.written = True, data

    def put_back(self):
        if not self.wrote:
            return
        got = read_at(self.dir_fd, self.name)
        if (got[0] if got else None) != self.written:
            raise Conflict("%s changed since this run wrote it; it stays as it is" % self.path)
        if self.old is None:
            remove_at(self.dir_fd, self.name)
        else:
            write_at(self.dir_fd, self.name, self.old, stat.S_IMODE(self.old_st.st_mode),
                     self.old_st.st_uid, self.old_st.st_gid)
        self.wrote = False


class BackupTarget(Target):
    """var/neodesk-pack/ossec.conf.backup: root's, 0600."""

    def write(self, data, **kw):
        Target.write(self, data, mode=0o600, uid=0, gid=0)


def confirm(targets, record):
    """Refuse a file under a pack name the record doesn't confirm."""
    for t in targets:
        if t.old is None:
            continue
        if record is None:
            raise Refused("%s has the pack's name, but no record of an install confirms it is the pack's. "
                          "Move it away (it isn't the pack's), then run this again" % t.path)
        if t.name not in record["files"]:
            raise Refused("%s has the pack's name, but the record of pack version %d doesn't name it. "
                          "Move it away (it isn't the pack's), then run this again" % (t.path, record["version"]))
        if sha256(t.old) != record["files"][t.name]:
            raise Refused("%s differs from the file pack version %d installed. Move it away, or put back the "
                          "pack's file, then run this again" % (t.path, record["version"]))


# ---------------------------------------------------------------- logtest

def site_rules(rules_fd, skip):
    """The rules in etc/rules but the pack's: ({id: [if_sid ids]}, {ids
    a site rule overwrites})."""
    parents, overwrites = {}, set()
    for name in sorted(os.listdir(rules_fd)):
        if not name.endswith(".xml") or name in skip:
            continue
        try:
            got = read_at(rules_fd, name)
        except Refused:
            continue
        if not got:
            continue
        text = re.sub(r"<!--.*?-->", "", got[0].decode("utf-8", "replace"), flags=re.S)
        for m in re.finditer(r"<rule\b([^>]*)>(.*?)</rule>", text, re.S):
            rid = re.search(r"\bid\s*=\s*[\"'](\d+)[\"']", m.group(1))
            if not rid:
                continue
            if re.search(r"\boverwrite\s*=\s*[\"']yes[\"']", m.group(1)):
                overwrites.add(int(rid.group(1)))
                continue
            ids = []
            for sid in re.findall(r"<if_sid>([^<]*)</if_sid>", m.group(2)):
                ids += [int(x) for x in re.split(r"[\s,]+", sid.strip()) if x.isdigit()]
            parents[int(rid.group(1))] = ids
    return parents, overwrites


def correlation_excluded(wazuh):
    """Whether ossec.conf leaves the pack's correlation file out (rule_exclude)."""
    fd = wazuh.folder("etc")
    try:
        got = read_at(fd, "ossec.conf")
    finally:
        os.close(fd)
    text = got[0].decode("utf-8", "replace") if got else ""
    text = re.sub(r"<!--.*?-->", "", text, flags=re.S)
    return CORRELATION in [x.strip() for x in re.findall(r"<rule_exclude>([^<]*)</rule_exclude>", text)]


def hangs_on(rule_id, expected_id, parents, base):
    """Whether a site rule hangs on the expected rule through site rules."""
    seen, todo = set(), [rule_id]
    while todo:
        r = todo.pop()
        if r in seen or base <= r < base + SIZE:
            continue
        seen.add(r)
        for p in parents.get(r, []):
            if p == expected_id:
                return True
            todo.append(p)
    return False


def describe(rule, decoder):
    if not rule:
        return "no rule, decoder %s" % (decoder or "none")
    parts = ["rule %s level %s groups %s" % (rule.get("id"), rule.get("level"), rule.get("groups", []))]
    for key in COMPLIANCE:
        if rule.get(key):
            parts.append("%s %s" % (key, rule[key]))
    if rule.get("mitre", {}).get("id"):
        parts.append("mitre %s" % rule["mitre"]["id"])
    parts.append("decoder %s" % (decoder or "none"))
    return ", ".join(parts)


def expected(v, base, decoder):
    dec = "any decoder" if v.get("any_decoder") else "decoder %s" % decoder
    if v["offset"] < 0:
        return "no rule from %d to %d, %s" % (base, base + SIZE - 1, dec)
    parts = ["rule %d level %d groups %s" % (base + v["offset"], v["level"], v["groups"])]
    for key in COMPLIANCE:
        if v.get(key):
            parts.append("%s %s" % (key, v[key]))
    if v.get("mitre"):
        parts.append("mitre %s" % v["mitre"])
    parts.append(dec)
    return ", ".join(parts)


def check_answer(v, out, base, decoder, site):
    """(problem or None, override rule id or None) for Wazuh's answer."""
    parents, overwrites = site
    rule = out.get("rule")
    got_decoder = out.get("decoder", {}).get("name")
    if not v.get("any_decoder") and got_decoder != decoder:
        return "want %s; Wazuh answered %s" % (expected(v, base, decoder), describe(rule, got_decoder)), None
    if v["offset"] < 0:
        if rule and base <= int(rule.get("id", 0)) < base + SIZE:
            return "want %s; Wazuh answered %s" % (expected(v, base, decoder), describe(rule, got_decoder)), None
        return None, None
    want = base + v["offset"]
    if want in overwrites:
        return None, want
    if rule:
        rid = int(rule.get("id", 0))
        if rid != want and not (base <= rid < base + SIZE) and hangs_on(rid, want, parents, base):
            return None, rid
        if (rid == want
                and int(rule.get("level", -1)) == v["level"]
                and list(rule.get("groups", [])) == v["groups"]
                and all(list(rule.get(k, [])) == v.get(k, []) for k in COMPLIANCE)
                and list(rule.get("mitre", {}).get("id", [])) == v.get("mitre", [])):
            return None, None
    return "want %s; Wazuh answered %s" % (expected(v, base, decoder), describe(rule, got_decoder)), None


def send(session, event, mode, program=None, decoder=None, location=None):
    """One event through a logtest session; (answer, decoder expected).
    decoder is the one that takes the line as JSON when it isn't Wazuh's
    JSON decoder (a vector's decoder: neodesk-device for a line of a
    device audit file); location is the file a JSON line comes from when
    not NeoDesk's own (a vector's location: the device audit file)."""
    if mode == "json":
        return session.process(event, "json", location or "/var/lib/neodesk/wazuh/neodesk.json"), decoder or "json"
    line = SYSLOG_HEADER + (program or "neodesk") + ": " + event
    return session.process(line, "syslog", "198.51.100.10"), "neodesk"


def run_logtest(wazuh, vectors_data, base, modes, quiet, max_failures):
    """Send every vector; return the number of failed checks."""
    vectors = [json.loads(line) for line in vectors_data.decode("utf-8").splitlines() if line.strip()]
    if not vectors:
        raise Refused("there are no vectors")
    rules_fd = wazuh.folder("etc", "rules")
    try:
        site = site_rules(rules_fd, set(TARGETS))
    finally:
        os.close(rules_fd)
    session = Session(wazuh.logtest_socket)
    failed, total, overrides = 0, 0, []
    start = time.monotonic()
    try:
        for m in modes:
            failed_here = 0
            for v in vectors:
                if v.get("modes") and m not in v["modes"]:
                    continue
                total += 1
                out, decoder = send(session, v["event"], m, v.get("program"), v.get("decoder"), v.get("location"))
                problem, override = check_answer(v, out, base, decoder, site)
                if override:
                    overrides.append((m, v["name"], override, base + v["offset"]))
                if problem:
                    failed_here += 1
                    if failed_here <= max_failures:
                        print("FAIL [%s] %s: %s" % (m, v["name"], problem))
                elif not quiet:
                    print("ok   [%s] %s" % (m, v["name"]))
            if failed_here > max_failures:
                print("FAIL [%s] and %d more" % (m, failed_here - max_failures))
            failed += failed_here
    except (SocketError, OSError, ValueError) as e:
        raise Refused("logtest couldn't be asked: %s" % e)
    finally:
        session.close()
    for m, name, rid, want in overrides:
        if rid == want:
            print("override [%s] %s: your rule overwrites %d; not checked" % (m, name, want))
        else:
            print("override [%s] %s: your rule %d hangs on %d and answered instead" % (m, name, rid, want))
    print("logtest: %d of %d checks passed (%d vectors, %d overridden by your rules) in %.1fs"
          % (total - failed, total, len(vectors), len(overrides), time.monotonic() - start), flush=True)
    return failed


DAYS = ("monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday")


def clock_holds(clock, now):
    """Whether a clock condition of a sequence step holds at now (a
    time.struct_time of the manager's local time): "time hh:mm - hh:mm",
    with ! for outside, or "weekday weekends", "weekdays", a day or a
    range of days."""
    kind, _, expr = clock.partition(" ")
    if kind == "time":
        neg = expr.startswith("!")
        a, b = [x.strip() for x in expr.lstrip("!").split("-")]
        minute = now.tm_hour * 60 + now.tm_min
        start = int(a[:2]) * 60 + int(a[3:5])
        end = int(b[:2]) * 60 + int(b[3:5])
        # Wazuh counts both ends as inside (OS_IsonTime compares hh:mm with
        # >= and <=): 07:00 and 19:00 are inside "07:00 - 19:00"
        inside = start <= minute <= end if start <= end else (minute >= start or minute <= end)
        return inside != neg
    if kind == "weekday":
        if expr == "weekends":
            return now.tm_wday in (5, 6)
        if expr == "weekdays":
            return now.tm_wday < 5
        days = [d.strip() for d in expr.split("-")]
        if len(days) == 1 and days[0] in DAYS:
            return now.tm_wday == DAYS.index(days[0])
        if len(days) == 2 and days[0] in DAYS and days[1] in DAYS:
            a, b = DAYS.index(days[0]), DAYS.index(days[1])
            return a <= now.tm_wday <= b if a <= b else (now.tm_wday >= a or now.tm_wday <= b)
    raise Refused("a sequence names the clock condition %r, which this install.sh doesn't know" % clock)


def near_clock_edge(step):
    """Whether the answer of a step's clock conditions changes within a
    minute either way, so it could change between working it out and
    Wazuh's own look at the clock."""
    now = time.time()
    before, after = time.localtime(now - 60), time.localtime(now + 60)
    return any(clock_holds(c["clock"], before) != clock_holds(c["clock"], after) for c in step.get("clocks") or [])


def step_expectation(step, now):
    for case in step.get("clocks") or []:
        if clock_holds(case["clock"], now):
            return case
    return step


def run_sequence(wazuh, seq, mode, base, site):
    """One sequence in one session of its own: [(step name, problem)], and
    the override ids met."""
    problems, overrides = [], []
    session = Session(wazuh.logtest_socket)
    try:
        for step in seq["steps"]:
            if near_clock_edge(step):
                time.sleep(61)
            now = time.localtime()
            want = step_expectation(step, now)
            out, decoder = send(session, step["event"], mode, decoder=step.get("decoder"), location=step.get("location"))
            v = dict(want, event=step["event"], name=step["name"])
            problem, override = check_answer(v, out, base, decoder, site)
            if override:
                overrides.append(override)
            if problem:
                problems.append((step["name"], problem))
                break
    finally:
        session.close()
    return problems, overrides


def run_sequences(wazuh, data, base, modes, quiet, max_failures, set_lists=False, threads=1):
    """Send every sequence, each through a session of its own; return the
    number of failed sequences. Without set_lists, sequences that need
    list entries are skipped."""
    import concurrent.futures
    seqs = [json.loads(line) for line in data.decode("utf-8").splitlines() if line.strip()]
    if correlation_excluded(wazuh):
        print("sequences: ossec.conf leaves %s out (rule_exclude); %d sequences not checked" % (CORRELATION, len(seqs)))
        return 0
    rules_fd = wazuh.folder("etc", "rules")
    try:
        site = site_rules(rules_fd, set(TARGETS))
    finally:
        os.close(rules_fd)
    runnable, skipped, queued = [], [], []
    for s in seqs:
        if s.get("queue"):
            # Windows events can't go through logtest: endpoint.py sends
            # these through the manager's queue as agents' events
            queued.append(s["name"])
        elif s.get("lists") is not None and not set_lists:
            skipped.append(s["name"])
        else:
            runnable.append(s)
    # Sequences that set the same lists run together
    groups = {}
    for s in runnable:
        key = json.dumps(s.get("lists"), sort_keys=True)
        groups.setdefault(key, []).append(s)
    lists_fd = wazuh.folder("etc", "lists") if set_lists else None
    originals = {}
    failed, total, overridden = 0, 0, 0
    start = time.monotonic()
    try:
        if set_lists:
            for name in LISTS:
                got = read_at(lists_fd, name)
                originals[name] = got
        for key in sorted(groups):
            want_lists = json.loads(key)
            if set_lists:
                for name in LISTS:
                    if want_lists is not None and name in want_lists:
                        data_l = "".join(line + "\n" for line in want_lists[name]).encode()
                    else:
                        data_l = originals[name][0] if originals[name] else None
                    put_list(lists_fd, name, data_l)
            tasks = [(s, m) for s in groups[key] for m in modes if not s.get("modes") or m in s["modes"]]
            with concurrent.futures.ThreadPoolExecutor(max_workers=max(1, threads)) as pool:
                results = list(pool.map(lambda sm: run_sequence(wazuh, sm[0], sm[1], base, site), tasks))
            for (s, m), (problems, overrides) in zip(tasks, results):
                total += 1
                if overrides:
                    overridden += 1
                    print("override [%s] %s: your rules overwrite or hang on %s; not checked"
                          % (m, s["name"], ", ".join(map(str, sorted(set(overrides))))))
                if problems:
                    failed += 1
                    if failed <= max_failures:
                        print("FAIL [%s] %s, %s: %s" % (m, s["name"], problems[0][0], problems[0][1]))
                elif not quiet:
                    print("ok   [%s] %s" % (m, s["name"]))
    except (SocketError, OSError, ValueError) as e:
        raise Refused("logtest couldn't be asked: %s" % e)
    finally:
        if set_lists:
            for name in LISTS:
                put_list(lists_fd, name, originals[name][0] if originals.get(name) else None)
            os.close(lists_fd)
    if failed > max_failures:
        print("FAIL and %d more sequences" % (failed - max_failures))
    if skipped:
        print("sequences: %d need list entries and are not checked here (contrib/wazuh/check.sh checks them)" % len(skipped))
    if queued:
        print("sequences: %d of the endpoint rules go through the manager's queue, not logtest (contrib/wazuh/check.sh checks them)" % len(queued))
    print("sequences: %d of %d passed (%d sequences, %d overridden by your rules) in %.1fs"
          % (total - failed, total, len(seqs), overridden, time.monotonic() - start), flush=True)
    return failed


def put_list(lists_fd, name, data):
    """For check.sh's --set-lists: write a list (None removes it) and drop
    the .cdb Wazuh compiled, so the next session compiles it again."""
    st = os.fstat(lists_fd)
    if data is None:
        remove_at(lists_fd, name)
    else:
        write_at(lists_fd, name, data, 0o660, 0, st.st_gid)
    remove_at(lists_fd, name + ".cdb")


def rule_test_threads(wazuh):
    """analysisd's logtest threads from ossec.conf (rule_test), at most 4."""
    fd = wazuh.folder("etc")
    try:
        got = read_at(fd, "ossec.conf")
    finally:
        os.close(fd)
    text = re.sub(r"<!--.*?-->", "", got[0].decode("utf-8", "replace") if got else "", flags=re.S)
    m = re.search(r"<rule_test>.*?<threads>\s*(\d+|auto)\s*</threads>.*?</rule_test>", text, re.S)
    if not m:
        return 1
    if m.group(1) == "auto":
        return min(4, os.cpu_count() or 1)
    return max(1, min(4, int(m.group(1))))


# ---------------------------------------------------------------- install

def ask_restart(args, version):
    if args.yes:
        return True
    if not sys.stdin.isatty():
        say("this needs a restart of the Wazuh manager (Wazuh %s, or --restart); the files are installed and checked." % version)
        say("Restart the manager when it suits you, or run this again with --yes")
        return False
    sys.stdout.write("This needs a restart of the Wazuh manager (Wazuh %s). Restart it now? [y/N] " % version)
    sys.stdout.flush()
    return sys.stdin.readline().strip().lower() in ("y", "yes")


def load(args, wazuh, version):
    """Have the manager load the files on disk: (ok, message, loaded) where
    loaded says whether the manager was asked to load them."""
    if args.no_reload:
        return True, "the manager reads the files at its next reload or restart", False
    if not args.restart and version_tuple(version) >= (4, 13, 0):
        ok, msg = wazuh.reload()
        return ok, ("analysisd reloaded the rules and decoders" + ("; " + msg if msg else "")) if ok else msg, True
    if not ask_restart(args, version):
        return True, "not restarted; the files load at the next restart", False
    say("restarting the Wazuh manager")
    ok, msg = wazuh.restart()
    return ok, "the manager restarted" if ok else msg, True


def transaction(args, wazuh, version, state, targets, writes, record_raw, old_record_raw, check):
    """Write, check, save the record, load. Any failure after the first
    write puts the files, ossec.conf and the record back and loads the
    old files. check runs the vectors and sequences, or is None."""
    before_ok, before_lines, before = wazuh.test_config()
    if not before_ok:
        raise Refused("wazuh-analysisd -t fails before anything was changed; fix that first:\n  " + "\n  ".join(before_lines))
    loaded = False
    try:
        for t, data in writes:
            t.write(data)
        ok, lines, after = wazuh.test_config()
        gone = stock_parent_gone(after - before, 0 if args.uninstall else args.base)
        new = sorted(w for w in after - before if not (MISSING_PARENT.match(w) and int(MISSING_PARENT.match(w).group(2)) in gone))
        for rule, parents in sorted(gone.items()):
            say("Wazuh's rule %s, which rule %d hangs on, isn't on this manager: Wazuh leaves rule %d out if it has no other"
                % (" and ".join(map(str, sorted(parents))), rule, rule))
        if not ok:
            for l in lines:
                warn("  " + l)
            raise Refused("wazuh-analysisd -t fails with the change")
        if new:
            for w in new:
                warn("  " + w)
            raise Refused("Wazuh warns about rules or lists it would drop or skip that it didn't before (above)%s"
                          % ("; remove or change those rules of yours first" if args.uninstall else ""))
        if check is not None:
            check()
        state.put_record(record_raw)
        ok, msg, loaded = load(args, wazuh, version)
        if not ok:
            raise Refused(msg)
        say(msg)
        return True
    except BaseException as e:
        warn(str(e) or type(e).__name__)
        warn("putting back what this run wrote: files, the NeoDesk lines in ossec.conf and the record")
        failed = []
        for t in targets:
            try:
                t.put_back()
            except Conflict as c:
                warn("  " + str(c))
            except BaseException as e2:
                warn("  putting %s back failed: %s" % (t.path, e2))
                failed.append(e2)
        try:
            state.put_record(old_record_raw)
        except BaseException as e2:
            warn("  putting the record back failed: %s" % e2)
            failed.append(e2)
        if failed:
            warn("look at %s and var/neodesk-pack" % wazuh.root)
            raise failed[0]
        ok, lines, _ = wazuh.test_config()
        warn("the previous files are back; wazuh-analysisd -t %s" % ("passes" if ok else "fails:\n  " + "\n  ".join(lines)))
        if loaded:
            ok, msg, _ = load(args, wazuh, version)
            warn(("the manager loaded the previous files: " + msg) if ok else
                 "the manager didn't load the previous files: %s; look at %s/logs/ossec.log" % (msg, wazuh.root))
        if isinstance(e, Exception):
            return False
        raise


def record_bytes(r):
    return (json.dumps(r, indent=2, sort_keys=True) + "\n").encode()


def install(args):
    wazuh = Wazuh(args.wazuh_dir)
    wazuh.open()
    if os.geteuid() != 0:
        raise Refused("run it as root: it writes to %s/etc" % wazuh.root)
    version = wazuh.version()
    if wazuh.cluster_worker():
        raise Refused("this manager is a cluster worker: install the pack on the master, which copies the files to the workers")
    state = State(wazuh)
    state.open()
    record, record_raw = state.record()
    targets = [Target(wazuh, n) for n in sorted(TARGETS)]
    confirm(targets, record)
    lists = [Target(wazuh, n, ("etc", "lists")) for n in LISTS]
    conf = ConfTarget(wazuh)
    backup = BackupTarget(wazuh, BACKUP, dir_fd=state.fd, path=os.path.join(wazuh.root, "var", "neodesk-pack", BACKUP))
    block_sha = record["ossec_conf"]["block_sha256"] if record and record["ossec_conf"] else None

    if args.uninstall:
        present = [t for t in targets if t.old is not None]
        if not present and record is None:
            conf_change(conf.text, None, False, wazuh.root)  # refuses NeoDesk lines nobody can account for
            state.remove()
            say("the pack is not installed; nothing to remove")
            return 0
        args.base = record["base"] if record else 0
        writes = [(t, None) for t in present]
        removed, kept = [], []
        for t in lists:
            entry = record["lists"][t.name] if record else {"created": False, "sha256": None}
            if t.old is None:
                continue
            if entry["created"] and sha256(t.old) == entry["sha256"]:
                writes.append((t, None))
                removed.append(t.name)
            else:
                kept.append(t.name)
        new_conf = conf_change(conf.text, block_sha, False, wazuh.root)
        if new_conf != conf.text:
            writes = [(backup, conf.old)] + writes + [(conf, new_conf.encode())]
        say("removing %s" % (", ".join([t.path for t in present] + ["etc/lists/" + n for n in removed] +
                                       (["the pack's lines in etc/ossec.conf"] if new_conf != conf.text else []))
                             or "the record of the install"))
        if transaction(args, wazuh, version, state, targets + lists + [conf, backup], writes, None, record_raw, None):
            for name in kept:
                say("kept etc/lists/%s: it holds entries the pack didn't ship (NeoDesk's or yours); remove it by hand "
                    "if you don't need it" % name)
            lists_fd = wazuh.folder("etc", "lists")
            try:
                for name in LISTS:
                    if os.path.lexists(os.path.join(wazuh.root, "etc", "lists", name + ".cdb")):
                        say("left etc/lists/%s.cdb: Wazuh compiled it from the list and the record doesn't name it; "
                            "remove it by hand if you like" % name)
            finally:
                os.close(lists_fd)
            state.remove()
            say("done; the pack is removed")
            return 0
        return 1

    staging_name, staging_fd = state.staging()
    try:
        m, files = load_pack(os.path.abspath(args.pack), staging_fd)
        if version_tuple(version) < version_tuple(m["wazuh"]["min"]):
            raise Refused("Wazuh %s is older than the pack needs (%s)" % (version, m["wazuh"]["min"]))
        if version_tuple(version) >= version_tuple(m["wazuh"]["below"]):
            raise Refused("Wazuh %s is not 4.x; this pack is for 4.x" % version)
        if record is not None and record["base"] != m["base"]:
            raise Refused("the installed pack uses rule ids from %d, this one from %d: remove the installed one "
                          "first (install.sh --uninstall), then install this one" % (record["base"], m["base"]))
        args.base = m["base"]
        writes = [(t, files[t.name]) for t in targets]
        list_record, kept = {}, []
        for t in lists:
            entry = record["lists"][t.name] if record else {"created": False, "sha256": None}
            shipped = files[t.name]
            if t.old is None or (entry["created"] and sha256(t.old) == entry["sha256"]):
                writes.append((t, shipped))
                list_record[t.name] = {"created": True, "sha256": sha256(shipped)}
            else:
                kept.append(t.name)
                list_record[t.name] = entry
        new_conf = conf_change(conf.text, block_sha, True, wazuh.root)
        if new_conf != conf.text:
            writes = [(backup, conf.old)] + writes + [(conf, new_conf.encode())]
        new_record = {"schema": RECORD_SCHEMA, "version": m["version"], "base": m["base"], "sha256": m["sha256"],
                      "files": {n: sha256(files[n]) for n in sorted(TARGETS)}, "lists": list_record,
                      "ossec_conf": {"block_sha256": sha256(conf_block().encode())},
                      "installed": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())}
        say("installing pack version %d (rule ids %d to %d)" % (m["version"], m["base"], m["base"] + SIZE - 1))
        for name in kept:
            say("keeping etc/lists/%s as it is: it holds entries (NeoDesk's or yours)" % name)
        for t in lists:
            if t.name == SERVERS_LIST and t.name in kept:
                for key, fix in never_matching(t.old.decode("utf-8", "replace")):
                    warn("etc/lists/%s: the entry %s will never match a session's server: write it as %s"
                         % (SERVERS_LIST, key, fix))

        def check():
            say("sending the pack's vectors and sequences through logtest")
            failed = run_logtest(wazuh, files[VECTORS], args.base, ["json", "syslog"], True, 40)
            failed += run_sequences(wazuh, files[SEQUENCES], args.base, ["json"], True, 40, threads=rule_test_threads(wazuh))
            if failed:
                raise Refused("logtest doesn't raise the rules the pack expects")

        if transaction(args, wazuh, version, state, targets + lists + [conf, backup], writes, record_bytes(new_record),
                       record_raw, check):
            say("done; pack version %d is installed" % m["version"])
            return 0
        return 1
    finally:
        state.drop_staging(staging_name, staging_fd)


# ---------------------------------------------------------------- selftest

def selftest():
    """The parsers and checks that need no Wazuh. check.sh runs it."""
    problems = []

    def expect_refused(what, fn):
        try:
            fn()
        except Refused:
            return
        problems.append(what + " was taken")

    unit = ("{ path=/usr/bin/env ; argv[]=/usr/bin/env ${DIRECTORY}/bin/wazuh-control start ; ignore_errors=no ; "
            "start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }")
    if unit_executables(unit, "DIRECTORY=/var/ossec") != ["/var/ossec/bin/wazuh-control"]:
        problems.append("the unit Wazuh ships doesn't run /var/ossec/bin/wazuh-control: %r"
                        % unit_executables(unit, "DIRECTORY=/var/ossec"))
    for text, env in (
            ("{ path=/opt/wazuh/bin/wazuh-control ; argv[]=/opt/wazuh/bin/wazuh-control start ; status=0/0 }", ""),
            ("{ path=/var/ossec/bin/wazuh-control-old ; argv[]=/var/ossec/bin/wazuh-control-old start ; status=0/0 }", ""),
            ("{ path=/bin/sh ; argv[]=/bin/sh -c /var/ossec/bin/wazuh-control start ; status=0/0 }", ""),
            (unit, "DIRECTORY=/opt/other")):
        if "/var/ossec/bin/wazuh-control" in unit_executables(text, env):
            problems.append("a unit that doesn't run /var/ossec/bin/wazuh-control was taken for it: %s %s" % (text, env))
    if unit_executables("{ path=/var/ossec/bin/wazuh-control ; argv[]=/var/ossec/bin/wazuh-control start ; status=0/0 }",
                        "") != ["/var/ossec/bin/wazuh-control"]:
        problems.append("a unit that runs wazuh-control directly was not taken")

    good = {"name": MANIFEST_NAME, "version": 5, "sha256": "a" * 64, "event_schema": 1,
            "wazuh": {"min": "4.10.0", "below": "5.0.0"}, "base": 117000, "rule_ids": {"first": 117000, "last": 117999},
            "rules": 444, "vectors": 1799, "correlation_rules": 7, "sequences": 27, "installer": 3,
            "files": [{"name": n, "kind": KINDS[n][0], "sha256": "b" * 64, "size": 1} for n in sorted(KINDS)],
            "lists": [{"name": n, "path": "etc/lists/" + n, "key": "k", "key_pattern": "^k$", "value": "v",
                       "value_pattern": "^v$", "maintained": False, "description": "d", "used_by": [117906],
                       "placeholder": "_neodesk_none:no entries yet"} for n in LISTS]}
    for f in good["files"]:
        if KINDS[f["name"]][1]:
            f["dir"] = KINDS[f["name"]][1]
    try:
        check_manifest(strict_json(json.dumps(good).encode(), "m"))
    except Refused as e:
        problems.append("a good manifest was refused: %s" % e)

    def variant(change):
        m = json.loads(json.dumps(good))
        change(m)
        return lambda: check_manifest(strict_json(json.dumps(m).encode(), "m"))
    expect_refused("a manifest with an unknown key", variant(lambda m: m.update(extra=1)))
    expect_refused("a manifest without a name", variant(lambda m: m.pop("name")))
    expect_refused("a manifest of version 4 (no lists)", variant(lambda m: [m.pop(k) for k in ("lists", "sequences", "correlation_rules", "installer")]))
    for need, words in ((4, "needs a newer install.sh"), (None, "for the install.sh that came with it")):
        m = json.loads(json.dumps(good))
        if need is None:
            m.pop("installer")
        else:
            m["installer"] = need
            m["unknown_key_of_a_newer_pack"] = 1
        try:
            check_manifest(m)
            problems.append("a manifest for installer %r was taken" % need)
        except Refused as e:
            if words not in str(e):
                problems.append("the refusal of a manifest for installer %r doesn't say %r: %s" % (need, words, e))
    expect_refused("a manifest whose wazuh is no object", variant(lambda m: m.update(wazuh="4.10")))
    expect_refused("a manifest with a string base", variant(lambda m: m.update(base="117000")))
    expect_refused("a manifest with a fractional base", variant(lambda m: m.update(base=117000.5)))
    expect_refused("a manifest with a base out of range", variant(lambda m: m.update(base=119500)))
    expect_refused("a manifest with a file left out", variant(lambda m: m["files"].pop()))
    expect_refused("a manifest with a file twice", variant(lambda m: m["files"].__setitem__(2, m["files"][1])))
    expect_refused("a manifest naming another path", variant(lambda m: m["files"][0].update(name="../../etc/passwd")))
    expect_refused("a manifest with a file of an unknown key", variant(lambda m: m["files"][0].update(mode=511)))
    expect_refused("a manifest with a list in another folder", variant(lambda m: m["lists"][0].update(path="etc/neodesk-servers")))
    expect_refused("a manifest with a list left out", variant(lambda m: m["lists"].pop()))
    expect_refused("a manifest with a list used by a foreign rule", variant(lambda m: m["lists"][0].update(used_by=[5716])))
    expect_refused("a rule file that needs an unknown list", variant(lambda m: [f.update(needs_lists=["other"]) for f in m["files"] if f["kind"] == "correlation"]))
    expect_refused("a manifest that is a list", lambda: check_manifest(strict_json(b"[]", "m")))
    expect_refused("JSON with a key twice", lambda: strict_json(b'{"name": "a", "name": "b"}', "m"))
    expect_refused("JSON with NaN", lambda: strict_json(b'{"base": NaN}', "m"))
    expect_refused("bytes that are no UTF-8", lambda: strict_json(b'{"name": "\xff"}', "m"))

    rec1 = {"schema": 1, "version": 4, "base": 117000, "sha256": "a" * 64, "installed": "2026-12-06T00:00:00Z",
            "files": {n: "b" * 64 for n in SCHEMA1_FILES}}
    rec2 = {"schema": 2, "version": 5, "base": 117000, "sha256": "a" * 64, "installed": "2026-12-06T00:00:00Z",
            "files": {n: "b" * 64 for n in SCHEMA2_FILES}, "ossec_conf": {"block_sha256": "c" * 64},
            "lists": {n: {"created": True, "sha256": "d" * 64} for n in LISTS}}
    rec3 = dict(json.loads(json.dumps(rec2)), schema=3, files={n: "b" * 64 for n in TARGETS})
    for name, rec in (("1", rec1), ("2", rec2), ("3", rec3)):
        try:
            got = check_record(json.loads(json.dumps(rec)))
            if set(got) != set(rec2) or set(got["lists"]) != set(LISTS):
                problems.append("a record of schema %s reads as %r" % (name, got))
        except Refused as e:
            problems.append("a good record of schema %s was refused: %s" % (name, e))
    for what, base, change in (("a record of a newer schema", rec3, lambda r: r.update(schema=4)),
                               ("a record without a schema", rec3, lambda r: r.pop("schema")),
                               ("a record with an unknown key", rec3, lambda r: r.update(extra=1)),
                               ("a record without a file", rec3, lambda r: r["files"].pop(CORRELATION)),
                               ("a record of schema 2 with the endpoint file", rec2, lambda r: r["files"].update({ENDPOINT: "b" * 64})),
                               ("a record of schema 1 with the correlation file", rec1, lambda r: r["files"].update({CORRELATION: "b" * 64})),
                               ("a record with a bad hash", rec2, lambda r: r["files"].update({"0011-neodesk_rules.xml": "x"})),
                               ("a record with a list created without a hash", rec2, lambda r: r["lists"]["neodesk-servers"].update(sha256=None)),
                               ("a record without a list", rec2, lambda r: r["lists"].pop("neodesk-servers"))):
        r = json.loads(json.dumps(base))
        change(r)
        expect_refused(what, lambda r=r: check_record(r))

    conf = ("<ossec_config>\n  <!-- <ruleset> in a comment -->\n  <ruleset>\n    <rule_dir>etc/rules</rule_dir>\n"
            "  </ruleset>\n</ossec_config>\n")
    with_block = conf_change(conf, None, True)
    if conf_block() not in with_block or with_block.index(conf_block()) > with_block.index("  </ruleset>"):
        problems.append("the block didn't go before </ruleset>: %r" % with_block)
    block_sha = sha256(conf_block().encode())
    if conf_change(with_block, block_sha, False) != conf:
        problems.append("removing the block doesn't give the file back")
    if conf_change(with_block, block_sha, True) != with_block:
        problems.append("installing over the block changed the file")
    expect_refused("lines edited by hand", lambda: conf_change(with_block.replace("neodesk-servers</list>", "neodesk-servers</list>x"), block_sha, True))
    expect_refused("lines removed by hand", lambda: conf_change(conf, block_sha, True))
    expect_refused("lines without a record", lambda: conf_change(with_block, None, True))
    expect_refused("two ruleset sections", lambda: conf_change(conf + conf, None, True))
    expect_refused("no ruleset section", lambda: conf_change("<ossec_config></ossec_config>\n", None, True))
    expect_refused("a pack list declared by hand", lambda: conf_change(
        conf.replace("<rule_dir>", "<list>etc/lists/neodesk-servers</list>\n    <rule_dir>"), None, True))
    expect_refused("a pack list declared by hand as its .cdb", lambda: conf_change(
        conf.replace("<rule_dir>", "<list>etc/lists/neodesk-critical-devices.cdb</list>\n    <rule_dir>"), None, True))
    expect_refused("a pack list declared by hand with the full path", lambda: conf_change(
        conf.replace("<rule_dir>", "<list>/var/ossec/etc/lists/./neodesk-work-hours</list>\n    <rule_dir>"), None, True))
    for folder in ("/opt/wazuh", "/var/ossec"):
        expect_refused("a pack list declared by hand with %s while Wazuh is in /opt/wazuh" % folder, lambda: conf_change(
            conf.replace("<rule_dir>", "<list>%s/etc/lists/neodesk-servers</list>\n    <rule_dir>" % folder), None, True, "/opt/wazuh"))
    if conf_change(conf.replace("<rule_dir>", "<list>etc/lists/site-list</list>\n    <rule_dir>"), None, True).count("site-list") != 1:
        problems.append("a site's own list declaration was not left alone")
    expect_refused("</ruleset> on the line of other text", lambda: conf_change(conf.replace("\n  </ruleset>", " </ruleset>"), None, True))
    expect_refused("the end mark twice", lambda: conf_change(with_block.replace(CONF_END, CONF_END + CONF_END), block_sha, True))

    night = time.struct_time((2026, 12, 6, 3, 21, 0, 6, 340, 0))  # a Sunday
    noon = time.struct_time((2026, 12, 7, 12, 0, 0, 0, 341, 0))   # a Monday
    for clock, at, want in (("time !07:00 - 19:00", night, True), ("time !07:00 - 19:00", noon, False),
                            ("time 07:00 - 19:00", noon, True), ("time 19:00 - 07:00", night, True),
                            ("weekday weekends", night, True), ("weekday weekends", noon, False),
                            ("weekday weekdays", noon, True), ("weekday monday - friday", night, False),
                            ("time !07:00 - 19:00", time.struct_time((2026, 12, 7, 6, 59, 30, 0, 341, 0)), True),
                            ("time !07:00 - 19:00", time.struct_time((2026, 12, 7, 7, 0, 0, 0, 341, 0)), False),
                            ("time !07:00 - 19:00", time.struct_time((2026, 12, 7, 19, 0, 59, 0, 341, 0)), False),
                            ("time !07:00 - 19:00", time.struct_time((2026, 12, 7, 19, 1, 0, 0, 341, 0)), True)):
        if clock_holds(clock, at) != want:
            problems.append("clock %r at %s: want %s" % (clock, time.strftime("%a %H:%M", at), want))

    line = "2026/12/06 01:01:33 wazuh-analysisd: WARNING: (7617): Signature ID '117575' was not found and will be ignored"
    m = WARNING.search(line)
    if not m or m.group(1) != "7617":
        problems.append("warning 7617 not recognised")
    gone = ["(7617): Signature ID '2946' was not found and will be ignored in the 'if_sid' option of rule '117911'.",
            "(7617): Signature ID '117575' was not found and will be ignored in the 'if_sid' option of rule '100100'.",
            "(7617): Signature ID '117094' was not found and will be ignored in the 'if_sid' option of rule '117908'."]
    gone.append("(7617): Signature ID '63103' was not found and will be ignored in the 'if_sid' option of rule '117912'.")
    if stock_parent_gone(gone, 117000) != {117911: [2946], 117912: [63103]}:
        problems.append("a pack rule without its stock parent: %r" % stock_parent_gone(gone, 117000))
    servers = 'neodesk:maintained\ndesk.example.com:server\nMixed.Example.org:server\n"2001:db8::7":relay\n' \
        '"2001:0db8:0:0:0:0:0:7":relay\n"2001:DB8::8":relay\n10.0.0.1:relay\n'
    want = [("Mixed.Example.org", "mixed.example.org"), ("2001:0db8:0:0:0:0:0:7", "2001:db8::7"), ("2001:DB8::8", "2001:db8::8")]
    if never_matching(servers) != want:
        problems.append("never matching entries: %r" % never_matching(servers))
    if stock_parent_gone(gone, 0):
        problems.append("a removal leaves rules out")
    for p in problems:
        print("FAIL selftest: " + p)
    print("selftest: %s" % ("%d problems" % len(problems) if problems else "passed"))
    return 1 if problems else 0


# ---------------------------------------------------------------- main

def interrupted(signum, frame):
    raise KeyboardInterrupt()


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    sub = p.add_subparsers(dest="command")
    here = os.path.dirname(os.path.abspath(__file__))
    for name in ("install", "uninstall"):
        s = sub.add_parser(name)
        s.add_argument("--wazuh-dir", default="/var/ossec")
        s.add_argument("--yes", "-y", action="store_true", help="restart without asking where a restart is needed")
        s.add_argument("--no-reload", action="store_true", help="leave the reload or restart to you")
        s.add_argument("--restart", action="store_true", help="restart even where a reload would do")
        if name == "install":
            s.add_argument("--pack", default=os.path.join(here, "pack"))
    lt = sub.add_parser("logtest")
    lt.add_argument("--vectors")
    lt.add_argument("--sequences")
    lt.add_argument("--set-lists", action="store_true",
                    help="for check.sh: write the lists each sequence needs, and put them back after")
    lt.add_argument("--threads", type=int, default=0, help="sessions side by side (default: analysisd's rule_test threads)")
    lt.add_argument("--base", type=int, default=117000)
    lt.add_argument("--wazuh-dir", default="/var/ossec")
    lt.add_argument("--modes", default="json,syslog")
    lt.add_argument("--quiet", action="store_true")
    lt.add_argument("--max-failures", type=int, default=40)
    rl = sub.add_parser("reload")
    rl.add_argument("--wazuh-dir", default="/var/ossec")
    sub.add_parser("selftest")
    args = p.parse_args()
    if not args.command:
        p.print_help()
        return 2
    signal.signal(signal.SIGTERM, interrupted)
    try:
        if args.command == "selftest":
            return selftest()
        if args.command in ("install", "uninstall"):
            args.uninstall = args.command == "uninstall"
            return install(args)
        wazuh = Wazuh(args.wazuh_dir)
        wazuh.open()
        if args.command == "reload":
            ok, msg = wazuh.reload()
            print(("analysisd reloaded the rules and decoders" + ("; " + msg if msg else "")) if ok else msg)
            return 0 if ok else 1
        modes = [m.strip() for m in args.modes.split(",") if m.strip()]
        if not modes or any(m not in ("json", "syslog") for m in modes):
            raise Refused("--modes takes json, syslog or both")
        if not args.vectors and not args.sequences:
            raise Refused("logtest needs --vectors, --sequences or both")
        if args.set_lists and os.geteuid() != 0:
            raise Refused("--set-lists writes to etc/lists: run it as root")
        failed = 0
        if args.vectors:
            with open(args.vectors, "rb") as f:
                failed += run_logtest(wazuh, f.read(), args.base, modes, args.quiet, args.max_failures)
        if args.sequences:
            with open(args.sequences, "rb") as f:
                failed += run_sequences(wazuh, f.read(), args.base, modes, args.quiet, args.max_failures,
                                        set_lists=args.set_lists, threads=args.threads or rule_test_threads(wazuh))
        return 1 if failed else 0
    except Refused as e:
        warn(str(e))
        return 1
    except KeyboardInterrupt:
        warn("stopped")
        return 130


if __name__ == "__main__":
    sys.exit(main())
