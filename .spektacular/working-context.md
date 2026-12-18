User answers: Watch in v1; settle window configurable default 5m; coalesce bursts + optional email digest; channels ntfy/Slack/Discord/escalation push/email digest; browser push out of v1; default scope when enabled = watched PRs only. Full synthesis in work/<spec>/interview.md.

## Plan workflow (operator-pr-notifications)
- Research done against detached origin/v6 worktree /tmp/v6r-e3376 (77dcb03); session branch is v5-based and lacks cited code. Implementation targets v6.
- User decisions in plan discovery: hub = proxied dashboard + admin MCP is enough, add test pinning hub sync never touches notifications; read-write+ can set own watches/prefs, owner sets hive-wide knobs; shared channels get one notice per channel naming all interested operators (dedupe per PR+transition+channel).
- User asked "will this include ntfy": yes (notifications.ntfy + escalation push ntfy).
- Architecture chosen: transitions + durable PR notice store + notify route:operators/channels; MCP tools named pr_follow_*; images pr-notice-flow, pr-notice-settings-mock stored.
- Tasks: 10 tasks across 3 milestones; ids from plan task-id. Transitions fire raw; settle in route:operators + flusher re-checks stage.
- Verification: rubber-duck review applied (per-event prefs, occurrence ledger w/ entered_at + in_flight/delivery_unknown, flush re-check, separate stalled pending, outcome-returning SendTo/DispatchTo, coalescing after settle incl merge/close, wire task depends on emitters).
- Plan approved by user at walkthrough; next: handoff (publish json kind feature).
