# Hive Labels and Control Signals: Labels reference: axes, categories and reference table

Part of [Hive Labels and Control Signals](../labels-and-control-signals.md).

## First use: choose the control

Start from the item's current reason, not a stage number. In the dashboard, open the row's **⋯** menu; on GitHub, inspect its labels and latest explanation comment. Dashboard writes require the role allowed by that action; having a label visible does not grant permission to remove it.

| Your task | Control and expected result | If it does not move |
| --- | --- | --- |
| Pause an issue or stop a PR merging | Use the dashboard hold or a matching hold label. Held work leaves normal agent/merge queues; a held red PR can still get CI repair without releasing the hold (a held PR a person opened is left to its author, #29094). | Check every hold label, including the Hive-scoped `hive-pause/<hive-id>`. |
| Resume held work | Release the hold only when its reason is resolved and you have authority to do so. | A new head may trigger holdguard and require fresh human approval. Do not have an agent remove a person's hold. |
| Wait for another PR or outside blocker | Inspect `blocked` and the linked blocker/deadline. A blocked issue is excluded from agent enumeration and automated claims, not merely coloured differently. | Follow the [blocked reference](#blocked); human-applied/re-applied blocks are not automatically lifted. |
| Admit an untrusted reporter's issue | Review it, then apply the configured acceptance label (default `triage/accepted`) or change the reporter-trust policy as an operator. | The ordinary required-label filter still applies after reporter triage. |
| Answer a direction or design question | Use the offered decision action or the exact `/hive decision` form in the reference. | Re-read the park reason; a hold, access restriction or owner-only question is not bypassed by a stage edit. |
| Find who repairs a red PR | Read `author/*`: Hive/self-authored → 070; human → 071; contributor agent → 072. | Use [Stage 07x by author kind](stage-labels.md#stage-07x-by-author-kind), not the trust-role label, to find the responsible party. |
| Understand a Projects band | Treat it as a display group, not permission to claim or merge. | Check the actual holds, review, CI, trust and repository policy gates. |

After an action, check the resulting label/stage, latest comment and dashboard result. A recorded approval is not proof of a merge. See [Dashboard sections explained](../dashboard-sections/activity-monitor.md#hive-activity-monitor) for row actions and their receipts.
### The ordinary path

An admitted issue becomes **010 Actionable**, then **020 Claimed** when someone takes it. Work moves through **030 PR in progress** / **040 Covered by PR** to **050 CI / Review**. A reviewed PR still has to enter the merge gate; **095 Soaking** means admitted but waiting, and **100 Merge queue** means admitted and merging. Human decisions, repair, holds and drafts can interrupt this path. Changing a stage label is not a way around those checks.

A **stage** is the current step; a **lane** is the worker or processing path; the **head** is the PR's current tip commit. A review **verdict** is a result, **dwell** is time at a step, and **soak** is a pre-merge waiting period. A review **swarm** combines reviewers. **Adoption** means Hive takes responsibility for contributor-agent work; **re-home** means continuing it in a replacement PR, preserving authorship. A **ratchet** permits the old baseline but rejects increases. See the [reader glossary](../dashboard-glossary.md#terms).

### Find the precise rule

- [Holds and pause controls](#holds-and-pause-controls)
- [Issue admission and triage](#issue-admission-and-triage)
- [PR review and merge controls](#pr-review-and-merge-controls)
- [Contributor routing and other signals](#contributor-routing-and-other-signals)
- [Retired names and compatibility signals](#retired-names-and-compatibility-signals)
- [Stage derivation](stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine), [matching rules](glossary-and-operations.md#matching-rules) and [implementation trace](glossary-and-operations.md#how-labels-reach-agents)

Policy names matter more than issue numbers. **Self-authorization hold** (#5117) requires acknowledgment of Hive-filed rationale when enabled. **Reporter-trust hold** (#9665) concerns the linked issue's reporter, not the PR author's trust. **Hive-owned suppress reconciliation** (#12002) lifts only the hive's own SHA `hold` and no longer touches `blocked`; it is not permission to release human-owned controls.

## Label axes

Hive-authored labels answer different questions. Read them as independent axes, not as one taxonomy: an issue can carry one label from each axis at the same time, and swapping a label on one axis never changes what the others mean.

| Axis | Shape | Question it answers | Signal? | Notes |
| --- | --- | --- | --- | --- |
| **Stage** | `stage/<step>` | Where is this item in the pipeline? | Control (read by claims/auto-merge) | See [Stage labels](stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine) below. |
| **Agent** | `agent/<lane>` | Which agent works it and, for agent-filed issues, which lane filed it? | Routing + ownership + lane provenance | The suffix is always the lane name from `HIVE_AGENT`. The classifier routes on it, PR ownership compares against it, and `authorkind` treats it as this hive's author stamp. Agent-filed issues carry exactly one lane/provenance label: `agent/<lane>`. |
| **Origin** | `origin/<source>` | Which non-lane hive component created this item? | Provenance only, never a gate | Reserved for hive filers that have no `agent/<lane>` equivalent: `origin/selfreport`, `origin/governor`, `origin/dashboard`, `origin/forge`, and `origin/convergence`. Agent lanes do not use `origin/<lane>`; the startup reconciler (`Client.MigrateOriginLabels`, `src/pkg/github/origin_labels.go`) removes redundant lane-origin and bare-lane labels while ensuring `agent/<lane>`. `origin/reviewer`, `origin/review`, and `from-review` are retired reviewer-lane spellings and map to `agent/reviewer`. |
| **Role** | `role/<tier>` | How far does the hive trust the author's login? | Control (auto-merge) | Was `author/<tier>` before #12581; the reconciler rewrites the old spelling. See [`role/*`](stage-labels.md#role--would-the-hive-auto-merge-this). |
| **Author** | `author/<kind>` | Who wrote it — a person, a contributor's clanker, or this repo's hive? | Informational (gates the 072 nudge/adoption) | `author/human`, `author/clanker`, `author/hive`; names configurable under `governor.labels.author`. See [`author/*`](stage-labels.md#author--who-wrote-this-pr). |
| **Modifiers** | `blocked`, `hold`, `needs-*`, `hive-pause/<hive-id>` | What is stopping it right now? | Hold / suppress | See the reference table; these are the hard gates. |

### Origin sources

The `<source>` is the component that created the issue, never the person or hive that operates it. Agent lanes are not origin sources: an agent filing an issue gets `agent/<lane>` instead, and a bare `<lane>` label requested by that same agent is stripped as duplicate provenance. A caller-supplied non-lane `origin/*` label is kept and canonicalised; retired lane-origin spellings are mapped to `agent/<lane>`.

| `origin/<source>` | Created by | Code path |
| --- | --- | --- |
| `origin/selfreport` | Fleet runtime selfreports (`[selfreport] …`), filed directly or relayed by the hub. Sits next to the deprecated `hive/selfreport` for now. | `src/pkg/github/fleet_report.go`, `src/pkg/fleetreport/runtime.go`, `src/pkg/hub/selfreport_relay.go` |
| `origin/governor` | Governor automation: the advisory meta issue, the recommendations issue, upstream-watch filings, code scanning issues. Task-list sweeps, stage regress and unpark notices do not file issues today; if they ever do, they use this source. | `src/pkg/github/advisory.go`, `src/pkg/github/recommendations.go`, `src/pkg/upstreamwatch/render.go`, `src/pkg/github/code_scanning.go` |
| `origin/dashboard` | Operator actions in the SPA that file an issue (ACMM eval filing). | `src/pkg/dashboard/api_acmm_eval.go` |
| `origin/forge` | The forge issue seam, when its consumer passes no origin label of its own. | `src/pkg/forge/github_forge.go` |
| `origin/convergence` | The convergence publisher and its GitHub channel. | `src/pkg/convergence/publish/publisher.go`, `src/pkg/convergence/publish/channel.go` |
| *(none)* | A human filing directly. **`origin/human` is deliberately never applied**: the absence of an origin label is what "a person filed this" looks like, and `author/*` already says who wrote a PR. | — |

Work-source sinks other than GitHub (Jira, Linear) carry no GitHub labels and are outside the axis.

Some hive-authored labels look like provenance but are read as signals, so they stay outside `origin/*` on purpose: `hive/selfreport` is the dedupe key the self-report joiner searches (`label:hive/selfreport` in `src/pkg/github/fleet_report.go`) and the hub relay re-applies it — it is **deprecated** in favour of `origin/selfreport`, which every new selfreport also carries, and will be removed once the joiner searches the origin label instead; `hive/advisory` makes an issue a standing meta issue that enumeration excludes (`src/pkg/github/standing_issues.go`); `hive/<hive-id>` is **retired** (#12539): nothing writes it any more, the origin marker in the body says which hive wrote an item, and the boot sweep strips leftovers (see the reference row). `hive/sentinel`, `hive/fleet` and `fleet` are only consulted by the good-first-issue exclusion list (`src/pkg/gfi/gfi.go`) and are no longer written by this code base.

## Categories

- **Informational / display-only** changes how Hive explains an item, not whether agents can act.
- **Workflow / status** marks a process state such as reviewer outcome or rebase need.
- **Gate / permit** admits, blocks, or releases a specific workflow.
- **Hold / suppress** removes work from agent/contributor/merge lanes until cleared.
- **Contributor eligibility / routing** affects `/contribute` offers or agent lane choice.
- **Human approval / acknowledgement** records that a human accepted a direction or design.

## Reference table

<details>
<summary>Compact v6 control matrix and implementation details</summary>

| Label or signal | Applies to | Consumer | Effect | Gate or signal | Who applies | When checked | Cleared / overridden | Config knobs |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `hold`, `on-hold`, `hold/review` | Issues, PRs | GitHub enumeration, auto-merge sweeps, task-list sweep | Any label containing a configured hold substring is held; held issues/PRs leave agent kicks, PR merge lanes, and the task-list sweep. Held red PRs still route back to their owning agent for CI repair, with instructions not to remove the hold — except a held PR a person opened, which the fix lanes leave to its author (#29094). | Hard hold | Human, Hive level gate, #5117 gate, holdguard, SHA-hold, the blocked sweep (a wait on a date, an outside event or an owner's action, [#29179](https://github.com/hivecommons/hive/issues/29179)) | Enumeration and sweeps | Remove the matching label; Hive releases only literal `hold` it applied itself (level gate, #5117, SHA-hold, and a wait hold on its recorded recheck date, [#29179](https://github.com/hivecommons/hive/issues/29179)), and takes its own hold label off — putting `blocked` on instead — while answering a maintainer's `/hive hold until #N` ([maintainer commands](../maintainer-commands.md#a-hold-that-ends-by-itself)) | Built-in `HoldLabels`; dashboard exact hold via `Client.SetHoldLabels` (`src/pkg/github/client.go:5619`, `src/pkg/github/client.go:1936-2014`, `src/pkg/scheduler/policy_overlays.go:210-220`) |
| `hive-pause/<hive-id>` | Issues, PRs | GitHub enumeration, dashboard hold toggle, auto-merge sweeps, task-list sweep | Exact, hive-scoped dashboard hold. It is not provenance and intentionally avoids the substring `hold`. | Hard hold | Dashboard operator | Enumeration and sweeps | Dashboard Release removes labels causing the hold, including this one | Canonicalized from hive id (`src/pkg/github/client.go:1903-1937`, `src/pkg/github/client.go:1941-1950`, `src/docs/dashboard.md:80-96`) |
| GitHub "blocked by" dependency | Issues | GitHub enumeration, kick-list assembly | An open issue whose GitHub dependency list names an open blocker is enumerated with `DependsOn` edges and kept out of the ACTIONABLE ISSUES an agent picks from; the kick names it once in a `Blocked by open dependencies` footer with its blockers. A blocker that is closed resolves the edge; a mutual pair (A↔B) is dropped with a warning so neither hides the other. The blocker list failing to load fails open (issue offered). | Soft hold | Human (GitHub UI) or agent via `hive-open-issue --blocked-by` when splitting ordered children | Enumeration | Close the blocker, or remove the dependency on GitHub | None (`src/pkg/github/issue_dependencies.go`, `src/pkg/scheduler/kickmessage.go` `partitionBlockedIssues`/`formatBlockedIssuesNote`) |
| `hive/<hive-id>` (**retired**, #12539) | Issues, PRs | None | Formerly marked which hive filed or touched an item. Replaced by the `<!-- hive:origin hive=<hive-id> at=… -->` marker `bin/gh-wrapper.sh` appends after the identity footer (`**Instance:** \`<hive-id>\``) on every body it injects; `github.OriginHive` reads the marker and falls back to a leftover label. Fleet reports name the hive in `<!-- hive:selfreport … hive=… -->`, the seen-marker comment and the `Affected hives` block; claim markers carry `hive=`. Never a hold (#9371). | None | Nobody (was: `gh-wrapper.sh`, self-report joiner, hub relay) | — | `Client.RetireHiveIDLabels` runs at every boot until clean: strips the label from open items, deletes the definition once nothing open carries it, writes `/data/hive-id-label-retire-<hive-id>.json` and a `.done` marker | Hive id (`src/pkg/github/origin_marker.go`, `src/pkg/github/hive_id_label_retire.go`) |
| `hold` from ACMM level gate | PRs | PR-request watcher, self-authored auto-merge release | Agent PRs at L3-L5 get literal `hold`; `outreach` PRs whose target repo is not one the hive manages (cross-repo outreach) are held at every level, while same-repo outreach PRs follow the level. The watcher, not the policy prompt, applies it from the PR's target repo (`config.AgentOwnsRepo`). | Hard merge gate | Hive App | PR creation, later self-authored auto-merge release | Auto-release only when current policy no longer requires the level hold, latest hold event was by the App, and the release path runs; otherwise a human removes it | Hive-wide ACMM, which a per-repo `acmm_level` override can only lower (#28676), and agent (`src/pkg/github/pr_request_watcher.go:452-524`, `src/pkg/github/pr_level_hold.go:16-124`) |
| `hold` from #5117 self-authorization | PRs | PR-request watcher and self-authorization release | A PR whose only rationale is unacknowledged hive-filed issues gets literal `hold`. Acknowledging the issue later does not remove an existing PR hold by itself. At ACMM L6 (Autonomous) in force for the repository, the unset default is off; lower levels default on (#28676). | Hard merge gate | Hive App | PR creation; evaluated only when no level hold applies | Acknowledge the issue and remove the PR `hold`; disabled policy release can remove Hive's own hold. At L6, that release path also clears existing Hive-applied #5117 holds when no explicit config keeps the policy on. | `github.self_authorization_hold`, per-repo `project.repo_policies[].self_authorization_hold`, `HIVE_SELF_AUTHORIZATION_HOLD` (`src/pkg/config/load.go:665`, `src/pkg/github/pr_self_authorization.go:14-226`, `src/pkg/github/pr_request_watcher.go:452-524`) |
| `triage/accepted` (or `project.issue_filter.reporter_trust.untrusted_require_labels`); `needs-triage` while waiting | Human-filed issues from untrusted reporters | GitHub enumeration | With `reporter_trust.enabled: true`, an issue whose reporter's GitHub `author_association` is outside the trusted set (default `OWNER`, `MEMBER`, `COLLABORATOR`) and whose login is not in `trusted_logins` is not actionable until it carries one of these labels. On the first excluded scan, core `github.Client.fetchIssues` posts one marked explanation comment and applies `needs-triage` (or `awaiting_label`); later scans do not repeat the comment. This is a poller-side write, not an agent prompt, and is capped at 10 new notices per poll. When the triage label appears, the same poll loop removes `needs-triage` only if the marker records that Hive added it, then the issue enters the backlog. Independently of the marker, the stage sweep removes `needs-triage` once the issue reaches 020 or later (claiming settles triage; see `stage/015-triage-needed` below) — this is what retires the `needs-triage` that `fleetreport` stamps on hive-filed self-reports at filing. Trusted reporters' issues pass untouched. Runs after holds/exempts and before `require_labels`, so the ordinary allow-list still applies afterwards. Hive- and bot-filed issues are not judged here (#5117 owns them). Counted as "needs triage" on the repo card, not as a generic filter refusal. | Hard admission gate (off by default) | Human; Hive App for the visibility comment/label | Enumeration | Add the label, trust the login or association under **Settings → Labels → Reporter trust**, or disable the gate | `project.issue_filter.reporter_trust.{enabled,trusted_associations,trusted_logins,untrusted_require_labels,awaiting_label,comment}` (`src/pkg/config/reporter_trust.go`, `src/pkg/github/client.go` `fetchIssues`) |
| `hold` from #9665 reporter trust | PRs **not authored by the hive** | PR-request watcher, level-hold release | A PR whose rationale traces to an issue filed by an untrusted reporter gets literal `hold` at **every** ACMM level, including L6, plus `needs-human` (so it surfaces as waiting on a person, #10773) and a marked notice (`<!-- hive:reporter-trust-hold:9665 -->` + `<!-- hive:reporter-trust-metadata {…} -->`) naming the untrusted reporter and stating that the hold concerns the issue reporter, not the PR author. The rationale is **only the linked issues**: closing-keyword links (`Fixes`/`Closes`/`Resolves`) and the request's declared issues — bare `#N` mentions are not consulted, and a link that resolves to a pull request is skipped rather than judged (hivecommons/hive#15020: `Refs #15009 (closed by #15017)` made the gate judge sibling PR #15017 and attribute a `CONTRIBUTOR` who had merely commented). A hive-filed issue (`[selfreport]`, app or AI author) counts as trusted. The gate is **skipped entirely for hive-authored PRs** (App bot, `project.ai_author`, `author/hive`): the hive is the author, so the reporter's trust says nothing about whether its own fix may merge; it still applies to contributor PRs and to PRs opened under a shared PAT account. Any one untrusted citation holds. Evaluated even at hold-gated levels, because the notice is what stops promotion to L6 from releasing the label. | Hard merge gate | Hive App | PR creation; re-checked by the level-hold release path | A human removes `hold` on a contributor PR; Hive never auto-releases it there. On a **hive-authored** PR still wearing a hive-set reporter-trust hold (newest `hold` event labeled by the App bot with the notice at or after it — a person's hold is left alone), the stage-label pass releases `hold` (and `needs-human` when the notice says the gate added it), posts one `<!-- hive:reporter-trust-release -->` comment and logs `stage labels: releasing self-imposed reporter-trust hold`. The pass also records the hold's provenance (`by`, `source`, `reason`, `since`) on the stage store, so the tracker pill reads *Held by hive · reporter trust (issue #N by @X, contributor)* and the 085 comment names who set the hold and why. Holdguard re-holds on a new head SHA. | `github.reporter_trust_hold` (nil follows `reporter_trust.enabled`), per-repo `project.repo_policies[].reporter_trust_hold`, `HIVE_REPORTER_TRUST_HOLD` (`src/pkg/github/pr_reporter_trust.go`, `src/pkg/github/pr_level_hold.go`, `src/pkg/github/automerge/reporter_trust_release.go`) |
| `clanker-requested` (or `project.issue_filter.reporter_trust.clanker_requested_label`) | PRs from authors not approved for the repository that did not come through the contributor relay | Governor poll and `pull_request` `opened`/`reopened` webhook deliveries (`src/pkg/github/clanker_executor.go`, decided in `src/pkg/github/clanker_decision.go`) | Opt-in. By the repository's effective action: `park` labels the PR, holds it and posts one `<!-- hive:clanker-requested -->` notice; `close` posts one `<!-- hive:clanker-requested:close -->` notice, labels and closes it (at most 60 automatic closes per repository per hour, beyond that parked); `report` changes nothing on GitHub and writes a `clanker_requested_would_close` audit entry. Only PRs opened after the repository entered `close` or `report` are closed or reported. An author is approved by a trusted association or login, a verified non-revoked contributor in an approved tier (default `trusted`, `merger`, `advisor`), or an approved account. Bots, the hive's own identities and relay PRs are always exempt. In a `close` repository, no review work starts until the policy has decided. See [Steering outside PRs to the relay](../contributor-relay.md#steering-outside-prs-to-the-relay-clanker_requested). | Hard hold (`park`); close (`close`); audit only (`report`) | Hive App | Webhook delivery, and every poll as the backstop | A person removing the label, or a maintainer reopening a policy-closed PR, releases it permanently; an owner can close a repository's parked backlog after confirming the list | `project.issue_filter.reporter_trust.clanker_requested`, `clanker_requested_action`, `clanker_requested_approved_tiers`, `clanker_requested_approved_users`, `clanker_requested_close_message`, `clanker_requested_park_message`; per repository `project.repo_policies[].clanker_requested_action`, `clanker_requested_approved_tiers`, `clanker_requested_approved_users`, `clanker_requested_close_message`, `clanker_requested_park_message` |
| `project.repo_policies[].auto_merge: false` | PRs | `hive-merge` relay, App self-authored auto-merge sweep, the governor's automerge sweep (queued-label, trusted-author and contributor lanes), the serialized merge lane, proxy | Below the L6 level in force for the repository — a hive below L6, or a repository held below L6 by `project.repo_policies[].acmm_level` (#28676) — this resolves off; at L6, PRs can still be opened, reviewed and held when the per-repo switch is off, but Hive refuses every merge path for that repo. At L6 the merge lanes still evaluate a switched-off repo's PRs each pass in an observe-only mode that records a stage (090 *auto-merge off* once approved and green) and writes nothing else, so existing `hold` / `hive-pause/<hive-id>` labels stay put; below that level the lanes skip the repo and stage nothing. | Hard merge gate | Operator/dashboard/admin MCP | Merge relay request; each merge lane's check of the repository when its pass reaches it (a lane already working through a repository's pull requests can finish them; the governor's sweep sees a switch on once the save is published to it, when the save returns or by the end of the governor cycle running at the time); the serialized merge lane's merge front; proxy direct merge attempt | Dashboard repo-card switch, the admin MCP `repository.auto_merge` operation (owner only) or a config edit sets `auto_merge: true`/removes the override at L6; enabling is rejected below L6 | `project.repo_policies[].auto_merge` (`src/pkg/config/repo_policy.go`, `src/crux/agent/manager_modes.go`, `src/pkg/github/automerge/automerge_sweep.go`, `src/pkg/proxy/rules.go`) |
| `hold` from holdguard | PRs | Holdguard ledger | If the head SHA changes while held, lifting the hold causes Hive to comment and re-apply literal `hold`; the next human removal is the fresh approval. Exception (#13603): when a human (not a Hive account, not a bot) removed the gate label after the current head arrived on the branch, they reviewed the current head, so the lift clears without a comment or re-hold. The head is accepted only on evidence a contributor cannot forge: the server-stamped `head_ref_force_pushed` timeline event that produced it (dated before the lift), or the hive itself having observed that exact head on the PR while the gate was still on (`observed_held_head_sha` in the holdguard ledger). Commit committer dates and SHA-keyed `check_suite` / `status` times are never used; a push after the lift, or a head the hive never saw while held, still re-holds. Exception (#25725): a standing GitHub Approve of the exact current head by a trusted merger is accepted before the lift-provenance check, so the moved head is not re-held and no notice is posted. | Hard merge gate | Hive | Governor holdguard pass | Human removes the re-applied hold, or a trusted merger approves the current head | Built-in `holdguard.ReHoldLabel` (`src/pkg/holdguard/holdguard.go:79`) |
| `hold` from SHA-hold | Issues | SHA-hold sweep | Human-filed primary-repo `kind/bug` without a 7-40 hex SHA gets `hold` and a notice carrying `<!-- hive:sha-hold -->`; once a SHA appears in body/comments, Hive removes `hold` only if the current hold is its own (newest `hold` event labeled by the App bot, paired with an App-authored notice at or after it). A human's hold, a re-hold, or another subsystem's hold stays. Reporters whose author association is trusted (`issue_filter.reporter_trust.trusted_associations`, default OWNER/MEMBER/COLLABORATOR) get the soft `needs-sha` row below instead, and a SHA-hold `hold` already on such an issue is swapped for it (#12002). The hard-suppress reconcile also lifts this `hold` once a PR referencing the issue merges after it was applied. | Hard issue hold | Hive | Eval tick SHA sweep; hard-suppress reconcile | Add SHA evidence or merge the fix; sweep removes its own `hold`, a human removes any other | Primary repo and SHA-hold config (`src/pkg/github/client.go` `EnforceSHAHold`, `src/pkg/github/hard_suppress_reconcile.go`) |
| `needs-sha` from SHA-hold | Issues | SHA-hold sweep | Trusted-reporter `kind/bug` without a SHA gets this soft label plus the same `<!-- hive:sha-hold -->` notice instead of `hold`; the issue stays actionable. The sweep removes it once a SHA appears. | Soft (informational) | Hive | Eval tick SHA sweep | Add SHA evidence, or remove the label | `issues.sha_hold_trusted_label` (default `needs-sha`; `hold` restores the hard hold for everyone) |
| `do-not-merge` and `do-not-merge*` | Issues, PRs | Exempt filter, merge sweeps, task-list sweep | Permanently exempt; exact match is case-insensitive but prefix matching follows Go `strings.HasPrefix` on the original label. | Hard suppress | Human | Enumeration/sweeps | Human removes | Built-in `PermanentExemptLabels` (`src/pkg/github/client.go:2455`, `src/pkg/github/client.go:2035-2053`) |
| `governor.labels.exempt` entries | Issues, PRs | Exempt filter | Same exempt behavior as `do-not-merge`; wins over required-label admission. Defaults include `nightly-tests`, `LFX`, `meta-tracker`, `auto-qa-tuning-report`, `adopters`, `changes-requested`, `waiting-on-author`.  | Hard suppress | Operator/dashboard | Enumeration/sweeps | Remove label or config entry | `governor.labels.exempt` (`src/pkg/config/governor_config.go:403-404`, `src/pkg/config/defaults.go:260-270`) |
| `blocked` | Issues and PRs | Enumeration, stage derivation, claim gate, review backlog, blocked sweep | The issue waits on an unmerged PR (or another outside blocker): the review backlog files a finding `blocked` when its evidence file exists only on the reviewed PR (absent on the base branch), and `hive-open-issue comment --blocked-on-pr <n>` parks an existing one; both write `<!-- hive:blocked-on pr=owner/repo#N -->`. A `blocked` issue is filtered (reason `blocked on owner/repo#N`), derives `stage/005-excluded` (its reason names the blocker), is refused by every automated claim producer (`blocked: owner/repo#N`) including the contributor relay, and never carries `help wanted` ([#13093](https://github.com/hivecommons/hive/issues/13093)). Whether an issue is blocked is read from GitHub at every listing and before every claim, not remembered ([#29179](https://github.com/hivecommons/hive/issues/29179)): it is blocked while an item it names is open and workable the moment that closes, before the sweep takes the label off; the label alone — like an item that does not exist, or the issue's own parent or child — blocks nothing, whoever put it on, so to keep workers off an issue use `hold`. When a blocked filing folds into an already-open twin, the twin's own state governs: `blocked` is not applied to it, because the folded body (and its marker) is discarded and the twin's earlier evidence stands on its own; the blocked sweep also lifts a hive-applied `blocked` that has no marker, no deadline and no ops-tracking marker, but only on a review-backlog item (its body carries `filed by Hive review backlog`) that GitHub reports no open "blocked by" link on ([#13364](https://github.com/hivecommons/hive/issues/13364)). A human's marker-less `blocked` stays. A contributor relay's `blocked` verdict that named an open blocker outside the issue's own parent/child relationship that the write-back gate refused to record (an issue a person filed, without the opt-in label `gate_comment` needs) has that blocker recorded by the blocked sweep instead of becoming a `needs-human` ask — a native "blocked by" link for an issue, one `<!-- hive:blocked-on pr=owner/repo#N -->` marker comment for a pull request — so the issue waits for the named item and the hive lifts the block when it merges or closes; a restart loses the memory of a refused blocker, and a closed, unreadable, or parent/child-related one still asks a person on that blocked-sweep repair. A `blocked` verdict whose named blocker is closed, missing, the issue's own fix pull request, or already waits on this issue (a cycle) is refused unless its reason also names a person or owner action ([#29179](https://github.com/hivecommons/hive/issues/29179)): the websocket path clears the standing blocked verdict and shortens its cooldown, and a lane worker's report books only an idle turn with the refusal in its answer, so the row stays workable; the websocket path also refuses a blocker that is the issue's own parent or child, a ground the lane path does not share (a lane report parks on one); the person/owner-action exception keeps the ordinary owner-question routing on both paths. A contributor relay's `blocked` verdict that named nothing (GitHub records it as the App bot too, because the relay labels with its hub-minted task token) is turned into a `needs-human` ask instead — a repair the [#29179](https://github.com/hivecommons/hive/issues/29179) refusal narrows to what survives booking time: a report whose reason names nothing checkable applies no label from a current relay and has an older relay's label lifted at booking, so the ask is left to a marker-less label those grounds did not release (unless the issue's GitHub "blocked by" issues have all closed, at least one after the label went on; then it is lifted with a note, [#26779](https://github.com/hivecommons/hive/issues/26779)): `needs-human` is added, `blocked` removed and one note says what is missing. Because the hive put that label on, the repair (write-back kind `blocked_repair`) also runs on an issue older than the hive's write access to the repository and on one without the review opt-in label. Lifting it only sent the issue back to the next agent, which re-applied it, and keeping it hid the issue from every inbox. A blocked verdict whose reason is empty or only the relay footer is booked idle and its label released, like a tooling failure, and so is one whose reason names nothing the hive can check — no issue or pull request, person's action, outside event, date or ask — which is refused outright: the relay applies no label and no marker (unless a comment on the issue already carries the outside-event marker, [#26504](https://github.com/hivecommons/hive/issues/26504), which names the event and keeps today's booking), a lane worker's report is booked idle, the hub lifts the label an older relay applied, and the issue stays workable ([#29179](https://github.com/hivecommons/hive/issues/29179)). A marker in a comment counts like one in the body: the row's reason (`blocked on owner/repo#N`) and the band signal name it. With no blocked-on marker, a body deadline `<!-- hive:recheck-after <RFC3339> -->` files it `blocked until <RFC3339>` and the activity monitor's blocked chip reads `re-check at <t>` ([#13310](https://github.com/hivecommons/hive/issues/13310)). A block that waits on a date, an outside event or an owner's action is moved once by the sweep onto the plain `hold` label with its reason recorded — since [#29179](https://github.com/hivecommons/hive/issues/29179) the paths that record a blocked report write that hold at once (the relay's label and held-wait note, the hub's `HoldIssueOnWait` beside the booking), so the sweep's move is the fallback for reports from relays older than that change — the held row keeps saying what it waits for, an owner action shows in Your turn with the exact action, and the hive lifts its own hold again on the wait's recheck date so the issue is re-triaged; a person's hold is never lifted, and a maintainer's ops-tracking soak checklist is never moved: it keeps today's blocked-until-evidence path ([#13311](https://github.com/hivecommons/hive/issues/13311)) ([#29179](https://github.com/hivecommons/hive/issues/29179)).  On a PR, `blocked` holds the merge: the blocked sweep puts it on an open, non-draft PR whose `Depends-on:` line names an open pull request (same repository or another), with one `<!-- hive:blocked-on pr=owner/repo#N -->` comment per open target, and every merge lane refuses a `blocked` PR (`label:blocked`). A person's `blocked` is never lifted; a person who removes the hive's `blocked` is not overridden for the same dependencies. A dependency that closed without merging and was replaced by a pull request that is still open (a trusted "Superseded by #N") moves the hold to the replacement; an issue blocker closed as a duplicate of, or replaced by, an open issue moves the block the same way. | Hard suppress | Hive (reserved for agents; relay only) | Review backlog filing; blocked-on comment relay | The blocked sweep after each stage-label sync removes it, with one `<!-- hive:unblocked -->` note, once the tracked PR is merged or closed (when the newest marker-bearing comment, skipping a relay's repeat of its worker's outside-event marker ([#27305](https://github.com/hivecommons/hive/issues/27305)), the hive's own "blocked on this pull request" comment posted within ten minutes after that marker ([#28211](https://github.com/hivecommons/hive/issues/28211)) and an outside-event marker from an untrusted author ([#27558](https://github.com/hivecommons/hive/issues/27558)), or else the body, names several blockers, once every one is settled: a PR merged or closed, an issue closed or unable to hold the issue back, such as its own parent or child), or once a recheck-after deadline passes (`deadline <t> passed; re-triaging`) unless the body also carries `<!-- hive:ops-tracking -->`. On a PR it removes the hive's own `blocked` once every marked pull request has merged or closed (the note says when one closed without merging) or is no longer listed under `Depends-on:`. An ops-tracking issue on the hive's own project keeps `blocked` once its deadline passes and instead gets soak triage: the hub's `/api/hub/hives` (or, with no hub, the spoke's own `/api/version`) is probed for every `stable`-channel hive (fresh heartbeat, no restart loop, running the candidate `sha256:` digest or `v5 <short-sha>` named in the body), ONE `<!-- hive:recheck-evidence at=<RFC3339> -->` comment is posted, only the checklist lines that evidence proves are ticked, and `<!-- hive:recheck-done -->` is appended to the body so the sweep does not repeat ([#13311](https://github.com/hivecommons/hive/issues/13311)); a human may remove it at any time | Fixed label (`src/pkg/github/issue_blocked.go`, `src/pkg/github/pr_blocked_depends_on.go`, `src/pkg/github/blocked_successor.go`, `src/pkg/github/issue_recheck_soak.go`, `src/pkg/github/issue_stage_labels.go`, `src/pkg/github/issue_claim_gate.go`) |
| `hive/waiting-on-pr` | Issues | Blocked sweep, un-park sweep, GitHub issue list | Says on GitHub that a `blocked` issue needs no action: the blocked sweep keeps it on while `blocked` is the issue's only park label and its newest `<!-- hive:blocked-on pr=owner/repo#N -->` marker names one pull request that is still open, so the hive lifts the block by itself when that PR merges or closes ([#23076](https://github.com/hivecommons/hive/issues/23076)). Gates nothing; `blocked` still does the suppressing. See the [label reference](#hivewaiting-on-pr). | Display-only | Hive | Blocked sweep (every pass) | The blocked sweep removes it when the block lifts, when the marker stops naming one open PR (an issue blocker, several blockers, an owner action or an awaited artifact) or when `needs-human` or `stage/045-needs-decision` joins `blocked`; the un-park sweep removes it from an issue that no longer carries `blocked`, and every un-park (a maintainer's `/hive approve` or `/hive decision`, an operator's decision) removes it with the park labels | Fixed label; written through the write-back gate as `stage_label` (`src/pkg/github/issue_blocked_waiting_label.go`, `src/pkg/github/issue_blocked.go`, `src/pkg/github/issue_unpark_command.go`) |
| `needs-human` | Issues | Enumeration, task-list sweep, claim escalation gate and un-park sweep | Filters issues from agent kicks and contributor offers; records a human decision requirement. See the [issue reference](#needs-human) and [Maintainer commands](../maintainer-commands.md). | Hard suppress | Hive or human | Enumeration/task-list sweep/kick building | An eligible maintainer's ordinary `/hive approve` or `/hive decision <text>` lifts it regardless of who applied it; label-driven un-parking remains provenance-sensitive. Keep `hold` if work must stay stopped. Agents may add, never remove it. | Fixed label (`src/pkg/github/client.go:1008-1024`, `src/pkg/github/task_list_sweep.go:611-641`, `src/pkg/github/task_list_sweep.go:874-880`, `src/cmd/hive/claimescalation.go`) |
| `needs-spec` from the clarity gate | Issues | Scheduler kick assembly (`runs.triage.clarity_gate`) | With the gate on (default off), a human-filed, unclaimed issue whose clarity score (goal, acceptance criteria, scope, detail, open choices) is under `runs.triage.clarity_gate.threshold` gets one `<!-- hive:clarity-gate -->` comment with concise questions for its author and the `needs-spec` hard-suppress label instead of a claim; it derives `stage/045-needs-decision` and leaves the agent queue ([#13577](https://github.com/hivecommons/hive/issues/13577)). | Hard suppress | Hive | Before kicks are built | The issue author, or a non-hive commenter with write/maintain/admin, replies after the marker and the resume sweep removes the hive's own `needs-spec` and records the un-park so the issue re-derives `stage/010-actionable` ([#13588](https://github.com/hivecommons/hive/issues/13588)); a `needs-spec` a person added is never lifted by the sweep. Or remove `needs-spec` by hand. The marker keeps the gate from asking again | `runs.triage.clarity_gate` (`src/pkg/scheduler/clarity_gate.go`, `src/pkg/classify/clarity.go`, `src/pkg/github/clarity_gate_resume.go`) |
| `stage/017-possible-existing` from the prior-art gate | Issues | Scheduler kick assembly (`runs.triage.prior_art`) | With the gate on (default on), an unclaimed feature / RFC / epic issue whose key terms match an existing knowledge bead, setting, merged PR, closed issue, doc or code identifier at `runs.triage.prior_art.threshold` (default 70) gets one `<!-- hive:prior-art-gate -->` comment quoting the findings and the `stage/017-possible-existing` label instead of a claim; hive-filed issues get a `<!-- hive:prior-art-findings -->` note and are never parked ([#13575](https://github.com/hivecommons/hive/issues/13575)). | Hard suppress | Hive | Before kicks are built | The author or a write+ commenter replies `/hive decision proceed — <gap>` (label lifted, a *Scope vs existing* section appended to the body, re-derives 010) or `/hive decision exists` (closed `not_planned` with `already-exists`); a plain reply lifts the label too. A clanker-filed park with no reply is closed `already-exists` after `runs.triage.prior_art.bot_close_ttl` (default 72h); reopen to continue. A 017 a person added is never lifted by the sweep | `runs.triage.prior_art` (`src/pkg/priorart`, `src/pkg/scheduler/prior_art_gate.go`, `src/pkg/github/prior_art_gate_resume.go`) |
| `hive/handoff` | Issues | Task-list sweep | Soft hand-off marker. When a merged PR's `Refs #N` remainder section says in prose that the rest needs a person or another lane ("needs a human", "fix lane", "quality lane", "production change", …) without the explicit `needs-human:` marker, the sweep adds this label and notes "handed off to the next lane" in its remainder comment instead of parking the issue. It is not a hold, suppress, or enumeration filter: the issue stays actionable, so the next lane can still claim it ([#12002](https://github.com/hivecommons/hive/issues/12002)). Not added when the same sweep is applying `needs-human`. | Informational | Hive (task-list sweep) | Task-list sweep | Human or the claiming lane removes it; Hive never removes it | Fixed label (`src/pkg/github/task_list_sweep.go:85`, `src/pkg/github/task_list_sweep.go:576-596`, `src/pkg/github/task_list_sweep.go:635-665`) |
| `hive/workflows-lane` | Issues | Issue-request relay | Workflow hand-off. A lane whose token cannot push `.github/workflows/**` (ISSUES_AND_PRS, contributor tier) parks a change that is only in a workflow file (`--needs-decision`, no lettered options), and an enabled ISSUES_PRS_MERGE lane serves the repository: the relay does not park it, adds this label and a "Handed to `<lane>`" note, and the scheduler routes the issue to that lane instead of back to the one that filed it. It is not a hold or filter: the issue stays actionable. | Routing | Hive (issue-request relay) | Scheduler kick assembly | Human removes it; `/hive hold` or `needs-human` keeps the issue with a person | Fixed label (`src/pkg/github/issue_workflows_handoff.go`, `src/pkg/scheduler/policy_overlays.go` `routeWorkflowsLane`) |
| `hive/code-scanning` | Issues | Code scanning sweep | Marks an issue the code scanning sweep filed from GitHub code scanning alerts; the sweep lists its own issues by this label and reads the hidden `<!-- hive:code-scanning … -->` marker. Not a hold or filter: the issue is ordinary work for the lanes. | Informational | Hive (code scanning sweep) | Code scanning sweep, every pass | Remove it and the sweep no longer sees the issue (its alerts may then be filed again) | `code_scanning.*` (`src/pkg/github/code_scanning.go`, `src/pkg/codescanning`, see `docs/code-scanning.md`) |
| `hive:unauthorized` | PRs (issues when a step on one is blocked) | Contributor lane (`markUnauthorized`), dashboard activity monitor | The hive's GitHub App was refused (`403 Resource not accessible by integration`) on an API call the lane needs to advance, so only a person can take the next step. First wired call site: approving held `action_required` workflow runs for a registry-trusted author needs `actions: write`, which an operator may decline to grant ([#14589](https://github.com/hivecommons/hive/issues/14589)). The lane reports `unauthorized:<step>` (`unauthorized:approve-workflow-runs`), the stage engine parks the PR at 085, one `<!-- hive:unauthorized head=<sha> step=<step> -->` comment names the missing permission, the exact human step (**Approve and run** on the checks banner or Actions tab, with the run ids) and the alternative of granting the permission, and the hive logs `lane unauthorized` once per head at INFO instead of a WARN per tick. The activity monitor draws a muted `unauthorized` pill (counted under Needs attention) whose tooltip repeats the permission and the step, and the 085 cell reads **Awaiting human: approve workflow runs**. | Human-gated hold | Hive | Every lane tick that hits the refused call | Removed by the hive in the tick the step is no longer needed (the required checks for the head report, the lane advances); a new head re-posts the comment once. No human label edit required; removing it by hand is harmless — it is re-applied if the step is still refused | Not configurable; outside `stage/`, so the reconciler never strips it (`src/pkg/github/automerge/automerge_unauthorized.go`) |
| `needs-human` | PRs | Escalation ledger, reviewer lane, self-authored auto-merge sweep, queued auto-merge sweep, supersession sweep | Applied when red-CI fix budget is exhausted or a workflow needs a person; stops automated fix dispatch, sends the PR to the human/reviewer lane, and blocks auto-merge sweeps while present. It is not a PR enumeration filter. The stage engine reads it as a park (`label:needs-human` → `stage/085-needs-decision`), so a writer that adds it must also submit a `Parked` fact (`FactSink.Parked(ref, "needs-human")`) in the same pass; the label alone leaves the previous lane stage standing until the next auto-merge tick. The supersession sweep does this for a contributor PR that touches files the merged closer PR did not, and for a hive PR whose repository's level in force is below ACMM L6; it never adds the label to a hive PR at that L6, which it resolves itself (see [Supersession](stage-labels.md#supersession-closed-issue-another-merged-pr)). | Hard fix-dispatch and merge gate | Hive | Escalation pass/kick building/auto-merge sweeps/supersession sweep | Human removes after root cause or reviewer un-escalates; on a hive-authored PR the escalation ledger sweeps, the ledger removes it when the head goes green, and removes one the hive App added itself once every required check on the head passed, only optional checks are red, the required set the hive resolved (rulesets, classic protection, or declared `auto_merge.required_checks`) is known, GitHub reports the PR mergeable and `unstable`, and no `reviewer-recommend-close` or `reviewer-handoff` verdict is on it; budget resets after grace; auto-merge reconsiders on the next tick because no persisted hold state is kept; the stall fallback lifts its own `needs-human` (stall ledger `needs-human`) once the hive's reviewer adjudication opens with `Reviewer adjudication: DE-ESCALATE` or `REPAIR` on the current head, every required check is green, `reviewer-passed` is on the PR, no `reviewer-recommend-close` or `reviewer-handoff` verdict or hold is on it, the park reason is `label:needs-human` or a red check outside branch protection (`check-failing:` / `ci-failed-run:`), repository writes are not paused, and `needs-human` was not labeled again after the fallback's own labeling (by anyone, including an agent through the label relay; the marker is honoured only in a review from a reviewer-role lane, and `src/policies/reviewer-lane.md` must keep it as the review body's first line, pinned by a test; `src/pkg/dashboard/stage_tracker_stall_fallback_lift.go`); the simple workflow also takes back its own `needs-human` without an adjudication once its question is gone and the head is green (see the `needs-human` details below); the supersession sweep removes only the `needs-human` it applied itself (label timeline actor is a hive account) when it takes a hive PR's resolution over; and the PR poll lifts one the hive applied on any PR parked at `stage/085-needs-decision` once a trusted merger's **Approve** review of the current head is newer than the label, taking the stage label off with it and touching no other label (hivecommons/hive#27759) | Fixed label (`src/pkg/escalation/escalation.go:405-475`, `src/pkg/escalation/escalation.go:1105-1125`, `src/pkg/github/pr_executed_decision_release.go`) |
| `hive/advisory` | Issues | Standing meta classifier | Hive advisory report is never actionable and never appears on the Hold list. | Hard exclusion | Hive | Before holds/exempts | Remove label, but exact advisory title still excludes | Fixed label/name (`src/pkg/github/standing_issues.go:1-57`, `src/pkg/github/client.go:983-1001`) |
| `triage/advisory` | Issues | Standing meta classifier | Advisory-only dedupe checklist (`Decision required: no`, #11864) is never actionable and never appears on the Hold list; action-required checklists are parked with `needs-decision` instead. The close-on-merge backfill closes it once every `#N` it references is closed or merged, or after 7 days, and swaps it for `needs-decision` plus the "What to reply" notice if line two turns to `Decision required: yes` (#11871). | Hard exclusion | Dedupe agent | Before holds/exempts | Remove label | Fixed label/name (`src/pkg/github/standing_issues.go`) |
| `approved-direction` | Agent-filed issues | #5117 gate, ranking, kick tag | A PR opened after the label is present avoids #5117 hold; the issue ranks ahead of unacknowledged hive-filed backlog. | Gate input + soft ranking | Human | PR creation and issue ranking | Remove label; human assignee/comment can still acknowledge for #5117 | Fixed `HumanAckLabel` (`src/pkg/github/pr_self_authorization.go:14-226`, `src/pkg/github/client.go:2745-2837`) |
| Human assignee | Issues | #5117 gate and ranking | Human assignee acknowledges hive-filed direction and moves issue into rank tier 2. | Non-label approval | Human | PR creation/ranking | Unassign | N/A (`src/pkg/github/pr_self_authorization.go:180-226`, `src/pkg/github/client.go:2789-2837`) |
| Relay-linked parent | Hive-filed issues the relay split out of a parent | #5117 gate, ranking, kick tag | A child the issue-request relay itself linked as a GitHub sub-issue inherits acknowledgement from an **open, unheld** parent that is human-filed or carries `approved-direction`/a human assignee; one level only, and only for links the relay made (recorded in `/data/split-parents.json`), never for sub-issue links added later in the UI. The kick line shows `[hive-filed+parent-ack #N]`. | Non-label approval | Hive (from the parent's human signal) | Enumeration and PR creation | `hold` the child, or close/hold the parent | Fixed ledger (`src/pkg/github/split_parents.go`) |
| Human comment | Issues | #5117 gate | Any human comment in the first 100 issue comments acknowledges for #5117, but does not change ranking tier by itself. | Non-label approval | Human | PR creation | N/A | `selfAuthCommentPageSize` (`src/pkg/github/pr_self_authorization.go:14-18`, `src/pkg/github/pr_self_authorization.go:180-226`) |
| `needs-reporter-confirmation` | Issues | Issue-close gate, dashboard | Marks an issue whose opted-in fix appears to have landed but still needs the reporter or a maintainer to reply `/fixed`. The `CloseIssue` reporter-confirmation gate applies it only when `hive: needs-confirmation` or `issues.reporter_confirmation` requested the gate; if the reporter has write/maintain/admin access Hive also adds `needs-human` so the dashboard's human queue catches it. | Hard suppress / human signal | Hive App | Enumeration/dashboard | `/fixed`, deliberate close, or `/reopen` removes this label. Hive does not remove `needs-human` here because it may have been set by another workflow. | Fixed label (`src/pkg/github/issue_close.go`, `src/scripts/issue-confirm-fixed.sh`) |
| `hive: needs-confirmation` label/body text | Issues | Issue-close gate | Opts one human-filed bug-family issue into reporter verification before closing. PR bodies keep `Closes`/`Fixes`; the close path leaves the issue open pending confirmation until `/fixed`, `hive: reporter-confirmed`, an override, or marker removal. | Gate input | Human/filer/operator | `CloseIssue` | Remove label/text or confirm fixed | Fixed phrase (`src/pkg/github/pr_request_claims.go`, `src/pkg/github/issue_close.go`) |
| `hive: reporter-confirmed` label/body text | Issues | Issue-close gate | Legacy marker showing the reporter/maintainer verified the fix. Close-on-merge is now the default, so this is usually redundant; it still bypasses an active `hive: needs-confirmation` or `issues.reporter_confirmation` gate. | Permit | Human/reporter | `CloseIssue`, `/fixed` workflow | Remove label/text | Fixed phrase (`src/pkg/github/pr_request_claims.go`, `src/pkg/github/issue_close.go`) |
| `hive: close-on-merge` label/body text | Issues | Issue-close gate | Legacy filing-time marker for bugs whose merged fix is the verification. Close-on-merge is now the default, so this is usually redundant; it still bypasses an active reporter-confirmation config gate. `hive-open-issue --close-on-merge` still adds it for compatibility. | Permit | Human/filer | `CloseIssue` | Remove label/text | Fixed phrase (`src/pkg/github/pr_request_claims.go`, `src/pkg/github/issue_close.go`) |
| `design-approved` | Issues | Planning design gate | Approves a requested architect design; counts after a design exists. | Planning gate | Human | Planning label sweep | Remove/re-apply design labels as needed | `planning.design_approved_label` (`src/pkg/planning/design.go:68-125`, `src/pkg/planning/design.go:320-345`) |
| Lane-name label or `agent/<role>` segment | Issues | Classifier/scheduler | Routes issue to a lane after title prefix and before keyword routing. Scanner sees every issue; other agents see their lane. | Soft routing | Hive/human | Classification before kicks | Change/remove label | `agents.*.lane_keywords` (`src/pkg/classify/classifier.go:249-276`, `src/pkg/scheduler/templates.go:341-346`) |
| `agent/<role>` | Issues, PRs | Provenance, ownership, dashboard bands | Marks the filing/owning agent. The wrapper always derives the suffix from the lane name (`HIVE_AGENT`), never the display name, so PR ownership and label routing see the same token the scheduler compares against. On PRs it is written only when the PR's author is the hive's own App identity: editing, commenting on or merging a contributor's PR (a `review.fix_human_prs` review-fix kick, a description touch-up) does not transfer ownership and adds no label. The stage reconciler strips a stray `agent/*` or `hive/<hive-id>` from any open PR the App did not author (#12545). Adoption (stage/074) opens a new App PR, which carries both legitimately; the adopted contributor PR keeps its own authorship. | Informational + routing | Hive | Issue/PR creation and display | Remove if wrong; the reconciler removes it from non-hive PRs | Agent identity settings (`bin/gh-wrapper.sh` `_hive_owns_pr`, `src/pkg/github/automerge/automerge_stage_labels.go` `stripStrayOwnershipLabels`, `src/pkg/scheduler/pr_annotations.go:146-158`) |
| Priority labels (`triage/accepted`, `ai-fix-requested`, `approved-direction`, `kind/bug`, `bug`, `priority/critical-urgent`, `priority/important-soon`, `help wanted`, `good first issue`) | Human-filed issues | Ranking | Human-filed issues with these labels go to tier 0 in kick lists. | Soft ordering | Human/Hive | Ranking | Remove label | `HIVE_ACTIONABLE_PRIORITY_LABELS` (`src/pkg/github/client.go:7184`) |
| `auto-qa`, `auto-qa-finding`, `kind/security`, `kind/regression` | Issues | Classifier | `auto-qa`/`auto-qa-finding` make Simple; `kind/security`/`kind/regression` make Complex. | Soft classification | Hive/human | Classification | Remove label | Classifier tables (`src/pkg/classify/classifier.go:279-303`) |
| `run/spec`, `run/fix` | Issues | Runs triage | Forces spec or direct-fix triage when runs triage is enabled. | Gate when enabled | Human/Hive | Triage | Remove label | `runs.triage.enabled` (`src/pkg/classify/triage.go:1-55`) |
| `runs.triage.spec_labels` / `fix_labels` (v6/edge Spek) | Issues | Spek/runs triage | Configured exact labels route to spec or fix; mark this v6/edge when documenting Spek behavior. | Gate when enabled | Operator/human | Triage | Remove label/config | `runs.triage.spec_labels`, `runs.triage.fix_labels` (`src/pkg/classify/triage.go:35-55`) |
| `tracker`, `meta-tracker`, `tracking`, `epic` (last segment) | Issues | Tracker detector, PR claim rewrite, contributor queue | Marks coordination-only/tracker issues; agents see tracker tags, contributors do not get them. | Soft for agents; hard for contributors | Human/Hive | Enumeration/contributor admission | Remove label or close tracker | Tracker detector (`src/pkg/github/client.go:2095-2161`) |
| `epic` (any case; `governor.claims.never_claim_labels`) | Issues | Issue-claim admission, issue stage derivation | Umbrella issue is never a unit of agent work: every automated claim producer (relay `claim`, start signal, contributor lane) is refused with `never-claim label: <label>`, and a claim or start mark that exists on one never derives `stage/020`/`stage/030` — the epic stays `stage/010-actionable` ([#12999](https://github.com/hivecommons/hive/issues/12999)). | Hard for agent claims | Human | Claim admission, stage derivation | Remove label or set `never_claim_labels: []` | `src/pkg/github/issue_claim_gate.go`, `src/pkg/github/issue_stage_labels.go`, `src/pkg/claims/neverclaim.go` |
| `hive-plan`, `hive-design` | Issues | Planning label sweep | `hive-plan` mints/decomposes an epic; `hive-design` asks architect for design first. Only works when planning-from-label is enabled and ACMM >= 5. | Gate when enabled | Human | Planning sweep | Remove label or process plan/design | `planning.plan_from_label`, `planning.plan_labels`, `planning.design_labels` (`src/pkg/config/planning_config.go:35-56`, `src/pkg/planning/issue.go:431-433`, `src/pkg/planning/issue.go:565-574`) |
| `lgtm` | PRs | Queued auto-merge sweep | Queue label for human/owner merge action; the sweep also requires its normal authorization and skips held/exempt PRs. Adding by hand is not enough if the App approval/authorization is absent. | Permit | Dashboard/merger | Auto-merge sweep | Remove label; head changes can de-queue | `governor.labels.automerge`, default `lgtm` (`src/pkg/config/dashboard_config.go:307`, `src/pkg/config/governor_config.go:403-411`, `src/pkg/config/repo_policy.go:11-16`, `src/pkg/github/automerge/automerge_sweep.go:987-1057`) |
| `lands-with-merge-train` | PRs | Prow Tide, when its query lists the label under `missingLabels`; the train label pass | A merge train will land this PR, so Tide must not merge it alone. It does not hold the PR in the hive ([#27720](https://github.com/hivecommons/hive/issues/27720)). | Hold for Tide only | Hive | Each merge lane pass, and at once when the hive finds a ready PR, an operator approves it, or a person writes Tide's labels on the forge ([#28920](https://github.com/hivecommons/hive/issues/28920)) | Hive removes it when the PR leaves the ready stages, when trains stop serving the base, when the repository's lanes stop, when its wait for a partner runs out and it merges alone, or on an approval that finds it on a base no train lands | Fixed label (`TrainTideHoldLabel` in `src/pkg/github/train_members.go`, `src/pkg/github/automerge/automerge_train_pull_request_hold.go`) |
| `reviewer-passed` | PRs | Reviewer lane/escalation reconciliation, or a farm adjudicator's verdict ([Run an adjudicator](../clanker-hive-agent-roles.md#run-an-adjudicator)) | Marks one reviewer pass/de-escalation; with no `needs-human`, un-escalates. | Workflow | Reviewer lane/Hive | Reviewer/escalation pass | Remove only if intentionally re-reviewing | Fixed label (`src/pkg/escalation/escalation.go:1105-1125`) |
| `reviewer-recommend-close` | PRs | Reviewer lane, or a farm adjudicator's verdict ([Run an adjudicator](../clanker-hive-agent-roles.md#run-an-adjudicator)) | Reviewer recommends closing rather than continuing automated repair. | Workflow | Reviewer lane | Reviewer pass | Human decides/clears | Fixed label (`src/pkg/scheduler/reviewer_lane.go:296-305`) |
| `reviewer-handoff` | PRs | Reviewer lane, or a farm adjudicator's verdict ([Run an adjudicator](../clanker-hive-agent-roles.md#run-an-adjudicator)) | Reviewer handed the PR to a maintainer: the change is fine but only a maintainer can unblock it; the verdict comment's first line is the maintainer's next step. `needs-human` stays; the dashboard reason and the verdict comment both tell the maintainer to remove this label together with `needs-human`. | Workflow | Reviewer lane | Reviewer pass | Human does the step, then a trusted merger's `/hive approve` on a hive-authored PR removes it, lifts a Hive-added `needs-human` and adds `reviewer-passed` ([#13309](https://github.com/hivecommons/hive/issues/13309)); otherwise a person removes it and `needs-human` (left on, a later re-escalation repeats the hand-off reason and the reviewer lane skips the PR) | Fixed label (`src/pkg/scheduler/reviewer_lane.go:59-66`) |
| `review.human_decision_label` | PRs | Human-decision mirror | Mirrors review `requires_human` verdict to an existing repo label. The label itself gates nothing and Hive does not create/remove it; a trusted human's normal GitHub Approve review on the exact head clears `requires_human` across automerge lanes, but not `changes_requested`/`reject`. | Informational | Hive if label exists | Review verdict | Human removes | `review.human_decision_label` (`src/pkg/github/human_decision_label.go:1-36`, `src/pkg/config/review_config.go:244-261`) |
| `needs-rebase` | PRs | Scanner/kick annotation | Fills mergeability annotation in kick data. | Informational | Prow's needs-rebase plugin; the hive never writes it | PR status processing | Prow removes it once the branch merges cleanly | Fixed label (`src/pkg/scheduler/pr_annotations.go:117-144`) |
| `🐝 covered by PR` (formerly `hive/covered-by-pr`; **retired in favour of `stage/040-covered-by-pr`**, see [Stage labels](stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine); the stage reconciler removes it from open items) | Issues | PR-claim label sync and dashboard | Open PR is verified as related; issue remains actionable. For a closing or branch-name claim Hive also links the PR to the issue via GitHub's `addCloseIssueReferences`, so GitHub's own issue list shows the PR icon ([#11888](https://github.com/hivecommons/hive/issues/11888), [#12091](https://github.com/hivecommons/hive/issues/12091)). A dependency bot's branch (a `renovate/` head ref, or a Renovate, Dependabot or mergeraptor author) never makes a branch-name claim, because its trailing number is the version it bumps, so it gets no such link unless its own text closes the issue. A reference claim (`Refs #N`, `Part of #N` — including a branch named after the issue when the body says `Refs #N`) is never linked, because a closing link makes GitHub close the issue when the partial PR merges; if the hive App itself linked such a pair earlier, the next sweep retracts the link with `removeCloseIssueReferences`, while links made by a person are left in place and logged ([#12144](https://github.com/hivecommons/hive/issues/12144)). The dashboard's own `🔗` pill does not depend on the GitHub link. Labels are synced only for actionable issues, so stale labels can remain on held/exempt/filtered issues. | Display-only | Hive | Claim sync after enumeration | Hive removes when actionable issue no longer has open PR evidence, or while its only open PR is never-merge (a draft or `do-not-merge` PR is not a cover, [#25907](https://github.com/hivecommons/hive/issues/25907)) | Fixed label (`src/pkg/github/prclaims.go:1380-1435`) |
| `hive/likely-done` | Issues | PR-claim label sync and dashboard | Merged PR is verified as related while issue remains open; issue remains actionable until GitHub/operator closes or confirms. Requires a closing keyword or branch-name claim: a merged `Refs #N` / `Part of #N` applies `hive/partially-addressed` instead ([#12383](https://github.com/hivecommons/hive/issues/12383)). The claim sync does not apply it to an issue with an open sub-issue (a [decomposed parent](stage-labels.md#decomposed-parents--closed-by-their-children-never-stalled)) and removes one such an issue carries; a contributor's verdict does not apply it there either. | Display-only | Hive | Claim sync after enumeration | Hive removes when actionable evidence no longer says likely done | Fixed label (`src/pkg/github/prclaims.go`) |
| `hive/partially-addressed` | Issues | Close-on-merge sweep, PR-claim label sync and task-list sweep | A merged PR covered only part of the issue ([#11931](https://github.com/hivecommons/hive/issues/11931)): applied instead of `hive/likely-done` when the PR has no closing keyword (`Fixes`/`Closes`/`Resolves #N`) for the issue (a `Refs #N`-only PR leaves the issue open on merge; a body that adds `Closes #N` to a partial `Refs #N` note is refused by every merge lane with `closing-contradiction:#N` until one of the two is dropped, [#15025](https://github.com/hivecommons/hive/issues/15025)), its body carries a remainder/out-of-scope paragraph, or none of the backtick-quoted paths cited in the issue body is among its changed files. No `/fixed` prompt is posted, `hive/likely-done` is suppressed, and the label does not make the issue a tracker: in the simple workflow the rest goes back on offer once per merged pull request, unless a done label asks the owner to close the issue, and in the detailed workflow it is withheld (`partially_addressed`) until a person says what is left (a direction, or the label removed), except on an issue its own workflow closes (`<!-- hive:closes-on-next-run -->`), which waits for that workflow's next run and goes back on offer when it fails; the `<!-- hive:task-list-sweep -->` comment lists the cited paths no merged PR changed as `Not yet touched: ...`. | Display; suppresses likely-done | Hive | Close-on-merge sweep for issues behind a confirmation gate | Hive removes it when a later merged PR fully covers the issue and `hive/likely-done` is applied; humans may remove it | Fixed label (`src/pkg/github/close_on_merge.go`, `src/pkg/github/task_list_sweep.go`) |
| `hive/verified-open` | Issues | Verify-once kick path, PR-claim label sync and close-on-merge, label relay and issue stage sweep | A `hive/likely-done` / already-done claim from a merged PR was checked and the issue is NOT finished ([#11931](https://github.com/hivecommons/hive/issues/11931)): the agent that verified it labels the issue (`src/pkg/scheduler/kickmessage.go` "verify once" instruction) so later kicks say "already verified — implement the rest" and the claim sync never re-applies `hive/likely-done` from the same stale claim (`src/pkg/github/prclaims.go`). Merged-PR evidence, orthogonal to the stage: the issue keeps moving `010 → 020 → 030 → 040` as new work starts. | Suppresses likely-done; kick wording | Agent (verify-once kick) / Hive | Verify-once kick, claim sync, label relay add, issue stage sweep | Human removes when the issue is really done, or close-on-merge closes the issue; a later verified `hive/already-done` removes it, and the issue stage sweep keeps the later of the two verdicts | Fixed label (`src/pkg/github/prclaims.go` `VerifiedOpenLabel`, `src/cmd/hive/verifyonce.go`) |
| `hive/already-done` | Issues | Contributor queue, already-done verdict close path, and dashboard | Contributor already-done verdict/confirmation; default contributor skip label and done band. When the verdict cites a PR that the API verifies as merged on the default branch, Hive labels the issue and runs the normal completed close path; human-filed bugs close too unless `hive: needs-confirmation` or `issues.reporter_confirmation` opted into the reporter gate. A verdict that cites no PR/commit, or whose citation fails verification, is never labelled: Hive comments that the contributor reports it may be resolved and holds it from offers for `hub.contribute_already_done_hold_days`. An issue with an open sub-issue is never labelled or closed on such a verdict either, by the hub or by the relay. The close-terminal workflow is the exception to the hard skip: admission removes this one configured skip label, verifies the connected worker's effective repository close permission, and withholds the item as `close_permission` when that worker cannot close issues. | Conditional contributor skip; dashboard display; conditional close | Hive/contributor flow | Contributor admission, verified verdict settlement, issue close gate | Human removes/reopens or confirms reporter-gated bugs; a later `hive/verified-open` (label relay) removes it, and the issue stage sweep keeps the later of the two verdicts | `hub.contribute_already_done_label`, fixed label (`src/pkg/config/hub_config.go:196-208`, `src/pkg/config/defaults.go:275-289`, `src/pkg/dashboard/contribute_verdict_settle.go`, `src/pkg/github/issue_close.go`) |
| `blocked` | Issues | Contributor queue, dashboard issue bands, un-park sweep | Excluded from agent enumeration, automated claims and contributor offers while an actual blocker it names is open — whether it is, is read from GitHub at every listing and before every claim, not remembered ([#29179](https://github.com/hivecommons/hive/issues/29179)) — and shown in the waiting band; the label alone excludes nothing, whoever put it on, so to keep contributors off an issue use `hold`. A contributor verdict naming an open blocker records a native issue dependency or `<!-- hive:blocked-on pr=owner/repo#N -->` marker ([#15023](https://github.com/hivecommons/hive/issues/15023)). A verdict naming the issue's own parent or child records no dependency or marker and goes to the `needs-human` path. | Hard suppress | Human, or Hive App on a contributor blocked verdict | Contributor admission/dashboard render | Follow the [blocked reference](#blocked): human-applied or re-applied labels are never lifted by the hive, while the block itself ends when the named item closes. Marker-less review-backlog cleanup does not lift contributor-verdict blocks. | `hub.contribute_skip_labels`, dashboard bands (`src/pkg/config/hub_config.go:136-155`, `src/pkg/config/hub_config.go:469-492`, `src/docs/dashboard.md:105-140`) |
| `needs-direction` (retired) | Issues | Issue stage reconciler (migration only) | Retired ([#12683](https://github.com/hivecommons/hive/issues/12683)): nothing writes it. `stage/045-needs-decision` is the single "issue parked for a maintainer ruling" signal (owner decision: `stage/085-needs-decision` is PR-only). An open issue still carrying it is read as parked (same hard suppress, same un-park), the issue stage reconciler adds `stage/045-needs-decision` and then removes the retired label, and the label definition is deleted from the repo once no open item carries it. The scanner's "needs-direction (scanner): …" comment may remain as the explanation text accompanying the 045 transition — no label. | Hard suppress until migrated | — (legacy) | Issue stage reconciler | Migrated to `stage/045-needs-decision` (`src/pkg/github/legacy_decision_labels.go`) | Fixed legacy spelling (`src/pkg/config/issue_filter.go`) |
| `needs-decision` (retired) | Issues, PRs | Issue stage reconciler (migration only); PR lanes read it as a hold modifier until gone | Retired ([#12683](https://github.com/hivecommons/hive/issues/12683)): nothing writes it. The relay's `hive-open-issue --needs-decision` and the configured `project.issue_filter.hard_suppress_labels.needs_decision` / `hub.contribute_needs_decision_label` now default to `stage/045-needs-decision`; a configured legacy spelling (or `stage/085-needs-decision`) is upgraded. Migration as for `needs-direction`. | Hard suppress until migrated | — (legacy) | Issue stage reconciler | Migrated to `stage/045-needs-decision` (`src/pkg/github/legacy_decision_labels.go`) | `hub.contribute_needs_decision_label` (`src/pkg/config/hub_config.go`, `src/pkg/config/issue_filter.go`) |
| `needs-triage`, `discussion`, `question`, `tracking`, `epic` | Issues | Contributor queue | Default contributor skip labels/patterns. `needs-triage` skips only an untrusted or unknown author's issue; one filed by one of this hive's own accounts, or by an author the reporter-trust predicate trusts is not skipped for it alone. | Contributor hard skip | Human/Hive | Contributor admission | Remove label or config | `hub.contribute_skip_labels`, `HIVE_CONTRIBUTE_SKIP_LABELS` (`src/pkg/config/hub_config.go:993`, `src/pkg/config/hub_config.go:483-489`) |
| Contributor allow/deny label filters | Issues | Contributor queue | Hive-wide label filters can run in deny mode (skip if any label matches) or allow mode (offer only if at least one label matches); per-repo filters layer on top and can only narrow offers. Patterns use Hive wildcard/substring matching, not GitHub hold matching. | Contributor hard gate | Operator | Contributor admission | Edit filter mode/list or per-repo filter | `hub.contribute_labels_mode`, `contribute_deny_labels`, `contribute_allow_labels`, `contribute_repo_filters` (`src/pkg/config/hub_config.go:595`, `src/pkg/config/defaults.go:251-305`, `src/pkg/config/contribute_repo_filter.go:9-84`) |
| `1-triage`, `2-discussing`, stage labels | Issues | Dashboard repo-card bands/legend | Stage vocabulary is display-only unless another consumer names the same label. `2-discussing` ships in the default waiting band; `1-triage` is just a visible repo taxonomy label unless configured elsewhere. | Display-only | Human/repo automation | Dashboard render | Remove label or change band config | `dashboard.issue_bands` (`src/docs/dashboard.md:105-140`) |
| `claimed` (**retired → `stage/020-claimed`**), `preempted:<login>`, `hive/claimed-by-human` / `hive/claimed-by-<agent>` (the per-login `hive/claimed-by-<login>` is **retired**, read-only during migration) | Issues | Claims/dashboard | A claim is a comment; the `claimed` label is a mirror Hive keeps in sync. Go claim gates use comments/assignees/ledger, not these labels - except on a forge-only hive, where the relay's `hive/claimed-by-*` label IS the claim record the enumeration reads (bounded by the issue's activity TTL), and except `hive/claimed-by-human` applied by hand by a person with write access, which is that person's claim and holds every agent lane ([#25982](https://github.com/hivecommons/hive/issues/25982)). | Display-only when the hive applies it; a claim when a person applies `hive/claimed-by-human` by hand | Hive/claim flows; a maintainer by hand | Dashboard render; claim gate and stage sweep for the hand-applied label | Cleared by claim flow or human; removing the hand-applied label releases the claim | `governor.claims.*` (`src/docs/dashboard.md:105-140`) |
| `hive/in-progress` (**retired → `stage/020-claimed` / `stage/030-pr-in-progress`**; the claim marker comment below remains the detection signal) | Issues | Agent claim relay, ledger mirror, enumeration sweep and dashboard in-progress band | States that a hive agent (normally the scanner) has started work on a PR for this issue ([#11841](https://github.com/hivecommons/hive/issues/11841)). Applied by `hive-open-issue claim` next to `hive/claimed-by-<agent>` in one label call, together with a bot comment carrying `<!-- hive:claim who=<agent> kind=agent hive=<spoke> at=<RFC3339> until=<at+agent TTL> -->` (the ledger's 🔒 comment carries the same `at=` when `governor.claims` is on). While the marker is live (`until` in the future) every hive scanning the repo withholds the issue from kicks, so two spokes never start the same issue; the `at=` instant is the start timestamp for per-repo SLA spans (`kicked → started → pr_opened`). | Kick withhold while marker live; display | Hive | Claim relay, ledger `OnClaimed`, enumeration sweep | Hive removes when the agent's PR opens (`hive-open-pr --issues`), when the ledger releases the agent claim, or at enumeration once PR evidence exists (`hive/covered-by-pr`, `hive/likely-done`, linked PRs) or the marker lapsed (default 2h `agent_ttl_s`); `governor.claims.label: false` disables it | Fixed label (`src/pkg/github/issue_inprogress.go`, `src/cmd/hive/claimswire.go`) |
| `origin/<source>` (non-lane only) / `agent/<lane>` (agent lanes) | Issues | Every hive issue-create path, GitHub proxy, origin-label reconciler | Marks which hive component created an issue (see [Origin sources](#origin-sources)). Agent filings use exactly one lane/provenance label, `agent/<lane>`; the redundant `origin/<lane>` and bare `<lane>` aliases are stripped. Non-lane hive filers use `origin/selfreport`, `origin/governor`, `origin/dashboard`, `origin/forge`, or `origin/convergence`. Humans get none. No code path uses `origin/*` as a gate. At startup, open items carrying retired reviewer spellings (`from-review`, `origin/review`, `origin/reviewer`) are swapped to `agent/reviewer`, redundant lane-origin labels are removed, and older `hive/selfreport` issues are backfilled with `origin/selfreport`. | Informational | Hive | Issue creation/display; one-time migration at startup (`/data/origin-label-migration-v4.done`) | Remove label | `review.backlog.labels` (default `[agent/reviewer]`; `from-review`, `origin/review`, and `origin/reviewer` accepted and mapped) (`src/crux/config/origin_labels.go`, `src/pkg/github/origin_labels.go`, `src/pkg/github/review_backlog.go`) |
| `hive: churn-triaged` | Issues | Contributor churn guard | Marks churn triage acknowledgement for contributor flow. | Workflow signal | Human/Hive | Contributor/churn checks | Remove label to re-triage | Fixed phrase in contributor flow docs/config (`src/pkg/dashboard/contribute_admission.go:302-338`) |
| `good first issue`, `help wanted`, `bug`, `enhancement` | Issues | Contributor opportunistic ordering | Small ordering boost/visibility in contributor panels; `good first issue`, `help wanted`, and `bug` also appear in default actionable priority labels for human-filed issues. | Soft ordering | Human/Hive | Contributor queue/ranking | Remove label | Contributor/ranking config (`src/pkg/github/client.go:2745-2837`) |
| `good first issue` + `help wanted` (hive-curated, `<!-- hive:gfi -->` comment) | Issues | Contributor advertising | On by default (`good_first_issue.enabled: false` opts out), hive applies both labels to a few qualifying open, unclaimed issues and leaves one welcome comment linking its relay. Not a hold — the issue stays in the hive's queue; a hive agent starting it removes the label and marks the comment superseded. Never in the hard-suppress set. See [good-first-issue.md](../good-first-issue.md). | Soft (advertising) | Hive | Sweep (`src/pkg/gfi`) | Hive agent start, or remove label | `good_first_issue.*` |
| `<!-- hive:first-timer-welcome -->` comment | PRs | Contributor onboarding | On by default (`governor.first_timer_welcome.enabled: false` opts out), hive leaves one welcome comment on the first PR a human first-time contributor opens in a repo, inviting them to run their own hive (profile, leaderboard, trust tiers). Never on bot, `author/clanker`/`author/hive` or draft PRs; once per author per repo. See [good-first-issue.md](../good-first-issue.md#welcoming-first-time-contributors). | None (advertising) | Hive | Sweep (`src/pkg/firsttimer`) | n/a | `governor.first_timer_welcome.*` |
</details>

The task-oriented reference below gives one headed entry per control: the
effect first, then who applies it, when it is checked, how it is released and
its exact configuration. Current controls are grouped by task; retired
spellings are separated at the end. The collapsed matrix above retains v6
implementation details alongside this readable reference.

### Holds and pause controls

#### `hold`, `on-hold`, `hold/review`

**Applies to:** Issues, PRs. **Kind:** Hard hold.

Any label containing a configured hold substring is held; held issues/PRs leave agent kicks, PR merge lanes, and the task-list sweep. Held red PRs still route back to their owning agent for CI repair, with instructions not to remove the hold — except a held PR a person opened, which the fix lanes leave to its author (#29094).

**Dashboard:** open the issue or PR's **⋯** menu and choose **Hold** (and **Release hold** to lift it). The file-level equivalent is the built-in hold label list; a dashboard hold adds the label itself.

**Who applies it:** A person, and in one case the hive itself. The hive never parks work of its own choosing behind `hold` ([#18468](https://github.com/hivecommons/hive/issues/18468)): a `hold` means "do not merge / do not act", and the hive never implements, decomposes, relays or merges a held item. When one of the hive's own gates needs a person it applies [`ready-for-review` or `decision-needed`](#ready-for-review-decision-needed) instead. The one `hold` the hive puts on itself is a wait no open item can settle ([#29179](https://github.com/hivecommons/hive/issues/29179)): the paths that record a worker's blocked report write that hold at once — the contributor relay puts the plain `hold` label and one held-wait note (`<!-- hive:held-wait -->`) on the issue, and the hub's own booking paths (a lane worker's report, and a relay verdict beside its booking, `HoldIssueOnWait`) write the same label, note and recorded wait — while the blocked sweep's move of a `blocked` label the hive applied — one whose newest marker says the item waits on a date, an outside event, an owner's action or a missing file — onto the plain `hold` label with the wait recorded beside the `blocked_wait` hold source stays as the fallback for reports from relays older than that change, so the held row keeps saying what the item waits for and a person releases it by removing the label; a person's `blocked` is never moved, and neither is a maintainer's ops-tracking soak checklist (it keeps the blocked-until-evidence path, [#13311](https://github.com/hivecommons/hive/issues/13311)). Builds before #18468 applied literal `hold` from the level gate, #5117, reporter trust, holdguard, owner-only delegated decisions and SHA-hold; the boot migration swaps those (see below).

**Checked by:** GitHub enumeration, auto-merge sweeps, task-list sweep. **When:** Enumeration and sweeps.

**Release or override.** A person removes the label. Hive does not remove a `hold`; the exceptions are the SHA-hold sweep lifting a `hold` an older build of that sweep applied, once a SHA appears; the hold label the hive itself applied coming off while it answers a maintainer's `/hive hold until #N` ([maintainer commands](../maintainer-commands.md#a-hold-that-ends-by-itself)): the hive swaps its own hold label for `blocked`, which then ends by itself when the named item merges or closes; and the blocked sweep lifting its own wait hold — a `blocked_wait` hold whose recorded wait, a date or an outside event, gave a recheck date, once that date passes, posting the re-triage ask so the issue is staged again, or whose recorded wait is a missing file, once a comment after the marker links a file with that exact name ([#29179](https://github.com/hivecommons/hive/issues/29179)). A hold label a person applied is never touched, and the reply to the command says so; a wait hold a person applied or re-applied is never lifted by the recheck or the file's arrival either — an owner's action, which has neither a date nor a predicate, is lifted only by a person.

**Configuration and implementation.** Built-in `HoldLabels`; dashboard exact hold via `Client.SetHoldLabels` (`src/pkg/github/client.go:5619`, `src/pkg/github/client.go:3351-3406`, `src/pkg/scheduler/policy_overlays.go:210-220`)

#### `hive-pause/<hive-id>`

**Applies to:** Issues, PRs. **Kind:** Hard hold.

Exact, hive-scoped dashboard hold. It is not provenance and intentionally avoids the substring `hold`.

**Who applies it:** Dashboard operator.

**Checked by:** GitHub enumeration, dashboard hold toggle, auto-merge sweeps, task-list sweep. **When:** Enumeration and sweeps.

**Release or override.** Dashboard Release removes labels causing the hold, including this one. The hive itself takes it off, and puts `blocked` on instead, while answering a maintainer's `/hive hold until #N` ([maintainer commands](../maintainer-commands.md#a-hold-that-ends-by-itself)): that hold ends by itself when the named item merges or closes. A hold label that was already on the item for another reason — one a person applied, not the hive's own write — stays, and the reply to the command says so.

**Configuration and implementation.** Canonicalized from hive id (`src/pkg/github/client.go:3371-3380`, `src/pkg/github/client.go:3386-3392`, `src/docs/dashboard.md:80-96`)

#### `ready-for-review`, `decision-needed`

**Applies to:** Issues, PRs. **Kind:** Hard merge gate, applied by the hive.

The labels the hive applies instead of `hold` ([#18468](https://github.com/hivecommons/hive/issues/18468)). Each blocks merges exactly like `hold` (exact-match members of the hold set: `github.IsHiveGateLabel`, read by `HasHoldLabelWith`, the merge-eligibility classifier and the stage engine). `decision-needed` also blocks agent work like `hold`; `ready-for-review` does not: when it is a pull request's only hold label (no person's hold, no park label), the rework lane still offers a worker the fixes a review asks for, because the label stops the merge, not the work (`stageTrackerLevelGateOnly` in `src/pkg/dashboard/stage_tracker_merge_kinds.go`, read by `simpleReworkLaneVerdict` in `src/pkg/dashboard/workflow_simple.go`). Each is created with a GitHub label description saying who acts next:

| Label | Description | Applied by |
|---|---|---|
| `ready-for-review` | Hive's work is done; a maintainer reviews, then removes this label to let it merge. | The ACMM level gate (L3-L5 at the level in force for the PR's repository, hivecommons/hive#28677, and cross-repo outreach at every level). |
| `decision-needed` | Hive is blocked on a human decision; a maintainer decides (see hive's comment). | The #5117 self-authorization gate, the #9665 reporter-trust gate (with `needs-human`), the holdguard re-hold, and an owner-only delegated decision (with `needs-owner`). |

Every gate posts its existing notice comment saying why. Agents cannot add or remove either label through the relay. Neither label stops the hive from answering review feedback: when a person leaves an inline comment, a review (`COMMENTED` or `CHANGES_REQUESTED`) or a comment addressed to the hive on a PR the hive's own agent opened, that agent is kicked to verify the claim and push a signed revision or reply with evidence, whether the PR is a draft, held, or in a repo the hive does not manage ([#19027](https://github.com/hivecommons/hive/issues/19027); `src/cmd/hive/review_feedback_wire.go`, `src/pkg/reviewfeedback/reviewfeedback.go`). A hold means do not merge, not do not respond. When the hive's `hive:feedback-handled` replies cover every point of a person's standing CHANGES_REQUESTED review (its body and each inline comment they left, answered by a handled marker, a hive reply in the thread or a resolved thread, with at least one handled marker), the sweep re-requests that reviewer's review once per (reviewer, head) and posts one short note listing what changed, marked `<!-- hive:review-rerequested reviewer=<login> head=<sha> -->`; the dashboard then shows the PR as **changes addressed, re-approve** rather than a bare needs decision, and an owner can approve the head. The hive never dismisses a human review: it stands until its reviewer approves, asks for changes again, or dismisses it ([#19538](https://github.com/hivecommons/hive/issues/19538); `src/pkg/github/pr_feedback_rerequest.go`). The hive's own replies and handled markers count whichever way GitHub spells its App bot: GraphQL names it without the `[bot]` suffix REST adds (`danathar-atomic-hive`, not `danathar-atomic-hive[bot]`), and an author of type Bot is matched either way, while a person's account spelled like the App's name never is (`src/pkg/github/pr_feedback.go`). A burst of comments is coalesced into one kick after `HIVE_REVIEW_FEEDBACK_DEBOUNCE` (default 3m); comments that arrive while the agent works get their own follow-up kick; each PR is capped at `HIVE_REVIEW_FEEDBACK_WINDOW_CAP` kicks (default 12) per `HIVE_REVIEW_FEEDBACK_WINDOW` (default 24h), the cap posts a needs-human note, and a person's next comment resets it; `HIVE_REVIEW_FEEDBACK_MAX_ITEMS` (default 30) bounds one brief. A kick whose run ends with no push and no reply is routed again after `HIVE_REVIEW_FEEDBACK_RETRY_BACKOFF` (default 1h, doubling), up to `HIVE_REVIEW_FEEDBACK_RETRY_MAX` times (default 2), and then handed to a person in a needs-human note ([#19320](https://github.com/hivecommons/hive/issues/19320)); when the PR already has a commit or a hive comment newer than that feedback, the note says so and asks a person to check whether it is already addressed, rather than claiming no push and no reply (`src/pkg/reviewfeedback/retry.go`). Set `HIVE_REVIEW_FEEDBACK_RESPONSE=off` to disable the sweep. A comment that states a rule or a source of truth for future work is also captured into the hive's knowledge with its provenance, gated on the reviewer's association, and acknowledged on the PR ([#19046](https://github.com/hivecommons/hive/issues/19046); see [review-feedback-rules.md](../review-feedback-rules.md)). Replies inside a review thread (the replies endpoint) are allowed by the proxy only on the hive's own PR and only for the agent that opened it; the agent may delete a hive comment within 15 minutes only on a PR it opened, never anyone else's or one on another agent's PR, and is told never to post test or probe comments. If a reply is refused, the agent stops — enforced, not just instructed: for one hour (`reviewRefusalQuarantineWindow`, a fixed window that covers the rest of the kick that was refused) its other writes to that PR are refused too ([#27102](https://github.com/hivecommons/hive/issues/27102)) — the proxy keeps the drafted reply, and the sweep posts it in a needs-human note for a person to place ([#19096](https://github.com/hivecommons/hive/issues/19096); `src/crux/proxy/review_thread.go`, [GitHub write surface](../github-write-surface.md#review-thread-replies-on-the-hives-own-prs)).

**Migration.** On boot, Hive creates both labels (with their descriptions) in each active repository and swaps a literal `hold` for the matching gate label only when the newest `hold` event is a `labeled` by the Hive App **and** an App-authored gate notice is on the thread (level-hold notice → `ready-for-review`; reporter-trust, #5117, holdguard or owner-only decision notice → `decision-needed`). It adds the gate label before removing `hold` and leaves one `<!-- hive:hold-relabel-18468 -->` comment. A `hold` a person applied (or re-applied) is never touched. Bounded to 50 items per repository per boot (`src/pkg/github/hive_gate_label_migration.go`).

**Configuration and implementation.** `governor.labels.ready_for_review` (default `ready-for-review`), `governor.labels.decision_needed` (default `decision-needed`); blank or `hold` keeps the default (`src/pkg/github/hive_gate_labels.go`).

#### `needs-owner-merge` (human-merge-path rule)

**Applies to:** PRs. **Kind:** Merge-only gate, not a hold.

The label the human-merge-path rule (`auto_merge.human_merge_paths`) applies when a PR touches a path a person must merge, beside its one `<!-- hive-human-merge-path -->` notice. It is the default `auto_merge.human_merge_labels` label, so every merge lane and the merge train skip the PR and the stage routes it to `090-ready-for-human-merge` under the human-merge-path rule; a person may also apply it by hand to mark a breaking change. It is never a hold by default (`HasHoldLabelWith` skips it even when an extra hold label matches it as a substring, such as `owner`; only an operator who lists `needs-owner-merge` itself as a hold label makes it one, and then it holds like `hold`): the PR stays in the actionable list, so CI repair, `FIX-BEFORE-NEW`, the stale-red and missing-check base refreshes, review, and the fix kick for a trusted maintainer's *changes requested* review all keep working. The rule used `hold` before, which froze the fixer (Danathar/goodreads-mcp#466, #469).

**Who applies it:** Hive App (the human-merge-path gate in every merge lane and the merge-request relay, and its boot migration), or a person. Agents cannot add or remove it through the label relay.

**Checked by:** Every merge lane and the merge train (as a human-merge label), the stage engine. The lanes and the relay also refuse the PR on its changed files at every head, label or not.

**Release or override.** A person merges the PR. The stage-label pass removes the hive's own label (App applied it last, its notice is on the PR, nothing else holds the PR) when the current head no longer touches a listed path, qualifies for `auto_merge.human_merge_pin_only`, or carries a trusted merger's approval on a repository in `auto_merge.human_merge_owner_approval` (write-back kind `human_merge_path_release`; see [hive-merge.md](../hive-merge.md)). A label a person put on is never removed.

**Migration.** On boot the gate-label migration also swaps, once, a `hold` the rule applied before for `needs-owner-merge`, but only when the App's notice from the `hold` days is on the PR, every `hold` event on it is the App's, and no other hold source explains it. On a hive without a `hive_id` (where the dashboard and admin MCP holds also write `hold` as the App) the history must be the rule's single, never-removed `hold`. It adds the label before removing `hold` and leaves one `<!-- hive:hold-relabel-human-merge-path -->` comment (write-back kind `human_merge_path_release`); when the PR's current head no longer touches a listed path it lifts the `hold` instead, with the stale lift's notice (a head that already has a lift notice keeps its `hold`, as in the stage lift). A `hold` a person set or touched through GitHub is never changed.

**Configuration and implementation.** The name is fixed (`github.HumanMergePathLabel`); dropping it from `auto_merge.human_merge_labels` only drops the lanes' early skip, never the refusal (`src/pkg/github/human_merge_paths.go`, `src/pkg/github/hive_gate_label_migration.go`).

#### `ready-for-review` from ACMM level gate

**Applies to:** PRs. **Kind:** Hard merge gate.

Agent PRs at L3-L5 get `ready-for-review` (literal `hold` before #18468); `outreach` PRs whose target repo is not one the hive manages (cross-repo outreach) are held at every level, while same-repo outreach PRs follow the level. The watcher, not the policy prompt, applies it from the PR's target repo (`config.AgentOwnsRepo`).

**Who applies it:** Hive App.

**Checked by:** PR-request watcher, self-authored auto-merge release. **When:** PR creation, later self-authored auto-merge release.

**Release or override.** A maintainer reviews and removes `ready-for-review`; a deliberate one-off `release_level_holds` during an ACMM level change removes only `ready-for-review` labels whose latest event was by the App beside a level-hold notice

**Configuration and implementation.** Hive-wide ACMM, which a per-repo `acmm_level` override can only lower (#28676), and agent (`src/pkg/github/pr_request_watcher.go:452-524`, `src/pkg/github/pr_level_hold.go:16-124`)

#### `decision-needed` from #5117 self-authorization

**Applies to:** PRs. **Kind:** Hard merge gate.

A PR whose only rationale is unacknowledged hive-filed issues gets `decision-needed` (literal `hold` before #18468). Acknowledging the issue later does not remove an existing PR hold by itself. At ACMM L6 (Autonomous) in force for the repository, the unset default is off; lower levels default on (#28676).

**Who applies it:** Hive App.

**Checked by:** PR-request watcher and self-authorization release. **When:** PR creation; evaluated only when no level hold applies.

**Release or override.** Acknowledge the issue and remove the PR's `decision-needed`; disabled policy release can remove Hive's own `decision-needed` (never a `hold`). At L6, that release path also clears existing Hive-applied #5117 holds when no explicit config keeps the policy on.

**Configuration and implementation.** `github.self_authorization_hold`, per-repo `project.repo_policies[].self_authorization_hold`, `HIVE_SELF_AUTHORIZATION_HOLD` (`src/pkg/config/load.go:665`, `src/pkg/github/pr_self_authorization.go:14-226`, `src/pkg/github/pr_request_watcher.go:452-524`)

#### `decision-needed` from #9665 reporter trust

**Applies to:** PRs **not authored by the hive**. **Kind:** Hard merge gate.

A PR whose rationale traces to an issue filed by an untrusted reporter gets `decision-needed` (literal `hold` before #18468) at **every** ACMM level, including L6, plus `needs-human` (so it surfaces as waiting on a person, #10773) and a marked notice (`<!-- hive:reporter-trust-hold:9665 -->` + `<!-- hive:reporter-trust-metadata {…} -->`) naming the untrusted reporter and stating that the hold concerns the issue reporter, not the PR author. The rationale is **only the linked issues**: closing-keyword links (`Fixes`/`Closes`/`Resolves`) and the request's declared issues — bare `#N` mentions are not consulted, and a link that resolves to a pull request is skipped rather than judged (hivecommons/hive#15020: `Refs #15009 (closed by #15017)` made the gate judge sibling PR #15017 and attribute a `CONTRIBUTOR` who had merely commented).

A hive-filed issue (`[selfreport]`, app or AI author) counts as trusted. The gate is **skipped entirely for hive-authored PRs** (App bot, `project.ai_author`, `author/hive`): the hive is the author, so the reporter's trust says nothing about whether its own fix may merge; it still applies to contributor PRs and to PRs opened under a shared PAT account. Any one untrusted citation holds. Evaluated even at hold-gated levels, because the notice is what stops promotion to L6 from releasing the label.

**Who applies it:** Hive App.

**Checked by:** PR-request watcher, level-hold release. **When:** PR creation; re-checked by the level-hold release path.

**Release or override.** A human removes `decision-needed` on a contributor PR; Hive never auto-releases it there. On a **hive-authored** PR still wearing a hive-set reporter-trust `decision-needed` (newest event for it labeled by the App bot with the notice at or after it — a person's `hold` is left alone), the stage-label pass releases `decision-needed` (and `needs-human` when the notice says the gate added it), posts one `<!-- hive:reporter-trust-release -->` comment and logs `stage labels: releasing self-imposed reporter-trust hold`.

The pass also records the hold's provenance (`by`, `source`, `reason`, `since`) on the stage store, so the tracker pill reads *Held by hive · reporter trust (issue #N by @X, contributor)* and the stage entry comment names who set the hold and why (a hold is a gate on the PR's real stage, not a stage of its own — [#17327](https://github.com/hivecommons/hive/issues/17327)). `source` is `reporter-trust` or `label`. The human-merge-path rule no longer holds a PR: it applies [`needs-owner-merge`](#needs-owner-merge-human-merge-path-rule), which is not a hold, so a `hold` beside its notice is a person's (a `hold` an older build applied for it is migrated at boot). Holdguard re-holds on a new head SHA.

**Configuration and implementation.** `github.reporter_trust_hold` (nil follows `reporter_trust.enabled`), per-repo `project.repo_policies[].reporter_trust_hold`, `HIVE_REPORTER_TRUST_HOLD` (`src/pkg/github/pr_reporter_trust.go`, `src/pkg/github/pr_level_hold.go`, `src/pkg/github/automerge/reporter_trust_release.go`)

#### `decision-needed` from holdguard

**Applies to:** PRs. **Kind:** Hard merge gate.

If the head SHA changes while held, lifting the hold causes Hive to comment and re-apply `decision-needed` (literal `hold` before #18468); the next human removal is the fresh approval. Exception (#13603): when a human (not a Hive account, not a bot) removed the gate label after the current head arrived on the branch, they reviewed the current head, so the lift clears without a comment or re-hold. The head is accepted only on evidence a contributor cannot forge: the server-stamped `head_ref_force_pushed` timeline event that produced it (dated before the lift), or the hive itself having observed that exact head on the PR while the gate was still on (`observed_held_head_sha` in the holdguard ledger).

Commit committer dates and SHA-keyed `check_suite` / `status` times are never used; a push after the lift, or a head the hive never saw while held, still re-holds.

Only the hive's own mergeability upkeep may merge the base into a held PR without re-holding it (#10437, #14534). A merge-from-base an author agent pushes itself is drift, even when the net patch is unchanged (#20453). The default quality, ci-maintainer and scanner policies therefore tell agents never to merge or rebase the base branch into a PR that carries any hold label (`hold`, `on-hold`, `hold/review`, `do-not-merge/hold`, `hive-pause/...`), `ready-for-review` or `decision-needed`, or that the agent's kick marks `held for human review`, and to leave base-sync to the upkeep. The pr-follow-up route also stops sending its "merge or rebase onto the base" repair event to held PRs, and the held-PR CI-repair marker says not to merge or rebase the base.

**Who applies it:** Hive.

**Checked by:** Holdguard ledger. **When:** Governor holdguard pass.

**Release or override.** Before any re-hold, `enforceHoldGuard` accepts a standing GitHub Approve of the exact current head from a trusted merger (same definition as below) without a drift notice or re-hold (#25725); this check runs ahead of the gate-lift provenance check and falls through to the paths below when reviews are unreadable. Otherwise, either a human removes the re-applied `decision-needed`, or a trusted merger (a non-bot GitHub `User` with at least the `merger` role in `dashboard.authorized_users`, not a Hive account) submits an approval whose standing state is APPROVED on the exact current head after the guard's drift notice (#20451); the pre-re-hold acceptance above needs no notice. The approval path releases only the guard's own re-hold — the latest `decision-needed` labeled event must be the App bot's, matched to the recorded label event (or, for legacy entries, an unedited guard notice within a minute before it) — and rechecks the live head and label just before removal. Other hold labels and merge requirements still apply.

**Configuration and implementation.** Built-in `holdguard.ReHoldLabel` (`src/pkg/holdguard/holdguard.go:79`, `src/pkg/github/hold_guard_approval.go`: `HoldGuardApproved`, `HoldGuardHeadApproval`)

#### `hold` from SHA-hold (before #18468)

**Applies to:** Issues. **Kind:** Hard issue hold.

Since [#18468](https://github.com/hivecommons/hive/issues/18468) the sweep gives every reporter the `needs-sha` label below and never applies `hold`; `needs-sha` itself keeps the issue out of agent work with reporter trust on or off. Before that, human-filed primary-repo `kind/bug` without a 7-40 hex SHA got `hold` and a notice carrying `<!-- hive:sha-hold -->`; once a SHA appears in body/comments, Hive removes `hold` only if the current hold is its own (newest `hold` event labeled by the App bot, paired with an App-authored notice at or after it). A human's hold, a re-hold, or another subsystem's hold stays. Reporters whose author association is trusted (`issue_filter.reporter_trust.trusted_associations`, default OWNER/MEMBER/COLLABORATOR) get the soft `needs-sha` row below instead, and a SHA-hold `hold` already on such an issue is swapped for it (#12002).

The hard-suppress reconcile also lifts this `hold` once a PR referencing the issue merges after it was applied.

**Who applies it:** Hive.

**Checked by:** SHA-hold sweep. **When:** Eval tick SHA sweep; hard-suppress reconcile.

**Release or override.** Add SHA evidence or merge the fix; sweep removes its own `hold`, a human removes any other

**Configuration and implementation.** Primary repo and SHA-hold config (`src/pkg/github/client.go` `EnforceSHAHold`, `src/pkg/github/hard_suppress_reconcile.go`)

#### `needs-sha` from SHA-hold

**Applies to:** Issues. **Kind:** Hard (issue gate; not a PR merge gate).

A primary-repo `kind/bug` filed by an outside reporter without a SHA gets this label plus the `<!-- hive:sha-hold -->` notice. While it is on the issue no agent implements, decomposes or claims it, whatever the reporter-trust setting; the issue shows as filtered in the work list and never reaches the Actionable stage. The sweep removes it once a SHA appears, which releases the issue. Description: "Waiting on the reporter for the commit SHA; hive won't work this until it's added."

**Exempt from the gate** ([#18866](https://github.com/hivecommons/hive/issues/18866)): the gate exists to get a reproducible build out of an outside reporter, so the sweep never applies it to
- an issue authored by the hive's own accounts (`project.ai_author`, `[bot]` logins, the App);
- an issue authored by an owner or maintainer: GitHub author association in `project.issue_filter.reporter_trust.trusted_associations` (default OWNER, MEMBER, COLLABORATOR);
- an issue whose **body** names a concrete repository file path: a repo-relative path under a known top-level directory (`src/`, `pkg/`, `cmd/`, `internal/`, `docs/`, `bin/`, `config/`, `dashboard/`, `examples/`, `systemd/`, `launchd/`, `githooks/`, `.github/`) ending in a known source or config extension (`.go`, `.js`, `.ts`, `.py`, `.sh`, `.yaml`, `.json`, `.md`, ...), such as `src/pkg/github/client.go`. Absolute paths, URLs and bare file names do not count; comments are not scanned. **This signal is self-attested:** the hive only pattern-matches the text and never checks that the path exists, so any outside reporter can skip the SHA gate by writing a path such as `src/pkg/x.go` in the issue body. That is accepted by design in #18866 (a reporter who cites the code is treated as informed), not a hardened check;
- an issue carrying `sha-waived` (below).

An exemption is evaluated on every sweep, so a `needs-sha` that was applied before the issue qualified is removed by the next sweep. Outside reporters whose body has neither a SHA nor such a path are still held.

**Who applies it:** Hive.

**Checked by:** SHA-hold sweep. **When:** Eval tick SHA sweep.

**Release or override.** Post a commit SHA in a comment; or a maintainer waives the requirement (`sha-waived`, next entry); or remove the label by hand (the sweep re-adds it on the next tick unless the issue is waived or exempt).

**Dashboard.** An issue held by `needs-sha` shows the pill *Held: needs commit SHA* on its Activity Monitor row (hover: "Post a commit SHA in the issue, or waive this requirement.") and a *held: post a commit SHA* note on the Open chevron, from the `sha_hold` field of `GET /api/stage-tracker`. A `hold` already shows its own pill.

**Configuration and implementation.** `issues.sha_hold_trusted_label` (default `needs-sha`; `hold` is treated as unset, since the sweep never applies `hold`); `project.issue_filter.reporter_trust.trusted_associations` for the maintainer exemption (`src/pkg/github/client.go` `EnforceSHAHold`, `src/pkg/github/sha_hold_exempt.go`, `src/pkg/dashboard/stage_tracker_sha_hold.go`)

#### `sha-waived` from the SHA-hold override

**Applies to:** Issues. **Kind:** Override (persistent marker).

A maintainer's waiver of the SHA requirement for one issue ([#18866](https://github.com/hivecommons/hive/issues/18866)). While `sha-waived` is on the issue the SHA sweep neither applies nor keeps `needs-sha` (a lingering one is removed on the next sweep), and the issue is eligible for the stage-label pass and agent work like any other. Description: "A maintainer waived the commit-SHA requirement; hive will not hold this issue for a SHA."

**Who applies it:** A person: the Activity Monitor row menu's *Waive SHA requirement* (`POST /api/repos/{owner}/{repo}/items/{number}/sha-waiver`, `{"waived": true}`), or by hand. The dashboard action is gated like releasing a `hold` (the verified owner role, or write/maintain/admin on the repo), removes `needs-sha` at once, and posts one App-authored comment carrying `<!-- hive:sha-waived by=<login> -->`, from which the pill reads *SHA waived by <login>*.

**Checked by:** SHA-hold sweep, enumeration. **When:** Eval tick SHA sweep; enumeration.

**Release or override.** *Restore SHA requirement* in the row menu (or removing the label) re-arms the gate: the next sweep holds the issue again if it still has no SHA and no exemption. The hive never adds or removes `sha-waived` itself.

**Configuration and implementation.** None; the label name is fixed (`src/pkg/github/sha_hold_exempt.go` `SHAWaivedLabel`, `src/pkg/dashboard/api_repo_item_sha_waiver.go`)

### Issue admission and triage

#### GitHub "blocked by" dependency

**Applies to:** Issues. **Kind:** Soft hold.

An open issue whose GitHub dependency list names an open blocker is enumerated with `DependsOn` edges and kept out of the ACTIONABLE ISSUES an agent picks from; the kick names it once in a `Blocked by open dependencies` footer with its blockers. A blocker that is closed resolves the edge; a mutual pair (A↔B) is dropped with a warning so neither hides the other. The blocker list failing to load fails open (issue offered).

**Who applies it:** Human (GitHub UI) or agent via `hive-open-issue --blocked-by` when splitting ordered children.

**Checked by:** GitHub enumeration, kick-list assembly. **When:** Enumeration.

**Release or override.** Close the blocker, or remove the dependency on GitHub

**Configuration and implementation.** None (`src/pkg/github/issue_dependencies.go`, `src/pkg/scheduler/kickmessage.go` `partitionBlockedIssues`/`formatBlockedIssuesNote`)

#### `blocked`

**Applies to:** Issues and PRs. **Kind:** Hard suppress.

The issue waits on an unmerged PR (or another outside blocker): the review backlog files a finding `blocked` when its evidence file exists only on the reviewed PR (absent on the base branch), and `hive-open-issue comment --blocked-on-pr <n>` parks an existing one; both write `<!-- hive:blocked-on pr=owner/repo#N -->`. A `blocked` issue is filtered (reason `blocked on owner/repo#N`), derives `stage/005-excluded` (its reason names the blocker), is refused by every automated claim producer (`blocked: owner/repo#N`) including the contributor relay, and never carries `help wanted` ([#13093](https://github.com/hivecommons/hive/issues/13093)). Whether an issue is blocked is read from GitHub at every listing and before every claim, not remembered ([#29179](https://github.com/hivecommons/hive/issues/29179)): it is while an item it names is open, so it can be worked as soon as that item closes, before the sweep takes the label off; the label alone — like an item that does not exist, or the issue's own parent or child — blocks nothing, whoever put it on. To keep workers off an issue, put it on `hold`. A pass that cannot read what an issue waits for — a transient GitHub failure, or the listing's comment-read budget ending before it — still counts it as blocked and marks the row unread (`blocked_unread` on the row): the reason stays the body's or the bare label, and the stage sync keeps the reason the record held instead of overwriting it with the bare label. A blocker that is an issue rather than a PR is named by the issue form, `<!-- hive:blocked-on issue=owner/repo#N -->`, in the body or a comment or by a native GitHub dependency. For an open issue outside the parent/child relationship, the issue is filtered `blocked on issue owner/repo#N` and stays blocked while that blocker is open (projectbluefin/utah#10 and #855 were lifted, re-triaged and re-verified "still blocked" again and again). A malformed issue marker counts as no marker. One comment (or the body) may carry several markers, of either form: the newest comment that carries any is the one that counts (two exceptions: a contributor relay's own marker, or the hive's own "blocked on this pull request" comment for a PR the report names, posted within ten minutes after its worker's outside-event marker is the same wait retold, and the sweep skips it so the worker's marker and its recheck date survive, [#27305](https://github.com/hivecommons/hive/issues/27305), [#28211](https://github.com/hivecommons/hive/issues/28211); and an outside-event marker in a comment counts only from the hive's own accounts, a trusted author or a known contributor, so a passer-by's recheck date cannot lift a block or override an older marker, [#27558](https://github.com/hivecommons/hive/issues/27558) — a hive that cannot name any of its own accounts reads every author's), and every blocker it names must be settled before `blocked` comes off, with one note naming them all. While any is open only `help wanted` is stripped. When one of them is replaced by a pull request or issue that is still open, one re-target comment carries the markers of every blocker still open, the untouched ones included (projectbluefin/testsuite#1023 was unblocked when the first of its two blocker issues closed). A blocker that is a person's action rather than a PR or issue (a permission to grant, work that lives in another repository) is named by the owner-action form, `<!-- hive:blocked-on kind=owner-action reason="<one line>" -->`, in the body or a comment: since [#29179](https://github.com/hivecommons/hive/issues/29179) a checkable verdict whose reason names no PR or issue is a hold, not a block — the contributor relay writes the plain [`hold`](#holds-and-pause-controls) label and one held-wait note for it directly — so the relay posts the owner-action marker only for the reports that keep the `blocked` path: one asking for one of the hive's own automatic steps, and one standing beside a pull request (a reason naming a managed sibling repository gets the issue form's follow-up marker instead, and a named item needs no relay marker at all). The label's actor cannot tell a relay's deliberate block from a defect (the relay applies it through the same hive identity), so the marker is what the blocked sweep trusts: it keeps the label, only strips `help wanted`, and never lifts it as marker-less; a person lifts it. The issue is filtered `blocked owner-action: <reason>`, and the activity monitor row reads Needs human with the line `needs an owner action: <reason>` (`blocked_owner_reason` on the row) instead of Actionable. The row is the owner's turn (`blocked_owner_action`), sits in the Your turn list, and its popover offers the person's own moves (Refresh from GitHub, close, hold) and **Let hive decide**, which answers with the step the issue waits for and never un-parks it: an agent cannot take that step. One class of owner-action reason is not the owner's at all ([#27719](https://github.com/hivecommons/hive/issues/27719)): a report whose content is "X needs doing and I may not do it", where X is one of the hive's own automatic steps — re-running a failed, cancelled or timed-out job, updating the head from its base, opening the pull request for a branch a worker pushed, re-offering the issue to a worker that has the permission — is not a block and not an owner action. The blocked sweep reads the step from the reason (or from the `<!-- hive:request step=rerun-ci|rebase|open-pr-from-branch|redispatch branch=<branch> -->` marker a worker may leave on the first line of its comment), where a close-only redispatch may add `permission=close-issue`; `branch=<branch>` belongs to `open-pr-from-branch`. It takes the step on the issue's covering pull request (bounded: GitHub's own run_attempt caps re-runs, update-branch refuses an up-to-date branch, and a run waiting for a maintainer's approval is never approved, so an untrusted author's held first run stays the early outside-contributor ask), lifts `blocked` with one note recording what was done, and puts the issue back in the queue. A close-only redispatch uses the same verified repository-permission gate as every other terminal-close dispatch, so the queue does not offer it to a worker who cannot close issues. The step must be the whole ask, and a marker answers only the block it was left for. The covering pull request must close the issue (a mention is not enough) and come from a trusted author or a known contributor; `open-pr-from-branch` needs an unprotected branch whose name carries the issue number and that only the asking account pushed, within the last day. Only what a person must physically do or decide — a secret, a certificate, a real call, a submission to an outside service — keeps the owner-action block. A blocker that is an event nobody in the project can bring about (a first outside usage report, an upstream change, a date) is named by the outside-event form, `<!-- hive:blocked-on kind=outside-event reason="<one line>" recheck="<RFC3339>" -->`, in the body or a comment (the `recheck` attribute is optional; the contributor relay leaves the agent's own marker in place instead of posting an owner-action one, [#26504](https://github.com/hivecommons/hive/issues/26504) — a relay predating that change still posts one, which the ten-minute exception above covers): the issue is filtered `blocked outside-event: <reason>`, is never offered to agents and is nobody's turn — not Needs human, so it stays out of the maintainer inbox — and the activity monitor row and the tracker caption read `Waiting on an outside event: <reason>` (`blocked_outside_reason` on the row). The blocked sweep looks at such a wait again at the latest `hub.blocked_recheck` (default 72 hours) after the comment that reported it or after the last look, also when the marker gives a later date or none — except when the marker is in the issue's description, or its comment was authored by an owner or carries a `not before` reason ([#29179](https://github.com/hivecommons/hive/issues/29179)); the note then asks the next worker to gather the evidence. The blocked sweep re-triages it once the recheck date passes (a `<!-- hive:recheck-after <RFC3339> -->` marker counts too) — a wait still behind `blocked` is lifted with the deadline note so the next enumeration stages it again, and a wait the sweep moved onto `hold` (see the move below) is released by the recheck lifting the hive's own hold; a marker in the issue's description with no date, or any marker with no date when `hub.blocked_recheck` is `off`, is lifted by a person. A blocker that is data rather than a decision (a file a person must attach, such as a scorecard) is named by the artifact form, `<!-- hive:blocked-on artifact=<file name> -->`, in the body or a comment; a relayed comment carrying it parks the issue `blocked` ([#22011](https://github.com/hivecommons/hive/issues/22011)). The issue is filtered `blocked waiting-on artifact: <file name>` and waits quietly: it is not Needs human, stays out of the decision queue, and the relay refuses an agent's `needs-human` on it while the file is missing. A missing file is a hold, not a block ([#29179](https://github.com/hivecommons/hive/issues/29179)): the blocked sweep moves a hive-applied one once onto `hold` with the file's name recorded (see the move below), and the hive lifts its own hold by itself once a comment after the marker links a file with that exact name (an attachment or release asset URL ending in it) — a block that was still `blocked` when the link arrived lifts directly. A `needs-human` a person applied is never touched.
Close-only work on the ordinary contributor path is server-verified before dispatch: verified-done labels and an explicit close direction require the connected login's effective repository permission, and standby and role-work claims apply the same gate.
If every recent check failed that gate, the Activity Monitor changes the terminal-close row to `Awaiting a close-capable worker`; the generic queue never loops it through permission-less workers.

When a blocked filing folds into an already-open twin, the twin's own state governs: `blocked` is not applied to it, because the folded body (and its marker) is discarded and the twin's earlier evidence stands on its own; the blocked sweep also lifts a hive-applied `blocked` that has no marker, no deadline and no ops-tracking marker on a review-backlog item, leaving a human-applied one alone ([#13364](https://github.com/hivecommons/hive/issues/13364)). A hive-applied marker-less `blocked` on an issue whose GitHub "blocked by" issues have all closed, at least one of them after the label went on, is lifted with a note that names them ([#26779](https://github.com/hivecommons/hive/issues/26779)). When a contributor relay's verdict named an open issue or PR and the write-back gate refused to record it (an issue a person filed, without the opt-in label), the sweep records it if it is still open, readable and outside the issue's own parent/child relationship. If recording fails or a restart loses the remembered blocker, the sweep asks a person. Any other hive-applied marker-less `blocked` without a recorded blocker becomes a `needs-human` ask, with one note naming the two ways out: name the dependency, or remove `needs-human` to re-queue it. A verdict with no reason at all is not blocked: the hub books it idle and releases the label. With no blocked-on marker, a body deadline `<!-- hive:recheck-after <RFC3339> -->` files it `blocked until <RFC3339>` and the activity monitor's blocked chip reads `re-check at <t>` ([#13310](https://github.com/hivecommons/hive/issues/13310)). A block that waits on a date, an outside event or an owner's action is moved once by the sweep onto the plain `hold` label with its reason recorded — since [#29179](https://github.com/hivecommons/hive/issues/29179) the paths that record a blocked report write that hold at once (the relay's label and held-wait note, the hub's `HoldIssueOnWait` beside the booking), so the sweep's move is the fallback for reports from relays older than that change — the held row keeps saying what it waits for, an owner action shows in Your turn with the exact action, and the hive lifts its own hold again on the wait's recheck date so the issue is re-triaged; a person's hold is never lifted, and a maintainer's ops-tracking soak checklist is never moved: it keeps today's blocked-until-evidence path ([#13311](https://github.com/hivecommons/hive/issues/13311)) ([#29179](https://github.com/hivecommons/hive/issues/29179)).

**The repair works on old and unlabelled issues.** Turning a marker-less hive `blocked` into a `needs-human` ask goes through the write-back gate as its own kind, `blocked_repair`. Two of the gate's usual checks do not apply to it, because the hive applied the label being repaired and so has already written to the issue:

- the backfill guard: the repair runs on an issue created before the hive first saw, or could first write to, the repository, even with `writeback.unsolicited.backfill` off;
- the review opt-in label: the repair runs on an issue that does not carry it.

The sweep checks who applied the label (the actor of the newest `labeled` event) before it asks the gate, so a person's `blocked` never gets this treatment. Everything else still holds the repair: a paused repository, `writeback.per_repo` mode `off`, `issues-only` or `labels-only` (the repair posts a note, so it is not a label-only write), a repository outside `project.repos`, `own_only` if an operator sets it, and the kind's minimum level (`writeback.kinds.blocked_repair.min_level`, default 1; an unset `acmm_level` refuses). The burst hold applies as well, so a repository with several such issues gets them over a few sweeps. A held repair is logged once per issue and reason (`blocked sweep: needs-human ask held by writeback gate`) and again when the reason changes, not on every sweep.

With the marker (in the body, or in a comment, which the live blocked read reads at every listing and before every claim), the band signal reads `waiting on #N (clears itself)` (`owner/repo#N` for a PR in another repository) instead of `the label records no reason`, the un-park sweep posts no *What to reply* notice while the PR is open and `blocked` is the only park label (an earlier notice is edited to read **No action needed**, [#23073](https://github.com/hivecommons/hive/issues/23073)); the issue also carries [`hive/waiting-on-pr`](#hivewaiting-on-pr) so GitHub's issue list says the same, [#23076](https://github.com/hivecommons/hive/issues/23076)), the activity monitor's pill reads `blocked on #N`, links the PR and carries its cached state (`blocked_on_pr` in `/api/stage-tracker`), and the hive's own removal of the label re-reads the issue live rather than waiting for the next enumeration ([#14952](https://github.com/hivecommons/hive/issues/14952)). With the issue form, the blocker joins `blocked_on` instead and the caption reads `Blocked on issue #N — lifts when it closes` ([#16852](https://github.com/hivecommons/hive/issues/16852)). It is also always skipped by contributor admission and shown in the default waiting band.

**On a pull request: `Depends-on:` holds the merge.** A PR body's `Depends-on: #N` or `Depends-on: owner/repo#N` lines (the same lines the dashboard's critical path reads) say the PR must land after another one, for example a change whose tests need a pull request in another repository. The blocked sweep (every 5 minutes, over the configured repositories) puts `blocked` on an open, non-draft PR whose `Depends-on:` names at least one open pull request, and posts one `<!-- hive:blocked-on pr=owner/repo#N -->` comment per open target (the same marker and writer a relay's blocked verdict uses). Every merge lane refuses a `blocked` PR with `label:blocked`: the self-authored and trusted-bot lane, the trusted-author lane, the contributor lane (whatever `exclude_labels` says), the queued merge-request lane, the merge train, the native merge queue (the App's own entry is withdrawn), the dashboard's merge verdict and its human-merge shortcuts. Like a hold it is a gate, not a stage: the PR's stage is its head's progress and the route carries `blocked on owner/repo#N`; the activity monitor row names the target (`blocked_on_pr`, caption `Blocked on PR #N — lifts when it merges`). A target that is an issue, a closed PR, or a PR the App cannot read places nothing (an unreadable one is logged once). The sweep never places over a person's `blocked`, never lifts one, and never puts its own back after a person removed it, until the body names an open pull request it has not marked yet. It lifts its own `blocked`, with one `<!-- hive:unblocked -->` note, once every marked pull request has merged or closed (the note says when one closed without merging) or is no longer listed under `Depends-on:`. `/hive hold until #N` on a pull request puts the same label and markers on without a `Depends-on:` line, and is lifted the same way ([maintainer commands](../maintainer-commands.md#a-hold-that-ends-by-itself)); the hive's reply to the command opens with the `<!-- hive:hold-until -->` marker beside one blocked-on marker per named item, and the sweep reads the wait back from that reply alone. Both writes go through the write-back gate (`gate_comment`), and the sweep needs the App bot login to tell its label from a person's. Stacked PRs (a base branch that is another open PR's) are not handled.

**Wait for a published build after merge.** If the dependent PR needs an artifact that ships from its dependency's base branch, set the exact workflow names (not job or check names) in `hive.yaml` under the repository **containing the dependent PR**:

```yaml
repos:
  appbox:
    dependencies:
      wait_for_base_checks: ["build-appbox"]
```

For each merged dependency, including one in another repository, Hive checks the latest `push` run of each named workflow on **that dependency's merge commit and base branch**. A successful PR check or a green build on a different commit does not count. Running builds keep the hold quietly; an unsuccessful completed run is identified in the existing marker comment. A named workflow with no push run on that commit at all (path filters skipped it, it was renamed, or its run history expired) is named in the same marker comment, so a hold that will not lift by itself is visible; the note goes once the run appears. Drop the workflow from the list or remove `blocked` to release such a hold. The App needs Actions read access to the dependency repository: if it cannot verify success it keeps the hold. Once every required run has completed with `success`, the lift note names the runs. Omit the list or set it to `[]` for the usual merge-only behavior. View the effective lists in **Settings → Repos** or admin MCP `settings_read` (section `governor`, field `repoWaitForBaseChecks`).

**On a pull request: `Carries:` marks a stack.** A stack PR carries several open constituent PRs so they land through the merge queue together. Its body names them with `Carries: #N, #M` or `Stack: #N` lines (same repository only; `owner/repo#N` and pull request URLs count when they name the stack's own repository). The rest of the line must be only references and separators (commas, semicolons, `and`), so prose such as `Stack: Go + React (see #123)` carries nothing. A stack is believed only from a non-draft PR whose head branch is in the repository itself (not a fork) and whose author the hive trusts: one of its own accounts, or an author the `reporter_trust` predicate trusts (the same rule that decides whether an issue author is trusted; another App or bot only by `reporter_trust.trusted_logins`). A stack from anyone else carries only PRs opened by the same login, so nobody can sideline someone else's PR by naming it. While the stack PR is open, the enumeration sidelines each constituent it carries into the `carried` work bucket ("Carried in #N"; held constituents read "Held; Carried in #N") instead of the actionable list or the held-repair list, so no fix-pr dispatch and no CI repair acts on it (no issue role's role-work lane, the scanner's included, offers it as rework or grants a claim on it), and the shared-CI rerun sweep skips it: its code is built and tested in the stack. The automerge lanes refuse a carried PR too. The Overview counts carried PRs as `carried PRs`. A PR never carries itself, two PRs that name each other cancel out, and when several open stacks name the same PR the lowest-numbered one is shown. The constituent returns to its normal place on the next enumeration once the stack PR closes or drops it from the line. A webhook re-read between enumerations cannot see the stack's body, so it keeps the carried placement the last enumeration recorded ([#22615](https://github.com/hivecommons/hive/issues/22615)). Detection by head-SHA containment, native stacks and `governor.stacked_prs.on_stack_merged` are described in [Stacked PRs](../stacked-prs.md).

**The consolidator's inbound half extends the recognition beyond the body lines.** Each enumeration also recognizes carries no `Carries:` line declares (hivecommons/hive#22620, `src/pkg/github/workbundle_stack.go`; the setting is `consolidator.stack_prs.enabled`, default on) and exposes one predicate, `Client.StackCarriedIn(repo, number)`, beside the work bucket for the skip rules and the runner-shutdown CI re-run to read. Two signals are added, both under the same trust rule the body lines use (a trusted stack, or a stack carrying its own author's PRs): the stack PR's head contains the constituent's head SHA, read once per stack head through the compare API over the default branch, cached and bounded per sweep - this needs no convention at all, so a merge-assembly stack is recognized by git fact; and the `Depends-on:` lines read in reverse, a stack PR's own `Depends-on:` naming the PRs below it, so each same-repo open PR it lists is a constituent. A carry the body lines declare always wins over one only containment found; among containment-discovered carriers, one that is not itself carried is named before a mid-chain PR. A closed or merged stack carries nothing either way, so when the stack lands or is abandoned the next enumeration simply returns every constituent to its normal handling.

**A replaced dependency is followed to its successor.** A maintainer sometimes re-does a contributor's pull request on another branch: the original closes without merging and the new one carries the work. Releasing the hold at that moment would let the dependent PR merge before its real prerequisite, so the sweep looks for a successor first.

- **On a pull request.** When a marked `Depends-on:` target closed *without merging* and a trusted statement names a pull request that is still open, the PR stays `blocked`. The sweep posts one comment carrying the successor's `<!-- hive:blocked-on pr=owner/repo#B -->` marker, a `<!-- hive:depends-on-successor pr=owner/repo#B replaces=owner/repo#A -->` marker and a short note asking for the `Depends-on:` line to be updated when convenient. It never edits the PR body. On later passes the successor holds like a listed target, with no extra lookups: the sweep reads the second marker with the PR's comments, and only from a comment the hive itself posted. The successor holds while the target it replaces is listed and still closed unmerged, so it stops holding when that target is dropped from the body, and when that target is reopened or merges after all. When the successor merges, the lift note names both. A merged target releases as before, and so does a closed target with no open successor (the note still says it closed without merging).
- **On an issue.** When the issue a `<!-- hive:blocked-on issue=owner/repo#N -->` marker names is closed, the sweep unblocks as before unless that issue was replaced by one that is still open: GitHub closed it as a duplicate (the canonical issue, which may be in another repository, is read from GraphQL `Issue.duplicateOf`), or a trusted statement says "Superseded by #N". The block then stays and one comment re-targets it: `<!-- hive:blocked-on issue=owner/repo#B -->` with `Re-targeted: blocker … is a duplicate of …` or `… was replaced by …`. When the marker names the issue's own parent or child, the sweep can lift the label while the named issue is still open and posts an unblocked note naming it as unable to hold the issue back. The note goes through the write-back gate (`gate_comment`); where the policy does not let the hive comment on the issue, it is unblocked as before. A transferred blocker is not closed: GitHub redirects its old URL, and the block follows the issue's state in its new repository.
- **Who may declare a successor.** For these two paths a "Superseded by #N" line counts only in the closed item's own body, in a comment by the hive (which is also where an adoption marker comes from), in a comment by the closed item's author, or in a comment whose author association is `OWNER`, `MEMBER` or `COLLABORATOR`. Anyone else's line is ignored and the hold is released as before. GitHub's duplicate closure needs triage rights and is trusted as it is. This is stricter than the older path, an issue blocked on a *pull request*, which still accepts "Superseded by #N" from any commenter: there the line only moves an issue's block, here it can keep a pull request from merging.
- **Other wordings.** "Replaced by #N" and "Closing (this) in favour of #N" at the start of a line name a successor too, on every path, but only from the people and accounts above.
- **Limits.** The number in "Superseded by #N" is read in the closed item's own repository. A chain (A replaced by B, B replaced by C) is followed for at most three replacements per lookup. The sweep can only follow a successor that is already declared when it sees the blocker closed: if the blocker is closed first and the "Superseded by" line is written after the next sweep pass, the hold has already been released, as before. A lookup can delay a release, never prevent it: a read GitHub definitely refuses (not found, no access) means "no successor" and the hold is released at once, as before; a read that fails for a reason that may pass (a rate limit, a server error, the network) keeps the hold while the next passes look again, for at most one hour from the first failure, after which the sweep logs `successor lookup for a closed blocker kept failing for 1h0m0s; releasing as before` once and releases as before. The one-hour record is kept in memory, so a restart starts it again.

**Who applies it:** Hive (reserved for agents; relay only).

**Checked by:** Enumeration, stage derivation, claim gate, review backlog, blocked sweep. **When:** Review backlog filing; blocked-on comment relay.

**Release or override.** The blocked sweep after each stage-label sync removes it, with one `<!-- hive:unblocked -->` note (none when the review-backlog reconciler already noted the lift for the same PR; "waiting for a maintainer to admit it" on an issue `project.issue_filter` does not admit), once the tracked PR is merged or closed or the tracked issue (`issue=`) is closed (a blocker replaced by one that is still open moves the block there instead, see above), when the tracked issue is the blocked issue's own parent or child, or once a recheck-after deadline passes (`deadline <t> passed; re-triaging`) unless the body also carries `<!-- hive:ops-tracking -->`. An ops-tracking issue on the hive's own project keeps `blocked` once its deadline passes and instead gets soak triage: the hub's `/api/hub/hives` (or, with no hub, the spoke's own `/api/version`) is probed for every `stable`-channel hive (fresh heartbeat, no restart loop, running the candidate `sha256:` digest or `v5 <short-sha>` named in the body), ONE `<!-- hive:recheck-evidence at=<RFC3339> -->` comment is posted, only the checklist lines that evidence proves are ticked, and `<!-- hive:recheck-done -->` is appended to the body so the sweep does not repeat ([#13311](https://github.com/hivecommons/hive/issues/13311)); a human may remove it at any time.

The hard-suppress reconcile (#12002) no longer touches `blocked`; it lifts the hive's own SHA `hold` only.

**Configuration and implementation.** Fixed label (`src/pkg/github/issue_blocked.go`, `src/pkg/github/pr_blocked_depends_on.go`, `src/pkg/github/blocked_successor.go`, `src/pkg/github/issue_recheck_soak.go`, `src/pkg/github/issue_stage_labels.go`, `src/pkg/github/issue_claim_gate.go`); contributor/dashboard controls: `hub.contribute_skip_labels`, dashboard bands (`src/pkg/config/hub_config.go:187-193`, `src/docs/dashboard.md:105-140`)

#### `hive/waiting-on-pr`

**Applies to:** Issues. **Kind:** Display-only.

`blocked` alone does not say whether anyone must act. A block whose `<!-- hive:blocked-on pr=owner/repo#N -->` marker names an open pull request clears itself: the blocked sweep removes `blocked` when that PR merges or closes. Every other block (an issue blocker, an owner action, an awaited artifact, an outside event, a marker-less label with no closed native blocker) waits on a person or on nobody. This label tells the two apart on GitHub's own issue list, so a maintainer reading `blocked` there knows to leave the issue alone ([#23076](https://github.com/hivecommons/hive/issues/23076)); the un-park sweep's **No action needed** notice ([#23073](https://github.com/hivecommons/hive/issues/23073)) says the same on the issue itself.

The blocked sweep puts it on an open issue when all of these hold:

- `blocked` is the only park label on the issue (no `needs-human`, `stage/045-needs-decision` or a retired decision label beside it);
- the newest comment carrying a `hive:blocked-on` marker (or the body, when no comment has one) names exactly one pull request, and nothing else;
- that pull request is still open (a closed one replaced by an open successor counts once the re-target comment names the successor);
- no owner-action, outside-event or artifact marker names another wait beside it.

It takes the label off when any of these stops holding, including when it lifts `blocked` itself. A pass that could not tell (it did not reach the issue's comments within its per-pass comment budget, or a lookup failed) leaves the label as it is. The un-park sweep removes the label from an issue that no longer carries `blocked`, for example after a person removed `blocked` by hand, and every un-park that lifts the park labels (a maintainer's `/hive approve` or `/hive decision`, an operator's decision from the dashboard) removes it with them. The label suppresses nothing: `blocked` still keeps the issue out of enumeration, claims and contributor offers.

The hive creates the label (colour `c2e0c6`) the first time it needs it on a repository. Each add and removal goes through the write-back gate as a `stage_label` write, so it is written on hive-authored issues at any ACMM level, and on other issues where the stage-label policy allows it (the review opt-in label at L5 and above, or `full` write-back mode); a paused repository or write-back mode `off` or `issues-only` gets no change. When the hive creates `blocked` itself, the description now points at this label: `Waiting on another issue or PR. With hive/waiting-on-pr it clears itself; without it, see the issue.` An existing `blocked` label keeps its description; change it with `gh label edit blocked --description "<new text>"`, or in the repository's label-sync configuration where one manages it.

**Who applies it:** Hive.

**Checked by:** Blocked sweep, un-park sweep, GitHub issue list. **When:** Every blocked-sweep pass.

**Release or override.** Hive removes it as described above. A person may remove it; the next blocked-sweep pass puts it back while the issue still waits on one open PR alone.

**Configuration and implementation.** Fixed label (`src/pkg/github/issue_blocked_waiting_label.go`, `src/pkg/github/issue_blocked.go`, `src/pkg/github/issue_unpark_command.go`, `src/pkg/github/labels.go`)

#### `needs-human`

**Applies to:** Issues. **Kind:** Hard suppress.

Issue is filtered, not held: no agent kick or contributor offer; task-list sweep adds it only when a merged PR carries the explicit `Refs #N (needs-human: <reason>)` marker (never on a held issue; remainder prose yields `hive/handoff` instead, [#12002](https://github.com/hivecommons/hive/issues/12002)), and the claim escalation gate adds it instead of a third no-progress claim by the same agent (`governor.claims.escalate_after_claims`, [#10527](https://github.com/hivecommons/hive/issues/10527)). The un-park sweep keeps a "What to reply" comment on every parked issue listing the commands.

See [Maintainer commands](../maintainer-commands.md).

**Who applies it:** Hive or human.

**Checked by:** Enumeration, task-list sweep, claim escalation gate and un-park sweep. **When:** Enumeration/task-list sweep/kick building.

**Release or override.** A person can remove the label directly. On the ordinary issue un-park path, an eligible maintainer's `/hive approve` / `/hive decision <text>` clears `needs-human` **regardless of who applied it**, including a person or an unknown actor (`stageengine.DecisionLiftsNeedsHuman`). The command is the human answer the label requested. It also removes `stage/045-needs-decision` and retired park spellings (including an issue's pre-045 `stage/085-needs-decision`), adds `approved-direction`, and lets the engine derive 010 when no other gate remains.

The maintainer must have write, maintain or admin repository permission. The label timeline attributes the reply; it does not veto an otherwise eligible command. Leaving `needs-human` behind would re-derive 045 and undo the un-park ([#13075](https://github.com/hivecommons/hive/issues/13075), seen on [#12984](https://github.com/hivecommons/hive/issues/12984)). Earlier provenance-sensitive descriptions ([#12680](https://github.com/hivecommons/hive/issues/12680), [#12681](https://github.com/hivecommons/hive/issues/12681)) do not describe this current command rule.

**Keep or add `hold` if work must stay stopped after the decision.** These commands never remove it. Label-driven repositories use their separate configured approval/lifecycle policy: `unparkLabelDrivenCommand` removes only Hive-applied park labels, including `needs-human`; ordinary un-park commands do not bypass that route's ownership rules.

Agents may ADD it through the relay `label` command when an owner's direction reserves the work for people (then `/unclaim`); they may never remove it (`src/pkg/github/issue_unpark_command.go`, `src/pkg/github/issue_request_label.go`)

**Configuration and implementation.** Fixed label (`src/pkg/github/client.go:1798-1803`, `src/pkg/github/task_list_sweep.go:611-641`, `src/pkg/github/task_list_sweep.go:874-880`, `src/cmd/hive/claimescalation.go`)

#### `needs-spec` from the clarity gate

**Applies to:** Issues. **Kind:** Hard suppress.

With the gate on (default off), a human-filed, unclaimed issue whose clarity score (goal, acceptance criteria, scope, detail, open choices) is under `runs.triage.clarity_gate.threshold` gets one `<!-- hive:clarity-gate -->` comment with concise questions for its author and the `needs-spec` hard-suppress label instead of a claim; it derives `stage/045-needs-decision` and leaves the agent queue ([#13577](https://github.com/hivecommons/hive/issues/13577)).

**Who applies it:** Hive.

**Checked by:** Scheduler kick assembly (`runs.triage.clarity_gate`). **When:** Before kicks are built.

**Release or override.** The issue author, or a non-hive commenter with write/maintain/admin, replies after the marker and the resume sweep removes the hive's own `needs-spec` and records the un-park so the issue re-derives `stage/010-actionable` ([#13588](https://github.com/hivecommons/hive/issues/13588)); a `needs-spec` a person added is never lifted by the sweep. Or remove `needs-spec` by hand. The marker keeps the gate from asking again

**Configuration and implementation.** `runs.triage.clarity_gate` (`src/pkg/scheduler/clarity_gate.go`, `src/pkg/classify/clarity.go`, `src/pkg/github/clarity_gate_resume.go`)

#### `<!-- spek:publish … -->` body marker (Spek publish hand-off)

**Applies to:** Issues (GitHub, Jira, Linear bodies). **Kind:** Routing signal; never a hold.

Spek writes `<!-- spek:publish name=<name> artifact_id=<id> target=<t> [task=<id>] [rfc=<url>] -->` into every RFC and child issue it publishes ([spektacular#114](https://github.com/hivecommons/spektacular/issues/114)). A marker **with** `task=` is a child: `runs.triage` keeps it on the direct-fix path (never a new `spec` run; `run/spec` still overrides), the clarity gate does not score it, and its kick line carries `specified by Spek: RFC <url> (spek <name>, artifact <id>, task <id>)` plus the `Fixes #<n>` instruction. A marker **without** `task=` is the RFC itself: treated like `epic` for `governor.claims.never_claim_labels` — every automated claim producer refuses it with `never-claim label: spek:publish`, a stray claim is never staged 020/030 and `IsTrackerIssue` flags it — even when the repo has no `epic` label. A malformed marker is no marker; `rfc=` is dropped unless it is an http(s) URL.

**Who applies it:** Spek (`spektacular publish`).

**Checked by:** `pkg/spekmarker`; scheduler triage / clarity gate / kick assembly; the claim gate and stage derivation. **When:** Before kicks are built and on every claim.

**Release or override.** Remove the marker from the body; `run/spec` sends a child into a spec run regardless.

**Configuration and implementation.** None (`src/pkg/spekmarker/marker.go`, `src/pkg/classify/triage.go`, `src/pkg/scheduler/clarity_gate.go`, `src/pkg/scheduler/kickmessage.go`, `src/pkg/claims/neverclaim.go`, `src/pkg/github/issue_claim_gate.go`)

#### `stage/017-possible-existing` from the prior-art gate

**Applies to:** Issues. **Kind:** Hard suppress.

With the gate on (default on), an unclaimed feature / RFC / epic issue whose key terms match an existing knowledge bead, setting, merged PR, closed issue, doc or code identifier at `runs.triage.prior_art.threshold` (default 70) gets one `<!-- hive:prior-art-gate -->` comment quoting the findings and the `stage/017-possible-existing` label instead of a claim; hive-filed issues get a `<!-- hive:prior-art-findings -->` note and are never parked ([#13575](https://github.com/hivecommons/hive/issues/13575)).

**Who applies it:** Hive.

**Checked by:** Scheduler kick assembly (`runs.triage.prior_art`). **When:** Before kicks are built.

**Release or override.** The author or a write+ commenter replies `/hive decision proceed — <gap>` (label lifted, a *Scope vs existing* section appended to the body, re-derives 010) or `/hive decision exists` (closed `not_planned` with `already-exists`); a plain reply lifts the label too. A clanker-filed park with no reply is closed `already-exists` after `runs.triage.prior_art.bot_close_ttl` (default 72h); reopen to continue. A 017 a person added is never lifted by the sweep

**Configuration and implementation.** `runs.triage.prior_art` (`src/pkg/priorart`, `src/pkg/scheduler/prior_art_gate.go`, `src/pkg/github/prior_art_gate_resume.go`)

#### `hive/handoff`

**Applies to:** Issues. **Kind:** Informational.

Soft hand-off marker. When a merged PR's `Refs #N` remainder section says in prose that the rest needs a person or another lane ("needs a human", "fix lane", "quality lane", "production change", …) without the explicit `needs-human:` marker, the sweep adds this label and notes "handed off to the next lane" in its remainder comment instead of parking the issue. It is not a hold, suppress, or enumeration filter: the issue stays actionable, so the next lane can still claim it ([#12002](https://github.com/hivecommons/hive/issues/12002)).

Not added when the same sweep is applying `needs-human`.

**Who applies it:** Hive (task-list sweep).

**Checked by:** Task-list sweep. **When:** Task-list sweep.

**Release or override.** Human or the claiming lane removes it; Hive never removes it

**Configuration and implementation.** Fixed label (`src/pkg/github/task_list_sweep.go:85`, `src/pkg/github/task_list_sweep.go:576-596`, `src/pkg/github/task_list_sweep.go:635-665`)

#### `hive/workflows-lane`

**Applies to:** Issues. **Kind:** Routing.

Workflow hand-off. An ISSUES_AND_PRS lane's token is minted at the `contributor` tier, which has no Workflows permission, so it cannot push a change under `.github/workflows/`. When such a lane parks a workflow-only change (`hive-open-issue issue|comment --needs-decision` whose text says it cannot push the workflow file, with no lettered options for the owner) and an enabled lane that serves the repository runs at ISSUES_PRS_MERGE (one scoped to other repositories with `repos:` is never chosen), the relay does not park the issue: it adds this label, posts the lane's exact replacement with a "Handed to `<lane>`" note, and the scheduler sends the issue to that lane rather than back to the one that filed it. With no such lane, or when the App installation is known to lack `workflows: write`, the park goes to the owner as before. An ISSUES_PRS_MERGE lane's own workflow-only park is refused, with no label, when the installation grants `workflows: write`: its token can push the change. The scheduled blocker re-check also adds this label to an issue whose "App lacks workflows permission" blocker it releases.

**Who applies it:** Hive (issue-request relay, blocker re-check).

**Checked by:** Scheduler kick assembly. **When:** Every kick build.

**Release or override.** A person removes it; `/hive hold` or `needs-human` keeps the issue with a person.

**Configuration and implementation.** Fixed label (`src/pkg/github/issue_workflows_handoff.go`, `src/pkg/config/workflows_lane.go`, `src/pkg/scheduler/policy_overlays.go` `routeWorkflowsLane`)

#### `hive/code-scanning`

**Applies to:** Issues. **Kind:** Informational.

Marks an issue the code scanning sweep filed from a repository's GitHub code scanning alerts ([Code scanning issues](../code-scanning.md)). The sweep lists its own issues by this label, and reads the hidden `<!-- hive:code-scanning tool=… rule=… paths=… alerts=… -->` marker on each one the hive's App account wrote to know which alerts are already tracked. It is not a hold or a filter: lanes pick the issue up like any other.

**Who applies it:** Hive (code scanning sweep).

**Checked by:** The code scanning sweep. **When:** Every pass.

**Release or override.** Removing it hides the issue from the sweep, so its alerts may be filed again; close the issue as not planned instead to stop the sweep filing them.

**Configuration and implementation.** `code_scanning.*` (`src/pkg/github/code_scanning.go`, `src/pkg/codescanning`)

#### `hive/advisory`

**Applies to:** Issues. **Kind:** Hard exclusion.

Hive advisory report is never actionable and never appears on the Hold list.

**Who applies it:** Hive.

**Checked by:** Standing meta classifier. **When:** Before holds/exempts.

**Release or override.** Remove label, but exact advisory title still excludes

**Configuration and implementation.** Fixed label/name (`src/pkg/github/standing_issues.go:1-57`, `src/pkg/github/client.go:1726-1744`)

#### `triage/advisory`

**Applies to:** Issues. **Kind:** Hard exclusion.

Advisory-only dedupe checklist (`Decision required: no`, #11864) is never actionable and never appears on the Hold list; action-required checklists are parked with `needs-decision` instead. The close-on-merge backfill closes it once every `#N` it references is closed or merged, or after 7 days, and swaps it for `needs-decision` plus the "What to reply" notice if line two turns to `Decision required: yes` (#11871).

**Who applies it:** Dedupe agent.

**Checked by:** Standing meta classifier. **When:** Before holds/exempts.

**Release or override.** Remove label

**Configuration and implementation.** Fixed label/name (`src/pkg/github/standing_issues.go`)

#### Human assignee

**Applies to:** Issues. **Kind:** Non-label approval.

Human assignee acknowledges hive-filed direction and moves issue into rank tier 2.

**Who applies it:** Human.

**Checked by:** #5117 gate and ranking. **When:** PR creation/ranking.

**Release or override.** Unassign

**Configuration and implementation.** N/A (`src/pkg/github/pr_self_authorization.go:180-226`, `src/pkg/github/client.go:4766-4795`)

#### Human comment

**Applies to:** Issues. **Kind:** Non-label approval.

Any human comment in the first 100 issue comments acknowledges for #5117, but does not change ranking tier by itself.

**Who applies it:** Human.

**Checked by:** #5117 gate. **When:** PR creation.

**Release or override.** N/A

**Configuration and implementation.** `selfAuthCommentPageSize` (`src/pkg/github/pr_self_authorization.go:14-18`, `src/pkg/github/pr_self_authorization.go:180-226`)

#### `needs-reporter-confirmation`

**Applies to:** Issues. **Kind:** Hard suppress / human signal.

Marks an issue whose opted-in fix appears to have landed but still needs the reporter or a maintainer to reply `/fixed`. The `CloseIssue` reporter-confirmation gate applies it only when `hive: needs-confirmation` or `issues.reporter_confirmation` requested the gate; if the reporter has write/maintain/admin access Hive also adds `needs-human` so the dashboard's human queue catches it.

**Who applies it:** Hive App.

**Checked by:** Issue-close gate, dashboard. **When:** Enumeration/dashboard.

**Release or override.** `/fixed`, deliberate close, or `/reopen` removes this label. Hive does not remove `needs-human` here because it may have been set by another workflow.

**Configuration and implementation.** Fixed label (`src/pkg/github/issue_close.go`, `src/scripts/issue-confirm-fixed.sh`)

#### `hive: needs-confirmation` label/body text

**Applies to:** Issues. **Kind:** Gate input.

Opts one human-filed bug-family issue into reporter verification before closing. PR bodies keep `Closes`/`Fixes`; the close path leaves the issue open pending confirmation until `/fixed`, `hive: reporter-confirmed`, an override, or marker removal.

**Who applies it:** Human/filer/operator.

**Checked by:** Issue-close gate. **When:** `CloseIssue`.

**Release or override.** Remove label/text or confirm fixed

**Configuration and implementation.** Fixed phrase (`src/pkg/github/pr_request_claims.go`, `src/pkg/github/issue_close.go`)

#### `hive: reporter-confirmed` label/body text

**Applies to:** Issues. **Kind:** Permit.

Legacy marker showing the reporter/maintainer verified the fix. Close-on-merge is now the default, so this is usually redundant; it still bypasses an active `hive: needs-confirmation` or `issues.reporter_confirmation` gate.

**Who applies it:** Human/reporter.

**Checked by:** Issue-close gate. **When:** `CloseIssue`, `/fixed` workflow.

**Release or override.** Remove label/text

**Configuration and implementation.** Fixed phrase (`src/pkg/github/pr_request_claims.go`, `src/pkg/github/issue_close.go`)

#### `hive: close-on-merge` label/body text

**Applies to:** Issues. **Kind:** Permit.

Legacy filing-time marker for bugs whose merged fix is the verification. Close-on-merge is now the default, so this is usually redundant; it still bypasses an active reporter-confirmation config gate. `hive-open-issue --close-on-merge` still adds it for compatibility.

**Who applies it:** Human/filer.

**Checked by:** Issue-close gate. **When:** `CloseIssue`.

**Release or override.** Remove label/text

**Configuration and implementation.** Fixed phrase (`src/pkg/github/pr_request_claims.go`, `src/pkg/github/issue_close.go`)

#### `design-approved`

**Applies to:** Issues. **Kind:** Planning gate.

Approves a requested architect design; counts after a design exists.

**Who applies it:** Human.

**Checked by:** Planning design gate. **When:** Planning label sweep.

**Release or override.** Remove/re-apply design labels as needed

**Configuration and implementation.** `planning.design_approved_label` (`src/pkg/planning/design.go:68-125`, `src/pkg/planning/design.go:320-345`)

#### Lane-name label or `agent/<role>` segment

**Applies to:** Issues. **Kind:** Soft routing.

Routes issue to a lane after title prefix and before keyword routing. Scanner sees every issue; other agents see their lane.

**Who applies it:** Hive/human.

**Checked by:** Classifier/scheduler. **When:** Classification before kicks.

**Release or override.** Change/remove label

**Configuration and implementation.** `agents.*.lane_keywords` (`src/pkg/classify/classifier.go:249-276`, `src/pkg/scheduler/templates.go:341-346`)

#### `auto-qa`, `auto-qa-finding`, `kind/security`, `kind/regression`

**Applies to:** Issues. **Kind:** Soft classification.

`auto-qa`/`auto-qa-finding` make Simple; `kind/security`/`kind/regression` make Complex.

**Who applies it:** Hive/human.

**Checked by:** Classifier. **When:** Classification.

**Release or override.** Remove label

**Configuration and implementation.** Classifier tables (`src/pkg/classify/classifier.go:279-303`)

#### `run/spec`, `run/fix`

**Applies to:** Issues. **Kind:** Gate when enabled.

Forces spec or direct-fix triage when runs triage is enabled.

**Who applies it:** Human/Hive.

**Checked by:** Runs triage. **When:** Triage.

**Release or override.** Remove label

**Configuration and implementation.** `runs.triage.enabled` (`src/pkg/classify/triage.go:1-55`)

#### `runs.triage.spec_labels` / `fix_labels` (v6/edge Spek)

**Applies to:** Issues. **Kind:** Gate when enabled.

Configured exact labels route to spec or fix; mark this v6/edge when documenting Spek behavior.

**Who applies it:** Operator/human.

**Checked by:** Spek/runs triage. **When:** Triage.

**Release or override.** Remove label/config

**Configuration and implementation.** `runs.triage.spec_labels`, `runs.triage.fix_labels` (`src/pkg/classify/triage.go:35-55`)

#### `tracker`, `meta-tracker`, `tracking`, `epic` (last segment)

**Applies to:** Issues. **Kind:** Soft for agents; hard for contributors.

Marks coordination-only/tracker issues; agents see tracker tags, contributors do not get them.

**Who applies it:** Human/Hive.

**Checked by:** Tracker detector, PR claim rewrite, contributor queue. **When:** Enumeration/contributor admission.

**Release or override.** Remove label or close tracker

**Configuration and implementation.** Tracker detector (`src/pkg/github/client.go:3634-3683`)

#### `epic` (any case; `governor.claims.never_claim_labels`)

**Applies to:** Issues. **Kind:** Hard for agent claims.

Umbrella issue is never a unit of agent work: every automated claim producer (relay `claim`, start signal, contributor lane) is refused with `never-claim label: <label>`, and a claim or start mark that exists on one never derives `stage/020`/`stage/030` — the epic stays `stage/010-actionable` ([#12999](https://github.com/hivecommons/hive/issues/12999)).

**Who applies it:** Human.

**Checked by:** Issue-claim admission, issue stage derivation. **When:** Claim admission, stage derivation.

**Release or override.** Remove label or set `never_claim_labels: []`

**Configuration and implementation.** `src/pkg/github/issue_claim_gate.go`, `src/pkg/github/issue_stage_labels.go`, `src/pkg/claims/neverclaim.go`

#### `umbrella` (also `tracker`, `epic`, `meta-tracker`), `<!-- hive:umbrella -->`, `human-only`

**Applies to:** Issues. **Kind:** Hard for contributors; display-only for the hive.

An umbrella, epic, tracker or decomposed parent is coordination work: its children carry the code. An owner-only issue waits on a person. Neither is ever handed to a contributor relay, listed as workable, or advertised with `help wanted` / `good first issue` ([#19078](https://github.com/hivecommons/hive/issues/19078)). Both stay actionable for the owner and the hive and keep their stage; the dashboard row reads **Umbrella · owner** or **Owner only**.

An issue is an umbrella when ANY of these holds: a label from `hub.contribute_umbrella.labels` (default `umbrella`, `tracker`, `epic`, `meta-tracker`; case-insensitive, last segment so `kind/epic` counts), the body marker `<!-- hive:umbrella -->`, a title opening with one of `title_prefixes` (default `[Tracking]`, `[Epic]`, `[Umbrella]`, `[Tracker]`, after any emoji), a task list with at least `task_list_min` (default 2) issue or PR references (`- [ ] #123`), sub-issues, or the legacy tracker detector. It is owner-only when it carries `needs-human`, `human-only` or `human-only:*` (`human_only_labels`), or the body marker `<!-- hive:human-only -->`.

**Who applies it:** Human or hive (a label or marker the owner writes; nothing is applied automatically).

**Checked by:** Contributor selection, the ready-work queue, `GET /api/contribute/status` counts, the good-first-issue sweep and the dashboard tracker row. **When:** Contributor admission, sweep, render.

**Not the `hive/tracking` marker.** `hive/tracking` issues are never auto-closed by any path. An umbrella is: the owner can close it, it is closable under the per-repo `parent_autoclose` policy (an `epic` label still needs `parent_autoclose: epics_too`, as before) and by the tracker-closing sweep, and closing it removes its stage labels like any other close.

**Release or override.** Remove the label or marker; or `hub.contribute_umbrella.enabled: false` (hive-wide or under `per_repo.<owner/repo>`) to restore the previous tracker check only; `withdraw_advertisement: false` keeps `help wanted` on an umbrella.

**Configuration and implementation.** `hub.contribute_umbrella` (`src/pkg/config/contribute_umbrella.go`), classifier `src/pkg/gfi/umbrella.go`, offer gate `src/pkg/dashboard/contribute_umbrella.go`, sweep `src/pkg/gfi/gfi.go`

#### `<!-- hive:closes-on-next-run -->` body marker

**Applies to:** Issues opened by a bot or GitHub App account. **Kind:** Workflow signal.

A repository workflow that opens an issue when a scheduled run fails, comments on it while the failure lasts and closes it itself once a later run passes writes `<!-- hive:closes-on-next-run -->` on a line of its own in the issue body ([#21670](https://github.com/hivecommons/hive/issues/21670)). Before a fix merges the issue is ordinary work. A merged pull request that only references it (`Refs #N`, `Part of #N`) starts the wait like any other, because the next run says whether it was the whole fix; an owner direction newer than that pull request makes the issue work at once. An unanswered release owner step is still reported ahead of the wait. Once a merged pull request claims it and the issue's author (the workflow) has not commented since the merge, it waits on the workflow's next run: it is not offered to agents or contributors, it is not put in **Yours to close**, **Check if finished** or the churn guard, and the hive never closes it (`CloseIssue` refuses it). The Overview card and the admin MCP `issues_by_band` rows place it under **Waiting on someone else → Waiting on another item** with the reason "Its workflow closes it after the next run passes." (`card_reason_code` `bucket:closes_on_next_run` from the agent queue's duplicate-PR guard, `verdict:closes_on_next_run` from the contributor queue). A comment from the issue's author after the merge (the workflow's "failed again") makes it work again.

The owner can also leave such an issue for the workflow's next run with no fix merged, for example when the failing finding cannot be amended and only ages out of the workflow's window: a maintainer replies `/hive wait-for-run [why]` ([#22381](https://github.com/hivecommons/hive/issues/22381), see [Maintainer commands](../maintainer-commands.md)). Hive clears its park labels as for `/hive decision` and records the decision in a reply carrying `<!-- hive:waits-for-next-run -->`. While that reply is the newest word from a maintainer, the issue waits on the workflow's next run the same way, merged fix or not, and shows under **Waiting on another item** as "Its workflow closes it after the next run passes." A new comment from a maintainer (`OWNER`, `MEMBER` or `COLLABORATOR`) makes it work again; the workflow's own comments do not, since the owner chose to wait through them.

The marker counts only outside fenced code blocks, indented code and inline code spans, and only when the issue's author is a bot or App account (a login ending in `[bot]`), so a person cannot use it to hide an issue.

**Who applies it:** The repository's own workflow.

**Checked by:** Issue enumeration, the duplicate-PR guard, contributor admission, the Overview card, issue close. **When:** Enumeration, admission, close.

**Not the `<!-- hive:tracking -->` marker.** A tracking issue is never work. A closes-on-next-run issue is work until its fix merges and again whenever its workflow reports a new failure.

**Release or override.** Remove the marker; an explicit human close still closes the issue.

**Configuration and implementation.** Marker `src/pkg/gfi/closes_on_next_run.go`, author comment and wait decision read `src/pkg/github/issue_person_comment.go`, `/hive wait-for-run` `src/pkg/github/issue_unpark_wait_for_run.go`, agent queue `src/pkg/github/prclaims.go`, contributor queue `src/pkg/dashboard/contribute_admission.go`, card `src/pkg/dashboard/overview_card.go`

#### `hive-plan`, `hive-design`

**Applies to:** Issues. **Kind:** Gate when enabled.

`hive-plan` mints/decomposes an epic; `hive-design` asks architect for design first. Only works when planning-from-label is enabled and ACMM >= 5.

**Who applies it:** Human.

**Checked by:** Planning label sweep. **When:** Planning sweep.

**Release or override.** Remove label or process plan/design

**Configuration and implementation.** `planning.plan_from_label`, `planning.plan_labels`, `planning.design_labels` (`src/pkg/config/planning_config.go:34-60`, `src/pkg/planning/issue.go:431-433`, `src/pkg/planning/issue.go:565-574`)

#### `hive/likely-done`

**Applies to:** Issues. **Kind:** Display-only.

Merged PR is verified as related while issue remains open; issue remains actionable until GitHub/operator closes or confirms. Requires a closing keyword or branch-name claim: a merged `Refs #N` / `Part of #N` applies `hive/partially-addressed` instead ([#12383](https://github.com/hivecommons/hive/issues/12383)). The claim sync does not apply it to an issue with an open sub-issue (a [decomposed parent](stage-labels.md#decomposed-parents--closed-by-their-children-never-stalled)) and removes one such an issue carries; a contributor's verdict does not apply it there either.

**Who applies it:** Hive.

**Checked by:** PR-claim label sync and dashboard. **When:** Claim sync after enumeration.

**Release or override.** Hive removes when actionable evidence no longer says likely done

**Configuration and implementation.** Fixed label (`src/pkg/github/prclaims.go`)

#### `hive/partially-addressed`

**Applies to:** Issues. **Kind:** Display; suppresses likely-done.

A merged PR covered only part of the issue ([#11931](https://github.com/hivecommons/hive/issues/11931)): applied instead of `hive/likely-done` when the PR has no closing keyword (`Fixes`/`Closes`/`Resolves #N`) for the issue, its body carries a remainder/out-of-scope paragraph, or none of the backtick-quoted paths cited in the issue body is among its changed files. No `/fixed` prompt is posted, `hive/likely-done` is suppressed, and the label does not make the issue a tracker: in the simple workflow the rest goes back on offer once per merged pull request, unless a done label asks the owner to close the issue, and in the detailed workflow it is withheld (`partially_addressed`) until a person says what is left (a direction, or the label removed), except on an issue its own workflow closes (`<!-- hive:closes-on-next-run -->`), which waits for that workflow's next run and goes back on offer when it fails; the `<!-- hive:task-list-sweep -->` comment lists the cited paths no merged PR changed as `Not yet touched: ...`. While the label is on, close-on-merge never closes the issue for a merged PR that lacks a closing keyword for it (a claim, a covered-by-PR comment or a branch name is not enough; skip reason `partially_addressed_no_closing_keyword`), and the task-list sweep does not close it on ticked boxes plus a merged `Refs` PR alone. Independently of the label, a merged PR that names the issue only with `Refs` / `Part of` never closes it through close-on-merge (skip reason `refs_only`, [#19956](https://github.com/hivecommons/hive/issues/19956)).

**Who applies it:** Hive.

**Checked by:** Close-on-merge sweep, PR-claim label sync and task-list sweep. **When:** Close-on-merge sweep for issues behind a confirmation gate.

**Release or override.** Hive removes it when a later merged PR fully covers the issue and `hive/likely-done` is applied; the hive closes the issue when the scanner's verification marker says complete and the guards hold, or parks it in `hive/verify-close`; humans may remove it

**Configuration and implementation.** Fixed label (`src/pkg/github/close_on_merge.go`, `src/pkg/github/task_list_sweep.go`)

#### `hive/verified-open`

**Applies to:** Issues. **Kind:** Suppresses likely-done; kick wording.

A `hive/likely-done` / already-done claim from a merged PR was checked and the issue is NOT finished ([#11931](https://github.com/hivecommons/hive/issues/11931)): the agent that verified it labels the issue (`src/pkg/scheduler/kickmessage.go` "verify once" instruction) so later kicks say "already verified — implement the rest" and the claim sync never re-applies `hive/likely-done` from the same stale claim (`src/pkg/github/prclaims.go`). Merged-PR evidence, orthogonal to the stage: the issue keeps moving `010 → 020 → 030 → 040` as new work starts.

The two verdicts never stand together. When the label relay adds `hive/verified-open` it removes `hive/already-done` and `hive/likely-done`, and a contributor's verified already-done removes `hive/verified-open`. An issue that already wears both (projectbluefin/testsuite#1023: already-done at 01:47Z, verified-open at 03:13Z) is settled by the issue stage sweep from the issue's label events: the later add stands and the other label comes off, through the write-back gate (`src/pkg/github/done_verdict_labels.go`). Only the default `hive/already-done` spelling is reconciled, not a renamed `hub.contribute_already_done_label`.

**Who applies it:** Agent (verify-once kick) / Hive.
**Who applies it:** Agent (verify-once kick) / Hive. An accepted `/hive approve` or `/hive decision` (or `Decision:` line) that removes `hive/likely-done` also adds it.

**Checked by:** Verify-once kick path, PR-claim label sync, close-on-merge, the label relay and the issue stage sweep. **When:** Verify-once kick, claim sync, the relay's add, every issue stage sweep.

**Release or override.** Human removes when the issue is really done, or close-on-merge closes the issue. A later verified `hive/already-done` removes it, and the issue stage sweep keeps the later of the two verdicts when both are worn
**Release or override.** Human removes when the issue is really done, close-on-merge closes the issue, or the scanner closes it once its verification finds nothing left and the change is confirmed on the target repository's default branch. For an issue filed in a **synced copy** (a repository published from a source-of-truth tree, such as `hivecommons/crux` was before its mirror retired on 2026-12-14), the verifying PR is merged in the source repository and the copy's `.hive-sync` at its default branch names that source and the synced `hive_sha`; the evidence cites both (hivecommons/crux#175, filed while the mirror still ran). The close strips `has-open-pr`, `hive/partially-addressed`, `hive/verified-open`, `hive/verify-close`, `stage/stalled` and every other `stage/*` label and keeps provenance labels such as `agent/*` and `kind/*`.

**Configuration and implementation.** Fixed label (`src/pkg/github/prclaims.go` `VerifiedOpenLabel`, `src/cmd/hive/verifyonce.go`)

#### `hive/verify-close`

**Applies to:** Issues. **Kind:** Hard suppress (the 045 park); dashboard one-click Close.

The verify-close lane. The scanner's verify-once note ends with a machine-readable verdict, `<!-- hive:verification verdict=complete prs=19172,19179 -->` (nothing left; `prs` names the merged PRs that delivered it) or `<!-- hive:verification verdict=partial prs=19172 -->` (work remains). For an open issue labelled `hive/partially-addressed`, the issue stage sweep reads the marker from the hive's own comments only (an agent note is relayed under the hive identity; a marker anyone else writes is ignored) and, once two reads `verifyCloseSettleInterval` (15 minutes, the tracker auto-close's settle interval) apart see the same evidence: closes the issue as *completed* with an evidence comment citing the merged PRs when every cited PR (the marker's plus the merged claim's) is merged and no PR linked from the timeline is still open; otherwise applies this label with one status note naming the unmet guard (a cited PR not merged, an open linked PR, notes that disagree, no cited PR, more than 20 PRs, a human-filed bug whose reporter confirms the close, or a latest verdict note that says the fix still waits on a release or a reporter retest; a later verdict note that no longer says so lifts that guard). `verdict=partial` adds `hive/verified-open` instead. Never touched: a held or `hive/tracking` issue, an umbrella or tracker (the tracker auto-close owns those), a decomposed parent with an open child, an issue a person reopened, and an issue a person took out of the lane by removing this label. While the label is on, the issue derives `stage/045-needs-decision`, no agent is offered it, and the activity monitor row asks *The scanner verified this issue complete* and leads with **Close as completed** (one click, `decide:close-issue`). For an issue in a **synced copy** (its default branch carries `.hive-sync`, naming the source-of-truth repository and `hive_sha`; `hivecommons/crux` stopped being one at the 2026-12-14 mirror retirement and its `main` no longer carries the marker), a bare PR number in the verdict resolves against the source repository and the close additionally requires that synced sha on the copy's default branch; the evidence comment names the source repository, the sha and the branch (hivecommons/crux#175, from when the mirror still ran). When Hive accepts a person's approval or decision, verification verdicts older than its acceptance reply no longer count.

**Who applies it:** Hive.

**Checked by:** Issue stage sweep (`closeVerifiedComplete`). **When:** Every stage sweep, at most one read of a candidate per settle interval.

**Release or override.** A person closes the issue from the row, or removes the label when work remains (the hive does not re-apply it after that); the hive removes it when it closes the issue itself once the guards hold

**Configuration and implementation.** Fixed label (`src/pkg/github/verified_close.go`, `src/pkg/config/issue_filter.go` `VerifyCloseLabel`, `src/pkg/scheduler/kickmessage.go` verify-once wording)

**Claims across a relaunch.** A scanner claim on a partially-addressed issue is still released when its agent's CLI is relaunched (`releaseClaimsOnAgentRelaunch`): the relaunch notice fires only when a fresh CLI replaces the old one (a surviving pane never releases), and crux does not resume the previous session on a fresh launch, so "the same agent resumes" never reaches that path; keeping the claim would park the issue at 020 on a context that no longer exists (the #13083 incident the release was added for). The verdict no longer depends on the claim: it is on the issue as the marker, the verify-once gate still withholds the issue from a second verification (it reads the ledger's last attempt, which the release keeps), and this sweep acts on the marker whoever holds the issue next.

#### `hive/already-done`

**Applies to:** Issues. **Kind:** Conditional contributor skip; dashboard display; conditional close.

Contributor already-done verdict/confirmation; default contributor skip label and done band. When the verdict cites a PR that the API verifies as merged on the default branch, Hive labels the issue and runs the normal completed close path; human-filed bugs close too unless `hive: needs-confirmation` or `issues.reporter_confirmation` opted into the reporter gate. The close-terminal workflow is the exception to the hard skip: admission removes this one configured skip label, verifies the connected worker's effective repository close permission, and withholds the item as `close_permission` when that worker cannot close issues. A `wrong_base` verdict is routing evidence, never already-done evidence: it cannot apply this label or enter the completed-close path. An issue with an open sub-issue (a [decomposed parent](stage-labels.md#decomposed-parents--closed-by-their-children-never-stalled)) is never labelled or closed on an already-done verdict, by the hub or by the relay: it closes when its sub-issues have.

**Who applies it:** Hive/contributor flow.

**Checked by:** Contributor queue, already-done verdict close path, and dashboard. **When:** Contributor admission, verified verdict settlement, issue close gate.

**Release or override.** Human removes/reopens or confirms reporter-gated bugs. A later `hive/verified-open` (label relay) removes it, and the issue stage sweep keeps the later of the two verdicts when both are worn

**Configuration and implementation.** `hub.contribute_already_done_label`, fixed label (`src/pkg/config/hub_config.go:253-259,422-430`, `src/pkg/dashboard/contribute_verdict_settle.go`, `src/pkg/github/issue_close.go`)

#### `needs-triage`, `discussion`, `question`, `tracking`, `epic`

**Applies to:** Issues. **Kind:** Contributor hard skip.

Default contributor skip labels/patterns.

`needs-triage` (the reporter-trust awaiting label) withholds an issue only when its author is not trusted. A triage bot such as Prow puts it on every new issue, and the owner decided triage is not a step for hive agents or trusted humans ([#13298](https://github.com/hivecommons/hive/pull/13298)). So an issue filed by one of this hive's own accounts, by a human the reporter-trust predicate trusts (`reporter_trust.trusted_logins`, or `reporter_trust.trusted_associations`, default `OWNER`, `MEMBER`, `COLLABORATOR`, whether or not the gate is enabled), or by another bot whose login is in `reporter_trust.trusted_logins` (a bot's association never counts), is not skipped for `needs-triage` alone. There is no separate switch for this rule. Any other skip label on it still skips it. An untrusted author's issue, and one whose author the enumeration could not see, are withheld as `label_skipped` exactly as before. The same rule applies to contributor admission, the ready queue, internal agent kicks, the good-first-issue sweep and the live issue read right before a contributor is assigned (and its periodic re-read of running tasks), which derives the author's trust from that read the way the enumeration does, so an issue the queue offers is not refused at assignment for `needs-triage` alone ([#20885](https://github.com/hivecommons/hive/issues/20885)). A skip label added after the snapshot still refuses there (`config.HubConfig.MatchContributeSkipLabelFor`).

**Who applies it:** Human/Hive.

**Checked by:** Contributor queue. **When:** Contributor admission.

**Release or override.** Remove label or config

**Configuration and implementation.** `hub.contribute_skip_labels`, `HIVE_CONTRIBUTE_SKIP_LABELS` (`src/pkg/config/hub_config.go:1010`, where `DefaultContributeSkipLabels` appears)

#### Contributor allow/deny label filters

**Applies to:** Issues. **Kind:** Contributor hard gate.

Hive-wide label filters can run in deny mode (skip if any label matches) or allow mode (offer only if at least one label matches); per-repo filters layer on top and can only narrow offers. Patterns use Hive wildcard/substring matching, not GitHub hold matching.

**Who applies it:** Operator.

**Checked by:** Contributor queue. **When:** Contributor admission.

**Release or override.** Edit filter mode/list or per-repo filter

**Configuration and implementation.** `hub.contribute_labels_mode`, `contribute_deny_labels`, `contribute_allow_labels`, `contribute_repo_filters` (`src/pkg/config/hub_config.go:455-467`, where `ContributeLabelsMode` appears; `src/pkg/config/contribute_repo_filter.go:9-17`, where `ContributeRepoFilter` appears; `src/pkg/config/contribute_repo_filter.go:74-94`, where `EvaluateContributeFilters` appears)

#### `1-triage`, `2-discussing`, stage labels

**Applies to:** Issues. **Kind:** Display-only.

Stage vocabulary is display-only unless another consumer names the same label. `2-discussing` ships in the default waiting band; `1-triage` is just a visible repo taxonomy label unless configured elsewhere.

**Who applies it:** Human/repo automation.

**Checked by:** Dashboard repo-card bands/legend. **When:** Dashboard render.

**Release or override.** Remove label or change band config

**Configuration and implementation.** `dashboard.issue_bands` (`src/docs/dashboard.md:105-140`)

#### `origin/<source>` (non-lane only) / `agent/<lane>` (agent lanes)

**Applies to:** Issues. **Kind:** Informational.

Marks which hive component created an issue (see [Origin sources](#origin-sources)). Agent filings use exactly one lane/provenance label, `agent/<lane>`; the redundant `origin/<lane>` and bare `<lane>` aliases are stripped. Non-lane hive filers use `origin/selfreport`, `origin/governor`, `origin/dashboard`, `origin/forge`, or `origin/convergence`. Humans get none. No code path uses `origin/*` as a gate. At startup, open items carrying retired reviewer spellings (`from-review`, `origin/review`, `origin/reviewer`) are swapped to `agent/reviewer`, redundant lane-origin labels are removed, and older `hive/selfreport` issues are backfilled with `origin/selfreport`.

**Who applies it:** Hive.

**Checked by:** Every hive issue-create path, GitHub proxy, origin-label reconciler. **When:** Issue creation/display; one-time migration at startup (`/data/origin-label-migration-v4.done`).

**Release or override.** Remove label

**Configuration and implementation.** `review.backlog.labels` (default `[agent/reviewer]`; `from-review`, `origin/review`, and `origin/reviewer` accepted and mapped) (`src/crux/config/origin_labels.go`, `src/pkg/github/origin_labels.go`, `src/pkg/github/review_backlog.go`)

#### `hive: churn-triaged`

**Applies to:** Issues. **Kind:** Workflow signal.

Marks churn triage acknowledgement for contributor flow.

**Who applies it:** Human/Hive.

**Checked by:** Contributor churn guard. **When:** Contributor/churn checks.

**Release or override.** Remove label to re-triage

**Configuration and implementation.** Fixed phrase in contributor flow docs/config (`src/pkg/dashboard/contribute_admission.go:302-338`)

#### `good first issue`, `help wanted`, `bug`, `enhancement`

**Applies to:** Issues. **Kind:** Soft ordering.

Small ordering boost/visibility in contributor panels; `good first issue`, `help wanted`, and `bug` also appear in default actionable priority labels for human-filed issues.

**Who applies it:** Human/Hive.

**Checked by:** Contributor opportunistic ordering. **When:** Contributor queue/ranking.

**Release or override.** Remove label

**Configuration and implementation.** Contributor/ranking config (`src/pkg/github/client.go:4683-4716`)

#### `good first issue` + `help wanted` (hive-curated, `<!-- hive:gfi -->` comment)

**Applies to:** Issues. **Kind:** Soft (advertising).

On by default (`good_first_issue.enabled: false` opts out), hive applies both labels to a few qualifying open, unclaimed issues and leaves one welcome comment linking its relay. Not a hold — the issue stays in the hive's queue; a hive agent starting it removes the label and marks the comment superseded. Never in the hard-suppress set. See [good-first-issue.md](../good-first-issue.md).

**Who applies it:** Hive.

**Checked by:** Contributor advertising. **When:** Sweep (`src/pkg/gfi`).

**Release or override.** Hive agent start, or remove label

**Configuration and implementation.** `good_first_issue.*`

### PR review and merge controls

#### `project.repo_policies[].auto_merge: false`

**Applies to:** PRs. **Kind:** Hard merge gate.

Below the L6 level in force for the repository — a hive below L6, or a repository held below L6 by `project.repo_policies[].acmm_level` (#28676) — this resolves off; at L6, PRs can still be opened, reviewed and held when the per-repo switch is off, but Hive refuses every merge path for that repo. At L6 the merge lanes still evaluate a switched-off repo's PRs each pass in an observe-only mode that records a stage (090 *auto-merge off* once approved and green) and writes nothing else, so existing `hold` / `hive-pause/<hive-id>` labels stay put; below that level the lanes skip the repo and stage nothing.

**Dashboard:** the repository card's **auto-merge** switch on **Projects**, or **Settings → Repos**. The file-level equivalent is `project.repo_policies[].auto_merge` in `hive.yaml`.

**Who applies it:** Operator/dashboard/admin MCP.

**Checked by:** `hive-merge` relay, App self-authored auto-merge sweep, the governor's automerge sweep (queued-label, trusted-author and contributor lanes), the serialized merge lane, proxy. **When:** Merge relay request; each merge lane's check of the repository when its pass reaches it (a lane already working through a repository's pull requests can finish them; the governor's sweep sees a switch on once the save is published to it, when the save returns or by the end of the governor cycle running at the time); the serialized merge lane's merge front; proxy direct merge attempt.

**Release or override.** Dashboard repo-card switch, the admin MCP `repository.auto_merge` operation (owner only) or a config edit sets `auto_merge: true`/removes the override at L6; enabling is rejected below L6

**Configuration and implementation.** `project.repo_policies[].auto_merge` (`src/pkg/config/repo_policy.go`, `src/crux/agent/manager_modes.go`, `src/pkg/github/automerge/automerge_sweep.go`, `src/crux/proxy/rules.go`)

#### `do-not-merge` and `do-not-merge*`

**Applies to:** Issues, PRs. **Kind:** Hard suppress.

Permanently exempt; exact match is case-insensitive but prefix matching follows Go `strings.HasPrefix` on the original label.

**Who applies it:** Human.

**Checked by:** Exempt filter, merge sweeps, task-list sweep, and — as a PR label, via `IsNeverMergeLabel` — the claim scan, stage engine, open-PR guard, contribute admission and forge lane, which treat a `do-not-merge` PR as no cover for its issue ([#25907](https://github.com/hivecommons/hive/issues/25907)). **When:** Enumeration/sweeps.

**Release or override.** Human removes

**Configuration and implementation.** Built-in `PermanentExemptLabels` (`src/pkg/github/client.go:2455`, `src/pkg/github/client.go:3575-3589`)

#### `governor.labels.exempt` entries

**Applies to:** Issues, PRs. **Kind:** Hard suppress.

Same exempt behavior as `do-not-merge`; wins over required-label admission. Defaults include `nightly-tests`, `LFX`, `meta-tracker`, `auto-qa-tuning-report`, `adopters`, `changes-requested`, `waiting-on-author`.

**Dashboard:** **Settings → Labels → Exempt labels (deny-list)**, then add the label to the list. For issues that must stay human-only, add `human-only` (or `needs-human`) there and apply it to the issue. The file-level equivalent is the `governor.labels.exempt` list in `hive.yaml`.

**Who applies it:** Operator/dashboard.

**Checked by:** Exempt filter. **When:** Enumeration/sweeps.

**Release or override.** Remove the label from the item, or remove it from the list on **Settings → Labels → Exempt labels (deny-list)** / `governor.labels.exempt`.

**Configuration and implementation.** `governor.labels.exempt` (`src/pkg/config/governor_config.go:407`, where `LabelsConfig` appears; `src/pkg/config/defaults.go:369-375`)

#### `hive:unauthorized`

**Applies to:** PRs (issues when a step on one is blocked). **Kind:** Human-gated hold.

The hive's GitHub App was refused (`403 Resource not accessible by integration`) on an API call the lane needs to advance, so only a person can take the next step. First wired call site: approving held `action_required` workflow runs for a registry-trusted author needs `actions: write`, which an operator may decline to grant ([#14589](https://github.com/hivecommons/hive/issues/14589)). The lane reports `unauthorized:<step>` (`unauthorized:approve-workflow-runs`), the stage engine parks the PR at 085, one `<!-- hive:unauthorized step=<step> -->` comment per PR and step names the missing permission, the exact human step (**Approve and run** on the checks banner or Actions tab, with the run ids) and the alternative of granting the permission — a further head hitting the same block edits that comment with an attempt count and the heads it covers instead of posting again ([#17066](https://github.com/hivecommons/hive/issues/17066)) — and the hive logs `lane unauthorized` once per head at INFO instead of a WARN per tick.

The activity monitor draws a muted `unauthorized` pill (counted under Needs attention) whose tooltip repeats the permission and the step, and the 085 cell reads **Awaiting human: approve workflow runs**.

**Who applies it:** Hive.

**Checked by:** Contributor lane (`markUnauthorized`), dashboard activity monitor. **When:** Every lane tick that hits the refused call.

**Release or override.** Removed by the hive in the tick the step is no longer needed (the required checks for the head report, the lane advances); a new head re-posts the comment once. No human label edit required; removing it by hand is harmless — it is re-applied if the step is still refused

**Configuration and implementation.** Not configurable; outside `stage/`, so the reconciler never strips it (`src/pkg/github/automerge/automerge_unauthorized.go`)

#### `needs-human`

**Applies to:** PRs. **Kind:** Hard fix-dispatch and merge gate.

Applied when red-CI fix budget is exhausted or a workflow needs a person; stops automated fix dispatch, sends the PR to the human/reviewer lane, and blocks auto-merge sweeps while present. It is not a PR enumeration filter. The stage engine reads it as a park (`label:needs-human` → `stage/085-needs-decision`), so a writer that adds it must also submit a `Parked` fact (`FactSink.Parked(ref, "needs-human")`) in the same pass; the label alone leaves the previous lane stage standing until the next auto-merge tick.

The supersession sweep does this for a contributor PR that touches files the merged closer PR did not, and for a hive PR whose repository's level in force is below ACMM L6; it never adds the label to a hive PR at that L6, which it resolves itself (see [Supersession](stage-labels.md#supersession-closed-issue-another-merged-pr)).

**Who applies it:** Hive.

**Checked by:** Escalation ledger, reviewer lane, self-authored auto-merge sweep, queued auto-merge sweep, supersession sweep. **When:** Escalation pass/kick building/auto-merge sweeps/supersession sweep.

**Release or override.** Human removes after root cause or reviewer un-escalates; on a hive-authored PR the escalation ledger sweeps, the ledger removes it when the head goes green, and removes one the hive App added itself once every required check on the head passed, only optional checks are red, the required set the hive resolved (rulesets, classic protection, or declared `auto_merge.required_checks`) is known, GitHub reports the PR mergeable and `unstable`, and no `reviewer-recommend-close` or `reviewer-handoff` verdict is on it; budget resets after grace; auto-merge reconsiders on the next tick because no persisted hold state is kept; the stall fallback lifts its own `needs-human` (stall ledger `needs-human`) once the hive's reviewer adjudication opens with `Reviewer adjudication: DE-ESCALATE` or `REPAIR` on the current head, every required check is green, `reviewer-passed` is on the PR, no `reviewer-recommend-close` or `reviewer-handoff` verdict or hold is on it, the park reason is `label:needs-human` or a red check outside branch protection (`check-failing:` / `ci-failed-run:`), repository writes are not paused, and `needs-human` was not labeled again after the fallback's own labeling (by anyone, including an agent through the label relay; the marker is honoured only in a review from a reviewer-role lane, and `src/policies/reviewer-lane.md` must keep it as the review body's first line, pinned by a test; `src/pkg/dashboard/stage_tracker_stall_fallback_lift.go`); the supersession sweep removes only the `needs-human` it applied itself (label timeline actor is a hive account) when it takes a hive PR's resolution over

The simple workflow also takes back the `needs-human` it added itself (stall ledger reason `workers could not move this`) without an adjudication, once the worker's report no longer stands on the head, or says nothing is left to change and nothing blocks the head, and every check seen on it passed, or at once when the head it was about is gone — but only for the outcomes a green head answers (`no_work_needed`, `unmoved`, `not_writable`); a `superseded` or `blocked` report keeps the label until a person decides — and only when nobody labeled it again or sent it to a human from the dashboard and no `hive/supersession-pending` is on it (`src/pkg/dashboard/simple_park_settled.go`). With the [retries](../simple-workflow.md#a-pull-request-workers-cannot-move-is-retried-not-asked-about) on (`hub.pr_takeover_limit`), it also takes that label back on the very head it parked, red or conflicting, when it goes on with that head itself: it offers it to workers again, now or after a pause, opens its own pull request on the author's commits, or hands the fork to another worker. The same conditions hold: nobody labeled it again or sent it to a human, and no other question, hold or security alert is on it.

**Configuration and implementation.** Fixed label (`src/pkg/escalation/escalation.go:405-475`, `src/pkg/escalation/escalation.go:1105-1125`)

#### `agent/<role>`

**Applies to:** Issues, PRs. **Kind:** Informational + routing.

Marks the filing/owning agent. The wrapper always derives the suffix from the lane name (`HIVE_AGENT`), never the display name, so PR ownership and label routing see the same token the scheduler compares against. On PRs it is written only when the PR's author is the hive's own App identity: editing, commenting on or merging a contributor's PR (a `review.fix_human_prs` review-fix kick, a description touch-up) does not transfer ownership and adds no label.

The stage reconciler strips a stray `agent/*` or `hive/<hive-id>` from any open PR the App did not author (#12545). Adoption (stage/074) opens a new App PR, which carries both legitimately; the adopted contributor PR keeps its own authorship.

**Who applies it:** Hive.

**Checked by:** Provenance, ownership, dashboard bands. **When:** Issue/PR creation and display.

**Release or override.** Remove if wrong; the reconciler removes it from non-hive PRs

**Configuration and implementation.** Agent identity settings (`bin/gh-wrapper.sh` `_hive_owns_pr`, `src/pkg/github/automerge/automerge_stage_labels.go` `stripStrayOwnershipLabels`, `src/pkg/scheduler/pr_annotations.go:146-158`)

#### `lgtm`

**Applies to:** PRs. **Kind:** Permit.

Queue label for human/owner merge action; the sweep also requires its normal authorization and skips held/exempt PRs. Adding by hand is not enough if the App approval/authorization is absent.

**Dashboard:** **Settings → Labels → Auto-merge queue label → Queue label** changes which label queues a PR (default `lgtm`; applies after a restart). The file-level equivalent is `governor.labels.automerge` in `hive.yaml`.

**Who applies it:** Dashboard/merger.

**Checked by:** Queued auto-merge sweep. **When:** Auto-merge sweep.

**Release or override.** Remove label; head changes can de-queue

**Configuration and implementation.** `governor.labels.automerge`, default `lgtm` (`src/pkg/config/governor_config.go:403-411`, where `LabelsConfig` appears; `src/pkg/config/dashboard_config.go:307`, where `DefaultAutoMergeLabel` appears; `src/pkg/github/automerge/automerge_sweep_loop.go:13-82`)

#### `lands-with-merge-train`

**Applies to:** PRs. **Kind:** Hold for Prow Tide only.

A [merge train](../hive-merge.md#the-train-pull-request-one-pull-request-lands-a-train) will land this PR, so Tide must not merge it alone. The hive does not read it as a hold. It binds only when Tide's query lists it under `missingLabels`.

**Who applies it:** Hive, on a ready PR it may label (the write-back gate's answer for a stage label) on a base the hive lands with merge trains. The merge lanes and the hive's own labelling pass put a ready PR in line rather than hand it to another merger, an operator's approval through the dashboard puts the PR in line before it writes any command or label, and the label webhook does the same when a person writes both of Tide's labels on the forge ([#28920](https://github.com/hivecommons/hive/issues/28920)). An approval of a PR that wears it does not write `approved`.

**Checked by:** Prow Tide. **When:** Tide's merge query.

**Release or override.** Hive removes it when the PR leaves the ready stages, when trains stop serving the base, when the repository's lanes stop, when the PR may land beside the open train, or on an approval that finds it on a base no train lands. A PR waiting in line that no train carries also loses it when its `partner_wait` runs out, and merges alone. Removing it never asks the write-back gate

**Configuration and implementation.** Fixed label (`TrainTideHoldLabel` in `src/pkg/github/train_members.go`; `src/pkg/github/automerge/automerge_train_pull_request_hold.go`)

#### `reviewer-passed`

**Applies to:** PRs. **Kind:** Workflow.

Marks one reviewer pass/de-escalation; with no `needs-human`, un-escalates.

**Who applies it:** Reviewer lane/Hive.

**Checked by:** Reviewer lane/escalation reconciliation. **When:** Reviewer/escalation pass.

**Release or override.** Remove only if intentionally re-reviewing

**Configuration and implementation.** Fixed label (`src/pkg/escalation/escalation.go:1105-1125`)

#### `reviewer-recommend-close`

**Applies to:** PRs. **Kind:** Workflow.

Reviewer recommends closing rather than continuing automated repair.

**Who applies it:** Reviewer lane.

**Checked by:** Reviewer lane. **When:** Reviewer pass.

**Release or override.** Human decides/clears

**Configuration and implementation.** Fixed label (`src/pkg/scheduler/reviewer_lane.go:296-305`)

#### `review.human_decision_label`

**Applies to:** PRs. **Kind:** Informational.

Mirrors review `requires_human` verdict to an existing repo label. The label itself gates nothing and Hive does not create/remove it.

A trusted human's normal GitHub **APPROVED** review on the exact current head can override **every non-approved swarm outcome** at the enforcing merge review gate, including `requires_human`, `changes_requested` and `reject`. The gate records `human_approver` and the overridden outcome in `overrode`; a new head needs new approval (`mergeReviewGate` in `src/pkg/github/automerge/automerge_review_gate.go`).

That governor gate is not the in-place adoption gate. An in-place adopted PR
uses the contributor lane's `RequireReviewerVerdict`: a reviewer must exist,
and with `auto_merge.contributor_lane.require_reviewer_verdict` enabled it
needs current-head approval or the lane's trusted-human release. A superseding
App-authored PR follows the normal self-authored `mergeReviewGate`. A merge
train's front still passes the normal lane checks; the train does not merge
directly.

Do not confuse that broad GitHub-review override with a recorded **`/hive decision approve`**: for swarm-review purposes, the latter answers the `requires_human` question on that head, through `trustedHumanApprovalForRequiresHuman` / `recordedHumanApprovalForHead`; it is not a blanket override for other swarm outcomes. Clearing the review gate is not an unconditional merge: independent CI, DCO, conflict, hold, sentinel, soak, applicable admission/repository-policy checks and separate human-review requirements still apply.

**Who applies it:** Hive if label exists.

**Checked by:** Human-decision mirror. **When:** Review verdict.

**Release or override.** Human removes

**Configuration and implementation.** `review.human_decision_label` (`src/pkg/github/human_decision_label.go:1-36`, `src/pkg/config/review_config.go:320-337`)

#### `needs-rebase`

**Applies to:** PRs. **Kind:** Informational.

Fills mergeability annotation in kick data.

**Who applies it:** Prow's needs-rebase plugin. The hive never writes it.

**Checked by:** Scanner/kick annotation. **When:** PR status processing.

**Release or override.** Prow removes it once the branch merges cleanly. The activity monitor stops showing it as soon as GitHub reports the current head mergeable.

**Configuration and implementation.** Fixed label (`src/pkg/scheduler/pr_annotations.go:117-144`)

#### `<!-- hive:first-timer-welcome -->` comment

**Applies to:** PRs. **Kind:** None (advertising).

On by default (`governor.first_timer_welcome.enabled: false` opts out), hive leaves one welcome comment on the first PR a human first-time contributor opens in a repo, inviting them to run their own hive (profile, leaderboard, trust tiers). Never on bot, `author/clanker`/`author/hive` or draft PRs; once per author per repo. See [good-first-issue.md](../good-first-issue.md#welcoming-first-time-contributors).

**Who applies it:** Hive.

**Checked by:** Contributor onboarding. **When:** Sweep (`src/pkg/firsttimer`).

**Release or override.** n/a

**Configuration and implementation.** `governor.first_timer_welcome.*`

### Contributor routing and other signals

#### `triage/accepted` (or `project.issue_filter.reporter_trust.untrusted_require_labels`); `needs-triage` while waiting

**Applies to:** Human-filed issues from untrusted reporters. **Kind:** Hard admission gate (off by default).

With `reporter_trust.enabled: true`, an issue whose reporter's GitHub `author_association` is outside the trusted set (default `OWNER`, `MEMBER`, `COLLABORATOR`) and whose login is not in `trusted_logins` is not actionable until it carries one of these labels. On the first excluded scan, core `github.Client.fetchIssues` posts one marked explanation comment and applies `needs-triage` (or `awaiting_label`); later scans do not repeat the comment. This is a poller-side write, not an agent prompt, and is capped at 10 new notices per poll.

When the triage label appears, the same poll loop removes `needs-triage` only if the marker records that Hive added it, then the issue enters the backlog. Independently of the marker, the stage sweep removes `needs-triage` once the issue reaches 020 or later (claiming settles triage; see `stage/015-triage-needed` below) — this is what retires the `needs-triage` that `fleetreport` stamps on hive-filed self-reports at filing. It does so at most once per issue: if anything puts the label back afterwards (a repository's own triage tooling, such as Prow's `require-matching-label` action, or a person), the hive leaves it on that issue from then on and logs one line saying so (hivecommons/hive#18387). The label coming back is only judged while the issue sits at 020 or later, so a claim released back to 015 does not count. The yield lives on the issue's stage record: an issue that drops out of staging entirely (closed, or no stage derived) loses that record, and if it re-enters staging the hive may remove the label once more. Trusted reporters' issues pass untouched.

**Dashboard:** **Settings → Labels → Reporter trust** turns the gate on and sets the trusted associations, extra trusted logins and the triage labels. The file-level equivalent is `project.issue_filter.reporter_trust` in `hive.yaml`.

Runs after holds/exempts and before `require_labels`, so the ordinary allow-list still applies afterwards. Hive- and bot-filed issues are not judged here (#5117 owns them). Counted as "needs triage" on the repo card, not as a generic filter refusal.

**Who applies it:** Human; Hive App for the visibility comment/label.

**Checked by:** GitHub enumeration. **When:** Enumeration.

**Release or override.** Add the label, trust the login or association under **Settings → Labels → Reporter trust**, or disable the gate

**Configuration and implementation.** `project.issue_filter.reporter_trust.{enabled,trusted_associations,trusted_logins,untrusted_require_labels,awaiting_label,comment}` (`src/pkg/config/reporter_trust.go`, `src/pkg/github/client.go` `fetchIssues`)

#### `approved-direction`

**Applies to:** Agent-filed issues. **Kind:** Gate input + soft ranking.

A PR opened after the label is present avoids #5117 hold; the issue ranks ahead of unacknowledged hive-filed backlog.

**Who applies it:** Human.

**Checked by:** #5117 gate, ranking, kick tag. **When:** PR creation and issue ranking.

**Release or override.** Remove label; human assignee/comment can still acknowledge for #5117

**Configuration and implementation.** Fixed `HumanAckLabel` (`src/pkg/github/pr_self_authorization.go:14-226`, `src/pkg/github/client.go:4683-4697`)

#### Relay-linked parent

**Applies to:** Hive-filed issues the relay split out of a parent. **Kind:** Non-label approval.

A child the issue-request relay itself linked as a GitHub sub-issue inherits acknowledgement from an **open, unheld** parent that is human-filed or carries `approved-direction`/a human assignee; one level only, and only for links the relay made (recorded in `/data/split-parents.json`), never for sub-issue links added later in the UI. The kick line shows `[hive-filed+parent-ack #N]`.

**Who applies it:** Hive (from the parent's human signal).

**Checked by:** #5117 gate, ranking, kick tag. **When:** Enumeration and PR creation.

**Release or override.** `hold` the child, or close/hold the parent

**Configuration and implementation.** Fixed ledger (`src/pkg/github/split_parents.go`)

#### Priority labels (`triage/accepted`, `ai-fix-requested`, `approved-direction`, `kind/bug`, `bug`, `priority/critical-urgent`, `priority/important-soon`, `help wanted`, `good first issue`)

**Applies to:** Human-filed issues. **Kind:** Soft ordering.

**Dashboard:** **Settings → Labels → Label priorities** edits the label-to-priority table (**+ Add label**, **Restore defaults**); a change applies without a restart. The file-level equivalent is `governor.labels.priority` in `hive.yaml`.

Human-filed issues with these labels go to tier 0 in kick lists. The label-to-priority mapping is `governor.labels.priority`, an ordered list of `{label, priority}` entries on the normalised scale (`urgent`/`high`/`medium`/`low`/`none`) shared with the Jira and Projects work sources: the mapped labels are the tier-0 membership, and inside tier 0 issues are ordered by mapped priority (urgent first, then high, medium, low; equal priorities keep table order), then oldest first. `none` keeps a label in tier 0 unranked. The default mapping reproduces the legacy behaviour exactly: membership is the default `HIVE_ACTIONABLE_PRIORITY_LABELS` list, the ranking is `priority/critical-urgent` (urgent) then `priority/important-soon` (high), and every other tier-0 label is unranked. An explicit empty list turns the ranking off while membership keeps its legacy source. The kick line names the ranking label and the resolved priority, for example `[human, priority/critical-urgent, urgent]` (#21461, #22215); the dashboard issue pill shows the resolved priority, and the scanner passes the mapped priority to `bd create --priority` deterministically (urgent=0 through low=3) instead of choosing a number.

**Who applies it:** Human/Hive.

**Checked by:** Ranking. **When:** Ranking.

**Release or override.** Remove label

**Configuration and implementation.** `governor.labels.priority` (Settings, Labels tab), seeded when absent from `HIVE_ACTIONABLE_PRIORITY_LABELS` (tier 0 membership) and `governor.labels.priority_order` (order inside tier 0); when both the mapping and a legacy surface are set the legacy one is ignored with a boot warning (`src/pkg/github/client.go:4683-4716`)

### Retired names and compatibility signals

#### `hive/<hive-id>` (**retired**, #12539)

**Applies to:** Issues, PRs. **Kind:** None.

Formerly marked which hive filed or touched an item. Replaced by the `<!-- hive:origin hive=<hive-id> at=… -->` marker `bin/gh-wrapper.sh` appends after the identity footer (`**Instance:** \`<hive-id>\``) on every body it injects; `github.OriginHive` reads the marker and falls back to a leftover label. Fleet reports name the hive in `<!-- hive:selfreport … hive=… -->`, the seen-marker comment and the `Affected hives` block; claim markers carry `hive=`. Never a hold (#9371).

**Who applies it:** Nobody (was: `gh-wrapper.sh`, self-report joiner, hub relay).

**Checked by:** None. **When:** —.

**Release or override.** `Client.RetireHiveIDLabels` runs at every boot until clean: strips the label from open items, deletes the definition once nothing open carries it, writes `/data/hive-id-label-retire-<hive-id>.json` and a `.done` marker

**Configuration and implementation.** Hive id (`src/pkg/github/origin_marker.go`, `src/pkg/github/hive_id_label_retire.go`)

#### `🐝 covered by PR` (formerly `hive/covered-by-pr`; **retired in favour of `stage/040-covered-by-pr`**, see [Stage labels](stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine); the stage reconciler removes it from open items)

**Applies to:** Issues. **Kind:** Display-only.

Open PR is verified as related; issue remains actionable. For a closing or branch-name claim Hive also links the PR to the issue via GitHub's `addCloseIssueReferences`, so GitHub's own issue list shows the PR icon ([#11888](https://github.com/hivecommons/hive/issues/11888), [#12091](https://github.com/hivecommons/hive/issues/12091)). A dependency bot's branch (a `renovate/` head ref, or a Renovate, Dependabot or mergeraptor author) never makes a branch-name claim, because its trailing number is the version it bumps, so it gets no such link unless its own text closes the issue. A reference claim (`Refs #N`, `Part of #N` — including a branch named after the issue when the body says `Refs #N`) is never linked, because a closing link makes GitHub close the issue when the partial PR merges; if the hive App itself linked such a pair earlier, the next sweep retracts the link with `removeCloseIssueReferences`, while links made by a person are left in place and logged ([#12144](https://github.com/hivecommons/hive/issues/12144)).

The dashboard's own `🔗` pill does not depend on the GitHub link. Labels are synced only for actionable issues, so stale labels can remain on held/exempt/filtered issues.

**Who applies it:** Hive.

**Checked by:** PR-claim label sync and dashboard. **When:** Claim sync after enumeration.

**Release or override.** Hive removes when actionable issue no longer has open PR evidence, or while its only open PR is never-merge (a draft or `do-not-merge` PR is not a cover, [#25907](https://github.com/hivecommons/hive/issues/25907))

**Configuration and implementation.** Fixed label (`src/pkg/github/prclaims.go:1380-1435`)

#### `needs-direction` (retired)

**Applies to:** Issues. **Kind:** Hard suppress until migrated.

Retired ([#12683](https://github.com/hivecommons/hive/issues/12683)): nothing writes it. `stage/045-needs-decision` is the single "issue parked for a maintainer ruling" signal (owner decision: `stage/085-needs-decision` is PR-only). An open issue still carrying it is read as parked (same hard suppress, same un-park), the issue stage reconciler adds `stage/045-needs-decision` and then removes the retired label, and the label definition is deleted from the repo once no open item carries it. The scanner's "needs-direction (scanner): …" comment may remain as the explanation text accompanying the 045 transition — no label.

**Who applies it:** — (legacy).

**Checked by:** Issue stage reconciler (migration only). **When:** Issue stage reconciler.

**Release or override.** Migrated to `stage/045-needs-decision` (`src/pkg/github/legacy_decision_labels.go`)

**Configuration and implementation.** Fixed legacy spelling (`src/pkg/config/issue_filter.go`)

#### `needs-decision` (retired)

**Applies to:** Issues, PRs. **Kind:** Hard suppress until migrated.

Retired ([#12683](https://github.com/hivecommons/hive/issues/12683)): nothing writes it. The relay's `hive-open-issue --needs-decision` and the configured `project.issue_filter.hard_suppress_labels.needs_decision` / `hub.contribute_needs_decision_label` now default to `stage/045-needs-decision`; a configured legacy spelling (or `stage/085-needs-decision`) is upgraded. Migration as for `needs-direction`.

**Who applies it:** — (legacy).

**Checked by:** Issue stage reconciler (migration only); PR lanes read it as a hold modifier until gone. **When:** Issue stage reconciler.

**Release or override.** Migrated to `stage/045-needs-decision` (`src/pkg/github/legacy_decision_labels.go`)

**Configuration and implementation.** `hub.contribute_needs_decision_label` (`src/pkg/config/config.go`)

#### `claimed` (**retired → `stage/020-claimed`**), `preempted:<login>`, `hive/claimed-by-human` / `hive/claimed-by-<agent>` (the per-login `hive/claimed-by-<login>` is **retired**, read-only during migration)

**Applies to:** Issues. **Kind:** Display-only when the hive applies it; a claim when a person applies `hive/claimed-by-human` by hand.

A claim is a comment; the `claimed` label is a mirror Hive keeps in sync. Go claim gates use comments/assignees/ledger, not these labels - except on a forge-only hive, where the relay's `hive/claimed-by-*` label IS the claim record the enumeration reads (bounded by the issue's activity TTL). The one exception is a `hive/claimed-by-human` applied by hand (not by the hive App) on a hive with claims off: the contributor claim gate reads it as a person's claim, like a human assignee or `/claim` comment, and releases a live contributor lease for it ([#18899](https://github.com/hivecommons/hive/issues/18899)). With claims on, the label the hive wrote mirrors the ledger and the stage sweep removes it from an issue the ledger holds no live claim on and that carries no live `hive:claim` marker ([#24141](https://github.com/hivecommons/hive/issues/24141)). A `hive/claimed-by-human` a person with write access applied by hand is not a mirror there either: the sweep records it as that person's claim in the ledger instead of removing it, it holds every agent lane (an agent session under the person's own login included) for one `governor.claims.human_ttl_s` from when it was applied — or until `governor.claims.no_evidence_release_s` (default 30m) passes with no sign of the labeler's own work on the issue, when the hive releases the claim itself and takes the label off ([Claimed is a short state](../simple-workflow.md#claimed-is-a-short-state)) — and removing it by hand releases the claim ([#25982](https://github.com/hivecommons/hive/issues/25982), [Maintainer commands](../maintainer-commands.md#claiming-an-issue)).

**Replicas share one label.** A materialized replica (`scanner-2`, `scanner-3`, …) does not get its own `hive/claimed-by-<replica>` label: every replica of a lane writes the lane's single `hive/claimed-by-<base>` label (`scanner`). A `claim` request also runs the ledger's atomic `ClaimOnStart` gate *before* it writes that label, the stage fact or the start marker; a replica that loses the race is denied and backs off, so two autoscaled replicas can no longer both leave a claim label on one issue ([#21860](https://github.com/hivecommons/hive/issues/21860)). Stale debris from a replica that lost the race, or that was scaled out while holding a claim, is removed by the claim reconciler and the lapsed-claim sweep; the marker's `until=` still frees the issue when a replica dies.

**Who applies it:** Hive/claim flows.

**Checked by:** Claims/dashboard. **When:** Dashboard render.

**Release or override.** Cleared by claim flow or human

**Configuration and implementation.** `governor.claims.*` (`src/docs/dashboard.md:105-140`)

#### `hive/in-progress` (**retired → `stage/020-claimed` / `stage/030-pr-in-progress`**; the claim marker comment below remains the detection signal)

**Applies to:** Issues. **Kind:** Kick withhold while marker live; display.

States that a hive agent (normally the scanner) has started work on a PR for this issue ([#11841](https://github.com/hivecommons/hive/issues/11841)). Applied by `hive-open-issue claim` next to `hive/claimed-by-<agent>` in one label call, together with a bot comment carrying `<!-- hive:claim who=<agent> kind=agent hive=<spoke> at=<RFC3339> until=<at+agent TTL> -->` (the ledger's 🔒 comment carries the same `at=` when `governor.claims` is on). While the marker is live (`until` in the future) every hive scanning the repo withholds the issue from kicks, so two spokes never start the same issue; the `at=` instant is the start timestamp for per-repo SLA spans (`kicked → started → pr_opened`).

**Who applies it:** Hive.

**Checked by:** Agent claim relay, ledger mirror, enumeration sweep and dashboard in-progress band. **When:** Claim relay, ledger `OnClaimed`, enumeration sweep.

**Release or override.** Hive removes when the agent's PR opens (`hive-open-pr --issues`), when the ledger releases the agent claim, or at enumeration once PR evidence exists (`hive/covered-by-pr`, `hive/likely-done`, linked PRs) or the marker lapsed (default 2h `agent_ttl_s`); `governor.claims.label: false` disables it

**Configuration and implementation.** Fixed label (`src/pkg/github/issue_inprogress.go`, `src/cmd/hive/claimswire.go`)

## Gate evaluation

Most hard gates run before an agent sees work. GitHub issue enumeration reads labels in this order: standing meta issues are excluded first, then hold labels move the item to the Hold list, then exempt labels and issue-level `needs-human` filter it out, then `project.issue_filter.require_labels` admits or rejects the issue, and only then is it actionable (`src/pkg/github/client.go:955-1045`). Pull requests use the same hold-first enumeration for the PR Hold list (`src/pkg/github/client.go:1110-1165`). That means kick prompts, dashboard actionable counts, planning-from-label, and contributor offers normally inherit the same gate.

Some sweeps bypass that enumeration and list items themselves, but every one of them gates on the same hold predicate as enumeration (`Client.IsHeldLabels` / `Client.isHeld`, `src/pkg/github/client.go:1969-1977`, `src/pkg/github/client.go:2679-2681`), so the generic hold substrings and the exact dashboard `hive-pause/<hive-id>` label hold everywhere:

- Auto-merge sweeps reach it through the `Transport.IsHeldLabels` seam and skip held PRs; the self-authored sweep also skips `needs-human` before merging. On `hive-serialized` repos, a rejected PR is still handed to the lane with `FrontOnly: true`; the lane's own label policy (`defaultBlocked` in `src/pkg/mergelane/lane.go`: the hold family, `hive-pause/<hive-id>`, `do-not-merge*`) then lets a held front leave so the next waiting PR is promoted. A front rejected for another label (for example PR `needs-human` or `needs-rebase`) is not refused by that policy and still waits for the front timeout; other held PRs are never admitted. The queued sweep fetches the base branch only for serialized repos; the self-authored sweep reuses its list response (`rejectPrefilteredBeforeLane` and `rejectBeforeLane` in `src/pkg/github/automerge/automerge_sweep.go`).
- The task-list sweep skips a held issue before its exempt / issue `needs-human` gate, so a held issue is never commented on, relabelled, or closed by it (`src/pkg/github/task_list_sweep.go:893-900`).
- The SHA-hold sweep lists primary-repo `kind/bug` issues itself, adds literal `hold` plus a marker notice when no SHA is present (for reporters in `issue_filter.reporter_trust` trusted associations it adds the soft `issues.sha_hold_trusted_label`, default `needs-sha`, instead, #12002), and removes `hold` only when the current hold is its own: the newest `hold` label event is a `labeled` by the App bot and an App-authored SHA-hold notice was posted at or after it (`EnforceSHAHold` / `shaHoldIsOwn` in `src/pkg/github/client.go`).
- PR-request watching applies server-side PR holds after a PR is opened; the agent's `--label hold` flag is deliberately discarded by the wrapper (`src/pkg/github/pr_request_watcher.go:452-524`, `bin/hive-open-pr.sh:142-150`).
