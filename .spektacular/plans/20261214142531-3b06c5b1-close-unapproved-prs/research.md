---
created_date: "2026-12-14"
document_status: final
closed_date: "2026-12-14"
---

# Research: 20261214142531-3b06c5b1-close-unapproved-prs

All code references are to the `v6` branch of hivecommons/hive (`origin/v6`, head 17cb5402e at research time), paths relative to `src/`. The session worktree is on `v5`; implementation must branch from `v6`.

## Alternatives considered and rejected

- **Separate "close outside PRs" feature beside clanker_requested.** Rejected by the user at the spec interview: it would duplicate the author/relay/App detection in `pkg/github/pr_clanker_requested.go:159-225` and let two features act on one PR (park then close).
- **Reuse `reporter_trust.trusted_logins` as the approved-accounts list.** Rejected: `ReporterTrustConfig.Trusted` (`pkg/config/reporter_trust.go:181`) also drives issue admission and the reporter-trust merge hold, and keys on login (rename-squat risk). The spec makes PR approval separate from reporter trust.
- **A `repos:` scope list like the PR gate (`pkg/config/review_config.go:891-926`, `PRGateConfig.ModeFor`).** Rejected: cannot express mixed per-repo modes (close here, park there); `project.repo_policies[]` with per-field inherit (`pkg/config/repo_policy.go:735-746`) can.
- **Live claim only for relay provenance (`ledgerHasContributor`, `cmd/hive/github_client_config.go:457-468`).** Rejected for close: claims expire (`claims.DefaultContributorTTL = 30m`, `pkg/claims/claims.go:314`), so a relay PR evaluated later would be closed.
- **Duplicate-PR claim ledger (`pkg/github/prclaims.go:155` `IssueClaim`) as provenance.** Rejected: `ExternalAuthor` only means "not this hive", it has no relay flag.
- **Task-run log (`pkg/dashboard/task_run_log.go:107`, `PRURL`) as provenance.** Rejected as primary: append-only, rotated at 10 MB, no index; usable only as the clanker ledger's existing backfill source.
- **Rely on the existing hold label to keep review off closed/undecided PRs.** Rejected: review dispatch deliberately includes held PRs (`cmd/hive/main_sweeps.go:3210-3211`, #12869), so a new skip is needed.
- **Count "would close" from a live GitHub read.** Rejected: report mode writes its own audit rows, and the audit log already supports windowed prefix queries (`pkg/dashboard/audit.go:446` `ActionsWithPrefixSince`).
- **Hold the new event-driven closes to the existing per-poll budget (`DefaultIssueUnparkSweepMaxActions = 10`, `pkg/github/issue_unpark_command.go:114`).** Rejected by the user: a flood would miss the 5-minute bound; a per-repo 60/hour safety limit replaces it for event closes.

## Chosen approach — evidence

- Existing park path to extend: `parkClankerRequestedPR` `pkg/github/pr_clanker_requested.go:159-225` (config read :163, human check :173, trust/relay check :177, notice marker :22 and detector :115-128, human-unlabel release :132-153, budget :200, label/comment/rollback :207-219, audit :222). Called per open PR in `fetchPRsWithDetails` `pkg/github/client.go:2868`, before the held partition at :2877; budget shared across repos per poll (`client.go:2203`, :2267).
- Hard-coded v5 doc link: `pkg/github/pr_clanker_requested.go:25` `clankerRelayDocURL = ".../blob/v5/..."`.
- Config surface: `ReporterTrustConfig` `pkg/config/reporter_trust.go:30-64`, `Equal` :202-217, `IsZero` :220-224, `ValidateReporterTrust` :228-255 (only called from `pkg/dashboard/api_governor.go:976`, not at load — `pkg/config/validate.go:24`, repo_policies loop :51-75).
- Per-repo inherit pattern: `RepoPolicy` `pkg/config/repo_policy.go:13-111`, `RepoPolicyFor` :131, `ReporterTrustHoldEnabledForRepo` :735-746, `SetReporterTrustHoldForRepos` :751-788, list override `SetLabelDrivenForRepos` :801-847 (empty list = inherit caveat), prune guard `repoPolicyHasNoOverrides` :461-464.
- Client per-repo predicate injection pattern: `SetReporterTrustHoldEnabled(fn func(repo string) bool)` `pkg/github/pr_reporter_trust.go:66`, wired `cmd/hive/github_client_config.go:405-407`; `SetSupersededAutoClosePolicy` `pkg/github/pr_superseded_hive_autoclose.go:142`.
- Tier source: `dashboard.ContributorTrustTierByLogin` `pkg/dashboard/contribute_profiles.go:497-507`; verified field `GitHubVerifiedAt` :183-189 (no accessor yet); durable tier predicate model `parkTextContributorKnown` `cmd/hive/github_client_config.go:446-455`.
- Durable relay provenance: clanker resolution ledger `pkg/dashboard/clanker_resolution.go` (`clankerKey(repo,n)` :274, `ClankerPRRecord` :92, `LinkPR` :341 from task_complete `pkg/dashboard/contribute_ws.go:6069`, backfill :636/:752, 180-day prune :57). Needs an exported `Has(repo, n)` and a client setter; written at task_complete, so the live claim covers the open→complete window.
- Webhook fan-out: `handleGitHubWebhook` `pkg/dashboard/api_github_webhook.go:52` (consumers :141-192); shared payload lacks `sender`, `user.id`, `author_association` (`pkg/github/webhook_cache.go:549-616`), so parse a private struct like `observePRGateEvent` `pkg/dashboard/api_pr_gate.go:86-150`. Bounded queue model: sentinel event queue `cmd/hive/sentinel_events.go:11-99`.
- Closing: no `ClosePR`; gated raw close model `pkg/github/stacked_prs_landed.go:89-93` (`WritebackAllowed(... KindSupersessionClose ...)` + `// writeback:gated`); kinds in `pkg/writeback/kinds.go` (:70, :78); ratchet `pkg/writeback/ratchet_test.go` vs `testdata/direct-writes-baseline.txt` (`wrap pkg/github/pr_clanker_requested.go 3`). `CloseIssue` `pkg/github/issue_close.go:75` runs `CheckIrreversible` (:97).
- Reopen/actor detection model: `reopenedByPersonAfterAutoClose` `pkg/github/decomposed_parents.go:537-552`; timeline reader `IssueTimelineSince` `pkg/github/issue_timeline.go:44`.
- Linked issues: `PRReferencedIssues(title, body, repo, n)` `pkg/github/pr_reference_links.go:65`; `GitHubClosingRefs` `pkg/github/pr_issue_link.go:584`.
- Holds: `ConfiguredHoldLabels` `pkg/config/hold_labels.go:8-13` (hive-wide; `ExtraHoldLabels` only while hive switch on — must also include the label when any repo opts in); consumers listed in Files examined.
- Review dispatch carve-out point: `planReviewDispatchWith` `cmd/hive/main_sweeps.go:3151`, held PRs added :3210-3211; verdict refresh `cmd/hive/main_eval_cycle.go:825-831`.
- Dashboard settings: GET `reporterTrustPayload` `pkg/dashboard/api_governor.go:129-141`, per-repo `{effective, value}` shape :72-102; PUT labels `handleGovernorLabels` :845 (body :931-939, apply :945-980, commit :1195-1200, save/rollback :1290-1304, audit `config_governor_labels` :1314); PUT repos `handleGovernorRepos` :3210 (body :3215-3236, `holdOnly` guard :3247, rollback clone `cloneGovernorRepoPolicies` :3501-3510, apply :3437-3466, audit `config_governor_repos` :3496).
- Frontend: `renderReporterTrustBlock` `pkg/dashboard/static-src/js/config-governor.js:1296` (clanker controls :1340-1356, JS preview copy :1235), repo rows `renderGovRepos` :1366 (rtRow :1445-1456, handlers :2083-2110); generated bundle via `make dashboard-gen` (`Makefile:8-13`, `pkg/dashboard/webstatic/indexgen.go:20`, manifest `static-src/manifest.txt:212`); JS tests `node --test src/pkg/dashboard/*.test.js`.
- Status/warning surface model: `prGate` in `/api/status` `pkg/dashboard/server.go:1003`/:3624, banner `static-src/js/banners.js:470-483`; per-repo banner model :492-515.
- Admin MCP: `project.issue_filter` op `pkg/adminmcp/tools_config_surface_ops.go:37, 515 (arg allowlist), 560-733 (preview), 761-820 (disclosure)`; fingerprinted state `issueFilterState` :399-407; per-repo op model `governor.label_driven` `pkg/adminmcp/tools_label_driven_ops.go` (:42-48 state, :117-214 args, :327-396 apply); bulk-with-list-fingerprint model `contributor_queue.hold_clear` `pkg/adminmcp/tools_contributor_queue.go:741-820`; stale-confirm `pkg/adminmcp/adminmcp.go:666-673`.
- Hub sync: hub record `SaaSHive.IssueFilter *config.IssueFilterConfig` `pkg/hub/saas_provision.go:436-441` (typed JSON), sent `pkg/hub/saas_provisioning.go:1525-1529`; spoke reconcile `cmd/hive/main.go:6696` (`Equal`) and :6739-6742 (whole replace). `repo_policies` are not hub-synced.
- Audit: `recordWriteAudit` `pkg/github/write_surface.go:297`; internal action constants `pkg/github/write_surface_internal.go:11-79` + `InternalWriteAuditActions` :96 (docs parity test :160 vs `docs/github-write-surface.md`); `auditFromRequest` `pkg/dashboard/audit.go:791`.

## Files examined

- pkg/github/pr_clanker_requested.go:22-225 — park flow, marker, release, budget, audit, v5 URL.
- pkg/github/reporter_trust_wait.go:18-86 — budget type, `reporterTrustClankerConfig`.
- pkg/github/issue_admitter.go:51-56 — `ReporterTrustClankerConfig` interface (no repo parameter).
- pkg/github/client.go:2203,2267,2821-2877,4974,4996,5069 — enumeration, budget, held partition, filter plumbing.
- pkg/github/pr_self_authorization.go:53-77 — `isHumanAuthor`.
- pkg/github/pr_reporter_trust.go:66,117 — per-repo predicate injection.
- pkg/github/issue_close.go:75-193 — `CloseIssue`, irreversible guard.
- pkg/github/stacked_prs_landed.go:89-93 — gated raw close example.
- pkg/github/writeback_gate.go:53 — `WritebackAllowed`.
- pkg/writeback/kinds.go:70,78; pkg/writeback/ratchet_test.go:32-33,147; testdata/direct-writes-baseline.txt:107,119 — write gate and ratchet.
- pkg/github/notification_write_sites.go:112; notification_write_sites_test.go:32 — comment write-site inventory.
- pkg/github/write_surface_internal.go:11-96 — internal audit actions.
- pkg/github/decomposed_parents.go:537-552; issue_timeline.go:14-44 — reopen-by-person detection.
- pkg/github/pr_reference_links.go:65; pr_issue_link.go:584 — linked issues from PR text.
- pkg/github/webhook_cache.go:549-625 — webhook payload struct (insufficient fields).
- pkg/github/pr_clanker_requested_test.go:43-571 — `clankerPRHarness` fixture and tests.
- pkg/github/reporter_trust_test.go:129-283,1000; reporter_trust_wait_cover_test.go:173-473 — harnesses.
- pkg/config/reporter_trust.go:30-277 — config, Equal/IsZero/Validate.
- pkg/config/issue_filter.go:130-250 — accessors.
- pkg/config/repo_policy.go:13-1004 — per-repo policies.
- pkg/config/validate.go:24,51-75; load.go:135,614-619; overlay_carry.go:52-64,458 — load/validate/overlay.
- pkg/config/hold_labels.go:8-13 — hold-label set.
- pkg/config/reporter_trust_test.go:112-289 — config tests incl. omitted-is-zero round-trip :206.
- pkg/config/agent_runtime_golden_test.go:21 — golden (reporter_trust `{}`).
- cmd/hive/github_client_config.go:92-124,247,284-297,405-468 — client wiring, predicates.
- cmd/hive/main_sweeps.go:3151,3210-3211; main_eval_cycle.go:825-831 — review dispatch includes held.
- cmd/hive/main.go:6632-6806 — hub project-config reconcile.
- cmd/hive/sentinel_events.go:11-99 — bounded event queue.
- pkg/dashboard/api_github_webhook.go:52-192 — webhook router.
- pkg/dashboard/api_pr_gate.go:17-219; api_pr_gate_backstop.go:13-62 — event + backstop + status models.
- pkg/dashboard/clanker_resolution.go:47-838 — durable relay PR ledger.
- pkg/dashboard/contribute_profiles.go:183-536 — tier and verified fields.
- pkg/dashboard/api_governor.go:72-242,845-1314,3210-3510 — settings endpoints.
- pkg/dashboard/reporter_trust_test.go:47-231 — dashboard tests.
- pkg/dashboard/settings_parity_test.go:13; settings_parity_allowlist.txt:624-656 — YAML-leaf parity.
- pkg/dashboard/admin_mcp_settings_test.go:87 — settings_read route coverage.
- pkg/dashboard/static-src/js/config-governor.js:1216-1518,2083-2152 — UI.
- pkg/dashboard/audit.go:25,303-372,428-501,791-833 — audit writer and queries.
- pkg/adminmcp/tools_config_surface_ops.go:37-820; tools_config_surface_ops_test.go:113 — issue filter op (test pins clanker refusal).
- pkg/adminmcp/tools_label_driven_ops.go; tools_contributor_queue.go:741-820; write_contract.go; adminmcp.go:545-695 — MCP patterns.
- pkg/hub/saas_provision.go:436-441,1949-1965; saas_provisioning.go:1345,1525; hub/heartbeat.go:498; hub/spoke/heartbeat.go:2950-2958 — hub sync.
- docs: contributor-relay.md:1771-1792; contributor-trust-and-roles.md:91-100; dashboard.md:1625-1634; admin-mcp.md:386,532-592,1232-1512,1977-2028; agent-configuration.md:1836-1858; labels-and-control-signals/reference.md:89-90,268; github-write-surface.md:316; notifications.md; hive.yaml.example:60-67; dashboard/openapi.json:16284,17646.
- Knowledge (`src/docs/knowledge/`): changelog-fragment-exemptions, ci-is-the-verdict, agent-pane-test-suite-hazard, docs-citation-guard, go-workspace-two-modules, dashboard-feature-flags.

## External references

- GitHub REST: closing a PR is `PATCH /repos/{o}/{r}/pulls/{n}` (`state: closed`) or `PATCH /issues/{n}`; a PR author without write access cannot reopen a PR closed by a collaborator — why the silent re-close path is rare.
- GitHub `pull_request` webhook payload: `sender`, `pull_request.user.{id,login,type}`, `pull_request.author_association` — the fields the new consumer must parse.
- GitHub `GET /users/{username}` returns the numeric `id` — used once to resolve an ACL entry.

## Prior plans / specs consulted

- None: the spektacular store holds only this spec (`20261214142531-3b06c5b1-close-unapproved-prs`). Prior intent was read from code comments citing hivecommons/hive#10766 (clanker_requested), #9665 (reporter trust), #12869 (review dispatch includes held), #16697 (park-text contributor predicate).

## Open assumptions

- The clanker resolution ledger's task_complete write plus the live claim cover every relay-authored PR; fix-pr/review tasks never open new PRs. If a relay task type opens a new PR without `LinkPR`, implement must STOP and ask.
- `GitHubVerifiedAt` is only ever set by proof of login ownership (`reissueContributorToken`, contribute_profiles.go:536).
- Hub-managed hives run a hub built from the same release, so the typed `IssueFilterConfig` carries new fields; an older hub would drop them (documented as an upgrade-order note).
- GitHub `author_association` on the webhook payload equals the REST value used by the poll path.
- The dashboard Repos tab can host per-repo action/tier/account/notice overrides without a layout redesign.

## Drafting assumptions

### Durable relay provenance source (discovery)
- **Decision**: relay provenance = live contributor claim OR an entry in the dashboard clanker resolution ledger keyed by repo#PR, exposed through a new exported lookup and injected into the client like `SetRelayContributor`.
- **Rationale**: it is the only durable PR-keyed record written from verified relay task completion; the live claim covers the window before task_complete.
- **Rejected**: duplicate-PR claim ledger (no relay flag); task-run log (no index, rotated); profile LastCompletedTask (last task only).

### Base branch (discovery)
- **Decision**: all work targets `v6`; research read `origin/v6`.
- **Rationale**: spec constraint "must target the v6 release line"; the session worktree is on v5.
- **Rejected**: planning against v5 (missing PR gate, admin MCP ops and files the plan builds on).

### Chosen direction (architecture)
- **Decision**: extend the existing clanker-requested policy with one pure decision function shared by the governor poll (backstop) and a new pull_request webhook consumer feeding a bounded worker; a separate executor does label/notice/close/audit through the writeback gate; per-repo policy resolved by a config resolver injected as a closure.
- **Rationale**: single source of truth for both paths; meets the 5-min (webhook) and 15-min (poll backstop) bounds; reuses the existing marker, release, budget and label logic; keeps the write ratchet green.
- **Rejected**: separate package with its own scheduler like pkg/prgate (duplicates park logic); poll-only (misses 5-min bound and review-before-decision).

### Mode-entry times as hive state, not config (architecture)
- **Decision**: persist per-repo `close`/`report` entry timestamps in a small JSON state file under /data, reconciled whenever the effective action changes.
- **Rationale**: entry time must survive restarts but is runtime state; putting it in hive.yaml would break the "configuration unchanged after load+save" criterion.
- **Rejected**: config field (round-trip break); in-memory only (restart would turn every open PR into a post-entry PR and close it).

### Safety-limit window storage (architecture)
- **Decision**: in-memory rolling window per repo, rebuilt from the last hour of `clanker_requested_closed` audit rows at start.
- **Rationale**: audit rows already exist for every close; no new store.
- **Rejected**: persisted counter file (redundant with audit).

### Hold-label set when only a repo opts in (architecture)
- **Decision**: include the policy label in the hive hold set when the hive switch is on OR any repo has its own non-off action.
- **Rationale**: the hold-label set is hive-wide (`pkg/config/hold_labels.go`); otherwise a per-repo-only opt-in would park PRs without holding them.
- **Rejected**: per-repo hold sets (large refactor of every hold consumer for no user-visible gain).

### Governor poll interval meets the 15-minute bound (architecture)
- **Decision**: use the existing governor poll as the backstop and assert in tests that a missed event is handled on the next poll; document that the bound assumes the poll interval is under 15 minutes, and add a dedicated 10-minute backstop ticker only if the configured poll interval exceeds it.
- **Rationale**: the poll already calls the park path per open PR; the PR gate's 10-minute backstop is the precedent if a ticker is needed.
- **Rejected**: always adding a second ticker (double GitHub reads on every hive).

### Conventions selected (architecture)
- **Decision**: apply ci-is-the-verdict, agent-pane hazard, changelog fragments, docs-citation guard, two-module workspace, signed commits/emoji titles; drop dashboard-feature-flags.
- **Rationale**: those govern the files and PRs this plan produces; no new dashboard flag is added.
- **Rejected**: listing every knowledge entry (noise).

### Account-ID resolution endpoint (data_structures)
- **Decision**: a dedicated owner-only resolve endpoint looks up the numeric ID when an operator adds a login (dashboard and admin MCP both call it before saving), and the save stores `{id, login}`.
- **Rationale**: keeps the settings PUT free of GitHub calls and makes "unknown login refused" a clean 404 before anything is written.
- **Rejected**: resolving inside the settings PUT (slow save, mixed failure modes).

### Keep the legacy hive_label_applied audit row on park (data_structures)
- **Decision**: parks write both the existing `hive_label_applied reason=clanker_requested` row and the new `clanker_requested_parked` row.
- **Rationale**: existing readers count clanker parks by the old row (clanker_resolution.go:764-767 style); the new row makes the activity counts uniform.
- **Rejected**: replacing the old row (breaks existing readers).

### Hub upgrade order documented, not enforced (dependencies)
- **Decision**: document that hub-managed hives should upgrade the hub before (or with) the hive; no runtime guard.
- **Rationale**: hub and hive ship from the same release; the hub record is admin-managed meta and rarely carries a filter; enforcing version skew is out of scope.
- **Rejected**: refusing new settings on hub-managed hives with an older hub (no reliable version signal on the spoke).

### Detecting "lost approval" (tasks)
- **Decision**: keep a per-PR "seen approved" set in the mode-entry state file; a PR seen approved while open and now unapproved is parked (never closed); a PR never seen approved follows the entry-time rule.
- **Rationale**: the spec's "losing approval never closes an open PR" needs memory of prior approval; label/notice absence cannot distinguish "never approved but opened before entry" from "was approved".
- **Rejected**: re-deriving from audit rows (approvals are not audited); treating every pre-existing PR as lost approval (wrong for PRs opened after entry by authors approved only briefly).

### Task granularity for the RFC (tasks)
- **Decision**: 18 agent tasks in 4 milestones, under the RFC's 20-task limit; no human tasks (manual checks live in Testing Approach).
- **Rationale**: each task is one reviewable PR with one concern (AGENTS.md); park fixes first as the user asked.
- **Rejected**: merging UI and endpoint tasks (PRs too large); splitting docs per surface into separate tasks (would exceed 20).

## Rehydration cues

- `spektacular spec file read 20261214142531-3b06c5b1-close-unapproved-prs`
- `git worktree add --detach <tmp>/v6 origin/v6` then read the files above.
- Re-read: pkg/github/pr_clanker_requested.go, pkg/config/reporter_trust.go, pkg/config/repo_policy.go:735-847, cmd/hive/github_client_config.go:400-470, pkg/dashboard/clanker_resolution.go, pkg/dashboard/api_governor.go:845-1314 and :3210-3510, pkg/adminmcp/tools_config_surface_ops.go, pkg/adminmcp/tools_contributor_queue.go:741-820, pkg/writeback/ratchet_test.go.
- Knowledge: `git show origin/v6:src/docs/knowledge/<entry>.md` for the six entries above.
