#!/usr/bin/env python3
"""Can a pull request diff change the multi-arch image builds in docker.yml?

Usage (changed paths on stdin, one per line, run from a checkout of the PR
merge ref at the repo root; DIFF_PATCHES names a JSON-lines file of
{"filename","patch"} objects from the pull request files API):
  docker-multiarch-needed.py

The patch of every Go file is scanned as well as its current content, so a diff
that REMOVES a build constraint is caught. A Go file without a patch (too large
for the API) is `needed`.

Prints `skip` or `needed`; `needed` is the fail-closed default for every error
path. docker.yml's pull_request builds exist to prove the image recipe on both
release architectures. v2-ci.yml's `docker` and `overlayfs-exec-guard` jobs
already build the same Dockerfiles on amd64 for every code diff, and push runs
still build and publish every image after merge. So the extra per-PR value is
only what differs between architectures or between recipes, and a diff skips
only when EVERY changed path is one of
  * a path no image build reads (docker-affected-images.py non_code), or
  * a Go test file, or
  * a Go source file with no architecture or OS dependence: no `_<arch>` or
    `_<os>` filename suffix, no build constraint, no cgo, no unsafe, no assembly
    hooks and no GOARCH/GOOS reference, or
  * a static asset under src/pkg (the same bytes on both architectures).
A Dockerfile, go.mod, go.sum, go.work, bin/, config/, a workflow or script that
builds images, a file that cannot be read, or anything else is `needed`.
"""
import importlib.util
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("dai", os.path.join(HERE, "docker-affected-images.py"))
dai = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dai)

ARCHES = "386|amd64|arm|arm64|loong64|mips|mipsle|mips64|mips64le|ppc64|ppc64le|riscv64|s390x|wasm"
OSES = "linux|darwin|windows|freebsd|openbsd|netbsd|solaris|plan9|aix|android|ios|js|illumos|dragonfly|unix"
SUFFIX = re.compile(rf"_({OSES}|{ARCHES})(_({ARCHES}))?(_test)?\.go$")
MARKERS = re.compile(r"^\s*//\s*(go:build|\+build)\b|import\s+\"C\"|\"unsafe\"|\bGOARCH\b|\bGOOS\b|\bruntime\.GOARCH\b|go:linkname|go:noescape", re.M)
ASSET = re.compile(r"\.(js|jsx|css|html|svg|png|json|md|txt|yaml|yml|ttf|woff2?)$")


def load_patches():
    out = {}
    try:
        with open(os.environ.get("DIFF_PATCHES", ""), encoding="utf-8") as f:
            for line in f:
                if line.strip():
                    o = json.loads(line)
                    out[o["filename"]] = o.get("patch")
    except (OSError, ValueError, KeyError):
        return {}
    return out


PATCHES = load_patches()


def patch_clean(path):
    patch = PATCHES.get(path)
    if not patch:
        return False
    changed = "\n".join(l[1:] for l in patch.splitlines() if l[:1] in "+-" and l[:3] not in ("+++", "---"))
    return MARKERS.search(changed) is None


def arch_neutral_go(path):
    if SUFFIX.search(path):
        return False
    if not patch_clean(path):
        return False
    if path.endswith("_test.go"):
        return True
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            return MARKERS.search(f.read()) is None
    except OSError:
        return False


def safe(path):
    if dai.non_code(path):
        return True
    if path.startswith("src/") and path.endswith(".go") and "/testdata/" not in path:
        return arch_neutral_go(path)
    return path.startswith("src/pkg/") and ASSET.search(path) is not None and "/testdata/" not in path


def main():
    changed = [p.strip() for p in sys.stdin.read().splitlines() if p.strip()]
    print("skip" if changed and all(safe(p) for p in changed) else "needed")


if __name__ == "__main__":
    try:
        main()
    except Exception:
        print("needed")
