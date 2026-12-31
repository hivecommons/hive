#!/usr/bin/env bash
# clanker-relay-brokered-k8s.sh - print Kubernetes manifests for a contributor
# relay whose credentials live OUTSIDE the pod that runs model-written code
# (hivecommons/hive#26330, the relay half of src/docs/clanker-isolation.md).
#
# Opt-in. Nothing else in the repository calls this, and no existing relay
# changes: a relay that does not set HIVE_CONTRIBUTOR_REMOTE_TASKS=1 (which
# only these manifests do) is byte for byte what it was.
#
# One pod, two containers, and a second pod:
#
#   broker pod   container "broker": bin/clanker-broker.js, role relay. It
#                holds the model key and, while a task runs, the task token
#                the relay declared to it over loopback. It runs no model
#                output.
#                container "relay": bin/contributor-agent.sh with
#                HIVE_CONTRIBUTOR_REMOTE_TASKS=1 — the trusted half. It keeps
#                the hub websocket, the registration token, the personal
#                GitHub token (fork sync) and every task token, and spawns no
#                CLI: each task is handed to a task pod through the broker.
#                Two containers of ONE pod share a network namespace on
#                purpose here: there is no boundary between the relay and the
#                broker to draw — both are the trusted side. The boundary the
#                NetworkPolicy can express is the pod.
#   task pod     bin/clanker-relay-task.sh and, per task, the coding CLI the
#                relay built. It references no Secret, mounts no
#                service-account token, and its NetworkPolicy allows exactly
#                two destinations: the broker pod's port and cluster DNS.
#                Its ConfigMap also sets HIVE_RELAY_RETIRE_CHECKOUTS=1: the
#                task pods own every checkout of this deployment (the relay
#                container never clones), and they are long-lived, so their
#                workspace's checkouts are retired once they hold nothing
#                that is not pushed (hivecommons/hive#29083).
#
# The Secret itself is NOT generated: no credential passes through this
# script. Create it once (the command is printed on stderr) with the keys
# registration-token, github-token and model-key.
#
# Usage:
#   clanker-relay-brokered-k8s.sh [namespace]  >manifests.yaml
#
# Configuration (environment):
#   HIVE_HUB                  hive websocket URL the relay connects to (required)
#   HIVE_BROKER_MODEL_URL     model endpoint base, what precedes /v1/... (required)
#   HIVE_BROKER_REPOS         owner/name[,owner/*...] the task pods may READ
#                             beyond the task in hand (optional; the task's own
#                             repositories are always readable)
#   HIVE_BROKER_MODEL_AUTH    bearer (default), x-api-key or both
#   HIVE_BROKERED_SECRET      name of the existing Secret
#                             (default clanker-broker-credentials)
#   HIVE_BROKERED_IMAGE       image for all pods
#                             (default ghcr.io/hivecommons/hive-contributor:v6-latest)
#   HIVE_BROKERED_WORKERS     task replicas (default 1; the relay works one
#                             task at a time, so extra pods are warm standby)
#   HIVE_BROKERED_BACKEND     AGENT_BACKEND for relay and task pods (default claude)
#   HIVE_BROKERED_MODEL       model name handed to the coding CLI (optional)
#   HIVE_BROKERED_CONTRIBUTOR_ID    CONTRIBUTOR_ID for the relay (optional)
#   HIVE_BROKERED_CONTRIBUTOR_USERNAME  CONTRIBUTOR_USERNAME (optional)
#   HIVE_K8S_RUNTIME_CLASS    RuntimeClass for the TASK pod (e.g. gvisor, kata-qemu)
#   HIVE_K8S_SERVICE_ACCOUNT  existing ServiceAccount for both pods (default: the
#                             namespace's default). Needed where the uid is
#                             admitted per account, e.g. OpenShift
#   HIVE_K8S_EGRESS_CIDRS     CIDR blocks the BROKER POD may reach (default:
#                             public addresses only)
#   HIVE_K8S_DNS_NAMESPACE    namespace of cluster DNS (default kube-system)
#   HIVE_K8S_READONLY_ROOT    1 (default) or 0 for the pods' root filesystems
set -euo pipefail

