#!/usr/bin/env bash
# Exercise nous-sync.py with a fixed clock and a temporary Nous workspace (#27919).
# Run: bash bin/test_nous_sync.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python3 -B - "${ROOT}/bin/nous-sync.py" <<'PY'
import importlib.util
import json
import os
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import patch


class NousSyncTests(unittest.TestCase):
    def setUp(self):
        clock = patch.object(sync, "time")
        clock.start().time.return_value = datetime(2026, 1, 15, tzinfo=timezone.utc).timestamp()
        self.addCleanup(clock.stop)

    def test_decay_uses_last_validation_and_archives_only_below_floor(self):
        principles = [
            {"confidence": 0.9, "created": "2025-12-01T00:00:00Z",
             "last_validated": "2026-01-01T00:00:00Z"},
            {"confidence": 0.25, "created": "2026-01-08T00:00:00Z"},
            {"confidence": 0.24, "last_validated": "2026-01-08T00:00:00Z"},
            {"confidence": 0.05, "last_validated": "2026-01-01T00:00:00Z"},
            {"confidence": 0.6, "last_validated": "invalid"},
        ]
        active, archived = sync.apply_confidence_decay(principles)
        self.assertEqual([p["confidence"] for p in active], [0.8, 0.2, 0.6])
        self.assertEqual([p["decay_applied"] for p in active], [0.1, 0.05, 0.0])
        self.assertEqual([p["confidence"] for p in archived], [0.19, 0.0])
        self.assertEqual([p["status"] for p in archived], ["archived", "archived"])

    def test_recommendations_require_five_at_or_above_threshold(self):
        principles = [{"confidence": 0.9, "controllable": "limit"} for _ in range(4)]
        boundary = {
            "confidence": 0.7999, "controllable": "interval", "id": "p5",
            "scope": "repo", "effect_size": {"recommended_value": 15},
            "text": "reduce waits", "evidence": ["a", "b"],
        }
        principles.append(boundary)
        self.assertIsNone(sync.generate_recommendations(principles))
        boundary["confidence"] = 0.8
        principles.append({"confidence": 0.79, "controllable": "ignored"})
        result = sync.generate_recommendations(principles)
        self.assertEqual(len(result["recommendations"]), 5)
        self.assertEqual(result["recommendations"][-1], {
            "var": "interval", "proposed": 15, "rationale": "p5: reduce waits",
            "confidence": 0.8, "evidence_count": 2, "scope": "repo",
        })
        self.assertIsNone(sync.generate_recommendations([{"confidence": 0.9}] * 5))

    def test_conflicts_require_opposite_numeric_effects_on_a_shared_control_and_metric(self):
        governor = {
            "id": "g", "scope": "governor", "controllable": "limit",
            "effect_size": {"latency": 2, "cost": -1, "rate": 3, "quality": 1},
        }
        repo = {
            "id": "r", "scope": "repo", "controllable": "limit",
            "effect_size": {"latency": -0.5, "cost": -2, "quality": "unknown"},
        }
        other = dict(repo, id="other", controllable="interval")
        same_scope = dict(repo, id="local", scope="governor")
        self.assertEqual(sync.detect_cross_scope_conflicts([governor, repo, other, same_scope]), [{
            "governor_principle": "g", "repo_principle": "r", "metric": "latency",
            "governor_effect": 2, "repo_effect": -0.5,
        }])

    def test_sync_tags_active_principles_and_records_conflicts(self):
        (root / "regime").write_text("busy\n")
        for scope, phase, effect in [("governor", "ANALYSIS", 1), ("repo", "EXTRACTION", -1)]:
            work = root / scope
            work.mkdir()
            (work / "state.json").write_text(json.dumps({"phase": phase, "iteration": 2}))
            (work / "principles.json").write_text(json.dumps([{
                "id": scope, "confidence": 0.9, "last_validated": "2026-01-08T00:00:00Z",
                "controllable": "limit", "effect_size": {"latency": effect},
            }]))
        (root / "principles.json").write_text('[{"id": "old", "confidence": 0.1}]')
        (root / "recommendations.json").write_text("{}")
        sync.main()
        active = json.loads((root / "principles.json").read_text())
        self.assertEqual(
            [(p["scope"], p["regime"], p["confidence"]) for p in active],
            [("governor", "busy", 0.85), ("repo", "busy", 0.85)],
        )
        self.assertFalse((root / "recommendations.json").exists())
        entry = json.loads((root / "ledger.jsonl").read_text())
        self.assertEqual(entry["scope"], "both")
        self.assertEqual(entry["principle_count"], 2)
        self.assertEqual(entry["conflicts_detected"], 1)


# The script resolves its environment at import time. Keep all reads and writes
# inside the temporary directory, including the governor's regime file.
with tempfile.TemporaryDirectory() as workspace:
    root = Path(workspace)
    os.environ.update(NOUS_RUN_DIR=workspace, GOV_STATE_DIR=workspace)
    spec = importlib.util.spec_from_file_location("nous_sync", sys.argv[1])
    sync = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(sync)
    unittest.main(argv=[sys.argv[0]])
PY
