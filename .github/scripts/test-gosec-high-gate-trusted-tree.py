#!/usr/bin/env python3
"""The gosec HIGH gate must judge a pull request with the base branch's rules.

The gate (gosec-high-gate.py, run by the gosec job of go-security-analysis.yml)
reads its own code and its allowlist .github/gosec-high-baseline.json from
wherever it is invoked. Run from the pull request's tree, a PR can edit either
file and so exempt itself from the security gate (#28988) — the same hole
#28724 closed for the workflow boundary guard. The workflow step therefore
extracts both files from the base branch into a trusted tree under RUNNER_TEMP
and runs the gate from there.

#29013 closed the follow-up: the gate's INPUTS could still come from the
pull request's head, because PR-head scripts ran earlier in the same job —
the toolchain guards and the module download action could poison the
environment the gosec binary was installed and run in (a GOPROXY or PATH
appended to GITHUB_ENV turns `go install gosec@v2.29.0` and the `go list`
underneath the scan into impostors), and the PR's own gosec-scope.sh could
narrow its own scan, its output substituted verbatim into the scan command
lines. The gosec job now runs NOTHING from the pull request's head:

  * the base branch's exact commit is pinned by a step immediately after
    checkout, before any PR-head code runs anywhere in the job — a SHA is
    content-addressed, so a later PR-tree script cannot repoint what the
    extraction reads the way it could repoint the local origin/<base> ref.
    The pin assigns the rev-parse result before echoing it, so a failed
    rev-parse aborts the step instead of leaving BASE_SHA empty — an empty
    BASE_SHA would make `git show "${BASE_SHA}:path"` read stage 0, the
    pull request's own index;
  * every script the job runs before its verdict — the toolchain guards,
    the scope selection and its affected-go-packages.sh dependency — is
    extracted from that pinned commit into a trusted tree under RUNNER_TEMP
    by the step directly after the pin, and invoked with the bash the pin
    step resolved; the module download is an inline copy of the (PR-editable)
    go-mod-download-retry action;
  * the gate's own self-test (test-gosec-high-gate.py), which must run the
    pull request's copies to validate the PR's changes to the gate, moved to
    its own gosec-gate-selftest job: as a step of this job it would be
    PR-head code executing in the job that judges the PR — and until #29210
    deleted the gosec binary's actions cache, even a step placed after the
    verdict could reach the binary under RUNNER_TEMP and plant an impostor
    for the pull request's next run;
  * the extraction and the judge read the immutable SHA with
    --no-replace-objects, so a `git replace` cannot stand an impostor in for
    the pinned commit;
  * the interpreter and the git the extraction invokes are resolved by the
    pin step and invoked by absolute path, and the judge runs under
    `python3 -I`, which ignores a PYTHONPATH appended to $GITHUB_ENV (the
    gate imports stdlib only) — defence in depth kept from #28988.

The only things from the pull request the job executes against are the
checkout itself and the tree the trusted tools scan — which is the subject
being judged.

This test has two halves:

  * a structural one, pinning the wiring of the workflow's steps; and
  * a functional one, proving with fixture repositories that a pull request
    which adds its own finding to the baseline, replaces the gate script
    with a no-op, or narrows its own scan through the scope scripts still
    fails when the job runs the base branch's copies — and would pass under
    its own.
"""
import json
import os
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
SCOPE = ROOT / ".github/scripts/gosec-scope.sh"

