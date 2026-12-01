# Spektacular and Project Inception

## Audience

Use this page to choose between operating the existing runner and implementing a compatible planning CLI. A run turns a triaged issue into a specification, a plan, then implementation work.

## Operator path: use the existing runner

Follow [Using Spektacular with Hive](https://docs.hivecommons.dev/docs/hive/spektacular-runs) for installation, project visibility, enablement, and a first run. Before enabling it, the Spektacular binary and the project/artifacts must be reachable **from the Hive process**, not just a contributor's clone.

The `runs:` and `governor:` settings belong to **Hive's configuration** (the file selected by `--config`/`HIVE_CONFIG`, normally `hive.yaml`), not Spektacular's project `config.yaml`. Use the deployment's supported settings path; see [configuration ownership](../agent-configuration.md#where-configuration-lives). The runner is installed **at boot**, so restart after enabling it and check for `[spektacular] stage runner installed`. Then verify a known artifact with `spektacular status <name> --format json` in Hive's own working directory and environment.

Operators do not need to implement the interface below. Keep the tool's version compatible with the commands and JSON fields Hive consumes.

## Concepts

A **lease** records temporary ownership of one workflow stage. An **artifact** is the resulting specification or plan; a **receipt** records stage completion. The **planner** imports plan tasks into work that an owner must approve before implementation. For example, a final specification can finish the `spec` stage without granting permission to implement its unapproved plan.

Run triage admits a `spec`-classified issue into a long-running run when Spektacular support is enabled (Inception approval was a second admission path until the inception API was retired). The stage runner is installed at boot only when that same config flag is true (`src/cmd/hive/spektacularwire.go:19`).

Spektacular owns artifact state; Hive owns the workflow lease. Hive polls Spektacular for `spec` and `plan` artifacts, advances leases on final documents, and imports final plan tasks into Hive's planner (`src/pkg/spektacular/adapter.go:97`). The dashboard side stays decoupled through the stage lease interface and `SetStageRunner` (`src/pkg/dashboard/stage_leases.go:87`).

## Interface

<details>
<summary>CLI-author contract, payloads, and implementation references</summary>

Hive talks to a CLI executable, configured by `runs.spektacular.binary` with default `spektacular` (`src/pkg/config/runs_config.go:137`). The runner executes commands through `BinaryExec`, which runs the configured binary with arguments and captures stdout (`src/pkg/spektacular/runner.go:249`).

Hive is built against one spektacular release, `spektacular.PinnedVersion`, which both images install once (see [the spektacular pin](../cli-pins.md#the-spektacular-pin)).

Required status command (`Runner.Status` in `src/pkg/spektacular/runner.go`):

```sh
spektacular status <name> --format json
```

The runner reads the `specs[]` entry whose `name` is the bare name: its `document_status` and `current_step` for the spec stage, and those of its `plan` for the plan stage. A trimmed example of the report the pinned release prints (full recordings are in `src/pkg/spektacular/testdata/status-0.35.0/`):

```json
{
  "error": false,
  "epic": null,
  "requested": "20261201151748-306bfe37-demo",
  "specs": [
    {
      "name": "20261201151748-306bfe37-demo",
      "state": "in_progress",
      "document_status": "final",
      "current_step": "finished",
      "plan": {
        "name": "20261201151748-306bfe37-demo",
        "document_status": "final",
        "current_step": "finished",
        "tasks": [
          {
            "id": "7c1e4b0a-9d3f-4e2a-8b61-0f5d2c9a7e34",
            "title": "Export the task list",
            "milestone": 1,
            "repo": {"name": "smoke", "location": ""},
            "depends_on": ["0b9f6d2e-5a41-4c7b-9e08-3d1f7a6c2b95"],
            "execution": {"type": "agent", "reason": ""},
            "completed": false
          }
        ]
      }
    }
  ],
  "workflow": null
}
```

Hive decides progress from `document_status`, `current_step`, and the `workflow` block's `completed_steps`; `updated_at` is informational and never decides progress. `document_status: final` advances; `draft` (or empty) waits; `stale` parks the run for human attention.

Final-plan task list: the same report's `plan.tasks`, mapped to `Plan`/`PlanTask` (`Runner.ExportPlan`). `execution.type` `agent` becomes `agent_suitable` and `human` becomes `human_required`; any other type is refused. A plan without task structure has no `tasks`, and Hive falls back to `spektacular plan file read <name> plan` and its small markdown task-list convention (`Runner.ExportPlanFallback`).

</details>

## Step-by-step: use or emulate Spektacular

**For CLI authors:** these are compatibility requirements, not additional operator setup. For an existing installation, use the operator route above.

1. Enable the runner:

   ```yaml
   runs:
     max_stage_retries: 2
     spektacular:
       enabled: true
       binary: spektacular
       poll_interval_s: 30
   ```

   Put these in the Hive configuration described above. These fields are `SpektacularConfig` and default off (`src/pkg/config/runs_config.go:137`); restart Hive to install the runner.
2. Ensure the binary prints the `status <name> --format json` report above and serves `plan file read <name> plan`; the per-kind `spec status` / `plan status` verbs were removed upstream in 0.25.0.
3. Use the bare artifact name as the CLI address. Hive normalizes `<name>.md` and `<name>/plan.md` to `<name>` with `ArtifactKey` (`src/pkg/spektacular/runner.go`).
4. Let Hive own stage leases. `RunStageLeaseAccessor` lists pending stages as work items when `run_stages: true` is enabled (`src/pkg/worksource/run_stage.go:37`).
5. Let Hive import final plan tasks. `ImportRunPlan` admits exported tasks as a draft Hive plan; implement work is listed only after approval (`src/pkg/dashboard/stage_leases.go:485`).

## Example flow

1. Run triage classifies an issue as `spec`; when Spektacular is enabled, Hive admits it as a `spec` run (see [Runs](../runs.md)).
2. The runner polls `spektacular status <name> --format json` until the spec is final (`Runner.Status`).
3. Hive writes a stage receipt and advances the lease to `plan` (`src/pkg/spektacular/adapter.go:97`).
4. The runner polls the same report for the plan; on final it imports the plan's tasks (`Runner.ExportPlanWithFallback`).
5. Hive exposes implement work as run-stage items after plan approval (`src/pkg/worksource/run_stage.go:62`).

## Testing

Use `pkg/spektacular/testdata/spektacular-fake/spektacular`, which implements the CLI scenarios documented by the runner page. Tests cover no direct file access, status parsing (including recorded output of the pinned release in `status_recorded_test.go`), stale/final transitions, retries/escalations, the plan document fallback, the single-install pin guard (`pin_test.go`), and dashboard lease integration (`src/pkg/spektacular/adapter_test.go`, `src/pkg/dashboard/spektacular_runner_test.go`).

## Operational notes

- Auth and secrets: Hive invokes a local binary; any Spektacular backend credentials belong to that tool's own environment, not to Hive's dashboard token.
- Rate limits: tune `poll_interval_s`; every active `spec` or `plan` stage is polled at that cadence (`src/pkg/config/runs_config.go:145`).
- Failure modes: missing artifacts become typed not-found errors; stale/replaced documents are refused rather than silently rebound; expired leases retry until `max_stage_retries` then escalate (`src/pkg/spektacular/runner.go`, `src/pkg/spektacular/poll.go`).
- What is exposable: the status report, run-stage work items and stage receipts. (The `/api/campaigns` projection was retired with inception campaigns.)
- What is not exposable: Hive does not open Spektacular files directly, does not provide a generic planning-engine registry, and does not let a third-party engine mutate Hive's leases except through the configured runner boundary.

## Gaps

- A different inception/planning engine can work only by behaving like the Spektacular CLI or by adding new Hive code. There is no named `runs.<engine>` registry for Project Inception yet; tracked in [#10175](https://github.com/hivecommons/hive/issues/10175).
