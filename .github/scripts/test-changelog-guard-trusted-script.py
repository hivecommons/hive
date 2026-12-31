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

The step runs after PR-tree scripts (the workflow-boundary unit test above
it), so the tools it invokes cannot be PATH-resolved either: a directory a
PR-head step wrote to $GITHUB_PATH would supply an impostor git or bash. The
extraction and the interpreter therefore run the git and bash the pin step
resolved before any PR-head code ran, by absolute path — and since #29013
the script's OWN internal lookups are covered too: the trusted script finds
git, grep and sed through PATH like any shell script, so the step runs with
a PATH built only from the directories the pin step collected while PATH
was still the runner's own. Anything a PR-head step prepended to $GITHUB_PATH
is simply not on it.

This test has two halves:

  * a structural one, pinning the wiring of the guard step; and
  * a functional one, proving with fixture repositories that a pull request
    which replaces the script with a no-op still fails under the base
    branch's copy — and would pass under its own — that a `git replace`
    planted on the pinned base commit cannot empty the diff the script
    reads, and that an impostor git planted early in PATH cannot run in the
    guard's place.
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
GUARD_ENV_GIT = "${{ steps.base_commit.outputs.git }}"
GUARD_ENV_BASH = "${{ steps.base_commit.outputs.bash }}"
# #29013: the PATH the guard step (and so the trusted script's internal
# git/grep/sed lookups) runs with, collected by the pin step.
GUARD_ENV_PATH = "${{ steps.base_commit.outputs.trusted_path }}"
TRUSTED_DIR = 'trusted="${RUNNER_TEMP}/changelog-fragment-guard"'
EXTRACT_SCRIPT = '"${GUARD_GIT}" --no-replace-objects show "${BASE_SHA}:src/scripts/check-changelog-fragment.sh"'
TRUSTED_GUARD = '"${GUARD_BASH}" "${trusted}/src/scripts/check-changelog-fragment.sh" "$BASE_REF"'
# The pre-#28988 shape: the guard invoked straight from the PR's own tree.
# A per-line prefix check, not a substring one: the trusted invocation names
# the same script (under ${trusted}) with the same argument on the same line.
UNTRUSTED_GUARD_PREFIX = "src/scripts/check-changelog-fragment.sh"
# The external tools the base branch's guard script invokes through PATH;
# keep in step with the pin step's collection loop in the workflow.
TRUSTED_PATH_TOOLS = ("git", "bash", "grep", "sed", "tr", "cut", "basename",
                      "mktemp", "cat", "cp", "rm", "mkdir")
