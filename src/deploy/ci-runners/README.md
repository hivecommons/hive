# CI runner cluster configuration

Manifests for the self-hosted GitHub Actions runners that serve
`hivecommons/hive`. These are **not** applied by any workflow in this
repository — they are applied by an operator with cluster access. They live
here so the configuration is reviewable, and so a cluster rebuild does not
silently lose it.

| Target | Value |
| --- | --- |
| Context | `vllm-d` |
| Namespace | `arc-v2-hive` (current ARC v2 scale set); `arc-systems` (legacy summerwind patches below) |
| Object | `AutoscalingRunnerSet/hive-runners` (current); `RunnerDeployment/hivecommons-hive-runners` (legacy) |
| Controller | ARC v2 `gha-runner-scale-set` (`actions.github.com/v1alpha1`) |
| Runner labels | `["self-hosted","linux","openshift","hive"]` |

## Runbook: CI queue grows and no self-hosted job starts

Every job that asks for a self-hosted label (`hive-runners-lke`,
`hive-runners-oke`) sits in `queued`, the run queue keeps growing, and
GitHub-hosted jobs still run. The `ci-runner-canary` issue opens with canary
jobs "not picked up by a runner".

### Symptom check

On the runner cluster (repeat on each one):

```console
kubectl get autoscalingrunnersets -A
kubectl get autoscalingrunnerset <name> -n <namespace> -o yaml   # read .status
kubectl get autoscalinglisteners -A
kubectl get pods -A | grep -e runner -e listener
```

It is this failure when all four hold:

- the runner set's status phase is `Outdated`;
- there is no listener for the runner set (no `AutoscalingListener` object and
  no listener pod next to the controller);
- there are zero runner pods, although jobs are waiting;
- the `CURRENT` / `RUNNING` counts in the first command are stale: they do not
  move while the queue grows.

If the runner set is not `Outdated` and its listener is running, this is a
different failure: see the node pool, cache and disk checks in
[`lke/README.md`](lke/README.md) and [`oke/README.md`](oke/README.md).

### Cause

GitHub rejects runner versions it has deprecated. The runner version is baked
into the runner image (`RUNNER_BASE_IMAGE` in `Dockerfile`), and the ephemeral
runners do not update themselves. When GitHub refuses the version, the runner
scale set controller (`gha-runner-scale-set` 0.14.2) marks the runner set
`Outdated` and removes its listener, its ephemeral runner set and its scale set
registration. That is by design, and it stays down until the runner set spec
changes. Restarting the controller or deleting pods does not bring it back.

