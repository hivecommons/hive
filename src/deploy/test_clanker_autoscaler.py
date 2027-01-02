#!/usr/bin/env python3
"""Rules of the clanker autoscaler (src/deploy/clanker-autoscaler/autoscaler.py).

Every fixture below is a line the autoscaler logged, or a figure measured, on a
live fleet on 2026-12-22 (#26122):

  DECISION scanner: scale UP 20 -> 81            while KEDA held the Deployment at 20
  reviewer: scale UP 20 -> 36                    same
  lane scanner role-work unreadable (implausible offerable_total=285 (> 200));
      using stage-tracker count                  then sized from ~290 stage rows
  20 -> 100 in one decision                      SCANNER_MAX was 100
  17 of 35 scanners busy with 200 on offer       it still wanted more
  16 of 20 reviewers busy with 41 on offer       it still wanted more

One test class per rule: single owner, lane sanity bound, hold on a bad read,
bounded steps, utilisation, busy workers are demand (#26731), the adjudicator's
lane, shipped defaults, "every line names its input",
a fresh service-account token per request, least-privilege manifests, the
liveness heartbeat (#28189), and the producer-cap standback (#28748).
No network and no cluster: the hive and the Kubernetes API are fakes.
"""

import importlib.util
import io
import os
from pathlib import Path
import re
import tempfile
import unittest
import urllib.error
import urllib.request
import warnings
from contextlib import redirect_stdout
from datetime import datetime, timezone

import yaml

DEPLOY = Path(__file__).resolve().parent
FLEET_DIR = DEPLOY / "clanker-autoscaler"
SCRIPT = FLEET_DIR / "autoscaler.py"
DOC = DEPLOY.parent / "docs" / "clanker-autoscaler.md"

NOW = 1797944280  # 2026-12-22T12:58:00Z
FRESH = "2026-12-22T12:57:30Z"
STALE = "2026-12-22T12:20:00Z"


def stamp(epoch):
    """The ISO-Z form /api/status publishes, for an epoch second."""
    return datetime.fromtimestamp(epoch, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

# Knob values the fixtures were measured under.
INCIDENT_ENV = {
    "SCANNER_MAX": "100",
    "SCANNER_MIN": "0",
    "SCANNER_ITEMS_PER_REPLICA": "1",
    "REVIEWER_MAX": "100",
    "REVIEWER_MIN": "1",
    "REVIEWER_PRS_PER_REPLICA": "1",
    "REVIEWER_FLOOR": "1",
    "ARCHITECT_MIN": "0",
    "ARCHITECT_MAX": "12",
    "ARCHITECT_ITEMS_PER_REPLICA": "4",
}


def load(env=None):
    """A fresh copy of the autoscaler module under the given environment."""
    saved = dict(os.environ)
    try:
        for key in list(os.environ):
            if key.endswith(("_MAX", "_MIN", "_PER_REPLICA", "_FLOOR")) or key.startswith(
                    ("LANE_", "UTIL", "SCALE_UP_", "STATUS_", "OWNER_", "COOLDOWN_", "DOWN_", "ROLES")):
                del os.environ[key]
        os.environ.update(INCIDENT_ENV)
        os.environ["LANE_STAGE_TAKE_MAX"] = "0"
        os.environ.update(env or {})
        spec = importlib.util.spec_from_file_location("clanker_autoscaler_under_test", SCRIPT)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        # role_cfg reads the per-role knobs lazily; pin them for the test's life.
        pinned = dict(os.environ)
        module.env_int = lambda name, default: int(pinned.get(name, str(default)))
        return module
    finally:
        os.environ.clear()
        os.environ.update(saved)


def board(actionable=247, remediation=43, review=45, other=120):
    """A stage-tracker payload: actionable + remediation is about 290, as measured."""
    items = [{"stage_label": "stage/010-actionable"} for _ in range(actionable)]
    items += [{"stage_label": "stage/070-fixing", "review_activity": {"state": "changes_requested"}}
              for _ in range(remediation)]
    items += [{"stage_label": "stage/050-review-pending", "review_activity": {"state": "pending"}}
              for _ in range(review)]
    items += [{"stage_label": "stage/040-covered-by-pr"} for _ in range(other)]
    return {"items": items, "merged": {"velocity_per_hour": 27.0}, "open_issues": 420, "open_prs": 114}


def roster(**roles):
    """clankerAgents rows: roster(scanner=(17, 35)) is 17 busy of 35."""
    rows = []
    for role, (busy, total) in roles.items():
        for index in range(total):
            row = {"login": "someone", "role": role,
                   "transport": "external" if index % 2 else "relay"}
            if index < busy:
                row["items"] = [{"repo": "acme/widget", "number": index + 1, "state": "working"}]
            rows.append(row)
    return rows


def http_error(code):
    return urllib.error.HTTPError("https://hive.example.com", code, "error", {}, io.BytesIO())


class FakeHive:
    """Stands in for hive_get(). Each value is a payload or an exception to raise."""

    def __init__(self, stages=None, status=None, lanes=None, track=None, weights=None):
        self.stages = board() if stages is None else stages
        self.status = {"timestamp": FRESH, "clankerAgents": []} if status is None else status
        self.lanes = lanes or {}
        # The adjudicator's track record. The default is the answer a hive that
        # predates the signal gives: HTTP 404, so the pool keeps its lane
        # sizing and every pre-signal fixture below still exercises it.
        self.track = http_error(404) if track is None else track
        # How producers are spread over repositories. 404: an older hive.
        self.weights = http_error(404) if weights is None else weights

    def __call__(self, path):
        if path == "/api/stage-tracker":
            answer = self.stages
        elif path == "/api/status":
            answer = self.status
        elif path == "/api/adjudicator/track-record":
            answer = self.track
        elif path == "/api/producers/repo-weights":
            answer = self.weights
        else:
            role = re.search(r"role=([a-z-]+)", path).group(1)
            default = {"offerable_total": 0, "total": 0, "generated_at": FRESH}
            if role == "adjudicator":
                default["lane"] = "adjudication_queue"
            answer = self.lanes.get(role, default)
        if isinstance(answer, BaseException):
            raise answer
        return answer


class FakeKube:
    namespace = "hive-clankers"

    def __init__(self, replicas, scaledobjects=None, hpas=None, ready=None):
        self.replicas = dict(replicas)
        # readyReplicas the Deployment status reports, per clanker-<role>:
        # the fleet report sends it beside the want. Defaults to the spec
        # count (a settled Deployment), so tests that never look at it are
        # unchanged.
        self.ready = dict(replicas) if ready is None else dict(ready)
        self._scaledobjects = scaledobjects if scaledobjects is not None else []
        self._hpas = hpas if hpas is not None else []
        self.patched = []
        self.created = []

    def deployment_opt(self, name):
        if name not in self.replicas:
            return None
        return {"spec": {"replicas": self.replicas[name]},
                "status": {"readyReplicas": self.ready.get(name, 0)}}

    def set_replicas(self, name, count):
        self.patched.append((name, count))
        self.replicas[name] = count

    def create_deployment(self, manifest):
        self.created.append(manifest)

    def configmap(self, name):
        return {"data": {}}

    def patch_configmap_data(self, name, data):
        pass

    def _answer(self, value):
        if isinstance(value, BaseException):
            raise value
        return value

    def scaledobjects(self):
        return self._answer(self._scaledobjects)

    def hpas(self):
        return self._answer(self._hpas)


def scaledobject(name, target, annotations=None, max_replicas=20):
    return {"metadata": {"name": name, "annotations": annotations or {}},
            "spec": {"scaleTargetRef": {"name": target}, "minReplicaCount": 1,
                     "maxReplicaCount": max_replicas}}


def hpa(name, target, max_replicas=20):
    return {"metadata": {"name": name},
            "spec": {"scaleTargetRef": {"kind": "Deployment", "name": target},
                     "minReplicas": 1, "maxReplicas": max_replicas}}


class Harness(unittest.TestCase):
    roles = "scanner,reviewer"
    env = {}

    def setUp(self):
        env = {"ROLES": self.roles}
        env.update(self.env)
        self.mod = load(env)

    def sense(self, hive):
        self.mod.hive_get = hive
        out = io.StringIO()
        with redirect_stdout(out):
            sig = self.mod.sense(now=NOW)
        return sig, out.getvalue()

    def round(self, kube, hive, state=None, now=NOW):
        """One sense + act round. Returns the log text."""
        self.mod.hive_get = hive
        state = self.mod.new_state() if state is None else state
        out = io.StringIO()
        with redirect_stdout(out):
            sig = self.mod.sense(now=now)
            self.mod.run_round(kube, sig, state, now, 1)
        return out.getvalue()

    def role_line(self, log, role):
        lines = [line for line in log.splitlines() if re.search(r"\]\s+(DECISION )?%s: " % role, line)]
        self.assertEqual(len(lines), 1, "expected exactly one line for %s in:\n%s" % (role, log))
        return lines[0]


class SingleOwner(Harness):
    """One scaler per Deployment. Fixture: KEDA (max 20) and the autoscaler both
    owned clanker-scanner and clanker-reviewer; 'DECISION scanner: scale UP 20 ->
    81' was logged all night while the Deployments stayed at 20."""

    def hive(self):
        return FakeHive(
            status={"timestamp": FRESH, "clankerAgents": roster(scanner=(20, 20), reviewer=(20, 20))},
            lanes={"scanner": {"offerable_total": 81, "generated_at": FRESH},
                   "reviewer": {"offerable_total": 36, "generated_at": FRESH}})

    def test_active_scaledobject_means_the_deployment_is_not_managed(self):
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20},
                        scaledobjects=[scaledobject("clanker-scanner", "clanker-scanner"),
                                       scaledobject("clanker-reviewer", "clanker-reviewer")])
        log = self.round(kube, self.hive())
        self.assertEqual(kube.patched, [], "a Deployment KEDA owns must not be patched")
        for role in ("scanner", "reviewer"):
            line = self.role_line(log, role)
            self.assertIn("REFUSING to manage clanker-%s" % role, line)
            self.assertIn("ScaledObject/clanker-%s (min 1, max 20)" % role, line)
            self.assertNotIn("DECISION", line)

    def test_paused_scaledobject_is_not_an_owner(self):
        paused = {"autoscaling.keda.sh/paused": "true"}
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20},
                        scaledobjects=[scaledobject("clanker-scanner", "clanker-scanner", paused),
                                       scaledobject("clanker-reviewer", "clanker-reviewer", paused)])
        log = self.round(kube, self.hive())
        self.assertEqual(kube.patched, [("clanker-scanner", 25), ("clanker-reviewer", 25)])
        self.assertIn("paused, not an owner: ScaledObject/clanker-scanner", self.role_line(log, "scanner"))

    def test_paused_replicas_pin_is_still_an_owner(self):
        pinned = {"autoscaling.keda.sh/paused": "true", "autoscaling.keda.sh/paused-replicas": "20"}
        active, paused = self.mod.competing_scalers(
            "clanker-scanner", [scaledobject("clanker-scanner", "clanker-scanner", pinned)], [])
        self.assertEqual(len(active), 1)
        self.assertEqual(paused, [])

    def test_hpa_means_the_deployment_is_not_managed(self):
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20},
                        hpas=[hpa("keda-hpa-clanker-reviewer", "clanker-reviewer")])
        log = self.round(kube, self.hive())
        self.assertEqual(kube.patched, [("clanker-scanner", 25)])
        self.assertIn("HorizontalPodAutoscaler/keda-hpa-clanker-reviewer (min 1, max 20)",
                      self.role_line(log, "reviewer"))

    def test_scaler_of_another_deployment_or_kind_is_ignored(self):
        other_kind = scaledobject("x", "clanker-scanner")
        other_kind["spec"]["scaleTargetRef"]["kind"] = "StatefulSet"
        active, paused = self.mod.competing_scalers(
            "clanker-scanner",
            [scaledobject("clanker-reviewer", "clanker-reviewer"), other_kind],
            [hpa("h", "clanker-reviewer")])
        self.assertEqual((active, paused), ([], []))

    def test_unreadable_scaler_list_is_said_loudly_and_does_not_stop_scaling(self):
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20}, scaledobjects=http_error(403))
        log = self.round(kube, self.hive())
        self.assertIn("OWNER GUARD UNVERIFIED: cannot list KEDA ScaledObjects (HTTP 403)", log)
        self.assertIn("WITHOUT checking for a second scaler", log)
        self.assertEqual(kube.patched, [("clanker-scanner", 25), ("clanker-reviewer", 25)])

    def test_strict_guard_manages_nothing_it_cannot_verify(self):
        self.mod.OWNER_GUARD_STRICT = True
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20}, hpas=http_error(403))
        log = self.round(kube, self.hive())
        self.assertEqual(kube.patched, [])
        self.assertIn("NOT MANAGED: ownership of clanker-scanner could not be verified",
                      self.role_line(log, "scanner"))

    def test_shipped_manifests_carry_no_second_scaler_and_grant_the_guard_its_read(self):
        kinds = []
        role_rules = []
        for path in sorted(FLEET_DIR.glob("*.yaml")):
            for doc in yaml.safe_load_all(path.read_text()):
                if not isinstance(doc, dict):
                    continue
                kinds.append(doc.get("kind"))
                if doc.get("kind") == "Role":
                    role_rules = doc["rules"]
        self.assertIn("Deployment", kinds)
        self.assertNotIn("ScaledObject", kinds, "the shipped fleet must not carry a KEDA ScaledObject")
        self.assertNotIn("HorizontalPodAutoscaler", kinds)
        readable = {(group, resource) for rule in role_rules for group in rule["apiGroups"]
                    for resource in rule["resources"] if "list" in rule["verbs"]}
        self.assertIn(("keda.sh", "scaledobjects"), readable)
        self.assertIn(("autoscaling", "horizontalpodautoscalers"), readable)
        for rule in role_rules:
            if set(rule["apiGroups"]) & {"keda.sh", "autoscaling"}:
                self.assertEqual(sorted(rule["verbs"]), ["get", "list"], "the guard is read-only")


