#!/usr/bin/env python3
"""Compare a repo's evidence snapshot with its advisory warning budget.

Usage: python3 .github/scripts/check-warning-budget.py SNAPSHOT [BASELINE]
The snapshot is the existing complexity snapshot JSON, produced with static
analysis enabled. The baseline is an explicitly reviewed JSON object with
"repo" and "warnings_by_tool" fields; counts are absolute, not per KLOC.
An omitted analyzer is unknown, not zero. This check never gates CI.
"""

import json
import sys
from pathlib import Path

BASELINE = Path(__file__).resolve().parent.parent / "warning-budget.json"
TOOLS = {"go vet", "staticcheck"}


def load(path):
    with open(path, encoding="utf-8") as stream:
        return json.load(stream)


def counts(value, label):
    if not isinstance(value, dict):
        raise ValueError(f"{label} must be an object")
    for tool, count in value.items():
        if tool not in TOOLS or type(count) is not int or count < 0:
            raise ValueError(f"invalid {label} entry: {tool!r}: {count!r}")
    return value


def report(snapshot, baseline):
    if not isinstance(snapshot, dict) or not isinstance(baseline, dict):
        raise ValueError("snapshot and baseline must be objects")
    repo = baseline.get("repo")
    if not isinstance(repo, str) or not repo or snapshot.get("repo") != repo:
        raise ValueError("snapshot repo does not match baseline repo")
    budget = counts(baseline.get("warnings_by_tool"), "budget")
    current = counts(snapshot.get("static_warnings_by_tool", {}), "snapshot")
    for tool in sorted(budget.keys() | current.keys()):
        if tool not in current:
            print(f"::warning::{tool}: no snapshot count; analyzer may not have run")
        elif tool not in budget:
            print(f"::warning::{tool}: {current[tool]} warnings; no baseline recorded")
        elif current[tool] > budget[tool]:
            print(f"::warning::{tool}: warnings rose from {budget[tool]} to {current[tool]} (+{current[tool] - budget[tool]})")
        else:
            print(f"{tool}: {current[tool]} warnings (baseline {budget[tool]})")
    if not current:
        print("::warning::no analyzer counts in snapshot; no comparison made")


def main():
    try:
        if len(sys.argv) not in (2, 3):
            raise ValueError("usage: check-warning-budget.py SNAPSHOT [BASELINE]")
        report(load(sys.argv[1]), load(sys.argv[2] if len(sys.argv) == 3 else BASELINE))
    except (OSError, ValueError, TypeError) as error:
        print(f"::warning::warning-budget comparison unavailable: {error}")


if __name__ == "__main__":
    main()
