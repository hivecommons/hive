# The Flow panel

The Flow panel is the first card of the dashboard's **Throughput** section.
It shows what the hive produces, works on and merges, compares that with targets you set, and says when the producers should run more or less often.
It changes nothing by itself ([#28692](https://github.com/hivecommons/hive/issues/28692)).

## What it shows

| Gauge | Numbers | Line |
|---|---|---|
| **Producing** | Issues opened in the last hour, by producers and by people | Per hour, last 24 hours |
| **Working** | Open issues and pull requests, and how many are in checks, in review, waiting for a person or stuck | Open items, last 24 hours |
| **Merging** | Pull requests merged in the last hour and the last 20 minutes, and the average per hour since a start you choose | Per hour, last 24 hours |

An issue counts as a producer's when an account that is not a person opened it, or when a producer's turn named it.
"Not known yet" is an issue the hive has not read in full.

**Limiting stage** is the stage that holds the flow back, with its number: production when the workers run out of work, otherwise the stage with the most rows.

The average covers the last 24 hours until you press **Start the average now**.

## Targets

All four are optional. An empty box means no target. Only the owner can change them.

```yaml
governor:
  flow_balance:
    enabled: true                 # the "Give advice" switch
    targets:
      merges_per_hour_min: 20
      merges_per_hour_max: 30
      open_items_max: 110
      waiting_for_person_max: 10
    average_since: 2026-12-30T14:00:00Z
```

- With no target, the panel shows the gauges and [the auto-balancer](agent-configuration.md#the-deterministic-auto-balancer) works by queue depth, as before.
- With any target, the panel gives the advice and the auto-balancer's alert stays silent, so there is one adviser.
- Without `open_items_max`, the governor's [surge threshold](governor-thresholds.md) stands in while another target is set.

The panel saves through `PUT /api/config/governor/flow-balance` with any of `enabled`, `targets` and `average_since`.
Its numbers are the `flow.control` block of `GET /api/stage-tracker`.

## How it decides

The rules are one function, `AdviseFlow` in `src/pkg/autobalance/flow.go`. The first match decides.

| Situation | Advice |
|---|---|
| The hive started less than 20 minutes ago, or has not finished reading the repositories | Wait |
| Drain mode is on | Wait |
| Pull requests in the primary repository fail only on checks that are red on the base branch too | Wait, and fix the base branch first |
| A cadence changed in the last hour, by anyone | Wait: the effect takes that long to show |
| Over the open or waiting target, but lower than an hour ago | Nothing: it is coming down |
| Over a target, and people opened more of the new issues than the producers did | Nothing: slowing the producers would not help much |
| Over a target otherwise | Every producer one step less often |
| Under 45% of the open target, not rising, at most 5 issues ready, checks, review and merge queue together holding no more than an hour of the merge target, the waiting target not reached, and merges below their target | Every producer one step more often |
| Anything else | Nothing. If merges are under target, it says so |

A step is one rung of 30m, 1h, 2h, 3h, 4h, 6h, 8h, in the governor mode in force.
A producer that is paused, continuous or on a schedule is never moved.
Neither is one that is disabled, on demand, or exempt from Drain mode.
With `governor.cadence_scope: per_repo` there is no single mode to move, so the panel names no producers.

To act on the advice, change the producers' cadences in **Settings → Governor**.

## What it does not do

It does not merge, approve, label, pause or change autonomy, and it does not decide how many workers run.
The [worker autoscaler](clanker-autoscaler.md) does that, and has its own merge target for the per-turn issue limit.
