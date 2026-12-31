# Token collection and usage tracking

Hive tracks token usage for local budgeting, dashboard cost estimates, and hub-level fleet rollups. The implementation lives in `pkg/tokens`, `pkg/dashboard/cost.go`, and `pkg/hub/usage.go`.

## Collection sources

The collector starts from `data.metrics_dir` and rescans every 30 seconds. It merges:

- Hive JSONL session files in `data.metrics_dir` (`*.jsonl`) using the flat `SessionEntry` schema.
- Claude Code session JSONL under `data.claude_sessions_dir` when configured, plus every per-agent `/data/home/agents/<name>/.claude/projects` beside it (each per-UID agent's `~/.claude` is a real directory since [#17031](https://github.com/hivecommons/hive/issues/17031)); sessions in a per-agent tree are attributed to that agent when the project directory name carries no work-dir hint. It reads assistant `message.usage` blocks from recent files (30-day mtime window). Claude Code writes one API message as several records that each repeat its usage, so within a transcript the scanner counts each message (message id and request id) once, at its largest usage; a record without a message id always counts ([#26111](https://github.com/hivecommons/hive/issues/26111)). Claude Code creates a per-UID agent's tree `0700` with `0600` transcripts, owned by that agent's UID, so the hive process cannot list it. When a tree is permission-denied, the collector reads it as its owner through `su-exec` (the setuid helper gated to the `hive-launch` group) and only re-reads transcripts whose size or mtime changed. It refuses symlinked or root-owned trees, and a tree it cannot read is reported as `last_claude_scan_error` and logged once instead of counting as zero usage ([#19307](https://github.com/hivecommons/hive/issues/19307)). Listing a tree takes one process, however many transcripts it holds. When the host cannot start the helper at all (out of processes or memory), the collector warns once for the whole stretch (`claude session scan: host cannot start a process`), not once per tree ([#27850](https://github.com/hivecommons/hive/issues/27850)).
- Copilot CLI `events.jsonl` under `data.copilot_sessions_dir` when configured. It reads `session.shutdown.modelMetrics` and avoids double-counting sessions already captured live by the proxy.
- Bob CLI chat recordings under `data.bob_sessions_dir` (default `/data/home/.bob`) and every per-agent `/data/home/agents/<name>/.bob` beside it, when configured. It reads `tmp/*/chats/*.json`, maps Bob project hashes back to trusted agent folders (falling back to the owning agent of a per-agent tree), and records explicit `tokens` fields (falling back to content-size estimates only when a recording has no token data).
- Gemini CLI chat recordings under the shared Gemini home beside `data.claude_sessions_dir` (`/data/home/.gemini` by default) and every per-agent `/data/home/agents/<name>/.gemini` beside it (`pkg/tokens/gemini_scanner.go`). It reads `tmp/<project-id>/chats/session-*.jsonl`, subagent recordings one level deeper (`chats/<parent-session-id>/*.jsonl`) and pre-JSONL `session-*.json` files, from the same 30-day mtime window. Each `"type":"gemini"` message carries the concrete serving model and `tokens` copied from that API response; a message is re-appended whole whenever it changes, so the scanner counts each message id once with its latest tokens, and every scan rebuilds the totals so a re-scan never double counts. Files that carry the same recorded `sessionId` are one session: the CLI copies `tmp/<sha256>/` to `tmp/<slug>/` when it migrates a project dir and keeps the original, so their messages are merged by id instead of counted twice. A parsed file is cached on its path, size and mtime, so each 30-second scan reparses only recordings that changed; files no longer listed drop out of the cache. The trees are agent-owned, so only regular files are read: a symlink, FIFO or device is skipped, a recording is never read past the size it had when opened, and `.project_root` is read only when it is a regular file of at most 4 KiB. `$rewindTo` and `$patch` removals do not subtract: the rewound call was still billed. Token mapping: `input` (Gemini's `promptTokenCount`) includes `cached`, so input is `input - cached + tool`, cache read is `cached`, and output is `output + thoughts` (thinking is billed as output); there is no cache-write count. A session that used several models becomes one session row per model (`<sessionId>#<model>`) so each message is priced at its own model; `session_count` therefore counts (session, model) pairs and reads high for Gemini, because it is `len(sessions)` for every backend and the per-agent and per-model `sessions` buckets are rebuilt from those rows. A message with tokens but no model (some synthetic turns) takes the model of the nearest assistant message in the same session. Attribution: the project root in `tmp/<project-id>/.project_root` when it is under `/data/agents/<name>/`; for an older hash-named project dir with no marker, the agent whose `/data/agents/<name>` hashes to the dir name (candidates are the per-agent HOMEs and the tree owner); otherwise the owning agent of a per-agent tree; otherwise `gemini`. A model with no exact price row (or a session where no message has a model, recorded as `gemini-unknown`) is priced at the tier fallback, listed in `unpriced_models`, and logged once per process. The repo-cost join does not read the Gemini timeline yet, so Gemini spend lands in `backend_unsupported` there. Sandbox kicks on the `gemini` backend are not metered: the sandbox keeps no Gemini home on the host and the default launch prints plain text with no usage.
- Codex CLI rollouts in every per-agent `CODEX_HOME` (`/data/home/.codex-<agent>/sessions/YYYY/MM/DD/rollout-*.jsonl`, plus `archived_sessions/`), 30-day mtime window ([#20003](https://github.com/hivecommons/hive/issues/20003)). Each rollout is one session with backend `codex`, attributed to the agent named by the directory suffix; the shared `/data/home/.codex` has no owner and is not read. Usage comes from each `token_count` event's `last_token_usage` (an event whose `total_token_usage` did not move is a repeat and is skipped). Codex counts cached tokens inside `input_tokens`, so `cache_read` is `cached_input_tokens`, `cache_creation` is `cache_write_input_tokens`, and `input` is what is left; `output` is `output_tokens`, which already includes reasoning tokens. The model is the latest `turn_context` model before each event. Codex metering counts usage from the moment it is first enabled on a hive, recorded in `token-codex-metering-since` beside the token snapshot: the governor's budget window treats any rise in lifetime totals as spend, so back-filling weeks of retained codex history would read as spend in the current window.
- In the optional Claude Managed Agents hosted path, `pkg/tokens/managed_agents_ledger.go`
  writes `managed-agents-*.jsonl` after deduplicating vendor
  `span.model_request_end` IDs. Its `managed-agents-ledger.json` sidecar keeps
  cumulative USD list cost, active seconds, and web-search counts and enforces
  the private-spoke USD 25/day cap.

A flat session entry can include `role`, `agent`, `model`, `input_tokens`, `output_tokens`, `cache_read`, and `cache_creation`. When `agent` is absent, Hive infers the agent from session path or configured detection keywords.


## Sourcing decision: hybrid ccusage parsing with Hive attribution

**Accepted 2026-09-09 — #6234/#6242 closed as decided.** The accepted
sourcing path is option (c), a hybrid: use a pinned `ccusage` subprocess for the
backend usage formats it already covers, while Hive keeps its attribution,
budget, and price-label semantics. The implementation is now a tracked
workstream: [#26111](https://github.com/hivecommons/hive/issues/26111)
(filed from [#26041](https://github.com/hivecommons/hive/issues/26041)).

The earlier coordination hazard is now moot: PR
[#6142](https://github.com/hivecommons/hive/pull/6142), which removed dead
scanner variants, has already merged to `v5`. That may require a small seam
re-add when this work lands, but it no longer needs to block the sourcing
decision.

Accepted contract:

- Hive invokes `ccusage --json --offline` through a narrow source interface,
  with the ccusage version pinned and the JSON output shape asserted by tests.
- ccusage parses the nine CLI backends it covers today, closing the rotation gap
  for backends whose token data currently goes dark.
- Hive keeps the attribution layer: path-to-agent mapping, session de-dupe,
  per-agent/per-model aggregation, budget windows, dashboard labels, and hub
  rollups remain Hive-owned.
- Hive keeps its price table for labeling and policy decisions. Provider-native
  numbers stay labeled `native`; table-derived numbers stay `estimated`; missing
  prices remain explicit instead of pretending to be invoices.
- Hive keeps `bob_scanner.go` while ccusage lacks Bob coverage, so adopting
  ccusage does not regress an already-metered backend.
- The companion RFC design doc is expected at
  [src/docs/design/token-metering-ccusage.md](https://github.com/hivecommons/hive/blob/v4/src/docs/design/token-metering-ccusage.md); this
  page records the sourcing decision so implementation PRs have one target.

Sequencing, aligned with [#6234](https://github.com/hivecommons/hive/issues/6234)
and tracked stage by stage in
[#26111](https://github.com/hivecommons/hive/issues/26111):

1. **Source seam.** Add an internal interface that can return normalized usage
   entries from either current scanners or the ccusage subprocess. Shipped:
   `tokens.Source` in `src/pkg/tokens/source.go`.
2. **ccusage implementation.** Add the pinned subprocess runner using
   `--json --offline`, fixtures for representative covered backends, and tests
   that fail on output-shape drift. Shipped: `NewCCUsageSource` in
   `src/pkg/tokens/ccusage_source.go` and the `tokens.source` block (default
   `mode: current`). The source runs `ccusage <backend> session --json
   --offline --since <YYYYMMDD>` with no shell, an explicit environment, a
   timeout and an output bound; it refuses a binary that does not report the
   pinned version, fails the whole report on any shape violation, and maps
   `projectPath` to an agent against the names of the hive's own agent trees,
   so `scanner-2` and `ci-maintainer` keep their own rows; a path that names
   no agent goes to the owner of the tree being read. The timeout and the output bound
   are `tokens.source.ccusage.timeout_seconds` (default 180, at most 900) and
   `tokens.source.ccusage.max_output_mib` (default 64, at most 512): a scan
   re-reads every transcript in the window and the pinned release prints
   about 1 KiB of JSON per session, so a hive with tens of thousands of
   sessions needs more than the 60 seconds and 16 MiB this source first
   shipped with. The `--since` date is the UTC day Hive's own 30-day scan
   window opens: ccusage keeps a whole session whose last activity is on or
   after that day, as the scanners keep a whole transcript file by its
   modification time, so both sides count the same window (ccusage's
   boundary is a day, so it can include up to one more day). The only
   environment added to what the caller passes is a fixed `PATH` (the
   directory holding the binary, then the standard system directories),
   because the npm-installed binary is a `#!/usr/bin/env node` launcher and
   cannot find `node` without one; nothing is inherited from the hive
   process.
3. **Parallel-run diff.** Run existing scanners and ccusage side by side for
   overlapping sources, reporting structured deltas without changing budget
   input. Shipped: with `tokens.source.mode` `ccusage` or `hybrid`, the
   collector runs each `tokens.source.ccusage.parallel_diff` backend — any
   backend `tokens.source.ccusage.backends` covers — through ccusage at most
   every five minutes, in the background, and keeps the per-backend totals,
   per-agent and per-model deltas, or the source failure, in
   `Diagnostics.SourceDiff` and at `GET /api/cost/source-diff` together with
   the ccusage version, covered backends and mode. It is report-only: totals
   and budget input are those of mode `current`. The image bundles the pinned
   binary at `/usr/local/bin/ccusage` (`CCUSAGE_VERSION` in `src/Dockerfile`).
   Hive points ccusage at the shared and per-agent session trees with
   `CLAUDE_CONFIG_DIR` for Claude, `CODEX_HOME` for Codex and
   `GEMINI_DATA_DIR` for Gemini. A `claude_sessions_dir` outside the layout
   ccusage understands (`<home>/.claude/projects`) prevents configuration.
   ccusage runs once per tree, as the identity Hive's scanner reads that tree
   with (see "Who runs ccusage" below).
   Successful Copilot rows carry a `note` explaining the inputs. ccusage reads
   Copilot's OTEL exports under the shared home. Hive reads the session-state
   tree and captured usage. Backends without a Hive scanner (goose, kilo,
   opencode, pi) also run against the shared home only. Both sides use the same
   30-day window (see step 2), but Hive's scanners also apply metering
   markers (codex usage before the metering marker, for example, is dropped)
   that ccusage does not replicate; those differences show up in the deltas
   and are part of what stage 4 must read before cutting a backend over. A
   failed comparison returns `backend`, `current` and `error` only. This
   includes an empty ccusage session report for Claude or Copilot when Hive
   recorded tokens for that backend. When both sides are idle, the report
   includes a zero delta.
   **Changing it.** `tokens.source` is a setting: Settings, Budget, "Token
   usage source" in the dashboard, or `GET`/`PUT /api/config/tokens/source`
   (owner only). A change is validated, applied to the running token
   collector and saved, so it needs no restart: the next scan after switching
   the mode to `ccusage` or `hybrid` starts a parallel run, and switching back
   to `current` stops it and drops its report. The endpoint takes `mode`,
   `backends`, `parallel_diff`, `timeout_seconds` and `max_output_mib`, and
   refuses any other field by name. It does not take the binary path or
   version: switching the mode on fills in the binary the image bundles
   (`/usr/local/bin/ccusage` at the pinned version) when the block names
   none, so an API caller never names a program for the hive to run. A hive
   on a custom image sets `tokens.source.ccusage.path` and `version` in
   `hive.yaml`, and the endpoint keeps them.
   **Who runs ccusage.** Agent transcript trees are private to each agent's
   user, so ccusage runs once per session tree, pointed at that tree alone. A
   tree the hive server can list is read by the hive server. Any other tree is
   read as its owner through `su-exec`, with the same owner check Hive's own
   Claude scanner uses: a symlinked or root-owned tree is refused. The process
   gets `HOME`, `NO_COLOR`, a fixed `PATH` and the one variable naming its
   tree, and nothing from the hive server's environment. Runs as a tree's
   owner have no network where the container allows unprivileged user
   namespaces; elsewhere only `--offline` applies. `timeout_seconds` and
   `max_output_mib` bound each run. The whole pass over all backends and trees
   ends after five minutes, or after `timeout_seconds` when that is longer.
   **Is the comparison complete?** `tree_runs[]` in the report has one row per
   backend: `trees`, `trees_scanned`, `trees_failed`, `trees_not_finished`,
   `runs_as_owner`, `runs_network_isolated` and `complete`. When `complete` is
   false, `incomplete_reason` is `trees_failed`, `budget_spent`,
   `version_check`, `layout` or `settings_changed`, and the backend's row
   carries `error` instead of deltas. `failures[]` names each failed tree by
   agent (or `shared`) with a `reason`: `unreadable`, `start_failed`, `exit`,
   `timeout`, `output_limit`, `unparseable`, or `mismatch` when ccusage found
   no sessions in a tree where Hive's scanner found some.
4. **Per-backend cutover.** Move one backend at a time to ccusage when the diff
   is understood; keep Bob on Hive's scanner until upstream coverage exists.

## Stored summary

The collector keeps the latest aggregate in memory and writes `/data/token-summary.json` by default. The summary includes:

- total input/output/cache-read/cache-create tokens,
- per-agent and per-model totals,
- detailed per-agent/per-model token buckets,
- session count and recent session metadata.

`data.metrics_dir` is therefore both an input directory for Hive/inference JSONL and the durable location for per-agent inference usage files.

### Subagent attribution

The usage timeline is per message; it also separates the main agent from the subagents it spawned ([#21084](https://github.com/hivecommons/hive/issues/21084)). Attribution is **purely additive**: no token is moved, no session or aggregate total or cost bucket changes, and a session with no attributable subagents serialises exactly as before (the fields are omitted).

Claude Code transcripts expose a reliable identity without inference. A subagent record carries `isSidechain: true`, `agentId` (the subagent id), `sessionId` (the **parent** session's id) and `attributionAgent` (the subagent type, for example `general-purpose`). Subagent usage reaches the scanner in two shapes, and both are attributed:

- **A subagent transcript scanned as its own session** (a file under a `subagents/` directory, which the scanner already reads). Its `SessionSummary` gains a `subagent` object `{agent_id, label, parent_session_id}`, and the parent session gains one `subagents` row `{agent_id, label, session_id, parent_session_id, model, input_tokens, output_tokens, cache_read, cache_create, total_tokens, messages, first_active, last_active, estimated_usd, priced, price_source}`. The link is made by matching the subagent's `sessionId` to the parent's session id within the same tree scan; `estimated_usd` prices the row at its dominant model, the same per-session convention `/api/cost` uses.
- **Subagent records inlined in the parent transcript** (`isSidechain` records in the parent file). Those tokens were already summed into the parent's totals, so the parent gains per-subagent `subagents` rows whose `session_id` is the parent session id, and no total changes.

How to read the rows: they are attribution, **not a second total**. Each row's tokens are already counted either in the parent's summed fields (inlined case) or in the linked subagent session's summed fields (separate-file case). A consumer must never add `subagents` rows to `total_tokens`; summing a parent's rows and its own total would double-count.

What is **not** attributable, and therefore stays unattributed rather than guessed:

- **Codex rollouts** record no reliable subagent identity (their `token_count` events carry no spawn link), so Codex usage stays on the session level and no `subagent` fields are emitted. Copilot, Bob, inference-sink and sandbox sessions likewise have no subagent structure.
- **Older or unknown transcripts** without `agentId`, a `sessionId` naming another session, or an `agent-<id>.jsonl` name keep their tokens but get no `subagent` object and no rows.
- **Subagent transcripts outside the scanned layouts.** The Claude scanner reads `<project>/subagents/*.jsonl`; Claude Code versions that write subagent transcripts under `<project>/<session-id>/subagents/` are not read today, so that usage is neither counted nor attributed (unchanged from before this feature). ccusage does count them, so Hive's Claude total reads lower than ccusage's by that amount.
- A subagent whose parent transcript was not scanned in the same tree (another tree, or aged out of the 30-day window) keeps its own `subagent` identity but produces no parent row.

## Dashboard and API

- `/api/status` includes token/cost fields used by the dashboard.
- `/api/cost` returns estimated cost from token counts × the static price table plus native spend for gateways that report it (OpenRouter `/key`, LiteLLM `/key/info`). Estimated rows are labelled `estimated`; rows whose model has no exact table entry are marked with `unpriced_models` and shown as tier estimates. Native gateway rows are labelled `native`. The estimated payload also includes `window_start` / `window_end` when session timestamps are available, so dashboard tables can state the covered usage window. A `recording` block reports whether the running agents' models are actually being recorded: `agent_models` (alias-resolved models configured on running agents), `unrecorded_models` (those with no usage in the current token summary), `recent_models` (models whose usage grew in the last 24 h), `last_priced_growth_at` (unix ms when a model with an exact list price last grew in the persisted cost history), `last_agent_model_growth_at`, `stale_after_ms` and `stale` (true when the history spans more than 24 h and none of the agents' models grew in that time; the Cost card then shows a warning and marks the run-rate "recording incomplete").
- `/api/repo-activity` is phase 1 of per-repo cost attribution: it reports audited output counts per repo and per `(repo, agent)` from `repo=` audit entries, plus an explicit `unattributed` bucket for output events with no repo. It reports activity only, not dollars; cost must not be smeared across repos until timestamped token joins exist.
- `/api/repo-cost` is phase 3: a cached interval join of the same audited `repo=` events against the per-message usage timeline, with mandatory `unattributed`, `backend_unsupported` and `wire_only` buckets so Σ buckets == total. `wire_only` holds sessions measured only on the wire (see **Wire-only attribution** below): agent-level spend that is never placed on a repo and is not counted as unattributed, because the agent that spent it is known.
- `/api/launch-cost` is launch attribution (#12128, RFC #12134): spend placed against the **issue / PR / head SHA** each kick was launched for. See [Launch attribution](#launch-attribution) below.
- **Measurement provenance.** When `tokens.wire_ledger.enabled` is on and `<data.metrics_dir>/wire-usage/ledger.jsonl` exists, the collector sources wire usage from that ledger and joins it with transcripts under the [ADR-0027](adr/0027-hybrid-wire-and-transcript-cost-accounting.md#2-precedence-and-dedupe) precedence rule. Aggregate and per-agent/per-model rows then carry `measure_source` (`wire`/`transcript`/`reconciled`) and `billing_basis` (`unknown`); a total spanning both sources is marked `measure_source: mixed` with `measure_mixed: true` and a per-source `by_measure_source` split, so the Cost panel can label a mixed total instead of claiming a single source. `price_source` and the estimated/unpriced/unknown row tags are unchanged, `unknown`-priced models stay out of USD and read "price unknown", and a scan with no wire rows emits no provenance fields at all.
- **Wire-only attribution** ([ADR-0027](adr/0027-hybrid-wire-and-transcript-cost-accounting.md#5-coverage-limits-stated-plainly) phase P3). An agent with wire usage and no readable transcript is counted in every total at agent level, with PR attribution explicitly absent. On `/api/cost` its `estimated.by_agent` row and its `by_session` rows carry `measure_source: "wire"` and `pr_attribution: "none"`; an agent with a transcript carries `pr_attribution: "inferred"` (eligible for the timing-inferred repo and work-item joins). `/api/repo-cost` and `/api/launch-cost` report the same usage in their `wire_only` bucket, separate from repo / launch / PR rows and from `unattributed`. The Cost panel labels these rows **agent-level, no PR attribution** and lists the bucket as a **wire-only** row under cost by repo. With the ledger off nothing changes: the fields are omitted and `wire_only` is empty (`usd: null`).
- **CLI backends with no readable local account** (#21182). Omnigent (`--server local`) and omp without an auth broker keep no sign-in Hive can read, so their account card stays as it is and the **wire ledger is their supported usage source**. When their inference goes through Hive's proxy, one wire row per request is counted as `wire`: the agent shows in usage by sandbox / cost per session with `measure_source: "wire"` and `pr_attribution: "none"`, and `GET /api/cost/reconcile` lists it under `wire_only_no_transcript` with its `agent`, `backend` and `model`. Only traffic through this hive's own proxy is visible: an agent talking straight to a provider, or through an external auth broker that bypasses the proxy, produces no wire rows and reads **invisible, not zero**. Enabling `tokens.wire_ledger.enabled` is the only configuration; no new dependency is added and the image stays CGO-free. See [operator reference](operator-reference/runtime-and-quota.md#cli-only-backends-whose-local-account-cannot-be-read-21182).
- Cost estimates are not invoices. Subscription plans, self-hosted inference, negotiated rates, and provider billing semantics can differ from list prices.

### Price table refresh

The per-model list prices live in `src/pkg/tokens/pricing.go` (`modelPrices`, keyed by the normalised model id, plus `priceTableDate`, surfaced as `price_table_date` in `/api/cost` and as the "list prices as of" date in the Cost panel). They are kept current automatically:

- **Source.** OpenRouter's public model catalogue, `GET https://openrouter.ai/api/v1/models` (no key; per-token USD `pricing.prompt` / `completion`, plus `input_cache_read` / `input_cache_write` where published). No vendor HTML is scraped. Catalogue ids are mapped onto table keys with the same `tokens.NormalizeModelID` the dashboard uses, so `anthropic/claude-opus-4.8` and `claude-opus-4-8` are one row; `:free` / `:batch` variants, `~vendor/model-latest` router aliases, zero-priced and variable-priced (`-1`) rows are ignored, and reasoning-effort spellings (`gemini-3-7-flash-high`) price at their base model.
- **Cadence.** `.github/workflows/price-table-refresh.yml` runs `go run ./internal/tools/pricetable` every Monday (and on `workflow_dispatch`). When any rate moved it rewrites only those literals, bumps `priceTableDate`, regenerates `src/pkg/tokens/testdata/price-table-snapshot.json` (the fixture `TestGeneratePriceTableSnapshot` compares `modelPrices` against, so the refresh PR passes CI without a hand edit; `--add` regenerates it too), adds a `changelog.d/changed-price-table-<date>.md` fragment and opens or force-updates one PR on `bot/price-table-refresh` whose body is the report: every change as old → new per-million input / output / cache read / cache write, and every row OpenRouter does not list (those keep their hand-set value). The PR carries `needs-human` and is never auto-merged — compare the figures against the vendor's own price page before merging. After 30 quiet days the tool re-dates the table without changing a rate so the date keeps meaning "last reconciled"; `v2-ci.yml` fails any PR once the table is more than 60 days old (`go run ./internal/tools/pricetable --check-age 60`), so a refresh that stops running is noticed within weeks.
- **Cache-write convention.** Anthropic/OpenAI publish a cache-write premium at or above the input rate, which the table takes as-is. Google publishes a per-hour storage rate instead; it has different semantics, so rows that followed the header convention (cache write = input) keep following it and the report notes the skipped figure.
- **List price is a ceiling.** The estimate multiplies persisted token history by these rates. Subscription seats (Claude Max, Copilot premium requests), self-hosted inference and negotiated rates all bill less than list, so the Cost panel's figure is an upper bound on per-token spend, not a bill.

## Launch attribution

The kick path records a `LaunchRecord` (`pkg/tokens/launch.go`) each time the governor or the review swarm delivers a kick: agent, trigger (`governor-eval`, `review-<kind>`), cadence-target repo, and the work refs the kick named. Governor kicks carry the issue refs placed in the message (`owner/repo#N`, or the verbatim external key for Linear/Jira work); review-swarm kicks carry one PR ref **with its head SHA**. Records are appended to `/data/launch-attribution.jsonl` (bounded ring, compacted in place) and attached to the token collector (`Collector.SetLaunchLog` / `RecordLaunch` / `Launches`).

`pkg/dashboard/collect/launch_cost.go` joins those records against the same `UsageEvent` timeline `/api/repo-cost` uses, with the same pricing table and the same honesty rules:

- A launch is an *opening* event: usage is owned by the most recent recorded launch for the same agent, until the next launch or `LaunchOwnershipMax` (6h), whichever comes first. Usage before an agent's first retained launch, past the horizon, or outside the repo-cost window (14 days) is `unattributed`; backends without a per-message timeline land in `backend_unsupported`; usage measured only on the wire lands in `wire_only` and is never owned by a launch. Σ `by_launch` + `unattributed` + `backend_unsupported` + `wire_only` == total.
- `by_ref` aggregates every launch that named a ref. `launches` is the repeat-spend counter (how many kicks named it, including kicks that produced no usage), `head_shas` lists the distinct PR heads launched against, `launch_tokens` / `launch_usd` are the undivided totals of every launch naming the ref (upper bound), and `share_tokens` / `share_usd` split each launch evenly across the refs it named (exact for single-PR review kicks).
- USD is `null` when nothing was attributed — never `$0.00`.
- `?ref=owner/repo#N` narrows `by_ref` and `by_launch` to one work item; totals stay whole-window.

The dashboard Cost panel renders the top rows as "cost by work item". The Governor **PRs by model** card (`GET /api/governor/pr-models`) sums the PR refs' `share_usd` per authoring model as `hive_cost` (#18717): refs with `kind: "pr"` only, joined on the canonical `owner/repo#N` (a short configured repo name joins on the repo name), never `launch_usd`, and `null` when no matched ref carried usage. `hive_cost_coverage` copies the snapshot's `window_hours`, `unattributed` and `backend_unsupported` USD and the disclaimer; on backends without a usage timeline most models show `null`. Manual `send-kick` and startup prompts do not record launches, so their spend stays unattributed. This is visibility only: nothing here gates or budgets a kick, and the governor window budget remains the single enforced budget.

## Metering diagnostics and zero-token health

The collector keeps a non-secret `Diagnostics` snapshot alongside the aggregate (`pkg/tokens`, `Collector.Diagnostics()`), so consumers can distinguish "zero tokens because nothing used a model" from "zero tokens because metering itself is unhealthy":

- `last_scan_error` — the flat-JSONL scan of `data.metrics_dir` failed. This aborts the whole scan cycle: the previous aggregate is kept and no other field is refreshed until the next cycle.
- `last_claude_scan_error`, `last_copilot_scan_error`, `last_bob_scan_error`, `last_gemini_scan_error` — a per-source scan failed. Only that source is skipped for the cycle; the other sources still merge. Each field is rebuilt every scan, so a source error clears on the next successful pass over that source.
- `live_capture_enabled` — the Copilot proxy's live usage capture is active (set at boot via `SetCopilotLiveCapture`).
- `source_diff` — the last report-only ccusage parallel-run report (#26111 stage 3, `tokens.source` opt-in; see stage 3 above). Present only when the parallel run is configured and has completed; it changes no total.

The deep-health `tokens` check sent in spoke heartbeats (`HealthSummary` in `pkg/dashboard/server.go`) uses this to replace the bare "zero consumed" warning with a reason, evaluated in precedence order:

| Status | Detail | Meaning |
|---|---|---|
| `skip` | `zero consumed — all agents paused` | Expected quiet: every enabled agent is paused. |
| `skip` | `zero consumed — no agents due in the current governor mode` | Expected quiet: only on-demand or off-schedule agents remain. |
| `warn` | `zero consumed — token parser/sink error: <err>` | Flat-JSONL scan failing (then Claude/Copilot/Bob/Gemini parser errors, each named). |
| `warn` | `zero consumed — sessions still open or live-capture has not accounted usage yet` | Live capture is on and sessions exist; usage may land shortly. |
| `warn` | `zero consumed — sessions made no model calls` | Sessions were scanned but recorded no token usage. |
| `warn` | `zero consumed — token sink or live metering disabled/misconfigured` | A metered agent is running with live capture off — check metering wiring. |
| `warn` | `zero consumed — no model calls recorded` | Fallback when no better explanation applies. |

On the hub's fleet page, the tokens column tooltip reads that check's detail out of the heartbeat health checks and renders `No tokens used: <reason>` for hives at or below the no-token threshold (`tokenHealthReason` / `tokenUsageTitle` in `pkg/hub/saas.go`).

Caveat: the reasoned detail is heartbeat-path only. The local `/api/health/deep` tokens check still emits the plain `zero tokens consumed — agents may not be working` warning without consulting `Diagnostics`.

See [health-checks.md](health-checks.md) for the operator-facing summary of the agent and token deep-health checks.

## Hub rollups

Each spoke heartbeat sends one scalar `tokens_24h` value. Despite the historical name, current code sends the cumulative total from the spoke's token summary. The hub stores it as `totalTokens24h`, samples a 7-day fleet history every 15 minutes, and serves `/api/saas/usage` with rollups by org/repo, owner, and cluster plus zero-consumption hives.

The hub cannot compute dollars or per-model/per-agent attribution because the heartbeat does not include model or agent token splits. Use the individual spoke's `/api/cost` for those details.
