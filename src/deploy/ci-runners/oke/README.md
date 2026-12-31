# CI runners on OKE (the second half of the permanent LKE/OKE split)

Self-hosted CI for `hivecommons/hive` runs on two clusters at the same time:
`hive-ci` on Linode LKE (scale set `hive-runners-lke`, see [../lke](../lke/README.md))
and `hive-oke` on Oracle OKE (scale set `hive-runners-oke`, this directory). The
split is permanent. This pool is the smaller one: it keeps CI moving if the
other is down, but it does not carry the full peak load.

| Item | Value |
| --- | --- |
| OKE cluster | `hive-oke`, us-ashburn-1; shared with other services. Runner pods select `hive-ci-pool=oke`, but those nodes carry no taint, so other services run on them too; `maxRunners` is what leaves them room |
| Node pool | `hive-ci-e5`, `VM.Standard.E5.Flex` 8 OCPU / 64 GB (16 vCPU, x86_64), 200 GB boot volume, labels `hive-ci-runner=true`, `hive-ci-pool=oke`; 25 nodes as of 2026-12-30, not autoscaled (the cluster-autoscaler's `--nodes` names another pool) |
| ARC | controller `gha-runner-scale-set-controller` 0.14.2 in `arc-systems`; scale set `hive-runners-oke` in `arc-hive`, same chart, image and pod shape as LKE |
| Caches | `registry-cache` (`arc-systems`) and MinIO `hive-gocache` (same service DNS name as LKE, so `HIVE_GOCACHEPROG_ENDPOINT` works on both), both on the existing arm64 nodes |

## Routing

Workflows pick a pool per run, from repo variables:

| Variable | Meaning |
| --- | --- |
| `HIVE_RUNNER_LABELS` | LKE labels, unchanged (`["hive-runners-lke"]`) |
| `HIVE_RUNNER_LABELS_OKE` | OKE labels (`["hive-runners-oke"]`); empty means no OKE routing |
| `HIVE_RUNNER_OKE_SHARE` | percent of runs on OKE, multiples of 10, default 0 |

The last digit of `github.run_id` is the bucket, so one run (and its reruns)
stays on one pool and the split is stable and unbiased. `set-share.sh` sets the
variables:

```sh
unset GITHUB_TOKEN && src/deploy/ci-runners/oke/set-share.sh 50   # half and half
unset GITHUB_TOKEN && src/deploy/ci-runners/oke/set-share.sh 0    # everything on LKE
unset GITHUB_TOKEN && src/deploy/ci-runners/oke/set-share.sh 100  # everything on OKE
```

`apply-routing.py` converts a workflow's `HIVE_RUNNER_LABELS` expressions to the
split expression, one family at a time. `v2-tests.yml`, `v2-ci.yml`,
`docker.yml`, `go-security-analysis.yml`, `coverage-hourly.yml` and
`dashboard-mobile-shots.yml` are converted;
lines naming `HIVE_ARM64_RUNNER` (the arm64 QEMU lane) are skipped and stay on LKE.

## Coverage runner set

`hive-runners-oke-coverage` serves only the `coverage` job of
`coverage-hourly.yml`, which outgrew the 16 GiB runner limit (#28509). It is the
same pod on the same nodes with a larger runner container, and it scales to zero.
It takes no slots from `hive-runners-oke`. The base values file is shared, so
rerun this after an image bump:

```sh
helm --kube-context hive-oke upgrade --install hive-runners-oke-coverage -n arc-hive \
  oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set --version 0.14.2 \
  -f src/deploy/ci-runners/oke/hive-runners-oke-values.yaml \
  --set runnerScaleSetName=hive-runners-oke-coverage --set minRunners=0 --set maxRunners=20 \
  --set template.metadata.labels.hive-ci-role=coverage \
  --set 'template.spec.topologySpreadConstraints[0].labelSelector.matchLabels.hive-ci-role=coverage' \
  --set 'template.spec.containers[0].resources.requests.memory=20Gi' \
  --set 'template.spec.containers[0].resources.limits.memory=32Gi' \
  --set-string 'template.spec.containers[0].resources.requests.cpu=4' \
  --set-string 'template.spec.containers[0].resources.limits.cpu=12'
```

The job uses it while `HIVE_COVERAGE_RUNNER_LABELS` is
`["hive-runners-oke-coverage"]`. To remove the set, delete that variable, let its
jobs finish, then `helm uninstall` it.

## Node setup

`cloud-init.sh` grows the root filesystem before the kubelet starts. Without it
the image's 30 GB root makes the node advertise 28 GB of ephemeral storage and
only one runner pod (25 GiB request) fits per node.

The OKE managed cluster-autoscaler needs an instance-principal dynamic group
(`hive-oke-ca`, matching instances in the cluster compartment) and policy
`hive-oke-ca` (manage cluster-node-pools and instance-family, use subnets and
vnics in that compartment), and a `--nodes=2:100:<pool ocid>` argument.

## Runner image upgrades

Same image as LKE. When the queue grows and no self-hosted job starts, or when
`ci-runner-version.yml` opens its issue because the pinned runner version is
falling behind, follow the parent README, "CI queue grows and no self-hosted
job starts" (#27017), then update the `image:` lines in
`hive-runners-oke-values.yaml`.

## Scale and roll back

See `files/oke-pool.md` in the session notes for the full runbook; short form:

```sh
# resize the node pool floor or ceiling (cluster-autoscaler argument)
kubectl --context hive-oke -n kube-system edit deploy cluster-autoscaler
# runner bounds
helm --kube-context hive-oke upgrade hive-runners-oke -n arc-hive \
  oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set --version 0.14.2 \
  -f src/deploy/ci-runners/oke/hive-runners-oke-values.yaml --set minRunners=8
```
