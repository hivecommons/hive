#!/usr/bin/env bash
# clanker-worker-k8s.sh - print ONE Kubernetes worker manifest for a Clanker
# role, parametrised by the role (hivecommons/hive#26319 step 8: "Publish one
# worker manifest template parametrised by role").
#
# The repository shipped deployment material for relays (just contribute-k8s)
# and for the autoscaler, but none for the workers themselves: every fleet
# wrote its own entrypoints. This generator is that missing template. The
# role is the only required parameter; the ROLE picks the turn adapter:
#
#   reviewer    the reviewer farm's own worker loop
#               (bin/reviewer-farm.sh worker <pod-name>): one PR per turn,
#               one verdict delivered through POST /api/contribute/
#               review-verdict, never a push.
#   <other>     the role-generic lane worker (bin/scanner-worker.sh run):
#               one item per turn from GET /api/contribute/role-work, claimed
#               through the lane ledger. ci-maintainer gets the CI fix-turn
#               contract and the adjudicator the adjudication contract from
#               the same loop; an issue role runs scanner turns.
#   producer    HIVE_CLANKER_WORKER_KIND=producer (an environment setting,
#               not a command-line flag) emits the one-shot producer turn
#               (bin/producer-entrypoint.sh) as a CronJob instead: no
#               lane, no claim, one bounded turn per run that files issues,
#               paced by the governor's cadence (the schedule is only a
#               polling tick).
#
# A pod runs no relay beside its worker, so EVERY role works the lane pull
# directly here. That is deliberately not the split bin/clanker-run.sh makes
# locally, where only the ci_queue and adjudication_queue roles run the lane
# worker and the issue roles go through a relay (just contribute-hive): a
# relay is a second pod this template would have to generate, and the lane
# worker already serves every role's turn.
#
# Both lane and farm pods run bin/clanker-worker-entrypoint.sh in front of
# the worker loop. It stages the agent turn's GitHub credential from the
# role's own token (the gh wrapper's HIVE_AGENT_TOKEN_CACHE, the git identity
# and a github.com-scoped credential helper) so a turn can push and open the
# PR its policy asks for - the lane/farm counterpart of what
# bin/producer-entrypoint.sh stages for a producer turn.
#
# What it prints (stdout, YAML documents; it never runs kubectl itself):
#
#   lane/farm    Namespace, ConfigMap <name>-config, Deployment <name>
#   producer     Namespace, ConfigMap <name>-config, ConfigMap
#                <name>-prompts (a placeholder to replace), CronJob <name>
#
# The Deployment is named clanker-<role> and labelled clanker-role: <role>,
# the names and labels src/deploy/clanker-autoscaler/ already expects, so
# the autoscaler can own the replica count of what this generator emits (it
# is then the ONE scaler: do not also point a KEDA ScaledObject or an HPA at
# these Deployments, #26122).
#
# No credential passes through this script. The Secret is NOT generated:
# create it once from files (the command is printed on stderr).
#   lane/farm   Secret clanker-secrets, keys scanner-token and reviewer-token
#               (the GitHub token of the login the workers run as; both keys
#               may hold the same value). Each pod projects ONLY its own
#               role's key from it (items: on the volume): the workers strip
#               their token env before launching the agent, but that does not
#               hide the other role's file from the same uid, so the other
#               key is never mounted at all.
#   producer    Secret clanker-producer-secrets, keys reviewer-token,
#               contributor.env and litellm.env (the files
#               bin/producer-entrypoint.sh copies from its secrets dir).
#
# Usage:
#   clanker-worker-k8s.sh <role> [namespace]  >manifests.yaml
#   HIVE_URL=https://hive.example.com bin/clanker-worker-k8s.sh scanner >scanner.yaml
#   HIVE_CLANKER_WORKER_REPLICAS=2 .../clanker-worker-k8s.sh reviewer >reviewer.yaml
#   HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_PRODUCER_REPOS=org/repo \
#     .../clanker-worker-k8s.sh quality >quality.yaml
#
# Configuration (environment):
#   HIVE_URL                     hive base URL (required)
#   HIVE_CLANKER_WORKER_KIND     lane (default) or producer
#   HIVE_CLANKER_WORKER_REPLICAS lane Deployment replicas (default 1; one
#                                worker holds one item at a time, so this is
#                                the fleet size, bounded by the grant's
#                                max_runners)
#   HIVE_CLANKER_WORKER_SCHEDULE producer CronJob schedule (default every 10
#                                minutes: a polling tick, the governor's
#                                cadence decides how often a turn really runs)
#   HIVE_CLANKER_WORKER_DISK_REQUEST, HIVE_CLANKER_WORKER_DISK_LIMIT
#                                node disk one pod asks for and may use, in
#                                whole Gi (default 8Gi and 15Gi; a producer
#                                2Gi and 8Gi). A pod over its limit is evicted
#   HIVE_CLANKER_WORKER_IMAGE    worker image (default the contributor image
#                                v6 channel: it ships reviewer-farm.sh,
#                                scanner-worker.sh, producer-entrypoint.sh,
#                                bin/lib/ and the policies the workers read)
#   HIVE_CLANKER_WORKER_SECRET   lane Secret name (default clanker-secrets)
#   HIVE_CLANKER_PRODUCER_SECRET producer Secret name (default
#                                clanker-producer-secrets)
#   HIVE_CLANKER_PRODUCER_REPOS  producer only, optional: the comma-separated
#                                owner/name repositories of the FALLBACK list
#                                for a hive that cannot be reached. The list
#                                a run rotates across comes from the hive
#                                itself (GET /api/contribute/role-repos,
#                                hivecommons/hive#28769); nothing needs to be
#                                set for a producer to cover every managed
#                                repository.
#
# Every value above (and the namespace argument) is checked against the
# narrow shape it must have before it lands in the YAML, the rule
# bin/clanker-brokered-k8s.sh set: a value that could inject a key into the
# manifest is refused, not emitted.
#
# The ConfigMap the workers envFrom is open for the operator's own
# NON-secret keys (AGENT_BACKEND, AGENT_MODEL, HIVE_CONTRIBUTOR_USERNAME -
# the login the token belongs to, which the entry wrapper turns into the git
# identity the agent commits as, ...) without touching this generator. A
# model API key is NOT a ConfigMap key: a ConfigMap value is plain text, so
# give the container an env[].valueFrom.secretKeyRef (or an envFrom
# secretRef) entry instead. An issue role's turn follows the role's own
# policy from /usr/local/share/hive/policies (scanner.md for the scanner,
# <role>.md or <role>-full.md for the others, all shipped in the image); a
# customised one can be mounted over that file.
set -euo pipefail

