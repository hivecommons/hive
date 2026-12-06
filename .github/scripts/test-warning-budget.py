#!/usr/bin/env python3
"""Consumer-level tests for the advisory warning-budget command."""
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("check-warning-budget.py")


class WarningBudgetTest(unittest.TestCase):
    def run_check(self, snapshot, baseline):
        with tempfile.TemporaryDirectory() as directory:
            snapshot_path = Path(directory) / "snapshot.json"
            baseline_path = Path(directory) / "baseline.json"
            snapshot_path.write_text(json.dumps(snapshot), encoding="utf-8")
            baseline_path.write_text(json.dumps(baseline), encoding="utf-8")
            result = subprocess.run(
                [sys.executable, str(SCRIPT), str(snapshot_path), str(baseline_path)],
                text=True, capture_output=True, check=False,
            )
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout

    def test_rise_and_non_rise(self):
        baseline = {"repo": "example/repo", "warnings_by_tool": {"go vet": 2, "staticcheck": 4}}
        snapshot = {"repo": "example/repo", "static_warnings_by_tool": {"go vet": 5, "staticcheck": 3}}
        output = self.run_check(snapshot, baseline)
        self.assertIn("::warning::go vet: warnings rose from 2 to 5 (+3)", output)
        self.assertIn("staticcheck: 3 warnings (baseline 4)", output)
        self.assertNotIn("::warning::staticcheck", output)

    def test_shipped_budget_reports_a_rise(self):
        baseline = json.loads((SCRIPT.parent.parent / "warning-budget.json").read_text(encoding="utf-8"))
        snapshot = {"repo": "hivecommons/hive", "static_warnings_by_tool": {"go vet": 1, "staticcheck": 0}}
        output = self.run_check(snapshot, baseline)
        self.assertIn("::warning::go vet: warnings rose from 0 to 1 (+1)", output)

    def test_missing_counts_and_unbaselined_tool_are_not_zero(self):
        baseline = {"repo": "example/repo", "warnings_by_tool": {"go vet": 0}}
        snapshot = {"repo": "example/repo", "static_warnings_by_tool": {"staticcheck": 1}}
        output = self.run_check(snapshot, baseline)
        self.assertIn("go vet: no snapshot count", output)
        self.assertIn("staticcheck: 1 warnings; no baseline recorded", output)
        self.assertNotIn("warnings rose", output)

    def test_wrong_repo_and_invalid_counts_are_advisory(self):
        baseline = {"repo": "example/repo", "warnings_by_tool": {"go vet": 1}}
        for snapshot in (
            {"repo": "other/repo", "static_warnings_by_tool": {"go vet": 2}},
            {"repo": "example/repo", "static_warnings_by_tool": {"go vet": -1}},
        ):
            with self.subTest(snapshot=snapshot):
                output = self.run_check(snapshot, baseline)
                self.assertIn("::warning::warning-budget comparison unavailable", output)
                self.assertNotIn("warnings rose", output)


if __name__ == "__main__":
    unittest.main()
