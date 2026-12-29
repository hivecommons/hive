#!/usr/bin/env bash
# clanker-brokered-k8s.sh - print Kubernetes manifests for a reviewer (or,
# with HIVE_BROKERED_ROLE=scanner, a scanner) ClankeR whose credentials live
# OUTSIDE the pod that runs model-written code.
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
#   task pod     runs bin/reviewer-farm.sh (or bin/scanner-worker.sh) and the
#                coding CLI. It references
#                no Secret, mounts no service-account token, and its
#                NetworkPolicy allows exactly two destinations: the broker
#                pod's port and cluster DNS.
#
# The Secret itself is NOT generated: no credential passes through this
# script. Create it once (the command is printed on stderr) with the keys
# hive-token, github-token and model-key.
#
# Usage:
#   clanker-brokered-k8s.sh [namespace]  >manifests.yaml
#
# Configuration (environment):
#   HIVE_URL                  hive base URL the broker calls (required)
#   HIVE_BROKER_MODEL_URL     model endpoint base, what precedes /v1/... (required)
#   HIVE_BROKER_REPOS         owner/name[,owner/*...] the worker may read and
#                             review, or (scanner) claim from and push to
#                             (required)
#   HIVE_BROKERED_ROLE        reviewer (default) or scanner. A scanner's broker
#                             also lets it push to branches under the push
#                             prefix and open pull requests from them. Each
#                             role gets its own broker and task names, so both
#                             can share a namespace (and the Secret, when one
#                             GitHub token may do both).
#   HIVE_BROKER_PUSH_PREFIX   scanner only: the branch prefix the worker owns,
#                             ending in "/" (default clanker/)
#   HIVE_BROKERED_SCANNER_SOURCES  scanner only: HIVE_SCANNER_REST_SOURCES for
#                             the task (default *: the task pod runs no relay,
#                             so every lane source is served by this poll)
#   HIVE_BROKER_MODEL_AUTH    bearer (default), x-api-key or both
#   HIVE_BROKER_HTTPS_PROXY   http(s)://host:port of a CONNECT proxy the broker uses
#                             for its https upstreams (default: none). A proxy
#                             with a private address needs HIVE_K8S_EGRESS_CIDRS
#   HIVE_BROKERED_SECRET      name of the existing Secret
#                             (default clanker-broker-credentials)
#   HIVE_BROKERED_IMAGE       image for both pods
#                             (default ghcr.io/hivecommons/hive-contributor:v6-latest)
#   HIVE_BROKERED_WORKERS     task replicas (default 1)
#   HIVE_BROKERED_MODEL       model name handed to the coding CLI (optional)
#   HIVE_BROKERED_AGENT_CMD   HIVE_REVIEWER_FARM_AGENT_CMD (or HIVE_SCANNER_AGENT_CMD)
#                             for the task (optional)
#   HIVE_K8S_RUNTIME_CLASS    RuntimeClass for the TASK pod (e.g. gvisor, kata-qemu)
#   HIVE_K8S_SERVICE_ACCOUNT  existing ServiceAccount for both pods (default: the
#                             namespace's default). Needed where the uid is
#                             admitted per account, e.g. OpenShift
#   HIVE_K8S_EGRESS_CIDRS     CIDR blocks the BROKER may reach (default: public
#                             addresses only)
#   HIVE_K8S_EGRESS_FQDN_POLICY  unset (default), or `cilium`: also emit a
#                             CiliumNetworkPolicy that names the hive, model
#                             and GitHub hosts exactly, for clusters whose
#                             network plugin is Cilium. Mutually exclusive
#                             with HIVE_K8S_EGRESS_CIDRS
#   HIVE_K8S_DNS_NAMESPACE    namespace of cluster DNS (default kube-system)
#   HIVE_K8S_READONLY_ROOT    1 (default) or 0 for the task pod's root filesystem
set -euo pipefail

BIN_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=bin/lib/k8s-isolation.sh
source "$BIN_DIR/lib/k8s-isolation.sh"

