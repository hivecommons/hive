---
created_date: "2026-12-14"
document_status: final
closed_date: "2026-12-14"
---

# Context: 20261214142531-3b06c5b1-close-unapproved-prs

## Current State Analysis

All references are to `origin/v6` (17cb5402e), paths under `src/`.

- **The clanker-requested policy only parks.** `parkClankerRequestedPR` (`pkg/github/pr_clanker_requested.go:159-225`) runs from the governor poll (`pkg/github/client.go:2868`). It skips non-human authors, trusted reporters and live relay claimants, posts a one-time notice (marker `<!-- hive:clanker-requested -->`), and treats any non-App removal of the label as a permanent release. A per-poll budget of 10 is shared across repos (`client.go:2203`).
- **The settings are hive-wide only.** They live in `project.issue_filter.reporter_trust` (`pkg/config/reporter_trust.go:54-63`). There is no per-repo field. `ValidateReporterTrust` runs only on the dashboard PUT, not at load (`pkg/config/validate.go:24`).
- **Relay provenance is a live claim** that expires after 30 minutes (`cmd/hive/github_client_config.go:418-468`, `pkg/claims/claims.go:314`). A durable PR-keyed record exists in the dashboard's clanker resolution ledger (`pkg/dashboard/clanker_resolution.go`), but it isn't exported.
- **The relay doc link is pinned to `blob/v5`** (`pr_clanker_requested.go:25`).
- **Review dispatch includes held PRs** (`cmd/hive/main_sweeps.go:3210-3211`), so a parked PR still gets reviewed.
- **There's no PR close helper.** Closes elsewhere go through `WritebackAllowed` plus a raw edit (`pkg/github/stacked_prs_landed.go:89-93`), counted by the direct-write ratchet.
- **The webhook router** (`pkg/dashboard/api_github_webhook.go:52`) fans out to consumers. The shared payload struct lacks `sender`, `user.id` and `author_association`.
- **The admin MCP refuses the clanker fields today** (`pkg/adminmcp/tools_config_surface_ops.go:515`, pinned by `tools_config_surface_ops_test.go:113`).
- **The hub syncs the issue filter** as a typed struct and replaces it whole (`cmd/hive/main.go:6696,6739`). `repo_policies` are not hub-synced.

## Per-Task Technical Notes

All paths are relative to the `hive` repo root on branch `v6`. Line numbers come from `origin/v6` at 17cb5402e and drift as tasks land, so anchor on the named declarations. Every task follows the same procedure:
- Write the failing tests first, then implement.
- Locally, only `gofmt -l` the changed files.
- Commit with `git commit -s`, push, and read `gh pr checks`.
- Add a `changelog.d/<category>-<slug>.md` fragment at the repo root (one `- ` bullet) for user-visible `src/` changes. Test-only and `src/docs/` changes are exempt.
- PR titles: 🐛 for the M1 fixes, ✨ for features, 📖 for docs.

### Task: Durable relay provenance and current relay link for park mode

- `src/pkg/dashboard/clanker_resolution.go:274,341,380-424` — add an exported, read-locked `(*clankerLedger).HasPR(repo string, number int) bool` keyed by `clankerKey`. Expose it as `(*Server).ClankerLedgerHasPR` (find where the ledger hangs off `Server` near `noteClankerPRLinked` :838).
- `src/pkg/github/pr_clanker_requested.go:42-64` — add `RelayPRFunc` and `SetRelayPR(fn)`. Change `isRelayContributor(login)` at :177 to `isRelayPR(repo, number, login)`, which returns true if the live-claim predicate or the ledger predicate says so. Keep `SetRelayContributor` as the live-claim input.
- `src/cmd/hive/github_client_config.go:290,418-468` — wire `client.SetRelayPR(func(repo, n, login) { return ledgerHasContributor(b.issueClaims, login) || server.ClankerLedgerHasPR(repo, n) })`. Find where the dashboard `Server` is reachable in boot wiring.
- `src/pkg/github/pr_clanker_requested.go:25` — replace the hard-coded `blob/v5` URL with a release-line-aware constant. Derive the branch from the build's release line (search for an existing `ReleaseLine`/`version.Branch` helper; if none exists, use a `v6` constant next to the other doc links and a test that pins it to the module's release line).
- Tests:
  - `src/pkg/github/pr_clanker_requested_test.go` (`clankerPRHarness` :43): add `TestFetchPRs_ClankerRequestedRelayLedgerSurvivesClaimExpiry` and `..._RelayLiveClaimBeforeLedger`.
  - Assert the notice link in `TestFetchPRs_ClankerRequestedParksUntrustedDirectPROnce` (:282).
  - `src/pkg/dashboard/clanker_resolution_test.go` (find it): add a `HasPR` case.
  - `src/cmd/hive/claimswire_test.go`: cover the combined predicate.
- `src/pkg/writeback/testdata/direct-writes-baseline.txt:107` — expected unchanged; there are no new writes.
- Changelog: `changelog.d/fixed-clanker-relay-provenance.md`.
- **Complexity:** Low. **Token estimate:** ~25k. **Agent strategy:** single agent, sequential.

### Task: Clanker policy settings and per-repository resolution

