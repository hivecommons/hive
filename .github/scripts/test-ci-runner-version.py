#!/usr/bin/env python3
"""Hermetic tests for check-ci-runner-version.py (#27017).

No network: the release list, the clock, the issue API and every "checkout"
are fixtures. The contracts at the bottom keep the workflow on a GitHub-hosted
runner with issue-only write access, and keep the checked-in pin, the runbook
and the script's release list in step.

    python3 .github/scripts/test-ci-runner-version.py
"""

import contextlib
import datetime
import importlib.util
import io
import os
import pathlib
import re
import tempfile
import unittest
from unittest import mock

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent.parent
SCRIPT = HERE / "check-ci-runner-version.py"
WORKFLOW = HERE.parent / "workflows" / "ci-runner-version.yml"
IMAGE_WORKFLOW = HERE.parent / "workflows" / "ci-runner-image.yml"
RUNBOOK = ROOT / "src" / "deploy" / "ci-runners" / "README.md"

spec = importlib.util.spec_from_file_location("runner_version", SCRIPT)
guard = importlib.util.module_from_spec(spec)
spec.loader.exec_module(guard)

UTC = datetime.timezone.utc
# The real release dates around the 2026-12-25 outage.
RELEASES = [
    {"tag_name": "v2.339.1", "published_at": "2026-12-16T14:41:58Z"},
    {"tag_name": "v2.339.0", "published_at": "2026-12-10T10:41:57Z"},
    {"tag_name": "v2.338.2", "published_at": "2026-10-26T14:45:12Z"},
    {"tag_name": "v2.338.1", "published_at": "2026-10-22T14:14:46Z", "prerelease": True},
    {"tag_name": "v2.338.0", "published_at": "2026-10-06T13:55:11Z"},
    {"tag_name": "v2.337.0", "published_at": "2026-08-26T14:33:29Z"},
]
OUTAGE = datetime.datetime(2026, 12, 25, 15, 32, tzinfo=UTC)
LAG = guard.DEFAULT_MAX_MINOR_LAG
DAYS = guard.DEFAULT_MAX_BEHIND_DAYS


def at(year, month, day):
    return datetime.datetime(year, month, day, 12, 0, tzinfo=UTC)


def decide(pinned, now, releases=None, lag=LAG, days=DAYS):
    return guard.decide(guard.parse_version(pinned),
                        guard.stable_releases(RELEASES if releases is None else releases),
                        now, lag, days)


def checkout(tmp, runner="2.339.1", base="2.339.1", extra="", base_digest=""):
    """A minimal src/deploy/ci-runners tree; returns its root."""
    root = pathlib.Path(tmp)
    runners = root / "src" / "deploy" / "ci-runners"
    (runners / "lke").mkdir(parents=True)
    (runners / "oke").mkdir()
    image = "ghcr.io/hivecommons/hive-ci-runner:v%s-ubuntu-24.04-toolchain-bake-3" % runner
    (runners / "lke" / "hive-runners-lke-values.yaml").write_text(
        "template:\n  spec:\n    initContainers:\n      - name: stage-runner\n"
        "        image: %s\n    containers:\n      - name: runner\n        image: %s\n" % (image, image),
        encoding="utf-8")
    (runners / "oke" / "hive-runners-oke-values.yaml").write_text(
        "# image: ghcr.io/hivecommons/hive-ci-runner:v2.100.0-ubuntu-24.04-commented-out-1\n"
        "template:\n  spec:\n    containers:\n    - image: %s\n      name: runner\n"
        "    - image: docker:28-dind\n      name: dind\n%s" % (image, extra),
        encoding="utf-8")
    (runners / "Dockerfile").write_text(
        "# ARG RUNNER_BASE_IMAGE=summerwind/actions-runner:v2.100.0-ubuntu-24.04\n"
        "ARG RUNNER_BASE_IMAGE=summerwind/actions-runner:v%s-ubuntu-24.04%s\n"
        "FROM ${RUNNER_BASE_IMAGE}\n" % (base, base_digest), encoding="utf-8")
    return root