BIN_DIR="$(cd "$(dirname "$0")" && pwd)"
# k8s_iso_valid_name is the DNS-1123 shape check for the object names below
# (the same one bin/clanker-brokered-k8s.sh applies to its own names), and
# k8s_iso_pod_security emits the pod-level hardening block both pod specs
# share (no service-account token, no service environment variables,
# non-root, runtime seccomp) instead of each spelling it out inline.
# shellcheck source=bin/lib/k8s-isolation.sh
source "$BIN_DIR/lib/k8s-isolation.sh"

readonly DEFAULT_NAMESPACE="hive-clankers"
readonly DEFAULT_KIND="lane"
readonly DEFAULT_REPLICAS="1"
# Every 10 minutes: the schedule is a polling tick, not the turn rate.
readonly DEFAULT_SCHEDULE="*/10 * * * *"
# The contributor image's v6 channel tag, the same default the relay
# generator and Justfile recipes use. It ships every entry point this
# generator names (src/Dockerfile.contributor).
readonly DEFAULT_IMAGE="ghcr.io/hivecommons/hive-contributor:v6-latest"
readonly DEFAULT_SECRET="clanker-secrets"
readonly DEFAULT_PRODUCER_SECRET="clanker-producer-secrets"
# Where src/Dockerfile.contributor puts the scripts and the policies.
readonly IMAGE_BIN="/usr/local/bin"
readonly IMAGE_POLICY_DIR="/usr/local/share/hive/policies"
# The worker holds a hive claim and runs a coding CLI and a checkout.
readonly WORKER_CPU_REQUEST="500m"
readonly WORKER_CPU_LIMIT="2"
readonly WORKER_MEM_REQUEST="1Gi"
readonly WORKER_MEM_LIMIT="4Gi"
# Node disk: clones, build caches and the emptyDir. Without a request the
# scheduler packs pods onto a node until it evicts them. A producer turn reads
# a few shallow clones and then its pod is gone.
readonly DEFAULT_DISK_REQUEST="8Gi"
readonly DEFAULT_DISK_LIMIT="15Gi"
readonly DEFAULT_PRODUCER_DISK_REQUEST="2Gi"
readonly DEFAULT_PRODUCER_DISK_LIMIT="8Gi"
# Long enough for a worker to abort its turn, release its claim and sign off
# its presence row (the farm's own stop bound is 13s; the headroom covers a
# turn's agent child that must be killed first).
readonly WORKER_GRACE_SECONDS=60
# The producer turn's own deadline is 2400s; the job bound leaves room for
# the gates and the clone before the turn starts.
readonly PRODUCER_DEADLINE_SECONDS=3000
readonly MAX_REPLICAS=100

