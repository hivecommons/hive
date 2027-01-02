# Native-outage verification drill — runbook

The 2027-01-01 Anthropic spend exhaustion
([#29504](https://github.com/hivecommons/hive/issues/29504)) showed the hive
holding clanker PR creation at native cadence while the native fleet's brain
lanes died quietly: review verdicts fell to operator-dispatched sessions,
fresh PR→merge conversion dropped from 95% to 68%, and 24 window-created PRs
sat open at the end. The parity work that followed routes every one of the
five gaps — verdict production, kick failover, the reviewer autoscale
ceiling, CI repair and adjudication — but none of it was verified against a
real outage shape. This runbook is the controlled drill the issue asks for:
degrade the native lanes for one hour with the clanker fleet connected, and
measure the same funnel the outage audit measured, without waiting for the
next spend exhaustion to find out whether the failover actually fires.

The drill is safe to run on a live hive — it changes no repository content
by itself — but it does remove native capacity for an hour, so run it when
an hour of clanker-only throughput is acceptable, and announce it on the
operator channel first so nobody debugs the "outage" mid-drill.

## 1. Pre-flight

**Standby blocks on every lane the drill covers.** Each drilled lane needs
its [`standby:` block](agent-configuration.md#standby-contributors-standby)
on, with the two failover switches and a nonzero cap:

```yaml
agents:
  reviewer:
    standby:
      enabled: true
      failover_on_degraded: true   # the degraded lane's queue is offered
      kick_failover: true          # work behind a withheld/undeliverable kick is offered
      auto_dispatch: true          # the governor cycle is the trigger
      min_model_capability: T2     # your floor; see the standby design record
      daily_cap_per_contributor: 20
```

`standby.enabled: true` with nobody approvable fails the config load, so a
green boot is itself the check that the approval side
(`hub.standby_contributors` or `hub.clanker_agent_grants`) is in place.
Reviewer, CI-maintainer and adjudication failover run through their direct
role-work lanes, which do not read the cap — but leave it nonzero anyway so
issue-shaped work on the same lane is not silently parked.

**The clanker fleet connected and idle.** The drill measures failover, not
dispatch: clankers of the drilled roles must be connected to the contribute
hub (the Governor board's lane-health tile shows the native/clanker split)
before the degrade, or the drill measures an empty standby pool and proves
nothing. `GET /api/status` → `laneHealth` rows name each lane's state,
reason and failover marker.

**The reviewer autoscale ceiling.** The outage's third gap was
`review.reviewers.autoscale.max` stuck at 1 after a dashboard overlay
overwrote the seed. Before degrading, read
`GET /api/status` → `reviewerAutoscale` and confirm `max` is at least 2;
if it is not, raise it in `hive.yaml` and reload — a drill behind a
ceiling of 1 fails for a reason the outage already taught.

**A dashboard token** for the readouts below
([`HIVE_DASHBOARD_TOKEN`](env-vars.md#generating-and-rotating-hive_dashboard_token)
or `dashboard.auth_token`).

## 2. Capture the baseline

With the native fleet alive and healthy, capture the funnel over the same
window the drill will use:

```bash
curl -s -H "Authorization: Bearer $HIVE_DASHBOARD_TOKEN" \
  "http://<dashboard>/api/drill/funnel?window=1h" | tee drill-baseline.json
curl -s -H "Authorization: Bearer $HIVE_DASHBOARD_TOKEN" \
  "http://<dashboard>/api/pr-throughput?hours=1" | tee drill-baseline-throughput.json
```

`/api/drill/funnel` ([API reference](api-reference.md#get-apidrillfunnel))
reports the five audit numbers over the window: `spans.claim_lag`
(kick → claim), `spans.start_to_pr` (claim → PR), `spans.pr_to_merge`
(PR → merge) as `{p50_h, p95_h, n}`, plus the `review_queue` depth gauge
and the `needs_decision_parks` count. `/api/pr-throughput` adds the
conversion half the acceptance needs: `merge_ratio` (fresh PR→merge
conversion), `median_time_to_merge_hours` and the opened/merged counts.

## 3. Degrade the native lanes for one hour

Two degradation shapes are available; they exercise different halves of the
failover machinery, and a full verification runs the drill once with each.

**Provider shape (preferred — the outage's own shape).** Point the drilled
lanes' inference at a key whose provider budget is exhausted: a gateway key
with zero remaining spend, or the same provider entry the budget latch
already refuses. Key-level provider-budget suppression is what fired
through the outage, so this shape exercises the kick-failover triggers
(provider-error backoff and budget suppression) as well as the lane-health
latch. Editing the lane's `backend`/gateway in `hive.yaml` and reloading is
the reversible form; the drill ends by restoring the real key.

**Liveness shape.** Stop the drilled lanes' native agent processes (a pod
shell on a hosted hive; the agents report stopped or failed). The
agent-liveness guard latches the lane degraded within two published status
cycles and `failover_on_degraded` hands its queue over; kicks to the dead
agents fail delivery and `kick_failover` routes their work. This shape does
NOT exercise the provider-budget suppression triggers — a drill that only
stops agents has not tested gap 2.

Whichever shape: confirm the latch fired before walking away —
`GET /api/status` → `laneHealth` must show the drilled lanes `degraded`
with `failover: true` (the reason names the guard: `provider-budget`,
`provider-headroom` or `agents-down`). A lane that reads `degraded …
standby failover is not configured` means the pre-flight block is missing
that lane's switches.

Let the window run for one hour. Do not intervene: the drill's object is
whether unattended operation holds, and an operator who nudges the queue
mid-drill is the human mask the outage audit measured.

## 4. Capture the drill readout and compare

At the hour, capture the same two readouts:

```bash
curl -s -H "Authorization: Bearer $HIVE_DASHBOARD_TOKEN" \
  "http://<dashboard>/api/drill/funnel?window=1h" | tee drill-end.json
curl -s -H "Authorization: Bearer $HIVE_DASHBOARD_TOKEN" \
  "http://<dashboard>/api/pr-throughput?hours=1" | tee drill-end-throughput.json
```

The pass bar is the issue's acceptance, read off the diff:

- **Fresh PR→merge conversion** (`merge_ratio`) and **median latency**
  (`spans.pr_to_merge.p50_h`) within ~10% of the baseline.
- **Claim lag** (`spans.claim_lag.p50_h`) and **claim→PR**
  (`spans.start_to_pr.p50_h`) within ~10% of the baseline — work must not
  sit undispatched while clankers are connected and granted.
- **Review-queue depth** (`review_queue.total`, and `high` in particular)
  does not build a high-priority backlog behind the provider throttle.
- **Needs-decision parks** (`needs_decision_parks`) does not grow on items
  a clanker could act on; the adjudication lane's direct role-work path is
  what keeps this number flat, and a rise names an unattended gap.

Low `n` on a span (single-digit PRs in the window) makes a p50 a coin flip;
on a quiet hive, widen both windows (`?window=4h`) for the comparison
rather than reading tea leaves, or run the drill when the actionable band
is loaded. Record the two JSON pairs on the issue — the drill is the
evidence, and the next outage is not the time to discover the funnel was
never measured.

## 5. Recover

Restore the real key (provider shape) or restart the agents (liveness
shape). The lane recovers after two clean published status cycles; the
`laneHealth` row returns to `healthy` and in-flight donated work is never
taken back mid-run. If a lane stays degraded after its fleet is verifiably
back, that is a finding — file it rather than re-degrading around it.
