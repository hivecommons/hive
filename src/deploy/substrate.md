# Installing Agent Substrate for `sandbox.runtime: substrate`

Cluster-side notes for the opt-in Substrate sandbox runtime
([ADR-0026 phase 2](../docs/adr/0026-sandbox-runtime-selection.md#implementation-notes-phase-2-agent-substrate),
epic [#17695](https://github.com/hivecommons/hive/issues/17695); operator view
in [sandbox-isolation.md](../docs/sandbox-isolation.md#running-sandboxed-kicks-in-a-substrate-actor)).
Hive installs nothing: Substrate is a cluster-admin install, once per cluster,
and hive only talks to its Control API and router. Upstream is the source of
truth for the install — [agent-substrate/substrate → docs/guides/operator-install.md](https://github.com/agent-substrate/substrate/blob/main/docs/guides/operator-install.md),
the [API guide](https://github.com/agent-substrate/substrate/blob/main/docs/reference/api-guide.md)
and [sandbox classes](https://github.com/agent-substrate/substrate/blob/main/docs/reference/sandbox-classes.md) —
and no manifests are vendored here; pin the release you install and record it
alongside the hive config.

## Prerequisites to check before installing

| Requirement | Why | How to check |
|---|---|---|
| Kubernetes serving `PodCertificateRequest` and `ClusterTrustBundle` in `certificates.k8s.io`, and kubelets projecting `clusterTrustBundle` volumes | hive's, the router's and the workers' identities are pod certificates (SPIFFE); the podcert controller does not start without them. **Kubernetes ≥ 1.37:** GA under `certificates.k8s.io/v1` and on by default. **1.35 to 1.36:** beta, only with the `PodCertificateRequest`, `ClusterTrustBundle` and `ClusterTrustBundleProjection` feature gates and `certificates.k8s.io/v1beta1` turned on; managed control planes (OKE, LKE) typically need a provider support request for that. **1.34:** `PodCertificateRequest` is alpha (`v1alpha1`) only, which is not enough | `kubectl api-resources --api-group=certificates.k8s.io` lists `podcertificaterequests` and `clustertrustbundles`; `kubectl api-versions \| grep certificates.k8s.io` shows which of `v1` / `v1beta1` serves them. Check that the Substrate release you pin supports both the API version your cluster serves and its Kubernetes minor version: a 1.37 cluster may serve only `v1`, an older podcert controller that asks for `v1beta1` will not start, and the beta request fields changed between minor versions. OpenShift before the GA rebase needs a `FeatureGate` CR |
| Standard Linux nodes with **cgroup v2** for the `gvisor` class | `ateworker-gvisor` runs `runsc` inside the worker pod; there is no kernel floor beyond ≥ 5.8 | `kubectl get nodes -o jsonpath='{.items[*].status.nodeInfo.kernelVersion}'`; `stat -fc %T /sys/fs/cgroup` on a node → `cgroup2fs` |
| `/dev/kvm` on nodes for the `microvm` class | Kata on Cloud Hypervisor guests; `atelet` advertises the `ate.dev/kvm` device only where it exists | `kubectl get nodes -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.status.allocatable.ate\.dev/kvm}{"\n"}{end}'` after install |
| Nodes trusted to run worker pods with `SYS_ADMIN` and `NET_ADMIN` | workers are `privileged: false` but keep those two for mounts and networking | on OpenShift, an SCC granting them to the `ate-system` worker ServiceAccount |
| A CNI that **enforces** egress `NetworkPolicy` | Substrate's `atenet` dataplane carries actor egress; the worker pod itself must not be a side door | create a deny-all policy in a scratch namespace and confirm a connection is refused |
| PostgreSQL and S3-compatible object storage | Control API state; actor snapshots (`snapshot_on_idle`) | `ate-setup` deploys bundled ones for a lab; use managed services in production |
| Cluster-admin for the install | CRDs (`workerpools`, `sandboxconfigs`, `egresspolicies`, …), ValidatingAdmissionPolicies, RBAC, PKI | — |

### Which hive clusters qualify (survey 2026-11-11)

Since that survey one hosted cluster has moved to Kubernetes 1.37, which
serves the podcert APIs under `certificates.k8s.io/v1` by default; the others
remain on 1.36 without them (#17933). The hive-side preflight reports which
case a cluster is in at boot.

The table below is the survey snapshot as taken on 2026-11-11; the Kubernetes
minor it records for hive-oke is historical. The current minors are the ones in
the paragraph above (one hosted cluster on 1.37, the rest on 1.36).

| cluster | kernel / Kubernetes | `gvisor` | `microvm` |
|---|---|---|---|
| hive-oke | OL9, UEK8 6.12, k8s 1.34.10 (superseded — see above) | yes, once on Kubernetes ≥ 1.37, or ≥ 1.35 with the podcert feature gates enabled on the control plane (typically a provider support request) | needs KVM-capable shapes (bare metal or nested virtualisation) |
| lke648397, hive-ci | Debian 13, 6.12 | yes; confirm the feature gates — LKE exposes no control-plane flags | KVM to confirm per plan |
| vllm-d, a-ks-wec2 | RHCOS 9.x, 5.14 | possible: SCC for the worker capabilities + `FeatureGate` CR (TechPreviewNoUpgrade) | only on KVM-capable nodes |

## Install

Build or download `ate-setup` from a pinned release of
`github.com/agent-substrate/substrate`, write the install document, and deploy:

```yaml
# substrate-install.yaml
apiVersion: install.ate.dev/v1alpha1
kind: SubstrateInstall
namespace: ate-system
atenet:
  dataplane: envoy
images:
  repo: <your mirror>/substrate
  tag: <pinned release>
```

```shell
ate-setup deploy ate-system --config substrate-install.yaml \
  --credential-provider='{"name":"k8s.io"}' \
  --ingress-allowed-spiffe-ids=spiffe://cluster.local/ns/<hive namespace>/sa/<hive ServiceAccount>
```

`--ingress-allowed-spiffe-ids` must name hive's own pod identity: that is what
lets hive open `CONNECT` tunnels through `atenet-router` to the bridge in each
actor. Unknown keys in the document are rejected, not ignored.

Then create the pieces hive's runtime depends on, in Substrate terms:

- **An atespace** for hive (`sandbox.substrate.atespace`, default `default`),
  and a principal for hive's token (`token_env` / `token_file`) that may
  create and delete `ActorTemplate`, `Actor` and `EgressPolicy` and list
  workers in it. `kubectl ate` shows the exact RBAC verbs for the release.
- **A `WorkerPool`** with `spec.sandboxClasses[].name: gvisor` (or `microvm`)
  resolving the default `SandboxConfig` (`gvisor-default`), labelled so that
  `sandbox.substrate.worker_selector` matches it; hive only uses pools whose
  workers report `ACTIVE` and advertise a sandbox class. Taint the node pool
  `ate.dev/sandboxClass=<class>:NoSchedule` to reserve it; worker pods
  tolerate it.
- **Projected files in the hive pod**: a ServiceAccount token with audience
  `api.ate-system.svc` (→ `token_file`), the Control API CA via
  `clusterTrustBundle` with signer `servicedns.podcert.ate.dev/identity`
  (→ `ca_file`), and a `podCertificate` with signer
  `podidentity.podcert.ate.dev/identity` (→ `router_client_bundle`) plus the
  router CA (→ `router_ca_file`). The authentication guide upstream has the
  volume stanza.
- **A digest-pinned sandbox image** containing `crux` and the agent CLIs, set
  as `sandbox.substrate.image`; tags are refused at boot and at kick. The
  published `ghcr.io/hivecommons/hive-contributor` image is that image: CI
  builds it (`src/Dockerfile.contributor`) with `/usr/local/bin/crux`, the
  agent CLIs, `git` and a `dev`-writable `/workspace`, and the default
  `bridge_command` (`crux substrate-bridge`) serves the in-actor bridge on
  `$HIVE_SUBSTRATE_BRIDGE_PORT`, which the actor template sets from
  `bridge_port`. Resolve the digest of the release you run and pin it:

  ```shell
  docker buildx imagetools inspect ghcr.io/hivecommons/hive-contributor:<tag> --format '{{.Manifest.Digest}}'
  # sandbox.substrate.image: ghcr.io/hivecommons/hive-contributor@sha256:<digest>
  ```

  Use the tag of the hive release you deploy (`vX.Y.Z`) so the bridge and
  the hive that drives it speak the same protocol.
- **Egress**: hive writes its own `EgressPolicy` per actor (`github.com`,
  `api.github.com`, `allow_hosts`). Do **not** also configure Substrate's
  credential injection for GitHub: actors run credential-free and hive
  brokers pushes after the kick (ADR-0026, #17695). The one exception is the
  opt-in phase-3 broker below, where the injected credential is an actor JWT
  that only ever goes to hive.

## Verify

```shell
kubectl -n ate-system get deploy,ds                      # ateapi, atenet-router, podcert controller, atelet ready
kubectl get crd | grep ate.dev                            # workerpools, sandboxconfigs, egresspolicies, …
kubectl get workerpool -A                                 # at least one pool with ACTIVE workers
kubectl get sandboxconfig gvisor-default -o yaml | grep defaultVersion
kubectl get nodes -o custom-columns=NAME:.metadata.name,KVM:.status.allocatable.ate\.dev/kvm
kubectl ate create actor smoke -a <atespace> --template <any template> && kubectl ate delete actor smoke -a <atespace>
```

From the hive side, start with `runtime: substrate` and watch the boot log: the
preflight warns when the Control API is unreachable, has no matching `ACTIVE`
worker, or its workers report no sandbox class. Then run one kick and confirm
in the router log that the actor's SPIFFE id made exactly the allowed
connections and that a connect to any other host was refused — that denial is
the point of the runtime. Latency and image numbers go back into this page
from the prototype ([#17697](https://github.com/hivecommons/hive/issues/17697));
the fuller prover (CRDs, operator, feature gates, KVM) is
[#17698](https://github.com/hivecommons/hive/issues/17698).

## Phase 3: the broker (opt in per agent)

With phase 3 ([ADR-0026 amendment of 2026-12-01](../docs/adr/0026-sandbox-runtime-selection.md#amendment-2026-12-01-17933-phase-3-actor-jwt-broker-delegation),
[#17933](https://github.com/hivecommons/hive/issues/17933)) an opted-in agent's
actor can publish its branch and open its PR **during** the kick. The actor
sends a git bundle to hive's broker. `atenet-egress` injects an actor JWT into
that request, and hive verifies it and does the write with its own
credentials. The actor never holds a token. It is off by default, and every
other agent, or any kick where something is missing, runs phase 2 as before.

### What the cluster and hive need

| Requirement | How to check |
|---|---|
| The podcert APIs, so the issuer's ClusterTrustBundle can be projected | `kubectl api-resources --api-group=certificates.k8s.io` lists `clustertrustbundles`; the hive pod's `ca_file` (default `/var/run/secrets/ate/ca.crt`, the `servicedns.podcert.ate.dev/identity` bundle) exists and is non-empty. Without it the broker does not start. |
| A Substrate release with actor JWTs: `ate-idp-server` behind the `idp` Service, and an egress gateway that serves `https` rules with `actorJwt` | `kubectl -n ate-system get deploy,svc \| grep idp`; from the hive pod, `curl --cacert /var/run/secrets/ate/ca.crt https://idp.ate-system.svc/.well-known/openid-configuration` names exactly `"issuer": "https://idp.ate-system.svc"` (no trailing slash) and a `jwks_uri` that is https on that same host and port; hive refuses keys from anywhere else |
| A **dedicated** broker hostname with a **publicly trusted** certificate, routed to the hive pod's broker port (default 8479) with TLS passthrough | `atenet-egress` re-originates TLS to the broker trusting only the public WebPKI roots (Substrate v1.0; on v1.1 that is still the default), so a cluster-internal CA does not work without extra gateway configuration. From v1.1 an operator can instead give the gateway a custom upstream CA bundle — `ate-setup --egress-upstream-ca-bundle-configmap <name>[/<key>]`, a ConfigMap in `ate-system` whose key defaults to `ca.crt`; it is gateway-wide, it **replaces** the public roots (pre-merge public and private CAs if other intercepted `https` origins still need public trust) and it hot-reloads on ConfigMap edits — and the broker hostname may then serve a certificate from a cluster-internal CA (substrate#4297). A publicly trusted certificate does not need a public endpoint: use an **internal** LoadBalancer (or restrict it with `loadBalancerSourceRanges` and a NetworkPolicy to the cluster's egress addresses), or an Ingress in TLS-passthrough mode, in front of hive's port, plus a cert-manager certificate mounted into the hive pod; renewals are picked up without a restart. Do not reuse hive's dashboard or another service's hostname: the JWT is injected into every request the actor sends to that host and port. The name must resolve and be reachable from `atenet-egress`, and resolve for the actor (Substrate's DNS relay answers only names in the actor's policy). |

### Runbook: enable it for one agent

1. **Mount the broker certificate** into the hive pod, for example the
   cert-manager Secret for `hive-broker.example.com` at `/run/hive-broker`,
   and expose port 8479 through the passthrough route above.
2. **Configure the broker once** in hive.yaml (hive-wide; an agent's block
   cannot change these):

   ```yaml
   agent_sandbox:
     substrate:
       atespace: hive
       broker:
         host: hive-broker.example.com     # the name the actor dials
         tls_cert_file: /run/hive-broker/tls.crt
         tls_key_file: /run/hive-broker/tls.key
         # port: 443                       # what the actor dials on host
         # listen: ":8479"                 # hive's listener
         # issuer: https://idp.ate-system.svc
         # issuer_ca_file: <ca_file>       # the servicedns ClusterTrustBundle
         # audience: https://<host>/substrate-broker/<hive_id>
         # token_lifetime_s: 600           # 300 to 3600
         # max_bundle_bytes: 67108864
         # require_gateway_svid: false     # see below; leave off on Substrate v1.0 and v1.1
   ```

   An `enabled: true` here opts **nobody** in. Without `audience`, the
   default needs `hive_id`, so that no two hives share an audience.
3. **Opt in one agent** that already runs `sandbox.runtime: substrate`:

   ```yaml
   agents:
     coder:
       sandbox:
         runtime: substrate
         substrate:
           broker:
             enabled: true
   ```

4. **Restart hive and read the boot log.** It should say `substrate broker
   enabled (TLS)`, with the host, issuer and audience. `substrate broker not
   started; opted-in agents run phase 2` names what is missing (the trust
   bundle, the certificate, a bad setting). The kick log line `substrate
   broker not used for this kick` gives the reason a kick fell back (no broker
   running, another atespace), and `substrate broker not used: this agent's
   publish.verify gate runs after the kick` says that an agent with
   `sandbox.publish.verify` stays on phase 2, because that gate can only run
   after the kick. Review kicks and kicks that may not push (the agent's mode,
   or the repo's open-PRs gate) never get the broker.
5. **Kick the agent.** The actor's environment has
   `HIVE_SUBSTRATE_BROKER_URL`, `HIVE_SUBSTRATE_BROKER_CA` (the gateway trust
   bundle), `HIVE_SUBSTRATE_BROKER_REPO` and `HIVE_SUBSTRATE_BROKER_BRANCH`,
   and no credential. From inside the actor:

   ```shell
   b="$HIVE_SUBSTRATE_BROKER_BRANCH"; q="repo=$HIVE_SUBSTRATE_BROKER_REPO&branch=$b"
   git bundle create /tmp/push.bundle "refs/heads/$b"
   curl --fail-with-body --cacert "$HIVE_SUBSTRATE_BROKER_CA" -H 'Authorization: placeholder' \
     --data-binary @/tmp/push.bundle "$HIVE_SUBSTRATE_BROKER_URL/v1/push?$q"
   curl --fail-with-body --cacert "$HIVE_SUBSTRATE_BROKER_CA" -H 'Authorization: placeholder' \
     -H 'Content-Type: application/json' -d '{"title":"...","body":"..."}' \
     "$HIVE_SUBSTRATE_BROKER_URL/v1/pulls?$q"
   ```

   The gateway replaces the `placeholder` with the actor JWT. A request
   without the header gets no token and is refused.
6. **Verify.** hive logs `substrate broker: branch pushed for actor` and
   `pull request opened for actor`. Refusals are logged as `substrate broker:
   request refused` with the reason. After the kick, the run record shows the
   same PR, and nothing is pushed twice.
7. **Roll back** by removing `enabled: true` from the agent (it returns to
   phase 2 on its next kick) or the global `host` (the listener does not
   start).

### What is refused

A request without a token, or one with a bad signature, another issuer,
another audience, a `worker-for-actor` subject, another atespace, actor or
UID, or an expired or too-long token. Also refused: a kick that is not
running, a repository or branch other than the kick's, a bundle that does
not carry the kick's branch as a fast-forward of its start point, a push the
push broker's gates refuse, a kick on a PR that is no longer the agent's own
at the expected head, and a PR before the branch is published. The actor
sees a short reason; git and GitHub output stay in hive's log.

A broker write happens during the run, so it is not held back by the
post-kick gates on the agent's report status and exit code. An agent that
needs them, or `publish.verify`, should stay on phase 2. A run that fails
after the broker published still records the branch and PR, and hive logs
`substrate broker published during a kick that then failed`.

### Gateway SVID (optional)

`require_gateway_svid: true` (with `gateway_client_ca_file`, the
`podidentity.podcert.ate.dev/identity` ClusterTrustBundle) also requires the
TLS client certificate on the gateway-to-broker hop to be atenet-egress's pod
SVID. Substrate v1.0's gateway sends no client certificate upstream, so on
that release this refuses every request. **Substrate v1.1 does not change
that:** its egress gateway can now present a client certificate on `https`
rules (substrate#4324, behind the `EgressClientCertificates` preview gate),
but that certificate is the **actor's** — minted per actor UID through
`MintActorCertificate` and bound to the actor JWT on the same rule — not the
gateway's own pod SVID, so the check still refuses every request. Keep the
flag off on both releases; turn it on only once a Substrate release
originates with the gateway SVID, and only with the broker terminating TLS
itself (passthrough), not behind a TLS-terminating proxy. Whether the broker
should additionally accept the actor's certificate as a complementary check
is recorded on [#26155](https://github.com/hivecommons/hive/issues/26155);
nothing is enabled here.

## Upgrades

Substrate is pre-1.0; follow its version-skew policy (N ↔ N+1 only) and pin
the release and the sandbox image by digest. A `SandboxConfig` upgrade adds a
`runsc` version and keeps the previous one so suspended actors still restore.
Hive's generated client (`crux/sandbox/substrateapi`) tracks the fields it
uses; bump it with `generate.sh` against the matching upstream tag when the
Control API changes.

### What v1.1.0 changes for hive

Read against the [v1.1.0 release notes](https://github.com/agent-substrate/substrate/releases/tag/v1.1.0)
(2026-12-15; [#26155](https://github.com/hivecommons/hive/issues/26155)):

- **The default worker NetworkPolicy is tightened.** Each WorkerPool's
  NetworkPolicy now allows worker egress only to `atenet-egress` (TCP 443 and
  8443) and DNS (port 53). Workers that need anything else — a custom egress
  gateway, CoreDNS on 5353, direct OTLP export — need an additional
  NetworkPolicy for `ate.dev/worker-pool` pods before upgrading
  (substrate#4364). For hive this changes nothing: actor egress was always
  brokered by `atenet` under an `EgressPolicy`, and a worker pod hosting a
  hive actor talks to nothing else directly.
- **The broker host certificate.** A default v1.1 install still re-originates
  TLS to the broker trusting only the public WebPKI roots, so the broker host
  keeps needing a publicly trusted certificate. With the gateway-wide custom
  upstream CA bundle above (substrate#4297) a cluster-internal CA also works;
  the zero-configuration default is unchanged.
- **Client certificates on `https` rules are the actor's** (substrate#4324),
  not the gateway's own SVID, so `require_gateway_svid` stays off on v1.1
  (see [Gateway SVID](#gateway-svid-optional)).
- **`SandboxConfig` defaults move** (`gvisor-default` → v9 with v6/v7
  disabled for security fixes; `microvm` → v3). Actors suspended on a
  disabled or superseded version resume keeping their files but not their
  memory, which for hive means a `snapshot_on_idle` actor taken before the
  upgrade pays a warm-files cold-memory resume on its next kick.
- **The generated client needs no regeneration for v1.1.** The Control API
  changes are additive to, or outside, the trimmed subset: the new
  `WorkerAssignment.actor_activation_uid` field is unknown-but-ignored
  proto3, the `execution_uid` → `activation_uid` rename touches fields hive
  does not carry, and the tightened `credential_uri` validation (substrate#4210)
  hits a field hive's subset already omits. No RPC hive calls
  (`GetActor`, `CreateActor`, `SuspendActor`, `ResumeActor`, `DeleteActor`,
  `CreateActorEgressPolicy`, `ListWorkers`, the template CRUD) changed shape.