die() { echo "clanker-worker-k8s: $*" >&2; exit 1; }

ROLE="${1:-}"
[[ -n "$ROLE" ]] || die "a role is required (usage: clanker-worker-k8s.sh <role> [namespace])"
shift || true
NS="${1:-$DEFAULT_NAMESPACE}"
[[ $# -le 1 ]] || die "too many arguments (usage: clanker-worker-k8s.sh <role> [namespace])"

# Same role alphabet as bin/clanker-run.sh: the name lands in object names,
# labels and holder ids, so it cannot carry anything else.
if [[ ! "$ROLE" =~ ^[a-z0-9][a-z0-9-]{0,31}$ ]]; then
  die "invalid role $ROLE (lower-case letters, digits and dashes only)"
fi
# supervisor manages the fleet and is never runnable
# (hub.clanker_agent_roles_never_runnable).
[[ "$ROLE" == "supervisor" ]] && die "supervisor is never runnable as a Clanker role"

KIND="${HIVE_CLANKER_WORKER_KIND:-$DEFAULT_KIND}"
REPLICAS="${HIVE_CLANKER_WORKER_REPLICAS:-$DEFAULT_REPLICAS}"
SCHEDULE="${HIVE_CLANKER_WORKER_SCHEDULE:-$DEFAULT_SCHEDULE}"
IMAGE="${HIVE_CLANKER_WORKER_IMAGE:-$DEFAULT_IMAGE}"
SECRET="${HIVE_CLANKER_WORKER_SECRET:-$DEFAULT_SECRET}"
PRODUCER_SECRET="${HIVE_CLANKER_PRODUCER_SECRET:-$DEFAULT_PRODUCER_SECRET}"
PRODUCER_REPOS="${HIVE_CLANKER_PRODUCER_REPOS:-}"
DISK_REQUEST="$DEFAULT_DISK_REQUEST" DISK_LIMIT="$DEFAULT_DISK_LIMIT"
if [[ "$KIND" == "producer" ]]; then
  DISK_REQUEST="$DEFAULT_PRODUCER_DISK_REQUEST" DISK_LIMIT="$DEFAULT_PRODUCER_DISK_LIMIT"
fi
DISK_REQUEST="${HIVE_CLANKER_WORKER_DISK_REQUEST:-$DISK_REQUEST}"
DISK_LIMIT="${HIVE_CLANKER_WORKER_DISK_LIMIT:-$DISK_LIMIT}"
HIVE_BASE="${HIVE_URL:-}"
HIVE_BASE="${HIVE_BASE%/}"

# Every value below lands in the printed YAML. Each is checked against the
# narrow shape it must have, so nothing needs quoting tricks and nothing can
# inject a key - the same rule bin/clanker-brokered-k8s.sh applies to every
# value it interpolates.
readonly URL_RE='^https?://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~/-]*)?$'

case "$KIND" in
  lane|producer) ;;
  *) die "HIVE_CLANKER_WORKER_KIND must be lane or producer, not $KIND" ;;
esac
[[ "$HIVE_BASE" =~ $URL_RE ]] ||
  die "HIVE_URL is required: the hive base URL the workers call (http or https, no credentials, no query)"
