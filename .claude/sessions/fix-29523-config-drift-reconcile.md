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

# Rework on #29596 (2027-01-02, reviewer-2 + CI on head c3976d3)

- Review finding (medium): false drift when a layer explicitly sets a bool
  or int to its zero value. `Evaluate` resolved the winning layer by
  "renders non-empty", but `renderInt`/`renderEnabledBool` render 0/false
  as empty, so an overlay carrying `enabled: false` over a primary `true`
  was skipped and the primary's true masqueraded as the persisted intent —
  a warn every 15 minutes for a config that is exactly what a restart
  would run (`mergeLayers` starts from `merged := *overlay`, so the
  explicit zero wins at boot). Confirmed real.
- Fix: key PRESENCE now comes from the raw YAML. `config.KeyPresence`
  (map of dotted key paths, `ParseKeyPresence` walks a yaml.Node tree)
  rides `LoadIntendedForReconcile` as `PrimaryPresence`/`OverlayPresence`
  (parsed from the same env-expanded text as the Config), and
  `LayerSource.Presence` makes `Evaluate`'s winner and also_set_by scans
  resolve by key presence. Nil presence (hand-built layers in tests)
  falls back to the old value-non-empty rule.
- Comparison stays on EFFECTIVE values (zero ≡ unset on both sides): every
  reconciled field reads <=0/false as its default at runtime
  (EffectiveMin/EffectiveMax, MaxAgentReplicasCap, opt-in bands), so an
  overlay that turns a key off produces no finding against a live config
  running it off. The finding's `Persisted` now renders the winner's
  LITERAL value (`show` per probe), so drift against an explicit false/0
  says "persisted false"/"persisted 0" instead of an empty string.
- CI `test (rest 4/4)`: TestDashboardImportRatchet — pkg/dashboard gained
  a pkg/configdrift dependency. Fixed by adding it to
  `internal/testutil/dashboard_import_allowlist.txt` with a justification
  comment, the pkg/checkdrift precedent (leaf snapshot the sweep records,
  imports only pkg/config).
- Session-notes hygiene note from the review: NOT dropped —
  `.claude/sessions/<branch>.md` is this repo's own convention (28 files
  tracked on v6) and the telemetry policy's required location for per-PR
  notes; this entry extends the file rather than replacing it.

# Rework on #29596, cont. (2027-01-02, CI on head 1cb2e136)

- CI `test (dashboard 6/7)` and `test (dashboard 7/7)`: the two dashboard
  ratchets the feature trips. Fixed by adding the reviewed-growth entries
  the tests ask for: `testdata/shape_admission.d/29523-config-drift-status.txt`
  (methods +1 for configDriftDeepCheck, root-files +1 for
  config_drift_status.go, split out of server.go at its file-size baseline)
  and the `maxDashboardInternalImports` 118 → 119 bump for pkg/configdrift
  in `import_count_test.go`, same justification as the allowlist entry
  1cb2e136 already carries.

# Rework on #29596, cont. (2027-01-02, review swarm on head b6b43fb4)

- Five swarm findings, all addressed in one round:
- Overlay plausibility gate (`pkg/config/drift_reconcile.go`):
  `LoadIntendedForReconcile` now applies the boot path's gate
  (`overlayRejectReason`, the same predicate `mergeLayers` uses) after
  parsing the overlay. A parseable but implausible overlay — no
  `project.org`, or no agents and no `removed_agents` tombstones — is left
  nil with the reason in `OverlayRejectReason`, so the reconcile never
  attributes persisted intent to a file a restart discards. Covered by
  `TestLoadIntendedForReconcileImplausibleOverlay` (unit) and
  `TestRunConfigDriftReconcileSweepImplausibleOverlayIgnored` (end to
  end: the ignored overlay's max=1 produces no drift, and the sweep logs
  why it ignored the file). Existing fixtures whose overlays carried no
  agents gained `agents: scanner: {}` so they pass the gate.
- `configdrift.Fields()` unexported to `fields()` (swarm hygiene): nothing
  outside the package used it — the sweep evaluates the probes directly
  and the surfaces render findings — only the package's own test asserts
  probe coverage through it.
- `src/docs/config-layering.md`: new subsection "The config-drift
  reconcile reads these layers too" (after the safety-gates section) —
  what the reconcile reads (the boot-input file and the dashboard
  overlay), how (env-expanded, highest layer carrying the key wins, an
  overlay the boot would discard is ignored with the reason logged), and
  where it surfaces (`config.drift[]`, `config_drift:<field>` health
  rows, the Governor board tile).
- `src/docs/api-reference/health-status-events.md`: the deep-health
  `config_drift` bullet now documents the bare `config_drift` unknown
  health-summary row, and the `config.drift[]` bullet describes the
  stripped-key direction — a row carrying only `live` (`persisted` and
  `path` absent, `layer` empty) meaning a restart would silently run the
  default — instead of promising a winning layer and both values in
  every row.

# Rework on #29596, cont. (2027-01-02, review blocker on head 2fe2258)

- The 11:06 re-review's BLOCKER was not the plausibility gate the nudge
  condensed it to: it was the who-edited-last rule. The reconcile resolved
  the persisted winner as "the last layer whose raw file carries the key",
  never reading the overlay's `hive-overlay-base` header — but the live load
  path adopts an overlay block only while `overlayReconciledWith` holds
  (overlay_carry.go, #29504 gap 3) and a restart of an established hive
  boots from the runtime config alone (entrypoint.sh K8s steady state). In
  the hand-edited-primary scenario — the 2027-01-01 outage shape this
  feature targets — the operator edits the runtime config to max=5, the
  reload keeps the edit and a restart would run 5, yet the stale overlay
  (still carrying pre-edit max=1) was named the persisted winner: a false
  "live 5, persisted 1 (dashboard-overlay)" warn every 15 minutes. The
  pushed plausibility gate (`overlayRejectReason`) did not touch this.
- Fix: `LoadIntendedForReconcile` now mirrors the live path's predicate
  after the plausibility gate — `parseOverlayBase` on the raw overlay bytes
  into a `decodedOverlay`, then `overlayReconciledWith(decoded,
  primaryYAML)` (including its in-memory `overlayHeldWrite` exception,
  shared with the save path in the same process). A stale overlay — header
  anchored to other content, or no header at all — is left nil with the
  reason in `OverlayRejectReason`, so the primary speaks alone, which is
  what both the reload and a restart run. Every reconciled field is gated
  by the same predicate in the live path (`review` via adoptOverlayReview,
  `scanner`/`max_agent_replicas` via the generic carry), so a whole-overlay
  gate is faithful for the curated set; the per-block decode edge the
  review named as smaller remains as-is.
- Fixtures whose overlays must count now carry a header line reconciled
  with the runtime content (`overlayBaseHeader(sumBytes(runtime))` in
  pkg/config tests, a hand-rolled `overlayBaseLine` helper in cmd/hive —
  the prefix is unexported). New tests: `TestLoadIntendedForReconcile
  StaleOverlayIgnored` (both stale shapes, unit) and `TestRunConfigDrift
  ReconcileSweepStaleOverlayIgnored` (the blocker end to end: hand-edited
  runtime 5, stale plausible overlay 1, live 5 → no drift, ignore logged).
- Docs: config-layering.md's reconcile subsection now names the
  who-edited-last ignore rule; the changelog fragment gained the matching
  clause.
