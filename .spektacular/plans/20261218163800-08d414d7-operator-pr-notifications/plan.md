---
created_date: "2026-12-18"
document_status: final
closed_date: "2026-12-18"
---

# Plan: 20261218163800-08d414d7-operator-pr-notifications

<!-- Metadata -->
<!-- Created: 2026-12-18T16:58:35Z -->
<!-- Commit: ee3ec51eb827883c3763ef762ff000d8d9ac3b57 (session branch; code research at origin/v6 77dcb03) -->
<!-- Branch: hive-session/e337663384d4 (implementation targets v6) -->
<!-- Repository: hivecommons/hive -->

## Overview

This plan delivers opt-in operator notifications for individual pull request progress in hive v6: a PR merging or closing, being sent back (071/072), stalling, being parked for a decision (085) or becoming ready for a person to merge (090). Operators today must keep the Activity monitor open to learn this; with this plan they watch a PR (or set repo, stage and author filters) and get one settled, deduplicated notice on ntfy, Slack, Discord, escalation push or the email digest, set from the dashboard or admin MCP without CEL. It reuses the hook, notify and escalation plumbing, never writes to GitHub, is off by default, and audits every notice sent or suppressed.

## Conventions

- **CI is the only test verdict; locally run only `gofmt -l`** — every task ships tests that run in CI, not in the session or an agent pane.
- **Two-module workspace (src/ module layout)** — new packages and imports must sit in the module that owns hooks, dashboard and automerge.
- **Changelog fragment `changelog.d/added-<slug>.md` with a single `- ` bullet** — the feature is a user-visible src/ change.
- **docs file:line citations are fixed with `check-docs-citations.py --fix`, never by hand** — hooks.md, notifications.md, settings.md and api-reference change.
- **Dashboard feature flags and generated `static/index.html`** — the Settings panel and Watch action add frontend modules, so the manifest-generated index must be regenerated and committed.

## Architecture & Design Decisions

All work lands in the single registered repo, hivecommons/hive, on the **v6** branch (the code this plan cites exists only on v6). The feature is built as three new closed-catalog hook transitions, `pr_stage_changed`, `pr_merged` and `pr_closed` (src/pkg/hooks/transition.go), fed by the places that already know about PR state: the stage pass in `ApplyStageLabels` (src/pkg/github/automerge/automerge_stage_labels.go, at `store.ObserveHead`, before the gated GitHub write so it works with write-back off), the operator reroute (src/pkg/dashboard/api_repo_item_decision_reroute.go), and the deduped merge/close audit sink (`SetPRMergedHook` / `SetPRClosedHook` in src/pkg/dashboard/audit.go, chained so the merged ledger keeps working). PR fields (repo, number, title, URL, author, author kind, from/to stage, merger, merge path) travel in the existing `Payload.Attrs`, so CEL `when:` and the existing per-hook rate limiter apply unchanged. Stalled is a health label, not a stage, so the emitter diffs it itself and reports entering it as `to_stage=stalled` and leaving it as `from_stage=stalled`. Transitions fire as soon as a change is observed, like every other hook transition; a hand-written hook sees the raw change.

