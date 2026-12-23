# ClankeR isolation: a locked-down worker and credentials outside the sandbox

A ClankeR worker runs a coding CLI, and that CLI executes commands the model
wrote. By default the same process tree holds the worker's hive token, its
GitHub token and its model API key, so model output can read all three.

This page describes two **opt-in** settings for workers that run on
Kubernetes. Both are off by default; a worker that does not turn them on is
unchanged, and the default `just contribute-k8s` manifest is byte for byte
what it was.

| Setting | What it gives | Where the credentials are |
| --- | --- | --- |
| [Isolation option](#the-isolation-option) (`HIVE_K8S_ISOLATION=hardened`) | A locked-down pod, an optional sandbox runtime, a default-deny network policy | Still in the worker pod |
| [Brokered reviewer worker](#the-brokered-reviewer-worker) (`just contribute-k8s-brokered`) | Everything above, plus the credentials in a separate pod | In the broker pod only. The pod that runs model output holds none |

Neither setting changes how the hive's own agents or spokes obtain
credentials. The hive's egress proxy and its opt-in GitHub auth injection
(`HIVE_PROXY_INJECT_GH_AUTH`, see [sandbox-isolation.md](sandbox-isolation.md))
are a different mechanism for a different process and are not used here.
Tracking issue: [#26326](https://github.com/hivecommons/hive/issues/26326).

## What each setting guarantees

**Brokered reviewer worker.** A process in the task pod:

- finds no hive, GitHub or model credential in its environment, in its files,
  or in any answer the broker gives;
- can open a network connection to the broker and to cluster DNS, and to
  nothing else;
- can ask the broker only for what is on its allowlist: the reviewer's hive
  routes, read-only GitHub for the listed repositories, git fetch for the
  listed repositories, and model inference.

**Isolation option.** The pod runs as a non-root user with no service-account
token, no capabilities and a read-only root filesystem, optionally under a
sandbox runtime, with inbound traffic denied and outbound traffic limited as
described below. The worker still holds its credentials.

## What they do not guarantee

- Model output is still untrusted. A brokered reviewer can still spend model
  budget and submit a wrong verdict. The broker narrows what a hijacked turn
  can reach; it does not make the turn correct.
- The allowlist is per repository, not per pull request. A brokered reviewer
  can read any listed repository and call the reviewer routes for any pull
  request in one, which is what its hive grant already allows.
- NetworkPolicy is enforced only by a network plugin that implements it. On a
  cluster without one, the policy objects exist and do nothing.
- The task pod may query cluster DNS. That is a slow channel out of the pod.
- Without `HIVE_K8S_RUNTIME_CLASS` the pod shares the node's kernel.
- Only the reviewer and scanner farm workers are brokered. The relay and
  scheduled producers are not; see
  [Other worker shapes](#other-worker-shapes).
- A laptop gets neither property; see [Outside Kubernetes](#outside-kubernetes).

## The isolation option

```bash
HIVE_K8S_ISOLATION=hardened HIVE_K8S_RUNTIME_CLASS=gvisor \
  just contribute-k8s my-namespace relay.yaml
```

Added to the workload `just contribute-k8s` already emits:

| Field | Value |
| --- | --- |
| `runtimeClassName` | `HIVE_K8S_RUNTIME_CLASS`, when set (for example `gvisor`, `kata-qemu`). The cluster must already provide the class |
| `automountServiceAccountToken` | `false` |
| `enableServiceLinks` | `false` |
| Pod `securityContext` | `runAsNonRoot`, user and group 1000 (the image's `dev` user), `seccompProfile: RuntimeDefault` |
| Container `securityContext` | `allowPrivilegeEscalation: false`, `privileged: false`, `capabilities.drop: [ALL]`, `readOnlyRootFilesystem: true` |
| Scratch volumes | `emptyDir` on `/home/dev`, `/tmp` and `/var/run/hive-metrics`, the paths the worker writes |
| Resource limits | Unchanged (the existing CPU and memory requests and limits) |
| `NetworkPolicy` | Default deny for the pod, both directions |

The network policy allows no inbound connections. Outbound it allows cluster
DNS, and TCP to the ports of the hive (`HIVE_HUB`), GitHub (443) and the model
endpoint.

A standard NetworkPolicy matches addresses, not host names, so "only the
hive, GitHub and the model endpoint" cannot be written exactly:

- With `HIVE_K8S_EGRESS_CIDRS` set to a comma-separated list of CIDR blocks,
  those blocks are the only destinations. You keep the list current. This is
  required when the hive or the model endpoint has a private address.
- Without it, the policy allows public addresses on those ports and blocks
  every private, node-network and metadata address (`10.0.0.0/8`,
  `172.16.0.0/12`, `192.168.0.0/16`, `169.254.0.0/16`, `100.64.0.0/10`, and
  the IPv6 unique-local and link-local ranges). The worker cannot reach other
  pods, services or the cloud metadata endpoint, but it can reach any public
  host on those ports. The generator says so on stderr.

If you need the exact property, use the brokered worker: its task pod has one
peer, selected by label.

Settings:

| Variable | Default | Meaning |
| --- | --- | --- |
| `HIVE_K8S_ISOLATION` | unset | `hardened` turns the option on. Any other value is refused |
| `HIVE_K8S_RUNTIME_CLASS` | unset | Sandbox runtime for the pod |
| `HIVE_K8S_EGRESS_CIDRS` | unset | Exact destination blocks for the network policy |
| `HIVE_K8S_DNS_NAMESPACE` | `kube-system` | Namespace of cluster DNS |
| `HIVE_K8S_READONLY_ROOT` | `1` | `0` leaves the root filesystem writable and keeps everything else |

The read-only root filesystem has been checked against the paths the image and
its entrypoint write, not yet against every backend on a live cluster. If a
backend fails to write somewhere, `HIVE_K8S_READONLY_ROOT=0` removes that one
restriction; please report the path on the tracking issue.

## The brokered reviewer worker

### Shape

```text
          task pod                              broker pod
  +--------------------------+          +---------------------------+
  | reviewer-farm.sh worker  |  http    | clanker-broker.js         |
  | coding CLI (model code)  +--------->+ allowlist, adds credential+--> hive
  | no Secret, no SA token   |  :8377   | mounts the Secret         +--> GitHub
  | egress: broker + DNS     |          | runs no model output      +--> model
  +--------------------------+          +---------------------------+
```

The broker is a separate pod, not a second container. Two containers of one
pod share a network namespace, and a NetworkPolicy selects pods. A broker in
the same pod would keep the Secret out of the task container, but the pod's
egress rule would have to allow the broker's destinations, and the task
container could then connect to them directly. With two pods, the task pod's
policy names the broker pod and DNS and nothing else.

### Generate and apply

```bash
# 1. The credentials, from files, so no value is typed on a command line.
kubectl create namespace my-clankers
kubectl -n my-clankers create secret generic clanker-broker-credentials \
  --from-file=hive-token=./hive-token \
  --from-file=github-token=./github-token \
  --from-file=model-key=./model-key

# 2. The manifests. The generator never sees a credential.
HIVE_URL=https://hive.example.org \
HIVE_BROKER_MODEL_URL=https://models.example.org \
HIVE_BROKER_REPOS=acme/widget,acme/gadget \
HIVE_K8S_RUNTIME_CLASS=gvisor \
  just contribute-k8s-brokered my-clankers > brokered.yaml
kubectl apply -f brokered.yaml
```

`hive-token` is the token the reviewer farm would otherwise read as
`HIVE_REVIEWER_TOKEN`. `github-token` needs read access to the listed
repositories and nothing more. The image must be one built from a commit that
contains this feature (it ships the broker and the farm scripts).

| Variable | Default | Meaning |
| --- | --- | --- |
| `HIVE_URL` | required | Hive base URL the broker calls |
| `HIVE_BROKER_MODEL_URL` | required | Model endpoint base, the part before `/v1/...` |
| `HIVE_BROKER_REPOS` | required | `owner/name` or `owner/*`, comma-separated: what the worker may read and review |
| `HIVE_BROKER_MODEL_AUTH` | `bearer` | How the model key is sent: `bearer`, `x-api-key` or `both` |
| `HIVE_BROKERED_SECRET` | `clanker-broker-credentials` | Name of the Secret you created |
| `HIVE_BROKERED_IMAGE` | `ghcr.io/hivecommons/hive-contributor:v6-latest` | Image for both pods |
| `HIVE_BROKERED_WORKERS` | `1` | Task replicas |
| `HIVE_BROKERED_MODEL` | unset | Model name handed to the coding CLI |
| `HIVE_BROKERED_AGENT_CMD` | unset | `HIVE_REVIEWER_FARM_AGENT_CMD` for the task |
| `HIVE_K8S_RUNTIME_CLASS` | unset | Sandbox runtime for the task pod |
| `HIVE_K8S_EGRESS_CIDRS` | unset | Blocks the broker may reach. Unset means public addresses only |

The generated task ConfigMap also sets `HIVE_REVIEWER_FARM_REPOS` to the same
list as `HIVE_BROKER_REPOS`, so the farm only offers review work the broker
will forward a claim for. The farm's allowlist reads the same `owner/*`
wildcards. Do not unset it: a farm that walks the hive's whole reviewer lane
while the broker refuses claims for unlisted repos never gets past them.

The broker pod's own settings (the keys of its ConfigMap, read by
`bin/clanker-broker.js`) are `HIVE_BROKER_ROLE` (`reviewer`, or `scanner` for
the [brokered scanner worker](#the-brokered-scanner-worker)),
`HIVE_BROKER_PUSH_PREFIX` (scanner only), `HIVE_BROKER_LISTEN_HOST` / `HIVE_BROKER_LISTEN_PORT`
(`0.0.0.0:8377`), `HIVE_BROKER_HIVE_URL`, `HIVE_BROKER_MODEL_URL`,
`HIVE_BROKER_MODEL_AUTH`, `HIVE_BROKER_GITHUB_API_URL`
(`https://api.github.com`) and `HIVE_BROKER_GITHUB_GIT_URL`
(`https://github.com`). Each credential is read from `<NAME>_FILE` when that
is set, otherwise from `<NAME>` (`HIVE_BROKER_HIVE_TOKEN`,
`HIVE_BROKER_GITHUB_TOKEN`, `HIVE_BROKER_MODEL_KEY`); a file is re-read per
request, so a rotated Secret volume is picked up without a restart.

### How the task authenticates without a credential

The broker is a reverse proxy. Each client is pointed at it with the
client's own base-URL setting, so there is no `CONNECT`, no TLS interception
and no certificate authority for the task to trust.

| Credential | In the task? | How |
| --- | --- | --- |
| Hive token | No | `HIVE_URL` is `<broker>/hive`. The farm, `hive-pr-read.sh` and `hive-review-verdict.sh` send a fixed placeholder; the broker drops it and adds the real bearer |
| GitHub token | No | git rewrites `https://github.com/` to `<broker>/git/` (fetch only). REST reads go to `$HIVE_CLANKER_GITHUB_API/repos/<owner>/<name>/...`. `gh` has no login in this mode and the agent is told so |
| Model key | No | `ANTHROPIC_BASE_URL` is `<broker>/model` (`OPENAI_BASE_URL` is `<broker>/model/v1`). The CLI is given a placeholder key; the broker replaces it |

### What the broker allows

| Route | Allowed | Refused |
| --- | --- | --- |
| `/hive/...` | The reviewer's routes by exact method and path: `role-trust`, `role-work`, `review-queue`, `pr-read`, `review-verdict`, `role-work/claim`, `renew`, `release`, `worker-presence`. The role in the request must be `reviewer`; a repository in the request must be listed | Every other hive route, any other role, any other repository, the websocket |
| `/github/...` | `GET` and `HEAD` under `/repos/<owner>/<name>/` for a listed repository | Every write, GraphQL, `/user`, search, token endpoints, other repositories |
| `/git/...` | Fetch (`git-upload-pack`) of a listed repository | Push (`git-receive-pack`), archives, other repositories |
| `/model/...` | `/v1/messages`, `/v1/messages/count_tokens`, `/v1/chat/completions`, `/v1/responses`, `GET /v1/models` | Key management, files, any other path |

Always refused: `CONNECT`, connection upgrades, absolute-URI request targets,
paths with encoded dots or slashes. Redirects are handed back and never
followed, so a credential travels to one configured host only. A response that
contains one of the broker's own credentials is cut before it reaches the
task: the scan matches the credential's literal bytes in the plain response
body (the broker asks the upstream not to compress), so it is a tripwire
against accidental reflection, not a decoder. A credential carried back
re-encoded, other than the git Basic form the broker does catch, would pass,
and a response that ends in a proper prefix of a credential delivers those
bytes. The broker has no endpoint that returns or describes a credential.

The broker never forwards an `Expect` header, for any role. It answers a
caller's `Expect: 100-continue` itself and sends the upstream the whole body
without waiting for a `100 Continue`. This applies to the reviewer's broker
as well as the scanner's; an upstream never sees the header.

### Failing closed

- A brokered worker that finds a credential in its environment or home
  directory refuses to start (exit 78) and names the variable or file, never
  the value.
- In broker mode the hive clients do not read a token variable or file at
  all. If the broker is down, the call fails. There is no direct path to fall
  back to, and the task pod's network policy would not allow one.
- A broker with a missing credential answers 503. It never forwards a request
  without one.
- With no repository list, the GitHub and git routes are closed, not open.

### Limits specific to this mode

- The agent cannot use `gh`. The hive's `pr-read` route serves the diff and
  the checks; the two read-only routes above cover the rest.
- A coding CLI's telemetry and update checks cannot leave the pod.
- Package registries are unreachable from the task pod, so a review that
  wants to install dependencies and run a build cannot. Reviews that read
  code are unaffected.
- It has been tested against fake upstreams and by inspecting the generated
  manifests. It has not yet been run on a live cluster against a live hive.

## The brokered scanner worker

The scanner worker (`bin/scanner-worker.sh`) runs the same split. It differs
from the reviewer in one way: its agent delivers a pull request, so the
broker lets it write to GitHub, narrowly.

```bash
HIVE_BROKERED_ROLE=scanner \
HIVE_BROKER_PUSH_PREFIX=clanker/ \
HIVE_URL=https://hive.example.org \
HIVE_BROKER_MODEL_URL=https://models.example.org \
HIVE_BROKER_REPOS=acme/widget,acme/gadget \
HIVE_BROKERED_SECRET=clanker-scanner-credentials \
HIVE_K8S_RUNTIME_CLASS=gvisor \
  just contribute-k8s-brokered my-clankers > brokered-scanner.yaml
```

The objects are named `clanker-scanner-broker` and `clanker-scanner-task`, so
a reviewer and a scanner can share a namespace. The scanner's `github-token`
needs contents and pull-request write on the listed repositories; give it its
own Secret (`HIVE_BROKERED_SECRET`) when the reviewer's token is read-only.
The task ConfigMap sets `HIVE_SCANNER_REPOS` to the broker's list (the
scanner's allowlist reads the same `owner/*` wildcards),
`HIVE_SCANNER_REST_SOURCES` to `*` (the pod runs no relay, so this poll
serves every lane source; override with `HIVE_BROKERED_SCANNER_SOURCES`) and
`HIVE_CLANKER_PUSH_PREFIX` to the prefix, which the agent is told.

What the scanner's broker adds to the reviewer's table:

| Route | Allowed | Refused |
| --- | --- | --- |
| `/hive/...` | `role-trust`, `role-work`, `role-work/claim`, `renew`, `release` (which carries the turn's outcome) and `worker-presence`, with role `scanner` | The reviewer's routes (`review-queue`, `pr-read`, `review-verdict`), any other role |
| `/git/...` | Fetch, and a push (`git-receive-pack`) whose every ref update names a branch `refs/heads/<prefix><name>` of a listed repository | A push that touches any other ref: the default branch, any other branch, a tag, `refs/pull/...`; a branch deletion; a signed push; a compressed push body; a body that is not a plain update request |
| `/github/...` | Reads as for the reviewer, and `POST /repos/<owner>/<name>/pulls` whose `head` is a branch under the prefix (bare, or `<owner>:` of the same repository) and whose body has only `title`, `body`, `head`, `base`, `draft`, `maintainer_can_modify` | Every other write: merges, reviews, comments, labels, issue edits, ref and content writes, forks, `head_repo`, issue conversion, GraphQL |

How the push check works: git's smart-HTTP push sends its ref-update commands
as pkt-lines at the start of the `git-receive-pack` request body, ended by a
flush packet, before the pack data. The broker reads that list (at most 1 MiB)
before it opens the upstream connection, checks every command, and refuses
the request if any one names a ref outside the prefix. Only then does it
forward the bytes it read, unchanged, followed by the rest of the body as it
streams. GitHub applies exactly the commands the broker read: there is one
command list per push request, and the broker refuses the forms that could
carry a second one (a push certificate, a protocol v2 delimiter) or hide it (a
`Content-Encoding` other than identity). Push options after the list are
passed through. A body that is a lone flush packet, which git sends as an
auth probe before a push too large for one buffer, updates no ref and is
forwarded.

The worker refuses to start in broker mode with a credential in reach, and
with any role other than `scanner` (an adjudicator repairs an existing head,
which the prefix rule would refuse).

### Limits specific to the scanner

- `gh` does not work (no login, and GraphQL is refused), so the agent opens
  its pull request with `curl` against `$HIVE_CLANKER_GITHUB_API`; the prompt
  shows how. The pre-create cover check (`bin/hive-pr-cover-gh.sh`) is a `gh`
  shim and does not run in this mode; the hive's own claim is still the
  first guard against a duplicate.
- Rework of a pull request whose head is not under the prefix cannot be
  pushed. The agent is told to say so and end the turn as failed.
- The broker does not know which commits a push carries or whether it is a
  force push; it bounds WHERE a push lands, not what it contains. Branch
  protection on the default branch is still what guards it.
- Like the reviewer mode, it has been tested against fake upstreams and by
  inspecting the generated manifests, not on a live cluster.

## Other worker shapes

| Shape | Status | What it needs |
| --- | --- | --- |
| Reviewer farm worker | Brokered (this page) | |
| Scanner farm worker | Brokered (this page) | |
| Relay | Not brokered | The broker has to hold the websocket: the registration token is sent in a message body and the task token arrives in-band, so the task side cannot own that connection |
| Scheduled producers | Not brokered | Follows the relay |

The isolation option applies to the relay workload today, with its
credentials still in the pod.

## Outside Kubernetes

A relay started on a laptop with `hivectl`, `just contribute-hive` or the
desktop app gets neither setting.

- Container mode already gives the coding CLI a container boundary, and
  `HIVE_CONTAINER_OCI_RUNTIME=krun` a micro-VM. That is isolation of the
  machine from the worker, not of the credentials from the model's code: they
  are in the same container.
- Running the broker as a second process on the same machine under the same
  user is not a boundary. The task could read the broker's files or memory.
  No token isolation is claimed there, and `HIVE_CLANKER_BROKER_URL` is not
  documented as a laptop feature for that reason.

## Tests

- `bin/lib/clanker-broker.test.js`: the allowlist per route family (for the
  scanner: a push to any ref outside the prefix is refused, and a pull request
  from any other head is refused), that the
  caller's credentials are dropped, that no request returns a credential even
  from an upstream that reflects it, that the broker cannot be used to reach
  another host, and that a process started by a brokered worker finds no
  credential in its environment, its files or the broker's answers. Also the
  closed failures: a credential in the task, a missing broker credential, a
  broker that is down.
- `src/deploy/test_contribute_k8s_workload.sh`: the default manifest is
  unchanged; the hardened fields and policy; and, by parsing the brokered
  manifests, that the task pod references no Secret and that its only network
  peers are the broker and cluster DNS.
