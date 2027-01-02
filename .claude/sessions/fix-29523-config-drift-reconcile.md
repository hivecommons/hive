# Issue #29523 — section 3 (config drift reconcile) delivered; section 4 left

- Issue #29523 is a five-section umbrella. Sections 1, 2 and 5 shipped in
  #29551, #29567 and #29531 (all merged). This session delivered section 3
  ("Config drift: reconcile live state against intended state") as one PR;
  section 4 ("Check-run rollup consistency") is the only part left open.
- Section 3 shape: `pkg/configdrift` (pure evaluator + process-wide
  snapshot, the `pkg/checkdrift` pattern), `config.LoadIntendedForReconcile`
  (reads `PersistedConfigPath` + `DashboardOverlayFile`, no merge, no
  side effects), a `config_drift` sweep job in `cmd/hive` (15 min), health
  rows + `config.drift`/`config.drift_unknown` on `/api/status`, a public
  `/api/health/deep` aggregate, and a Governor board tile
  (`configDriftFactsHtml` in sidebar.js — regenerate
  `static/index.html` with `make dashboard-gen` after editing static-src).
- Reconciled fields are curated (like `enumerateFields`): the two autoscale
  bands and `max_agent_replicas`. config.env's fixed key set and the
  per-agent overlays carry none of them, so primary + overlay IS the
  complete layer set per key; both directions of divergence count
  (stripped key, unadopted hand edit).
- Section 4 evidence gathered but not yet delivered (2027-01-02, live):
  `gh pr view --json statusCheckRollup` on #29454/#29427 serves ~111-114
  `CheckRun` nodes with `context == null` (context is a StatusContext-only
  field; CheckRun nodes carry `name`) plus re-run attempts (115 nodes, 90
  unique names on #29454; the REST `/commits/{sha}/check-runs` listing
  agrees). The hive's own card is right because
  `graphQLCheckRuns` (src/pkg/github/pr_batch_graphql.go) switches on
  `__typename` and reads `name` for CheckRun nodes. The determination —
  which view is authoritative and why they diverge — still wants a durable
  home (docs/knowledge entry for agents reading statusCheckRollup, or a
  troubleshooting section); `src/docs/github-cli-compact.md` already says
  "checks → {name,status,conclusion}".
