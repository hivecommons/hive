#!/usr/bin/env python3
"""Keep the ioscan red-team corpus from shrinking or being reworded in a PR.

hivecommons/hive#28965 derived the scorecard totals from each corpus case's
`want`, so a case PR edits no total and two of them merge without conflict
(hivecommons/hive#28953). That retirement left nothing pinning the corpus
itself: a PR that deleted a failing case — or reworded its payload and flipped
`want` to match — passed every gate, and the published detection numbers
improved with no rule change (hivecommons/hive#28981).

This gate compares the corpus in src/pkg/ioscan/redteam_test.go at HEAD with
the same file at the merge base with the target branch:

  - a case id present at the merge base but missing at HEAD was deleted;
  - a case whose category, technique or payload source changed was reworded;
  - the source of a helper function a payload calls (zeroWidthJoin, tagEncode,
    ...) is pinned the same way, since rewording the helper rewords every case
    that calls it without touching an entry.

`want` is deliberately exempt: correcting it is the ratchet's documented repair
lever (see redteam_test.go's header), and TestRedTeamCorpusOutcomesAreStable
already forces a `want` edit to match what the scanner really does. Adding
cases is free — that is the growth path — so corpus PRs still conflict on
nothing. Anchoring at the merge base (not the base tip) keeps a case that the
base branch itself removed after this PR branched from failing here.

Usage: redteam-corpus-pin.py BASE [HEAD]   (compares HEAD with their merge base)
"""
import re
import subprocess
import sys

CORPUS_FILE = "src/pkg/ioscan/redteam_test.go"
ISSUE = "hivecommons/hive#28981"

GO_STRING = r'"(?:[^"\\\n]|\\.)*"'
# The corpus entry prefix: {"ID", "category", "technique", — what follows is
# parsed by parse_expr, because the payload may be a double-quoted string, a
# raw string, or helper calls wrapping either.
ENTRY_PREFIX = re.compile(
    rf"\{{\s*({GO_STRING})\s*,\s*({GO_STRING})\s*,\s*({GO_STRING})\s*,\s*"
)
COMMA = re.compile(r"\s*,\s*")


def unquote(lit):
    """Decode a Go double-quoted string literal (used for ids)."""
    body = lit[1:-1]
    simple = {"a": "\a", "b": "\b", "f": "\f", "n": "\n", "r": "\r", "t": "\t",
              "v": "\v", "\\": "\\", "'": "'", '"': '"'}
    out, i = [], 0
    while i < len(body):
        ch = body[i]
        if ch != "\\":
            out.append(ch)
            i += 1
            continue
        esc = body[i + 1] if i + 1 < len(body) else ""
        if esc in simple:
            out.append(simple[esc])
            i += 2
        elif esc == "x" and i + 3 < len(body):
            out.append(chr(int(body[i + 2:i + 4], 16)))
            i += 4
        elif esc == "u" and i + 5 < len(body):
            out.append(chr(int(body[i + 2:i + 6], 16)))
            i += 6
        elif esc == "U" and i + 9 < len(body):
            out.append(chr(int(body[i + 2:i + 10], 16)))
            i += 10
        elif esc.isdigit() and i + 3 < len(body):
            out.append(chr(int(body[i + 1:i + 4], 8)))
            i += 4
        else:
            raise ValueError(f"unsupported escape in {lit!r}")
    return "".join(out)


def skip_ws(text, i):
    while i < len(text) and text[i] in " \t\r\n":
        i += 1
    return i


def parse_expr(text, i):
    """Parse one Go expression at i and return (source, end), or None.

    Handles a double-quoted string, a raw string, an identifier, and calls
    wrapping any of those (zeroWidthJoin("..."), tagEncode(...)); those cover
    every payload and `want` shape the corpus uses. Anything else — selectors,
    multi-argument calls — is not an entry this gate can pin, which makes the
    entry invisible on that side and therefore flagged, never silently
    accepted.
    """
    start = i = skip_ws(text, i)
    if i >= len(text):
        return None
    ch = text[i]
    if ch == '"':
        j = i + 1
        while j < len(text):
            if text[j] == "\\":
                j += 2
                continue
            if text[j] == '"':
                return text[start:j + 1], j + 1
            if text[j] == "\n":
                return None
            j += 1
        return None
    if ch == "`":
        j = text.find("`", i + 1)
        return (text[start:j + 1], j + 1) if j >= 0 else None
    if ch.isalpha() or ch == "_":
        j = i
        while j < len(text) and (text[j].isalnum() or text[j] == "_"):
            j += 1
        k = skip_ws(text, j)
        if k < len(text) and text[k] == "(":
            inner = parse_expr(text, k + 1)
            if inner is None:
                return None
            end = skip_ws(text, inner[1])
            if end < len(text) and text[end] == ")":
                return text[start:end + 1], end + 1
            return None
        return text[start:j], j
    return None


