#!/usr/bin/env python3
"""hive-coverage contract (#28675): build, validate and read hive-coverage.json.

Contract (version 1), a JSON object published by a managed repo:
  version    1
  percent    number 0..100
  basis      "line" | "statement" | "branch"
  tool       name of the native coverage tool
  timestamp  RFC 3339 UTC, when the measurement was taken

Subcommands:
  build  --format F --input FILE --tool NAME --out FILE   (F: go, lcov, cobertura, jacoco)
  validate FILE
  check-branch --branch B --default D [--protected true|false] [--open-prs N]
               (refuse a publish target that is the default, a release line,
                protected, or the head of open change requests)
Stdlib only; no network. The caller gathers --protected/--open-prs from the
GitHub API (see the "Guard the publish target" step of coverage-report.yml).
"""
import argparse
import datetime
import json
import re
import sys
import xml.etree.ElementTree as ET

VERSION = 1
BASES = ("line", "statement", "branch")
PERCENT = 100.0


def now_iso():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def ratio(covered, total):
    if total <= 0:
        return None
    return round(PERCENT * covered / total, 2)


def parse_go(text):
    """Statement coverage from a Go cover profile (same ratio as go tool cover -func)."""
    blocks = {}
    for line in text.splitlines():
        if not line or line.startswith("mode:"):
            continue
        try:
            head, count = line.rsplit(" ", 1)
            key, stmts = head.rsplit(" ", 1)
            stmts, count = int(stmts), int(count)
        except ValueError:
            continue
        prev = blocks.get(key, (stmts, 0))
        blocks[key] = (stmts, prev[1] + count)
    total = sum(s for s, _ in blocks.values())
    covered = sum(s for s, c in blocks.values() if c > 0)
    return ratio(covered, total), "statement"


def parse_lcov(text):
    found = hit = 0
    for line in text.splitlines():
        if line.startswith("LF:"):
            found += int(line[3:])
        elif line.startswith("LH:"):
            hit += int(line[3:])
    return ratio(hit, found), "line"


def parse_cobertura(text):
    root = ET.fromstring(text)
    rate = root.get("line-rate")
    if rate is None:
        return None, "line"
    return round(PERCENT * float(rate), 2), "line"


def parse_jacoco(text):
    root = ET.fromstring(text)
    for c in root.findall("counter"):
        if c.get("type") == "LINE":
            cov, miss = int(c.get("covered")), int(c.get("missed"))
            return ratio(cov, cov + miss), "line"
    return None, "line"


PARSERS = {"go": parse_go, "lcov": parse_lcov, "cobertura": parse_cobertura, "jacoco": parse_jacoco}


def build(fmt, text, tool, timestamp=None):
    pct, basis = PARSERS[fmt](text)
    if pct is None:
        raise ValueError("no coverable lines found in %s input" % fmt)
    return {"version": VERSION, "percent": pct, "basis": basis, "tool": tool,
            "timestamp": timestamp or now_iso()}


def validate(doc):
    """Return a list of problems; empty means a valid contract document."""
    if not isinstance(doc, dict):
        return ["document is not a JSON object"]
    errs = []
    if doc.get("version") != VERSION:
        errs.append("version must be %d" % VERSION)
    pct = doc.get("percent")
    if isinstance(pct, bool) or not isinstance(pct, (int, float)) or not 0 <= pct <= PERCENT:
        errs.append("percent must be a number between 0 and 100")
    if doc.get("basis") not in BASES:
        errs.append("basis must be one of %s" % ", ".join(BASES))
    if not isinstance(doc.get("tool"), str) or not doc["tool"].strip():
        errs.append("tool must be a non-empty string")
    ts = doc.get("timestamp")
    if not isinstance(ts, str) or not re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)", ts):
        errs.append("timestamp must be RFC 3339")
    return errs


def read_contract(raw):
    """Collector side: parse bytes/str from a managed repo; None when absent or invalid."""
    try:
        doc = json.loads(raw)
    except (ValueError, TypeError):
        return None
    return doc if not validate(doc) else None


# Release-line names, with or without a `v`, dotted or not, in any case: a
# force-push must never land on them (#29019: `1.2` and `Main` used to pass).
PROTECTED_BRANCH = re.compile(r"(main|master|trunk|develop|v?\d+(\.\d+)*|release([/-].*)?|releases/.*)", re.IGNORECASE)


def branch_refusal(branch, default, protected=False, open_prs=0):
    """Return why `branch` may not be force-published to, or None when it is allowed.

    Beyond the name checks, the owner decision on #28693 also refuses a branch
    with protection rules or one that is the head of an open change request,
    so the force-push can never land on a branch people work on. `protected`
    and `open_prs` are facts the caller reads from the GitHub API; a branch
    that does not exist yet has neither.
    """
    name = (branch or "").strip()
    if name.startswith("refs/heads/"):
        name = name[len("refs/heads/"):]
    if not name:
        return "publish-branch is empty"
    if name == (default or "").strip():
        return "publish-branch %r is the repository's default branch" % name
    if PROTECTED_BRANCH.fullmatch(name):
        return "publish-branch %r looks like a protected release line" % name
    if protected:
        return "publish-branch %r has branch protection rules" % name
    if open_prs:
        return "publish-branch %r is the head of %d open change request(s)" % (name, open_prs)
    return None


def main(argv):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest="cmd", required=True)
    b = sub.add_parser("build")
    b.add_argument("--format", required=True, choices=sorted(PARSERS))
    b.add_argument("--input", required=True)
    b.add_argument("--tool", required=True)
    b.add_argument("--out", required=True)
    v = sub.add_parser("validate")
    v.add_argument("file")
    c = sub.add_parser("check-branch")
    c.add_argument("--branch", required=True)
    c.add_argument("--default", required=True)
    c.add_argument("--protected", default="false", choices=("true", "false"),
                   help="branch protection state reported by the GitHub API")
    c.add_argument("--open-prs", type=int, default=0, metavar="N",
                   help="open change requests whose head is the branch")
    a = ap.parse_args(argv)
    if a.cmd == "check-branch":
        why = branch_refusal(a.branch, a.default, a.protected == "true", a.open_prs)
        if why:
            print("refusing to force-push: " + why, file=sys.stderr)
            return 1
        return 0
    if a.cmd == "build":
        try:
            with open(a.input, encoding="utf-8", errors="replace") as f:
                text = f.read()
        except OSError as e:
            print("cannot read coverage report %r: %s" % (a.input, e.strerror), file=sys.stderr)
            return 1
        doc = build(a.format, text, a.tool)
        with open(a.out, "w", encoding="utf-8") as f:
            json.dump(doc, f, indent=2)
            f.write("\n")
        print("hive-coverage: %.2f%% (%s, %s)" % (doc["percent"], doc["basis"], doc["tool"]))
        return 0
    with open(a.file, encoding="utf-8") as f:
        errs = validate(json.load(f))
    for e in errs:
        print("invalid: " + e, file=sys.stderr)
    return 1 if errs else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