class LaneSanityBound(Harness):
    """Fixture: 'implausible offerable_total=285 (> 200)' on a board whose
    actionable + needs_remediation was about 290."""

    roles = "scanner"

    def test_285_on_a_board_of_several_hundred_is_a_valid_read(self):
        sig, log = self.sense(FakeHive(lanes={"scanner": {"offerable_total": 285, "generated_at": FRESH}}))
        self.assertEqual(sig["offerable"]["scanner"], 285)
        self.assertEqual(sig["hold"], {})
        self.assertNotIn("implausible", log)
        want, reason, mode = self.mod.want_for("scanner", sig)
        self.assertEqual(mode, self.mod.MODE_LANE)
        self.assertIn("lane offerable_total=285 /1 per replica", reason)

    def test_bound_follows_the_board_not_a_fixed_number(self):
        self.assertEqual(self.mod.lane_sane_bound(455), 1365)
        self.assertEqual(self.mod.lane_sane_bound(10), 200, "a small board still allows a modest lane")
        self.assertEqual(self.mod.lane_sane_bound(1000000), 10000, "absolute ceiling")
        self.assertGreater(self.mod.LANE_OFFERABLE_SANE_MAX, 200)

    def test_a_nonsense_depth_is_still_rejected_and_holds(self):
        for depth in (50000, 1366, -1):
            sig, log = self.sense(FakeHive(lanes={"scanner": {"offerable_total": depth, "generated_at": FRESH}}))
            self.assertIsNone(sig["offerable"]["scanner"], depth)
            self.assertIn("implausible offerable_total=%d" % depth, sig["hold"]["scanner"])
            self.assertEqual(self.mod.want_for("scanner", sig)[2], self.mod.MODE_HOLD)

    def test_the_largest_valid_depth_is_accepted(self):
        sig, _ = self.sense(FakeHive(lanes={"scanner": {"offerable_total": 1365, "generated_at": FRESH}}))
        self.assertEqual(sig["offerable"]["scanner"], 1365)

    def test_rejected_depth_never_sizes_the_role_from_stage_counts(self):
        kube = FakeKube({"clanker-scanner": 20})
        log = self.round(kube, FakeHive(lanes={"scanner": {"offerable_total": 50000, "generated_at": FRESH}}))
        self.assertEqual(kube.patched, [], "the old code scaled 20 -> 100 here")
        self.assertIn("HELD: no scale-up and no scale-down", self.role_line(log, "scanner"))


class HoldOnBadRead(Harness):
    """Fixture: the hive was stalled, the lane listing timed out, and the
    autoscaler fell back to ~290 stage rows and scaled scanners to SCANNER_MAX."""

    roles = "scanner,reviewer,architect"

    def assert_all_held(self, hive, replicas, expect):
        kube = FakeKube(replicas)
        log = self.round(kube, hive)
        self.assertEqual(kube.patched, [], log)
        self.assertEqual(kube.replicas, replicas)
        for role in ("scanner", "reviewer", "architect"):
            line = self.role_line(log, role)
            self.assertIn("HELD: no scale-up and no scale-down", line)
            self.assertIn(expect, line)
        return log

    def test_lane_timeout_holds_the_role_and_only_that_role(self):
        hive = FakeHive(
            status={"timestamp": FRESH, "clankerAgents": roster(reviewer=(20, 20))},
            lanes={"scanner": TimeoutError("timed out"),
                   "reviewer": {"offerable_total": 41, "generated_at": FRESH},
                   "architect": {"offerable_total": 8, "total": 9, "generated_at": FRESH}})
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20, "clanker-architect": 2})
        log = self.round(kube, hive)
        scanner = self.role_line(log, "scanner")
        self.assertIn("HELD: no scale-up and no scale-down", scanner)
        self.assertIn("lane scanner unavailable (listing timeout", scanner)
        self.assertIn("stage-tracker (actionable=247 + needs_remediation=43)=290 seen but not used", scanner)
        self.assertEqual(kube.replicas["clanker-scanner"], 20, "must not scale UP on a fallback count")
        self.assertEqual(kube.patched, [("clanker-reviewer", 25)], "a readable lane still scales")

    def test_lane_timeout_does_not_scale_down_either(self):
        hive = FakeHive(stages=board(actionable=1, remediation=0),
                        lanes={"scanner": TimeoutError("timed out")})
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 1, "clanker-architect": 1})
        state = self.mod.new_state()
        for step in range(5):
            self.round(kube, hive, state, NOW + step * 1000)
        self.assertEqual(kube.replicas["clanker-scanner"], 20)

    def test_lane_5xx_holds(self):
        for code in (500, 502, 503):
            hive = FakeHive(lanes={"scanner": http_error(code), "architect": http_error(code)})
            kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 1, "clanker-architect": 6})
            log = self.round(kube, hive)
            self.assertIn("lane scanner unavailable (HTTP %d)" % code, self.role_line(log, "scanner"))
            self.assertIn("lane architect unavailable (HTTP %d)" % code, self.role_line(log, "architect"))
            self.assertEqual(kube.replicas["clanker-scanner"], 20)
            self.assertEqual(kube.replicas["clanker-architect"], 6)

    def test_refused_lane_is_no_demand_not_a_bad_read(self):
        # 409 is the status the hive's role-work endpoint actually answers for
        # a role it has no lane for (unconfigured, disabled, lane-table-only),
        # so it must be refused here, not held as a bad read.
        for code in (400, 403, 404, 409):
            hive = FakeHive(lanes={"architect": http_error(code)})
            sig, log = self.sense(hive)
            self.assertNotIn("architect", sig["hold"])
            self.assertEqual(sig["lanes"]["architect"], 0)
            self.assertIn("lane architect refused (HTTP %d)" % code, log)

    def test_refused_lane_driven_role_scales_down_not_holds(self):
        # The same refusal for a lane-driven role (scanner/reviewer) used to
        # fall into the generic bad-read branch and hold the pool at its
        # current size forever; it must shrink to its floor instead.
        hive = FakeHive(lanes={"scanner": http_error(409),
                               "reviewer": {"offerable_total": 41, "generated_at": FRESH},
                               "architect": {"offerable_total": 8, "total": 9, "generated_at": FRESH}})
        sig, log = self.sense(hive)
        self.assertNotIn("scanner", sig["hold"])
        self.assertEqual(sig["offerable"]["scanner"], 0)
        self.assertEqual(sig["refused"], {"scanner"})
        self.assertIn("lane scanner refused (HTTP 409)", log)
        want, reason, mode = self.mod.want_for("scanner", sig)
        self.assertEqual((want, mode), (1, self.mod.MODE_LANE),
                         "a refused lane leaves the never-zero floor, not a hold")
        self.assertIn("lane refused: no measurable demand", reason)
        self.assertIn("stage-tracker (actionable=247 + needs_remediation=43)=290 seen but not used", reason)
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20})
        state = self.mod.new_state()
        first = self.round(kube, hive, state, NOW)
        scanner = self.role_line(first, "scanner")
        self.assertIn("20 -> 1 HELD by down-streak (1/2 rounds", scanner)
        second = self.round(kube, hive, state, NOW + 90)
        self.assertIn("DECISION scanner: scale DOWN 20 -> 1", self.role_line(second, "scanner"))
        self.assertEqual(kube.replicas["clanker-scanner"], 1)
        self.assertIn(("clanker-reviewer", 25), kube.patched, "a readable lane still scales")

    def test_stage_take_max_never_widens_a_refused_lane(self):
        # LANE_STAGE_TAKE_MAX takes the larger of the lane depth and the
        # stage-tracker depth, but only for a lane that was READ: a refused
        # lane must not be widened to 290 stage rows.
        mod = load({"ROLES": "scanner", "LANE_STAGE_TAKE_MAX": "1"})
        mod.hive_get = FakeHive(lanes={"scanner": http_error(409)})
        sig = mod.sense(now=NOW)
        want, reason, mode = mod.want_for("scanner", sig)
        self.assertEqual((want, mode), (1, mod.MODE_LANE))
        self.assertIn("seen but not used", reason)
        self.assertNotIn("took 290", reason)

    def test_stale_lane_listing_holds(self):
        hive = FakeHive(lanes={"scanner": {"offerable_total": 60, "generated_at": STALE}})
        sig, _ = self.sense(hive)
        self.assertIn("stale lane listing", sig["hold"]["scanner"])
        fresh = FakeHive(lanes={"scanner": {"offerable_total": 60,
                                            "generated_at": "2026-12-22T12:57:59.146820425Z"}})
        self.assertEqual(self.sense(fresh)[0]["hold"], {})

    def test_a_stale_or_implausible_lane_holds_a_non_lane_driven_role_too(self):
        # architect and ci-maintainer scale on their lane as well, so the
        # staleness and sanity checks must hold them exactly as they hold
        # scanner and reviewer - otherwise a bad read sizes their pools while
        # the driven roles are safely held.
        for lane in ({"offerable_total": 8, "generated_at": STALE},
                     {"offerable_total": 50000, "generated_at": FRESH}):
            hive = FakeHive(lanes={"architect": lane})
            sig, log = self.sense(hive)
            self.assertIn("architect", sig["hold"], lane)
            self.assertIn("HOLDING architect this round", log)
            kube = FakeKube({"clanker-architect": 2})
            self.round(kube, hive)
            self.assertEqual(kube.patched, [], "a bad lane read must not move the role in either direction")

    def test_status_unreadable_holds_every_role(self):
        for failure, said in ((http_error(503), "HTTP 503"), (TimeoutError("timed out"), "listing timeout")):
            hive = FakeHive(status=failure,
                            lanes={"scanner": {"offerable_total": 285, "generated_at": FRESH},
                                   "reviewer": {"offerable_total": 0, "generated_at": FRESH},
                                   "architect": {"offerable_total": 40, "generated_at": FRESH}})
            self.assert_all_held(hive, {"clanker-scanner": 20, "clanker-reviewer": 20, "clanker-architect": 2},
                                 "hive unhealthy: /api/status unreadable (%s" % said)

    def test_stale_status_timestamp_holds_every_role(self):
        hive = FakeHive(status={"timestamp": STALE, "clankerAgents": []},
                        lanes={"scanner": {"offerable_total": 285, "generated_at": FRESH},
                               "architect": {"offerable_total": 40, "generated_at": FRESH}})
        self.assert_all_held(hive, {"clanker-scanner": 20, "clanker-reviewer": 20, "clanker-architect": 2},
                             "/api/status timestamp %s is 2280s old (> 1800s)" % STALE)

    def test_fresh_or_absent_timestamp_does_not_hold(self):
        self.assertIsNone(self.mod.hive_health({"timestamp": FRESH}, None, NOW))
        self.assertIsNone(self.mod.hive_health({}, None, NOW))
        self.assertIsNone(self.mod.hive_health({"timestamp": "2026-12-22T12:28:00Z"}, None, NOW),
                          "exactly at the limit is not stale")
        self.assertIsNotNone(self.mod.hive_health({"timestamp": "2026-12-22T12:27:59Z"}, None, NOW))
        self.assertIsNotNone(self.mod.hive_health({"timestamp": "2026-12-22T07:27:59-05:00"}, None, NOW))

    def test_held_round_does_not_create_the_adjudicator(self):
        mod = load({"ROLES": "adjudicator"})
        mod.hive_get = FakeHive(status=http_error(500))
        kube = FakeKube({})
        out = io.StringIO()
        with redirect_stdout(out):
            mod.run_round(kube, mod.sense(now=NOW), mod.new_state(), NOW, 1)
        self.assertEqual(kube.created, [])
        self.assertIn("not creating it", out.getvalue())

    def test_an_empty_board_is_a_valid_read_not_a_hold(self):
        # A board with nothing on it is zero demand, not a bad read: the pools
        # sink to their floors through the normal streak and cooldown instead
        # of being frozen above them.
        hive = FakeHive(stages={"items": [], "merged": {"velocity_per_hour": 0.0},
                                "open_issues": 0, "open_prs": 0},
                        lanes={"scanner": {"offerable_total": 0, "generated_at": FRESH},
                               "reviewer": {"offerable_total": 0, "generated_at": FRESH},
                               "architect": {"offerable_total": 0, "generated_at": FRESH}})
        sig, log = self.sense(hive)
        self.assertEqual(sig["board_total"], 0)
        self.assertEqual(sig["hold"], {})
        self.assertNotIn("HOLDING", log)
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20, "clanker-architect": 2})
        state = self.mod.new_state()
        first = self.round(kube, hive, state, NOW)
        self.assertIn("20 -> 1 HELD by down-streak (1/2 rounds", self.role_line(first, "scanner"))
        second = self.round(kube, hive, state, NOW + 90)
        self.assertIn("DECISION scanner: scale DOWN 20 -> 1", self.role_line(second, "scanner"))
        self.assertEqual(kube.replicas["clanker-scanner"], 1, "an empty board must not freeze the pool")

    def test_a_board_without_an_items_list_is_still_a_bad_read(self):
        # The hive's initializing reply carries no items key, and a malformed
        # payload may carry a non-list: both skip the round, they are not an
        # empty board.
        for stages in ({"status": "initializing"}, {"items": None}, {"items": 3}, {}):
            hive = FakeHive(stages=stages)
            self.mod.hive_get = hive
            with self.assertRaises(RuntimeError):
                self.mod.sense(now=NOW)