- `src/pkg/config/reporter_trust.go:30-64` — add:
  - `ClankerRequestedAction *string` (`clanker_requested_action`)
  - `ClankerRequestedApprovedTiers *[]string`
  - `ClankerRequestedApprovedUsers []ClankerApprovedUser` (`{ID int64 yaml:"id" json:"id"; Login string}`)
  - `ClankerRequestedCloseMessage`, `ClankerRequestedParkMessage string`

  All omitempty, with YAML and JSON tags. Also add the constants `MaxClankerRequestedMessageLen = 4000`, `DefaultClankerApprovedTiers = [trusted, merger, advisor]` and `KnownContributorTiers` (`newcomer`, `contributor`, `trusted`, `merger`, `advisor`).
- `src/pkg/config/reporter_trust.go:202-224` — extend `Equal` and `IsZero`. Add helpers for the slice pointer and the users slice.
- `src/pkg/config/reporter_trust.go:228-255` — extend `ValidateReporterTrust`: action enum, known tiers, message length, user ID > 0 and non-empty login, no duplicate IDs.
- `src/pkg/config/validate.go:24,51-75` — call `ValidateReporterTrust(c.Project.IssueFilter.ReporterTrust)` at load. Validate each `RepoPolicy`'s clanker fields in the repo_policies loop.
- `src/pkg/config/repo_policy.go:13-111` — add `ClankerRequestedAction *string`, `ClankerRequestedApprovedTiers *[]string`, `ClankerRequestedApprovedUsers []ClankerApprovedUser`, `ClankerRequestedCloseMessage`, `ClankerRequestedParkMessage *string`.
- `src/pkg/config/repo_policy.go:461-464` — extend `repoPolicyHasNoOverrides` with the new fields.
- `src/pkg/config/repo_policy.go:735-847` — add `SetClankerRequestedForRepos(map[string]*ClankerRepoOverride)`, modelled on `SetLabelDrivenForRepos`.
- New `src/pkg/config/clanker_policy.go` — add `type ClankerAction`, `type ClankerPolicy`, `(c *Config) ClankerRequestedPolicyForRepo(repo) ClankerPolicy` (inherit rules per spec: own action, else the hive-wide action while `ClankerRequestedOn()`, else Off), and `(c *Config) ClankerRequestedActiveAnywhere() bool`.
- `src/pkg/config/reporter_trust.go:167` and `src/pkg/config/hold_labels.go:8-13` — make the hold set include the label when `ClankerRequestedActiveAnywhere()`. This needs `ConfiguredHoldLabels` to consult the Config, not just `ReporterTrust`.
- `src/pkg/config/issue_filter.go:141-157` — `Equal`/`IsZero` already delegate. Add accessors as needed.
- `src/cmd/hive/main.go:6696,6739-6742` — no code change expected. Add a test in `src/cmd/hive` asserting that a hub project config carrying the new fields replaces them, and that an identical one is a no-op (find the existing reconcile tests by grepping `IssueFilter.Equal`).
- Tests:
  - `src/pkg/config/reporter_trust_test.go`: `TestReporterTrust_ClankerActionDefaultsAndValidation`, `..._ApprovedTiersEmptyVsOmitted`, `..._UsersValidation`, `..._MessagesCap`, `..._EqualCoversNewFields`, and `..._OldConfigRoundTripsUnchanged`, extending :206.
  - New `src/pkg/config/clanker_policy_test.go` for resolver inherit and switch cases, plus the hold-label case.
  - `src/pkg/config/testdata/agent_runtime_golden.json:14` — must stay `{}`.
- `src/pkg/dashboard/settings_parity_allowlist.txt:624-656` — add temporary `# TODO` entries for the new leaves. The two dashboard UI tasks remove them.
- Changelog: `changelog.d/added-clanker-requested-settings.md`.
- **Complexity:** Medium. **Token estimate:** ~45k. **Agent strategy:** two parallel agents (hive-wide fields and validation; repo policy, resolver and hold labels), then sequential integration of the tests.

### Task: Approval check with verified tiers and approved accounts

- `src/pkg/dashboard/contribute_profiles.go:497-507` — add `ContributorTierAndVerifiedByLogin(login) (tier string, verified bool, ok bool)`, with `verified = p.GitHubVerifiedAt != ""` (field :183-189).
- New `src/pkg/github/clanker_approval.go` — add the `ClankerReason` constants, `ClankerApproval`, `ClankerApprovalFunc`, and `(c *Client) SetClankerApproval(fn)` (pattern: `SetReporterTrustHoldEnabled` `src/pkg/github/pr_reporter_trust.go:66`).
- New `src/cmd/hive/clanker_approval_wire.go` — add `clankerApproval(cfg, tierLookup)(repo, login, id, assoc)`:
  1. `cfg.Project.IssueFilter.ReporterTrust.Trusted(login, assoc)` (unchanged);
  2. the policy's `ApprovedIDs[id]`;
  3. a tier lookup that requires verified, is not revoked, and is in `ApprovedTiers`.

  Collect the reasons. Wire it in `src/cmd/hive/github_client_config.go` beside :290-297.
