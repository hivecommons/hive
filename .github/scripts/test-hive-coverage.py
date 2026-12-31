#!/usr/bin/env python3
"""Offline tests for hive-coverage.py (#28675).

Beyond the unit tests, GuardStepRuns runs the "Guard the publish target"
step of .github/workflows/coverage-report.yml exactly as the publish job
does — extracted from the shipped YAML, with a fake gh and git on PATH —
because no other gate reaches inline workflow scripts (the extract-and-run
pattern the applier approval suite in src/pkg/github uses).
"""
import contextlib
import importlib.util
import io
import json
import os
import pathlib
import shutil
import subprocess
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("hive_coverage", HERE / "hive-coverage.py")
hc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(hc)

TS = "2026-12-30T12:00:00Z"


class BuildTests(unittest.TestCase):
    def test_go(self):
        d = hc.build("go", "mode: set\na.go:1.1,2.2 3 1\nb.go:1.1,2.2 1 0\n", "go test -cover", TS)
        self.assertEqual((d["percent"], d["basis"]), (75.0, "statement"))
        self.assertEqual(hc.validate(d), [])

    def test_go_merges_duplicate_blocks(self):
        d = hc.build("go", "mode: count\na.go:1.1,2.2 2 0\na.go:1.1,2.2 2 5\n", "go", TS)
        self.assertEqual(d["percent"], 100.0)

    def test_lcov(self):
        d = hc.build("lcov", "LF:10\nLH:5\nend_of_record\nLF:10\nLH:10\n", "vitest", TS)
        self.assertEqual((d["percent"], d["basis"]), (75.0, "line"))

    def test_cobertura(self):
        d = hc.build("cobertura", '<coverage line-rate="0.8123"></coverage>', "pytest-cov", TS)
        self.assertEqual(d["percent"], 81.23)

    def test_jacoco(self):
        xml = '<report><counter type="BRANCH" missed="1" covered="1"/><counter type="LINE" missed="1" covered="3"/></report>'
        self.assertEqual(hc.build("jacoco", xml, "JaCoCo", TS)["percent"], 75.0)

    def test_empty_input_rejected(self):
        for fmt in ("go", "lcov"):
            with self.assertRaises(ValueError):
                hc.build(fmt, "", "t", TS)


class BranchGuardTests(unittest.TestCase):
    def test_default_branch_refused(self):
        self.assertIn("default branch", hc.branch_refusal("trunk-x", "trunk-x"))
        self.assertIn("default branch", hc.branch_refusal("refs/heads/dev", "dev"))

    def test_release_lines_refused(self):
        for b in ("main", "master", "v6", "1.2", "Main", "MAIN", "V6", "Release-2",
                  "release/1.2", "releases/9", ""):
            self.assertIsNotNone(hc.branch_refusal(b, "other"), b)

    def test_dedicated_branch_allowed(self):
        for b in ("hive-coverage", "quality-badges", "coverage/data"):
            self.assertIsNone(hc.branch_refusal(b, "main"), b)

    def test_protected_branch_refused(self):
        why = hc.branch_refusal("hive-coverage", "main", protected=True)
        self.assertIn("protection rules", why)
        self.assertIsNone(hc.branch_refusal("hive-coverage", "main", protected=False))

    def test_open_change_request_head_refused(self):
        why = hc.branch_refusal("hive-coverage", "main", open_prs=1)
        self.assertIn("open change request", why)
        self.assertIn("2 open change request",
                      hc.branch_refusal("hive-coverage", "main", open_prs=2))
        self.assertIsNone(hc.branch_refusal("hive-coverage", "main", open_prs=0))

    def test_unguarded_dedicated_branch_allowed(self):
        self.assertIsNone(hc.branch_refusal("hive-coverage", "main", protected=False, open_prs=0))

    def test_name_refusals_reported_first(self):
        self.assertIn("default branch",
                      hc.branch_refusal("main", "main", protected=True, open_prs=1))
        self.assertIn("release line", hc.branch_refusal("v6", "main", protected=True))

    def test_cli_flags(self):
        base = ["check-branch", "--branch", "hive-coverage", "--default", "main"]
        self.assertEqual(hc.main(base + ["--protected", "true"]), 1)
        self.assertEqual(hc.main(base + ["--open-prs", "1"]), 1)
        self.assertEqual(hc.main(base + ["--protected", "false", "--open-prs", "0"]), 0)

    def test_cli_rejects_unreadable_protection_state(self):
        # gh --jq prints "null" when the field is missing; an unreadable
        # protection state must fail closed, not pass the guard.
        with self.assertRaises(SystemExit):
            hc.main(["check-branch", "--branch", "hive-coverage", "--default", "main",
                     "--protected", "null"])