# No leading zeros: bash's (( )) would read 010 as octal and Kubernetes'
# YAML 1.1 parser would silently turn a quoted-back 010 into 8, not 10.
[[ "$REPLICAS" =~ ^(0|[1-9][0-9]*)$ ]] || die "HIVE_CLANKER_WORKER_REPLICAS must be a number, not $REPLICAS"
(( REPLICAS <= MAX_REPLICAS )) || die "HIVE_CLANKER_WORKER_REPLICAS is capped at $MAX_REPLICAS"
# Whole Gi only, so the two can be compared here: Kubernetes refuses a request
# above its limit, and it does so for the pod and not for this script.
[[ "$DISK_REQUEST" =~ ^[1-9][0-9]{0,3}Gi$ ]] || die "HIVE_CLANKER_WORKER_DISK_REQUEST must be whole gibibytes such as 8Gi, not '$DISK_REQUEST'"
[[ "$DISK_LIMIT" =~ ^[1-9][0-9]{0,3}Gi$ ]] || die "HIVE_CLANKER_WORKER_DISK_LIMIT must be whole gibibytes such as 15Gi, not '$DISK_LIMIT'"
(( ${DISK_REQUEST%Gi} <= ${DISK_LIMIT%Gi} )) || die "the disk request $DISK_REQUEST is above the disk limit $DISK_LIMIT"
k8s_iso_valid_name "$NS" || die "namespace '$NS' is not a valid name"
[[ "$IMAGE" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]] ||
  die "HIVE_CLANKER_WORKER_IMAGE is not an image reference"
k8s_iso_valid_name "$SECRET" ||
  die "HIVE_CLANKER_WORKER_SECRET '$SECRET' is not a valid Secret name"
k8s_iso_valid_name "$PRODUCER_SECRET" ||
  die "HIVE_CLANKER_PRODUCER_SECRET '$PRODUCER_SECRET' is not a valid Secret name"
# Five cron fields (minutes hours day-of-month month day-of-week; the
# controller takes no macros and no time zone). The value lands inside a
# quoted YAML scalar, so the fields cannot carry anything else.
[[ "$SCHEDULE" =~ ^[0-9A-Za-z*,/?-]+( [0-9A-Za-z*,/?-]+){4}$ ]] ||
  die "HIVE_CLANKER_WORKER_SCHEDULE must be a five-field cron schedule, not '$SCHEDULE'"
if [[ "$KIND" == "producer" && -n "$PRODUCER_REPOS" ]]; then
  # Optional since hivecommons/hive#28769: the producer entry point takes its
  # repository list from the hive (GET /api/contribute/role-repos), and this
  # value is only the fallback for a hive that cannot be reached. Still
  # shape-checked when set, so a value that could inject a key into the
  # manifest is refused, not emitted.
  [[ "$PRODUCER_REPOS" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)*$ ]] ||
    die "HIVE_CLANKER_PRODUCER_REPOS must be comma-separated owner/name repositories, not '$PRODUCER_REPOS'"
fi

NAME="clanker-$ROLE"

# The role's own token key in the fleet Secret: the credentials volume below
# projects ONLY this key, so a lane or farm pod never mounts the other role's
# token (the env the workers strip before launching the agent does not hide
# files from the same uid).
if [[ "$ROLE" == "reviewer" ]]; then
  readonly ROLE_KEY="reviewer-token"
else
  readonly ROLE_KEY="scanner-token"
fi

labels() { # labels <indent> - the fleet's common label pair
  printf '%sapp: hive\n%sclanker-role: %s\n' "$1" "$1" "$ROLE"
}

emit_namespace() {
  cat <<YAML
---
apiVersion: v1
kind: Namespace
metadata:
  name: ${NS}
YAML
}

# ── Lane and farm workers ────────────────────────────────────────────────────

emit_lane_configmap() {
  cat <<YAML
---
# Worker configuration. No credential is in here: the GitHub token is a file
# from the Secret "${SECRET}" (this pod mounts only its own role's key), and
# the role's own settings are on the container. Add your own NON-secret keys
# (AGENT_BACKEND, AGENT_MODEL, HIVE_CONTRIBUTOR_USERNAME - the login the
# token belongs to, which becomes the git identity the agent commits as):
# the worker reads every key as an environment variable. A model API key is
# a secret: add an env[].valueFrom.secretKeyRef (or an envFrom secretRef)
# entry on the container instead - a ConfigMap value is plain text.
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${NAME}-config
  namespace: ${NS}
  labels:
$(labels "    ")
data:
  HIVE_URL: "${HIVE_BASE}"
YAML
  if [[ "$ROLE" == "reviewer" ]]; then
    printf '  # Optional: narrow the lane to owner/name or owner/* repositories.\n'
    printf '  # HIVE_REVIEWER_FARM_REPOS: "org/repo"\n'
  else
    printf '  # Optional: narrow the lane to owner/name or owner/* repositories.\n'
    printf '  # HIVE_SCANNER_REPOS: "org/repo"\n'
  fi
}

