# RFC #24265: Reduce human involvement in the merge and decision loop

Status: proposed. [#24265](https://github.com/hivecommons/hive/issues/24265)
remains the decision and tracking thread, per the
[RFC process](../src/docs/rfc-process.md). This record separates work already
available on `v6`, work underway, and changes still to decide. It does not
change any merge, dispatch, or write-back policy.

## Evidence and rollout order

The KubeStellar Console delegate reported 453 manual merges and 225 manual
label additions over two weeks. In one day, all eight gate proposals parked as
needing a person were implemented once dispatched. The open-PR count also
swung from 8 to 36. These are observations from one hive, not fleet-wide rates
or a count of unique PRs touched. The RFC and its
[follow-up comment](https://github.com/hivecommons/hive/issues/24265#issuecomment-7754555769)
record the individual examples.

Start with the three existing implementation issues. In parallel, check the
Console hive against the controls `v6` already has before proposing new ones.
Use the CI diagnosis work before enabling any automatic recovery: an observed
infrastructure failure is not permission to retry a workflow or ignore a
required check.

## Workstream and acceptance criteria

| RFC item | Existing coverage or work underway | What would resolve the reported gap |
| --- | --- | --- |
| 1. Trusted merge labels | [#21852](https://github.com/hivecommons/hive/pull/21852) added self-labeling for green, Hive-approved work. [#24266](https://github.com/hivecommons/hive/issues/24266) / [#24273](https://github.com/hivecommons/hive/pull/24273) cover size exclusions and the App's own `ok-to-test` case. | Measure manual `lgtm`, `approved`, and `ok-to-test` separately. Trust labels alone do not authorize a write; use current-head review and CI evidence, and honor holds and existing write gates. `ok-to-test` lets CI run; it grants no merge approval. If Playwright is required on a repo, it stays required. |
| 2. Implement or decide | `project.agent_issue_decision_policy: resolve` already rejects non-risk self-parks. [#24267](https://github.com/hivecommons/hive/issues/24267) tracks the gap between resolving a proposal and dispatching its implementation. | A mechanical gate proposal yields a fix or a visible implementation handoff. A genuine owner decision retains a named risk, the question, and a recommendation. Do not count a label change without a disposition as a resolution. |
| 3. Delegated decision CLI | [#24268](https://github.com/hivecommons/hive/issues/24268) / [#24272](https://github.com/hivecommons/hive/pull/24272) reuse the dashboard's authenticated endpoint. | A script can start a decision and read its outcome without a live browser tab. The same repository authorization and audit record apply; disabled delegation and expired credentials still fail closed. |
| 4. CI diagnosis | The [CI health advisor design](rfc-22948-ci-health-advisor.md) already describes capacity and queue-wait signals. | Correlate affected PRs by repository, check and runner pool before calling a pattern infrastructure trouble. Name the affected head or run and distinguish queued jobs, running jobs, and failing results. One PR's red check is not evidence of a shared outage. |
| 5. Filing backpressure | [`governor.max_open_hive_prs`](../src/docs/operator-reference/sweeps-and-operations.md) already withholds non-reviewer cadence kicks at an open Hive PR watermark. | Measure the Console queue with this control before adding another one. Count Hive-authored, non-draft PRs when evaluating the gate; measure total open PRs separately. Verify review, fix and workflow handoff continue above the watermark and filing resumes below it. |
| 6. Stalled fork PRs | The [stage policy](../src/docs/operator-reference/README.md) already has an idle timer, notices, and narrowly scoped opt-in person-PR adoption. An abandoned PR otherwise retains its claim. | Use the documented close-or-adopt path; do not treat a timer as permission to push to a fork or open competing work. Any broader parallel-PR rule is an owner decision. Preserve attribution, and stop on author activity or a hold. |
| 7. Crux auto-port | The [port-on-land check](https://github.com/hivecommons/hive/pull/24039) and stale-pin diagnostics landed; [#24038](https://github.com/hivecommons/hive/issues/24038) tracks the remaining resolver change. | A `v6` Crux API change updates the pin during the forward-sync path without a manual port, or reports exactly why it cannot. |
| 8. Drainable backlog | The RFC reports six permanent trackers inflating the Console's backlog. The open-PR filing watermark measures something different. | Report total open issues and drainable backlog separately. Exclude explicitly identified permanent trackers, not all umbrellas, and keep actionable children in the count. Check a mixed case with a permanent tracker, a finite umbrella and actionable children before comparing the new number with the baseline. |
| 9. Claim lifecycle | [#24261](https://github.com/hivecommons/hive/pull/24261) covers premature release, ledger-first display and paired label writes. [Worker claims](../src/docs/contributor-relay.md) already expire and renew; linked PR evidence is a separate hold. | Identify which claim left dispatch blocked before adding a timer. Verify that merging one partial PR or closing an unmerged PR does not release live ownership, and that the intended expiry path sends one warning, renews on activity, and does not erase independent PR evidence. |
| 10. Advisory checks in Tide | [#24242](https://github.com/hivecommons/hive/pull/24242) changed `mutation-advisory` concurrency on `v6`; it did not change Prow's required contexts or repair a cancelled check already recorded on a head. | The Prow configuration owner should verify that a cancelled advisory result cannot make an otherwise green head unmergeable. Do not remove a genuinely required context. |
| 11. Orphaned pending checks | The delegate reported `required context scope` still in progress after its parent run completed on [#23937](https://github.com/hivecommons/hive/pull/23937). | First report the contradiction with the matching head SHA and run ID. A bounded retry can follow only for a confirmed orphan and through the existing CI write gate. A stale required check remains blocking until it actually reports a passing result. |
| 12. Fix loops with no head movement | [#24045](https://github.com/hivecommons/hive/pull/24045) is the reported repeated-dispatch example. | Count attempts that produce no new head against the PR and SHA, not queue pickups or label changes. Stop at the chosen cap or on confirmed automation-owned, non-writable heads. Record one reason and the required next action; a new head gets a fresh assessment. |
| 13. Actionable issues without a lane | [#24114](https://github.com/hivecommons/hive/issues/24114) showed `stage/010-actionable` with no lane able to pick it up. The [stage reference](../src/docs/labels-and-control-signals/stage-labels.md) distinguishes display state from dispatch gates. | For Hive-filed work, show a resolved route or an explicit human-only disposition. Derive the actionable display from the same routing evidence dispatch uses, not just the presence of a label or assignee. |
| 14. Stage outside the dashboard | The RFC reports a mismatch because the dashboard can compute a stage that the write-back gate prevents it from labelling on GitHub. | If the repository owner opts into publication, project the computed stage as one updated informational marker per PR. It must not be a required check, change labels, control dispatch, or override the write-back gate. Keep dashboard-only detail out of the marker and mark or clear it when the observation becomes stale. |
| 15. Historical release DCO failures | The release sender [adds a sign-off](https://github.com/hivecommons/hive/pull/24143) and [verifies it after merge](https://github.com/hivecommons/hive/pull/24153). Those fixes cannot sign the historical merge commits reported by the delegate. | The maintainers should verify the failing SHAs and decide their disposition in the check that blocks the sync. Preserve sign-off for all new history. |

## Historical DCO decision

Prefer a disposition limited to the verified full SHAs over a blanket
merge-commit exemption. The existing `DCO_WAIVED_COMMITS` setting is documented
for [historical audits](../src/docs/v5-sync-policy.md#recording-a-disposition-for-unfixable-protected-branch-history).
It is not a setting for the blocking
[Copilot DCO PR check](../.github/workflows/copilot-dco.yml), which calls a
reusable workflow. Adding a SHA to the audit list alone will not unblock that
check. `DCO_ALLOWLIST_EMAILS` cannot fix a missing trailer. If the sync is still
blocked, take the verified SHAs and the failing check to its maintainers; this
RFC does not authorize a waiver or a history rewrite.

## How to tell whether the rollout helped

Repeat the baseline on the same repository over a comparable interval. Record
manual label additions by label, manual merges per landed PR, and operator
interventions by class (routing, genuine owner decision, CI infrastructure,
claim cleanup). Compare drainable backlog and wait time separately from total
open work. Track repeated fix dispatches per unchanged head and PRs held solely
by advisory checks. If manual touches fall because eligible work is no longer
being dispatched or merged, that is a regression, not a win. A remaining
required check, unreviewed head, or owner-only decision is not an intervention
to eliminate.