First seen on 2026-12-25 (#27017): the image was on actions/runner v2.337.0,
released four months earlier. No self-hosted job started for about three hours
and about 880 runs queued.

### Fix

1. Find the newest runner release and its base image tag
   (`summerwind/actions-runner:v<version>-ubuntu-24.04`), and pin it by the
   tag's multi-arch index digest (the tag is mutable; the `@sha256:` suffix
   pins the index it currently resolves to, #28477):

   ```console
   gh api repos/actions/runner/releases/latest --jq .tag_name
   docker buildx imagetools inspect summerwind/actions-runner:v<version>-ubuntu-24.04 \
     --format '{{.Manifest.Digest}}'
   # → sha256:<digest>
   ```

   Plain `docker manifest inspect` does not print the index digest: its JSON
   carries only the per-platform manifests, and a pin built from one of those
   resolves on a single architecture. `docker buildx imagetools inspect` does
   (`src/docs/release-rollback.md` step 1 resolves digests the same way).

2. Build and push the runner image on that base. This runs on a GitHub-hosted
   runner, so it works while the pool is down:

   ```console
   gh workflow run ci-runner-image.yml --repo hivecommons/hive \
     -f runner_base_image=summerwind/actions-runner:v<version>-ubuntu-24.04@sha256:<digest> \
     -f tag_suffix=toolchain-bake-3
   ```

3. Confirm the tag on GHCR (the job summary prints it with its digest):

   ```console
   docker manifest inspect ghcr.io/hivecommons/hive-ci-runner:v<version>-ubuntu-24.04-toolchain-bake-3
   ```

4. On the runner cluster, upgrade each runner set release to the new tag.
   `helm list -A` shows each release's namespace and chart version. The
   releases are `hive-runners-lke`, `hive-runners-lke-canary`,
   `hive-runners-oke` and `testbed-runners-oke`:

   ```console
   helm get values <release> -n <namespace> -o yaml > <release>-values.yaml
   # set every `image: ghcr.io/hivecommons/hive-ci-runner:...` line to the new tag
   helm upgrade <release> -n <namespace> \
     oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set --version <chart version> \
     -f <release>-values.yaml
   ```

   The image change is the spec change the controller is waiting for: it
   registers the scale set again and starts a listener, and runner pods appear
   as queued jobs are assigned. Re-run the symptom check; the phase is no
   longer `Outdated` and the queue starts to drain within a few minutes.

5. Update the checked-in pins in one pull request, so the next person who
   applies the files here does not put the runners back on the rejected
   version: the `image:` lines in `lke/hive-runners-lke-values.yaml`,
   `lke/hive-runners-lke-b-values.yaml`, `oke/hive-runners-oke-values.yaml`,
   `runner-image-patch.yaml` and
   `autoscalingrunnerset-ephemeral-storage-patch.yaml`, the
   `ARG RUNNER_BASE_IMAGE` default in `Dockerfile`, the `runner_base_image`
   default in `.github/workflows/ci-runner-image.yml`, and the examples in
   this file. When the runner version moves, resolve the new tag's digest and
   update the tag and the `@sha256:` digest together in every one of those
   places — the old digest never matches the new tag.

### Early warning

`.github/workflows/ci-runner-version.yml` runs daily on a GitHub-hosted runner.
`.github/scripts/check-ci-runner-version.py` reads the runner version pinned
in the files above (the oldest one, if they disagree) and compares it with the
published `actions/runner` releases. It opens one issue, titled "CI runner
image pins an actions/runner version that is falling behind", with these steps
filled in, when the pin is more than one minor version behind the newest
release or a newer release has been out for more than 21 days. It edits that
issue in place on later runs and closes it once the checked-in pin is current
again. Repository variables, all optional:

| Variable | Default | Effect |
| --- | --- | --- |
| `HIVE_CI_RUNNER_VERSION_GUARD` | on | `off` disables the workflow. |
| `HIVE_CI_RUNNER_MAX_MINOR_LAG` | `1` | Minor versions the pin may trail the newest release. |
| `HIVE_CI_RUNNER_MAX_BEHIND_DAYS` | `21` | Days a newer release may be out before the alert. |

## Incident: node-local ephemeral-storage exhaustion (#9377)

On 2026-09-28, many self-hosted jobs failed before checkout at **Set up job**
with `No space left on device` while writing
`/home/runner/_actions/actions/checkout/.../action.yml`. The failure path is on
the runner pod's node-local `emptyDir`, not the `/mnt/gocache` PVC. During the
incident the scale set allowed up to 120 runners, but the live pod template had
only a 2 Gi ephemeral-storage request on the `runner` container, no
ephemeral-storage request on `dind`, no container ephemeral-storage limits, no
`emptyDir.sizeLimit` on `/home/runner`, and Docker layers lived in the dind
container writable layer on the node disk. That let the scheduler overpack a
node until kubelet/node disk pressure made unrelated new jobs fail while they
were staging actions.

`autoscalingrunnerset-ephemeral-storage-patch.yaml` bounds the active ARC v2
scale set:

- `runner`: 10 Gi ephemeral-storage request, 30 Gi limit.
- `dind`: 10 Gi ephemeral-storage request, 30 Gi limit.
- `stage-runner` init container: 2 Gi request, 5 Gi limit.
- `runner-home` (`/home/runner`) capped at 25 Gi, dind `/var/lib/docker` at 25
  Gi, `/tmp` at 5 Gi per main container, and the dind socket emptyDir at 1 Gi.
- Hostname topology spread selects only this scale set and uses `maxSkew: 1`
  with `ScheduleAnyway`, reducing burst pile-ups without deadlocking the queue.

Apply from the repository root with cluster access:

```console
kubectl -n arc-v2-hive patch autoscalingrunnerset hive-runners \
  --type merge --patch-file src/deploy/ci-runners/autoscalingrunnerset-ephemeral-storage-patch.yaml
```

The worker nodes observed during the incident expose about 239,973,624,229
bytes (~223 GiB) allocatable ephemeral storage each. With 20 Gi requested per
runner pod (`runner` + `dind`), disk alone fits about 11 runner pods per node.
If the fleet is seven schedulable worker nodes, a sustainable `maxRunners` is
about 77 before leaving headroom for system pods and image garbage collection;
the live value of 120 can still exceed the pool's disk budget during bursts.
Either reduce `maxRunners` to roughly 70-75 or add nodes/larger local disks
before relying on the full 120-runner setting.

> **Moving off vllm-d:** the dedicated Linode cluster that replaces this
> arrangement is documented in [`lke/README.md`](lke/README.md).

## Incident: apt egress failure (#6648)

Every job that installed a toolchain package (`gcc`, `libc6-dev`, `tmux`)
failed. `apt-get update` consumed its full timeout and then reported that
`archive.ubuntu.com` was unreachable.

Reproduced from inside a runner pod:

```console
$ getent hosts archive.ubuntu.com
2620:2d:4000:1::101  archive.ubuntu.com      # AAAA only — no A record returned
$ curl -s -o /dev/null -w '%{http_code}\n' -4 http://archive.ubuntu.com/ubuntu/
000
$ curl -s -o /dev/null -w '%{http_code}\n' -4 http://azure.archive.ubuntu.com/ubuntu/
200
```

The cluster has **no IPv6 egress whatsoever** (GitHub over IPv6 fails too), and
IPv4 to `archive.ubuntu.com` / `security.ubuntu.com` is blocked as well. apt
was resolving the mirrors to addresses that could never be routed, and burning
its retry budget there before failing.

`azure.archive.ubuntu.com` carries the same archive — including the security
suite — and is reachable over IPv4.

### Fix

1. `apt-mirror-configmap.yaml` — repoints apt at the reachable mirror and sets
   `Acquire::ForceIPv4`.
2. `runnerdeployment-patch.yaml` — mounts both files into the runner pods.

```console
kubectl -n arc-systems apply -f src/deploy/ci-runners/apt-mirror-configmap.yaml
kubectl -n arc-systems patch runnerdeployment hivecommons-hive-runners \
  --type merge --patch-file src/deploy/ci-runners/runnerdeployment-patch.yaml
```

Patching rolls all runner pods, so apply it while runners are idle.

### Verification

On a fresh pod from the new generation, as the runner user (uid 1001, which
does not own `/etc/apt` but does have `sudo`):

```console
$ ls /etc/apt/sources.list.d/ubuntu.sources /etc/apt/apt.conf.d/99-force-ipv4
$ sudo apt-get update            # rc=0
$ sudo apt-get install -y gcc libc6-dev tmux   # rc=0
$ gcc --version | head -1        # gcc (Ubuntu 13.3.0-...) 13.3.0
$ tmux -V                        # tmux 3.4
```

`sudo` emits `unable to send audit message` warnings under the pod's security
context. They are harmless and do not affect the exit code.

## Baking the CI toolchain into the runner image (#7206)

The `#6648` fix above makes apt *work*. It does not stop CI from *needing* apt
on every job, and that dependency is what kept the failure class alive:
#6648 → #6870 → #6935 → #7124 → #7201, closed four times and back every time.

Every `-race` shard needs a C toolchain, the stock runner image has none, so
each shard installed one over the network. `#7009` added an offline `.deb`
cache to avoid that, but it cannot survive: measured 2026-09-16, the repo sits
at **9.99 GB of its 10 GB** Actions cache ceiling, buildkit blobs are **96.6%**
of it, and **6.57 GB** of blobs were written in one day. LRU always evicts the
small apt entry, so shards are forced back onto the mirrors.

`Dockerfile` here removes the dependency instead of mitigating it and also
adds the GitHub CLI (`gh`) from GitHub's official apt repository. The CLI is
intentionally baked into the image before moving the hosted-only issue/PR
automation workflows: those workflow migrations should land only after this
tag has been published and rolled out to the runner pool.
`.github/scripts/ci-install-tool.sh` already no-ops when a tool is present, so
**no workflow change is needed** — the moment pods run this image, every
`ci-install-tool.sh` call site takes the zero-network path.

### Build and push

CI does this part (#7289): dispatch **CI Runner Image**
(`.github/workflows/ci-runner-image.yml`) from `v5`. It builds the
Dockerfile on a GitHub-hosted runner — deliberately *not* on the self-hosted
cluster, whose egress is the problem the image exists to remove — and pushes
with the job's own `GITHUB_TOKEN`, so no personal GHCR write access is needed.

```console
gh workflow run ci-runner-image.yml --ref v5 \
  -f runner_base_image=summerwind/actions-runner:v2.339.1-ubuntu-24.04@sha256:2b6ab63cff4696415001c80be0aebf0f380bef07d1e04467f797eb2ea3789d51 \
  -f tag_suffix=toolchain-bake-3
gh run watch   # the job summary prints the pushed tag, its digest, and the apply commands
```

The `@sha256:` suffix on `runner_base_image` is the multi-arch index digest of
the base tag (#28477): the tag is mutable, the digest is not, so the build
pulls exactly the image the pin was verified against. It is optional in the
input (a bare tag still builds) but carried by the default and by the
Dockerfile's `ARG RUNNER_BASE_IMAGE`; on a version bump, resolve the new tag's
digest with `docker buildx imagetools inspect` (the fix steps above show the
command) and move the tag and the digest together — the old digest never
matches the new tag.

The pushed tag is `<runner version>-<tag_suffix>`, e.g.
`ghcr.io/hivecommons/hive-ci-runner:v2.339.1-ubuntu-24.04-toolchain-bake-3`, and
the workflow refuses to overwrite a tag that already exists — bump
`tag_suffix` for every rebuild on the same base. The same workflow also runs
on any PR that touches the Dockerfile, build-only, as the gate that keeps a
Dockerfile change from shipping an image that quietly sends CI back to the
network or lacks the GitHub CLI: the build verifies `gcc --version`, `tmux -V`
and `gh --version` itself, so a stale base image or a dead mirror fails there.

**First push only:** GHCR creates the `hive-ci-runner` package **private**,
and ARC pulls images anonymously (the RunnerDeployment carries no
`imagePullSecrets`). Make the package public in the org's package settings —
as `hive`, `hive-hub` and `hive-contributor` already are — before applying the
patch, or every runner pod will sit in `ImagePullBackOff`.

Use an immutable tag or a digest. ARC does not re-pull an unchanged tag, so
`:latest` makes "which toolchain are the runners on?" unanswerable.

If the deployed runner version has moved past the `RUNNER_BASE_IMAGE` default,
pass the current one as `runner_base_image` — and re-read the suite caveat
below if the Ubuntu **release** changed. The tag derives from that input, so
it always records which runner release the image was built on.

The workflow is a convenience, not a requirement. The same build works from a
laptop with `docker` and GHCR write access:

```console
cd "$(git rev-parse --show-toplevel)"
docker build -f src/deploy/ci-runners/Dockerfile \
  --build-arg RUNNER_BASE_IMAGE=summerwind/actions-runner:v2.339.1-ubuntu-24.04@sha256:2b6ab63cff4696415001c80be0aebf0f380bef07d1e04467f797eb2ea3789d51 \
  -t ghcr.io/hivecommons/hive-ci-runner:v2.339.1-ubuntu-24.04-toolchain-bake-3 \
  src/deploy/ci-runners
docker push ghcr.io/hivecommons/hive-ci-runner:v2.339.1-ubuntu-24.04-toolchain-bake-3
```

### Apply

This is the step CI cannot do — it needs `vllm-d` cluster access. Nothing in
this repository can perform it, and until it is done the runners keep the old
image and CI keeps hitting the mirrors (#7398).

`runner-image-patch.yaml` already names the published tag
`ghcr.io/hivecommons/hive-ci-runner:v2.339.1-ubuntu-24.04-toolchain-bake-3`, so the
patch applies as-is; if you pushed a newer tag, set it there first. Then:

```console
kubectl -n arc-systems patch runnerdeployment hivecommons-hive-runners \
  --type merge --patch-file src/deploy/ci-runners/runner-image-patch.yaml
```

Rolls all runner pods — apply while runners are idle.

### Verification

On a fresh pod from the new generation, as the runner user:

```console
$ gcc --version | head -1   # no sudo, no apt — already present
$ tmux -V
$ gh --version | head -1
```

Then on the next `v2 Tests` run, **Prepare cgo toolchain for race tests**
should report the tool already present and perform no apt network operations,
and no `hive-cgo-race-apt-*` cache restore should be needed for a race shard to
pass. After the pool reports the new `toolchain-gh-*` tag, the hosted-only
workflows that invoke `gh` can be moved to the same fork-safe runner expression
used by the rest of CI.

### Rollback

```console
kubectl -n arc-systems patch runnerdeployment hivecommons-hive-runners \
  --type json -p '[{"op":"remove","path":"/spec/template/spec/image"}]'
```

CI keeps working: `ci-install-tool.sh` falls back to installing over the
network, with the failure mode it has always had. Nothing in `.github/`
requires this image to exist.

## Caveats

- `ubuntu.sources` pins the **noble** suites, matching the current runner
  image. If the runner image is upgraded to a new Ubuntu release, the suite
  names in the ConfigMap must be updated in the same change or `apt-get update`
  will fail again — with a different error, so re-read this file before
  assuming a recurrence of #6648. The same suites are written into
  `Dockerfile` (it needs them at build time, when no ConfigMap is mounted);
  `TestCIRunnerDockerfileAptConfigMatchesConfigMap` fails if the two drift.
- The cluster's admission policy (`require-ownership-labels`) rejects resources
  with no `owner` label. The ConfigMap carries `owner: andy` to match its peers.
- While #6648 was open, the `HIVE_RUNNER_LABELS` repository variable was
  temporarily set to `["ubuntu-latest"]` to divert jobs to GitHub-hosted
  runners. It has since been restored to `["self-hosted","hive"]`. If jobs are
  unexpectedly running on GitHub-hosted runners, check that variable first.

## Shared Go cache volume: bounding growth (#9338 follow-up)

The v2 ARC scale set (`autoscalingrunnerset/hive-runners`, namespace
`arc-v2-hive`) mounts PVC `hive-runner-gocache` (cephfs RWX) at `/mnt/gocache`
in every runner pod; `GOCACHE=/mnt/gocache/build`, `GOMODCACHE=/mnt/gocache/mod`.
Nothing evicted from it, so it filled 200Gi in ~3.5 days and every Go step on
every runner failed with `disk quota exceeded` (2026-09-28, ~03:00Z–12:13Z).

Two controls now exist:

| Control | Where | When it acts |
| --- | --- | --- |
| `go-cache-guard.sh` | `.github/scripts/`, run after every `setup-go` | Only once a job finds the cache unwritable: prunes files untouched >12h, else falls back to `$RUNNER_TEMP`. Safety net. |
| `hive-gocache-prune` CronJob | `gocache-prune-cronjob.yaml` | Daily 03:41 UTC: deletes `build/` files untouched >3d; if usage is still ≥85% tightens to >12h. Steady state. |

Apply / verify:

```sh
kubectl -n arc-v2-hive apply -f src/deploy/ci-runners/gocache-prune-cronjob.yaml
kubectl -n arc-v2-hive create job --from=cronjob/hive-gocache-prune gocache-prune-now
kubectl -n arc-v2-hive logs job/gocache-prune-now
```

The PVC was grown 200Gi → 500Gi on 2026-09-28 (`allowVolumeExpansion: true` on
`ocs-storagecluster-cephfs`; online, no pod restart). If usage still trends up
week over week, lower `MAX_AGE_DAYS` before growing the volume again.

## Shared Go build cache: per-job isolation (2026-09-29)

Bounding the volume's size (above) did not stop Go jobs failing on it. On
2026-09-29, with the PVC at ~238G of 500G (far from full), a sample of 371
failed self-hosted jobs showed:

| Symptom | Jobs | Where |
| --- | --- | --- |
| `open /mnt/gocache/build/<xx>/<id>-a: permission denied` | 73 | every runner node, 766 distinct cache files |
| `can't find export data (bufio: buffer full)` | ~22 | every runner node |
| golangci-lint `no go files to analyze` | 10 | follows from the two above (package load fails) |
| `write /mnt/gocache/build/...: no space left on device` | 5 | while the volume had ~300G free |

The `-a` error is Go failing to *reopen an existing index entry for write*
(`os.OpenFile(O_WRONLY|O_CREATE)`), and the export-data error is a torn
build output. Neither can be seen by `go-cache-guard.sh`'s writability probe,
because the directory itself stays writable. Both come from up to
`maxRunners` pods on several nodes writing one cephfs directory tree at once;
Go only promises safe concurrent cache use on a local filesystem.

`go-cache-guard.sh` now takes `GO_CACHE_GUARD_BUILD_CACHE`:

| Value | Effect |
| --- | --- |
| `job` | GOCACHE under `/mnt/gocache` is moved to `$RUNNER_TEMP/go-cache-guard/gocache` for the job. GOMODCACHE stays shared. |
| `shared` | Previous behaviour: shared GOCACHE, pruned / fallen back only when unwritable. |

Every workflow that runs the guard sets it from the repository variable
`HIVE_GO_BUILD_CACHE`, defaulting to `job`. To go back to the shared build
cache without a code change:

```sh
gh variable set HIVE_GO_BUILD_CACHE --repo hivecommons/hive --body shared
```

Cost: each job compiles cold (~2 minutes for a `-race` shard, the same cost
GitHub-hosted runners pay without a warm-cache hit) and holds its build cache
in the pod's `runner-home` emptyDir (node disk, gone with the pod). A GOCACHE
outside `/mnt/gocache` (GitHub-hosted runners) is never moved, so their
Actions-cache warm restore keeps working. With `job` as the default the
`build/` tree on the PVC stops growing; `hive-gocache-prune` ages it out.

## Classifying infra failures, rerunning once, and alerting on the rate (#9664)

The failures above were found by hand, after hours of reruns, and misled the
fleet into "fixing" code. Three pieces now catch them automatically:

| Piece | Where | What it does |
| --- | --- | --- |
| Classifier | `.github/scripts/ci_infra_classify.py` + `ci-infra-signatures.tsv` | Sorts one failed job into `infra:<class>`, `derived` (a shard gate that only reports other jobs) or `code`, from the failing step's output and the job's annotations. Anything unrecognised is `code`. |
| Rerun once | `.github/workflows/ci-infra-rerun.yml` | On every failed run of the watched CI workflows, classifies the failed jobs and reruns them once when all are infra. Never past attempt 1, never for a fork. A `code` failure is rerun once only in a workflow that runs tests (`FLAKE_RERUN_WORKFLOWS` in the script) and only on the current head of an open pull request, where it may be a flaky test (#27894). |
| Rerun on request | `.github/workflows/ci-rerun-request.yml` | Re-runs one red pull request run when the hive's App or a person with write access sends `repository_dispatch` `hive.ci-rerun.v1`. See [CI re-runs without Actions write](../../docs/github-app-setup.md#ci-re-runs-without-actions-write). |
| Runner canary | `.github/workflows/ci-runner-canary.yml` (every 20 min) | Four parallel self-hosted jobs run setup-go/setup-node, verify tool-cache integrity, dind and free disk, while a GitHub-hosted watchdog fails if they are not picked up within 10 minutes or any run has been queued over 15 minutes. One `ci-runner-canary` issue is opened/updated on red and closed on the next green. |
| Rate alert | `.github/workflows/ci-infra-rate.yml` (hourly) | Share of the last 100 completed CI runs with at least one infra failure. At 15% or more it opens or updates one tracking issue with a class x runner breakdown; below that it closes it. |

Classes shipped: `gocache-permission`, `build-cache-corrupt`, `disk-full`,
`lint-no-go-files`, `lint-timeout`, `runner-lost` (the runner pod died; seen
only as the job annotation "The self-hosted runner lost communication with the
server"), `test-list-empty` (a `go test -list` step that exited without
printing anything) and `toolcache-clobbered` (setup-go/setup-node on a fresh
node whose shared tool cache was overwritten mid-extraction, #10234). To add one, append a row to `ci-infra-signatures.tsv` and a
trimmed real log under `.github/scripts/testdata/ci-infra/`; the self-test
(`python3 .github/scripts/test-ci-infra.py`, run in v2 CI) fails if a class has
no fixture.

Repository variables, all optional:

| Variable | Default | Effect |
| --- | --- | --- |
| `HIVE_CI_INFRA_RERUN` | `on` | `off` keeps classifying (the rate still counts) but never reruns. |
| `HIVE_CI_FLAKE_RERUN` | `on` | `off` stops only the rerun of a possibly flaky test; infra reruns go on. |
| `HIVE_CI_INFRA_ALERT` | on | `off` disables the rate workflow. |
| `HIVE_CI_INFRA_WINDOW_RUNS` | `100` | Completed runs in the window. |
| `HIVE_CI_INFRA_ALERT_THRESHOLD` | `0.15` | Alert fraction, 0-1, inclusive. |
| `HIVE_CI_INFRA_MIN_RUNS` | `20` | Fewer runs than this: no open or close. |

A run counts as infra-hit even when the automatic rerun turned it green: the
rate measures the pool, not the final verdict. Runner pods are ephemeral and
the Actions API does not expose the Kubernetes node, so the breakdown groups
pods by scale set; map a pod to its node with `kubectl` while it is alive.

## Hot CI phase 1: Go, Node 22 and gotestsum baked into the image (#24160)

The image now also carries Go (pinned to `src/go.mod`), Node 22 and gotestsum
v1.13.0, each verified by SHA-256 at build time. `v2-tests.yml` shard jobs run
`.github/scripts/ci-baked-toolchain.sh`, which reports whether the baked Go
equals the `src/go.mod` version and whether Node is major 22. When it does,
the Go tool-cache guard, `setup-go` and `setup-node` are skipped, and the
gotestsum step uses the baked binary when it is v1.13.0. On any older image,
on hosted runners, or after a `go.mod` bump past the baked Go, the original
steps run unchanged. Nothing rolls automatically.

Rebuild: dispatch `ci-runner-image.yml` with a new `tag_suffix`
(default `toolchain-bake-3`; tags are immutable). Keep `GO_VERSION` in the
Dockerfile equal to `src/go.mod` when rebuilding.

Canary on a separate scale set (production pool untouched), then measure with
`ci-runner-canary.yml` (`HIVE_CANARY_BAKED_LABELS='["hive-runners-lke-canary"]'`).
Rollout to the production scale set is `helm upgrade` of the values with the
new image tag; rollback is the same command with the previous tag
(`...-toolchain-1`).

## Hot CI phase 2: same-repo PR jobs from hosted runners to the pool (#24160)

Measured on 2026-12-15: GitHub-hosted `ubuntu-latest` carried 58% of jobs with
queue p50 173 s and p90 694 s, against p50 11 s and p90 19 s on the pool.
Jobs that hard-coded `runs-on: ubuntu-latest` now read the repository variable
`HIVE_HOSTED_TO_POOL`, a comma-separated list of switch names (or `all`).
Empty or unset keeps today's behaviour. A job moves only when the event is a
same-repo `pull_request` and its switch is listed; forks, pushes, schedules and
`workflow_dispatch` stay on `ubuntu-latest`. The pool label comes from the
existing `HIVE_RUNNER_LABELS`, except for light jobs: those use
`HIVE_LIGHT_RUNNER_LABELS` and stay on `ubuntu-latest` while it is unset, even
when their switch is listed ([ci-runner-labels.md](../../docs/ci-runner-labels.md#light-jobs-do-not-wait-behind-heavy-ones)).

| Switch | Workflow (job) |
|---|---|
| `native-queue-policy` | Native queue policy |
| `pr-overlap` | Open PR Overlap |
| `crux-drift-report` | Crux Drift Report (`report`) |
| `dashboard-lint` | Dashboard Lint (both jobs) |
| `fleet-schedule-watch` | Fleet schedule watch (both jobs) |
| `kustomize-render` | Kustomize Render |
| `pr-reminders` | Crux port, docs index and changelog reminders |
| `prometheusrule-check` | PrometheusRule check |
| `static-model-freshness` | Static model freshness (both jobs) |
| `static-security-light` | Static security analysis (`semgrep`, `zizmor`) |
| `v2-tests-patch-coverage` | v2 Tests (`patch-coverage`) |

Enable one switch at a time and watch queue p90 and failure rate (the
`CI benchmark` workflow); disable by removing the name from the variable:

```console
gh variable set HIVE_HOSTED_TO_POOL --repo hivecommons/hive --body native-queue-policy
gh variable delete HIVE_HOSTED_TO_POOL --repo hivecommons/hive   # instant rollback
```

Cannot move (kept on hosted runners): `ci-runner-image` and `stream-image`
(image builds that must not depend on the pool), `suid-contract`,
`podman-rootful-lane`, `podman-rootless-lane`, `forgejo-hive-e2e` and
`v2-ci` `overlayfs-exec-guard` (need rootful container or capability behaviour
the DinD pod does not give), `static-security` `codeql-*` (large toolchain
download), `mutation-advisory` (pkg/dashboard mutation runs hold two full
test builds for up to 35 minutes and lost their pool runner 22-26 minutes in,
19 times in under three hours, #24333; the switch name is no longer read), the
`ubuntu-24.04-arm` lane (no arm pool), fork PRs (security boundary), plus
release and scheduled workflows. Most remaining hosted minutes
are fork PRs and integration candidates, so this phase removes roughly 10% to
15% of hosted minutes (about 14 minutes and 7 jobs per PR head) but a larger
share of hosted jobs; a larger cut needs an arm or second pool, or a policy
decision about fork PRs.

Capacity: the pool was at 133 of 140 runners with 11 nodes in use when
measured. Apply `lke/hive-runners-lke-capacity-values.yaml` (minRunners 8,
maxRunners 200) only after raising the LKE runner node pool autoscaler maximum
from 12 to 16 (Linode access required). Not applied by CI.
