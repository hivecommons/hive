#!/usr/bin/env python3
"""The gosec HIGH gate must judge a pull request with the base branch's rules.

The gate (gosec-high-gate.py, run by the gosec job of go-security-analysis.yml)
reads its own code and its allowlist .github/gosec-high-baseline.json from
wherever it is invoked. Run from the pull request's tree, a PR can edit either
file and so exempt itself from the security gate (#28988) — the same hole
#28724 closed for the workflow boundary guard. The workflow step therefore
extracts both files from the base branch into a trusted tree under RUNNER_TEMP
and runs the gate from there.

What makes that trustworthy in this job, where PR-head code unavoidably runs
before the verdict (the toolchain guards, the scope selection and the gate's
own self-test all execute pull-request scripts, and the scan itself must
finish before there is anything to judge):

  * the base branch's exact commit is pinned by a step immediately after
    checkout, before any PR-head code runs anywhere in the job — a SHA is
    content-addressed, so a later PR-tree script cannot repoint what the
    extraction reads the way it could repoint the local origin/<base> ref.
    The pin assigns the rev-parse result before echoing it, so a failed
    rev-parse aborts the step instead of leaving BASE_SHA empty — an empty
    BASE_SHA would make `git show "${BASE_SHA}:path"` read stage 0, the
    pull request's own index;
  * the extraction and the judge read that immutable SHA with
    --no-replace-objects, so a `git replace` planted by an earlier PR-tree
    step cannot stand an impostor in for the pinned commit;
  * the interpreter and the git the extraction invokes are resolved by the
    pin step (before any PR-head code could prepend to PATH) and invoked by
    absolute path, and the judge runs under `python3 -I`, which ignores a
    PYTHONPATH an earlier PR-tree step appended to $GITHUB_ENV (the gate
    imports stdlib only). A PATH-resolved git would restore self-exemption
    through the exact vector the comment above claims is closed: a
    directory written to $GITHUB_PATH by an earlier PR-tree step supplies
    an impostor git whose output the judge then trusts verbatim.

The gate's own self-test (test-gosec-high-gate.py) still runs the pull
request's copies: it validates the PR's changes to the gate and judges
nothing.

This test has two halves:

  * a structural one, pinning the wiring of the workflow's steps; and
  * a functional one, proving with a fixture repository that a pull request
    which adds its own finding to the baseline, or replaces the gate script
    with a no-op, still fails when the gate runs the base branch's copies —
    and would pass under its own.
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
WORKFLOW = ROOT / ".github/workflows/go-security-analysis.yml"
GATE = ROOT / ".github/scripts/gosec-high-gate.py"

UNIT_TEST = "python3 .github/scripts/test-gosec-high-gate.py"
PIN_STEP = "Pin the base branch commit"
GATE_STEP = "Fail on HIGH-severity findings"
PIN_PULL_REQUEST = 'if [ "${GITHUB_EVENT_NAME}" = pull_request ]; then'
PIN_SHA_PULL_REQUEST = 'sha="$(git rev-parse HEAD^1)"'
PIN_SHA_OTHER_EVENT = 'sha="$(git rev-parse HEAD)"'
PIN_ECHO_SHA = 'echo "sha=${sha}" >> "$GITHUB_OUTPUT"'
PIN_PYTHON = 'echo "python=$(command -v python3)" >> "$GITHUB_OUTPUT"'
PIN_GIT = 'echo "git=$(command -v git)" >> "$GITHUB_OUTPUT"'
GATE_ENV_SHA = "${{ steps.base_commit.outputs.sha }}"
GATE_ENV_PYTHON = "${{ steps.base_commit.outputs.python }}"
GATE_ENV_GIT = "${{ steps.base_commit.outputs.git }}"
TRUSTED_DIR = 'trusted="${RUNNER_TEMP}/gosec-high-gate"'
EXTRACT_SCRIPT = '"${GATE_GIT}" --no-replace-objects show "${BASE_SHA}:.github/scripts/gosec-high-gate.py"'
EXTRACT_BASELINE = '"${GATE_GIT}" --no-replace-objects show "${BASE_SHA}:.github/gosec-high-baseline.json"'
TRUSTED_GATE = '"${GATE_PYTHON}" -I "${trusted}/.github/scripts/gosec-high-gate.py" --baseline "${trusted}/.github/gosec-high-baseline.json"'
# The pre-#28988 shape: the gate invoked straight from the PR's own tree.
UNTRUSTED_GATE = "python3 .github/scripts/gosec-high-gate.py"
# The first step of the gosec job that runs a script from the PR's own tree.
FIRST_PR_TREE_SCRIPT = ".github/scripts/go-toolcache-guard.sh"


def job_steps():
    doc = yaml.safe_load(WORKFLOW.read_text())
    return doc["jobs"]["gosec"]["steps"]


def run_commands(step):
    """A step's run block without its comment lines: what actually executes."""
    return "\n".join(
        line for line in str(step.get("run", "")).splitlines()
        if not line.strip().startswith("#")
    )


