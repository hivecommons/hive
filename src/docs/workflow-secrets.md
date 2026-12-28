# Secrets for task workflows: Bob key, Jenkins and OpenShift tokens

How to supply the credentials a task workflow needs (the Bob API key, a Jenkins token, an
OpenShift service account token) with Kubernetes Secrets, the External Secrets Operator (ESO)
and Vault. Statements are marked **Verified in code** or **Not tested**. None of the Vault and
ESO recipes below has been run against a real Vault; they are standard ESO usage that ends in
the Kubernetes Secret mechanism hive does use. Tracked in
[#24448](https://github.com/hivecommons/hive/issues/24448).

## What hive supports

- **Kubernetes Secret mounted at `/secrets`.** The base Deployment mounts the optional Secret
  `hive-secrets` as a whole volume (not `subPath`) with `defaultMode: 0440` and `fsGroup: 1002`.
  **Verified in code**: `src/deploy/k8s/deployment.yaml`.
- **Bob API key.** Resolved in this order: the configured `api_key_file`, `/secrets/bob_api_key`,
  `/data/secrets/bob_api_key` (written by the dashboard Bob tab), then the env var named by
  `api_key_env`, then `HIVE_BOB_API_KEY`. The first non-empty value wins and surrounding
  whitespace is trimmed. **Verified in code**: `src/crux/config/bob_api_key.go`. A key left in a
  file with a trailing newline is safe; a key in an env var is trimmed too.
- **Sandbox Job credentials.** A Job receives exactly the Secrets named in
  `agent_sandbox.job.env_from_secrets` or the agent's `sandbox.job.env_from_secrets`, as
  environment variables. The setting holds names only, never values, and hive never reads the
  Secret. **Verified in code and docs**: [sandbox isolation](sandbox-isolation.md).

## What is not supported

- **No native Vault or OpenBao workload integration.** Hive does not talk to Vault. Issue
  [#18216](https://github.com/hivecommons/hive/issues/18216) concerns hive's own keystore, not
  workflow credentials.
- **In-pod agents cannot read arbitrary keys from `hive-secrets`.** The mount is `0440` with the
  group `1002`, which the agent UIDs are deliberately excluded from, and the Deployment projects
  only named keys into the environment. Only the Bob key is made group-readable. A Jenkins or
  OpenShift token for an agent that runs in the hive pod has no supported path today. Use a
  sandbox Job agent (below).
- **No secrets in params, prompts or results.** Workflow params, templated prompts and step
  results are stored in the run record and shown in the dashboard. See
  [DAG workflows](workflows/dag-workflows.md).
- **No automatic reload of running agents.** See [Rotation](#rotation).

## Recipe 1: Bob API key from Vault through ESO

Vault to an `ExternalSecret` to the Kubernetes Secret `hive-secrets` to `/secrets/bob_api_key`.
**Not tested** against a live Vault.

1. Store the key in Vault (KV v2), for example at `secret/hive/bob` with property `api_key`.
2. A `SecretStore` (or `ClusterSecretStore`) in the `hive` namespace that authenticates to Vault
   with a Kubernetes auth role bound to a dedicated service account. Give that role read access
   to `secret/data/hive/bob` only.
3. An `ExternalSecret` that creates `hive-secrets` with the key name `bob_api_key`:

   ```yaml
   apiVersion: external-secrets.io/v1beta1
   kind: ExternalSecret
   metadata:
     name: hive-secrets
     namespace: hive
   spec:
     refreshInterval: 15m
     secretStoreRef:
       kind: SecretStore
       name: vault
     target:
       name: hive-secrets
       creationPolicy: Owner
     data:
       - secretKey: bob_api_key
         remoteRef:
           key: secret/hive/bob
           property: api_key
   ```

4. Do not also apply `src/deploy/k8s/secret.yaml` with real values: two owners of
   `hive-secrets` fight each other. If the Secret already holds other keys (dashboard token, App
   key), add them as further `data` entries, or use `creationPolicy: Merge` against the existing
   Secret.
5. Start a Bob agent. If it hangs at an SSO prompt (the key was not found or not readable),
   read the `bob key file is not readable by the agent UID` log line, which names the path and
   mode (**Verified in code**: `verifyBobKeyReadable`).

On OpenShift the SecretStore service account and the `use` rights are ordinary namespace
resources; no extra SCC is needed for ESO itself. **Not tested.**

## Recipe 2: Jenkins token for a workflow step

Because in-pod agents cannot read it, run the step agent in the sandbox Job runtime
([OpenShift guide, Choice 2](task-workflows-openshift.md)).

1. Create a Jenkins API token for a dedicated Jenkins user whose only permissions are Job/Read
   and Job/Build on the folder the workflow triggers. Do not reuse an admin token.
2. Materialize it as a Secret (by hand, or through an `ExternalSecret` as above), for example
   `jenkins-creds` with keys `JENKINS_USER` and `JENKINS_TOKEN`.
3. Name the Secret on the agent: `sandbox.job.env_from_secrets: [bob-api, jenkins-creds]`.
   **Verified in code**: names only, other forms are refused by the config API. List the same
   Secrets in the namespace annotation `hivecommons.dev/sandbox-job-secrets`, or the Job admission
   policy refuses the kick (see [sandbox isolation](sandbox-isolation.md)).
4. The step prompt refers to the environment variables by name and never contains the value.
   The credential belongs to that workload, and anything in the Job's environment is visible to
   the agent, so keep the token narrowly scoped.

## Recipe 3: OpenShift service account token

Prefer a short-lived token and the narrowest role.

1. Create a ServiceAccount in the target namespace with a Role that grants only the verbs the
   step needs (for example `get`, `list`, `watch` on `pipelineruns.tekton.dev`, plus `create`
   if the step must start a run).
2. Issue a time-bound token (`oc create token <sa> --duration=24h`) and store it in Vault, or let
   ESO refresh it, then expose it to the Job with `env_from_secrets` as in Recipe 2.
3. Never grant `cluster-admin`, and never reuse the hive's own `hive` ServiceAccount.

**Not tested** end to end.

## Rotation

- **Bob key, mounted Secret.** Update the Vault value and let ESO refresh (`refreshInterval`),
  or update the Secret directly. The kubelet refreshes a whole-volume Secret mount in place, and
  hive reads the key file at each agent launch (**Verified in code**: the resolver is called per
  launch). Agents already running keep the key they were started with, so restart each Bob
  agent after rotating. Live rotation behavior on a cluster is **Not tested**.
- **Revoke first when leaked.** Revoke the old key at the provider, then rotate.
- **Job credentials.** Each Job is created from the Secret named in the pod template, so the
  next kick uses the new value. A kick in progress keeps its environment.
- **Dashboard-saved key.** A key saved in the Bob tab lives on the PVC at
  `/data/secrets/bob_api_key`, and the saved `api_key_file` path in `hive.yaml` is consulted
  before `/secrets/bob_api_key`, so it wins over a mounted Secret. Pick one source and clear the
  other before rotating, or the old key keeps being used.
