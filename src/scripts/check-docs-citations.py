#!/usr/bin/env python3
"""check-docs-citations.py — verify repo file:line citations in src/docs/.

The docs contain many inline source citations such as `src/pkg/foo.go:123`,
`pkg/foo.go:123-130`, or `.github/workflows/docker.yml:85,280`. This checker
keeps those citations from drifting silently: every repo-local citation it can
resolve must point at an existing file and every referenced line/range must be
inside that file. It deliberately ignores URLs, fenced code blocks, and
unresolvable basename-only references that commonly point at external modules or
example issue titles.

Usage: src/scripts/check-docs-citations.py [--fix] [docs-dir]
       (default docs-dir: src/docs)

Generic docs citations verify existence/range, plus a lightweight content
anchor when the citing line names a backticked symbol near the citation: after
it with a cue word (`where`, `contains`, ...), or directly before it as in
"`Foo` are in `pkg/x.go:10-20`" / "`Foo` (`pkg/x.go:10-20`)".

--fix first delegates api-reference.md and api-reference/*.md to check-api-reference-citations.sh
--fix (route-registration aware), then re-anchors drifted generic citations by
their backticked symbol anchors (#14713). A drifted citation is rewritten only
when the cited file is a .go file, the citing line carries at least one
backticked symbol anchor, and one of these places it:
  - Declaration: the FIRST anchor names exactly one top-level declaration in
    that file (`func X(`, `func (recv) X(`, `type X`, `const X`, `var X`), and
    every anchor appears inside that declaration's span. The new range starts
    at the declaration and ends at the first line by which every anchor has
    appeared.
  - Struct field: the only anchor is a bare name with no top-level declaration,
    and exactly one line declares it as a struct field. The new range is that
    line.
  - Bare-name call: the only anchor is a bare name with no top-level
    declaration that no line declares as a struct field, and exactly one line
    names it as a whole word outside a comment — or, when several lines call
    it, exactly one of them lies within CALL_SITE_WINDOW lines of the cited
    range. The new range is that line.
  - Qualified name or call: the only anchor is one such as `w.fleet` or
    `r.fleet.Restart(ctx, name)`, its last name has no top-level declaration,
    and exactly one line contains the anchor as written, outside a comment. The
    new range is that line.
Anything else is left untouched and still reported as DRIFT. A rewritten
citation always verifies clean under the checker, so a second --fix run is a
no-op. --fix exits non-zero while any drift remains.
"""
from __future__ import annotations

import argparse
import os
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path

SOURCE_EXTS = (
    "go", "sh", "py", "md", "yaml", "yml", "json", "toml", "mod", "sum",
    "ts", "tsx", "js", "jsx", "css", "html", "service", "container",
    "timer", "conf", "env", "txt",
)
REPO_LOCAL_PREFIXES = (
    ".github/", "bin/", "changelog.d/", "cmd/", "deploy/", "docs/", "pkg/",
    "scripts/", "src/", "test/",
)
CITATION_RE = re.compile(
    r"(?<![\w./@:-])"
    r"((?:\.github/|src/|docs/|bin/|changelog\.d/|[A-Za-z0-9_./-]+/)"
    r"[A-Za-z0-9_.-]+\.(?:" + "|".join(re.escape(ext) for ext in SOURCE_EXTS) + r"))"
    r":(\d+(?:[-–]\d+)?(?:,\d+(?:[-–]\d+)?)*)"
)
FENCE_RE = re.compile(r"^\s*(```|~~~)")
BACKTICK_RE = re.compile(r"`([^`\n]+)`")
ANCHOR_SLACK_LINES = 2
# A bare name that several lines call is re-placed on the only call within
# this many lines of the cited range (#28430). An in-tree copy and a pinned
# external module of the same source drift apart by the port lag (single-digit
# lines), while distinct call sites of one function sit much further apart,
# so a window well above the slack but well below that spacing heals the
# drift without guessing between neighbouring call sites; anything wider or
# closer to a second call stays DRIFT for a manual edit.
CALL_SITE_WINDOW = 10
# A backticked symbol that introduces the citation, e.g.
# ``Foo` are in `pkg/x.go:10-20``, ``Foo` (`pkg/x.go:10-20`)`` (#28471).
LEADING_ANCHOR_RE = re.compile(
    r"`([^`\n]+)`\s*(?:\(|(?:is|are|lives|live|defined|declared|implemented)?\s*(?:in|at|from|by)\s+(?:the\s+)?)\s*$",
    re.IGNORECASE,
)
ANCHOR_CUE_RE = re.compile(r"\b(descending|looping\s+until|where|contains?|containing|shows?)\b", re.IGNORECASE)


