#!/usr/bin/env python3
"""The changelog-fragment guard must judge a pull request with the base branch's script.

The required changelog-fragment-guard check runs
src/scripts/check-changelog-fragment.sh to decide whether a pull request
changing code under src/ carries a changelog.d fragment. Until #28988 the
step ran the pull request's own copy of that script, so a PR that weakened it
— an unconditional `exit 0` is enough — exempted itself from the required
context. The workflow step therefore extracts the script from the base
branch commit the pin step captured (before any PR-head code ran in the job,
#28724) into a trusted tree under RUNNER_TEMP and runs it from there, with
BASE_SHA pointing its diff at that immutable commit too.

This test has two halves:

  * a structural one, pinning the wiring of the guard step; and
  * a functional one, proving with a fixture repository that a pull request
    which replaces the script with a no-op still fails under the base
    branch's copy — and would pass under its own.
"""
import os
import pathlib
import shutil
import subprocess
import tempfile
import unittest

import yaml

ROOT = pathlib.Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github/workflows/changelog-fragment-guard.yml"
SCRIPT = ROOT / "src/scripts/check-changelog-fragment.sh"

GUARD_STEP = "Code changes must carry a changelog.d fragment"
GUARD_ENV_SHA = "${{ steps.base_commit.outputs.sha }}"
TRUSTED_DIR = 'trusted="${RUNNER_TEMP}/changelog-fragment-guard"'
EXTRACT_SCRIPT = 'git --no-replace-objects show "${BASE_SHA}:src/scripts/check-changelog-fragment.sh"'
TRUSTED_GUARD = 'bash "${trusted}/src/scripts/check-changelog-fragment.sh" "$BASE_REF"'
# The pre-#28988 shape: the guard invoked straight from the PR's own tree.
# A per-line prefix check, not a substring one: the trusted invocation names
# the same script (under ${trusted}) with the same argument on the same line.
UNTRUSTED_GUARD_PREFIX = "src/scripts/check-changelog-fragment.sh"


def job_steps():
    doc = yaml.safe_load(WORKFLOW.read_text())
    return doc["jobs"]["changelog-fragment-guard"]["steps"]


def run_commands(step):
    """A step's run block without its comment lines: what actually executes."""
    return "\n".join(
        line for line in str(step.get("run", "")).splitlines()
        if not line.strip().startswith("#")
    )


def guard_step():
    for step in job_steps():
        if str(step.get("name", "")).startswith(GUARD_STEP):
            return step
    raise AssertionError(f"changelog-fragment-guard.yml has no step named '{GUARD_STEP}...'")


def git(cwd, *args):
    return subprocess.run(["git", "-C", str(cwd), *args], check=True, capture_output=True, text=True).stdout


class TrustedScriptWiring(unittest.TestCase):
    def test_the_guard_runs_the_base_branchs_script(self):
        step = guard_step()
        run = step["run"]
        self.assertEqual(
            step.get("env", {}).get("BASE_SHA"),
            GUARD_ENV_SHA,
            "the guard step must receive the base commit the pin step captured",
        )
        for needle, why in (
            (TRUSTED_DIR, "the trusted tree must live under RUNNER_TEMP, outside the PR's checkout"),
            (EXTRACT_SCRIPT, "the base branch's guard script must be extracted into the trusted tree"),
            (TRUSTED_GUARD, "the guard must be invoked from the trusted tree, not the PR's own tree"),
        ):
            self.assertIn(needle, run, f"{why}: add {needle!r} to the guard step")
        judged = run.index(TRUSTED_GUARD)
        self.assertLess(run.index(EXTRACT_SCRIPT), judged, "the script must be extracted before the guard runs")
        commands = run_commands(step)
        for line in commands.splitlines():
            self.assertFalse(
                line.strip().startswith(UNTRUSTED_GUARD_PREFIX),
                f"the guard must not be invoked from the PR's own tree (#28988): {line.strip()!r}",
            )
        self.assertNotIn(
            "origin/",
            commands,
            "the guard step must not read a rewritable origin/<base> ref; the script and its diff read the pinned BASE_SHA",
        )
        self.assertIn("--no-replace-objects", commands, "the extraction must ignore git replace refs")


class SelfExemptingPullRequest(unittest.TestCase):
    def test_a_weakened_guard_script_does_not_exempt_the_editing_pr(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = pathlib.Path(tmp) / "repo"
            trusted = pathlib.Path(tmp) / "trusted" / "changelog-fragment-guard"
            (repo / "src/scripts").mkdir(parents=True)
            shutil.copy(SCRIPT, repo / "src/scripts/check-changelog-fragment.sh")
            code = repo / "src/pkg/x/x.go"
            code.parent.mkdir(parents=True)
            code.write_text("package x\n")
            git(repo, "init", "-q", "-b", "main")
            git(repo, "config", "user.email", "guard@example.com")
            git(repo, "config", "user.name", "guard test")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "base")
            base_sha = git(repo, "rev-parse", "main").strip()
            git(repo, "checkout", "-q", "-b", "pr")
            # The pull request changes code under src/ without a fragment...
            other = repo / "src/pkg/y/y.go"
            other.parent.mkdir(parents=True)
            other.write_text("package y\n")
            # ...and replaces the guard script with a no-op: self-exemption.
            (repo / "src/scripts/check-changelog-fragment.sh").write_text(
                "#!/usr/bin/env bash\nexit 0\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "self-exempt: neuter the guard")
            # An earlier, unfenced PR-tree step rewrites the local base ref
            # to the pull request's own head — the vector the pin defeats: a
            # ref can be repointed, the pinned SHA cannot.
            git(repo, "update-ref", "refs/heads/main", "HEAD")
            # The workflow step's move: the script comes from the pinned
            # base commit, and the diff it computes reads that commit
            # through BASE_SHA, never the repointed ref.
            (trusted / "src/scripts").mkdir(parents=True)
            (trusted / "src/scripts/check-changelog-fragment.sh").write_text(
                git(repo, "--no-replace-objects", "show", f"{base_sha}:src/scripts/check-changelog-fragment.sh"))
            env = dict(os.environ)
            env.pop("GITHUB_HEAD_REF", None)
            env.pop("HEAD_REF", None)
            env["BASE_SHA"] = base_sha
            env["GITHUB_WORKSPACE"] = str(repo)
            judged = subprocess.run(
                ["bash", str(trusted / "src/scripts/check-changelog-fragment.sh"), "main"],
                cwd=repo, capture_output=True, text=True, env=env)
            self.assertNotEqual(
                judged.returncode, 0,
                "a self-exempting guard script must not pass the base branch's guard",
            )
            self.assertIn("changelog.d fragment", judged.stdout + judged.stderr)
            # Without the trusted tree the same change passes: this is the
            # hole #28988 closes, kept here so the fix cannot regress
            # silently.
            untrusted = subprocess.run(
                ["bash", str(repo / "src/scripts/check-changelog-fragment.sh"), "main"],
                cwd=repo, capture_output=True, text=True, env=env)
            self.assertEqual(untrusted.returncode, 0, untrusted.stdout + untrusted.stderr)


if __name__ == "__main__":
    unittest.main()
