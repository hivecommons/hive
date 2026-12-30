# Flow chart format

The flow charts in the dashboard's **Throughput** section all have one shape. Any tool can fill it, and Hive draws it with its own colours. This page describes the shape for the author of such a tool.

## Show a chart of your tool

1. Serve the document below at an HTTP address that Hive can reach. Answer `GET` with status 200 and JSON.
2. Name the address in `hive.yaml`:

   ```yaml
   dashboard:
     work_flow:
       feeds: [https://tool.example/flow-charts]   # at most 4
   ```

Hive reads each address once an hour, in the background, and keeps the last good answer on disk. A page never waits for your tool. When a read fails, the last good chart stays, with its own time on it. Nothing is fetched without a setting.

[Buzzsaw](buzzsaw-panel.md) needs no entry here. With `HIVE_BUZZSAW_URL` set, Hive asks it for the CI minutes of the last 24 hours and draws where they went.

## The document

```json
{
  "charts": [
    {
      "id": "ci-minutes",
      "title": "Where the CI minutes go",
      "unit": "minute",
      "units": "minutes",
      "columns": ["Workflow", "What came of it"],
      "nodes": [
        {"id": "tests", "column": 0, "label": "Tests", "tone": "source", "definition": "All test jobs."},
        {"id": "done", "column": 1, "label": "Ran to the end", "tone": "good"},
        {"id": "cancelled", "column": 1, "label": "Cancelled", "tone": "lost"}
      ],
      "paths": [
        {"nodes": ["tests", "done"], "value": 820},
        {"nodes": ["tests", "cancelled"], "value": 205}
      ],
      "headline": "1025 CI minutes, of which 205 went to cancelled jobs, 20%.",
      "caption": "Runner minutes of the last 24 hours.",
      "source": "The tool's own measurement.",
      "coverage": [{"known": 1025, "total": 1100, "what": "are of a named job"}],
      "notes": [],
      "as_of": "2026-12-29T12:00:00Z"
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `id` | Lower-case letters, digits and dashes, at most 40. Hive puts the feed's name before it. |
| `unit`, `units` | What is counted, for one and for many. |
| `columns` | 2 to 6 names, from left to right. |
| `nodes` | The bands. `column` counts from 0. A column shows its bands in the order given. `definition` says what a band counts and is shown when the reader points at it. |
| `paths` | How much went one way: at most one band of each column, from left to right, and a `value` above 0. A path can leave out a column. |
| `headline`, `caption`, `source` | The chart in one sentence, what it counts, and where the numbers come from. All three are needed. |
| `coverage` | For how much of the total something is known. `of` names what `total` counts when that is not the chart's unit. |
| `notes` | What the reader has to know about gaps. |
| `as_of` | When the numbers were read. |

You do not state how large a band is. It is the sum of the paths through it, so a chart cannot contradict itself.

`tone` is what a band means, and picks its colour:

| Tone | Use it for |
|---|---|
| `source` | A step, or where things come from. |
| `good` | It worked. |
| `waiting` | Somebody has to act, or it had to be done again. |
| `lost` | It gave nothing. |
| `other` | Neither, or not known. |

## What Hive refuses

Hive checks a document before it shows it. It keeps the last good answer when a chart breaks a rule above, names an unknown tone or band, has more than 200 bands or 5,000 paths, or has a text longer than 600 bytes. An answer can have at most 6 charts and 1 MiB. The reason is in Hive's log.

Say what you do not know. A band such as "Not known", and a `coverage` line, tell the reader more than a chart that leaves a part out.
