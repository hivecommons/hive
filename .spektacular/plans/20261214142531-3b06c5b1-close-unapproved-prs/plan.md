---
created_date: "2026-12-14"
document_status: final
closed_date: "2026-12-14"
---

# Plan: 20261214142531-3b06c5b1-close-unapproved-prs

<!-- Metadata -->
<!-- Created: 2026-12-14T15:41:35Z -->
<!-- Commit: 17cb5402e (origin/v6, the base for implementation); session branch head ee3ec51eb -->
<!-- Branch: hive-session/235c5999be0e (implementation branches from v6) -->
<!-- Repository: hivecommons/hive -->

## Overview

This plan adds a per-repository `close` mode, and a report-only `report` mode, to the hive's existing clanker-requested policy, alongside today's `park`. A hive can then close pull requests from outside authors who are not approved for a repository, with an editable notice that steers them to an issue or the contributor relay, instead of leaving maintainers to triage and close each one by hand. Approval comes from repository association, verified contributor tiers, or an approved-accounts list. Operators manage everything from the dashboard or the admin MCP. The work ships in four milestones, starting with two fixes to today's park mode.

## Conventions

- **CI is the verdict; never run the suite locally** (`src/docs/knowledge/ci-is-the-verdict.md`, `agent-pane-test-suite-hazard.md`). Every task is verified by pushing and reading the PR's CI checks. The only local check is Go formatting of the changed files.
- **Changelog fragment at the repo root** (`changelog-fragment-exemptions.md`). Each task with a user-visible `src/` change adds a one-bullet fragment under the root `changelog.d/`. Test-only and `src/docs/` tasks are exempt. Pure refactors take the `no-changelog` label.
- **Never hand-edit docs citations** (`docs-citation-guard.md`). When CI reports citation drift, the docs tasks and any dashboard server edits rely on the repository's citation fixer script.
- **Two-module Go workspace** (`go-workspace-two-modules.md`). All changes are in the root module (`src/pkg`, `src/cmd`), not the Crux module.
- **Signed commits and emoji PR titles** (`AGENTS.md`). Feature tasks use `✨`, the park fixes use `🐛`, docs tasks use `📖`.
- The `dashboard-feature-flags` entry doesn't apply: this feature adds no `dashboard.*` flag. It is dropped deliberately.

## Architecture & Design Decisions

All work lands in the one registered repo, `hive`, on the `v6` branch, under `src/`. The feature stays inside the existing clanker-requested policy. **One pure decision function** takes a PR's facts and returns one outcome: none, park, close, re-close, would-close, release-cleanup, or defer. It runs in two places: the existing governor poll (`fetchPRsWithDetails`, `pkg/github/client.go:2868`, which becomes the backstop) and a new webhook consumer for `pull_request` `opened`/`reopened`. The consumer is modelled on `observePRGateEvent` (`pkg/dashboard/api_pr_gate.go:86-150`) and feeds a bounded single-worker queue like the sentinel's (`cmd/hive/sentinel_events.go:11-99`). A separate executor carries out the outcome on GitHub: label, notice, close, audit. Every close goes through the writeback gate under a new kind (model: `pkg/github/stacked_prs_landed.go:89-93`), so the direct-write ratchet (`pkg/writeback/ratchet_test.go`) stays green.

![Decision flow for one PR](images/clanker-pr-decision-flow.svg)

**Configuration and per-repo resolution.** The hive-wide keys go on `ReporterTrustConfig` (`pkg/config/reporter_trust.go:30-64`):
- `clanker_requested_action`;
- `clanker_requested_approved_tiers`;
- `clanker_requested_approved_users` (a list of `{id, login}`);
- `clanker_requested_close_message` and `clanker_requested_park_message`.

Each key is added to `Equal` and `IsZero`, carries both YAML and JSON tags, and is validated at load as well as on the dashboard PUT. Today `ValidateReporterTrust` is not called at load (`pkg/config/validate.go:24`). The per-repo overrides are fields on `RepoPolicy` (`pkg/config/repo_policy.go:13`). They are added to the prune guard `repoPolicyHasNoOverrides` (:461) and to the rollback clone `cloneGovernorRepoPolicies` (`pkg/dashboard/api_governor.go:3501`).

One resolver, `Config.ClankerRequestedPolicyForRepo(repo)`, works out the effective action, tier set, account list and notices, following the inherit pattern of `ReporterTrustHoldEnabledForRepo` (:735-746). The client receives it as a closure, the way `SetReporterTrustHoldEnabled` is wired (`pkg/github/pr_reporter_trust.go:66`, `cmd/hive/github_client_config.go:405`). The existing `ReporterTrustClankerConfig` interface has no repo parameter, so it can't serve per-repo values. The hold-label set includes the policy label whenever the hive-wide switch is on **or** any repo has its own action (`pkg/config/hold_labels.go:8-13`). This keeps a single-repo opt-in held correctly.

**Approval and provenance stay apart from reporter trust.** `cmd/hive` assembles the "approved for this repository" predicate from three checks:
- the existing `Trusted(login, association)` check, left unchanged, which keeps issue admission and the merge hold as they are (this is a spec constraint);
- a registry tier check: a new exported accessor beside `ContributorTrustTierByLogin` (`pkg/dashboard/contribute_profiles.go:497`) that also returns whether the login is verified (`GitHubVerifiedAt`) and excludes `revoked`;
- the numeric-ID account list.

The predicate returns the fixed reason codes the audit records. Relay provenance becomes durable: a PR counts as relay work if a live contributor claim covers it (`ledgerHasContributor`, `github_client_config.go:457`) **or** the clanker resolution ledger has recorded it (`pkg/dashboard/clanker_resolution.go`, keyed `repo#n`; it needs a new exported lookup). The live claim covers the window before task completion, when the ledger is written.

Mode entry times (`close` and `report`) are recorded per repo in a small state file under `/data`. A reconcile step updates them whenever a repo's effective action changes, including through a hive-wide change or the switch. This gives the "already open" boundary. The 60-per-hour safety limit is a per-repo rolling window of automatic closes, rebuilt from the last hour's audit rows when the hive starts. Backlog closes and silent re-closes don't count toward it.