def gate_step():
    for step in job_steps():
        if str(step.get("name", "")) == GATE_STEP:
            return step
    raise AssertionError(f"go-security-analysis.yml has no step named '{GATE_STEP}'")


def git(cwd, *args):
    return subprocess.run(["git", "-C", str(cwd), *args], check=True, capture_output=True, text=True).stdout


class TrustedTreeWiring(unittest.TestCase):
    def test_the_base_commit_is_pinned_before_any_pr_head_code_runs(self):
        steps = job_steps()
        checkout = next(
            (i for i, s in enumerate(steps) if str(s.get("uses", "")).startswith("actions/checkout")),
            None,
        )
        self.assertIsNotNone(checkout, "the gosec job has no actions/checkout step")
        pin = next(
            (i for i, s in enumerate(steps) if str(s.get("name", "")).startswith(PIN_STEP)),
            None,
        )
        self.assertIsNotNone(pin, f"the gosec job has no step named '{PIN_STEP}...'")
        # Immediately after checkout: nothing may run between the two, so no
        # PR-head code can execute before the base commit is pinned (#28988).
        self.assertEqual(
            pin,
            checkout + 1,
            f"the '{PIN_STEP}' step must sit directly after actions/checkout, before any PR-head code runs",
        )
        # The pin step itself must run nothing but git rev-parse and resolve
        # the tools the gate step invokes: it is the one step whose output
        # the trusted extraction believes. Comment lines do not count.
        self.assertEqual(
            [line.strip() for line in run_commands(steps[pin]).strip().splitlines()],
            [
                "set -euo pipefail",
                PIN_PULL_REQUEST,
                PIN_SHA_PULL_REQUEST,
                "else",
                PIN_SHA_OTHER_EVENT,
                "fi",
                PIN_ECHO_SHA,
                PIN_PYTHON,
                PIN_GIT,
            ],
            f"the '{PIN_STEP}' step must run only git rev-parse and command -v, never a PR-head script",
        )
        # The first step that runs a script from the PR's own tree must come
        # after the pin, so it can never influence which commit is pinned.
        pr_tree = next(
            (i for i, s in enumerate(steps) if FIRST_PR_TREE_SCRIPT in run_commands(s)),
            None,
        )
        self.assertIsNotNone(pr_tree, f"the gosec job no longer runs {FIRST_PR_TREE_SCRIPT}")
        self.assertLess(
            pin,
            pr_tree,
            f"the '{PIN_STEP}' step must run before the first PR-tree script ({FIRST_PR_TREE_SCRIPT})",
        )

    def test_the_gate_runs_the_base_branchs_script_and_baseline(self):
        step = gate_step()
        run = step["run"]
        self.assertEqual(
            step.get("env", {}).get("BASE_SHA"),
            GATE_ENV_SHA,
            "the gate step must receive the base commit the pin step captured",
        )
        self.assertEqual(
            step.get("env", {}).get("GATE_PYTHON"),
            GATE_ENV_PYTHON,
            "the gate step must receive the interpreter the pin step resolved, not one a PR-head step could redirect",
        )
        self.assertEqual(
            step.get("env", {}).get("GATE_GIT"),
            GATE_ENV_GIT,
            "the gate step must receive the git the pin step resolved: a PATH-resolved git would let an "
            "earlier PR-head step supply an impostor whose output the judge then trusts",
        )
        for needle, why in (
            (TRUSTED_DIR, "the trusted tree must live under RUNNER_TEMP, outside the PR's checkout"),
            (EXTRACT_SCRIPT, "the base branch's gate script must be extracted into the trusted tree"),
            (EXTRACT_BASELINE, "the base branch's baseline must be extracted into the trusted tree"),
            (TRUSTED_GATE, "the gate must be invoked from the trusted tree, not the PR's own tree"),
        ):
            self.assertIn(needle, run, f"{why}: add {needle!r} to the gate step")
        judged = run.index(TRUSTED_GATE)
        self.assertLess(run.index(EXTRACT_SCRIPT), judged, "the script must be extracted before the gate runs")
        self.assertLess(run.index(EXTRACT_BASELINE), judged, "the baseline must be extracted before the gate runs")
        self.assertNotIn(UNTRUSTED_GATE, run, "the gate must not be invoked from the PR's own tree (#28988)")
        # The extraction and the judge must read the pinned commit, never a
        # rewritable ref, and never through replace refs an earlier PR-head
        # step could have planted. Comments do not read anything; only the
        # commands the step executes count.
        commands = run_commands(step)
        self.assertNotIn(
            "origin/",
            commands,
            "the gate step must not read a rewritable origin/<base> ref; judge by the pinned BASE_SHA",
        )
        self.assertIn("--no-replace-objects", commands, "the extraction must ignore git replace refs")
        # TRUSTED_GATE above already pins the full invocation; -I in it is
        # what makes an earlier PR-head step's PYTHONPATH harmless.

    def test_the_self_test_still_runs_the_prs_own_copies(self):
        steps = job_steps()
        self.assertTrue(
            any(UNIT_TEST in run_commands(s) for s in steps),
            "the gosec job must keep running the gate's self-test on the PR's own copies",
        )


