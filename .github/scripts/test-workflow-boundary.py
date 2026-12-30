#!/usr/bin/env python3
"""Tests for workflow-boundary.py.

    python3 .github/scripts/test-workflow-boundary.py
"""
import importlib.util
import json
import pathlib
import unittest

HERE = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("workflow_boundary", HERE / "workflow-boundary.py")
wb = importlib.util.module_from_spec(spec)
spec.loader.exec_module(wb)

MANIFEST = json.loads(wb.MANIFEST.read_text())
REPO = HERE.parent.parent
CORE = "src/pkg/stageengine/workflow.go"
HIVE = "src/pkg/workflowmodel/hivedefault/hivedefault.go"
HIVE_GOLDEN = "src/pkg/workflowmodel/conformance/testdata/hive-default@1.golden"
FORK = "src/examples/workflows/bluefin-default/1.json"
FORK_GOLDEN = "src/pkg/workflowmodel/conformance/testdata/bluefin-default@1.golden"


def check(*changes, declared=()):
    return set(wb.undeclared(list(changes), set(declared), MANIFEST))


class Boundary(unittest.TestCase):
    def test_owner(self):
        for path, want in {
            CORE: "core",
            "src/pkg/workflowmodel/compile.go": "core",
            "src/pkg/workflowmodel/store/store.go": "core",
            HIVE: "hive-default",
            HIVE_GOLDEN: "hive-default",
            FORK: "bluefin-default",
            "src/pkg/stageengine/workflow_rules_test.go": None,
            "src/pkg/dashboard/server.go": None,
        }.items():
            self.assertEqual(wb.owner_of(path, MANIFEST), want, path)

    def test_one_workflow_or_core_alone_passes(self):
        self.assertEqual(check(("M", FORK)), set())
        self.assertEqual(check(("M", FORK), ("A", FORK_GOLDEN)), set())
        self.assertEqual(check(("M", CORE)), set())
        self.assertEqual(check(("M", "README.md")), set())
        self.assertEqual(check(("M", CORE), ("A", HIVE_GOLDEN), ("A", FORK_GOLDEN)), set())

    def test_workflow_with_core_must_be_named(self):
        self.assertEqual(check(("M", FORK), ("M", CORE)), {"bluefin-default"})
        self.assertEqual(check(("M", FORK), ("M", CORE), declared=["bluefin-default"]), set())

    def test_two_workflows_must_both_be_named(self):
        both = [("M", FORK), ("M", HIVE)]
        self.assertEqual(check(*both), {"bluefin-default", "hive-default"})
        self.assertEqual(check(*both, declared=["bluefin-default"]), {"hive-default"})

    def test_golden_change_must_be_named(self):
        self.assertEqual(check(("M", HIVE_GOLDEN)), {"hive-default"})
        self.assertEqual(check(("D", HIVE_GOLDEN)), {"hive-default"})
        self.assertEqual(check(("M", CORE), ("M", HIVE_GOLDEN), ("M", FORK_GOLDEN), declared=["bluefin-default"]), {"hive-default"})

    def test_every_pinned_workflow_has_an_owner(self):
        for f in (REPO / "src/pkg/workflowmodel/conformance/testdata").glob("*.golden"):
            self.assertIn(f.name.split("@")[0], MANIFEST["workflows"], f.name)


if __name__ == "__main__":
    unittest.main()
