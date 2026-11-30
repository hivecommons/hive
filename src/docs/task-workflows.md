# Task workflows: regression pipeline

A `TaskWorkflow` describes agent kicks as a dependency graph. Unlike an
[imported CI pipeline](workflows/overview.md#imported-ci-pipelines-github-actions-and-tekton),
whose jobs hive observes but does not execute, a task workflow is intended to
be executed by hive. This guide follows the regression pipeline in the
[design](design/task-workflows.md#the-use-case-worked).

> **Availability:** The spec and runner have landed on `v5`, but the API,
> cron and external trigger-token integration ([#20645](https://github.com/hivecommons/hive/issues/20645))
> and dashboard ([#20646](https://github.com/hivecommons/hive/issues/20646))
> have not landed yet. The save, trigger and monitoring instructions below
> describe the planned interfaces, not operations available on this branch
> today. Check those issues and your hive's version before using them.

## Prepare the pool

Configure three distinct hive agents named `bob-1`, `bob-2` and `bob-3` with
`backend: bob`; see [agent configuration](agent-configuration.md) and the
[`backend-setup.md`](../../docs/backend-setup.md). The names in `spec.pools` refer to
existing configured agents: a pool does not create agents or choose a backend.
Use dedicated agents without a governor cadence so ordinary work does not
compete for them, and ensure each agent can access the deployment, test tools
and a shared artifact location. A path local to one agent is not necessarily
accessible to another: use accessible URLs or shared storage for the test plan
and results.

Task workflows are off by default. An operator can enable the runner with:

```yaml
workflow:
  tasks:
    enabled: true
    max_concurrent_steps: 4
```

`HIVE_WORKFLOW_TASKS_ENABLED` overrides the enabled setting. Enablement does not
create agents or grant them extra permissions. Follow your deployment's normal
configuration and restart procedure. In-pod completion reports require distinct
per-agent UIDs; without them the relay refuses reports. The runner is subject
to the governor's budget gate and the existing agent permissions and sandbox
policy. Use a staging environment and review the deployment actions before
running the example.

## Define the pipeline

Save the following as `regression.yaml`, replacing the prompts and artifact
instructions with commands and locations appropriate for your environment.
Results should be short references to shared artifacts, not secrets or full
logs. JSON with the same fields is also accepted.

```yaml
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata:
  name: regression
  description: Nightly regression on the Bob pool
spec:
  params:
    - { name: build, required: true }
    - { name: env, default: staging }
  pools:
    bob: [bob-1, bob-2, bob-3]
  concurrency: 3
  timeout: 6h
  schedule: { cron: "0 2 * * *", tz: UTC, params: { build: nightly } }
  steps:
    - id: deploy
      pool: bob
      prompt: |
        Deploy build {{params.build}} to {{params.env}}.
        Return the deployed URL as the result.
      retry: { max_attempts: 3, backoff: 2m }
      timeout: 30m
    - id: gen-tests
      pool: bob
      depends_on: [deploy]
      prompt: |
        Generate test cases for {{steps.deploy.result}}.
        Store the plan in shared storage and return its URL as the result.
    - id: test-a
      pool: bob
      depends_on: [gen-tests]
      prompt: |
        Run suite A from {{steps.gen-tests.result}} against {{steps.deploy.result}}.
        Store the results in shared storage and return their URL.
      on_failure: continue
    - id: test-b
      pool: bob
      depends_on: [gen-tests]
      prompt: |
        Run suite B from {{steps.gen-tests.result}} against {{steps.deploy.result}}.
        Store the results in shared storage and return their URL.
      on_failure: continue
    - id: test-c
      pool: bob
      depends_on: [gen-tests]
      prompt: |
        Run suite C from {{steps.gen-tests.result}} against {{steps.deploy.result}}.
        Store the results in shared storage and return their URL.
      on_failure: continue
    - id: report
      pool: bob
      depends_on: [test-a, test-b, test-c]
      prompt: |
        Write the regression report for build {{params.build}} using:
        A: {{steps.test-a.result}}
        B: {{steps.test-b.result}}
        C: {{steps.test-c.result}}
        Store the report in shared storage and return its URL.
```

`build` is required; `env` defaults to `staging`. Templates substitute params
and results of ancestor steps verbatim. Values supplied by an external caller
are untrusted input to agent prompts: restrict who can trigger a run, and do
not place secrets in params, prompts or results.

Deploy has at most three total attempts, with a two-minute wait before attempt
2 and a four-minute wait before attempt 3. Its 30-minute timeout is per
attempt; the six-hour timeout applies to the whole run. Test generation waits
for a successful deployment. Once it succeeds, the three independent test
steps can run in parallel, limited by available idle pool members, the run's
`concurrency: 3` and the hive-wide cap. Agents may run on different machines;
no particular pool member is guaranteed.

A test's `on_failure: continue` lets independent test branches finish after
it exhausts its attempts. It does **not** make a failed dependency successful:
`report` runs only if all three tests succeed, and is skipped otherwise. The
run fails if any test fails. If a report is needed for failing tests, arrange a
separate reporting process that can inspect failed runs; do not rely on this
step to run after a failure.

## Completion and troubleshooting

Hive frames each kick with the run ID, step ID and attempt number and tells
the agent to report exactly once using `hive-step-done`, for example:

```text
hive-step-done --run <run-id> --step <step-id> --attempt <attempt> --status succeeded --result "<artifact URL>"
hive-step-done --run <run-id> --step <step-id> --attempt <attempt> --status failed --result "<reason>"
```

Use the IDs from the kick, not these placeholders. `--result-file <path>` can
replace `--result`; results are capped at 16 KiB. A failed report, timeout or
turn ending without a report can fail an attempt and trigger its retry policy.
A late or duplicate report, or one from a different agent, is refused. When a
run stalls, check that the agents are running and idle, the budget gate is
open, and reports are accepted; inspect attempt status and failure reason once
the run UI or API is available. If all deploy attempts fail, downstream steps
are skipped. A budget pause prevents new kicks until the gate reopens; the
whole-run timeout still runs.

## Schedule and trigger runs

**These interfaces are planned in [#20645](https://github.com/hivecommons/hive/issues/20645); they are not yet available on this branch.** Once delivered, an owner will validate and save the definition as enabled before starting it. Validation checks configured agents, dependencies, templates and schedule parameters; a disabled definition cannot run. See the [API design](design/task-workflows.md#api) for the planned endpoints and roles.

The example's five-field cron expression schedules `build=nightly` at 02:00
UTC every day, with the default `env=staging`. The timezone is required.
The design skips a scheduled fire if a run of that workflow is still active;
`workflow.tasks.schedules_enabled: false` is intended to disable all schedule
fires without editing definitions. A schedule must supply every required param
that has no default.

For an external scheduler, the design provides a workflow-scoped run-trigger
token. An owner creates it for `regression`, stores the once-displayed value
in the scheduler's secret store, and can revoke it. The token is intended only
to start and read runs of that workflow, not to edit definitions or approve or
cancel work. The planned request is:

```bash
curl --fail-with-body --request POST \
  https://hive.example.com/api/task-workflows/hooks/regression/runs \
  --header "Authorization: Bearer $HIVE_RUN_TOKEN" \
  --header 'Content-Type: application/json' \
  --data '{"params":{"build":"1.4.2-rc1","env":"staging"}}'
```

Replace the host and build with your own; never commit the token. Record the
returned run ID and use the planned token-scoped run-status endpoint to
observe completion. Do not assume a successful start means the tests passed.
Manual owner-triggered runs use the same params and are also planned. The
[design's trigger and authentication sections](design/task-workflows.md#triggers)
describe the intended endpoints and access boundaries.
