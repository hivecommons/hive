#!/usr/bin/env bash
# Quorum pod validation (hivecommons/hive#27251, slice 6: a run on a real
# cluster).
#
# The Quorum pod mode (meetings.quorum.mode: pod, "Quorum in its own pod" in
# src/docs/meetings.md) is merged but was validated by hand: one pass on a
# disposable test hive, against a fake meeting, with the results posted on the
# issue. This script makes that pass repeatable: it starts the disposable test
# hive in its own namespace on a cluster you can reach, runs the same checks,
# and prints the same table. The operator guide, including the real-Discord
# step, is src/docs/quorum-pod-validation.md.
#
# What it deploys (all inside one disposable namespace, deleted on exit unless
# --keep):
#   - the two shipped cluster-scoped admission policies (sandbox-job-admission.yaml
#     and sandbox-job-copy-admission.yaml; applying them needs cluster-admin and
#     is idempotent), the sandbox Roles re-bound to the namespace, and a hive
#     ServiceAccount;
#   - a stub model pod (src/deploy/quorum-stub-model.mjs, from a ConfigMap, run
#     with the hive image's node) standing in for the meetings model, the
#     transcription service and the TTS service, so no real key is needed;
#   - a default-deny NetworkPolicy plus the operator-side policies the RFC
#     names: hive's egress to the Quorum port, the stub and the API server,
#     and Quorum's egress (selected by the reserved role label) to the stub
#     and DNS;
#   - the hive Deployment itself, on a small PVC so the meeting store survives
#     the restart check: meetings on, quorum mode pod, no GitHub token, no
#     watched repositories, no hub registration, a generated dashboard token,
#     and QUORUM_COMPANION_TEXT_SEGMENTS=true so a companion meeting needs no
#     transcription service.
#
# The fake meeting is a companion meeting driven over the dashboard API
# (POST /api/companion/meetings, text segments, the replies poll): it needs no
# Discord login, no Vexa and no audio, and exercises the same join, listen and
# speak paths through the Quorum pod.
#
# Checks (one table row each):
#   no-fallback        without the namespace's hivecommons.dev/sandbox-job-quorum-image
#                      annotation, hive refuses to start Quorum, names the
#                      annotation, and starts no child process
#   own-pod            once the annotation is set, hive creates the
#                      hive-quorum-* Job, its pod runs, and hive reports Quorum
#                      healthy
#   fake-meeting       a companion meeting joins, a text segment is heard, and
#                      a spoken reply is delivered and reported played
#   hive-restart       the hive pod is deleted mid-meeting; the Job is replaced
#                      and the meeting is live again (the first-pass bar: under
#                      30s from the new pod running)
#   pod-loss           the Quorum pod is deleted mid-meeting; hive replaces the
#                      Job and the meeting carries on
#   kick-label         a Job named hive-kick-* carrying the reserved
#                      hive.kubestellar.io/role: quorum label is denied by
#                      admission; the same Job without it is admitted
#   resources          the Quorum pod's observed CPU and memory against the
#                      unmeasured defaults (the design record asks slice 6 to
#                      check them); a row, not a gate: no metrics-server means
#                      a skip, not a failure
#
# The real Discord step is one command, --discord, run against a namespace kept
# with --keep. It reads the bot token from the Secret the owner creates
# (hive-quorum-discord-token, key token) and never prints, copies or logs it;
# when the Secret is missing it stops with one sentence and exit 78.
#
# Usage:
#   src/deploy/quorum-pod-validate.sh [options]
#
#   --image REF       hive image to deploy (default ghcr.io/hivecommons/hive:stable;
#                     any digest reference works, and a tag works when the
#                     runtime reports its digest, which the script resolves)
#   --namespace NAME  namespace to deploy into (default a generated
#                     hive-quorum-validate-* name); with --discord, the kept
#                     namespace to run the Discord step against
#   --keep            keep the namespace and the test hive on exit, so --discord
#                     (or a re-run with --namespace) can reuse them
#   --discord         run only the real-Discord step against --namespace, which
#                     must already exist (run the fake pass with --keep first);
#                     needs the Secret hive-quorum-discord-token with key token
#   --timeout SEC     per-wait timeout in seconds (default 240)
#
# Exit codes: 0 every check passed, 1 at least one failed, 78 a prerequisite
# is missing (EX_CONFIG), including the Discord Secret.
#
# Requirements: kubectl (with cluster-admin for the two admission policies),
# curl, jq, and a cluster with a default StorageClass (the test hive's /data is
# a small PVC, so the meeting store survives the restart check). The script
# runs from any directory; its siblings supply the manifests and the stub.

set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
K8S_DIR="${SCRIPT_DIR}/k8s"
STUB_MODEL="${SCRIPT_DIR}/quorum-stub-model.mjs"

IMAGE="ghcr.io/hivecommons/hive:stable"
NAMESPACE=""
KEEP="false"
DISCORD="false"
TIMEOUT="240"
API_PORT="18451"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --image) IMAGE="${2:?--image needs a value}"; shift 2 ;;
    --namespace) NAMESPACE="${2:?--namespace needs a value}"; shift 2 ;;
    --keep) KEEP="true"; shift ;;
    --discord) DISCORD="true"; shift ;;
    --timeout) TIMEOUT="${2:?--timeout needs a value}"; shift 2 ;;
    # Print the header comment (line 2 to the first non-comment line), so the
    # range cannot drift out of sync with the header it prints.
    -h|--help) awk 'NR > 1 { if ($0 !~ /^#/) exit; sub(/^# ?/, ""); print }' "$0"; exit 0 ;;
    *) printf 'ERROR: unknown argument %q\n' "$1" >&2; exit 78 ;;
  esac
done

fail_prereq() {
  printf 'PREREQUISITE MISSING: %s\n' "$1" >&2
  exit 78
}

