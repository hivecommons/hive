#!/usr/bin/env bash
# Tests check-hub-manifest.py (#19344, #19345, #20103, #26022): the hub
# Deployment must have exactly the expected containers, no literal secret env
# values, the Recreate strategy, and readiness/liveness probes pointing at
# the hub's /readyz and /healthz routes.
# Run: bash src/deploy/test_check_hub_manifest.sh
set -uo pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHK="$DIR/check-hub-manifest.py"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
PASS=0; FAIL=0
if ! python3 -c 'import yaml' >/dev/null 2>&1; then echo "SKIP: PyYAML missing"; exit 0; fi

expect() { # name want_rc file [grep]
  local out rc
  out="$(python3 "$CHK" "$3" 2>&1)"; rc=$?
  if [ "$rc" = "$2" ] && { [ -z "${4:-}" ] || grep -q "$4" <<<"$out"; }; then
    echo "  PASS: $1"; PASS=$((PASS+1))
  else
    echo "  FAIL: $1 (rc=$rc) $out"; FAIL=$((FAIL+1))
  fi
}

mk() { # file extra_container extra_env
  cat > "$1" <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: hive-hub}
spec:
  strategy: {type: Recreate}
  template:
    spec:
      containers:
      - name: hub
        readinessProbe:
          httpGet: {path: /readyz, port: 3001}
        livenessProbe:
          httpGet: {path: /healthz, port: 3001}
        env:
        - name: HIVE_MODE
          value: hub
        - name: HIVE_HUB_OAUTH_CLIENT_SECRET
          valueFrom: {secretKeyRef: {name: hive-hub-secrets, key: oauth}}
$3
$2
YAML
}

mk "$TMP/good.yaml" "" ""
expect "expected set passes" 0 "$TMP/good.yaml"

mk "$TMP/extra.yaml" "      - name: hive-hub
        image: old" ""
expect "stray hive-hub container fails" 1 "$TMP/extra.yaml" "unexpected container 'hive-hub'"

mk "$TMP/lit1.yaml" "" "        - {name: HIVE_NPS_RELAY_PULL_SECRET, value: x}"
expect "literal NPS pull secret fails" 1 "$TMP/lit1.yaml" "HIVE_NPS_RELAY_PULL_SECRET"

sed 's/valueFrom.*/value: x/' "$TMP/good.yaml" > "$TMP/lit2.yaml"
expect "literal OAuth secret fails" 1 "$TMP/lit2.yaml" "HIVE_HUB_OAUTH_CLIENT_SECRET"

sed 's/secretKeyRef: {name: hive-hub-secrets, key: oauth}/configMapKeyRef: {name: cm, key: oauth}/' "$TMP/good.yaml" > "$TMP/cm.yaml"
expect "configMapKeyRef for a secret fails" 1 "$TMP/cm.yaml" "without valueFrom.secretKeyRef"

mk "$TMP/nosrc.yaml" "" "        - name: HIVE_NPS_RELAY_PULL_SECRET"
expect "secret env with no source fails" 1 "$TMP/nosrc.yaml" "HIVE_NPS_RELAY_PULL_SECRET"

sed 's/type: Recreate/type: RollingUpdate/' "$TMP/good.yaml" > "$TMP/rolling.yaml"
expect "RollingUpdate strategy fails" 1 "$TMP/rolling.yaml" "strategy 'RollingUpdate'"

grep -v 'strategy:' "$TMP/good.yaml" > "$TMP/nostrategy.yaml"
expect "unset strategy (RollingUpdate default) fails" 1 "$TMP/nostrategy.yaml" "strategy 'RollingUpdate'"

# Probe requirements (#26022): readinessProbe must httpGet /readyz and
# livenessProbe /healthz on the hub container.
sed '/readinessProbe:/,+1d' "$TMP/good.yaml" > "$TMP/noready.yaml"
expect "missing readinessProbe fails" 1 "$TMP/noready.yaml" "readinessProbe httpGet path is None (want '/readyz'"

sed '/livenessProbe:/,+1d' "$TMP/good.yaml" > "$TMP/nolive.yaml"
expect "missing livenessProbe fails" 1 "$TMP/nolive.yaml" "livenessProbe httpGet path is None (want '/healthz'"

sed 's|path: /readyz|path: /api/health|' "$TMP/good.yaml" > "$TMP/wrongpath.yaml"
expect "readinessProbe on the wrong path fails" 1 "$TMP/wrongpath.yaml" "readinessProbe httpGet path is '/api/health' (want '/readyz'"