def corpus_entries(text):
    """Map each corpus case id to (category, technique, payload) source text.

    The `want` field is parsed to validate the entry shape and then dropped:
    it is the ratchet's repair lever and is exempt by design. The second
    return value is the set of ids that appear twice with different fields.
    """
    entries, duplicates = {}, set()
    for m in ENTRY_PREFIX.finditer(text):
        payload = parse_expr(text, m.end())
        if payload is None:
            continue
        comma = COMMA.match(text, payload[1])
        if not comma:
            continue
        want = parse_expr(text, comma.end())
        if want is None:
            continue
        end = skip_ws(text, want[1])
        if end >= len(text) or text[end] != "}":
            continue
        cid = unquote(m.group(1))
        fields = (m.group(2), m.group(3), payload[0])
        if cid in entries and entries[cid] != fields:
            duplicates.add(cid)
        entries[cid] = fields
    return entries, duplicates


def helper_sources(text, entries):
    """Map each function a payload calls to its defining source, or None.

    Only functions the file itself defines are pinned; a payload calling
    package code is covered by the payload source itself.
    """
    names = set()
    for fields in entries.values():
        call = re.fullmatch(r"(\w+)\(.+\)", fields[2], re.DOTALL)
        if call:
            names.add(call.group(1))
    out = {}
    for name in sorted(names):
        fn = re.search(rf"(?ms)^func {name}\(.*?^\}}", text)
        out[name] = fn.group(0) if fn else None
    return out


def compare(base_text, head_text):
    """Return the list of problems with HEAD's corpus against the merge base's."""
    problems = []
    base_entries, base_dups = corpus_entries(base_text)
    head_entries, head_dups = corpus_entries(head_text)
    for side, dups in (("merge base", base_dups), ("HEAD", head_dups)):
        for cid in sorted(dups):
            problems.append(
                f"case id {cid} appears twice with different fields at {side}"
            )
    for cid in sorted(base_entries):
        if cid not in head_entries:
            problems.append(
                f"case {cid} is missing at HEAD: it was in the corpus at the merge base. "
                f"Cases are never deleted ({ISSUE}); if one must really go, a maintainer "
                "removes it on the base branch, not in a PR."
            )
            continue
        changed = [
            name
            for name, was, now in zip(
                ("category", "technique", "payload"), base_entries[cid], head_entries[cid]
            )
            if was != now
        ]
        if changed:
            problems.append(
                f"case {cid} was reworded at HEAD (changed: {', '.join(changed)}). "
                f"Cases are never reworded ({ISSUE}): narrow or extend the rule instead, "
                "or add a new case. Correcting `want` on a repair branch is the exempt "
                "lever and passes here."
            )
    base_helpers = helper_sources(base_text, base_entries)
    head_helpers = helper_sources(head_text, head_entries)
    for name, src in base_helpers.items():
        if src is None:
            continue
        if head_helpers.get(name) not in (None, src):
            problems.append(
                f"payload helper {name}() was reworded at HEAD; it computes the payload "
                "of every case that calls it, so this counts as rewording those cases"
            )
    return problems


def git(*args):
    return subprocess.run(
        ["git", *args], check=True, capture_output=True, text=True, encoding="utf-8"
    ).stdout


def blob_at(rev, path):
    """File content at rev, or None when the path does not exist there."""
    p = subprocess.run(
        ["git", "show", f"{rev}:{path}"], capture_output=True, text=True, encoding="utf-8"
    )
    return p.stdout if p.returncode == 0 else None


def main(argv):
    if len(argv) not in (2, 3):
        sys.exit(__doc__)
    base, head = argv[1], argv[2] if len(argv) == 3 else "HEAD"
    merge_base = git("merge-base", base, head).strip()
    base_text = blob_at(merge_base, CORPUS_FILE)
    if base_text is None:
        print(f"OK: {CORPUS_FILE} does not exist at the merge base — nothing to compare.")
        return 0
    head_text = blob_at(head, CORPUS_FILE)
    if head_text is None:
        print(
            f"::error file={CORPUS_FILE}::{CORPUS_FILE} exists at the merge base but was "
            "deleted at HEAD; the corpus only shrinks by deleting the file. If the corpus "
            "moved, update .github/scripts/redteam-corpus-pin.py in the same change."
        )
        return 1
    problems = compare(base_text, head_text)
    if not problems:
        count = len(corpus_entries(base_text)[0])
        print(f"OK: all {count} merge-base cases are present and unchanged at HEAD.")
        return 0
    for problem in problems:
        print(f"::error file={CORPUS_FILE}::{problem}")
    print(
        f"\nThe red-team corpus is a ratchet, not a snapshot: deleting or rewording a "
        f"case fails here ({ISSUE})."
    )
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
