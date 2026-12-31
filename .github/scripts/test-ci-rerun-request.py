#!/usr/bin/env python3
"""Tests for .github/workflows/ci-rerun-request.yml (#27894).

Runs the workflow's own shell script against a fake `gh`, and checks the
properties that keep the workflow safe: its trigger, its permissions, and that
it neither checks out code nor pastes payload text into the script.

Usage: python3 .github/scripts/test-ci-rerun-request.py
"""

import json
import os
import re
import subprocess
import tempfile
import textwrap
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
WORKFLOW = os.path.join(HERE, "..", "workflows", "ci-rerun-request.yml")
REPO = "o/r"
HEAD = "a" * 40
APP = "hivecommons-hive[bot]"

with open(WORKFLOW, encoding="utf-8") as fh:
    TEXT = fh.read()
# The script is the last block of the file.
SCRIPT = textwrap.dedent(TEXT.split("        run: |\n", 1)[1])
CODE = "\n".join(line for line in TEXT.splitlines() if not line.lstrip().startswith("#"))

FAKE_GH = """#!/usr/bin/env python3
import json, os, subprocess, sys
state = json.load(open(os.environ["FAKE_STATE"]))
args = sys.argv[2:]
if args[:2] == ["-X", "POST"]:
    with open(os.environ["FAKE_POSTS"], "a") as fh:
        fh.write(args[2] + "\\n")
    sys.exit(1 if state.get("refuse") else 0)
if args[0] not in state["get"]:
    sys.exit("HTTP 404")
out = json.dumps(state["get"][args[0]])
if "--jq" in args:
    out = subprocess.run(["jq", "-r", args[args.index("--jq") + 1]], input=out,
                         capture_output=True, text=True, check=True).stdout
print(out)
"""