readonly DEFAULT_NAMESPACE="hive-clanker"
readonly DEFAULT_SECRET="clanker-broker-credentials"
readonly DEFAULT_IMAGE="ghcr.io/hivecommons/hive-contributor:v6-latest"
readonly BROKER_PORT=8377
readonly CREDENTIAL_DIR="/var/run/clanker-broker"
# Where src/Dockerfile.contributor puts the scripts and the reviewer policy.
readonly IMAGE_BIN="/usr/local/bin"
readonly IMAGE_POLICY_DIR="/usr/local/share/hive/policies"
readonly DEFAULT_PUSH_PREFIX="clanker/"
readonly DEFAULT_SCANNER_SOURCES="*"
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
ROLE="${HIVE_BROKERED_ROLE:-reviewer}"
case "$ROLE" in
  reviewer)
    # The reviewer's names are the ones this generator always emitted.
    BROKER_NAME="clanker-broker"
    TASK_NAME="clanker-reviewer-task"
    BROKER_COMPONENT="broker"
    TASK_COMPONENT="task"
    TASK_WHAT="reviewer farm worker"
    ;;
  scanner)
    BROKER_NAME="clanker-scanner-broker"
    TASK_NAME="clanker-scanner-task"
    BROKER_COMPONENT="scanner-broker"
    TASK_COMPONENT="scanner-task"
    TASK_WHAT="scanner worker"
    ;;
  *) die "HIVE_BROKERED_ROLE must be reviewer or scanner" ;;
esac
PUSH_PREFIX=""
SCANNER_SOURCES=""
if [[ "$ROLE" == "scanner" ]]; then
  PUSH_PREFIX="${HIVE_BROKER_PUSH_PREFIX:-$DEFAULT_PUSH_PREFIX}"
  # The broker refuses a malformed prefix at start; refusing it here too
  # keeps a broken manifest from being applied at all. This generator cannot
  # call the broker's parser (it needs no node), so the rule is copied here;
  # bin/lib/clanker-broker.test.js checks the two accept the same prefixes.
  [[ "$PUSH_PREFIX" =~ ^([A-Za-z0-9_-][A-Za-z0-9._-]*/)+$ && "$PUSH_PREFIX" != *.lock/* ]] ||
    die "HIVE_BROKER_PUSH_PREFIX must be branch-name segments ending in / (for example clanker/)"
  SCANNER_SOURCES="${HIVE_BROKERED_SCANNER_SOURCES:-$DEFAULT_SCANNER_SOURCES}"
  [[ "$SCANNER_SOURCES" =~ ^[A-Za-z0-9_*]+(,[A-Za-z0-9_*]+)*$ ]] ||
    die "HIVE_BROKERED_SCANNER_SOURCES must be comma-separated lane source names or *"
elif [[ -n "${HIVE_BROKER_PUSH_PREFIX:-}" ]]; then
  die "HIVE_BROKER_PUSH_PREFIX applies to HIVE_BROKERED_ROLE=scanner only"
fi

# Every value below lands in YAML. Each is checked against the narrow shape
# it must have, so nothing needs quoting tricks and nothing can inject a key.
k8s_iso_valid_name "$NS" || die "namespace '$NS' is not a valid name"
k8s_iso_valid_name "$SECRET" || die "HIVE_BROKERED_SECRET '$SECRET' is not a valid Secret name"
k8s_iso_valid_name "$DNS_NS" || die "HIVE_K8S_DNS_NAMESPACE '$DNS_NS' is not a valid namespace name"
[[ "$IMAGE" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]] || die "HIVE_BROKERED_IMAGE is not an image reference"
[[ "$WORKERS" =~ ^[1-9][0-9]*$ ]] && (( WORKERS <= MAX_WORKERS )) || die "HIVE_BROKERED_WORKERS must be 1..$MAX_WORKERS"
[[ "$READONLY_ROOT" == "1" || "$READONLY_ROOT" == "0" ]] || die "HIVE_K8S_READONLY_ROOT must be 1 or 0"
case "$MODEL_AUTH" in bearer|x-api-key|both) ;; *) die "HIVE_BROKER_MODEL_AUTH must be bearer, x-api-key or both" ;; esac
k8s_iso_valid_url "$HIVE_BASE" || die "HIVE_URL is required: the hive base URL (http or https, no credentials, no query)"
k8s_iso_valid_url "$MODEL_BASE" || die "HIVE_BROKER_MODEL_URL is required: the model endpoint base (http or https, no credentials, no query)"
[[ "$REPOS" =~ ^[A-Za-z0-9_.-]+/([A-Za-z0-9_.-]+|\*)(,[A-Za-z0-9_.-]+/([A-Za-z0-9_.-]+|\*))*$ ]] ||
  die "HIVE_BROKER_REPOS is required: owner/name[,owner/*...] (the repositories this worker may read and review)"
if [[ -n "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
  k8s_iso_valid_name "$HIVE_K8S_RUNTIME_CLASS" || die "HIVE_K8S_RUNTIME_CLASS '$HIVE_K8S_RUNTIME_CLASS' is not a valid RuntimeClass name"
fi
if [[ -n "${HIVE_K8S_SERVICE_ACCOUNT:-}" ]]; then
  k8s_iso_valid_name "$HIVE_K8S_SERVICE_ACCOUNT" || die "HIVE_K8S_SERVICE_ACCOUNT '$HIVE_K8S_SERVICE_ACCOUNT' is not a valid ServiceAccount name"
fi
k8s_iso_valid_cidrs "${HIVE_K8S_EGRESS_CIDRS:-}" || die "HIVE_K8S_EGRESS_CIDRS must be a comma-separated list of CIDR blocks"
FQDN_POLICY="${HIVE_K8S_EGRESS_FQDN_POLICY:-}"
case "$FQDN_POLICY" in
  "") ;;
  "$K8S_ISO_FQDN_POLICY") ;;
  *) die "HIVE_K8S_EGRESS_FQDN_POLICY must be unset or '$K8S_ISO_FQDN_POLICY'" ;;
esac
if [[ -n "$FQDN_POLICY" && -n "${HIVE_K8S_EGRESS_CIDRS:-}" ]]; then
  die "HIVE_K8S_EGRESS_FQDN_POLICY and HIVE_K8S_EGRESS_CIDRS are mutually exclusive: name the hosts, or list their address blocks"
fi
PROXY_BASE="${HIVE_BROKER_HTTPS_PROXY:-}"
PROXY_BASE="${PROXY_BASE%/}"
if [[ -n "$PROXY_BASE" ]]; then
  k8s_iso_valid_url "$PROXY_BASE" || die "HIVE_BROKER_HTTPS_PROXY must be http(s)://host:port with no credentials"
  # The broker refuses a proxy path at start; refuse it before it is applied.
  [[ "${PROXY_BASE#*://}" != */* ]] || die "HIVE_BROKER_HTTPS_PROXY must not carry a path: use http(s)://host:port"
  [[ -z "$FQDN_POLICY" ]] || die "HIVE_BROKER_HTTPS_PROXY and HIVE_K8S_EGRESS_FQDN_POLICY are mutually exclusive: behind a proxy the broker connects to the proxy, not to the named hosts"
