#!/usr/bin/env python3
"""The changelog autofix must commit on the PR head, not on the merge ref.

On pull_request, actions/checkout checks out refs/pull/N/merge: the PR merged
with its base. Committing the fragment there and pushing HEAD to the head
branch carries that synthetic merge commit (no sign-off, every base commit
since the PR's base) into the PR. Seen on hive#26147 and hive#26142.
"""
import pathlib
import unittest

import yaml

ROOT = pathlib.Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github/workflows/changelog-fragment-guard.yml"
CHECKOUT = 'git checkout --detach "$HEAD_SHA"'


def autofix_step():
    doc = yaml.safe_load(WORKFLOW.read_text())
    steps = doc["jobs"]["changelog-fragment-guard"]["steps"]
    for step in steps:
        if str(step.get("name", "")).startswith("Autofix"):
            return step
    raise AssertionError("changelog-fragment-guard.yml has no step whose name starts with 'Autofix'")


class AutofixCommitsOnHead(unittest.TestCase):
    def test_autofix_checks_out_head_before_writing_the_fragment(self):
        step = autofix_step()
        run = step["run"]
        self.assertEqual(
            step.get("env", {}).get("HEAD_SHA"),
            "${{ github.event.pull_request.head.sha }}",
            "the autofix step must receive HEAD_SHA from github.event.pull_request.head.sha",
        )
        self.assertIn(
            CHECKOUT,
            run,
            "autofix commits on the checked-out pull merge ref, not on the PR head: "
            'add git checkout --detach "$HEAD_SHA" before the fragment is written',
        )
        at = run.index(CHECKOUT)
        for later in ('if [ -e "$f" ]', "printf -- '- %s (#%s)\\n'", "git commit", "push --force-with-lease"):
            self.assertIn(later, run, f"autofix step no longer contains {later!r}; update this test")
            self.assertLess(at, run.index(later), f'git checkout --detach "$HEAD_SHA" must come before {later!r}')


if __name__ == "__main__":
    unittest.main()
