#!/usr/bin/env python3
"""Checks what the workflows may reach.

- A secret is read only by a job that names the environment "release", which
  GitHub gives to main and the v* tags alone. The token GitHub makes for each
  run and the one of the CLA check are no such secrets.
- No workflow hands its secrets on as a whole.
- An action of another repository is named by its commit, 40 hex digits, not
  by a tag or a branch.

  python3 scripts/check_workflows.py [FOLDER]
"""

import pathlib
import re
import sys

FREE = {"GITHUB_TOKEN", "CLA_SIGNATURES_TOKEN"}
SECRET = re.compile(r"\bsecrets\s*\.\s*([A-Za-z_][A-Za-z0-9_]*)", re.I)
WHOLE = re.compile(r"\bsecrets\s*:\s*inherit\b|tojson\(\s*secrets\s*\)|\bsecrets\s*\[", re.I)
ENVIRONMENT = re.compile(r"^    environment: *(?:release|\$\{\{ *(?:[^'\"]|'[^']*')* && 'release' \|\| '' *\}\}) *$", re.M)
USES = re.compile(r"^\s*(?:- )?uses: *['\"]?([^\s'\"#]+)", re.M)


def jobs_of(text):
    """The jobs of a workflow as (name, text), and what is outside them."""
    head, _, rest = text.partition("\njobs:\n")
    found = list(re.finditer(r"^  ([A-Za-z0-9_-]+):[ ]*(?:#.*)?$", rest, re.M))
    ends = [m.start() for m in found[1:]] + [len(rest)]
    return [(m.group(1), rest[m.start():end]) for m, end in zip(found, ends)], head


def problems(name, text):
    text = re.sub(r"^\s*#.*$", "", text.replace("\r\n", "\n"), flags=re.M)
    out = []
    jobs, head = jobs_of(text)
    if name.startswith("actions/"):
        jobs, head = [], text
    for job, body in jobs:
        keys = sorted({k.upper() for k in SECRET.findall(body)} - FREE)
        if keys and not ENVIRONMENT.search(body):
            out.append(f"{name}: the job {job} reads {', '.join(keys)} outside the environment release")
        if WHOLE.search(body):
            out.append(f"{name}: the job {job} hands on every secret")
    keys = sorted({k.upper() for k in SECRET.findall(head)} - FREE)
    if keys:
        out.append(f"{name}: {', '.join(keys)} read outside a job")
    for used in USES.findall(text):
        if not used.startswith("./") and not re.search(r"@[0-9a-f]{40}$", used):
            out.append(f"{name}: {used} is not named by its commit")
    return out


def main():
    root = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else pathlib.Path(__file__).resolve().parent.parent / ".github")
    files = sorted(root.glob("workflows/*.y*ml")) + sorted(root.glob("actions/**/action.y*ml"))
    if not files:
        sys.exit(f"no workflows in {root}")
    found = []
    for path in files:
        name = path.relative_to(root).as_posix().removeprefix("workflows/")
        found += problems(name, path.read_text(encoding="utf-8"))
    for line in found:
        print(line)
    if found:
        sys.exit(1)
    print(f"{len(files)} workflows and actions checked")


if __name__ == "__main__":
    main()