BIN_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=bin/lib/k8s-isolation.sh
source "$BIN_DIR/lib/k8s-isolation.sh"

readonly DEFAULT_NAMESPACE="hive-clanker"
readonly DEFAULT_SECRET="clanker-broker-credentials"
readonly DEFAULT_IMAGE="ghcr.io/hivecommons/hive-contributor:v6-latest"
readonly DEFAULT_BACKEND="claude"
readonly BROKER_NAME="clanker-relay-broker"
readonly RELAY_NAME="clanker-relay"
readonly TASK_NAME="clanker-relay-task"
readonly BROKER_PORT=8377
readonly TASK_API_PORT=8388
readonly CREDENTIAL_DIR="/var/run/clanker-broker"
# Where src/Dockerfile.contributor puts the scripts.
readonly IMAGE_BIN="/usr/local/bin"
readonly HEADLESS_STATUS_FILE="/tmp/contributor-headless-status.json"
# The relay is a long-lived process that answers slowly while a task runs.
readonly RELAY_CPU_REQUEST="100m"
readonly RELAY_CPU_LIMIT="1"
readonly RELAY_MEM_REQUEST="256Mi"
readonly RELAY_MEM_LIMIT="1Gi"
# The broker forwards bytes; the task runs a coding CLI and a checkout.
readonly BROKER_CPU_REQUEST="50m"
readonly BROKER_CPU_LIMIT="500m"
readonly BROKER_MEM_REQUEST="64Mi"
readonly BROKER_MEM_LIMIT="256Mi"
readonly TASK_CPU_REQUEST="500m"
readonly TASK_CPU_LIMIT="2"
readonly TASK_MEM_REQUEST="1Gi"
readonly TASK_MEM_LIMIT="4Gi"
# Long enough for the task pod to report and the relay to release its lease.
readonly TASK_GRACE_SECONDS=90
readonly MAX_WORKERS=10

die() { echo "clanker-relay-brokered-k8s: $*" >&2; exit 1; }

NS="${1:-$DEFAULT_NAMESPACE}"
SECRET="${HIVE_BROKERED_SECRET:-$DEFAULT_SECRET}"
IMAGE="${HIVE_BROKERED_IMAGE:-$DEFAULT_IMAGE}"
WORKERS="${HIVE_BROKERED_WORKERS:-1}"
BACKEND="${HIVE_BROKERED_BACKEND:-$DEFAULT_BACKEND}"
MODEL_AUTH="${HIVE_BROKER_MODEL_AUTH:-bearer}"
DNS_NS="${HIVE_K8S_DNS_NAMESPACE:-$K8S_ISO_DEFAULT_DNS_NAMESPACE}"
READONLY_ROOT="${HIVE_K8S_READONLY_ROOT:-1}"
HIVE_WS="${HIVE_HUB:-}"
MODEL_BASE="${HIVE_BROKER_MODEL_URL:-}"
MODEL_BASE="${MODEL_BASE%/}"
REPOS="${HIVE_BROKER_REPOS:-}"
CONTRIBUTOR_ID="${HIVE_BROKERED_CONTRIBUTOR_ID:-}"
CONTRIBUTOR_USERNAME="${HIVE_BROKERED_CONTRIBUTOR_USERNAME:-}"