class BoundedSteps(Harness):
    """Fixture: 20 -> 100 in one decision."""

    roles = "scanner"

    def busy_hive(self, offerable, workers):
        return FakeHive(status={"timestamp": FRESH, "clankerAgents": roster(scanner=(workers, workers))},
                        lanes={"scanner": {"offerable_total": offerable, "generated_at": FRESH}})

    def test_20_to_100_becomes_one_step_of_25_percent(self):
        kube = FakeKube({"clanker-scanner": 20})
        log = self.round(kube, self.busy_hive(285, 20))
        self.assertEqual(kube.patched, [("clanker-scanner", 25)])
        line = self.role_line(log, "scanner")
        self.assertIn("DECISION scanner: scale UP 20 -> 25", line)
        self.assertIn("step-limited from 100: at most +5 per decision (larger of +4 replicas and +25%)", line)

    def test_step_is_the_larger_of_replicas_and_percent(self):
        self.assertEqual(self.mod.max_scale_up_step(0), 4)
        self.assertEqual(self.mod.max_scale_up_step(4), 4)
        self.assertEqual(self.mod.max_scale_up_step(16), 4)
        self.assertEqual(self.mod.max_scale_up_step(17), 5)
        self.assertEqual(self.mod.max_scale_up_step(40), 10)
        self.assertEqual(self.mod.apply_step_limit(20, 24), (24, None), "inside one step: untouched")
        self.assertEqual(self.mod.apply_step_limit(20, 25), (25, None))
        self.assertEqual(self.mod.apply_step_limit(20, 26)[0], 25)

    def test_step_is_configurable(self):
        mod = load({"ROLES": "scanner", "SCALE_UP_MAX_STEP_REPLICAS": "2", "SCALE_UP_MAX_STEP_PERCENT": "50"})
        self.assertEqual(mod.max_scale_up_step(2), 2)
        self.assertEqual(mod.max_scale_up_step(20), 10)

    def test_cooldown_still_applies_between_steps(self):
        kube = FakeKube({"clanker-scanner": 20})
        state = self.mod.new_state()
        self.round(kube, self.busy_hive(285, 20), state, NOW)
        log = self.round(kube, self.busy_hive(285, 25), state, NOW + 90)
        self.assertEqual(kube.replicas["clanker-scanner"], 25)
        self.assertIn("HELD by up-cooldown (90s left", self.role_line(log, "scanner"))
        self.round(kube, self.busy_hive(285, 25), state, NOW + 180)
        self.assertEqual(kube.replicas["clanker-scanner"], 32, "25 + ceil(25 x 25%)")

    def test_creating_the_adjudicator_deployment_is_bounded_by_one_step_too(self):
        # Creation is a scale-up from zero: 40 offerable pull requests ask for
        # 40 replicas, the ceiling clamps that to 12, and the step limit must
        # still bound the created Deployment to one step (4) rather than
        # jumping straight to the ceiling.
        mod = load({"ROLES": "adjudicator"})
        mod.hive_get = FakeHive(lanes={"adjudicator": {
            "lane": "adjudication_queue", "offerable_total": 40, "generated_at": FRESH}})
        mod.adjudicator_manifest = lambda kube, replicas: {"spec": {"replicas": replicas}}
        kube = FakeKube({})
        out = io.StringIO()
        with redirect_stdout(out):
            mod.run_round(kube, mod.sense(now=NOW), mod.new_state(), NOW, 1)
        self.assertEqual([m["spec"]["replicas"] for m in kube.created], [4])
        self.assertIn("CREATED deployment with 4 replica(s)", out.getvalue())
        self.assertIn("step-limited from 12: at most +4 per decision", out.getvalue())

    def test_a_refused_patch_is_not_recorded_as_a_change(self):
        kube = FakeKube({"clanker-scanner": 20})

        def refuse(name, count):
            raise http_error(403)
        kube.set_replicas = refuse
        state = self.mod.new_state()
        log = self.round(kube, self.busy_hive(285, 20), state, NOW)
        self.assertIn("PATCH FAILED", log)
        self.assertEqual(state["last_change"], {}, "a failed patch must not start the up-cooldown")

    def test_a_round_blocked_by_the_up_cooldown_breaks_the_down_streak(self):
        # DOWN_STREAK_ROUNDS means consecutive rounds with a lower target. A
        # round whose target is higher - even one held back by the up-cooldown -
        # restarts the count, so two lower-target rounds separated by one
        # higher-target round must not scale down.
        kube = FakeKube({"clanker-scanner": 20})
        state = self.mod.new_state()
        state["last_change"]["scanner"] = NOW - 100  # both cooldowns run from here
        quiet = FakeHive(status={"timestamp": FRESH, "clankerAgents": []},
                         lanes={"scanner": {"offerable_total": 0, "generated_at": FRESH}})
        busy = self.busy_hive(285, 20)
        first = self.round(kube, quiet, state, NOW)
        self.assertIn("HELD by down-cooldown", self.role_line(first, "scanner"))
        second = self.round(kube, busy, state, NOW + 10)
        self.assertIn("HELD by up-cooldown", self.role_line(second, "scanner"))
        third = self.round(kube, quiet, state, NOW + 501)
        self.assertIn("HELD by down-streak (1/2 rounds", self.role_line(third, "scanner"))
        self.assertEqual(kube.patched, [], "the streak was broken by the higher-target round")


