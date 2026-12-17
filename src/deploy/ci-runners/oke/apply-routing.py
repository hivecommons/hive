#!/usr/bin/env python3
"""Route a workflow's HIVE_RUNNER_LABELS jobs through the LKE/OKE split.

Rewrites every `fromJSON(vars.HIVE_RUNNER_LABELS || '["ubuntu-latest"]')` in
the given workflow files to the split expression below. Idempotent. Run it on
one workflow family at a time and let CI judge the result.

    python3 src/deploy/ci-runners/oke/apply-routing.py .github/workflows/v2-tests.yml
"""
import re
import sys

OLD = "fromJSON(vars.HIVE_RUNNER_LABELS || '[\"ubuntu-latest\"]')"

# github.run_id is the bucket: its last digit maps to 10..100, and a run goes
# to OKE when vars.HIVE_RUNNER_OKE_SHARE (a percent, multiples of 10) is at
# least that value. Every job of one run (and every rerun) lands on one pool.
BUCKET = " || ".join(
    f"endsWith(github.run_id, '{digit}') && {(digit + 1) * 10}" for digit in range(9)
) + " || 100"

NEW = (
    "fromJSON(vars.HIVE_RUNNER_LABELS_OKE"
    " && fromJSON(vars.HIVE_RUNNER_OKE_SHARE || '0') >= (" + BUCKET + ")"
    " && vars.HIVE_RUNNER_LABELS_OKE"
    " || vars.HIVE_RUNNER_LABELS || '[\"ubuntu-latest\"]')"
)


def main(paths):
    for path in paths:
        text = open(path, encoding="utf-8").read()
        count = text.count(OLD)
        if count:
            with open(path, "w", encoding="utf-8") as handle:
                handle.write(text.replace(OLD, NEW))
        print(f"{path}: {count} runs-on expression(s) rewritten")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit(__doc__)
    main(sys.argv[1:])