# Every value below lands in YAML. Each is checked against the narrow shape
# it must have, so nothing needs quoting tricks and nothing can inject a key.
k8s_iso_valid_name "$NS" || die "namespace '$NS' is not a valid name"
k8s_iso_valid_name "$SECRET" || die "HIVE_BROKERED_SECRET '$SECRET' is not a valid Secret name"
k8s_iso_valid_name "$DNS_NS" || die "HIVE_K8S_DNS_NAMESPACE '$DNS_NS' is not a valid namespace name"
[[ "$IMAGE" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]] || die "HIVE_BROKERED_IMAGE is not an image reference"
[[ "$WORKERS" =~ ^[1-9][0-9]*$ ]] && (( WORKERS <= MAX_WORKERS )) || die "HIVE_BROKERED_WORKERS must be 1..$MAX_WORKERS (extra task pods are warm standby: the relay works one task at a time)"
[[ "$READONLY_ROOT" == "1" || "$READONLY_ROOT" == "0" ]] || die "HIVE_K8S_READONLY_ROOT must be 1 or 0"
[[ "$BACKEND" =~ ^[a-z0-9][a-z0-9-]*$ ]] || die "HIVE_BROKERED_BACKEND '$BACKEND' is not a backend name"
case "$MODEL_AUTH" in bearer|x-api-key|both) ;; *) die "HIVE_BROKER_MODEL_AUTH must be bearer, x-api-key or both" ;; esac
readonly WS_RE='^wss?://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~/-]*)?$'
[[ "$HIVE_WS" =~ $WS_RE ]] || die "HIVE_HUB is required: the hive websocket URL (ws or wss, no credentials, no query)"
k8s_iso_valid_url "$MODEL_BASE" || die "HIVE_BROKER_MODEL_URL is required: the model endpoint base (http or https, no credentials, no query)"
if [[ -n "$REPOS" ]]; then
  [[ "$REPOS" =~ ^[A-Za-z0-9_.-]+/([A-Za-z0-9_.-]+|\*)(,[A-Za-z0-9_.-]+/([A-Za-z0-9_.-]+|\*))*$ ]] ||
    die "HIVE_BROKER_REPOS must be owner/name[,owner/*...] (the repositories task pods may read beyond the task in hand)"
