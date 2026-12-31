#!/usr/bin/env python3
"""Keep the most-edited docs pages at one sentence per source line.

Git merges by line. A page that keeps a whole paragraph on one line makes two
pull requests that change different sentences of it conflict, and each conflict
costs a new head and a full CI run (hivecommons/hive#28177). Markdown renders a
single line break inside a paragraph as a space, so breaking the source after
each sentence changes nothing a reader sees.

Run from the repository root:

  docs-line-breaks.py --check   exit 1 when a page has a line that needs breaking
  docs-line-breaks.py --fix     break the long lines of the pages in place
  docs-line-breaks.py --merge   during a merge that stopped on one of the pages:
                                break the lines of all three versions, merge them
                                again, and stage each page that merges cleanly

--merge exits 1 when a page still conflicts; its conflict markers are then
sentence-sized. Pages that are not in conflict are never touched by it.
"""
import argparse
import os
import re
import subprocess
import sys
import tempfile

# The pages that pull requests conflicted on most (hivecommons/hive#28177).
COPY_INVENTORY = "src/docs/dashboard-copy-inventory.md"
PAGES = (
    COPY_INVENTORY,
    "src/docs/dashboard-sections/activity-monitor.md",
)
# These two tables compare word counts. Copy belongs in component sections.
COPY_SUMMARY_SECTIONS = ("## The reference case:", "## Totals")
COPY_LABEL = re.compile(r"(?<!\*)\*{1,2}(?![\s*])[^*\n]+?(?<!\s)\*{1,2}(?!\*)")
COPY_FIELD = re.compile(r"^- \*\*[^*]+\*\* — ")

# A prose line longer than this is broken by --fix and --merge.
BREAK_ABOVE = 200
# --check is looser, so adding a sentence to a short line is not an error.
CHECK_ABOVE = 600
# A table row cannot be broken, so --check only bounds it. Give a cell that
# grows past this its own list.
TABLE_ROW_MAX = 2200

FENCE = re.compile(r"\s*(?:>\s?)*(`{3,}|~{3,})")
PREFIX = re.compile(r"(\s*(?:>\s?)*)((?:[-*+]|\d+[.)])\s+)?")
# Lines that are not a paragraph: headings, tables, HTML, link definitions.
NOT_PROSE = re.compile(r"#{1,6}\s|\||<|\[[^\]]+\]:")
SENTENCE_END = re.compile(r"[.!?;][*_)\"”’]* (?=\S)")
ABBREVIATION = re.compile(r"\b(?:e\.g|i\.e|vs|etc|cf|approx)\.$")
# Text that would start a new block if it began a line.
STARTS_BLOCK = re.compile(r"(?:[-+*]|\d+[.)])(?:\s|$)|#{1,6}(?:\s|$)|[>|<=]|-{2,}|`{3}|~{3}|\[[^\]]+\]:")
# Spans a break must not fall in: code spans, and links with their target.
SPANS = re.compile(r"(?<!`)(`+)(?!`).*?(?<!`)\1(?!`)|!?\[(?:[^\[\]]|\[[^\[\]]*\])*\]\([^)]*\)")


def break_line(line):
    """Return line broken after each sentence, as a list of lines."""
    prefix = PREFIX.match(line)
    body = line[prefix.end():]
    if NOT_PROSE.match(body):
        return [line]
    indent = prefix.group(1) + " " * len(prefix.group(2) or "")
    spans = [m.span() for m in SPANS.finditer(body)]
    pieces, start = [], 0
    for m in SENTENCE_END.finditer(body):
        space = m.end() - 1
        if any(a <= m.start() < b for a, b in spans) or any(a < space < b for a, b in spans):
            continue
        if ABBREVIATION.search(body[:m.start() + 1]) or STARTS_BLOCK.match(body[m.end():]):
            continue
        pieces.append(body[start:space])
        start = m.end()
    pieces.append(body[start:])
    return [prefix.group(0) + pieces[0]] + [indent + p for p in pieces[1:]]


