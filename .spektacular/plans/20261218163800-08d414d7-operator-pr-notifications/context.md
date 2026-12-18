---
created_date: "2026-12-18"
document_status: final
closed_date: "2026-12-18"
---

# Context: 20261218163800-08d414d7-operator-pr-notifications

## Current State Analysis

All references are to hivecommons/hive at origin/v6 (77dcb03); this session's branch is v5-based and lacks most of these surfaces.

- Outbound channels exist: ntfy, Slack, Discord via `src/pkg/notify/notify.go:82-98` (fan-out only, no targeting) and escalation sinks (ntfy/Pushover/PagerDuty push, daily in-memory email digest) via `src/pkg/escalate/dispatcher.go:149`, `src/pkg/escalate/email.go:49-54,96`.
- Settings → Notifications is owner-only and hive-wide with a fixed event list (`src/pkg/dashboard/api_governor.go:1528`) regenerated as `dashboard-notify-<ev>` hooks (`:1672-1689`); none is a PR event.
- Hooks have a closed catalog of 11 transitions (`src/pkg/hooks/transition.go:106-186`), none for PR stage, merge or close; the notify action cannot target a channel (`src/pkg/hooks/action.go:99-101`).
- The stage pass observes every PR stage at `src/pkg/github/automerge/automerge_stage_labels.go:2264` before the gated GitHub write; stalled is a computed health flag (`src/pkg/stagelabels/store.go:3860`).
- Merges and closes land in a deduped audit sink with single-slot hooks already used by the merged ledger (`src/pkg/dashboard/audit.go:222-252`, `merged_ledger_server.go:37-38`).
- There is no per-operator server-side preference store and no per-PR watch; viewer prefs live in browser localStorage. Identity is `X-Hive-User`/`X-Hive-Role` via `requestUser` (`src/pkg/dashboard/audit.go:817`).
- Hub heartbeat syncs only project keys (`src/pkg/hub/heartbeat.go:513-540`).

## Per-Task Technical Notes

All paths are in the `hive` repo, at **origin/v6** (verified at 77dcb03). Implementation must branch from v6.

### Task: Add PR hook transitions
- `src/pkg/hooks/transition.go:106` — add `TransitionPRStageChanged`, `TransitionPRMerged` and `TransitionPRClosed` constants beside the existing ones. Add `catalogEntry` rows (`:114-186`), following the recipe at `:55-59`. Document the attribute keys in Payload `Attrs` (`:231-281`): repo, number, title, url, author, author_kind, from_stage, to_stage, observed_at, merged_by, merge_path, closed_by.
- `src/pkg/hooks/predicate.go:43-69` — confirm `t.attr()` exposes the new keys; add CEL examples to the predicate tests.
- `src/pkg/hooks/registry_test.go:195-227` — extend the closed-set pin.
- `src/pkg/hooks/docsyaml_test.go` — keep the docs YAML parity.
- `src/docs/hooks.md` — add the three transitions, their attributes, and a note that `pr_stage_changed` is raw (unsettled) unless the hook uses `route: operators`.
- **Complexity**: Low. **Token estimate**: ~25k. **Agent strategy**: single agent, sequential.

### Task: Emit stage and stalled changes from the stage pass
- `src/pkg/github/automerge/automerge_stage_labels.go:2264` — after `tr = store.ObserveHead(...)` in `ApplyStageLabels` (`:1578`), when `tr.Changed && !tr.Suppressed` (`src/pkg/stagelabels/store.go:843`), fire `pr_stage_changed` with `entered_at` from the stage store's `Record.EnteredAt` (`src/pkg/stagelabels/store.go:1006`, `Get`) and the other attributes from `obs` (`src/pkg/stageengine/prstage/types.go:139-167`). Fire through an injected `hooks.Dispatcher` (or nil-safe emitter func), following the hookwire emitter template `src/cmd/hive/hookwire.go:171`.
- Same file, near the `pending` slice (~`:2390`) — diff `want.Stalled` against an in-memory `map[prKey]bool`. Seed the map without firing on the first pass after start. Fire on a flip (`to_stage=stalled` / `from_stage=stalled`).
- Same file, `:1582-1584` — the pass is skipped when the `governor.labels.stage` policy is disabled. Document that no stage events fire then; emitting stays before the write-back gate.
- `src/pkg/dashboard/api_repo_item_decision_reroute.go:85` — fire `pr_stage_changed` when `store.Observe(..., ReturnedToContributor, "operator-action")` reports a change.
- `src/cmd/hive/hookwire.go:72-248` — wire the dispatcher into the automerge stage pass and the dashboard reroute.
- `src/pkg/stagelabels/store.go:843,1016-1021` — use `Transition.Changed` from here; no change is needed.
- Tests: table tests beside `automerge_stage_labels*_test.go` with a fake dispatcher, covering change, repeat, stalled flip, first-pass silence and write-back disabled.
- **Complexity**: Medium. **Token estimate**: ~45k. **Agent strategy**: 2 parallel agents (stage pass; reroute plus wiring), then one integrates.