def fixture_repo(tmp):
    """A repository whose main branch holds the real gate and an empty baseline."""
    repo = pathlib.Path(tmp) / "repo"
    (repo / ".github/scripts").mkdir(parents=True)
    shutil.copy(GATE, repo / ".github/scripts/gosec-high-gate.py")
    (repo / ".github/gosec-high-baseline.json").write_text(json.dumps({"findings": []}))
    flagged = repo / "src/pkg/x/x.go"
    flagged.parent.mkdir(parents=True)
    flagged.write_text("package x\n\nfunc f() {}\n")
    git(repo, "init", "-q", "-b", "main")
    git(repo, "config", "user.email", "gate@example.com")
    git(repo, "config", "user.name", "gate test")
    git(repo, "add", "-A")
    git(repo, "commit", "-qm", "base")
    return repo, flagged


def gosec_report(line, rule="G204"):
    """One gosec report holding a single unsuppressed HIGH finding."""
    return {
        "Issues": [
            {
                "severity": "HIGH",
                "confidence": "HIGH",
                "rule_id": rule,
                "details": "Subprocess launched with variable",
                "file": "src/pkg/x/x.go",
                "line": str(line),
                "column": "3",
            }
        ]
    }


def judge_env(repo):
    """The environment the workflow gives the judge: the workspace, a PATH a
    poisoned $GITHUB_PATH could not have reordered from under it, and a
    PYTHONPATH the judge's -I flag must anyway ignore."""
    return {"GITHUB_WORKSPACE": str(repo), "PATH": "/usr/bin:/bin", "PYTHONPATH": "/nonexistent"}


