#!/usr/bin/env python3
"""clanker-autoscaler - scale hive ClankeR Deployments to the work that exists.

Operator guide, every knob and the single-owner rule:
src/docs/clanker-autoscaler.md. Tests: src/deploy/test_clanker_autoscaler.py.

The full board is the input. Every round the autoscaler reads
GET /api/stage-tracker (authenticated with the read-only reviewer/operator
token) and derives demand from EVERY item on it, not from a couple of counters:

  stage counts            - items bucketed by stage_label
  needs_review            - stage/050-review-pending rows whose
                            review_activity.state is NOT approved and NOT
                            changes_requested (i.e. still owed a verdict)
  needs_remediation       - stage/070-fixing + stage/072-returned-to-contributor
                            rows that are changes-requested, conflicting,
                            needs-rebase or check-failing, EXCLUDING rows whose
                            only failure is a shared-CI infrastructure check
                            (SHARED_CI_CHECKS - coverage/mutation/... reruns are
                            maintainer/permission work, not clanker work)
  needs_adjudication      - rows whose review_activity.state contains
                            "adjudicat" or whose reason names adjudication
                            (logged only: it never sizes the adjudicator pool)
  actionable              - stage/010-actionable rows
  velocity_per_hour       - merged.velocity_per_hour (fallback: merged.recent
                            inside merged.velocity_window_minutes)
  BP                      - open issues / open PRs from the same payload
                            (fallback: /api/status overviewTotals)

It also reads GET /api/status every round, for two things: the snapshot
timestamp (is the hive publishing?) and the clankerAgents roster (how many
workers of each role are connected, and how many of them hold work).

SCALING FORMULA (every knob is env-configurable, see clanker-autoscaler-config):

  every role    want = busy + ceil(lane offerable_total / <ROLE>_ITEMS_PER_REPLICA)
  reviewer      the divisor is REVIEWER_PRS_PER_REPLICA
  adjudicator   sized on the hive's own signal, GET /api/adjudicator/
                track-record (#28822): want = ceil(waiting x turn_s /
                target_wait_s), at least one more than now while the oldest
                waiting item is over the target, inside the person-set
                ADJUDICATOR_MIN/ADJUDICATOR_MAX band. Up at most doubles,
                once every ADJUDICATOR_UP_COOLDOWN_S; down one replica at a
                time, only after ADJUDICATOR_DOWN_IDLE_S with nothing waiting
                and never below the turns running now. A hive that predates
                the endpoint (HTTP 404/410) keeps the lane sizing below; any
                other read failure holds the count where it is. The
                stage-tracker needs_adjudication count is printed, marked
                "seen but not used", and never sizes the pool, whatever
                LANE_STAGE_TAKE_MAX says: it is a substring match on board
                text and also matches pull requests already handed to a
                person or already ruled on. Created from the reviewer
                Deployment template when absent, with ADJUDICATOR_FARM_ROLE
                as its role.
                Before that signal exists (a hive without the track record),
                the pool is sized on its own adjudication lane, like reviewer
                and scanner: the lane counts only what a worker can claim
                now.

  busy is the role's roster rows on /api/status that hold at least one active item -
  the same figure the utilisation gate counts. An item in flight is withheld
  from the lane, so a lane-only want shrinks the pool under the work it is
  doing (#26731: 28 items in the scanner lane, 3 on offer, 20+ claims held,
  want 1-3 scanners). Every worker holding a claim keeps its place; the items
  on offer add their share on top. A role with no roster rows counts 0 busy.

  each want is clamped to [max(<ROLE>_MIN, MIN_REPLICAS), <ROLE>_MAX] - never
  zero and never above the role's max. reviewer additionally keeps
  REVIEWER_FLOOR replicas while work is waiting and the merge rate is behind
  MERGE_TARGET_PER_HR.

That want is the DEMAND figure. Four rules then decide what is actually done
with it, in this order.

1. HOLD ON A BAD READ (no scale-up AND no scale-down):
  a role is held at its current size, whatever the board says, when
  * /api/status is unreadable (timeout, 5xx, anything) or its timestamp is
    older than STATUS_STALE_SECONDS - the hive is not publishing, so every
    role is held;
  * the role's lane listing (/api/contribute/role-work?role=<role>) fails,
    times out, answers 5xx, carries a generated_at older than
    LANE_STALE_SECONDS, or reports an implausible offerable_total.
  The stage-tracker counts are still logged on a held round, but they are
  never used to size a role: a backlog the hive cannot serve is not a reason
  to add workers. (A lane the hive REFUSES for a role - HTTP 400/403/404/409,
  409 being what its role-work endpoint answers for a role it has no lane for
  - is not a bad read: that role simply has no measurable demand and sits at
  its floor.)

  The lane sanity bound is relative to the board: offerable_total is valid up
  to max(LANE_OFFERABLE_BOARD_SLACK, LANE_OFFERABLE_BOARD_FACTOR x the number
  of items on the stage-tracker), with LANE_OFFERABLE_SANE_MAX as an absolute
  ceiling. A lane offering 285 items on a board of several hundred is a real
  backlog; a lane offering 50000 is a bad read.

  An empty board is NOT a bad read: zero items is zero demand, and every pool
  sinks to its floor through the normal down-streak and down-cooldown. Only a
  payload with no items list at all (the hive's "initializing" reply, or a
  malformed one) skips the round.

2. UTILISATION (roles in UTILISATION_ROLES, from the /api/status roster):
  busy = roster rows of the role that hold at least one active item, across every
  transport; total = all roster rows of the role (rows the hub would refuse
  are left out).
  * no scale-up while busy/total < UTIL_SCALE_UP_MIN_BUSY_FRACTION: idle
    workers exist, so more workers would not move more work. Up to
    UTIL_SCALE_UP_IDLE_SLACK idle workers never block it: in a pool of a few,
    one worker between two polls is already below the fraction;
  * when busy/total < UTIL_SCALE_DOWN_BELOW_BUSY_FRACTION the target becomes
    ceil(current x busy/total / UTIL_TARGET_BUSY_FRACTION) if that is lower,
    and the normal down-streak and down-cooldown apply before it is acted on;
  * scale-down keeps at least the busy count, up to the current size and
    the role ceiling, even when the roster includes workers outside the pool;
  * a role with no roster rows has unknown utilisation and is not gated.

3. BOUNDED STEPS:
  one decision raises a Deployment by at most
  max(SCALE_UP_MAX_STEP_REPLICAS, ceil(current x SCALE_UP_MAX_STEP_PERCENT/100)).

4. HYSTERESIS (anti-flap):
  * a scale-UP of a deployment happens at most once per COOLDOWN_UP_SECONDS
  * a scale-DOWN additionally requires the target to be lower for
    DOWN_STREAK_ROUNDS consecutive rounds AND COOLDOWN_DOWN_SECONDS since the
    last change of that deployment. Consecutive means consecutive: a round
    whose target is higher, even one held back by the up-cooldown, restarts
    the count.
  * a round whose board read fails is skipped ENTIRELY: replicas and the
    producer cap are left exactly as they were, and the failure is logged

LIVENESS:
  the loop touches a heartbeat file after every finished request.
  `autoscaler.py --liveness` (the Deployment's livenessProbe) fails when it is
  older than max(3 x POLL_INTERVAL_SECONDS, 270 s), so a hung loop is
  restarted.

SINGLE OWNER:
  a Deployment has exactly one scaler. Every round the autoscaler lists the
  namespace's KEDA ScaledObjects and HorizontalPodAutoscalers; a Deployment
  that an active one targets is NOT managed that round, and the refusal names
  the other owner. A ScaledObject paused with autoscaling.keda.sh/paused:
  "true" (and no paused-replicas pin) is not an owner. When the lists cannot
  be read (missing RBAC) the autoscaler says so every round and carries on,
  unless OWNER_GUARD_STRICT=1, in which case it manages nothing it cannot
  verify.

PRODUCER GATING (throughput mandate: sustained MERGE_TARGET_PER_HR):
  reads clanker-producer-config (consumed by every clanker-produce-* CronJob)
  * BP > BP_HIGH_THRESHOLD and velocity < MERGE_TARGET_PER_HR -> PRODUCER_CAP_LOW
  * velocity >= MERGE_TARGET_PER_HR and BP < BP_HIGH_THRESHOLD -> PRODUCER_CAP_HIGH
  While the hive weighs repositories (GET /api/producers/repo-weights, state
  on), the issues agents can work on in the repositories with room, against
  WORKABLE_HIGH_THRESHOLD, take the place of BP, and being under it is enough
  to restore the cap. With no repository that has room the cap stays low.
  * mixed band -> leave the cap alone (no thrash)
  patched only when the value actually differs.

Roles not listed in ROLES are never touched. One summary line per round carries
the board figures, the roster and every role's want; one line per role says
which input it used and why.
"""

import calendar
import copy
import json
import math
import os
import re
import ssl
import sys
import time
import urllib.error
import urllib.request
from collections import Counter
from datetime import datetime
from pathlib import Path


def env_int(name, default):
    return int(os.environ.get(name, str(default)))


def env_float(name, default):
    return float(os.environ.get(name, str(default)))


HIVE_URL = os.environ.get("HIVE_URL", "").rstrip("/")
TOKEN = os.environ.get("HIVE_REVIEWER_TOKEN", "").strip()
POLL = env_int("POLL_INTERVAL_SECONDS", 90)
ROLES = [r.strip() for r in os.environ.get("ROLES", "scanner,reviewer,adjudicator").split(",") if r.strip()]

# Deadman (#28189): a round that raises is logged, but one that hangs (DNS
# resolution is outside every urlopen timeout) leaves the process alive and
# silent. Every finished request touches this file, so a slow round is not
# mistaken for a hung one; the floor covers one slow request on a short poll.
HEARTBEAT_FILE = "/tmp/autoscaler-heartbeat"
HEARTBEAT_POLLS = 3
HEARTBEAT_FLOOR_SECONDS = 270

COOLDOWN_UP = env_int("COOLDOWN_UP_SECONDS", 180)
COOLDOWN_DOWN = env_int("COOLDOWN_DOWN_SECONDS", 600)
DOWN_STREAK_ROUNDS = env_int("DOWN_STREAK_ROUNDS", 2)

BP_HIGH_THRESHOLD = env_int("BP_HIGH_THRESHOLD", 40)
MERGE_TARGET_PER_HR = env_int("MERGE_TARGET_PER_HR", 20)