@dataclass(frozen=True)
class Citation:
    doc: Path
    line_no: int
    cited_path: str
    line_spec: str
    line: str
    match_end: int
    spec_start: int = -1
    match_start: int = -1


def parse_line_spec(spec: str) -> list[tuple[int, int]]:
    ranges: list[tuple[int, int]] = []
    for part in spec.replace("–", "-").split(","):
        if "-" in part:
            start_s, end_s = part.split("-", 1)
            start, end = int(start_s), int(end_s)
        else:
            start = end = int(part)
        ranges.append((start, end))
    return ranges


def is_probably_repo_local(path: str) -> bool:
    return path.startswith(REPO_LOCAL_PREFIXES) or "/" in path


def source_lines(path: Path) -> int:
    with path.open("r", encoding="utf-8", errors="ignore") as fh:
        return sum(1 for _ in fh)


def source_line_window(path: Path, ranges: list[tuple[int, int]], slack: int = ANCHOR_SLACK_LINES) -> str:
    if not ranges:
        return ""

    wanted: set[int] = set()
    with path.open("r", encoding="utf-8", errors="ignore") as fh:
        lines = fh.readlines()
    total = len(lines)
    for start, end in ranges:
        for line_no in range(max(1, start - slack), min(total, end + slack) + 1):
            wanted.add(line_no)
    return "\n".join(lines[line_no - 1] for line_no in sorted(wanted) if 1 <= line_no <= total)


def is_symbol_anchor(text: str) -> bool:
    token = text.strip()
    if not token:
        return False
    if "/" in token or "\\" in token:
        return False
    if CITATION_RE.search(token):
        return False
    if re.fullmatch(r":?\d+(?:[-–]\d+)?(?:,\d+(?:[-–]\d+)?)*", token):
        return False
    if re.search(r"\s", token) and ":" not in token and "(" not in token:
        return False
    return bool(re.search(r"[A-Za-z_][A-Za-z0-9_]*|[A-Za-z_][A-Za-z0-9_]*\s*:", token))


# `Foo`, `Foo(ctx)`, `pkg.Foo`, `Recv.Method`: a code symbol, optionally
# qualified, optionally with a call's argument list.
CODE_SYMBOL_RE = re.compile(r"((?:[A-Za-z_]\w*\.)*)([A-Za-z_]\w*)(?:\([^()]*\))?")


def is_code_symbol(token: str) -> bool:
    """True for a source identifier; False for header/value literals and config keys.

    An all-lowercase dotted name (`runs.triage.enabled`) is a YAML path. Source
    never spells it that way, so its absence from the range proves nothing.
    """
    match = CODE_SYMBOL_RE.fullmatch(token)
    if not match:
        return False
    return not (match.group(1) and "(" not in token and token == token.lower())


def anchor_in(anchor: str, text: str) -> bool:
    """Whether text names anchor, literally or by its unqualified identifier.

    Go declares `Runner.Step` as `func (r *Runner) Step(`, so a qualified or
    call-form anchor also matches on the bare name as a whole word.
    """
    if anchor in text:
        return True
    match = CODE_SYMBOL_RE.fullmatch(anchor)
    return bool(match and re.search(r"\b" + match.group(2) + r"\b", text))


