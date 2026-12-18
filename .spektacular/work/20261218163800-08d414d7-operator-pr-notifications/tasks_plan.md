### Milestone 1 tasks

#### - [ ] Task: Add PR hook transitions
**Id:** b521692b-684c-429d-bc31-58c37998e8a4
**Repo:** hive
**Depends on:** none
**Execution:** agent

Add `pr_stage_changed`, `pr_merged` and `pr_closed` to the closed hook transition catalog. Define the PR attributes each one carries, so hooks and CEL `when:` can read them. Update the hooks documentation and the tests that pin the catalog.

*Technical detail:* [context.md#task-add-pr-hook-transitions](./context.md#task-add-pr-hook-transitions)

**Acceptance criteria**:
- [ ] A hook can be configured `on: pr_stage_changed`, `pr_merged` or `pr_closed`, and the config loader accepts it.
- [ ] CEL `when:` expressions can read every documented PR attribute, including repo, number, stages, author kind, merger and merge path.
- [ ] The hooks documentation lists the three transitions and their attributes, and the catalog tests agree with it.

#### - [ ] Task: Emit stage and stalled changes from the stage pass
**Id:** feb2ecbd-1248-4bfd-8b0d-b6305e78732d
**Repo:** hive
**Depends on:**
- b521692b-684c-429d-bc31-58c37998e8a4 — Add PR hook transitions
**Execution:** agent

Fire `pr_stage_changed` when the stage pass sees a PR's stage change or its stalled flag flip, and when an operator reroutes a PR. Emitting happens before, and independently of, the gated GitHub label write, so it works on hives with stage write-back off. Nothing is written to GitHub.

*Technical detail:* [context.md#task-emit-stage-and-stalled-changes-from-the-stage-pass](./context.md#task-emit-stage-and-stalled-changes-from-the-stage-pass)

**Acceptance criteria**:
- [ ] A real stage change fires exactly one `pr_stage_changed` with from and to stages, and a repeat observation fires none.
- [ ] Stalled entering and leaving each fire once, and the first pass after a restart fires nothing.
- [ ] An operator reroute fires a `pr_stage_changed` to returned-to-contributor.
- [ ] Events still fire when stage write-back to GitHub is disabled, and no GitHub write is added.

#### - [ ] Task: Emit merge and close transitions
**Id:** 3161176e-72b0-4965-828e-5d2faef2a9e7
**Repo:** hive
**Depends on:**
- b521692b-684c-429d-bc31-58c37998e8a4 — Add PR hook transitions
**Execution:** agent

Turn the merge and close audit hooks into a list, so the merged ledger and the new emitter both receive each deduped merge or close. Fire `pr_merged` with merger and merge path, and fire `pr_closed`. Fill a closed PR's missing title, URL and author from the stage tracker.

*Technical detail:* [context.md#task-emit-merge-and-close-transitions](./context.md#task-emit-merge-and-close-transitions)

**Acceptance criteria**:
- [ ] Each merge fires one `pr_merged` naming who merged it and by which path (sweep, queue, relay, forge, dashboard or external).
- [ ] Each close without merge fires one `pr_closed` with title, URL and author.
- [ ] The merged ledger records merges exactly as before.

### Milestone 2 tasks

#### - [ ] Task: Build the PR notice store and engine
**Id:** 533b630d-b85a-4c7d-81d4-d86e665a7f1a
**Repo:** hive
**Depends on:** none
**Execution:** agent

Create the PR notice package. It holds a durable store on `/data` for preferences, watches, pending stage and stalled items, the at-most-once ledger, burst windows and digest items. Its engine resolves the audience, applies settle, dedupe and coalescing, and writes audit rows. The engine takes a clock and a sender interface, so CI tests are deterministic.

*Technical detail:* [context.md#task-build-the-pr-notice-store-and-engine](./context.md#task-build-the-pr-notice-store-and-engine)

**Acceptance criteria**:
- [ ] Watched PRs always reach their watchers. An unwatched PR reaches an operator only when it matches their filters. With no filters, only watched PRs notify.
- [ ] A stage flap inside the settle window sends nothing. A settled stage sends once. Merges and closes skip the settle window.
- [ ] No transition occurrence is sent twice on a channel, even after a reload or a crash mid-send. A definite failure is retried, and an unknown outcome is audited rather than resent.
- [ ] Each operator chooses channels and filters per event. A deferred notice is re-checked against the PR's current stage visit and the operator's current watches and preferences before it is sent.
- [ ] Every notice carries the fields the spec lists for its event.
- [ ] A burst over the configured threshold becomes one summary per channel, and one notice per channel names every operator it is for.
- [ ] Every send and every suppression writes one audit row, with reason settle, dedupe, rate_limit, scope, channel_disabled or delivery_unknown.
- [ ] A missing or corrupt store file loads as empty without crashing.

#### - [ ] Task: Add targeted delivery to notify and escalation
**Id:** 28f37434-d76e-4772-8956-9aa4d64595c4
**Repo:** hive
**Depends on:**
- 533b630d-b85a-4c7d-81d4-d86e665a7f1a — Build the PR notice store and engine
**Execution:** agent

Let a PR notice be sent to one named channel instead of every channel. Add a targeted send to the Notifier for ntfy, Slack and Discord. Add an addressed enqueue to the escalation dispatcher for a push sink (ntfy, Pushover, PagerDuty) or the email digest, with PR digest items read back from the notice store so they survive a restart.

*Technical detail:* [context.md#task-add-targeted-delivery-to-notify-and-escalation](./context.md#task-add-targeted-delivery-to-notify-and-escalation)

**Acceptance criteria**:
- [ ] A targeted send reaches only the named ntfy, Slack or Discord channel and reports whether it was sent, rate-limited or failed.
- [ ] An addressed escalation notice reaches only the named push sink and reports its outcome.
- [ ] PR items waiting for the email digest are still included after a restart, are cleared only after the digest is sent, and are not sent to an operator who has turned the digest off.
- [ ] Existing fan-out notifications and escalations behave exactly as before.

#### - [ ] Task: Wire the operator route, settle flusher and PR events settings
**Id:** 45d17404-fc9e-4aed-9ce9-95500dbb832e
**Repo:** hive
**Depends on:**
- b521692b-684c-429d-bc31-58c37998e8a4 — Add PR hook transitions
- 533b630d-b85a-4c7d-81d4-d86e665a7f1a — Build the PR notice store and engine
- 28f37434-d76e-4772-8956-9aa4d64595c4 — Add targeted delivery to notify and escalation
- feb2ecbd-1248-4bfd-8b0d-b6305e78732d — Emit stage and stalled changes from the stage pass
- 3161176e-72b0-4965-828e-5d2faef2a9e7 — Emit merge and close transitions
**Execution:** agent

Add `route: operators` and `channels` to the notify hook action, so it hands PR transitions to the notice engine. Add the settle flusher as a fixed-interval sweep job that re-checks each PR's stage visit and waits for a fresh stage pass after a restart. Add the owner's `notifications.pr_events` settings, off by default, whose saving regenerates the managed `dashboard-notify-pr-*` hooks. Document the result in the notifications docs.

*Technical detail:* [context.md#task-wire-the-operator-route-settle-flusher-and-pr-events-settings](./context.md#task-wire-the-operator-route-settle-flusher-and-pr-events-settings)

**Acceptance criteria**:
- [ ] With PR events enabled and an operator watching a PR, each listed transition reaches that operator's chosen channel once.
- [ ] A pending stage notice is delivered after a restart once its window passes, and is dropped if the PR has left the stage.
- [ ] On a hive that has not enabled PR events, or an operator who has not opted in, nothing is sent.
- [ ] Notify hooks without the new parameters behave exactly as before, and the existing hook rate limit still applies.
- [ ] The notifications docs describe PR events, the settle window, coalescing and the channels.

#### - [ ] Task: Add PR notification and follow APIs
**Id:** d8e5e7eb-9792-4d2c-ba4d-2a16f7e73e48
**Repo:** hive
**Depends on:**
- 533b630d-b85a-4c7d-81d4-d86e665a7f1a — Build the PR notice store and engine
- 45d17404-fc9e-4aed-9ce9-95500dbb832e — Wire the operator route, settle flusher and PR events settings
**Execution:** agent

Add dashboard endpoints for the owner's PR events knobs, each operator's own preferences, and per-viewer PR follows (watches). They share one validation and role-check service with the admin MCP. Add the routes to the API description and reference. Add a test pinning that hub heartbeat sync never carries these settings.

*Technical detail:* [context.md#task-add-pr-notification-and-follow-apis](./context.md#task-add-pr-notification-and-follow-apis)

**Acceptance criteria**:
- [ ] An owner can read and change the hive-wide PR events settings, and nobody else can change them.
- [ ] A read-write or higher operator can read and change only their own preferences and follows. A read-only operator cannot change them.
- [ ] Every new route appears in the API description and reference.
- [ ] Hub heartbeat sync never changes PR events settings or operator preferences.

#### - [ ] Task: Add admin MCP PR notification tools
**Id:** ef4fc33c-322e-4450-81b3-b4b5a0be6660
**Repo:** hive
**Depends on:**
- d8e5e7eb-9792-4d2c-ba4d-2a16f7e73e48 — Add PR notification and follow APIs
**Execution:** agent

Add a `pr_notifications` section to the admin MCP settings read. Add preview/confirm write ops `pr_events_set`, `pr_prefs_set` and `pr_follow_set` that go through the same endpoints and role rules as the dashboard. Let the audit log tool filter the new `notify_pr_*` rows. Document the tools.

*Technical detail:* [context.md#task-add-admin-mcp-pr-notification-tools](./context.md#task-add-admin-mcp-pr-notification-tools)

**Acceptance criteria**:
- [ ] An admin MCP client can read every PR notification setting, its own preferences and its watches.
- [ ] Each write shows a preview first and changes nothing until confirmed, and the confirmed result matches the same change made in the dashboard.
- [ ] The audit log tool can list sent and suppressed PR notices with their reasons.

### Milestone 3 tasks

#### - [ ] Task: Add the PR events panel to notification settings
**Id:** 99fea391-e68c-40cc-97d0-4653301190dc
**Repo:** hive
**Depends on:**
- d8e5e7eb-9792-4d2c-ba4d-2a16f7e73e48 — Add PR notification and follow APIs
**Execution:** agent

Add a PR events panel to Settings → Notifications. It has an owner-only hive-wide block; a "My PR notifications" block with one row per event, each with its own channel checkboxes and repo, stage, author and author-kind filters, plus "copy to all events" and the email digest opt-in; the operator's watched PRs with Unwatch; and a recent-notices list showing why each notice was sent or suppressed. Update the settings docs and add the changelog fragment.

*Technical detail:* [context.md#task-add-the-pr-events-panel-to-notification-settings](./context.md#task-add-the-pr-events-panel-to-notification-settings)

**Acceptance criteria**:
- [ ] An owner can enable PR events and set the settle window, burst limits and allowed channels without writing CEL.
- [ ] Each read-write operator can choose, for each event, its channels and filters without writing CEL, and sees that no filters means watched PRs only. Saved settings read back the same.
- [ ] The panel lists the operator's watched PRs and recent PR notices with their sent or suppressed reason.
- [ ] The settings docs and the changelog describe the panel.

#### - [ ] Task: Add the Watch row action to the Activity monitor
**Id:** 9f567be9-c186-440f-a90f-796f539d018a
**Repo:** hive
**Depends on:**
- d8e5e7eb-9792-4d2c-ba4d-2a16f7e73e48 — Add PR notification and follow APIs
**Execution:** agent

Add Watch / Unwatch to each PR row's action menu in the Activity monitor, and an eye badge on rows the viewer watches. Load the viewer's watches from the per-viewer follow endpoint, not the shared stage-tracker body. Update the Activity monitor docs.

*Technical detail:* [context.md#task-add-the-watch-row-action-to-the-activity-monitor](./context.md#task-add-the-watch-row-action-to-the-activity-monitor)

**Acceptance criteria**:
- [ ] A read-write operator can watch or unwatch a PR from its row, and the change is recorded as an operator action.
- [ ] Watched rows show the eye badge only for the operator who watches them.
- [ ] Read-only viewers do not see the action.
- [ ] The Activity monitor docs describe Watch.
