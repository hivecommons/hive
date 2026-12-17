#!/usr/bin/env python3
"""Fail-closed cases for go-security-scope.py."""
import os
import subprocess
import sys
import unittest

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "go-security-scope.py")
ALL = ("govulncheck", "gosec", "golangci-lint", "notice-drift", "action-pins")


def verdicts(*rows):
    out = subprocess.run([sys.executable, SCRIPT], input="\n".join(rows), text=True, capture_output=True).stdout
    return dict(line.split("=") for line in out.split())


def skipped(*rows):
    return sorted(j for j, v in verdicts(*rows).items() if v == "skip")


class GoSecurityScope(unittest.TestCase):
    def test_workflow_only_diff_skips_all_go_scans_but_runs_pins(self):
        self.assertEqual(skipped("modified\t.github/workflows/omp-smoke.yml"), ["golangci-lint", "gosec", "govulncheck", "notice-drift"])

    def test_go_test_only_diff_skips_vuln_and_notice_only(self):
        self.assertEqual(skipped("modified\tsrc/pkg/a/a_test.go"), ["action-pins", "govulncheck", "notice-drift"])

    def test_go_source_runs_every_go_scan_and_skips_pins(self):
        self.assertEqual(skipped("modified\tsrc/pkg/a/a.go"), ["action-pins"])

    def test_modified_static_asset_skips_but_added_or_removed_runs(self):
        self.assertEqual(skipped("modified\tsrc/pkg/dashboard/static/app.js"), sorted(ALL))
        for status in ("added", "removed", "renamed"):
            self.assertNotIn("gosec", skipped(f"{status}\tsrc/pkg/dashboard/static/app.js"))

    def test_module_files_and_own_script_run_everything(self):
        for path in ("src/go.mod", "src/crux/go.sum", "NOTICE", "src/Dockerfile", ".github/scripts/go-security-scope.py",
                     ".github/workflows/go-security-analysis.yml", "src/scripts/generate-notice.sh"):
            self.assertNotIn("govulncheck", skipped(f"modified\t{path}"), path)

    def test_any_unprovable_path_in_a_mixed_diff_runs(self):
        self.assertNotIn("gosec", skipped("modified\tdocs/x.md", "modified\tsrc/pkg/a/a.go"))

    def test_empty_or_malformed_input_runs_everything(self):
        self.assertEqual(skipped(), [])
        self.assertEqual(skipped("src/pkg/a/a_test.go"), [])


if __name__ == "__main__":
    unittest.main()
