#!/usr/bin/env bash
# clanker-brokered-k8s.sh - print Kubernetes manifests for a reviewer or
# scanner ClankeR whose credentials live OUTSIDE the pod that runs
# model-written code.
#
# Opt-in. Nothing else in the repository calls this, and no existing worker
# changes. Design, threat model and limits: src/docs/clanker-isolation.md.
#
# Two pods, because two containers of one pod share a network namespace and
# a NetworkPolicy applies to the pod as a whole:
#
#   broker pod   runs bin/clanker-broker.js and nothing else. It mounts the
#                Secret with the hive token, the GitHub token and the model
#                key. It runs no model output.
#   task pod     runs the worker entry point (bin/reviewer-farm.sh, or
#                bin/scanner-worker.sh for the scanner role) and the coding
#                CLI. It references no Secret, mounts no service-account
#                token, and its NetworkPolicy allows exactly two
#                destinations: the broker pod's port and cluster DNS.
#
# The Secret itself is NOT generated: no credential passes through this
# script. Create it once (the command is printed on stderr) with the keys
# hive-token, github-token and model-key. For the scanner role the
# github-token needs write access to the listed repositories' branches under
# the push prefix; for the reviewer read access is enough.
#
# Usage:
#   clanker-brokered-k8s.sh [namespace]  >manifests.yaml
#
# Configuration (environment):
#   HIVE_URL                  hive base URL the broker calls (required)
#   HIVE_BROKER_MODEL_URL     model endpoint base, what precedes /v1/... (required)
#   HIVE_BROKER_REPOS         owner/name[,owner/*...] the worker may read and
#                             work on (required)
#   HIVE_BROKERED_ROLE        reviewer (default) or scanner. The scanner's
#                             broker also lets the task push to
#                             refs/heads/<prefix>/... and open a pull request
#                             from such a branch; the scanner task takes
#                             issue-source lane items only
#   HIVE_BROKERED_PUSH_PREFIX scanner only: the branch prefix the worker owns
#                             (default clanker)
#   HIVE_BROKER_MODEL_AUTH    bearer (default), x-api-key or both
#   HIVE_BROKERED_SECRET      name of the existing Secret
#                             (default clanker-broker-credentials)
#   HIVE_BROKERED_IMAGE       image for both pods
#                             (default ghcr.io/hivecommons/hive-contributor:v6-latest)
#   HIVE_BROKERED_WORKERS     task replicas (default 1)
#   HIVE_BROKERED_MODEL       model name handed to the coding CLI (optional)
#   HIVE_BROKERED_AGENT_CMD   the task's agent command override (optional:
#                             HIVE_REVIEWER_FARM_AGENT_CMD for the reviewer,
#                             HIVE_SCANNER_AGENT_CMD for the scanner)
#   HIVE_K8S_RUNTIME_CLASS    RuntimeClass for the TASK pod (e.g. gvisor, kata-qemu)
#   HIVE_K8S_EGRESS_CIDRS     CIDR blocks the BROKER may reach (default: public
#                             addresses only)
#   HIVE_K8S_DNS_NAMESPACE    namespace of cluster DNS (default kube-system)
#   HIVE_K8S_READONLY_ROOT    1 (default) or 0 for the task pod's root filesystem
set -euo pipefail

BIN_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=bin/lib/k8s-isolation.sh
source "$BIN_DIR/lib/k8s-isolation.sh"

readonly DEFAULT_NAMESPACE="hive-clanker"
readonly DEFAULT_SECRET="clanker-broker-credentials"
readonly DEFAULT_IMAGE="ghcr.io/hivecommons/hive-contributor:v6-latest"
readonly BROKER_NAME="clanker-broker"
readonly DEFAULT_ROLE="reviewer"
readonly DEFAULT_PUSH_PREFIX="clanker"
readonly BROKER_PORT=8377
readonly CREDENTIAL_DIR="/var/run/clanker-broker"
# Where src/Dockerfile.contributor puts the scripts and the worker policies.
readonly IMAGE_BIN="/usr/local/bin"
readonly IMAGE_REVIEWER_POLICY="/usr/local/share/hive/policies/reviewer-queue.md"
readonly IMAGE_SCANNER_POLICY="/usr/local/share/hive/policies/scanner.md"
# The broker forwards bytes; the task runs a coding CLI and a checkout.
readonly BROKER_CPU_REQUEST="50m"
readonly BROKER_CPU_LIMIT="500m"
readonly BROKER_MEM_REQUEST="64Mi"
readonly BROKER_MEM_LIMIT="256Mi"
readonly TASK_CPU_REQUEST="500m"
readonly TASK_CPU_LIMIT="2"
readonly TASK_MEM_REQUEST="1Gi"
readonly TASK_MEM_LIMIT="4Gi"
# Long enough for the farm to release its claim and sign off.
readonly TASK_GRACE_SECONDS=60
readonly MAX_WORKERS=50

