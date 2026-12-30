#!/usr/bin/env python3
"""The workflow boundary guard must judge a pull request with the base branch's rules.

The guard (workflow-boundary.py, run by the required changelog-fragment-guard
check) reads its manifest and its own code from wherever it is invoked. Run
from the pull request's tree, a PR can edit `.github/workflow-boundary.json`
or the script itself and so change the rules that judge it (#28724). The
workflow step therefore extracts both files from the base branch into a
trusted tree under RUNNER_TEMP and runs the guard from there — before any
PR-head code runs in the step, since the unit test shares the workspace;
only the unit test (test-workflow-boundary.py), which judges nothing, still
runs the PR's own copies, after the judge.

This test has two halves:

  * a structural one, pinning the wiring of the workflow step the same way
    test-changelog-guard-autofix-head.py pins the autofix's; and
  * a functional one, proving with a fixture repository that a pull request
    which edits the manifest to exempt itself still fails when the guard
    runs the base branch's copies — and would pass under its own.
"""
import json
import pathlib
import shutil
import subprocess
import sys
import tempfile
import unittest

import yaml

ROOT = pathlib.Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github/workflows/changelog-fragment-guard.yml"
GUARD = ROOT / ".github/scripts/workflow-boundary.py"
MANIFEST = ROOT / ".github/workflow-boundary.json"

UNIT_TEST = "python3 .github/scripts/test-workflow-boundary.py"
TRUSTED_DIR = 'trusted="${RUNNER_TEMP}/workflow-boundary"'
EXTRACT_MANIFEST = 'git show "origin/${BASE_REF}:.github/workflow-boundary.json"'
EXTRACT_SCRIPT = 'git show "origin/${BASE_REF}:.github/scripts/workflow-boundary.py"'
TRUSTED_GUARD = 'python3 "${trusted}/.github/scripts/workflow-boundary.py" "origin/${BASE_REF}"'
# The pre-#28724 shape: the judge invoked straight from the PR's own tree.
UNTRUSTED_GUARD = "python3 .github/scripts/workflow-boundary.py"


def boundary_step():
    doc = yaml.safe_load(WORKFLOW.read_text())
    steps = doc["jobs"]["changelog-fragment-guard"]["steps"]
    for step in steps:
        if str(step.get("name", "")).startswith("A change to one workflow"):
            return step
    raise AssertionError("changelog-fragment-guard.yml has no step whose name starts with 'A change to one workflow'")


def git(cwd, *args):
    return subprocess.run(["git", "-C", str(cwd), *args], check=True, capture_output=True, text=True).stdout


class TrustedTreeWiring(unittest.TestCase):
    def test_the_guard_runs_the_base_branchs_manifest_and_script(self):
        step = boundary_step()
        run = step["run"]
        self.assertEqual(
            step.get("env", {}).get("BASE_REF"),
            "${{ github.base_ref }}",
            "the boundary step must receive BASE_REF from github.base_ref",
        )
        self.assertIn(UNIT_TEST, run, "the boundary unit test must still run the PR's own copies")
        for needle, why in (
            (TRUSTED_DIR, "the trusted tree must live under RUNNER_TEMP, outside the PR's checkout"),
            (EXTRACT_MANIFEST, "the base branch's manifest must be extracted into the trusted tree"),
            (EXTRACT_SCRIPT, "the base branch's guard script must be extracted into the trusted tree"),
            (TRUSTED_GUARD, "the guard must be invoked from the trusted tree, not the PR's own tree"),
        ):
            self.assertIn(needle, run, f"{why}: add {needle!r} to the boundary step")
        judged = run.index(TRUSTED_GUARD)
        self.assertLess(run.index(EXTRACT_MANIFEST), judged, "the manifest must be extracted before the guard runs")
        self.assertLess(run.index(EXTRACT_SCRIPT), judged, "the script must be extracted before the guard runs")
        self.assertNotIn(UNTRUSTED_GUARD, run, "the guard must not be invoked from the PR's own tree (#28724)")
        # The PR-controlled unit test shares the workspace and could rewrite
        # the local origin/${BASE_REF} ref the extraction reads, so the judge
        # must have run — the base rules extracted and applied — before any
        # PR-head code executes in this step (#28724).
        self.assertLess(
            judged,
            run.index(UNIT_TEST),
            "the trusted judge must run before the PR-controlled unit test: no PR-head code may run before the base branch's rules are extracted",
        )


class SelfExemptingPullRequest(unittest.TestCase):
    def test_is_still_judged_by_the_base_branchs_manifest(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = pathlib.Path(tmp) / "repo"
            trusted = pathlib.Path(tmp) / "trusted" / "workflow-boundary"
            (repo / ".github/scripts").mkdir(parents=True)
            (trusted / ".github/scripts").mkdir(parents=True)
            shutil.copy(GUARD, repo / ".github/scripts/workflow-boundary.py")
            manifest = json.loads(MANIFEST.read_text())
            (repo / ".github/workflow-boundary.json").write_text(json.dumps(manifest, indent=2))
            core = repo / "src/pkg/stageengine/workflow.go"
            core.parent.mkdir(parents=True)
            core.write_text("package stageengine\n")
            workflow = repo / "src/pkg/workflowmodel/hivedefault/hivedefault.go"
            workflow.parent.mkdir(parents=True)
            workflow.write_text("package hivedefault\n")
            git(repo, "init", "-q", "-b", "main")
            git(repo, "config", "user.email", "guard@example.com")
            git(repo, "config", "user.name", "guard test")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "base")
            git(repo, "checkout", "-q", "-b", "pr")
            # The pull request empties the workflows map, so no file belongs
            # to a workflow any more and its mixed change owns nothing it
            # must name, and touches a workflow file and the engine.
            manifest["workflows"] = {}
            (repo / ".github/workflow-boundary.json").write_text(json.dumps(manifest, indent=2))
            workflow.write_text("package hivedefault // changed\n")
            core.write_text("package stageengine // changed\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "self-exempt: no workflow owns anything")
            # The workflow step's move: both rules files come from the base
            # branch, laid out relatively so the script finds the manifest.
            (trusted / ".github/workflow-boundary.json").write_text(
                git(repo, "show", "main:.github/workflow-boundary.json"))
            (trusted / ".github/scripts/workflow-boundary.py").write_text(
                git(repo, "show", "main:.github/scripts/workflow-boundary.py"))
            judged = subprocess.run(
                [sys.executable, str(trusted / ".github/scripts/workflow-boundary.py"), "main"],
                cwd=repo, capture_output=True, text=True)
            self.assertNotEqual(judged.returncode, 0, "a self-exempting manifest must not pass the guard")
            self.assertIn("hive-default", judged.stdout, judged.stdout + judged.stderr)
            # Without the trusted tree the same change passes: this is the
            # hole #28724 closes, kept here so the fix cannot regress silently.
            untrusted = subprocess.run(
                [sys.executable, str(repo / ".github/scripts/workflow-boundary.py"), "main"],
                cwd=repo, capture_output=True, text=True)
            self.assertEqual(untrusted.returncode, 0, untrusted.stdout + untrusted.stderr)


if __name__ == "__main__":
    unittest.main()
