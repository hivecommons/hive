#!/usr/bin/env python3
"""Hermetic tests for fleet-schedule-watch.py (#28561).

No network: the watched runs, the failed jobs and the open tracking issue are
fixtures shaped like the real API payloads (the four failing Mondays the
issue was filed over). The workflow contract at the bottom keeps the watch
wired the way static-model-freshness.yml is: hermetic tests on every PR that
touches the machinery, the reporting job off pull requests, and no
workflow-wide issues grant.

    python3 .github/scripts/test-fleet-schedule-watch.py
"""

import importlib.util
import pathlib
import unittest

HERE = pathlib.Path(__file__).resolve().parent
SCRIPT = HERE / "fleet-schedule-watch.py"
WORKFLOW = HERE.parent / "workflows" / "fleet-schedule-watch.yml"

spec = importlib.util.spec_from_file_location("fleetschedulewatch", SCRIPT)
watcher = importlib.util.module_from_spec(spec)
spec.loader.exec_module(watcher)


def make_run(run_id, number, conclusion, created):
    return {
        "id": run_id,
        "run_number": number,
        "event": "schedule",
        "status": "completed",
        "conclusion": conclusion,
        "created_at": created,
        "html_url": (
            "https://github.com/hivecommons/vexa/actions/runs/%d" % run_id
        ),
    }


# The four Mondays hivecommons/hive#28561 was filed over, newest first.
RUNS = [
    make_run(52243654360, 50, "failure", "2026-12-28T06:57:19Z"),
    make_run(50746628906, 36, "failure", "2026-12-21T06:53:42Z"),
    make_run(49232623284, 30, "failure", "2026-12-14T07:07:54Z"),
    make_run(47768164600, 23, "failure", "2026-12-07T06:59:21Z"),
]

FAILED_JOBS = [
    {
        "name": "scan vexa-meet-join-env",
        "url": "https://github.com/hivecommons/vexa/actions/runs/"
        "52243654360/job/145974907701",
    },
    {
        "name": "scan vexa-runtime",
        "url": "https://github.com/hivecommons/vexa/actions/runs/"
        "52243654360/job/145974907702",
    },
]

WATCH = watcher.WATCHES[0]


class MarkerTest(unittest.TestCase):
    def test_reads_run_id(self):
        body = "state\n<!-- fleet-schedule-watch: commented-run=52243654360 -->\n"
        self.assertEqual(watcher.marker_run(body), 52243654360)

    def test_missing_marker(self):
        self.assertIsNone(watcher.marker_run("no marker here"))
        self.assertIsNone(watcher.marker_run(""))
        self.assertIsNone(watcher.marker_run(None))


class ReportTest(unittest.TestCase):
    def test_lists_runs_dates_and_failed_jobs(self):
        body = watcher.render_report(WATCH, RUNS, FAILED_JOBS, 52243654360)
        for number in (50, 36, 30, 23):
            self.assertIn("[%d]" % number, body)
        for date in ("2026-12-28", "2026-12-07"):
            self.assertIn(date, body)
        for job in FAILED_JOBS:
            self.assertIn(job["name"], body)
            self.assertIn(job["url"], body)
        self.assertIn("commented-run=52243654360", body)
        # The workflow link points at the watched repository, not this one.
        self.assertIn(
            "https://github.com/hivecommons/vexa/blob/main/.github/workflows/"
            "quorum-image-cve-scan.yml",
            body,
        )
        # The fix belongs in the watched repository while the issue lives
        # here, so the body must carry the machine-readable declaration a
        # task session's push credential is minted from (#29468).
        self.assertIn("Fix repository: hivecommons/vexa\n", body)

    def test_without_failed_jobs_says_so(self):
        body = watcher.render_report(WATCH, RUNS, [], 52243654360)
        self.assertIn("no failed job was reported", body)