class Utilisation(Harness):
    """Fixtures: 17 of 35 scanners busy with 200 on offer; 16 of 20 reviewers
    busy with 41 on offer. Both wanted more workers."""

    def hive(self, scanner=(17, 35), reviewer=(16, 20), scanner_lane=200, reviewer_lane=41):
        return FakeHive(
            status={"timestamp": FRESH, "clankerAgents": roster(scanner=scanner, reviewer=reviewer)},
            lanes={"scanner": {"offerable_total": scanner_lane, "generated_at": FRESH},
                   "reviewer": {"offerable_total": reviewer_lane, "generated_at": FRESH}})

    def test_no_scale_up_while_workers_are_idle(self):
        kube = FakeKube({"clanker-scanner": 35, "clanker-reviewer": 20})
        log = self.round(kube, self.hive())
        self.assertEqual(kube.patched, [])
        scanner = self.role_line(log, "scanner")
        self.assertIn("scale-up to 100 BLOCKED by utilisation: 17 of 35 scanner workers busy", scanner)
        self.assertIn("49% < 85% needed to add workers", scanner)
        self.assertIn("lane offerable_total=200", scanner)
        reviewer = self.role_line(log, "reviewer")
        self.assertIn("20 -> 20 (no change", reviewer)
        self.assertIn("scale-up to 57 BLOCKED by utilisation: 16 of 20 reviewer workers busy", reviewer)
        self.assertIn("80% < 85%", reviewer)

    def test_scale_up_once_the_pool_is_busy(self):
        kube = FakeKube({"clanker-scanner": 35, "clanker-reviewer": 20})
        self.round(kube, self.hive(scanner=(30, 35), reviewer=(17, 20)))
        self.assertEqual(kube.patched, [("clanker-scanner", 44), ("clanker-reviewer", 25)],
                         "30/35 = 86% and 17/20 = 85% both meet the 85% bar")

    def test_one_idle_worker_does_not_block_a_small_pool(self):
        kube = FakeKube({"clanker-scanner": 35, "clanker-reviewer": 5})
        self.round(kube, self.hive(reviewer=(4, 5), reviewer_lane=10))
        self.assertIn(("clanker-reviewer", 9), kube.patched, "4 of 5 busy with 10 on offer grows by one step")

    def test_two_idle_workers_block_and_the_slack_is_a_setting(self):
        rows = {"reviewer": {"total": 5, "busy": 3, "by_transport": {}}}
        for slack, expected in (("1", 5), ("2", 13)):
            mod = load({"ROLES": "reviewer", "UTIL_SCALE_UP_IDLE_SLACK": slack})
            want, _ = mod.apply_utilisation("reviewer", 5, 13, mod.role_cfg("reviewer"), rows)
            self.assertEqual(want, expected, "slack %s" % slack)

    def test_items_a_worker_holds_are_not_demand_for_more_workers(self):
        def item(expires):
            return {"claimed_by": "farm#1", "claim_expires_at": expires} if expires else {}
        soon, past = "2099-01-01T00:00:00Z", "2020-01-01T00:00:00Z"
        for items, expected in (([soon] * 4, 0), ([soon] * 4 + [None] * 3, 3), ([past, None], 2)):
            hive = self.hive(reviewer=(4, 4), reviewer_lane=len(items))
            hive.lanes["reviewer"]["items"] = [item(e) for e in items]
            sig, _ = self.sense(hive)
            self.assertEqual(sig["offerable"]["reviewer"], expected)
            self.assertEqual(self.mod.want_for("reviewer", sig)[0], 4 + expected, "busy plus the unclaimed offers")

    def test_claims_are_read_from_the_largest_page(self):
        asked = []
        hive = self.hive()

        def record(path):
            asked.append(path)
            return hive(path)

        self.sense(record)
        lanes = [p for p in asked if "role-work" in p]
        self.assertTrue(lanes)
        for path in lanes:
            self.assertTrue(path.endswith("&limit=200"), path)

    def test_reviewer_line_names_why_the_lane_withholds(self):
        hive = self.hive(reviewer=(0, 1), reviewer_lane=0)
        hive.lanes["reviewer"]["withheld"] = [
            {"reason": "review_settled"}, {"reason": "review_checks_running"}, {"reason": "review_checks_running"}]
        kube = FakeKube({"clanker-scanner": 35, "clanker-reviewer": 1})
        line = self.role_line(self.round(kube, hive), "reviewer")
        self.assertIn("lane withholds review_checks_running=2, review_settled=1", line)

    def test_idle_capacity_is_scaled_down_only_after_the_down_streak(self):
        kube = FakeKube({"clanker-scanner": 35, "clanker-reviewer": 20})
        state = self.mod.new_state()
        first = self.round(kube, self.hive(), state, NOW)
        line = self.role_line(first, "scanner")
        self.assertIn("35 -> 23 HELD by down-streak (1/2 rounds", line)
        self.assertIn("idle capacity: 17 of 35 scanner workers busy", line)
        self.assertIn("49% < 50%, sized for 75% busy -> 23", line)
        self.assertEqual(kube.patched, [])
        second = self.round(kube, self.hive(), state, NOW + 90)
        self.assertIn("DECISION scanner: scale DOWN 35 -> 23", self.role_line(second, "scanner"))
        self.assertEqual(kube.patched, [("clanker-scanner", 23)])
        self.assertEqual(kube.replicas["clanker-reviewer"], 20, "80% busy is not idle capacity")

    def test_down_cooldown_still_applies_to_idle_capacity(self):
        kube = FakeKube({"clanker-scanner": 35, "clanker-reviewer": 20})
        state = self.mod.new_state()
        state["last_change"]["scanner"] = NOW - 60
        for step in range(3):
            log = self.round(kube, self.hive(), state, NOW + step * 90)
        self.assertEqual(kube.patched, [])
        self.assertIn("HELD by down-cooldown", self.role_line(log, "scanner"))

    def test_busy_workers_are_never_scaled_away(self):
        # 20 busy scanners with nothing on offer keep all 20; 18 busy
        # reviewers of 20 lose only the 2 idle ones. The lane alone would
        # want 0 here (#26731) and shrink both pools under their in-flight
        # work.
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20})
        state = self.mod.new_state()
        hive = self.hive(scanner=(20, 20), reviewer=(18, 20), scanner_lane=0, reviewer_lane=0)
        first = self.round(kube, hive, state, NOW)
        self.assertIn("20 -> 20 (no change", self.role_line(first, "scanner"))
        self.assertIn("busy=20; want=20", self.role_line(first, "scanner"))
        self.assertIn("20 -> 18 HELD by down-streak (1/2 rounds", self.role_line(first, "reviewer"))
        log = self.round(kube, hive, state, NOW + 90)
        self.assertEqual(kube.patched, [("clanker-reviewer", 18)])
        reviewer = self.role_line(log, "reviewer")
        self.assertIn("DECISION reviewer: scale DOWN 20 -> 18", reviewer)
        self.assertIn("busy=18; want=18", reviewer)
        self.assertEqual(kube.replicas["clanker-scanner"], 20)

    def test_idle_relays_cannot_scale_below_busy_scanners(self):
        # Four of five pods hold work. Six idle relays bring the role-wide
        # fraction to 4/11, which would size five pods down to three.
        rows = roster(scanner=(4, 5))
        for row in rows:
            row["transport"] = "external"
        rows.extend({"role": "scanner", "transport": "relay"} for _ in range(6))
        hive = FakeHive(status={"timestamp": FRESH, "clankerAgents": rows})
        kube = FakeKube({"clanker-scanner": 5})
        state = self.mod.new_state()
        self.round(kube, hive, state, NOW)
        log = self.round(kube, hive, state, NOW + 90)
        self.assertEqual(kube.patched, [("clanker-scanner", 4)])
        self.assertIn("scale-down to 3 limited to 4", self.role_line(log, "scanner"))

    def test_busy_floor_cannot_force_growth_from_a_wider_roster(self):
        # Five busy workers across the hive, but only three pods here.
        # The floor can prevent a scale-down without overriding the up gate.
        hive = self.hive(scanner=(5, 12), scanner_lane=0)
        kube = FakeKube({"clanker-scanner": 3})
        state = self.mod.new_state()
        self.round(kube, hive, state, NOW)
        self.round(kube, hive, state, NOW + 90)
        self.assertEqual(kube.patched, [])

    def test_finished_reviews_do_not_trigger_scale_up(self):
        # The roster keeps a completed item for display on an idle row.
        # Only one of three reviewers is busy, below the scale-up threshold
        # and with more idle workers than UTIL_SCALE_UP_IDLE_SLACK lets pass.
        rows = [
            {"role": "reviewer", "transport": "external", "state": "idle",
             "items": [{"kind": "review", "state": "completed"}]},
            {"role": "reviewer", "transport": "external", "state": "idle",
             "items": [{"kind": "review", "state": "completed"}]},
            {"role": "reviewer", "transport": "external", "state": "reviewing",
             "items": [{"kind": "review", "claimState": "live", "state": "working"}]},
        ]
        hive = FakeHive(status={"timestamp": FRESH, "clankerAgents": rows},
                        lanes={"reviewer": {"offerable_total": 4, "generated_at": FRESH}})
        kube = FakeKube({"clanker-reviewer": 3})
        log = self.round(kube, hive)
        self.assertEqual(kube.patched, [])
        self.assertIn("BLOCKED by utilisation: 1 of 3 reviewer workers busy", self.role_line(log, "reviewer"))

    def test_scanner_rework_and_review_count_in_separate_pools(self):
        # A scanner working on a PR and a reviewer working on a PR belong
        # to different pools, even for the same contributor.
        rows = [
            {"login": "alice", "role": "scanner", "transport": "relay", "state": "remediating",
             "items": [{"kind": "fix-pr", "number": 41}]},
            {"login": "alice", "role": "reviewer", "transport": "external", "state": "reviewing",
             "items": [{"kind": "review", "number": 42}]},
        ]
        hive = FakeHive(status={"timestamp": FRESH, "clankerAgents": rows},
                        lanes={"reviewer": {"offerable_total": 1, "generated_at": FRESH}})
        kube = FakeKube({"clanker-scanner": 1, "clanker-reviewer": 1})
        log = self.round(kube, hive)
        self.assertEqual(kube.patched, [("clanker-reviewer", 2)])
        self.assertIn("busy=1; want=1", self.role_line(log, "scanner"))
        self.assertIn("busy=1; want=2", self.role_line(log, "reviewer"))

    def test_unknown_utilisation_is_said_and_not_gated(self):
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20})
        hive = self.hive()
        hive.status = {"timestamp": FRESH}
        log = self.round(kube, hive)
        self.assertEqual(kube.patched, [("clanker-scanner", 25), ("clanker-reviewer", 25)])
        self.assertIn("utilisation unknown (no scanner workers on the /api/status roster), not gated",
                      self.role_line(log, "scanner"))

    def test_gate_never_keeps_a_role_below_its_floor(self):
        kube = FakeKube({"clanker-scanner": 0, "clanker-reviewer": 20})
        self.round(kube, self.hive(scanner=(0, 12)))
        self.assertEqual(kube.patched, [("clanker-scanner", 1)], "MIN_REPLICAS is a hard floor")

    def test_refused_rows_are_not_capacity_and_transports_are_counted(self):
        rows = roster(scanner=(2, 4))
        rows.append({"role": "scanner", "transport": "relay", "notAuthorized": True})
        rows.append({"role": "", "transport": "relay"})
        got = self.mod.roster_from_status({"clankerAgents": rows})
        self.assertEqual((got["scanner"]["busy"], got["scanner"]["total"]), (2, 4))
        self.assertEqual(got["scanner"]["by_transport"],
                         {"relay": {"total": 2, "busy": 1}, "external": {"total": 2, "busy": 1}})
        self.assertEqual(self.mod.describe_utilisation("scanner", got["scanner"]),
                         "2 of 4 scanner workers busy (external 1/2, relay 1/2)")

    def test_roles_outside_the_list_are_not_gated(self):
        mod = load({"ROLES": "architect"})
        self.assertEqual(mod.apply_utilisation("architect", 2, 9, mod.role_cfg("architect"),
                                               {"architect": {"total": 2, "busy": 0, "by_transport": {}}}),
                         (9, None))

    def test_thresholds_are_configurable(self):
        mod = load({"ROLES": "reviewer", "UTIL_SCALE_UP_MIN_BUSY_FRACTION": "0.75"})
        want, note = mod.apply_utilisation(
            "reviewer", 20, 41, mod.role_cfg("reviewer"),
            {"reviewer": {"total": 20, "busy": 16, "by_transport": {"external": {"total": 20, "busy": 16}}}})
        self.assertEqual(want, 41)
        self.assertEqual(note, "utilisation: 16 of 20 reviewer workers busy (external 16/20)")


