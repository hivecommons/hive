---
created_date: "2026-12-18"
document_status: final
closed_date: "2026-12-18"
---

# Research: 20261218163800-08d414d7-operator-pr-notifications

All paths are relative to the hive repo, researched at origin/v6 (77dcb03). The session worktree is on v5 (ee3ec51) and lacks most of this code; implement on v6.

## Alternatives considered and rejected

- **Route PR events through the escalation dispatcher only.** Rejected because routing is severity-only (`src/pkg/escalate/dispatcher.go:149`) and cannot express "this event to Slack only". The email digest is in memory and daily (`src/pkg/escalate/email.go:49-54,96`). ntfy, Slack and Discord are reached only through the page-severity chat sink (`src/cmd/hive/escalation_runtime.go:73-129`). It also bypasses hooks and CEL.
- **Extend the hub GitHub activity feed (`src/pkg/hub/github_activity.go`).** Rejected because it is hub-only and Discord-only (`:683`), its PR snapshots carry no labels (`:519-523`), and it would be a second notification system, which the spec forbids.
- **Emit stage events from the stage-label GitHub write (`src/pkg/stageengine/reconciler.go:262-276`).** Rejected because the write-back gate (`src/pkg/github/stage_labeler.go:61-80`, `src/pkg/writeback/kinds.go:48`) suppresses it, but the spec needs events when labels are dashboard-only.
- **Diff the `/api/stage-tracker` snapshot or the SSE frame.** Rejected because the SSE frame is only `{"seq":N}` (`src/pkg/dashboard/stage_tracker_build.go:1271`), and the `OnStageTrackerPublish` slot holds a single hook already taken by the hub publisher (`src/pkg/dashboard/hub_activity.go:21-41`, `src/cmd/hive/main.go:7143`).
- **Notify from `ownership_transition` your-turn diffs (`src/pkg/dashboard/ownership_transitions.go:48-168`).** Rejected because it runs only on status refresh (`ownership.go:1550`), is keyed on the viewer's turn rather than on stage, and seeds silently on a repo's first refresh.
- **One generated hook per operator with CEL filters.** Rejected because shared channels would carry duplicate posts when several operators match. Watches change too often to live in CEL.
- **Store watches and preferences in hive config.** Rejected for watches: they are high-churn runtime state, and every change would rewrite the config overlay. Kept for hive-wide knobs, which live under `notifications:`.

## Chosen approach — evidence

- **Hook transitions.** The documented recipe is: add a constant and a `catalogEntry`, then `Dispatcher.Fire` after a durable commit (`src/pkg/hooks/transition.go:55-59,114-186`).
  - The Payload has an `Attrs` map (`:231-281`). CEL sees `t.*` plus `attr()` (`src/pkg/hooks/predicate.go:43-69,122-128`).
  - The template emitter is `src/cmd/hive/hookwire.go:171`, and the dispatcher is built at `hookwire.go:72-139`.
- **Rate limit and audit.** The dispatcher already audits `hook_fired` / `hook_failed` / `hook_rate_limited` (`src/pkg/hooks/dispatcher.go:22-36,252-261`). The in-memory per-hook limiter is at `src/pkg/hooks/registry.go:269`, defaulting to 12/min (`:52`).
- **Stage changes.** The single observation point is `src/pkg/github/automerge/automerge_stage_labels.go:2264`: `store.ObserveHead(...)` inside `ApplyStageLabels` (`:1578`).
  - It runs before the gated GitHub write, so `tr.Prev/Next/Changed` exist even with write-back off.
  - `obs` carries Owner, Repo, Number, HeadSHA, Title, URL, Author and AuthorKind (`src/pkg/stageengine/prstage/types.go:139-167`).
  - The `pending` slice (~`:2390`) has `tr`, `want.Stalled` and `obs` per PR.
  - Stage enum: `src/pkg/stagelabels/stagelabels.go:53-80`. Stalled is a separate health label (`:150`), computed on the fly (`store.go:3860`).
  - A second writer is the operator reroute: `src/pkg/dashboard/api_repo_item_decision_reroute.go:85` calls `store.Observe(..., ReturnedToContributor, "operator-action")`.
  - The pass is skipped entirely when the `governor.labels.stage` policy is disabled (`automerge_stage_labels.go:1582-1584`).
  - It runs every ~1 min (`src/cmd/hive/main_sweeps.go:1464`, `sweep_workers.go:222`).
