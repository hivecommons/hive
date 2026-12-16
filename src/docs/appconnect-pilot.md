# App Connect pilot pack: idempotent CI triggers, permissions and walkthrough

Guidance for running a build-install-test certification pipeline (the IBM App Connect case:
Jenkins or Tekton build, download and install, flow generation, Playwright or API tests) as a
task workflow. Statements are marked **Verified in code**, **Not verified** (read or reasoned
but not run), or **Planned** (a child issue of
[#24438](https://github.com/hivecommons/hive/issues/24438) that has not shipped). Tracked in
[#24457](https://github.com/hivecommons/hive/issues/24457).

## Idempotent external operations with `{{run.id}}`

A step is delivered to an agent as a prompt, and hive retries a failed attempt up to
`retry.max_attempts`. A retry or a lost report can therefore make the agent run the same prompt
again, and an agent that triggers a Jenkins or Tekton build will trigger it twice unless the
prompt tells it how to check first. Hive does not deduplicate external calls.

**Verified in code** (`src/pkg/taskworkflow/template.go`): `{{run.id}}`, `{{step.id}}` and
`{{step.attempt}}` are substituted verbatim. `{{run.id}}` and `{{step.id}}` are the same on every
attempt of a step, `{{step.attempt}}` changes. A Re-run starts a new run with a new `run.id`, so
it is deliberately not deduplicated against the old run. (Resuming a failed run from the failed
step is **Planned**, #24439.)

Pattern: derive an idempotency key from the run and step, pass it to the CI system as a build
parameter, and look for an existing build with that key before triggering.

```yaml
steps:
  - id: build
    pool: ace
    retry: { max_attempts: 3, backoff: 2m }
    timeout: 90m
    prompt: |
      Idempotency key: {{run.id}}-{{step.id}}
      1. Search Jenkins job ace-build for a build whose parameter RUN_KEY equals the key above
         (running or finished). If one exists, do not start another: wait for it and report it.
      2. Otherwise start the build with RUN_KEY set to the key and the connector
         {{params.connector_name}}.
      3. Poll until it finishes. Report the build URL as the result, not logs or credentials.
```

For Tekton, set the key as a label or annotation on the `PipelineRun` (for example
`hive.run-key`) and list PipelineRuns by that label first. The pattern relies on the agent
following the prompt, so it is **Not verified** against a live Jenkins or Tekton, and the
template substitution is the only part checked in code. Polling is the mechanism today; a
callback step that releases a waiting step is **Planned** (#24444).

## Permissions for workflow agents (ACMM)

- **Verified in code**: the task workflow engine and runner (`src/pkg/taskworkflow`,
  `src/cmd/hive/task_workflows.go`) contain no ACMM logic. Enabling task workflows does not
  create agents or grant permissions ([task workflows](task-workflows.md)).
- A step agent is an ordinary agent. What it may do on GitHub follows its own policy mode, set
  by the ACMM pack and its kick template ([ACMM policy matrix](acmm-policy-matrix.md)): advisory
  and measured agents cannot open PRs, holdgated agents open PRs under a `hold` label, and full
  agents merge on green CI.
- Delivery of a step is a governor kick, so it is subject to the budget gate and to the agent
  being available (not paused or stopped).
- `hive-step-done` is not a GitHub write. It uses the in-pod drop box, or the sandbox spool for
  sandboxed agents. A step agent that only drives Jenkins, Tekton or tests needs no GitHub write
  permission.
- Recommendation: use dedicated agents for the pool, a conservative policy mode, and no GitHub
  credentials beyond what the prompts need. Whether the L1 or L2 pack leaves such agents able to
  run steps without further configuration is **Not verified**.

## Booting a hive with no GitHub token or repository

**Not verified.** The acceptance test for this item (boot with no GitHub token and no repo,
run the example workflow end to end) has not been run. What was read in the code:

- The task workflow runner starts from `startTaskWorkflows` when `workflow.tasks.enabled` is
  true. Its engine inputs are the agent runtime, the governor budget gate and the run store, and
  no GitHub client is passed to it. **Verified in code** that no GitHub client is wired in there.
- Step reports use the file drop box or sandbox spool, not the GitHub API.
- L3 and above need a GitHub App for their relays, and a PAT covers only L1 and L2 ([ACMM
  policy matrix](acmm-policy-matrix.md)). A workflow-only hive should stay at those levels.
- Unverified: whether the rest of boot tolerates a missing token and an empty repository list
  without errors, and whether the Bob agents launch (they need only the Bob key, see
  [secrets for workflows](workflow-secrets.md)).

To run the check: boot with `workflow.tasks.enabled: true`, no `HIVE_GITHUB_TOKEN`, no App
and no repo, create two Bob agents, save the regression example from
[task workflows](task-workflows.md), start a run, and file any boot error or refused step as a
gap on #24457.

## Walkthrough: the ACE certification flow

The customer flow has three stages: download and install (about 20 minutes), flow generation
with a self-heal loop (30 to 90 minutes), and Playwright or API tests. Today's shape:

1. Deploy hive on OpenShift following [task workflows on OpenShift](task-workflows-openshift.md)
   and prove one `hive-step-done` round trip first.
2. Supply the Bob key and Jenkins credentials following [secrets for
   workflows](workflow-secrets.md).
3. Create a pool of dedicated Bob agents (`ace-e2e-1` to `ace-e2e-4`), governor cadence paused.
4. Define the workflow with three steps (`download-install`, `generate-flows`, `run-playwright`),
   each `depends_on` the previous, with a `connector_name` and `form_factor` param, a per-step
   `timeout` sized to the stage, and `retry` where the stage is safe to repeat. Use the
   idempotency pattern above for any step that triggers a build.
5. Start a run from **Run now** with the params. A step failure skips later stages.

Gaps against this flow, each **Planned** and not available yet:

| Need | Issue |
|---|---|
| Resume from the failed stage instead of re-running stage 1 | #24439 |
| Final report step that runs after success or failure | #24441 |
| Concurrent runs of one workflow per connector | #24442 |
| Wait for a Jenkins or Tekton callback instead of polling | #24444 |
| Bob MCP wiring for Jenkins and Tekton tools | #24450 |
| Skill directories and knowledge priming for workflow kicks | #24446, #24447 |

Until those land, a failed stage 2 means a whole-run Re-run, one workflow runs one active run at
a time (a second start is refused with 409), and a stage 3 skipped by a stage 2 failure produces
no report step.