class BusyWorkersAreDemand(Harness):
    """#26731: the scanner lane held 28 items of which 3 were on offer, the
    rest in flight with 20+ workers holding claims; the autoscaler wanted 1
    to 3 scanners and the pool shrank under the work it was doing, holding
    size only after a minimum of 26 was set by hand. Busy workers are demand
    now: want = busy + the share of the items on offer, and a hand-set
    minimum is no longer needed."""

    roles = "scanner"

    def hive(self, busy, total, offerable):
        return FakeHive(
            status={"timestamp": FRESH, "clankerAgents": roster(scanner=(busy, total))},
            lanes={"scanner": {"offerable_total": offerable, "generated_at": FRESH}})

    def test_twenty_busy_and_none_on_offer_want_twenty_not_zero(self):
        sig, _ = self.sense(self.hive(20, 20, 0))
        want, reason, mode = self.mod.want_for("scanner", sig)
        self.assertEqual((want, mode), (20, self.mod.MODE_LANE))
        self.assertIn("busy=20; want=20; min=1; max=100", reason)

    def test_busy_plus_the_share_of_the_items_on_offer(self):
        # 5 busy and 12 on offer, one item per replica: 5 + 12 = 17.
        sig, _ = self.sense(self.hive(5, 7, 12))
        want, reason, _ = self.mod.want_for("scanner", sig)
        self.assertEqual(want, 17)
        self.assertIn("busy=5; want=17", reason)

    def test_the_pool_does_not_shrink_under_in_flight_work(self):
        # The evidence round: 20 busy, 3 on offer, pool of 26. The lane alone
        # wanted 3; busy + offerable wants 23, so only the idle share is a
        # scale-down - after the streak, never below the busy workers.
        kube = FakeKube({"clanker-scanner": 26})
        state = self.mod.new_state()
        hive = self.hive(20, 26, 3)
        first = self.round(kube, hive, state, NOW)
        scanner = self.role_line(first, "scanner")
        self.assertIn("26 -> 23 HELD by down-streak (1/2 rounds", scanner)
        self.assertIn("busy=20; want=23", scanner)
        second = self.round(kube, hive, state, NOW + 90)
        self.assertIn("DECISION scanner: scale DOWN 26 -> 23", self.role_line(second, "scanner"))
        self.assertEqual(kube.replicas["clanker-scanner"], 23)

    def test_the_ceiling_still_bounds_the_busy_term(self):
        sig, _ = self.sense(self.hive(150, 150, 0))
        want, reason, _ = self.mod.want_for("scanner", sig)
        self.assertEqual(want, 100, "clamped to SCANNER_MAX")
        self.assertIn("busy=150; want=100; min=1; max=100", reason)
        mod = load({"ROLES": "scanner", "SCANNER_MAX": "24"})
        mod.hive_get = self.hive(30, 30, 0)
        self.assertEqual(mod.want_for("scanner", mod.sense(now=NOW))[0], 24,
                         "a configured ceiling still bounds the pool")

    def test_no_busy_and_nothing_on_offer_leaves_the_floor(self):
        sig, _ = self.sense(self.hive(0, 5, 0))
        want, reason, _ = self.mod.want_for("scanner", sig)
        self.assertEqual(want, 1, "MIN_REPLICAS is a hard floor")
        self.assertIn("busy=0; want=1", reason)

    def test_a_refused_lane_keeps_the_busy_workers(self):
        # No NEW work is measurable on a refused lane, but the workers
        # holding live claims are not removed mid-item.
        hive = FakeHive(status={"timestamp": FRESH, "clankerAgents": roster(scanner=(20, 20))},
                        lanes={"scanner": http_error(409)})
        sig, _ = self.sense(hive)
        want, reason, mode = self.mod.want_for("scanner", sig)
        self.assertEqual((want, mode), (20, self.mod.MODE_LANE))
        self.assertIn("lane refused: no measurable demand; busy=20", reason)

    def test_a_role_with_no_roster_rows_counts_no_busy_workers(self):
        # Unknown utilisation is not unknown demand: with no roster rows the
        # busy term is 0 and the lane alone sizes the pool, as before.
        hive = FakeHive(lanes={"scanner": {"offerable_total": 9, "generated_at": FRESH}})
        sig, _ = self.sense(hive)
        want, reason, _ = self.mod.want_for("scanner", sig)
        self.assertEqual(want, 9)
        self.assertIn("busy=0; want=9", reason)


class FreshServiceAccountToken(unittest.TestCase):
    """Projected service-account tokens are time-bound (about an hour); the
    kubelet refreshes the mounted file. A token read once at start would send
    an expired credential and the API server would answer 401 to every call
    after it - the autoscaler would loop, changing nothing, until the pod
    restarted."""

    def test_the_token_file_is_reread_per_request(self):
        mod = load()
        kube = object.__new__(mod.Kube)
        kube.namespace = "hive-clankers"
        kube.ctx = None
        seen = []

        def urlopen(req, timeout=None, context=None):
            seen.append(req.get_header("Authorization"))
            return io.BytesIO(b"{}")

        original = urllib.request.urlopen
        urllib.request.urlopen = urlopen
        try:
            with tempfile.TemporaryDirectory() as sa:
                mod.SA_DIR = sa
                Path(sa, "token").write_text("first\n")
                kube.deployment("clanker-scanner")
                # The kubelet rotates the mounted token between requests.
                Path(sa, "token").write_text("second\n")
                kube.set_replicas("clanker-scanner", 2)
        finally:
            urllib.request.urlopen = original
        self.assertEqual(seen, ["Bearer first", "Bearer second"],
                         "each request must carry the token as currently mounted")


class AdjudicatorLane(Harness):
    """Fixture: the adjudicator pool was sized on a substring match over board
    text (needs_adjudication), which also matches pull requests already handed
    to a person, and its pods were created with the reviewer role, so nothing
    adjudicated (#26216). The pool is sized on its own lane instead."""

    roles = "adjudicator"
    env = {"ADJUDICATOR_MIN": "1", "ADJUDICATOR_MAX": "6", "ADJUDICATOR_ITEMS_PER_REPLICA": "1"}

    def adjudicating_board(self, rows=3):
        stages = board()
        stages["items"] += [{"stage_label": "stage/050-review-pending",
                             "review_activity": {"state": "adjudicating"}} for _ in range(rows)]
        return stages

    def lane(self, depth, **extra):
        answer = {"lane": "adjudication_queue", "offerable_total": depth, "generated_at": FRESH}
        answer.update(extra)
        return {"adjudicator": answer}

    def test_lane_depth_sizes_the_pool(self):
        hive = FakeHive(stages=self.adjudicating_board(), lanes=self.lane(3))
        sig, _ = self.sense(hive)
        want, reason, mode = self.mod.want_for("adjudicator", sig)
        self.assertEqual((want, mode), (3, self.mod.MODE_LANE))
        self.assertEqual(
            reason,
            "lane offerable_total=3 /1 per replica; stage-tracker needs_adjudication=3 seen but not used; "
            "busy=0; want=3; min=1; max=6")
        kube = FakeKube({"clanker-adjudicator": 1})
        line = self.role_line(self.round(kube, hive), "adjudicator")
        self.assertIn("DECISION adjudicator: scale UP 1 -> 3", line)
        self.assertEqual(kube.replicas["clanker-adjudicator"], 3)

    def test_review_queue_depth_never_sizes_the_pool(self):
        # A hive without the adjudication lane answers the adjudicator's
        # role-work with the review queue. Forty reviews are the reviewer
        # pool's work: the adjudicator pool stays at its floor.
        for kind in ("review_queue", None):
            answer = {"offerable_total": 40, "generated_at": FRESH}
            if kind:
                answer["lane"] = kind
            hive = FakeHive(stages=self.adjudicating_board(), lanes={"adjudicator": answer})
            sig, _ = self.sense(hive)
            want, reason, mode = self.mod.want_for("adjudicator", sig)
            self.assertEqual((want, mode), (1, self.mod.MODE_LANE), "lane kind %r" % kind)
            self.assertIn("lane refused: no measurable demand", reason)
            kube = FakeKube({"clanker-adjudicator": 1})
            self.round(kube, hive)
            self.assertEqual(kube.replicas["clanker-adjudicator"], 1)

    def test_items_per_replica_divides_the_lane(self):
        mod = load({"ROLES": "adjudicator", "ADJUDICATOR_ITEMS_PER_REPLICA": "3", "ADJUDICATOR_MAX": "6"})
        mod.hive_get = FakeHive(lanes=self.lane(7))
        want, reason, _ = mod.want_for("adjudicator", mod.sense(now=NOW))
        self.assertEqual(want, 3)
        self.assertIn("lane offerable_total=7 /3 per replica", reason)

    def test_board_count_alone_never_scales_up(self):
        # Three rows read "adjudicating" on the board, the lane offers none
        # (ruled on, handed to a person, or with the in-pod adjudicator).
        for take_max in ("0", "1"):
            mod = load({"ROLES": "adjudicator", "LANE_STAGE_TAKE_MAX": take_max, **self.env})
            mod.hive_get = FakeHive(stages=self.adjudicating_board(), lanes=self.lane(0))
            sig = mod.sense(now=NOW)
            self.assertEqual(sig["needs_adjudication"], 3)
            want, reason, mode = mod.want_for("adjudicator", sig)
            self.assertEqual((want, mode), (1, mod.MODE_LANE), "LANE_STAGE_TAKE_MAX=%s" % take_max)
            self.assertIn("lane offerable_total=0", reason)
            self.assertIn("stage-tracker needs_adjudication=3 seen but not used", reason)

    def test_lane_timeout_or_5xx_holds_in_both_directions(self):
        for failure in (TimeoutError("timed out"), http_error(500), http_error(503)):
            for current in (1, 5):
                hive = FakeHive(stages=self.adjudicating_board(), lanes={"adjudicator": failure})
                kube = FakeKube({"clanker-adjudicator": current})
                line = self.role_line(self.round(kube, hive), "adjudicator")
                self.assertIn("HELD: no scale-up and no scale-down", line)
                self.assertIn("lane adjudicator unavailable", line)
                self.assertIn("stage-tracker needs_adjudication=3 seen but not used", line)
                self.assertEqual(kube.patched, [])

    def test_stale_or_implausible_lane_holds(self):
        for lane in (self.lane(2, generated_at=STALE), self.lane(50000)):
            sig, _ = self.sense(FakeHive(lanes=lane))
            self.assertIn("adjudicator", sig["hold"])
            self.assertEqual(self.mod.want_for("adjudicator", sig)[2], self.mod.MODE_HOLD)

    def test_refused_lane_goes_to_the_floor(self):
        # The role is not permitted for ClankeRs yet, or the hive has no lane
        # for it: no measurable demand, never a hold, never the board count.
        for code in (400, 403, 404, 409):
            hive = FakeHive(stages=self.adjudicating_board(), lanes={"adjudicator": http_error(code)})
            sig, log = self.sense(hive)
            self.assertNotIn("adjudicator", sig["hold"])
            self.assertIn("lane adjudicator refused (HTTP %d)" % code, log)
            want, reason, mode = self.mod.want_for("adjudicator", sig)
            self.assertEqual((want, mode), (1, self.mod.MODE_LANE))
            self.assertEqual(
                reason,
                "lane refused: no measurable demand; busy=0; "
                "stage-tracker needs_adjudication=3 seen but not used")
        kube = FakeKube({"clanker-adjudicator": 4})
        state = self.mod.new_state()
        self.round(kube, hive, state, NOW)
        self.round(kube, hive, state, NOW + 90)
        self.assertEqual(kube.replicas["clanker-adjudicator"], 1)

    def test_dormant_lane_is_zero_demand_and_its_reason_is_repeated(self):
        said = "the adjudication lane is dormant: this hive runs at ACMM level 3 and the lane requires level 5 or above"
        sig, _ = self.sense(FakeHive(lanes=self.lane(0, reason=said)))
        want, reason, mode = self.mod.want_for("adjudicator", sig)
        self.assertEqual((want, mode), (1, self.mod.MODE_LANE))
        self.assertTrue(reason.endswith("; hive says: " + said), reason)

    def test_min_and_max_are_settings(self):
        sig, _ = self.sense(FakeHive(lanes=self.lane(40)))
        self.assertEqual(self.mod.want_for("adjudicator", sig)[0], 6, "clamped to ADJUDICATOR_MAX")
        for env, depth, expect in (({"ADJUDICATOR_MAX": "9"}, 40, 9),
                                   ({"ADJUDICATOR_MIN": "2"}, 0, 2),
                                   ({"ADJUDICATOR_MIN": "0"}, 0, 1)):
            mod = load({"ROLES": "adjudicator", **self.env, **env})
            mod.hive_get = FakeHive(lanes=self.lane(depth))
            self.assertEqual(mod.want_for("adjudicator", mod.sense(now=NOW))[0], expect, env)

    def test_scale_up_is_step_limited_like_every_role(self):
        kube = FakeKube({"clanker-adjudicator": 1})
        self.round(kube, FakeHive(lanes=self.lane(40)))
        self.assertEqual(kube.replicas["clanker-adjudicator"], 5, "1 + SCALE_UP_MAX_STEP_REPLICAS, not 6")

    def test_created_deployment_runs_the_adjudicator_role(self):
        class TemplateKube(FakeKube):
            def deployment(self, name):
                assert name == "clanker-reviewer", name
                return {"spec": {"strategy": {"type": "RollingUpdate"}, "template": {
                    "metadata": {"labels": {"clanker-role": "reviewer", "clanker-assigned": "x"}},
                    "spec": {"containers": [{"name": "reviewer", "env": [
                        {"name": "HIVE_REVIEWER_FARM_ROLE", "value": "reviewer"},
                        {"name": "KEPT", "value": "1"}]}]}}}}

        kube = TemplateKube({})
        log = self.round(kube, FakeHive(lanes=self.lane(2)))
        self.assertIn("DECISION adjudicator: CREATED deployment with 2 replica(s)", log)
        self.assertEqual(len(kube.created), 1)
        manifest = kube.created[0]
        self.assertEqual(manifest["metadata"]["name"], "clanker-adjudicator")
        self.assertEqual(manifest["spec"]["replicas"], 2)
        pod = manifest["spec"]["template"]
        self.assertEqual(pod["metadata"]["labels"], {"app": "hive", "clanker-role": "adjudicator"})
        env = pod["spec"]["containers"][0]["env"]
        self.assertEqual([e["value"] for e in env if e["name"] == "HIVE_REVIEWER_FARM_ROLE"], ["adjudicator"])
        self.assertIn({"name": "KEPT", "value": "1"}, env)

    def test_shipped_config_runs_and_sizes_the_adjudicator_as_itself(self):
        for doc in yaml.safe_load_all((FLEET_DIR / "config.yaml").read_text()):
            if isinstance(doc, dict) and doc.get("kind") == "ConfigMap":
                data = doc["data"]
        self.assertEqual(data["ADJUDICATOR_FARM_ROLE"], "adjudicator")
        self.assertEqual(data["ADJUDICATOR_ITEMS_PER_REPLICA"], "1")
        self.assertEqual((data["ADJUDICATOR_MIN"], data["ADJUDICATOR_MAX"]), ("1", "6"))
        self.assertIn("adjudicator", data["ROLES"].split(","))
        mod = load({"ROLES": "adjudicator"})
        self.assertEqual(mod.ADJUDICATOR_FARM_ROLE, "adjudicator")
        mod.env_int = lambda name, default: default
        self.assertEqual(mod.role_cfg("adjudicator")["per"], int(data["ADJUDICATOR_ITEMS_PER_REPLICA"]))
        self.assertEqual(mod.role_cfg("architect")["per"], 3)