class BuildCliTests(unittest.TestCase):
    def test_missing_report_file_clear_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            missing = str(pathlib.Path(tmp) / "jacoco.xml")
            out = str(pathlib.Path(tmp) / "hive-coverage.json")
            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                rc = hc.main(["build", "--format", "jacoco", "--input", missing,
                              "--tool", "JaCoCo", "--out", out])
            self.assertEqual(rc, 1)
            self.assertIn("jacoco.xml", err.getvalue())
            self.assertNotIn("Traceback", err.getvalue())
            self.assertFalse(pathlib.Path(out).exists())


# The publish-target guard of .github/workflows/coverage-report.yml, run as
# the workflow ships it. The fakes below answer the two GitHub API lookups
# and git ls-remote from environment variables, in the API's real shapes.

FAKE_GH = '''#!/usr/bin/env python3
import json
import os
import sys

args = sys.argv[1:]
if args[:1] != ["api"]:
    print("fake gh: only 'api' is supported", file=sys.stderr)
    sys.exit(1)
path = args[1]
jq = args[args.index("--jq") + 1] if "--jq" in args else None
log = os.environ.get("FAKE_GH_LOG")
if log:
    with open(log, "a", encoding="utf-8") as fh:
        fh.write(path + "\\n")
if "/pulls" in path:
    n = int(os.environ.get("FAKE_OPEN_PRS", "0"))
    print(len([{}] * n) if jq == "length" else json.dumps([{}] * n))
elif "/branches/" in path:
    if os.environ.get("FAKE_BRANCH_API_FAIL") == "1":
        print("fake gh: HTTP 500 reading the branch", file=sys.stderr)
        sys.exit(1)
    protected = os.environ.get("FAKE_PROTECTED", "false") == "true"
    if jq == ".protected":
        print("true" if protected else "false")
    else:
        print(json.dumps({"protected": protected}))
else:
    default = os.environ.get("FAKE_DEFAULT", "main")
    print(default if jq == ".default_branch" else json.dumps({"default_branch": default}))
'''

FAKE_GIT = '''#!/usr/bin/env python3
import os
import sys

if sys.argv[1:2] == ["ls-remote"]:
    # git ls-remote --exit-code --heads origin <branch>: exit 0 = the branch
    # exists, 2 = no matching refs (git's reserved code for it), anything
    # else (e.g. 128 on transport/auth failure) = the probe could not tell.
    default = "0" if os.environ.get("FAKE_BRANCH_EXISTS") == "1" else "2"
    sys.exit(int(os.environ.get("FAKE_LS_REMOTE_EXIT", default)))
print("fake git: only ls-remote is supported", file=sys.stderr)
sys.exit(1)
'''


def step_script(step_name):
    """The run: script of `step_name` in coverage-report.yml.

    The block is cut on the YAML block scalar's own indentation rule —
    content lines keep at least the first content line's indent, and any
    dedent to the run: key's level or below ends it — so blank lines inside
    the script survive and a reformat of the workflow cannot silently
    truncate what is tested.
    """
    lines = (HERE.parent / "workflows" / "coverage-report.yml").read_text(
        encoding="utf-8").split("\n")
    idx = next((i for i, line in enumerate(lines)
                if line.strip() == "- name: %s" % step_name), None)
    if idx is None:
        raise AssertionError("coverage-report.yml has no %r step" % step_name)
    step_indent = len(lines[idx]) - len(lines[idx].lstrip(" "))
    step_prefix = " " * step_indent + "- "
    run_idx = None
    for i in range(idx + 1, len(lines)):
        line = lines[i]
        if line.strip() and (line.startswith(step_prefix)
                              or len(line) - len(line.lstrip(" ")) <= step_indent):
            break  # the next step, or a dedent past this step's level
        if line.strip() == "run: |":
            run_idx = i
            break
    if run_idx is None:
        raise AssertionError("%r step has no run: block" % step_name)
    run_indent = len(lines[run_idx]) - len(lines[run_idx].lstrip(" "))
    body, content_indent = [], None
    for line in lines[run_idx + 1:]:
        if not line.strip():
            body.append("")
            continue
        indent = len(line) - len(line.lstrip(" "))
        if indent <= run_indent or (content_indent is not None and indent < content_indent):
            break
        if content_indent is None:
            content_indent = indent
        body.append(line[content_indent:])
    if not [line for line in body if line.strip()]:
        raise AssertionError("%r step has an empty run: block" % step_name)
    return "\n".join(body) + "\n"