command -v kubectl >/dev/null 2>&1 || fail_prereq "kubectl is not installed or not on PATH"
command -v curl >/dev/null 2>&1 || fail_prereq "curl is not installed or not on PATH"
command -v jq >/dev/null 2>&1 || fail_prereq "jq is not installed or not on PATH"
[[ -f "$STUB_MODEL" ]] || fail_prereq "quorum-stub-model.mjs not found next to this script"
[[ -f "${K8S_DIR}/sandbox-job-admission.yaml" ]] || fail_prereq "sandbox-job-admission.yaml not found next to this script"

k() { kubectl -n "$NAMESPACE" "$@"; }

# The image repository for the @* namespace annotations: the reference with
# any tag or digest cut off.
image_repository() {
  local repo="${IMAGE%%@*}"
  # A colon after the last slash is the tag (localhost:5000/hive:v1); a colon
  # before it is a registry port, so only the first kind is cut off.
  if [[ "${repo##*/}" == *:* ]]; then
    repo="${repo%:*}"
  fi
  printf '%s' "$repo"
}

# ── Results table ────────────────────────────────────────────────────────────
# One row per check, printed at the end in the shape the issue's first-pass
# report used, so a run here can be compared with the run recorded there.
RESULTS=""

record() {
  RESULTS+="| $1 | $2 |"$'\n'
}

failures=0
record_pass() { record "$1" "Pass. $2"; }
record_fail() { record "$1" "FAIL. $2"; failures=$((failures + 1)); }
record_skip() { record "$1" "Skip. $2"; }

print_table() {
  printf '\n| Check | Result |\n| --- | --- |\n%s' "$RESULTS"
  printf '\nSUMMARY: %d failure(s)\n' "$failures"
}