die() { echo "clanker-brokered-k8s: $*" >&2; exit 1; }

# valid_push_prefix VALUE - one to three branch-name segments, no "." or ".."
# (the same shape bin/clanker-broker.js accepts as HIVE_BROKER_PUSH_PREFIX).
valid_push_prefix() {
  local prefix="$1" seg
  [[ "$prefix" =~ ^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+){0,2}$ ]] || return 1
  local IFS='/'
  for seg in $prefix; do
    [[ "$seg" == "." || "$seg" == ".." ]] && return 1
  done
  return 0
}

NS="${1:-$DEFAULT_NAMESPACE}"
SECRET="${HIVE_BROKERED_SECRET:-$DEFAULT_SECRET}"
IMAGE="${HIVE_BROKERED_IMAGE:-$DEFAULT_IMAGE}"
WORKERS="${HIVE_BROKERED_WORKERS:-1}"
MODEL_AUTH="${HIVE_BROKER_MODEL_AUTH:-bearer}"
DNS_NS="${HIVE_K8S_DNS_NAMESPACE:-$K8S_ISO_DEFAULT_DNS_NAMESPACE}"
READONLY_ROOT="${HIVE_K8S_READONLY_ROOT:-1}"
HIVE_BASE="${HIVE_URL:-}"
HIVE_BASE="${HIVE_BASE%/}"
MODEL_BASE="${HIVE_BROKER_MODEL_URL:-}"
MODEL_BASE="${MODEL_BASE%/}"
REPOS="${HIVE_BROKER_REPOS:-}"
ROLE="${HIVE_BROKERED_ROLE:-$DEFAULT_ROLE}"
PUSH_PREFIX="${HIVE_BROKERED_PUSH_PREFIX:-$DEFAULT_PUSH_PREFIX}"
readonly TASK_NAME="clanker-${ROLE}-task"

# Every value below lands in YAML. Each is checked against the narrow shape
# it must have, so nothing needs quoting tricks and nothing can inject a key.
k8s_iso_valid_name "$NS" || die "namespace '$NS' is not a valid name"
k8s_iso_valid_name "$SECRET" || die "HIVE_BROKERED_SECRET '$SECRET' is not a valid Secret name"
k8s_iso_valid_name "$DNS_NS" || die "HIVE_K8S_DNS_NAMESPACE '$DNS_NS' is not a valid namespace name"
[[ "$IMAGE" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]] || die "HIVE_BROKERED_IMAGE is not an image reference"
[[ "$WORKERS" =~ ^[1-9][0-9]*$ ]] && (( WORKERS <= MAX_WORKERS )) || die "HIVE_BROKERED_WORKERS must be 1..$MAX_WORKERS"
[[ "$READONLY_ROOT" == "1" || "$READONLY_ROOT" == "0" ]] || die "HIVE_K8S_READONLY_ROOT must be 1 or 0"
case "$MODEL_AUTH" in bearer|x-api-key|both) ;; *) die "HIVE_BROKER_MODEL_AUTH must be bearer, x-api-key or both" ;; esac
case "$ROLE" in reviewer|scanner) ;; *) die "HIVE_BROKERED_ROLE must be reviewer or scanner" ;; esac
if [[ "$ROLE" != "scanner" && -n "${HIVE_BROKERED_PUSH_PREFIX:-}" ]]; then
  die "HIVE_BROKERED_PUSH_PREFIX applies to the scanner role only (the reviewer never writes to GitHub)"
fi
if [[ "$ROLE" == "scanner" ]]; then
  valid_push_prefix "$PUSH_PREFIX" || die "HIVE_BROKERED_PUSH_PREFIX '$PUSH_PREFIX' is not one to three branch-name segments (for example clanker or clanker/worker)"
fi
readonly URL_RE='^https?://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~/-]*)?$'
[[ "$HIVE_BASE" =~ $URL_RE ]] || die "HIVE_URL is required: the hive base URL (http or https, no credentials, no query)"
[[ "$MODEL_BASE" =~ $URL_RE ]] || die "HIVE_BROKER_MODEL_URL is required: the model endpoint base (http or https, no credentials, no query)"
[[ "$REPOS" =~ ^[A-Za-z0-9_.-]+/([A-Za-z0-9_.-]+|\*)(,[A-Za-z0-9_.-]+/([A-Za-z0-9_.-]+|\*))*$ ]] ||
  die "HIVE_BROKER_REPOS is required: owner/name[,owner/*...] (the repositories this worker may read and review)"
