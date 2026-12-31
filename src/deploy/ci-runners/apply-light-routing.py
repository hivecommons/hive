#!/usr/bin/env python3
"""Move light jobs from the heavy runner pool to HIVE_LIGHT_RUNNER_LABELS.

Replaces vars.HIVE_RUNNER_LABELS with vars.HIVE_LIGHT_RUNNER_LABELS in the
runs-on line of the named jobs. Fork guards, HIVE_HOSTED_TO_POOL switches and
the ubuntu-latest fallback stay as they are. Idempotent.

    python3 src/deploy/ci-runners/apply-light-routing.py \\
        .github/workflows/docs-link-check.yml:link-check
"""
import re
import sys

HEAVY = "vars.HIVE_RUNNER_LABELS"
LIGHT = "vars.HIVE_LIGHT_RUNNER_LABELS"
JOB = re.compile(r"^  ([\w-]+):\s*(#.*)?$")


def move(path, wanted):
    with open(path, encoding="utf-8") as handle:
        lines = handle.read().splitlines(keepends=True)
    in_jobs, job, state = False, None, "no pool runs-on line found"
    for index, line in enumerate(lines):
        if re.match(r"^\S", line) and not line.startswith("#"):
            in_jobs, job = line.startswith("jobs:"), None
        elif in_jobs and JOB.match(line):
            job = JOB.match(line).group(1)
        elif job == wanted and line.startswith("    runs-on:"):
            if "HIVE_RUNNER_OKE_SHARE" in line:
                state = "uses the pool split, so it is not a light job"
            elif HEAVY in line:
                lines[index] = line.replace(HEAVY, LIGHT)
                state = "moved"
            elif LIGHT in line:
                state = "already light"
    if state == "moved":
        with open(path, "w", encoding="utf-8") as handle:
            handle.write("".join(lines))
    print(f"{path}:{wanted}: {state}")
    return state in ("moved", "already light")


if __name__ == "__main__":
    targets = [arg.rsplit(":", 1) for arg in sys.argv[1:]]
    if not targets or any(len(target) != 2 for target in targets):
        sys.exit(__doc__)
    sys.exit(0 if all([move(*target) for target in targets]) else 1)