class FakeApi:
    """Records writes; serves the release list and the open issues."""

    def __init__(self, issues=None, releases=None, fail=False):
        self.issues = issues or []
        self.releases = RELEASES if releases is None else releases
        self.fail = fail
        self.calls = []

    def get(self, path, params=None):
        if self.fail:
            raise guard.GuardError("gh api %s failed: HTTP 503" % path)
        if path == "repos/actions/runner/releases":
            return self.releases
        if path.endswith("/issues"):
            self.calls.append(("GET", path, params))
            return self.issues if params["page"] == 1 else []
        raise AssertionError("unexpected GET %s" % path)

    def post(self, path, body):
        self.calls.append(("POST", path, body))
        return {"number": 4242}

    def patch(self, path, body):
        self.calls.append(("PATCH", path, body))
        return {}

    @property
    def writes(self):
        return [call for call in self.calls if call[0] != "GET"]


def tracking_issue(number=77, title=None):
    return {"number": number, "title": guard.TRACKING_TITLE if title is None else title,
            "user": {"login": guard.TRACKING_ISSUE_CREATOR}}


def run_main(api, now, tmp, argv=(), env=None):
    environ = {"GITHUB_REPOSITORY": "hivecommons/hive", "DEFAULT_BRANCH": "v6"}
    environ.update(env or {})
    out, err = io.StringIO(), io.StringIO()
    with mock.patch.dict(os.environ, environ, clear=True), \
            contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = guard.main(["--root", str(tmp)] + list(argv), api=api, now=now)
    return code, out.getvalue(), err.getvalue()


class Decision(unittest.TestCase):
    def test_current_pin_is_quiet(self):
        verdict = decide("2.339.1", OUTAGE)
        self.assertFalse(verdict.behind)
        self.assertFalse(verdict.alert)

    def test_pin_ahead_of_the_release_list_is_quiet(self):
        self.assertFalse(decide("2.340.0", OUTAGE).alert)

    def test_the_outage_pin_alerts_on_both_rules(self):
        verdict = decide("2.337.0", OUTAGE)
        self.assertTrue(verdict.alert)
        self.assertEqual(verdict.minor_lag, 2)
        self.assertEqual(verdict.behind_days, 80)
        self.assertEqual(len(verdict.reasons), 2)

    def test_the_guard_would_have_fired_two_months_before_the_outage(self):
        # v2.338.0 came out on 2026-10-06; one minor behind is allowed for 21 days.
        self.assertFalse(decide("2.337.0", at(2026, 10, 20), RELEASES[4:]).alert)
        verdict = decide("2.337.0", at(2026, 10, 29), RELEASES[2:])
        self.assertEqual(verdict.minor_lag, 1)
        self.assertEqual(verdict.reasons, ["a newer release has been out for 22 days (limit 21)"])

    def test_behind_days_boundary_is_exclusive(self):
        release = [{"tag_name": "v2.338.0", "published_at": "2026-10-06T12:00:00Z"}]
        self.assertFalse(decide("2.337.0", at(2026, 10, 27), release).alert)  # day 21
        self.assertTrue(decide("2.337.0", at(2026, 10, 28), release).alert)   # day 22

    def test_days_count_from_the_first_newer_release_not_the_newest(self):
        # Pinned 2.338.2: 2.339.0 has been out 30 days even though 2.339.1 is new.
        verdict = decide("2.338.2", at(2027, 1, 9), [
            {"tag_name": "v2.339.1", "published_at": "2027-01-08T12:00:00Z"},
            {"tag_name": "v2.339.0", "published_at": "2026-12-10T10:41:57Z"},
            {"tag_name": "v2.338.2", "published_at": "2026-10-26T14:45:12Z"},
        ])
        self.assertEqual(verdict.minor_lag, 1)
        self.assertEqual(verdict.behind_days, 30)
        self.assertTrue(verdict.alert)

    def test_a_fresh_patch_release_does_not_alert(self):
        self.assertFalse(decide("2.339.0", at(2026, 12, 20)).alert)

    def test_two_minor_versions_behind_alerts_at_once(self):
        verdict = decide("2.337.0", at(2026, 12, 11), RELEASES[1:2] + RELEASES[5:])
        self.assertEqual(verdict.behind_days, 1)
        self.assertEqual(verdict.reasons, ["2 minor versions behind the newest release (limit 1)"])

    def test_a_major_version_behind_alerts(self):
        verdict = decide("2.339.1", at(2027, 3, 2),
                         [{"tag_name": "v3.0.0", "published_at": "2027-03-01T12:00:00Z"}])
        self.assertIsNone(verdict.minor_lag)
        self.assertIn("different major version (3.0.0)", verdict.reasons[0])

    def test_thresholds_are_parameters(self):
        self.assertFalse(decide("2.337.0", OUTAGE, lag=2, days=90).alert)
        self.assertTrue(decide("2.339.0", at(2026, 12, 20), lag=1, days=2).alert)

    def test_prereleases_and_drafts_are_never_the_newest(self):
        releases = guard.stable_releases([
            {"tag_name": "v2.341.0", "published_at": "2026-12-20T00:00:00Z", "prerelease": True},
            {"tag_name": "v2.340.0", "published_at": "2026-12-19T00:00:00Z", "draft": True},
            {"tag_name": "v2.340.0-rc1", "published_at": "2026-12-18T00:00:00Z"},
            {"tag_name": "v2.342.0", "published_at": None},
            {"tag_name": "v2.339.1", "published_at": "2026-12-16T14:41:58Z"},
        ])
        self.assertEqual(releases, [((2, 339, 1),
                                     datetime.datetime(2026, 12, 16, 14, 41, 58, tzinfo=UTC))])

    def test_versions_compare_numerically(self):
        self.assertFalse(decide("2.339.10", OUTAGE, [
            {"tag_name": "v2.339.9", "published_at": "2026-01-01T00:00:00Z"}]).alert)

    def test_an_empty_release_list_is_an_error_not_a_pass(self):
        for releases in ([], None, [{"tag_name": "v2.339.1", "prerelease": True,
                                     "published_at": "2026-12-16T14:41:58Z"}]):
            with self.assertRaises(guard.GuardError):
                guard.stable_releases(releases)


