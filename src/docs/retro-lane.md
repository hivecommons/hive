# Retro lane

The retro lane is a post-completion analysis pass for Hive work. It is disabled by default (`retro.enabled: false`) so existing hives see no behavior change unless operators opt in. LLM analysis is separately opt-in with `retro.analysis_model`; the empty default preserves phase-1 deterministic-only behavior.

When enabled, the lane runs from the governor tick on its own scan interval. It scans done/closed beads that have a closed or merged PR association in bead metadata or the lifecycle timeline, reconstructs a compact `RetroRecord`, and applies rule-based pattern detection. It does not post to GitHub.

## Reconstructed record

For each eligible bead the lane combines local ledgers:

- bead metadata: issue/bead identity, PR reference/state, claim/close times, explicit counters when present;
- lifecycle timeline: kicks, PR-open/merge events, and trajectory drift/pause markers;
- escalation ledger when still available: failed fix-attempt count for the PR.

The compact record tracks bead metadata, issue/PR refs, kicks received, CI failures/fix attempts, drift pauses, and wall-clock time from claim to close.
It also carries advisory autonomy outcome signals when producers record them:
plan revisions before approval, PR rework commits after review, rollback
events, and the affected user/repo/change-class scope. These signals are facts
for retro analysis only; they do not change ACMM configuration.

## Knowledge-advisor arm

Each record also carries the knowledge advisor's arm for the bead's kicks
(`knowledge.advisor_llm`, see [agent-knowledge-and-memory.md](agent-knowledge-and-memory.md)),
built from the advisor's decision records and joined by the issue ref:

- `AdvisorArm`: `none` (no decisions), `shadow` (shadow mode, delivery unchanged),
  `deliver` (rank mode, advice delivered), `holdout` (every kick was held out:
  the model ranked but nothing was typed), or `mixed` (kicks in more than one arm).
- `AdvisorDecisions`, `AdvisorDelivered`, `AdvisorHeldOut`, `AdvisorRateLimited`: counters over
  those decisions. A `rate-limited` decision (the model endpoint answered 429) is counted but
  assigns no arm, so a throttled hour does not move a bead into `deliver`.

Only these counters reach the analysis model; the advisor's reasons and pane text never do.