fi
FQDN_HOSTS=""
if [[ -n "$FQDN_POLICY" ]]; then
  # The broker's upstreams by NAME: the hive, the model endpoint, and the two
  # GitHub hosts the broker's defaults dial. An address literal or an
  # in-cluster name cannot be named by an FQDN rule.
  FQDN_HOSTS="$({ k8s_iso_url_host "$HIVE_BASE"; k8s_iso_url_host "$MODEL_BASE"; printf '%s\n' github.com api.github.com; } | sort -u | tr '\n' ',')"
  FQDN_HOSTS="${FQDN_HOSTS%,}"
  [[ -n "$FQDN_HOSTS" ]] || die "HIVE_K8S_EGRESS_FQDN_POLICY=$K8S_ISO_FQDN_POLICY needs a hive and model host to name"
  FQDN_ENTRY=""
  for FQDN_ENTRY in ${FQDN_HOSTS//,/ }; do
    k8s_iso_valid_host "$FQDN_ENTRY" || die "HIVE_K8S_EGRESS_FQDN_POLICY=$K8S_ISO_FQDN_POLICY cannot name '$FQDN_ENTRY': an FQDN rule needs a dotted DNS name of a destination outside the cluster; use HIVE_K8S_EGRESS_CIDRS for an address or in-cluster destination"
  done
fi
MODEL_NAME="${HIVE_BROKERED_MODEL:-}"
[[ -z "$MODEL_NAME" || "$MODEL_NAME" =~ ^[A-Za-z0-9._:/@-]+$ ]] || die "HIVE_BROKERED_MODEL has characters a model name does not use"
AGENT_CMD="${HIVE_BROKERED_AGENT_CMD:-}"
[[ -z "$AGENT_CMD" || "$AGENT_CMD" =~ ^/[A-Za-z0-9._/-]+$ ]] || die "HIVE_BROKERED_AGENT_CMD must be an absolute path to an executable in the image"

BROKER_URL="http://${BROKER_NAME}.${NS}.svc:${BROKER_PORT}"
BROKER_PORTS=()
while IFS= read -r port; do BROKER_PORTS+=("$port"); done < <(k8s_iso_ports "$HIVE_BASE" "$MODEL_BASE" "$PROXY_BASE")

labels() { # labels IND broker|task
  local component="$BROKER_COMPONENT"
  [[ "$2" == "task" ]] && component="$TASK_COMPONENT"
  printf '%sapp.kubernetes.io/name: hive-clanker\n' "$1"
  printf '%sapp.kubernetes.io/component: %s\n' "$1" "$component"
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
if [[ -n "$PROXY_BASE" ]]; then
  printf '  HIVE_BROKER_HTTPS_PROXY: "%s"\n' "$PROXY_BASE"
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
  # The default agent command runs with no tool prompts: this pod, which has
  # no credential and no route but the broker, is the boundary. The worker
  # honors this only after the egress probe has passed in the pod.
  HIVE_CLANKER_AGENT_FULL_ACCESS: "1"
  HOME: "${K8S_ISO_HOME}"
YAML
if [[ "$ROLE" == "scanner" ]]; then
  cat <<YAML
  HIVE_SCANNER_CONFIG: "/dev/null"
  HIVE_SCANNER_ROLE: "scanner"
  # Same reason as the reviewer's farm allowlist: a claim for a repo the
  # broker does not list is refused, so the worker must not offer one.
  HIVE_SCANNER_REPOS: "${REPOS}"
  HIVE_SCANNER_REST_SOURCES: "${SCANNER_SOURCES}"
  HIVE_SCANNER_POLICY: "${IMAGE_POLICY_DIR}/scanner.md"
  # A hint for the agent's branch name; the broker enforces its own copy.
  HIVE_CLANKER_PUSH_PREFIX: "${PUSH_PREFIX}"
YAML
else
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
  HIVE_REVIEWER_FARM_POLICY: "${IMAGE_POLICY_DIR}/reviewer-queue.md"
YAML
fi
if [[ -n "$MODEL_NAME" ]]; then
  printf '  ANTHROPIC_MODEL: "%s"\n' "$MODEL_NAME"
fi
if [[ -n "$AGENT_CMD" ]]; then
  if [[ "$ROLE" == "scanner" ]]; then
    printf '  HIVE_SCANNER_AGENT_CMD: "%s"\n' "$AGENT_CMD"
  else
    printf '  HIVE_REVIEWER_FARM_AGENT_CMD: "%s"\n' "$AGENT_CMD"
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
$(k8s_iso_pod_security "      " "${HIVE_K8S_SERVICE_ACCOUNT:-}")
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
# The task: runs the ${TASK_WHAT} and the coding CLI. No Secret, no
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
YAML
if [[ "$ROLE" == "scanner" ]]; then
  printf '            - %s/scanner-worker.sh\n            - run\n' "$IMAGE_BIN"
else
  printf '            - %s/reviewer-farm.sh\n            - worker\n            - "1"\n' "$IMAGE_BIN"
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
YAML
if [[ -n "$FQDN_POLICY" ]]; then
  # The host-name policy carries the broker's destinations; the standard
  # policy above keeps DNS and carries no address rule, so nothing broader
  # than the named hosts is allowed anywhere.
  FQDN_PORTS="$(printf '%s,' "${BROKER_PORTS[@]}")"
  k8s_iso_cilium_policy "" "$NS" "${BROKER_NAME}-fqdn" "hive-clanker" "broker" "$DNS_NS" "$FQDN_HOSTS" "${FQDN_PORTS%,}"
else
  k8s_iso_external_rule "    " "${HIVE_K8S_EGRESS_CIDRS:-}" "${BROKER_PORTS[@]}"
fi

{
  echo "# Create the credential Secret once, from files, so no value is typed on a command line:"
  echo "#   kubectl -n ${NS} create secret generic ${SECRET} \\"
  echo "#     --from-file=hive-token=<file> --from-file=github-token=<file> --from-file=model-key=<file>"
  if [[ "$ROLE" == "scanner" ]]; then
    echo "# The scanner's github-token needs contents and pull-request write on the listed repositories;"
    echo "#   the broker lets it push only to branches under ${PUSH_PREFIX} and open pull requests from them."
  fi
  echo "# Then: kubectl apply -f <the YAML above>"
  if [[ -z "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
    echo "# NOTE: HIVE_K8S_RUNTIME_CLASS is unset: the task pod is locked down but shares the node's kernel."
  fi
  if [[ -n "$FQDN_POLICY" ]]; then
    echo "# NOTE: HIVE_K8S_EGRESS_FQDN_POLICY=$K8S_ISO_FQDN_POLICY: the broker's external destinations are named"
    echo "#       exactly (${FQDN_HOSTS//,/ }) in a CiliumNetworkPolicy, and the standard NetworkPolicy carries no"
    echo "#       address rule. This is enforced only where Cilium is the network plugin; anywhere else the"
    echo "#       broker's egress fails closed. Its DNS selector assumes the k8s-app=kube-dns label."
  elif [[ -z "${HIVE_K8S_EGRESS_CIDRS:-}" ]]; then
    echo "# NOTE: HIVE_K8S_EGRESS_CIDRS is unset: the BROKER may reach public addresses on its ports and no"
    echo "#       private address. Set it when the hive or the model endpoint has a private address."
  fi
  echo "# NetworkPolicy is enforced only by a network plugin that implements it."
} >&2