def leading_anchor(line: str, match_start: int) -> list[str]:
    """Symbol directly introducing the citation (symbol-before-cite form)."""
    if match_start < 0:
        return []
    before = line[:match_start]
    if before.endswith("`"):
        before = before[:-1]
    match = LEADING_ANCHOR_RE.search(before[-160:])
    if not match:
        return []
    token = match.group(1).strip()
    return [token] if is_code_symbol(token) else []


def citation_anchors(line: str, match_end: int, match_start: int = -1) -> list[str]:
    # Support explicit explanatory anchors that follow the citation, e.g.
    # ``path/to/file.go:10-20`, where `SymbolName` appears``. Requiring a cue
    # word keeps older prose with many unrelated backticks in range-only mode.
    after = line[match_end:]
    if after.startswith("`"):
        after = after[1:]
    after = after[:240]
    if not ANCHOR_CUE_RE.search(after):
        return leading_anchor(line, match_start)

    anchors: list[str] = []
    for match in BACKTICK_RE.finditer(after):
        token = match.group(1).strip()
        if is_symbol_anchor(token) and token not in anchors:
            anchors.append(token)
    return anchors


class Resolver:
    def __init__(self, repo_root: Path, src_root: Path) -> None:
        self.repo_root = repo_root
        self.src_root = src_root
        self.crux_root = self._crux_module_root()
        self.files = [p for p in repo_root.rglob("*") if p.is_file() and ".git" not in p.parts]

    def _crux_module_root(self) -> Path | None:
        """Directory of the external Crux module, or None.

        Crux is consumed as github.com/hivecommons/crux (not a src/ subtree on
        this line), but docs still cite its source as src/crux/... or crux/...
        so the citation must resolve against the pinned module, not be dropped.

        Order: an explicit CRUX_SRC_DIR, then the .crux-src checkout the Docs
        Link Check workflow makes at src/go.mod's pinned commit (this job has
        no Go toolchain requirement), then the Go module cache.
        """
        for candidate in (
            Path(os.environ["CRUX_SRC_DIR"]) if os.environ.get("CRUX_SRC_DIR") else None,
            self.repo_root / ".crux-src",
        ):
            if candidate is not None and (candidate / "agent").is_dir():
                return candidate
        try:
            proc = subprocess.run(
                ["go", "list", "-m", "-f", "{{.Dir}}", "github.com/hivecommons/crux"],
                cwd=self.src_root, capture_output=True, text=True, timeout=60,
            )
        except (OSError, subprocess.SubprocessError):
            return None
        if proc.returncode != 0:
            return None
        root = Path(proc.stdout.strip())
        return root if root.is_dir() else None

    def resolve(self, cited: str, doc: Path) -> tuple[Path | None, str | None]:
        raw = Path(cited)
        for candidate in (self.repo_root / raw, self.src_root / raw, doc.parent / raw):
            if candidate.is_file():
                return candidate.resolve(), None

        # Crux citations point into the external module now.
        crux_rel: str | None = None
        for prefix in ("src/crux/", "crux/"):
            if cited.startswith(prefix):
                crux_rel = cited[len(prefix):]
                break
        if crux_rel and self.crux_root is not None:
            candidate = self.crux_root / crux_rel
            if candidate.is_file():
                return candidate.resolve(), None

        if "/" in cited:
            matches = [p for p in self.files if p.as_posix().endswith(cited)]
            if len(matches) == 1:
                return matches[0].resolve(), None
            if len(matches) > 1:
                return None, "ambiguous path suffix: " + ", ".join(m.as_posix() for m in matches[:5])
            return None, "file does not exist"

        # Basename-only references are often external package source references
        # or example issue-title text; skip them unless a future doc makes the
        # path explicit enough to resolve safely.
        return None, "unresolved basename-only reference (skipped)"