# Producer throughput knobs: the CronJobs read HIVE_PRODUCER_MAX_ISSUES from
# clanker-producer-config, which this autoscaler republishes.
PRODUCER_CONFIGMAP = os.environ.get("PRODUCER_CONFIGMAP", "clanker-producer-config")
PRODUCER_CAP_KEY = "HIVE_PRODUCER_MAX_ISSUES"
PRODUCER_CAP_LOW = env_int("PRODUCER_CAP_LOW", 1)
PRODUCER_CAP_HIGH = env_int("PRODUCER_CAP_HIGH", 2)
# While the hive weighs repositories, the backlog is the issues agents can work
# on, a far smaller number than all open ones, so it has its own line. 0 means
# this many hours of merges at the target, the Flow panel's measure of too much
# in work.
WORKABLE_HOURS = 3
WORKABLE_HIGH_THRESHOLD = env_int("WORKABLE_HIGH_THRESHOLD", 0) or WORKABLE_HOURS * MERGE_TARGET_PER_HR

# Role names that carry a dedicated formula.
ROLE_REVIEWER = "reviewer"
ROLE_SCANNER = "scanner"
ROLE_ADJUDICATOR = "adjudicator"

# Roles sized from their own lane's offerable depth (what a pod can claim now).
LANE_DRIVEN_ROLES = (ROLE_REVIEWER, ROLE_SCANNER, ROLE_ADJUDICATOR)

# Lane sanity bound. A fixed bound of 200 rejected a real backlog
# (offerable_total=285 on a board of several hundred items) and the autoscaler
# then sized on raw stage counts. The bound is relative to the board instead:
# a lane cannot plausibly offer more than a small multiple of the items the
# stage-tracker lists. SLACK keeps a small board from rejecting a modest lane;
# SANE_MAX is the absolute ceiling that still catches a nonsense value when the
# board itself is huge.
LANE_OFFERABLE_SANE_MAX = env_int("LANE_OFFERABLE_SANE_MAX", 10000)
LANE_OFFERABLE_BOARD_FACTOR = env_float("LANE_OFFERABLE_BOARD_FACTOR", 3.0)
LANE_OFFERABLE_BOARD_SLACK = env_int("LANE_OFFERABLE_BOARD_SLACK", 200)

# A /api/status snapshot older than this means the hive stopped publishing:
# every role is held. A lane listing whose generated_at is older than
# LANE_STALE_SECONDS holds that role. 0 disables the respective check. The
# hive republishes its snapshot every governor cycle, and a healthy one has been
# seen up to ten minutes old, so the limit sits well above that.
STATUS_STALE_SECONDS = env_int("STATUS_STALE_SECONDS", 1800)
LANE_STALE_SECONDS = env_int("LANE_STALE_SECONDS", 1800)

# Bounded scale-up: one decision adds at most the larger of these two.
SCALE_UP_MAX_STEP_REPLICAS = env_int("SCALE_UP_MAX_STEP_REPLICAS", 4)
SCALE_UP_MAX_STEP_PERCENT = env_int("SCALE_UP_MAX_STEP_PERCENT", 25)
PERCENT = 100

# Utilisation gate, from the /api/status clankerAgents roster.
UTILISATION_ROLES = frozenset(
    r.strip() for r in os.environ.get("UTILISATION_ROLES", "scanner,reviewer").split(",") if r.strip())
UTIL_SCALE_UP_MIN_BUSY_FRACTION = env_float("UTIL_SCALE_UP_MIN_BUSY_FRACTION", 0.85)
UTIL_SCALE_UP_IDLE_SLACK = env_int("UTIL_SCALE_UP_IDLE_SLACK", 1)
UTIL_SCALE_DOWN_BELOW_BUSY_FRACTION = env_float("UTIL_SCALE_DOWN_BELOW_BUSY_FRACTION", 0.5)
UTIL_TARGET_BUSY_FRACTION = env_float("UTIL_TARGET_BUSY_FRACTION", 0.75)

# Single-owner guard. Strict: a Deployment whose other scalers cannot be listed
# is not managed. Default: say so every round and carry on.
OWNER_GUARD_STRICT = os.environ.get("OWNER_GUARD_STRICT", "0") == "1"
KEDA_PAUSED_ANNOTATION = "autoscaling.keda.sh/paused"
KEDA_PAUSED_REPLICAS_ANNOTATION = "autoscaling.keda.sh/paused-replicas"
KEDA_SCALEDOBJECTS_PATH = "/apis/keda.sh/v1alpha1/namespaces/%s/scaledobjects"
HPAS_PATH = "/apis/autoscaling/v2/namespaces/%s/horizontalpodautoscalers"
KIND_DEPLOYMENT = "Deployment"
HTTP_NOT_FOUND = 404

# A lane the hive refuses for a role (the role is not runnable by a ClankeR)
# answers one of these. That is "no measurable demand", not a bad read.
# 409 Conflict is the status the hive's role-work endpoint actually answers
# for a role it has no lane for (unconfigured, disabled, or a lane-table-only
# role such as strategist or redteam): api_clanker_role_work.go writes
# http.StatusConflict there, so a 409 must shrink the pool to its floor, not
# hold it forever as a bad read.
LANE_REFUSED_STATUSES = frozenset({400, 403, 404, 409})

# The lane can UNDER-report its own work: items that are returned to a
# contributor are pinned to that contributor's clanker upstream of the lane, so
# an item that a pool pod could legitimately work (the owner is an agent with no
# live relay) is missing from offerable_total. With LANE_STAGE_TAKE_MAX=1 demand
# is the LARGER of the lane depth and the stage-tracker depth. This only widens
# a lane that was READ; it never replaces a lane that could not be read.
LANE_STAGE_TAKE_MAX = os.environ.get("LANE_STAGE_TAKE_MAX", "1") == "1"

# want_for() outcomes: a normal decision from the role's input, a hold round
# that must change nothing in either direction, or the adjudicator's signal
# plan, whose move rules (at most double up, one at a time down) are applied
# by decide_signal against the current count.
MODE_LANE = "lane"
MODE_HOLD = "hold"
MODE_SIGNAL = "signal"

# The adjudicator pool is created from the reviewer Deployment's pod template
# the first time it is needed; its farm role comes from the env knob below.
# The role must be the adjudicator's own: with "reviewer" the pods labelled
# adjudicator run plain review turns beside the reviewer pool and nothing is
# adjudicated.
ADJUDICATOR_TEMPLATE_DEPLOYMENT = os.environ.get(
    "ADJUDICATOR_TEMPLATE_DEPLOYMENT", "clanker-reviewer")
ADJUDICATOR_FARM_ROLE = os.environ.get("ADJUDICATOR_FARM_ROLE", "adjudicator")
ADJUDICATOR_FARM_ROLE_ENV = "HIVE_REVIEWER_FARM_ROLE"
# The lane kind the hive reports for the adjudicator's own lane. A hive that
# predates that lane answers role-work for the adjudicator with the review
# queue (the agent's role is reviewer): that depth is the reviewer pool's work,
# so it must never size the adjudicator pool.
ADJUDICATION_LANE_KIND = "adjudication_queue"

# Adjudicator self-tuning (#28822): the pool follows the hive's own signal,
# GET /api/adjudicator/track-record, whose `lane` object says how many items
# wait for a recommendation (waiting), how long the oldest of them has waited
# (oldest_wait_s), the target wait a person set (target_wait_s), the median
# length of a turn (turn_s) and how many turns are running now (working).
# Wanted workers = ceil(waiting x turn_s / target_wait_s), and at least one
# more than now while the oldest item is over the target; an up at most
# doubles the pool, once every ADJUDICATOR_UP_COOLDOWN_S; a down removes one
# replica at a time, only after ADJUDICATOR_DOWN_IDLE_S with nothing waiting,
# and never below the turns running now. ADJUDICATOR_MIN and ADJUDICATOR_MAX
# stay the person-set floor and ceiling. TARGET_WAIT_S and TURN_S are the
# fallbacks for a signal that predates those two fields; the band, the move
# rules and the fallbacks are never changed automatically.
TRACK_RECORD_PATH = "/api/adjudicator/track-record"
ADJUDICATOR_TARGET_WAIT_S = env_int("ADJUDICATOR_TARGET_WAIT_S", 300)
ADJUDICATOR_TURN_S = env_int("ADJUDICATOR_TURN_S", 300)
ADJUDICATOR_UP_COOLDOWN_S = env_int("ADJUDICATOR_UP_COOLDOWN_S", 120)
ADJUDICATOR_DOWN_IDLE_S = env_int("ADJUDICATOR_DOWN_IDLE_S", 600)

# Board vocabulary.
STAGE_ACTIONABLE = "stage/010-actionable"
STAGE_REVIEW_PENDING = "stage/050-review-pending"
STAGE_UNKNOWN = "unknown"
REMEDIATION_STAGES = frozenset({"stage/070-fixing", "stage/072-returned-to-contributor"})
REVIEW_SETTLED_STATES = frozenset({"approved", "changes_requested"})
REMEDIATION_REVIEW_STATE = "changes_requested"
CI_FAILING_STATE = "failing"
REASON_CHECK_FAILURE_MARKERS = ("check-failing", "check-failure")
REASON_CONFLICT_PREFIX = "conflicting"
REASON_REBASE_MARKER = "rebase"
ADJUDICATION_MARKER = "adjudicat"
CHECK_FAILURE_RE = re.compile(r"^(?:required-)?check-fail(?:ing|ure)(?::(.*))?$")
TIMESTAMP_RE = re.compile(
    r"^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(?:\.\d+)?(Z|[+-]\d\d:\d\d)?$")
SECONDS_PER_HOUR = 3600
SECONDS_PER_MINUTE = 60

# Check names owned by shared CI infra: a red one is rerun/permission work for a
# maintainer, not remediation a clanker can do. Comma-separated bare names (a
# matrix cell such as "test (macos-latest, 24)" matches on "test").
SHARED_CI_CHECKS = frozenset(
    c.strip().lower()
    for c in os.environ.get(
        "SHARED_CI_CHECKS", "coverage,mutation,native-queue-policy,dco,shared-ci"
    ).split(",")
    if c.strip()
)

# A managed role is never scaled below this, whatever its MIN knob says.
MIN_REPLICAS = env_int("MIN_REPLICAS", 1)

# Shipped per-role ceilings when the ConfigMap sets none. See the operator
# guide for the reasoning behind the scanner and reviewer values.
DEFAULT_ROLE_MAX = 12
DEFAULT_SCANNER_MAX = 24
DEFAULT_REVIEWER_MAX = 24
# A farm adjudicator holds one claim and delivers one verdict per turn, so one
# replica is sized for one offerable pull request.
DEFAULT_ADJUDICATOR_ITEMS_PER_REPLICA = 1
DEFAULT_ROLE_ITEMS_PER_REPLICA = 3

