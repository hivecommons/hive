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