def prose_lines(text):
    """Yield (number, line, is_prose) for every line, skipping code fences."""
    fence = None
    for number, line in enumerate(text.split("\n"), 1):
        m = FENCE.match(line)
        if fence:
            yield number, line, False
            if m and m.group(1)[0] == fence[0] and len(m.group(1)) >= len(fence):
                fence = None
        elif m:
            fence = m.group(1)
            yield number, line, False
        else:
            yield number, line, True


def break_text(text, above=BREAK_ABOVE):
    out = []
    for _, line, prose in prose_lines(text):
        out.extend(break_line(line) if prose and len(line) > above else [line])
    return "\n".join(out)


def problems(path, text):
    summary = component = False
    for number, line, prose in prose_lines(text):
        if not prose:
            continue
        if path == COPY_INVENTORY:
            if line.startswith("## "):
                summary = line.startswith(COPY_SUMMARY_SECTIONS)
                component = False
            elif line.startswith("### "):
                component = True
                continue
            if line.lstrip().startswith("|") and not summary:
                yield f"{path}:{number}: use a component heading and put each copy label on its own line"
                continue
            if component:
                body = COPY_FIELD.sub("", line)
                body = SPANS.sub("", body)
                if len(COPY_LABEL.findall(body)) > 1:
                    yield f"{path}:{number}: put each emphasized copy label on its own line"
        if line.lstrip().startswith("|"):
            if len(line) > TABLE_ROW_MAX:
                yield f"{path}:{number}: table row of {len(line)} characters (at most {TABLE_ROW_MAX}); move the long cell to a list below the table"
        elif len(line) > CHECK_ABOVE and len(break_line(line)) > 1:
            yield f"{path}:{number}: {len(line)} characters on one line; run python3 .github/scripts/docs-line-breaks.py --fix"


def read(path):
    with open(path, encoding="utf-8", newline="") as f:
        return f.read()


def write(path, text):
    with open(path, "w", encoding="utf-8", newline="") as f:
        f.write(text)


def merge_page(path):
    """Merge a conflicting page again, sentence by sentence.

    Returns None when the page is not in a three-way conflict, else whether it
    merged cleanly.
    """
    listed = subprocess.run(["git", "ls-files", "-u", "--", path], check=True, capture_output=True, text=True).stdout
    stages = {entry.split()[2] for entry in listed.splitlines()}
    if stages != {"1", "2", "3"}:
        return None
    with tempfile.TemporaryDirectory() as tmp:
        names = []
        for stage, name in (("2", "ours"), ("1", "base"), ("3", "theirs")):
            blob = subprocess.run(["git", "show", f":{stage}:{path}"], check=True, capture_output=True).stdout
            names.append(os.path.join(tmp, name))
            write(names[-1], break_text(blob.decode("utf-8")))
        merged = subprocess.run(
            ["git", "merge-file", "-p", "-L", "ours", "-L", "base", "-L", "theirs", *names], capture_output=True)
    # git merge-file exits with the number of conflicts, or 255 on an error.
    if merged.returncode == 255:
        raise RuntimeError(f"{path}: {merged.stderr.decode('utf-8', 'replace').strip()}")
    write(path, merged.stdout.decode("utf-8"))
    if merged.returncode:
        return False
    subprocess.run(["git", "add", "--", path], check=True)
    return True


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    mode = parser.add_mutually_exclusive_group(required=True)
    for name in ("check", "fix", "merge"):
        mode.add_argument(f"--{name}", action="store_true")
    args = parser.parse_args(argv)
    failed = False
    for path in PAGES:
        if args.merge:
            clean = merge_page(path)
            if clean is not None:
                print(f"{path}: {'merged and staged' if clean else 'still conflicts'}")
                failed |= not clean
            continue
        text = read(path)
        if args.fix:
            fixed = break_text(text)
            if fixed != text:
                write(path, fixed)
                print(f"{path}: broke long lines")
            continue
        for problem in problems(path, text):
            print(problem)
            failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