Between the emitters and the notify action sits one durable **PR notice store** on `/data` (atomic JSON, modelled on merged_ledger.go): per-operator watches and preferences, pending stage items with their settle deadline, an at-most-once ledger keyed by transition occurrence (PR, transition, stage and the stage visit's entered-at time) and channel, and per-channel burst counters. When the notify action runs in its new `route: operators` mode, stage-based events become pending items held for the settle window (default 5 minutes); a later change for the same PR cancels them, and a `fixed(d)` sweep job delivers due items only after re-checking the PR's current stage visit in the stage store, so a pending notice survives a restart and a flap sends nothing. Merge and close skip the settle window. The `notify` action gains an optional `route: operators` mode and a `channels` list: it computes the audience (watchers of the PR, plus operators whose per-event filters match; no filters means watched only), re-checking deferred notices against the PR's current stage visit and current preferences, sends **one notice per channel naming every operator it is for**, skips channels already in the ledger for that occurrence, and coalesces a burst over the configured threshold into one summary per channel. Delivery reuses `Notifier` (new `SendTo` for named ntfy/Slack/Discord) and the escalation dispatcher (push sinks and the email digest, with PR digest items held in the notice store so they survive a restart). Every send and every suppression (settle, dedupe, rate_limit, scope, channel_disabled, delivery_unknown) writes a `notify_pr_sent` / `notify_pr_suppressed` audit row.

![PR notice flow from stage pass and merge sink through settle, hook dispatch, audience, dedupe and coalescing to channels](images/pr-notice-flow.svg)

Configuration splits by role. Hive-wide knobs (enable, settle window, burst threshold and period, allowed channels) live under `notifications.pr_events` in the dashboard overlay and are owner-only, like today's Settings → Notifications. Per-operator choices (for each event: its channels and repo/stage/author/author-kind filters; the email digest opt-in; watches) live in the notice store, keyed by `X-Hive-User`, and need read-write or above. The dashboard gets a PR events panel in Settings → Notifications and a Watch / Unwatch row action on the Activity monitor (modelled on Hold, served from a per-viewer endpoint because `/api/stage-tracker` is a shared cached body); the admin MCP gets a read section plus preview/confirm write ops named `pr_follow_*` to avoid colliding with the existing repo-watch tools. Hub-managed hives reach all of this through the hub's dashboard proxy and admin MCP; heartbeat sync is left untouched and a test pins that it never carries these settings. Nothing writes to GitHub. Everything is off by default: no transition fires a notice until the owner enables PR events and an operator opts in.

![Settings → Notifications PR events panel, Activity monitor Watch action and an example notice](images/pr-notice-settings-mock.svg)

This beats the alternatives because it adds no second notification system: a separate PR-notifier sidecar would duplicate channel config, rate limiting and audit, and emitting from the Activity monitor's your-turn transitions would tie notices to an open page cache and miss merges and stalls. See [research.md#alternatives-considered-and-rejected](research.md#alternatives-considered-and-rejected) for the evidence.

## Component Breakdown

- **Hook transition catalog (changed)** — owns three new closed-set transitions, `pr_stage_changed`, `pr_merged` and `pr_closed`, and the PR attributes each carries (repo, number, title, URL, author, author kind, from/to stage, merger, merge path). Hooks, CEL `when:` and the per-hook rate limiter consume them unchanged.
- **Stage-change emitter (new, inside the stage pass and the operator reroute)** — observes each PR's stage and stalled health on every pass and fires `pr_stage_changed` when either changes. It keeps the last stalled flag per PR in memory, seeded silently on the first pass after start, so a restart never invents a change; it never writes to GitHub and runs even when stage write-back is off.
- **Merge/close emitter (new, chained onto the merge and close audit sink)** — turns each deduped merge or close into a `pr_merged` or `pr_closed` firing, with merger and merge path. It fills missing title, URL and author from the stage tracker. It chains behind the existing merged-ledger consumer rather than replacing it.
- **PR notice store (new)** — the one durable state file for this feature. It holds per-operator watches and preferences, pending stage and stalled items with settle deadlines, the at-most-once ledger keyed by transition occurrence and channel, burst counters, and PR digest items. The notify action and the flusher read and write it, and the dashboard and admin MCP edit preferences and watches through it. A new component is justified because nothing in the hive stores per-operator server-side preferences today.
- **Settle flusher (new sweep job)** — on a fixed interval, it delivers each pending notice whose settle window has passed. Before sending, it re-checks that the PR is still on the same stage visit (same stage and `entered_at`), or still stalled, that a fresh stage pass has run since start, and it re-resolves the audience from current watches and preferences. The rest are dropped and audited as settle or scope. Because pending items are durable, a pending notice survives a restart.
- **Notify action (changed)** — gains `route: operators` and an optional `channels` list. For a PR transition it computes the audience (watchers, plus operators whose per-event filters match) and parks stage-based notices as pending items for the settle flusher. It applies each operator's per-event channels and filters within the hive's allowed channels. It skips channels already in the ledger for that occurrence, sends one notice per channel naming every operator in the audience, and coalesces bursts into one summary per channel. Existing notify hooks behave exactly as before.
- **Notifier (changed)** — adds a targeted send to a named ntfy, Slack or Discord channel beside today's fan-out. It returns an outcome (sent, rate_limited or failed), so the ledger and audit record the truth.
- **Escalation dispatcher (changed)** — accepts a PR notice addressed to a named push sink (ntfy, Pushover or PagerDuty) and reports the sink's outcome back. The email digest pulls PR digest items from the PR notice store when it sends, so they survive a restart, and clears them only after the send succeeds.
- **Notification settings (changed)** — the `notifications.pr_events` block holds hive-wide, owner-only knobs: enable, settle window, burst threshold and period, and allowed channels. Defaults are off, and the block is carried by the dashboard overlay like today's notification settings. Its regeneration step also creates the managed `dashboard-notify-pr-*` hooks.
- **Settings → Notifications panel (changed)** — adds the owner's PR events block and a per-operator "My PR notifications" block with events, channels, filters and watched PRs, so nobody writes CEL. It also shows a recent-notices list drawn from the audit rows.
- **Activity monitor Watch action (new row action)** — a Watch / Unwatch action and an eye badge, served by a per-viewer watch endpoint beside the shared stage-tracker body.
- **Admin MCP PR follow tools (new)** — a settings read section, plus preview/confirm write ops for hive-wide knobs, own preferences and own watches. They follow the same role rules as the dashboard.
- **Audit (changed)** — adds `notify_pr_sent` and `notify_pr_suppressed` rows. A suppressed row carries one reason: settle, dedupe, rate_limit, scope or channel_disabled. The existing audit view and the admin MCP `audit_log` tool filter on them.
- **Hub heartbeat sync (unchanged, pinned)** — a test asserts that heartbeat sync never carries `notifications.pr_events` or per-operator state. Hub-managed hives use the hub's dashboard proxy and admin MCP.

The flow between these components is drawn in the architecture section's flow chart.

## Data Structures & Interfaces

**PR transition attributes** — the new transitions reuse the existing hook `Payload` and put PR facts in `Attrs`, so CEL reads them with `t.attr("...")`.

```
pr_stage_changed: repo, number, title, url, author, author_kind (person|clanker|hive),
                  from_stage, to_stage, entered_at (stage visit identity), observed_at
                  stalled flips use kind=health, to_stage/from_stage = "stalled"
pr_merged:        the same PR fields + merged_by, merge_path (sweep|queue|relay|forge|dashboard|external)
pr_closed:        the same PR fields + closed_by
```

**PR events settings (`notifications.pr_events`)** — hive-wide and owner-only; off by default.

```
PREventsConfig { enabled bool; settle_window duration; burst_threshold int;
                 burst_period duration; allowed_channels []ChannelRef }
ChannelRef     { kind: ntfy|slack|discord|push|email_digest; name string }
```

**Operator preferences** — stored per operator (keyed by hive user) in the PR notice store.

```
OperatorPRPrefs { user; email_digest bool;
                  events map[event_key]EventPref }
EventPref       { channels []ChannelRef;
                  filters { repos []; stages []; authors []; author_kinds [] } }
```

Here `event_key` is one of merged, closed, sent_back, stalled, needs_decision or ready_to_merge. An event absent from the map is off. Channels and filters are chosen per event, as the spec requires; the dashboard offers "copy to all events" so the common case stays one edit.

**PR watch** — one per operator and PR: `{ user, repo, number, since }`.

**PR notice store** — one versioned JSON document, written atomically:

```
NoticeStore { version; prefs map[user]OperatorPRPrefs; watches []PRWatch;
              pending []Pending{ occurrence, kind (stage|health), attrs, due_at };
              ledger map[occurrenceKey|channel]{ state: in_flight|sent|failed, at }
              // occurrenceKey = repo#number|transition|to_stage|entered_at (merge/close: repo#number|transition)
              bursts map[channel]window; digest []DigestItem }
```

**Notify action parameters (extended)** — `route: operators` and an optional `channels: [ChannelRef]`. When neither is set, notify keeps today's fan-out to every channel.

**Notifier interface (extended)** — `SendTo(ref ChannelRef, title, msg, priority) Outcome` sits beside `Send`, where `Outcome` is sent, rate_limited or failed (with error). Today's senders return nothing, so the targeted path surfaces each channel's result and its existing cooldown.

**Escalation PR notice** — an enqueue variant addressed to a named push sink, carrying the rendered notice and its ledger key, plus a completion callback reporting the sink's Outcome. The email digest is not an escalation enqueue: PR digest items stay in the notice store until the digest send reports success.

**Audit rows**:

```
notify_pr_sent       { pr, transition, to_stage, channel, operators[] }
notify_pr_suppressed { pr, transition, to_stage, channel?, operators[], reason }
```

`reason` is one of settle, dedupe, rate_limit, scope, channel_disabled or delivery_unknown.

**HTTP and MCP contracts** (each new route goes in openapi.json):

```
GET/PUT /api/notifications/pr-events        owner: hive-wide knobs
GET/PUT /api/notifications/pr-prefs         read-write+: caller's own prefs
GET     /api/pr-follow                      caller's watched PRs (per viewer)
POST    /api/pr-follow  {repo, number, on}  read-write+: toggle watch
MCP: settings_read section "pr_notifications";
     write ops pr_events_set, pr_prefs_set, pr_follow_set (preview → confirm)
```

## Implementation Detail

**Emit, then gate, then deliver.** Emitters never decide who hears about a PR. They only fire a transition when something changed. All audience selection, settle, dedupe and coalescing happens in one place, the notify action's `route: operators` mode and its settle flusher, which share the store. A developer adding another PR event later only adds an emitter and a catalog entry.

**Follows existing patterns:**
- The transitions follow the catalog recipe: a constant, a catalog entry, and firing after the durable commit. Their docs and pinning tests are updated together.
- The notice store follows the merged ledger's atomic JSON on `/data`, with a version field and tolerant load. A corrupt file is logged and replaced with an empty one, so no notices are sent rather than the hive crashing.
- The settle flusher is an ordinary fixed-interval sweep job.
- Settings follow the existing Settings → Notifications overlay and managed-hook regeneration.
- The Watch action follows the Hold row action, including its operator-action audit and row result shape.
- Admin MCP writes follow the write_preview / write_confirm contract.

**New patterns introduced:**
1. **Server-side per-operator preferences.** Until now the hive kept viewer preferences only in browser localStorage. The notice store is the first per-user server state. It is keyed by the authenticated hive user, and only that user (or an owner) may change it.
2. **Targeted delivery.** Notifier and escalation gain addressed sends beside fan-out. Existing callers are untouched.
3. **At-most-once ledger per occurrence and channel.** Each notice has an occurrence identity: for a stage, the PR, stage and the stage store's `entered_at` for that visit; for merge or close, the PR and transition. Before sending, the ledger durably records `in_flight`. A send that reports success becomes `sent`. A send that reports a definite failure becomes `failed` and is retried on the next flush. An entry still `in_flight` at startup (a crash mid-send) is never resent; it is audited as `delivery_unknown`. This keeps the spec's "never twice" promise; a crash can lose a notice, but never silently. A genuine re-entry to a stage has a new `entered_at`, so it notifies again without needing to clear anything.

**Deferred delivery is re-checked.** Pending items store the occurrence, not the audience. At flush time the engine requires all of the following, then resolves the audience again from current preferences and watches:
- the stage store shows the same stage *and* the same `entered_at`, so a missed or rate-limited exit still stops a flap;
- the store has been observed since this process started, so a restart waits for one fresh stage pass;
- the hive still has PR events enabled.

An unwatch, opt-out or disable before the window ends therefore cancels the notice, and so does turning off the email digest before it is sent.

**Coalescing applies after settle.** Notices sent before a channel crosses its burst threshold stay individual. Once the threshold is crossed within the period, every further notice for that channel in the period, including merge and close, goes into one summary at the end of the period. "Immediate" for merge and close means they skip the settle window, not that they bypass coalescing.

**Code-structure UX.** The PR notice logic lives in one new package: store, audience resolution, settle, ledger, coalesce and render. Its dependency-free core takes a clock and a sender interface, so its tests run deterministically in CI without timers or network. The emitters in automerge and the dashboard are thin calls into it. The dashboard and MCP handlers share one service layer for reading and validating preferences and watches. This keeps role checks and validation identical across both surfaces.

**Stalled handling.** Stalled is computed health, not a stage, so the emitter keeps the last seen stalled flag per PR in memory, seeded without firing on the first pass after start. It fires on false → true and on true → false, with `kind=health`. Stalled has its own pending identity, separate from the stage: entering stalled while still at 085 leaves the pending needs-decision notice alone, and a stage change does not cancel a pending stalled notice. Its flush re-check reads the stalled flag rather than the stage. Its occurrence uses the time stalled was first seen.

**Rate-limited cancellations are safe.** If the hook rate limiter drops the event that would cancel a pending item, the flusher's `entered_at` re-check still stops the stale notice.

**Emit only real changes.** The emitter fires only when the stage store reports `Changed` and not `Suppressed`, the existing transition dampener. Stage computation is untouched.

**Merge and close sink chaining.** The audit sink allows one hook per slot, so the slot becomes a small fan-out list. The merged-ledger consumer is registered first and the PR notice emitter second. A failure in one does not stop the other.

## Dependencies

- **Base branch v6 (hivecommons/hive)** — every surface this plan changes exists only on v6. Implementation must branch from v6, not from this session's v5-based branch. **This must hold before work starts.**
- **Hooks package (transition catalog, dispatcher, registry, notify action)** — provides firing, CEL `when:`, the per-hook rate limiter and the hook audit. Changes: three catalog entries, PR attributes, and the notify `route`/`channels` params.
- **Notify package (Notifier)** — sends to ntfy, Slack and Discord. Change: add a targeted `SendTo`.
- **Escalation package and runtime (push sinks, email digest)** — delivers to ntfy, Pushover, PagerDuty and the daily email digest. Change: an addressed PR-notice enqueue, with digest items read from the PR notice store.
- **Automerge stage pass and prstage types** — provide the PR observation (stage, health, title, URL, author, author kind). Change: emit hook only. Stage computation is unchanged, per the spec's non-goal.
- **Dashboard audit sink, merged ledger, attribution and terminal enrichment** — provide deduped merge/close events, merge path and merger. Change: the hook slots become a fan-out list.
- **Stage tracker** — provides PR metadata for enriching closed PRs and the Activity monitor rows for the Watch action. Unchanged, apart from the new per-viewer watch endpoint beside it.
- **Dashboard settings overlay and Settings → Notifications** — persist the owner's knobs and generate the managed hooks. Change: the PR events block.
- **Sweep scheduler** — runs the settle flusher as a fixed-interval job. No change to the scheduler itself.
- **Admin MCP write contract and settings_read** — provide preview/confirm writes and settings sections. Change: new ops and a section.
- **Hub heartbeat** — no change. A test pins that it never syncs these settings.
- **External libraries** — none new.
- **Prior specs or plans that must land first** — none.
- **Design documents this plan was built on** — none.

## Testing Approach

All tests run in CI only. Nothing runs locally or in an agent pane; the one local check is `gofmt -l`. Tests follow the existing Go table-test and fake-clock style, plus `node --test` for dashboard JS.

**Unit tests (heaviest coverage), for the PR notice package.** Its core takes an injected clock and sender, so these tests run deterministically. They guarantee:
- Audience resolution: watched PRs always notify. An unwatched PR notifies only when it matches the operator's filters. With no filters, only watched PRs notify. Events the operator did not choose never notify.
- Settle: a flap (085 → 060 → 085) inside the window sends nothing and records `suppressed: settle`. A pending item whose PR has left the stage by flush time is dropped even when the cancelling event was rate-limited. A PR still in its stage after the window sends exactly once. Merge and close skip the settle window.
- Ledger: the same occurrence is never sent twice on a channel, including after reloading the store from disk, as if after a restart. A definite failure is retried. An `in_flight` entry found at startup is audited `delivery_unknown` and is not resent. A re-entry with a new `entered_at` notifies again, even when the exit event was never seen.
- Coalescing: notices before the threshold stay individual. After the threshold is crossed, the rest of the period, including merge and close, becomes one summary. The email digest receives summary items, which survive a reload. An operator who turns the digest off, including with items already queued, gets no PR email.
- Deferred re-check: unwatching, opting out or disabling during the settle window cancels the notice. After a restart, flushing waits for a fresh stage pass. Overlapping stalled and stage changes keep separate pending notices.
- Rendering: each event's notice contains every field in the spec's Notice content: repo, number, title, link, author, author kind, stages, and merger and path.
- Shared channels: one notice per channel, naming every operator in the audience.
- Audit: every send and suppression writes exactly one row with the right reason.
- Store: a corrupt or missing file loads as empty, the version field is honoured, and writes are atomic.

**Contract and regression tests on shared plumbing:**
- The hooks catalog tests and docs-yaml test include the three new transitions.
- The notify action without `route`/`channels` behaves exactly as before.
- `Notifier.SendTo` reaches only the named channel and reports sent, rate_limited or failed. A rate-limited send is audited as `rate_limit`, not as sent.
- The escalation PR enqueue reaches only the addressed sink and reports the sink's outcome.
- The merge/close hook fan-out keeps the merged ledger working.
- openapi route parity covers the new routes. The settings_read section and its excluded-routes test stay in sync.
- `TestIndexHTMLIsGenerated` covers the regenerated index.

**Integration-style tests at emit points:**
- A stage-pass test with write-back disabled fires `pr_stage_changed` when a stage changes, and none on a repeat observation or on the first pass after start.
- A stalled false → true flip emits exactly once.
- The reroute fires `pr_stage_changed`.
- An audit-sink merge produces a `pr_merged` firing with merger and path.
- A close produces `pr_closed`, enriched from the tracker.

**Dashboard and MCP tests:**
- Role checks: an owner can change hive-wide knobs; read-write and above can change only their own prefs and watches; read cannot write.
- The watch toggle endpoint and row action, with JS tests for the menu entry and badge.
- MCP preview → confirm writes the same state the dashboard writes.
- A default-config test proves nothing is sent after an upgrade.

**Hub test:** heartbeat sync never carries `notifications.pr_events` or notice-store state.

**Read-only toward GitHub:** the PR notice package depends only on a sender interface with no GitHub client. A test asserts the emit paths make no GitHub write calls.

**Success metrics:**
- *Operators no longer need the Activity monitor open to learn of merge, sent-back, stalled, needs-decision or ready-to-merge.* Behavioural test: each listed transition, end to end through hook dispatch, reaches a fake channel for a watching operator. Live delivery on real ntfy/Slack is **Manual — captured in the implementation test plan**.
- *No operator receives two notices for one PR transition.* Behavioural test: the ledger tests, including across a reload and with shared channels.
- *Stage flaps inside the settle window produce zero notices.* Behavioural test: the settle flap test.
- *Every suppressed or missing notice can be explained from the audit view.* Behavioural test: an audit row exists for every suppression reason. That the audit view is readable is **Manual — captured in the implementation test plan**.
- *Zero notices on hives that have not enabled an event.* Behavioural test: the default-config, no-send test.

**Manual reviews:**
- **Manual — captured in the implementation test plan:** a UX review of the Settings → Notifications PR events panel and the Activity monitor Watch action against the mock-up.
- **Manual — captured in the implementation test plan:** checking by hand on a test hive that a watched PR's 085 → 090 → merge sends one ntfy notice each, and a flap sends none.

**Deliberate gaps:** there are no load tests for busy hives. Coalescing is covered by unit tests, and real volume is observed manually.

## Milestones & Tasks

### Milestone 1: PR events exist as hook transitions

**What changes**: Hook authors can write a `hooks:` entry on `pr_stage_changed`, `pr_merged` or `pr_closed`. It has the PR's repo, number, title, URL, author, author kind, stages, merger and merge path available in CEL `when:`, and it notifies through today's fan-out. Stage changes appear even when stage write-back to GitHub is off. Nothing fires unless a hook is configured, so an upgrade sends nothing.

**Validation point**: The catalog and docs tests list the three transitions. Emit-point tests show one firing per real stage change, stalled flip, merge and close, and none on repeat observations.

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

### Milestone 2: Operators get settled, deduplicated PR notices on the channels they pick

**What changes**: An owner can enable PR events and set the settle window, burst limits and allowed channels. Each read-write operator can choose events, channels and filters, and watch individual PRs. Notices arrive on ntfy, Slack, Discord, escalation push or the email digest. They come once per transition and channel, only after a stage has settled, coalesced in bursts, and survive a restart. Every send or suppression appears in the audit log. At this milestone, the settings are reachable through the admin MCP.

**Validation point**: Notice-package unit tests (audience, settle, ledger, coalesce, audit), targeted-delivery contract tests, role tests and the default-off test pass in CI. The admin MCP preview/confirm round-trip changes delivery.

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

### Milestone 3: Everything is set from the dashboard, without CEL

**What changes**: Settings → Notifications gains the PR events panel, with owner knobs, "My PR notifications", watched PRs and recent notices. The Activity monitor gets a Watch / Unwatch row action with an eye badge. Hub-managed hives reach it through the hub's dashboard proxy, and hub sync never touches it. Docs, the API reference and the changelog describe the feature.

**Validation point**: openapi parity, the generated-index, JS and hub non-sync tests pass in CI. The manual UX review and the on-hive check in the implementation test plan pass.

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

## Open Questions

- **Is every `obs` field (title, URL, author, author kind) populated for every PR the stage pass observes?** Research found these fields in the observation type, but not whether each code path fills them. This can only be confirmed by exercising the stage pass. **What to do:** if a field is empty, fill it from the stage tracker item, as the close emitter does. Stop and ask only if neither source has it.
- **Does v6 move between this plan and implementation?** Line references were taken at origin/v6 77dcb03. **What to do:** re-resolve each `file:line` in the context against current v6 before editing. If a cited surface no longer exists, stop and ask the user.

## Out of Scope

- **Notifying a PR's author or contributor.** Attention episodes and GitHub mentions already do this. (Spec non-goal.)
- **Browser or OS push from the dashboard** (the Notification API or web push). This is a possible follow-up spec. (Spec non-goal.)
- **Choosing events or channels per watched PR.** Watch is on or off per PR; events and channels are chosen once per operator. (Spec non-goal.)
- **Other PR events**, such as CI results, comments or reviews. (Spec non-goal.)
- **Changing how stages are computed.** The emitters only observe stages. (Spec constraint.)
- **Any GitHub write-back:** no comments, labels or status checks. (Spec constraint.)
- **Hub-side config sync of PR notification settings.** Hub-managed hives use the hub's dashboard proxy and admin MCP; heartbeat sync stays unchanged. (Planning decision with the user.)
- **Named multi-channel config** (for example two Slack webhooks). Delivery addresses today's single ntfy, Slack and Discord entries and the existing push sinks. (Design choice.)
- **Settling raw transitions for hand-written hooks.** Only `route: operators` applies the settle window. Custom hooks see every raw change and can use CEL or the rate limit. (Design choice.)
