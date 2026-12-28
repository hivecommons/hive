# Task workflows on self-managed OpenShift with Bob

This guide explains which OpenShift choices let a task workflow step report completion
(`hive-step-done`) when the step agents use the `bob` backend. It is based on the code and
manifests in this repository. Each statement is marked **Verified in code** (read from the
source, covered by a named unit test where one exists) or **Not verified on a cluster**. No
OpenShift cluster run has been captured yet; the acceptance run in
[Verification run](#verification-run) is the open item of
[#24443](https://github.com/hivecommons/hive/issues/24443).

## Support statement

There is **no official OpenShift support statement yet.** The overlays below exist and the
reporting code is covered by unit tests, but no OpenShift version matrix or cluster CI run
backs them, and the maintainers have not agreed a statement. Treat OpenShift plus Bob plus task
workflows as a pilot configuration until the verification run below is recorded.

Bob is tier T3 (unconfined; container mode is the safe default; see
[backend support tiers](backend-support-tiers.md)). Promotion to T2 is planned
([#24445](https://github.com/hivecommons/hive/issues/24445)) and is not in effect.

## Why the UID matters

A step agent reports with `hive-step-done`, which writes a request file into the pod-local drop
box `/var/run/hive-metrics/step-requests`. Hive attributes the report to the agent whose
per-agent UID owns that file, never to the name inside it. If the owner UID does not identify
exactly one agent, the relay denies the request, writes an error result and renames the file
`.denied`, and the step ends without a report.

**Verified in code** (`src/cmd/hive/task_workflows.go`, `stepRequestAgent`, covered by
`TestStepRequestAgent`): a request owned by UID 0 or an unknown UID, by another agent's UID or
by a UID shared by two agents is refused. Only a UID mapped to exactly one agent, the same
agent the step was sent to, is accepted.

OpenShift's default `restricted-v2` SCC assigns one random UID to the pod, so every agent
shares it. In that shape the relay cannot attribute reports and refuses all of them. The same
shape makes the GitHub write proxy report `shared_uid_mode` (see
[troubleshooting](troubleshooting.md)).

## Choice 1: in-pod agents with per-agent UIDs (hive-netadmin SCC)

Per-agent UIDs are created by the image entrypoint when the pod starts as root and holds the
capabilities to switch users (`SETUID`, `SETGID`, `CHOWN`, `DAC_OVERRIDE`, `FOWNER`,
`FSETID`, plus `NET_ADMIN` for the egress gate). On OpenShift no stock SCC allows adding those
capabilities, so the pod is rejected at admission unless a cluster admin applies the
`openshift-netadmin` overlay first.

1. Cluster admin, once:

   ```bash
   oc apply -k src/deploy/kustomize/overlays/openshift-netadmin
   ```

   It creates the `hive-netadmin` SCC (`restricted-v2` plus exactly the capabilities the base
   Deployment adds, `runAsUser: RunAsAny`, not `privileged`) and the `use` RoleBinding for the
   `hive` ServiceAccount. **Verified in code**: `scc-hive-netadmin.yaml` lists these
   capabilities and `RunAsAny`.
2. Deploy the hive with the `openshift` overlay, which adds the Route and the `anyuid`
   RoleBinding on top of the base manifests:

   ```bash
   oc apply -k src/deploy/kustomize/overlays/openshift
   ```

3. Confirm the pod was admitted by the right SCC:

   ```bash
   oc -n hive get pod -l app.kubernetes.io/name=hive \
     -o jsonpath='{.items[0].metadata.annotations.openshift\.io/scc}'
   ```

   `hive-netadmin` is the expected answer. `restricted-v2` means per-agent UIDs will not
   exist and reports will be refused. `anyuid` alone cannot admit the base Deployment because it
   does not permit adding capabilities.
4. Confirm the UID map has one distinct UID per agent (path **Verified in code**,
   `src/deploy/entrypoint.sh`; the exact JSON layout is **not verified on a cluster**):

   ```bash
   oc -n hive exec deploy/hive -- cat /var/run/hive/uid-map.json
   ```

   Every Bob step agent should appear with its own UID. The dashboard health summary shows a
   `uid_isolation` alert when isolation did not initialize.
5. Persistent `/data`: the base `hive-data` PVC must be bound and writable. Run records, per-agent
   homes (`/data/home/agents/<name>`) and the Bob key store live there. Run **one hive pod**;
   the engine and its run store are per pod.

Everything in this choice is **Not verified on a cluster**: the code paths are unit tested and
the SCC and overlay were read, but a Bob agent on OpenShift reporting through the in-pod drop
box has not been captured.

## Choice 2: sandbox Job runtime (spool, no per-agent UID needed for reports)

A sandboxed agent that uses `sandbox.runtime: job` runs each kick as a Kubernetes Job. Hive
supplies `hive-step-done` to the Job read-only at `/opt/hive/relays`, and the report travels
through the kick's request spool instead of the pod drop box. **Verified in code**
(`handleSandboxStepRequest` in `src/cmd/hive/task_workflows.go`, `SetSandboxStepHandler` in
`src/pkg/github/sandbox_spool_relays.go`, and [sandbox isolation](sandbox-isolation.md)): the
report is attributed to the agent named by the authenticated spool manifest, so the pod's UID
layout does not matter for attribution.

```yaml
agents:
  ace-e2e-1:
    backend: bob
    sandbox:
      enabled: true
      runtime: job
      image: registry.example/ace-e2e-bob:latest   # must contain the Bob CLI, bash and python3
      job:
        env_from_secrets: [bob-api]                # names only, never values
```

Requirements and open points:

- The image must contain the Bob CLI plus `bash` and `python3` (the relays need them). The
  preflight exits 78 if a tool is missing. **Verified in code**: `RelayRequirements`.
- `agent_sandbox.job.workspace_claim` must name the PVC `/data` lives on, and the hive needs the
  Job RBAC shipped in `src/deploy/k8s/sandbox-job-*.yaml`.
- A cluster administrator should annotate the namespace with the Job's images, claims and Secrets
  (here `bob-api`), label it and apply `sandbox-job-admission.yaml`. Until then hive warns that nothing
  limits its Jobs, and with `job.admission_policy: require` it refuses every Job kick.
  See "The Job admission policy" in [sandbox isolation](sandbox-isolation.md).
- Whether the Bob CLI runs correctly as a sandbox Job kick, authenticated from an
  `env_from_secrets` Secret, is **Not verified**. See [secrets for workflows](workflow-secrets.md).
- The hive pod itself must still be admitted. On `restricted-v2` the entrypoint's root phase
  (iptables, chown) cannot run and the pod crash-loops, per the `openshift` overlay header. So
  Choice 2 removes the per-agent UID dependency for step reports, not the SCC need of the hive
  pod, unless you use the degraded mode in [net-admin-requirement.md](net-admin-requirement.md).
- Which SCC and UID a Job pod receives in your namespace is **Not verified**.

## Choice 3: shared UID (`restricted-v2`, reports refused)

If the cluster cannot grant the `hive-netadmin` SCC, in-pod reports are refused by design.
`github.shared_uid_read_token: true` (see [troubleshooting](troubleshooting.md)) only affects
GitHub read tokens and does **not** make the step relay accept reports. Use Choice 2 or do not
run task workflows on that cluster.

## Decision table

| Cluster can grant `hive-netadmin` SCC | Bob agents | Step reports |
|---|---|---|
| Yes | In pod (Choice 1) | Expected to work. Not verified on a cluster |
| Yes, or degraded mode | Sandbox Job (Choice 2) | Attributed through the spool. Bob in a Job not verified |
| No (`restricted-v2` only) | In pod | Refused |

## Verification run

Run the regression example from [task workflows](task-workflows.md) on the cluster with Bob
agents and record the result in the issue:

1. Set `workflow.tasks.enabled: true` and restart. Give each Bob agent a distinct name with its
   governor cadence paused.
2. Validate and start the run, then watch the hive log for `step-done relay: DENIED`. Each such
   line names the UID and the reason (`needs per-agent UIDs`, `unknown uid`, `is shared by
   agents`).
3. A passing run shows the first step `succeeded` with its reported result and its dependants
   started. A refused late or mismatched report is audited as
   `task_workflow_step_report_refused`.

Follow-ups to file if the run fails: the `uid-map.json` check, Bob authentication in a Job pod,
and the SCC a Job pod receives.
