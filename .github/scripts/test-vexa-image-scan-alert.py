#!/usr/bin/env python3
"""Hermetic tests for vexa-image-scan-alert.py (#28567). No network.

    python3 .github/scripts/test-vexa-image-scan-alert.py
"""

import contextlib
import importlib.util
import io
import os
import pathlib
import re
import unittest
from unittest import mock

HERE = pathlib.Path(__file__).resolve().parent
WORKFLOW = HERE.parent / "workflows" / "vexa-image-scan-alert.yml"

spec = importlib.util.spec_from_file_location("scan_alert", HERE / "vexa-image-scan-alert.py")
alert = importlib.util.module_from_spec(spec)
spec.loader.exec_module(alert)

ISSUES = "repos/hivecommons/hive/issues"


def run(day, conclusion, status="completed", number=1):
    return {"id": number, "created_at": "2026-12-%02dT06:57:19Z" % day, "status": status,
            "conclusion": conclusion,
            "html_url": "https://github.com/hivecommons/vexa/actions/runs/%d" % number}


def issue(number=77, title=alert.TRACKING_TITLE, **extra):
    return dict({"number": number, "title": title}, **extra)


class FakeApi:
    """Serves runs, jobs and open issues; records writes."""

    def __init__(self, scheduled=(), dispatched=(), issues=(), fail=""):
        self.runs = {"schedule": list(scheduled), "workflow_dispatch": list(dispatched)}
        self.issues = list(issues)
        self.fail = fail
        self.issue_queries = []
        self.writes = []

    def get(self, path, params):
        if self.fail and self.fail in path:
            raise alert.AlertError("gh api %s failed: HTTP 503" % path)
        if path == "repos/hivecommons/vexa/actions/workflows/quorum-image-cve-scan.yml/runs":
            assert params["branch"] == "main"
            return {"workflow_runs": self.runs[params["event"]]}
        if path.endswith("/jobs"):
            return {"jobs": [{"name": "scan vexa-runtime", "conclusion": "failure"},
                             {"name": "scan vexa-bot", "conclusion": "success"},
                             {"name": "scan nginx@sha256:0", "conclusion": "cancelled"},
                             {"name": "built image list", "conclusion": "skipped"}]}
        if path == ISSUES:
            self.issue_queries.append(params)
            return self.issues
        raise AssertionError("unexpected GET %s" % path)

    def post(self, path, body):
        self.writes.append(("POST", path, body))
        return {"number": 4242}

    def patch(self, path, body):
        self.writes.append(("PATCH", path, body))
        return {}


def run_main(api, *argv):
    out, err = io.StringIO(), io.StringIO()
    with mock.patch.dict(os.environ, {"GITHUB_REPOSITORY": "hivecommons/hive"}, clear=True), \
            contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = alert.main(list(argv), api=api)
    return code, out.getvalue(), err.getvalue()


class Tracking(unittest.TestCase):
    def test_a_failed_scan_opens_one_issue_naming_the_failed_jobs(self):
        api = FakeApi([run(28, "failure")])
        code, out, _ = run_main(api)
        self.assertEqual(code, 0)
        self.assertIn("tracking issue: opened #4242", out)
        [(method, path, body)] = api.writes
        self.assertEqual((method, path), ("POST", ISSUES))
        self.assertEqual(body["title"], alert.TRACKING_TITLE)
        self.assertEqual(body["labels"], alert.TRACKING_LABELS)
        self.assertIn("- `scan vexa-runtime`\n", body["body"])
        self.assertIn("- `scan nginx@sha256:0`\n", body["body"])
        self.assertNotIn("vexa-bot", body["body"])
        self.assertNotIn("built image list", body["body"])

    def test_the_issue_declares_the_fix_repository_so_the_task_token_targets_vexa(self):
        # The fix belongs in vexa while the issue lives here, so the body
        # must carry the machine-readable declaration a task session's push
        # credential is minted from (#29468); prose naming vexa is not read.
        api = FakeApi([run(28, "failure")])
        code, out, _ = run_main(api)
        self.assertEqual(code, 0)
        self.assertIn("tracking issue: opened #4242", out)
        [(method, path, body)] = api.writes
        self.assertEqual((method, path), ("POST", ISSUES))
        self.assertIn("Fix repository: hivecommons/vexa\n", body["body"])

    def test_every_other_unsuccessful_end_alerts_too(self):
        for conclusion in ("cancelled", "timed_out", "startup_failure"):
            api = FakeApi([run(28, conclusion)])
            run_main(api)
            self.assertEqual([w[0] for w in api.writes], ["POST"], conclusion)

    def test_a_scan_that_stays_red_edits_the_open_issue(self):
        api = FakeApi([run(28, "failure")], issues=[issue(90), issue(77)])
        run_main(api)
        [(method, path, body)] = api.writes
        self.assertEqual((method, path, list(body)), ("PATCH", ISSUES + "/77", ["body"]))

    def test_a_passing_scan_closes_the_open_issue(self):
        api = FakeApi([run(21, "failure"), run(28, "success", number=9)], issues=[issue()])
        run_main(api)
        self.assertEqual([w[:2] for w in api.writes],
                         [("POST", ISSUES + "/77/comments"), ("PATCH", ISSUES + "/77")])
        self.assertIn("/actions/runs/9", api.writes[0][2]["body"])
        self.assertEqual(api.writes[1][2], {"state": "closed", "state_reason": "completed"})

    def test_a_passing_scan_with_no_open_issue_does_nothing(self):
        api = FakeApi([run(28, "success")])
        self.assertEqual(run_main(api)[0], 0)
        self.assertEqual(api.writes, [])

    def test_only_an_exact_title_by_the_workflow_token_is_ours(self):
        api = FakeApi([run(28, "success")],
                      issues=[issue(1, "vexa: something else"), issue(2, pull_request={})])
        run_main(api)
        self.assertEqual(api.writes, [])
        self.assertEqual(api.issue_queries[0]["creator"], "github-actions[bot]")
        self.assertEqual(api.issue_queries[0]["state"], "open")