WORK="$(mktemp -d)"
PORT_FORWARD_PID=""
cleanup() {
  if [[ -n "$PORT_FORWARD_PID" ]]; then
    kill "$PORT_FORWARD_PID" 2>/dev/null
  fi
  if [[ "$KEEP" != "true" && "$NAMESPACE_CREATED" == "true" && -n "$NAMESPACE" ]]; then
    kubectl delete namespace "$NAMESPACE" --wait=false >/dev/null 2>&1
    printf 'cleaned up: namespace %s deletion requested\n' "$NAMESPACE"
  elif [[ "$KEEP" == "true" && "$NAMESPACE_CREATED" == "true" ]]; then
    printf 'kept: namespace %s (delete it with: kubectl delete namespace %s)\n' "$NAMESPACE" "$NAMESPACE"
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT
NAMESPACE_CREATED="false"

# ── Small helpers over kubectl and the dashboard API ────────────────────────
hive_pod() { k get pods -l app.kubernetes.io/name=hive -o name 2>/dev/null | head -1 | sed 's|^pod/||'; }
hive_logs() { k logs "deployment/hive" --tail 4000 2>/dev/null; }

# hive_pod_running: a hive pod exists and is Running.
hive_pod_running() {
  local pod phase
  pod="$(hive_pod)"
  [[ -n "$pod" ]] || return 1
  phase="$(k get pod "$pod" -o jsonpath='{.status.phase}' 2>/dev/null)"
  [[ "$phase" == "Running" ]]
}

# hive_pod_changed OLD: a hive pod other than OLD exists and is Running (the
# replacement after a pod was deleted).
hive_pod_changed() {
  local pod phase
  pod="$(hive_pod)"
  [[ -n "$pod" && "$pod" != "$1" ]] || return 1
  phase="$(k get pod "$pod" -o jsonpath='{.status.phase}' 2>/dev/null)"
  [[ "$phase" == "Running" ]]
}

# quorum_job prints the hive-quorum-* Job name, or nothing when there is none.
quorum_job() { k get jobs -o name 2>/dev/null | grep '^job/hive-quorum-' | sed 's|^job/||' | head -1; }

# quorum_pod prints the Quorum pod's name, or nothing.
quorum_pod() {
  local job
  job="$(quorum_job)"
  [[ -n "$job" ]] || return 0
  k get pods -l "hive.kubestellar.io/job=${job}" -o name 2>/dev/null | sed 's|^pod/||' | head -1
}

# quorum_pod_replaced OLD: a Quorum pod other than OLD exists and is Running.
quorum_pod_replaced() {
  local out
  out="$(k get pods -l hive.kubestellar.io/role=quorum \
    -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.status.phase}{"\n"}{end}' 2>/dev/null)" || return 1
  local name phase
  while read -r name phase; do
    [[ -n "$name" ]] || continue
    if [[ "$name" != "$1" && "$phase" == "Running" ]]; then
      return 0
    fi
  done <<<"$out"
  return 1
}

wait_for() {
  local desc="$1" timeout="$2"
  shift 2
  local deadline=$(( SECONDS + timeout ))
  while (( SECONDS < deadline )); do
    if "$@" >/dev/null 2>&1; then
      return 0
    fi
    sleep 3
  done
  printf '  TIMEOUT after %ss waiting for %s\n' "$timeout" "$desc" >&2
  return 1
}

# api METHOD PATH [BODY] calls the test hive's dashboard API over the
# port-forward and prints the response body.
api() {
  local method="$1" path="$2" body="${3:-}"
  if [[ -n "$body" ]]; then
    curl -sS -m 30 -X "$method" -H "Authorization: Bearer ${DASH_TOKEN}" \
      -H 'Content-Type: application/json' -d "$body" "http://127.0.0.1:${API_PORT}${path}"
  else
    curl -sS -m 30 -X "$method" -H "Authorization: Bearer ${DASH_TOKEN}" \
      "http://127.0.0.1:${API_PORT}${path}"
  fi
}

# start_port_forward (re)points the local API port at the current hive pod.
# It is called again after every check that replaces the hive pod: a
# port-forward to a deleted pod dies with it.
start_port_forward() {
  if [[ -n "$PORT_FORWARD_PID" ]]; then
    kill "$PORT_FORWARD_PID" 2>/dev/null
    PORT_FORWARD_PID=""
  fi
  local pod
  pod="$(hive_pod)"
  [[ -n "$pod" ]] || { printf '  no hive pod to port-forward to\n' >&2; return 1; }
  kubectl -n "$NAMESPACE" port-forward "pod/${pod}" "${API_PORT}:3002" >"${WORK}/port-forward.log" 2>&1 &
  PORT_FORWARD_PID=$!
  wait_for "the dashboard port-forward" 60 \
    curl -sS -m 5 -o /dev/null "http://127.0.0.1:${API_PORT}/api/health"
}

meeting_state() {
  [[ -n "$MEETING_ID" ]] || return 1
  api GET "/api/meetings/${MEETING_ID}" | jq -r '.meeting.state // empty' 2>/dev/null
}

meeting_live() {
  [[ "$(meeting_state)" == "live" ]]
}

# ── Deploy the disposable test hive ─────────────────────────────────────────
deploy() {
  printf -- '--- deploy: the disposable test hive in %s ---\n' "$NAMESPACE"

  kubectl create namespace "$NAMESPACE" >/dev/null
  NAMESPACE_CREATED="true"
  kubectl label namespace "$NAMESPACE" hivecommons.dev/service-account=hive >/dev/null
  # The Quorum image annotation is deliberately NOT set yet: the no-fallback
  # check reads hive's refusal without it. sandbox-job-images lists the kick
  # images so the kick-label check's Job is admissible.
  kubectl annotate namespace "$NAMESPACE" \
    "hivecommons.dev/sandbox-job-images=$(image_repository)@*" >/dev/null

  # The two admission policies are cluster-scoped and idempotent; applying
  # them needs cluster-admin. The binding only matches labelled namespaces,
  # so the disposable namespace joins the policy without touching others.
  kubectl apply -f "${K8S_DIR}/sandbox-job-admission.yaml" >/dev/null
  kubectl apply -f "${K8S_DIR}/sandbox-job-copy-admission.yaml" >/dev/null

  k create serviceaccount hive >/dev/null
  # The shipped Roles hardcode namespace hive; rewrite them to this namespace.
  local f
  for f in sandbox-job-rbac.yaml sandbox-job-copy-rbac.yaml; do
    sed "s/namespace: hive/namespace: ${NAMESPACE}/g" "${K8S_DIR}/${f}" | kubectl apply -f - >/dev/null
  done

  # The dashboard token: generated here, held only by this script and the
  # Secret, never printed.
  DASH_TOKEN="$(LC_ALL=C tr -dc 'a-zA-Z0-9' </dev/urandom | head -c 40)"
  k create secret generic hive-dashboard-token --from-literal="token=${DASH_TOKEN}" >/dev/null

  k create configmap quorum-stub-model --from-file="quorum-stub-model.mjs=${STUB_MODEL}" >/dev/null

  # The stub model pod: the hive image's node runs the stub from the
  # ConfigMap, hardened like the Quorum pod itself.
  cat >"${WORK}/stub.yaml" <<EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: quorum-stub
  namespace: ${NAMESPACE}
  labels:
    app: quorum-stub
spec:
  replicas: 1
  selector:
    matchLabels:
      app: quorum-stub
  template:
    metadata:
      labels:
        app: quorum-stub
    spec:
      automountServiceAccountToken: false
      securityContext:
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: stub
          image: ${IMAGE}
          imagePullPolicy: Always
          command: ["node", "/srv/quorum-stub-model.mjs"]
          env:
            - name: PORT
              value: "8000"
          ports:
            - name: http
              containerPort: 8000
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
            runAsNonRoot: true
            runAsUser: 65534
            readOnlyRootFilesystem: true
          volumeMounts:
            - name: script
              mountPath: /srv
              readOnly: true
            - name: tmp
              mountPath: /tmp
      volumes:
        - name: script
          configMap:
            name: quorum-stub-model
        - name: tmp
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: quorum-stub
  namespace: ${NAMESPACE}
spec:
  selector:
    app: quorum-stub
  ports:
    - name: http
      port: 8000
      targetPort: http
EOF
  kubectl apply -f "${WORK}/stub.yaml" >/dev/null

  # The operator-side network policies the RFC names: default-deny, hive's
  # egress (Quorum's port, the stub and the API server), and Quorum's own
  # egress, selected by the reserved role label. A cluster whose plugin does
  # not enforce NetworkPolicy simply runs these as no-ops; the checks still
  # pass.
  # The API-server rule is the harness's own need, not one the RFC names: the
  # test hive creates the Quorum Job and its Secret and reads their pods
  # through the API, so the default-deny would cut the run off at the first
  # Job without it. The rule follows the `kubernetes` Endpoints of the
  # default namespace — the addresses hive's in-cluster config actually
  # dials — because on a hosted control plane the API server is no pod any
  # podSelector or namespaceSelector could name.
  api_egress=""
  local ep_ip ep_port
  while read -r ep_ip ep_port; do
    [[ -n "$ep_ip" ]] || continue
    api_egress+="    - to:
        - ipBlock:
            cidr: ${ep_ip}/32
      ports:
        - protocol: TCP
          port: ${ep_port}
"
  done < <(kubectl get endpoints kubernetes -n default -o json 2>/dev/null \
    | jq -r '.subsets[]? | .addresses[]? as $a | .ports[]? | "\($a.ip) \(.port)"')
  if [[ -z "$api_egress" ]]; then
    fail_prereq "could not read the kubernetes Endpoints, which the API-server egress rule is derived from"
  fi
  cat >"${WORK}/netpol.yaml" <<EOF
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: default-deny
  namespace: ${NAMESPACE}
spec:
  podSelector: {}
  policyTypes: ["Ingress", "Egress"]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: hive-egress
  namespace: ${NAMESPACE}
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/name: hive
  policyTypes: ["Egress"]
  egress:
    - to:
        - podSelector:
            matchLabels:
              hive.kubestellar.io/role: quorum
      ports:
        - protocol: TCP
          port: 8477
    - to:
        - podSelector:
            matchLabels:
              app: quorum-stub
      ports:
        - protocol: TCP
          port: 8000
${api_egress}    - to:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: kube-system
      ports:
        - protocol: UDP
          port: 53
        - protocol: TCP
          port: 53
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: quorum-egress
  namespace: ${NAMESPACE}
spec:
  podSelector:
    matchLabels:
      hive.kubestellar.io/role: quorum
  policyTypes: ["Egress"]
  egress:
    - to:
        - podSelector:
            matchLabels:
              app: quorum-stub
      ports:
        - protocol: TCP
          port: 8000
    - to:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: kube-system
      ports:
        - protocol: UDP
          port: 53
        - protocol: TCP
          port: 53
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: stub-ingress
  namespace: ${NAMESPACE}
spec:
  podSelector:
    matchLabels:
      app: quorum-stub
  policyTypes: ["Ingress"]
  ingress:
    - from:
        - podSelector:
            matchLabels:
              app.kubernetes.io/name: hive
        - podSelector:
            matchLabels:
              hive.kubestellar.io/role: quorum
      ports:
        - protocol: TCP
          port: 8000
EOF
  kubectl apply -f "${WORK}/netpol.yaml" >/dev/null

  # A small PVC, so the meeting store survives the restart check: hive's
  # /data holds the meeting records Manager.Resume rejoins from.
  cat >"${WORK}/pvc.yaml" <<EOF
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: hive-data
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/name: hive
spec:
  accessModes:
    - ReadWriteOnce
  resources:
    requests:
      storage: 1Gi
EOF
  kubectl apply -f "${WORK}/pvc.yaml" >/dev/null

  # The test hive: meetings on, Quorum in its own pod, the stub model for the
  # persona, no GitHub token, no watched repositories, no hub registration.
  # HIVE_PROXY_ADVISORY_OK takes the ACMM egress gate out of the picture, as
  # probe_arm64_image_startup.sh does: this runbook measures the Quorum pod,
  # not the proxy. QUORUM_COMPANION_TEXT_SEGMENTS passes to the Quorum pod
  # (quorumPodEnvNames) and is what lets a companion meeting run with no
  # transcription service.
  cat >"${WORK}/hive.yaml" <<EOF
project:
  org: hivecommons
dashboard:
  sessions:
    enabled: false
runs:
  spektacular:
    hub_executor:
      enabled: false
meetings:
  enabled: true
  quorum:
    mode: pod
  llm:
    mode: openai
    endpoint: http://quorum-stub:8000/v1
    model: quorum-validation-stub
  transcribe_url: http://quorum-stub:8000
  tts_url: http://quorum-stub:8000/v1/audio/speech
EOF
  k create configmap hive-config --from-file="hive.yaml=${WORK}/hive.yaml" >/dev/null

  cat >"${WORK}/hive-deploy.yaml" <<EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: hive
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/name: hive
    app.kubernetes.io/component: controller
spec:
  replicas: 1
  strategy:
    type: Recreate
  selector:
    matchLabels:
      app.kubernetes.io/name: hive
  template:
    metadata:
      labels:
        app.kubernetes.io/name: hive
        app.kubernetes.io/component: controller
    spec:
      serviceAccountName: hive
      securityContext:
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: hive
          image: ${IMAGE}
          imagePullPolicy: Always
          args: ["--config", "/etc/hive/hive.yaml"]
          env:
            - name: HIVE_DASHBOARD_TOKEN
              valueFrom:
                secretKeyRef:
                  name: hive-dashboard-token
                  key: token
            - name: HIVE_PROXY_ADVISORY_OK
              value: "true"
            - name: QUORUM_COMPANION_TEXT_SEGMENTS
              value: "true"
            - name: HIVE_MEETINGS_LLM_API_KEY
              value: "stub-not-a-real-key"
          ports:
            - name: dashboard
              containerPort: 3002
          volumeMounts:
            - name: config
              mountPath: /etc/hive
              readOnly: true
            - name: data
              mountPath: /data
          securityContext:
            capabilities:
              drop: ["ALL"]
              add: ["NET_ADMIN", "SETUID", "SETGID", "SETPCAP", "CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID"]
      volumes:
        - name: config
          configMap:
            name: hive-config
        - name: data
          persistentVolumeClaim:
            claimName: hive-data
EOF
  kubectl apply -f "${WORK}/hive-deploy.yaml" >/dev/null

  printf '  waiting for the hive pod to run'
  if ! wait_for "the hive pod to run" "$TIMEOUT" hive_pod_running; then
    hive_logs | sed 's/^/    /'
    return 1
  fi
  printf '  hive pod: %s\n' "$(hive_pod)"
  return 0
}

# ── Check: never fall back ──────────────────────────────────────────────────
check_no_fallback() {
  printf -- '\n--- check: no image annotation, no fallback ---\n'
  local logs
  if wait_for "hive's refusal to start Quorum" "$TIMEOUT" hive_log_names_refusal; then
    logs="$(hive_logs)"
    if printf '%s' "$logs" | grep -q 'hivecommons.dev/sandbox-job-quorum-image'; then
      : # the refusal names the annotation
    else
      record_fail "Never falls back" "hive refused the Quorum pod but the log does not name the hivecommons.dev/sandbox-job-quorum-image annotation"
      return
    fi
    if [[ -n "$(quorum_job)" ]]; then
      record_fail "Never falls back" "a hive-quorum Job exists although the admission probe should have refused it"
      return
    fi
    if printf '%s' "$logs" | grep -q '\[meetings\] quorum healthy'; then
      record_fail "Never falls back" "hive reported Quorum healthy without the annotation"
      return
    fi
    record_pass "Never falls back" "hive refused to start Quorum, named the annotation, and started no child process."
  else
    record_fail "Never falls back" "hive did not refuse Quorum within ${TIMEOUT}s (expected the admission probe to fail without the image annotation)"
  fi
}

hive_log_names_refusal() {
  hive_logs | grep -q 'refusing the quorum pod'
}

# ── Check: Quorum starts in its own pod ─────────────────────────────────────
check_own_pod() {
  printf -- '\n--- check: annotate, wait for the Quorum pod ---\n'
  kubectl annotate namespace "$NAMESPACE" \
    "hivecommons.dev/sandbox-job-quorum-image=$(image_repository)@*" --overwrite >/dev/null
  # The supervisor retries with a backoff capped at 60s, so no restart is
  # needed: the next retry after the annotation starts the pod.
  if wait_for "hive to report Quorum healthy" "$TIMEOUT" hive_log_healthy; then
    local job pod phase
    job="$(quorum_job)"
    pod="$(quorum_pod)"
    if [[ -z "$job" || -z "$pod" ]]; then
      record_fail "Quorum starts in its own pod" "hive reported Quorum healthy but the Job or its pod was not found"
      return
    fi
    phase="$(k get pod "$pod" -o jsonpath='{.status.phase}' 2>/dev/null)"
    if [[ "$phase" == "Running" ]]; then
      record_pass "Quorum starts in its own pod" "hive found the policies, started the Job ${job} and reported Quorum healthy."
    else
      record_fail "Quorum starts in its own pod" "the Quorum pod ${pod} is ${phase:-unknown}, not Running"
    fi
  else
    record_fail "Quorum starts in its own pod" "hive did not report Quorum healthy within ${TIMEOUT}s after the annotation"
    hive_logs | tail -40 | sed 's/^/    /'
  fi
}

hive_log_healthy() {
  hive_logs | grep -q '\[meetings\] quorum healthy'
}

# ── Check: join, listen, speak against the fake meeting ────────────────────
# Runs the companion flow over the dashboard API and leaves MEETING_ID set
# for the restart and pod-loss checks. SEGMENT_SEQ tracks the text-segment
# counter across the checks.
MEETING_ID=""
SEGMENT_SEQ=0
REPLY_TEXT=""

send_segment() {
  local text="$1" start="$2" end="$3" body expected
  # A replaced Quorum starts the segment counter at zero again, so a stale
  # cursor answers 409 with the seq it expects: follow it and resend.
  for _ in 1 2 3; do
    body="$(api POST "/api/companion/meetings/${MEETING_ID}/segments?channel=call&seq=${SEGMENT_SEQ}" \
      "{\"start_ms\":${start},\"end_ms\":${end},\"speech_end_ms\":$((end - 100)),\"text\":\"${text}\"}")"
    if printf '%s' "$body" | jq -e '.seq != null' >/dev/null 2>&1; then
      SEGMENT_SEQ=$((SEGMENT_SEQ + 1))
      return 0
    fi
    expected="$(printf '%s' "$body" | jq -r '.expected_seq // empty' 2>/dev/null)"
    if [[ -n "$expected" ]]; then
      SEGMENT_SEQ="$expected"
      continue
    fi
    sleep 2
  done
  return 1
}

# poll_replies waits for a spoken clip, reports it played (which is what
# settles Betty's say on the companion platform) and returns 0. REPLY_TIMEOUT
# bounds the wait (default 180s).
poll_replies() {
  local deadline=$(( SECONDS + ${REPLY_TIMEOUT:-180} ))
  local after=0 body clip
  while (( SECONDS < deadline )); do
    body="$(api GET "/api/companion/meetings/${MEETING_ID}/replies?after=${after}")" || true
    after="$(printf '%s' "$body" | jq -r '.next_seq // 0' 2>/dev/null)"
    clip="$(printf '%s' "$body" | jq -r '.speech.id // empty' 2>/dev/null)"
    if [[ -n "$clip" ]]; then
      api POST "/api/companion/meetings/${MEETING_ID}/speech?id=${clip}&status=played" >/dev/null
      REPLY_TEXT="$(printf '%s' "$body" | jq -r '.speech.text // ([.lines[].text] | join(" "))' 2>/dev/null)"
      return 0
    fi
    sleep 3
  done
  return 1
}

check_fake_meeting() {
  printf -- '\n--- check: join, listen, speak (fake meeting) ---\n'
  if ! start_port_forward; then
    record_fail "Join, listen, speak (fake meeting)" "could not reach the test hive's dashboard over the port-forward"
    return
  fi
  local consent meeting
  consent="$(api GET /api/companion/info | jq -r '.consent_version // empty')"
  if [[ -z "$consent" ]]; then
    record_fail "Join, listen, speak (fake meeting)" "GET /api/companion/info returned no consent version; the dashboard API is not healthy"
    return
  fi
  meeting="$(api POST /api/companion/meetings \
    '{"title":"quorum pod validation","app":"runbook","host_name":"Validator","consent_version":"'"$consent"'","consent_attested":true,"speech_allowed":true}')"
  MEETING_ID="$(printf '%s' "$meeting" | jq -r '.id // empty')"
  if [[ -z "$MEETING_ID" ]]; then
    record_fail "Join, listen, speak (fake meeting)" "the companion meeting did not start: $(printf '%s' "$meeting" | head -c 300)"
    return
  fi
  printf '  meeting: %s\n' "$MEETING_ID"
  if ! send_segment "Betty, please say hello." 0 1500; then
    record_fail "Join, listen, speak (fake meeting)" "the text segment was not accepted"
    return
  fi
  if ! poll_replies; then
    record_fail "Join, listen, speak (fake meeting)" "no spoken reply from Betty within 180s (check: kubectl -n ${NAMESPACE} logs deployment/hive)"
    hive_logs | tail -30 | sed 's/^/    /'
    return
  fi
  # The transcript must hold the segment that was sent (listen), and the
  # spoken clip must have been delivered and reported played (speak).
  local live
  live="$(api GET "/api/meetings/${MEETING_ID}")"
  if printf '%s' "$live" | grep -q 'please say hello'; then
    record_pass "Join, listen, speak (fake meeting)" "joined the companion meeting, heard the segment, and a spoken reply was delivered and reported played: ${REPLY_TEXT:-<no reply text captured>}"
  else
    record_fail "Join, listen, speak (fake meeting)" "the reply came back but the transcript does not hold the segment that was sent"
  fi
}

# ── Check: hive restart during a meeting ────────────────────────────────────
check_hive_restart() {
  printf -- '\n--- check: hive restart during the meeting ---\n'
  local old_pod old_job_uid t0 elapsed new_job_uid
  old_pod="$(hive_pod)"
  old_job_uid="$(k get job "$(quorum_job)" -o jsonpath='{.metadata.uid}' 2>/dev/null)"
  k delete pod "$old_pod" --wait=false >/dev/null
  printf '  hive pod deleted; waiting for the replacement\n'
  if ! wait_for "the new hive pod to run" "$TIMEOUT" hive_pod_changed "$old_pod"; then
    record_fail "Hive restart during a meeting" "the replacement hive pod did not run within ${TIMEOUT}s"
    return
  fi
  # The clock for the 30s bar starts at the new pod running, the moment the
  # first-pass measurement started from.
  t0=$SECONDS
  # The port-forward died with the old pod; re-point it at the new one.
  if ! start_port_forward; then
    record_fail "Hive restart during a meeting" "could not re-reach the dashboard after the restart"
    return
  fi
  if ! wait_for "the meeting to be live again" "$TIMEOUT" meeting_live; then
    record_fail "Hive restart during a meeting" "the meeting was not live again within ${TIMEOUT}s of the new hive pod"
    return
  fi
  elapsed=$(( SECONDS - t0 ))
  new_job_uid="$(k get job "$(quorum_job)" -o jsonpath='{.metadata.uid}' 2>/dev/null)"
  if [[ -n "$old_job_uid" && "$old_job_uid" == "$new_job_uid" ]]; then
    record_fail "Hive restart during a meeting" "the meeting is live but the old Quorum Job was not replaced"
    return
  fi
  if (( elapsed <= 30 )); then
    record_pass "Hive restart during a meeting" "the Job was replaced and hive rejoined the meeting in ${elapsed}s (under 30s)."
  else
    record_fail "Hive restart during a meeting" "the meeting rejoined in ${elapsed}s, over the 30s bar of the first pass"
  fi
}

# ── Check: the Quorum pod is lost during a meeting ──────────────────────────
check_pod_loss() {
  printf -- '\n--- check: Quorum pod lost during the meeting ---\n'
  local pod t0
  pod="$(quorum_pod)"
  if [[ -z "$pod" ]]; then
    record_fail "Quorum pod lost during a meeting" "no Quorum pod found to delete"
    return
  fi
  k delete pod "$pod" >/dev/null
  t0=$SECONDS
  if ! wait_for "a replacement Quorum pod" "$TIMEOUT" quorum_pod_replaced "$pod"; then
    record_fail "Quorum pod lost during a meeting" "no replacement Quorum pod within ${TIMEOUT}s"
    return
  fi
  if ! wait_for "the meeting to be live again" "$TIMEOUT" meeting_live; then
    record_fail "Quorum pod lost during a meeting" "the meeting was not live again within ${TIMEOUT}s of the pod loss"
    return
  fi
  # A further segment and reply proves the meeting carries on end to end.
  if ! send_segment "Betty, are you still there?" 2000 3500; then
    record_fail "Quorum pod lost during a meeting" "the follow-up segment was not accepted"
    return
  fi
  if REPLY_TIMEOUT=120 poll_replies; then
    record_pass "Quorum pod lost during a meeting" "hive replaced the Job in $((SECONDS - t0))s, the meeting stayed live, and a further reply was spoken."
  else
    record_fail "Quorum pod lost during a meeting" "no reply to the follow-up segment within 120s"
  fi
}

# ── Check: a kick Job cannot take the Quorum role label ────────────────────
check_kick_label() {
  printf -- '\n--- check: kick Job cannot take the Quorum role label ---\n'
  # The image must be a digest reference: the namespace's @* annotations admit
  # digests only. Resolve it from the running hive pod, the same way the
  # Quorum pod's own plan does.
  local digest image_id
  image_id="$(k get pods -l app.kubernetes.io/name=hive -o jsonpath='{.items[0].status.containerStatuses[0].imageID}' 2>/dev/null)"
  if [[ "$image_id" == *'@sha256:'* ]]; then
    digest="$image_id"
  elif [[ "$image_id" == sha256:* ]]; then
    digest="$(image_repository)@${image_id}"
  else
    record_fail "Kick Job with the Quorum role label" "could not resolve the hive image digest from the running pod (${image_id:-none})"
    return
  fi
  printf '  image: %s\n' "$digest"

  local job="hive-kick-validate-label" out
  k delete job "$job" --ignore-not-found >/dev/null
  # The denial must be read as hive's service account: the policy only checks
  # requests from it.
  cat >"${WORK}/kick-role.yaml" <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: ${job}
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/managed-by: hive-kubejob
spec:
  template:
    metadata:
      labels:
        app.kubernetes.io/managed-by: hive-kubejob
        hive.kubestellar.io/job: ${job}
        hive.kubestellar.io/role: quorum
    spec:
      automountServiceAccountToken: false
      restartPolicy: Never
      containers:
        - name: kick
          image: ${digest}
          command: ["sleep", "30"]
EOF
  if out="$(kubectl --as "system:serviceaccount:${NAMESPACE}:hive" -n "$NAMESPACE" create -f "${WORK}/kick-role.yaml" 2>&1)"; then
    record_fail "Kick Job with the Quorum role label" "the kick Job carrying role: quorum was ADMITTED: $(printf '%s' "$out" | head -c 200)"
    k delete job "$job" --ignore-not-found >/dev/null
    return
  fi
  if ! printf '%s' "$out" | grep -q 'never the Quorum role label'; then
    record_fail "Kick Job with the Quorum role label" "denied, but by another rule than the role-label one: $(printf '%s' "$out" | grep -o 'Validation failed[^;]*' | head -1 | head -c 200)"
    return
  fi
  printf '  with the label: denied by the role-label rule\n'

  # The same Job without the label must be admitted, then cleaned up.
  cat >"${WORK}/kick-plain.yaml" <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: ${job}
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/managed-by: hive-kubejob
spec:
  template:
    metadata:
      labels:
        app.kubernetes.io/managed-by: hive-kubejob
        hive.kubestellar.io/job: ${job}
    spec:
      automountServiceAccountToken: false
      restartPolicy: Never
      containers:
        - name: kick
          image: ${digest}
          command: ["sleep", "30"]
EOF
  if out="$(kubectl --as "system:serviceaccount:${NAMESPACE}:hive" -n "$NAMESPACE" create -f "${WORK}/kick-plain.yaml" 2>&1)"; then
    record_pass "Kick Job with the Quorum role label" "the Job with role: quorum was denied by the role-label rule; the same Job without it was admitted."
  else
    record_fail "Kick Job with the Quorum role label" "the plain kick Job was denied too: $(printf '%s' "$out" | head -c 200)"
  fi
  k delete job "$job" --ignore-not-found >/dev/null
}

# ── Check: the unmeasured default resources ────────────────────────────────
check_resources() {
  printf -- '\n--- check: Quorum pod resources against the defaults ---\n'
  local pod cpu_mem cpu mem
  pod="$(quorum_pod)"
  if [[ -z "$pod" ]]; then
    record_fail "Quorum pod resources" "no Quorum pod found to measure"
    return
  fi
  if ! cpu_mem="$(k top pod "$pod" 2>/dev/null)"; then
    record_skip "Quorum pod resources" "no metrics-server on this cluster (kubectl top failed), so the defaults stay unmeasured here."
    return
  fi
  cpu="$(printf '%s' "$cpu_mem" | awk 'NR==2 {print $2}')"
  mem="$(printf '%s' "$cpu_mem" | awk 'NR==2 {print $3}')"
  printf '  observed: cpu=%s memory=%s (defaults: requests 500m/512Mi, limits 2 CPU/1Gi)\n' "${cpu:-?}" "${mem:-?}"
  record_pass "Quorum pod resources" "observed cpu=${cpu:-?} memory=${mem:-?} against the unmeasured defaults (requests 500m/512Mi, limits 2 CPU/1Gi); record this with the run."
}

# ── The real Discord step ───────────────────────────────────────────────────
# One command against a kept namespace. The bot token comes from the Secret
# the owner creates (hive-quorum-discord-token, key token); this script never
# reads, copies or logs its value: it wires the Secret into the hive
# Deployment as an env source and lets Kubernetes pass it through.
discord_secret_name="hive-quorum-discord-token"

# stub_stat NAME reads one counter from the stub model's /stats endpoint over
# a throwaway port-forward, so the Discord checks can prove the listen path
# (a transcription request) and the speak path (a speech synthesis request)
# were really served. The counters are cumulative for the stub process, which
# the fake pass already served, so the Discord step snapshots them before the
# meeting goes live and only a delta from that snapshot counts.
stub_stat() {
  kubectl -n "$NAMESPACE" exec deploy/quorum-stub -- \
    node -e 'fetch("http://127.0.0.1:8000/stats").then(r=>r.json()).then(s=>process.stdout.write(String(s[process.argv[1]])))' "$1" 2>/dev/null
}

# stub_stat_increased NAME BASE: the counter moved past BASE, the snapshot
# taken before the meeting went live (an exec failure or an unparseable
# answer is not an increase).
stub_stat_increased() {
  local v
  v="$(stub_stat "$1")"
  [[ "$v" =~ ^[0-9]+$ ]] && [[ "$2" =~ ^[0-9]+$ ]] && (( v > $2 ))
}

run_discord() {
  if ! kubectl get namespace "$NAMESPACE" >/dev/null 2>&1; then
    fail_prereq "namespace ${NAMESPACE} does not exist; run the fake pass first: src/deploy/quorum-pod-validate.sh --keep --namespace ${NAMESPACE}"
  fi
  if ! k get secret "$discord_secret_name" >/dev/null 2>&1; then
    printf "Create a Discord test bot and put its token in the test hive's Secret, as the runbook says.\n" >&2
    exit 78
  fi
  # This run is a separate invocation, so it reads back the dashboard token
  # the fake pass generated. That token is the runbook's own (it created it,
  # in the Secret hive-dashboard-token); the Discord bot token stays in its
  # Secret and is never read, printed or logged.
  DASH_TOKEN="$(k get secret hive-dashboard-token -o jsonpath='{.data.token}' | jq -Rr '@base64d')"
  if [[ -z "$DASH_TOKEN" ]]; then
    fail_prereq "could not read the test hive's dashboard token from the Secret hive-dashboard-token"
  fi

  printf -- '--- discord: wiring the bot token from the Secret %s ---\n' "$discord_secret_name"
  # Quorum's egress needs the real Discord endpoints now: voice is UDP to
  # arbitrary addresses, so the operator policy for the role label opens
  # egress (this is the operator-owned route the RFC names).
  cat >"${WORK}/quorum-egress-open.yaml" <<EOF
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: quorum-egress
  namespace: ${NAMESPACE}
spec:
  podSelector:
    matchLabels:
      hive.kubestellar.io/role: quorum
  policyTypes: ["Egress"]
  egress:
    - {}
EOF
  kubectl apply -f "${WORK}/quorum-egress-open.yaml" >/dev/null

  # The env patch is idempotent; a re-run that finds the value already there
  # still restarts hive below, so the token is read at boot either way. The
  # Secret name is written out literally so the runbook test can hold the
  # script, the doc and the pinned name together.
  k patch deployment hive --type json -p '[{"op":"add","path":"/spec/template/spec/containers/0/env/-","value":{"name":"HIVE_MEETINGS_DISCORD_TOKEN","valueFrom":{"secretKeyRef":{"name":"hive-quorum-discord-token","key":"token"}}}}]' >/dev/null 2>&1 || true
  k rollout restart deployment/hive >/dev/null
  if ! k rollout status deployment/hive --timeout="${TIMEOUT}s" >/dev/null; then
    hive_logs | sed 's/^/    /'
    exit 1
  fi
  if ! wait_for "Quorum healthy after the restart" "$TIMEOUT" hive_log_healthy; then
    hive_logs | tail -40 | sed 's/^/    /'
    exit 1
  fi
  if ! start_port_forward; then
    printf 'PREREQUISITE MISSING: could not reach the test hive dashboard over the port-forward\n' >&2
    exit 78
  fi

  printf -- '\n--- discord: waiting for the bot to log in to the gateway ---\n'
  if wait_for "the Discord gateway login" "$TIMEOUT" quorum_log_discord_connected; then
    record_pass "Discord gateway login" "the Quorum pod logged in to the Discord gateway (quorum logs 'discord connected')."
  else
    record_fail "Discord gateway login" "no 'discord connected' line in the Quorum pod's logs within ${TIMEOUT}s (check the bot token and the egress route)"
  fi

  printf -- '\n--- discord: waiting for a /hive join request ---\n'
  printf '  Now, in the Discord server: join the test voice channel and run /hive join,\n'
  printf '  then say something audible. The script approves the request and waits for\n'
  printf '  the transcript and a spoken reply (the stub transcriber returns a fixed line\n'
  printf '  that addresses Betty, and the stub TTS speaks the reply as a tone).\n'
  local meeting_id="" deadline=$(( SECONDS + 600 ))
  while (( SECONDS < deadline )); do
    # GET /api/meetings wraps the list in an envelope (handleMeetingsList:
    # {"meetings": [...], "trusted_requesters": ...}), so the poll selects
    # .meetings[] — .[] would iterate the envelope's values, error on the
    # arrays and leave meeting_id empty on every poll.
    meeting_id="$(api GET /api/meetings | jq -r '[.meetings[] | select(.state == "requested" and .platform == "discord")][0].id // empty' 2>/dev/null)"
    [[ -n "$meeting_id" ]] && break
    sleep 5
  done
  if [[ -z "$meeting_id" ]]; then
    record_fail "Discord /hive join" "no join request arrived within 600s"
    return
  fi
  printf '  join request: %s\n' "$meeting_id"
  # Snapshot the stub's cumulative counters before the meeting goes live: the
  # fake pass already served speech requests for Betty's spoken replies, so
  # only a delta from here proves the Discord listen and speak paths were
  # exercised (an absolute count would pass on the first poll even with the
  # Discord TTS path broken).
  local base_transcriptions base_speech
  base_transcriptions="$(stub_stat transcriptions)"
  base_speech="$(stub_stat speech)"
  if ! [[ "$base_transcriptions" =~ ^[0-9]+$ && "$base_speech" =~ ^[0-9]+$ ]]; then
    record_fail "Discord listen and speak" "could not read the stub's /stats counters before the meeting went live"
    return
  fi
  api POST "/api/meetings/${meeting_id}/approve" '{"voice":true}' >/dev/null
  MEETING_ID="$meeting_id"
  if wait_for "the Discord meeting to go live" 120 meeting_live; then
    record_pass "Discord /hive join" "the join request was approved and the meeting went live."
  else
    record_fail "Discord /hive join" "the meeting did not go live after approval"
    return
  fi

  # Listen and speak, proven at the stub as a delta from the snapshot: the
  # operator's audible speech makes quorum send a transcription request, and
  # Betty's reply makes it synthesize speech, which the operator hears in the
  # channel as the soft two-note tone.
  printf '  waiting for the listen and speak paths to be exercised\n'
  local t0=$SECONDS heard="" spoken=""
  while (( SECONDS - t0 < 300 )); do
    [[ -z "$heard" ]] && stub_stat_increased transcriptions "$base_transcriptions" && heard=1
    [[ -z "$spoken" ]] && stub_stat_increased speech "$base_speech" && spoken=1
    if [[ -n "$heard" && -n "$spoken" ]]; then
      break
    fi
    sleep 5
  done
  if [[ -n "$heard" && -n "$spoken" ]]; then
    record_pass "Discord listen and speak" "a transcript segment arrived and Betty's spoken reply played into the voice channel (a soft two-note tone from the stub TTS)."
  else
    record_fail "Discord listen and speak" "listen=${heard:-missing} speak=${spoken:-missing} at the stub within 300s of the meeting going live"
  fi
}

quorum_log_discord_connected() {
  local job
  job="$(quorum_job)"
  [[ -n "$job" ]] || return 1
  k logs "job/${job}" --tail 2000 2>/dev/null | grep -q 'discord connected'
}

# ── Main ────────────────────────────────────────────────────────────────────
if [[ "$DISCORD" == "true" ]]; then
  if [[ -z "$NAMESPACE" ]]; then
    fail_prereq "--discord needs --namespace (the kept namespace from a --keep run)"
  fi
  printf '== Quorum pod validation: real Discord step (#27251) ==\n'
  printf 'namespace=%s\n\n' "$NAMESPACE"
  run_discord
  print_table
  [[ "$failures" -eq 0 ]] || exit 1
  exit 0
fi

if [[ -z "$NAMESPACE" ]]; then
  NAMESPACE="hive-quorum-validate-$$"
fi

printf '== Quorum pod validation (#27251, slice 6) ==\n'
printf 'kubectl=%s context=%s\n' \
  "$(kubectl version --client -o json 2>/dev/null | jq -r '.clientVersion.gitVersion' 2>/dev/null || echo '?')" \
  "$(kubectl config current-context 2>/dev/null || echo '?')"
printf 'namespace=%s (disposable%s)\nimage=%s\n\n' \
  "$NAMESPACE" \
  "$([[ "$KEEP" == "true" ]] && echo ', kept on exit' || echo ', deleted on exit')" \
  "$IMAGE"

if kubectl get namespace "$NAMESPACE" >/dev/null 2>&1; then
  fail_prereq "namespace ${NAMESPACE} already exists; pass a fresh --namespace or delete it first"
fi

if ! deploy; then
  printf 'DEPLOY FAILED: see the logs above\n' >&2
  exit 1
fi

check_no_fallback
check_own_pod
check_fake_meeting
if [[ -n "$MEETING_ID" ]]; then
  check_hive_restart
  check_pod_loss
else
  record_skip "Hive restart during a meeting" "no meeting to restart in"
  record_skip "Quorum pod lost during a meeting" "no meeting to lose the pod in"
fi
check_kick_label
check_resources

print_table
[[ "$failures" -eq 0 ]] || exit 1
exit 0
