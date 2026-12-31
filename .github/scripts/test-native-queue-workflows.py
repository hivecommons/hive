#!/usr/bin/env python3
"""Structural contracts for required native queue workflows (not a Go runner)."""
import json
import pathlib
import re
import unittest

import yaml

ROOT = pathlib.Path(__file__).resolve().parents[2]
# Contexts the hive posts as commit statuses (src/pkg/prgate, #19040).
VERIFIER_CONTEXTS = ("verify PR contents", "PR Type", "PR Issue")


def workflow(name):
    return yaml.safe_load((ROOT / ".github/workflows" / name).read_text(encoding="utf-8"))


class NativeQueueWorkflows(unittest.TestCase):
    def test_seven_required_contexts_have_unfiltered_group_triggers(self):
        expected = {
            "v2-ci.yml": ["build-and-test"],
            "v2-tests.yml": ["test", "coverage"],
            "go-security-analysis.yml": [
                "golangci-lint",
                "gosec (insecure patterns)",
                "gosec HIGH gate self-test",
                "govulncheck (known vulnerabilities)",
            ],
        }
        for file, contexts in expected.items():
            with self.subTest(file=file):
                data = workflow(file)
                # PyYAML's YAML 1.1 loader interprets the key `on` as True.
                events = data.get("on", data.get(True))
                self.assertEqual(events["merge_group"], {"types": ["checks_requested"]})
                self.assertTrue(all(value == "read" for value in data["permissions"].values()))
                jobs = {job.get("name", key): job for key, job in data["jobs"].items()}
                for context in contexts:
                    self.assertIn(context, jobs)
                    for step in jobs[context].get("steps", []):
                        if step.get("uses", "").startswith("actions/checkout@"):
                            self.assertNotIn("ref", step.get("with", {}))

    def test_group_coverage_is_not_pr_only(self):
        coverage = workflow("v2-tests.yml")["jobs"]["coverage"]
        self.assertIn("github.event_name == 'merge_group'", coverage["if"])
        self.assertNotIn("issues", coverage.get("permissions", {}))
        comment = workflow("v2-tests.yml")["jobs"]["patch-coverage"]
        self.assertIn("github.event_name == 'pull_request'", comment["if"])
        self.assertEqual(comment["permissions"]["issues"], "write")
        self.assertIn(".coverage-tools/.github/scripts/patch-coverage.sh",
                      comment["steps"][-1]["run"])

    def test_owned_gate_uses_trusted_base_not_member_code(self):
        data = workflow("native-queue-policy.yml")
        events = data.get("on", data.get(True))
        # GitHub blocks pull_request_target by default on public repositories
        # from 2026-12-02; the gate only reads, so the plain event suffices.
        self.assertIn("pull_request", events)
        self.assertNotIn("pull_request_target", events)
        self.assertIn("merge_group", events)
        self.assertTrue(all(value == "read" for value in data["permissions"].values()))
        self.assertIn("github.event_name == 'pull_request'", data["concurrency"]["group"])
        self.assertNotIn("pull_request_target", data["concurrency"]["group"])
        # The variable is the first source; fork `pull_request` runs get no
        # repository variables, so the checked-in base-branch config (read by
        # the script from the trusted checkout) is the fallback (#21074).
        self.assertEqual(data["jobs"]["policy"]["env"]["HIVE_PR_GATE_CREATOR_LOGIN"],
                         "${{ vars.HIVE_PR_GATE_CREATOR_LOGIN }}")
        checkout = data["jobs"]["policy"]["steps"][0]["with"]
        self.assertEqual(checkout["ref"],
                         "${{ github.event.merge_group.base_sha || format('refs/heads/{0}', github.event.pull_request.base.ref) }}")
        self.assertFalse(checkout["persist-credentials"])
        manifest = yaml.safe_load((ROOT / ".github/release-lines.yml").read_text(encoding="utf-8"))
        # The admission gate covers the active feature lines (v5 and v6) and
        # not feature-frozen v4, however the manifest spells that: v6 became a
        # `release_lines` entry on 2026-11-07, so it is covered without an extra.
        pinned = manifest["pinned"]["native-queue-policy.yml"]
        covered = set(manifest["release_lines"]) | {p for p in pinned if not p.startswith("-")}
        covered -= {p[1:] for p in pinned if p.startswith("-")}
        self.assertEqual(sorted(covered), ["v5", "v6", "v7"])

    def test_owned_gate_retriggers_never_cancel_the_evidence_wait(self):
        # Stage-label flips re-fire the PR-target run every few minutes; a
        # cancelling concurrency group would never let the bounded evidence
        # wait finish (#16942). Re-triggers must still run (a hold added after
        # a green run must re-evaluate the head) but must queue, not cancel.
        data = workflow("native-queue-policy.yml")
        events = data.get("on", data.get(True))
        for action in ("edited", "labeled", "unlabeled"):
            self.assertIn(action, events["pull_request"]["types"])
        concurrency = data["concurrency"]
        self.assertIn("github.event.pull_request.number", concurrency["group"])
        self.assertIs(concurrency["cancel-in-progress"], False)

    def test_evidence_wait_ends_inside_the_job_timeout(self):
        # The wait is a wall-clock budget. As 90 polls of "15s" it ran past
        # timeout-minutes, so GitHub cancelled the job with no reason instead
        # of the wait failing with one (#26079). Keep room for checkout, the
        # self-test and one last poll.
        script = (ROOT / ".github/scripts/native-queue-policy.cjs").read_text(encoding="utf-8")
        wait = int(re.search(r"^const EVIDENCE_WAIT_MINUTES = (\d+);$", script, re.M).group(1))
        policy = workflow("native-queue-policy.yml")["jobs"]["policy"]
        margin_minutes = 3
        self.assertGreater(wait, 0)
        self.assertLessEqual(wait + margin_minutes, policy["timeout-minutes"])
        step = next(s for s in policy["steps"]
                    if s.get("name") == "Validate exact-head evidence (bounded wait for PR providers)")
        body = step["with"]["script"]
        # The script's wait is used when the trusted base has it; a base that
        # predates it waits on the same budget, never on an attempt count.
        self.assertIn("typeof policy.waitForEvidence === 'function'", body)
        self.assertNotIn("attempts", body)
        fallback = re.search(r"const fallbackWaitMs = (\d+) \* 60 \* 1000;", body)
        self.assertEqual(int(fallback.group(1)), wait)
        # An expired wait is a named failure, not an unhandled exception.
        self.assertIn("isEvidenceTimeout(error)", body)
        self.assertIn("an evidence provider did not report in time", body)

    def test_reevaluate_reruns_the_policy_from_the_default_branch_only(self):
        data = workflow("native-queue-policy-reevaluate.yml")
        events = data.get("on", data.get(True))
        # `status` is delivered to the default branch's workflow file only, so
        # no PR can change what runs with actions: write.
        self.assertEqual(events, "status")
        self.assertEqual(data["permissions"], {})
        self.assertIs(data["concurrency"]["cancel-in-progress"], False)
        # Per commit and per context: a skipped run for another status on the
        # same commit must not share the group with a queued decision.
        self.assertIn("github.event.sha", data["concurrency"]["group"])
        self.assertIn("github.event.context", data["concurrency"]["group"])
        job = data["jobs"]["reevaluate"]
        # Every commit status fires the event: all but the hive's green
        # `verify PR contents` must skip before taking a runner.
        self.assertEqual(job["if"],
                         "github.event.context == 'verify PR contents' && github.event.state == 'success'")
        self.assertEqual(job["runs-on"], "ubuntu-latest")
        self.assertEqual(job["permissions"],
                         {"actions": "write", "checks": "read", "contents": "read", "statuses": "read"})
        self.assertEqual(job["env"]["HIVE_PR_GATE_CREATOR_LOGIN"], "${{ vars.HIVE_PR_GATE_CREATOR_LOGIN }}")
        self.assertEqual(job["env"]["NATIVE_QUEUE_REEVALUATE"],
                         "${{ vars.HIVE_NATIVE_QUEUE_REEVALUATE || 'on' }}")
        checkout, selftest, act = job["steps"]
        self.assertTrue(checkout["uses"].startswith("actions/checkout@"))
        self.assertNotIn("ref", checkout["with"])
        self.assertFalse(checkout["with"]["persist-credentials"])
        self.assertIn("native-queue-reevaluate.test.cjs", selftest["run"])
        script = act["with"]["script"]
        self.assertIn("native-queue-reevaluate.cjs", script)
        # No event field is interpolated into the script.
        self.assertNotIn("${{", script)
        # The policy workflow itself stays read-only.
        policy = workflow("native-queue-policy.yml")
        self.assertTrue(all(value == "read" for value in policy["permissions"].values()))

    def test_a_rate_limited_policy_run_is_named_and_marked_never_passed(self):
        # 2026-12-22: the workflow token's API budget was spent and the policy
        # job failed on GitHub's refusal as if it were a verdict. A refused
        # read must wait or end as a named failure that is re-run; it can
        # never pass the required check, because no evidence was read.
        policy = workflow("native-queue-policy.yml")
        steps = policy["jobs"]["policy"]["steps"]
        gate = next(s for s in steps if s.get("name") == "Replay last verdict for cosmetic label flips")
        replay = gate["with"]["script"]
        # The base script can predate the handling: guarded like isHeldVerdict.
        self.assertIn("typeof policy.isRateLimitError === 'function'", replay)
        limited = replay[replay.index("else if (isRateLimitError(error))"):]
        # A rate-limited replay falls through to the full wait, before the
        # catch's last resort fails the step.
        self.assertLess(limited.index("cosmetic = false"), limited.index("core.setFailed(error.message)"))
        wait = next(s for s in steps if s.get("name", "").startswith("Validate exact-head evidence"))
        self.assertEqual(wait["id"], "evidence")
        body = wait["with"]["script"]
        self.assertIn("typeof policy.RateLimitExhausted === 'function'", body)
        exhausted = body[body.index("if (isRateLimitExhausted(error))"):]
        exhausted = exhausted[:exhausted.index("throw error;")]
        self.assertIn("core.setOutput('rate_limited', 'true')", exhausted)
        # Named, and still a failure: never core.info/notice as a pass.
        self.assertIn("core.setFailed(error.message)", exhausted)
        self.assertNotIn("core.notice(", exhausted)
        marker_condition = "failure() && steps.evidence.outputs.rate_limited == 'true'"
        write, upload = steps[steps.index(wait) + 1:]
        self.assertEqual(write["if"], marker_condition)
        self.assertEqual(upload["if"], marker_condition)
        self.assertTrue(upload["uses"].startswith("actions/upload-artifact@"))
        script = (ROOT / ".github/scripts/native-queue-reevaluate.cjs").read_text(encoding="utf-8")
        marker = re.search(r"^const RATE_LIMIT_MARKER_ARTIFACT = '([^']+)';$", script, re.M).group(1)
        self.assertEqual(upload["with"]["name"], marker)
        # A later attempt that is limited again must be able to mark itself.
        self.assertIs(upload["with"]["overwrite"], True)
        self.assertEqual(upload["with"]["retention-days"], 1)
        # Marking needs no token scope: the workflow stays read-only.
        self.assertTrue(all(value == "read" for value in policy["permissions"].values()))

    def test_rate_limit_sweep_reruns_the_policy_from_the_default_branch_only(self):
        data = workflow("native-queue-policy-rate-limit-sweep.yml")
        events = data.get("on", data.get(True))
        # A schedule runs the default branch's workflow file only, so no PR
        # can change what runs with actions: write. No other trigger.
        self.assertEqual(list(events), ["schedule"])
        self.assertEqual(len(events["schedule"]), 1)
        self.assertEqual(data["permissions"], {})
        self.assertIs(data["concurrency"]["cancel-in-progress"], False)
        job = data["jobs"]["sweep"]
        self.assertNotIn("if", job)
        self.assertEqual(job["runs-on"], "ubuntu-latest")
        self.assertEqual(job["permissions"], {"actions": "write", "contents": "read"})
        self.assertEqual(job["env"]["NATIVE_QUEUE_REEVALUATE"],
                         "${{ vars.HIVE_NATIVE_QUEUE_REEVALUATE || 'on' }}")
        checkout, selftest, act = job["steps"]
        self.assertTrue(checkout["uses"].startswith("actions/checkout@"))
        self.assertNotIn("ref", checkout["with"])
        self.assertFalse(checkout["with"]["persist-credentials"])
        self.assertIn("native-queue-reevaluate.test.cjs", selftest["run"])
        script = act["with"]["script"]
        self.assertIn("native-queue-reevaluate.cjs", script)
        self.assertIn("sweep({github, context})", script)
        self.assertNotIn("${{", script)

    def test_changelog_guard_helper_comments_cannot_fail_the_required_check(self):
        # The guard step alone decides the check. On 2026-12-22 an unguarded
        # comment listing was refused for a rate limit and turned the required
        # check red on PRs whose fragment was valid.
        steps = workflow("changelog-fragment-guard.yml")["jobs"]["changelog-fragment-guard"]["steps"]
        scripted = [s for s in steps if s.get("uses", "").startswith("actions/github-script@")]
        self.assertEqual([s["name"] for s in scripted], ["Post or update helper comments"])
        comments = scripted[0]
        self.assertIs(comments["continue-on-error"], True)
        self.assertIn("always()", comments["if"])
        body = comments["with"]["script"]
        self.assertIn("changelog-guard-comments.cjs", body)
        self.assertIn("syncComments({github, context, core})", body)
        # No API call is written inline, outside the tested script.
        self.assertNotIn("github.rest", body)
        self.assertNotIn("github.paginate", body)
        self.assertNotIn("${{", body)
        self.assertEqual(comments["env"]["SAME_REPO"],
                         "${{ github.event.pull_request.head.repo.full_name == github.repository }}")
        self.assertEqual(comments["env"]["GUARD_OUTCOME"], "${{ steps.guard.outcome }}")
        # The script and its test run in CI.
        tests = (ROOT / ".github/workflows/pr-auto-update-test.yml").read_text(encoding="utf-8")
        self.assertIn(".github/scripts/changelog-guard-comments.test.cjs", tests)

    def test_cosmetic_label_flips_skip_the_evidence_wait(self):
        # Only labels matching the policy's BLOCKED_LABEL are read; any other
        # labeled/unlabeled flip must skip the evidence wait (#16945) while
        # the job still concludes successfully.
        steps = workflow("native-queue-policy.yml")["jobs"]["policy"]["steps"]
        gate = next(s for s in steps
                    if s.get("name") == "Replay last verdict for cosmetic label flips")
        self.assertEqual(gate["id"], "label-flip")
        self.assertIn("isCosmeticLabelFlip", gate["with"]["script"])
        self.assertIn("replayLastVerdict", gate["with"]["script"])
        # Nothing to replay (no prior success, or a transient API error) must
        # fall through to the full wait rather than fail or fabricate a pass.
        self.assertIn("replayed === null", gate["with"]["script"])
        self.assertIn("isTransientAPIError(error)", gate["with"]["script"])
        self.assertIn("cosmetic = false", gate["with"]["script"])
        wait = next(s for s in steps if s.get("name", "").startswith("Validate exact-head evidence"))
        self.assertIn("steps.label-flip.outputs.cosmetic != 'true'", wait["if"])
        self.assertLess(steps.index(gate), steps.index(wait))

    def test_red_provider_is_reported_not_thrown(self):
        # A PR's own red provider must surface as a named per-PR verdict, not
        # an "Unhandled error" stack trace that reads like a broken shared
        # workflow and gets filed as an incident (#18280).
        steps = workflow("native-queue-policy.yml")["jobs"]["policy"]["steps"]
        wait = next(s for s in steps if s.get("name", "").startswith("Validate exact-head evidence"))
        script = wait["with"]["script"]
        self.assertIn("error instanceof ProviderVerdict", script)
        verdict = script[script.index("error instanceof ProviderVerdict"):]
        # Reported before the catch's last resort, which rethrows.
        self.assertLess(verdict.index("core.setFailed(error.message)"),
                        verdict.index("throw error;"))

    def test_held_pr_is_a_notice_not_a_failure(self):
        # A forgotten hold on an all-green PR read as a red CI check for
        # hours: both the replay and the full wait surface a held verdict as
        # a notice and summary, never core.setFailed.
        steps = workflow("native-queue-policy.yml")["jobs"]["policy"]["steps"]
        for name in ("Replay last verdict for cosmetic label flips", "Validate exact-head evidence"):
            step = next(s for s in steps if s.get("name", "").startswith(name))
            script = step["with"]["script"]
            self.assertIn("isHeldVerdict(", script)
            held = script[script.index("isHeldVerdict(", script.index("require(")):]
            self.assertLess(held.index("core.notice("), held.index("core.info("))

    def test_hive_is_the_only_source_of_the_verifier_contexts(self):
        # #19040: GitHub blocks pull_request_target by default on public
        # repositories from 2026-12-02. The hive posts `verify PR contents`,
        # `PR Type` and `PR Issue` as commit statuses on every PR head, so no
        # workflow may report under those names on a PR head: a second source
        # of a required name is a second verdict that can disagree with it.
        self.assertFalse((ROOT / ".github/workflows/pr-verifier.yml").exists())
        self.assertFalse((ROOT / ".github/scripts/pr-verifier.cjs").exists())
        # integration-candidate.yml is generated, runs on workflow_dispatch
        # only, and reports on the synthetic candidate commit of an
        # integration run, never on a PR head.
        candidate_only = {"integration-candidate.yml"}
        # A check run or commit status written under one of the names
        # (`-f name="verify PR contents"`, `context: 'PR Type'`, ...). Reading
        # the contexts, as tagged-release.yml does, is fine.
        writes_context = re.compile(
            r"""(?:\bname|\bcontext)\s*[=:]\s*['"]?(?:%s)\b"""
            % "|".join(re.escape(c) for c in VERIFIER_CONTEXTS))
        found, scanned = [], 0
        for path in sorted((ROOT / ".github/workflows").glob("*.y*ml")):
            data = yaml.safe_load(path.read_text(encoding="utf-8"))
            scanned += 1
            for key, job in (data.get("jobs") or {}).items():
                if not isinstance(job, dict):
                    continue
                name = job.get("name", key)
                if name in VERIFIER_CONTEXTS and path.name not in candidate_only:
                    found.append(f"{path.name}: job {key!r} reports as {name!r}")
                for step in job.get("steps") or []:
                    body = str(step.get("run", "")) + str((step.get("with") or {}).get("script", ""))
                    if writes_context.search(body):
                        found.append(f"{path.name}: step {step.get('name')!r} writes a verifier context")
        # Positive controls: the scan really walked the workflow tree, and the
        # detector recognises the shape notice-autofix.yml used before #19040.
        self.assertGreater(scanned, 50)
        self.assertTrue(writes_context.search('gh api -X POST check-runs -f name="verify PR contents"'))
        self.assertTrue(writes_context.search("checks.create({name: 'PR Type'})"))
        self.assertFalse(writes_context.search("-f context=gate # waits for verify PR contents"))
        self.assertEqual(found, [])

    def test_autofix_pushes_no_longer_redispatch_or_stand_in_for_the_verifier(self):
        # The hive's backstop sweep posts the gate on a head pushed with
        # github.token (#19040), so the autofix workflows neither dispatch a
        # verifier run (#17036) nor record its context themselves (#11923).
        guard = workflow("changelog-fragment-guard.yml")
        self.assertNotIn("actions", guard["permissions"])
        gsteps = guard["jobs"]["changelog-fragment-guard"]["steps"]
        self.assertTrue(any(s.get("id") == "autofix" for s in gsteps))
        for step in gsteps:
            self.assertNotIn("gh workflow run", str(step.get("run", "")), step.get("name"))

        notice = workflow("notice-autofix.yml")
        self.assertNotIn("checks", notice["permissions"])
        for job in notice["jobs"].values():
            for step in job.get("steps") or []:
                for context in VERIFIER_CONTEXTS:
                    self.assertNotIn(context, str(step.get("run", "")), step.get("name"))

        for file in ("changelog-fragment-guard.yml", "notice-autofix.yml", "cli-pin-bump.yml"):
            self.assertNotIn("pr-verifier.yml", (ROOT / ".github/workflows" / file).read_text(encoding="utf-8"), file)

    def test_notice_autofix_installs_gh_before_using_it(self):
        # The self-hosted runner pool has no gh; the re-run step failed with
        # exit 127 after every successful push (#21954).
        steps = workflow("notice-autofix.yml")["jobs"]["regenerate-notice"]["steps"]
        names = [s.get("name") for s in steps]
        ensure = names.index("Ensure gh CLI is available")
        for i, step in enumerate(steps):
            if i == ensure:
                continue  # the install step probes `command -v gh` itself
            if re.search(r"(^|\s)gh ", str(step.get("run", ""))):
                self.assertGreater(i, ensure, step.get("name"))
        self.assertIn("sha256sum -c", steps[ensure]["run"])

    def test_native_queue_gate_reads_the_hive_status_creator(self):
        # With the workflow gone, the hive App's `verify PR contents` status is
        # the only evidence for that context; the gate trusts it only from the
        # App bot named in the repository variable, or (fork runs, #21074) in
        # the checked-in base-branch config of the trusted checkout.
        config = json.loads((ROOT / ".github/hive-pr-gate.json").read_text(encoding="utf-8"))
        self.assertEqual(config["creator_login"], "hivecommons-hive[bot]")
        policy = workflow("native-queue-policy.yml")["jobs"]["policy"]
        self.assertEqual(policy["env"]["HIVE_PR_GATE_CREATOR_LOGIN"],
                         "${{ vars.HIVE_PR_GATE_CREATOR_LOGIN }}")
        script = (ROOT / ".github/scripts/native-queue-policy.cjs").read_text(encoding="utf-8")
        self.assertIn("const HIVE_STATUS_CHECKS = new Set(['verify PR contents']);", script)

    def test_gosec_concurrency_fits_the_runner_cpu_limit(self):
        # gosec defaults -concurrency to runtime.NumCPU(), which inside a
        # runner pod is the NODE's vCPU count, not the pod's cgroup limit.
        # Unbounded, every worker type-checks and builds SSA for its own
        # package at once, a plausible source of runner memory pressure
        # in hivecommons/hive#16040. The pod CPU limit is a ceiling, not an
        # OOM diagnosis or memory proof: it only bounds worker fanout.
        values = yaml.safe_load(
            (ROOT / "src/deploy/ci-runners/lke/hive-runners-lke-values.yaml").read_text(encoding="utf-8"))
        runner = next(c for c in values["template"]["spec"]["containers"]
                      if c["name"] == "runner")
        cpu = str(runner["resources"]["limits"]["cpu"])
        cpu_limit = int(cpu[:-1]) // 1000 if cpu.endswith("m") else int(float(cpu))
        for file, job in (
            ("go-security-analysis.yml", "gosec"),
            ("integration-technical-go-security-analysis.yml", "gosec"),
            ("integration-candidate.yml", "security-gosec"),
        ):
            with self.subTest(file=file):
                steps = workflow(file)["jobs"][job]["steps"]
                scan = next(s for s in steps if s.get("name") == "Scan")["run"]
                match = re.search(r"\bgosec\b.*\s-concurrency[ =](\d+)\b", scan)
                self.assertIsNotNone(match, f"gosec must pass an explicit -concurrency: {scan!r}")
                self.assertGreaterEqual(int(match.group(1)), 1)
                self.assertLessEqual(int(match.group(1)), cpu_limit)

    def test_a_job_that_runs_pip_on_a_self_hosted_runner_bootstraps_python(self):
        # The HIVE_RUNNER_LABELS images carry a /usr/bin/python3 with no pip
        # module, so a bare `python3 -m pip install` in a lane step dies before
        # the step's work begins: v7-sync's regenerate step failed on every v6
        # push from #23843 until #23907 set up Python above it. A job that
        # installs a Python package must therefore either run the pinned
        # setup-python action before the step, or keep the get-pip bootstrap
        # the integration workflows carry. This is a static contract: the
        # incident was invisible on ubuntu-latest, where pip is preinstalled.
        pip_steps = 0
        for path in sorted((ROOT / ".github/workflows").glob("*.yml")):
            data = yaml.safe_load(path.read_text(encoding="utf-8")) or {}
            for job_name, job in (data.get("jobs") or {}).items():
                steps = job.get("steps") or []
                if not any("python3 -m pip install" in (step.get("run") or "") for step in steps):
                    continue
                self_hosted = bool(re.search(r"HIVE_(LIGHT_)?RUNNER_LABELS", str(job.get("runs-on", ""))))
                python_ready = False
                for step in steps:
                    uses = step.get("uses") or ""
                    run = step.get("run") or ""
                    if uses.startswith("actions/setup-python@"):
                        ref = uses.split("@", 1)[1].strip()
                        self.assertRegex(
                            ref, r"^[0-9a-f]{40}$",
                            f"{path.name}: {job_name}: setup-python must be pinned to a commit SHA")
                        python_ready = True
                    if "python3 -m pip install" not in run:
                        continue
                    pip_steps += 1
                    if not self_hosted:
                        continue
                    self.assertTrue(
                        python_ready or "get-pip.py" in run,
                        f"{path.name}: job {job_name} runs `python3 -m pip install` on a "
                        "HIVE_RUNNER_LABELS runner with no actions/setup-python step before it "
                        "and no get-pip bootstrap in the step")
        self.assertGreater(pip_steps, 0, "the scan found no pip step; the contract lost its subject")


if __name__ == "__main__":
    unittest.main()
