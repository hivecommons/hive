#!/usr/bin/env python3
"""The workflow boundary guard must judge a pull request with the base branch's rules.

The guard (workflow-boundary.py, run by the required changelog-fragment-guard
check) reads its manifest and its own code from wherever it is invoked. Run
from the pull request's tree, a PR can edit `.github/workflow-boundary.json`
or the script itself and so change the rules that judge it (#28724). The
workflow step therefore extracts both files from the base branch into a
trusted tree under RUNNER_TEMP and runs the guard from there.

Two orderings make that trustworthy:

  * the base branch's exact commit is pinned by a step immediately after
    checkout, before any PR-head code runs anywhere in the job — the
    changelog and api-reference checks later in the same job run the PR's
    own scripts, which could otherwise repoint the local origin/<base>
    ref — and the extraction, the judge and the diff it computes all read
    that immutable SHA, never the ref. The same pin step resolves the git
    and bash the changelog guard step below invokes by absolute path
    (#28988), and collects the PATH that step runs with (#29013): both
    run after PR-tree scripts, so a PATH-resolved tool could be an
    impostor an earlier PR-head step supplied;
  * the boundary step sits directly after the pin step, ahead of every
    step that runs PR-head code, so no PR-tree script has executed
    anywhere in the job when the rules are extracted and the verdict is
    computed: an earlier PR-tree script could not only repoint the ref but
    poison the environment the judge executes in (a PATH or PYTHONPATH
    appended to $GITHUB_ENV reaches every later step);
  * inside the boundary step the judge runs before the unit test, which
    shares the workspace; only that unit test (test-workflow-boundary.py),
    which judges nothing, still runs the PR's own copies, after the judge.

This test has two halves:

  * a structural one, pinning the wiring of the workflow's steps the same
    way test-changelog-guard-autofix-head.py pins the autofix's; and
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
PIN_STEP = "Pin the base branch commit"
BOUNDARY_STEP = "A change to one workflow"
PIN_REV_PARSE = 'git rev-parse "origin/${BASE_REF}"'
PIN_SHA = 'sha="$(git rev-parse "origin/${BASE_REF}")"'
PIN_ECHO_SHA = 'echo "sha=${sha}" >> "$GITHUB_OUTPUT"'
PIN_GIT = 'echo "git=$(command -v git)" >> "$GITHUB_OUTPUT"'
PIN_BASH = 'echo "bash=$(command -v bash)" >> "$GITHUB_OUTPUT"'
# #29013: the pin step also collects a PATH holding only the directories of
# the external tools the trusted changelog guard script invokes, so that
# step can run with a PATH a PR-head step could not have poisoned. The
# collection loop is shell builtins plus parameter expansion — still no
# command but git rev-parse and command -v executes in the pin step.
PIN_TRUSTED_PATH = 'trusted_path=""'
PIN_TOOL_LIST = "for tool in git bash grep sed tr cut basename mktemp cat cp rm mkdir; do"
PIN_ECHO_TRUSTED_PATH = 'echo "trusted-path=${trusted_path}" >> "$GITHUB_OUTPUT"'
BOUNDARY_ENV = "${{ steps.base_commit.outputs.sha }}"
TRUSTED_DIR = 'trusted="${RUNNER_TEMP}/workflow-boundary"'
EXTRACT_MANIFEST = 'git show "${BASE_SHA}:.github/workflow-boundary.json"'
EXTRACT_SCRIPT = 'git show "${BASE_SHA}:.github/scripts/workflow-boundary.py"'
TRUSTED_GUARD = 'python3 "${trusted}/.github/scripts/workflow-boundary.py" "${BASE_SHA}"'
# The pre-#28724 shape: the judge invoked straight from the PR's own tree.
UNTRUSTED_GUARD = "python3 .github/scripts/workflow-boundary.py"
# The first step of the job that runs a script from the PR's own tree.
FIRST_PR_TREE_SCRIPT = "src/scripts/check-changelog-fragment.sh"


def job_steps():
    doc = yaml.safe_load(WORKFLOW.read_text())
    return doc["jobs"]["changelog-fragment-guard"]["steps"]


def run_commands(step):
    """A step's run block without its comment lines: what actually executes."""
    return "\n".join(
        line for line in str(step.get("run", "")).splitlines()
        if not line.strip().startswith("#")
    )


