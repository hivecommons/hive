#!/usr/bin/env python3
"""Check a hub Deployment manifest (#19344, #19345).

Usage: check-hub-manifest.py FILE [FILE...]   (use "-" for stdin, e.g.
`kubectl -n hive-hub get deploy hive-hub -o yaml | check-hub-manifest.py -`)

Fails (exit 1) when a Deployment named hive-hub:
  - has a container other than the expected set (a stray "hive-hub" container
    next to the real "hub" container ran with the GitHub App credentials), or
  - sets a known secret-bearing env name as a literal `value:` or from
    anything other than valueFrom.secretKeyRef (configMapKeyRef, fieldRef,
    or no source at all), in containers or initContainers.
  - does not use `strategy: {type: Recreate}` (#20103). The hub is the only
    writer of colony.db on its PVC; under RollingUpdate (also the default when
    no strategy is set) the new pod starts while the old one still holds the
    file lock and runs its whole life in json mode.
  - does not point the hub container's readinessProbe at /readyz and its
    livenessProbe at /healthz (#26022). Those routes (src/pkg/hub/probes.go)
    are the only signal a kubelet or load balancer has that the hub's hard
    dependencies (colony.db open, registry save loop alive) are healthy; a
    probe aimed anywhere else answers liveness only and a degraded hub keeps
    serving 1/1 Ready.

Keep EXPECTED_CONTAINERS in sync with hubContainerName in
src/pkg/hub/saas_sha_poller.go.
"""
import sys

import yaml

HUB_DEPLOYMENT = "hive-hub"
REQUIRED_STRATEGY = "Recreate"
# Kubernetes' default when spec.strategy is unset.
DEFAULT_STRATEGY = "RollingUpdate"
EXPECTED_CONTAINERS = {"hub"}
# Probe kind -> the httpGet path the hub's route for it answers at
# (src/pkg/hub/probes.go, #26022). A missing probe, a non-httpGet probe or a
# probe pointed at any other path is a problem: nothing else distinguishes a
# healthy hub from one running in json fallback mode with a wedged save loop.
REQUIRED_PROBES = {
    "readinessProbe": "/readyz",
    "livenessProbe": "/healthz",
}
SECRET_ENV_NAMES = {
    "HIVE_HUB_OAUTH_CLIENT_SECRET",
    "HIVE_NPS_RELAY_PULL_SECRET",
    # The LFX Insights token (#20878); the checked-in patch mounts it as a
    # file instead (src/deploy/hub/lfx-insights-patch.yaml, #20968).
    "HIVE_HUB_LFX_INSIGHTS_TOKEN",
}


def check_doc(doc):
    """Return a list of problem strings for one parsed YAML document."""
    if isinstance(doc, dict) and doc.get("kind") == "List":
        return [p for item in doc.get("items") or [] for p in check_doc(item)]
    if not isinstance(doc, dict) or doc.get("kind") != "Deployment":
        return []
    if (doc.get("metadata") or {}).get("name") != HUB_DEPLOYMENT:
        return []
    problems = []
    strategy = ((doc.get("spec") or {}).get("strategy") or {}).get("type") or DEFAULT_STRATEGY
    if strategy != REQUIRED_STRATEGY:
        problems.append(
            "strategy %r (want %r: a rolling update cannot take colony.db's lock from the old pod)"
            % (strategy, REQUIRED_STRATEGY)
        )
    pod = ((doc.get("spec") or {}).get("template") or {}).get("spec") or {}
    for c in pod.get("containers") or []:
        name = c.get("name")
        if name not in EXPECTED_CONTAINERS:
            problems.append(
                "unexpected container %r (expected only %s)"
                % (name, sorted(EXPECTED_CONTAINERS))
            )
    for c in (pod.get("containers") or []) + (pod.get("initContainers") or []):
        for env in c.get("env") or []:
            if env.get("name") not in SECRET_ENV_NAMES:
                continue
            if not (env.get("valueFrom") or {}).get("secretKeyRef") or "value" in env:
                problems.append(
                    "container %r sets %s without valueFrom.secretKeyRef"
                    % (c.get("name"), env["name"])
                )
    names = {c.get("name") for c in pod.get("containers") or []}
    for missing in sorted(EXPECTED_CONTAINERS - names):
        problems.append("expected container %r is missing" % missing)
    for c in pod.get("containers") or []:
        if c.get("name") not in EXPECTED_CONTAINERS:
            continue
        for probe, path in sorted(REQUIRED_PROBES.items()):
            got = ((c.get(probe) or {}).get("httpGet") or {}).get("path")
            if got != path:
                problems.append(
                    "container %r %s httpGet path is %r (want %r, #26022)"
                    % (c.get("name"), probe, got, path)
                )
    return problems


def main(argv):
    if not argv:
        print(__doc__)
        return 2
    failed = False
    for path in argv:
        text = sys.stdin.read() if path == "-" else open(path).read()
        for doc in yaml.safe_load_all(text):
            for p in check_doc(doc):
                print("%s: %s" % (path, p))
                failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