fi
MODEL_NAME="${HIVE_BROKERED_MODEL:-}"
[[ -z "$MODEL_NAME" || "$MODEL_NAME" =~ ^[A-Za-z0-9._:/@-]+$ ]] || die "HIVE_BROKERED_MODEL has characters a model name does not use"
[[ -z "$CONTRIBUTOR_ID" || "$CONTRIBUTOR_ID" =~ ^[A-Za-z0-9._/@-]+$ ]] || die "HIVE_BROKERED_CONTRIBUTOR_ID has characters an id does not use"
[[ -z "$CONTRIBUTOR_USERNAME" || "$CONTRIBUTOR_USERNAME" =~ ^[A-Za-z0-9-]+$ ]] || die "HIVE_BROKERED_CONTRIBUTOR_USERNAME must be a GitHub login"
if [[ -n "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
  k8s_iso_valid_name "$HIVE_K8S_RUNTIME_CLASS" || die "HIVE_K8S_RUNTIME_CLASS '$HIVE_K8S_RUNTIME_CLASS' is not a valid RuntimeClass name"
fi
if [[ -n "${HIVE_K8S_SERVICE_ACCOUNT:-}" ]]; then
  k8s_iso_valid_name "$HIVE_K8S_SERVICE_ACCOUNT" || die "HIVE_K8S_SERVICE_ACCOUNT '$HIVE_K8S_SERVICE_ACCOUNT' is not a valid ServiceAccount name"
fi
k8s_iso_valid_cidrs "${HIVE_K8S_EGRESS_CIDRS:-}" || die "HIVE_K8S_EGRESS_CIDRS must be a comma-separated list of CIDR blocks"

BROKER_URL="http://${BROKER_NAME}.${NS}.svc:${BROKER_PORT}"
# The broker pod's own egress: the hive (websocket), GitHub (fork sync, the
# forwarded git and REST traffic) and the model endpoint, plus 443 for GitHub.
BROKER_PORTS=()
while IFS= read -r port; do BROKER_PORTS+=("$port"); done < <(k8s_iso_ports "$HIVE_WS" "$MODEL_BASE")

# The component labels must stay distinct from the reviewer split's
# (bin/clanker-brokered-k8s.sh emits component: broker / task): in a shared
# namespace a reviewer task pod's labels would otherwise match this relay's
# NetworkPolicy selectors, and model-written code running in a reviewer task
# pod — whose own broker is read-only — could reach THIS relay's broker and
# use its write routes (claim the relay's queued task, push branches, open
# pull requests with the declared credential, the relay's personal token for
# token-less dispatches). The scanner split uses the same distinctness
# (scanner-broker / scanner-task).
labels() { # labels IND relay-broker|relay-task|relay
  printf '%sapp.kubernetes.io/name: hive-clanker\n' "$1"
  printf '%sapp.kubernetes.io/component: %s\n' "$1" "$2"
}

cat <<YAML
---
apiVersion: v1
kind: Namespace
metadata:
  name: ${NS}
---
# Broker configuration. No credential is in here: the model key is a file
# from the Secret "${SECRET}", mounted into the broker container only, and
# the task token arrives per task from the relay over loopback.
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${BROKER_NAME}-config
  namespace: ${NS}
  labels:
$(labels "    " relay-broker)
data:
  HIVE_BROKER_ROLE: "relay"
  HIVE_BROKER_LISTEN_PORT: "${BROKER_PORT}"
  HIVE_BROKER_RELAY_URL: "http://127.0.0.1:${TASK_API_PORT}"
  HIVE_BROKER_REPOS: "${REPOS}"
  HIVE_BROKER_MODEL_URL: "${MODEL_BASE}"
  HIVE_BROKER_MODEL_AUTH: "${MODEL_AUTH}"
  HIVE_BROKER_MODEL_KEY_FILE: "${CREDENTIAL_DIR}/model-key"
---
# Relay configuration: the trusted half. HIVE_REGISTRATION_TOKEN and GH_TOKEN
# come from the Secret as env values, not from this ConfigMap.
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${RELAY_NAME}-config
  namespace: ${NS}
  labels:
$(labels "    " relay)
data:
  HIVE_HUB: "${HIVE_WS}"
  AGENT_BACKEND: "${BACKEND}"
  CONTRIBUTOR_MODE: "headless"
  HIVE_CONTRIBUTOR_REMOTE_TASKS: "1"
  HIVE_CONTRIBUTOR_TASK_API_HOST: "127.0.0.1"
  HIVE_CONTRIBUTOR_TASK_API_PORT: "${TASK_API_PORT}"
  HIVE_CLANKER_BROKER_LOCAL_URL: "http://127.0.0.1:${BROKER_PORT}"
  HIVE_HEADLESS_STATUS_FILE: "${HEADLESS_STATUS_FILE}"
YAML
if [[ -n "$MODEL_NAME" ]]; then
  printf '  AGENT_MODEL: "%s"\n' "$MODEL_NAME"
fi
if [[ -n "$CONTRIBUTOR_ID" ]]; then
  printf '  CONTRIBUTOR_ID: "%s"\n' "$CONTRIBUTOR_ID"
fi
if [[ -n "$CONTRIBUTOR_USERNAME" ]]; then
  printf '  CONTRIBUTOR_USERNAME: "%s"\n' "$CONTRIBUTOR_USERNAME"
fi

cat <<YAML
---
# Task configuration: a broker address and nothing that is a credential.
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${TASK_NAME}-config
  namespace: ${NS}
  labels:
$(labels "    " relay-task)
data:
  HIVE_CLANKER_BROKER_URL: "${BROKER_URL}"
  HOME: "${K8S_ISO_HOME}"
  AGENT_BACKEND: "${BACKEND}"
  HIVE_WORKSPACE_DIR: "${K8S_ISO_HOME}/workspace"
  # In this deployment the task pods own every checkout (the relay container
  # runs remote-task mode and never clones), and they are long-lived, so
  # without this the node's disk fills (hivecommons/hive#29083). The
  # retirement only removes a checkout that holds nothing that is not pushed.
  HIVE_RELAY_RETIRE_CHECKOUTS: "1"
YAML
if [[ -n "$MODEL_NAME" ]]; then
  printf '  AGENT_MODEL: "%s"\n' "$MODEL_NAME"
fi

cat <<YAML
---
# The broker pod: the broker container (holds the model key and, per task,
# the task token; runs no model output) and the relay container (holds the
# registration token and the personal GitHub token; runs the websocket and
# no CLI). One pod on purpose: both containers are the trusted side, and the
# boundary a NetworkPolicy can express is the pod.
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${BROKER_NAME}
  namespace: ${NS}
  labels:
$(labels "    " relay-broker)
spec:
  replicas: 1
  selector:
    matchLabels:
$(labels "      " relay-broker)
  template:
    metadata:
      labels:
$(labels "        " relay-broker)
    spec:
$(k8s_iso_pod_security "      " "${HIVE_K8S_SERVICE_ACCOUNT:-}")
      volumes:
        - name: credentials
          secret:
            secretName: ${SECRET}
            defaultMode: 0440
            # Only the model key is mounted, and only into the broker
            # container: the registration and GitHub tokens are the relay
            # container's, delivered as env values below.
            items:
              - key: model-key
                path: model-key
$(if [[ "$READONLY_ROOT" == "1" ]]; then k8s_iso_volume_items "        "; fi)
      containers:
        - name: broker
          image: ${IMAGE}
          imagePullPolicy: Always
          command:
            - node
            - ${IMAGE_BIN}/clanker-broker.js
          envFrom:
            - configMapRef:
                name: ${BROKER_NAME}-config
          ports:
            - name: broker
              containerPort: ${BROKER_PORT}
          resources:
            requests:
              memory: "${BROKER_MEM_REQUEST}"
              cpu: "${BROKER_CPU_REQUEST}"
            limits:
              memory: "${BROKER_MEM_LIMIT}"
              cpu: "${BROKER_CPU_LIMIT}"
$(k8s_iso_container_security "          " "$READONLY_ROOT")
          volumeMounts:
            - name: credentials
              mountPath: ${CREDENTIAL_DIR}
              readOnly: true
          readinessProbe:
            exec:
              command:
                - node
                - -e
                - require("http").get("http://127.0.0.1:${BROKER_PORT}/healthz",r=>process.exit(r.statusCode===200?0:1)).on("error",()=>process.exit(1))
            initialDelaySeconds: 2
            periodSeconds: 10
        - name: relay
          image: ${IMAGE}
          imagePullPolicy: Always
          command:
            - /bin/bash
            - ${IMAGE_BIN}/contributor-agent.sh
          envFrom:
            - configMapRef:
                name: ${RELAY_NAME}-config
          env:
            - name: HIVE_REGISTRATION_TOKEN
              valueFrom:
                secretKeyRef:
                  name: ${SECRET}
                  key: registration-token
            - name: GH_TOKEN
              valueFrom:
                secretKeyRef:
                  name: ${SECRET}
                  key: github-token
          resources:
            requests:
              memory: "${RELAY_MEM_REQUEST}"
              cpu: "${RELAY_CPU_REQUEST}"
            limits:
              memory: "${RELAY_MEM_LIMIT}"
              cpu: "${RELAY_CPU_LIMIT}"
$(k8s_iso_container_security "          " "$READONLY_ROOT")
$(if [[ "$READONLY_ROOT" == "1" ]]; then printf '          # The relay writes its status file (the readiness probe below), its\n          # token cache and its workspace under HOME and /tmp: with a\n          # read-only root those need the same writable mounts the task pod\n          # gets, or the probe can never pass and the Service never gets\n          # endpoints.\n'; k8s_iso_volume_mounts "          "; fi)
          readinessProbe:
            exec:
              command:
                - cat
                - ${HEADLESS_STATUS_FILE}
            initialDelaySeconds: 15
            periodSeconds: 15
            failureThreshold: 5
---
apiVersion: v1
kind: Service
metadata:
  name: ${BROKER_NAME}
  namespace: ${NS}
  labels:
$(labels "    " relay-broker)
spec:
  selector:
$(labels "    " relay-broker)
  ports:
    - name: broker
      port: ${BROKER_PORT}
      targetPort: ${BROKER_PORT}
---
# The task pod: runs the poll loop and, per task, the coding CLI the relay
# built. No Secret, no service-account token, no credential in its
# environment.
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${TASK_NAME}
  namespace: ${NS}
  labels:
$(labels "    " relay-task)
spec:
  replicas: ${WORKERS}
  selector:
    matchLabels:
$(labels "      " relay-task)
  template:
    metadata:
      labels:
$(labels "        " relay-task)
    spec:
      terminationGracePeriodSeconds: ${TASK_GRACE_SECONDS}
YAML
if [[ -n "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
  printf '      runtimeClassName: %s\n' "$HIVE_K8S_RUNTIME_CLASS"
fi
k8s_iso_pod_security "      " "${HIVE_K8S_SERVICE_ACCOUNT:-}"
if [[ "$READONLY_ROOT" == "1" ]]; then
  printf '      volumes:\n'
  k8s_iso_volume_items "        "
fi
cat <<YAML
      containers:
        - name: task
          image: ${IMAGE}
          imagePullPolicy: Always
          command:
            - /bin/bash
            - ${IMAGE_BIN}/clanker-relay-task.sh
          envFrom:
            - configMapRef:
                name: ${TASK_NAME}-config
          resources:
            requests:
              memory: "${TASK_MEM_REQUEST}"
              cpu: "${TASK_CPU_REQUEST}"
            limits:
              memory: "${TASK_MEM_LIMIT}"
              cpu: "${TASK_CPU_LIMIT}"
YAML
k8s_iso_container_security "          " "$READONLY_ROOT"
if [[ "$READONLY_ROOT" == "1" ]]; then
  k8s_iso_volume_mounts "          "
fi

cat <<YAML
---
# The task pod's whole network: the broker's port and cluster DNS. Nothing
# inbound. It cannot open a connection to the hive, GitHub, the model
# endpoint or anything else; the broker is its only way out.
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: ${TASK_NAME}
  namespace: ${NS}
  labels:
$(labels "    " relay-task)
spec:
  podSelector:
    matchLabels:
$(labels "      " relay-task)
  policyTypes:
    - Ingress
    - Egress
  ingress: []
  egress:
    - to:
        - podSelector:
            matchLabels:
$(labels "              " relay-broker)
      ports:
        - protocol: TCP
          port: ${BROKER_PORT}
$(k8s_iso_dns_rule "    " "$DNS_NS")
---
# The broker pod's network: inbound from task pods only (the relay container
# talks to the broker over the pod's own loopback, which no policy touches);
# outbound to the hive, GitHub and the model endpoint. The broker picks its
# upstreams by configured NAME, so this address rule only has to keep the
# pod off the rest of the cluster.
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: ${BROKER_NAME}
  namespace: ${NS}
  labels:
$(labels "    " relay-broker)
spec:
  podSelector:
    matchLabels:
$(labels "      " relay-broker)
  policyTypes:
    - Ingress
    - Egress
  ingress:
    - from:
        - podSelector:
            matchLabels:
$(labels "              " relay-task)
      ports:
        - protocol: TCP
          port: ${BROKER_PORT}
  egress:
$(k8s_iso_dns_rule "    " "$DNS_NS")
$(k8s_iso_external_rule "    " "${HIVE_K8S_EGRESS_CIDRS:-}" "${BROKER_PORTS[@]}")
YAML

{
  echo "# Create the credential Secret once, from files, so no value is typed on a command line:"
  echo "#   kubectl -n ${NS} create secret generic ${SECRET} \\"
  echo "#     --from-file=registration-token=<file> --from-file=github-token=<file> --from-file=model-key=<file>"
  echo "# registration-token is what 'just contribute-setup' would write to contributor.env"
  echo "# (HIVE_REGISTRATION_TOKEN); github-token is the relay's personal GitHub token"
  echo "# (fork sync and the fallback credential for tasks the hub dispatches without a"
  echo "# minted one); model-key is the coding CLI's API key. Then:"
  echo "#   kubectl apply -f <the YAML above>"
  if [[ -z "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
    echo "# NOTE: HIVE_K8S_RUNTIME_CLASS is unset: the task pod is locked down but shares the node's kernel."
  fi
  if [[ -z "${HIVE_K8S_EGRESS_CIDRS:-}" ]]; then
    echo "# NOTE: HIVE_K8S_EGRESS_CIDRS is unset: the BROKER POD may reach public addresses on its"
    echo "#       ports and no private address. Set it when the hive or the model endpoint has a"
    echo "#       private address."
  fi
  echo "# The task pod's backend must take its model endpoint from the environment"
  echo "# (ANTHROPIC_BASE_URL / OPENAI_BASE_URL): a backend that cannot is not supported"
  echo "# in this mode. NetworkPolicy is enforced only by a network plugin that implements it."
} >&2
