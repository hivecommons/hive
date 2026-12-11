# ADR-0029: One volume entry per claim in generated pod specs

Status: Accepted

## Context

Every `runtime: job` kick runs as a hand-built batch/v1 Job manifest (kubejob;
plain maps, no k8s.io dependency). Since the sandbox venv cache (#21499,
#21531), each kick's pod referenced the workspace PersistentVolumeClaim twice:
once as the `workspace` volume and once as `hive-venv-cache`, each at its own
subPath. Both entries are legal Kubernetes and pass API validation.

On OpenShift with an NFS-backed RWX claim, the second volume entry for the
same claim wedges kubelet volume setup silently: the pod is scheduled and then
sits in `PodInitializing` with `PodReadyToStartContainers=False` and **no
events at all** - no `Pulling`, no `AddedInterface`, no mount warning - until
the start grace kills it as `job_never_started` (#22922). The failure is
substrate-dependent (the same manifest starts in seconds on other clusters)
and invisible from every surface an operator has, which cost a six-day outage
diagnosed first as a broken node and then as an image-pull problem.

## Decision

kubejob mounts each claim as exactly **one** pod volume. An `ExtraVolumes`
entry whose claim repeats the workspace claim, or an earlier entry, becomes
another mount of that claim's existing volume, keeping its own subPath and
per-mount readOnly. The venv cache therefore rides the workspace volume as a
second mount instead of adding a second volume.

Generated pod specs are substrate contracts, not just API payloads: a manifest
the API server accepts can still wedge a real cluster. Changes to pod shape
(volumes, securityContext, schedulerName, device requests) are treated as
substrate-affecting and validated on a real cluster before a moving release
tag promotes them (#22915).

## Consequences

- The invariant is enforced by test (#22923 on v6, #22924 on v5) and the
  manifest lint (#22928) generalizes it, so a future feature cannot quietly
  reintroduce the shape.
- Repeat-claim entries keep their own subPath and per-mount readOnly, so
  operator-configured `agent_sandbox.job.volumes` entries naming the workspace
  claim still work - now without the wedge.
- The copy transport is unaffected: its volume rewrite keys on the volume
  name, and venv caching never applies to it (`CopiesWorkspace` guard).
- Substrate-dependent silent failures remain possible in other shapes. The
  durable mitigations are the pre-promotion canary (#22915), the manifest
  lint (#22928), and archiving pod events plus the volume list on start
  failures (#22929).
