---
created_date: "2026-12-18"
document_status: final
closed_date: "2026-12-18"
---

# Feature: 20261218163800-08d414d7-operator-pr-notifications

## Overview

Operators of a hive can choose to be told, through the channels they already use, when a pull request they care about changes state: it merged or was closed, was sent back for fixes, stalled, was parked for a person's decision, or is ready for a person to merge. Operators can follow individual PRs, or narrow by repo, stage and author, so they hear about what matters without keeping the dashboard open or being flooded. Every notice is opt-in, de-duplicated, and recorded so an operator can see why one did or didn't arrive.

## Requirements

- [ ] **PR events available**
  Operators can enable notices for: PR merged, PR closed without merging, PR moved to a sent-back stage (needs-author, returned-to-contributor), PR stalled, PR parked for a person's decision, and PR ready for a person to merge.
- [ ] **Notice content**
  Each notice states the repo, PR number, title, link, author and author kind (person, contributor clanker, hive). A stage notice also states the previous and new stage; a merge notice states who merged it and by which path.
- [ ] **Per-event opt-in, off by default**
  Every new event is disabled until an operator enables it. Upgrading sends nothing.
- [ ] **Scope filters**
  Operators can limit each event by repo, stage and author. A watched PR always notifies for enabled events; an unwatched PR notifies only if it matches the configured filters. With an event enabled and no filters, only watched PRs notify.
- [ ] **Per-PR watch**
  An operator can watch or unwatch a PR from its row in the Activity monitor and through the admin MCP, stored per operator. A watched PR notifies that operator on enabled events through to merge or close.
- [ ] **Dashboard settings without CEL**
  Settings → Notifications offers a checkbox per new event and controls for repo, stage, author and watch scope, with no expression writing needed.
- [ ] **Admin MCP parity**
  Every setting, including watches, can be read and changed via the admin MCP, with preview then confirm for writes.
- [ ] **Existing channels only**
  Notices go over ntfy, Slack, Discord, escalation push and the email digest. The operator picks which channels carry which event.
- [ ] **Settle window**
  A notice for a stage-based event (sent back, stalled, needs-decision, ready-for-human-merge) is sent only if the PR is still in that stage after a configurable window (default 5 minutes). A PR that moves away and back within the window sends nothing for the flap. Merge and close notices are sent immediately.
- [ ] **No duplicates**
  The same transition of the same PR is never notified twice to the same recipient and channel, including across restarts.
- [ ] **Burst coalescing**
  When more notices than a configurable threshold are due within a configurable period, each channel receives one summary instead of individual notices. For the email channel, operators can opt into a digest as its summary form.
- [ ] **Rate-limit coexistence**
  The new notices obey the existing notification rate limits; any held back by a limit is recorded as suppressed, not lost silently.
- [ ] **Audit trail**
  Every notice sent or suppressed (dedupe, settle, rate limit, scope, disabled channel) is recorded with the reason, and operators can view this in the dashboard.
- [ ] **Hub-managed hives**
  The settings can be configured through the hub and survive hub config sync.
- [ ] **Read-only toward GitHub**
  The feature never comments, labels or otherwise writes to a PR.

## Constraints

- Must reuse the existing hook, transition, notification and escalation mechanisms; no second notification system.
- Must be read-only toward GitHub: never comment, label or write on a PR.
- Every new event must be off by default; an upgrade must not start sending anything.
- Every setting must be reachable from the dashboard and the admin MCP (read, plus preview/confirm write) and must survive hub config sync.
- Every notice sent or suppressed (dedupe, rate limit, settle, scope) must be audited.
- Must not change how PR stages are computed.
- Tests run in CI only: no local test, build, vet or lint; only `gofmt -l` is run locally.

## Acceptance Criteria

- [ ] **Off by default after upgrade**
  On a hive upgraded with no new settings, a PR merge or stage change sends no notice on any channel, and no new event is shown as enabled in Settings.
- [ ] **Each event delivers**
  With an event enabled and the PR in scope, each of merged, closed-unmerged, needs-author, returned-to-contributor, stalled, needs-decision and ready-for-human-merge produces one notice on the chosen channel with the fields in "Notice content".
- [ ] **Merge details**
  A merge notice names who merged the PR and by which path.
- [ ] **Scope filters**
  A PR outside the configured repo, stage or author filter produces no notice, and the audit records it as suppressed by scope.
- [ ] **Watch default scope**
  With an event enabled and no filters, a PR notifies only if the operator watches it; unwatching stops further notices. With filters set, a watched PR notifies regardless of the filters and an unwatched PR notifies only if it matches them.
- [ ] **Watch is per PR, events per operator**
  Watching is an on/off choice per PR. Which events and channels apply is set once per operator and applies to every watched PR.
- [ ] **Watch surfaces agree**
  A PR watched from the Activity monitor shows as watched through the admin MCP, and the reverse.
- [ ] **Settings without CEL**
  An operator can enable an event, pick channels and set repo, stage, author and watch filters entirely from Settings → Notifications, and the saved state reads back the same.
- [ ] **MCP preview and confirm**
  An admin MCP write shows a preview and changes nothing until confirmed; reads return the same settings as the dashboard.
- [ ] **Flap suppressed**
  A PR that goes to needs-decision, leaves it and returns within the settle window produces no notice for the flap. A PR that stays in the stage past the window produces exactly one.
- [ ] **Immediate merge/close**
  Merge and close notices are sent without waiting for the settle window.
- [ ] **No duplicates**
  Re-evaluating the same transition, or restarting the hive after it was sent, sends nothing further to that recipient and channel, and the audit records a dedupe suppression.
- [ ] **Coalescing**
  When due notices exceed the threshold, a channel receives one summary listing them instead of individual notices.
- [ ] **Email digest opt-in**
  With the email digest enabled, due PR notices arrive in the digest instead of as individual emails; with it disabled they do not.
- [ ] **Pending notice survives restart**
  A stage notice waiting out its settle window is still sent once, or dropped if the PR left the stage, after the hive restarts.
- [ ] **Rate limit audited**
  A notice held back by a rate limit is not sent, and the audit shows it as suppressed by rate limit.
- [ ] **Audit explains outcomes**
  For any PR event, the dashboard shows whether the notice was sent or suppressed, to which channel, and why.
- [ ] **Hub sync**
  Settings configured via the hub appear on the hive and are not lost or reset by a later hub config sync.
- [ ] **No GitHub writes**
  Across all of the above, no comment, label or other write is made to any PR.

## Technical Approach

- Add new hook transitions for PR stage change, merge and close, so notices flow through the existing hooks, CEL and notify plumbing.
- Emit stage transitions from where stage labels are written, and merge/close from the governor's merge and ownership-transition path.
- Carry the PR's repo, number, title, URL, author and author kind (person, contributor clanker, hive) on every event, plus merger and merge path for merges.
- Prefer extending the Settings → Notifications event list and its stored hooks over a new settings surface.
- Store watches per operator, and keep audit rows in the existing audit store.

## Success Metrics

- Operators who enable these events no longer need to keep the Activity monitor open to learn a PR merged, was sent back, stalled, or needs a decision or merge.
- No operator receives two notices for one PR transition.
- Stage flaps inside the settle window produce zero notices.
- Every suppressed or missing notice can be explained from the audit view without reading logs.
- Zero notices are sent on hives that have not enabled an event.

## Non-Goals

- Notifying a PR's author or contributor (attention episodes and GitHub mentions already do this).
- Browser or OS push notifications from the dashboard (follow-up).
- Choosing events or channels per individual watched PR.
- Notifying on events other than PR merge, close and the listed stage changes (for example CI results or comments).
