"""Read the alerts a Wazuh manager writes to alerts.json from a mark on,
across the day change.

analysisd writes each day's alerts to a file of its own,
logs/alerts/<year>/<Mon>/ossec-alerts-<day>.json, and alerts.json is a
hard link to the current one. At the day change (on the manager's clock)
it starts the new day's file and links alerts.json to it, so the path then
names another, empty file (src/analysisd/alerts/getloglocation.c), and
monitord soon compresses the old day's file to .json.gz and removes it. A
reader that seeks to its old offset in the path reads nothing from then
on.

This reader keeps the file it reads open, reads it to the end when
alerts.json names another file, and goes on in that one from its start.
Its mark, "<inode>:<offset>:<daily file>", lets a shell script keep the
place between two docker exec calls; a reader made from a mark finds the
file by its inode, or the day's .json.gz once monitord has compressed it.
"""

import glob
import gzip
import json
import os

ALERTS = "/var/ossec/logs/alerts/alerts.json"
DAILY = "/var/ossec/logs/alerts/*/*/ossec-alerts-*.json"


def _inode(path):
    try:
        return os.stat(path).st_ino
    except FileNotFoundError:
        return 0


class Reader:
    """Complete alerts written after a mark, in the order written."""

    def __init__(self, mark=None, path=ALERTS, daily=DAILY):
        self.path, self.daily = path, daily
        self.f, self.rest = None, b""
        if mark is None:
            self._open_current(at_end=True)
            return
        inode, pos, name = mark.split(":", 2)
        self.inode, self.pos, self.name = int(inode), int(pos), name
        self.f = self._open_mark()

    def _daily_name(self, inode):
        for p in glob.glob(self.daily):
            if _inode(p) == inode:
                return p
        return ""

    def _open_current(self, at_end):
        try:
            self.f = open(self.path, "rb")
        except FileNotFoundError:
            self.f, self.inode, self.pos, self.name = None, 0, 0, ""
            return
        st = os.fstat(self.f.fileno())
        self.inode, self.pos = st.st_ino, st.st_size if at_end else 0
        self.f.seek(self.pos)
        self.name = self._daily_name(self.inode)

    def _open_mark(self):
        """The marked file at the mark, or None when it is gone."""
        for p in (self.path, self.name):
            if p and _inode(p) == self.inode:
                f = open(p, "rb")
                f.seek(self.pos)
                return f
        if self.name and os.path.exists(self.name + ".gz"):
            f = gzip.open(self.name + ".gz", "rb")
            f.seek(self.pos)
            return f
        return None

    def mark(self):
        """Where the reader is: the alerts after it are still to come."""
        return "%d:%d:%s" % (self.inode, self.pos, self.name)

    def close(self):
        if self.f is not None:
            self.f.close()
        self.f, self.rest = None, b""

    def _drain(self):
        chunk = self.f.read()
        self.pos += len(chunk)
        lines = (self.rest + chunk).split(b"\n")
        self.rest = lines.pop()
        out = []
        for line in lines:
            try:
                out.append(json.loads(line))
            except ValueError:
                pass
        return out

    def read(self):
        """The alerts written since the last read or the mark."""
        out = []
        moved = _inode(self.path) != self.inode
        if self.f is not None:
            # When alerts.json names another file, analysisd is done with
            # this one: read it to its end first.
            out += self._drain()
        if moved or self.f is None:
            self.close()
            self._open_current(at_end=False)
            if self.f is not None:
                out += self._drain()
        return out

    def tail(self, lines=5):
        """The last lines of the file alerts.json names now, for a report."""
        try:
            with open(self.path, "rb") as f:
                f.seek(0, 2)
                f.seek(max(0, f.tell() - 65536))
                return [line.decode("utf-8", "replace") for line in f.read().splitlines()[-lines:]]
        except FileNotFoundError:
            return []