def boundary_step():
    for step in job_steps():
        if str(step.get("name", "")).startswith("A change to one workflow"):
            return step
    raise AssertionError("changelog-fragment-guard.yml has no step whose name starts with 'A change to one workflow'")


def git(cwd, *args):
    return subprocess.run(["git", "-C", str(cwd), *args], check=True, capture_output=True, text=True).stdout


class TrustedTreeWiring(unittest.TestCase):
    def test_the_base_commit_is_pinned_before_any_pr_head_code_runs(self):
        steps = job_steps()
        checkout = next(
            (i for i, s in enumerate(steps) if str(s.get("uses", "")).startswith("actions/checkout")),
            None,
        )
        self.assertIsNotNone(checkout, "changelog-fragment-guard.yml has no actions/checkout step")
        pin = next(
            (i for i, s in enumerate(steps) if str(s.get("name", "")).startswith(PIN_STEP)),
            None,
        )
        self.assertIsNotNone(pin, f"changelog-fragment-guard.yml has no step named '{PIN_STEP}...'")
        # Immediately after checkout: nothing may run between the two, so no
        # PR-head code can execute before the base commit is pinned (#28724).
        self.assertEqual(
            pin,
            checkout + 1,
            f"the '{PIN_STEP}' step must sit directly after actions/checkout, before any PR-head code runs",
        )
        # The pin step itself must run nothing but git rev-parse and
        # command -v: it is the one step whose output the trusted
        # extraction believes. Comment lines do not count. The #29013
        # trusted-PATH collection is shell builtins only.
        commands = run_commands(steps[pin])
        self.assertEqual(
            [line.strip() for line in commands.strip().splitlines()],
            [
                "set -euo pipefail",
                PIN_SHA,
                PIN_ECHO_SHA,
                PIN_GIT,
                PIN_BASH,
                PIN_TRUSTED_PATH,
                PIN_TOOL_LIST,
                'tool_path="$(command -v "$tool")"',
                'tool_dir="${tool_path%/*}"',
                'case ":${trusted_path}:" in',
                '*":${tool_dir}:"*) ;;',
                '*) trusted_path="${trusted_path:+${trusted_path}:}${tool_dir}" ;;',
                "esac",
                "done",
                PIN_ECHO_TRUSTED_PATH,
            ],
            f"the '{PIN_STEP}' step must run only git rev-parse and command -v, never a PR-head script",
        )
        self.assertIn(PIN_REV_PARSE, commands, "the pin step must resolve origin/${BASE_REF} to a commit")
        # The first step that runs a script from the PR's own tree must come
        # after the pin, so it can never influence which commit is pinned.
        # Comment lines do not count: the sync-branch step names the script
        # in a comment and runs nothing from the tree.
        pr_tree = next(
            (i for i, s in enumerate(steps) if FIRST_PR_TREE_SCRIPT in run_commands(s)),
            None,
        )
        self.assertIsNotNone(pr_tree, f"changelog-fragment-guard.yml no longer runs {FIRST_PR_TREE_SCRIPT}")
        self.assertLess(
            pin,
            pr_tree,
            f"the '{PIN_STEP}' step must run before the first PR-tree script ({FIRST_PR_TREE_SCRIPT})",
        )

    def test_the_judge_runs_before_any_pr_head_code_runs(self):
        steps = job_steps()
        pin = next(
            (i for i, s in enumerate(steps) if str(s.get("name", "")).startswith(PIN_STEP)),
            None,
        )
        self.assertIsNotNone(pin, f"changelog-fragment-guard.yml has no step named '{PIN_STEP}...'")
        boundary = next(
            (i for i, s in enumerate(steps) if str(s.get("name", "")).startswith(BOUNDARY_STEP)),
            None,
        )
        self.assertIsNotNone(boundary, f"changelog-fragment-guard.yml has no step named '{BOUNDARY_STEP}...'")
        # Directly after the pin step: nothing may run between the two, so
        # no PR-head code can execute anywhere in the job before the base
        # rules are extracted and the verdict is computed (#28724). An
        # earlier PR-tree script could not only repoint the base ref but
        # poison the environment the extraction and the judge execute in
        # (a PATH or PYTHONPATH appended to $GITHUB_ENV reaches every
        # later step), so the judge must come first, not just read a
        # pinned commit.
        self.assertEqual(
            boundary,
            pin + 1,
            f"the '{BOUNDARY_STEP}...' step must sit directly after the '{PIN_STEP}' step, before any PR-head code runs",
        )
        # The first step that runs a script from the PR's own tree must
        # come after the judge, so it can never influence the rules or the
        # environment the pull request is judged by.
        pr_tree = next(
            (i for i, s in enumerate(steps) if FIRST_PR_TREE_SCRIPT in run_commands(s)),
            None,
        )
        self.assertIsNotNone(pr_tree, f"changelog-fragment-guard.yml no longer runs {FIRST_PR_TREE_SCRIPT}")
        self.assertLess(
            boundary,
            pr_tree,
            f"the '{BOUNDARY_STEP}...' step must run before the first PR-tree script ({FIRST_PR_TREE_SCRIPT})",
        )

    def test_the_guard_runs_the_base_branchs_manifest_and_script(self):
        step = boundary_step()
        run = step["run"]
        self.assertEqual(
            step.get("env", {}).get("BASE_SHA"),
            BOUNDARY_ENV,
            "the boundary step must receive the base commit the pin step captured",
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
        # The extraction and the judge must read the pinned commit, never
        # the local origin/${BASE_REF} ref: earlier steps of the job run
        # PR-head scripts that could repoint it (#28724). Comments do not
        # read anything; only the commands the step executes count.
        self.assertNotIn(
            "origin/${BASE_REF}",
            run_commands(step),
            "the boundary step must not read the rewritable origin/${BASE_REF} ref; judge by the pinned BASE_SHA",
        )
        # The PR-controlled unit test shares the workspace and could rewrite
        # the pinned ref, so the judge must have run — the base rules
        # extracted and applied — before any PR-head code executes in this
        # step (#28724).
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
            # The pin step's move: the base branch's exact commit is captured
            # before any PR-head code runs.
            base_sha = git(repo, "rev-parse", "main").strip()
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
            # An earlier, unfenced PR-tree step rewrites the local base ref to
            # the pull request's own head — the vector the pin defeats: a
            # ref can be repointed, the pinned SHA cannot.
            git(repo, "update-ref", "refs/heads/main", "HEAD")
            # The workflow step's move: both rules files come from the pinned
            # base commit, laid out relatively so the script finds the
            # manifest, and the judge compares against that commit.
            (trusted / ".github/workflow-boundary.json").write_text(
                git(repo, "show", f"{base_sha}:.github/workflow-boundary.json"))
            (trusted / ".github/scripts/workflow-boundary.py").write_text(
                git(repo, "show", f"{base_sha}:.github/scripts/workflow-boundary.py"))
            judged = subprocess.run(
                [sys.executable, str(trusted / ".github/scripts/workflow-boundary.py"), base_sha],
                cwd=repo, capture_output=True, text=True)
            self.assertNotEqual(judged.returncode, 0, "a self-exempting manifest must not pass the guard")
            self.assertIn("hive-default", judged.stdout, judged.stdout + judged.stderr)
            # Without the trusted tree the same change passes: this is the
            # hole #28724 closes, kept here so the fix cannot regress silently.
            untrusted = subprocess.run(
                [sys.executable, str(repo / ".github/scripts/workflow-boundary.py"), base_sha],
                cwd=repo, capture_output=True, text=True)
            self.assertEqual(untrusted.returncode, 0, untrusted.stdout + untrusted.stderr)


if __name__ == "__main__":
    unittest.main()