emit_lane_deployment() {
  cat <<YAML
---
# The ${ROLE} worker: one pod holds ONE item at a time, from the role's lane,
# claimed through the hive's role-work ledger and released when the turn
# ends. Scale with replicas or let the Clanker autoscaler own this count
# (src/deploy/clanker-autoscaler): then it is the ONE scaler for this
# Deployment - no KEDA ScaledObject, no HPA (#26122).
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${NAME}
  namespace: ${NS}
  labels:
$(labels "    ")
spec:
  replicas: ${REPLICAS}
  selector:
    matchLabels:
$(labels "      ")
  template:
    metadata:
      labels:
$(labels "        ")
    spec:
      # TERM must reach the worker so it aborts its turn, releases its claim
      # and signs off its presence row before the pod goes.
      terminationGracePeriodSeconds: ${WORKER_GRACE_SECONDS}
      # These pods need no Kubernetes API and no in-cluster service
      # discovery (the workers call the hive, the forges and the model
      # endpoints from outside the cluster): the same
      # pod-level hardening bin/clanker-brokered-k8s.sh applies (no
      # service-account token, no service environment variables, non-root,
      # the runtime's default seccomp - k8s_iso_pod_security,
      # bin/lib/k8s-isolation.sh). Its fsGroup matters because the Secret
      # volumes below are root-owned with defaultMode 0440: only that group
      # read lets the workers read their tokens.
$(k8s_iso_pod_security "      ")
      volumes:
        - name: credentials
          secret:
            secretName: ${SECRET}
            defaultMode: 0440
            # Only the role's own key is projected: the workers strip their
            # token env before launching the agent, but that does not hide
            # the other role's file from the same uid, so it is never
            # mounted at all.
            items:
              - key: ${ROLE_KEY}
                path: ${ROLE_KEY}
        - name: worker-state
          emptyDir: {}
      containers:
        - name: worker
          image: ${IMAGE}
          imagePullPolicy: Always
YAML
  if [[ "$ROLE" == "reviewer" ]]; then
    cat <<YAML
          # The reviewer farm's own worker loop, behind the entry wrapper
          # that stages the agent turn's GitHub credential (gh token cache,
          # git identity, git credential helper). The pod name is the worker
          # id, so logs, the local ledger and the hive's claim holder name
          # this pod.
          command:
            - /bin/sh
            - -c
            - exec ${IMAGE_BIN}/clanker-worker-entrypoint.sh ${IMAGE_BIN}/reviewer-farm.sh worker "\$POD_NAME"
          env:
            - name: POD_NAME
              valueFrom:
                fieldRef:
                  fieldPath: metadata.name
            - name: HIVE_REVIEWER_FARM_ROLE
              value: "reviewer"
            - name: HIVE_REVIEWER_TOKEN_FILE
              value: /var/run/clanker-secrets/reviewer-token
            - name: HIVE_REVIEWER_FARM_CONFIG
              value: /dev/null
            - name: HIVE_REVIEWER_FARM_STATE
              value: /var/run/clanker-worker/farm
            # One worker per pod, so any checkout left in /tmp after a turn
            # is that turn's and only fills the node's disk.
            - name: HIVE_REVIEWER_FARM_SWEEP_DIR
              value: /tmp
            - name: HIVE_REVIEWER_FARM_POLICY
              value: ${IMAGE_POLICY_DIR}/reviewer-queue.md
YAML
  else
    cat <<YAML
          # The role-generic lane worker, behind the entry wrapper that
          # stages the agent turn's GitHub credential (gh token cache, git
          # identity, git credential helper). ci-maintainer gets the CI
          # fix-turn contract, the adjudicator the adjudication contract, an
          # issue role a scanner turn - the role picks the adapter, the loop
          # is one.
          command:
            - /bin/bash
            - ${IMAGE_BIN}/clanker-worker-entrypoint.sh
            - ${IMAGE_BIN}/scanner-worker.sh
            - run
          env:
            - name: HIVE_SCANNER_ROLE
              value: "${ROLE}"
            - name: HIVE_SCANNER_WORKER_ID
              valueFrom:
                fieldRef:
                  fieldPath: metadata.name
            - name: HIVE_SCANNER_TOKEN_FILE
              value: /var/run/clanker-secrets/scanner-token
            - name: HIVE_SCANNER_CONFIG
              value: /dev/null
            - name: HIVE_SCANNER_WORKER_STATE
              value: /var/run/clanker-worker/state
            - name: HIVE_SCANNER_LEDGER
              value: /var/run/clanker-worker/ledger
            # The worker picks the role's own policy from this directory
            # (scanner.md, else <role>.md, else <role>-full.md); a role with
            # none takes no issue rows (hivecommons/hive#26319).
            - name: HIVE_SCANNER_POLICY_DIR
              value: ${IMAGE_POLICY_DIR}
YAML
    if [[ "$ROLE" == "scanner" ]]; then
      cat <<YAML
            # A pod runs no relay beside this worker, so every lane source is
            # served by this poll. The container is the boundary (the
            # contributor image's own marker), so the worker's default would
            # be every source too; the pin keeps that explicit for anyone
            # reading the manifest.
            - name: HIVE_SCANNER_REST_SOURCES
              value: "*"
YAML
    fi
  fi
  cat <<YAML
          envFrom:
            - configMapRef:
                name: ${NAME}-config
          resources:
            requests:
              memory: "${WORKER_MEM_REQUEST}"
              cpu: "${WORKER_CPU_REQUEST}"
              ephemeral-storage: "${DISK_REQUEST}"
            limits:
              memory: "${WORKER_MEM_LIMIT}"
              cpu: "${WORKER_CPU_LIMIT}"
              ephemeral-storage: "${DISK_LIMIT}"
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
          volumeMounts:
            - name: credentials
              mountPath: /var/run/clanker-secrets
              readOnly: true
            - name: worker-state
              mountPath: /var/run/clanker-worker
YAML
}

