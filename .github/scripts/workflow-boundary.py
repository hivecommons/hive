#!/usr/bin/env python3
"""Keep a change to one workflow from reaching the engine or another workflow.

Every workflow runs on the same engine, so two kinds of pull request have to
say what they do:

  - one that changes a workflow's files together with the engine's, or with
    another workflow's;
  - one that changes the pinned behaviour (a golden file) of a workflow.

It says so with a commit trailer naming each workflow it means to change:

    Workflow-Change: hive-default

A pull request that touches the engine alone passes: the conformance tests
fail it if any workflow's behaviour moved, and the golden file that would make
them pass again needs the trailer.

Usage: workflow-boundary.py BASE [HEAD]   (compares HEAD with their merge base)
"""
import json
import pathlib
import re
import subprocess
import sys

MANIFEST = pathlib.Path(__file__).resolve().parent.parent / "workflow-boundary.json"
TRAILER = "Workflow-Change"
GOLDEN = re.compile(r"\.golden(\.json)?$")
ADDED = "A"


def matcher(pattern):
    """Compile a manifest pattern: ** is any depth, * one path segment."""
    parts = re.split(r"(\*\*|\*)", pattern)
    glob = {"**": ".*", "*": "[^/]*"}
    return re.compile("".join(glob.get(p, re.escape(p)) for p in parts) + r"\Z")


def owner_of(path, manifest):
    """The workflow path belongs to, "core", or None."""
    if path.endswith("_test.go"):
        return None
    for name, patterns in manifest["workflows"].items():
        if any(matcher(p).match(path) for p in patterns):
            return name
    return "core" if any(matcher(p).match(path) for p in manifest["core"]) else None


def undeclared(changes, declared, manifest):
    """Map each workflow the change must name, and does not, to its files.

    changes is a list of (status, path); declared the workflows named by the
    commits' trailers. A new golden file pins a workflow and moves nothing.
    """
    owners = {}
    for status, path in changes:
        if status == ADDED and GOLDEN.search(path):
            continue
        owner = owner_of(path, manifest)
        if owner:
            owners.setdefault(owner, []).append(path)
    mixed = len(owners) > 1
    out = {}
    for name, files in owners.items():
        if name == "core" or name in declared:
            continue
        moved = [p for p in files if mixed or GOLDEN.search(p)]
        if moved:
            out[name] = moved
    return out


def git(*args):
    return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout


def main(argv):
    if len(argv) not in (2, 3):
        sys.exit(__doc__)
    base, head = argv[1], argv[2] if len(argv) == 3 else "HEAD"
    manifest = json.loads(MANIFEST.read_text())
    # --no-renames: a moved file is a removal from one side and an addition to
    # the other, and both sides count.
    diff = git("diff", "--name-status", "--no-renames", f"{base}...{head}")
    changes = [tuple(line.split("\t", 1)) for line in diff.splitlines()]
    trailers = git("log", f"--format=%(trailers:key={TRAILER},valueonly)", f"{base}..{head}")
    declared = {name.strip() for name in re.split(r"[,\n]", trailers) if name.strip()}
    missing = undeclared(changes, declared, manifest)
    if not missing:
        print("OK: no workflow is changed without being named.")
        return 0
    for name, files in missing.items():
        for path in files:
            print(f"::error file={path}::This changes workflow {name} together with the shared engine or another workflow, or changes its pinned behaviour.")
    print(f"\nIf that is meant, name what changes in a commit trailer:\n\n    {TRAILER}: {', '.join(missing)}\n")
    print("If it is not, keep the change to the one workflow's own files. See src/docs/workflows/isolation.md.")
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