class RequestTest(unittest.TestCase):
    def request(self, sender=APP, pr=None, run=None, roles=None, refuse=False, job=None, **env):
        """Run the script; returns (exit code, POSTed paths, output)."""
        get = {
            "repos/o/r/pulls/7": {"state": "open", "head": {"sha": HEAD}, "labels": [], **(pr or {})},
            "repos/o/r/actions/runs/99": {"event": "pull_request", "head_sha": HEAD, "status": "completed",
                                          "conclusion": "failure", "run_attempt": 1, **(run or {})},
        }
        get["repos/o/r/actions/jobs/55"] = {"run_id": 99, "run_attempt": 1, "status": "in_progress",
                                            "conclusion": "success", **(job or {})}
        for login, role in (roles or {}).items():
            get["repos/o/r/collaborators/%s/permission" % login] = {"permission": role}
        with tempfile.TemporaryDirectory() as tmp:
            gh, state, posts = (os.path.join(tmp, n) for n in ("gh", "state.json", "posts"))
            with open(gh, "w", encoding="utf-8") as fh:
                fh.write(FAKE_GH)
            os.chmod(gh, 0o755)
            with open(state, "w", encoding="utf-8") as fh:
                json.dump({"get": get, "refuse": refuse}, fh)
            open(posts, "w", encoding="utf-8").close()
            full = {**os.environ, "PATH": tmp + os.pathsep + os.environ["PATH"], "FAKE_STATE": state,
                    "FAKE_POSTS": posts, "GITHUB_REPOSITORY": REPO,
                    "GITHUB_STEP_SUMMARY": os.path.join(tmp, "summary"), "SENDER": sender,
                    "APP_LOGINS": APP, "MAX_RERUNS": "2", "REQ_PR": "7", "REQ_HEAD": HEAD,
                    "REQ_RUN": "99", **env}
            proc = subprocess.run(["bash", "-c", SCRIPT], env=full, cwd=tmp, capture_output=True, text=True,
                                  check=False)
            with open(posts, encoding="utf-8") as fh:
                return proc.returncode, fh.read().split(), proc.stdout + proc.stderr

    def assertRefused(self, **kw):
        code, posts, out = self.request(**kw)
        self.assertEqual((code, posts), (1, []), out)

    def assertNothingToDo(self, **kw):
        code, posts, out = self.request(**kw)
        self.assertEqual((code, posts), (0, []), out)

    def test_reruns_the_failed_jobs_for_the_app(self):
        for conclusion, endpoint in (("failure", "rerun-failed-jobs"), ("timed_out", "rerun-failed-jobs"),
                                     ("cancelled", "rerun"), ("stale", "rerun")):
            with self.subTest(conclusion=conclusion):
                code, posts, out = self.request(run={"conclusion": conclusion})
                self.assertEqual((code, posts), (0, ["repos/o/r/actions/runs/99/" + endpoint]), out)

    def test_reruns_one_finished_job_left_unfinished(self):
        run = {"conclusion": "success"}
        code, posts, out = self.request(run=run, REQ_JOB="55")
        self.assertEqual((code, posts), (0, ["repos/o/r/actions/jobs/55/rerun"]), out)
        # A job really running, or one that reported, is left alone.
        self.assertNothingToDo(run=run, job={"conclusion": None}, REQ_JOB="55")
        self.assertNothingToDo(run=run, job={"status": "completed"}, REQ_JOB="55")
        self.assertNothingToDo(run=run, job={"run_attempt": 2}, REQ_JOB="55")
        self.assertNothingToDo(run={"conclusion": "action_required"}, REQ_JOB="55")
        self.assertRefused(run=run, job={"run_id": 98}, REQ_JOB="55")
        self.assertRefused(run={"conclusion": "success", "run_attempt": 3}, job={"run_attempt": 3}, REQ_JOB="55")
        self.assertRefused(run=run, REQ_JOB="55;id")

    def test_who_may_ask(self):
        for role in ("admin", "write"):
            self.assertEqual(len(self.request(sender="dev", roles={"dev": role})[1]), 1, role)
        for role in ("read", "none"):
            self.assertRefused(sender="dev", roles={"dev": role})
        self.assertRefused(sender="stranger")
        # Another workflow's GITHUB_TOKEN can send this event too.
        self.assertRefused(sender="github-actions[bot]")
        self.assertRefused(sender="hivecommons-hive")

    def test_bound_is_the_run_attempt(self):
        self.assertEqual(len(self.request(run={"run_attempt": 2})[1]), 1)
        self.assertRefused(run={"run_attempt": 3})
        self.assertRefused(MAX_RERUNS="0")
        self.assertRefused(MAX_RERUNS="x")

    def test_only_a_red_pull_request_run_on_the_current_head(self):
        self.assertRefused(run={"event": "push"})
        self.assertRefused(run={"event": "pull_request_target"})
        self.assertRefused(run={"head_sha": "b" * 40})
        self.assertNothingToDo(run={"status": "in_progress", "conclusion": None})
        self.assertNothingToDo(run={"conclusion": "success"})
        self.assertNothingToDo(run={"conclusion": "action_required"})
        self.assertNothingToDo(pr={"state": "closed"})
        self.assertNothingToDo(pr={"head": {"sha": "b" * 40}})
        self.assertRefused(pr={"labels": [{"name": "sentinel-alert"}]})

    def test_payload_is_data(self):
        for bad in ("", "0", "7/../8", "$(touch x)", "7\n8", "7;id"):
            with self.subTest(bad=bad):
                self.assertRefused(REQ_PR=bad)
                self.assertRefused(REQ_RUN=bad)
        self.assertRefused(REQ_HEAD="v6")
        self.assertRefused(sender="a/../b")

    def test_a_refusal_by_github_fails_the_job(self):
        code, posts, _ = self.request(refuse=True)
        self.assertEqual((code, len(posts)), (1, 1))


class SafetyTest(unittest.TestCase):
    def test_only_trigger_is_the_dispatch(self):
        block = re.search(r"^on:\n((?:  .*\n)+)", CODE, re.M).group(1)
        self.assertEqual(block.split(), ["repository_dispatch:", "types:", "[hive.ci-rerun.v1]"])

    def test_permissions_are_minimal(self):
        self.assertIn("\npermissions: {}\n", CODE)
        block = re.search(r"^    permissions:\n((?:      .*\n)+)", CODE, re.M).group(1)
        self.assertEqual(re.findall(r"^\s+([a-z-]+: [a-z]+)", block, re.M),
                         ["actions: write", "pull-requests: read"])

    def test_no_checkout_no_action_no_interpolation(self):
        self.assertNotIn("uses:", CODE)
        self.assertNotRegex(CODE, r"\bgit (clone|fetch|checkout)\b|gh pr checkout")
        self.assertNotIn("${{", SCRIPT)


if __name__ == "__main__":
    unittest.main(verbosity=2)