- **Merges and closes.** There is one deduped sink, `src/pkg/dashboard/audit.go:222-252,393-403`, with `SetPRMergedHook` / `SetPRClosedHook`. These are single slots, already used at `merged_ledger_server.go:37-38`, so a new consumer must chain onto them.
  - Merge paths: sweep, queue, relay, forge, dashboard (`src/pkg/github/attribution.go:234-250`).
  - Merges the hive did not make: `pr_terminal_enrichment.go:176-189` and `prchurn.go:174-186` give the actor and an attribution of hive, other_automation, human or unknown.
  - Dashboard merge operator: the `repo_item_decision_merge` audit (`api_repo_item_decision.go:818,827`).
  - Title, URL and author for closed PRs are missing from the claims scan (`prclaims.go:1333-1362`). Enrich from the stage tracker item cache (`stage_tracker.go:362-502`) or a GitHub read.
- **Author kind.** `src/pkg/authorkind/authorkind.go:26-37,235` defines Human, Clanker, Hive and Unknown. Dashboard helpers: `stage_tracker.go:1467` and `merged_ledger.go:127`.
- **Delivery.** `notify.Send(title, msg, priority)` fans out to every configured channel and cannot target one (`src/pkg/notify/notify.go:82-98`).
  - The notify action has no channel parameter (`src/pkg/hooks/action.go:99-101,189-203`), and param validation is at `registry.go:165`.
  - Escalation sinks: ntfy, Pushover and PagerDuty push (`src/pkg/escalate/push.go:41,85,123`) and the email digest (`email.go:80-96`). The enqueue API is `currentEscalationDispatcher()` (`escalation_runtime.go:131`).
- **Settings.** `hiveNotificationEvents` is at `src/pkg/dashboard/api_governor.go:1528`. GET and PUT are owner-only (`:1530,1566`). `syncNotificationHooks` (`:1672-1689`) rewrites the `dashboard-notify-*` hooks.
  - Frontend: `static-src/js/config-governor.js:2665-2766`. The save goes through `linear-repos-save.js:953-959`.
  - Persistence is the overlay `/data/hive.yaml.dashboard` (`src/pkg/config/save.go:405,598`).
- **Persistence.** JSON files on `/data`, written atomically.
  - Model: `src/pkg/dashboard/merged_ledger.go:42,277-500`, which uses `atomicfile.WriteFile` (`src/pkg/atomicfile/atomicfile.go:48`).
  - Lazy wiring: `merged_ledger_server.go:17-26`.
  - Durable once-per-PR dedupe precedent: `pr_throughput_counters.go:593-604`. Sent-key precedent: `github_activity.go:162-165,734`.
- **Settle precedent.** The trailing-edge debounce `src/pkg/stageengine/debounce.go:9-23`, with its config at `governor_config.go:981-1004`.
- **Background jobs.** Add a `fixed(d)` sweep job to `src/cmd/hive/sweep_workers.go:206` (the runner checks every 1 s, `:180-203`).
- **Identity and roles.** The operator comes from `X-Hive-User` / `X-Hive-Role` (`server.go:2662-2823`) via `requestUser` (`audit.go:817`).
  - Roles: `config/dashboard_config.go:268-297` (`RoleAtLeast`). The admin MCP replays confirmed writes with the caller's headers (`admin_mcp.go:63-80,480-489`).
- **Row action model.** Hold, traced end to end:
  - JS: `tracker-actions.js:564,636-638,1627-1640,2743`.
  - Route: `api.go:412`, wrapped in `recordOperatorAction` (`operator_actions.go:608`).
  - Handler: `api_repo_hold.go:733`.
  - Result constants: `row_action_result.go:56-80`.
  - `/api/stage-tracker` is a shared cached body (`stage_tracker_build.go:1304`), so per-viewer watch state needs its own endpoint.
- **Admin MCP.** The preview/confirm contract is in `src/pkg/adminmcp/write_contract.go:20-71`.
  - Settings op example: `tools_stage_labels_ops.go:18,36,336,342`.
  - Item op example: `tools_claim_release_ops.go:26-76`.
  - Registry: `tools_agent_ops.go:26-56`.
  - The `settings_read` sections (`tools_settings.go:31-57`) must stay in sync with `settingsReadExcludedRoutes` (`src/pkg/dashboard/admin_mcp_settings_test.go`).
  - The `audit_log` tool filters by action prefix (`tools_audit.go:21`).