# Kubernetes in-pod service account wiring.
SA_DIR = "/var/run/secrets/kubernetes.io/serviceaccount"
KUBE_API = "https://kubernetes.default.svc"


def log(msg):
    print("%s [clanker-autoscaler] %s" % (time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), msg), flush=True)


def beat():
    try:
        Path(HEARTBEAT_FILE).touch()
    except OSError as exc:
        log("heartbeat not written (%s)" % exc)


def alive(now=None):
    """The livenessProbe's verdict: has the loop made progress recently?"""
    max_age = max(HEARTBEAT_POLLS * POLL, HEARTBEAT_FLOOR_SECONDS)
    try:
        age = (time.time() if now is None else now) - os.path.getmtime(HEARTBEAT_FILE)
    except OSError as exc:
        log("LIVENESS FAILED: no heartbeat (%s)" % exc)
        return False
    if age > max_age:
        log("LIVENESS FAILED: no heartbeat for %ds (limit %ds); the loop is hung" % (age, max_age))
        return False
    return True


def role_cfg(role):
    """Per-role knob lookup: <ROLE>_MIN, <ROLE>_MAX, <ROLE>_ITEMS_PER_REPLICA
    (REVIEWER_PRS_PER_REPLICA for reviewer). Hyphens in a role name (e.g.
    ci-maintainer) become underscores so the knob is a valid env var name."""
    if role == ROLE_REVIEWER:
        return {
            "min": env_int("REVIEWER_MIN", 1),
            "max": env_int("REVIEWER_MAX", DEFAULT_REVIEWER_MAX),
            "per": env_int("REVIEWER_PRS_PER_REPLICA", 2),
            "floor": env_int("REVIEWER_FLOOR", 1),
        }
    prefix = role.upper().replace("-", "_")
    default_max = DEFAULT_SCANNER_MAX if role == ROLE_SCANNER else DEFAULT_ROLE_MAX
    default_per = (DEFAULT_ADJUDICATOR_ITEMS_PER_REPLICA if role == ROLE_ADJUDICATOR
                   else DEFAULT_ROLE_ITEMS_PER_REPLICA)
    return {
        "min": env_int("%s_MIN" % prefix, 1),
        "max": env_int("%s_MAX" % prefix, default_max),
        "per": env_int("%s_ITEMS_PER_REPLICA" % prefix, default_per),
        "floor": 0,
    }


def http_json(url, token=None, timeout=45):
    req = urllib.request.Request(url)
    if token:
        req.add_header("Authorization", "Bearer %s" % token)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return json.loads(resp.read().decode("utf-8"))
    finally:
        beat()


def hive_get(path):
    """GET a hive endpoint; one retry on transient failure (the hub's /api/status
    has been observed to 500 sporadically under load)."""
    url = HIVE_URL + path
    last = None
    for _ in range(2):
        try:
            return http_json(url, token=TOKEN)
        except Exception as exc:  # noqa: BLE001 - any failure is a bad read
            last = exc
            time.sleep(3)
    raise last


