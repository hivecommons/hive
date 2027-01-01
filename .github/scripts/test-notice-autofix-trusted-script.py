#!/usr/bin/env python3
"""Offline guard for .github/workflows/notice-autofix.yml (#29335).

Asserts that workflow_run workflows never execute repository scripts from a
PR-head checkout (github.event.workflow_run.head_branch / head_sha), and that
notice-autofix.yml runs src/scripts/validate-generated-notice.sh from a
default-branch checkout with persist-credentials: false while keeping its
Dependabot gate and accurate security comments.

Usage: python3 .github/scripts/test-notice-autofix-trusted-script.py
"""

import pathlib
import re
import unittest

import yaml

ROOT = pathlib.Path(__file__).resolve().parents[2]
NOTICE_WORKFLOW = ROOT / ".github/workflows/notice-autofix.yml"
EVIDENCE_WORKFLOW = ROOT / ".github/workflows/dashboard-render-evidence-comment.yml"

REPO_SCRIPT_RE = re.compile(
    r"(?<![A-Za-z0-9_./-])"
    r"(?:[A-Za-z0-9_.-]+/)*"
    r"(?:src|bin|scripts|\.github)/[A-Za-z0-9_./-]+\.(?:sh|py|mjs|cjs|js)"
    r"|\./[A-Za-z0-9_./-]+\.(?:sh|py|mjs|cjs|js)"
)


def run_commands(step):
    """Return a step's run block without comment lines."""
    return "\n".join(
        line for line in str(step.get("run", "")).splitlines()
        if not line.strip().startswith("#")
    )


def find_head_branch_script_violations(doc):
    """Return a list of violations where a job executes a repo script from a PR-head checkout."""
    violations = []
    for job_name, job in (doc.get("jobs") or {}).items():
        head_paths = set()
        trusted_paths = set()
        for step in job.get("steps") or []:
            uses = str(step.get("uses", ""))
            if uses.startswith("actions/checkout@"):
                with_cfg = step.get("with") or {}
                ref = str(with_cfg.get("ref", ""))
                path = str(with_cfg.get("path", ".")).strip("/") or "."
                if "workflow_run.head_branch" in ref or "workflow_run.head_sha" in ref:
                    head_paths.add(path)
                elif (not ref or "default_branch" in ref) and with_cfg.get("persist-credentials") is False:
                    trusted_paths.add(path)
                continue

            if not head_paths or "run" not in step:
                continue

            commands = run_commands(step)
            for match in REPO_SCRIPT_RE.finditer(commands):
                invoked = match.group(0)
                if invoked.startswith("./"):
                    invoked_norm = invoked[2:]
                else:
                    invoked_norm = invoked

                # A script under an explicit trusted default-branch checkout path is safe.
                if any(
                    tp != "." and invoked_norm.startswith(tp + "/")
                    for tp in trusted_paths
                ):
                    continue

                # If the head checkout is at workspace root ("."), any relative repo
                # script path (not prefixed by a trusted path) resolves into the head tree.
                if "." in head_paths:
                    violations.append(
                        f"job {job_name!r} step {step.get('name', '<unnamed>')!r} "
                        f"executes {invoked!r} from the PR-head checkout at '.'"
                    )
                    continue

                # Otherwise check if it explicitly targets a head checkout path.
                for hp in head_paths:
                    if invoked_norm.startswith(hp + "/"):
                        violations.append(
                            f"job {job_name!r} step {step.get('name', '<unnamed>')!r} "
                            f"executes {invoked!r} from the PR-head checkout at {hp!r}"
                        )
    return violations


class NoticeAutofixTrustedScriptTest(unittest.TestCase):
    def test_notice_autofix_passes_head_checkout_guard(self):
        doc = yaml.safe_load(NOTICE_WORKFLOW.read_text(encoding="utf-8"))
        violations = find_head_branch_script_violations(doc)
        self.assertEqual(violations, [], f"unexpected violations: {violations}")

    def test_dashboard_render_evidence_comment_passes_guard(self):
        doc = yaml.safe_load(EVIDENCE_WORKFLOW.read_text(encoding="utf-8"))
        violations = find_head_branch_script_violations(doc)
        self.assertEqual(violations, [], f"unexpected violations: {violations}")

    def test_guard_rejects_script_executed_from_head_branch_checkout(self):
        bad_doc = yaml.safe_load(
            """
            on:
              workflow_run:
                workflows: ['Go Security Analysis']
                types: [completed]
            jobs:
              regenerate-notice:
                steps:
                  - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
                    with:
                      ref: ${{ github.event.workflow_run.head_branch }}
                  - name: Validate
                    run: src/scripts/validate-generated-notice.sh /tmp/NOTICE.generated
            """
        )
        violations = find_head_branch_script_violations(bad_doc)
        self.assertEqual(len(violations), 1, f"expected 1 violation, got {violations}")
        self.assertIn("src/scripts/validate-generated-notice.sh", violations[0])

    def test_guard_rejects_script_via_shell_or_subdir_head_checkout(self):
        bad_doc = yaml.safe_load(
            """
            on:
              workflow_run:
                workflows: ['Go Security Analysis']
                types: [completed]
            jobs:
              regenerate-notice:
                steps:
                  - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
                    with:
                      ref: ${{ github.event.workflow_run.head_branch }}
                      path: pr-head
                  - name: Validate
                    run: bash pr-head/src/scripts/validate-generated-notice.sh /tmp/NOTICE.generated
            """
        )
        violations = find_head_branch_script_violations(bad_doc)
        self.assertEqual(len(violations), 1, f"expected 1 violation, got {violations}")
        self.assertIn("pr-head/src/scripts/validate-generated-notice.sh", violations[0])

    def test_notice_autofix_wiring_and_guardrails(self):
        text = NOTICE_WORKFLOW.read_text(encoding="utf-8")
        doc = yaml.safe_load(text)
        job = doc["jobs"]["regenerate-notice"]

        # Existing dependabot gate must remain intact.
        gate = job["if"]
        for required in (
            "github.event.workflow_run.event == 'pull_request'",
            "github.event.workflow_run.actor.login == 'dependabot[bot]'",
            "github.event.workflow_run.head_repository.full_name == github.repository",
            "startsWith(github.event.workflow_run.head_branch, 'dependabot/')",
        ):
            self.assertIn(required, gate)

        steps = job["steps"]
        trusted_checkouts = [
            s for s in steps
            if str(s.get("uses", "")).startswith("actions/checkout@")
            and "workflow_run.head_branch" not in str((s.get("with") or {}).get("ref", ""))
            and (s.get("with") or {}).get("persist-credentials") is False
            and (s.get("with") or {}).get("path")
        ]
        self.assertEqual(len(trusted_checkouts), 1, "expected one trusted default-branch checkout")
        trusted_path = trusted_checkouts[0]["with"]["path"].strip("/")

        validate_step = next(
            (s for s in steps if s.get("name") == "Validate the regenerated NOTICE before trusting it"),
            None,
        )
        self.assertIsNotNone(validate_step)
        self.assertIn(
            f"{trusted_path}/src/scripts/validate-generated-notice.sh",
            run_commands(validate_step),
        )

        # Comments must not carry the false claims flagged in #29335.
        self.assertNotIn("It never checks out or runs any", text)
        self.assertNotIn("Check out the DEFAULT branch state of the PR's branch", text)


if __name__ == "__main__":
    unittest.main(verbosity=2)
