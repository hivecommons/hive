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