class AdjudicatorSignal(Harness):
    """#28822: the adjudicator pool follows the hive's own signal,
    GET /api/adjudicator/track-record - wanted workers from the items waiting
    and how long they have waited, not a fixed ceiling. A hive that predates
    the endpoint keeps its lane sizing; a signal that cannot be read holds
    the count where it is."""

    roles = "adjudicator"
    env = {"ADJUDICATOR_MIN": "1", "ADJUDICATOR_MAX": "6", "ADJUDICATOR_ITEMS_PER_REPLICA": "1"}

    def signal(self, waiting=0, oldest=0, target=300, turn_s=300, working=0, **extra):
        lane = {"waiting": waiting, "oldest_wait_s": oldest, "target_wait_s": target}
        if turn_s is not None:
            lane["turn_s"] = turn_s
        if working is not None:
            lane["working"] = working
        record = {"ok": True, "lane": lane}
        record.update(extra)
        return record

    def test_formula_sizes_the_pool_and_names_its_numbers(self):
        hive = FakeHive(track=self.signal(waiting=4, oldest=120))
        kube = FakeKube({"clanker-adjudicator": 3})
        line = self.role_line(self.round(kube, hive), "adjudicator")
        self.assertIn("DECISION adjudicator: scale UP 3 -> 4", line)
        self.assertIn("signal waiting=4 oldest_wait_s=120 turn_s=300(signal) target_wait_s=300(signal) "
                      "working=0(signal)", line)
        self.assertIn("want=ceil(4 x 300 / 300)=4 in band [1, 6]", line)
        self.assertEqual(kube.replicas["clanker-adjudicator"], 4)

    def test_oldest_over_target_wants_one_more_than_now(self):
        hive = FakeHive(track=self.signal(waiting=1, oldest=400))
        kube = FakeKube({"clanker-adjudicator": 3})
        line = self.role_line(self.round(kube, hive), "adjudicator")
        self.assertIn("DECISION adjudicator: scale UP 3 -> 4", line)
        self.assertIn("oldest_wait_s=400 > target_wait_s=300: at least one more than now", line)

    def test_up_at_most_doubles(self):
        hive = FakeHive(track=self.signal(waiting=9, oldest=100))
        kube = FakeKube({"clanker-adjudicator": 2})
        line = self.role_line(self.round(kube, hive), "adjudicator")
        self.assertIn("DECISION adjudicator: scale UP 2 -> 4", line)
        self.assertIn("step-limited: at most double per decision", line)
        self.assertEqual(kube.replicas["clanker-adjudicator"], 4)

    def test_up_once_every_two_minutes(self):
        hive = FakeHive(track=self.signal(waiting=9, oldest=100))
        state = self.mod.new_state()
        kube = FakeKube({"clanker-adjudicator": 1})
        self.round(kube, hive, state, NOW)
        self.assertEqual(kube.replicas["clanker-adjudicator"], 2)
        # One minute later: held by the up-cooldown.
        kube2 = FakeKube({"clanker-adjudicator": 2})
        line = self.role_line(self.round(kube2, hive, state, NOW + 60), "adjudicator")
        self.assertIn("2 -> 4 HELD by up-cooldown (60s left", line)
        self.assertEqual(kube2.replicas["clanker-adjudicator"], 2)
        # Past the two minutes: the up happens.
        kube3 = FakeKube({"clanker-adjudicator": 2})
        line = self.role_line(self.round(kube3, hive, state, NOW + 121), "adjudicator")
        self.assertIn("DECISION adjudicator: scale UP 2 -> 4", line)
        self.assertEqual(kube3.replicas["clanker-adjudicator"], 4)

    def test_no_down_while_items_wait(self):
        # The formula wants fewer workers than now (turns got faster), but
        # items still wait: the count does not shrink under waiting work.
        hive = FakeHive(track=self.signal(waiting=1, oldest=60))
        kube = FakeKube({"clanker-adjudicator": 5})
        line = self.role_line(self.round(kube, hive), "adjudicator")
        self.assertIn("5 -> 1 HELD: 1 item(s) still waiting", line)
        self.assertEqual(kube.patched, [])

    def test_down_one_at_a_time_after_ten_idle_minutes(self):
        hive = FakeHive(track=self.signal(waiting=0))
        state = self.mod.new_state()
        kube = FakeKube({"clanker-adjudicator": 5})
        # First idle round: the idle stretch starts, nothing is removed.
        line = self.role_line(self.round(kube, hive, state, NOW), "adjudicator")
        self.assertIn("5 -> 1 HELD by idle window (0s of 600s with nothing waiting", line)
        # Ten minutes later: one replica, not four.
        line = self.role_line(self.round(kube, hive, state, NOW + 601), "adjudicator")
        self.assertIn("DECISION adjudicator: scale DOWN 5 -> 4", line)
        self.assertEqual(kube.replicas["clanker-adjudicator"], 4)
        # The next round is held by the down-cooldown: one per ten minutes.
        line = self.role_line(self.round(kube, hive, state, NOW + 601), "adjudicator")
        self.assertIn("4 -> 3 HELD by down-cooldown", line)
        self.assertEqual(kube.replicas["clanker-adjudicator"], 4)

    def test_down_never_removes_a_running_turn(self):
        hive = FakeHive(track=self.signal(waiting=0, working=4))
        state = self.mod.new_state()
        kube = FakeKube({"clanker-adjudicator": 6})
        self.round(kube, hive, state, NOW)
        # Ten idle minutes: 6 -> 5, one replica at a time.
        line = self.role_line(self.round(kube, hive, state, NOW + 601), "adjudicator")
        self.assertIn("DECISION adjudicator: scale DOWN 6 -> 5", line)
        # Ten more: 5 -> 4, still above the four turns running.
        line = self.role_line(self.round(kube, hive, state, NOW + 1202), "adjudicator")
        self.assertIn("DECISION adjudicator: scale DOWN 5 -> 4", line)
        # Four turns running on four workers: the pool stops there.  The
        # timeline has run half an hour from FRESH, past STATUS_STALE_SECONDS
        # (1800s); the hive keeps publishing, so its snapshot is re-stamped
        # rather than holding the round as an unhealthy hive.
        hive.status["timestamp"] = stamp(NOW + 1803 - 30)
        line = self.role_line(self.round(kube, hive, state, NOW + 1803), "adjudicator")
        self.assertIn("4 -> 4 (no change;", line)
        self.assertEqual(kube.replicas["clanker-adjudicator"], 4)

    def test_unreadable_signal_holds_the_count(self):
        for track in (TimeoutError("timed out"), http_error(500), http_error(503),
                      {"ok": True}, {"ok": True, "lane": {}}, "not an object"):
            for current in (1, 5):
                hive = FakeHive(track=track)
                kube = FakeKube({"clanker-adjudicator": current})
                line = self.role_line(self.round(kube, hive), "adjudicator")
                self.assertIn("HELD: no scale-up and no scale-down", line, "track %r" % (track,))
                self.assertIn("track-record", line)
                self.assertEqual(kube.patched, [], "track %r" % (track,))

    def test_absent_endpoint_keeps_the_lane_sizing(self):
        # HTTP 404 is a hive that predates the signal, not a bad read: the
        # pool keeps the lane sizing it had, and the round says so.
        hive = FakeHive(lanes={"adjudicator": {"lane": "adjudication_queue",
                                               "offerable_total": 3, "generated_at": FRESH}})
        sig, log = self.sense(hive)
        self.assertIn("this hive predates the adjudicator signal", log)
        want, reason, mode = self.mod.want_for("adjudicator", sig)
        self.assertEqual((want, mode), (3, self.mod.MODE_LANE))
        self.assertIn("lane offerable_total=3", reason)

    def test_frozen_switch_holds_the_count(self):
        # The switch rides the answer's tuning object, the way the endpoint
        # has served it since #28821 (tuning.mode), never as a top-level
        # self_tuning key.
        hive = FakeHive(track=self.signal(waiting=5, oldest=900,
                                          tuning={"mode": "off"}))
        for current in (1, 5):
            kube = FakeKube({"clanker-adjudicator": current})
            line = self.role_line(self.round(kube, hive), "adjudicator")
            self.assertIn("HELD: no scale-up and no scale-down", line)
            self.assertIn("self-tuning frozen by the switch (#28821)", line)
            self.assertEqual(kube.patched, [])
        # Fail open, not shut: a tuning object without a mode, or a mode that
        # is not off (observe, on), lets the count move.
        for track in (self.signal(waiting=5, oldest=900, tuning={}),
                      self.signal(waiting=5, oldest=900, tuning={"mode": "observe"}),
                      self.signal(waiting=5, oldest=900, tuning={"mode": "on"})):
            kube = FakeKube({"clanker-adjudicator": 1})
            line = self.role_line(self.round(kube, FakeHive(track=track)), "adjudicator")
            self.assertNotIn("self-tuning frozen by the switch", line, "track %r" % (track,))
            self.assertIn("DECISION adjudicator: scale UP 1 -> 2", line)

    def test_lane_listing_is_not_read_when_the_signal_is_served(self):
        # The signal is the one input: a lane that would fail is not even
        # fetched, so it cannot hold a round the signal answered.
        hive = FakeHive(track=self.signal(waiting=2),
                        lanes={"adjudicator": http_error(500)})
        sig, log = self.sense(hive)
        self.assertIn("its lane listing is not read", log)
        self.assertNotIn("adjudicator", sig["hold"])
        want, reason, mode = self.mod.want_for("adjudicator", sig)
        self.assertEqual((want, mode), (2, self.mod.MODE_SIGNAL))

    def test_missing_turn_s_and_working_fall_back(self):
        # A signal that predates the two fields: the configured turn length
        # and the roster's busy count stand in for them, and the line says so.
        hive = FakeHive(
            track=self.signal(waiting=4, turn_s=None, working=None),
            status={"timestamp": FRESH, "clankerAgents": roster(adjudicator=(2, 3))})
        sig, _ = self.sense(hive)
        want, reason, mode = self.mod.want_for("adjudicator", sig)
        self.assertEqual((want, mode), (4, self.mod.MODE_SIGNAL))
        self.assertIn("turn_s=300(default)", reason)
        self.assertIn("working=2(roster busy)", reason)

    def test_unhealthy_hive_holds_the_signal_path(self):
        hive = FakeHive(track=self.signal(waiting=9, oldest=900),
                        status={"timestamp": STALE, "clankerAgents": []})
        kube = FakeKube({"clanker-adjudicator": 1})
        line = self.role_line(self.round(kube, hive), "adjudicator")
        self.assertIn("HELD: no scale-up and no scale-down", line)
        self.assertIn("hive unhealthy", line)
        self.assertEqual(kube.patched, [])

    def test_absent_deployment_is_created_at_the_signal_want(self):
        class TemplateKube(FakeKube):
            def deployment(self, name):
                assert name == "clanker-reviewer", name
                return {"spec": {"template": {
                    "metadata": {"labels": {"clanker-role": "reviewer"}},
                    "spec": {"containers": [{"name": "reviewer", "env": []}]}}}}

        hive = FakeHive(track=self.signal(waiting=4))
        kube = TemplateKube({})
        log = self.round(kube, hive)
        self.assertIn("DECISION adjudicator: CREATED deployment with 4 replica(s)", log)
        self.assertEqual(len(kube.created), 1)
        self.assertEqual(kube.created[0]["spec"]["replicas"], 4)
        self.assertEqual(kube.created[0]["metadata"]["name"], "clanker-adjudicator")


