# Forge operation readiness bar

This page defines what "complete hive operation" means on a non-GitHub forge,
and the checklist that separates that from today's "adapters available" state.
It is the forge counterpart of the [v6 readiness bar](v6-readiness.md): the
same evidence-first pattern — a conformance claim linked to something that
fails when it stops being true, a live-exercise row linked to something that
actually ran — applied to the forge seam
[ADR-0005](adr/0005-forge-abstraction.md) opened.

The bar exists because "adapters available" says little about operation. The
[roadmap](roadmap.md) records complete hive operation on a non-GitHub forge as
not supported, and operation-level breakage on those forges has arrived one
reactive bug at a time —
[#25946](https://github.com/hivecommons/hive/pull/25946) (the approve verdict
did not apply the DCO and automerge-queue labels) and
[#25938](https://github.com/hivecommons/hive/issues/25938) (an approving
verdict never lifted the ready-for-review hold gate) were both found in
operation, not by a gate.
[#26029](https://github.com/hivecommons/hive/issues/26029) records the
maintainer decision this bar feeds: one proving exercise that ticks the live
rows below, chosen over declaring forges an adapter-only tier
([section 4](#4-decision-status)). This page makes that outcome checkable
instead of rhetorical.

What this page is **not**: a plan of record for the remaining adapter work.
That list — per-repository routing, the rest of the request relay, Gitea and
GitLab parity, the forge-neutral agent path, credential scoping, webhooks and
login — stays in [What full support would
require](forge-app-setup.md#what-full-support-would-require) and its trackers
under [#22066](https://github.com/hivecommons/hive/issues/22066).

## 1. The bar: one loop, seven legs

Complete hive operation on a forge means one piece of work walks the whole
loop below without a GitHub credential anywhere in the hive. The legs mirror
the loop the Forgejo governor smoke already drives
(`src/cmd/hive/forgejo_governor_smoke_test.go`), so the bar and the
automated lane cannot drift apart silently.

| Leg | What must happen | Where it lives |
| --- | --- | --- |
| 1. Discover | The governor enumerates open issues and change requests through the forge adapter, with the hold, pause, sentinel, exempt and issue-filter labels applied, and CI status and mergeability read from the forge where the adapter provides them. | `src/cmd/hive/forge_enumerate.go` |
| 2. Claim | An agent claims the issue through the relay's `claim` request kind, which applies the claimed-by label and the claim gates. | `src/cmd/hive/forge_request_relay.go` |
| 3. Code | The agent clones from the forge host, pushes a signed branch through the push relay, and opens the change request with a closing keyword for the issue. | `src/cmd/hive/forge_push_relay.go`, `src/cmd/hive/forge_remote.go` |
| 4. Verdict | A reviewer records a verdict for the change request's exact head, and the next kick and verdict refresh read it back. | `src/cmd/hive/forge_review_relay.go` |
| 5. Labels and gates | Every relay-opened change request carries the ready-for-review gate label; a person or an approving verdict releases it. Agent label requests cannot set or clear a hive-controlled label. The hold guard re-applies a hold when a held head moves. | Gate and label refusal: `src/cmd/hive/forge_request_relay.go`; release on approve: `src/cmd/hive/forge_verdict_gate_release.go`; hold guard: `enforceHoldGuard` in `src/cmd/hive/main_helpers.go`, `src/pkg/holdguard/` |
| 6. Merge | The automerge sweep merges an eligible change request through `forge.Merger` behind the hold and review gates, and close-on-merge closes the issue. | `src/pkg/forgesweep/forgesweep.go` |
| 7. Report | The report writes — comment, label, close and the stage reconciliation — land through the adapter, and the stage engine walks the issue's stages. | `src/cmd/hive/forge_request_relay.go`, `src/pkg/stageengine` |

A forge is **operation-ready** when a live exercise (section 3) has walked all
seven legs with linked evidence. "Adapters available" means that the seams in
the [supported-operations
matrix](integrations/forges.md#supported-operations) exist and are tested (the
lanes in section 2), not that a live hive has walked the loop; it is the state
every non-GitHub forge is in today.

## 2. Automated conformance today

What CI already checks, per forge. The unit-test row runs in the ordinary
required suite; the nightly live-instance lanes are not required checks, and a
lane is promoted only after the maintainer ruling each workflow header
records.

| Evidence | Covers | Forges |
| --- | --- | --- |
| Adapter unit tests against `httptest` fakes, plus `src/pkg/forge/merge_contract_test.go` | Every operation in the [supported-operations matrix](integrations/forges.md#supported-operations), including the merge error mapping and the hold gate | All |
| [`forgejo-smoke.yml`](../../.github/workflows/forgejo-smoke.yml) — nightly against a real Forgejo | All seven legs in section 1, driven by the test lane through the real relays, sweeps and hold guard ([#22078](https://github.com/hivecommons/hive/issues/22078)). For leg 5 the lane checks that the opened PR carries the ready-for-review gate, and runs the three negative cases of section 3 on that PR before it merges ([#26029](https://github.com/hivecommons/hive/issues/26029)): an agent's request to set the automerge or hold label or to clear the review gate is refused; a head that moves while held gets the hold applied again when the gate is lifted; and the re-applied hold and a person's `hold` each block the automerge sweep. The gate itself is lifted by the lane's own recorded approving verdict through the verdict gate release pass ([#25938](https://github.com/hivecommons/hive/issues/25938), [#25945](https://github.com/hivecommons/hive/pull/25945)) — refresh, artifact and release pass in the cycle's order — so no hand touches it; the seeded maintainer still plays the person for the automerge label and the hold lifts | Forgejo |
| [`forgejo-e2e.yml`](../../.github/workflows/forgejo-e2e.yml) — nightly | One adapter cycle: enumerate, clone, signed push, open PR with a closing keyword, release labels, merge at the pinned head through `forge.Merger`, issue closed by the forge | Forgejo |
| [`forgejo-hive-e2e.yml`](../../.github/workflows/forgejo-hive-e2e.yml) — nightly | The spoke's relays against a real Forgejo behind an https edge: issue stages, private clone, read relay, live kick tools, push relay, request relay refusals, record-verdict, CI state, dashboard hold blocking the automerge sweep, catalog contract, contributor identities | Forgejo |
| [`forgejo-jwt.yml`](../../.github/workflows/forgejo-jwt.yml) — nightly | The per-tier minted JWTs: scope separation (read cannot push, write can), accepted authorization schemes, the sweep REST endpoints | Forgejo |
| [`gitea-smoke.yml`](../../.github/workflows/gitea-smoke.yml) — nightly against a real Gitea | The minimal adapter loop (`TestGiteaSmoke`): read the issue, kick it (comment and label), merge the pull request through `forge.Merger` including the hold gate ([#22080](https://github.com/hivecommons/hive/issues/22080)). No governor-loop lane: legs 2–5 and the sweeps in legs 6 and 7 are not exercised against a real Gitea | Gitea |
| [`gitlab-smoke.yml`](../../.github/workflows/gitlab-smoke.yml) — nightly against a real GitLab CE | The same minimal adapter loop (`TestGitLabSmoke`) on a merge request ([#22083](https://github.com/hivecommons/hive/issues/22083)). No governor-loop lane, as for Gitea | GitLab |

Two limits of this coverage are load-bearing:

- **Cadence, and optional gating.** The lanes run from the nightly schedule
  on the default branch, and their `push` and `pull_request` triggers are
  path-filtered to `v5`, `v6` and `v7`, so a PR to `v6` that touches a lane's
  paths starts that lane before it merges (`forgejo-jwt.yml` has no PR
  trigger at all and stays nightly and manual only). The lanes are not
  required checks: a red lane is a signal, not a merge block. Forge code
  outside a lane's path filter is still first exercised by the next nightly
  run, which is how
  [#25938](https://github.com/hivecommons/hive/issues/25938)-class breakage
  reached operation before any gate saw it.
- **Lane-driven, not agent-driven.** The governor smoke drives the relays as
  the test lane, with a seeded maintainer playing the human. No run has yet
  been driven by the agent manager from kick to merged change request — the
  proving exercise in section 3 is the first thing that would close that
  difference.
- **Adapter loop, not governor loop, off Forgejo.** The Gitea and GitLab lanes
  prove the adapter reads, writes and merges against a real instance; only
  Forgejo has a lane that drives the governor's relays and sweeps.

## 3. Live proving exercise (per forge)

Checked only with linked evidence of one real round-trip on a live hive —
a nightly workflow run link, an audit entry, or a change request on a real
instance — never on "merged" or on a unit test, the same rule as the
[v6 bar](v6-readiness.md#3-live-exercise-per-surface).

| Forge | Exercise definition | Evidence |
| --- | --- | --- |
| Forgejo | One reference hive on a real Forgejo instance, driven by the agent manager from end to end: a real agent is kicked on a seeded issue, claims it, clones, pushes a signed branch, opens the change request with a closing keyword; a verdict is recorded for the head and the ready-for-review gate releases on the approving verdict; the automerge sweep merges; the issue closes and its stages reconcile. The negative legs in the same run: a hive-controlled label request is refused, a hold blocks the merge, and a head drift re-applies the hold. | ⬜ |
| Gitea | As Forgejo. Requires the automerge and close-on-merge sweeps and the clone relay, which Gitea does not have (`src/pkg/config/forge_sweeps.go`, `src/cmd/hive/forge_clone_relay.go`), to be added first. [#22079](https://github.com/hivecommons/hive/issues/22079) is closed, but these two gaps remain in the code. | ⬜ blocked on parity |
| GitLab | As Forgejo in shape. Requires the issue and merge request create seams (absent from `src/pkg/forge/gitlab_forge.go`) and git clone and push (refused in `src/cmd/hive/forge_remote.go`) to be added first; until then agents cannot open work on a GitLab repository, so the exercise cannot start. [#22081](https://github.com/hivecommons/hive/issues/22081) and [#22082](https://github.com/hivecommons/hive/issues/22082) are closed, but these gaps remain in the code. The GitLab review and pipeline reads and sweeps are present. | ⬜ blocked on adapter gaps |

A row is ticked by posting the evidence on the standing proving-run tracker
[#28139](https://github.com/hivecommons/hive/issues/28139) (opened per the
closing direction of
[#26029](https://github.com/hivecommons/hive/issues/26029), which remains the
decision record) and linking it from the row, following the [evidence
template](v6-readiness-runbook.md#evidence-template) the v6 runbook defines.

## 4. Decision status

**Decided: Option A**, recorded by a maintainer on
[#26029](https://github.com/hivecommons/hive/issues/26029). The options were:

- **Option A — fund one proving exercise (chosen).** A reference deployment plus the
  section-3 rows ticked with evidence, mirroring the per-surface live
  exercises that finished the v6 bar.
- **Option B — declare adapter-only.** The docs state that complete hive
  operation is GitHub/GHE-only, non-GitHub operation is best-effort, and the
  unticked section-3 rows are the precise statement of what that tier means.
- **Option C — freeze forge work until the v7 multi-forge RFC
  ([#17091](https://github.com/hivecommons/hive/issues/17091)) is decided.**

The part that needs no deployment is the automated one: the nightly Forgejo
governor smoke now drives leg 5's negative cases and its verdict-driven gate
release (section 2). The rest is the
Forgejo row of section 3, a reference hive driven by a real agent, which a
person has to provide — the standing tracker for that volunteer is
[#28139](https://github.com/hivecommons/hive/issues/28139). Until that has
run, every section-3 row stays unticked
and complete hive operation on a non-GitHub forge stays unsupported. Gitea and
GitLab are outside this first exercise.

## 5. Scope discipline

- Changes to this bar go through a PR touching this file, so readiness is
  readable from one page instead of diffed from prose — the failure mode the
  v5 bar recorded and the v6 bar fixed.
- Rows are checked only with linked evidence, never on "merged".
- A new leg enters only with the PR that adds the operation it names; a leg a
  forge cannot perform stays in the table with its blocker linked, because the
  gaps are the content.