class SelfExemptingPullRequest(unittest.TestCase):
    def write_report(self, tmp, report):
        path = pathlib.Path(tmp) / "gosec-src.json"
        path.write_text(json.dumps(report))
        crux = pathlib.Path(tmp) / "gosec-crux.json"
        crux.write_text(json.dumps({"Issues": []}))
        return str(path), str(crux)

    def test_a_baseline_edit_does_not_exempt_the_editing_pr(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, flagged = fixture_repo(tmp)
            trusted = pathlib.Path(tmp) / "trusted" / "gosec-high-gate"
            base_sha = git(repo, "rev-parse", "main").strip()
            git(repo, "checkout", "-q", "-b", "pr")
            # The pull request introduces a HIGH finding...
            flagged.write_text("package x\n\nfunc f() { exec.Command(inp) }\n")
            # ...and adds that very finding to its own baseline: self-exemption.
            # The gate keys a baseline entry by the flagged line's
            # whitespace-normalised text, so the entry must carry the whole
            # line, exactly as --write-baseline would have recorded it.
            (repo / ".github/gosec-high-baseline.json").write_text(json.dumps(
                {"findings": [{"file": "src/pkg/x/x.go", "rule_id": "G204",
                               "code": "func f() { exec.Command(inp) }"}]}))
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "self-exempt: baseline my own finding")
            # An earlier, unfenced PR-tree step rewrites the local base ref to
            # the pull request's own head — the vector the pin defeats: a
            # ref can be repointed, the pinned SHA cannot.
            git(repo, "update-ref", "refs/heads/main", "HEAD")
            # The workflow step's move: both rule files come from the pinned
            # base commit, laid out relatively so the script's own default
            # finds the baseline next to itself.
            (trusted / ".github/scripts").mkdir(parents=True)
            (trusted / ".github/scripts/gosec-high-gate.py").write_text(
                git(repo, "--no-replace-objects", "show", f"{base_sha}:.github/scripts/gosec-high-gate.py"))
            (trusted / ".github/gosec-high-baseline.json").write_text(
                git(repo, "--no-replace-objects", "show", f"{base_sha}:.github/gosec-high-baseline.json"))
            src, crux = self.write_report(tmp, gosec_report(3))
            judged = subprocess.run(
                [sys.executable, "-I", str(trusted / ".github/scripts/gosec-high-gate.py"),
                 "--baseline", str(trusted / ".github/gosec-high-baseline.json"), src, crux],
                cwd=repo, capture_output=True, text=True,
                env=judge_env(repo))
            self.assertNotEqual(judged.returncode, 0, "a self-exempting baseline must not pass the gate")
            self.assertIn("1 new", judged.stdout, judged.stdout + judged.stderr)
            # Without the trusted tree the same change passes: this is the
            # hole #28988 closes, kept here so the fix cannot regress
            # silently.
            untrusted = subprocess.run(
                [sys.executable, "-I", str(repo / ".github/scripts/gosec-high-gate.py"), src, crux],
                cwd=repo, capture_output=True, text=True,
                env=judge_env(repo))
            self.assertEqual(untrusted.returncode, 0, untrusted.stdout + untrusted.stderr)

    def test_a_weakened_gate_script_does_not_exempt_the_editing_pr(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, flagged = fixture_repo(tmp)
            trusted = pathlib.Path(tmp) / "trusted" / "gosec-high-gate"
            base_sha = git(repo, "rev-parse", "main").strip()
            git(repo, "checkout", "-q", "-b", "pr")
            flagged.write_text("package x\n\nfunc f() { exec.Command(inp) }\n")
            # The pull request replaces the gate with a no-op.
            (repo / ".github/scripts/gosec-high-gate.py").write_text(
                "#!/usr/bin/env python3\nimport sys\nsys.exit(0)\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "self-exempt: neuter the gate")
            git(repo, "update-ref", "refs/heads/main", "HEAD")
            (trusted / ".github/scripts").mkdir(parents=True)
            (trusted / ".github/scripts/gosec-high-gate.py").write_text(
                git(repo, "--no-replace-objects", "show", f"{base_sha}:.github/scripts/gosec-high-gate.py"))
            (trusted / ".github/gosec-high-baseline.json").write_text(
                git(repo, "--no-replace-objects", "show", f"{base_sha}:.github/gosec-high-baseline.json"))
            src, crux = self.write_report(tmp, gosec_report(3))
            judged = subprocess.run(
                [sys.executable, "-I", str(trusted / ".github/scripts/gosec-high-gate.py"),
                 "--baseline", str(trusted / ".github/gosec-high-baseline.json"), src, crux],
                cwd=repo, capture_output=True, text=True,
                env=judge_env(repo))
            self.assertNotEqual(judged.returncode, 0, "a neutered gate must not pass the base branch's gate")
            # Under its own copy the same change passes.
            untrusted = subprocess.run(
                [sys.executable, "-I", str(repo / ".github/scripts/gosec-high-gate.py"), src, crux],
                cwd=repo, capture_output=True, text=True,
                env=judge_env(repo))
            self.assertEqual(untrusted.returncode, 0, untrusted.stdout + untrusted.stderr)


if __name__ == "__main__":
    unittest.main()