if [[ -n "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
  k8s_iso_valid_name "$HIVE_K8S_RUNTIME_CLASS" || die "HIVE_K8S_RUNTIME_CLASS '$HIVE_K8S_RUNTIME_CLASS' is not a valid RuntimeClass name"
fi
k8s_iso_valid_cidrs "${HIVE_K8S_EGRESS_CIDRS:-}" || die "HIVE_K8S_EGRESS_CIDRS must be a comma-separated list of CIDR blocks"
MODEL_NAME="${HIVE_BROKERED_MODEL:-}"
[[ -z "$MODEL_NAME" || "$MODEL_NAME" =~ ^[A-Za-z0-9._:/@-]+$ ]] || die "HIVE_BROKERED_MODEL has characters a model name does not use"
AGENT_CMD="${HIVE_BROKERED_AGENT_CMD:-}"
[[ -z "$AGENT_CMD" || "$AGENT_CMD" =~ ^/[A-Za-z0-9._/-]+$ ]] || die "HIVE_BROKERED_AGENT_CMD must be an absolute path to an executable in the image (HIVE_REVIEWER_FARM_AGENT_CMD for the reviewer, HIVE_SCANNER_AGENT_CMD for the scanner)"

BROKER_URL="http://${BROKER_NAME}.${NS}.svc:${BROKER_PORT}"
BROKER_PORTS=()
while IFS= read -r port; do BROKER_PORTS+=("$port"); done < <(k8s_iso_ports "$HIVE_BASE" "$MODEL_BASE")

labels() { # labels IND COMPONENT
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
# Broker configuration. No credential is in here: the three credentials are
# files from the Secret "${SECRET}", mounted into the broker pod only.
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${BROKER_NAME}-config
  namespace: ${NS}
  labels:
$(labels "    " broker)
data:
  HIVE_BROKER_ROLE: "${ROLE}"
  HIVE_BROKER_LISTEN_PORT: "${BROKER_PORT}"
  HIVE_BROKER_REPOS: "${REPOS}"
  HIVE_BROKER_HIVE_URL: "${HIVE_BASE}"
  HIVE_BROKER_MODEL_URL: "${MODEL_BASE}"
  HIVE_BROKER_MODEL_AUTH: "${MODEL_AUTH}"
  HIVE_BROKER_HIVE_TOKEN_FILE: "${CREDENTIAL_DIR}/hive-token"
  HIVE_BROKER_GITHUB_TOKEN_FILE: "${CREDENTIAL_DIR}/github-token"
  HIVE_BROKER_MODEL_KEY_FILE: "${CREDENTIAL_DIR}/model-key"
YAML
if [[ "$ROLE" == "scanner" ]]; then
  printf '  HIVE_BROKER_PUSH_PREFIX: "%s"\n' "$PUSH_PREFIX"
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
$(labels "    " task)
data:
  HIVE_CLANKER_BROKER_URL: "${BROKER_URL}"
  HOME: "${K8S_ISO_HOME}"
YAML
if [[ "$ROLE" == "reviewer" ]]; then
  cat <<YAML
  HIVE_REVIEWER_FARM_CONFIG: "/dev/null"
  HIVE_REVIEWER_FARM_ROLE: "reviewer"
  # The farm must offer only the lane repos the broker will forward claims
  # for. Without this it walks the hive's whole reviewer lane, and a repo not
  # on HIVE_BROKER_REPOS turns every claim into a permanent 403 the farm
  # reads as hub unavailability (bin/lib/lane-claims.sh) - the worker retries
  # the same rows forever and never runs a turn. Same validated list, same
  # owner/* wildcard spelling the broker allowlist matches.
  HIVE_REVIEWER_FARM_REPOS: "${REPOS}"
  HIVE_REVIEWER_FARM_POLICY: "${IMAGE_REVIEWER_POLICY}"
YAML
else
  cat <<YAML
  HIVE_SCANNER_CONFIG: "/dev/null"
  # The same allowlist discipline as the reviewer farm: the worker must offer
  # only the lane repos the broker will forward claims for, or a repo not on
  # HIVE_BROKER_REPOS turns every claim into a permanent 403 the worker
  # retries forever. Same validated list; lane_rows matches the owner/*
  # wildcard spelling the broker allowlist matches.
  HIVE_SCANNER_REPOS: "${REPOS}"
  # Broker mode delivers issue work only: the write allowlist accepts nothing
  # but this worker's own branches, so rework, fix and adjudication items
  # (which push to an existing pull request's head) stay on the unbrokered
  # paths. scanner-worker.sh refuses to start on any other setting.
  HIVE_SCANNER_REST_SOURCES: "issues"
  HIVE_SCANNER_POLICY: "${IMAGE_SCANNER_POLICY}"
  # Informational (the broker enforces it): the branch prefix the agent is
  # told to push to and open pull requests from.
  HIVE_CLANKER_BROKER_PUSH_PREFIX: "${PUSH_PREFIX}"
YAML
fi
if [[ -n "$MODEL_NAME" ]]; then
  printf '  ANTHROPIC_MODEL: "%s"\n' "$MODEL_NAME"
fi
if [[ -n "$AGENT_CMD" ]]; then
  if [[ "$ROLE" == "reviewer" ]]; then
    printf '  HIVE_REVIEWER_FARM_AGENT_CMD: "%s"\n' "$AGENT_CMD"
  else
    printf '  HIVE_SCANNER_AGENT_CMD: "%s"\n' "$AGENT_CMD"
  fi
fi

cat <<YAML
---
# The broker: holds the credentials, runs no model output.
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${BROKER_NAME}
  namespace: ${NS}
  labels:
$(labels "    " broker)
spec:
  replicas: 1
  selector:
    matchLabels:
$(labels "      " broker)
  template:
    metadata:
      labels:
$(labels "        " broker)
    spec:
$(k8s_iso_pod_security "      ")
      volumes:
        - name: credentials
          secret:
            secretName: ${SECRET}
            defaultMode: 0440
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
$(k8s_iso_container_security "          " 1)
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
---
apiVersion: v1
kind: Service
metadata:
  name: ${BROKER_NAME}
  namespace: ${NS}
  labels:
$(labels "    " broker)
spec:
  selector:
$(labels "    " broker)
  ports:
    - name: broker
      port: ${BROKER_PORT}
      targetPort: ${BROKER_PORT}
---
# The task: runs the reviewer farm worker and the coding CLI. No Secret, no
# service-account token, no credential in its environment.
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${TASK_NAME}
  namespace: ${NS}
  labels:
$(labels "    " task)
spec:
  replicas: ${WORKERS}
  selector:
    matchLabels:
$(labels "      " task)
  template:
    metadata:
      labels:
$(labels "        " task)
    spec:
      terminationGracePeriodSeconds: ${TASK_GRACE_SECONDS}
YAML
if [[ -n "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
  printf '      runtimeClassName: %s\n' "$HIVE_K8S_RUNTIME_CLASS"
fi
k8s_iso_pod_security "      "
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
YAML
if [[ "$ROLE" == "reviewer" ]]; then
  cat <<YAML
            - /bin/bash
            - ${IMAGE_BIN}/reviewer-farm.sh
            - worker
            - "1"
YAML
else
  cat <<YAML
            - /bin/bash
            - ${IMAGE_BIN}/scanner-worker.sh
            - run
YAML
fi
cat <<YAML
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
$(labels "    " task)
spec:
  podSelector:
    matchLabels:
$(labels "      " task)
  policyTypes:
    - Ingress
    - Egress
  ingress: []
  egress:
    - to:
        - podSelector:
            matchLabels:
$(labels "              " broker)
      ports:
        - protocol: TCP
          port: ${BROKER_PORT}
$(k8s_iso_dns_rule "    " "$DNS_NS")
---
# The broker pod's network: inbound from task pods only; outbound to the
# hive, GitHub and the model endpoint. The broker picks its upstream by
# configured NAME, so this address rule only has to keep it off the cluster.
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: ${BROKER_NAME}
  namespace: ${NS}
  labels:
$(labels "    " broker)
spec:
  podSelector:
    matchLabels:
$(labels "      " broker)
  policyTypes:
    - Ingress
    - Egress
  ingress:
    - from:
        - podSelector:
            matchLabels:
$(labels "              " task)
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
  echo "#     --from-file=hive-token=<file> --from-file=github-token=<file> --from-file=model-key=<file>"
  echo "# Then: kubectl apply -f <the YAML above>"
  if [[ -z "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
    echo "# NOTE: HIVE_K8S_RUNTIME_CLASS is unset: the task pod is locked down but shares the node's kernel."
  fi
  if [[ -z "${HIVE_K8S_EGRESS_CIDRS:-}" ]]; then
    echo "# NOTE: HIVE_K8S_EGRESS_CIDRS is unset: the BROKER may reach public addresses on its ports and no"
    echo "#       private address. Set it when the hive or the model endpoint has a private address."
  fi
  echo "# NetworkPolicy is enforced only by a network plugin that implements it."
} >&2