class DispatchedScans(unittest.TestCase):
    def test_a_later_passing_dispatch_closes_the_issue(self):
        api = FakeApi([run(28, "failure")], [run(30, "success", number=5)], [issue()])
        run_main(api)
        self.assertIn("/actions/runs/5", api.writes[0][2]["body"])
        self.assertEqual(api.writes[1][2]["state"], "closed")

    def test_an_earlier_or_unfinished_or_failed_dispatch_does_not(self):
        for other in (run(27, "success"), run(30, None, "in_progress"), run(30, "failure")):
            api = FakeApi([run(28, "failure")], [other], [issue()])
            run_main(api)
            self.assertEqual([list(w[2]) for w in api.writes], [["body"]], other)

    def test_a_failed_dispatch_after_a_green_schedule_opens_nothing(self):
        api = FakeApi([run(28, "success")], [run(30, "failure")])
        run_main(api)
        self.assertEqual(api.writes, [])


class NothingChanges(unittest.TestCase):
    def test_while_the_scheduled_scan_is_running(self):
        api = FakeApi([run(21, "failure"), run(28, None, "in_progress")], issues=[issue()])
        code, out, _ = run_main(api)
        self.assertEqual((code, api.writes), (0, []))
        self.assertIn("still running", out)

    def test_when_a_lookup_fails(self):
        for part in ("/runs", "/jobs", "/issues"):
            api = FakeApi([run(28, "failure")], issues=[issue()], fail=part)
            code, _, err = run_main(api)
            self.assertEqual((code, api.writes), (1, []), part)
            self.assertIn("::error::", err)

    def test_when_there_is_no_scheduled_run_which_is_an_error_not_a_pass(self):
        api = FakeApi([], [run(30, "success")], [issue()])
        code, _, err = run_main(api)
        self.assertEqual((code, api.writes), (1, []))
        self.assertIn("no scheduled run", err)

    def test_on_a_dry_run(self):
        api = FakeApi([run(28, "failure")], issues=[issue()])
        code, out, _ = run_main(api, "--dry-run")
        self.assertEqual((code, api.writes), (0, []))
        self.assertIn("scan vexa-runtime", out)


class WorkflowContract(unittest.TestCase):
    def setUp(self):
        self.code = "\n".join(line for line in WORKFLOW.read_text(encoding="utf-8").splitlines()
                              if not line.lstrip().startswith("#"))

    def test_only_the_check_job_can_write_and_only_issues(self):
        granted = re.findall(r"^\s+([a-z-]+): (read|write)$", self.code, re.M)
        self.assertEqual([g for g in granted if g[1] == "write"], [("issues", "write")])
        self.assertIn("if: github.event_name != 'pull_request'", self.code)

    def test_uses_no_secrets(self):
        self.assertNotIn("secrets.", self.code)

    def test_actions_are_pinned_by_sha(self):
        uses = re.findall(r"^\s*-?\s*uses:\s*(\S+)", self.code, re.M)
        self.assertTrue(uses)
        for ref in uses:
            self.assertRegex(ref, r"@[0-9a-f]{40}$")


if __name__ == "__main__":
    unittest.main()
