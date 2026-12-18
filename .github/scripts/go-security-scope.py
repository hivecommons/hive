#!/usr/bin/env python3
"""Which Go Security Analysis scan jobs can a pull request diff change?

Usage (one `status<TAB>path` per line on stdin, status as in the GitHub pull
request files API: added, modified, removed, renamed, ...):
  go-security-scope.py

Prints one `<job>=run` or `<job>=skip` line for each of govulncheck, gosec,
golangci-lint, notice-drift and action-pins. `run` is the fail-closed default:
a job skips only when EVERY changed path is provably outside its inputs, and
an empty or unreadable list runs everything.

Inputs per job:
  govulncheck, notice-drift  everything except the paths below, and except
                             *_test.go (govulncheck scans without -test).
  gosec, golangci-lint       everything except the paths below (tests are in
                             scope for both).
  action-pins                .github/workflows, .github/actions, .github/scripts
                             and the action-pins scripts under src/scripts.
Paths that never reach a Go scan: changelog, docs, markdown, src/docs, .claude,
runner provisioning, workflows other than this one, and MODIFIED (not added,
removed or renamed, since a missing file can break a go:embed pattern) static
assets under src/pkg.
"""
import re
import sys

JOBS = ("govulncheck", "gosec", "golangci-lint", "notice-drift", "action-pins")
ASSET = re.compile(r"\.(js|jsx|css|html|svg|png|json|md|txt|yaml|yml|ttf|woff2?)$")
WORKFLOWS = ".github/workflows/"


def non_scan(path):
    if path.startswith(("changelog.d/", "docs/", "src/docs/", ".claude/", "src/deploy/ci-runners/lke/")) or path == "CHANGELOG.md":
        return True
    return path.endswith(".md") and not path.startswith("src/")


def other_workflow(path):
    name = path[len(WORKFLOWS):]
    return path.startswith(WORKFLOWS) and "/" not in name and "go-security" not in name


def needs_go_scan(job, status, path):
    if non_scan(path) or other_workflow(path):
        return False
    if path.startswith("src/pkg/") and status == "modified" and ASSET.search(path):
        return False
    if path.endswith("_test.go") and job in ("govulncheck", "notice-drift"):
        return False
    return True


def needs_pins(path):
    return path.startswith((WORKFLOWS, ".github/actions/", ".github/scripts/")) or re.match(r"src/scripts/[^/]*action-pins[^/]*$", path) is not None


def main():
    rows = []
    for line in sys.stdin.read().splitlines():
        if not line.strip():
            continue
        status, _, path = line.partition("\t")
        if not path.strip():
            rows = []
            break
        rows.append((status.strip(), path.strip()))
    for job in JOBS:
        if not rows:
            run = True
        elif job == "action-pins":
            run = any(needs_pins(p) for _, p in rows)
        else:
            run = any(needs_go_scan(job, s, p) for s, p in rows)
        print(f"{job}={'run' if run else 'skip'}")


if __name__ == "__main__":
    main()