UNIT_TEST = "python3 .github/scripts/test-gosec-high-gate.py"
SELFTEST_JOB = "gosec-gate-selftest"
PIN_STEP = "Pin the base branch commit"
EXTRACT_STEP = "Extract the base branch's scripts this job runs"
GATE_STEP = "Fail on HIGH-severity findings"
PIN_PULL_REQUEST = 'if [ "${GITHUB_EVENT_NAME}" = pull_request ]; then'
PIN_SHA_PULL_REQUEST = 'sha="$(git rev-parse HEAD^1)"'
PIN_SHA_OTHER_EVENT = 'sha="$(git rev-parse HEAD)"'
PIN_ECHO_SHA = 'echo "sha=${sha}" >> "$GITHUB_OUTPUT"'
PIN_PYTHON = 'echo "python=$(command -v python3)" >> "$GITHUB_OUTPUT"'
PIN_GIT = 'echo "git=$(command -v git)" >> "$GITHUB_OUTPUT"'
PIN_BASH = 'echo "bash=$(command -v bash)" >> "$GITHUB_OUTPUT"'
GATE_ENV_SHA = "${{ steps.base_commit.outputs.sha }}"
GATE_ENV_PYTHON = "${{ steps.base_commit.outputs.python }}"
GATE_ENV_GIT = "${{ steps.base_commit.outputs.git }}"
TRUSTED_BASH_ENV = "${{ steps.base_commit.outputs.bash }}"
TRUSTED_DIR = 'trusted="${RUNNER_TEMP}/gosec-high-gate"'
JOB_SCRIPTS_DIR = '${RUNNER_TEMP}/gosec-job-scripts'
GOSEC_INSTALL_STEP = "Install gosec"
GOSEC_INSTALL_GOBIN = "${{ runner.temp }}/hive-ci-tools"
GOSEC_INSTALL_RUN = "go install github.com/securego/gosec/v2/cmd/gosec@"
EXTRACT_SCRIPT = '"${GATE_GIT}" --no-replace-objects show "${BASE_SHA}:.github/scripts/gosec-high-gate.py"'
EXTRACT_BASELINE = '"${GATE_GIT}" --no-replace-objects show "${BASE_SHA}:.github/gosec-high-baseline.json"'
TRUSTED_GATE = '"${GATE_PYTHON}" -I "${trusted}/.github/scripts/gosec-high-gate.py" --baseline "${trusted}/.github/gosec-high-baseline.json"'
# The scripts the extraction step pulls from the pinned commit: everything
# the job runs before its verdict. Keep in step with the workflow's loop.
FENCED_JOB_SCRIPTS = (
    "gosec-scope.sh",
    "affected-go-packages.sh",
    "go-toolcache-guard.sh",
    "go-cache-guard.sh",
)
EXTRACT_LOOP = "for f in {}; do".format(" ".join(FENCED_JOB_SCRIPTS))
EXTRACT_BODY = '"${GATE_GIT}" --no-replace-objects show "${BASE_SHA}:.github/scripts/${f}" > "${trusted}/.github/scripts/${f}"'
# The pre-#28988 shape: the gate invoked straight from the PR's own tree.
UNTRUSTED_GATE = "python3 .github/scripts/gosec-high-gate.py"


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
        # the tools the later trusted steps invoke: it is the one step whose
        # output the trusted extraction believes. Comment lines do not count.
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
                PIN_BASH,
            ],
            f"the '{PIN_STEP}' step must run only git rev-parse and command -v, never a PR-head script",
        )

    def test_every_script_the_job_runs_comes_from_the_pinned_commit(self):
        steps = job_steps()
        pin = next(
            (i for i, s in enumerate(steps) if str(s.get("name", "")).startswith(PIN_STEP)),
            None,
        )
        self.assertIsNotNone(pin, f"the gosec job has no step named '{PIN_STEP}...'")
        extract = next(
            (i for i, s in enumerate(steps) if str(s.get("name", "")).startswith(EXTRACT_STEP)),
            None,
        )
        self.assertIsNotNone(extract, f"the gosec job has no step named '{EXTRACT_STEP}...'")
        # Directly after the pin step: nothing may run between the two, so
        # the scripts the job executes are fixed before anything else runs
        # (#29013).
        self.assertEqual(
            extract,
            pin + 1,
            f"the '{EXTRACT_STEP}' step must sit directly after the '{PIN_STEP}' step",
        )
        step = steps[extract]
        self.assertEqual(
            step.get("env", {}).get("BASE_SHA"),
            GATE_ENV_SHA,
            "the extraction step must receive the base commit the pin step captured",
        )
        self.assertEqual(
            step.get("env", {}).get("GATE_GIT"),
            GATE_ENV_GIT,
            "the extraction step must run the git the pin step resolved, never a PATH-resolved one",
        )
        commands = run_commands(step)
        self.assertIn("--no-replace-objects", commands, "the extraction must ignore git replace refs")
        self.assertIn(
            EXTRACT_LOOP,
            commands,
            "the extraction must pull exactly the fenced job scripts from the pinned commit",
        )
        self.assertIn(
            EXTRACT_BODY,
            commands,
            "the extraction must write each script into the trusted tree, never run it from the checkout",
        )
        self.assertIn(
            JOB_SCRIPTS_DIR,
            commands,
            "the trusted tree must live under RUNNER_TEMP, outside the PR's checkout",
        )

    def test_the_job_runs_nothing_from_the_pull_requests_head(self):
        steps = job_steps()
        for step in steps:
            uses = str(step.get("uses", ""))
            self.assertFalse(
                uses.startswith("./"),
                f"a gosec job step must not use a local action (PR-tree code): {uses!r}",
            )
            commands = run_commands(step)
            self.assertNotIn(
                "$GITHUB_WORKSPACE",
                commands,
                f"a gosec job step must not invoke anything from the checkout: {commands!r}",
            )
        # The steps that used to run the PR's own scripts must run the
        # trusted copies instead, with the bash the pin step resolved.
        for name in (
            "Warm shared Go tool cache (serialize the cold-cache population)",
            "Guard shared Go cache (fall back when the runner volume is full)",
            "Select packages to scan",
        ):
            step = next(
                (s for s in steps if str(s.get("name", "")) == name),
                None,
            )
            self.assertIsNotNone(step, f"the gosec job has no step named '{name}'")
            self.assertEqual(
                step.get("env", {}).get("TRUSTED_BASH"),
                TRUSTED_BASH_ENV,
                f"the '{name}' step must invoke its script with the bash the pin step resolved",
            )
            self.assertIn(
                JOB_SCRIPTS_DIR,
                run_commands(step),
                f"the '{name}' step must run the base branch's script from the trusted tree",
            )
        # The module download must not run the PR-editable composite action.
        download = next(
            (s for s in steps if str(s.get("name", "")) == "Download Go modules (retry transient proxy resets)"),
            None,
        )
        self.assertIsNotNone(download, "the gosec job has no module download step")
        self.assertIn("go mod download", run_commands(download), "the module download must be inlined, trusted wiring")

    def test_the_gosec_binary_is_built_by_this_job_never_restored(self):
        # #29210: the binary the verdict rests on must be one this job
        # built itself. An actions/cache restore over the GOBIN path would
        # make it a pull-request-writable input again: a same-repository
        # pull request can save a cache entry from any push-event workflow
        # its branch runs and have this job's next pull_request run on that
        # branch restore it, so a planted impostor could write an empty
        # report and pass the gate. Keying the cache on the base branch's
        # go.mod does not close that (the pull request can compute the key
        # too); the binary path must simply never be restored from a cache.
        steps = job_steps()
        for step in steps:
            uses = str(step.get("uses", ""))
            self.assertFalse(
                uses.startswith("actions/cache"),
                "a gosec job step must not use the actions cache: the runner pool "
                "keeps a persistent GOCACHE/GOMODCACHE, and a cache entry is a "
                f"pull-request-writable input to the judging job (#29210): {uses!r}",
            )
        install = next(
            (s for s in steps if str(s.get("name", "")) == GOSEC_INSTALL_STEP),
            None,
        )
        self.assertIsNotNone(install, f"the gosec job has no step named '{GOSEC_INSTALL_STEP}'")
        # No `if:` on the install — a cache-hit guard is exactly how a
        # restored binary would keep the install from overwriting it.
        self.assertNotIn(
            "if", install,
            f"the '{GOSEC_INSTALL_STEP}' step must run every time; an 'if:' is how "
            "a cache hit would skip the install and keep a restored impostor (#29210)",
        )
        self.assertEqual(
            install.get("env", {}).get("GOBIN"), GOSEC_INSTALL_GOBIN,
            f"the '{GOSEC_INSTALL_STEP}' step must install into the GOBIN path the scan steps execute",
        )
        self.assertIn(
            GOSEC_INSTALL_RUN, run_commands(install),
            f"the '{GOSEC_INSTALL_STEP}' step must be a version-pinned go install of gosec",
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

    def test_the_self_test_runs_the_prs_own_copies_in_its_own_job(self):
        doc = yaml.safe_load(WORKFLOW.read_text())
        self.assertIn(
            SELFTEST_JOB,
            doc["jobs"],
            "go-security-analysis.yml must keep a gosec-gate-selftest job for the gate's self-test",
        )
        # The self-test must NOT run in the gosec job: it executes the PR's
        # own test code, and the gosec job runs nothing from the PR head
        # (#29013) — not even after the verdict. (#29210 has since deleted
        # the gosec binary's actions cache, the one thing a post-verdict
        # step could still have poisoned; the split now stands on its own.)
        for step in job_steps():
            self.assertNotIn(
                UNIT_TEST,
                run_commands(step),
                "the gate's self-test must not run inside the gosec job; it runs in "
                f"the {SELFTEST_JOB} job",
            )
        selftest_steps = doc["jobs"][SELFTEST_JOB].get("steps", [])
        self.assertTrue(
            any(UNIT_TEST in run_commands(s) for s in selftest_steps),
            f"the {SELFTEST_JOB} job must run the gate's self-test on the PR's own copies",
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


class SelfNarrowingPullRequest(unittest.TestCase):
    """The scope selection must come from the base branch's scripts (#29013).

    gosec-scope.sh picks the packages the scan visits, and its output is
    substituted verbatim into the scan command lines, so a pull request's
    own copies could narrow its own scan down to nothing. The workflow runs
    the base branch's pair extracted into the trusted tree, which only works
    because the script resolves affected-go-packages.sh next to ITSELF
    rather than through GITHUB_WORKSPACE — the untangling #28988 left as
    residual. The fixture below proves that resolution: a pull request whose
    workspace holds a neutered affected-go-packages.sh is still selected by
    the trusted sibling.
    """

    def test_the_scope_script_resolves_its_dependency_next_to_itself(self):
        # The pre-#29013 shape: the dependency came from the checkout.
        self.assertNotIn(
            '"$GITHUB_WORKSPACE/.github/scripts/affected-go-packages.sh"',
            SCOPE.read_text(),
            "gosec-scope.sh must not resolve affected-go-packages.sh through GITHUB_WORKSPACE",
        )
        with tempfile.TemporaryDirectory() as tmp:
            repo = pathlib.Path(tmp) / "repo"
            (repo / "src/pkg/x").mkdir(parents=True)
            (repo / "src/pkg/x/x.go").write_text("package x\n")
            # The pull request's own copy, neutered: it records that it ran
            # and pretends exactly one tiny package is affected.
            (repo / ".github/scripts").mkdir(parents=True)
            (repo / ".github/scripts/affected-go-packages.sh").write_text(
                '#!/usr/bin/env bash\nprintf "workspace" > "$MARKER"\n'
                'printf \'./pkg/x\\n\' > "$3"\n')
            git(repo, "init", "-q", "-b", "main")
            git(repo, "config", "user.email", "scope@example.com")
            git(repo, "config", "user.name", "scope test")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "base")
            git(repo, "checkout", "-q", "-b", "pr")
            (repo / "src/pkg/y").mkdir(parents=True)
            (repo / "src/pkg/y/y.go").write_text("package y\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-qm", "code change")
            pr_head = git(repo, "rev-parse", "HEAD").strip()
            git(repo, "checkout", "-q", "main")
            git(repo, "merge", "-q", "--no-ff", "-m", "merge", "pr")
            # The trusted tree: the real scope script with a sibling
            # affected-go-packages.sh that records that IT ran.
            trusted = pathlib.Path(tmp) / "trusted" / ".github" / "scripts"
            trusted.mkdir(parents=True)
            shutil.copy(SCOPE, trusted / "gosec-scope.sh")
            (trusted / "affected-go-packages.sh").write_text(
                '#!/usr/bin/env bash\nprintf "sibling" > "$MARKER"\n'
                'printf \'./pkg/x\\n\' > "$3"\n')
            out = pathlib.Path(tmp) / "out"
            out.mkdir()
            marker = pathlib.Path(tmp) / "marker"
            env = dict(os.environ)
            env.update({
                "GITHUB_EVENT_NAME": "pull_request",
                "GITHUB_WORKSPACE": str(repo),
                "PR_HEAD_SHA": pr_head,
                "MARKER": str(marker),
            })
            env.pop("INTEGRATION_CANDIDATE", None)
            env.pop("SELECTION_SWITCH", None)
            judged = subprocess.run(
                ["bash", str(trusted / "gosec-scope.sh"), str(out)],
                cwd=repo, capture_output=True, text=True, env=env)
            self.assertEqual(judged.returncode, 0, judged.stdout + judged.stderr)
            self.assertEqual(
                marker.read_text(), "sibling",
                "the trusted gosec-scope.sh must run the trusted sibling, never the "
                "pull request's own affected-go-packages.sh",
            )


if __name__ == "__main__":
    unittest.main()