class Pins(unittest.TestCase):
    def test_reads_image_lines_and_the_dockerfile_default(self):
        with tempfile.TemporaryDirectory() as tmp:
            pins = guard.read_pins(checkout(tmp))
        self.assertEqual([(pin.path, pin.version) for pin in pins], [
            ("src/deploy/ci-runners/lke/hive-runners-lke-values.yaml", (2, 339, 1)),
            ("src/deploy/ci-runners/lke/hive-runners-lke-values.yaml", (2, 339, 1)),
            ("src/deploy/ci-runners/oke/hive-runners-oke-values.yaml", (2, 339, 1)),
            ("src/deploy/ci-runners/Dockerfile", (2, 339, 1)),
        ])
        self.assertEqual(pins[0].image, "ghcr.io/hivecommons/hive-ci-runner")
        self.assertEqual(pins[0].tag, "v2.339.1-ubuntu-24.04-toolchain-bake-3")
        self.assertEqual(pins[-1].image, "summerwind/actions-runner")

    def test_comments_and_other_images_are_not_pins(self):
        with tempfile.TemporaryDirectory() as tmp:
            versions = {pin.version for pin in guard.read_pins(checkout(tmp))}
        self.assertEqual(versions, {(2, 339, 1)})

    def test_the_oldest_pin_is_the_one_checked(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = checkout(tmp, runner="2.339.1", base="2.337.0")
            code, out, _ = run_main(FakeApi(), OUTAGE, root, ["--dry-run"])
        self.assertEqual(code, 0)
        self.assertIn("pinned v2.337.0, newest release v2.339.1", out)

    def test_a_tree_with_no_pin_is_an_error_not_a_pass(self):
        with tempfile.TemporaryDirectory() as tmp:
            (pathlib.Path(tmp) / "src" / "deploy" / "ci-runners").mkdir(parents=True)
            with self.assertRaises(guard.GuardError):
                guard.read_pins(tmp)
            api = FakeApi(issues=[tracking_issue()])
            code, _, err = run_main(api, OUTAGE, tmp)
        self.assertEqual(code, 1)
        self.assertIn("checking nothing", err)
        self.assertEqual(api.writes, [])


class IssueText(unittest.TestCase):
    def body(self, runner="2.337.0", base="2.337.0", branch="v6", base_digest=""):
        with tempfile.TemporaryDirectory() as tmp:
            pins = guard.read_pins(checkout(tmp, runner=runner, base=base,
                                            base_digest=base_digest))
        pinned = min(pin.version for pin in pins)
        verdict = guard.decide(pinned, guard.stable_releases(RELEASES), OUTAGE, LAG, DAYS)
        return guard.render_body(verdict, pins, "hivecommons/hive", branch,
                                 "https://github.com/hivecommons/hive/actions/runs/1")

    def test_names_both_versions_and_the_reasons(self):
        body = self.body()
        self.assertIn("pins actions/runner **v2.337.0**", body)
        self.assertIn("newest release is **v2.339.1**", body)
        self.assertIn("- 2 minor versions behind the newest release (limit 1)", body)
        self.assertIn("- a newer release has been out for 80 days (limit 21)", body)

    def test_gives_the_exact_dispatch_command(self):
        body = self.body()
        self.assertIn("gh workflow run ci-runner-image.yml --repo hivecommons/hive --ref v6 \\", body)
        self.assertIn("-f runner_base_image=summerwind/actions-runner:v2.339.1-ubuntu-24.04 \\", body)
        self.assertIn("-f tag_suffix=toolchain-bake-3", body)
        self.assertNotIn("--ref", self.body(branch=""))

    def test_gives_the_ghcr_tag_to_confirm(self):
        self.assertIn(
            "docker manifest inspect ghcr.io/hivecommons/hive-ci-runner:"
            "v2.339.1-ubuntu-24.04-toolchain-bake-3", self.body())

    def test_lists_every_release_and_the_helm_upgrade(self):
        body = self.body()
        for release in ("hive-runners-lke", "hive-runners-lke-canary",
                        "hive-runners-oke", "testbed-runners-oke"):
            self.assertIn("   - `%s`\n" % release, body)
        self.assertEqual(len(guard.RUNNER_RELEASES), 4)
        self.assertIn("helm upgrade <release> -n <namespace>", body)
        self.assertIn("gha-runner-scale-set --version <chart version>", body)

    def test_lists_each_pinned_file_once_and_points_at_the_runbook(self):
        body = self.body(runner="2.339.1", base="2.337.0")
        self.assertEqual(
            body.count("| `src/deploy/ci-runners/lke/hive-runners-lke-values.yaml` | v2.339.1 |"), 1)
        self.assertIn("| `src/deploy/ci-runners/Dockerfile` | v2.337.0 |", body)
        self.assertIn('`src/deploy/ci-runners/README.md`, section "%s"' % guard.RUNBOOK_SECTION, body)

    def test_text_names_no_cluster_and_notifies_nobody(self):
        body = self.body()
        self.assertNotIn("@", body)
        self.assertNotIn("--kube-context", body)
        self.assertNotIn("--context", body)
        self.assertNotIn("\u2014", body)

    # A digest-pinned base (#28477): the digest belongs to the OLD tag, so the
    # suggested base image must carry the new version on the tag alone and the
    # text must tell the operator to resolve and pin the new digest instead of
    # reusing the stale one.
    def test_a_digest_pinned_base_never_suggests_the_stale_digest(self):
        body = self.body(base_digest="@sha256:" + "a" * 64)
        self.assertIn(
            "-f runner_base_image=summerwind/actions-runner:v2.339.1-ubuntu-24.04 \\", body)
        self.assertIn("digest suffix", body)
        self.assertIn("update the tag and the digest together", body)

    def test_a_digest_pinned_base_still_derives_the_suffix_and_the_ghcr_tag(self):
        body = self.body(base_digest="@sha256:" + "a" * 64)
        self.assertIn("-f tag_suffix=toolchain-bake-3", body)
        self.assertIn(
            "docker manifest inspect ghcr.io/hivecommons/hive-ci-runner:"
            "v2.339.1-ubuntu-24.04-toolchain-bake-3", body)

    def test_a_bare_tag_pin_never_mentions_the_digest_note(self):
        self.assertNotIn("digest suffix", self.body())
        self.assertNotIn("update the tag and the digest together", self.body())


class Tracking(unittest.TestCase):
    def test_opens_one_issue_when_the_pin_falls_behind(self):
        with tempfile.TemporaryDirectory() as tmp:
            api = FakeApi()
            code, out, _ = run_main(api, OUTAGE, checkout(tmp, "2.337.0", "2.337.0"))
        self.assertEqual(code, 0)
        self.assertEqual(len(api.writes), 1)
        method, path, body = api.writes[0]
        self.assertEqual((method, path), ("POST", "repos/hivecommons/hive/issues"))
        self.assertEqual(body["title"], guard.TRACKING_TITLE)
        self.assertEqual(body["labels"], ["ci", "needs-human"])
        self.assertIn("pins actions/runner **v2.337.0**", body["body"])
        self.assertIn("tracking issue: open", out)

    def test_updates_the_open_issue_instead_of_opening_a_second(self):
        with tempfile.TemporaryDirectory() as tmp:
            api = FakeApi(issues=[tracking_issue(90), tracking_issue(77)])
            run_main(api, OUTAGE, checkout(tmp, "2.337.0", "2.337.0"))
        self.assertEqual([(m, p) for m, p, _ in api.writes],
                         [("PATCH", "repos/hivecommons/hive/issues/77")])
        self.assertEqual(list(api.writes[0][2]), ["body"])

    def test_closes_the_issue_when_the_pin_is_current_again(self):
        with tempfile.TemporaryDirectory() as tmp:
            api = FakeApi(issues=[tracking_issue()])
            run_main(api, OUTAGE, checkout(tmp))
        self.assertEqual([(m, p) for m, p, _ in api.writes], [
            ("POST", "repos/hivecommons/hive/issues/77/comments"),
            ("PATCH", "repos/hivecommons/hive/issues/77"),
        ])
        self.assertIn("inside the threshold again. Closing.", api.writes[0][2]["body"])
        self.assertEqual(api.writes[1][2], {"state": "closed", "state_reason": "completed"})

    def test_current_pin_and_no_issue_does_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            api = FakeApi()
            code, out, _ = run_main(api, OUTAGE, checkout(tmp))
        self.assertEqual(code, 0)
        self.assertEqual(api.writes, [])
        self.assertIn("tracking issue: noop", out)

    def test_only_an_exact_title_by_the_workflow_token_matches(self):
        issues = [
            tracking_issue(1, guard.TRACKING_TITLE + " (again)"),
            tracking_issue(2, guard.TRACKING_TITLE.lower()),
            dict(tracking_issue(3), pull_request={}),
        ]
        api = FakeApi(issues=issues)
        self.assertIsNone(guard.find_tracking_issue(api, "hivecommons/hive"))
        self.assertEqual(api.calls[0][2]["creator"], "github-actions[bot]")
        self.assertEqual(api.calls[0][2]["state"], "open")

    def test_dry_run_prints_the_issue_and_writes_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            api = FakeApi(issues=[tracking_issue()])
            code, out, _ = run_main(api, OUTAGE, checkout(tmp, "2.337.0", "2.337.0"), ["--dry-run"])
        self.assertEqual(code, 0)
        self.assertEqual(api.calls, [])
        self.assertIn("## Steps", out)

    def test_a_failed_lookup_fails_the_run_and_changes_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            api = FakeApi(issues=[tracking_issue()], fail=True)
            code, _, err = run_main(api, OUTAGE, checkout(tmp))
        self.assertEqual(code, 1)
        self.assertIn("::error::gh api repos/actions/runner/releases failed", err)
        self.assertEqual(api.writes, [])

    def test_thresholds_and_labels_come_from_the_environment(self):
        with tempfile.TemporaryDirectory() as tmp:
            api = FakeApi()
            run_main(api, OUTAGE, checkout(tmp, "2.337.0", "2.337.0"), env={
                "CI_RUNNER_MAX_MINOR_LAG": "5", "CI_RUNNER_MAX_BEHIND_DAYS": "365"})
            self.assertEqual(api.writes, [])
            run_main(api, at(2026, 12, 20), checkout(tmp + "/b", "2.339.0", "2.339.0"), env={
                "CI_RUNNER_MAX_BEHIND_DAYS": "2", "CI_RUNNER_ALERT_LABELS": "ci"})
            self.assertEqual(api.writes[0][2]["labels"], ["ci"])

    def test_unset_and_empty_variables_mean_the_defaults(self):
        with tempfile.TemporaryDirectory() as tmp:
            api = FakeApi()
            run_main(api, OUTAGE, checkout(tmp, "2.337.0", "2.337.0"), env={
                "CI_RUNNER_MAX_MINOR_LAG": "", "CI_RUNNER_MAX_BEHIND_DAYS": "",
                "CI_RUNNER_ALERT_LABELS": ""})
        self.assertEqual(api.writes[0][2]["labels"], ["ci", "needs-human"])

    def test_a_bad_threshold_is_an_error(self):
        for value in ("soon", "-1", "1.5"):
            with tempfile.TemporaryDirectory() as tmp:
                api = FakeApi()
                code, _, err = run_main(api, OUTAGE, checkout(tmp, "2.337.0", "2.337.0"),
                                        env={"CI_RUNNER_MAX_BEHIND_DAYS": value})
            self.assertEqual(code, 1, value)
            self.assertIn("CI_RUNNER_MAX_BEHIND_DAYS", err)
            self.assertEqual(api.writes, [])


class WorkflowContract(unittest.TestCase):
    """Hosted runner, issue-only write access, no secrets, pinned actions."""

    def setUp(self):
        self.text = WORKFLOW.read_text(encoding="utf-8")
        self.code = "\n".join(line for line in self.text.splitlines()
                              if not line.lstrip().startswith("#"))

    def test_runs_daily_and_on_dispatch(self):
        self.assertIn("- cron: '23 6 * * *'", self.code)
        self.assertIn("\n  workflow_dispatch:", self.code)

    def test_never_runs_on_the_pool_it_guards(self):
        runs_on = re.findall(r"^\s*runs-on:\s*(.+)$", self.code, re.M)
        self.assertEqual(runs_on, ["ubuntu-latest", "ubuntu-latest"])
        self.assertNotIn("HIVE_RUNNER_LABELS", self.code)

    def test_permissions_are_minimal(self):
        granted = re.findall(r"^\s+([a-z-]+): (read|write)$", self.code, re.M)
        self.assertEqual(sorted(set(granted)), [("contents", "read"), ("issues", "write")])
        self.assertEqual(granted.count(("issues", "write")), 1)

    def test_uses_no_secrets(self):
        self.assertNotIn("secrets.", self.code)
        self.assertIn("GH_TOKEN: ${{ github.token }}", self.code)

    def test_actions_are_pinned_by_sha_and_drop_credentials(self):
        uses = re.findall(r"^\s*-?\s*uses:\s*(\S+)", self.code, re.M)
        self.assertTrue(uses)
        for ref in uses:
            self.assertRegex(ref, r"@[0-9a-f]{40}$")
        self.assertEqual(self.code.count("persist-credentials: false"), len(uses))

    def test_issue_job_does_not_run_on_pull_requests(self):
        self.assertIn("if: github.event_name != 'pull_request' && "
                      "vars.HIVE_CI_RUNNER_VERSION_GUARD != 'off'", self.code)
        self.assertIn(".github/scripts/test-ci-runner-version.py", self.code)

    def test_no_branch_filter_so_the_release_line_guard_has_nothing_to_classify(self):
        self.assertNotIn("branches:", self.code)

    def test_the_script_is_not_inlined(self):
        self.assertIn("python3 -I .github/scripts/check-ci-runner-version.py", self.code)


class CheckedInPin(unittest.TestCase):
    """The repository's own files, as the daily run reads them."""

    def setUp(self):
        self.pins = guard.read_pins(ROOT)

    def test_every_checked_in_file_names_one_runner_version(self):
        self.assertEqual(len({pin.version for pin in self.pins}), 1,
                         sorted({(pin.path, pin.version) for pin in self.pins}))

    def test_every_values_file_names_one_image_tag(self):
        tags = {pin.tag for pin in self.pins if pin.image.endswith("/hive-ci-runner")}
        self.assertEqual(len(tags), 1, tags)

    def test_the_pin_is_past_the_version_github_rejected(self):
        self.assertGreater(min(pin.version for pin in self.pins), (2, 337, 0))

    def test_the_image_workflow_default_matches_the_dockerfile(self):
        base = next(pin for pin in self.pins if pin.path.endswith("Dockerfile"))
        self.assertIn("default: %s:%s\n" % (base.image, base.tag),
                      IMAGE_WORKFLOW.read_text(encoding="utf-8"))

    # The base tag is mutable; the registry can serve a different image under
    # it than the one the pin was verified against (#28477). The Dockerfile
    # default (and, through the match test above, the workflow input default)
    # must pin the multi-arch index digest, the way src/Dockerfile pins its
    # golang and node bases.
    def test_the_dockerfile_base_pin_carries_a_digest(self):
        base = next(pin for pin in self.pins if pin.path.endswith("Dockerfile"))
        self.assertRegex(base.tag, r"@sha256:[0-9a-f]{64}\Z", base.tag)

    def test_the_runbook_has_the_symptom_title_and_every_release(self):
        runbook = RUNBOOK.read_text(encoding="utf-8")
        self.assertIn("## Runbook: %s\n" % guard.RUNBOOK_SECTION, runbook)
        self.assertIn("`Outdated`", runbook)
        for release in guard.RUNNER_RELEASES:
            self.assertIn("`%s`" % release, runbook)
        self.assertIn('titled "%s"' % guard.TRACKING_TITLE, " ".join(runbook.split()))


if __name__ == "__main__":
    unittest.main()
