#!/usr/bin/env python3
"""Which CI image builds can a pull request diff change?

Usage (changed paths on stdin, one per line, run from the repo root):
  docker-affected-images.py

Prints one line: `all`, `none`, or a sorted space-separated subset of
`hive hub contributor mx`. `all` is the answer for anything this script
cannot prove irrelevant: it is the fail-closed default for every error path.

An image is unaffected only when EVERY changed path is one of
  * a path in the non-code allowlist (changelog.d, CHANGELOG.md, docs, root
    markdown; same list as non-code-diff.sh), or a path no image build reads:
    src/docs/ (no Dockerfile copies it and no go:embed can reach it),
    .claude/, and workflow files that do not build, call or publish images, or
  * a Go test file (`*_test.go`, never compiled into an image), or
  * a non-test .go file under src/ whose package is not in the dependency
    closure of the `go build` targets of that image's Dockerfile.
Any other path (a Dockerfile, go.mod, go.sum, bin/, an embedded asset, a
workflow, this script) selects `all`. The closure is computed from import
statements over ALL .go files, ignoring build tags, so it can only be larger
than the real one. Dockerfile build targets are parsed from the Dockerfile
itself; a `go` statement whose target cannot be read selects `all`.
"""
import os
import re
import sys

IMAGES = {
    "hive": "src/Dockerfile",
    "hub": "src/Dockerfile.hub",
    "contributor": "src/Dockerfile.contributor",
    "mx": "src/Dockerfile.mx",
}
MODULES = {"src": "github.com/hivecommons/hive", "src/crux": "github.com/hivecommons/hive/crux"}


def fail_closed(msg):
    print(f"docker-affected-images: {msg}; building everything", file=sys.stderr)
    print("all")
    sys.exit(0)


# Workflow files that can change what a CI image build does: the image
# workflows themselves, the v2 CI wrapper that builds them, and anything that
# calls or publishes them. Every other workflow file is read by no Dockerfile
# and no image build step.
IMAGE_WORKFLOW_MARKERS = ("docker", "v2-ci", "integration", "release", "publish")


def non_code(path):
    if path.startswith(("changelog.d/", "docs/", "src/deploy/ci-runners/lke/", "src/docs/", ".claude/")) or path == "CHANGELOG.md":
        return True
    if path.startswith(".github/workflows/") and path.endswith(".yml") and "/" not in path[len(".github/workflows/"):]:
        return not any(m in path for m in IMAGE_WORKFLOW_MARKERS)
    return path.endswith(".md") and "/" not in path


def module_of(dirpath):
    best = None
    for root in MODULES:
        if dirpath == root or dirpath.startswith(root + "/"):
            if best is None or len(root) > len(best):
                best = root
    return best


def import_to_dir(imp):
    best = None
    for root, mod in MODULES.items():
        if imp == mod or imp.startswith(mod + "/"):
            if best is None or len(mod) > len(MODULES[best]):
                best = root
    if best is None:
        return None
    return (best + imp[len(MODULES[best]):]).rstrip("/")


IMPORT_BLOCK = re.compile(r"^\s*import\s*\((.*?)^\s*\)", re.S | re.M)
IMPORT_LINE = re.compile(r'^\s*import\s+(?:[\w.]+\s+)?"([^"]+)"', re.M)
QUOTED = re.compile(r'"([^"]+)"')


def parse_imports(text):
    out = set()
    for block in IMPORT_BLOCK.findall(text):
        for line in block.splitlines():
            m = QUOTED.search(line.split("//")[0])
            if m:
                out.add(m.group(1))
    for m in IMPORT_LINE.finditer(text):
        out.add(m.group(1))
    return out


def build_graph():
    graph = {}
    for root in MODULES:
        for dp, dns, fns in os.walk(root):
            dp = dp.replace(os.sep, "/")
            dns[:] = [d for d in dns if d not in ("testdata", "node_modules") and not d.startswith(".")]
            if dp != root and os.path.exists(os.path.join(dp, "go.mod")):
                dns[:] = []
                continue
            for fn in fns:
                if not fn.endswith(".go") or fn.endswith("_test.go"):
                    continue
                with open(os.path.join(dp, fn), encoding="utf-8", errors="replace") as f:
                    imps = parse_imports(f.read())
                deps = graph.setdefault(dp, set())
                for i in imps:
                    d = import_to_dir(i)
                    if d:
                        deps.add(d)
    return graph


def dockerfile_targets(path):
    with open(path, encoding="utf-8") as f:
        lines = f.read().splitlines()
    stmts, buf = [], ""
    for ln in lines:
        if ln.lstrip().startswith("#"):
            continue
        if ln.rstrip().endswith("\\"):
            buf += ln.rstrip()[:-1] + " "
        else:
            stmts.append(buf + ln)
            buf = ""
    targets = []
    for stmt in stmts:
        for part in re.split(r"&&|;|\|\|", stmt):
            m = re.search(r"\bgo\s+(build|install|run|test|generate|vet|list)\b(.*)$", part)
            if not m:
                continue
            args = [a for a in m.group(2).split() if not a.startswith("-")]
            cand = [a for a in args if a.startswith("./")]
            if not cand:
                # `go install pkg@version` (or a loop variable holding one)
                # fetches an external tool; it reads no repo package.
                if m.group(1) == "install":
                    continue
                return None
            targets.append(cand[-1])
    return targets


def closure(graph, mains):
    seen, stack = set(), list(mains)
    while stack:
        d = stack.pop()
        if d in seen:
            continue
        seen.add(d)
        stack.extend(graph.get(d, ()))
    return seen


def main():
    changed = [p.strip() for p in sys.stdin.read().splitlines() if p.strip()]
    if not changed:
        fail_closed("empty changed-file list")
    go_dirs = set()
    for p in changed:
        if non_code(p):
            continue
        if p.startswith("src/") and p.endswith(".go") and "/testdata/" not in p and module_of(os.path.dirname(p)):
            if not p.endswith("_test.go"):
                go_dirs.add(os.path.dirname(p))
            continue
        fail_closed(f"{p} can reach an image")
    if not go_dirs:
        print("none")
        return
    try:
        graph = build_graph()
    except OSError as e:
        fail_closed(f"cannot read the source tree: {e}")
    hit = set()
    for image, dockerfile in IMAGES.items():
        try:
            targets = dockerfile_targets(dockerfile)
        except OSError as e:
            fail_closed(f"cannot read {dockerfile}: {e}")
        if not targets:
            fail_closed(f"no readable go build target in {dockerfile}")
        mains = []
        for t in targets:
            d = os.path.normpath(os.path.join("src", t)).replace(os.sep, "/")
            if d not in graph:
                fail_closed(f"{dockerfile} target {t} is not a package directory")
            mains.append(d)
        if go_dirs & closure(graph, mains):
            hit.add(image)
    print(" ".join(sorted(hit)) if hit else "none")


if __name__ == "__main__":
    main()