### Task: Emit merge and close transitions
- `src/pkg/dashboard/audit.go:222-252,393-403` — change `onPRMerged` / `onPRClosed` from single funcs to slices. `SetPRMergedHook` / `SetPRClosedHook` keep replacing slot 0, for compatibility, and new `AddPRMergedHook` / `AddPRClosedHook` append. Call every hook outside the lock, recovering per hook.
- `src/pkg/dashboard/merged_ledger_server.go:37-38` — keep the ledger registration unchanged.
- New emitter registration in `src/cmd/hive/hookwire.go`: build `pr_merged` attributes from the audit entry. The merge path comes from `src/pkg/github/attribution.go:234-250`; the external attribution (hive, other_automation, human, unknown) from `prchurn.go:174-186`; the actor from `pr_terminal_enrichment.go`; a dashboard merge's operator from the `repo_item_decision_merge` audit (`src/pkg/dashboard/api_repo_item_decision.go:827`).
- `src/pkg/dashboard/stage_tracker.go:362-502` — look up title, URL and author for closed PRs. Use the author-kind helper at `:1467`.
- Tests: the merged ledger is still written; one firing per deduped merge or close; a hook panic does not stop the other hooks.
- **Complexity**: Medium. **Token estimate**: ~35k. **Agent strategy**: single agent, sequential.

### Task: Build the PR notice store and engine
- New package `src/pkg/prnotice/`:
  - `store.go`: a versioned JSON `NoticeStore` written with `atomicfile.WriteFile` (`src/pkg/atomicfile/atomicfile.go:48`), modelled on `src/pkg/dashboard/merged_ledger.go:42,277-500`. A corrupt file is logged and replaced with an empty store. File `/data/pr-notices.json`, mode 0600.
  - `engine.go`: `Handle(transition, attrs)` resolves the audience, parks stage items as pending, or delivers merge/close. `Flush(now, currentStage func(key) (stage, stalled bool))` delivers due pending items.
  - `audience.go`: the watch and filter rule from the spec, evaluated per event (`EventPref`) and re-evaluated at flush time.
  - `pending.go`: separate stage and health (stalled) pending identities. Flush re-checks the same stage and `entered_at` (or still stalled) through an injected lookup, waits until a stage pass has run since start, and re-checks that the hive is still enabled.
  - `ledger.go`: the key is `occurrence|channel`, where the occurrence is `repo#number|transition|to_stage|entered_at` (merge/close: `repo#number|transition`). States are `in_flight` (written durably before the send), `sent` and `failed` (retried). At load, `in_flight` entries become audited `delivery_unknown`. Entries for PRs merged or closed more than 30 days ago are pruned.
  - `coalesce.go`: per-channel burst window. Notices before the threshold stay individual; after it is crossed, the rest of the period, including merge/close, goes into one summary at the end of the period.
  - `render.go`: title and body naming PR, stages, author and kind, merger and path, URL, and the "for: @ops" line.
  - `audit.go`: `notify_pr_sent` / `notify_pr_suppressed` through an injected audit func.
