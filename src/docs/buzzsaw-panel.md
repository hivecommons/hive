# Buzzsaw CI panel

An opt-in, read-only card in the dashboard's **Throughput** section that shows how much CI each merged PR costs and what to fix first. It is fed by [Buzzsaw](https://github.com/hivecommons/buzzsaw) (v0.3 or later), a deterministic CI measurement tool. The panel reads Buzzsaw's `serve` JSON API only; Hive never runs Buzzsaw for you and no agent is involved.

It is off by default and never required. Nothing is fetched until you set `HIVE_BUZZSAW_URL`.

## Enable it

1. Run Buzzsaw somewhere Hive can reach, with a read-only GitHub token:

   ```
   export GH_TOKEN=$(gh auth token)
   buzzsaw serve --addr 127.0.0.1:8088
   ```

2. Set the variable in the hive's launch environment and restart it:

   ```
   HIVE_BUZZSAW_URL=http://127.0.0.1:8088
   ```

Optional: `HIVE_BUZZSAW_REPO` (default `hivecommons/hive`), `HIVE_BUZZSAW_BRANCH` (default `v6`) and `HIVE_BUZZSAW_REFRESH` (default `10m`, minimum `1m`). See the [environment variable reference](env-vars.md).

## What it shows

| Item | Meaning |
|---|---|
| Merges per hour | Merged PRs in the window divided by hours, drawn against the 250k per year pace line: 28.5 per hour average, 86 per hour peak. |
| Minutes per merged PR | Runner minutes per PR that merged, with p50, p90 and mean. |
| Heads per merged PR | Pushes tested per merged PR. Above 1 means stale-base reruns. |
| Queue time | Seconds a job waits for a runner, p50 and p90. |
| Top minute sinks | The five workflows or jobs that cost the most minutes per head. |
| Recommendation cards | Stable ID, title, estimated saving in minutes per head (labeled estimate or measured), evidence, replay status, and a link to the labeled `buzzsaw` GitHub issue when one exists. |

When the reply carries the optional `history` field, each stat block shows a sparkline, drawn by the shared `hiveChart` renderer (`js/charts.js`, `gaps` option), with a trend arrow. The arrow compares the last non-null value with the first non-null one; a change under 5 percent is flat. It is green when the change moves in the stat's `better` direction, red when it moves against it, and neutral when flat. Hover shows the min and max. A missing bucket is a gap, never zero. With no history, or fewer than 2 points for a stat, the block shows a muted "no history yet". Review wait, in review and throttled share blocks appear only when Buzzsaw sends them, and a null queue time reads "n/a".

Numbers are Buzzsaw's own and keep its labels; the window is Buzzsaw's default of the last 24 hours.

## Where the CI minutes go

With Buzzsaw enabled, the Throughput section also has a flow chart of the CI minutes of the last 24 hours: which workflow and job they went to, and how many were spent on jobs that were cancelled. Hive reads Buzzsaw's `GET /v1/measure` for it once an hour, and keeps the last answer on disk. The time and repository filters of the section do not change it. Any other tool can add a chart too, see [Flow chart format](flow-chart-format.md).

## When Buzzsaw is off or unreachable

The card shows a plain message, never a toast or an error:

- **Not configured:** says how to enable it. No outbound call is made.
- **Loading:** the first reading can take a few minutes while Buzzsaw pages GitHub.
- **Unreachable:** says Buzzsaw could not be reached and when the next try is. If an earlier reading exists, it stays on screen marked as the last good reading.

The dashboard route `GET /api/buzzsaw/panel` serves a server-side cache and starts at most one background refresh per refresh interval, so an unreachable Buzzsaw cannot cause a request storm.

## Not included yet

Opening a fix PR from the dashboard, a merge-queue view and donor health are deferred.
