# CephFS usage report

A daily CronJob that shows who holds the shared CephFS pool
([#20927](https://github.com/hivecommons/hive/issues/20927)). It is read-only.
It never deletes other teams' data.

Each run produces:

- **Per-namespace CephFS usage.** Each subvolume's `bytes_used` is attributed to
  the namespace in the `claimRef` of the PersistentVolume that names it
  (`spec.csi.volumeAttributes.subvolumeName`, or the `rootPath` of a static PV).
  Bytes still held by `Released` PVs are shown separately.
- **Orphan subvolumes.** These are subvolumes that no PV refers to.
- **OSD and pool fill.** Every OSD at or above `OSD_WARN_PERCENT` is listed.

Where the output goes:

- the job log;
- the `ceph-usage-report` ConfigMap in `hive-ceph-report`, as `summary.txt` and
  `report.json`;
- ntfy, when the `ceph-usage-report-ntfy` Secret exists. This is the same
  notification path the hub uses for operator alerts. The priority is `high`
  when an OSD is over the warn level.

Hive's own `/data` volumes are bounded separately, by the hive-side
[data janitor](../../../docs/data-janitor.md).

## Files

| File | What it is |
|---|---|
| `namespace.yaml` | The `hive-ceph-report` namespace. |
| `rbac.yaml` | The ServiceAccount, plus a ClusterRole that can only `get` and `list` PersistentVolumes, plus a Role that can only create the report ConfigMap and get or update that one ConfigMap. |
| `cronjob.yaml` | The daily job (06:23 UTC). `concurrencyPolicy: Forbid`, with a 30-minute deadline. |
| `report.py` | The report itself. It uses only the Python standard library, so it runs in the Ceph toolbox image without kubectl. |
| `kustomization.yaml` | Builds the above and generates the script ConfigMap. Set the image here. |
| `test_report.py` | Unit tests for the PV-to-subvolume mapping, the orphan rules and the summary. |

## Apply

Run these steps from a shell with cluster-admin on the storage cluster, from
the repository root.

**1. Create the read-only CephX user**, using the toolbox in `openshift-storage`:

```sh
TOOLS=$(oc -n openshift-storage get pod -l app=rook-ceph-tools -o name | head -1)
oc -n openshift-storage exec "$TOOLS" -- \
  ceph auth get-or-create client.hive-usage-report \
    mon 'allow r' mgr 'allow r' osd 'allow r' mds 'allow r' \
  > /tmp/hive-usage-report.keyring
oc -n openshift-storage exec "$TOOLS" -- ceph config generate-minimal-conf \
  > /tmp/hive-usage-report.conf
```

`mgr 'allow r'` is enough for `ceph fs subvolume ls` and `info`. These caps
cannot write anything.

**2. Create the namespace and the keyring Secret.** The Secret is not in git:

```sh
oc apply -f src/deploy/vllm-d/ceph-usage-report/namespace.yaml
oc -n hive-ceph-report create secret generic ceph-usage-report-keyring \
  --from-file=keyring=/tmp/hive-usage-report.keyring \
  --from-file=ceph.conf=/tmp/hive-usage-report.conf
rm -f /tmp/hive-usage-report.keyring /tmp/hive-usage-report.conf
```

**3. Optional: ntfy.** Use the same server and topic as the hub's
`HIVE_NTFY_SERVER` and `HIVE_NTFY_TOPIC`:

```sh
oc -n hive-ceph-report create secret generic ceph-usage-report-ntfy \
  --from-literal=server=https://ntfy.example.org --from-literal=topic=<topic>
```

**4. Pin the image to the toolbox image.** This keeps the client release equal
to the cluster's:

```sh
oc -n openshift-storage get deploy rook-ceph-tools \
  -o jsonpath='{.spec.template.spec.containers[0].image}'
```

Put that value in `kustomization.yaml` under `images:`, as `newName` plus
`newTag` or `digest`. Alternatively, run
`kustomize edit set image ceph-tools=<image>` in that directory. The default,
`quay.io/ceph/ceph:v18.2.4`, works against Reef clusters.

**5. Apply:**

```sh
oc apply -k src/deploy/vllm-d/ceph-usage-report
```

## Verify

Run the job once instead of waiting for the schedule:

```sh
oc -n hive-ceph-report create job --from=cronjob/ceph-usage-report ceph-usage-report-manual
oc -n hive-ceph-report wait --for=condition=complete job/ceph-usage-report-manual --timeout=15m
oc -n hive-ceph-report logs job/ceph-usage-report-manual
oc -n hive-ceph-report get configmap ceph-usage-report -o jsonpath='{.data.summary\.txt}'
oc -n hive-ceph-report delete job ceph-usage-report-manual
```

A healthy run prints the following, and writes the ConfigMap:

- `CephFS usage report`
- the pool fill
- the top namespaces
- the orphan count

Common failures:

| Symptom | Cause |
|---|---|
| `RADOS permission denied` or `EACCES` | The CephX caps are wrong. Redo step 1. |
| `unable to get monitor info` or a timeout | The mon addresses in `ceph.conf` are stale or unreachable from the namespace. Regenerate the conf, and check any NetworkPolicy egress to the mons (ports 3300 and 6789) and OSDs. |
| `403` writing the ConfigMap | `rbac.yaml` was not applied. |
| Pod rejected for running as root | Off OpenShift, the restricted SCC does not assign a UID. Add `runAsUser` to the pod `securityContext`. |

## Knobs

All knobs are env vars in `cronjob.yaml`.

| Env | Default | Meaning |
|---|---|---|
| `CEPH_ARGS` | `--conf ... --keyring ... --id hive-usage-report` | Read by the `ceph` CLI. It selects the read-only user and the mounted Secret. |
| `CEPH_FS` | empty | Limit the report to one filesystem. Empty means every filesystem from `ceph fs ls`. |
| `CEPH_TIMEOUT_SECONDS` | `120` | Timeout for each `ceph` call and API request. |
| `TOP_NAMESPACES` | `15` | Number of namespaces listed in the summary. `report.json` always has all of them. |
| `OSD_WARN_PERCENT` | `75` | OSDs at or above this are listed, and they raise the ntfy priority. |
| `CEPHFS_CSI_DRIVER_SUFFIX` | `cephfs.csi.ceph.com` | Which CSI driver's PVs count as CephFS. |
| `REPORT_CONFIGMAP` | `ceph-usage-report` | The ConfigMap the report writes. If you change it, change `resourceNames` in `rbac.yaml` to match. |
| `NTFY_SERVER`, `NTFY_TOPIC` | unset | From the optional `ceph-usage-report-ntfy` Secret. |
| `DELETE_EMPTY_ORPHANS` | `false` | See the next section. |
| `ORPHAN_MIN_AGE_DAYS` | `7` | The minimum age of an orphan the job may delete. Values below 7 are raised to 7. |

The schedule is `spec.schedule` in `cronjob.yaml` (`23 6 * * *`).

## Optional: deleting empty orphans

The default is off. With `DELETE_EMPTY_ORPHANS=true`, the job removes an orphan
subvolume only when all of these are true:

- no PV refers to it, by subvolume name or by static `rootPath`;
- `bytes_used` is exactly 0;
- `created_at` is older than `ORPHAN_MIN_AGE_DAYS` (at least 7 days). A
  subvolume with an unknown creation time is kept.

The read-only key cannot remove anything. To enable deletion, issue a second key
with `mgr 'allow rw'`, store it in the Secret in place of the read-only key, and
set the flag. Nothing with data is ever removed, and nothing a PV refers to is
ever removed.

## Remove

```sh
oc delete -k src/deploy/vllm-d/ceph-usage-report
oc -n openshift-storage exec "$TOOLS" -- ceph auth rm client.hive-usage-report
```