- Precedents: durable once-per dedupe `src/pkg/dashboard/pr_throughput_counters.go:593-604`; sent keys `src/pkg/hub/github_activity.go:162-165,734`; debounce `src/pkg/stageengine/debounce.go:9-23`.
- Interfaces: a `Clock` and a `Sender` (`Send(ref ChannelRef, title, body string, prio int) error`). The package does not import GitHub clients. A test asserts that with an import check.
- Tests: deterministic table tests for every rule in the plan's Testing Approach.
- **Complexity**: High. **Token estimate**: ~80k. **Agent strategy**: parallel analysis (store and ledger; audience and coalesce; render and audit), then sequential integration by one agent.

### Task: Add targeted delivery to notify and escalation
- `src/pkg/notify/notify.go:82-98` — add `SendTo(kind, name, title, msg, priority) Outcome` that calls only the named channel. The existing `sendNtfy`/Slack/Discord helpers return nothing (`notify.go` `:41` onward), so factor them into result-returning variants that `Send` keeps calling and ignoring. Surface the existing per-channel cooldown as `rate_limited` (see `notify_rate_limit_test.go`, `notify_webhook_rate_limit_test.go`). `Send` is unchanged.
- `src/pkg/config/notifications_config.go:3` — add channel names where needed so channels can be addressed. Use today's single ntfy, Slack and Discord entries as names `ntfy`, `slack` and `discord`.
- `src/pkg/escalate/dispatcher.go:149` — add `DispatchTo(sinkName string, ev Event, done func(Outcome))`, which bypasses severity routing for one registered sink (`:66`) and calls `done` when the worker has finished the send, or with failed when the event is dropped (`recordDropped`, `:236`). `Dispatch` is unchanged.
- `src/pkg/escalate/push.go:41,85,123` — expose sink names (ntfy, pushover, pagerduty).
- `src/pkg/escalate/email.go:49-54,80-96` — at digest time, pull PR digest items from a provider func (the `prnotice` store's `DigestItems(user)`) for operators whose `email_digest` is still on, and call `ClearDigest` only after a successful send, so items survive a restart.
- `src/cmd/hive/escalation_runtime.go:73-131` — expose the dispatcher to the prnotice `Sender` adapter.
- Tests: targeted vs. fan-out on fake channels; the escalation sink-name routing; the digest including items after the store reloads.
- **Complexity**: Medium. **Token estimate**: ~45k. **Agent strategy**: 2 parallel agents (notify; escalate), then sequential adapter wiring.

### Task: Wire the operator route, settle flusher and PR events settings
- `src/pkg/hooks/action.go:99-101,189-203` — the notify action accepts params `route: operators` and `channels: [...]`. When `route` is set it calls the prnotice engine `Handle`; otherwise it keeps the existing behaviour. Validate the params in `src/pkg/hooks/registry.go:165`.
- `src/pkg/hooks/dispatcher.go:22-36,252-261` — when a PR transition is rate-limited, call the prnotice audit with reason `rate_limit` as well as the existing `hook_rate_limited` row.
- `src/pkg/config/notifications_config.go:3` — add `PREvents PREventsConfig` (`yaml:"pr_events"`) with enabled=false, settle_window=5m, burst_threshold=5, burst_period=2m and allowed_channels empty. The overlay already carries `notifications` (`src/pkg/config/overlay_carry.go:399,438-443`).
- `src/pkg/dashboard/api_governor.go:1528,1672-1689` — keep `hiveNotificationEvents`. When `pr_events.enabled`, `syncNotificationHooks` also creates the managed hooks `dashboard-notify-pr-stage-changed`, `-pr-merged` and `-pr-closed` with `route: operators`; disabling removes them.
- `src/cmd/hive/sweep_workers.go:206` — register a `fixed(30s)` `pr-notice-flush` job calling `engine.Flush` with a stage lookup via `src/pkg/stagelabels/store.go:1006` (`Get`) plus the stalled check (`:3860`).
- `src/cmd/hive/hookwire.go` — construct the prnotice engine (store path under the data dir, clock, Sender adapter, audit) and pass it to the notify action.
- `src/docs/notifications.md` — add a "PR events" section after `### GitHub activity feed` covering the knobs, settle, coalescing, channels, the audit and default-off.
- Tests: an end-to-end test with a fake channel for each transition; restart (reload) delivers pending; disabled sends nothing; existing notify hooks unchanged.
- **Complexity**: High. **Token estimate**: ~60k. **Agent strategy**: parallel analysis, sequential integration.

### Task: Add PR notification and follow APIs
- New `src/pkg/dashboard/api_pr_notifications.go` with these routes:
  - `GET/PUT /api/notifications/pr-events`: owner only, like `api_governor.go:1530,1566`.
  - `GET/PUT /api/notifications/pr-prefs`: the caller's own prefs, read-write and above.
  - `GET /api/pr-follow` and `POST /api/pr-follow`: the caller's follows; writes need read-write and above.
- Identity via `requestUser` (`src/pkg/dashboard/audit.go:817`); roles via `RoleAtLeast` (`src/pkg/config/dashboard_config.go:268-297`).
- Register the routes in `src/pkg/dashboard/api.go:412` (near Hold). Wrap `POST /api/pr-follow` in `recordOperatorAction` (`operator_actions.go:608`).
- A shared service, `src/pkg/dashboard/pr_notifications_service.go`, does validation (known repos, stages and channels within `allowed_channels`) for both the dashboard and the MCP.
- `dashboard/openapi.json` — add the routes, enforced by `src/pkg/dashboard/openapi_route_parity_test.go:19`.
- `src/docs/api-reference/configuration.md` — document the routes. Fix citations with `python3 src/scripts/check-docs-citations.py --fix`.
- `src/pkg/hub/heartbeat.go:513-540` — no change. Add a test in `src/pkg/hub/heartbeat_test.go` asserting that applying a heartbeat leaves `notifications.pr_events` and the prnotice store untouched.
- Tests: role matrix (owner, read-write, merger, read); one operator cannot edit another's prefs.
- **Complexity**: Medium. **Token estimate**: ~45k. **Agent strategy**: single agent, sequential.

### Task: Add admin MCP PR notification tools
- `src/pkg/adminmcp/tools_settings.go:31-57` — add a `pr_notifications` section (pr-events, own prefs, own follows). Update `settingsReadExcludedRoutes` in `src/pkg/dashboard/admin_mcp_settings_test.go`.
- New `src/pkg/adminmcp/tools_pr_notifications_ops.go` — `pr_events_set`, `pr_prefs_set` and `pr_follow_set` via `write_contract.go:20-71`, modelled on `tools_stage_labels_ops.go:18,36,336,342` and `tools_claim_release_ops.go:26-76`. The confirm step replays with the caller's headers (`src/pkg/dashboard/admin_mcp.go:63-80,480-489`).
- `src/pkg/adminmcp/tools_agent_ops.go:26-56` — register the ops in `DefaultWriteOps`.
- `src/pkg/adminmcp/tools_audit.go:21` — confirm the `notify_pr_` prefix filter works, and add an example.
- `src/docs/admin-mcp.md` — document the section and the ops.
- Tests: preview changes nothing; confirm matches the dashboard PUT; role denial.
- **Complexity**: Medium. **Token estimate**: ~35k. **Agent strategy**: single agent, sequential.

### Task: Add the PR events panel to notification settings
- `src/pkg/dashboard/static-src/js/config-governor.js:2665-2766` — add the PR events panel under the existing notification checkboxes:
  - an owner block (enable, settle, burst, allowed channels);
  - a "My PR notifications" block (events, channels, repo/stage/author/author-kind chips, "No filters = only PRs I watch" hint);
  - a watched list with Unwatch;
  - recent notices from `/api/audit?action=notify_pr_`.
- If the panel is large, put it in a new module `static-src/js/config-pr-notifications.js` listed in `static-src/manifest.txt`. Regenerate the committed `static/index.html` (checked by `TestIndexHTMLIsGenerated`).
- `src/docs/settings.md` — document the panel.
- `changelog.d/added-operator-pr-notifications.md` — a single `- ` bullet.
- Tests: `node --test` for the form serialisation and role-gated rendering.
- **Complexity**: Medium. **Token estimate**: ~50k. **Agent strategy**: single agent, sequential.

### Task: Add the Watch row action to the Activity monitor
- `src/pkg/dashboard/static-src/js/tracker-actions.js:564,636-638,1627-1640,2743` — add a Watch/Unwatch menu entry modelled on Hold, gated to read-write and above, posting `/api/pr-follow`. Add an eye badge beside the stage chip.
- The viewer's follows come from `GET /api/pr-follow`, loaded once and refreshed on the SSE `stage-tracker` seq. They are not added to the shared `/api/stage-tracker` body (`stage_tracker_build.go:1304`).
- `src/pkg/dashboard/row_action_result.go:56-80` — add the `watched`/`unwatched` results.
- `src/docs/dashboard-sections/activity-monitor.md` — document Watch.
- Regenerate `static/index.html` if the manifest changes.
- Tests: `node --test` for menu visibility by role, toggle state and badge.
- **Complexity**: Low. **Token estimate**: ~30k. **Agent strategy**: single agent, sequential.

## Testing Strategy

CI is the only verdict; locally only `gofmt -l` on changed files. Per task:

- **Add PR hook transitions** — catalog closed-set and docs-yaml tests; predicate tests reading each new attribute.
- **Emit stage and stalled changes from the stage pass** — fake-dispatcher table tests: change fires once, repeat none, stalled flip both ways, first pass after start silent, write-back disabled still fires; reroute fires.
- **Emit merge and close transitions** — merged ledger still written; one firing per deduped merge/close with merger and path; closed PR enriched; a panicking hook does not block others.
- **Build the PR notice store and engine** — deterministic clock/sender tests for audience rule, settle flap and settle success, rate-limited cancellation caught by re-check, occurrence ledger across reload and crash (delivery_unknown), retry on definite failure, re-entry with new entered_at, per-event prefs, deferred re-check of watches/prefs/enablement, fresh-pass gate after restart, separate stalled and stage pending, rendered fields per event, coalescing (individual before threshold, summary after, including merge/close) and digest, shared-channel naming, one audit row per outcome, corrupt-file load, no GitHub import.
- **Add targeted delivery to notify and escalation** — targeted vs fan-out with sent/rate_limited/failed outcomes, sink-name routing with completion outcome, digest items after reload and not sent when digest is off, existing behaviour unchanged.
- **Wire the operator route, settle flusher and PR events settings** — end to end per transition through dispatch to a fake channel; pending delivered after reload; default config sends nothing; legacy notify hooks unchanged; rate-limit audit row.
- **Add PR notification and follow APIs** — role matrix; cross-operator edit denied; openapi parity; hub heartbeat leaves settings untouched.
- **Add admin MCP PR notification tools** — preview no-op; confirm equals dashboard PUT; role denial; settings_read sync test; audit prefix filter.
- **Add the PR events panel to notification settings** — `node --test` form serialisation and role gating; `TestIndexHTMLIsGenerated`.
- **Add the Watch row action to the Activity monitor** — `node --test` menu visibility, toggle, badge.

Success metrics and manual items are mapped in plan.md § Testing Approach.

## Project References

- Spec: `20261218163800-08d414d7-operator-pr-notifications` (spektacular spec store).
- Design documents: none.
- Knowledge entries consulted (`src/docs/knowledge/`): CI is the verdict, two-module workspace, changelog exemptions, citation guard, dashboard feature flags / generated index, agent-pane test hazard.
- Repo: `hive` (root: this worktree; code researched at origin/v6 77dcb03).

## Token Management Strategy

| Tier | Token Budget | Agent Strategy |
|------|-------------|----------------|
| Low | ~10k | Single agent, sequential |
| Medium | ~25k | 2-3 parallel agents |
| High | ~50k+ | Parallel analysis, sequential integration |

## Migration Notes

No data migration. New settings default to off and new state lives in a new file (`/data/pr-notices.json`) created on first write; an upgrade sends nothing. The audit hook slot change keeps `SetPRMergedHook`/`SetPRClosedHook` semantics for existing callers.

## Performance Considerations

The stage pass already runs about once a minute over every PR; the emitter adds a map lookup and an in-process hook fire per changed PR only. The flusher runs every 30 s over pending items (bounded by PRs in settle). The store is one JSON file rewritten atomically on change; the ledger is pruned of entries for PRs merged or closed more than 30 days ago to bound its size.
