# Keeping one workflow's changes out of the others

A hive can run several [lifecycle workflows](overview.md#lifecycle-workflow-models) at once, one per
repository. They share one engine. This page says what belongs to a workflow, what belongs to the
engine, and what stops a change to one from moving another.

## What belongs to whom

| | Where | Who it affects |
|---|---|---|
| A workflow | One model document: an example under `src/examples/workflows/`, a curated model under `src/pkg/hub/marketplace/curated/`, or a model saved on a hive | The repositories bound to it |
| hive-default | `src/pkg/workflowmodel/hivedefault/hive-default/1.json`, which a test keeps identical to the engine's own stage table | Every repository with no binding |
| The engine | `src/pkg/stageengine`, `src/pkg/stagelabels`, the rest of `src/pkg/workflowmodel`, and the code that binds and dispatches | Every workflow |

A workflow can change its columns, state names, derivation rules, stage label spellings, extra
labels, comment replies, which agent profile gets an item with which instructions, and — since
[#28661](https://github.com/hivecommons/hive/issues/28661) — which review perspectives its
repositories are reviewed with (`spec.review.perspectives`; repositories on `hive-default` and
workflows with an empty list keep the hive-wide `review.perspectives` setting, see
[Review swarm](../review-swarm.md#perspectives)). Since
[#28663](https://github.com/hivecommons/hive/issues/28663) a workflow may also declare its
repositories' worker mode and hold/takeover clocks (`spec.worker`), agent cadences
(`spec.cadences`) and role policies (`spec.rolePolicies`); every field the bundle leaves out
falls back to the hive's own setting, so `hive-default` and workflows that declare none of them
keep the hive-wide settings. A cadence or a role policy from a bundle never gives an agent more
than its mode at the repository's ACMM level, the hive's budget limits stay above any bundle,
and a workflow that names a role policy the hive does not have does not run for its repositories.
The worker lanes themselves still read the hive-wide settings until they read the workflow's own
answers ([#28659](https://github.com/hivecommons/hive/issues/28659)). Merge rules are still a
setting of the whole hive; [#28638](https://github.com/hivecommons/hive/issues/28638) tracks
moving them into the workflow.

## Start from hive-default

On Settings → Workflows → Library, **Duplicate** on hive-default saves a copy under your name. Bind
a repository to it on Settings → Repos. `src/examples/workflows/bluefin-default/1.json` is such a
copy from before hive-default carried assumptions of its own
([#28654](https://github.com/hivecommons/hive/issues/28654)), in the form `POST /api/workflows`
takes; a duplicate made now inherits them.

An unedited copy behaves as hive-default does: the hive's own agents keep working its issues, its
replies stay dashboard actions, the engine keeps its stage labels, and the Activity Monitor draws it
with hive-default's columns, without a workflow badge. A copy takes over what it
declares itself:

- an agent profile gets items only from a grant with its own `dispatch` block;
- a reply is a `/hive` comment verb when it is not one of hive-default's own actions (`decide:...`,
  `accept-triage`, `hold`);
- a state's `stageLabel` replaces the built-in spelling.

This holds while the model keeps `meta.source: built-in` and `derivation.mode: builtin`, which a copy
does. A model that changes either is a workflow of its own: its agent grants hand items out by the
[usual convention](../design/workflow-models.md).

## What the tests hold

- `src/pkg/workflowmodel/hivedefault/golden_test.go` pins hive-default's whole definition, with a
  hash of what each built-in review perspective is told to look for.
- `src/pkg/workflowmodel/conformance` runs every shipped workflow through the engine, from a filed
  issue to a merged pull request, and compares each with its own transcript. An engine change that
  moves a workflow fails the test that carries that workflow's name. Each transcript's header names
  the ACMM level its script ran under, L6 today: the scripts feed the engine a merge lane's reason,
  and merge lanes stage pull requests only at L6. The transition engine these scripts drive takes no
  level; the evaluator (`stageengine.Evaluate`,
  [#28656](https://github.com/hivecommons/hive/issues/28656)) takes it, with the opener, as its cap.
- `src/pkg/workflowmodel/conformance/scenarios_test.go` runs the scenario table of
  [#28679](https://github.com/hivecommons/hive/issues/28679) — every ACMM level L1–L6 and the
  restricted openers — next to the engine, so the level and the opener are test inputs without
  waiting on the evaluator: each scenario carries its own level (the hive's and the repository's)
  and the agent that opened the item, and its verdicts come from the functions that apply both
  today — the pull-request relay's per-repository gate, the agent-PR review hold, the auto-merge
  switch every merge lane reads, the write-back gate and the workflow hand-off qualification —
  compared with a transcript of its own under
  `src/pkg/workflowmodel/conformance/testdata/scenarios/`.
- `src/pkg/workflowmodel/conformance/row_verdict_test.go` pins evaluator row wording, human asks,
  button order, holds, readiness and next actions for every shipped workflow. The scenarios
  include the ACMM level and opener and share the fixture at
  `src/pkg/workflowmodel/conformance/testdata/rows/row-verdicts.golden`.
- `src/pkg/workflowmodel/conformance/forge_neutrality_test.go` checks transcripts and row verdicts
  for GitHub-only fields (a URL, a bot login, a check-run or run id), and runs "opened by the hive"
  once as an app, once as a bot account and once as a token user.
- `src/pkg/workflowmodel/conformance/evaluator_scenarios_test.go` runs the table's last two rows
  through the evaluator ([#28656](https://github.com/hivecommons/hive/issues/28656)), with the
  level and the opener as its cap: a workflow that asks for no approvals and automatic merge at L5
  gets the same verdicts as every other workflow at L5 (a person merges the finished pull request),
  and the finished-agent-pull-request scenario off GitHub — a token user, checks as commit
  statuses, no merge queue — gets the GitHub adapter's verdict at every level, with the
  `assumption-not-available` warnings the forge's adapter leaves to expect. Each transcript's
  header records the level and the opener.
- `src/cmd/hive/workflow_isolation_test.go` edits one workflow and checks that hive-default stays
  byte for byte the same, and the other way round. It also runs two repositories on two workflows
  through one engine, and a broken workflow next to hive-default.
- `src/cmd/hive/workflow_bluefin_test.go` checks that `bluefin-default` is still an exact copy of
  hive-default and behaves as one, and that an edit to it reaches only its own repositories.
- `src/cmd/hive/workflow_no_hivedefault_name_test.go` fails when Go code compares a workflow's name
  with hive-default's. Code asks what a workflow declares instead.

Regenerate the golden files for intentional changes to workflow behavior or evaluator row presentation:

```bash
cd src
HIVE_UPDATE_GOLDEN=1 go test ./pkg/workflowmodel/hivedefault/ ./pkg/workflowmodel/conformance/
```

For hive-default this rewrites its file first. Run the command a second time, so that the golden
files are made from the new file.

Review each golden diff for the expected changes to workflow behavior or evaluator rows.
The shared row-verdict fixture is rewritten only when every shipped workflow produces the same rows.

## What CI refuses

`.github/workflow-boundary.json` lists the engine's files and each workflow's own. The required
`changelog-fragment-guard` check compares a pull request with it — reading the manifest and the
guard script from the base branch, so the pull request cannot change the rules that judge it — and
fails when the pull request:

- changes one workflow's files together with the engine's or another workflow's;
- changes or removes a golden file, which is a workflow's pinned behaviour.

If that is what the pull request is for, name each workflow it changes in a commit trailer:

```text
Workflow-Change: hive-default
```

An engine change that moves no workflow needs no trailer. A new workflow needs an entry in the
manifest. The trailer makes the change visible; it does not approve it.

## What waits for a person

A pull request that changes the manifest, the guard script, either of its tests, or any pinned workflow file
under `src/pkg/workflowmodel/conformance/testdata/` or `src/pkg/workflowmodel/hivedefault/testdata/`
waits for a person on every merge path
([#28724](https://github.com/hivecommons/hive/issues/28724)). It is held by the same
workflow-file fence that holds a pull request editing CI workflow files
([#28413](https://github.com/hivecommons/hive/pull/28413)), and an owner's approval of the exact
head releases it. The fence is why the guard can be strict about these files: nobody's own pull
request slips new rules or a moved pin past review.

The guard also reads its manifest and its script from the base branch, not from the pull request's
head, so a pull request cannot change the rules that judge it. The base branch's exact commit is
pinned by a step immediately after checkout, before any of the pull request's own code runs
anywhere in the job — the changelog and api-reference checks later in the same job run the
pull request's own scripts, which could otherwise repoint the local `origin/<base>` ref — and the
extraction, the judge and the diff it computes all read that immutable commit, never the ref.
Inside the boundary step, the judge also runs before the pull request's own unit test: the test
still runs the pull request's own copies, but only after the trusted judge has extracted and
applied the base branch's rules. The unit test validates the pull request's changes to the guard
and judges nothing.

A hive that sets `auto_merge.contributor_lane.workflow_fence_scope` to `human_merge_paths` narrows
this fence, like the workflow-file one, to the files the repository lists under
[`auto_merge.human_merge_paths`](../operator-reference/README.md). To keep the pinned workflow files
held under that scope, add the two golden folders, `src/pkg/workflowmodel/conformance/testdata/**`
and `src/pkg/workflowmodel/hivedefault/testdata/**`, to that list.

This protects what the golden files hold: stages, labels and hand-outs, at ACMM level 6, and — in
the scenario transcripts — the merge, hold and hand-off verdicts at every level and for the
restricted openers. Worker-lane behaviour below L6 through the engine itself is not covered until
the level becomes an engine input
([#28656](https://github.com/hivecommons/hive/issues/28656)).