- Tests:
  - `src/cmd/hive/clanker_approval_wire_test.go`: tier matrix, unverified, revoked, ID matched after rename, any single source, reason sets. Model: `TestParkTextContributorTierAware` `src/cmd/hive/firsttimer_wire_test.go:228`.
  - Dashboard accessor test.
- Issue admission and the merge hold must not read this predicate. Add a regression test that `ReporterTrust.Trusted` results are unchanged.
- **Complexity:** Low. **Token estimate:** ~25k. **Agent strategy:** single agent.

### Task: Record when each repository enters close or report

- The same state file also keeps a per-PR "seen approved" set (`repo#n → first_seen_approved_at`), written by the executor whenever an open PR is evaluated as approved and pruned when the PR closes. The decision rule reads it to tell "lost approval" (park, never close) from "never approved" (close if opened after entry).
- New `src/pkg/github/clanker_mode_entries.go` (or `src/pkg/clankerstate/` if the github package must stay free of file I/O; check how other `/data/*.json` state is owned, e.g. `pkg/dashboard/clanker_resolution.go:725-750`):
  - a JSON file `/data/clanker-mode-entries.json`, written atomically, shaped `{repo: {action, entered_at}}`;
  - `EnteredAt(repo, action)`;
  - `Reconcile(effective map[string]ClankerAction, now)`.
- `src/cmd/hive/github_client_config.go` and the config-reload points (`src/cmd/hive/main.go:2777,6800`, where hold labels are re-pushed): call `Reconcile` with the effective action for every `project.repos` entry on boot, after every dashboard settings save, and on hub reconcile.
- Client setter `SetClankerModeEntries`.
- Tests: switch-on and hive-wide action change record entry times for inheriting repos; close→park→close re-records; the file survives reload and is not in the saved config.
- **Complexity:** Low. **Token estimate:** ~20k. **Agent strategy:** single agent.

### Task: Decision rules for every mode