class GuardStepRuns(unittest.TestCase):
    """The workflow's publish-target guard, run as the publish job runs it."""

    def setUp(self):
        self.script = step_script("Guard the publish target")
        self.dir = pathlib.Path(tempfile.mkdtemp(prefix="hive-coverage-guard-"))
        self.addCleanup(shutil.rmtree, self.dir, ignore_errors=True)
        bin_dir = self.dir / "bin"
        bin_dir.mkdir()
        for name, body in (("gh", FAKE_GH), ("git", FAKE_GIT)):
            fake = bin_dir / name
            fake.write_text(body, encoding="utf-8")
            fake.chmod(0o755)
        contract = self.dir / ".hive-contract" / ".github" / "scripts"
        contract.mkdir(parents=True)
        shutil.copy2(HERE / "hive-coverage.py", contract / "hive-coverage.py")
        self.gh_log = self.dir / "gh-paths.log"

    def run_guard(self, branch, **facts):
        env = dict(os.environ,
                   PATH=os.pathsep.join([str(self.dir / "bin"), os.environ["PATH"]]),
                   BRANCH=branch, REPO="tester/guard", GH_TOKEN="fake-token",
                   FAKE_GH_LOG=str(self.gh_log),
                   **{k: str(v) for k, v in facts.items()})
        return subprocess.run(["bash", "-c", self.script], cwd=self.dir, env=env,
                              capture_output=True, text=True)

    def test_new_branch_allowed(self):
        # The usual first publish: the branch does not exist yet, so it has
        # neither protection rules nor open change requests.
        r = self.run_guard("hive-coverage", FAKE_DEFAULT="main", FAKE_BRANCH_EXISTS="0")
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_protected_branch_refused(self):
        r = self.run_guard("hive-coverage", FAKE_DEFAULT="main", FAKE_BRANCH_EXISTS="1",
                           FAKE_PROTECTED="true")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("protection rules", r.stderr)

    def test_open_change_request_head_refused(self):
        r = self.run_guard("hive-coverage", FAKE_DEFAULT="main", FAKE_BRANCH_EXISTS="1",
                           FAKE_PROTECTED="false", FAKE_OPEN_PRS="2")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("open change request", r.stderr)

    def test_default_branch_refused(self):
        r = self.run_guard("main", FAKE_DEFAULT="main", FAKE_BRANCH_EXISTS="1",
                           FAKE_PROTECTED="false")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("default branch", r.stderr)

    def test_existing_branch_with_unreadable_state_refuses(self):
        # Fail closed: a branch that exists but whose protection state cannot
        # be read must not publish.
        r = self.run_guard("hive-coverage", FAKE_DEFAULT="main", FAKE_BRANCH_EXISTS="1",
                           FAKE_BRANCH_API_FAIL="1")
        self.assertNotEqual(r.returncode, 0)

    def test_ls_remote_transport_failure_refuses(self):
        # git reserves exit 2 for "no matching refs" and exits 128 on
        # transport/auth failure; only exit 2 may take the new-branch path.
        # A probe that could not tell must refuse, not treat the branch as
        # new and publish un-inspected.
        for probe in ("128", "1"):
            with self.subTest(probe=probe):
                r = self.run_guard("hive-coverage", FAKE_DEFAULT="main",
                                   FAKE_LS_REMOTE_EXIT=probe)
                self.assertNotEqual(r.returncode, 0)
                self.assertIn("ls-remote", r.stderr)

    def test_ls_remote_exit_2_still_takes_the_new_branch_path(self):
        # The reserved no-matching-refs exit keeps its meaning even when
        # spelled explicitly: a not-yet-existing branch publishes.
        r = self.run_guard("hive-coverage", FAKE_DEFAULT="main", FAKE_LS_REMOTE_EXIT="2")
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_slashed_branch_reaches_the_api_as_one_segment(self):
        r = self.run_guard("coverage/data", FAKE_DEFAULT="main", FAKE_BRANCH_EXISTS="1",
                           FAKE_PROTECTED="false")
        self.assertEqual(r.returncode, 0, r.stderr)
        paths = self.gh_log.read_text(encoding="utf-8").splitlines()
        self.assertTrue(any(p.endswith("/branches/coverage%2Fdata") for p in paths),
                        paths)


class ValidateTests(unittest.TestCase):
    good = {"version": 1, "percent": 50, "basis": "line", "tool": "x", "timestamp": TS}

    def test_good(self):
        self.assertEqual(hc.validate(self.good), [])

    def test_bad_fields(self):
        for k, v in (("version", 2), ("percent", 101), ("percent", True), ("basis", "path"),
                     ("tool", " "), ("timestamp", "yesterday")):
            self.assertTrue(hc.validate(dict(self.good, **{k: v})), (k, v))

    def test_not_object(self):
        self.assertTrue(hc.validate([]))

    def test_read_contract(self):
        self.assertIsNotNone(hc.read_contract(json.dumps(self.good)))
        self.assertIsNone(hc.read_contract("{not json"))
        self.assertIsNone(hc.read_contract(json.dumps(dict(self.good, percent=-1))))
        self.assertIsNone(hc.read_contract(None))


if __name__ == "__main__":
    unittest.main()