**Review waits for the decision.** Review dispatch deliberately includes held PRs (`cmd/hive/main_sweeps.go:3210-3211`, #12869). So the dispatch planner, and the verdict refresh (`cmd/hive/main_eval_cycle.go:825-831`), skip a PR in a `close` repo when it carries the policy label or its author's decision is still pending. Without this, a PR could be reviewed before the policy decides on it.

**Operator surfaces reuse existing contracts.**
- **Dashboard settings:** the hive-wide settings extend the Labels PUT, and the per-repo ones extend the Repos PUT, keeping its `{effective, value}` GET shape (`api_governor.go:72-102`, `:845`, `:3210`).
- **Activity and warnings:** a `clankerRequested` block in `/api/status`, modelled on `prGate` (`pkg/dashboard/server.go:1003`). It's built from windowed audit-row counts (`pkg/dashboard/audit.go:446`) plus in-memory health counters, and rendered as per-repo rows and banners (`static-src/js/banners.js:470-515`).
- **Backlog:** a preview/confirm dashboard endpoint whose fingerprint is the list of PRs. It closes in batches of 10, queued behind new PRs.
- **Admin MCP:** extends `project.issue_filter` (its argument allowlist, fingerprinted state and widening disclosure, `pkg/adminmcp/tools_config_surface_ops.go:399-820`). Two new operations: one for per-repo clanker overrides, modelled on `governor.label_driven`, and one for the backlog, modelled on `contributor_queue.hold_clear` (`tools_contributor_queue.go:741-820`).
- **Hub-managed hives:** the hub's typed `IssueFilterConfig` record (`pkg/hub/saas_provision.go:436-441`) carries the new fields automatically once `Equal` and the JSON tags include them. `repo_policies` aren't hub-synced, so per-repo overrides stay local.

![Dashboard settings and repo row](images/clanker-settings-mock.svg)

**Why this direction.** One decision function shared by the webhook and the poll gives the 5-minute and 15-minute bounds with a single, testable source of truth. The two alternatives:
- Moving the policy into its own package with its own scheduler, like `pkg/prgate`, would duplicate the label, release and notice logic that already lives in `pr_clanker_requested.go`.
- Keeping it poll-only can't meet the 5-minute bound or the review-before-decision rule.

Rejected options and their evidence are in `research.md#alternatives-considered-and-rejected`.

**Delivery order** (the user chose to keep this as one spec, with the park fixes shipped first):
1. Fix today's park mode: durable relay provenance and the current relay link.
2. Config and per-repo resolution.
3. Approval and decision.
4. Close, report and the webhook path.
5. Review hold, safety limit and the backlog.
6. Dashboard, then admin MCP.
7. Status and warnings.
8. Docs.

## Component Breakdown

- **Clanker policy configuration (changed).** The reporter-trust configuration block gains the hive-wide action, approved tiers, approved accounts and the two editable notices. Repository policies gain the matching per-repo overrides. The block is responsible for defaults, validation at load and on save, equality (which drives the hub reconcile) and round-trip safety. A single per-repository resolver turns hive-wide values and overrides into one effective policy for a repository. Every other component reads that resolver and never reads the raw fields.
- **Approval predicate (new, assembled at hive start).** Answers "is this author approved for this repository, and if not, why". It combines three sources: the unchanged trusted-reporter check, a registry tier lookup that also reports whether the login is verified and excludes revoked profiles, and the account list matched on numeric ID. It returns the fixed reason codes. It is injected into the GitHub client, the way the existing reporter-trust predicates are.
- **Relay provenance (changed).** Answers "did this PR come through the relay". The answer is yes if a live contributor claim covers it, or if the dashboard's clanker resolution ledger has recorded it, and that record survives the task lease. The ledger gains a lookup by repository and PR number, and the GitHub client gets the combined predicate. This component also fixes today's park mode.
- **Mode-entry state (new).** Records, per repository, when its effective action last entered `close` and `report`. A reconcile updates it whenever a repository's effective action changes. It is the source of the "already open" boundary that the decision function reads.
- **Decision function (new, pure).** From the effective policy, the PR's facts (author, ID, association, open or reopen, who reopened it, existing notices, label history), the approval answer, relay provenance and the mode-entry time, it picks one outcome: none, park, close, silent re-close, would-close, release cleanup, or defer on error. It has no I/O, so the whole spec's state model is tested in one table.
- **Policy executor (changed from today's park routine).** Carries out an outcome on GitHub. It ensures the label, posts the notice (rendered from the editable text with linked issues and the relay link, always prefixed by the hive's own marker), closes through the writeback gate, removes its own label on release, and writes the audit row. Today's label/notice/rollback behaviour is kept. It enforces the per-repo 60-per-hour safety limit for automatic closes and keeps health counters (refused writes, failed checks).
- **Event intake (new).** A pull-request webhook consumer parses the author, ID, association and sender for `opened` and `reopened`, and queues the PR on a bounded single-worker queue. The worker runs the decision and the executor, normally within seconds. The existing governor poll stays as the backstop and calls the same decision and executor for every open PR it lists.
- **Review dispatch filter (changed).** Review dispatch and verdict refresh skip a PR in a `close` repository while it carries the policy label or its decision is still pending. That keeps review work off PRs the policy is about to close.
- **Backlog closer (new).** Lists a repository's parked PRs that are still eligible, fingerprints the list for confirmation, then closes them in batches of 10 behind new PRs. Each PR is re-checked before it is closed. The dashboard and the admin MCP both use it.
- **Activity and health reporting (new).** Builds, per repository, the windowed counts (closed, re-closed, parked, would close, maintainer reopens with share, last close, skipped) from audit rows. It adds the executor's health counters and the safety-limit state, and publishes them, with warnings and the "backstop only" note, on the dashboard status payload.
- **Dashboard settings and UI (changed).** The Labels settings save handles the hive-wide fields, and the Repos settings save handles the per-repo overrides. Both are owner-only, audited, and keep the existing `{effective, value}` read shape. The UI adds the action selector, tier checkboxes, the account list with ID lookup, the notice editors with preview and reset, the per-repo row controls, the activity view and the backlog dialog. The settings-parity allowlist shrinks as these controls arrive.
- **Admin MCP operations (changed and new).** The issue-filter operation accepts every hive-wide clanker field, fingerprints them and flags widening under the exhaustive rule. A new per-repo operation writes the overrides through the Repos settings save. A new backlog operation previews the eligible list and refuses a stale confirmation. The settings read already reaches the governor section. The new status data needs a reachable section or a documented exclusion.
- **Documentation (changed).** The contributor relay, trust tiers, dashboard, admin MCP, write surface, notifications and configuration reference docs, plus the `hive.yaml` example.

## Data Structures & Interfaces

**Configuration (YAML and JSON, hive-wide under `project.issue_filter.reporter_trust`).** All new keys are optional and are omitted when unset, so an existing configuration round-trips unchanged.

```yaml
clanker_requested_action: park          # park | close | report; omitted = park
clanker_requested_approved_tiers: [trusted, merger, advisor]   # omitted = this default
clanker_requested_approved_users:       # matched on id; login is display only
  - {id: 1234567, login: alice}
clanker_requested_close_message: ""     # omitted/empty = built-in wording; max 4,000 chars
clanker_requested_park_message: ""      # same rules
```

**Per-repo overrides (`project.repo_policies[]`).** These are not hub-synced.

```yaml
- repo: org/a
  clanker_requested_action: close       # off | park | close | report; omitted = inherit
  clanker_requested_approved_tiers: []  # present (even empty) = replace; omitted = inherit
  clanker_requested_approved_users: [{id: 42, login: carol}]   # adds to the hive list
  clanker_requested_close_message: "…"  # omitted = inherit
  clanker_requested_park_message: "…"
```

An empty tier list has to be told apart from an omitted one. This is the same problem `SetLabelDrivenForRepos` documents, so the field uses a pointer to a slice.

**`ClankerPolicy`** is the resolver's answer for one repository, and the only thing other components read.

```go
type ClankerPolicy struct {
    Action         ClankerAction // Off | Park | Close | Report
    Label          string
    ApprovedTiers  []string      // effective set (may be empty)
    ApprovedIDs    map[int64]string // hive ∪ repo accounts, id → login
    CloseMessage, ParkMessage, Addendum string // resolved text (built-in when empty)
}
func (c *Config) ClankerRequestedPolicyForRepo(repo string) ClankerPolicy
```

**The approval predicate** is injected into the GitHub client.

```go
type ClankerApproval struct {
    Approved bool
    Reasons  []ClankerReason // set only when !Approved
}
type ClankerReason string // no_association | no_profile | login_unverified |
                          // tier_not_approved | contributor_revoked | not_on_account_list
type ClankerApprovalFunc func(repo, login string, id int64, association string) (ClankerApproval, error)
type RelayPRFunc        func(repo string, number int, login string) (bool, error)
func (c *Client) SetClankerApproval(ClankerApprovalFunc)
func (c *Client) SetRelayPR(RelayPRFunc)        // replaces the live-claim-only SetRelayContributor use
func (c *Client) SetClankerPolicy(func(repo string) ClankerPolicy)
func (c *Client) SetClankerModeEntries(ClankerModeEntries)
```

**Registry accessors.** A new accessor in the dashboard package sits beside `ContributorTrustTierByLogin`:

```go
func ContributorTierAndVerifiedByLogin(login string) (tier string, verified bool, ok bool)
func (l *clankerLedger) HasPR(repo string, number int) bool   // exported through Server
```

**Mode-entry state** is persisted at `/data/clanker-mode-entries.json`:

```go
type ClankerModeEntries interface {
    EnteredAt(repo string, action ClankerAction) (time.Time, bool)
    Reconcile(effective map[string]ClankerAction, now time.Time) // records new entries
    MarkSeenApproved(repo string, number int, now time.Time)
    SeenApproved(repo string, number int) bool
}
// file shape: {"org/a": {"action": "close", "entered_at": "2026-12-20T14:05:00Z"}}
```

**Decision function contract** (pure, no I/O):

```go
type ClankerPRFacts struct {
    Repo string; Number int; AuthorLogin string; AuthorID int64; AuthorType string
    Association string; CreatedAt time.Time; Event ClankerEvent // Opened | Reopened | Poll
    ReopenedBy string; ClosedByPolicy, HasParkNotice, HasCloseNotice, Labelled bool
    ReleasedByPerson bool; Draft bool
    SeenApproved bool // evaluated as approved at least once while open (lost approval → park, never close)
}
type ClankerOutcome struct {
    Kind    ClankerOutcomeKind // None | Park | Close | Reclose | WouldClose | ReleaseCleanup | Defer
    Reasons []ClankerReason
}
func DecideClankerRequested(p ClankerPolicy, f ClankerPRFacts, a ClankerApproval,
    relay bool, entered time.Time, enteredOK bool) ClankerOutcome
```

**Audit rows** (new internal write-audit actions, listed in `InternalWriteAuditActions` and the write-surface doc):
- `clanker_requested_closed`
- `clanker_requested_reclosed`
- `clanker_requested_parked`. The existing `hive_label_applied reason=clanker_requested` row is kept for compatibility.
- `clanker_requested_would_close`
- `clanker_requested_released`
- `clanker_requested_safety_deferred`
- `clanker_requested_backlog_run`

Each row carries `repo`, `number`, `author_login`, `author_id`, `reasons`, and `actor` (the governor, or the operator for backlog runs).

**Writeback kind.** `writeback.KindClankerRequestedClose` gates every close.

**Status payload** (`/api/status`, field `clankerRequested`, omitted when no repo has the policy active):

```json
{"repos": {"org/a": {
  "action": "close", "enteredAt": "…",
  "windows": {"24h": {"closed":2,"reclosed":1,"parked":1,"wouldClose":0,"maintainerReopened":1,
                      "reopenShare":0.5,"skipped":0}, "7d": {…}, "30d": {…}},
  "lastClose": "…", "warning": {"cause": "refused_writes|failed_checks|safety_limit|missing_events", "since": "…"},
  "note": "backstop_only"}}}
```

**Dashboard endpoints.**
- `GET`/`PUT /api/config/governor` and `/labels` are extended with camelCase `reporterTrust.clankerRequested*` fields.
- `GET`/`PUT /api/config/governor/repos` gains `repoClankerRequested: {"org/a": {action, approvedTiers, approvedUsers, closeMessage, parkMessage} | null}`. `null` clears every override for that repo; a field set to `null` inherits.
- New owner-only endpoints:
  - `POST /api/clanker-requested/accounts/resolve {login}` returns `{id, login}`, or 404 for an unknown login.
  - `POST /api/clanker-requested/backlog/preview {repo}` returns `{prs:[…], fingerprint}`.
  - `POST /api/clanker-requested/backlog/confirm {repo, fingerprint}` returns 409 if the list changed.

**Admin MCP operations.**
- `project.issue_filter` is extended with `reporter_trust.clanker_requested`, `clanker_requested_label`, `clanker_requested_addendum`, `clanker_requested_action`, `clanker_requested_approved_tiers {add,remove,clear}`, `clanker_requested_approved_users {add:[login…],remove,clear}`, and the two notice messages.
- New: `repository.clanker_requested` writes `repos: {"org/a": {…} | null}`.
- New: `repository.clanker_requested_backlog` writes `{repo}`.

## Implementation Detail

**One new pattern: "decide purely, then execute".** Today the park routine reads config, checks the author, inspects comments and events, and writes to GitHub, all in one function. That function is split in two:
- a pure decision step that takes facts and returns an outcome;
- an executor that gathers facts (comments, issue events, approval, provenance) and applies the outcome.

The decision step is the single place where the spec's state model lives: modes, entry boundary, releases, reopens, losing approval, and report. It can be read top to bottom as a table of rules. Gathering facts stays lazy: comments and events are only fetched when the cheap checks haven't already settled the outcome (no policy, exempt author, approved author). That keeps the GitHub API cost per open PR the same as today for the common case.

**Followed patterns, not new ones:**
- **Per-repo resolution:** "repo override, else hive-wide value", with nil meaning inherit and a pointer-to-slice where empty differs from inherit. The repo-policy setters already use this for the reporter-trust hold and label-driven approval.
- **Predicate injection:** the GitHub client never imports the dashboard or the claims ledger. `cmd/hive` assembles closures for approval, relay provenance, policy and mode entries, and passes them in through setters. This mirrors the existing reporter-trust and park-text wiring.
- **Event intake:** a webhook consumer that parses only the fields it needs, plus a bounded, de-duplicating single-worker queue. This mirrors the PR gate and sentinel event paths.
- **Gated writes:** every close goes through the writeback gate with its own kind and a `// writeback:gated` marker. Comment-writing functions are registered in the notification write-site inventory.
- **Settings surfaces:** owner-only PUTs with pointer-per-field bodies (absent means unchanged), rollback on save failure, and one audit row per save. The admin MCP operations read the same GET, fingerprint the before-state, and flag widening.

**Code-structure changes.** The clanker-requested code moves from one file into a small family in the GitHub package:
- decision;
- executor and notices;
- event queue;
- backlog;
- activity counters.

The `ReporterTrustClankerConfig` interface stays for the issue-side wait comment, which is unchanged. PR-side code reads only the new per-repo policy closure. In the dashboard, the status block, the backlog endpoints and the account resolver each get their own file next to the governor settings handlers. That keeps `api_governor.go` from growing further except for the field plumbing.

**Developer experience.** A reader starts at the decision function and its table test to understand behaviour, then at the executor to see GitHub effects. There is no hidden behaviour in the poll loop: the poll only collects open PRs and calls the same entry point the webhook worker calls.

**Delivery shape for an RFC rollout.** Each task leaves the hive working, and the new modes stay unreachable until the config task lands:
- The first task ships the two park-mode fixes (durable relay provenance and the current relay link) on their own, so every existing `park` hive benefits early.
- The UI and admin MCP tasks come after the behaviour they expose.
- Docs land with each surface, and a final docs task ties the operator guide together.

## Dependencies

- **Design documents this plan was built on:** none. The spec references no design documents.
- **Upstream spec:** `20261214142531-3b06c5b1-close-unapproved-prs` (this RFC). No other spec or plan has to land first.
- **Base branch `v6` of hivecommons/hive.** Every task branches from `v6`. The session worktree is on `v5`, which lacks the PR gate, the admin MCP operations and the files this plan extends.
- **Existing clanker-requested park policy** (GitHub package). It provides detection, the marker, label-removal release, the per-poll budget and the park notice. It is refactored into decision and executor and extended, not replaced.
- **Reporter-trust configuration and repository policies** (config package). They provide the trusted-reporter check, the per-repo inherit pattern and the hold-label set. Changes: new fields, a resolver, validation at load, and the hold-label rule for a repo opting in on its own.
- **Contributor registry** (dashboard). It provides trust tiers and login verification. It needs one new exported accessor that returns tier plus verified. It is read-only to this feature.
- **Clanker resolution ledger** (dashboard). It provides the durable "this PR came from a relay task" record. It needs an exported lookup by repo and PR number.
- **Contributor claims ledger.** It provides the live relay claim for the window before task completion. Unchanged.
- **Writeback gate and direct-write ratchet.** They gate closes and need a new `clanker_requested_close` kind. The ratchet baseline changes only where a write site moves between files.
- **Notification write-site inventory.** New comment-writing functions must be registered, along with their docs table row.
- **Write-surface audit inventory.** New internal audit actions must be listed, along with their write-surface doc rows.
- **Webhook router** (dashboard). It provides `pull_request` deliveries. It gets one new consumer and no change to existing consumers.
- **Review dispatch planner and verdict refresh** (hive command). They need the "skip while policy-held or undecided in a close repo" filter.
- **Dashboard settings endpoints and generated static bundle.** The Labels and Repos PUT/GET are extended. The UI is regenerated into the committed static bundle, which a CI check verifies is current.
- **Settings-parity allowlist, settings_read route coverage test and admin MCP docs guard.** Each must be kept consistent as fields, routes and operations are added.
- **Admin MCP write contract.** Provides preview, fingerprint and confirm. It is extended by one operation and adds two new ones.
- **Hub heartbeat and SaaS hive record.** The typed issue-filter record carries the new fields once `Equal` and the JSON tags include them. Upgrade-order note: a hub older than this release drops the new fields when it re-saves its record. Hub-managed hives should upgrade the hub first. This goes in the docs.
- **GitHub REST API.** Uses `GET /users/{login}` for ID resolution, the PR/issue edit endpoint to close, issue events and the timeline for reopen and label actors, and the `pull_request` webhook. No new GitHub App permission: the App already labels, comments on and closes PRs.
- **Node test runner** (`node --test`) for dashboard JS tests, and the Go test suite. Both run in CI only, per repository policy.

## Testing Approach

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

## Milestones & Tasks

### Milestone 1: Park mode stops parking relay work and links current docs

**What changes.** Hives that already use the clanker-requested policy in park mode get two fixes, with nothing else changing:
- A PR that came through the contributor relay is no longer parked once its relay task's lease has expired.
- The park notice's relay setup link points to the documentation for the hive's current release line instead of an older one.

**Validation point.** A relay PR whose claim has expired stays unparked on later polls. A new park notice links to the current docs. All existing clanker-requested tests pass in CI.

#### - [ ] Task: Durable relay provenance and current relay link for park mode
**Id:** 57d6d99c-ac8a-42a2-9e08-8eef662675db
**Repo:** hive
**Depends on:** none
**Execution:** agent

At the moment the policy only knows a PR came through the relay while the relay task's short-lived claim is active. Once the claim expires, a relay PR can be parked by mistake. This task makes provenance durable: a PR counts as relay work if a live claim covers it or the dashboard's relay ledger has recorded it. It also points the notice's relay setup link at the current release line's documentation instead of the old one. Both fixes help every hive using park mode today.

*Technical detail:* [context.md#task-durable-relay-provenance-and-current-relay-link-for-park-mode](./context.md#task-durable-relay-provenance-and-current-relay-link-for-park-mode)

**Acceptance criteria**:
- [ ] A relay contributor's PR stays unparked, with no label or notice, on every poll after its relay task's claim has expired.
- [ ] A relay contributor's PR is never parked in the window between it being opened and the relay task completing.
- [ ] The relay setup link in the park notice opens the documentation for the hive's current release line.
- [ ] Every existing clanker-requested behaviour (one notice, human label removal releases, the App's own removal does not, the per-poll budget) is unchanged.

### Milestone 2: Operators can close, or just report on, unapproved PRs per repository

**What changes.** An operator can set the policy's action to `park`, `close` or `report` for the whole hive and override it per repository, in `hive.yaml`. Approval can come from repository association or trusted reporter, from verified contributor tiers (by default trusted, merger and advisor), or from an approved-accounts list matched on GitHub account ID. Verified contributors in the default tiers are no longer parked.

In a `close` repository, a new or reopened PR from an unapproved author is closed within minutes with one notice. PRs that were already open are parked instead. Reopens, releases and losing approval behave as the spec describes. No review work is spent before the decision, and at most 60 PRs are closed automatically per repo per hour. In a `report` repository, the hive changes nothing on GitHub and records what it would have closed.

**Validation point.** On a staging hive with a `close` repo, a `report` repo and a `park` repo, PRs from an unapproved account, a relay contributor and an approved account each get the outcome the spec requires, with the matching audit rows. This works with webhooks on, and through the backstop alone. All decision, config, executor and webhook tests pass in CI.

#### - [ ] Task: Clanker policy settings and per-repository resolution
**Id:** e4e8e261-83a7-4982-8001-9d1b14ba55c8
**Repo:** hive
**Depends on:** none
**Execution:** agent

Adds the hive-wide settings: action, approved tiers, approved accounts, and close and park notice text. Adds the matching per-repository overrides, plus one resolver that answers "what is this repository's effective policy". The settings are validated when the hive loads and when they're saved, compared correctly for hub sync, and left out of saved configuration when they're not set. The policy label also holds PRs when only a single repository opts in.

*Technical detail:* [context.md#task-clanker-policy-settings-and-per-repository-resolution](./context.md#task-clanker-policy-settings-and-per-repository-resolution)

**Acceptance criteria**:
- [ ] A configuration saved before this change is unchanged after being loaded and saved by the new release.
- [ ] A repository's effective action follows the spec: its own setting, else the hive-wide action while the switch is on, else off.
- [ ] A repository tier set saved as empty means no tier approves there. Clearing it returns the repository to the hive-wide set.
- [ ] A repository's extra accounts add to the hive-wide list and never remove an account on it.
- [ ] An unknown tier, a notice over 4,000 characters, or a malformed account entry is refused, both at load and when saving.
- [ ] On a hub-managed hive, a hub sync that carries these settings keeps every value the operator set, and a sync carrying the same values changes nothing.
- [ ] With only one repository opted in, PRs carrying the policy label are held from merge.

#### - [ ] Task: Approval check with verified tiers and approved accounts
**Id:** 0c12dffc-8d05-432d-9e46-7b4b9c50ef71
**Repo:** hive
**Depends on:**
- e4e8e261-83a7-4982-8001-9d1b14ba55c8 — Clanker policy settings and per-repository resolution
**Execution:** agent

Builds the single "is this author approved for this repository" check that every mode uses. It combines the existing trusted-reporter check (unchanged), the contributor's tier when they've proven they own their login, and the approved-accounts list matched on GitHub account ID. When the author isn't approved, it returns the fixed list of reasons the audit records.

*Technical detail:* [context.md#task-approval-check-with-verified-tiers-and-approved-accounts](./context.md#task-approval-check-with-verified-tiers-and-approved-accounts)

**Acceptance criteria**:
- [ ] With the default tiers, a verified trusted, merger or advisor contributor is approved, and a verified contributor or newcomer is not.
- [ ] A contributor whose login is not verified, or who is revoked, is never approved by tier.
- [ ] An approved account stays approved after the account is renamed on GitHub.
- [ ] An author matching any single source is approved, and issue admission and the reporter-trust merge hold are unchanged.
- [ ] An unapproved author's result lists the reasons from the spec's fixed set, for example "no qualifying association", "login not verified" and "not on the account list".

#### - [ ] Task: Record when each repository enters close or report
**Id:** 1a48934f-abb8-4ec5-926a-5088ea02d015
**Repo:** hive
**Depends on:**
- e4e8e261-83a7-4982-8001-9d1b14ba55c8 — Clanker policy settings and per-repository resolution
**Execution:** agent

Keeps a small piece of hive state that records when each repository's effective action last became close or report. That moment is the "already open" boundary the spec relies on. It's updated whenever the effective action changes, whether through the repository's own setting, the hive-wide action or the hive-wide switch. It survives restarts, and it isn't part of the configuration file.

*Technical detail:* [context.md#task-record-when-each-repository-enters-close-or-report](./context.md#task-record-when-each-repository-enters-close-or-report)

**Acceptance criteria**:
- [ ] Turning the hive-wide switch on, or changing the hive-wide action, records a new entry time for every repository that inherits it.
- [ ] Moving a repository from close to park and back to close records a new entry time.
- [ ] Entry times survive a hive restart and never appear in the saved configuration.

#### - [ ] Task: Decision rules for every mode
**Id:** 7b1db2c5-0555-49c3-b478-0c9ebd4d268d
**Repo:** hive
**Depends on:**
- e4e8e261-83a7-4982-8001-9d1b14ba55c8 — Clanker policy settings and per-repository resolution
**Execution:** agent

Writes the pure rule that decides what happens to one PR: nothing, park, close, silent re-close, "would close", release cleanup, or wait and retry. It takes the repository's policy, the PR's facts, the approval answer, relay provenance and the mode entry time. Keeping it free of side effects means the whole state model in the spec can be checked in one table of cases, written before the rule.

*Technical detail:* [context.md#task-decision-rules-for-every-mode](./context.md#task-decision-rules-for-every-mode)

**Acceptance criteria**:
- [ ] In close, an unapproved author's PR opened after entry is closed, and one opened before is parked.
- [ ] Losing approval parks an open PR in park and close repositories, and records nothing and changes nothing in report and off repositories.
- [ ] A maintainer's reopen of a policy-closed PR, or removal of the policy label, is a permanent release. A maintainer's reopen of a PR the policy didn't close is not.
- [ ] An author's reopen of a policy-closed PR follows the repository's current action: re-close without a notice, park, "would close", or nothing.
- [ ] Exempt authors (App, bots, hive identities, relay PRs) and approved authors get no action in any mode, and a failed check means no action that time.

#### - [ ] Task: Carry out close and report outcomes on GitHub
**Id:** e49c970b-b8c2-430f-831a-370857481e88
**Repo:** hive
**Depends on:**
- 57d6d99c-ac8a-42a2-9e08-8eef662675db — Durable relay provenance and current relay link for park mode
- 0c12dffc-8d05-432d-9e46-7b4b9c50ef71 — Approval check with verified tiers and approved accounts
- 1a48934f-abb8-4ec5-926a-5088ea02d015 — Record when each repository enters close or report
- 7b1db2c5-0555-49c3-b478-0c9ebd4d268d — Decision rules for every mode
**Execution:** agent

Turns today's park routine into an executor that carries out whatever the decision rule returns. It labels, comments, closes through the hive's write gate, removes its own label on release, and writes one audit entry per action with the author's login, account ID and reasons. The governor's regular poll calls it for every open PR, which makes the poll the backstop for missed events.

*Technical detail:* [context.md#task-carry-out-close-and-report-outcomes-on-github](./context.md#task-carry-out-close-and-report-outcomes-on-github)

**Acceptance criteria**:
- [ ] In a close repository, an unapproved author's new PR is closed with the policy label and exactly one close notice, even when no webhook arrived, within one poll.
- [ ] In a report repository, nothing changes on GitHub and one "would close" audit entry records the reasons.
- [ ] After a maintainer reopens a policy-closed PR or removes the label, the hive removes its own label if present and never acts on the PR again.
- [ ] If posting the notice fails, the PR is left as it was, and nothing is closed without a notice.
- [ ] Every close, re-close, park, release and "would close" has exactly one audit entry carrying the repository, PR, author login, account ID, reasons and actor.

#### - [ ] Task: Editable notices with linked issues
**Id:** bb6fc9a1-62e9-4ea0-bcfe-57be1b86edcf
**Repo:** hive
**Depends on:**
- e49c970b-b8c2-430f-831a-370857481e88 — Carry out close and report outcomes on GitHub
**Execution:** agent

Renders the close and park notices from the operator's text (hive-wide or per repository), falling back to the approved default wording. It fills in the linked issues and the relay setup link and appends the existing addendum. The hive always adds its own hidden marker, so editing the wording can never cause a second notice.

*Technical detail:* [context.md#task-editable-notices-with-linked-issues](./context.md#task-editable-notices-with-linked-issues)

**Acceptance criteria**:
- [ ] A closed PR's notice uses the repository's override when one is set, otherwise the hive-wide text, otherwise the default wording.
- [ ] A PR linking one issue names it, one linking two names both, and one linking none has no linked-issue text.
- [ ] The addendum appears after the notice text.
- [ ] After the wording is changed, a PR that already has a park or close notice never receives a second notice of the same kind.

#### - [ ] Task: Hourly safety limit for automatic closes
**Id:** 0b0e3ff1-b282-4d06-a57e-9f8ea19d22cd
**Repo:** hive
**Depends on:**
- e49c970b-b8c2-430f-831a-370857481e88 — Carry out close and report outcomes on GitHub
**Execution:** agent

Caps automatic closes of new or reopened PRs at 60 per repository per hour. Beyond that, PRs are parked instead, and the repository is flagged for a warning. Operator-confirmed backlog closes and silent re-closes don't count toward the cap, and the count carries over a restart.

*Technical detail:* [context.md#task-hourly-safety-limit-for-automatic-closes](./context.md#task-hourly-safety-limit-for-automatic-closes)

**Acceptance criteria**:
- [ ] When 61 unapproved PRs are opened in one hour, 60 are closed and the 61st is parked with the park notice.
- [ ] Re-closes of an author's reopen still happen after 60 automatic closes in the hour.
- [ ] After a restart within the hour, the closes already made still count.
- [ ] Each deferral writes an audit entry, and the repository reports that it reached the limit.

#### - [ ] Task: Act on new and reopened PRs from webhook events
**Id:** fc17073d-4c44-4a1f-b6eb-3ee3769fb10e
**Repo:** hive
**Depends on:**
- e49c970b-b8c2-430f-831a-370857481e88 — Carry out close and report outcomes on GitHub
**Execution:** agent

Adds a consumer for GitHub's pull-request "opened" and "reopened" events. It reads the author's ID, type and association and who triggered the event, then hands the PR to a bounded, de-duplicating worker that runs the same decision and executor. This is what makes closes happen within minutes instead of at the next poll.

*Technical detail:* [context.md#task-act-on-new-and-reopened-prs-from-webhook-events](./context.md#task-act-on-new-and-reopened-prs-from-webhook-events)

**Acceptance criteria**:
- [ ] A delivered "opened" event for an unapproved author's PR in a close repository leads to the close without waiting for a poll.
- [ ] A burst of events for the same PR is handled once, and the queue never grows without bound.
- [ ] Other pull-request actions, and repositories where the policy is off, are ignored.
- [ ] A reopen event records who reopened the PR, so maintainer and author reopens are told apart.

#### - [ ] Task: Keep review work off PRs the policy is deciding or has closed
**Id:** a0168063-c899-4049-ab9e-c486c904926f
**Repo:** hive
**Depends on:**
- e49c970b-b8c2-430f-831a-370857481e88 — Carry out close and report outcomes on GitHub
**Execution:** agent

Review dispatch deliberately includes held PRs today. So a PR from an unapproved author in a close repository could be reviewed before the policy decides on it. This task makes review dispatch and verdict refresh skip such PRs while they carry the policy label or their decision is pending. A released PR goes back to normal review.

*Technical detail:* [context.md#task-keep-review-work-off-prs-the-policy-is-deciding-or-has-closed](./context.md#task-keep-review-work-off-prs-the-policy-is-deciding-or-has-closed)

**Acceptance criteria**:
- [ ] An unapproved author's PR in a close repository gets no review, approval or merge-queue activity before it is closed, including when it was deferred by a limit or a failed check.
- [ ] A PR a maintainer released, or one from an approved author, receives the hive's normal review activity.
- [ ] Review dispatch for PRs in park, report and off repositories is unchanged.

### Milestone 3: Operators manage the whole policy from the dashboard and the admin MCP

**What changes.** Every setting is available in the dashboard:
- the hive-wide action, approved tiers, approved accounts (added by login, with the ID looked up), and editable close and park notices with preview and reset;
- per-repo overrides on each repository row.

Operators can close a repository's parked backlog after confirming the list. The admin MCP can read and change every setting, including the existing switch, label and addendum. Its preview warns when a change lets more PRs through, and it can run the backlog close with a refused-if-changed confirmation.

**Validation point.** Each setting round-trips through the dashboard and through the admin MCP. The backlog closes only eligible PRs in batches. The dashboard UX review and the wording review are done.

#### - [ ] Task: Dashboard settings endpoints and account lookup
**Id:** 80ced7c4-8362-4e99-8453-8fc8696586e6
**Repo:** hive
**Depends on:**
- e4e8e261-83a7-4982-8001-9d1b14ba55c8 — Clanker policy settings and per-repository resolution
**Execution:** agent

Extends the dashboard's Labels and Repos settings so every new hive-wide and per-repository field can be read and saved, owner-only, with rollback if the save fails. Each save is audited with the values before and after. Adds an owner-only lookup that turns a login into its GitHub account ID and refuses logins GitHub doesn't know.

*Technical detail:* [context.md#task-dashboard-settings-endpoints-and-account-lookup](./context.md#task-dashboard-settings-endpoints-and-account-lookup)

**Acceptance criteria**:
- [ ] Every new setting, at hive and repository level, round-trips through the dashboard's settings read and save, and reads show both the effective and the overridden value.
- [ ] A non-owner's save is refused, and a failed save leaves the previous settings in force.
- [ ] Looking up an unknown login is refused with an error and changes nothing.
- [ ] Each save records who made it, the values before and after, and the scope.

#### - [ ] Task: Dashboard controls for the hive-wide policy
**Id:** 93fa6915-ebef-4408-aaa2-b1a18aa32dab
**Repo:** hive
**Depends on:**
- 80ced7c4-8362-4e99-8453-8fc8696586e6 — Dashboard settings endpoints and account lookup
- bb6fc9a1-62e9-4ea0-bcfe-57be1b86edcf — Editable notices with linked issues
**Execution:** agent

Adds the hive-wide controls to the Reporter trust section:
- the action selector;
- approved-tier checkboxes;
- the approved-accounts list (add by login, showing login and account ID, with remove);
- editors for the close and park notices, with a preview that fills in an example linked issue, the relay link and the addendum, and reset to default.

*Technical detail:* [context.md#task-dashboard-controls-for-the-hive-wide-policy](./context.md#task-dashboard-controls-for-the-hive-wide-policy)

**Acceptance criteria**:
- [ ] An operator can change the action, tiers, accounts and both notices in the dashboard, and the change appears in the saved configuration.
- [ ] Adding an unknown login shows an error and leaves the list unchanged.
- [ ] The notice preview shows the rendered text with an example linked issue, the relay link and the addendum, and posts nothing to GitHub. Reset restores the default wording, and text over 4,000 characters can't be saved.
- [ ] Every new configuration key is reachable from the Settings dialog, so the settings-parity check passes without new allowlist entries.

#### - [ ] Task: Dashboard per-repository overrides
**Id:** fcbfd7a7-9169-4588-ac84-2625b68800ce
**Repo:** hive
**Depends on:**
- 80ced7c4-8362-4e99-8453-8fc8696586e6 — Dashboard settings endpoints and account lookup
**Execution:** agent

Adds per-repository controls to each repository row:
- the action (inherit, off, park, close, report);
- the tier set (inherit or replace, including empty);
- extra accounts;
- close and park notice overrides.

Each control shows the effective value and whether it is inherited.

*Technical detail:* [context.md#task-dashboard-per-repository-overrides](./context.md#task-dashboard-per-repository-overrides)

**Acceptance criteria**:
- [ ] An operator can set and clear each per-repository override, and the row shows the effective value and whether it is inherited.
- [ ] A repository's tier set can be saved as empty, which is shown as distinct from inheriting.
- [ ] Clearing all of a repository's overrides returns it to the hive-wide policy.

#### - [ ] Task: Close the parked backlog on demand
**Id:** d8f25682-8332-478f-a3c0-53cb6459210a
**Repo:** hive
**Depends on:**
- e49c970b-b8c2-430f-831a-370857481e88 — Carry out close and report outcomes on GitHub
- fcbfd7a7-9169-4588-ac84-2625b68800ce — Dashboard per-repository overrides
**Execution:** agent

Lets an operator close a repository's parked PRs in one go, but only in park or close repositories. It excludes released, relay, automation and now-approved PRs. The operator sees the list first, and the confirmation is refused if the list has changed. PRs are closed in batches of 10 behind new PRs, each re-checked just before closing, with the close notice. The run is recorded as the operator's action.

*Technical detail:* [context.md#task-close-the-parked-backlog-on-demand](./context.md#task-close-the-parked-backlog-on-demand)

**Acceptance criteria**:
- [ ] With four parked PRs (one whose author is now approved, one released, one through the relay, one eligible), only the eligible PR is listed and closed. It ends up with one park notice and one close notice.
- [ ] The action is offered on park and close repositories, not on report or off.
- [ ] A confirmation is refused, and nothing is closed, when the list changed since it was shown.
- [ ] A backlog of 25 is closed at most 10 at a time, and a new unapproved PR opened during the run is still closed in normal time.
- [ ] A backlog of 70 closes all 70 without a safety-limit warning.

#### - [ ] Task: Admin MCP reads and writes the hive-wide policy
**Id:** 770b7cc9-ff55-48da-953c-8a4715b896b6
**Repo:** hive
**Depends on:**
- 80ced7c4-8362-4e99-8453-8fc8696586e6 — Dashboard settings endpoints and account lookup
**Execution:** agent

Extends the admin MCP's issue-filter operation to accept every hive-wide clanker setting. That includes the existing switch, label and addendum, which it refuses today. The preview covers the new fields, so a confirmation is refused if any of them changed since. It says plainly when a change would treat any author more leniently, under the spec's complete widening rule.

*Technical detail:* [context.md#task-admin-mcp-reads-and-writes-the-hive-wide-policy](./context.md#task-admin-mcp-reads-and-writes-the-hive-wide-policy)

**Acceptance criteria**:
- [ ] Every hive-wide clanker setting can be read and changed through the admin MCP's preview and confirm.
- [ ] Adding an account by login looks up its account ID, and an unknown login is refused.
- [ ] Moving close to park, report or off, turning the switch off, or adding a tier, account, trusted association or trusted login is flagged as letting more PRs through. A tightening change is not.
- [ ] A confirmation is refused when the settings changed since the preview.

#### - [ ] Task: Admin MCP per-repository overrides and backlog close
**Id:** a9b3db2a-ef36-45c9-aa5c-adefaba8aa96
**Repo:** hive
**Depends on:**
- 80ced7c4-8362-4e99-8453-8fc8696586e6 — Dashboard settings endpoints and account lookup
- d8f25682-8332-478f-a3c0-53cb6459210a — Close the parked backlog on demand
**Execution:** agent

Adds two admin MCP operations. One sets or clears a repository's clanker overrides through the same save the dashboard's repository rows use. The other runs the backlog close: its preview lists the PRs, and its confirmation is refused if the list has changed.

*Technical detail:* [context.md#task-admin-mcp-per-repository-overrides-and-backlog-close](./context.md#task-admin-mcp-per-repository-overrides-and-backlog-close)

**Acceptance criteria**:
- [ ] Each per-repository override can be set and cleared through the admin MCP, and removing an override so a looser hive-wide value applies is flagged as widening.
- [ ] The backlog preview lists the PRs it would close, and its confirmation closes exactly those or is refused if the list changed.
- [ ] The admin MCP documentation lists both new operations.

### Milestone 4: Operators can see the policy working, and the docs explain it

**What changes.** Each repository where the policy is active shows its activity for the last 24 hours, 7 days and 30 days: closed, re-closed, parked, would close, maintainer reopens with their share, last close, and skipped. The dashboard warns when the policy can't act (refused writes, failed checks, the safety limit, missing webhook events), or shows a "backstop only" note on hives without webhooks. The same figures are readable through the admin MCP.

The operator and contributor documentation describes the modes, the settings, the exemptions, the hub upgrade order and the report-first rollout path.

**Validation point.** The status payload shows correct windowed counts from seeded activity, and each warning appears and clears on its trigger. The docs and admin MCP guards pass in CI. The end-to-end staging check is complete.

#### - [ ] Task: Activity counts and cannot-act warnings
**Id:** 327cef3a-62c9-44a3-8ff5-8061263f1dbe
**Repo:** hive
**Depends on:**
- e49c970b-b8c2-430f-831a-370857481e88 — Carry out close and report outcomes on GitHub
- 0b0e3ff1-b282-4d06-a57e-9f8ea19d22cd — Hourly safety limit for automatic closes
- fc17073d-4c44-4a1f-b6eb-3ee3769fb10e — Act on new and reopened PRs from webhook events
- fcbfd7a7-9169-4588-ac84-2625b68800ce — Dashboard per-repository overrides
**Execution:** agent

Shows each active repository's activity for 24 hours, 7 days and 30 days: closed, re-closed, parked, would close, maintainer reopens with their share, last close, and skipped. Each skipped PR counts once per window. The same figures are readable through the admin MCP. Shows a warning naming the cause when the policy can't act (refused writes, failed checks, the safety limit, missing webhook events), and clears it under the spec's rules. Hives without webhooks get a "backstop only" note instead.

*Technical detail:* [context.md#task-activity-counts-and-cannot-act-warnings](./context.md#task-activity-counts-and-cannot-act-warnings)

**Acceptance criteria**:
- [ ] After two closes, one re-close, one park, one "would close" and one maintainer reopen, the repository shows closed 2, re-closed 1, parked 1, would close 1, reopened 1 (50%) and the last close time, in each window. The admin MCP returns the same figures.
- [ ] A PR whose check fails three times before succeeding adds one to the skipped count.
- [ ] Each warning appears on its trigger, names its cause and clears under its own rule.
- [ ] A hive that receives no webhook events shows the backstop-only note and no missing-events warning.

#### - [ ] Task: Operator and contributor documentation
**Id:** b8b1d1af-f4cc-4929-bef1-2c89bb04298e
**Repo:** hive
**Depends on:**
- 93fa6915-ebef-4408-aaa2-b1a18aa32dab — Dashboard controls for the hive-wide policy
- d8f25682-8332-478f-a3c0-53cb6459210a — Close the parked backlog on demand
- 770b7cc9-ff55-48da-953c-8a4715b896b6 — Admin MCP reads and writes the hive-wide policy
- a9b3db2a-ef36-45c9-aa5c-adefaba8aa96 — Admin MCP per-repository overrides and backlog close
- 327cef3a-62c9-44a3-8ff5-8061263f1dbe — Activity counts and cannot-act warnings
**Execution:** agent

Brings the contributor relay, trust tier, dashboard, configuration reference, admin MCP, write-surface and notifications documentation, and the example configuration, up to date. It covers the three actions, per-repository overrides, approval sources and their defaults, exemptions, editable notices, the backlog action, the safety limit, the hub upgrade order and the report-first rollout path. It names no particular project or person.

*Technical detail:* [context.md#task-operator-and-contributor-documentation](./context.md#task-operator-and-contributor-documentation)

**Acceptance criteria**:
- [ ] The contributor relay, trust tier, dashboard and admin MCP docs each describe the three actions, per-repository overrides, approval sources and defaults, exemptions, editable notices, the backlog action, the safety limit and the report-first rollout path.
- [ ] The docs say that hub-managed hives should upgrade the hub first.
- [ ] The documentation guards (write-surface inventory, notification inventory, admin MCP section list, citations) pass.

## Open Questions

- **Does any relay task type open a new PR without recording it in the clanker resolution ledger?** Today the ledger records only issue tasks at completion. This depends on how fix-pr, review and staged tasks finish, and that can only be confirmed by tracing completions while implementing the provenance task. If the implementer finds a relay path that opens a PR and never records it, STOP and ask the user before extending the ledger or exempting that task kind.
- **Does the release line's relay documentation link resolve for the branch name the build reports?** This depends on how the release branch and docs anchors are named when v6 ships. If no reliable release-line source exists in the build, STOP and ask the user whether to pin a `v6` constant.

## Out of Scope

- **Issues from outside authors.** Closing, rate-limiting or de-duplicating them is left to a separate follow-up RFC (per-author issue rate limit and duplicate check). This plan only changes how PRs are handled. The issue-side wait comment is unchanged.
- **Deny lists.** There's no deny list, and no setting that requires more than one approval source to match.
- **Moving `trusted_logins` to account IDs.** That would remove the existing rename risk, but it's left as a follow-up.
- **Redesigning how contributors reach a tier.** Auto-promotion thresholds, operator grants and login verification are read but not changed.
- **GitHub permissions.** No change to branch protection, required reviews, repository permissions or who can push.
- **Per-repo hold-label sets.** The hold set stays hive-wide. It includes the policy label whenever any repo opts in.
- **Runtime protection against hub version skew.** The upgrade order (hub first) is documented, not enforced.
- **A dedicated backstop ticker.** It is added only if the configured governor poll interval exceeds the 15-minute bound. Otherwise the poll is the backstop.