- New `src/pkg/github/clanker_decision.go` — `ClankerPRFacts`, `ClankerOutcome`, and `DecideClankerRequested(policy, facts, approval, relay, entered, enteredOK)`. Rule order:
  1. off → None
  2. non-human or relay → None
  3. released → None
  4. approval error → Defer
  5. approved → ReleaseCleanup if `Labelled && Event==Reopened`, else None
  6. lost approval: `facts.SeenApproved` (the PR was evaluated as approved at least once, recorded in the mode-entry state's per-PR "seen approved" set by the executor) → Park in close/park, None in report/off
  7. author reopen of a policy-closed PR → per current action
  8. close: created/reopened ≥ entry → Close, else Park
  9. park → Park
  10. report: created ≥ entry → WouldClose, else None
- New `src/pkg/github/clanker_decision_test.go` — one table covering every spec acceptance criterion in the Modes, Approved, Exempt, Closing and Report groups. Write it before the function.
- **Complexity:** Medium. **Token estimate:** ~30k. **Agent strategy:** single agent; the table test first.

### Task: Carry out close and report outcomes on GitHub

- `src/pkg/github/pr_clanker_requested.go:159-225` — refactor `parkClankerRequestedPR` into `evaluateClankerRequestedPR(ctx, repo, pr, labels, budget, event)`. It gathers facts lazily (comments `listIssueComments` :183, label-unlabel history :132-153, and reopen actor via `IssueTimelineSince` `src/pkg/github/issue_timeline.go:44`, following `reopenedByPersonAfterAutoClose` `src/pkg/github/decomposed_parents.go:537-552`), calls `DecideClankerRequested`, then executes.
- New `src/pkg/github/clanker_executor.go`:
  - park: keep the existing label, comment and rollback;
  - close: label, comment, then a gated close via `Issues.Edit(State: "closed")` with `// writeback:gated: WritebackAllowed(KindClankerRequestedClose)` (model `src/pkg/github/stacked_prs_landed.go:89-93`);
  - re-close: gated close only;
  - release cleanup: `RemoveLabel`;
  - would-close: audit only.
- `src/pkg/writeback/kinds.go:70-78` — add `KindClankerRequestedClose`. Update `src/pkg/writeback/testdata/direct-writes-baseline.txt:107` only if counts move between files.
- `src/pkg/github/write_surface_internal.go:11-96` — add the actions `clanker_requested_closed|reclosed|parked|would_close|released`. Add rows in `src/docs/github-write-surface.md` near :316. The parity test is `write_surface_internal_test.go:160`.
- `src/pkg/github/notification_write_sites.go:112` — register the new comment-writing functions. Add rows in `src/docs/notifications.md`.
- `src/pkg/github/client.go:2868` — call `evaluateClankerRequestedPR(..., EventPoll)`. Keep the call before the held partition at :2877.
- Audit fields: `repo`, `number`, `author_login`, `author_id` (`pr.GetUser().GetID()`), `reasons`, `actor` (`hiveWriteMeta()` `write_surface_internal.go:88`).
- Tests: extend `clankerPRHarness` (`src/pkg/github/pr_clanker_requested_test.go:130-245`) with PATCH issue (close), GET timeline and DELETE label. Add `TestClanker_ClosesUnapprovedAfterEntry`, `_ParksBeforeEntry`, `_ReportWritesAuditOnly`, `_ReleaseCleanupRemovesLabel`, `_CommentFailureLeavesPRUntouched`, `_AuditRowsCarryReasons`, and `_PollBackstopClosesWithoutWebhook`. Use `captureAudit`/`findAudit` (`write_surface_test.go:28,34`).
- Changelog: `changelog.d/added-clanker-requested-close-report.md`.
- **Complexity:** High. **Token estimate:** ~60k. **Agent strategy:** parallel analysis (fact gathering, executor writes, audit and inventories), then sequential integration into the poll path.

### Task: Editable notices with linked issues

- New `src/pkg/github/clanker_notices.go`:
  - `renderClankerNotice(kind, policy, linked []PRLinkedIssue, relayURL)`;
  - placeholders `{linked_issues}` and `{relay_setup_url}`;
  - when there are no linked issues, drop the line or sentence that contains `{linked_issues}`;
  - when there are several, join them as `#1, #2`;
  - the marker `<!-- hive:clanker-requested -->` for park is kept, and the close marker is `<!-- hive:clanker-requested:close -->`, always prepended outside the operator text;
  - the addendum is appended.
- Linked issues: `PRReferencedIssues` `src/pkg/github/pr_reference_links.go:65` and `GitHubClosingRefs` `src/pkg/github/pr_issue_link.go:584`.
- Default close wording is the user-approved text recorded in the spec interview. Default park wording is today's `clankerRequestedNotice` (`pr_clanker_requested.go:103`), with placeholders.
- `src/pkg/github/pr_clanker_requested.go:115-128` — notice detection per kind via markers.
- Export the renderer for the dashboard preview, e.g. `github.RenderClankerNoticePreview`.
- Tests: override precedence, 0/1/2 linked issues, addendum order, and no second notice after a wording change.
- **Complexity:** Low. **Token estimate:** ~20k. **Agent strategy:** single agent.

### Task: Hourly safety limit for automatic closes

- New `src/pkg/github/clanker_safety_limit.go` — a per-repo rolling window of automatic close timestamps (60 per hour). `Seed(rows)` takes the last hour's `clanker_requested_closed` audit rows. Seed it from the dashboard at boot via `ActionsWithPrefixSince` (`src/pkg/dashboard/audit.go:446`), wired in `src/cmd/hive`.
- The executor (`clanker_executor.go`) consults it only for `Close` outcomes from Opened/Reopened/Poll events. When exceeded, it parks instead and writes a `clanker_requested_safety_deferred` audit row. Re-close and backlog bypass it.
- Health flag for the status task.
- Tests: 61st parked; re-close after 60 still closes; seeding after restart counts prior closes.
- **Complexity:** Low. **Token estimate:** ~15k. **Agent strategy:** single agent.

### Task: Act on new and reopened PRs from webhook events

- New `src/pkg/dashboard/api_clanker_webhook.go` — `observeClankerRequestedEvent(event, body)` parses a private struct: `action`, `repository.full_name`, `sender.{login,type}`, `pull_request.{number, user{id,login,type}, author_association, created_at, draft}`. Model: `observePRGateEvent` `src/pkg/dashboard/api_pr_gate.go:86-150`. Call it from `handleGitHubWebhook` `src/pkg/dashboard/api_github_webhook.go:164` (beside the PR gate consumer).
- New `src/cmd/hive/clanker_events.go` (or in the dashboard via deps) — a bounded (depth 256), de-duplicating single-worker queue, modelled on `src/cmd/hive/sentinel_events.go:11-84`. The worker re-reads the PR and calls `Client.EvaluateClankerRequestedPR(ctx, repo, n, event, sender)`, exported from the executor. While queued, the client marks the PR "pending decision" (used by the review filter task).
- Tests: payload fixture under `src/pkg/dashboard/testdata/clanker/` (copy the shape of `testdata/pr_gate/pull_request_opened.json`); only opened/reopened are routed; de-duplication; bounded depth; sender captured.
- **Complexity:** Medium. **Token estimate:** ~30k. **Agent strategy:** single agent.

### Task: Keep review work off PRs the policy is deciding or has closed

- `src/cmd/hive/main_sweeps.go:3151,3210-3211` (`planReviewDispatchWith`) — drop candidates where `client.ClankerRequestedBlocksReview(repo, n, labels)` is true: the effective action is Close and (the PR carries the policy label, or decision-pending is set, or the author is unapproved and undecided).
- `src/cmd/hive/main_eval_cycle.go:825-831` — apply the same filter to the verdict refresh.
- New `src/pkg/github/clanker_review_gate.go` — the `ClankerRequestedBlocksReview` predicate and the pending set (set by the webhook queue and the poll before deciding, cleared after the outcome).
- Tests: `src/cmd/hive` review dispatch tests (grep `planReviewDispatchWith` tests). Blocked in close; released PR allowed; park, report and off unchanged.
- **Complexity:** Medium. **Token estimate:** ~25k. **Agent strategy:** single agent.

### Task: Dashboard settings endpoints and account lookup

- `src/pkg/dashboard/api_governor.go:129-141` — add the camelCase clanker fields (`clankerRequestedAction`, `clankerRequestedApprovedTiers`, `clankerRequestedApprovedUsers`, `clankerRequestedCloseMessage`, `clankerRequestedParkMessage`, `knownContributorTiers`, `defaultCloseMessage`, `defaultParkMessage`) to `reporterTrustPayload`.
- `src/pkg/dashboard/api_governor.go:931-980` — extend the PUT body with pointer fields, apply them to `rt`, and validate with `ValidateReporterTrust`.
- `src/pkg/dashboard/api_governor.go:72-102,242` — add `repoClankerRequested[repo] = {effective:{…}, value:{…}}`.
- `src/pkg/dashboard/api_governor.go:3215-3236,3247,3437-3466` — add the `RepoClankerRequested map[string]*clankerRepoBody` body field, include it in the `holdOnly` guard, and apply it via `SetClankerRequestedForRepos`.
- `src/pkg/dashboard/api_governor.go:3501-3510` — clone the new slice fields.
- Audit: extend the `config_governor_labels` and `config_governor_repos` details (:1314, :3496) with before/after for the clanker fields. Use `auditDetail` (`src/pkg/dashboard/audit.go:833`), or a JSON detail if it is too long.
- New `src/pkg/dashboard/api_clanker_accounts.go` — `POST /api/clanker-requested/accounts/resolve`. Owner-only (`requireOwnerRole` `api_agent_control.go:745`). Calls a new `Client.ResolveGitHubUser(ctx, login) (id int64, login string, err)` (`Users.Get`; pattern `src/pkg/github/bot_user.go:41`). Returns 404 for an unknown login. Register it in `src/pkg/dashboard/api.go` near :246-356.
- `src/pkg/dashboard/admin_mcp_settings_test.go:22,87` — the resolve route is a POST, so it isn't affected. Ensure no new GET is left uncovered.
- `dashboard/openapi.json:16284,17646` — document the fields and the new route.
- After a save, call `Reconcile` on the mode entries (the record-entry task) and `SetIssueFilter`.
- Tests: extend `src/pkg/dashboard/reporter_trust_test.go:47-231`; add `TestHandleGovernorRepos_ClankerOverrides`, the resolve endpoint (200, 404, non-owner 403), and rollback on save failure (`governor_save_failure_test.go:12`).
- **Complexity:** Medium. **Token estimate:** ~40k. **Agent strategy:** two parallel agents (Labels/hive-wide plus resolve; Repos per-repo), then integration.

### Task: Dashboard controls for the hive-wide policy

- `src/pkg/dashboard/static-src/js/config-governor.js:1216-1356` — extend `reporterTrustState`/`stageReporterTrust` and the "Clanker-requested PRs" markup:
  - action `<select>`;
  - tier checkboxes from `knownContributorTiers`;
  - account list with add (calls resolve) and remove;
  - close/park notice textareas (maxlength 4000), with Preview (render via a server preview endpoint, or a JS copy kept in sync with a Go test — prefer a server `POST /api/clanker-requested/notice/preview` that uses the exported renderer) and Reset.
- `src/pkg/dashboard/static-src/js/config-governor.js:1235-1245` — replace the JS copy of the notice wording with the server preview.
- Run `make dashboard-gen` (`Makefile:8-13`) to regenerate `src/pkg/dashboard/static/index.html`. CI's `dashboard-gen-check` verifies it.
- `src/pkg/dashboard/settings_parity_allowlist.txt:624-632` — remove the TODO entries for the hive-wide clanker leaves.
- Tests: new `src/pkg/dashboard/clanker_requested_settings.test.js` (node:test plus vm, model `governor_bulk_switch.test.js`); `settings_parity_test.go:13` passes.
- Changelog: `changelog.d/added-clanker-requested-dashboard.md`.
- **Complexity:** Medium. **Token estimate:** ~35k. **Agent strategy:** single agent.

### Task: Dashboard per-repository overrides

- `src/pkg/dashboard/static-src/js/config-governor.js:1366-1518,2083-2152` — on each repo row (next to the `rtRow` :1445-1456), add:
  - action select (inherit/off/park/close/report);
  - tier set (inherit, or replace with checkboxes, with "empty" shown explicitly);
  - extra accounts (add/remove via resolve);
  - notice overrides (inherit/override).

  Add a payload builder `repoClankerRequestedPayload`, like `repoReporterTrustHoldPayload` :2094.
- `src/pkg/dashboard/settings_parity_allowlist.txt:656` — remove the clanker repo_policies TODO entries.
- `make dashboard-gen`.
- Tests: `src/pkg/dashboard/clanker_repo_overrides.test.js`; Go handler coverage comes from the endpoints task.
- **Complexity:** Medium. **Token estimate:** ~30k. **Agent strategy:** single agent.

### Task: Close the parked backlog on demand

- New `src/pkg/github/clanker_backlog.go`:
  - `ListClankerBacklog(ctx, repo)` searches open PRs carrying the policy label (search API or `Issues.ListByRepo` with label), then filters released, relay, automation and now-approved PRs. It returns a list and a fingerprint (sha256 of sorted numbers).
  - `QueueClankerBacklog(repo, numbers, actor)`.
  - `processBacklog` runs from the poll after new PRs, at most 10 per poll. It re-checks each PR, then closes it with the close notice through the executor (bypassing the safety limit).
  - Writes the audit row `clanker_requested_backlog_run` with the operator.
- New `src/pkg/dashboard/api_clanker_backlog.go`:
  - `POST /api/clanker-requested/backlog/preview {repo}` and `POST .../confirm {repo, fingerprint}`, owner-only;
  - 409 when the fingerprint differs;
  - offered only when the effective action is park or close.
- `src/pkg/dashboard/static-src/js/config-governor.js` (repo row) — a "Close parked backlog…" button and dialog: list, confirm, refused-on-change message. Then `make dashboard-gen`.
- Inventories: notification write site for the close notice; write-surface audit action.
- Tests:
  - client: the four-PR scenario, batching 25→10 per poll with a new PR interleaved, 70 closed with no safety-limit warning, re-check skip;
  - dashboard: preview/confirm/409, refused on report/off;
  - JS: dialog stale path.
- **Complexity:** Medium. **Token estimate:** ~40k. **Agent strategy:** two parallel agents (client backlog; dashboard endpoints and dialog), then integration.

### Task: Admin MCP reads and writes the hive-wide policy

- `src/pkg/adminmcp/tools_config_surface_ops.go:399-461` — add the clanker fields to `issueFilterState` and `readIssueFilterState` (they are fingerprinted).
- `src/pkg/adminmcp/tools_config_surface_ops.go:475-562` (`parseIssueFilterArgs`, allowlist :515) — accept `clanker_requested`, `clanker_requested_label`, `clanker_requested_addendum`, `clanker_requested_action`, `clanker_requested_approved_tiers` (listChange), `clanker_requested_approved_users` (listChange of logins; preview calls the resolve endpoint and refuses unknown logins), `clanker_requested_close_message` and `clanker_requested_park_message`.
- `src/pkg/adminmcp/tools_config_surface_ops.go:564-579` — schema.
- `src/pkg/adminmcp/tools_config_surface_ops.go:616-733` — change rows and body.
- `src/pkg/adminmcp/tools_config_surface_ops.go:761-820` — extend `issueFilterDisclosure` with a PR-side widening section implementing the exhaustive rule (action order close > park > report/off, switch off, tier added, account added, association or login added).
- `src/pkg/adminmcp/tools_config_surface_ops_test.go:113` — invert the "clanker field refused" case. Add widening, tightening, stale and unknown-login tests.
- `src/docs/admin-mcp.md:1432-1491` — document the fields and the widening rule.
- **Complexity:** Medium. **Token estimate:** ~35k. **Agent strategy:** single agent.

### Task: Admin MCP per-repository overrides and backlog close

- New `src/pkg/adminmcp/tools_clanker_repo_ops.go` — `repository.clanker_requested`, modelled on `src/pkg/adminmcp/tools_label_driven_ops.go` (state :42-101, args :117-214, apply :327-396). It reads `repoClankerRequested` from GET `/api/config/governor` and PUTs `repoClankerRequested` to `/api/config/governor/repos`. Widening is flagged when an override is removed and the hive value is looser, or when the action moves down, tiers widen, or accounts are added.
- New `src/pkg/adminmcp/tools_clanker_backlog_ops.go` — `repository.clanker_requested_backlog`, modelled on `contributor_queue.hold_clear` `src/pkg/adminmcp/tools_contributor_queue.go:741-820`. The preview calls `/api/clanker-requested/backlog/preview` and fingerprints the list. `ConfirmGuard` re-reads it. Confirm POSTs `/backlog/confirm`.
- Register both in `DefaultWriteOps` (`src/pkg/adminmcp/tools_agent_ops.go:26-50`).
- `src/docs/admin-mcp.md:1232-1260,1493-1512,1977-2028` — operations table rows and sections. The guard is `tools_settings_test.go:66` (for sections). Check for an operations-list guard as well.
- Tests: per-repo set/clear/widening; backlog preview lists, confirm, stale.
- **Complexity:** Medium. **Token estimate:** ~35k. **Agent strategy:** two parallel agents (per-repo op; backlog op).

### Task: Activity counts and cannot-act warnings

- New `src/pkg/dashboard/clanker_status.go` — `(s *Server) ClankerRequestedStatus(now)` builds the per-repo windows (24h/7d/30d) from audit rows via `ActionsWithPrefixSince(since, "clanker_requested_", "")` (`src/pkg/dashboard/audit.go:446`):
  - maintainer reopens come from `clanker_requested_released` rows with `via=reopen`;
  - skipped counts are de-duplicated by repo#PR per window;
  - health comes from the executor (refused-write streak, failed-check streak), the safety limit and the webhook-seen tracker (a missing-events warning after two consecutive backstop runs that found PRs never seen by the webhook consumer, but only on hives where the router has received any webhook);
  - a `backstop_only` note when no webhook has ever been received.
- `src/pkg/dashboard/server.go:1003,3624` — add `ClankerRequested *ClankerRequestedStatus json:"clankerRequested,omitempty"` to the `/api/status` payload.
- `src/pkg/dashboard/static-src/js/banners.js:470-515` — per-repo warning banners and the note. Show the activity view in the Reporter trust block and on the repo row (`config-governor.js`). Then `make dashboard-gen`.
- Admin MCP: confirm that `/api/status` is already readable (`status` tool), or add a settings section. Keep `admin_mcp_settings_test.go:87` green.
- Tests:
  - Go: seeded audit rows give the expected windows; skipped counted once; each warning sets and clears; backstop-only note.
  - JS: banner rendering.
- Changelog: `changelog.d/added-clanker-requested-activity.md`.
- **Complexity:** Medium. **Token estimate:** ~35k. **Agent strategy:** two parallel agents (Go status; UI), then integration.

### Task: Operator and contributor documentation

- `src/docs/contributor-relay.md:1771-1792` — rewrite "Steering outside PRs to the relay": YAML for all keys and defaults, the three actions, per-repo overrides, approval sources, exemptions, close and reopen behaviour, the report-first rollout, the backlog, the safety limit, and the notice editing.
- `src/docs/contributor-trust-and-roles.md:91-100` — how tiers approve PRs (verified, default tiers, revoked).
- `src/docs/dashboard.md:1625-1634` — the new controls, repo-row overrides, activity and warnings, the backlog dialog.
- `src/docs/agent-configuration.md:1836-1858` and `src/docs/labels-and-control-signals/reference.md:89-90,268` — key reference, including the `repo_policies[]` fields.
- `src/hive.yaml.example:60-67` — commented example.
- `src/docs/admin-mcp.md` — cross-check that the MCP tasks documented their parts.
- Hub-managed hives: an upgrade-order note (upgrade the hub first; older hubs drop new fields on re-save).
- If CI's citation guard reports drift, run `python3 src/scripts/check-docs-citations.py --fix` (knowledge: docs-citation-guard). Never hand-edit citations.
- The docs must not name any particular project, hive or person as the motivation.
- Docs-only, so no changelog fragment (`src/docs/` is exempt). The example config is under `src/` but is not code; if the guard requires it, add the `no-changelog` label.
- **Complexity:** Low. **Token estimate:** ~25k. **Agent strategy:** single agent.

## Testing Strategy

The testing strategy applies per task:
- Each behaviour task opens with failing tests for the acceptance criteria it owns, on the existing harnesses: `clankerPRHarness`, the reporter-trust harnesses, the dashboard `reporter_trust_test.go`, the node `*.test.js` files and the admin MCP op tests. It then implements in the same PR.
- The decision-rules task carries the single table test covering the spec's state model. Every later task adds integration tests for its own effects.
- CI is the verdict.

**Failing tests first (spec constraint).** Every behaviour task starts with tests that capture the acceptance criteria it owns and fail against the current code. The implementation follows, in the same PR. CI is the only verdict: nothing is run locally except Go formatting of the changed files.

**Kinds of tests:**
- **Unit tests, table-driven, on the decision function.** This is the heaviest coverage, because the whole state model lives there. Every mode, the entry boundary and re-entry, hive-wide switch and inherit, exemptions, releases (label removal, maintainer reopen), author reopen in each mode, a reopen of a PR the policy didn't close, gaining and losing approval in each mode, report scoping, check errors (defer), and the safety-limit fall-back to park. Each acceptance criterion in the spec's Closing, Who is approved, Always exempt and Report-only groups maps to at least one row.
- **Config unit tests.** Defaults; validation at load and on save (unknown tier, blank or over-long notice, malformed account); `Equal` and `IsZero` covering every new field; round-trips that leave an old configuration byte-identical; omitted versus empty repo tier sets; the resolver's inherit rules; and the hold-label rule when only one repo opts in. These extend the existing reporter-trust config tests and the agent-runtime golden.
- **GitHub-client integration tests on the existing stateful fake-GitHub harness.** These extend today's clanker-requested harness with close, reopen, timeline and user lookups. They check the executor's real effects: exactly one notice of each kind, the label applied, the close gated, rollback when the comment fails, the release removing the label, re-closing without a second notice, the 60-per-hour limit parking the 61st PR, backlog and re-closes not counting, the per-poll cap on the backstop, and audit rows with reasons. They also cover the poll backstop catching a PR whose event never arrived, and relay PRs surviving after the claim expires (ledger hit).
- **Webhook consumer tests.** Payload parsing (author ID, type, association, sender), queue de-duplication and bounding, and `opened`/`reopened` reaching the decision while other actions are ignored. Modelled on the PR gate's webhook tests and fixtures.
- **Review-dispatch tests.** A policy-held or undecided PR in a `close` repo is not dispatched for review or verdict refresh. A released PR is dispatched again.
- **Dashboard handler tests.** Labels and Repos PUT/GET round-trips for every field, owner-only refusal, rollback on save failure, audit before and after values, the account-resolve endpoint (unknown login gives 404), backlog preview, confirm and stale 409, and the status payload's windowed counts from seeded audit rows (24h, 7d, 30d, skipped counted once). The settings-parity test passes, the settings_read route-coverage test passes, and the openapi entries are updated.
- **Dashboard JS tests (`node --test`).** Rendering and staging of the action selector, tier checkboxes, account add/remove, notice preview and reset, repo-row overrides and inherit, the backlog dialog's refused-on-change path, and the warning banners and backstop-only note.
- **Admin MCP tests.** The issue-filter operation accepts the clanker fields (the existing test that pins their refusal is inverted). The fingerprint covers them. Widening disclosure for each case the spec lists, and silence for tightening. The per-repo operation, and the backlog operation's stale refusal. The docs guard lists the new operations.
- **Regression tests.** The existing clanker-requested tests stay green, adjusted only for the moved notice link. The issue-side wait comment is unchanged. The direct-write ratchet and the notification write-site inventory pass. The write-surface doc parity passes.

**Success metrics, and how each is checked:**
- **No manual closes left for maintainers** (zero unapproved PRs closed by a human in 30 days, with the listed exclusions). The guarantee is a behavioural test: every unapproved, non-exempt PR opened after entry is closed by the policy. The 30-day production measurement is **Manual — captured in the implementation test plan**.
- **No wrongful closes.** Behavioural tests: relay PRs (live claim and ledger), approved authors from each source, exempt automation and associations are never closed, in every mode. The production check is **Manual — captured in the implementation test plan**.
- **Few maintainer overrides (under 5% reopened in 30 days).** The counting is a behavioural test: the status payload computes the reopen share correctly. The threshold itself is **Manual — captured in the implementation test plan**, since it is production telemetry.
- **Fast (median under 1 minute, 95% within 5 minutes, with webhooks and below the limit).** Behavioural: a webhook-delivered `opened` reaches a close in a single worker run with no poll in between. Real-world latency is **Manual — captured in the implementation test plan**.
- **No review cost.** Behavioural test: review dispatch and verdict refresh never pick a policy-held or undecided PR in a `close` repo.
- **No loops.** Behavioural test: repeated evaluation, notice edits and author reopens never add a second notice of the same kind.
- **Report predicts close.** Behavioural test: for the same PR stream, `report` records "would close" for exactly the PRs `close` closes, and nothing for losing approval or PRs already open. The production comparison is **Manual — captured in the implementation test plan**.

**Manual reviews:**
- **Dashboard UX review** of the hive-wide block, the repo-row overrides, the notice editor and preview, the activity view, the warnings and the backlog dialog against the mock-up. **Manual — captured in the implementation test plan.**
- **Wording review** of the default close notice in a real PR (rendered markdown, links, linked-issue variants). **Manual — captured in the implementation test plan.**
- **End-to-end check on a staging hive** with webhooks on and then off: open a PR from an unapproved account, a relay PR and an approved account, and watch close, park, report and backlog behave. **Manual — captured in the implementation test plan.**
- **Hub-managed hive check:** settings survive a hub sync with a hub built from this release. **Manual — captured in the implementation test plan.**

**Deliberate gaps.** There's no load test of the webhook worker: it's bounded and de-duplicated by construction, and the unit tests prove both. There's also no cross-version hub test: the upgrade order is documented rather than enforced.

## Project References

- **Spec:** `20261214142531-3b06c5b1-close-unapproved-prs` (spektacular spec store).
- **Repo:** `hive`, at root `/data/session-sandbox/workspace/.sessions/235c5999be0e/hivecommons/hive`. Implement on a branch from `origin/v6`.
- **Design documents:** none.
- **Knowledge entries** (`src/docs/knowledge/` on v6): `ci-is-the-verdict.md`, `agent-pane-test-suite-hazard.md`, `changelog-fragment-exemptions.md`, `docs-citation-guard.md`, `go-workspace-two-modules.md`.
- **Prior intent:** hivecommons/hive#10766 (clanker_requested), #9665 (reporter trust), #12869 (review includes held), #16697 (park-text contributor predicate), #12041 (verified contributors).

## Token Management Strategy

| Tier | Token Budget | Agent Strategy |
|------|-------------|----------------|
| Low | ~10k | Single agent, sequential |
| Medium | ~25k | 2-3 parallel agents |
| High | ~50k+ | Parallel analysis, sequential integration |

Most tasks are Medium (25–45k). The executor task is High (~60k): analyse fact gathering, writes and inventories in parallel, then integrate into the poll path.

## Migration Notes

- **No data migration.**
  - New config keys are optional and omitted when unset.
  - A new state file, `/data/clanker-mode-entries.json`, is created on first reconcile.
  - The ledger and audit formats are unchanged; new audit actions are added.
- **Existing park hives change in three deliberate ways** (spec): the current relay link, the durable relay exemption, and verified default-tier contributors no longer being parked.
- **Hub-managed hives** should run a hub built from this release first. An older hub drops the new fields when it re-saves its record.
- **Settings-parity allowlist.** The settings task adds temporary entries, and the two dashboard UI tasks remove them.

## Performance Considerations

- **The GitHub API cost per open PR on each poll is unchanged for the common case.** Facts (comments, events, timeline) are fetched only after the cheap checks — policy off, exempt, approved — have failed to settle the outcome.
- **The webhook worker is a single goroutine** with a bounded, de-duplicated queue (depth 256), so a flood can't fan out unbounded GitHub writes. The 60-per-hour limit caps automatic closes.
- **Activity windows are computed from audit rows** with the existing byte-prefiltered scanner. Cache the 30-day computation per status refresh if profiling shows it is hot.
- **The ID lookup** costs one `GET /users/{login}` per added account.