# ── Producer turns ───────────────────────────────────────────────────────────

emit_producer_configmap() {
  # The worker-side repository list is the FALLBACK only
  # (hivecommons/hive#28769): the entry point takes its repositories from the
  # hive, so the line is emitted only when an operator set one, and an unset
  # value does not become a configured empty list.
  local repos_line=""
  if [[ -n "$PRODUCER_REPOS" ]]; then
    repos_line="  HIVE_PRODUCER_REPOS: \"${PRODUCER_REPOS}\""
  fi
  cat <<YAML
---
# Producer configuration. No credential is in here: the gate token and the
# contributor and model settings are files from the Secret
# "${PRODUCER_SECRET}" (keys reviewer-token, contributor.env, litellm.env).
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${NAME}-config
  namespace: ${NS}
  labels:
$(labels "    ")
data:
  HIVE_URL: "${HIVE_BASE}"
  HIVE_PRODUCER_ROLE: "${ROLE}"
${repos_line}
  # The most issues one turn files. How OFTEN a turn runs is the governor's
  # cadence, not this and not the schedule.
  HIVE_PRODUCER_MAX_ISSUES: "2"
  # The entrypoint clones the hive repository itself for bin/agent-launch.sh.
  # CLANKER_REPO_REF: "v6"
YAML
}

emit_producer_prompts_configmap() {
  local shipped="$BIN_DIR/../src/deploy/clanker-producer/prompts/${ROLE}.md"
  cat <<YAML
---
# The role's producer prompt. A role with a file in
# src/deploy/clanker-producer/prompts/ gets that prompt; for any other role
# REPLACE the placeholder body with the role's own mandate. The entrypoint
# renders it with these substitutions:
#   @@ROLE@@ @@REPOS@@ @@REPO_OF_RUN@@ @@MAX_ISSUES@@ @@USERNAME@@ @@HIVE_URL@@
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${NAME}-prompts
  namespace: ${NS}
  labels:
$(labels "    ")
data:
  ${ROLE}.md: |
YAML
  if [[ -r "$shipped" ]]; then
    # Four spaces put the file inside the block scalar; blank lines stay blank.
    sed 's/^\(.\)/    \1/' "$shipped"
    return 0
  fi
  cat <<YAML
    # ${ROLE} producer prompt - REPLACE THIS PLACEHOLDER

    You are the hive ${ROLE} agent running one producer turn as a Clanker.

    Role: @@ROLE@@
    Repositories: @@REPOS@@
    Focus of this run: @@REPO_OF_RUN@@
    Issue cap: @@MAX_ISSUES@@
    Hive: @@HIVE_URL@@

    File at most @@MAX_ISSUES@@ new issues for work this hive should do, in
    the repositories above. End the turn with one FILED: owner/name#number
    line per issue filed, or FILED: none. When this template runs as a LANE
    WORKER turn (the Deployment this script emits for the role, whose cadence
    lane offers the turn), also write the outcome line the worker's prompt
    names to its Outcome file: "filed <owner/repo#n> ..." or "none" - that
    line is what the lane worker releases the turn's claim with.
YAML
}

