# Keeping one workflow's changes out of the others

A hive can run several [lifecycle workflows](overview.md#lifecycle-workflow-models) at once, one per
repository. They share one engine. This page says what belongs to a workflow, what belongs to the
engine, and what stops a change to one from moving another.

## What belongs to whom

| | Where | Who it affects |
|---|---|---|
| A workflow | One model document: an example under `src/examples/workflows/`, a curated model under `src/pkg/hub/marketplace/curated/`, or a model saved on a hive | The repositories bound to it |
| hive-default | `src/pkg/workflowmodel/hivedefault/`, generated from the engine's own stage table | Every repository with no binding |
| The engine | `src/pkg/stageengine`, `src/pkg/stagelabels`, the rest of `src/pkg/workflowmodel`, and the code that binds and dispatches | Every workflow |

A workflow can change its columns, state names, derivation rules, stage label spellings, extra
labels, comment replies, and which agent profile gets an item with which instructions. Merge rules,
review perspectives, worker lanes, cadences and role policies are still settings of the whole hive;
[#28638](https://github.com/hivecommons/hive/issues/28638) tracks moving them into the workflow.

## Start from hive-default

On Settings → Workflows → Library, **Duplicate** on hive-default saves a copy under your name. Bind
a repository to it on Settings → Repos. `src/examples/workflows/bluefin-default/1.json` is such a
copy, in the form `POST /api/workflows` takes.

An unedited copy behaves as hive-default does: the hive's own agents keep working its issues, its
replies stay dashboard actions, and the engine keeps its stage labels. A copy takes over what it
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
  and merge lanes stage pull requests only at L6. The level becomes a test input with the evaluator
  ([#28656](https://github.com/hivecommons/hive/issues/28656)), which is what scenarios at the other
  levels and for restricted openers
  ([#28679](https://github.com/hivecommons/hive/issues/28679)) wait on.
- `src/cmd/hive/workflow_isolation_test.go` edits one workflow and checks that hive-default stays
  byte for byte the same, and the other way round. It also runs two repositories on two workflows
  through one engine, and a broken workflow next to hive-default.
- `src/cmd/hive/workflow_bluefin_test.go` checks that `bluefin-default` is still an exact copy of
  hive-default and behaves as one, and that an edit to it reaches only its own repositories.

The golden files change only when a workflow is meant to change:

```bash
cd src
HIVE_UPDATE_GOLDEN=1 go test ./pkg/workflowmodel/hivedefault/ ./pkg/workflowmodel/conformance/
```

Review the diff of every golden file: each one is a workflow whose repositories will behave
differently.

## What CI refuses

`.github/workflow-boundary.json` lists the engine's files and each workflow's own. The required
`changelog-fragment-guard` check compares a pull request with it and fails when the pull request:

- changes one workflow's files together with the engine's or another workflow's;
- changes or removes a golden file, which is a workflow's pinned behaviour.

If that is what the pull request is for, name each workflow it changes in a commit trailer:

```text
Workflow-Change: hive-default
```

An engine change that moves no workflow needs no trailer. A new workflow needs an entry in the
manifest. The trailer makes the change visible; it does not approve it. An engine change
that leaves every golden file alone merges like any other. Code owners are asked to review a change
to a golden file. To make a hive leave it for a person on every merge path, add the two golden
folders, `src/pkg/workflowmodel/conformance/testdata/**` and
`src/pkg/workflowmodel/hivedefault/testdata/**`, to the repository's list under
[`auto_merge.human_merge_paths`](../operator-reference/README.md).

This protects what the golden files hold: stages, labels and hand-outs, at ACMM level 6. Merging,
reviews and worker lanes are not covered until scenarios for them exist.