class ShippedDefaults(unittest.TestCase):
    """SCANNER_MAX and REVIEWER_MAX were 100; the most the hive was ever seen
    serving was 17 busy scanners and 17 busy reviewers."""

    MEASURED_PEAK_BUSY = 17
    OLD_MAX = 100

    def config(self):
        for doc in yaml.safe_load_all((FLEET_DIR / "config.yaml").read_text()):
            if isinstance(doc, dict) and doc.get("kind") == "ConfigMap":
                return doc["data"]
        self.fail("config.yaml carries no ConfigMap")

    def test_shipped_ceilings_are_in_line_with_measured_work(self):
        data = self.config()
        for key in ("SCANNER_MAX", "REVIEWER_MAX"):
            value = int(data[key])
            self.assertGreater(value, self.MEASURED_PEAK_BUSY, key)
            self.assertLessEqual(value, 2 * self.MEASURED_PEAK_BUSY, key)
            self.assertLess(value, self.OLD_MAX, key)

    def test_script_defaults_match_the_shipped_config_and_stay_configurable(self):
        data = self.config()
        mod = load({"ROLES": "scanner,reviewer"})
        mod.env_int = lambda name, default: default
        self.assertEqual(mod.role_cfg("scanner")["max"], int(data["SCANNER_MAX"]))
        self.assertEqual(mod.role_cfg("reviewer")["max"], int(data["REVIEWER_MAX"]))
        mod.env_int = lambda name, default: 7 if name.endswith("_MAX") else default
        self.assertEqual(mod.role_cfg("scanner")["max"], 7)
        self.assertEqual(mod.role_cfg("reviewer")["max"], 7)

    def test_every_value_is_a_string_and_every_knob_is_documented(self):
        data = self.config()
        doc = DOC.read_text()
        source = SCRIPT.read_text()
        for key, value in data.items():
            self.assertIsInstance(value, str, "%s must be quoted: ConfigMap data is string-only" % key)
            self.assertIn("`%s`" % key, doc, "%s is shipped but not documented in %s" % (key, DOC.name))
        read = set(re.findall(r'(?:os\.environ\.get|env_int|env_float)\(\s*"([A-Z_]+)"', source))
        read.discard("HIVE_REVIEWER_TOKEN")
        self.assertGreater(len(read), 20)
        for key in sorted(read):
            self.assertIn("`%s`" % key, doc, "%s is read by the script but not documented" % key)


class Deadman(unittest.TestCase):
    """#28189: a hung loop leaves the process Running; only a stale heartbeat
    tells the livenessProbe to restart it."""

    def autoscaler(self, **env):
        mod = load(env)
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        mod.HEARTBEAT_FILE = os.path.join(tmp.name, "heartbeat")
        return mod

    def alive_at_age(self, mod, age):
        mod.beat()
        with redirect_stdout(io.StringIO()):
            return mod.alive(now=os.path.getmtime(mod.HEARTBEAT_FILE) + age)

    def test_the_probe_fails_without_a_recent_heartbeat(self):
        mod = self.autoscaler()
        with redirect_stdout(io.StringIO()):
            self.assertFalse(mod.alive(), "no heartbeat yet")
        self.assertTrue(self.alive_at_age(mod, 269))
        self.assertFalse(self.alive_at_age(mod, 271))

    def test_the_limit_follows_a_long_poll_and_has_a_floor_on_a_short_one(self):
        self.assertTrue(self.alive_at_age(self.autoscaler(POLL_INTERVAL_SECONDS="200"), 599))
        self.assertTrue(self.alive_at_age(self.autoscaler(POLL_INTERVAL_SECONDS="10"), 269))

    def test_a_request_that_ends_in_an_error_still_beats(self):
        mod = self.autoscaler()
        kube = mod.Kube.__new__(mod.Kube)
        kube.ctx = None
        kube._token = lambda: "t"

        def refuse(*args, **kwargs):
            raise urllib.error.URLError("timed out")

        real = urllib.request.urlopen
        urllib.request.urlopen = refuse
        self.addCleanup(setattr, urllib.request, "urlopen", real)
        for request in (lambda: mod.http_json("http://hive.invalid/api/status"),
                        lambda: kube._request("GET", "/api")):
            if os.path.exists(mod.HEARTBEAT_FILE):
                os.remove(mod.HEARTBEAT_FILE)
            self.assertRaises(urllib.error.URLError, request)
            self.assertTrue(os.path.exists(mod.HEARTBEAT_FILE))


class LeastPrivilege(unittest.TestCase):
    """Follow-up to the security review of #26129 (#26220): the Role grants
    only the verbs autoscaler.py calls, and the pod runs as a non-root user."""

    def manifests(self):
        for path in sorted(FLEET_DIR.glob("*.yaml")):
            for doc in yaml.safe_load_all(path.read_text()):
                if isinstance(doc, dict):
                    yield doc

    def rule(self, resource):
        for doc in self.manifests():
            if doc.get("kind") == "Role":
                for rule in doc["rules"]:
                    if resource in rule["resources"]:
                        return rule
        self.fail("the shipped Role grants nothing on %s" % resource)

    def test_deployments_rule_grants_only_the_verbs_the_script_calls(self):
        # Kube.deployment GETs by name, create_deployment POSTs and
        # set_replicas PATCHes: the collection is never listed and no
        # Deployment is ever replaced wholesale.
        self.assertEqual(sorted(self.rule("deployments")["verbs"]),
                         ["create", "get", "patch"])

    def test_configmaps_rule_grants_only_the_verbs_the_script_calls(self):
        rule = self.rule("configmaps")
        self.assertEqual(sorted(rule["verbs"]), ["get", "patch"])
        self.assertEqual(rule.get("resourceNames"), ["clanker-producer-config"])

    def test_the_autoscaler_pod_runs_as_a_non_root_user(self):
        for doc in self.manifests():
            if doc.get("kind") == "Deployment":
                ctx = doc["spec"]["template"]["spec"]["securityContext"]
                self.assertTrue(ctx["runAsNonRoot"])
                self.assertNotEqual(ctx["runAsUser"], 0)
                return
        self.fail("deployment.yaml carries no Deployment")


