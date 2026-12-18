### Milestone 1: PR events exist as hook transitions

**What changes**: Hook authors can write a `hooks:` entry on `pr_stage_changed`, `pr_merged` or `pr_closed`. It has the PR's repo, number, title, URL, author, author kind, stages, merger and merge path available in CEL `when:`, and it notifies through today's fan-out. Stage changes appear even when stage write-back to GitHub is off. Nothing fires unless a hook is configured, so an upgrade sends nothing.

**Validation point**: The catalog and docs tests list the three transitions. Emit-point tests show one firing per real stage change, stalled flip, merge and close, and none on repeat observations.

### Milestone 2: Operators get settled, deduplicated PR notices on the channels they pick

**What changes**: An owner can enable PR events and set the settle window, burst limits and allowed channels. Each read-write operator can choose events, channels and filters, and watch individual PRs. Notices arrive on ntfy, Slack, Discord, escalation push or the email digest. They come once per transition and channel, only after a stage has settled, coalesced in bursts, and survive a restart. Every send or suppression appears in the audit log. At this milestone, the settings are reachable through the admin MCP.

**Validation point**: Notice-package unit tests (audience, settle, ledger, coalesce, audit), targeted-delivery contract tests, role tests and the default-off test pass in CI. The admin MCP preview/confirm round-trip changes delivery.

### Milestone 3: Everything is set from the dashboard, without CEL

**What changes**: Settings → Notifications gains the PR events panel, with owner knobs, "My PR notifications", watched PRs and recent notices. The Activity monitor gets a Watch / Unwatch row action with an eye badge. Hub-managed hives reach it through the hub's dashboard proxy, and hub sync never touches it. Docs, the API reference and the changelog describe the feature.

**Validation point**: openapi parity, the generated-index, JS and hub non-sync tests pass in CI. The manual UX review and the on-hive check in the implementation test plan pass.
