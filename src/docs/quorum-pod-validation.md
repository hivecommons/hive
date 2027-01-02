# Quorum pod validation runbook

How to run the cluster validation for [Quorum in its own pod](meetings.md#quorum-in-its-own-pod) ([#27251](https://github.com/hivecommons/hive/issues/27251), slice 6: a run on a real cluster). The mode is merged and unit-tested against fake API servers; this runbook is how its behaviour on a real cluster is checked and re-checked after a change to the pod runner, the admission policies or the Quorum bundle.

Everything here is driven by one script, `src/deploy/quorum-pod-validate.sh`, which deploys a disposable test hive into its own namespace on a cluster you choose, runs the checks and prints the results table. The namespace (and everything in it) is deleted when the script exits, unless you pass `--keep`.

## What the run covers

The script deploys the test hive exactly as the [design record](../../docs/rfc-27251-quorum-pod.md) describes a restricted spoke: the two shipped admission policies, the sandbox Roles, a default-deny NetworkPolicy with the operator-side policies (hive's egress to the Quorum port, the stub and the API server, Quorum's own egress selected by the reserved role label), and a hive with meetings on, `meetings.quorum.mode: pod`, no GitHub token, no watched repositories and no hub registration. The API-server rule is the harness's own need, not one the design record names: the test hive creates the Quorum Job and its Secret and reads their pods through the API, and the rule is derived from the cluster's `kubernetes` Endpoints so it also holds on hosted control planes, where the API server is no pod a selector could name.

No real credentials are used. A stub model pod (run from the script's sibling `quorum-stub-model.mjs`) stands in for the meetings model, the transcription service and the TTS service, so the persona answers, hears and speaks through fixed responses. The fake meeting is a companion meeting driven over the dashboard API: it needs no Discord login, no Vexa and no audio, and it exercises the same join, listen and speak paths through the Quorum pod.

The checks, one table row each:

| Row | What must happen |
|---|---|
| Never falls back | Without the namespace's `hivecommons.dev/sandbox-job-quorum-image` annotation, hive refuses to start Quorum, names the annotation in its log, and starts no child process. |
| Quorum starts in its own pod | Once the annotation is set, hive creates the `hive-quorum-*` Job, its pod runs, and hive reports Quorum healthy. |
| Join, listen, speak (fake meeting) | A companion meeting joins, a text segment is heard (it reaches the transcript), and a spoken reply is delivered and reported played. |
| Hive restart during a meeting | The hive pod is deleted mid-meeting; the Job is replaced and the meeting is live again, under the 30s bar of the [first pass](https://github.com/hivecommons/hive/issues/27251) measured from the new pod running. |
| Quorum pod lost during a meeting | The Quorum pod is deleted mid-meeting; hive replaces the Job, the meeting stays live, and a further spoken reply arrives. |
| Kick Job with the Quorum role label | A Job named `hive-kick-*` carrying `hive.kubestellar.io/role: quorum` is denied by the admission policy's role-label rule; the same Job without the label is admitted. |
| Quorum pod resources | The Quorum pod's observed CPU and memory, recorded against the mode's unmeasured defaults (requests 500m/512Mi, limits 2 CPU/1Gi). A skip, not a failure, when the cluster has no metrics-server. |

A node drain is the one first-pass check the script does not automate: draining a node affects other tenants of a shared cluster. To run it by hand, cordon and drain the node the Quorum pod runs on (`kubectl cordon <node> && kubectl drain <node> --ignore-daemonsets --delete-emptydir-data`) while a meeting is live, then verify the same things the pod-loss row verifies. The script's pod-loss row (deleting the Quorum pod) covers the hive-side reaction; the drain additionally proves the Job's pod comes back through node pressure.

## Prerequisites

- A Kubernetes cluster you may create namespaces on, with a network plugin that enforces NetworkPolicy (without enforcement the network rows are vacuous, though they still pass) and a default StorageClass (the test hive's `/data` is a small PVC, so the meeting store survives the restart check).
- `kubectl` whose current context points at that cluster, and whose user may apply cluster-scoped `ValidatingAdmissionPolicy` objects (the script applies the two shipped policies; this is idempotent and the bindings only match labelled namespaces).
- `curl` and `jq` on the machine running the script.
- The hive image to test: the default is `ghcr.io/hivecommons/hive:stable`; pass `--image` with any other reference (for example a specific `ghcr.io/hivecommons/hive@sha256:<digest>` you want to pin). A tag works when the runtime reports its digest, which the script resolves; a PR head has no published image, so build and push one first or point at a published tag.

## Run it

```bash
src/deploy/quorum-pod-validate.sh
```

Options: `--image REF` (hive image), `--namespace NAME` (default a generated `hive-quorum-validate-*` name), `--keep` (keep the namespace on exit), `--timeout SEC` (per-wait timeout, default 240), `--discord` (the real Discord step below).

The script prints a table at the end, in the shape of the first-pass report on the issue, and exits non-zero when any row failed. Keep the output with the change that needs validating (a PR, an issue comment): the resources row is the measurement the design record asks for, and one run is a sample, not a baseline.

On failure, the two places to read are `kubectl -n <namespace> logs deployment/hive` (the gate, the admission probes, the supervisor) and the Quorum pod's own logs (`kubectl -n <namespace> logs job/<the hive-quorum-* job>`). The script prints excerpts of both on the failing row where it can.

## The real Discord step

The fake meeting covers the machinery; the Discord step proves the same paths against the real gateway and a real voice channel. It is one command, run against a namespace kept from a fake pass:

```bash
src/deploy/quorum-pod-validate.sh --keep            # the fake pass, namespace kept
kubectl -n <namespace> create secret generic hive-quorum-discord-token --from-literal=token=<the bot token>
src/deploy/quorum-pod-validate.sh --discord --namespace <namespace>
```

The bot token lives in the Secret `hive-quorum-discord-token`, key `token`, in the test hive's namespace; it is the only owner-only step. The script never reads, copies or prints the token: it wires the Secret into the hive Deployment as an environment source and lets Kubernetes pass it to hive, which puts it in the per-Job Secret as it does for any credential. If the Secret is missing, the script stops with one sentence:

> Create a Discord test bot and put its token in the test hive's Secret, as the runbook says.

What the Discord step needs from the owner, before the one command:

- A Discord application with a bot, invited to a test server with the `bot` and `applications.commands` scopes and the permissions **View Channels, Connect, Speak, Send Messages** (integer `3148800` in an invite URL; [Discord setup](meetings.md#discord) names only the connect-and-speak minimum, but the consent notice and chat replies also need Send Messages and View Channels).
- A voice channel for the test (a dedicated one, so the tone the step plays is not heard in a working channel), and a person in it who can run `/hive join` and speak.
- The cluster's Quorum egress open to Discord: the step replaces the namespace's Quorum egress policy with an allow-all one, because Discord voice is UDP to arbitrary addresses. On a cluster where you cannot allow that, do not run this step.

When the step runs, it prints what it is waiting for; the person in the voice channel runs `/hive join` and says something audible. The script approves the join request, waits for the meeting to go live, and proves the listen path (a transcription request reached the stub, from the operator's audible speech) and the speak path (a speech synthesis request reached the stub, and the reply plays into the channel as a soft two-note tone). Both are counted as new requests since the meeting went live — the stub's counters are cumulative and the earlier fake pass already served speech — so traffic from that pass cannot satisfy the Discord row. The stub's fixed transcription line always addresses Betty, so her reply is deterministic; the run checks the pipeline, not recognition accuracy.

Afterwards the meeting can be left (`POST /api/meetings/<id>/leave`, or `/hive leave` in the channel), and the whole namespace deleted with `kubectl delete namespace <namespace>`, which removes the per-Job Secret and the bot token with it.