class DecideTest(unittest.TestCase):
    def test_first_failure_opens_the_tracking_issue(self):
        actions = watcher.decide(WATCH, RUNS, FAILED_JOBS, None)
        self.assertEqual(len(actions), 1)
        kind, title, body = actions[0]
        self.assertEqual(kind, "create")
        self.assertEqual(title, WATCH.title)
        # The creation itself is the notification: its marker already names
        # the failing run, so the next daily run stays silent.
        self.assertIn("commented-run=52243654360", body)

    def test_unchanged_failure_neither_comments_nor_edits(self):
        body = watcher.render_report(WATCH, RUNS, FAILED_JOBS, 52243654360)
        issue = {"number": 42, "body": body}
        self.assertEqual(watcher.decide(WATCH, RUNS, FAILED_JOBS, issue), [])

    def test_new_failing_run_comments_once_and_edits(self):
        old_body = watcher.render_report(
            WATCH, RUNS[1:], FAILED_JOBS, 50746628906
        )
        issue = {"number": 42, "body": old_body}
        actions = watcher.decide(WATCH, RUNS, FAILED_JOBS, issue)
        self.assertEqual([a[0] for a in actions], ["comment", "edit"])
        self.assertEqual(actions[0][1], 42)
        self.assertEqual(actions[1][1], 42)
        self.assertIn("commented-run=52243654360", actions[1][2])

    def test_body_drift_without_a_new_run_edits_silently(self):
        body = watcher.render_report(WATCH, RUNS, FAILED_JOBS, 52243654360)
        issue = {"number": 42, "body": body.replace("2026-12-07", "2026-12-06")}
        actions = watcher.decide(WATCH, RUNS, FAILED_JOBS, issue)
        self.assertEqual([a[0] for a in actions], ["edit"])

    def test_success_closes_the_open_issue(self):
        runs = [make_run(53000000001, 57, "success", "2027-01-04T06:58:00Z")]
        runs += RUNS
        issue = {"number": 42, "body": "old state"}
        actions = watcher.decide(WATCH, runs, [], issue)
        self.assertEqual([a[0] for a in actions], ["close"])
        self.assertEqual(actions[0][1], 42)
        self.assertIn("53000000001", actions[0][2])

    def test_success_without_an_issue_does_nothing(self):
        runs = [make_run(53000000001, 57, "success", "2027-01-04T06:58:00Z")]
        self.assertEqual(watcher.decide(WATCH, runs, [], None), [])

    def test_cancelled_run_leaves_the_issue_alone(self):
        # A cancelled or startup-failing run is infrastructure, not a green
        # scan: closing the tracking issue on it would hide an unresolved
        # failure (#28561's whole point).
        runs = [make_run(53000000002, 58, "cancelled", "2027-01-11T06:58:00Z")]
        runs += RUNS
        issue = {"number": 42, "body": "old state"}
        self.assertEqual(watcher.decide(WATCH, runs, [], issue), [])

    def test_timed_out_run_opens_the_tracking_issue(self):
        # A scan that times out week after week is exactly the silent case
        # this watch exists for (#28561): it is reported like any other
        # failure, never left to idle.
        runs = [make_run(53000000003, 59, "timed_out", "2027-01-18T06:58:00Z")]
        runs += RUNS
        actions = watcher.decide(WATCH, runs, [], None)
        self.assertEqual([a[0] for a in actions], ["create"])
        self.assertIn("commented-run=53000000003", actions[0][2])

    def test_timed_out_run_comments_on_and_edits_the_open_issue(self):
        runs = [make_run(53000000003, 59, "timed_out", "2027-01-18T06:58:00Z")]
        runs += RUNS
        issue = {"number": 42, "body": "old state"}
        actions = watcher.decide(WATCH, runs, [], issue)
        self.assertEqual([a[0] for a in actions], ["comment", "edit"])
        # An unchanged timed-out run, like an unchanged failure, stays quiet.
        body = watcher.render_report(WATCH, runs, [], 53000000003)
        self.assertEqual(
            watcher.decide(WATCH, runs, [], {"number": 42, "body": body}), []
        )

    def test_no_runs_does_nothing_even_with_an_open_issue(self):
        self.assertEqual(watcher.decide(WATCH, [], [], {"number": 42}), [])


class WatchListTest(unittest.TestCase):
    def test_titles_are_stable_and_distinct(self):
        titles = [w.title for w in watcher.WATCHES]
        self.assertEqual(len(titles), len(set(titles)))
        self.assertEqual(
            WATCH.title, "Fleet scheduled-run watch: hivecommons/vexa "
            "image-cve-scan"
        )


class WorkflowContract(unittest.TestCase):
    """The watch must stay wired like static-model-freshness.yml is."""

    def setUp(self):
        self.text = WORKFLOW.read_text(encoding="utf-8")

    def test_selftest_runs_these_tests_on_pull_requests(self):
        self.assertIn("\n  pull_request:", self.text)
        self.assertIn(
            "python3 .github/scripts/test-fleet-schedule-watch.py", self.text
        )

    def test_pull_request_paths_cover_all_three_files(self):
        for path in (
            "'.github/workflows/fleet-schedule-watch.yml'",
            "'.github/scripts/fleet-schedule-watch.py'",
            "'.github/scripts/test-fleet-schedule-watch.py'",
        ):
            self.assertIn(path, self.text)

    def test_reporting_job_never_runs_on_pull_requests(self):
        self.assertIn("if: github.event_name != 'pull_request'", self.text)

    def test_issues_write_is_job_scoped_not_workflow_wide(self):
        self.assertIn("permissions:\n      contents: read\n      issues: write",
                      self.text)
        self.assertNotIn("permissions:\n  issues: write", self.text)

    def test_schedule_is_kept(self):
        self.assertIn("- cron: '33 8 * * *'", self.text)


if __name__ == "__main__":
    unittest.main()