def iter_citations(docs_dir: Path) -> list[Citation]:
    citations: list[Citation] = []
    for doc in sorted(docs_dir.rglob("*.md")):
        in_fence = False
        with doc.open("r", encoding="utf-8", errors="ignore") as fh:
            for line_no, line in enumerate(fh, 1):
                if FENCE_RE.match(line):
                    in_fence = not in_fence
                    continue
                if in_fence:
                    continue
                for match in CITATION_RE.finditer(line):
                    cited_path = match.group(1)
                    if is_probably_repo_local(cited_path):
                        citations.append(
                            Citation(doc, line_no, cited_path, match.group(2), line, match.end(), match.start(2), match.start())
                        )
    return citations


DECL_OPEN_RE = re.compile(r"[{(\[,]\s*$")
DECL_CLOSE_RE = re.compile(r"^(\}|\)\s*$)")
LEADING_IDENT_RE = re.compile(r"^(?:[A-Za-z_][A-Za-z0-9_]*\.)*([A-Za-z_][A-Za-z0-9_]*)")


def anchor_identifier(anchor: str) -> str | None:
    # `Foo`, `Foo()`, `Foo(ctx)`, `pkg.Foo` and `Recv.Method` all name Foo/Method.
    match = LEADING_IDENT_RE.match(anchor.strip())
    return match.group(1) if match else None


def strip_go_line_comment(line: str) -> str:
    idx = line.find("//")
    return line if idx < 0 else line[:idx]


def go_declaration_spans(lines: list[str], name: str) -> list[tuple[int, int]]:
    """Return 1-based (start, end) spans of top-level Go declarations of name.

    Relies on gofmt layout: top-level declarations start at column 0 and a
    multi-line declaration closes with `}` or a lone `)` at column 0.
    """
    ident = re.escape(name)
    decl_re = re.compile(
        r"^(?:func\s+" + ident + r"\s*[\[(]"
        r"|func\s*\([^)]*\)\s*" + ident + r"\s*[\[(]"
        r"|(?:type|const|var)\s+" + ident + r"\b)"
    )
    spans: list[tuple[int, int]] = []
    for idx, line in enumerate(lines):
        if not decl_re.match(line):
            continue
        start = idx + 1
        end: int | None = start
        if DECL_OPEN_RE.search(strip_go_line_comment(line).rstrip()):
            end = None
            for j in range(idx + 1, len(lines)):
                if DECL_CLOSE_RE.match(lines[j]):
                    end = j + 1
                    break
        if end is None:
            # Unterminated declaration: record an unusable span so the caller
            # fails closed instead of guessing an end line.
            spans.append((start, 0))
        else:
            spans.append((start, end))
    return spans


def lone_anchor_line(
    lines: list[str], anchor: str, name: str, cited_start: int = 0
) -> int | None:
    """1-based line of the only struct field (bare name) or literal occurrence
    outside a comment (qualified name or call), or None if there is not exactly one.

    A bare name that no line declares as a struct field falls back to its call
    sites: the only whole-word occurrence outside a comment, or — when several
    lines call it — the only one within CALL_SITE_WINDOW lines of the cited
    range, so a citation drifted by a module pin's port lag re-places on the
    call site it named instead of staying DRIFT (#28430)."""
    if anchor == name:
        # gofmt indents the fields of a top-level struct by exactly one tab.
        field_re = re.compile(r"^\t(?:\w+,\s*)*" + re.escape(name) + r"(?:,\s*\w+)*\s+[\w*\[(]")
        hits = [n for n, line in enumerate(lines, 1) if field_re.match(line)]
        if hits:
            return hits[0] if len(hits) == 1 else None
        # Not a struct field: a call (or other reference) the docs name bare,
        # without the receiver it is made on.
        word_re = re.compile(r"\b" + re.escape(name) + r"\b")
        calls = [n for n, line in enumerate(lines, 1) if word_re.search(strip_go_line_comment(line))]
        if len(calls) == 1:
            return calls[0]
        near = [n for n in calls if abs(n - cited_start) <= CALL_SITE_WINDOW]
        return near[0] if len(near) == 1 else None
    hits = [n for n, line in enumerate(lines, 1) if anchor in strip_go_line_comment(line)]
    return hits[0] if len(hits) == 1 else None