- **Hub.** The heartbeat syncs only project keys (`src/pkg/hub/heartbeat.go:513-540`, applied at `src/cmd/hive/main.go:6835+`).
  - `notifications`, `hooks` and `escalation` are never pushed from the hub.
  - The overlay carries `notifications` through the generic rule (`src/pkg/config/overlay_carry.go:399,438-443`, `load.go:265`).

## Files examined

- hive:src/pkg/hooks/transition.go:55-281 — catalog, Payload, recipe.
- hive:src/pkg/hooks/dispatcher.go:16-366 — Fire, async dispatch, audit actions, rate-limit order.
- hive:src/pkg/hooks/registry.go:17,52-63,165,269 — Hook struct, limits, param validation, in-memory limiter.
- hive:src/pkg/hooks/predicate.go:38-179 — CEL var `t`, fields, `attr()`, fail-closed.
- hive:src/pkg/hooks/action.go:20-203 — notify action, Notifier interface.
- hive:src/pkg/hooks/registry_test.go:195-227 — closed-set and documented-catalog tests to update.
- hive:src/pkg/hooks/docsyaml_test.go:11-81 — examples mirrored from hooks.md.
- hive:src/cmd/hive/hookwire.go:72-248 — dispatcher build, notifier adapter, emitter template.
- hive:src/pkg/notify/notify.go:23-135,318 — channels, fan-out Send, cooldowns.
- hive:src/pkg/config/notifications_config.go:3-12 — NotificationsConfig fields.
- hive:src/pkg/config/escalation_config.go:7-63 — email/digest/push config.
- hive:src/cmd/hive/escalation_runtime.go:47-174 — sinks, enqueue API.
- hive:src/pkg/escalate/{types.go:25-48,dispatcher.go:66-313,email.go:19-96,push.go:41-123} — severities, Event, digest in memory.
- hive:src/pkg/stagelabels/{stagelabels.go:24-150,store.go:30-1144,3860} — Stage enum, Record, Transition, ObserveProgressHead, StalledWith.
- hive:src/pkg/github/automerge/automerge_stage_labels.go:1441-1584,2264-2433 — stage pass and observation point.
- hive:src/pkg/stageengine/{prstage/types.go:139-167,reconciler.go:196-281,debounce.go:9-23} — observation fields, gated write, debounce.
- hive:src/pkg/dashboard/api_repo_item_decision_reroute.go:85 — second stage writer.
- hive:src/pkg/github/{attribution.go:106-250,client.go:6338,prclaims.go:1222-1393,pr_terminal_enrichment.go:176-189,prchurn.go:174-186} — merge/close audit and attribution.
- hive:src/pkg/dashboard/audit.go:25,189-403,737,817 — audit log, PR merged/closed hooks, requestUser.
- hive:src/pkg/dashboard/merged_ledger*.go — JSON ledger pattern; chained hook slot.
- hive:src/pkg/dashboard/stage_tracker.go:94-502,1176-1467 — item fields, your_turn, author kind.
- hive:src/pkg/dashboard/ownership_transitions.go:48-168 — persisted diff precedent.
- hive:src/pkg/dashboard/api_governor.go:1528-1689 — notification events and hook sync.
- hive:src/pkg/dashboard/notifications_settings.go:15-176 — extra notification fields.
- hive:src/pkg/dashboard/static-src/js/{config-governor.js:2665-2766,tracker-actions.js:34-3254,linear-repos-save.js:827-959} — settings panel, row actions.
- hive:src/pkg/dashboard/webstatic/indexgen.go:13-20 — committed generated index.html with drift test.
- hive:src/pkg/dashboard/{api_repo_hold.go:39-733,row_action_result.go:21-80,operator_actions.go:608} — row action backend.
- hive:src/pkg/dashboard/{server.go:2662-3646,admin_mcp.go:63-608} — identity, admin MCP adapter.
- hive:src/pkg/adminmcp/{write_contract.go,tools_stage_labels_ops.go,tools_claim_release_ops.go,tools_settings.go,tools_audit.go,tools_agent_ops.go} — MCP patterns.
- hive:src/pkg/hub/{heartbeat.go:513-540,github_activity.go:28-734} — hub sync scope, sent-key precedent.
- hive:src/pkg/config/{overlay_carry.go:51-443,load.go:265,save.go:405-598} — overlay carry rules.
- hive:src/cmd/hive/sweep_workers.go:111-222 — sweep job list.
- hive:src/pkg/dashboard/openapi_route_parity_test.go:19 — routes must appear in `dashboard/openapi.json`.
- hive:src/docs/{hooks.md,notifications.md:221-240,settings.md:155,admin-mcp.md,dashboard-sections/activity-monitor.md:112-602,api-reference/*.md} — docs to update.

## External references

- None. The work uses in-repo mechanisms only.

## Prior plans / specs consulted

- No prior Spektacular plans or specs exist in this project's store.
- Repo knowledge entries read:
  - changelog-fragment-exemptions: a `changelog.d/added-<slug>.md` fragment is needed.
  - docs-citation-guard: use `--fix`, never hand-edit.
  - ci-is-the-verdict and agent-pane-test-suite-hazard: no local tests.
  - go-workspace-two-modules.
  - dashboard-feature-flags: no flag needed; the feature is opt-in config.

## Open assumptions

- `obs.Title`, `obs.URL` and `obs.AuthorKind` are populated for every PR in the stage pass. If they are often empty, enrichment from the tracker cache is required.
- Chaining onto `SetPRMergedHook` / `SetPRClosedHook` keeps the merged-ledger consumer working (wrap rather than replace).
- `stagelabels.Transition.Changed` is false on a repeat observation of the same stage, so the stage pass does not re-emit every minute.
- A PR leaving the tracked set (Stage None) is reported by the merged/closed sinks, not as a stage change.
- The overlay generic carry keeps a new `notifications.pr_events` sub-block across reloads, which follows from `overlay_carry.go:399`.
- The hub heartbeat will keep excluding `notifications`. The new test pins this.

## Drafting assumptions

### Research against origin/v6, not the session branch (discovery)
- **Decision**: Researched a detached origin/v6 worktree (77dcb03); the session branch is v5-based and lacks the code the spec cites.
- **Rationale**: The user targets v6 and the hive defaults issues to v6.
- **Rejected**: Planning against the v5 worktree, where escalation, ownership transitions and your_turn do not exist.

### Hub requirement satisfied without hub push (discovery, user-confirmed)
- **Decision**: Hub-managed hives configure through the hub-proxied dashboard and the admin MCP. A test pins that hub sync never touches `notifications`.
- **Rationale**: The user chose this. The heartbeat syncs project keys only.
- **Rejected**: Adding a hub-side config push.

### Who may set personal watches and preferences (discovery, user-confirmed)
- **Decision**: Role read-write and above may manage their own watches and preferences. Hive-wide knobs (settle window, burst threshold, allowed channels) are owner-only.
- **Rationale**: The user chose this.
- **Rejected**: Any signed-in role; owner-only.

### Shared channel semantics (discovery, user-confirmed)
- **Decision**: One notice per channel per transition, naming every operator it is for. Dedupe is keyed per PR, transition and channel; "recipient" in the spec maps to the channel.
- **Rationale**: Channels are hive-wide webhooks and topics, so per-operator sends would duplicate posts.
- **Rejected**: A separate notice per operator.

### Chosen direction: hook transitions + durable PR notice store (architecture)
- **Decision**: Add `pr_stage_changed`/`pr_merged`/`pr_closed` transitions emitted from the stage pass, reroute and merge/close audit sink; gate them through a durable `/data` notice store (settle, ledger, watches, prefs, coalesce) and an extended `notify` action with `route: operators` and `channels`.
- **Rationale**: Reuses hook, CEL, rate-limit, Notifier and escalation plumbing as the spec requires; the stage pass fires with write-back off.
- **Rejected**: separate notifier sidecar (second system); emitting from your-turn/ownership transitions (misses merges/stalls, page-cache coupled); CEL trigger extension (kicks agents only).

### Conventions selected (architecture)
- **Decision**: Keep CI-only testing, two-module layout, changelog fragment, citation guard, generated index.html; drop agent-pane hazard (covered by CI-only) and others unrelated.
- **Rationale**: These are the ones the touched surfaces trip.
- **Rejected**: listing every knowledge entry.

### Managed dashboard-notify-pr-* hooks generated from settings (components)
- **Decision**: Settings regeneration creates managed hooks for the three PR transitions with `route: operators`, as today's `dashboard-notify-<ev>` hooks are generated.
- **Rationale**: Operators never write CEL; reuses syncNotificationHooks pattern.
- **Rejected**: hard-wiring notify outside hooks (bypasses rate limit and CEL).

### Ledger key includes to_stage (data_structures) — superseded at verification by occurrence key with entered_at
- **Decision**: Dedupe key is PR|transition|to_stage|channel; a PR returning to the same stage later after leaving it is a new transition only if the previous entry was cleared when the PR left that stage.
- **Rationale**: "Never send the same notice twice for one transition" while still telling about genuine re-entries after settle.
- **Rejected**: key on PR+transition only (would hide later real re-entries).

### Route and API naming pr_follow (data_structures)
- **Decision**: Use pr_follow / /api/pr-follow for watches.
- **Rationale**: "watch" collides with repo-watch tools and /api/upstream-watch on v6.
- **Rejected**: pr_watch.

### Hook slot becomes fan-out list (implementation_detail)
- **Decision**: Convert SetPRMergedHook/SetPRClosedHook single slots into an append list.
- **Rationale**: Merged ledger already occupies the slot; wrapping closures is fragile.
- **Rejected**: wrapping the existing closure at wire time.

### Ledger written on success; failures retry (implementation_detail) — superseded at verification by in_flight at-most-once ledger
- **Decision**: Record ledger only after a successful send; failed sends audit and retry next flush.
- **Rationale**: Satisfies no-duplicate without losing notices on transient channel errors.
- **Rejected**: write-ahead ledger (would drop notices on failure).

### Transitions fire raw; settle lives in the operator route (tasks)
- **Decision**: `pr_stage_changed` fires on every observed change; `route: operators` parks stage notices as pending and the flusher re-checks the current stage before sending.
- **Rationale**: Keeps transitions consistent with the other catalog entries, makes milestone 1 independent, and survives rate-limited cancellations.
- **Rejected**: settling before firing the transition (couples emitters to the notice store; custom hooks could not see raw changes).

### Stalled flag kept in memory, silent seed (tasks)
- **Decision**: Emitter seeds last-stalled per PR on first pass without firing.
- **Rationale**: Avoids a burst after restart; the notice ledger already dedupes.
- **Rejected**: persisting stalled flags (extra state for no user benefit).

### Default burst threshold 5 in 2 minutes; flusher every 30s (tasks)
- **Decision**: Defaults burst_threshold=5, burst_period=2m, flusher fixed(30s).
- **Rationale**: The spec left these values configurable without fixing defaults; 30s keeps settle accuracy within the 5-minute window.
- **Rejected**: per-minute flusher (settle latency up to 6 min).

### Channel names for existing single channels (tasks)
- **Decision**: Address today's single ntfy/slack/discord entries by kind name; push sinks by ntfy/pushover/pagerduty.
- **Rationale**: No multi-channel config exists; avoids a config migration.
- **Rejected**: introducing named channel lists.

### Reviewer fixes: at-most-once, occurrence identity, per-event prefs (verification)
- **Decision**: Per-event channels and filters (the spec requires it); ledger keyed by occurrence (`entered_at`) with durable in_flight state, so an unknown outcome is audited `delivery_unknown` and not resent; flush re-checks the stage visit and current eligibility and waits for a fresh pass after a restart; stalled has its own pending identity; coalescing applies after settle and also covers merge/close once the threshold is crossed.
- **Rationale**: Closes the gaps the fresh-eyes review found while keeping the spec's "never twice" promise.
- **Rejected**: write-after-success ledger (duplicates after a crash); clearing ledger entries on stage exit (misses exits the hive never saw).

## Rehydration cues

- `git worktree add --detach /tmp/v6r origin/v6`, then re-read: `src/pkg/hooks/transition.go`, `src/cmd/hive/hookwire.go`, `src/pkg/github/automerge/automerge_stage_labels.go:2240-2440`, `src/pkg/dashboard/audit.go:200-410`, `src/pkg/dashboard/api_governor.go:1520-1700`, `src/pkg/adminmcp/tools_stage_labels_ops.go`, `src/pkg/dashboard/merged_ledger.go`.
- Run `spektacular spec file read 20261218163800-08d414d7-operator-pr-notifications`.
- Run `spektacular plan file read 20261218163800-08d414d7-operator-pr-notifications research`.
