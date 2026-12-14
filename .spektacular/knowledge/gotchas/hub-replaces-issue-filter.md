---
tags: [hub, heartbeat, issue-filter, reporter-trust, config, repo-policies]
---

# The hub replaces a hive's whole issue filter; new fields need Equal and a JSON tag

On the v6 line, a hub-managed hive does not merge the hub's issue filter into its own. On every heartbeat the spoke compares the hub's copy with `IssueFilterConfig.Equal` and, when they differ, assigns the hub's copy over `project.issue_filter` wholesale (the project-config callback in `src/cmd/hive/main.go`), then saves the config.

Consequences when adding a field anywhere under `project.issue_filter` (including `reporter_trust`):

- Add it to `ReporterTrustConfig.Equal` / `IssueFilterConfig.Equal`. A field missing from `Equal` is invisible to the reconcile: a hub change to it is ignored, and a local change can be overwritten by the next differing push.
- Give it a JSON tag. The hub stores the record as a typed `config.IssueFilterConfig` in the SaaS hive's `meta.json` and sends it in the heartbeat as JSON.
- A hub built from an older release drops unknown fields when it loads and re-saves `meta.json`. Hub-managed hives should upgrade the hub first when issue-filter fields are added.

`project.repo_policies` are not part of the hub's project config, so per-repository overrides stay local to the spoke.

Related trap: `config.ValidateReporterTrust` is not run when the configuration loads. Only the dashboard's Labels save calls it, so a hand-edited or hub-pushed invalid `reporter_trust` value is not refused at load unless validation is wired into the load path.
