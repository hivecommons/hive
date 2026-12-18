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
