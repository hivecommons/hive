# Dedicated CI runner cluster on Linode (LKE) — `hive-ci`

Moves the `hivecommons/hive` self-hosted GitHub Actions runners off the shared
`vllm-d` OpenShift cluster onto a cluster that exists only for CI. The parent
[README](../README.md) records why the shared cluster kept failing: no IPv6
egress and blocked apt mirrors (#6648), `No space left on device` on nodes the
runners share with inference workloads (#9629), a cephfs RWX Go cache that
corrupted under concurrent writers (#9338 follow-ups), and a flapping node
(`worker-2`, CRI-O down) that held 8 runners at a time.

Everything in this directory is applied by an operator; no workflow in this
repository touches it.

| Item | Value |
| --- | --- |
| Cluster | `hive-ci`, region `us-ord` (Chicago), Kubernetes 1.36, standard tier, **HA control plane** |
| Pool `arc-system` | 3 × `g8-dedicated-8-4` (4 vCPU / 8 GB), label+taint `hive-role=system` |
| Pool `runners` | 4 × `g8-dedicated-64-32` (initial) (32 vCPU / 64 GB / 655 GB NVMe), label `hive-ci-runner=true` (set on the **pool**, not per node), autoscaler 4–12 |
| Pool `runners-b` | optional second runner pool (`runner_b_pool_enabled`), same `g8-dedicated-64-32` plan, label `hive-ci-runner-b=true`, autoscaler 4–12 (defaults) |
| ARC | `gha-runner-scale-set-controller` 0.14.2 in `arc-systems`; scale sets `hive-runners-lke` and `hive-runners-lke-b` in `arc-hive` |
| Runner budget | `minRunners: 4`, `maxRunners: 140` (peak assumes 12 worker nodes; each runner requests 1.75 CPU and 3.5 GiB across runner and DinD containers) |
| Cost | ≈ $3.5k/mo at 4 runner nodes, ≈ $9.6k/mo if pegged at 12 |

## Design

- **Compute Optimized (1:2) dedicated CPU.** `-race` shards and golangci-lint
  are CPU-bound; shared-CPU steal time is what made the vllm-d shards flaky.
  Per node: 32 vCPU ÷ (1.5 CPU runner + 0.25 CPU dind requested) ≈ 16
  scheduled runners, each able to burst to its 6+4 CPU limit. Requests are
  deliberately below steady-state use because CI jobs are bursty; with 4
  nodes that is ~64 concurrent runners before the pool autoscaler is needed
  (at the original 3 CPU request the pool capped at ~36 and jobs sat
  `Pending: Insufficient cpu`).
- **No shared RWX volume.** Go promises safe concurrent cache use only on a
  local filesystem. `GOMODCACHE` and the runner tool cache are per-node
  `hostPath`s under `/var/lib/hive-ci/`; `GOCACHE` stays per-job
  (`HIVE_GO_BUILD_CACHE=job`). `cache-prune-daemonset.yaml` bounds the module
  download cache only; reclaim tool-cache space on drained nodes (section 3b).
  Module zips and tool archives are content-addressed, so duplication
  across nodes is safe.
- **`ephemeral-storage` request == limit** (25 Gi runner + 20 Gi dind), so the
  scheduler packs at most ~14 pods' worth of disk on a 655 GB node and eviction
  never races a job.
- **Registry pull-through cache** (`registry-cache.yaml`) on the system pool;
  dind is started with `--registry-mirror` pointing at it. Base-image pulls
  happen once per cluster, not once per job, and Docker Hub rate limits stop
  mattering.
- **Spread and drain.** `maxSkew: 1` across hostnames; the system pool is
  tainted so runners can never evict the controller or the registry.
- **Egress-only firewall** (`terraform/main.tf`): inbound drop except the LKE
  control-plane range, outbound DNS + 80/443 only.
- **Toolchain image unchanged.** The runners still use
  `ghcr.io/hivecommons/hive-ci-runner:*-toolchain-*` from the parent README, so
  `ci-install-tool.sh` keeps its zero-network path. Linode has working IPv4 and
  IPv6 egress, so the apt-mirror ConfigMap from #6648 is not needed here.

## 1. Create the cluster

Either click through Cloud Manager (Kubernetes → Create: label `hive-ci`,
Chicago, 1.36, HA control plane on, App Platform off, the two pools above —
the create wizard has no autoscaler control; enable it afterwards on the
cluster page → `runners` pool → **Autoscale Pool** → min 3 / max 12) or:

```sh
export LINODE_TOKEN=...
cd src/deploy/ci-runners/lke/terraform
terraform init
terraform apply -var 'control_plane_acl_cidrs=["<your-ip>/32"]'
terraform output -raw kubeconfig | base64 -d > ~/.kube/hive-ci.yaml
```

If the pools were created in the UI, `terraform import linode_lke_cluster.hive_ci <cluster-id>`
brings them under management; the labels and taints below are then applied
by the next `terraform apply`.

## 2. Kubeconfig, labels, taints

```sh
CLUSTER_ID=$(linode-cli lke clusters-list --json | jq -r '.[] | select(.label=="hive-ci") | .id')
linode-cli lke kubeconfig-view "$CLUSTER_ID" --json | jq -r '.[0].kubeconfig' | base64 -d > ~/.kube/hive-ci.yaml
KUBECONFIG=~/.kube/config:~/.kube/hive-ci.yaml kubectl config view --flatten > /tmp/kc && mv /tmp/kc ~/.kube/config
kubectl config rename-context "lke${CLUSTER_ID}-ctx" hive-ci

# Pool IDs → node labels/taints (skip if Terraform created the pools).
linode-cli lke pools-list "$CLUSTER_ID" --json | jq -r '.[] | "\(.id) \(.type) \(.count)"'
SYS_POOL=<id of the g8-dedicated-8-4 pool>; RUN_POOL=<id of the g8-dedicated-64-32 pool>
kubectl --context hive-ci label nodes -l lke.linode.com/pool-id=$SYS_POOL hive-role=system
kubectl --context hive-ci taint nodes -l lke.linode.com/pool-id=$SYS_POOL hive-role=system:NoSchedule
kubectl --context hive-ci label nodes -l lke.linode.com/pool-id=$RUN_POOL hive-ci-runner=true
kubectl --context hive-ci get nodes -L hive-role,hive-ci-runner
```

Labels set with `kubectl` are lost when the autoscaler replaces a node; the
Terraform pool `labels`/`taint` blocks (or the LKE pool-update API) make them
sticky. Do that before enabling the autoscaler in anger.

## 3. Cloud Firewall

`terraform apply` creates and attaches `hive-ci-nodes`. Without Terraform:
Cloud Manager → Firewalls → Create, use the **Kubernetes** inbound preset,
outbound `DROP` with `53/UDP`, `80,443/TCP` to `0.0.0.0/0` and `::/0`, attach
every `lke<id>-*` Linode. Re-attach when the autoscaler adds a node (Terraform
does this on the next apply).

## 3b. Autoscaler and node labels — what went wrong on 2026-10-02

The live pools were created by hand, so the Terraform `autoscaler {}` block
and pool `labels` were never applied: the runner pool sat at a fixed 4 nodes
with `autoscaler.enabled=false`, and `hive-ci-runner=true` existed only on
those 4 nodes because step 3 labelled them with `kubectl`. Under a burst ARC
asked for ~100 runners, ~50 pods sat `Pending` (`Insufficient memory`), and
when the autoscaler was switched on the new nodes still rejected runners
(`didn't match Pod's node affinity/selector`) because they arrived unlabelled.

Both are now set on the pool itself, which is what the Terraform declares:

```sh
# read
curl -s -H "Authorization: Bearer $LINODE_TOKEN" \
  https://api.linode.com/v4/lke/clusters/$CLUSTER_ID/pools/$RUN_POOL | jq '{count,labels,autoscaler}'
# enforce (idempotent)
curl -s -X PUT -H "Authorization: Bearer $LINODE_TOKEN" -H 'Content-Type: application/json' \
  -d '{"autoscaler":{"enabled":true,"min":4,"max":12},"labels":{"hive-ci-runner":"true"},"tags":["runners"]}' \
  https://api.linode.com/v4/lke/clusters/$CLUSTER_ID/pools/$RUN_POOL
```

Rule: never `kubectl label` runner nodes by hand — autoscaled nodes will not
inherit it. If the pool was created outside Terraform, `terraform import` it
(section 2) so the next `apply` reconciles instead of fighting these settings.
Symptom to watch for: `autoscalingrunnersets` shows `PENDING` ≫ 0 for more
than ~5 minutes while `kubectl get nodes` stays flat.

Fresh nodes also start with an empty node-local `/var/lib/hive-ci/toolcache`.
Without coordination the first ~10 concurrent `actions/setup-go` /
`setup-node` steps race to extract the same release into it and clobber each
other (`ENOENT … copyfile '…/go/api/go1.10.txt'`, `Command failed:  version`,
`npm: command not found` — hivecommons/hive#10234). The `warm-toolcache` init
container in `hive-runners-lke-values.yaml` closes this: every runner pod
takes a node-wide `flock`, the first one downloads Go `GO_VERSION` and Node
`NODE_VERSION` into the cache layout setup-* expect (`<tool>/<ver>/x64` +
`x64.complete`), and the rest skip. Bump those two env values when `src/go.mod`
or the `node-version: '22'` resolution moves; a stale value only forfeits the
protection for that tool. The workflows also run
`.github/scripts/go-toolcache-guard.sh` right before every `actions/setup-go`
step: it takes the same `.warm.lock` and atomically populates the Go version
`src/go.mod` pins if the cache lacks it, so a Go bump no longer depends on a
`helm upgrade` of this file to stay green (hivecommons/hive#11175).

A half-written node entry can also have `bin/node` but no `bin/npm`
(hivecommons/hive#10505). The canary now checks npm/npx (and `gofmt`) too and
removes the stale `.complete` marker, so the node self-repairs on the next
job; `warm-toolcache` applies the same check. The values.yaml change only takes
effect after a `helm upgrade` of the `hive-runners` release.

A complete Go cache entry missing `bin/go` can also be caused by the old
`cache-prune-daemonset.yaml` (#13425): its per-file `find -mtime` used archive
release timestamps, not last use. It deleted old binaries while leaving newer
`.complete` markers behind, even for actively used versions. The DaemonSet now
prunes only module downloads and has no tool-cache mount. Operators must apply
the updated manifest (the Helm runner upgrade does not update this DaemonSet):

```sh
kubectl --context hive-ci -n arc-hive apply -f src/deploy/ci-runners/lke/cache-prune-daemonset.yaml
kubectl --context hive-ci -n arc-hive rollout status ds/hive-ci-cache-prune
```

The canary invalidates broken markers and the Go guard / warm init rebuilds
requested versions. Confirm a subsequent canary is green; a merged manifest
alone does not repair the live pool. Do not delete tool-cache directories on
active nodes, even under `.warm.lock`: running jobs do not hold that lock.
Reclaim tool-cache space only after an operator drains the affected runner
node and verifies no jobs remain, or recycle it during a quiet window. The
prune log now covers the module cache only, so check tool-cache size per node
(section 7, Disk row) until an active-job-aware eviction policy exists.

## 4. ARC controller and system services

```sh
kubectl --context hive-ci create namespace arc-systems
kubectl --context hive-ci create namespace arc-hive
helm --kube-context hive-ci upgrade --install arc -n arc-systems \
  oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set-controller --version 0.14.2 \
  --set nodeSelector.hive-role=system \
  --set 'tolerations[0].key=hive-role,tolerations[0].value=system,tolerations[0].effect=NoSchedule' \
  --set replicaCount=2
kubectl --context hive-ci -n arc-systems apply -f src/deploy/ci-runners/lke/registry-cache.yaml
kubectl --context hive-ci -n arc-systems rollout status deploy/registry-cache
```

The controller's service account name is `arc-gha-rs-controller` when the
release is called `arc`; `hive-runners-lke-values.yaml` references it.

## 5. GitHub credentials and the scale set

Copy the existing App/PAT secret from vllm-d rather than minting a new one —
the scale set authenticates to the same repository:

```sh
kubectl --context vllm-d -n arc-v2-hive get secret hive-github-token -o json \
  | jq 'del(.metadata.uid,.metadata.resourceVersion,.metadata.creationTimestamp,.metadata.managedFields) | .metadata.namespace="arc-hive"' \
  | kubectl --context hive-ci apply -f -
kubectl --context hive-ci -n arc-hive create serviceaccount hive-runner
helm --kube-context hive-ci upgrade --install hive-runners-lke -n arc-hive \
  oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set --version 0.14.2 \
  -f src/deploy/ci-runners/lke/hive-runners-lke-values.yaml
kubectl --context hive-ci -n arc-hive apply -f src/deploy/ci-runners/lke/cache-prune-daemonset.yaml
```

Verify:

```sh
kubectl --context hive-ci -n arc-hive get autoscalingrunnersets,pods -o wide
unset GITHUB_TOKEN && gh api repos/hivecommons/hive/actions/runners --paginate \
  | jq -r '.runners[] | select(.name|startswith("hive-runners-lke")) | "\(.name) \(.status) busy=\(.busy)"'
```

Four idle `hive-runners-lke-*` runners, spread one per runner node, is the
expected steady state.

## Two pools

Two scale sets share this cluster, one per node pool:

| Scale set | Node pool label | Floor / ceiling | Repository variable | Lanes |
| --- | --- | --- | --- | --- |
| `hive-runners-lke` | `hive-ci-runner=true` | 4 / 140 | `HIVE_RUNNER_LABELS` | default lane |
| `hive-runners-lke-b` | `hive-ci-runner-b=true` | 2 / 60 | `HIVE_HEAVY_RUNNER_LABELS` | heavyweight lanes |

**One variable per pool.** An ARC runner carries one label, its scale-set name.
`runs-on` also accepts an array, but that array is an AND: a job listing two
scale-set names matches no runner, because no runner carries both labels. So
never put both pools into one variable. Keep `HIVE_RUNNER_LABELS` at
`["hive-runners-lke"]` for the default lane and give the second pool its own
variable, `HIVE_HEAVY_RUNNER_LABELS` at `["hive-runners-lke-b"]`.

**Split rule.** The heavy lanes go to `hive-runners-lke-b`: the `docker` image
builds (including the qemu/arm64 matrix), the integration-candidate and
integration-technical suites, and the `-race` and golangci-lint shards. Fast
gate lanes (`required-context-scope`, `build-go`, security analysis) stay on
`hive-runners-lke`. Light gates, including the contract checks, use
`HIVE_LIGHT_RUNNER_LABELS` instead and run on `ubuntu-latest` while it is unset
([ci-runner-labels.md](../../../docs/ci-runner-labels.md#light-jobs-do-not-wait-behind-heavy-ones)).
A lane lands on a pool by naming
that pool's label (its `runnerScaleSetName`) in `runs-on`, or by reading that
pool's own variable:
`fromJSON(vars.HIVE_HEAVY_RUNNER_LABELS || '["ubuntu-latest"]')`. Moving the
heavy lanes onto the second scale set is a follow-up workflow change that
switches those jobs from `HIVE_RUNNER_LABELS` to `HIVE_HEAVY_RUNNER_LABELS`;
this change only adds the pool, the scale set and the variable names.

**Same image, same caches.** `hive-runners-lke-b-values.yaml` uses the same
toolchain image and the same per-node `hostPath` caches
(`/var/lib/hive-ci/gomod`, `/var/lib/hive-ci/toolcache`) as the first pool, so
a job behaves the same on either. The caches are per node, not shared, so the
second pool never contends with the first.

**Why two pools.** A second node pool is an independent failure domain: a bad
node, a full disk, or a stuck autoscaler in one pool leaves the other serving.
It also raises concurrency past the first pool's density ceiling instead of
being capped by it, without stretching that pool's disk budget.

**Apply order.** Create and label the `runners-b` pool (`terraform apply` sets
`hive-ci-runner-b=true` on the pool), install the scale set with the command in
the `hive-runners-lke-b-values.yaml` header, confirm its runners are `Idle`,
then do the last step below.

**Operator step, last.** Only after the `hive-runners-lke-b` scale set is
online and its runners report `Idle` (section 5), create the heavy-lane
variable:

```sh
unset GITHUB_TOKEN && gh variable set HIVE_HEAVY_RUNNER_LABELS --repo hivecommons/hive --body '["hive-runners-lke-b"]'
unset GITHUB_TOKEN && gh variable get HIVE_RUNNER_LABELS --repo hivecommons/hive
```

`HIVE_RUNNER_LABELS` must stay `["hive-runners-lke"]`; the two pools are never
combined into one array. Until a workflow reads `HIVE_HEAVY_RUNNER_LABELS` the
second pool serves no jobs, which is the safe state. To roll back, delete the
variable (`gh variable delete HIVE_HEAVY_RUNNER_LABELS`) and
`helm --kube-context hive-ci uninstall hive-runners-lke-b -n arc-hive`.

## 6. Cut-over

Every job on this pool picks its runner from the repository variable
`HIVE_RUNNER_LABELS`; light gates use `HIVE_LIGHT_RUNNER_LABELS` and are not part
of this step. The scale-set name is the label, so no workflow file changes:

```sh
unset GITHUB_TOKEN && gh variable set HIVE_RUNNER_LABELS --repo hivecommons/hive --body '["hive-runners-lke"]'
```

1. Watch one full `v2 Tests` run go green on the new pool
   (`gh run list --workflow v2-tests.yml --limit 3`; job logs show the
   `hive-runners-lke-*` runner name).
2. Drain the old cluster:
   `helm --kube-context vllm-d upgrade hive-runners -n arc-v2-hive oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set --version 0.14.2 --reuse-values --set maxRunners=0`
3. After a quiet day: `helm --kube-context vllm-d uninstall hive-runners -n arc-v2-hive`,
   then `helm uninstall arc-v2 -n arc-v2-systems`, and remove the
   `hive-ci-runner=true` labels from the vllm-d nodes.
4. Optionally rename: uninstall the LKE release, set
   `runnerScaleSetName: hive-runners` in the values file, reinstall, and set
   `HIVE_RUNNER_LABELS` back to `["self-hosted","hive"]`.

Rollback at any point before step 3 is the same variable set back to
`["self-hosted","hive"]`; the vllm-d runners pick up the queue on the next job.

## 7. Operating

| Signal | Where |
| --- | --- |
| Queue depth vs capacity | `gh run list --status queued`; `kubectl -n arc-hive get autoscalingrunnersets` (`currentRunners`, `pendingEphemeralRunners`) |
| Node pressure | `kubectl --context hive-ci top nodes`; autoscaler events in `kubectl get events -A --field-selector reason=TriggeredScaleUp` |
| Disk | `kubectl --context hive-ci -n arc-hive logs ds/hive-ci-cache-prune` (module cache only); `df` inside any runner (`/var/lib/hive-ci` on the node) |
| Tool-cache size (unbounded; see 3b) | `kubectl --context hive-ci debug node/<node> -it --image=busybox:1.36 -- du -sh /host/var/lib/hive-ci/toolcache`, or `du -sh /var/lib/hive-ci/toolcache` on the node |
| Registry cache hit rate | `kubectl -n arc-systems logs deploy/registry-cache | grep -c 'blob unknown'` should trend down |

Runner image upgrades follow the parent README (`ci-runner-image.yml`), then
edit the `image:` lines in `hive-runners-lke-values.yaml` and
`helm upgrade`. Keep the runner version current: GitHub rejects deprecated
runner versions and the runner sets then go `Outdated` and stop taking jobs
(#27017). `ci-runner-version.yml` opens an issue when the pin falls behind;
the steps are in the parent README, "CI queue grows and no self-hosted job
starts". Kubernetes upgrades: LKE HA control plane upgrades in place;
recycle the runner pool during a quiet hour (`linode-cli lke pool-recycle`) —
ephemeral runners finish their job before the node drains because the pods
carry the default 5-minute grace period and ARC marks them non-schedulable.
