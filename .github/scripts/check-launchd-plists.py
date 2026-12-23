#!/usr/bin/env python3
"""Validate the macOS launchd example plists.

Closes the launchd half of the install-path blind spot (#26050; the systemd
half is #26016). Nothing in CI read any file under launchd/, so
com.hive.plist.example kept exec'ing bin/agent-supervisor.sh long after the
rename to bin/supervisor.sh — a legacy name install.sh actively deletes from
prior installs, which meant the example told operators to run a file the
installer removes, failing on every launchd start with the error visible only
in supervisor.err.

Two checks per launchd/*.plist.example, either of which would have flagged
that rename the day it happened:

  1. The file parses as an XML plist (Python plistlib, so a plain ubuntu
     runner is enough — no plutil or macOS runner needed), and is a dict
     carrying the keys a LaunchAgent is useless without (Label,
     ProgramArguments as an array of strings).
  2. Every repository-relative path the plist references — in
     ProgramArguments, other values, or the instructional header comment —
     exists in the repository. Two shapes count: a relative path that starts
     at a repo root (``bin/supervisor.sh``, ``launchd/com.hive.plist.example``,
     ``examples/worker.sh.example``), and an absolute path under the documented
     ``~/hive`` checkout (``/Users/YOURUSER/hive/bin/supervisor.sh``). Anything
     else — system paths such as ``/bin/bash`` and ``/opt/homebrew/bin/bash``,
     user-owned paths such as ``~/.config/hive/agent.env``, a project's own
     ``worker.sh``, log and err files — is deliberately ignored.

Runs from the repository root (or pass the root as the only argument).
Exits 0 when every plist passes, 1 with one line per failure otherwise.
"""

import plistlib
import re
import sys
from pathlib import Path

# Top-level repository locations a plist may reference. A relative path is
# checked only when it starts with one of these; an absolute path only when
# it sits under the ~/hive checkout AND continues with one of these.
REPO_ROOTS = (
    "bin/",
    "docs/",
    "examples/",
    "githooks/",
    "launchd/",
    "scripts/",
    "src/",
    "systemd/",
)

# The checkout location the plist headers document (replace /Users/YOURUSER,
# repo cloned to ~/hive). Used to tell ~/hive/bin/supervisor.sh (repo file)
# from /opt/homebrew/bin/bash and ~/.config/hive/agent.env (not repo files).
CHECKOUT_ANCHOR = "/hive/"

# Path-shaped tokens, with the leading slash captured so absolute and
# relative references can be told apart. Colon-separated PATH values split
# naturally because ':' is not a path character here.
PATH_TOKEN = re.compile(r"/?(?:[\w.-]+/)+[\w.-]+")

# A LaunchAgent without these keys launches nothing; catch a plist that is
# valid XML but structurally gutted.
REQUIRED_KEYS = ("Label", "ProgramArguments")


def repo_relative(token):
    """Return the repo-relative path a token refers to, or None to skip.

    '/Users/YOURUSER/hive/bin/supervisor.sh' -> 'bin/supervisor.sh';
    '/bin/bash' and 'Users/YOURUSER/.config/hive/agent.env' (matched without
    the leading slash) -> None.
    """
    if token.startswith("/"):
        idx = token.find(CHECKOUT_ANCHOR)
        if idx < 0:
            return None
        tail = token[idx + len(CHECKOUT_ANCHOR):]
        return tail if tail.startswith(REPO_ROOTS) else None
    return token if token.startswith(REPO_ROOTS) else None


def check_plist(path, root):
    """Validate one plist example; return a list of failure strings."""
    failures = []
    raw = path.read_text(encoding="utf-8")

    # 1. Well-formed XML plist with the keys a LaunchAgent needs. plistlib
    #    accepts the DOCTYPE and the leading comment block.
    try:
        with path.open("rb") as fh:
            doc = plistlib.load(fh)
    except Exception as exc:  # noqa: BLE001 - any parse error is the finding
        return [f"does not parse as an XML plist: {exc}"]
    if not isinstance(doc, dict):
        return ["plist root is not a dict"]
    for key in REQUIRED_KEYS:
        if key not in doc:
            failures.append(f"missing required key {key}")
    args = doc.get("ProgramArguments")
    if args is not None and (not isinstance(args, list)
                             or not all(isinstance(a, str) for a in args)):
        failures.append("ProgramArguments is not an array of strings")

    # 2. Every repo-relative path referenced anywhere in the file — comment
    #    header included, which is where the install instructions live —
    #    must exist in the tree. This is the check that would have caught
    #    the plist exec'ing bin/agent-supervisor.sh after the rename.
    for token in sorted(set(PATH_TOKEN.findall(raw))):
        rel = repo_relative(token)
        if rel is None:
            continue
        if not (root / rel).exists():
            failures.append(
                f"references {rel}, which does not exist in the repository "
                f"(from {token!r})"
            )
    return failures


def main(argv):
    root = Path(argv[1]).resolve() if len(argv) > 1 else Path.cwd().resolve()
    plists = sorted((root / "launchd").glob("*.plist.example"))
    if not plists:
        print("no launchd/*.plist.example files found under", root,
              file=sys.stderr)
        return 1

    failed = False
    for path in plists:
        failures = check_plist(path, root)
        if failures:
            failed = True
            for failure in failures:
                print(f"FAIL {path.relative_to(root)}: {failure}")
        else:
            print(f"ok   {path.relative_to(root)}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
