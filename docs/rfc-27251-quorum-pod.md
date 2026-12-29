# RFC #27251: Run Quorum in its own pod

Status: proposed. Slices 1 (split the supervisor), 2 (no proxy for Quorum
calls), 3 (admission), 4 (the pod runner) and 5 (config, gate and
documentation) are implemented; the four decisions below are answered on the
issue, and slice 6 (a run on a real cluster) remains. The decisions belong on
[#27251](https://github.com/hivecommons/hive/issues/27251); per the
[RFC process](../src/docs/rfc-process.md), the issue is where they are made
and this page is the design record behind them. It checks the proposal against
the code on `v6`, answers the issue's six open questions with a recommendation
each, lists what the proposal must add before it is safe, and splits the work
into slices.

Depends on: the sandbox Job admission policy,
[#27248](https://github.com/hivecommons/hive/issues/27248)
([#27252](https://github.com/hivecommons/hive/pull/27252), merged).
Related: the copy transport
([#19621](https://github.com/hivecommons/hive/issues/19621),
[#19971](https://github.com/hivecommons/hive/issues/19971)) and Quorum's
transport posture
([quorum#249](https://github.com/hivecommons/quorum/issues/249)).

The statements about code come from reading it. Nothing was run on a cluster.

## Summary

The proposal fits the code: a suspended Job, an owned Secret, an owned ingress
policy and a resume are what the copy transport already does. Five things
needed to change or be added; the third is done in slice 2, the rest are
open:

1. **The gate is too narrow.** "Every enabled agent is a Job" does not cover
   everything that runs a model CLI in the hive pod. User sessions, on by
   default, are the largest omission.
2. **Admission needs more than a new name prefix.** Quorum reads secrets from
   files, and the policy in #27252 denies Secret volumes. It also denies the
   reserved role label the operator's egress rule would select.
3. **The bearer token could leak to a proxy.** Hive's two Quorum HTTP clients
   honoured `HTTP_PROXY`. That is harmless on loopback and not on a pod IP.
   Fixed in slice 2: both default clients now use a transport with no proxy.
4. **Restarts need an explicit rule.** Hive cannot read the Secret back, so it
   cannot adopt a running Quorum. It must remove the old pod before it starts
   a new one, or two Quorums share one Discord bot token.
5. **A kick Job's lifetime rules do not fit.** Kick Jobs have a deadline, and
   the orphan sweep would never remove a leaked Quorum Job.

## What exists today

| Piece | Where | Fits as is? |
| --- | --- | --- |
| Suspended create, owned Secret and policy, resume | `src/crux/kubejob/copy.go`, `attempt.go` | The sequence fits. The code is tied to one kick with a workspace. |
| Health checks and restart backoff | `src/pkg/meetings/quorumproc/quorumproc.go` | Yes, since slice 1: the loop is separate from the `exec.Cmd` start and stop. |
| Supervisor seam | `quorumSupervisor` in `src/cmd/hive/meetingswire.go` | Yes, since slice 1: the client reads `Endpoint()` on every call, so it follows a pod's address. |
| Hive's own image, by digest | `resolveHiveImagePlan` in `src/crux/kubejob/relays.go` | Yes. |
| Roles | `sandbox-job-rbac.yaml`, `sandbox-job-copy-rbac.yaml` | Yes, no new verb. |
| Orphan sweep | `src/crux/kubejob/sweep.go` | No. It skips Jobs whose agent label does not end in `-sandbox` or `-verify`. Since slice 4 that is enough: the pod runner's boot takeover lists `hive-quorum-*` Jobs itself and removes the stale ones, so the sweep never needs to know about them. |
| Listen validation | `validateMeetingsListen` in `src/pkg/config/meetings_config.go` | Keep it for the child-process mode. Pod mode does not use `listen`. |

## The gate

The goal is that nothing an attacker can steer shares a pod with a token that
can create Jobs. `AgentConfig.SandboxEnabled` and `SandboxRuntime` answer that
for agents. These also run in the hive pod (found by reading the callers of
`exec.Command`; slice 5 repeated the search over the model-CLI paths — the
dashboard's model-catalog probes carry no untrusted content, and everything
else is a row below):

| Process | Setting | Recommendation |
| --- | --- | --- |
| Agents not on `runtime: job` | `agents.<name>.sandbox` | Refuse pod mode. |
| User sessions: interactive CLIs with tools | `dashboard.sessions.enabled` (on by default) | Refuse pod mode unless off. |
| Spektacular hub executor: a CLI working in a checkout | `runs.spektacular.hub_executor.enabled` | Refuse pod mode unless off. |
| Meeting research agents (`research-1..N`): added to the runtime when meetings are on, never in `agents` | `meetings.research_pool_size` | Do not start them in pod mode. The pool needs a running agent and reads findings from its pane, so they cannot be Jobs yet. |
| Reviewer and advisor turns through the Claude CLI | `governor.reviewer_backend`, `advisor.backend` | Allow. Launched with no tools. |
| Meetings model through an agent backend | `meetings.llm` | Allow. Launched with no tools. |
| Classifier through a CLI | the ioscan classifier | Allow. Launched with no tools. |

The last three rows read untrusted text, but have no tool to open a file with.
Allowing them accepts a bug in those CLIs as a remaining risk, and the
documentation should say so.

Three more rules:

- **Check every write, not only boot.** Agents and sandbox settings change from
  the dashboard and by config reload. While pod mode is on, a change that
  would break the gate is refused, with a message naming the setting.
- **Count paused agents, and check an agent when it is enabled.** Either can
  start later without another change to meetings settings.
- **Never fall back.** If the gate, the admission check or the Job fails,
  meetings are unavailable and the log says why. Starting the child process
  instead would put Quorum back in the hive pod unnoticed.

The gate protects the token only from now on. An agent that ran in the pod
earlier could have copied it, so an operator should restart the hive pod after
moving the last agent, and use a short-lived projected token as
`sandbox-job-rbac.yaml` describes.

## The Quorum Job

- **Name and labels.** `hive-quorum-<id>`, the usual `managed-by` and `job`
  labels, and `hive.kubestellar.io/role: quorum` on the pod.
- **Command.** `node /usr/local/lib/quorum/quorum.mjs serve`, from hive's own
  image by digest. `meetings.quorum.binary` may be a path that exists only in
  the hive container, so pod mode refuses a non-default value.
- **Listen.** `QUORUM_LISTEN=0.0.0.0:8477`, set by hive.
- **Security context.** The relay init container's: non-root, read-only root
  filesystem, all capabilities dropped, no privilege escalation, `RuntimeDefault`
  seccomp. Add an `emptyDir` for `/tmp`. The hive image starts as root through
  its entrypoint, which the explicit command bypasses, so the uid must be set
  except where the platform assigns one (OpenShift).
- **No data claim** and `automountServiceAccountToken: false`.
- **Lifetime.** `backoffLimit: 0` and `restartPolicy: Never`, so hive's
  supervisor is the only thing that restarts Quorum. No
  `activeDeadlineSeconds`: `jobManifest` always sets one, which would end
  Quorum about an hour after it started by default.
- **Resources.** Requests and limits from config. Quorum decodes audio and
  suppresses noise, so a default needs a measurement. When the operator sets
  neither, hive applies requests of 500m CPU and 512Mi and limits of 2 CPUs
  and 1Gi. These are not measured; slice 6 should check them.
- **Image.** A digest is required. When the runtime reports none and hive's
  pod spec pins none, the start is refused.
- **Owner.** The Job is owned by hive's own pod, so deleting that pod (a
  scale to zero, a rollout, a drain) removes the Job, its Secret and its
  NetworkPolicy. No hive process is needed for that.

### Environment

`quorumproc` passes on hive's proxy variables, CA file paths, `HOME` and every
`QUORUM_*` variable. In another pod:

- CA paths and `HOME` name files that are not there. Do not pass them.
- A proxy on hive's loopback is unreachable. Do not inherit the proxy
  variables; the operator sets Quorum's proxy explicitly.
- `QUORUM_*` settings still pass, but a value in a Job spec is readable by
  anyone who can read Jobs. Pass a known list (`quorumPodEnvNames` in
  `src/crux/kubejob/quorumpod.go`), which holds no `*_FILE` name, since those
  name files in the hive container.

### Hive's client

Before slice 2, `quorumproc.New` and `meetings.NewClient` both built an
`http.Client` with no transport, so Go's default applied and honoured
`HTTP_PROXY`. Go exempts loopback but not a pod IP. On a spoke with
`HTTP_PROXY` set, every call would have gone to the proxy with the bearer
token and meeting content in clear text. Slice 2 fixed this: both default
clients now clone Go's default transport with `Proxy` unset. (`bridgeDo` in
`copy.go` also never proxies, though it builds a bare `http.Transport`
rather than cloning the default.) A caller-supplied `http.Client` is still
used as given. The request to `/healthz` needs no token, so it proves only
that Quorum is up.

### Replacement and restart

Hive has `create` on Secrets and no `get`, by design. After a restart it cannot
recover the token of a running Quorum, so it replaces it:

1. Take a namespaced ownership claim, so that only one hive process manages
   Quorum. Hosted spokes roll with `maxSurge: 1` and `maxUnavailable: 0`
   (`src/pkg/hub/saas_provision.go`), so during a rollout the old process is
   still serving when the new one starts, and this sequence must not assume a
   single manager: a process that is being replaced must stop creating Quorum
   Jobs, the new one waits for it, and the claim is held across the whole
   delete-and-create sequence, because list-then-create is not atomic and two
   processes would otherwise each create a Job on the same bot token. Then list
   Jobs with hive's `managed-by` label and delete every `hive-quorum-*`.

   The claim (decided in slice 4, `src/crux/kubejob/quorumpod.go`): the Job
   NAME is the claim. It is derived from the hive id, so it is the same for
   every manager of one spoke, and the API server admits only one Job per
   name — the create itself is atomic, which holds the claim across the whole
   delete-and-create sequence. The manager annotation
   (`hive.kubestellar.io/quorum-manager`) names the hive pod holding it, as
   `<pod name>/<pod uid>`. A starting process lists `hive-quorum-*` Jobs and,
   for each: its own earlier Job goes (the token went with its Secret); a Job
   whose manager pod no longer exists, or whose uid differs, is stale and
   goes; a Job whose manager still lives is waited for, never deleted, and a
   start that still finds it after the takeover timeout defers with an error
   naming the manager (the supervisor retries). A create that loses the race
   (HTTP 409) reads the winner's annotation and defers the same way, so two
   managers never delete-and-create against each other. This needs no RBAC
   verb the kick launcher does not already hold, so the roles row in "What
   exists today" stands. The plain `src/deploy/k8s` Deployment uses
   `Recreate`, so its pods never overlap.
2. Wait until their pods are gone. Quorum holds a Discord gateway session, and
   a second one on the same bot token would receive the same `/hive join`.
3. Create, resume and dial the new Job, then update the client's address.

The same sequence serves a failed pod and a changed credential. It also cleans
up a Job left suspended by a crash between create and resume. On shutdown hive
deletes the Job. If only the hive container dies, Quorum stays connected until
hive is back; if the hive pod is deleted, the Job's owner reference takes
Quorum with it. Meetings already survive losing Quorum through
`Manager.Resume`, and the client must take the new address and token together.

A boot with pod mode off (today, every boot) deletes the `hive-quorum-*` Jobs
this process or a gone manager left (`RemoveLeftoverQuorumJobs`), because the
orphan sweep skips them and their pods hold the Discord token. A live other
manager keeps its Job. A manager whose pod is `Failed` or `Succeeded` (an
evicted pod stays listed) counts as gone, here and in the takeover. Slice 5
must not run this cleanup when the mode is `pod`.

## Admission

The two policies need these changes for `hive-quorum-*`, on top of #27252:

| Policy | Rule today | Needed |
| --- | --- | --- |
| Copy objects | Names must start with `hive-kick-` | Also admit `hive-quorum-`. The Secret owner, selector, port and resume rules hold unchanged on port 8477. |
| Jobs (#27252) | Names must start with `hive-kick-` | Also admit `hive-quorum-`, with the rules below. |
| Jobs (#27252) | Volumes are `emptyDir` or an allowed claim | For Quorum: `emptyDir`, and a Secret volume naming the Job's own Secret. No claims. |
| Jobs (#27252) | Pod labels are hive's own or listed | Require `role: quorum` on a Quorum Job, and deny it on every other. |
| Jobs (#27252) | The command is not limited | For Quorum, pin the exact command, one container and no init containers. |
| Jobs (#27252) | Hooks, probes and mounts are not limited, except a probe or hook `host` | For Quorum: no lifecycle hooks or probes, and only the mounts hive sends (its Secret read-only at `/etc/quorum`, scratch at `/tmp`, no `subPath`), so the pinned command cannot be bypassed or its bundle replaced. |
| Jobs (#27252) | Opt-ins apply to the whole namespace | Ignore them for Quorum: no host access or privileged mode, whatever a kick is allowed. |

The label rule carries the most weight. The operator's egress policy trusts
`role: quorum`, so if a kick Job could carry it, any agent would get Quorum's
route. Pinning the command matters for the same reason: a holder of hive's
token must not be able to run something else under that label. Environment
values need a rule too, because `NODE_OPTIONS` can load code into a pinned
`node` command. The policy should allow only `QUORUM_*`, the proxy variables
and `TZ`.

Hive probes both policies with a server-side dry run before it creates
anything. A policy from before this change denies `hive-quorum-*` outright, so
an outdated copy fails closed. The probe should send a `hive-quorum-*` Job that
breaks one of the new rules and require that rule's own denial message, not
only the policy's name, so that a pass proves the new rule exists. The existing
copy probe accepts any denial that carries the policy's name
(`deniedByCopyAdmission` in `src/crux/kubejob/copy_admission.go`), and an
outdated policy returns exactly that for a rule-breaking `hive-quorum-*` Job;
built the same way, the Quorum probe would pass against it and the failure
would appear only at the real create.

The review of the admission slice recorded three tightenings, landed before the
mode is enabled anywhere, each with its own probe: the Jobs policy pins a
Quorum Job's image to the one the namespace annotation
`hivecommons.dev/sandbox-job-quorum-image` names (hive's own image, as an exact
reference or `<repository>@*`, so the pinned command cannot run another
image's bundle), requires the hardened security context hive's manifest sends
(`RuntimeDefault` seccomp on pod and container, non-root, read-only root
filesystem, every capability dropped, no privilege escalation), and admits
only the fixed list of `QUORUM_*` names hive passes (`quorumPodEnvNames` plus
the ones hive sets itself), not any `QUORUM_*` name.

## Open questions, with recommendations

### 1. Is a long-lived Job the right object?

**Yes.** It needs no new permission, and one launcher and one admission policy
cover it. A Deployment would restart Quorum while hive is down, but hive is
Quorum's only client, so there is nothing to serve then. The Deployment would
also need `apps` create, a second way to start pods that needs its own policy.

### 2. Can every backend run as a Job?

**Not proven.** The gate can be met today only with a subset:

- `sandboxCLICommand` has a specific non-interactive command for `claude`,
  `codex`, `copilot`, `goose`, `agy` and `omp`. The built-in gateway backends
  (`vllm`, `llm-d`, `litellm`, `watsonx`) run through `claude` and need the
  inference listener (#19619).
- `cline` runs as a Job when `job.env_from_secrets` names its provider Secret.
- Every other backend gets the bare binary with the prompt on stdin. Whether
  each one then runs unattended is untested here.
- A configured gateway's own name is resolved by the package-level
  `backendBinaryName`, which does not know configured names. By reading, such
  a kick fails with "unknown backend"; it needs a test.

On-demand agents use the same kick path, so they are not a separate case. User
sessions have no Job form at all. The gate should check the configured runtime,
not promise that a backend works, and the documentation should list the
backends proven in a Job.

### 3. How does a dashboard-set Discord token reach the pod?

**Hive puts it in the per-Job Secret.** `meetingsQuorumOptions` already
resolves the Discord, Vexa, transcription and TTS secrets from the keystore, so
one path covers all four and the dashboard keeps working. The Secret is mounted
as files, because Quorum reads secrets only from files.

The cost: the credentials are sealed under `/data/secrets` today, and would
also sit in the cluster's datastore while the Job exists. Anyone who can read
Secrets in the namespace can read them. Operators should turn on encryption at
rest. A Secret the operator supplies would avoid hive handling the value, but
the dashboard fields would then do nothing. It can be added later.

### 4. Which port?

**8477.** The shipped NetworkPolicy rule already pins it, each pod has its own
address so nothing collides, and `QUORUM_LISTEN` accepts it. A second port
would widen the rule for kick Jobs as well.

### 5. Is plain HTTP enough?

**A maintainer must decide this one.** quorum#249 settled that Quorum never
terminates TLS, and that clear text is acceptable only on loopback or a network
trusted with the token and the content. The content is live transcripts and
companion audio.

Recommended: accept plain HTTP for the first version, on the terms the copy
transport already has (a bearer token per Job, and ingress only from hive's
pod), and state the condition in the documentation. The mode is opt-in, and its
operators control the pod network. Two limits to state plainly: a NetworkPolicy
does nothing on a network plugin that does not enforce it, and it does not
encrypt. An operator who needs encryption can use a plugin that encrypts pod
traffic. If that is not acceptable, the alternative is a TLS sidecar with a
certificate from hive's proxy CA, which already issues them for the Job
listeners. It adds a second container to the admission rules.

### 6. Is a separate uid worth doing first?

**Worth doing, but separately.** It helps every hive, including those not on
Kubernetes, and needs none of the machinery here. The image already has the
pattern, conditionally: with per-agent UID isolation on, the reviewer CLI runs
as its own `hive-turn` user, but without it `ReviewerTurnExecUser` in
`src/pkg/dashboard/reviewer_turn.go` returns an empty spec and the CLI runs as
the hive uid. A Quorum user would rest on the same setting and the same
entrypoint provisioning, so the child-process mode without isolation still runs
Quorum as the hive uid. The work is a user for Quorum, secret files that user
can read, and a way for hive to stop a process it does not own. It should be
its own issue and should not block this one.

## Config

```yaml
meetings:
  quorum:
    mode: pod            # child (default) | pod
    pod:
      resources:
        requests: { cpu: 500m, memory: 512Mi }   # illustrative, not measured
      node_selector: {}
      tolerations: []
```

`mode: pod` is refused, naming the setting at fault, when the gate is not met,
when `listen` or a non-default `binary` is also set, or when hive is not
running on Kubernetes. Pod mode applies at boot, like the other Quorum settings.

The operator provides, before turning it on: both admission policies, the copy
Role, the namespace label and annotations, an egress rule from hive's pod to
port 8477 where egress is denied by default, and the egress policy for
`hive.kubestellar.io/role: quorum`.

## Slices

Each is one pull request. The first two change no behaviour and do not depend
on the decisions below.

1. **Split the supervisor.** Separate the health and backoff loop in
   `quorumproc` from the `exec.Cmd` runner, and let the client take a new
   address and token. Done: the loop supervises an `instance` that a start
   function returns, and the client asks the supervisor for the current address
   and token on every call.
2. **No proxy for Quorum calls.** Give both clients a transport without a proxy.
   Done: both default clients now use Go's default transport with `Proxy` unset.
3. **Admission.** Extend both policies and the probe for `hive-quorum-*`, with
   policy tests for each row of the table above. Done: both policies admit
   `hive-quorum-*` (the copy policy by name prefix, the Jobs policy under the
   rules of the table above — pinned command, one container, no init
   containers, hooks or probes, fixed mounts, its own Secret, the reserved
   role label required on a Quorum Job and denied on every other, no opt-in host access, only `QUORUM_*`,
   proxy and `TZ` environment as plain values), and
   `Launcher.verifyQuorumAdmission` in `src/crux/kubejob/quorum_admission.go`
   probes both with a server-side dry run before `StartQuorumPod` creates
   anything, requiring each new rule's own denial message so a policy from
   before the change fails the probe. There is no warn mode: the probe fails
   closed, per "never fall back" below.
4. **The pod runner.** The manifest, the Secret, the policy, and replacement on
   boot and failure, against a fake API server. This slice also decides the
   ownership claim that keeps a surge rollout to one manager, and any RBAC it
   needs. Done: `Launcher.StartQuorumPod` in `src/crux/kubejob/quorumpod.go`
   builds the suspended Job, its owned Secret and ingress-only policy, resumes
   it and dials the pod IP; `QuorumPod` watches the Job and stops by deleting
   it and waiting out its pods; the takeover and the name-as-claim are decided
   above ("Replacement and restart"). The supervisor seam is
   `quorumproc.NewWithStart` (`src/pkg/meetings/quorumproc`), which takes any
   starter; the mode stays unreachable until slice 5. Two follow-ups from the
   slice-1 review belong here. The first is done: `call()` used to retry only
   around the `tools/call` request, so a Quorum that moved during `initialize`
   surfaced `errSessionExpired` for that one call. It now opens a session on
   the current Quorum when `ensureInit` reports the move, before any
   `tools/call` is sent (`TestClientMovedDuringInitialize`). The second is
   done too: a request already in flight when Quorum moved used to stay on the
   old address, which matters once a pod IP is recycled. `Endpoint()` now also
   returns a context that ends just before hive stops a Quorum, or when it
   exits. Open requests and event streams then fail at once, and nothing more
   is sent to that address. A call cut this way is not retried, because it may
   have taken effect (`TestClientDropsRequestsWhenQuorumStops`).
5. **Config, gate and documentation.** `meetings.quorum.mode`, the gate at boot
   and on every write, and the operator guide. The mode becomes reachable only
   here. Done: `meetings.quorum.mode` (child, the default, or pod, with
   `meetings.quorum.pod` scheduling) turns the pod runner on at boot through
   `quorumproc.NewWithStart`; the mode is refused, naming the setting at
   fault, when `listen` or a non-default `binary` is set, when hive is not
   running on Kubernetes, and — the gate — while any enabled agent (paused
   agents count; an agent is checked again when it is enabled),
   `dashboard.sessions.enabled` or `runs.spektacular.hub_executor.enabled`
   would run a model CLI in the hive pod. The gate runs wherever the whole
   config is judged (load, reload, the save guard on every `Config.Save`) and
   per agent on the dashboard's agent-write paths and in the per-agent
   overlay loader, so a change that would break it is refused with a message
   naming the setting. The boot cleanup of leftover `hive-quorum-*` Jobs
   stands down in pod mode (the pod start's takeover owns them), and the mode
   never falls back to the child process. The operator guide, including the
   three documented remaining risks (plain HTTP, the per-Job Secret, the
   tool-less CLI turns), is in `src/docs/meetings.md`, "Quorum in its own
   pod".
6. **A cluster run.** Discord join, listen and speak; a hive restart during a
   meeting; a node drain; and a kick Job confirmed unable to take the
   `role: quorum` label.

## Decisions needed

| # | Decision | Recommended |
| --- | --- | --- |
| 1 | Accept plain HTTP between hive and the Quorum pod (question 5) | Yes, opt-in and documented |
| 2 | Accept the four credentials in a per-Job Secret (question 3) | Yes |
| 3 | Require user sessions and the hub executor to be off, not only agents on Jobs | Yes |
| 4 | Allow the CLI turns that have no tools to stay in the hive pod | Yes, documented |
