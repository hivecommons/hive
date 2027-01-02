# Clanker autoscaler

The clanker autoscaler is a small, stdlib-only Python process that sizes a
fleet of ClankeR worker Deployments (`clanker-scanner`, `clanker-reviewer`,
`clanker-architect`, ...) to the work the hive can actually hand out. It runs
as one pod next to the workers and talks to two things: the hive's HTTP API
(it reads the board, and reports the fleet's health) and the Kubernetes API
of its own namespace.

| What | Where |
|---|---|
| Script | [`src/deploy/clanker-autoscaler/autoscaler.py`](../deploy/clanker-autoscaler/autoscaler.py) |
| Manifests (Kustomize base) | [`src/deploy/clanker-autoscaler/`](../deploy/clanker-autoscaler/) |
| Tests | `src/deploy/test_clanker_autoscaler.py`, run by `src/deploy/test_clanker_autoscaler.sh` |

For what a ClankeR role is and how a worker claims work from a lane, see
[Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md). This
autoscaler is separate from the hive's own in-process reviewer and scanner
autoscale (`reviewerAutoscale` / `scannerAutoscale` in `/api/status`), which
sizes the hive's managed agents, not ClankeR Deployments.

## The single-owner rule

**A Deployment has exactly one scaler.** For every role listed in `ROLES`, that
scaler is the clanker autoscaler. Do not also point a KEDA `ScaledObject` or a
`HorizontalPodAutoscaler` at a `clanker-<role>` Deployment the autoscaler
manages.

Two owners do not average out, they fight. On a live fleet a KEDA
`ScaledObject` with `maxReplicaCount: 20` and this autoscaler both owned the
scanner and reviewer Deployments: the autoscaler logged
`DECISION scanner: scale UP 20 -> 81` round after round while the Deployment
stayed at 20, and when it raised reviewers from 20 to 30 the extra pods were
removed about two minutes later (#26122).

The rule is enforced in three places:

1. **The shipped manifests carry no second scaler.** The Kustomize base has no
   `ScaledObject` and no `HorizontalPodAutoscaler`, and the contract test fails
   if one is added there.
2. **The autoscaler refuses.** Every round it lists the namespace's
   `ScaledObject`s and `HorizontalPodAutoscaler`s. A Deployment that an active
   one targets is not read, not patched and not created that round, and the
   role's line says who the other owner is:

   ```text
   scanner: REFUSING to manage clanker-scanner: it is also scaled by ScaledObject/clanker-scanner (min 1, max 20). One owner per Deployment: delete that scaler, or pause it with autoscaling.keda.sh/paused="true", or remove scanner from ROLES
   ```

   A `ScaledObject` annotated `autoscaling.keda.sh/paused: "true"` is not an
   owner (KEDA stops scaling and removes its HPA); the role's line then ends
   with `[paused, not an owner: ScaledObject/...]`. A `paused-replicas` pin is
   still an owner, because KEDA enforces that count.
3. **The Role grants the read.** `get` and `list` on `scaledobjects.keda.sh`
   and `horizontalpodautoscalers.autoscaling`, nothing more: the autoscaler
   never edits, pauses or deletes another scaler. A cluster without KEDA
   answers 404 for the first list, which means "no ScaledObjects".

If the lists cannot be read (an older Role without those rules), the
autoscaler says so every round with `OWNER GUARD UNVERIFIED` and, by default,
carries on. Set `OWNER_GUARD_STRICT` to `1` to make it manage nothing it cannot
verify.

To hand a role back to KEDA instead, remove it from `ROLES` first. The choice
is either/or per Deployment.

## How a round decides

Every `POLL_INTERVAL_SECONDS` the autoscaler reads `GET /api/stage-tracker`
(the board), `GET /api/status` (snapshot timestamp and the `clankerAgents`
roster) and one `GET /api/contribute/role-work?role=<role>` lane listing per
role. A round whose board read fails is skipped entirely. An empty board is a
valid read — zero items is zero demand, and pools sink to their floors — while
a reply with no items list at all (the hive still initializing) is a bad read
and skips the round.

### 1. Demand

The wanted size of every role's pool is

```text
want = busy + ceil(lane offerable_total / <ROLE>_ITEMS_PER_REPLICA)
```

clamped to `[max(<ROLE>_MIN, MIN_REPLICAS), <ROLE>_MAX]` (for reviewer the
divisor is `REVIEWER_PRS_PER_REPLICA`).

**`busy` is the role's workers holding at least one active item** on the
`/api/status` `clankerAgents` roster — the same figure the utilisation rule
below counts. An item in flight is withheld from the lane, so a lane-only want
shrinks the pool under the work it is doing: the scanner lane once held 28
items of which 3 were on offer, 20+ workers held claims, and the pool was
asked for 1 to 3 scanners, holding its size only after a minimum of 26 was
set by hand
([#26731](https://github.com/hivecommons/hive/issues/26731)). With the busy
term a scale-down removes idle workers first and never goes below the workers
mid-item; a hand-set minimum is no longer needed to keep a pool at the size
of its work. A role with no roster rows has unknown utilisation and counts 0
busy, sizing on its lane alone. The roster is role-wide, so the busy term
counts workers of the role wherever they run, bounded by the role's max.

For reviewer and scanner the lane is the demand figure for the offered share:
it counts what waits for a worker right now. The same is true
of every other role's lane: the depth sized on is the lane's `offerable_total`
less the listed items a worker already holds, never the raw `total`, which also
counts withheld rows no worker can claim. The total is specific to the
authenticated scaler identity. Close-only issues count only when that identity
has verified issue-close permission in their repositories. For
reviewer and scanner, with `LANE_STAGE_TAKE_MAX=1` (the script default), a board that shows more waiting
work than the lane offers widens the figure to the larger of the two; the
shipped ConfigMap sets `0`, sizing on the lane alone. Either way the board
never replaces a lane that could not be read. A refused lane sizes the pool
at its busy workers (0 busy means the floor): no new work is measurable, but
workers holding live claims are not removed mid-item.

The adjudicator is sized on the hive's own signal,
`GET /api/adjudicator/track-record` ([#28822](https://github.com/hivecommons/hive/issues/28822)):
the count follows the work instead of a fixed ceiling. The endpoint's `lane`
object says how many items wait for a recommendation (`waiting`), how long the
oldest of them has waited (`oldest_wait_s`), the target wait a person set on
the hive (`target_wait_s`), the median length of a turn (`turn_s`) and how many
turns are running now (`working`). From it:

- **Wanted workers** `ceil(waiting x turn_s / target_wait_s)`, and at least one
  more than the current count while the oldest item is over the target.
- **Up** at most doubles the pool, once every `ADJUDICATOR_UP_COOLDOWN_S`.
- **Down** one replica at a time, only after `ADJUDICATOR_DOWN_IDLE_S` with
  nothing waiting, and never below the turns running now.
- **Floor and ceiling** stay `ADJUDICATOR_MIN` and `ADJUDICATOR_MAX`, set by a
  person; the ceiling is a cost limit. The count moves by itself inside the
  band, and a change to the band, the target or the move rules is never
  automatic.

Every change is logged with from, to and the numbers behind it. When the
signal cannot be read the count does not change, in either direction; a hive
that predates the endpoint (HTTP 404/410) instead keeps the lane sizing below.
When the answer says the hive's adjudicator self-tuning switch is off
(`self_tuning: "off"`, the `hub.adjudicator_self_tuning` switch of
[#28821](https://github.com/hivecommons/hive/issues/28821)), the count is held
where it is. A signal that predates `turn_s` or `working` falls back to
`ADJUDICATOR_TURN_S` and the roster's busy count for them.

Before that signal exists, the adjudicator is sized on its adjudication lane
alone (`GET /api/contribute/role-work?role=adjudicator`). This needs a hive
that serves a lane of kind `adjudication_queue`, which
[#26217](https://github.com/hivecommons/hive/pull/26217) adds. Until such a
hive is deployed, the pool stays at its floor (`ADJUDICATOR_MIN`) and never
scales. That lane lists the
hive-authored pull requests the hive escalated that carry no adjudicator
verdict yet and that the hive's own in-pod adjudicator is not holding; a pull
request a fixing lane, a relay, the hive's own fixer or a reviewer holds is
withheld from the offer and the count, so the pool does not size on work
another worker already has. The lane also reads the level in force for each
repository (`project.repo_policies[].acmm_level`,
[#28677](https://github.com/hivecommons/hive/issues/28677)): a repo policy
holding one below the level the adjudication lane requires keeps its
needs-human queue for people, so its escalated pull requests are filtered out
of the offer and the count alike, and a lane whose only escalations sit in
such repositories offers nothing. The
board's count of rows that mention adjudication is printed on the adjudicator's
line, marked `seen but not used`, and never sizes the pool, not even with
`LANE_STAGE_TAKE_MAX=1`: it is a substring match on board text, so it also
counts pull requests already handed to a person or already ruled on, which no
worker can claim. A lane that is dormant (the hive runs below the level the
adjudication lane requires) answers with nothing on offer and a reason; the
pool sits at its floor and the line repeats the hive's reason after
`hive says:`. A hive that predates the adjudication lane answers the same
request with its review queue (the listing's `lane` is not
`adjudication_queue`); that depth is the reviewer pool's work, so the
autoscaler says so, treats it as no measurable demand and leaves the pool at
its floor. `ADJUDICATOR_MIN` and `ADJUDICATOR_MAX` bound the pool exactly as
the scanner and reviewer bands do.

### 2. Hold on a bad read

A role is **held** at its current size, with no scale-up and no scale-down,
when the autoscaler cannot trust what it read:

| Condition | Held |
|---|---|
| `/api/status` unreadable (timeout, 5xx, any error) | every role |
| `/api/status` `timestamp` older than `STATUS_STALE_SECONDS` | every role |
| the role's lane listing fails, times out or answers 5xx | that role |
| the adjudicator's track record fails, times out, answers 5xx or carries no usable `lane` object | the adjudicator (the count does not change; a hive that answers 404/410 has no such endpoint and keeps the lane sizing instead) |
| the lane's `generated_at` is older than `LANE_STALE_SECONDS` | that role |
| the lane's `offerable_total` is implausible for the board | that role |

The stage-tracker counts are still logged on a held round, marked
`seen but not used` — on the role's own line for scanner, reviewer and
adjudicator, on the round summary for every other role. They are never used to size a role. A
backlog that the hive cannot serve is not a reason to add workers: the old
behaviour (fall back to raw board counts and scale) added workers against a
stalled hive.

A lane the hive *refuses* for a role is not a bad read. That role has no
measurable demand and sits at its floor. The hive's role-work endpoint
answers **HTTP 409 Conflict** for a role it has no lane for (unconfigured,
disabled, or a role whose lane is `none`, such as `brainstorm` or
`supervisor`), and 400, 403 or 404 for the other refusals, so all four are
"no demand". A role whose work is a turn (`strategist`, `redteam`, `dedupe`) is
no longer among them: its lane is the cadence lane, which answers 200 with
`offerable_total` 0 or 1 — one while the governor's cadence for the role (or,
for a role the governor paces with nothing, the lane's own one-hour minimum)
allows a turn to start — so the pool sizes at `busy + 1` while a turn is due
and sinks to its busy workers (its floor when none are mid-item) while the
cadence holds it; see [the cadence
lane](clanker-hive-agent-roles.md#the-cadence-lane-a-producer-turn-as-one-lane-item).
A
refused lane is also never widened by `LANE_STAGE_TAKE_MAX`: the stage-tracker
count is printed on the refused line, marked `seen but not used`, because
workers of a role the hive will not serve a lane for can never claim it.

**Items a worker already holds are not counted twice.** The reviewer lane keeps
a claimed head in its listing, and in `offerable_total`, so the holder can renew
it. The autoscaler subtracts items with a live claim, because their holders are
already counted as busy workers. It reads up to 200 lane items, the largest page
the hive serves; claims beyond that are not subtracted. The reviewer's log line
names the difference, for example `4 more offered but already claimed`, and why
the lane holds the other heads back, for example
`lane withholds review_checks_running=8, review_settled=3`. The board's review-pending count is printed and
not used: it includes heads whose checks still run and heads that are already
reviewed, and no worker can claim those.

**The lane sanity bound is relative to the board.** An `offerable_total` is
valid from 0 up to

```text
min(LANE_OFFERABLE_SANE_MAX, max(LANE_OFFERABLE_BOARD_SLACK, LANE_OFFERABLE_BOARD_FACTOR x items on the stage-tracker))
```

A lane cannot plausibly offer more than a small multiple of the items the
board lists, so 285 offerable items on a board of 455 is a real backlog (the
bound there is 1365), while 50000 is rejected. The bound used to be a fixed
200, which rejected exactly that real backlog.

### 3. Utilisation

For the roles in `UTILISATION_ROLES`, the autoscaler counts the role's rows in
the `/api/status` `clankerAgents` roster, across every transport (`relay` and
`external`). Each worker counts in its reported role. A scanner fixing a pull
request counts as a scanner. `total` counts the rows the hub would accept.
`busy` counts workers with items and a state that indicates active work.
The hive can retain finished items for display on `idle`, `claiming` or
`connecting` rows. Those rows count only toward `total`. On older hives
without a worker state, the autoscaler uses the presence of items.

- **No scale-up while workers are idle.** If `busy / total` is below
  `UTIL_SCALE_UP_MIN_BUSY_FRACTION`, a wanted scale-up is blocked. Idle workers
  next to offered work mean more workers would not move more work. Up to
  `UTIL_SCALE_UP_IDLE_SLACK` idle workers never block a scale-up: in a pool of
  a few, one worker between two polls is already below the fraction, and the
  pool would stay small while work waits.
- **Idle capacity is scaled down.** If `busy / total` is below
  `UTIL_SCALE_DOWN_BELOW_BUSY_FRACTION`, the target becomes
  `ceil(current x busy / total / UTIL_TARGET_BUSY_FRACTION)` when that is
  lower. The down-streak and down-cooldown below still apply, so it takes
  `DOWN_STREAK_ROUNDS` consecutive rounds before anything is removed.
- **Scale-down protects busy workers.** The lower bound is the larger of
  `busy` and `ceil(current x busy / total)`, capped at the current size and
  the configured maximum. With four busy scanners in a five-pod Deployment
  and six extra idle relays, the 75 percent target gives three pods. The
  autoscaler keeps four because all four busy scanners could be in that
  Deployment.
- A role with no roster rows has unknown utilisation. The line says so and the
  role is not gated. The gate never holds a role below its floor.

The roster is role-wide: it includes workers of that role that are not pods of
the managed Deployment (a second Deployment, a contributor's own machine). The
fractions are applied to the Deployment's own replica count.

Measured examples: 17 of 35 scanners busy with 200 items on offer is 49
percent, so nothing is added and the target drops to 23; 16 of 20 reviewers
busy with 41 on offer is 80 percent, so nothing is added and nothing is
removed.

### 4. Bounded steps

One decision raises a Deployment by at most

```text
max(SCALE_UP_MAX_STEP_REPLICAS, ceil(current x SCALE_UP_MAX_STEP_PERCENT / 100))
```

With the defaults a pool of 20 grows to at most 25 in one decision, then 32,
then 40, each separated by `COOLDOWN_UP_SECONDS`. A single 20 to 100 jump is
no longer possible. Creating the `clanker-adjudicator` Deployment counts as a
scale-up from zero and passes through the same gates (utilisation, then the
step limit): it is created with at most one step of replicas, never straight
to the role's ceiling, and later rounds scale it like any other Deployment.

### 5. Hysteresis

- A scale-up happens at most once per `COOLDOWN_UP_SECONDS` per Deployment.
- A scale-down needs the target to be lower for `DOWN_STREAK_ROUNDS`
  consecutive rounds and `COOLDOWN_DOWN_SECONDS` since the last change the
  autoscaler made to that Deployment. Consecutive means consecutive: a round
  whose target is higher, even one held back by the up-cooldown, restarts the
  count.

### Reading the log

One summary line per round carries the board figures, the roster and every
role's want. Then each role gets exactly one line that names the input it used,
including the busy workers, the wanted size and the band it is held in:

```text
DECISION scanner: scale UP 20 -> 25 (lane offerable_total=285 /1 per replica; stage-tracker (actionable=247 + needs_remediation=43)=290; took 285; busy=20; want=100; min=1; max=100; utilisation: 20 of 20 scanner workers busy (external 10/10, relay 10/10); step-limited from 100: at most +5 per decision (larger of +4 replicas and +25%))
scanner: 35 -> 23 HELD by down-streak (1/2 rounds; lane offerable_total=200 /1 per replica; ...; busy=17; want=100; min=1; max=100; scale-up to 100 BLOCKED by utilisation: 17 of 35 scanner workers busy (...), 49% < 85% needed to add workers; idle capacity: ..., 49% < 50%, sized for 75% busy -> 23)
scanner: 26 -> 23 HELD by down-streak (1/2 rounds; lane offerable_total=3 /1 per replica; ...; took 3; busy=20; want=23; min=1; max=100; utilisation: 20 of 26 scanner workers busy (...))
scanner: 20 -> 20 HELD: no scale-up and no scale-down (lane scanner unavailable (listing timeout (timed out)); stage-tracker (actionable=247 + needs_remediation=43)=290 seen but not used)
```

## Liveness

A round that fails is logged, but a round that hangs (for example in DNS
resolution, which no request timeout covers) would leave the pod `Running`
while the pools stop following demand. The script therefore touches
`/tmp/autoscaler-heartbeat` at start and after every finished hive or
Kubernetes request, and the Deployment's `livenessProbe` runs
`autoscaler.py --liveness`, which fails once that file is older than three
times `POLL_INTERVAL_SECONDS`, and never less than 270 seconds. Beating per
request rather than per round keeps a slow hive, whose rounds can take several
minutes, from being mistaken for a hang. The kubelet then restarts the
container (the cooldowns and down-streaks, held in memory, start over).

With the opt-in
[monitoring component](../deploy/kustomize/components/monitoring/README.md#hiveclankerautoscalerrestarting),
`HiveClankerAutoscalerRestarting` alerts on those restarts and on a
crash-loop.

## Reporting the fleet's health

The hive cannot know how many workers there should be, or what the cluster
did to the ones that vanished — it never reaches into a cluster. The
autoscaler can, so every round, after the scaling decisions, it reports what
it knows to `POST /api/contribute/worker-fleet-report`
([#28746](https://github.com/hivecommons/hive/issues/28746)):

```json
{"roles": [{"role": "reviewer", "wanted": 8, "ready": 6}],
 "ttl_s": 600}
```

Per managed role whose Deployment was read that round: `wanted` (the demand
figure the round computed) and `ready` (the Deployment's `readyReplicas`).
Eviction reasons are not reported yet — the autoscaler has no pod read, and
the report carries only what its sender knows, so the Flow panel's health
line simply says nothing about them.

The report is display only: it feeds the Flow panel's worker health line
(`GET /api/flow-worker-health`), never a scaling decision, a lane claim or a
relay. It replaces the previous report whole and lives under its TTL
(`max(600, 3 × POLL_INTERVAL_SECONDS)`), so an autoscaler that stopped
reporting is dropped instead of being quoted. Each reported role passes the
same gate a worker presence heartbeat for that role passes — the token's
login must be the hive owner (`dashboard.authorized_users`) or hold a
`hub.clanker_agent_grants` entry for the role. Rows the login may not report
are dropped and named in the response's `dropped_roles`; a login that may
report nothing is refused outright. A refused or failed report is logged
once per distinct message and retried next round; it never stops the
scaling.

## Knobs

All knobs are environment variables. Most are shipped in the
`clanker-autoscaler-config` ConfigMap
([`config.yaml`](../deploy/clanker-autoscaler/config.yaml)); the exceptions
(`MIN_REPLICAS`, `PRODUCER_CONFIGMAP`, `ADJUDICATOR_TEMPLATE_DEPLOYMENT`) are
documented with their defaults and set only in an overlay. They are read at
start: restart the Deployment after changing one.

### Connection and scope

| Knob | Default | Meaning |
|---|---|---|
| `HIVE_URL` | none, required | Base URL of the hive. |
| `HIVE_REVIEWER_TOKEN` | none, required | Read-only token for the hive API. Comes from a Secret, never the ConfigMap. |
| `ROLES` | `scanner,reviewer,adjudicator` | Roles to manage; each maps to Deployment `clanker-<role>`. A role not listed is never touched. The shipped ConfigMap sets `scanner,architect,ci-maintainer,reviewer,adjudicator`. |
| `POLL_INTERVAL_SECONDS` | `90` | Seconds between rounds. |
| `MIN_REPLICAS` | `1` | Hard floor for every managed role, whatever its `_MIN` says. |

### Per-role bands

| Knob | Default | Meaning |
|---|---|---|
| `SCANNER_MAX` | `24` | Scanner ceiling. |
| `REVIEWER_MAX` | `24` | Reviewer ceiling. |
| `<ROLE>_MAX` | `12` | Ceiling for any other role (`ADJUDICATOR_MAX`, `ARCHITECT_MAX`, `CI_MAINTAINER_MAX`, ...). Hyphens in the role name become underscores. |
| `<ROLE>_MIN` | `1` | Floor for the role (`SCANNER_MIN`, `REVIEWER_MIN`, `ADJUDICATOR_MIN`, `ARCHITECT_MIN`, `CI_MAINTAINER_MIN`). |
| `<ROLE>_ITEMS_PER_REPLICA` | `3` | Items one replica is sized for (`SCANNER_ITEMS_PER_REPLICA`, `ARCHITECT_ITEMS_PER_REPLICA`, `CI_MAINTAINER_ITEMS_PER_REPLICA`). The shipped ConfigMap sets `SCANNER_ITEMS_PER_REPLICA=1`. |
| `ADJUDICATOR_ITEMS_PER_REPLICA` | `1` | The same, for adjudicator. A farm adjudicator holds one claim and delivers one verdict per turn, so one replica is sized for one offerable pull request. (3 was the in-pod adjudicator's per-kick cap, which does not apply to a farm worker.) |
| `REVIEWER_PRS_PER_REPLICA` | `2` | The same, for reviewer. The shipped ConfigMap sets `1`. |
| `REVIEWER_FLOOR` | `1` | Reviewers kept while work waits and the merge rate is behind `MERGE_TARGET_PER_HR`. |
| `ADJUDICATOR_TEMPLATE_DEPLOYMENT` | `clanker-reviewer` | Deployment whose pod template `clanker-adjudicator` is created from when it does not exist. |
| `ADJUDICATOR_FARM_ROLE` | `adjudicator` | Role the created adjudicator pods run (their `HIVE_REVIEWER_FARM_ROLE`). Keep it `adjudicator`: with `reviewer`, a Deployment labelled adjudicator runs plain review turns, so nothing is adjudicated and the pool competes with the reviewer pool. It is read only when the Deployment is created; an existing Deployment keeps the value it was created with until an operator changes it. |
| `ADJUDICATOR_TARGET_WAIT_S` | `300` | Fallback for the signal's `target_wait_s` (how soon the oldest waiting item should have a recommendation) when the hive's answer does not carry it. The target itself is a person's setting on the hive; the autoscaler never changes it. |
| `ADJUDICATOR_TURN_S` | `300` | Fallback for the signal's `turn_s` (median length of a turn) when the hive's answer does not carry it. |
| `ADJUDICATOR_UP_COOLDOWN_S` | `120` | How often an up on the signal may happen: at most once per this many seconds, and at most doubling the pool each time. |
| `ADJUDICATOR_DOWN_IDLE_S` | `600` | How long the signal must show nothing waiting before a down may happen, and how often a down may happen: one replica at a time. |

**Why 24 and 24.** Both ceilings used to be set to 100. The most work the hive
was observed handing out at once was 17 busy scanners (of 35 connected, with
200 items on offer) and 17 busy reviewers (of 33). A ceiling of 100 is not
capacity the hive has ever used, it is only the distance a bad decision can
travel. 24 is about 1.4 times the measured peak: room to grow past it, close
enough that a wrong decision is cheap. With the utilisation gate the ceiling is
rarely the binding limit; raise it when the log shows a pool at its ceiling
and at least 85 percent busy for a sustained period. The shipped
`ADJUDICATOR_MAX` is 6 for the same reason.

### Hold on a bad read

| Knob | Default | Meaning |
|---|---|---|
| `LANE_OFFERABLE_BOARD_FACTOR` | `3.0` | A lane may offer up to this multiple of the board's item count. |
| `LANE_OFFERABLE_BOARD_SLACK` | `200` | Lower limit of that bound, so a small board does not reject a modest lane. |
| `LANE_OFFERABLE_SANE_MAX` | `10000` | Absolute ceiling of the bound. No longer the bound itself. |
| `STATUS_STALE_SECONDS` | `1800` | A `/api/status` snapshot older than this holds every role. `0` disables the check. The hive republishes its snapshot every governor cycle and a healthy one has been seen up to ten minutes old, so the default sits well above that. |
| `LANE_STALE_SECONDS` | `1800` | A lane listing older than this holds that role. `0` disables the check. |
| `LANE_STAGE_TAKE_MAX` | `1` | `1`: when the lane was read and the board shows more waiting work than the lane offers, size on the larger. `0`: size on the lane alone (the shipped ConfigMap sets `0`). Never replaces a lane that could not be read, and never widens one the hive refused. |

### Utilisation

| Knob | Default | Meaning |
|---|---|---|
| `UTILISATION_ROLES` | `scanner,reviewer` | Roles the utilisation rule applies to. Empty disables it. `adjudicator` is not in the default: its pool is small and its workers poll between turns, so one idle worker would block every scale-up; add it once the roster shows adjudicator workers holding items. |
| `UTIL_SCALE_UP_MIN_BUSY_FRACTION` | `0.85` | Scale up only when at least this fraction of the role's workers is busy. |
| `UTIL_SCALE_UP_IDLE_SLACK` | `1` | This many idle workers never block a scale-up, whatever the fraction. `0` leaves the fraction alone to decide. |
| `UTIL_SCALE_DOWN_BELOW_BUSY_FRACTION` | `0.5` | Below this busy fraction, idle capacity is scaled down. |
| `UTIL_TARGET_BUSY_FRACTION` | `0.75` | Busy fraction the pool is sized for when idle capacity is removed. |

A worker between two items is briefly idle, so a healthy, fully loaded pool
reads a little under 100 percent. 0.85 leaves room for that; 0.5 with a target
of 0.75 removes capacity only when at least half the pool has nothing to do,
and stops well short of the busy workers.

### Steps and hysteresis

| Knob | Default | Meaning |
|---|---|---|
| `SCALE_UP_MAX_STEP_REPLICAS` | `4` | Most replicas one decision adds, as a count. |
| `SCALE_UP_MAX_STEP_PERCENT` | `25` | Most replicas one decision adds, as a percentage of the current size. The larger of the two applies. |
| `COOLDOWN_UP_SECONDS` | `180` | Minimum seconds between scale-ups of one Deployment. |
| `COOLDOWN_DOWN_SECONDS` | `600` | Minimum seconds since the last change before a scale-down. |
| `DOWN_STREAK_ROUNDS` | `2` | Consecutive rounds the target must be lower before a scale-down. |

### Single owner

| Knob | Default | Meaning |
|---|---|---|
| `OWNER_GUARD_STRICT` | `0` | `1`: when the ScaledObject or HPA list cannot be read, manage nothing that round. `0`: log `OWNER GUARD UNVERIFIED` and carry on. |

### Producer gating

The autoscaler also republishes `HIVE_PRODUCER_MAX_ISSUES` in the
`clanker-producer-config` ConfigMap, so issue production follows the merge
rate. Only producer CronJobs that read that ConfigMap follow the republished
cap: the CronJobs `bin/clanker-worker-k8s.sh` emits `envFrom` their own
`clanker-<role>-config` ConfigMap, which carries the role's required
`HIVE_URL` and `HIVE_PRODUCER_ROLE` (and the optional fallback
`HIVE_PRODUCER_REPOS`, [#28769](https://github.com/hivecommons/hive/issues/28769))
— do not replace that reference (the producer entry point exits without the
required settings). To
let the autoscaler pace such a CronJob, add `clanker-producer-config` as a
second `envFrom` entry after the role's own: the later source wins, so only
`HIVE_PRODUCER_MAX_ISSUES` is overridden. Create that ConfigMap yourself (or
mark the added reference `optional: true`); the generator does not emit it.

| Knob | Default | Meaning |
|---|---|---|
| `PRODUCER_CONFIGMAP` | `clanker-producer-config` | ConfigMap carrying the producer cap. The shipped Role is scoped to this name; another name needs the Role widened to match. |
| `BP_HIGH_THRESHOLD` | `40` | Open-issue count above which producers are throttled when the merge rate is behind. The shipped ConfigMap sets `80`. |
| `MERGE_TARGET_PER_HR` | `20` | Merge-rate target. The shipped ConfigMap sets `30`. |
| `WORKABLE_HIGH_THRESHOLD` | `0` | Used in place of `BP_HIGH_THRESHOLD` while the hive weighs repositories: the issues agents can work on, above which producers are throttled when the merge rate is behind. `0` means three hours of merges at `MERGE_TARGET_PER_HR`. |
| `PRODUCER_CAP_LOW` | `1` | Cap applied when throttling. The shipped ConfigMap sets `3`. |
| `PRODUCER_CAP_HIGH` | `2` | Cap restored when the merge rate meets the target and the backlog is below the threshold. The shipped ConfigMap sets `4`. |
| `SHARED_CI_CHECKS` | `coverage,mutation,native-queue-policy,dco,shared-ci` | Check names owned by shared CI: a row whose only failure is one of these is not remediation work. The shipped ConfigMap sets the same list without `shared-ci`. |

**While the hive weighs repositories** ([#28991](https://github.com/hivecommons/hive/issues/28991)). With [`governor.producer_repo_weighting`](agent-configuration.md) on, the autoscaler reads `GET /api/producers/repo-weights` and counts only the issues agents can work on, in the repositories with room. Issues that are held, blocked, parked or covered by a change that is already open do not count, because slowing the producers does nothing about them. The count is compared with `WORKABLE_HIGH_THRESHOLD`. Under it the cap is restored at once, without waiting for the merge target. When no repository has room the cap stays at `PRODUCER_CAP_LOW`. With the setting off, or on a hive without the count, the rule above is unchanged.

**Standing back when the hive states the cap** ([#28748](https://github.com/hivecommons/hive/issues/28748)). While the hive states its own per-turn issue cap (`governor.producer_max_issues`, with or without per-role overrides) — published as `producerMaxIssues` / `producerMaxIssuesByRole` in the `governor` block of `/api/status`, which every round already reads — the autoscaler leaves `HIVE_PRODUCER_MAX_ISSUES` alone and says so in its log (`producer cap: the hive states producer_max_issues …; leaving HIVE_PRODUCER_MAX_ISSUES alone`), so two controllers never steer the same knob. The workers then read the hive's number from the `producer-allowed` answer and file under the lower of it and their own. A hive without the field (older than #28748) publishes nothing, which reads as "the hive states no number" and changes nothing. When `/api/status` itself is unreadable, the autoscaler cannot tell whether the hive states a cap, so it holds `HIVE_PRODUCER_MAX_ISSUES` at its current value for that round rather than patch it on a bad read.

## Deploying

```bash
kubectl apply -k src/deploy/clanker-autoscaler
kubectl -n hive-clankers rollout restart deployment/clanker-autoscaler
```

The base sets namespace `hive-clankers` and expects a Secret `clanker-secrets`
with key `reviewer-token` there. The `clanker-<role>` Deployments it sizes come
from the one worker manifest template,
`HIVE_URL=... bin/clanker-worker-k8s.sh <role>` (see
[Deploy and scale ClankeRs as hive agents](clanker-deploy-and-scale.md#on-kubernetes)),
which emits exactly these names, labels and Secret mounts.
`config.yaml` carries a placeholder
`HIVE_URL`: patch it in an overlay, or apply `rbac.yaml` and the generated
script ConfigMap and keep your own `clanker-autoscaler-config`. The script is
mounted from a ConfigMap generated from `autoscaler.py` under a stable name, so
a new script needs the rollout restart to take effect.

Before the first apply on a fleet that already has KEDA `ScaledObject`s for
managed roles, delete them (or leave them paused). The autoscaler will name any
that are still active.

## Tests

```bash
bash src/deploy/test_clanker_autoscaler.sh
```

No cluster and no network: the hive and the Kubernetes API are fakes. One test
class per rule (single owner, lane sanity bound, hold on a bad read, bounded
steps, utilisation, busy workers as demand, shipped defaults, decision lines,
fresh service-account
token, liveness heartbeat), with the log lines and figures from #26122 and #26731 as fixtures. The
same run
asserts that every knob the script reads and every key in `config.yaml` is
documented on this page.
