# The Flow panel

The Flow panel is the first card of the dashboard's **Throughput** section.
It says whether work is flowing, and the one thing that matters now if it is not.
It works with nothing set and changes nothing by itself ([#28692](https://github.com/hivecommons/hive/issues/28692)).

## What you see

- **Three numbers**, each with a line for the last 24 hours: **Producing** (issues opened in the last hour), **Working** (open issues and changes) and **Merging** (changes merged in the last hour). Merging is coloured only when it is outside the target.
- **One sentence** that says how things are, such as "On target. Nothing needs you." or "Review is the limit: 21 changes are in review."
- **One switch**: **Off** says how things are and suggests nothing. **Advise** also suggests what to change.
- **Details**, closed until you open it.

A "change" is a pull request or a merge request.
The panel reads the hive's own board and history, so it says the same on every [forge](forge-app-setup.md) and shows what the hive knows there.

## Which sentence shows

The sentence names one problem, the first in this list that holds.

1. The base branch is failing its checks.
2. The hive restarted less than 20 minutes ago, or is still reading the repositories.
3. More items wait for you than the target allows.
4. Merges are under the target, and merging, review or checks hold the most work. The largest of the three is named.
5. There is too much open work.
6. There is too little open work.
7. Merges are under the target for another reason.
8. Merges are over the target.
9. On target. If a few items wait for you, it says how many.

The base branch counts as failing when a change in the primary repository fails only on checks that fail on the base too.
The hive does not know that on every forge. Where it does not, the sentence never shows.

## Details

Details has what the numbers are made of, the stage that limits the flow, the full advice with how often each producer would run, and the targets.

An issue counts as a producer's when an account that is not a person opened it, or when a producer's turn named it.
"Not known yet" is an issue the hive has not read in full.
The average covers the last 24 hours until you press **Start the average now**.

## Hour by hour

Details also has one entry for each of the last 24 hours, newest first ([#28750](https://github.com/hivecommons/hive/issues/28750)).
The hive writes it from the numbers the panel shows, at the first reading after the hour ends. No model writes it.

> 15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting.

- "Under the target" is said in those words when the hour merged less than `merges_per_hour_min`. An hour at or between the targets says "on target", and one with no merge target in force says neither.
- The merges are those inside the hour. The average and the open work are as the panel showed them when the entry was written.
- An hour in which the hive restarted says "The hive restarted." An hour in which the base branch failed its checks, or the forge request budget was used up (the API budget in critical mode), names that too, even if it cleared before the hour ended.
- Each hour is written once. The entries are kept in `/data/flow-history.json` for as long as the rest of the flow history (48 hours), so a restart neither loses nor repeats one.
- What changed in the hour, such as a cadence moved by the owner, is not in the entry yet.

The entry can also be sent through the [notification channels](notifications.md#hourly-flow-summary) that are set up.
That is off by default, and set in **Settings → Notifications**, not on the card.

## Targets

You do not have to set any. An empty box uses the default it shows. Only the owner can change them.

| Key under `governor.flow_balance.targets` | Default |
|---|---|
| `merges_per_hour_min` | 20 |
| `merges_per_hour_max` | 30 |
| `open_items_max` | 110 |
| `waiting_for_person_max` | 10 |

The defaults fit a busy hive.
On a small one, set a lower number of merges per hour, or the panel always says it is under target.
If you set only one end of the range and the default for the other contradicts it, the other end is open.

```yaml
governor:
  flow_balance:
    enabled: true                 # the switch: false is Off
    targets:
      merges_per_hour_min: 2
      merges_per_hour_max: 5
      open_items_max: 30
    average_since: 2026-12-30T14:00:00Z
```

Once you set a target, [the auto-balancer](agent-configuration.md#the-deterministic-auto-balancer)'s own alert stays silent, so there is one adviser.

The panel saves through `PUT /api/config/governor/flow-balance` with any of `enabled`, `targets` and `average_since`.
Its numbers are the `flow.control` block of `GET /api/stage-tracker`.

## How the advice is made

The rules are one function, `AdviseFlow` in `src/pkg/autobalance/flow.go`. The first match decides.

| Situation | Advice |
|---|---|
| The hive started less than 20 minutes ago, or has not finished reading the repositories | Wait |
| Drain mode is on | Wait |
| Changes in the primary repository fail only on checks that are red on the base branch too | Wait, and fix the base branch first |
| A cadence changed in the last hour, by anyone | Wait: the effect takes that long to show |
| Over the open or waiting target, but lower than an hour ago | Nothing: it is coming down |
| Over a target, and the producers opened nothing in the last hour | Nothing: slowing them would not help |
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