class FleetReport(Harness):
    """Every round reports the fleet's wanted and ready figures to the hive
    (hivecommons/hive#28746), display only: a refused or failed report never
    changes a scaling decision, and a persistent problem is said once, not
    once a round."""

    def capture(self):
        posted = []

        def hive_post(path, payload):
            posted.append((path, payload))
            return {"ok": True,
                    "stored_roles": [row["role"] for row in payload["roles"]]}

        return posted, hive_post

    def test_round_reports_wanted_and_ready_per_role(self):
        posted, hive_post = self.capture()
        self.mod.hive_post = hive_post
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 4},
                        ready={"clanker-scanner": 17, "clanker-reviewer": 4})
        log = self.round(kube, FakeHive(
            lanes={"scanner": {"offerable_total": 40, "generated_at": FRESH}}))
        self.assertEqual(len(posted), 1, "one report per round, got %d" % len(posted))
        path, payload = posted[0]
        self.assertEqual(path, "/api/contribute/worker-fleet-report")
        rows = {row["role"]: row for row in payload["roles"]}
        self.assertEqual(set(rows), {"scanner", "reviewer"})
        self.assertGreater(rows["scanner"]["wanted"], 0)
        self.assertEqual(rows["scanner"]["ready"], 17)
        self.assertEqual(rows["reviewer"]["ready"], 4)
        self.assertGreaterEqual(payload["ttl_s"], 600)
        self.assertNotIn("fleet report", log)

    def test_a_role_whose_deployment_was_not_read_is_not_reported(self):
        posted, hive_post = self.capture()
        self.mod.hive_post = hive_post
        kube = FakeKube({"clanker-reviewer": 2})
        self.round(kube, FakeHive())
        _path, payload = posted[0]
        self.assertEqual([row["role"] for row in payload["roles"]], ["reviewer"])

    def test_a_refused_report_is_logged_once_not_per_round(self):
        def refuse(path, payload):
            raise urllib.error.HTTPError(path, 403,
                                         "no reported role may be sent by this caller",
                                         None, None)
        self.mod.hive_post = refuse
        kube = FakeKube({"clanker-reviewer": 2})
        first = self.round(kube, FakeHive())
        self.assertEqual(first.count("fleet report not sent"), 1,
                         "the refusal should be logged once, log:\n%s" % first)
        second = self.round(kube, FakeHive())
        self.assertEqual(second.count("fleet report not sent"), 0,
                         "the same refusal should not repeat, log:\n%s" % second)
        # The round still scaled: the report never changes a decision.
        self.assertIn("reviewer:", second)

    def test_dropped_roles_are_named_once(self):
        def drops(path, payload):
            return {"ok": True, "dropped_roles": ["reviewer"]}
        self.mod.hive_post = drops
        kube = FakeKube({"clanker-reviewer": 2})
        first = self.round(kube, FakeHive())
        self.assertIn("the hive dropped reviewer", first)
        second = self.round(kube, FakeHive())
        self.assertNotIn("the hive dropped reviewer", second)


class EveryLineNamesItsInput(Harness):
    """Each role gets one line per round, and it says which input decided it."""

    roles = "scanner,reviewer,architect,adjudicator"

    def test_one_line_per_role_with_the_input(self):
        hive = FakeHive(
            status={"timestamp": FRESH, "clankerAgents": roster(scanner=(20, 20), reviewer=(20, 20))},
            lanes={"scanner": {"offerable_total": 256, "generated_at": FRESH},
                   "reviewer": {"offerable_total": 42, "generated_at": FRESH},
                   "architect": {"offerable_total": 35, "total": 120, "generated_at": FRESH}})
        kube = FakeKube({"clanker-scanner": 20, "clanker-reviewer": 20, "clanker-architect": 9,
                         "clanker-adjudicator": 1})
        log = self.round(kube, hive)
        self.assertIn(
            "lane offerable_total=256 /1 per replica; stage-tracker (actionable=247 + needs_remediation=43)=290; took 256",
            self.role_line(log, "scanner"))
        self.assertIn("utilisation: 20 of 20 scanner workers busy", self.role_line(log, "scanner"))
        self.assertIn("lane offerable_total=42 /1 per replica; stage-tracker needs_review=45; took 42; velocity=27.0/h",
                      self.role_line(log, "reviewer"))
        self.assertIn("busy=20; want=62; min=1; max=100", self.role_line(log, "reviewer"))
        # total=120 (withheld rows included) must not size the pool: the
        # offerable depth 35 does, ceil(35/4)=9.
        self.assertIn("9 -> 9 (no change; lane offerable_total=35 /4 per replica; busy=0; want=9; min=1; max=12)",
                      self.role_line(log, "architect"))
        self.assertIn(
            "1 -> 1 (no change; lane offerable_total=0 /1 per replica; stage-tracker needs_adjudication=0 seen but not used; "
            "busy=0; want=1; min=1; max=12)",
            self.role_line(log, "adjudicator"))
        summary = [line for line in log.splitlines() if "round 1 board:" in line]
        self.assertEqual(len(summary), 1)
        self.assertIn("roster={'reviewer': '20/20 busy', 'scanner': '20/20 busy'}", summary[0])


class PatchRecordingKube(FakeKube):
    """FakeKube that records ConfigMap patches, so a test can prove the
    autoscaler did NOT touch HIVE_PRODUCER_MAX_ISSUES."""

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self.cm_patches = []

    def patch_configmap_data(self, name, data):
        self.cm_patches.append((name, dict(data)))


class ProducerCapStandback(Harness):
    """hivecommons/hive#28748: while the hive states
    governor.producer_max_issues, the autoscaler leaves
    HIVE_PRODUCER_MAX_ISSUES alone — two controllers must not steer the same
    knob. The hive's number reaches it through /api/status, the snapshot every
    round already reads; a hive without the field (older than #28748) changes
    nothing. The board is the throttling one (bp high, velocity low) so the
    control round proves the standback is what stopped the patch."""

    roles = "scanner,reviewer"

    def hive(self, governor=None):
        stages = board()
        stages["merged"]["velocity_per_hour"] = 10.0
        status = {"timestamp": FRESH, "clankerAgents": [], "governor": governor or {}}
        return FakeHive(stages=stages, status=status)

    def test_a_hive_number_makes_the_autoscaler_stand_back(self):
        kube = PatchRecordingKube({"clanker-scanner": 5, "clanker-reviewer": 5})
        log = self.round(kube, self.hive({"producerMaxIssues": 3}))
        self.assertIn("the hive states producer_max_issues (all producers: 3)", log)
        self.assertIn("leaving HIVE_PRODUCER_MAX_ISSUES alone", log)
        self.assertEqual(kube.cm_patches, [])

    def test_a_per_role_number_stands_back_too(self):
        kube = PatchRecordingKube({"clanker-scanner": 5, "clanker-reviewer": 5})
        log = self.round(kube, self.hive({"producerMaxIssuesByRole": {"quality": 1}}))
        self.assertIn("the hive states producer_max_issues (all producers: unset; per role: quality=1)", log)
        self.assertEqual(kube.cm_patches, [])

    def test_without_a_hive_number_the_autoscaler_still_steers(self):
        kube = PatchRecordingKube({"clanker-scanner": 5, "clanker-reviewer": 5})
        log = self.round(kube, self.hive())
        self.assertIn("DECISION producer cap: HIVE_PRODUCER_MAX_ISSUES", log)
        self.assertEqual(
            kube.cm_patches, [("clanker-producer-config", {"HIVE_PRODUCER_MAX_ISSUES": "1"})])

    def test_sense_reads_the_cap_from_status(self):
        sig, _ = self.sense(self.hive({"producerMaxIssues": 3, "producerMaxIssuesByRole": {"quality": 1}}))
        self.assertEqual(sig["producer_max_hive"], 3)
        self.assertEqual(sig["producer_max_hive_roles"], {"quality": 1})
        # An older hive publishes no governor fields: no number stated.
        sig, _ = self.sense(self.hive())
        self.assertEqual(sig["producer_max_hive"], 0)
        self.assertEqual(sig["producer_max_hive_roles"], {})

    def test_an_unreadable_status_holds_the_cap(self):
        """The board is the throttling one and /api/status is unreadable, so
        sense() reads producer_max_hive as 0 — but the hive may state a number
        the autoscaler never saw. The producer cap must hold, not patch, on a
        bad read (the same discipline the roles get)."""
        stages = board()
        stages["merged"]["velocity_per_hour"] = 10.0
        kube = PatchRecordingKube({"clanker-scanner": 5, "clanker-reviewer": 5})
        log = self.round(kube, FakeHive(stages=stages, status=http_error(500)))
        self.assertIn("producer cap: /api/status unreadable; leaving HIVE_PRODUCER_MAX_ISSUES alone", log)
        self.assertEqual(kube.cm_patches, [])

    def test_sense_marks_an_unreadable_status_unknown(self):
        sig, _ = self.sense(FakeHive(stages=board(), status=http_error(500)))
        self.assertFalse(sig["producer_max_hive_known"])
        self.assertEqual(sig["producer_max_hive"], 0)
        # A read status, even one without governor fields, is known.
        sig, _ = self.sense(self.hive())
        self.assertTrue(sig["producer_max_hive_known"])


class WeighedRepositories(Harness):
    """hivecommons/hive#28991. Fixture: 30 Dec 2026, 106 open issues in one
    repository, 18 of them workable, cut the cap for all sixteen, and it could
    not come back because merges stayed under the target."""

    def cap(self, bp, velocity, weights=None):
        self.mod.hive_get = FakeHive(weights=weights)
        return self.mod.producer_cap_for({
            "bp_issues": bp, "velocity": velocity,
            "producer_backlog": self.mod.producer_backlog()})[0]

    def repo(self, workable, held=False, state="measured", open_issues=106):
        return {"state": state, "held_back": held, "open_issues": open_issues, "workable_issues": workable}

    def on(self, *repos, state="on"):
        return {"state": state, "repos": list(repos)}

    def setUp(self):
        super().setUp()
        self.high = self.mod.WORKABLE_HIGH_THRESHOLD

    def test_issues_nobody_can_work_on_do_not_throttle(self):
        self.assertEqual(self.cap(135, 1, self.on(self.repo(18), self.repo(5))), self.mod.PRODUCER_CAP_HIGH)

    def test_too_many_workable_issues_still_throttle(self):
        self.assertEqual(self.cap(1, 1, self.on(self.repo(self.high), self.repo(1))), self.mod.PRODUCER_CAP_LOW)
        self.assertIsNone(self.cap(1, 1, self.on(self.repo(self.high))))
        self.assertIsNone(self.cap(1, self.mod.MERGE_TARGET_PER_HR, self.on(self.repo(self.high + 1))))

    def test_a_full_or_paused_repository_does_not_throttle_the_others(self):
        full, paused = self.repo(self.high + 1, held=True), self.repo(self.high + 1, state="paused")
        self.assertEqual(self.cap(400, 1, self.on(full, paused, self.repo(1))), self.mod.PRODUCER_CAP_HIGH)

    def test_the_cap_stays_low_when_every_repository_is_full(self):
        self.assertEqual(self.cap(1, 99, self.on(self.repo(50, held=True), self.repo(0, state="paused"))), self.mod.PRODUCER_CAP_LOW)

    def test_without_weighting_the_rule_is_the_old_one(self):
        high = self.mod.BP_HIGH_THRESHOLD
        older_hive = {"state": "on", "repos": [{"state": "measured", "held_back": False, "open_issues": 1}]}
        for weights in (None, self.on(self.repo(1), state="off"), self.on(self.repo(1), state="learning"), {"state": "on"}, [], older_hive):
            self.assertEqual(self.cap(high + 1, 1, weights), self.mod.PRODUCER_CAP_LOW, weights)
            self.assertIsNone(self.cap(high - 1, 1, weights), weights)

    def test_sense_reads_the_weights(self):
        sig, _ = self.sense(FakeHive(weights=self.on(self.repo(18), self.repo(5), self.repo(9, held=True))))
        self.assertEqual(sig["producer_backlog"], {"repos": 2, "workable": 23})
        sig, _ = self.sense(FakeHive())
        self.assertIsNone(sig["producer_backlog"])

    def test_the_threshold_follows_the_merge_target_unless_set(self):
        self.assertEqual(self.high, self.mod.WORKABLE_HOURS * self.mod.MERGE_TARGET_PER_HR)
        self.assertEqual(load({"ROLES": self.roles, "WORKABLE_HIGH_THRESHOLD": "7"}).WORKABLE_HIGH_THRESHOLD, 7)


if __name__ == "__main__":
    # A raised-and-dropped HTTPError fixture closes its own body late.
    warnings.simplefilter("ignore", ResourceWarning)
    unittest.main(warnings="ignore")