# The pin step's collection loop, derived from the same tuple so the two
# cannot drift apart: a stale copy of the loop string failed silently and
# made the fixture exercise a different trust boundary than production.
PIN_TOOL_LIST = "for tool in " + " ".join(TRUSTED_PATH_TOOLS) + "; do"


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
        self.assertEqual(
            step.get("env", {}).get("GUARD_GIT"),
            GUARD_ENV_GIT,
            "the guard step must receive the git the pin step resolved: it runs after PR-tree scripts, "
            "so a PATH-resolved git could be an impostor an earlier PR-head step supplied",
        )
        self.assertEqual(
            step.get("env", {}).get("GUARD_BASH"),
            GUARD_ENV_BASH,
            "the guard step must receive the bash the pin step resolved, not one a PR-head step could redirect",
        )
        # #29013: the trusted script finds git, grep and sed through PATH
        # internally, so the step's PATH itself must be the one the pin step
        # collected while PATH was still clean — not whatever a PR-head step
        # left behind via $GITHUB_PATH.
        self.assertEqual(
            step.get("env", {}).get("PATH"),
            GUARD_ENV_PATH,
            "the guard step must run with the trusted PATH the pin step collected, not a PATH a PR-head step could have poisoned",
        )
        pin = next(
            (s for s in job_steps() if str(s.get("name", "")).startswith("Pin the base branch commit")),
            None,
        )
        self.assertIsNotNone(pin, "changelog-fragment-guard.yml has no pin step")
        self.assertIn(
            PIN_TOOL_LIST,
            run_commands(pin),
            "the pin step must collect the trusted PATH from the tools the guard script invokes",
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
    def fixture_repo(self, tmp):
        """A repository whose main branch holds the real guard script."""
        repo = pathlib.Path(tmp) / "repo"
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
        return repo

    def judge_env(self, repo, base_sha):
        env = dict(os.environ)
        env.pop("GITHUB_HEAD_REF", None)
        env.pop("HEAD_REF", None)
        env["BASE_SHA"] = base_sha
        env["GITHUB_WORKSPACE"] = str(repo)
        return env

    def test_a_weakened_guard_script_does_not_exempt_the_editing_pr(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = self.fixture_repo(tmp)
            trusted = pathlib.Path(tmp) / "trusted" / "changelog-fragment-guard"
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
            env = self.judge_env(repo, base_sha)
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

    def test_a_git_replace_cannot_empty_the_diff_the_guard_reads(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = self.fixture_repo(tmp)
            trusted = pathlib.Path(tmp) / "trusted" / "changelog-fragment-guard"
            base_sha = git(repo, "rev-parse", "main").strip()
            git(repo, "checkout", "-q", "-b", "pr")
            # A code change under src/ with no fragment: the guard must fail.
            other = repo / "src/pkg/y/y.go"
            other.parent.mkdir(parents=True)
            other.write_text("package y\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "code change, no fragment")
            # An earlier PR-tree step (the boundary unit test) plants a
            # `git replace` on the pinned base commit: an impostor whose
            # parent is the PR head. Honouring replace refs, the merge base
            # of BASE_SHA...HEAD becomes HEAD itself and the guard's
            # three-dot diff comes back empty — an unchanged PR, a green
            # guard. (#28988: the script's diff reads --no-replace-objects.)
            impostor = git(repo, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "impostor").strip()
            git(repo, "replace", base_sha, impostor)
            self.assertEqual(
                git(repo, "diff", "--name-only", f"{base_sha}...HEAD").strip(), "",
                "the fixture must demonstrate the vector: honouring replace refs empties the diff",
            )
            (trusted / "src/scripts").mkdir(parents=True)
            (trusted / "src/scripts/check-changelog-fragment.sh").write_text(
                git(repo, "--no-replace-objects", "show", f"{base_sha}:src/scripts/check-changelog-fragment.sh"))
            env = self.judge_env(repo, base_sha)
            judged = subprocess.run(
                ["bash", str(trusted / "src/scripts/check-changelog-fragment.sh"), "main"],
                cwd=repo, capture_output=True, text=True, env=env)
            self.assertNotEqual(
                judged.returncode, 0,
                "a git replace planted on the pinned base commit must not empty the diff the guard reads",
            )
            self.assertIn("changelog.d fragment", judged.stdout + judged.stderr)

    def test_an_impostor_in_path_cannot_run_in_the_guards_place(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = self.fixture_repo(tmp)
            trusted = pathlib.Path(tmp) / "trusted" / "changelog-fragment-guard"
            base_sha = git(repo, "rev-parse", "main").strip()
            git(repo, "checkout", "-q", "-b", "pr")
            # A code change under src/ with no fragment: the guard must fail.
            other = repo / "src/pkg/y/y.go"
            other.parent.mkdir(parents=True)
            other.write_text("package y\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "code change, no fragment")
            (trusted / "src/scripts").mkdir(parents=True)
            (trusted / "src/scripts/check-changelog-fragment.sh").write_text(
                git(repo, "--no-replace-objects", "show", f"{base_sha}:src/scripts/check-changelog-fragment.sh"))
            # An earlier PR-tree step (the boundary unit test) prepends a
            # directory to PATH holding an impostor git: it prints nothing,
            # so every diff the guard asks for comes back empty — no code
            # changes, a green guard. It records its execution in a marker
            # so the test can tell whether it ran.
            poisoned = pathlib.Path(tmp) / "poisoned-bin"
            poisoned.mkdir()
            marker = pathlib.Path(tmp) / "impostor-ran"
            for tool in ("git", "grep", "sed"):
                (poisoned / tool).write_text(
                    f"#!/usr/bin/env bash\nprintf '{tool}' >> {marker}\nexit 0\n")
                (poisoned / tool).chmod(0o755)
            # The trusted PATH the pin step collects: the directories of the
            # tools the guard script invokes, resolved while PATH was still
            # clean — exactly what the workflow computes before any PR-head
            # code runs.
            trusted_dirs = []
            for tool in TRUSTED_PATH_TOOLS:
                tool_dir = str(pathlib.Path(shutil.which(tool)).parent)
                if tool_dir not in trusted_dirs:
                    trusted_dirs.append(tool_dir)
            trusted_path = ":".join(trusted_dirs)
            base_env = self.judge_env(repo, base_sha)
            # The guard step's move (#29013): the step's PATH is replaced
            # with the trusted one, so the script's internal git, grep and
            # sed resolve to the real tools and the impostor never runs.
            env = dict(base_env)
            env["PATH"] = trusted_path
            judged = subprocess.run(
                ["bash", str(trusted / "src/scripts/check-changelog-fragment.sh"), "main"],
                cwd=repo, capture_output=True, text=True, env=env)
            self.assertNotEqual(
                judged.returncode, 0,
                "an impostor git early in PATH must not empty the diff the guard reads",
            )
            self.assertIn("changelog.d fragment", judged.stdout + judged.stderr)
            self.assertFalse(marker.exists(), "the impostor must not have executed")
            # Without the trusted PATH (the pre-#29013 shape) the same
            # fixture passes: the script's internal git lookup finds the
            # impostor first and every diff comes back empty. This is the
            # hole #29013 closes, kept here so the fix cannot regress
            # silently.
            env = dict(base_env)
            env["PATH"] = f"{poisoned}:{env['PATH']}"
            untrusted = subprocess.run(
                ["bash", str(trusted / "src/scripts/check-changelog-fragment.sh"), "main"],
                cwd=repo, capture_output=True, text=True, env=env)
            self.assertEqual(untrusted.returncode, 0, untrusted.stdout + untrusted.stderr)
            self.assertTrue(marker.exists(), "the fixture must demonstrate the vector: the impostor ran")


if __name__ == "__main__":
    unittest.main()
