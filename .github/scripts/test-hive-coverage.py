#!/usr/bin/env python3
"""Offline tests for hive-coverage.py (#28675, #29019)."""
import contextlib
import importlib.util
import io
import json
import pathlib
import re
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
        self.assertIn("protection", why)
        self.assertIsNone(hc.branch_refusal("hive-coverage", "main", protected=False))

    def test_open_change_request_head_refused(self):
        why = hc.branch_refusal("hive-coverage", "main", open_change_requests=1)
        self.assertIn("open change request", why)
        self.assertIn("2 open change requests",
                      hc.branch_refusal("hive-coverage", "main", open_change_requests=2))
        self.assertIsNone(hc.branch_refusal("hive-coverage", "main", open_change_requests=0))

    def test_cli(self):
        self.assertEqual(hc.main(["check-branch", "--branch", "main", "--default", "main"]), 1)
        self.assertEqual(hc.main(["check-branch", "--branch", "hive-coverage", "--default", "main"]), 0)
        self.assertEqual(
            hc.main(["check-branch", "--branch", "hive-coverage", "--default", "main", "--protected"]), 1)
        self.assertEqual(hc.main(
            ["check-branch", "--branch", "hive-coverage", "--default", "main",
             "--open-change-requests", "1"]), 1)
        self.assertEqual(hc.main(
            ["check-branch", "--branch", "hive-coverage", "--default", "main",
             "--open-change-requests", "0"]), 0)


class WorkflowConventionTests(unittest.TestCase):
    """The conventional publish branch (#28675): `publish: true` targets the
    `hive-coverage` branch the quality-report collector reads, an explicit
    `publish-branch` keeps working, and the conventional name must be a branch
    the guard allows."""

    def setUp(self):
        self.text = (HERE / ".." / "workflows" / "coverage-report.yml").read_text(encoding="utf-8")

    def test_publish_input(self):
        self.assertIn("      publish:\n", self.text)
        self.assertIn("        type: boolean\n", self.text)
        self.assertIn("conventional `hive-coverage` branch", self.text)

    def test_publish_branch_input_kept(self):
        self.assertIn("      publish-branch:\n", self.text)

    def test_publish_gates_the_publish_job(self):
        self.assertIn("if: inputs.publish || inputs.publish-branch != ''", self.text)

    def test_conventional_branch_default(self):
        self.assertIn("BRANCH: ${{ inputs.publish-branch || 'hive-coverage' }}", self.text)

    def test_conventional_branch_passes_the_guard(self):
        m = re.search(r"BRANCH: \$\{\{ inputs\.publish-branch \|\| '([^']+)' \}\}", self.text)
        self.assertIsNotNone(m)
        self.assertIsNone(hc.branch_refusal(m.group(1), "main"))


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