def hive_post(path, payload):
    """POST a JSON payload to a hive endpoint with the same token hive_get
    reads. One try, no retry: everything the autoscaler POSTs is best-effort
    reporting, never worth delaying a round for."""
    req = urllib.request.Request(
        HIVE_URL + path,
        data=json.dumps(payload).encode("utf-8"),
        method="POST",
        headers={"Authorization": "Bearer %s" % TOKEN,
                 "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=45) as resp:
            return json.loads(resp.read().decode("utf-8"))
    finally:
        beat()


# The last fleet-report note logged, so a persistent refusal or failure is
# said once, not once a round. None means the last report round had nothing
# to say.
_fleet_report_note = [None]


def _log_fleet_report_note(note):
    if _fleet_report_note[0] != note:
        _fleet_report_note[0] = note
        if note:
            log(note)


def report_fleet(plan, ready):
    """POST the worker fleet report the Flow panel's health line reads
    (hivecommons/hive#28746): per role, how many workers the autoscaler
    wants and how many the Deployment reports ready. Evictions are not
    reported yet - the autoscaler has no pod read, and the report carries
    what its sender knows, so the line simply says nothing about them.

    The report is display only: a refused or failed POST never changes a
    scaling decision. The hive drops rows the token's login may not report
    (it must be the hive owner or hold a Clanker grant for the role) and
    names them in dropped_roles; a caller that may report nothing is
    refused outright. Either way the note is logged once per distinct
    message, and cleared by the next clean round."""
    roles = []
    for role in sorted(plan):
        if role not in ready:
            continue
        want, _reason, _mode = plan[role]
        roles.append({"role": role, "wanted": want, "ready": ready[role]})
    if not roles:
        return
    try:
        answer = hive_post("/api/contribute/worker-fleet-report",
                           {"roles": roles, "ttl_s": max(600, 3 * POLL)})
    except Exception as exc:  # noqa: BLE001 - a failed report never stops scaling
        _log_fleet_report_note(
            "fleet report not sent (%s); the Flow panel's worker line falls "
            "back to what the hive knows. The token's login must be the hive "
            "owner or hold a Clanker grant for each reported role" % exc)
        return
    dropped = sorted((answer or {}).get("dropped_roles") or [])
    if dropped:
        _log_fleet_report_note(
            "the hive dropped %s from the fleet report: the token's login may "
            "not report them (it must be the hive owner or hold a Clanker "
            "grant for the role)" % ", ".join(dropped))
        return
    _log_fleet_report_note(None)


# ── board classification ────────────────────────────────────────────────────

def _review_state(item):
    return str(((item.get("review_activity") or {}).get("state")) or "").lower()


def _ci_state(item):
    return str(((item.get("ci_activity") or {}).get("state")) or "").lower()


def _reason(item):
    return str(item.get("reason") or "").lower()


def _failing_check_names(reason):
    """Check names named by a check-failing/check-failure reason, or None when
    the reason names no specific check."""
    match = CHECK_FAILURE_RE.match(reason)
    if not match or not match.group(1):
        return None
    return [c.strip().lower() for c in match.group(1).split(",") if c.strip()]


def _only_shared_ci(reason):
    """True when every check named by the reason belongs to shared CI infra."""
    names = _failing_check_names(reason)
    if not names:
        return False
    for name in names:
        # A matrix cell ("test (macos-latest, 24)") is keyed by its job name.
        token = name.split(" ", 1)[0]
        if token not in SHARED_CI_CHECKS:
            return False
    return True


def needs_review(item):
    """A review-pending row still owed a verdict."""
    state = _review_state(item)
    return state not in REVIEW_SETTLED_STATES


def needs_remediation(item):
    """A fixing/returned row with real remediation work for a clanker. Shared-CI
    infra failures that are the row's only problem are excluded."""
    reason = _reason(item)
    state = _review_state(item)
    labels = {str(l).lower() for l in (item.get("labels") or [])}

    changes_requested = state == REMEDIATION_REVIEW_STATE
    conflicting = reason.startswith(REASON_CONFLICT_PREFIX) or any(
        "conflict" in l for l in labels)
    needs_rebase = REASON_REBASE_MARKER in reason or any(
        REASON_REBASE_MARKER in l for l in labels)
    check_failing = (
        any(marker in reason for marker in REASON_CHECK_FAILURE_MARKERS)
        or _ci_state(item) == CI_FAILING_STATE
    )

    if not (changes_requested or conflicting or needs_rebase or check_failing):
        return False
    if check_failing and not (changes_requested or conflicting or needs_rebase):
        if _only_shared_ci(reason):
            return False
    return True


def needs_adjudication(item):
    return ADJUDICATION_MARKER in _review_state(item) or ADJUDICATION_MARKER in _reason(item)


def merged_in_window(stages):
    """Merges/hour from the board's own merged block."""
    merged = stages.get("merged") or {}
    velocity = merged.get("velocity_per_hour")
    if velocity is not None:
        try:
            return float(velocity), "velocity_per_hour"
        except (TypeError, ValueError):
            pass
    window_minutes = int(merged.get("velocity_window_minutes") or 60)
    now = time.time()
    count = 0
    for item in merged.get("recent") or []:
        ts = item.get("merged_at")
        if not ts:
            continue
        try:
            dt = datetime.fromisoformat(ts.replace("Z", "+00:00"))
        except ValueError:
            continue
        if now - dt.timestamp() <= window_minutes * 60:
            count += 1
    # recent is page-limited, so scale the page count to the window.
    window_hours = max(window_minutes, 1) / 60.0
    return round(count / window_hours, 1), "merged.recent"


def parse_ts(value):
    """Epoch seconds of an RFC 3339 timestamp, or None when it is absent or not
    one. Fractional seconds of any length are accepted and dropped."""
    match = TIMESTAMP_RE.match(str(value or "").strip())
    if not match:
        return None
    year, month, day, hour, minute, second = (int(g) for g in match.groups()[:6])
    epoch = calendar.timegm((year, month, day, hour, minute, second, 0, 0, 0))
    zone = match.group(7)
    if zone and zone != "Z":
        sign = 1 if zone[0] == "+" else -1
        epoch -= sign * (int(zone[1:3]) * SECONDS_PER_HOUR + int(zone[4:6]) * SECONDS_PER_MINUTE)
    return epoch


def describe_read_error(exc):
    """A read failure in the words the hold line uses."""
    if isinstance(exc, urllib.error.HTTPError):
        return "HTTP %d" % exc.code
    if isinstance(exc, TimeoutError) or "timed out" in str(exc).lower():
        return "listing timeout (%s)" % exc
    return str(exc) or exc.__class__.__name__


def nonneg_int(value):
    """A non-negative integer read from the signal, or None when the field is
    absent or not a count. None is the caller's cue to fall back, never a 0:
    a missing turn_s must not read as an instant turn."""
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    if isinstance(value, float) and not value.is_integer():
        return None
    return int(value) if value >= 0 else None


def read_adjudicator_signal():
    """Read the adjudicator's sizing signal, GET /api/adjudicator/track-record
    (#28822). Returns the parsed lane dict, {"absent": True} when the hive
    predates the endpoint (HTTP 404/410: the pool keeps its lane sizing), or
    {"error": why} when the answer cannot be trusted - the round then holds
    the count where it is, in either direction."""
    try:
        record = hive_get(TRACK_RECORD_PATH)
    except urllib.error.HTTPError as exc:
        if exc.code in (404, 410):
            return {"absent": True}
        return {"error": "track-record unavailable (%s)" % describe_read_error(exc)}
    except Exception as exc:  # noqa: BLE001 - any failure is a bad read
        return {"error": "track-record unavailable (%s)" % describe_read_error(exc)}
    if not isinstance(record, dict):
        return {"error": "track-record answer is not an object"}
    lane = record.get("lane")
    if not isinstance(lane, dict):
        return {"error": "track-record answer carries no lane object"}
    waiting = nonneg_int(lane.get("waiting"))
    if waiting is None:
        return {"error": "track-record lane carries no waiting count"}
    out = {
        "waiting": waiting,
        "oldest_wait_s": nonneg_int(lane.get("oldest_wait_s")),
        "target_wait_s": nonneg_int(lane.get("target_wait_s")),
        "turn_s": nonneg_int(lane.get("turn_s")),
        "working": nonneg_int(lane.get("working")),
    }
    # The freeze switch (#28821): hub.adjudicator_self_tuning, mirrored in the
    # track-record answer's tuning object as its mode. "off" holds the count
    # where it is; anything else (or the object absent, on a hive without the
    # switch) lets it move.
    tuning = record.get("tuning")
    mode = tuning.get("mode") if isinstance(tuning, dict) else None
    if isinstance(mode, str) and mode.strip().lower() == "off":
        out["frozen"] = True
    return out


def hive_health(status, status_err, now):
    """None when the hive is publishing, else why every role must be held."""
    if status_err is not None:
        return "hive unhealthy: /api/status unreadable (%s)" % status_err
    stamp = (status or {}).get("timestamp")
    published = parse_ts(stamp)
    if published is None or STATUS_STALE_SECONDS <= 0:
        return None
    age = int(now - published)
    if age > STATUS_STALE_SECONDS:
        return "hive unhealthy: /api/status timestamp %s is %ds old (> %ds)" % (
            stamp, age, STATUS_STALE_SECONDS)
    return None


def lane_sane_bound(board_total):
    """Largest offerable_total a lane may plausibly report for this board."""
    relative = max(LANE_OFFERABLE_BOARD_SLACK,
                   int(math.ceil(LANE_OFFERABLE_BOARD_FACTOR * board_total)))
    return min(LANE_OFFERABLE_SANE_MAX, relative)


def lane_depth(lane, board_total, now):
    """The lane's offerable depth. Raises ValueError when the listing is stale
    or its depth is implausible for the board."""
    generated = parse_ts(lane.get("generated_at"))
    if generated is not None and LANE_STALE_SECONDS > 0:
        age = int(now - generated)
        if age > LANE_STALE_SECONDS:
            raise ValueError("stale lane listing: generated_at %s is %ds old (> %ds)" % (
                lane.get("generated_at"), age, LANE_STALE_SECONDS))
    depth = lane.get("offerable_total")
    if depth is None:
        depth = len(lane.get("items") or [])
    depth = int(depth)
    bound = lane_sane_bound(board_total)
    if depth < 0 or depth > bound:
        raise ValueError(
            "implausible offerable_total=%d (valid 0..%d for a board of %d items: "
            "max(%d, %sx board), ceiling %d)" % (
                depth, bound, board_total, LANE_OFFERABLE_BOARD_SLACK,
                LANE_OFFERABLE_BOARD_FACTOR, LANE_OFFERABLE_SANE_MAX))
    return depth


# The largest page the role-work route serves. offerable_total counts the whole
# lane, so claims must be read from as much of it as the route will list.
LANE_PAGE_LIMIT = 200


def lane_path(role):
    return "/api/contribute/role-work?role=%s&limit=%d" % (role, LANE_PAGE_LIMIT)


def claimed_items(lane, now):
    """How many listed items a worker holds right now. The reviewer lane keeps
    them in its listing, and in offerable_total, so their holder can renew."""
    held = 0
    for row in lane.get("items") or []:
        if isinstance(row, dict) and row.get("claimed_by"):
            expires = parse_ts(row.get("claim_expires_at"))
            held += expires is None or expires > now
    return held


def waiting_depth(lane, board_total, now):
    """The demand for more workers: what the lane offers, less what a worker
    already holds. Those holders are counted as busy workers, so counting
    their items here as well would size the pool at twice its work."""
    return max(0, lane_depth(lane, board_total, now) - claimed_items(lane, now))


def withheld_note(lane):
    """Why the lane holds rows back, as "review_checks_running=8,
    review_settled=3", most first; "" when it withholds none. It explains an
    offer below the board's own count and never sizes a pool."""
    counts = {}
    for row in lane.get("withheld") or []:
        if isinstance(row, dict) and row.get("reason"):
            why = " ".join(str(row["reason"]).split())
            counts[why] = counts.get(why, 0) + 1
    return ", ".join("%s=%d" % kv for kv in sorted(counts.items(), key=lambda kv: (-kv[1], kv[0])))


def roster_from_status(status):
    """Per-role worker counts from /api/status clankerAgents:
    {role: {"total": n, "busy": n, "by_transport": {transport: {"total", "busy"}}}}.
    A row is busy when it holds at least one active item. Rows the hub would
    refuse (notAuthorized) are not capacity and are left out."""
    roster = {}
    for row in (status or {}).get("clankerAgents") or []:
        if not isinstance(row, dict) or row.get("notAuthorized"):
            continue
        role = str(row.get("role") or "")
        if not role:
            continue
        transport = str(row.get("transport") or "unknown")
        entry = roster.setdefault(role, {"total": 0, "busy": 0, "by_transport": {}})
        lane = entry["by_transport"].setdefault(transport, {"total": 0, "busy": 0})
        # The hive keeps completed items for display. Its reconciled row state
        # distinguishes that history from work, including live ledger claims.
        # Older hives without a row state still report busy via items alone.
        busy = int(bool(row.get("items")) and row.get("state") not in ("idle", "claiming", "connecting"))
        entry["total"] += 1
        entry["busy"] += busy
        lane["total"] += 1
        lane["busy"] += busy
    return roster


def describe_utilisation(role, entry):
    """'17 of 35 scanner workers busy (external 9/21, relay 8/14)'."""
    parts = ", ".join(
        "%s %d/%d" % (name, t["busy"], t["total"])
        for name, t in sorted(entry["by_transport"].items()))
    return "%d of %d %s workers busy (%s)" % (entry["busy"], entry["total"], role, parts)


def producer_backlog():
    """What producers may still add to, as the hive weighs it
    (hivecommons/hive#28991): {"repos": how many repositories have room,
    "workable": the issues agents can work on in them}. Issues that are held,
    blocked, parked or already covered by a change are not counted: slowing
    producers does nothing about those. None when the hive does not weigh
    repositories: the setting is off, there is nothing to weigh by yet, the
    hive is older than the count, or it did not answer. The hive decides; this
    only adds up."""
    try:
        weights = hive_get("/api/producers/repo-weights")
        if weights.get("state") != "on":
            return None
        room = [r for r in weights["repos"] if not r["held_back"] and r["state"] != "paused"]
        return {"repos": len(room), "workable": sum(int(r["workable_issues"]) for r in room)}
    except Exception:  # noqa: BLE001 - without an answer the cap works as before
        return None


def sense(now=None):
    """Collect every signal from the full board. Raises when the board itself is
    unreadable so the caller skips the round instead of scaling on a bad read."""
    now = time.time() if now is None else now
    stages = hive_get("/api/stage-tracker")
    items = stages.get("items")
    if not isinstance(items, list):
        # No items list at all is the hive's "initializing" reply or a
        # malformed payload, not an empty board: a bad read skips the round.
        raise RuntimeError("stage-tracker returned no items list")
    # An empty list is a valid read: a board with nothing on it is zero
    # demand, and every pool sinks to its floor instead of being frozen
    # above it (stage_tracker_build.go initialises Items to an empty slice,
    # so a genuinely empty board marshals as []).
    board_total = len(items)

    stage_counts = Counter((i.get("stage_label") or STAGE_UNKNOWN) for i in items)

    review_pending_items = [i for i in items if i.get("stage_label") == STAGE_REVIEW_PENDING]
    remediation_items = [i for i in items if i.get("stage_label") in REMEDIATION_STAGES]

    needs_review_n = len([i for i in review_pending_items if needs_review(i)])
    needs_remediation_n = len([i for i in remediation_items if needs_remediation(i)])
    needs_adjudication_n = len([i for i in items if needs_adjudication(i)])
    actionable_n = stage_counts.get(STAGE_ACTIONABLE, 0)

    # /api/status carries the hive's own liveness (snapshot timestamp) and the
    # worker roster. Unreadable or stale means the hive cannot serve workers:
    # every role is held this round.
    status = None
    status_err = None
    try:
        status = hive_get("/api/status")
    except Exception as exc:  # noqa: BLE001 - any failure is an unhealthy hive
        status_err = describe_read_error(exc)
    hive_hold = hive_health(status, status_err, now)
    if hive_hold:
        log("%s; HOLDING every role this round (no scale-up, no scale-down)" % hive_hold)

    # The hive's own producer issue cap (governor.producer_max_issues,
    # hivecommons/hive#28748), read from the same /api/status: while the hive
    # states a number the producer cap below stands back. A hive without the
    # field (older than #28748) reports nothing, which reads as "the hive
    # states no number" and changes nothing. An UNREADABLE status is not that:
    # the governor block was never read, so whether the hive states a cap is
    # unknown, and the producer cap below holds instead of steering a knob
    # that may be the hive's this round (the same bad-read rule as the roles).
    gov = (status or {}).get("governor") or {}
    producer_max_hive_known = status is not None
    try:
        producer_max_hive = int(gov.get("producerMaxIssues") or 0)
    except (TypeError, ValueError):
        producer_max_hive = 0
    producer_max_hive_roles = {}
    raw_roles = gov.get("producerMaxIssuesByRole")
    if isinstance(raw_roles, dict):
        for role, value in raw_roles.items():
            try:
                value = int(value)
            except (TypeError, ValueError):
                continue
            if value > 0:
                producer_max_hive_roles[str(role)] = value

    bp_issues = stages.get("open_issues")
    bp_prs = stages.get("open_prs")
    if status:
        totals = (status.get("overviewTotals") or {})
        issues = (totals.get("issues") or {})
        prs = (totals.get("prs") or {})
        if bp_issues is None:
            bp_issues = issues.get("forge", 0)
        if bp_prs is None:
            bp_prs = prs.get("forge", 0)

    velocity, velocity_source = merged_in_window(stages)

    hold = {}
    lanes = {}
    for role in ROLES:
        if role in (ROLE_REVIEWER, ROLE_SCANNER, ROLE_ADJUDICATOR):
            continue
        try:
            lane = hive_get(lane_path(role))
            # The same read rule as reviewer and scanner: the listing must be
            # fresh and its depth plausible for this board, or the role is
            # held. The depth sized on is what waits for a worker: the
            # offerable count less the items a worker already holds. "total"
            # also counts withheld rows, which no worker can ever claim.
            lanes[role] = waiting_depth(lane, board_total, now)
        except urllib.error.HTTPError as exc:
            if exc.code in LANE_REFUSED_STATUSES:
                # A refused lane (role not runnable by a Clanker) is not a bad
                # read of the round: the role simply has no measurable demand.
                log("lane %s refused (HTTP %d); no measurable demand, role sits at its floor" % (role, exc.code))
                lanes[role] = 0
            else:
                hold[role] = "lane %s unavailable (%s)" % (role, describe_read_error(exc))
        except Exception as exc:  # noqa: BLE001 - a bad read holds the role
            hold[role] = "lane %s unavailable (%s)" % (role, describe_read_error(exc))

    # The adjudicator's own sizing signal (#28822). Read before the lanes:
    # a hive that serves it sizes the adjudicator on it alone, and its lane
    # listing is not read at all; a hive that predates it (absent) keeps the
    # lane sizing below; a hive that cannot serve it holds the count.
    adjudicator_signal = {"absent": True}
    if ROLE_ADJUDICATOR in ROLES:
        adjudicator_signal = read_adjudicator_signal()
        if adjudicator_signal.get("absent"):
            log("track-record answered absent (HTTP 404/410): this hive predates the adjudicator signal; the adjudicator keeps its lane sizing")
        elif adjudicator_signal.get("error"):
            log("%s; the adjudicator count does not change this round" % adjudicator_signal["error"])
        else:
            log("adjudicator sized on the track-record signal: waiting=%d oldest_wait_s=%s target_wait_s=%s turn_s=%s working=%s; its lane listing is not read"
                % (adjudicator_signal["waiting"], adjudicator_signal["oldest_wait_s"],
                   adjudicator_signal["target_wait_s"], adjudicator_signal["turn_s"],
                   adjudicator_signal["working"]))
    adjudicator_on_signal = not (adjudicator_signal.get("absent") or adjudicator_signal.get("error"))

    # The lane is authoritative for what reviewer, scanner and adjudicator
    # pods can claim now.
    offerable = {}
    refused = set()
    lane_reasons = {}
    withheld = {}
    claimed = {}
    for role in LANE_DRIVEN_ROLES:
        if role not in ROLES:
            continue
        if role == ROLE_ADJUDICATOR and adjudicator_on_signal:
            # The signal is the adjudicator's sizing input; its lane listing
            # would be a second, unused read (#28822). A signal that could not
            # be read holds the pool in want_for, so the lane is not read as a
            # fallback there either: the count does not change on a bad read.
            continue
        try:
            lane = hive_get(lane_path(role))
            if role == ROLE_ADJUDICATOR and lane.get("lane") != ADJUDICATION_LANE_KIND:
                # Not the adjudication lane: its depth is another pool's work.
                # No measurable demand, so the pool sits at its floor.
                log("lane %s is %r, not %s: this hive has no adjudication lane; no measurable demand, role sits at its floor"
                    % (role, lane.get("lane"), ADJUDICATION_LANE_KIND))
                offerable[role] = 0
                refused.add(role)
                continue
            offerable[role] = waiting_depth(lane, board_total, now)
            claimed[role] = claimed_items(lane, now)
            withheld[role] = withheld_note(lane)
            # A lane that is real but idle says why (a dormant adjudication
            # lane names the hive's level); the decision line repeats it.
            said = lane.get("reason")
            if isinstance(said, str) and said.strip():
                lane_reasons[role] = " ".join(said.split())
        except urllib.error.HTTPError as exc:
            if exc.code in LANE_REFUSED_STATUSES:
                # A refused lane is not a bad read: the hive has no lane for
                # this role, so it has no measurable demand, and the
                # stage-tracker count must not widen a lane the hive refuses
                # to serve (that would add workers that can never claim).
                log("lane %s refused (HTTP %d); no measurable demand, role sits at its floor" % (role, exc.code))
                offerable[role] = 0
                refused.add(role)
            else:
                offerable[role] = None
                hold[role] = "lane %s unavailable (%s)" % (role, describe_read_error(exc))
        except Exception as exc:  # noqa: BLE001 - a bad read holds the role
            offerable[role] = None
            hold[role] = "lane %s unavailable (%s)" % (role, describe_read_error(exc))

    for role, why in sorted(hold.items()):
        log("%s; HOLDING %s this round (no scale-up, no scale-down), stage-tracker counts are not used to size it"
            % (why, role))

    nh = stages.get("needs_human")
    if nh is None:
        nh = len(((stages.get("waiting_on_human") or {}).get("items")) or [])

    return {
        "stage_counts": stage_counts,
        "board_total": board_total,
        "needs_review": needs_review_n,
        "needs_remediation": needs_remediation_n,
        "needs_adjudication": needs_adjudication_n,
        "actionable": actionable_n,
        "bp_issues": int(bp_issues or 0),
        "bp_prs": int(bp_prs or 0),
        "velocity": velocity,
        "velocity_source": velocity_source,
        "nh": int(nh),
        "lanes": lanes,
        "offerable": offerable,
        "refused": refused,
        "lane_reasons": lane_reasons,
        "withheld": withheld,
        "claimed": claimed,
        "adjudicator_signal": adjudicator_signal,
        "hold": hold,
        "hive_hold": hive_hold,
        "roster": roster_from_status(status),
        "producer_max_hive": producer_max_hive,
        "producer_max_hive_roles": producer_max_hive_roles,
        "producer_max_hive_known": producer_max_hive_known,
        "producer_backlog": producer_backlog(),
    }


# ── Kubernetes API (stdlib only, in-pod service account) ──────────────────

class Kube:
    def __init__(self):
        with open(os.path.join(SA_DIR, "namespace")) as fh:
            self.namespace = fh.read().strip()
        self.ctx = ssl.create_default_context(cafile=os.path.join(SA_DIR, "ca.crt"))

    def _token(self):
        """The projected service-account token, read from the mounted file per
        request. These tokens are time-bound (about an hour); the kubelet
        refreshes the file, so a copy cached at start would expire and the API
        server would answer 401 to every call after it - the autoscaler would
        loop, changing nothing, until the pod restarted."""
        with open(os.path.join(SA_DIR, "token")) as fh:
            return fh.read().strip()

    def _request(self, method, path, body=None, content_type="application/json"):
        url = "%s%s" % (KUBE_API, path)
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(url, data=data, method=method)
        req.add_header("Authorization", "Bearer %s" % self._token())
        if data is not None:
            req.add_header("Content-Type", content_type)
        try:
            with urllib.request.urlopen(req, timeout=30, context=self.ctx) as resp:
                payload = resp.read().decode("utf-8")
                return json.loads(payload) if payload else {}
        finally:
            beat()

    def deployment(self, name):
        return self._request(
            "GET", "/apis/apps/v1/namespaces/%s/deployments/%s" % (self.namespace, name)
        )

    def deployment_opt(self, name):
        try:
            return self.deployment(name)
        except urllib.error.HTTPError as exc:
            if exc.code == 404:
                return None
            raise

    def create_deployment(self, manifest):
        return self._request(
            "POST",
            "/apis/apps/v1/namespaces/%s/deployments" % self.namespace,
            body=manifest,
        )

    def set_replicas(self, name, count):
        self._request(
            "PATCH",
            "/apis/apps/v1/namespaces/%s/deployments/%s" % (self.namespace, name),
            body={"spec": {"replicas": count}},
            content_type="application/merge-patch+json",
        )

    def configmap(self, name):
        return self._request(
            "GET", "/api/v1/namespaces/%s/configmaps/%s" % (self.namespace, name)
        )

    def patch_configmap_data(self, name, data):
        self._request(
            "PATCH",
            "/api/v1/namespaces/%s/configmaps/%s" % (self.namespace, name),
            body={"data": data},
            content_type="application/merge-patch+json",
        )

    def list_optional(self, path_template):
        """Items of a namespaced list; [] when the API is not installed (404)."""
        try:
            return self._request("GET", path_template % self.namespace).get("items") or []
        except urllib.error.HTTPError as exc:
            if exc.code == HTTP_NOT_FOUND:
                return []
            raise

    def scaledobjects(self):
        return self.list_optional(KEDA_SCALEDOBJECTS_PATH)

    def hpas(self):
        return self.list_optional(HPAS_PATH)


def clamp(value, lo, hi):
    return max(lo, min(hi, value))


def role_band(cfg):
    """The role's configured band, with a hard never-zero floor: the one
    place the min/max the log lines name and the clamp apply come from."""
    return max(cfg["min"], MIN_REPLICAS), max(cfg["max"], MIN_REPLICAS)


def clamp_role(value, cfg):
    """Clamp to the role's configured band, with a hard never-zero floor."""
    lo, hi = role_band(cfg)
    return clamp(value, lo, hi)


def busy_workers(sig, role):
    """Workers of the role holding at least one active item on the /api/status
    roster - the same figure the utilisation gate counts. A role with no
    roster rows has unknown utilisation and counts 0 busy: nothing says its
    pool is mid-work."""
    entry = (sig.get("roster") or {}).get(role)
    return entry["busy"] if entry else 0


def want_with_busy(cfg, busy, demand):
    """The wanted size (#26731): every worker holding a live claim keeps its
    place - it is mid-item - plus the share of the items on offer, bounded by
    the role's band. A pool sized this way never shrinks below the work it is
    doing; scale-down removes idle workers first."""
    share = math.ceil(demand / max(cfg["per"], 1)) if demand else 0
    return clamp_role(busy + share, cfg)


def decision_note(cfg, busy, want):
    """The numbers a decision line names: busy, wanted, and the band both are
    held in."""
    lo, hi = role_band(cfg)
    return "busy=%d; want=%d; min=%d; max=%d" % (busy, want, lo, hi)


def adjudicator_signal_plan(signal, cfg, busy, seen):
    """The adjudicator's wanted size from the track-record signal (#28822):
    the formula's answer clamped to the person-set band. The move rules - at
    least one more than now while the oldest item is over the target, at most
    double up, one replica at a time down, only after an idle stretch - are
    applied by decide_signal, which knows the current count."""
    if signal.get("frozen"):
        return None, "self-tuning frozen by the switch (#28821); count held; %s" % seen, MODE_HOLD
    waiting = signal["waiting"]
    oldest = signal["oldest_wait_s"] or 0
    target, target_note = signal["target_wait_s"], "signal"
    if not target:
        target, target_note = ADJUDICATOR_TARGET_WAIT_S, "default"
    turn_s, turn_note = signal["turn_s"], "signal"
    if not turn_s:
        turn_s, turn_note = ADJUDICATOR_TURN_S, "default"
    working, work_note = signal["working"], "signal"
    if working is None:
        # A hive whose signal predates the field: the roster's busy count is
        # the workers holding claims, which is the turns running now.
        working, work_note = busy, "roster busy"
    want = math.ceil(waiting * turn_s / max(target, 1)) if waiting else 0
    want = max(want, working)  # a turn in flight keeps its worker
    lo, hi = role_band(cfg)
    formula = want
    want = clamp(want, lo, hi)
    reason = ("signal waiting=%d oldest_wait_s=%d turn_s=%d(%s) target_wait_s=%d(%s) working=%d(%s); "
              "want=ceil(%d x %d / %d)=%d in band [%d, %d]; %s" % (
                  waiting, oldest, turn_s, turn_note, target, target_note,
                  working, work_note, waiting, turn_s, target, formula, lo, hi, seen))
    return want, reason, MODE_SIGNAL


def want_for(role, sig):
    """Return (want, reason, mode). mode == MODE_HOLD means the hive or the
    role's lane could not be read: want is None and the caller must change
    nothing, in either direction. mode == MODE_SIGNAL is the adjudicator's
    track-record plan: the want is the band-clamped formula and the caller
    applies its move rules through decide_signal. The reason always names the
    input used."""
    cfg = role_cfg(role)
    held = sig.get("hive_hold") or (sig.get("hold") or {}).get(role)
    if role == ROLE_REVIEWER:
        stage_demand = sig["needs_review"]
        if held:
            return None, "%s; stage-tracker needs_review=%d seen but not used" % (held, stage_demand), MODE_HOLD
        busy = busy_workers(sig, role)
        if role in (sig.get("refused") or ()):
            # The hive refused the lane (it has none for this role): no
            # measurable demand for NEW work, and the stage count never widens
            # a refused lane. The workers already holding claims keep their
            # places, so the pool never shrinks under in-flight work.
            want = clamp_role(busy, cfg)
            return want, (
                "lane refused: no measurable demand; busy=%d; stage-tracker needs_review=%d seen but not used"
                % (busy, stage_demand)), MODE_LANE
        lane_demand = sig["offerable"].get(role)
        demand = lane_demand
        if LANE_STAGE_TAKE_MAX and stage_demand > lane_demand:
            demand = stage_demand
        basis = "lane offerable_total=%d /%d per replica; stage-tracker needs_review=%d; took %d" % (
            lane_demand, cfg["per"], stage_demand, demand)
        in_hand = (sig.get("claimed") or {}).get(role)
        if in_hand:
            basis += "; %d more offered but already claimed" % in_hand
        held_back = (sig.get("withheld") or {}).get(role)
        if held_back:
            basis += "; lane withholds %s" % held_back
        want = want_with_busy(cfg, busy, demand)
        if demand > 0 and sig["velocity"] < MERGE_TARGET_PER_HR:
            want = max(want, cfg["floor"])
        reason = "%s; velocity=%s/h target=%d floor=%d; %s" % (
            basis, sig["velocity"], MERGE_TARGET_PER_HR, cfg["floor"],
            decision_note(cfg, busy, want))
        return want, reason, MODE_LANE
    if role == ROLE_SCANNER:
        stage_demand = sig["actionable"] + sig["needs_remediation"]
        if held:
            return None, "%s; stage-tracker (actionable=%d + needs_remediation=%d)=%d seen but not used" % (
                held, sig["actionable"], sig["needs_remediation"], stage_demand), MODE_HOLD
        busy = busy_workers(sig, role)
        if role in (sig.get("refused") or ()):
            # As reviewer: a refused lane is no measurable demand for NEW
            # work, the stage count never widens it, and the busy workers
            # keep their places.
            want = clamp_role(busy, cfg)
            return want, (
                "lane refused: no measurable demand; busy=%d; stage-tracker (actionable=%d + needs_remediation=%d)=%d seen but not used"
                % (busy, sig["actionable"], sig["needs_remediation"], stage_demand)), MODE_LANE
        lane_demand = sig["offerable"].get(role)
        demand = lane_demand
        if LANE_STAGE_TAKE_MAX and stage_demand > lane_demand:
            demand = stage_demand
        basis = "lane offerable_total=%d /%d per replica; stage-tracker (actionable=%d + needs_remediation=%d)=%d; took %d" % (
            lane_demand, cfg["per"], sig["actionable"], sig["needs_remediation"], stage_demand, demand)
        want = want_with_busy(cfg, busy, demand)
        return want, "%s; %s" % (basis, decision_note(cfg, busy, want)), MODE_LANE
    if role == ROLE_ADJUDICATOR:
        # The stage-tracker count is a substring match on board text: it also
        # matches pull requests already handed to a person or already ruled
        # on, so it is printed and never used, whatever LANE_STAGE_TAKE_MAX
        # says.
        seen = "stage-tracker needs_adjudication=%d seen but not used" % sig["needs_adjudication"]
        busy = busy_workers(sig, role)
        signal = sig.get("adjudicator_signal") or {}
        if signal.get("error"):
            # The signal could not be read: the count does not change, in
            # either direction (#28822).
            return None, "%s; %s" % (signal["error"], seen), MODE_HOLD
        if not signal.get("absent"):
            # The hive serves the signal: it alone sizes the pool. Only the
            # hive's own health holds it beyond that - a lane listing is not
            # read on this path and cannot hold it.
            if sig.get("hive_hold"):
                return None, "%s; %s" % (sig["hive_hold"], seen), MODE_HOLD
            return adjudicator_signal_plan(signal, cfg, busy, seen)
        # A hive that predates the signal keeps the lane sizing below. The
        # lane alone sizes the pool.
        if held:
            return None, "%s; %s" % (held, seen), MODE_HOLD
        if role in (sig.get("refused") or ()):
            want = clamp_role(busy, cfg)
            return want, "lane refused: no measurable demand; busy=%d; %s" % (busy, seen), MODE_LANE
        demand = sig["offerable"].get(role)
        want = want_with_busy(cfg, busy, demand)
        reason = "lane offerable_total=%d /%d per replica; %s; %s" % (
            demand, cfg["per"], seen, decision_note(cfg, busy, want))
        said = (sig.get("lane_reasons") or {}).get(role)
        if said:
            reason += "; hive says: %s" % said
        return want, reason, MODE_LANE
    if held:
        return None, held, MODE_HOLD
    # Other issue-lane roles scale on their own lane's offerable depth, plus
    # the workers already holding claims, like every role above.
    busy = busy_workers(sig, role)
    demand = sig["lanes"].get(role, 0)
    want = want_with_busy(cfg, busy, demand)
    reason = "lane offerable_total=%d /%d per replica; %s" % (
        demand, cfg["per"], decision_note(cfg, busy, want))
    return want, reason, MODE_LANE


def apply_utilisation(role, current, want, cfg, roster):
    """Apply the utilisation rule to a demand-derived want. Returns
    (want, note): the note says what the roster showed and what it changed."""
    if role not in UTILISATION_ROLES:
        return want, None
    entry = (roster or {}).get(role)
    if not entry or entry["total"] <= 0:
        return want, "utilisation unknown (no %s workers on the /api/status roster), not gated" % role
    busy_fraction = entry["busy"] / entry["total"]
    seen = describe_utilisation(role, entry)
    notes = []
    idle = entry["total"] - entry["busy"]
    if (want > current and busy_fraction < UTIL_SCALE_UP_MIN_BUSY_FRACTION
            and idle > UTIL_SCALE_UP_IDLE_SLACK):
        notes.append("scale-up to %d BLOCKED by utilisation: %s, %d%% < %d%% needed to add workers" % (
            want, seen, round(busy_fraction * PERCENT), round(UTIL_SCALE_UP_MIN_BUSY_FRACTION * PERCENT)))
        want = current
    if busy_fraction < UTIL_SCALE_DOWN_BELOW_BUSY_FRACTION:
        idle_target = int(math.ceil(current * busy_fraction / max(UTIL_TARGET_BUSY_FRACTION, 0.01)))
        if idle_target < want:
            notes.append("idle capacity: %s, %d%% < %d%%, sized for %d%% busy -> %d" % (
                seen, round(busy_fraction * PERCENT),
                round(UTIL_SCALE_DOWN_BELOW_BUSY_FRACTION * PERCENT),
                round(UTIL_TARGET_BUSY_FRACTION * PERCENT), idle_target))
            want = idle_target
    # Idle relays can dilute a Deployment's busy fraction. The roster does
    # not identify its pods, so every busy worker could belong to this pool.
    busy_floor = min(current, max(entry["busy"], math.ceil(current * busy_fraction)))
    if want < busy_floor:
        notes.append("scale-down to %d limited to %d: %s and a busy worker is not idle capacity" % (
            want, busy_floor, seen))
        want = busy_floor
    if not notes:
        notes.append("utilisation: %s" % seen)
    # The gate never takes a role below its floor (or keeps it there).
    return clamp_role(want, cfg), "; ".join(notes)


def max_scale_up_step(current):
    """Most replicas one decision may add to a Deployment of this size."""
    by_percent = int(math.ceil(current * SCALE_UP_MAX_STEP_PERCENT / PERCENT))
    return max(SCALE_UP_MAX_STEP_REPLICAS, by_percent, 1)


def apply_step_limit(current, want):
    """Bound a scale-up to one step. Returns (want, note or None)."""
    step = max_scale_up_step(current)
    if want - current <= step:
        return want, None
    note = "step-limited from %d: at most +%d per decision (larger of +%d replicas and +%d%%)" % (
        want, step, SCALE_UP_MAX_STEP_REPLICAS, SCALE_UP_MAX_STEP_PERCENT)
    return current + step, note


ACTION_NONE = "none"
ACTION_HOLD = "hold"
ACTION_UP = "up"
ACTION_DOWN = "down"


def new_state():
    """Per-role memory between rounds: epoch of the last replica change this
    process made, and consecutive rounds the target was lower."""
    return {"last_change": {}, "down_streak": {}}


def decide(role, current, plan, roster, state, now):
    """Turn a role's (want, reason, mode) into one action. Returns
    (action, target, line); target is the replica count to set for ACTION_UP and
    ACTION_DOWN and the unchanged current count otherwise. Mutates state."""
    want, reason, mode = plan
    last_change = state["last_change"]
    down_streak = state["down_streak"]

    if mode == MODE_HOLD:
        down_streak[role] = 0
        return ACTION_HOLD, current, "  %s: %d -> %d HELD: no scale-up and no scale-down (%s)" % (
            role, current, current, reason)

    cfg = role_cfg(role)
    notes = [reason]
    want, note = apply_utilisation(role, current, want, cfg, roster)
    if note:
        notes.append(note)
    if want > current:
        want, note = apply_step_limit(current, want)
        if note:
            notes.append(note)
    why = "; ".join(notes)

    if want == current:
        down_streak[role] = 0
        return ACTION_NONE, current, "  %s: %d -> %d (no change; %s)" % (role, current, want, why)

    changed_at = last_change.get(role, 0)
    if want > current:
        if now - changed_at < COOLDOWN_UP:
            # The target is higher this round, so the run of lower-target
            # rounds is over even though the cooldown held the change back:
            # DOWN_STREAK_ROUNDS must mean consecutive rounds.
            down_streak[role] = 0
            return ACTION_NONE, current, "  %s: %d -> %d HELD by up-cooldown (%ds left; %s)" % (
                role, current, want, int(COOLDOWN_UP - (now - changed_at)), why)
        last_change[role] = now
        down_streak[role] = 0
        return ACTION_UP, want, "  DECISION %s: scale UP %d -> %d (%s)" % (role, current, want, why)

    down_streak[role] = down_streak.get(role, 0) + 1
    if now - changed_at < COOLDOWN_DOWN:
        return ACTION_NONE, current, "  %s: %d -> %d HELD by down-cooldown (%ds left; %s)" % (
            role, current, want, int(COOLDOWN_DOWN - (now - changed_at)), why)
    if down_streak[role] < DOWN_STREAK_ROUNDS:
        return ACTION_NONE, current, "  %s: %d -> %d HELD by down-streak (%d/%d rounds; %s)" % (
            role, current, want, down_streak[role], DOWN_STREAK_ROUNDS, why)
    last_change[role] = now
    down_streak[role] = 0
    return ACTION_DOWN, want, "  DECISION %s: scale DOWN %d -> %d (%s)" % (role, current, want, why)


def decide_signal(role, current, plan, sig, state, now):
    """Turn the adjudicator's signal plan into one action (#28822). The move
    rules the issue sets, on top of the band the plan already applied: an up
    at most doubles the pool, once every ADJUDICATOR_UP_COOLDOWN_S; a down
    removes one replica at a time, only after ADJUDICATOR_DOWN_IDLE_S with
    nothing waiting, and never a worker in the middle of a turn. Every line
    names from, to and the numbers behind the change."""
    want, reason, _ = plan
    signal = sig.get("adjudicator_signal") or {}
    cfg = role_cfg(role)
    lo, hi = role_band(cfg)
    waiting = signal.get("waiting") or 0
    oldest = signal.get("oldest_wait_s") or 0
    target = signal.get("target_wait_s") or ADJUDICATOR_TARGET_WAIT_S
    working = signal.get("working")
    if working is None:
        working = busy_workers(sig, role)
    changed_at = state["last_change"].get(role, 0)
    # idle_since is when the signal last showed something waiting (or the
    # process first saw an empty one): the idle stretch a scale-down needs.
    idle_since = state.setdefault("idle_since", {})

    notes = [reason]
    if waiting > 0 and oldest > target:
        # The oldest item is over the target: at least one more worker than
        # now, whatever the formula said.
        want = max(want, current + 1)
        notes.append("oldest_wait_s=%d > target_wait_s=%d: at least one more than now" % (oldest, target))
    want = clamp(want, lo, hi)

    if waiting > 0 or want > current:
        # Something waits (or the pool must grow): the idle stretch is over.
        idle_since[role] = now
    else:
        # The first round that sees nothing waiting starts the stretch: ten
        # minutes of it must be observed, not presumed from a process start.
        idle_since.setdefault(role, now)

    if want > current:
        if want > max(2 * current, 1):
            want = max(2 * current, 1)
            notes.append("step-limited: at most double per decision")
        if now - changed_at < ADJUDICATOR_UP_COOLDOWN_S:
            return ACTION_NONE, current, "  %s: %d -> %d HELD by up-cooldown (%ds left; %s)" % (
                role, current, want, int(ADJUDICATOR_UP_COOLDOWN_S - (now - changed_at)), "; ".join(notes))
        state["last_change"][role] = now
        return ACTION_UP, want, "  DECISION %s: scale UP %d -> %d (%s)" % (role, current, want, "; ".join(notes))

    if want < current:
        if waiting > 0:
            return ACTION_NONE, current, "  %s: %d -> %d HELD: %d item(s) still waiting; a scale-down needs nothing waiting (%s)" % (
                role, current, want, waiting, "; ".join(notes))
        idle_for = now - idle_since[role]
        if idle_for < ADJUDICATOR_DOWN_IDLE_S:
            return ACTION_NONE, current, "  %s: %d -> %d HELD by idle window (%ds of %ds with nothing waiting; %s)" % (
                role, current, want, int(idle_for), ADJUDICATOR_DOWN_IDLE_S, "; ".join(notes))
        # One replica at a time; never below the floor, and never a worker
        # whose turn is running (the roster's busy count can include workers
        # outside this pool, so it is capped at what the pool holds).
        want = max(current - 1, lo, min(working, current))
        if want >= current:
            return ACTION_NONE, current, "  %s: %d -> %d (no change; %d turn(s) running and a worker mid-turn is not removed; %s)" % (
                role, current, current, working, "; ".join(notes))
        if now - changed_at < ADJUDICATOR_DOWN_IDLE_S:
            return ACTION_NONE, current, "  %s: %d -> %d HELD by down-cooldown (%ds left; %s)" % (
                role, current, want, int(ADJUDICATOR_DOWN_IDLE_S - (now - changed_at)), "; ".join(notes))
        state["last_change"][role] = now
        return ACTION_DOWN, want, "  DECISION %s: scale DOWN %d -> %d (%s)" % (role, current, want, "; ".join(notes))

    return ACTION_NONE, current, "  %s: %d -> %d (no change; %s)" % (role, current, want, "; ".join(notes))


def _targets(ref, deployment):
    ref = ref or {}
    return ref.get("name") == deployment and str(ref.get("kind") or KIND_DEPLOYMENT) == KIND_DEPLOYMENT


def competing_scalers(deployment, scaledobjects, hpas):
    """Other scalers that target this Deployment. Returns (active, paused):
    active ones own the replica count and forbid managing it; a ScaledObject
    paused with autoscaling.keda.sh/paused: "true" (and no paused-replicas pin,
    which KEDA enforces) is listed as paused and forbids nothing."""
    active, paused = [], []
    for obj in scaledobjects or []:
        spec = obj.get("spec") or {}
        if not _targets(spec.get("scaleTargetRef"), deployment):
            continue
        meta = obj.get("metadata") or {}
        annotations = meta.get("annotations") or {}
        name = "ScaledObject/%s" % meta.get("name")
        is_paused = (str(annotations.get(KEDA_PAUSED_ANNOTATION, "")).lower() == "true"
                     and KEDA_PAUSED_REPLICAS_ANNOTATION not in annotations)
        if is_paused:
            paused.append(name)
        else:
            active.append("%s (min %s, max %s)" % (
                name, spec.get("minReplicaCount"), spec.get("maxReplicaCount")))
    for obj in hpas or []:
        spec = obj.get("spec") or {}
        if not _targets(spec.get("scaleTargetRef"), deployment):
            continue
        active.append("HorizontalPodAutoscaler/%s (min %s, max %s)" % (
            (obj.get("metadata") or {}).get("name"), spec.get("minReplicas"), spec.get("maxReplicas")))
    return active, paused


def read_other_scalers(kube):
    """(scaledobjects, hpas, error). error is None when both lists were read;
    otherwise it says which list failed and ownership is unverified."""
    try:
        scaledobjects = kube.scaledobjects()
    except Exception as exc:  # noqa: BLE001 - reported, never fatal
        return [], [], "cannot list KEDA ScaledObjects (%s)" % describe_read_error(exc)
    try:
        hpas = kube.hpas()
    except Exception as exc:  # noqa: BLE001 - reported, never fatal
        return scaledobjects, [], "cannot list HorizontalPodAutoscalers (%s)" % describe_read_error(exc)
    return scaledobjects, hpas, None


def producer_cap_for(sig):
    """Desired HIVE_PRODUCER_MAX_ISSUES, or None to leave it alone."""
    bp = sig["bp_issues"]
    velocity = sig["velocity"]
    backlog = sig.get("producer_backlog")
    if backlog is not None:
        # Every repository is full: more issues help nobody.
        if not backlog["repos"]:
            return PRODUCER_CAP_LOW, "no repository has room -> throttle producers"
        # The merge target does not gate the restore here: with production
        # cut, merges cannot reach it.
        workable = backlog["workable"]
        said = "workable issues=%d in %d repositories with room, threshold=%d" % (
            workable, backlog["repos"], WORKABLE_HIGH_THRESHOLD)
        if workable > WORKABLE_HIGH_THRESHOLD and velocity < MERGE_TARGET_PER_HR:
            return PRODUCER_CAP_LOW, said + " and velocity=%s < target=%d -> throttle producers" % (velocity, MERGE_TARGET_PER_HR)
        if workable < WORKABLE_HIGH_THRESHOLD:
            return PRODUCER_CAP_HIGH, said + " -> restore producers"
        return None, "hold (%s)" % said
    if bp > BP_HIGH_THRESHOLD and velocity < MERGE_TARGET_PER_HR:
        return PRODUCER_CAP_LOW, "bp=%d > %d and velocity=%s < target=%d -> throttle producers" % (
            bp, BP_HIGH_THRESHOLD, velocity, MERGE_TARGET_PER_HR)
    if velocity >= MERGE_TARGET_PER_HR and bp < BP_HIGH_THRESHOLD:
        return PRODUCER_CAP_HIGH, "velocity=%s >= target=%d and bp=%d < %d -> restore producers" % (
            velocity, MERGE_TARGET_PER_HR, bp, BP_HIGH_THRESHOLD)
    return None, "hold (bp=%d threshold=%d velocity=%s target=%d)" % (
        bp, BP_HIGH_THRESHOLD, velocity, MERGE_TARGET_PER_HR)


def adjudicator_manifest(kube, replicas):
    """Build clanker-adjudicator from the reviewer Deployment's pod template."""
    template = kube.deployment(ADJUDICATOR_TEMPLATE_DEPLOYMENT)
    pod = copy.deepcopy(template["spec"]["template"])
    labels = dict(pod["metadata"].get("labels") or {})
    labels["app"] = "hive"
    labels["clanker-role"] = ROLE_ADJUDICATOR
    labels.pop("clanker-assigned", None)
    pod["metadata"] = {"labels": labels}
    for container in pod["spec"]["containers"]:
        env = [e for e in (container.get("env") or [])
               if e.get("name") != ADJUDICATOR_FARM_ROLE_ENV]
        env.append({"name": ADJUDICATOR_FARM_ROLE_ENV, "value": ADJUDICATOR_FARM_ROLE})
        container["env"] = env
    return {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "metadata": {
            "name": "clanker-%s" % ROLE_ADJUDICATOR,
            "labels": {"app": "hive", "clanker-role": ROLE_ADJUDICATOR},
        },
        "spec": {
            "replicas": replicas,
            "selector": {"matchLabels": {"app": "hive", "clanker-role": ROLE_ADJUDICATOR}},
            "strategy": template["spec"].get("strategy"),
            "template": pod,
        },
    }


def apply_producer_cap(kube, sig):
    """Republish HIVE_PRODUCER_MAX_ISSUES in the producer ConfigMap — unless
    the hive states its own cap (governor.producer_max_issues,
    hivecommons/hive#28748): then the hive owns the knob, the workers read it
    from producer-allowed, and this autoscaler leaves the limit alone so two
    controllers never steer the same thing."""
    hive_max = sig.get("producer_max_hive") or 0
    hive_roles = sig.get("producer_max_hive_roles") or {}
    if not sig.get("producer_max_hive_known", True):
        # /api/status was unreadable this round (sense() read the cap as 0):
        # the hive may state a number the autoscaler never saw, so the knob is
        # held at its current value rather than patched on a bad read.
        log("  producer cap: /api/status unreadable; leaving %s alone this round — cannot tell whether the hive states producer_max_issues, and two controllers must not steer the same thing"
            % PRODUCER_CAP_KEY)
        return
    if hive_max or hive_roles:
        said = "all producers: %s" % (hive_max if hive_max else "unset")
        if hive_roles:
            said += "; per role: %s" % ", ".join(
                "%s=%d" % (role, hive_roles[role]) for role in sorted(hive_roles))
        log("  producer cap: the hive states producer_max_issues (%s); leaving %s alone — the hive owns the cap"
            % (said, PRODUCER_CAP_KEY))
        return
    cap, why = producer_cap_for(sig)
    if cap is None:
        log("  producer cap: %s" % why)
        return
    try:
        cm = kube.configmap(PRODUCER_CONFIGMAP)
        current = (cm.get("data") or {}).get(PRODUCER_CAP_KEY)
        if str(current) == str(cap):
            log("  producer cap: %s unchanged at %s (%s)" % (PRODUCER_CAP_KEY, cap, why))
            return
        kube.patch_configmap_data(PRODUCER_CONFIGMAP, {PRODUCER_CAP_KEY: str(cap)})
        log("  DECISION producer cap: %s %s -> %s (%s)" % (PRODUCER_CAP_KEY, current, cap, why))
    except Exception as exc:  # noqa: BLE001 - a refused patch must not stop scaling
        log("  producer cap: PATCH FAILED (%s); left at its current value" % exc)


def run_round(kube, sig, state, now, round_no=0):
    """Act on one round's signals. Every role gets exactly one line saying what
    was done and which input decided it."""
    plan = {}
    for role in ROLES:
        plan[role] = want_for(role, sig)

    log("round %d board: needs_review=%d needs_remediation=%d needs_adjudication=%d actionable=%d velocity=%s/h(%s) bp_issues=%d bp_prs=%d nh=%d stages=%s roster=%s wants=%s" % (
        round_no, sig["needs_review"], sig["needs_remediation"], sig["needs_adjudication"],
        sig["actionable"], sig["velocity"], sig["velocity_source"], sig["bp_issues"],
        sig["bp_prs"], sig["nh"], dict(sorted(sig["stage_counts"].items())),
        {r: "%d/%d busy" % (e["busy"], e["total"]) for r, e in sorted(sig["roster"].items())},
        {r: (MODE_HOLD if plan[r][2] == MODE_HOLD else plan[r][0]) for r in ROLES}))

    apply_producer_cap(kube, sig)

    scaledobjects, hpas, guard_err = read_other_scalers(kube)
    if guard_err:
        log("  OWNER GUARD UNVERIFIED: %s; %s. Grant the autoscaler get/list on scaledobjects.keda.sh and horizontalpodautoscalers.autoscaling" % (
            guard_err,
            "REFUSING to manage any Deployment this round (OWNER_GUARD_STRICT=1)" if OWNER_GUARD_STRICT
            else "managing Deployments WITHOUT checking for a second scaler"))

    # ready carries, per role whose Deployment was read this round, how many
    # replicas the cluster reports ready - the figure the fleet report sends
    # beside the want (report_fleet, hivecommons/hive#28746).
    ready = {}
    for role in ROLES:
        deployment = "clanker-%s" % role
        want, reason, mode = plan[role]
        if guard_err and OWNER_GUARD_STRICT:
            log("  %s: NOT MANAGED: ownership of %s could not be verified (%s)" % (role, deployment, guard_err))
            continue
        active, paused = competing_scalers(deployment, scaledobjects, hpas)
        if active:
            log("  %s: REFUSING to manage %s: it is also scaled by %s. One owner per Deployment: delete that scaler, or pause it with %s=\"true\", or remove %s from ROLES" % (
                role, deployment, ", ".join(active), KEDA_PAUSED_ANNOTATION, role))
            continue
        try:
            dep = kube.deployment_opt(deployment)
            if dep is None:
                if role != ROLE_ADJUDICATOR:
                    log("  %s: deployment absent; skipping role" % role)
                    continue
                if mode == MODE_HOLD:
                    log("  %s: deployment absent and round is HELD; not creating it (%s)" % (role, reason))
                    continue
                if mode == MODE_SIGNAL:
                    # Creation is the first move on the signal: the want is
                    # already the formula's answer inside the person-set band,
                    # and every later change passes through decide_signal's
                    # move rules (at most double, one at a time down).
                    kube.create_deployment(adjudicator_manifest(kube, want))
                    state["last_change"][role] = now
                    log("  DECISION %s: CREATED deployment with %d replica(s) from %s template (%s)"
                        % (role, want, ADJUDICATOR_TEMPLATE_DEPLOYMENT, reason))
                    continue
                # Creation is a scale-up from zero and passes through the same
                # rules as decide(): the utilisation gate first, then the step
                # limit - one decision (creation included) raises a Deployment
                # by at most one step, never straight to the role's ceiling.
                notes = [reason]
                want, note = apply_utilisation(role, 0, want, role_cfg(role), sig["roster"])
                if note:
                    notes.append(note)
                want, note = apply_step_limit(0, want)
                if note:
                    notes.append(note)
                kube.create_deployment(adjudicator_manifest(kube, want))
                state["last_change"][role] = now
                log("  DECISION %s: CREATED deployment with %d replica(s) from %s template (%s)"
                    % (role, want, ADJUDICATOR_TEMPLATE_DEPLOYMENT, "; ".join(notes)))
                continue
            current = int(dep["spec"].get("replicas", 0))
            ready[role] = int((dep.get("status") or {}).get("readyReplicas") or 0)
        except Exception as exc:  # noqa: BLE001
            log("  %s: deployment unreadable (%s); skipping role" % (role, exc))
            continue

        previous = (state["last_change"].get(role), state["down_streak"].get(role, 0))
        if plan[role][2] == MODE_SIGNAL:
            action, target, line = decide_signal(role, current, plan[role], sig, state, now)
        else:
            action, target, line = decide(role, current, plan[role], sig["roster"], state, now)
        if paused:
            line += " [paused, not an owner: %s]" % ", ".join(paused)
        if action in (ACTION_UP, ACTION_DOWN):
            try:
                kube.set_replicas(deployment, target)
            except Exception as exc:  # noqa: BLE001 - a refused patch is not a change
                if previous[0] is None:
                    state["last_change"].pop(role, None)
                else:
                    state["last_change"][role] = previous[0]
                state["down_streak"][role] = previous[1]
                log("  %s: PATCH FAILED (%s); replicas left at %d. Wanted: %s" % (role, exc, current, line.strip()))
                continue
        log(line)

    report_fleet(plan, ready)


def main():
    if not HIVE_URL or not TOKEN:
        log("FATAL: HIVE_URL and HIVE_REVIEWER_TOKEN must be set")
        sys.exit(1)
    beat()
    kube = Kube()
    log("starting: hive=%s roles=%s poll=%ds namespace=%s bp_high=%d merge_target=%d producer_caps=%d/%d shared_ci=%s" % (
        HIVE_URL, ROLES, POLL, kube.namespace, BP_HIGH_THRESHOLD, MERGE_TARGET_PER_HR,
        PRODUCER_CAP_LOW, PRODUCER_CAP_HIGH, sorted(SHARED_CI_CHECKS)))
    log("rules: step=+max(%d, %d%%) per decision; utilisation roles=%s up>=%s (or idle<=%d) down<%s target=%s; lane bound=max(%d, %sx board) ceiling %d; stale status>%ds lane>%ds; owner guard strict=%s" % (
        SCALE_UP_MAX_STEP_REPLICAS, SCALE_UP_MAX_STEP_PERCENT, sorted(UTILISATION_ROLES),
        UTIL_SCALE_UP_MIN_BUSY_FRACTION, UTIL_SCALE_UP_IDLE_SLACK, UTIL_SCALE_DOWN_BELOW_BUSY_FRACTION, UTIL_TARGET_BUSY_FRACTION,
        LANE_OFFERABLE_BOARD_SLACK, LANE_OFFERABLE_BOARD_FACTOR, LANE_OFFERABLE_SANE_MAX,
        STATUS_STALE_SECONDS, LANE_STALE_SECONDS, OWNER_GUARD_STRICT))

    state = new_state()
    round_no = 0

    while True:
        round_no += 1
        try:
            sig = sense()
        except Exception as exc:  # noqa: BLE001
            log("round %d BOARD UNREADABLE (%s); replicas and producer cap left unchanged, not scaling on a bad read" % (round_no, exc))
            time.sleep(POLL)
            continue

        run_round(kube, sig, state, time.time(), round_no)
        time.sleep(POLL)


if __name__ == "__main__":
    if sys.argv[1:] == ["--liveness"]:
        sys.exit(0 if alive() else 1)
    main()