def reanchor_go_citation(
    target: Path, anchors: list[str], cited_start: int = 0
) -> tuple[str | None, str]:
    """Compute a replacement line spec for a drifted citation, or explain why not."""
    if target.suffix != ".go":
        return None, "not a .go file"
    if not anchors:
        return None, "no backticked symbol anchor on the citing line"
    name = anchor_identifier(anchors[0])
    if not name:
        return None, f"first anchor {anchors[0]!r} is not an identifier"
    with target.open("r", encoding="utf-8", errors="ignore") as fh:
        lines = fh.readlines()
    spans = go_declaration_spans(lines, name)
    if not spans and len(anchors) == 1:
        lone = lone_anchor_line(lines, anchors[0].strip(), name, cited_start)
        if lone is not None:
            return f"{lone}", ""
        return None, (
            f"no top-level declaration of {name}, and no single struct field "
            f"or call site places {anchors[0]}"
        )
    if len(spans) != 1:
        return None, f"found {len(spans)} top-level declarations of {name}, need exactly 1"
    start, end = spans[0]
    if end < start:
        return None, f"cannot find the end of the {name} declaration"
    new_end = start
    for anchor in anchors:
        hit = next((n for n in range(start, end + 1) if anchor_in(anchor, lines[n - 1])), None)
        if hit is None:
            return None, f"anchor {anchor} is not inside the {name} declaration ({start}-{end})"
        new_end = max(new_end, hit)
    return (f"{start}" if new_end == start else f"{start}-{new_end}"), ""


def apply_spec_rewrites(rewrites: list[tuple[Citation, str]]) -> None:
    by_doc: dict[Path, list[tuple[Citation, str]]] = {}
    for citation, new_spec in rewrites:
        by_doc.setdefault(citation.doc, []).append((citation, new_spec))
    for doc, items in by_doc.items():
        lines = doc.read_text(encoding="utf-8").splitlines(keepends=True)
        # Rewrite right-to-left so earlier offsets on the same line stay valid.
        for citation, new_spec in sorted(items, key=lambda it: (it[0].line_no, it[0].spec_start), reverse=True):
            line = lines[citation.line_no - 1]
            s0 = citation.spec_start
            s1 = s0 + len(citation.line_spec)
            if line[s0:s1] != citation.line_spec:
                continue
            lines[citation.line_no - 1] = line[:s0] + new_spec + line[s1:]
        doc.write_text("".join(lines), encoding="utf-8")


def run_api_reference_fix(script_dir: Path, docs_dir: Path) -> int:
    api_doc = docs_dir / "api-reference.md"
    api_dir = docs_dir / "api-reference"
    checker = script_dir / "check-api-reference-citations.sh"
    if not api_doc.is_file() or not checker.is_file():
        return 0
    args = ["bash", str(checker), "--fix", str(api_doc)]
    if api_dir.is_dir():
        args.append(str(api_dir))
    return subprocess.call(args)