The decision records live in the knowledge-advisor decision store,
`/data/knowledge-advisor-decisions.jsonl` (`retro.AdvisorDecisionStore`): one JSON line per
ranking decision with the agent, kick id, the kick's primed issue/PR refs, mode, arm, outcome and
slug (plus the model call's latency and token counts when one was made), rotated with lumberjack like prompt history, at 5 MiB, 3 gzipped backups, 90 days. Every decision is
recorded, not only the paid model calls, so a busy hive rotates the file about every two weeks;
on a restart the store reads the rotated backups too, oldest first, up to its in-memory cap of
newest records, so the history survives rotation (hivecommons/hive#28619). The retro lane reads it in
production; without the PVC it is in-memory only.

The arm attribution (`retro.AdvisorAttribution`, also behind `Lane.AdvisorArmSummary()`) classes
every closed or done work bead, advisory beads excluded, whichever way it closed: `bd close`, a
status update to `done`, `bd close-all`, or the governor releasing a topic claim when its PR merges
or closes. It runs whether or not `retro.enabled` is on, since it makes no model call. A bead joins
the decisions on its issue ref and its PR ref (a topic claim's `topic_repo#topic_pr`); refs are
normalized first, so `gh-N`, `gh-owner/repo#N`, `repo#N`, `owner/repo#N` and forge issue or pull
URLs all match the qualified refs a kick records. A bare `gh-N` matches only when the decisions
it hits agree on one repo; when they span several repos, the decisions made for the bead's own agent break the tie if they agree on one. A bead with no matching decision is `none`.

To read the comparison, call `Lane.AdvisorArmSummary()`: per arm it gives the bead
count, the mean `FixAttempts`, `CIFailureCount` and `KicksReceived`, and the mean
claim-to-close duration in hours, with no model
call (it works with `retro.analysis_model` empty). The fix-attempt and kick means need
PR metadata or a timeline journey, so they can read zero for beads that closed without
either; the claim-to-close mean is carried by every closed bead and stays comparable
(hivecommons/hive#28619). Compare `deliver` against `holdout`:
both arms share the same selection, so a lower mean in `deliver` is the signal that
delivered advice helped. Treat small bead counts as noise, and ignore `mixed` and `none`
for the verdict.

### Reading the comparison from the dashboard

`GET /api/knowledge/advisor/summary` (read role or higher; optional `?since=<RFC3339>`)
returns the same comparison without an exec, and the Knowledge section shows it as the
**Advisor** card. The response carries:

- `window`: the first and last decision timestamps, the first `rank` decision
  (`rank_mode_start`) and the decision count.
- `settings`: the advisor settings read-only (`enabled`, `mode`, `model`, `holdout_percent`,
  the call budget, `candidates`, `on_error`, and `problem`: why shadow or rank cannot make a
  model call, or null). The endpoint and API key are never returned.
- `counts`: decisions by mode, arm (`shadow`, `deliver`, `holdout`), outcome, model verdict
  (`by_verdict`, across both arms) and exhausted budget (`by_budget`, including the
  `error-agent-hour` and `error-fleet-day` error ledger).
- `errors`: error decisions by class (`by_class`) and the five most frequent redacted
  reasons (`top_reasons`: `class`, `reason`, `count`), for example
  `rejected` / `HTTP 400: Bad Request`. Records written before these fields existed carry none.
- `arms`: the `Lane.AdvisorArmSummary()` rows for `shadow`, `deliver` and `holdout`, with
  `mixed` and `none` listed separately under their own keys. Each row carries the bead
  count, the mean fix attempts, CI failures and kicks, and the mean claim-to-close hours
  over the beads that carry one (`claim_to_close_samples`). These cover every closed work
  bead; `since` does not narrow them.
- `coverage`: `closed_beads` (closed work beads seen), `with_closed_pr`, `no_ref` (no issue
  or PR ref to join on) and `no_decision` (a ref but no matching decision). An empty `arms`
  list with `closed_beads` above zero means the decisions did not join, not that nothing
  closed; the hive also logs `retro: closed beads without a matching knowledge-advisor
  decision` when those counts change.
- `cost`: mean model latency and mean prompt and completion tokens, over the records that
  carry them (decisions made before these fields existed, or that never reached the model,
  have none; the sample counts are returned).
- `small_n` and `caveat`: true, with a one-line caveat, while either `deliver` or `holdout`
  has fewer than 30 closed beads.
- `deliver_starved` and `starved_since`: true, with the first rate-limited decision's
  timestamp, when the window's decisions include a rate-limited one (HTTP 429) but none
  returned a completion and nothing was delivered, and that first 429 is over 24 hours
  old — a deliver arm that cannot fill reads as a problem on the Advisor card instead of
  silence (hivecommons/hive#28619).

Only counts and means are returned: never a slug, ref, agent, kick id or any entry content.

## Deterministic findings

Named threshold defaults are:

- excessive fix attempts: `>= 3`;
- excessive kicks before completion: `>= 5`;
- long stall: claim-to-close `> 7 days`;
- drift pause occurred: any trajectory drift/pause marker.
- plan accepted first pass: a recorded approval outcome with `0` plan
  revisions before approval;
- PR merged with no rework: a merged PR outcome with `0` review-driven rework
  commits;
- run rolled back: one or more rollback events.

Each finding is filed as an `advisory` bead attributed to actor `retro`, using the existing advisory-bead digest path. Source beads are marked with `retro_analyzed_at` after analysis to avoid duplicate findings.
Autonomy signal findings include scope metadata (`autonomy_scope_type`,
`autonomy_scope_value`, `autonomy_level`, and `autonomy_direction`) so the
dashboard can show them as ACMM overlay facts with no action button. A lack of
qualifying signals is terminal and acceptable; no nudge is shown. Automatic
promotion or demotion, including demotion-on-failure and per-repo scoping, is
deferred until the per-repo ceiling design settles.

## Optional LLM analysis

### Prerequisites: configure `governor.litellm` first

`retro.analysis_model` names a model that must be served by the hive's LiteLLM
gateway (`governor.litellm`). Configure the gateway before setting this field:

1. Set the endpoint and API key — either via environment variables
   (`HIVE_LITELLM_ENDPOINT`, `HIVE_LITELLM_API_KEY`, documented in
   [env-vars.md](env-vars.md)) or via the dashboard API
   (`PUT /api/config/governor/litellm`, see [api-reference.md](api-reference.md)).
2. Verify connectivity with `POST /api/config/governor/litellm/test`.
3. Set `retro.analysis_model` to any model name the gateway exposes, for example
   `gpt-4o-mini` or the default model configured in the gateway itself.

```yaml
retro:
  enabled: true
  analysis_model: gpt-4o-mini   # a model your governor.litellm serves
```

If `governor.litellm` is not configured, the retro lane silently skips model
calls and files only deterministic findings — no error, no alert.

### Analysis behavior

Set `retro.analysis_model` to a model served by `governor.litellm` to enable bounded model analysis. The lane only calls the model for records that already triggered deterministic findings, keeping cost proportional to actionable anomalies. The prompt contains the compact record and finding types/details with hard truncation bounds.

The model must return structured JSON:

- `root_cause_hypothesis`
- `process_improvement`
- `generalizable`
- `generalizable_lesson`

Invalid JSON is retried up to the shared structured-output retry bound. Transport, timeout, or validation failures fail open: deterministic advisory beads are still filed without model enrichment.

Successful analyses are cached in a bounded in-memory LRU keyed by a hash of the deterministic finding set (pattern, severity, detail) and the analysis model, so an identical finding set is not re-sent to the model. An **empty** finding set is the only condition under which the model is skipped outright; any non-empty set either hits the cache or reaches the model. Cache hits are logged as `retro: analysis skipped reason=cached`; `Analyzer.CacheStats()` exposes hit/miss/skipped-empty counters.

When analysis succeeds, advisory bead notes include a clearly marked “Model-generated retro analysis” section with the root-cause hypothesis and actionable process improvement.

## Knowledge graph feeding

If the model marks a lesson generalizable, Hive quality-gates it before ingestion: length bounds are enforced and secret-like token patterns are rejected with the shared log-scrub detector. Accepted lessons are stored as `pattern` facts tagged `retro` and `lesson`, attributed to source `retro` with the source bead and PR reference. Existing knowledge search/vault deduplication is checked first; when no matching fact exists, the normalized lesson hash keys the fact slug to avoid duplicates.

If a graph store is attached (`/data/graph/knowledge.db`), the fact gets a `derived_from` edge to the retro source reference. The fact is then available to the primer like other knowledge entries.

### Repeat lessons

When a new lesson matches a retro lesson Hive already has (same normalized text, or one contained in the other), the new evidence is recorded on the existing lesson instead of being thrown away. A retro lesson is a fact whose slug starts with `retro-lesson-` and that carries both the `retro` and `lesson` tags; a match against any other fact leaves it untouched. On each recorded repeat:

- the source bead and PR join the lesson's `sources:` front-matter list, which keeps the newest 20 entries;
- `observations:` (how many times the lesson has been seen) rises by one. A lesson without the field — anything written before repeats were counted — counts as seen once, and its existing `source:` becomes the first `sources:` entry;
- the stored `confidence:` rises by `retro.lesson_confidence_step` (default `0.05`) from the starting `0.7`, never above `retro.lesson_confidence_cap` (default `0.9`), so a lesson that keeps coming back ranks above one-offs.

Only those three lines change: the body, lifecycle state and every other front-matter line stay byte-for-byte as they were, so a repeat of a `draft` lesson is counted on the draft and it stays a draft. A repeat whose source bead is already listed changes nothing, and a match against a superseded or deprecated lesson writes nothing. Repeats are serialized with a lock file in the lesson directory. When retro lessons go to a remote project knowledge layer, which cannot update a page atomically, the repeat is skipped and logged (`retro: lesson repeat skipped`). Nothing is superseded automatically: replacing a lesson stays a human decision (`hivectl knowledge state <id> superseded --superseded-by <id>`).