sed 's|readinessProbe:|readinessProbe2:|' "$TMP/good.yaml" > "$TMP/execprobe.yaml"
expect "readinessProbe without httpGet fails" 1 "$TMP/execprobe.yaml" "readinessProbe httpGet path is None"

cat > "$TMP/init.yaml" <<'YAML'
apiVersion: apps/v1
kind: Deployment
metadata: {name: hive-hub}
spec:
  strategy: {type: Recreate}
  template:
    spec:
      initContainers:
      - name: init
        env: [{name: HIVE_HUB_OAUTH_CLIENT_SECRET, value: x}]
      containers: [{name: hub}]
YAML
expect "literal secret in initContainer fails" 1 "$TMP/init.yaml" "'init'"

cat > "$TMP/list.yaml" <<'YAML'
apiVersion: v1
kind: List
items:
- apiVersion: apps/v1
  kind: Deployment
  metadata: {name: hive-hub}
  spec: {strategy: {type: Recreate}, template: {spec: {containers: [{name: hub}, {name: hive-hub}]}}}
YAML
expect "stray container inside a List fails" 1 "$TMP/list.yaml" "unexpected container"

cat > "$TMP/other.yaml" <<'YAML'
apiVersion: apps/v1
kind: Deployment
metadata: {name: legacy-redirect}
spec: {template: {spec: {containers: [{name: whatever}]}}}
YAML
expect "other deployments ignored" 0 "$TMP/other.yaml"

mk "$TMP/lfxlit.yaml" "" "        - {name: HIVE_HUB_LFX_INSIGHTS_TOKEN, value: x}"
expect "literal LFX Insights token fails" 1 "$TMP/lfxlit.yaml" "HIVE_HUB_LFX_INSIGHTS_TOKEN"

# The checked-in LFX Insights patch (#20968): merged onto the good Deployment
# it still passes, it names the Secret only by name, mounts it read-only where
# HIVE_HUB_LFX_INSIGHTS_TOKEN_FILE points, keeps the pin list, and carries no
# token value.
PATCH="$DIR/hub/lfx-insights-patch.yaml"
if python3 - "$PATCH" "$TMP/good.yaml" "$TMP/lfxmerged.yaml" <<'PY'
import os, sys, yaml
patch_path, base_path, out_path = sys.argv[1:4]
patch = yaml.safe_load(open(patch_path))
base = yaml.safe_load(open(base_path))
assert patch["kind"] == "Deployment" and patch["metadata"]["name"] == "hive-hub", "patch targets hive-hub"
pspec = patch["spec"]["template"]["spec"]
(pc,) = pspec["containers"]
assert pc["name"] == "hub", "patch targets the hub container"
env = {e["name"]: e for e in pc["env"]}
assert env["HIVE_HUB_LFX_INSIGHTS_ENABLED"]["value"] == "true"
assert env["HIVE_HUB_LFX_INSIGHTS_PROJECTS"]["value"] == "hive-commons,kubestellar,llm-d"
assert "HIVE_HUB_LFX_INSIGHTS_TOKEN" not in env, "token passed as a file, never an env value"
token_file = env["HIVE_HUB_LFX_INSIGHTS_TOKEN_FILE"]["value"]
(vol,) = pspec["volumes"]
assert vol["secret"]["secretName"] == "lfx-insights-token", "Secret named by name"
assert set(vol["secret"]) <= {"secretName", "items", "defaultMode"}, "no inline secret data"
(mount,) = [m for m in pc["volumeMounts"] if m["name"] == vol["name"]]
assert mount.get("readOnly") is True, "mount is read-only"
paths = [os.path.join(mount["mountPath"], i["path"]) for i in vol["secret"].get("items", [])]
assert token_file in paths, "TOKEN_FILE %s is not a mounted key (%s)" % (token_file, paths)
bspec = base["spec"]["template"]["spec"]
hub = [c for c in bspec["containers"] if c["name"] == "hub"][0]
hub.setdefault("env", []).extend(pc["env"])
hub.setdefault("volumeMounts", []).extend(pc["volumeMounts"])
bspec.setdefault("volumes", []).extend(pspec["volumes"])
yaml.safe_dump(base, open(out_path, "w"))
PY
then
  echo "  PASS: LFX Insights patch shape"; PASS=$((PASS+1))
else
  echo "  FAIL: LFX Insights patch shape"; FAIL=$((FAIL+1))
fi
expect "hub Deployment with the LFX Insights patch passes" 0 "$TMP/lfxmerged.yaml"

echo "passed=$PASS failed=$FAIL"
[ "$FAIL" = 0 ]