def verify_citations(
    docs_dir: Path, resolver: Resolver, repo_root: Path, report: bool
) -> tuple[int, int, int, list[tuple[Citation, Path]]]:
    checked = skipped = failed = 0
    drifted: list[tuple[Citation, Path]] = []
    for citation in iter_citations(docs_dir):
        target, error = resolver.resolve(citation.cited_path, citation.doc)
        display_doc = citation.doc.relative_to(repo_root) if citation.doc.is_relative_to(repo_root) else citation.doc
        if target is None:
            if error and error.startswith("unresolved basename-only"):
                skipped += 1
                continue
            if report:
                print(f"DRIFT {display_doc}:{citation.line_no} {citation.cited_path}:{citation.line_spec} ({error})", file=sys.stderr)
            failed += 1
            continue

        ranges = parse_line_spec(citation.line_spec)
        total_lines = source_lines(target)
        bad_ranges = []
        for start, end in ranges:
            if start < 1 or end < start or end > total_lines:
                bad_ranges.append((start, end))
        if bad_ranges:
            rel_target = target.relative_to(repo_root) if target.is_relative_to(repo_root) else target
            ranges = ", ".join(f"{s}" if s == e else f"{s}-{e}" for s, e in bad_ranges)
            if report:
                print(
                    f"DRIFT {display_doc}:{citation.line_no} {citation.cited_path}:{citation.line_spec} "
                    f"-> {rel_target} has {total_lines} lines; out of range: {ranges}",
                    file=sys.stderr,
                )
            failed += 1
            drifted.append((citation, target))
            continue

        anchors = citation_anchors(citation.line, citation.match_end, citation.match_start)
        if anchors:
            window = source_line_window(target, ranges)
            if not any(anchor_in(anchor, window) for anchor in anchors):
                rel_target = target.relative_to(repo_root) if target.is_relative_to(repo_root) else target
                if report:
                    print(
                        f"DRIFT {display_doc}:{citation.line_no} {citation.cited_path}:{citation.line_spec} "
                        f"-> {rel_target} lacks anchor(s) near cited range: {', '.join(anchors)}",
                        file=sys.stderr,
                    )
                failed += 1
                drifted.append((citation, target))
                continue
            checked += 1
        else:
            checked += 1

    return checked, skipped, failed, drifted


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description="Verify repo-local file:line citations in src/docs Markdown.")
    parser.add_argument("docs_dir", nargs="?", default=None)
    parser.add_argument("--fix", action="store_true", help="rewrite drifted citations that can be re-anchored safely (api-reference.md routes; Go declarations; a struct field, qualified name or call that exactly one line matches; a bare name placed by its only call site, or its only one near the cited range)")
    args = parser.parse_args(argv)

    script_dir = Path(__file__).resolve().parent
    src_root = script_dir.parent
    repo_root = src_root.parent
    docs_dir = Path(args.docs_dir) if args.docs_dir else src_root / "docs"
    if not docs_dir.is_absolute():
        docs_dir = (Path.cwd() / docs_dir).resolve()

    if not docs_dir.is_dir():
        print(f"cannot find docs directory at {docs_dir}", file=sys.stderr)
        return 2

    fix_rc = run_api_reference_fix(script_dir, docs_dir) if args.fix else 0

    resolver = Resolver(repo_root, src_root)
    if args.fix:
        _, _, _, drifted = verify_citations(docs_dir, resolver, repo_root, report=False)
        rewrites: list[tuple[Citation, str]] = []
        for citation, target in drifted:
            display_doc = citation.doc.relative_to(repo_root) if citation.doc.is_relative_to(repo_root) else citation.doc
            new_spec, reason = reanchor_go_citation(
                target,
                citation_anchors(citation.line, citation.match_end, citation.match_start),
                parse_line_spec(citation.line_spec)[0][0],
            )
            if new_spec is None or new_spec == citation.line_spec:
                print(
                    f"UNRESOLVED {display_doc}:{citation.line_no} {citation.cited_path}:{citation.line_spec} "
                    f"({reason or 'no better range'})",
                    file=sys.stderr,
                )
                continue
            rewrites.append((citation, new_spec))
            print(
                f"FIXED {display_doc}:{citation.line_no} "
                f"{citation.cited_path}:{citation.line_spec} => {citation.cited_path}:{new_spec}"
            )
        if rewrites:
            apply_spec_rewrites(rewrites)

    checked, skipped, failed, _ = verify_citations(docs_dir, resolver, repo_root, report=True)

    if failed == 0 and fix_rc == 0:
        msg = f"docs citations: {checked} repo-local file:line reference(s) verified"
        if skipped:
            msg += f" ({skipped} basename-only reference(s) skipped)"
        print(msg + ".")
        return 0

    print(f"docs citations: {failed} drifted citation(s); {checked} verified; {skipped} skipped.", file=sys.stderr)
    if not args.fix:
        print("Run: python3 src/scripts/check-docs-citations.py --fix", file=sys.stderr)
    return 1


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