emit_producer_cronjob() {
  cat <<YAML
---
# The ${ROLE} producer turn: one bounded agent turn per run that files
# issues with the contributor's own token. The schedule is only a polling
# tick: the entrypoint asks GET /api/contribute/producer-allowed before every
# turn, and the governor's cadence (and Drain mode) decide whether a turn
# runs at all, exactly as they pace the hive's own agent of this role.
apiVersion: batch/v1
kind: CronJob
metadata:
  name: ${NAME}
  namespace: ${NS}
  labels:
$(labels "    ")
spec:
  schedule: "${SCHEDULE}"
  # One turn of a role at a time; a slower tick never stacks runs.
  concurrencyPolicy: Forbid
  successfulJobsHistoryLimit: 1
  failedJobsHistoryLimit: 3
  jobTemplate:
    spec:
      activeDeadlineSeconds: ${PRODUCER_DEADLINE_SECONDS}
      template:
        metadata:
          labels:
$(labels "            ")
        spec:
          restartPolicy: Never
          # Same pod-level hardening as the lane pod (k8s_iso_pod_security,
          # bin/lib/k8s-isolation.sh): no service-account token, no service
          # environment variables, non-root, the runtime's default seccomp.
          # The fsGroup matters for the same reason: the Secret volume is
          # root-owned 0440, and that group read lets uid 1000 read the
          # token files.
$(k8s_iso_pod_security "          ")
          volumes:
            - name: credentials
              secret:
                secretName: ${PRODUCER_SECRET}
                defaultMode: 0440
            - name: prompts
              configMap:
                name: ${NAME}-prompts
            - name: work
              emptyDir: {}
          containers:
            - name: producer
              image: ${IMAGE}
              imagePullPolicy: Always
              command:
                - /bin/bash
                - ${IMAGE_BIN}/producer-entrypoint.sh
              envFrom:
                - configMapRef:
                    name: ${NAME}-config
              resources:
                requests:
                  memory: "${WORKER_MEM_REQUEST}"
                  cpu: "${WORKER_CPU_REQUEST}"
                  ephemeral-storage: "${DISK_REQUEST}"
                limits:
                  memory: "${WORKER_MEM_LIMIT}"
                  cpu: "${WORKER_CPU_LIMIT}"
                  ephemeral-storage: "${DISK_LIMIT}"
              securityContext:
                allowPrivilegeEscalation: false
                capabilities:
                  drop: ["ALL"]
              volumeMounts:
                - name: credentials
                  mountPath: /opt/clanker-secrets
                  readOnly: true
                - name: prompts
                  mountPath: /opt/clanker-prompts
                  readOnly: true
                - name: work
                  mountPath: /work
YAML
}

emit_namespace
if [[ "$KIND" == "producer" ]]; then
  emit_producer_configmap
  emit_producer_prompts_configmap
  emit_producer_cronjob
else
  emit_lane_configmap
  emit_lane_deployment
fi

# The Secret is the fleet's own and is not generated: no credential passes
# through this script. Create it once, from files, so no value is typed on a
# command line.
if [[ "$KIND" == "producer" ]]; then
  echo "# Create the producer Secret once, from files (bin/producer-entrypoint.sh copies them):" >&2
  echo "#   kubectl -n ${NS} create secret generic ${PRODUCER_SECRET} \\" >&2
  echo "#     --from-file=reviewer-token=<path>/reviewer-token \\" >&2
  echo "#     --from-file=contributor.env=<path>/contributor.env \\" >&2
  echo "#     --from-file=litellm.env=<path>/litellm.env" >&2
else
  echo "# Create the worker Secret once, from files:" >&2
  echo "#   kubectl -n ${NS} create secret generic ${SECRET} \\" >&2
  echo "#     --from-file=scanner-token=<path>/scanner-token \\" >&2
  echo "#     --from-file=reviewer-token=<path>/reviewer-token" >&2
  echo "# (each pod projects only its own role's key from it)" >&2
fi
echo "# Apply with: kubectl apply -f <file>" >&2
