#!/usr/bin/env python3
"""Move drifted src/crux docs citations from v6's lines to the pinned Crux's.

The docs cite src/crux by v6's line numbers. v7 checks them against the pinned
github.com/hivecommons/crux, where the same line can sit elsewhere.
check-docs-citations.py --fix places a citation by its symbol, which fails for
a call that appears more than once (#28980). This compares v6's copy of the
cited file with the pinned one and follows the cited line itself.

Only a citation the checker reports as drifted is touched, and only when the
docs line is v6's apart from its Crux line numbers and every cited line is
unchanged between the two copies. Anything else is left for the fixer and the
link check. The exit status is 0 either way.

Usage, from the repository root of the merged tree, with CRUX_SRC_DIR set:
    v7-sync-map-crux-lines.py <v6-ref>
"""
import difflib
import os
import re
import subprocess
import sys
from pathlib import Path

CHECKER = ["python3", "src/scripts/check-docs-citations.py", "src/docs"]
SPEC = r"\d+(?:[-–]\d+)?(?:,\d+(?:[-–]\d+)?)*"
CITATION = re.compile(r"(src/crux/[\w./-]+):(" + SPEC + r")")
DRIFT = re.compile(r"^DRIFT (\S+):(\d+) (src/crux/\S+?):(" + SPEC + r") ")


def git_show(ref, path):
    proc = subprocess.run(["git", "show", f"{ref}:{path}"], capture_output=True, text=True)
    return proc.stdout.splitlines() if proc.returncode == 0 else None


def line_map(old, new):
    """1-based old line -> new line, for the lines both copies have."""
    mapped = {}
    for a, b, size in difflib.SequenceMatcher(None, old, new, autojunk=False).get_matching_blocks():
        for k in range(size):
            mapped[a + k + 1] = b + k + 1
    return mapped


def without_numbers(line):
    return CITATION.sub(r"\1:N", line)


def main(argv):
    if len(argv) != 1 or not os.environ.get("CRUX_SRC_DIR"):
        sys.exit(__doc__)
    v6, crux = argv[0], Path(os.environ["CRUX_SRC_DIR"])
    report = subprocess.run(CHECKER, capture_output=True, text=True).stderr
    maps, v6_docs = {}, {}
    for doc, number, cited, spec in (m.groups() for m in map(DRIFT.match, report.splitlines()) if m):
        where = f"{doc}:{number} {cited}:{spec}"
        lines = Path(doc).read_text(encoding="utf-8").splitlines(keepends=True)
        line = lines[int(number) - 1]
        if doc not in v6_docs:
            v6_docs[doc] = git_show(v6, doc) or []
        same = {text for text in v6_docs[doc] if without_numbers(text) == without_numbers(line.rstrip("\r\n"))}
        if len(same) != 1:
            print(f"UNMAPPED {where} (the docs line is not v6's)")
            continue
        if cited not in maps:
            old, new = git_show(v6, cited), crux / cited[len("src/crux/"):]
            maps[cited] = line_map(old, new.read_text(encoding="utf-8").splitlines()) if old and new.is_file() else {}
        # The same path can be cited twice on one line: go by position.
        here = list(CITATION.finditer(line))
        index = next((i for i, m in enumerate(here) if m.groups() == (cited, spec)), None)
        if index is None:
            print(f"UNMAPPED {where} (already moved)")
            continue
        v6_spec = list(CITATION.finditer(same.pop()))[index].group(2)
        if not all(int(n) in maps[cited] for n in re.findall(r"\d+", v6_spec)):
            print(f"UNMAPPED {where} (the cited line differs in the pinned Crux)")
            continue
        new_spec = re.sub(r"\d+", lambda m: str(maps[cited][int(m.group())]), v6_spec)
        start, end = here[index].span(2)
        lines[int(number) - 1] = line[:start] + new_spec + line[end:]
        Path(doc).write_text("".join(lines), encoding="utf-8")
        print(f"MAPPED {where} => {new_spec}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
