# Hive Roadmap

A living document, updated by the maintainers as milestones land.
Direction-setting follows [GOVERNANCE.md](GOVERNANCE.md): items appear here
after discussion in public issues, and breaking changes go through the
supermajority process defined there.

This page covers the **release-line trajectory** - which lines are active
(v5, v6, v7), what v4 was, and how builds reach operators. For the detailed
near-term work plan (Now / Next / Later, item by item), see the
[public roadmap in the docs tree](src/docs/roadmap.md).

## Release lines at a glance

| Line | Branch | Status | Publishes channels |
| --- | --- | --- | --- |
| v4 | `v4` | Historical: retired from CI on 2026-12-11 by [#23260](https://github.com/hivecommons/hive/pull/23260); EOL reached 2026-12-21 and the line is closed (see [v4 section](#v4--maintenance-line)) | none (it published `v4-latest` and short-SHA tags only, [#7721](https://github.com/hivecommons/hive/issues/7721) Phase 1) |
| v5 | `v5` | Release line (cuts `v5.x.y` tags) | `v5-latest` only: it stopped retagging `candidate` with [#23194](https://github.com/hivecommons/hive/pull/23194) and stopped writing `latest` with [#25615](https://github.com/hivecommons/hive/pull/25615) ([#25245](https://github.com/hivecommons/hive/issues/25245)); lifecycle decided on [#26018](https://github.com/hivecommons/hive/issues/26018): feature freeze since 2026-12-23 ([#26399](https://github.com/hivecommons/hive/issues/26399)), EOL 2027-02-05 ([#26400](https://github.com/hivecommons/hive/issues/26400)), then CI retirement ([#26401](https://github.com/hivecommons/hive/issues/26401)) |
| v6 | `v6` (default) | Release line since 2026-11-07 (cuts `v6.x.y` tags, GitHub Releases and SBOMs from the branch; first tag `v6.0.0`); the #7563 dashboard-optional tracks are merged on the branch (see [v6 section](#v6--dashboard-optional-operation-line-open)) | `candidate` and `stable` (promoted from the v6 candidate), `latest` (moved with `stable`), plus `v6-latest` |
| v7 | `v7` | Release line since the #23260 re-cut (cuts `v7.x.y` tags); kept current with v6 by `v7-sync.yml`; edge-only by design (see [v7 section](#v7--crux-integration-line-edge-only)) | `edge` (plus `v7-latest`); its `docker.yml` case gives `v7` the `edge` channel |

Operators select a line by pointing a hive at a
[release channel](src/docs/release-channels.md) rather than a branch tag.

## v4 — Maintenance Line

> v4 was retired from CI on 2026-12-11 by [#23260](https://github.com/hivecommons/hive/pull/23260): it is no longer in `release_lines`. The section below is kept as a record of the policy while it ran; the end-of-life date it gives is superseded. The line reached its end of life on 2026-12-21 and the closure is recorded in the support-window bullet below.

v4 was the default branch and supported stable line until 2026-09-21, when
the channels were re-based onto v5 and `v5` became the default branch
([#7721](https://github.com/hivecommons/hive/issues/7721); the cut-over was
executed as an emergency exception to the announced sequencing — see the
deviation record at the top of that tracker and the post-hoc operator
notice, [#8105](https://github.com/hivecommons/hive/pull/8105)). v4 now
publishes no release channel: its builds carry `v4-latest` and short-SHA
tags only.

- Bug fixes, security fixes, dependency updates, docs, and operability
  improvements (for example, the operator TUI shipped here in August 2026).
- Continued hardening from the security-audit remediation backlog
  (see [SECURITY.md](SECURITY.md)).
- Structural or protocol-level changes do not land here directly; they go
  through the v5 RFC process first, keeping v4 low-risk to track.
- **Feature freeze — in effect since 2026-09-21** at v4 SHA `c354a5008`
  (policy accepted 2026-09-09,
  [#6346](https://github.com/hivecommons/hive/issues/6346); declaration:
  [#6016 comment](https://github.com/hivecommons/hive/issues/6016#issuecomment-5766618218)).
  The freeze was declared by Hub Admin decision ahead of the rows-green /
  2026-10-15 trigger, once every fleet spoke was on v5/v6 and the
  `stable`/`candidate`/`latest` channels had moved to v5. v4 now accepts
  security fixes and critical fixes only (PRs must carry `security`,
  `agent/security`, `priority/critical-urgent`, or `v4-freeze-exempt` to pass
  the required `freeze-gate` check), and v4→v5 movement is cherry-pick-only
  (no batch syncs), each cherry-pick carrying its own DCO-valid sign-off. See
  the
  [v4 lifecycle policy](https://github.com/hivecommons/hive/blob/v5/src/docs/v5-ga.md#v4-lifecycle-policy-accepted)
  section for the full accepted text.
- Support window (superseded: CI retired v4 on 2026-12-11, see the note above): **v4 was to reach end-of-life on 2026-12-21** - 90 days after
  the first stable v5 release (v5.0.0, 2026-09-21), the conventional
  security/critical support window. Until that date v4 receives security and
  critical fixes only (see the freeze rules above); after it, no further v4
  releases or image retags are produced, and operators still on v4 should
  follow the
  [v4→v5 migration guide](https://github.com/hivecommons/hive/blob/v5/src/docs/migration-v4-v5.md).
  The date was set on 2026-09-22
  ([#8168](https://github.com/hivecommons/hive/issues/8168)) once the
  [v5 GA readiness bar](https://github.com/hivecommons/hive/blob/v5/src/docs/v5-ga.md)
  tracker ([#6016](https://github.com/hivecommons/hive/issues/6016)) closed
  and v5.0.0 shipped, per the accepted lifecycle policy
  ([#6346](https://github.com/hivecommons/hive/issues/6346),
  [#6140](https://github.com/hivecommons/hive/issues/6140)); the operator
  notice thread is [#8105](https://github.com/hivecommons/hive/pull/8105).
  **Closed 2026-12-22** ([#26084](https://github.com/hivecommons/hive/issues/26084)):
  the EOL date passed with no releases, retags, or commits after 2026-12-09,
  and the accepted end state is the #23260 CI retirement plus the branch's
  surviving protection — `v4` still requires the `gate` and `freeze-gate`
  checks, which retired CI no longer reports, so no further commit can merge
  and the branch is read-only in effect. An explicit branch-protection lock
  remains available to a maintainer as optional hardening; it is not required
  for the line to be considered closed.

## v5 — Former Stable Line

v5 was the supported stable line (GitHub's default branch is now `v6`): from the
2026-09-21 cut-over ([#7721](https://github.com/hivecommons/hive/issues/7721)
Phases 1–3, releases v5.0.0–v5.2.0) until the #23260 re-cut, every green merge
to `v5` retagged `candidate` and `latest`, and `stable` advanced by digest
through the soak-gated promotion workflow. Since the re-cut `v6` owns
`candidate`, the promotion workflow moves `stable` and `latest` together, and
`v5` publishes only `v5-latest` (it stopped writing `latest` with #25615, closing
#25245). v5 still cuts `v5.x.y` tags until its end of life (lifecycle below).
Structural changes were gated by public
`[v5 RFC]` issues during development. Accepted workstreams:

- **Reviewer lane.** A dedicated agent role with authority to adjudicate
  escalated (`needs-human`) PRs, so the human-escalation queue has an
  owner instead of being a one-way door
  ([#5480](https://github.com/hivecommons/hive/issues/5480)). A first
  implementation is merged on `v5`
  ([#5485](https://github.com/hivecommons/hive/pull/5485)). Per
  governance, reviewer-lane output is advisory where a human-approval
  requirement exists — it never substitutes for one.
- **Formal verification of protocol invariants.** Promela/Spin models of
  protocol-shaped subsystems live in
  [`src/formal/`](https://github.com/hivecommons/hive/tree/v5/src/formal)
  on `v5`, wired as an opt-in quality-lane capability gated at ACMM L5
  ([#5512](https://github.com/hivecommons/hive/issues/5512),
  [#5518](https://github.com/hivecommons/hive/pull/5518)). The approach
  has already paid for itself: the first model proved a liveness violation
  in the escalation ledger — a PR could become red, open, and excluded
  from every lane at once ([#5511](https://github.com/hivecommons/hive/pull/5511)) —
  and the fix ([#5515](https://github.com/hivecommons/hive/pull/5515))
  flipped the violated properties to holding across millions of states.
  Goal: changes to modeled protocols update the corresponding model in
  the same PR.
- **Long-running runs and convergence generality.** The runs vocabulary is now
  documented in the
  [reference architecture](src/docs/architecture.md#archetypes-for-long-running-work):
  Oracle (`pkg/worksource`), Generator, Executor
  (`pkg/convergence/mutation`), and Gate (`pkg/convergence`), with Proof and
  Outcome as Gate inputs while the #8295 handoff/proof contract remains
  provisional. The convergence rollout definition of done is not merely "opens
  and merges PRs": the mutation, proof, and outcome path must be exercisable
  end to end by a workload that never opens a pull request, with the report-only
  audit campaign ([#8300](https://github.com/hivecommons/hive/issues/8300)) as
  the proving workload.
- **Channel-based release trains.** The three channels — `edge` (newest
  good build), `candidate` (awaiting soak), `stable` (promoted after
  soak) — exist as moving GHCR tags with enforced divergence: since the
  2026-09-21 re-base, `v5` builds published `candidate` (and `latest`); since the #23260
  re-cut, `v6` builds publish `candidate` and `v7` builds publish `edge`, the stable-promotion
  workflow advances `stable` and `latest` by digest from the v6 candidate after
  the soak/evidence/blocker/smoke gate (and reconciles `latest` when `stable`
  is already current), and `v5` publishes only `v5-latest` and no channel (it stopped retagging
  `candidate` with #23194 and writing `latest` with #25615); `v4` is
  retired. Remaining work is digest-verifiable deployment, so
  what a spoke runs is provable rather than inferred from a tag
  ([#26127](https://github.com/hivecommons/hive/issues/26127)). See
  [release channels](src/docs/release-channels.md).
- **Multi-spoke constellations.** A production external deployment
  (tunaos.org: a self-hosted hub coordinating two spokes at ACMM L5/L6
  across 43 repos, before its move to the hive-lite fork
  ([#26085](https://github.com/hivecommons/hive/issues/26085))) showed
  that large adopters need hub-level fleet visibility without making
  the hub a hard control plane. The accepted
  v5 constellation RFC anchors repo-claim overlap warnings (phase 1
  shipped in [#5705](https://github.com/hivecommons/hive/pull/5705)),
  spoke charters, fleet headroom, GitHub App budget display,
  shared-credential guidance, and route recommendations
  ([#5691](https://github.com/hivecommons/hive/issues/5691),
  [RFC doc](https://github.com/hivecommons/hive/blob/v5/docs/rfc-5691-constellation.md),
  [#5796](https://github.com/hivecommons/hive/pull/5796)).
  Phase 1 (repo-claim overlap warnings) shipped on v5; the five
  remaining slices, with their RFC-settled shapes — charters first,
  because a charter makes an overlap warning actionable — all merged
  to v6 on 2026-12-24: spoke charters
  ([#26196](https://github.com/hivecommons/hive/pull/26196)), fleet
  provider headroom
  ([#26737](https://github.com/hivecommons/hive/pull/26737)), GitHub
  App budget visibility
  ([#26772](https://github.com/hivecommons/hive/pull/26772)),
  shared-credential guidance
  ([#26658](https://github.com/hivecommons/hive/pull/26658)), and
  route recommendations
  ([#26849](https://github.com/hivecommons/hive/pull/26849)). The
  follow-ups tracker
  ([#26148](https://github.com/hivecommons/hive/issues/26148), closed
  as completed) is preserved as the record of those shapes, and the
  public roadmap records the direction as shipped
  ([src/docs/roadmap.md](src/docs/roadmap.md#now)). Cooperative
  budget negotiation stays deferred until steady-state evidence shows
  display and stagger are insufficient
  ([guidance](docs/constellation-github-app-budget.md)).
- **Per-repo policy scoping.** Decided on [#6208](https://github.com/hivecommons/hive/issues/6208) (closed 2026-09-09): one repo-scoped policy model for pause ([#6211](https://github.com/hivecommons/hive/issues/6211)) and per-repo agents ([#6215](https://github.com/hivecommons/hive/issues/6215)) is accepted and shipped — see [repo pause](src/docs/repo-pause.md) and [per-repo agents](src/docs/per-repo-agents.md); per-repo ACMM levels were **not** accepted (#6111 on hold, #6235 declined). Hive-wide ACMM remains the ceiling.
- **Commons contributor-onboarding health.** Named in September 2026,
  when five failures were open at once across the public Commons join
  funnel (`just contribute-tui` → `contribute-setup` → join a listed
  hive → working relay), the one path every new adopter exercises first
  ([#9244](https://github.com/hivecommons/hive/issues/9244)). Four were
  fixed ([#9151](https://github.com/hivecommons/hive/issues/9151) in
  [#9290](https://github.com/hivecommons/hive/pull/9290);
  [#9232](https://github.com/hivecommons/hive/issues/9232) and
  [#9239](https://github.com/hivecommons/hive/issues/9239) in
  [#9252](https://github.com/hivecommons/hive/pull/9252);
  [#9241](https://github.com/hivecommons/hive/issues/9241) in
  [#9508](https://github.com/hivecommons/hive/pull/9508)). The fifth,
  listed hives being unreachable from a public client
  ([#9233](https://github.com/hivecommons/hive/issues/9233)), was closed
  without a code change and recurred
  ([#23490](https://github.com/hivecommons/hive/issues/23490)); the hub
  then gained a reachability probe that hides dead hives from
  `/contribute`
  ([#23621](https://github.com/hivecommons/hive/pull/23621),
  [#23632](https://github.com/hivecommons/hive/pull/23632)). The gap is
  **not closed**: on 2026-12-29 the page still listed hive portals that
  timed out from public clients, and the probe forgets its results when
  the hub restarts
  ([#28124](https://github.com/hivecommons/hive/issues/28124)).
  Disposition
  ([#28078](https://github.com/hivecommons/hive/issues/28078)): the
  failures were handled one at a time rather than as a workstream, and
  funnel health gets a standing signal — a scheduled check from outside
  the hub ([#28125](https://github.com/hivecommons/hive/issues/28125),
  built as `.github/workflows/contribute-funnel-canary.yml` in
  [#29125](https://github.com/hivecommons/hive/issues/29125)).
- **Backend capacity, model inventory, and placement.** The same
  multi-spoke evidence made provider quota and model availability the
  practical constraint on splitting a hive. The accepted v5 capacity RFC
  makes backend choice an operator-controlled placement problem with
  normalized capacity readings, authoritative model inventory where
  available, tier floors, scoped limit handling, and opt-in pacing /
  placement policy
  ([#5698](https://github.com/hivecommons/hive/issues/5698),
  [RFC doc](https://github.com/hivecommons/hive/blob/v5/docs/rfc-5698-backend-capacity-model-inventory-placement.md),
  [#5784](https://github.com/hivecommons/hive/pull/5784)). #5698 closed when
  the RFC document landed. Capacity readings, hub-side aggregation and opt-in
  failover have shipped since; tier floors, shared model inventory, placement
  and pacing have not, and are tracked in
  [#28191](https://github.com/hivecommons/hive/issues/28191).
- **Capability-aware contributor task assignment.** Parked (2026-12-22,
  [#26067](https://github.com/hivecommons/hive/issues/26067)) — the design is
  written down but not adopted, and its five decisions (benchmark source and
  licensing, acceptable model-only proxies, where task assessments and
  maintainer overrides live, how contributor-offered inventory extends the
  shared v5 contracts, and which launch paths may select automatically)
  are left unsettled with no owner advancing them: current effort is on the
  v6/v7 release lines, so the proposal stays proposal-only until multi-spoke
  fleets report capability-mismatch pain. Revisit means settling those five
  decisions in the open and opening a fresh implementation-decomposition
  issue that cites the merged RFC directly, as the #6825 close calls for.
  Extends the capacity RFC above to contributor-owned
  resources: match a task's assessed capability requirement against the
  configurations a contributor has *offered*, advisory first, with automatic
  selection a later opt-in. Keeps imported benchmark evidence separate from
  adopted policy, and keeps model capability distinct from backend support
  tier and contributor trust
  ([#6825](https://github.com/hivecommons/hive/issues/6825),
  [RFC doc](docs/rfc-6825-capability-aware-contributor-task-assignment.md)).

**Feature freeze — in effect since 2026-12-23**, the date of the owner
decision on [#26018](https://github.com/hivecommons/hive/issues/26018)
(Option A: apply the v4 precedent,
[#6346](https://github.com/hivecommons/hive/issues/6346); execution tracker
[#26399](https://github.com/hivecommons/hive/issues/26399)). The freeze is
armed by the `V5_FEATURE_FREEZE` repository variable, which the freeze
marshal sets to the v5 SHA and date at the freeze line. From that moment v5
accepts **security fixes and critical fixes only** (a PR targeting `v5` must
carry `security`, `agent/security`, `priority/critical-urgent`, or
`v5-freeze-exempt` to pass the required `freeze-gate` check), and v5→v6
movement is **cherry-pick-only** — no batch syncs: `v6-topup.yml` disables
itself behind the same variable, and each cherry-pick carries its own
DCO-valid `Signed-off-by`. Support window: v5 reaches end-of-life on
**2027-02-05** (90 days after the v6 line cut, 2026-11-07); a v5→v6
migration guide and the eventual CI retirement each get their own tracker
under the same decision.

The [v5 GA readiness bar](https://github.com/hivecommons/hive/blob/v5/src/docs/v5-ga.md)
(live tracker: [#6016](https://github.com/hivecommons/hive/issues/6016),
closed 2026-09-21) governed this line's promotion to `stable`; the
post-hoc soak evidence for the emergency promotion is recorded in
[#8062](https://github.com/hivecommons/hive/issues/8062).

### v5 lifecycle (decided 2026-12-23)

The owner decision on [#26018](https://github.com/hivecommons/hive/issues/26018) (Option A) applies the v4
precedent to v5 — the feature freeze of
[#6346](https://github.com/hivecommons/hive/issues/6346), the 90-day support window of
[#8168](https://github.com/hivecommons/hive/issues/8168), and the CI retirement of
[#23260](https://github.com/hivecommons/hive/pull/23260):

- **Feature freeze — declared 2026-12-23**, the date of the decision
  ([#26399](https://github.com/hivecommons/hive/issues/26399)). v5 now accepts security fixes and critical fixes
  only, and v5→v6 movement is cherry-pick-only, each cherry-pick carrying its
  own DCO-valid sign-off. New features land on `v6`. Enforcement mirrors v4's:
  a required `freeze-gate` check on `v5` that passes only for PRs labelled
  `security`, `agent/security`, `priority/critical-urgent` or
  `v5-freeze-exempt`; until the gate is carried to `v5` and the check
  marked required ([#26399](https://github.com/hivecommons/hive/issues/26399)),
  reviewers apply the rule by hand.
- **Support window: v5 reaches end-of-life on 2027-02-05** — 90 days after
  the v6 line cut (2026-11-07; `CHANGELOG.md` dates the v6.0.0 release
  2026-11-08), the same window
  v4 had ([#26400](https://github.com/hivecommons/hive/issues/26400)). Until that date v5 receives security and
  critical fixes only; after it, no further `v5.x.y` tags or `v5-latest`
  retags are produced. Operators still on `v5-latest`, a v5 short-SHA tag or
  manifests copied from the v5 branch should follow the
  [v5→v6 migration guide](src/docs/migration-v5-v6.md).
- **CI retirement** follows the EOL: `v5` leaves `release_lines` and the
  workflows that still build it, and the branch keeps its protection so no
  further commit can merge, the v4 end state of
  [#26084](https://github.com/hivecommons/hive/issues/26084) ([#26401](https://github.com/hivecommons/hive/issues/26401)).

## v6 — Dashboard-Optional Operation (line open)

The `v6` branch was opened by maintainer decision on 2026-09-18, cut from
v5 at `c66a944bd`. This supersedes the earlier "designation, not a line"
policy for this section: v6-targeted implementation PRs are in scope **on
the `v6` branch only** — they remain out of scope on v4 and v5. While v5
was open, v6 tracked it through the same forward-merge convention; since
the v5 feature freeze (2026-12-23, [#26018](https://github.com/hivecommons/hive/issues/26018))
v5 → v6 movement is cherry-pick-only — see
[v5 lifecycle](#v5-lifecycle-decided-2026-12-23) above and
[#26399](https://github.com/hivecommons/hive/issues/26399).
The epic that tracked the whole line,
[#7563](https://github.com/hivecommons/hive/issues/7563), closed as completed
on 2026-11-14 (with the operator waiving several live exercises — see
the release-bar note below).

**Priority relative to v5 GA — resolved.** This gate is satisfied: the v5
GA bar tracker ([#6016](https://github.com/hivecommons/hive/issues/6016))
closed on 2026-09-21 and the channel re-base shipped the same day
([#7721](https://github.com/hivecommons/hive/issues/7721) Phases 1–3, with
the emergency-exception deviation recorded on that tracker). `v6` now
publishes the `candidate` channel, and v6 work no longer queues behind v5 GA
evidence. The line's own release bar is
[`src/docs/v6-readiness.md`](https://github.com/hivecommons/hive/blob/v6/src/docs/v6-readiness.md);
the epic that tracked it
([#7563](https://github.com/hivecommons/hive/issues/7563) §v6 readiness bar)
closed as completed on 2026-11-14 with every guard-invariant conformance row
checked and these live exercises waived by the operator ("Not exercised live,
closing anyway per operator"): Slack, Discord reconnect, Teams / Matrix /
Telegram, Email escalation, Push / on-call. Inbound reply-to-act was later
descoped on [#26030](https://github.com/hivecommons/hive/issues/26030), so
there is no pending reply round-trip. The shipped-surface exercises, and the
GitHub Actions OIDC dispatch that was skipped as optional, are scheduled in
[#28064](https://github.com/hivecommons/hive/issues/28064) now that `v6` owns
the `stable` promotion.
(Original sequencing decision: [#7577](https://github.com/hivecommons/hive/issues/7577);
v4 freeze policy: [#6346](https://github.com/hivecommons/hive/issues/6346).)

**Known gaps ahead of promotion.** The GA/release-workflow path resolved with
the re-cut — `tagged-release.yml`, `promote-stable.yml`, and
`.github/release-lines.yml` all carry `v6` now, so a green readiness bar
promotes through the normal channel path
([#9154](https://github.com/hivecommons/hive/issues/9154); see the GA note at
the end of this section). A fast-growing
bug backlog has appeared across nearly every shipped chat surface and is
not reflected in the readiness bar's conformance checkmarks
([#9227](https://github.com/hivecommons/hive/issues/9227),
[#9245](https://github.com/hivecommons/hive/issues/9245)), and the
resulting bugfix-PR volume has produced a merge-conflict pileup, with most
open `v6` PRs colliding on the same few hotspot files
([#9319](https://github.com/hivecommons/hive/issues/9319)).

**Theme.** Every operator interaction the dashboard offers should be
reachable from the places humans already are — a GitHub thread, a chat
workspace, an inbox, a phone. The dashboard remains the richest surface,
never the only one.

**Guard invariant (non-negotiable).** Every non-dashboard surface routes
through the *same* authorization and safety machinery: the dashboard role
floor, the mode ladder and capabilities checked at the proxy, `Converse`
for replies, `ioscan` enforcement on all inbound text, and canary/secret
scrubbing on all outbound text. No surface grows its own authz.

Workstreams (details and sequencing in
[#7563](https://github.com/hivecommons/hive/issues/7563)). **Status below is
`v6`-branch status, not a stable-release claim** — none of this code exists
on `v4` or `v5`. Since the #23260 re-cut, `candidate` (and `stable`, promoted
from it) is built from `v6` and `edge` from `v7` (v6 plus crux), so operators
on any of those channels run these surfaces; only operators pinned to the v5
line (`v5-latest`, its only channel since #25615) do not have them:

- **`pkg/chat` spine** — the transport-agnostic core of the Discord bot
  (command router, dashboard REST/SSE client, notification fan-out) so every
  chat backend shares one implementation. **Merged on `v6`**
  ([#7572](https://github.com/hivecommons/hive/pull/7572)); `pkg/discord`
  became transport-only in the same PR.
- **Discord fix** — reconnect/backoff contract, heartbeat watchdog, and
  parity with the operator surfaces the bot predates. **Merged on `v6`**
  ([#7586](https://github.com/hivecommons/hive/pull/7586)), as reconnect and
  cancellation parity across every backend rather than a Discord-only fix.
- **Slack** — Socket Mode first (works from pull-only clusters with no
  public URL). **Socket Mode merged on
  `v6`** ([#7585](https://github.com/hivecommons/hive/pull/7585),
  [design doc](src/docs/design/slack-integration.md)). The Events API
  accelerator is **not built and not scheduled**: revisit it only on operator
  demand for slash commands or faster ingress from a deployment with a public
  HTTPS endpoint, through a new tracked proposal.
- **GitHub @-mention triggers** — a human summons an agent by mentioning
  the App on an issue or PR, mirroring the existing Linear inbound-mention
  path ([#7483](https://github.com/hivecommons/hive/issues/7483),
  [design doc](src/docs/design/github-mention-triggers.md)). **All three
  phases merged on `v6`** — poller and guards
  ([#7582](https://github.com/hivecommons/hive/pull/7582)), in-thread replies
  through `Converse` ([#7597](https://github.com/hivecommons/hive/pull/7597)),
  webhook accelerator ([#7623](https://github.com/hivecommons/hive/pull/7623))
  — which is also what makes GitHub Mobile a hive remote on that line.
- **More chat backends** — Microsoft Teams, Matrix, Telegram, as
  `chat.Backend` implementations on the spine. **All three merged on `v6`**
  ([#7621](https://github.com/hivecommons/hive/pull/7621),
  [#7617](https://github.com/hivecommons/hive/pull/7617),
  [#7616](https://github.com/hivecommons/hive/pull/7616)).
- **Escalation surfaces** — email (outbound digest and HUMAN DECISION
  NEEDED escalation) and push/on-call
  (ntfy / Pushover / PagerDuty) so a `requires_human` verdict pages a
  person instead of waiting in a queue. **Outbound merged on `v6`**
  ([#7618](https://github.com/hivecommons/hive/pull/7618),
  [design doc](src/docs/design/escalation-surfaces.md)): `pkg/escalate`
  severity routing, SMTP sink with daily digest, and the three push sinks.
  Email and push are notify-only. Inbound reply-to-act was **descoped by
  owner decision** on
  [#26030](https://github.com/hivecommons/hive/issues/26030); reopen it only
  with a concrete authenticated design. Operators act through the linked,
  authenticated GitHub, dashboard, or chat path.

Beyond the dashboard-optional theme, the line has begun accepting new
tracks by RFC, each measured against the same readiness bar
([`v6-readiness.md`](src/docs/v6-readiness.md) §4 Scope discipline, the standing
rules since [#7563](https://github.com/hivecommons/hive/issues/7563) closed):

- **Task-scoped MCP** — expose the hive's view of a task (issue, PR,
  advisory context) to contributor agents as a Model Context Protocol
  endpoint, so the environment is queried rather than pasted into prompts
  ([#8033](https://github.com/hivecommons/hive/issues/8033),
  [design doc](https://github.com/hivecommons/hive/blob/v6/src/docs/design/task-mcp.md)).
  **Phases 1–3 merged on `v6`**: Phase 1
  ([#8164](https://github.com/hivecommons/hive/pull/8164),
  [#8177](https://github.com/hivecommons/hive/pull/8177),
  [#8179](https://github.com/hivecommons/hive/pull/8179)) — `pkg/taskmcp`,
  the `/api/contribute/mcp` endpoint, agent-manager wiring, and the
  `task_context`, `context_bundle`, `related_work` and `ci_health` tools;
  Phase 2 (lease-scoped auth for remote contributors,
  [#8228](https://github.com/hivecommons/hive/pull/8228)); Phase 3 (repo
  tools, [#8244](https://github.com/hivecommons/hive/pull/8244)). The RFC
  closed on 2026-09-22 with the first live token-delta measurement, and
  the remaining saving — eliding stuffed issue/PR lists when the MCP
  pointer is present ([#8261](https://github.com/hivecommons/hive/issues/8261)) —
  shipped in [#8272](https://github.com/hivecommons/hive/pull/8272).
- **Operator-facing admin MCP** — expose hive administration as Model Context
  Protocol tools so an operator administers a hive by talking to an assistant
  instead of driving the dashboard: an MCP endpoint on the dashboard mux plus a
  stdio `cmd/` binary beside it, both thin shells over one transport-agnostic
  tool package, reaching the hive over the dashboard REST API with a dashboard
  token ([#8697](https://github.com/hivecommons/hive/issues/8697),
  [design doc](https://github.com/hivecommons/hive/blob/v6/src/docs/design/admin-mcp.md)).
  **Merged on v6:** the dashboard endpoint, the `hive-admin-mcp` stdio binary, the read tools and the preview-and-confirm write operations ([#8699](https://github.com/hivecommons/hive/issues/8699), [#9160](https://github.com/hivecommons/hive/issues/9160)–[#9163](https://github.com/hivecommons/hive/issues/9163)); operator setup is in [admin-mcp.md](src/docs/admin-mcp.md). Phase 0
  ([#8698](https://github.com/hivecommons/hive/issues/8698)) closes the one gap
  in the line's guard invariant — `handleKick` runs no `ioscan`, so a kick
  prompt in the request body reaches the agent unscanned for every caller, the
  dashboard's own Kick button included. Phase 1
  ([#8699](https://github.com/hivecommons/hive/issues/8699)) is the tool package,
  both transports, and the refusal contract; later phases add the read surface,
  the preview-and-confirm write contract, and the operations themselves.
- **Standby contributors** — a lane paused for budget hands its queue to
  volunteer contributors, behind a model floor
  ([#7629](https://github.com/hivecommons/hive/issues/7629),
  [design doc](https://github.com/hivecommons/hive/blob/v6/src/docs/design/standby-contributors.md),
  [RFC doc](https://github.com/hivecommons/hive/blob/v6/docs/rfc-7629-standby-contributors.md)).
  **S0–S8 merged on `v6`** (design
  [#8038](https://github.com/hivecommons/hive/pull/8038); config floor,
  matcher, manual dispatch, outcome ledger and suspend rule, item-tier
  matching: [#8083](https://github.com/hivecommons/hive/pull/8083)–[#8163](https://github.com/hivecommons/hive/pull/8163);
  automatic dispatch: [#8633](https://github.com/hivecommons/hive/pull/8633)).
  The RFC closed on 2026-09-24 with the live-hive runbook evidence S8 was
  gated on: an isolated LKE v6 hive proved opt-in auto dispatch end to end
  and restored `auto_dispatch` to `false` after capture, and a second
  self-hosted S5/S6 run followed
  ([#7563](https://github.com/hivecommons/hive/issues/7563)). Automatic
  dispatch stays opt-in per lane and off by default, per the design.
- **Long-running runs** — a spec, plan or implement stage, or an audit
  campaign, modelled as one task lease whose stage advances by generation,
  with admission, verification and publication as three separate gates and
  Unknown as a real state. Umbrella epic
  [#8290](https://github.com/hivecommons/hive/issues/8290) gathers three
  design homes that stay open:
  [#7620](https://github.com/hivecommons/hive/issues/7620) archetype
  vocabulary, [#8201](https://github.com/hivecommons/hive/issues/8201)
  external-workflow admission contract, and
  [#8227](https://github.com/hivecommons/hive/issues/8227) Spektacular under
  Hive orchestration. **Spine landed on v5, surfaces landed on v6**: the
  convergence-layer prerequisites
  ([#8287](https://github.com/hivecommons/hive/issues/8287),
  [#8288](https://github.com/hivecommons/hive/issues/8288)), the lease
  `stage` field, the `stage_completed` hook handoff and the read-only
  `GET /api/runs` projection are in v5; chat checkpoint approvals, the
  dashboard and TUI Runs panes, hub-health run verdicts and the GitHub
  status-comment/receipt surfaces are in v6. The #8201 Gate 0 option is
  decided (contributor protocol plus a durable external-execution binding,
  one bounded workflow, report-only, no publication credentials; record in
  [#8302](https://github.com/hivecommons/hive/issues/8302)), and **Gate 1
  shipped on v5 on 2026-09-23**
  ([#8361](https://github.com/hivecommons/hive/issues/8361), merged via
  [#8404](https://github.com/hivecommons/hive/pull/8404)): the
  engine-neutral external-execution contract in `pkg/extwork` plus a Flue
  adapter proving #8201 against a foreign durable-workflow engine — keyed
  admission with the task lease as the authority record, five-state
  observation with Unknown real, digest-verified receipt fetch, and
  crash-window recovery by pinned incarnation. The pilot stays report-only
  with no publication credentials, defaults off behind
  `runs.external.flue`, and the adapter links into the binary only under
  the `extwork_flue` build tag. **Two proving workloads have landed**: the
  report-only audit campaign
  ([#8300](https://github.com/hivecommons/hive/issues/8300)), and the
  Crustify/Wavefront migration-graph work source
  ([#8362](https://github.com/hivecommons/hive/issues/8362), closed) — a
  `pkg/worksource` oracle that reads a Wavefront dependency graph, admits
  ready nodes as run stages
  ([#8392](https://github.com/hivecommons/hive/pull/8392)), records
  completed items back into the graph
  ([#8525](https://github.com/hivecommons/hive/pull/8525)) and exposes
  per-run burndown through `GET /api/runs`
  ([#8552](https://github.com/hivecommons/hive/pull/8552)), with a
  scheduled smoke canary against a real graph
  ([#8521](https://github.com/hivecommons/hive/pull/8521)). Both were
  exercised live on 2026-09-23 with evidence recorded on the acceptance
  tracker [#8466](https://github.com/hivecommons/hive/issues/8466), which
  is the remaining work that proves Flue, Crustify/Wavefront and
  Spektacular together. A cross-repo audit index landed on 2026-09-24
  ([#8617](https://github.com/hivecommons/hive/issues/8617), shipped via
  [#8621](https://github.com/hivecommons/hive/pull/8621)): an owner-gated,
  read-only `GET /api/runs/audit` join over the existing audit log,
  timeline, lease-receipt and plan-epic artifacts, with the retention and
  `expired`/`Unknown` marker contract documented rather than a new store —
  giving operators one query surface across the report-only campaigns
  above. Remaining constituents
  (#8301–#8319, #8345–#8364) are ticked off on #8290 as they merge; no
  store, CRD, DSL or GitHub credentials are added to the pilot and every
  surface goes through the existing guard invariant.
- Named for later, not scheduled: Jira (mirroring the Linear agent), an
  IDE extension over the dashboard API, a subscribable calendar feed of
  scheduled kicks.

With the dashboard-optional tracks merged, what *that theme* still owed was
**release-path evidence**, while the line itself stays open to new tracks
entering via RFC (as the two above did): `v6` has published a channel since
2026-09-21 ([#8060](https://github.com/hivecommons/hive/pull/8060)) — `edge`
until the [#23260](https://github.com/hivecommons/hive/pull/23260) re-cut
moved it to `v7`, `candidate` since — and after that re-cut `v6` also owns
the soak-gated `stable`/`latest` promotion, so these surfaces reach operators
tracking `candidate` and `stable` alike. The release-path evidence is decided:
the line's promotion bar
[`src/docs/v6-readiness.md`](https://github.com/hivecommons/hive/blob/v6/src/docs/v6-readiness.md)
records guard-invariant conformance rows checked for every shipped surface,
live exercises passed with linked evidence for GitHub @-mention, GitHub
Actions trigger (comment relay), dashboard chat, operator admin MCP, runs via
chat and the serialized merge lane, and the other chat and escalation live
exercises **waived by the operator at the 2026-11-14 epic close** ("Not
exercised live, closing anyway per operator" — Slack, Discord reconnect, Teams / Matrix /
Telegram, Email escalation, Push / on-call;
[#7563](https://github.com/hivecommons/hive/issues/7563#issuecomment-6868458831)),
with those shipped-surface round-trips, plus the still-open GitHub Actions
OIDC dispatch, scheduled in
[#28064](https://github.com/hivecommons/hive/issues/28064).

**Known gap, since closed by the re-cut: `v6` was not yet a release line
when the dangerous part was fixed.** The silent-mismerge risk once described
here — `tagged-release.yml`
and `promote-stable.yml` hardcoded to `v5` regardless of which branch
triggered them — is resolved: both workflows now derive
`RELEASE_LINE`/`RELEASE_BRANCH` from `github.ref_name` and refuse to run
unless that branch is in `.github/release-lines.yml`'s `release_lines` list,
via a new `check-release-lines.sh --is-release-line` guard
([#9154](https://github.com/hivecommons/hive/issues/9154), fixed by
[#9307](https://github.com/hivecommons/hive/pull/9307) on `v6`). What
was true then (historical): `release_lines` was `[v4, v5]` and `docker.yml`'s
`v6` rows only published `edge`. That gate has since been flipped: `v6` is a
release line, `release_lines` is now `[v5, v6, v7]`, and `v6` publishes
`candidate` and owns `stable` promotion (#23193, #23216, #23260). The readiness-runbook gap is resolved
([#9200](https://github.com/hivecommons/hive/issues/9200), closed). The
rollup tracker [#9227](https://github.com/hivecommons/hive/issues/9227) was
closed 2026-10-03 as consolidated; the go/no-go on flipping the gate was
taken and recorded on the v6 epic's GA-cut checklist
([#7563](https://github.com/hivecommons/hive/issues/7563), closed 2026-11-14).

## v7 — Crux Integration Line (edge only)

The `v7` branch became a release line in the
[#23260](https://github.com/hivecommons/hive/pull/23260) re-cut that retired
v4: `release_lines` is `[v5, v6, v7]`, every green merge to `v7` publishes
the `edge` channel (plus `v7-latest` and the immutable short-SHA tag), and
the same continuous-delivery machinery as the other lines cuts `v7.x.y` tags
from it. Unlike v6, it entered `release_lines` at cut time with no readiness
bar of its own; this section states its purpose, promotion bar and naming
boundary up front rather than retrofitting them later
([#26043](https://github.com/hivecommons/hive/issues/26043)).

**Theme.** v7 is **v6 plus crux** — the line where the agent runtime is
consumed as an external module. Its only intentional divergence from v6 is
the Crux module cut
([#22792](https://github.com/hivecommons/hive/pull/22792),
[#23243](https://github.com/hivecommons/hive/pull/23243),
[#23341](https://github.com/hivecommons/hive/pull/23341)):
`src/crux` is deleted on `v7` and consumed as the external
`github.com/hivecommons/crux` module, whose main branch has been the source
of truth since the in-repo mirror retired
([#23890](https://github.com/hivecommons/hive/pull/23890)). Everything else
on `v7` arrives from `v6`: [`v7-sync.yml`](.github/workflows/v7-sync.yml)
forward-merges every v6 push with `--no-ff` (a real merge commit keeps v6's
history reachable; a squash would make every later sync replay the whole
range, the
[#18931](https://github.com/hivecommons/hive/issues/18931) lesson), a daily
schedule is the safety net, and when the merge conflicts on the Crux cut the
resolver ([`v7-sync-resolve.sh`](.github/scripts/v7-sync-resolve.sh)) applies
it mechanically — keep v7's deletions, take v6's side everywhere else,
rewrite the imports, and prove the result differs from v6 only by that
rewrite; anything it cannot resolve fails loudly for a maintainer rather
than guessing. Crux work itself keeps flowing on the v6 side (for example
the session-backend seam port
[#25974](https://github.com/hivecommons/hive/pull/25974)) and reaches `v7`
through the pin: the stale-pin cycle ports the v6 `src/crux` window to
`hivecommons/crux` one commit at a time and bumps the v7 pin
([#24038](https://github.com/hivecommons/hive/issues/24038),
[#27573](https://github.com/hivecommons/hive/issues/27573)), or re-bumps to
main's tip when the window was already ported by hand
([#25247](https://github.com/hivecommons/hive/pull/25247)). When only part
of the window applies, it pushes a `(partial)` port PR that names the
commits needing a hand port, leaves the pin alone and stops for a person.

**What `edge` promises here.** `edge` is the newest good build of the line
with no soak period (see
[release channels](src/docs/release-channels.md)), so an operator tracking
`edge` runs v7 builds as active-development images — including every
dashboard-optional surface the v6 section describes, ahead of
`candidate`/`stable`. `v7` is never the default branch, and nothing on it is
a stability claim.

**Readiness bar (graduation beyond `edge`).** v6 was held out of
`release_lines` until its GA gate was deliberately flipped (the
[#9227](https://github.com/hivecommons/hive/issues/9227) go/no-go on the
[#7563](https://github.com/hivecommons/hive/issues/7563) GA-cut checklist).
v7 adopts the same shape from here on:

- v7 is **edge-only by default**. It owns no soak-gated channel
  (`candidate`, `stable`), is never the default branch, and moves beyond
  `edge` only by an explicit maintainer gate-flip go/no-go recorded on a
  tracker, in the #9227 pattern — never by drift.
- The bar such a flip would measure, in order:
  1. **v6's own graduation holds.** v7's content is v6's content plus the
     Crux substitution, so v7 cannot graduate past a bar v6 has not itself
     passed ([v6 readiness bar](src/docs/v6-readiness.md), which records the
     passed live exercises, the operator's 2026-11-14 waiver, and
     the catch-up tracker
     [#28064](https://github.com/hivecommons/hive/issues/28064)).
  2. **The substitution is proven, not assumed.** The sync's per-run
     invariants — the tree builds and vets clean, differs from v6 only by
     the Crux rewrite, and carries a regenerated NOTICE — have held
     continuously, with no unresolved human-signal conflict parked on the
     line.
  3. **v7-first content beyond the substitution carries its own readiness
     rows.** Work that lands only on `v7` (rather than arriving from v6)
     gets conformance and evidence rows in the pattern of
     [`src/docs/v6-readiness.md`](src/docs/v6-readiness.md) before it
     counts toward promotion; today there is none beyond the module cut
     itself.
- Until that flip, a `v7.x.y` tag is still an edge image: the tag is
  immutable, but it marks a continuous-delivery build of an integration
  line, not a release with a support posture.

**Held RFCs that carry the v7 name.** Two held design RFCs —
[#17091](https://github.com/hivecommons/hive/issues/17091) (Hive for teams)
and [#18464](https://github.com/hivecommons/hive/issues/18464) (non-CLI
backends / hive-lite) — predate the re-cut and use "v7" to name a *future
major version's theme*, not this branch. Both are labelled `hold`
(stage 005-excluded); nothing in either is accepted for implementation, and
#18464's self-contained library slices deliberately merge on `v6` ahead of
any decision. In this roadmap, "v7" means the branch and release line
described in this section, and the two RFCs are candidate themes for a
future line, whenever one is cut for them. If either RFC is unheld, its
target must be re-anchored before implementation — restated against the
line that will actually carry it, and renamed or renumbered if that is not
this one — so that "v7" keeps a single meaning. Until then the collision is
documentation-only, and this note is the reconciliation.

## Hosted Hive Hub

The hosted hub at [hive.hivecommons.dev](https://hive.hivecommons.dev) is the
project's zero-friction on-ramp: OAuth-protected dashboards, a public
registry, cross-hive leaderboards, and provisioned hives with no cluster
required. It is developed in this repo (`src/pkg/hub/`) and has recently
absorbed significant work — hosted-hive provisioning and admin tooling,
multi-login, the fleet wildcard certificate for provisioned spokes
([#5981](https://github.com/hivecommons/hive/pull/5981)), and the domain
cutover to `hive.hivecommons.dev`
([#5955](https://github.com/hivecommons/hive/pull/5955), see
[UPGRADE.md](UPGRADE.md)).

Direction:

- **Hosted is the funnel, self-hosted is the destination.** The hosted hub
  exists to let adopters evaluate and run small hives without
  infrastructure; larger fleets are expected to move to a self-hosted hub.
  There is no supported end-to-end migration to another hub: an owner
  spoke backup carries the hive's config and bead ledger, but gateway keys
  and the hub's records of the hive stay behind. The runbook for moving a
  hive onto your own infrastructure is
  [hosted-hub.md](src/docs/hosted-hub.md#6-graduating-from-the-hosted-hub).
  Feature work lands in the shared codebase so both deployments stay
  equivalent.
- **Fleet features land on the hosted hub first.** The v5 constellation
  ([#5691](https://github.com/hivecommons/hive/issues/5691)) and backend
  capacity/placement ([#5698](https://github.com/hivecommons/hive/issues/5698))
  workstreams are exercised by the hosted fleet before they are
  recommended to self-hosted operators. The constellation's five v6
  slices (shipped 2026-12-24) get that exercise through the
  hosted-fleet validation tracker
  ([#28063](https://github.com/hivecommons/hive/issues/28063)) — one
  live exercise per surface — before the roadmap's multi-spoke row
  recommends them to self-hosted operators.
- **Best-effort service, explicit expectations.** The hosted hub carries
  no SLA today; treat hosted hives as evaluation-grade unless an operator
  makes a separate commitment. Account creation is OAuth/OIDC-backed and
  passwordless, new non-admin users have no self-service hosted quota until
  an admin grants it, and admins may block or delete hub account records
  (`src/pkg/hub/saas.go`). Tenancy is bounded by per-user quota
  (`SaaSUser.SaaSQuota`), per-cluster `max_hives`, placeholder-pool
  `pool_min`/`pool_target`, and the live Scale Controls defaults in
  `src/pkg/hub/scale_settings.go`; provisioning throughput is bounded by
  `HIVE_PROVISION_WORKERS` / `HIVE_PROVISION_PER_CLUSTER`
  (`src/pkg/hub/provision_queue.go`). Data retention is operational rather
  than SLA-backed: hub user and hive records live under `/data/saas`, usage
  history is capped by `usageSnapshotMaxPoints`, timeline history by
  `timelineMaxEvents`, and unconfigured or inactive hosted hives may be
  reclaimed to free capacity. Operational docs live in
  [hosted-hub.md](src/docs/hosted-hub.md),
  [manual-provisioning.md](src/docs/manual-provisioning.md),
  [hub-deployment.md](src/docs/hub-deployment.md),
  [spoke-wildcard-tls.md](src/docs/spoke-wildcard-tls.md), and
  [troubleshooting.md](src/docs/troubleshooting.md).

## Community forks (hive-lite)

This records what actually runs at the project's flagship production adopter
and how the project positions itself toward the fork, so the steering
documents stop describing the pre-switch constellation. tunaos.org tore
down its full hive on 2026-12-17 and moved the same fleet to **hive-lite**,
a lightweight
community fork maintained in the tuna-os org and reviewed in the open RFC
[#24964](https://github.com/hivecommons/hive/issues/24964) (that thread also
carries the lite-era throughput evidence and the member design review).
[ADOPTERS.md](ADOPTERS.md) describes both eras of that deployment. This is
a different thing from [lite
enrollment](src/docs/lite-enrollment.md), Hive's own zero-secret on-ramp,
which is unchanged.

Positioning, recorded per the #24964 member reviews:

- **A community fork, not a Hive product.** hive-lite is not maintained,
  tracked, or shipped by this repository, and it is not a Hive release line
  or tier. Nothing here commits Hive to its roadmap.
- **On-ramp peer while contract parity holds.** The fork is treated as an
  on-ramp-tier peer as long as it carries over the crux agent runner, stage
  labels with matching semantics, and the `human_merge_paths` names, so a
  fleet can graduate from it to full Hive; it is treated as a competitor if
  it forks labels and config instead.
- **Parity is watched, not assumed** ([#28218](https://github.com/hivecommons/hive/issues/28218)).
  The condition above is re-checked at each tagged hive-lite release and at
  least once a quarter (the next check is due by 2027-03-31). A Hive
  maintainer who does not maintain the fork runs it: compare the fork's
  agent runner against crux, its stage-label set and meanings against Hive's
  `stage/NNN-*` labels, and its merge-gate config key against
  `auto_merge.human_merge_paths`, then post the result on
  [#24964](https://github.com/hivecommons/hive/issues/24964) as one comment
  (*parity check YYYY-MM-DD: holds*, or the contract that broke). A break is
  filed as its own issue with the `roadmap` label, titled
  `hive-lite parity break: <contract>` and linked from #24964, and this
  section and the roadmap row are reworded to match until the break is
  resolved — it is not added to #26175, which tracks proven candidates
  only. If the fork publishes its contract surface in a machine-readable
  form, a scripted comparison wired like the fork's regression fixtures
  ([#26209](https://github.com/hivecommons/hive/pull/26209)) replaces the
  manual read.
- **One home for proven upstream candidates.** Pieces of the fork that Hive
  might want back are tracked in one place,
  [#26175](https://github.com/hivecommons/hive/issues/26175): a candidate
  enters it only once the fork's own audits show it proven, and then ships
  as its own small PR — where Hive already has the mechanism (paged check
  runs, `human_merge_paths`, partial PRs), the contribution is a regression
  fixture or test, not a second implementation.

The v5 constellation
([#5691](https://github.com/hivecommons/hive/issues/5691)) and backend
capacity ([#5698](https://github.com/hivecommons/hive/issues/5698))
workstreams keep their tunaos.org evidence as pre-switch production
evidence; adoption evidence remains this project's main steering input, and
the fork's stated upgrade triggers (a second writer, more than ~5 repos, a
need for self-generated work, an unexplained bad write, a compliance ask)
and SQLite-to-stage-labels migration path are recorded in the #24964
reviews.

## CNCF maturity

Hive Commons is a CNCF Sandbox project: the TOC accepted it on 2026-09-28
([cncf/sandbox#516](https://github.com/cncf/sandbox/issues/516)), and
onboarding is nearly done — the
[onboarding tracker](https://github.com/hivecommons/cncf-sandbox-onboarding)
stands at 34 of 36 items, the two open ones waiting on CNCF staff
(repo-local map: [src/docs/cncf-sandbox-onboarding.md](src/docs/cncf-sandbox-onboarding.md)).
This section records the maturity question onboarding deliberately does
not answer: **whether to apply for CNCF Incubation is neither committed
nor ruled out** ([#29173](https://github.com/hivecommons/hive/issues/29173)),
so the Sandbox assertions in the README, GOVERNANCE.md and the website
stay facts about today rather than an implied trajectory.

The question is re-checked against adoption evidence, because an
Incubation application is built from exactly that evidence. Revisit when
any of these holds:

- a third independent Production adopter is listed in
  [ADOPTERS.md](ADOPTERS.md) — the tunaos.org fleet moved to the
  [hive-lite fork](#community-forks-hive-lite) on 2026-12-17, leaving two
  (KubeStellar Console and Project Bluefin);
- an adopter that entered through the [hosted hub](#hosted-hive-hub)
  converts into a self-hosted production fleet;
- the CNCF or the community asks for an application.

Failing those, the next scheduled re-check is due by 2027-06-30. A
re-check is one maintainer decision taken in an open issue labelled
`roadmap`, and its outcome is recorded here: a target with a date, a
non-goal moved into [Non-goals](#non-goals-current), or a new trigger set
replacing this one.

Distance to CNCF's
[Incubation application template](https://github.com/cncf/incubation/blob/main/.github/ISSUE_TEMPLATE/template-incubation-application.md),
first assessed 2026-12-31 — the raw material largely exists, and the gaps
are adopter-side:

- **Have — a public adopter list with levels.** The template requires a
  publicly documented list of adopters indicating adoption level;
  [ADOPTERS.md](ADOPTERS.md) carries it with Production / Pre-production /
  Evaluation tiers.
- **Have, unverified — adopters in capacity.** The template requires use
  in an appropriate capacity by at least 3 independent adopters, where
  dev/test capacity counts for Incubation (production is the Graduation
  bar). Two Production and four Pre-production adopters are listed;
  which of them would count toward the requirement has not been
  confirmed with any of them.
- **Gap — adopter interviews.** 5–7 adopter interviews via the CNCF
  questionnaire are required before Due Diligence assignment; none are
  recorded, and the listed adopter base is barely larger than the
  requirement.
- **Gap — TOC verification of adopters.** The TOC verifies use at the
  expected level from a list the project provides; no such list has
  been assembled.
- **Have, unassessed — documented integrations.** The template requires
  clearly documented integrations and/or compatibility with CNCF and
  non-CNCF projects; the [integrations
  catalog](https://hivecommons.dev/integrations) (repo-local:
  [src/docs/integrations.md](src/docs/integrations.md)) is the raw
  material and has not been measured against the template's expectations.
- **Gap — process reviews.** A governance review and a TAG Security
  joint assessment are template requirements; neither has been
  scheduled.

## Recently shipped (September 2026)

Roughly ninety v4 releases (v4.19.0 → v4.51.2) landed between 2026-09-08 and
2026-09-17. Themes, with representative releases ([CHANGELOG.md](CHANGELOG.md)
has the full record):

- **Merge-safety hardening**: the merge-request watcher independently
  verifies CI and no longer treats absent check runs as passing (v4.19.0),
  refuses merges into base branches without branch protection unless
  explicitly allowlisted (v4.22.0), and `docker.yml` refuses a dispatched
  `release_sha` that is not an ancestor of the branch (v4.23.1). A
  post-merge DCO trailer check surfaces squash commits with missing
  sign-offs (v4.21.0).
- **Hub↔spoke trust**: hub→spoke heartbeat responses are independently
  signed (v4.36.0) with persisted verifier state (v4.37.0); agent-control
  mutation endpoints require the owner role (v4.27.2); `ioscan` canary
  egress detection covers encoded/obfuscated exfiltration (v4.28.3).
- **Large-spoke scale envelope**: the backlog size one spoke is known to
  work at is now a stated design dimension —
  [`src/docs/scale-envelope.md`](src/docs/scale-envelope.md) (v4.51.0,
  [#7392](https://github.com/hivecommons/hive/issues/7392)) — with
  per-repo governor cadences (v4.31.0–v4.32.0) and held-red-PR repair
  routed back to the owning agent instead of deadlocking
  (v4.51.2, [#7438](https://github.com/hivecommons/hive/issues/7438)).
- **Operator visibility**: struggling-contributor diagnosis from the
  dashboard without hub shell access (v4.46.0–v4.49.0), contributor-queue
  placement explanations (v4.30.0), and `backend_auth` / `agent_auth`
  canaries for inference-provider failures (v4.26.0).
- **Fleet self-reporting**: an opted-in hive can file calibrated
  hive-defect reports upstream, from dry-run previews (v4.41.0) to
  documented filing (v4.44.0).
- **Backends**: muse (v4.21.0) and Oh My Pi interactive (v4.28.0)
  contributor backends, per-agent `reasoning_effort` with the gpt-6-astra
  default (v4.19.0), and Copilot device-flow login that verifies the seat
  before reporting success (v4.47.0).
- **Attribution and issue lifecycle**: issue authors credited as
  co-authors on resolving commits (v4.26.0), requester attribution on
  hive-opened PRs (v4.39.0), and task-list sweeps that close hive-filed
  issues when every checkbox is ticked and a merged PR references them
  (v4.34.0–v4.35.0).
- **v4→v5 mechanics**: the forward-merge is a mechanical cadence
  (v4.47.0, [#7297](https://github.com/hivecommons/hive/issues/7297)),
  and `v5` collapsed to v4's file layout to cut merge friction toward the
  GA bar ([#6016](https://github.com/hivecommons/hive/issues/6016)).

## Recently shipped (August 2026)

Highlights from the last month of merges to `v4` (and `v5` where noted):

- **v4.0.1 and v4.0.2 releases** through the gated release workflow, with
  the release gate now mirrored as a commit status.
- **Operator TUI**: a terminal dashboard with agent kick, model picker,
  ACMM overlay, governor header, token/cost estimates, and an operator
  guide in the [hivectl docs](src/docs/hivectl.md).
- **Escalation visibility**: `needs-human` escalated PRs surfaced in the
  dashboard repo section, plus remediation hints (detectors, verdicts,
  and UI) so an operator sees *why* something escalated.
- **Backends**: Google Antigravity models offered in the dashboard, and a
  backend smoke-test matrix in CI.
- **Scheduling**: split poll cadences for issues vs. PRs, and an
  events/audit refresh in the dashboard.
- **Security and privacy**: ttyd bound to loopback, snapshot checkout
  guard, and contributor-relay redaction fixes.
- **Forge abstraction**: governor escalation writes are now typed against
  the neutral forge seam rather than the GitHub client, the first
  production caller on the multi-forge path.
- **v5**: reviewer lane first implementation, the formal-verification
  quality lane, and the first Spin model plus the real bug it found.
- **CI and test hardening**: sharded hub tests, hermetic test fixtures,
  and a series of flaky-test fixes.

## Future (post-v5)

Candidate themes, deliberately not committed — see the
[Later section of the detailed roadmap](src/docs/roadmap.md#later):

- Gitea/Forgejo forge program sequencing is proposed against the v5 GA bar: Wave 0 docs-only ADRs now, Wave 1 behind `pkg/forge` on `v5`, and enumeration-policy extraction only post-GA-cut or v5-first without resetting the required-gate soak ([#6177](https://github.com/hivecommons/hive/issues/6177), [#6167](https://github.com/hivecommons/hive/issues/6167)).
- Cross-forge orchestration (GitHub, GitLab, Forgejo/Gitea) on the
  `pkg/forge` abstraction.
- Memory and learning maturation: durable, auditable priming from retro
  findings and curated knowledge.
- Kubernetes-native, policy-isolated agent sandboxes where that
  complexity is justified: shipped opt-in on the `v6` line as the
  [Substrate runtime](src/docs/sandbox-isolation.md#running-sandboxed-kicks-in-a-substrate-actor)
  ([ADR-0026](src/docs/adr/0026-sandbox-runtime-selection.md)); remaining
  scope and graduation from opt-in are tracked in
  [#26155](https://github.com/hivecommons/hive/issues/26155).

## Documentation publication

[docs.hivecommons.dev](https://docs.hivecommons.dev) is published by syncing
`src/docs/` out of this repository at site build time
([hivecommons/docs](https://github.com/hivecommons/docs),
`scripts/sync-hive-docs.ts`). Publication policy
([#26042](https://github.com/hivecommons/hive/issues/26042)):

- **The sync ref follows the release line that owns `stable`.** The
  published site exists to document what an operator pulling `stable`
  actually runs, so the sync default moves with every stable cutover rather
  than by a fresh decision each time: `v4` → `v5` at the 2026-09-21
  cutover ([#7814](https://github.com/hivecommons/hive/issues/7814),
  hivecommons/docs#13), and `v5` → `v6` now that the
  [#23260](https://github.com/hivecommons/hive/pull/23260) re-cut has `v6`
  publishing `candidate` and owning the `stable`/`latest` promotion. The
  move itself is a one-line default change in the docs repository plus a
  pass over pages that exist only on the old line.
- **One unversioned site.** There is deliberately no `/v5/` + `/v6/` path
  split: each additionally synced line doubles the drift surface the
  single-ref sync already fights, and this repo carries no site generator
  of its own (see Non-goals below). Versioned paths are a deferred option,
  to be built only if operators pinned to the v5 line ask for matching
  docs.

## Non-goals (current)

- **Replacing human judgment.** Agent and reviewer-lane output is
  advisory wherever a human-approval requirement exists; Hive automates
  the pipeline around judgment, not the judgment itself.
- **A second docs site.** Docs are published by syncing `src/docs/` into
  the org docs site; this repo deliberately carries no site generator of
  its own.
