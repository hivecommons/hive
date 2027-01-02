#!/bin/bash
# reviewer-farm.sh — run N background lane workers on an operator's laptop.
#
# Each worker runs in its own detached tmux session, which is the same survival
# mechanism the repo's agent supervisor uses: closing the terminal does not
# stop it. A worker loop re-checks the hive authorization gate on every cycle,
# reads its role-work lane from the hive (the claimable items only, not the
# ranked review queue) — the reviewer lane for the default reviewer role, the
# scanner lane for HIVE_REVIEWER_FARM_ROLE=scanner — atomically claims one
# item, and runs one turn for it.
#
# A scanner turn reports its own result on release, not only "completed":
# for a pull request with nothing left to push the agent writes ONE line to
# the per-worker outcome file the prompt names (`superseded <owner/repo>#<n>`
# or `no_work_needed <why>`, the same words bin/scanner-worker.sh reports),
# and the release carries it. The hub verifies a superseded report against
# the forge and withholds a nothing-to-push head from the fix lanes
# (clanker_lane_no_work.go), so the row is not re-offered — to another worker
# or to this one on its next poll — for another full turn over work already
# judged done.
#
# The claim is TWO locks, and the hive's is the authority across machines:
# the local mkdir ledger serializes the workers on this machine, then the
# hive's serialised role-work claim (POST /api/contribute/role-work/claim,
# with this worker's instance id) serializes the whole fleet. Without the hub
# claim, N machines each read the same ranked queue, each pick the same
# top-ranked PR and each run the full turn, and the hive refuses the
# duplicates only when the verdicts arrive (measured live: 14 workers on one
# PR while other PRs sat unreviewed). A 409 from the hub means another
# machine's worker owns the PR: the worker releases its local claim and takes
# the next row. A claim the hive did not confirm (unreachable, 5xx, any answer
# that is not a held claim) FAILS CLOSED: no turn runs, the local claim is
# released and the worker retries after a backoff (hivecommons/hive#25963).
# Two logged exceptions run on the local ledger alone: an older hive that
# ignores the worker instance, and the single-machine opt-in
# HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1 — the reviewer role's only, never
# the scanner role's, whose result lands on the forge where nothing refuses a
# duplicate.
#
# The hub claim is a full lifecycle, not just an acquisition. The renewer
# keeps it fresh at a third of the TTL the hive granted for as long as THIS
# worker lives (it stops itself within one tick when its worker is killed,
# so an orphan cannot hold a PR forever); a worker that dies mid-turn stops
# renewing, the claim lapses with the hub's claim TTL, and another machine's
# worker takes the PR over immediately, no operator action. The worker
# exports HIVE_LANE_CLAIM_INSTANCE so hive-review-verdict.sh names the same
# instance with the verdict: a STALE holder whose PR was taken over gets its
# late verdict refused (409 stale holder) instead of racing the new holder.
#
# Authorization (default deny): the hive must explicitly grant the caller the
# requested role. A contributor who is trusted for ordinary relay work, or a
# role that merely appears in hub.contribute_delegatable_roles, is not enough.
# The worker calls GET /api/contribute/role-trust before every cycle and refuses
# to start (or to continue) when the answer is not allowed:true. A grant removed
# in the dashboard therefore stops new work on the next cycle, with no hive
# restart and no farm restart.
#
# Usage:
#   reviewer-farm.sh start [--workers N] [--role reviewer|scanner]
#   reviewer-farm.sh status
#   reviewer-farm.sh stop
#   reviewer-farm.sh gate [--role reviewer|scanner]
#   reviewer-farm.sh worker <id> [--once]
#
# Configuration (sourced in order, later wins):
#   $HIVE_REVIEWER_FARM_CONFIG (default ~/.config/hive/reviewer-farm.env)
#   environment
#
#   HIVE_URL                        hive base URL (default http://127.0.0.1:8080)
#   HIVE_REVIEWER_TOKEN             GitHub token used for the gate and queue reads
#   HIVE_REVIEWER_TOKEN_FILE        file holding that token (default ~/.config/hive/reviewer-token)
#   HIVE_REVIEW_TURN_TOKEN_FILE     optional file holding a READ-ONLY GitHub
#                                   token of the same login, for the reviewer
#                                   agent's gh, git and hive commands. Unset,
#                                   a reviewer turn reads and delivers through
#                                   a read-only broker the worker runs on
#                                   loopback, and is never told where the
#                                   worker's token is
#                                   (bin/lib/review-turn-env.sh)
#   HIVE_REVIEWER_FARM_WORKERS      number of workers (default 5)
#   HIVE_REVIEWER_FARM_ROLE         reviewer (default) or scanner; `start`
#                                   embeds the resolved role in every worker
#                                   it spawns, so `start --role scanner` and
#                                   this variable are equivalent entry points.
#                                   A role whose lane the hive reports as
#                                   adjudication_queue (adjudicator), ci_queue
#                                   (ci-maintainer) or cadence (strategist,
#                                   dedupe) is handed to scanner-worker.sh,
#                                   which runs that lane's own turn contract (a
#                                   verdict, a CI fix, or one cadence turn).
#   HIVE_REVIEWER_FARM_REPOS        optional comma-separated allowlist of repos
#                                   (owner/name or owner/*). The farm's
#                                   repository coverage itself comes from the
#                                   hive (hivecommons/hive#28769,
#                                   resolve_lane_repos): this list may only
#                                   NARROW the hive's managed repositories —
#                                   a brokered farm's list is the read
#                                   boundary the credential broker enforces —
#                                   and the narrowing is named in the log,
#                                   never silent. Empty (default) means every
#                                   repo the hive serves, and the whole list
#                                   is only the fallback for a hive that
#                                   cannot be reached (or one too old to
#                                   serve the route), where it again means
#                                   every repo in the queue.
#   HIVE_REVIEWER_FARM_STATE        state directory
#   HIVE_REVIEWER_FARM_POLL_SEC     idle poll interval seconds (default 60):
#                                   the wait after a pass that took nothing or
#                                   whose turn failed; a delivered turn reads
#                                   the lane again at once. When the hive
#                                   shares reviews round-robin and this is not
#                                   shorter than its turn bound, the hive's
#                                   rotation.retry_after_s is used instead
#   HIVE_REVIEWER_FARM_CLAIM_TTL    local claim expiry seconds (default 1800)
#   HIVE_REVIEWER_FARM_INSTANCE_HOST machine name folded into the hub claim's
#                                   instance id (default: $HOSTNAME / hostname).
#                                   Worker ids repeat across machines, so the
#                                   machine name is what makes one worker's
#                                   hub claim unique across the fleet.
#   HIVE_REVIEWER_FARM_AGENT_CMD    executable that receives the review prompt as $1.
#                                   Default: agent-launch.sh --exec claude -p
#   HIVE_REVIEW_MODEL               model name recorded and shown with every review
#                                   this farm delivers. Default: ANTHROPIC_MODEL
#                                   when the default claude launch runs a full
#                                   model id, else none (recorded as unknown).
#                                   It does not choose the model.
#   HIVE_CLANKER_BROKER_URL         opt-in credential broker mode: the base URL
#                                   of bin/clanker-broker.js (http://host:port).
#                                   The worker then holds no token (the token
#                                   settings above must be absent), every hive
#                                   call goes through the broker, and the agent
#                                   is pointed at it for model and GitHub reads.
#                                   See src/docs/clanker-isolation.md.
#   HIVE_REVIEWER_FARM_FANOUT       1 makes each worker fan out one read-only
#                                   sub-agent per configured perspective and
#                                   submit the collected array once (default 0:
#                                   one agent turn reviews every perspective
#                                   serially, exactly as before)
#   HIVE_REVIEWER_FARM_SWEEP_DIR    a directory, for example /tmp, that is
#                                   cleared of leftover git checkouts after
#                                   each turn. For a container with ONE worker
#                                   and nothing else that keeps a checkout
#                                   there. Empty (default) clears nothing but
#                                   the turn's own scratch directory.
#   HIVE_REVIEWER_FARM_SOURCES      optional comma-separated allowlist of lane
#                                   `source` values (issue_lane, fix_ci,
#                                   fix_review, rework_author_owned,
#                                   review_queue). Empty (default) or `*`
#                                   means every source.
#   HIVE_REVIEWER_FARM_SOURCES_EXCLUDE  optional comma-separated denylist of
#                                   lane `source` values; it wins over the
#                                   allowlist. Empty (default) drops nothing.
#   HIVE_REVIEWER_FARM_PREFER_SOURCES   optional comma-separated lane `source`
#                                   values, in priority order: their rows are
#                                   tried before every other row, and nothing
#                                   is dropped. Empty (default) keeps the
#                                   hive's order.
#
# The token is sent to curl through --config on stdin, never on the command
# line, and is unset for the reviewer agent process. Nothing in this script
# writes it to a log. A reviewer agent also gets no gh, git or SSH login of the
# worker's; a scanner agent keeps them, because it pushes.
#
# Test seams (do not set in production): HIVE_REVIEWER_FARM_GATE_FILE,
# HIVE_REVIEWER_FARM_QUEUE_FILE and HIVE_REVIEWER_FARM_ROLE_REPOS_FILE make
# the gate, the queue and the hive's repository-list answer come from local
# JSON files instead of the hive.
set -euo pipefail

SELF="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
BIN_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT_DIR="$(cd "$BIN_DIR/.." && pwd)"

# The lane-claim client every Clanker entrypoint shares: the claim/renew/
# release mechanics against the hive's role-work registry, with the worker
# instance keyed into the holder. Mechanics only — this farm owns the policy
# (fall back to the local ledger when the hub claim cannot be relied on).
# shellcheck source=bin/lib/lane-claims.sh
source "$ROOT_DIR/bin/lib/lane-claims.sh"

# The agent's own commit attribution (hivecommons/hive#26730). Claude
# Code gets the keys that turn its commit trailer and pull request footer off
# on its command line, because a local worker's settings file is not the
# hive's to write: agent_attribution_args fills AGENT_ATTRIBUTION_ARGS with
# them for a claude binary. It leaves them out for any other binary, and when
# HIVE_AGENT_STRIP_AI_COAUTHORS is off (hivecommons/hive#28004).
# shellcheck source=bin/lib/git-identity.sh
source "$ROOT_DIR/bin/lib/git-identity.sh"
AGENT_ATTRIBUTION_ARGS=()
agent_attribution_args() {
  AGENT_ATTRIBUTION_ARGS=()
  [[ "$(basename "$1")" == "claude" ]] || return 0
  strip_ai_coauthors_enabled || return 0
  AGENT_ATTRIBUTION_ARGS=(--settings "$HIVE_CLAUDE_NO_ATTRIBUTION_SETTINGS")
}

# A reviewer turn's GitHub environment: no write-capable login
# (hivecommons/hive#27876).
# shellcheck source=bin/lib/review-turn-env.sh
source "$ROOT_DIR/bin/lib/review-turn-env.sh"

CONFIG_FILE="${HIVE_REVIEWER_FARM_CONFIG:-$HOME/.config/hive/reviewer-farm.env}"
if [[ -r "$CONFIG_FILE" ]]; then
  # shellcheck source=/dev/null
  source "$CONFIG_FILE"
fi

# The farm's own machine-name override (HIVE_REVIEWER_FARM_INSTANCE_HOST,
# see the config table below) feeds the shared lib's instance composition.
# Bridged AFTER the config file is sourced, so the knob works from either
# place: bridging earlier would silently ignore a config-file setting and let
# two hostname-colliding pods compose one holder — the exact duplicate-turn
# race the knob exists to prevent.
if [[ -n "${HIVE_REVIEWER_FARM_INSTANCE_HOST:-}" ]]; then
  export HIVE_LANE_CLAIM_INSTANCE_HOST="$HIVE_REVIEWER_FARM_INSTANCE_HOST"
fi

# Opt-in credential broker mode (src/docs/clanker-isolation.md). With
# HIVE_CLANKER_BROKER_URL set this worker is the sandboxed half of a split
# worker: it holds no hive, GitHub or model credential and reaches all three
# through bin/clanker-broker.js, which runs outside the sandbox. A credential
# found here is a refusal to start, never a fallback. Unset (the default),
# nothing below changes.
# The library is only loaded when the mode is on, so a deployment that ships
# this script without it keeps working exactly as before.
clanker_broker_enabled() { return 1; }
CLANKER_BROKER_AGENT_ARGS=()
clanker_broker_agent_args() { :; }
if [[ -n "${HIVE_CLANKER_BROKER_URL:-}" ]]; then
  # shellcheck source=bin/lib/clanker-broker.sh
  source "$ROOT_DIR/bin/lib/clanker-broker.sh" || exit 78
  clanker_broker_enter "reviewer-farm" || exit "$CLANKER_BROKER_EX_CONFIG"
fi

HIVE_URL="${HIVE_URL:-http://127.0.0.1:8080}"
HIVE_URL="${HIVE_URL%/}"
# The reviewer agent delivers through bin/hive-review-verdict.sh, which reads
# HIVE_URL from its own environment. Export it so the worker's child process
# talks to the same hive this farm just passed the gate against.
export HIVE_URL
WORKERS="${HIVE_REVIEWER_FARM_WORKERS:-5}"
ROLE="${HIVE_REVIEWER_FARM_ROLE:-reviewer}"
# Role-aware wording for the worker logs on paths both roles share: a scanner
# works lane items (issues and author-owned rework PRs), a reviewer works PRs
# from the review queue.
if [[ "$ROLE" == "scanner" ]]; then
  LANE_NOUN="scanner lane"
  TURN_NOUN="scanner turn"
  ITEM_NOUN="lane items"
  # The presence item's kind names the WORK, and the stage tracker reads kind
  # "review" as a live review in flight (reviewClaims,
  # api_external_worker_presence.go). A scanner holding a fix-lane PR is not
  # its reviewer, so the scanner role beats the same word
  # bin/scanner-worker.sh beats ("issue"): any-kind holder lookups still find
  # it, review-in-flight lookups do not.
  PRESENCE_KIND="issue"
else
  LANE_NOUN="review queue"
  TURN_NOUN="reviewer turn"
  ITEM_NOUN="PRs"
  PRESENCE_KIND="review"
fi
# Optional comma-separated allowlist of owner/name (or owner/*) repos.
# reviewable_rows reads it through REPOS to skip queue rows the farm's grant
# does not cover; the wildcard form matches the broker allowlist the brokered
# generator hands down, so a whole-owner grant does not filter out every row.
# The worker-side value is read once and kept apart from the live filter
# below: worker_once re-resolves the live value from the hive every cycle
# (resolve_lane_repos), and the hive's answer for one cycle must never become
# a later cycle's "worker-side" list (the same rule bin/scanner-worker.sh
# keeps for its produce adapter, hivecommons/hive#28852 review).
REPOS_FALLBACK="${HIVE_REVIEWER_FARM_REPOS:-}"
REPOS="$REPOS_FALLBACK"
# REPOS_HIVE_ANSWERED is 1 while REPOS holds the hive's own answer (even an
# empty one): then an empty list is AUTHORITATIVE — no repository's row is
# taken — and never the pre-resolution meaning "every repo in the queue",
# which only an unanswered hive's fallback list keeps.
REPOS_HIVE_ANSWERED=0
# LANE_REPOS_SIGNATURE holds the last state resolve_lane_repos logged, so a
# 60s poll does not repeat the same resolution lines forever.
LANE_REPOS_SIGNATURE=""
STATE="${HIVE_REVIEWER_FARM_STATE:-$HOME/.local/state/hive/reviewer-farm}"
STOP_MARKER="$STATE/stopped"
SESSIONS_FILE="$STATE/sessions"
PID_DIR="$STATE/pids"
POLL_SEC="${HIVE_REVIEWER_FARM_POLL_SEC:-60}"
CLAIM_TTL="${HIVE_REVIEWER_FARM_CLAIM_TTL:-1800}"
# Renew a held claim at a third of its TTL while the reviewer turn runs, so a
# long turn cannot be pruned and re-claimed by another worker. Never faster
# than 30s, and only when a positive TTL is configured.
# RENEW_SEC_EXPLICIT marks an operator- or test-set interval: it is honoured
# as given for the local ledger, but a hub claim never beats slower than a
# third of the hub's own claim_ttl_s (lane_claims_heartbeat_sec).
RENEW_SEC_EXPLICIT=0
if [[ -n "${HIVE_REVIEWER_FARM_RENEW_SEC:-}" ]]; then
  RENEW_SEC="$HIVE_REVIEWER_FARM_RENEW_SEC"
  RENEW_SEC_EXPLICIT=1
else
  RENEW_SEC="$(lane_claims_local_renew_sec "$CLAIM_TTL")"
fi
# How many lane rows one cycle reads. The reviewer lane lists only claimable
# heads, so this is a bound on candidates, not on the whole review queue; the
# default is the largest page the hive serves (LANE_PAGE_MAX), and a larger
# setting is clamped to it because the hive refuses a limit above its page cap
# with a 400, which would read as "could not read the review queue" forever.
LANE_PAGE_MAX=200
QUEUE_LIMIT="${HIVE_REVIEWER_FARM_QUEUE_LIMIT:-$LANE_PAGE_MAX}"
if ! [[ "$QUEUE_LIMIT" =~ ^[0-9]+$ ]] || (( QUEUE_LIMIT < 1 || QUEUE_LIMIT > LANE_PAGE_MAX )); then
  QUEUE_LIMIT="$LANE_PAGE_MAX"
fi
# Presence heartbeat: announce each worker to the hive for its WHOLE life, not
# only while it holds a claim, so "All agents" lists a farm worker that has no
# relay socket — idle workers show as runners with no active items, and a
# worker holding a PR shows it. The TTL is short and the heartbeat interval is
# well inside it (a beat only on each poll cycle would lapse whenever
# POLL_SEC outlives the TTL); a stopped worker disappears on its own. Presence
# is display-only and best-effort: a failed POST is logged once per worker and
# never stops the farm.
#
# A worker that is stopped signs off, which removes its row at once (see
# sign_off). The TTL is only the backstop for a worker that could not sign
# off (OOM kill, lost node), so it is a few missed beats, not minutes: by
# default PRESENCE_MISSED_BEATS (3) x PRESENCE_SEC (30 s) = 90 s. Three beats,
# not one, so a single slow or refused heartbeat (the hive answering 500 for
# a moment) never drops a live worker. HIVE_REVIEWER_FARM_PRESENCE_TTL still
# overrides the product for an operator who wants a different lifetime.
DEFAULT_PRESENCE_SEC=30
MIN_PRESENCE_SEC=5
DEFAULT_PRESENCE_MISSED_BEATS=3
PRESENCE_SEC="${HIVE_REVIEWER_FARM_PRESENCE_SEC:-$DEFAULT_PRESENCE_SEC}"
[[ "$PRESENCE_SEC" =~ ^[0-9]+$ ]] || PRESENCE_SEC="$DEFAULT_PRESENCE_SEC"
(( PRESENCE_SEC < MIN_PRESENCE_SEC )) && PRESENCE_SEC="$MIN_PRESENCE_SEC"
PRESENCE_MISSED_BEATS="${HIVE_REVIEWER_FARM_PRESENCE_MISSED_BEATS:-$DEFAULT_PRESENCE_MISSED_BEATS}"
if ! [[ "$PRESENCE_MISSED_BEATS" =~ ^[0-9]+$ ]] || (( PRESENCE_MISSED_BEATS < 1 )); then
  PRESENCE_MISSED_BEATS="$DEFAULT_PRESENCE_MISSED_BEATS"
fi
PRESENCE_TTL="${HIVE_REVIEWER_FARM_PRESENCE_TTL:-}"
[[ "$PRESENCE_TTL" =~ ^[0-9]+$ ]] || PRESENCE_TTL=$((PRESENCE_SEC * PRESENCE_MISSED_BEATS))
# The lifetime a sign-off asks for on a hive that predates "leaving" and so
# treats the sign-off as one more heartbeat: the shortest the hive grants.
PRESENCE_LEAVE_TTL=30
# Shutdown bounds. Kubernetes sends SIGTERM and kills the pod after its
# terminationGracePeriodSeconds, so a stopped worker must finish inside
# AGENT_STOP_GRACE_SEC (how long the agent turn gets to exit before it is
# killed) + SIGNOFF_TIMEOUT_SEC (the whole sign-off: hub claim release and
# presence sign-off, hive reachable or not). The pod's grace period must be at
# least their sum.
DEFAULT_SIGNOFF_TIMEOUT_SEC=10
DEFAULT_AGENT_STOP_GRACE_SEC=3
AGENT_STOP_POLL_SEC=0.2
SIGNOFF_TIMEOUT_SEC="${HIVE_REVIEWER_FARM_SIGNOFF_TIMEOUT_SEC:-$DEFAULT_SIGNOFF_TIMEOUT_SEC}"
[[ "$SIGNOFF_TIMEOUT_SEC" =~ ^[0-9]+$ ]] || SIGNOFF_TIMEOUT_SEC="$DEFAULT_SIGNOFF_TIMEOUT_SEC"
AGENT_STOP_GRACE_SEC="${HIVE_REVIEWER_FARM_AGENT_STOP_GRACE_SEC:-$DEFAULT_AGENT_STOP_GRACE_SEC}"
[[ "$AGENT_STOP_GRACE_SEC" =~ ^[0-9]+$ ]] || AGENT_STOP_GRACE_SEC="$DEFAULT_AGENT_STOP_GRACE_SEC"
# The hub release outcome of a worker that was stopped mid-turn (SIGTERM or
# SIGINT), apart from completed, failed and not_delivered.
OUTCOME_STOPPED="stopped"
# farm_uint <value> <default> — value when it is a whole non-negative number,
# the default otherwise, so a mistyped knob cannot break a sleep or a modulo.
farm_uint() {
  if [[ "${1:-}" =~ ^[0-9]+$ ]]; then printf '%s' "$1"; else printf '%s' "$2"; fi
}
# The hub claim is the ONLY thing that serializes workers across machines, so
# a claim the hub did not confirm is not a claim: the worker does not start
# the turn and asks again after a backoff (hivecommons/hive#25963: 20 pods
# restarted together while the hive answered 500 for a minute, 11 of 22 claims
# fell back to the pod-local ledger, and 7 pods reviewed one head at once).
# The backoff doubles from CLAIM_RETRY_SEC to CLAIM_RETRY_MAX_SEC and each
# wait adds a random 0..CLAIM_RETRY_JITTER_SEC, and every worker waits a
# random 0..START_JITTER_SEC before its first poll, so workers that start or
# back off together do not all poll and claim in the same second.
DEFAULT_CLAIM_RETRY_SEC=10
DEFAULT_CLAIM_RETRY_MAX_SEC=120
DEFAULT_CLAIM_RETRY_JITTER_SEC=10
DEFAULT_START_JITTER_SEC=15
CLAIM_RETRY_SEC="$(farm_uint "${HIVE_REVIEWER_FARM_CLAIM_RETRY_SEC:-}" "$DEFAULT_CLAIM_RETRY_SEC")"
CLAIM_RETRY_MAX_SEC="$(farm_uint "${HIVE_REVIEWER_FARM_CLAIM_RETRY_MAX_SEC:-}" "$DEFAULT_CLAIM_RETRY_MAX_SEC")"
CLAIM_RETRY_JITTER_SEC="$(farm_uint "${HIVE_REVIEWER_FARM_CLAIM_RETRY_JITTER_SEC:-}" "$DEFAULT_CLAIM_RETRY_JITTER_SEC")"
START_JITTER_SEC="$(farm_uint "${HIVE_REVIEWER_FARM_START_JITTER_SEC:-}" "$DEFAULT_START_JITTER_SEC")"
# Single-machine opt-in, OFF by default: run a turn on the local ledger alone
# when the hub claim cannot be confirmed. The local ledger serializes only the
# workers that share this state directory, so this is safe ONLY when every
# worker of this login runs on this one machine. Never set it on a pod fleet.
LOCAL_CLAIM_FALLBACK=0
case "${HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK:-0}" in
  1|true|yes) LOCAL_CLAIM_FALLBACK=1 ;;
esac
# worker_once's exit status when a whole pass over the lane confirmed no hub
# claim: no turn ran, and run_worker backs off before reading the lane again.
CLAIM_UNCONFIRMED=76
# Set by worker_once: 1 only when the pass ran a review turn to a DELIVERED
# verdict. run_worker reads the lane again at once after such a pass instead of
# napping POLL_SEC; every other pass (nothing to take, a refused gate, at_cap,
# a failed or undelivered turn) leaves it 0 and waits as before.
TURN_FINISHED=0
WORKDIR="${HIVE_REVIEWER_FARM_WORKDIR:-$ROOT_DIR}"
# The policy follows the role: a scanner worker reads the scanner policy, a
# reviewer (and every other role) reads the reviewer queue policy. An explicit
# HIVE_REVIEWER_FARM_POLICY still wins for either role.
if [[ -z "${HIVE_REVIEWER_FARM_POLICY:-}" && "$ROLE" == "scanner" ]]; then
  POLICY="$ROOT_DIR/src/policies/scanner.md"
else
  POLICY="${HIVE_REVIEWER_FARM_POLICY:-$ROOT_DIR/src/policies/reviewer-queue.md}"
fi
# Opt-in only. Off is today's behaviour: one agent turn judges every
# perspective in one session, serially.
FANOUT="${HIVE_REVIEWER_FARM_FANOUT:-0}"
SWEEP_DIR="${HIVE_REVIEWER_FARM_SWEEP_DIR:-}"
LOG_DIR="$STATE/logs"
export HIVE_REVIEWER_FARM_STATE="$STATE"
# The turn's own exit status when the reviewer delivered nothing: the agent
# may have exited 0, but its verdict went to a spool file instead of the hive,
# or the verdict client recorded no delivery for the PR (refused, unreachable,
# never run). Distinct from 1 (the agent itself failed) so a log reader can
# tell them apart.
TURN_NOT_DELIVERED=75

log() { printf '%s [reviewer-farm] %s\n' "$(date '+%Y-%m-%dT%H:%M:%S')" "$*"; }

load_token() {
  if clanker_broker_enabled; then
    # The broker holds the token. Nothing is read from the environment or a
    # file, so there is no direct path to fall back to.
    TOKEN="$CLANKER_BROKER_PLACEHOLDER"
    return 0
  fi
  if [[ -n "${HIVE_REVIEWER_TOKEN:-}" ]]; then
    TOKEN="$HIVE_REVIEWER_TOKEN"
  else
    local f="${HIVE_REVIEWER_TOKEN_FILE:-$HOME/.config/hive/reviewer-token}"
    if [[ -r "$f" ]]; then
      TOKEN="$(tr -d '\r\n' <"$f")"
    fi
  fi
  if [[ -z "${TOKEN:-}" ]]; then
    echo "reviewer-farm: no reviewer token (set HIVE_REVIEWER_TOKEN or HIVE_REVIEWER_TOKEN_FILE)" >&2
    return 1
  fi
}

# auth_curl <url> — GET url with the token in a curl config on stdin, so it
# never appears in the process table or a shell history.
auth_curl() {
  local url="$1"
  printf 'header = "Authorization: Bearer %s"\n' "$TOKEN" |
    curl -sS --fail-with-body --max-time 30 --config - "$url"
}

# presence_body <instance> <repo> <number> <kind> [phase] [head] — the heartbeat
# JSON. An empty repo means "no active items", which is how a worker clears
# its row's work when the turn ends or the claim is released.
#
# The hive pairs a row with the lane claim ledger, so the heartbeat also says
# what the ledger cannot: the phase the worker is in (idle, claiming,
# reviewing, delivering), the head it is reviewing, and claim_instance, the
# instance this worker sends on its lane claims (LANE_CLAIMS_INSTANCE), which
# is NOT the presence instance: the claim holder is login#<host>-worker-<id>
# and the presence row is worker-<id>. All three are optional to the hive and
# ignored by one that predates them. A head that is not a hex object name
# ("unknown-head", empty) is left out rather than refused by the hive.
presence_body() {
  local instance="$1" repo="${2:-}" number="${3:-0}" kind="${4:-}" phase="${5:-}" head="${6:-}"
  [[ "$phase" =~ ^[a-z0-9:_-]{1,64}$ ]] || phase=""
  [[ "$head" =~ ^[0-9a-f]{7,64}$ ]] || head=""
  jq -cn \
    --arg role "$ROLE" \
    --arg instance "$instance" \
    --argjson ttl "$PRESENCE_TTL" \
    --arg repo "$repo" \
    --argjson number "$number" \
    --arg kind "$kind" \
    --arg phase "$phase" \
    --arg head "$head" \
    --arg claim_instance "${LANE_CLAIMS_INSTANCE:-}" \
    '{role: $role, instance: $instance, ttl_s: $ttl,
      items: (if $repo == "" then []
              else [({repo: $repo, number: $number, kind: $kind, state: "working"}
                     + (if $head == "" then {} else {head_sha: $head} end))]
              end)}
     + (if $phase == "" then {} else {phase: $phase} end)
     + (if $claim_instance == "" then {} else {claim_instance: $claim_instance} end)'
}

# presence_post <instance> <body> — best-effort heartbeat. The token goes to
# curl on stdin, never on the command line. The HTTP status is checked (curl
# without --fail exits 0 on a 401 or 403, so a refused heartbeat used to be
# indistinguishable from a stored one and a farm could run for days showing
# "no runner registered" with nothing in its log). A failure is logged once
# per worker and swallowed: presence being down must never stop a farm.
presence_post() {
  local instance="$1" body="$2" code
  code="$(printf 'header = "Authorization: Bearer %s"\nheader = "Content-Type: application/json"\n' "${TOKEN:-}" |
    curl -sS --connect-timeout 2 --max-time 5 --config - -X POST \
      -w '%{http_code}' -o /dev/null \
      "$HIVE_URL/api/contribute/worker-presence" --data-binary "$body" 2>/dev/null)" || code="000"
  if [[ "$code" == "200" ]]; then
    return 0
  fi
  if [[ "${PRESENCE_WARNED:-}" != "$instance" ]]; then
    log "$instance presence heartbeat failed (HTTP $code from $HIVE_URL); continuing (presence is display-only)"
    PRESENCE_WARNED="$instance"
  fi
  return 0
}

# presence_item_file <instance> — the per-worker file holding "repo number
# [head]" for the item the worker holds right now. Empty (or absent) means
# idle. The presence loop re-reads it on every beat, so the worker only writes
# it when its work changes and a beat always reports the current item.
presence_item_file() { printf '%s/presence-%s.item' "$STATE" "$1"; }

# presence_phase_file <instance> — the per-worker file holding the one word
# for where the worker is in its turn (idle, claiming, reviewing, delivering).
# hive-review-verdict.sh writes "delivering" here while it posts a verdict
# (HIVE_WORKER_PRESENCE_PHASE_FILE), which is the only part of a turn the farm
# itself cannot see.
presence_phase_file() { printf '%s/presence-%s.phase' "$STATE" "$1"; }

# presence_set_phase <instance> <phase> — record the phase for the next beat.
# It never posts: the callers that must be seen at once beat themselves, and a
# phase that changes every poll cycle (claiming) must not add a hive call to
# every cycle.
presence_set_phase() {
  local f
  f="$(presence_phase_file "$1")"
  { printf '%s\n' "$2" >"$f.tmp" && mv "$f.tmp" "$f"; } 2>/dev/null || true
}

# presence_set_item <instance> <repo> <number> [head] — record the claimed PR
# and the head under review. The write is tmp-plus-mv so a concurrent beat
# never reads a half-written row.
presence_set_item() {
  local f
  f="$(presence_item_file "$1")"
  printf '%s %s %s\n' "$2" "$3" "${4:-}" >"$f.tmp" && mv "$f.tmp" "$f"
}

# presence_clear_item <instance> — the turn ended or never started: report
# idle from the next beat on.
presence_clear_item() {
  : >"$(presence_item_file "$1")" 2>/dev/null || true
  presence_set_phase "$1" idle
}

# presence_beat <instance> — one heartbeat for the worker's current state: the
# claimed PR, its head and the phase while a turn runs, "no active items"
# while idle. The item's kind is PRESENCE_KIND, set per role above.
presence_beat() {
  local instance="$1" line repo="" number=0 head="" phase=""
  line="$(cat "$(presence_item_file "$instance")" 2>/dev/null || true)"
  if [[ -n "$line" ]]; then
    read -r repo number head <<<"$line" || true
    [[ "$number" =~ ^[0-9]+$ ]] || { repo=""; number=0; head=""; }
  fi
  phase="$(head -n 1 "$(presence_phase_file "$instance")" 2>/dev/null || true)"
  presence_post "$instance" "$(presence_body "$instance" "$repo" "$number" "$PRESENCE_KIND" "$phase" "$head")"
}

# start_presence_loop <instance> — announce the worker for its whole life, not
# only while it holds a claim: an idle farm must still show its runners, and a
# beat only on each poll cycle would lapse whenever POLL_SEC outlives the
# presence TTL. The loop re-reads the item file on every beat.
start_presence_loop() {
  local instance="$1"
  presence_beat "$instance"
  (
    # Like the claim renewer, the presence loop must not outlive its worker:
    # a SIGKILLed worker leaves this subshell orphaned, and an orphan that
    # kept beating would list a dead worker as a live runner forever.
    parent=$$
    while sleep "$PRESENCE_SEC"; do
      kill -0 "$parent" 2>/dev/null || exit 0
      # Re-read the token each beat so a rotation heals the heartbeat without
      # a farm restart; a missing token just fails the beat (logged once).
      load_token >/dev/null 2>&1 || true
      presence_beat "$instance"
    done
  ) &
  PRESENCE_PID=$!
}

# stop_presence_loop — stop the refresher. It only stops the loop: what the
# hive is told next is sign_off's business (presence_leave), and a loop that
# kept running would re-assert the row after the sign-off removed it.
stop_presence_loop() {
  if [[ -n "${PRESENCE_PID:-}" ]]; then
    kill "$PRESENCE_PID" 2>/dev/null || true
    wait "$PRESENCE_PID" 2>/dev/null || true
    PRESENCE_PID=""
  fi
}

# presence_leave <instance> — the sign-off: tell the hive this worker is going
# away so its row (and the PR it showed as working) is removed at once instead
# of when the TTL lapses. "leaving":true removes the row; the empty items and
# the short ttl_s are what a hive that predates the sign-off acts on instead
# (an idle row that lapses in PRESENCE_LEAVE_TTL seconds). Returns non-zero
# when the hive did not confirm it; the row then lapses with its TTL.
presence_leave() {
  local instance="$1" body code
  presence_clear_item "$instance"
  body="$(jq -cn --arg role "$ROLE" --arg instance "$instance" --argjson ttl "$PRESENCE_LEAVE_TTL" \
    '{role: $role, instance: $instance, leaving: true, items: [], ttl_s: $ttl}')" || return 1
  code="$(printf 'header = "Authorization: Bearer %s"\nheader = "Content-Type: application/json"\n' "${TOKEN:-}" |
    curl -sS --connect-timeout 2 --max-time 5 --config - -X POST \
      -w '%{http_code}' -o /dev/null \
      "$HIVE_URL/api/contribute/worker-presence" --data-binary "$body" 2>/dev/null)" || code="000"
  [[ "$code" == "200" ]] && return 0
  log "$instance presence sign-off was not confirmed (HTTP $code from $HIVE_URL); the row lapses with its ${PRESENCE_TTL}s lifetime"
  return 1
}

gate_json() {
  if [[ -n "${HIVE_REVIEWER_FARM_GATE_FILE:-}" ]]; then
    cat "$HIVE_REVIEWER_FARM_GATE_FILE"
    return
  fi
  auth_curl "$HIVE_URL/api/contribute/role-trust?role=$ROLE"
}

# gate_check returns 0 only when the hive says allowed:true. Anything it cannot
# determine is a refusal.
gate_check() {
  GATE_REASON=""
  # SELF_LOGIN is the GitHub login the hive resolved for this worker's token.
  # A reviewer may not review a PR it authored (the hive refuses the verdict as
  # author_self_review), so the queue filter uses this to skip those rows
  # instead of spending a whole turn to be refused. SELF_IS_OWNER is the one
  # exemption: the hive owner reviews its own PRs from a different session and
  # a different agent run than the authoring work, so the gate names the owner
  # and the filter keeps those rows. An absent is_owner is false, which keeps
  # the skip for every older hive and every non-owner.
  SELF_LOGIN=""
  SELF_IS_OWNER="false"
  if ! command -v jq >/dev/null 2>&1; then
    GATE_REASON="jq is required to evaluate the authorization gate; refusing"
    return 1
  fi
  local body allowed
  if ! body="$(gate_json 2>/dev/null)"; then
    GATE_REASON="authorization gate unreachable at $HIVE_URL; refusing"
    return 1
  fi
  allowed="$(printf '%s' "$body" | jq -r 'if .allowed == true then "true" else "false" end' 2>/dev/null || printf 'false')"
  GATE_REASON="$(printf '%s' "$body" | jq -r '.reason // "not trusted for this role"' 2>/dev/null || printf 'not trusted for this role')"
  SELF_LOGIN="$(printf '%s' "$body" | jq -r '.github_username // ""' 2>/dev/null || true)"
  SELF_IS_OWNER="$(printf '%s' "$body" | jq -r 'if .is_owner == true then "true" else "false" end' 2>/dev/null || printf 'false')"
  [[ "$allowed" == "true" ]]
}

# ── lane source filter ──────────────────────────────────────────────────────
#
# A lane row names where it came from in `source`. The scanner lane lists new
# work on issues (issue_lane) beside pull requests that need finishing (fix_ci,
# fix_review, rework_author_owned), and until now the farm took whichever came
# first, so an operator could not point a farm at the waiting pull requests.
# Three optional knobs, all empty by default (today's behaviour, the listing
# is passed through byte for byte):
#
#   HIVE_REVIEWER_FARM_SOURCES          allowlist: only rows whose source is
#                                       listed stay. `*` lists every source.
#   HIVE_REVIEWER_FARM_SOURCES_EXCLUDE  denylist: rows whose source is listed
#                                       are dropped. It wins over the allowlist.
#   HIVE_REVIEWER_FARM_PREFER_SOURCES   order only, nothing dropped: rows whose
#                                       source is listed come first, in the
#                                       order the sources are listed here.
#
# The lists are parsed exactly as bin/scanner-worker.sh parses
# HIVE_SCANNER_REST_SOURCES: split on commas, each entry trimmed, empty
# entries ignored, matched exactly (case matters), `*` meaning every source.
# Two differences, both deliberate. An empty allowlist here means every source
# (the scanner worker's default is rework_author_owned, because it shares a
# pod with the websocket relay). And a row with NO source is not dropped
# outright: it counts as the role's default source, review_queue for the
# reviewer role (the review-queue row shape carries no source) and issue_lane
# for every other role, so a farm told to take only pull-request rework never
# takes an untagged row as rework.
#
# A value the farm does not know is accepted, so a source a newer hive adds
# can be named before the farm learns it; farm_source_log names it once when
# the worker starts, which is where a typo shows.
FARM_SOURCES="${HIVE_REVIEWER_FARM_SOURCES:-}"
FARM_SOURCES_EXCLUDE="${HIVE_REVIEWER_FARM_SOURCES_EXCLUDE:-}"
FARM_PREFER_SOURCES="${HIVE_REVIEWER_FARM_PREFER_SOURCES:-}"
# The entry that stands for every source, as in HIVE_SCANNER_REST_SOURCES.
FARM_SOURCE_ANY="*"
# The lane sources the hive sends today (api_clanker_role_work.go and the
# lane kinds in clanker_role_lanes.go).
FARM_KNOWN_SOURCES="review_queue issue_lane ci_queue fix_ci fix_review rework_author_owned"
FARM_DEFAULT_SOURCE_REVIEWER="review_queue"
FARM_DEFAULT_SOURCE_OTHER="issue_lane"

# farm_default_source prints the source a row with no `source` counts as.
# Read at call time: `start --role` and `gate --role` set ROLE after startup.
farm_default_source() {
  if [[ "$ROLE" == "reviewer" ]]; then
    printf '%s' "$FARM_DEFAULT_SOURCE_REVIEWER"
  else
    printf '%s' "$FARM_DEFAULT_SOURCE_OTHER"
  fi
}

# farm_source_log says once, at worker start, what the source knobs select and
# which of their entries are not a source this farm knows. Silent when no knob
# is set.
farm_source_log() {
  [[ -n "$FARM_SOURCES$FARM_SOURCES_EXCLUDE$FARM_PREFER_SOURCES" ]] || return 0
  local wid="$1" pair name entry unknown known
  local -a entries
  log "$wid lane sources: only=${FARM_SOURCES:-<all>} exclude=${FARM_SOURCES_EXCLUDE:-<none>} prefer=${FARM_PREFER_SOURCES:-<none>}; a row with no source counts as $(farm_default_source)"
  for pair in "HIVE_REVIEWER_FARM_SOURCES=$FARM_SOURCES" \
    "HIVE_REVIEWER_FARM_SOURCES_EXCLUDE=$FARM_SOURCES_EXCLUDE" \
    "HIVE_REVIEWER_FARM_PREFER_SOURCES=$FARM_PREFER_SOURCES"; do
    name="${pair%%=*}"
    unknown=""
    IFS=',' read -ra entries <<<"${pair#*=}"
    for entry in ${entries[@]+"${entries[@]}"}; do
      entry="${entry#"${entry%%[![:space:]]*}"}"
      entry="${entry%"${entry##*[![:space:]]}"}"
      [[ -n "$entry" && "$entry" != "$FARM_SOURCE_ANY" ]] || continue
      for known in $FARM_KNOWN_SOURCES; do
        [[ "$entry" == "$known" ]] && continue 2
      done
      unknown="${unknown:+$unknown, }$entry"
    done
    if [[ -n "$unknown" ]]; then
      log "$wid $name names lane source(s) this farm does not know: $unknown; accepted and matched exactly against each row's source (known: $FARM_KNOWN_SOURCES)"
    fi
  done
}

# farm_source_rows: a filter. The lane listing on stdin, the same listing on
# stdout with .items narrowed by the allowlist and denylist and, when a
# preference is set, stably re-ordered: rows of the first preferred source,
# then the second, and so on, then every other row. The sort is stable and
# runs AFTER lane_claims_order, so inside each group the rows keep the order
# they arrived in: the hive's priority tiers, and this worker's own walk
# inside a tier. A row this worker's own instance still holds stays first
# whatever its source, as lane_claims_order put it, so a restarted worker
# resumes its item. Which rows are claimable stays reviewable_rows' rule. A
# listing jq cannot read, or one without .items, passes through untouched.
farm_source_rows() {
  if [[ -z "$FARM_SOURCES$FARM_SOURCES_EXCLUDE$FARM_PREFER_SOURCES" ]]; then
    cat
    return 0
  fi
  local lane
  lane="$(cat)"
  printf '%s' "$lane" | jq -c --arg allow "$FARM_SOURCES" --arg deny "$FARM_SOURCES_EXCLUDE" \
    --arg prefer "$FARM_PREFER_SOURCES" --arg fallback "$(farm_default_source)" \
    --arg any "$FARM_SOURCE_ANY" --arg me "${LANE_CLAIMS_INSTANCE:-}" '
    def source_list: split(",") | map(gsub("^\\s+|\\s+$"; "")) | map(select(length > 0));
    def row_source: (.source // "") | if . == "" then $fallback else . end;
    def listed($list): row_source as $s | ($list | index($any)) != null or ($list | index($s)) != null;
    def mine: ($me != "") and ((.claimed_by // "") | endswith("#" + $me));
    ($allow | source_list) as $allowed
    | ($deny | source_list) as $denied
    | ($prefer | source_list) as $preferred
    | if (.items | type) == "array" then
        .items |= (
          map(select((($allowed | length) == 0 or listed($allowed)) and (listed($denied) | not)))
          | if ($preferred | length) == 0 then .
            else sort_by(if mine then -1 else (row_source as $s | $preferred | index($s)) // ($preferred | length) end)
            end)
      else . end' 2>/dev/null || printf '%s\n' "$lane"
}

# queue_json prints the rows this cycle may pick from. A reviewer reads its
# role-work lane (GET /api/contribute/role-work?role=reviewer), NOT the ranked
# review queue: the lane is the hive's own list of claimable heads, already
# minus the judged ones and the ones with a swarm review in flight, and it is
# the count the autoscaler scales this pool on. The review queue ranks reviewed
# heads above unreviewed ones within a class, so one page of it could be all
# settled heads while claimable ones sat past the cutoff, never seen
# (hivecommons/hive#25953: 16 of 33 workers idle beside 12 unreviewed PRs).
# Each lane row carries repo, number, head_sha, title, url, author and the
# claim record (claimed_by / claim_expires_at) reviewable_rows reads.
#
# The reviewer listing also sends this worker's hub claim instance, so the
# hive counts the worker as idle and waiting when it shares reviews
# round-robin across reviewer logins (hivecommons/hive#26271). It is sent only
# here, on the idle poll for new work: worker_once lists before it claims, and
# a worker holding a claim never lists. No `sources` is sent: the reviewer
# lane does not read it.
queue_json() {
  if [[ -z "${HIVE_REVIEWER_FARM_QUEUE_FILE:-}" && "$ROLE" == "reviewer" ]]; then
    local ask=""
    [[ -n "${LANE_CLAIMS_INSTANCE:-}" ]] && ask="&instance=$LANE_CLAIMS_INSTANCE"
    auth_curl "$HIVE_URL/api/contribute/role-work?role=$ROLE&limit=$QUEUE_LIMIT$ask"
    return
  fi
  if [[ -n "${HIVE_REVIEWER_FARM_QUEUE_FILE:-}" ]]; then
    cat "$HIVE_REVIEWER_FARM_QUEUE_FILE"
    return
  fi
  if [[ "$ROLE" == "scanner" ]]; then
    # The scanner lane is the same hub role-work surface the relay claims from
    # (GET /api/contribute/role-work?role=scanner), not the reviewer queue. It
    # arrives ranked and carries the live claim state (claimed_by), so the farm
    # takes the first unclaimed item and the hub claim serialises the fleet.
    auth_curl "$HIVE_URL/api/contribute/role-work?role=$ROLE&limit=$QUEUE_LIMIT"
    return
  fi
  auth_curl "$HIVE_URL/api/contribute/review-queue?limit=$QUEUE_LIMIT"
}

# reviewable_rows prints: repo<US>number<US>head_sha (and, for the scanner
# role, three more fields: title, url, source) for every queue row
# whose current head the hive still wants reviewed. reviewed alone is not
# enough: the hive sets it as soon as ONE perspective is recorded, so it hid a
# head that still owed perspectives (hivecommons/hive#25460 sat 20h with
# perspectives missing and was never offered again). A row is offered when it
# is unreviewed, or when the hive marks it review_incomplete: every perspective
# that reported approved and the head still owes the rest. A head every
# perspective reported on is settled and skipped, whatever its confidence_score:
# that score is a mergeability score that findings and changes_requested lower
# too, not a coverage count. A hive too old to send review_incomplete leaves it
# absent, which reads as settled: the row is skipped exactly as before. A row
# with a pending swarm dispatch (pending_since set) is skipped: the policy
# marks it dispatched@<sha> and says to skip it, and reviewing it again would
# duplicate the in-flight review.
#
# The reviewer lane applies the reviewed / review_incomplete and pending_since
# rules itself and sends neither field, so on a lane row those two selects pass
# by construction: the hive decides them once, for the listing, the offerable
# count and the claim alike. They stay for a row in the review-queue shape
# (HIVE_REVIEWER_FARM_QUEUE_FILE, a role with no lane of its own).
#
# A lane row also carries its claim record. A row another worker holds
# (claimed_by set, claim_expires_at still ahead) is skipped without spending a
# claim call on it. A record whose claim_expires_at has passed is a LAPSED
# holder, not a live one: the hive prunes it on the next claim, so the row is
# takeable and must not be skipped. The same goes for a record this very
# worker left behind (claimed_by ends in #<its own instance>): the hive answers
# the holder's own claim as a renewal, so a restarted worker picks its PR back
# up instead of waiting out its own lease.
#
# Another holder's record whose expiry cannot be read (absent, or a shape
# lane_claim_expiry does not know) is HELD, never lapsed. Reading it as lapsed
# is what made every live claim look takeable when the hive sent the expiry
# with a local offset ("...-05:00") and the parse accepted only "...Z": workers
# asked for rows other workers held. lane_claim_expiry (bin/lib/lane-claims.sh)
# reads both shapes; whatever it still cannot read stays with its holder until
# the listing drops the record.
#
# Rows are joined on the ASCII unit separator (0x1f), not a tab: bash's `read`
# treats a tab as IFS WHITESPACE, so a run of tabs collapses and an empty field
# shifted its neighbours (bin/scanner-worker.sh hit this as a live bug: every
# titled unclaimed item read as held). 0x1f is not IFS whitespace, so empty
# fields keep their place - which the scanner row needs, because an issue row
# carries an EMPTY head_sha ahead of its title. A newline inside a field would
# split the row the same way, so every free-text field the scanner row carries
# (title, url, source) flattens its line breaks to spaces: one item must stay
# one line. The claim loop below reads every field; the reviewer branch emits
# the first three only, which leaves the rest empty.
reviewable_rows() {
  if [[ "$ROLE" == "scanner" ]]; then
    # Scanner lane rows: the claim-record rule above (a row another worker
    # holds LIVE, or holds with an expiry that cannot be read, is skipped
    # without spending a claim call on it; a LAPSED record or this worker's
    # own leftover claim is taken, because the hub prunes the first on the
    # claim and answers the last as a renewal - skipping any claimed_by
    # outright would strand an item whose holder died, since nobody else
    # sends the claim that prunes it, hivecommons/hive#25896 review), then
    # the repo allowlist. An empty allowlist means "every repository" only
    # while it is the worker-side fallback of a hive that did not answer
    # (resolve_lane_repos): once the hive has answered, an empty list is its
    # authoritative "no repository is served for this role", so no row is
    # taken. The order is the one the caller handed in (the
    # hive's priority, spread per worker inside a tier by lane_claims_order);
    # never sort it here.
    # The row carries the head (set for a PR item, empty for an issue) and
    # the title/url/source the prompt names; build_scanner_prompt branches
    # on the head to read the item as what it is.
    # A pull request somebody else opened is left on the lane: the prompt lets
    # this farm push only to its own login's, so a turn here could only end as
    # not_writable, which parks the pull request for every other worker too.
    # hive_answered takes a default like every other input this function
    # reads: the function is also eval'd on its own (extracted by tests), far
    # from the top-level REPOS_HIVE_ANSWERED=0, and an unset value there must
    # keep meaning "the hive did not answer", not fail the extraction.
    jq -r --arg repos "${REPOS:-}" --arg hive_answered "${REPOS_HIVE_ANSWERED:-0}" --arg self "${SELF_LOGIN:-}" "$LANE_CLAIMS_EXPIRY_JQ"'
      ($repos | split(",") | map(gsub("^\\s+|\\s+$"; "")) | map(select(. != ""))) as $allow
      | .items[]?
      | select(((.claimed_by // "") == "")
          or ((env.HIVE_LANE_CLAIM_INSTANCE // "") as $me | ($me != "") and (.claimed_by | endswith("#" + $me)))
          or ((.claim_expires_at | lane_claim_expiry) as $expiry | $expiry != null and $expiry <= now))
      | select((($allow | length) == 0 and $hive_answered != "1")
          or (.repo as $r | any($allow[]; . == $r
              or (endswith("/*") and ((.[0:-2] + "/") as $owner | $r | startswith($owner))))))
      | select((.head_sha // "") == "" or $self == "" or (.author // "") == ""
          or (.author | ascii_downcase) == ($self | ascii_downcase))
      | [.repo, (.number|tostring), (.head_sha // ""),
         ((.title // "") | gsub("[\\n\\r]"; " ")),
         ((.url // "") | gsub("[\\n\\r]"; " ")),
         ((.source // "") | gsub("[\\n\\r]"; " "))]
      | join("\u001f")'
    return
  fi
  jq -r --arg repos "${REPOS:-}" --arg hive_answered "${REPOS_HIVE_ANSWERED:-0}" --arg self "${SELF_LOGIN:-}" --arg self_owner "${SELF_IS_OWNER:-false}" "$LANE_CLAIMS_EXPIRY_JQ"'
    ($repos | split(",") | map(gsub("^\\s+|\\s+$"; "")) | map(select(. != ""))) as $allow
    | .items[]?
    | select(.reviewed != true or .review_incomplete == true)
    | select(((.claimed_by // "") == "")
        or ((env.HIVE_LANE_CLAIM_INSTANCE // "") as $me | ($me != "") and (.claimed_by | endswith("#" + $me)))
        or ((.claim_expires_at | lane_claim_expiry) as $expiry | $expiry != null and $expiry <= now))
    | select(((.pending_since // "") == "") or .pending_expired == true)
    | select((($allow | length) == 0 and $hive_answered != "1")
        or (.repo as $r | any($allow[]; . == $r
            or (endswith("/*") and ((.[0:-2] + "/") as $owner | $r | startswith($owner))))))
    | select(($self_owner == "true") or ($self | length) == 0 or ((.author // "") | ascii_downcase) != ($self | ascii_downcase))
    | [.repo, (.number|tostring), (.head_sha // "")] | join("\u001f")'
}

# ── the hub claim: the fleet-wide authority ─────────────────────────────────
#
# The local ledger cannot serialize workers across machines, and every pod in
# this fleet presents the SAME reviewer login, so the hub's role-work claim
# must key on the worker INSTANCE, not the login alone (the hub composes the
# holder as login#instance). bin/lib/lane-claims.sh is the mechanics; this
# block is this farm's POLICY: a conflict takes the next row, at_cap waits
# for the next cycle, and a hub claim that cannot be confirmed (unreachable,
# 5xx, any answer that is not a held claim) FAILS CLOSED: the local claim is
# released, no turn starts on that row, and the worker takes the next row of
# its own walk (lane_claims_order: every worker walks the lane in its own
# order, so a fleet does not all ask for the first row). A pass spends at most
# lane_claims_pass_tries unconfirmed claims; only a pass that confirmed NO
# claim backs off (jittered, growing), and the next pass reads the lane again
# (hivecommons/hive#26024: workers waited up to 130s on one held row beside 9
# unclaimed ones). Two exceptions run on the local ledger alone, each logged: an older
# hive whose claims are not instance-aware (it answered, and cannot serialize
# this login's workers whatever the farm does), and the explicit
# single-machine opt-in HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1 — the
# REVIEWER role's opt-in only: a scanner turn's result lands on the forge
# with nothing to refuse a duplicate, so the scanner role never runs on a
# claim the hive did not confirm.

# jittered <seconds> <jitter> — seconds plus a random 0..jitter.
jittered() {
  local base="$1" jitter="$2"
  if (( jitter > 0 )); then
    base=$((base + RANDOM % (jitter + 1)))
  fi
  printf '%s' "$base"
}

# claim_retry_wait <consecutive failures> — the backoff before the next claim
# attempt: CLAIM_RETRY_SEC doubled per failure after the first, capped at
# CLAIM_RETRY_MAX_SEC, plus jitter.
claim_retry_wait() {
  local failures="$1" wait_s="$CLAIM_RETRY_SEC" i=1
  while (( i < failures && wait_s < CLAIM_RETRY_MAX_SEC )); do
    wait_s=$((wait_s * 2))
    i=$((i + 1))
  done
  (( wait_s > CLAIM_RETRY_MAX_SEC )) && wait_s="$CLAIM_RETRY_MAX_SEC"
  jittered "$wait_s" "$CLAIM_RETRY_JITTER_SEC"
}

# hub_warn_once <wid> <kind> <message> — one log line per worker and per
# kind, so a hub that is down for a day does not fill the log, while a NEW
# reason (unreachable vs instance-unaware vs at_cap) still gets its own line.
HUB_CLAIM_WARNED=""
hub_warn_once() {
  local wid="$1" kind="$2" msg="$3"
  if [[ "$HUB_CLAIM_WARNED" == *"$kind"* ]]; then
    return 0
  fi
  HUB_CLAIM_WARNED+="$kind "
  log "$wid $msg"
}

# build_scanner_prompt <repo> <number> <sha> <title> <url> <source> — the
# scanner role's kick. The hive already selected and claimed this one lane
# item, so the agent works exactly this item and takes no other work; the farm
# releases the claim when the turn ends, exactly as it does for a reviewer
# turn.
#
# The scanner lane serves two shapes, and the prompt must name which one the
# agent holds, because the reading instructions differ:
#   - an actionable issue (no head_sha on the lane row): read the issue and
#     check for an open PR that already covers it. hive-pr-read serves pull
#     requests only, so a PR-shaped kick on an issue renders `--head ` empty
#     and the mandated first step cannot work (hivecommons/hive#25896 review).
#   - a pull request with its head: an author-owned rework row (source
#     rework_author_owned, contribute_author_owned_lane.go) or a fix-queue row
#     the lane offers to every issue role (api_clanker_role_work.go). Read it
#     through hive-pr-read exactly like a reviewer turn, head included.
# The title, URL and lane the row carries reach the prompt the same way
# bin/scanner-worker.sh passes them, so the agent can tell items apart before
# its first forge read. The outcome file is the same channel
# bin/scanner-worker.sh gives its agent: the ONE line the agent writes when a
# pull-request item has nothing left to push becomes the hub release's
# outcome, which the hub acts on (it verifies a superseded report against the
# forge and withholds the head from the fix lanes, clanker_lane_no_work.go) —
# without it a nothing-to-push turn releases as plain "completed", which the
# hub only records, so the row is re-offered immediately and the same worker
# re-claims it and runs another full turn, unbounded (#25896 review).
build_scanner_prompt() {
  local repo="$1" number="$2" sha="$3" title="$4" url="$5" source="$6" read_item
  # The section is read straight from a here-document, never through
  # "$(cat <<...)": this script runs under /bin/bash, which is bash 3.2 on
  # macOS, and 3.2 parses the body of a command-substituted here-document for
  # quotes, so one apostrophe in the text ("the hive's own") left the section
  # empty. read -d '' reads to end of input (and so returns non-zero, hence
  # the || true under set -e) and keeps the final newline, dropped below.
  if [[ -n "$sha" ]]; then
    IFS= read -r -d '' read_item <<SECTION || true
Head: ${sha}

How to read the item (do this first):
- This item is a pull request: a rework returned to its contributor, or a
  fix-queue PR whose CI or review needs work. Read the pull request, its
  review asks and its checks from the hive, not from gh:
    ${ROOT_DIR}/bin/hive-pr-read.sh --repo ${repo} --number ${number} --head ${sha}
  It returns the current head, the changed files with their patch hunks, and
  the check summary, served by the hive's own App credential.
SECTION
  else
    IFS= read -r -d '' read_item <<SECTION || true
Head: none — this item is an issue

How to read the item (do this first):
- This item is an issue, not a pull request. Read the issue and its comments
  with gh (or the target forge's equivalent), and check for an existing open
  PR that already covers it before starting work.
SECTION
  fi
  read_item="${read_item%$'\n'}"
  cat <<PROMPT
You are the hive scanner agent running as a Clanker farm worker.

Read the scanner policy at ${POLICY} and follow it exactly, with one
substitution: the hive already selected and claimed this item, so you work
exactly one item and take no other work. The claim is held for this turn and
released when it ends.

Item: ${repo}#${number}
Title: ${title:-unknown}
URL: ${url:-unknown}
Lane: ${source:-scanner}
Outcome file: ${TURN_OUTCOME_FILE:-unknown}
${read_item}

Hard rules:
- Work ONLY this item. Do not list, filter or redirect the lane; the hive owns
  prioritisation and another worker has the next item.
- Deliver the change as a pull request from the contributor identity, signed off
  DCO-safe (git commit -s), following the target repository's own AGENTS.md /
  CLAUDE.md, PR title and base-branch rules.
- Sign off only as the committer (git commit -s does that); never add a
  Signed-off-by line for a model, a tool or another person (including a
  third-party DCO remediation), and never state an approval you cannot cite.
- For a pull-request item, commit to its branch only when the PR was authored
  by this farm's own login (${SELF_LOGIN:-unknown}) — the lane hands
  author-owned rework to the owner's workers for exactly that, and a commit
  from the same identity keeps the sign-off DCO-safe under the squash. For any
  other author, address the review asks as a PR comment or GitHub suggestion,
  leave the author to apply it, and report not_writable (below).
- Never merge, never approve, never close the issue yourself, and never push to
  a branch this hive did not author. The hive records the result on the forge.
- Respect hold labels: an item labelled hold, on-hold, hold/review,
  hive-pause/<hive-id> or do-not-merge is released untouched.
- If the item is not agent work (already fixed, needs a person, duplicate,
  out of scope), report that instead of forcing a change.
- When you can do nothing with the item, do not exit as a silent no-op: write
  ONE line to the Outcome file named above and stop. The hive then asks the
  owner with your sentence and stops offering the item until something changes,
  so write that sentence for a reader who has not seen this turn.
  For a pull request:
    superseded <owner/repo>#<n>    its change already landed through that
                                   MERGED pull request (same base branch).
                                   Check EVERY commit of the branch against the
                                   base tip, not only the merge message; if one
                                   is missing, it is not superseded
    not_writable <what is owed>    it still needs a push and you may not push
                                   to its branch
    no_work_needed <one-line why>  it needs no change at its current head
  For an issue:
    no_work_needed <one-line why>  nothing is left to do; name the merged pull
                                   request that did it
    blocked <owner/repo>#<n> <why> it waits for that open issue or pull request,
                                   your own included. Start with it: the hive
                                   offers this issue again when it closes
    blocked <one-line why>         the next step is a person's or is outside
                                   this repository
  The hive verifies a superseded report itself, then closes the pull request
  or asks the owner once.
- Do not invent evidence: if you cannot verify something, say so.

When the work is delivered, or you have decided the item is not agent work,
stop. Exit with 0 for work delivered and non-zero for a failed turn; the worker
releases the claim either way, with the outcome recorded.
PROMPT
}

build_prompt() {
  local repo="$1" number="$2" sha="$3" title="$4" url="$5" source="$6"
  if [[ "$ROLE" == "scanner" ]]; then
    build_scanner_prompt "$repo" "$number" "$sha" "$title" "$url" "$source"
    return
  fi
  if [[ "$FANOUT" == "1" ]]; then
    build_fanout_prompt "$repo" "$number" "$sha"
    return
  fi
  cat <<PROMPT
You are the hive reviewer agent running as a local Clanker worker.

Read the reviewer policy at ${POLICY} and follow it exactly, with one
substitution: everywhere the policy says hive-review, use
${ROOT_DIR}/bin/hive-review-verdict.sh (see Hard rules). The pod-only command submits
through a directory that only exists inside the hive pod.

Review exactly one pull request: ${repo}#${number} at head ${sha}. Do not pick
other work. Another worker cannot claim this PR while you hold the claim, so do
not wait for a second reviewer.

How to read the pull request (do this first):
- Read the diff and the checks from the hive, not from gh:
    ${ROOT_DIR}/bin/hive-pr-read.sh --repo ${repo} --number ${number} --head ${sha}
  It returns the current head, the changed files with their patch hunks, and
  the check summary, served by the hive's own App credential. This is the
  default read and it costs the shared GitHub budget nothing.
- Use gh (or hive-gh on a non-GitHub forge) or a clone ONLY for a fact the
  endpoint cannot supply: the repository at merge-base, a file the diff does
  not touch, the callers of a changed function, a linked issue and its
  comments, or the compare from an earlier reviewed head. If the payload says
  patch_missing, files_truncated or checks.state none and you need that fact,
  gh is the fallback.
- If the payload reports head_mismatch, the PR moved since this row was
  queued: review the current head it returned, and say in the comment that the
  row's head was stale.

Hard rules:
- Deliver the review with ${ROOT_DIR}/bin/hive-review-verdict.sh --repo ${repo}
  --number ${number} --head ${sha} --verdict-file <verdict.json> --body-file
  <comment.md>, never with gh directly. That command POSTs to the hive's
  review-verdict API and its exit status IS the delivery result: 0 means the
  hive has the verdict, 3 means the head is red and the hive refused it on
  purpose, 1 or 4 mean it was not delivered. A 409 duplicate means the verdict
  is already recorded: that is success, never a retry.
- That command HOLDS a finished verdict while the hive is restarting or rate
  limiting: it waits and sends again by itself, which can take up to ten
  minutes. Run it with a timeout at least that long and never interrupt it.
  If it was cut short or exited 1 after its retries, keep the verdict file and
  run the SAME command again; a repeat is safe. Do not re-review.
- The farm checks delivery itself after your turn. A turn that exits without
  a delivered verdict is recorded as not delivered, whatever you report.
- NEVER use ${ROOT_DIR}/bin/hive-review.sh. It writes a request file to the
  hive pod's /var/run/hive-metrics/review-requests, which nothing drains on
  this machine, so the review is silently lost (hivecommons/hive#25925); it is
  refused here and a turn that leaves a request file behind fails.
- The hive posts the comment with its App identity and appends the footer
  naming the contributor whose grant authorized it.
- The review event is COMMENT. Never APPROVE, never REQUEST_CHANGES, never merge,
  never close, never push to the PR branch, and never edit labels or titles.
- Write a structured verdict with --verdict-file and deliver your main
  judgement (correctness for a defect review, intent-alignment for a scope
  review) in a single call carrying the full comment. That one call records one
  perspective and posts its one comment, which is the right shape for a
  single-perspective turn. A clean PR still gets a full verdict; skip a verdict
  only if you genuinely could not read the PR, and say so in your exit message.
- If you judge the PR from more than one perspective, deliver each one as it
  finishes with --verdict-file <one.json> --defer-comment (recorded, no
  comment), and the last one plainly with --body-file. The hive's
  "Review n/5" chevrons then advance 1/5, 2/5, 3/5, 4/5, 5/5 while you work,
  and it still posts ONE aggregated comment at the end. Never make one
  POSTING call per perspective.
- If you cannot verify a finding, say so or drop it. Do not invent evidence.

When the review is posted and the verdict is recorded, exit.
PROMPT
}

# build_fanout_prompt is the opt-in fan-out variant
# (HIVE_REVIEWER_FARM_FANOUT=1). The worker stays the only publisher: it
# spawns one read-only sub-agent per configured perspective, collects their
# verdict objects, and delivers each one with --defer-comment as it arrives,
# so the hive's "Review n/5" chevrons advance while the turn works; the last
# perspective is submitted with the review body, and the hive posts exactly
# one aggregated comment then. Read-only sub-agents cannot double-post because
# they have no delivery path at all.
build_fanout_prompt() {
  local repo="$1" number="$2" sha="$3"
  cat <<PROMPT
You are the hive reviewer agent running as a local Clanker worker, in fan-out
mode.

Read the reviewer policy at ${POLICY} and follow it exactly, with one
substitution: everywhere the policy says hive-review, use
${ROOT_DIR}/bin/hive-review-verdict.sh (see below). The pod-only command
submits through a directory that only exists inside the hive pod.

Review exactly one pull request: ${repo}#${number} at head ${sha}. Do not pick
other work. Another worker cannot claim this PR while you hold the claim.

Fan-out:
- Spawn ONE sub-agent per perspective this hive configured, one perspective
  each. Run them concurrently. The perspective list is the one the reviewer
  policy names and the one the hive asks for on this PR; a sub-agent with no
  perspective is not useful.
- Give each sub-agent the PR, the head, the policy, and the perspective it
  owns. Each returns ONE JSON verdict object in the policy's schema, with
  "perspective" set to its perspective. A perspective that found nothing still
  returns an object with "verdict":"approve", "findings":[], and a one-line
  summary saying what it checked.
- Every sub-agent is READ-ONLY. State this in each sub-agent's prompt:
  it may read the repository, the PR diff, the changed files and the CI
  results, and it must NOT run gh, must NOT run ${ROOT_DIR}/bin/hive-review.sh,
  must NOT run ${ROOT_DIR}/bin/hive-review-verdict.sh, and must NOT post,
  comment, label, review, approve, merge or close anything. Its only output is
  its JSON verdict, handed back to you. It has no delivery path and must not
  look for one.

You are the only process that publishes. There is exactly ONE delivery path,
and it is the hive's HTTP verdict API:
- Collect the reports. Drop or re-ask any report that is not valid JSON, names
  another PR or head, or repeats a perspective. A missing perspective is worse
  than a slow one.
- Deliver each perspective THE MOMENT its sub-agent returns, so the hive's
  "Review n/5" chevrons advance 1/5, 2/5, 3/5, 4/5, 5/5 while you are still
  working instead of sitting at 0/5:
    ${ROOT_DIR}/bin/hive-review-verdict.sh --repo ${repo} --number ${number} --verdict-file <one-perspective.json> --defer-comment
  That call POSTs the perspective to the hive and records it, and posts
  nothing. For the perspective that finishes LAST, write the review body (one
  labelled paragraph per perspective) and submit it WITHOUT --defer-comment:
    ${ROOT_DIR}/bin/hive-review-verdict.sh --repo ${repo} --number ${number} --verdict-file <last-perspective.json> --body-file <review.md>
  The hive posts its ONE aggregated comment at that point, covering every
  perspective recorded on the head, and the footer names the contributor
  whose grant authorized it. Never make one POSTING call per perspective:
  that posts one comment per perspective and spends the PR's verdict slots.
- The script's exit status IS the delivery result. 0 means the hive has the
  verdict (recorded now, or already recorded at this head: a 409 duplicate is
  success, not a retry). 3 means the head's gating check is red: the hive
  refused the verdict on purpose, so report that and do NOT retry the same
  head. 1 or 4 means it was not delivered. Never report success on anything
  but exit 0.
- The script HOLDS a finished verdict while the hive is restarting or rate
  limiting: it waits and sends again by itself, which can take up to ten
  minutes. Run it with a timeout at least that long and never interrupt it.
  If it was cut short or exited 1 after its retries, keep the verdict file and
  run the SAME command again; a repeat is safe. Do not re-review.
- The farm checks delivery itself after your turn. A turn that exits with a
  perspective undelivered is recorded as not delivered, whatever you report.
- NEVER write a review request to a spool directory. ${ROOT_DIR}/bin/hive-review.sh
  writes /var/run/hive-metrics/review-requests, which only a hive process
  drains, and this host has none: the file sits there forever and the verdict
  is lost (hivecommons/hive#25925). Writing it is refused here, and a turn
  that leaves a request file behind is a FAILED turn.
- If the hive predates --defer-comment (the script says so and refuses), do
  not retry it: collect every verdict and submit the whole set once with
  --verdicts-file, which is today's single combined call.
- A head that already carries one or more recorded perspectives is NOT a reason
  to skip the review. Judge every configured perspective anyway and submit the
  whole array in ONE call: the hive records the perspectives that are new and
  reports the ones it already had as skipped. Stopping because one perspective
  exists leaves the rest of the set permanently unrecorded, which is exactly the
  state that pins a PR at one of five forever.

Hard rules for you, unchanged:
- The review event is COMMENT. Never APPROVE, never REQUEST_CHANGES, never
  merge, never close, never push to the PR branch, and never edit labels or
  titles.
- If you cannot verify a finding, say so or drop it. Do not invent evidence.

When the review is posted and the array is recorded, exit.
PROMPT
}

# review_spool_dir <worker id> — this worker's private spool path. One helper so
# the writer (run_review exports it to the agent) and the watcher
# (spooled_requests) can never name two different directories, which would
# hide exactly the file this check exists to find.
review_spool_dir() {
  printf '%s/review-spool/%s' "$STATE" "${1:-worker}"
}

# review_delivery_log <worker id> — the file hive-review-verdict.sh appends one
# JSON line to for every delivery outcome of this worker's current turn
# (HIVE_REVIEW_DELIVERY_LOG). One helper, for the same reason as
# review_spool_dir: the writer and the reader must name the same file.
review_delivery_log() {
  printf '%s/review-delivery/%s.jsonl' "$STATE" "${1:-worker}"
}

# scanner_turn_outcome <worker id> — the file a scanner turn's agent writes
# its structured outcome to: ONE line, `superseded <owner/repo>#<n>` or
# `no_work_needed <one-line why>`, for a pull-request item with nothing left
# to push (see read_scanner_turn_outcome). One helper, for the same reason as
# review_delivery_log: the writer (the prompt, which names the path) and the
# reader (worker_once, after the turn) must name the same file.
scanner_turn_outcome() {
  printf '%s/scanner-outcome/%s' "$STATE" "${1:-worker}"
}

# read_scanner_turn_outcome <worker id> reads the one line the scanner turn's
# agent may leave in its outcome file and sets TURN_OUTCOME (completed,
# superseded, no_work_needed, not_writable or blocked) and TURN_OUTCOME_ARG
# (the superseding pull request, or the reason). Anything else in the file, including `superseded`
# with nothing named, is an ordinary completed turn: the hub acts only on an
# outcome it can check. Mirrors bin/scanner-worker.sh's read_turn_outcome so
# the two scanner entrypoints report the same words.
read_scanner_turn_outcome() {
  local line="" word rest f
  TURN_OUTCOME="completed"
  TURN_OUTCOME_ARG=""
  f="$(scanner_turn_outcome "${1:-}")"
  [[ -r "$f" ]] || return 0
  IFS= read -r line <"$f" || true
  rm -f "$f" 2>/dev/null || true
  read -r word rest <<<"$line" || true
  case "$word" in
    superseded)
      [[ -n "$rest" ]] || return 0
      TURN_OUTCOME="superseded"
      TURN_OUTCOME_ARG="${rest%% *}"
      ;;
    no_work_needed|not_writable|blocked)
      TURN_OUTCOME="$word"
      TURN_OUTCOME_ARG="$rest"
      ;;
  esac
}

# review_turn_dir <worker-id> prints the worker's private directory for one
# reviewer turn's credentials.
review_turn_dir() { printf '%s/review-turn/%s' "$STATE" "${1:-worker}"; }

# turn_scratch_dir <worker-id> prints the directory one turn's clones and
# temporary files go to. It is the turn's TMPDIR, the prompt names it, and it
# goes when the turn ends (hivecommons/hive#29083): review turns used to
# clone into /tmp and leave every clone there until the node ran out of disk.
turn_scratch_dir() { printf '%s-scratch' "$(review_turn_dir "$1")"; }

# turn_scratch_note <scratch dir> prints the prompt note that tells the agent
# where its clones and temporary files go: the scratch directory, its TMPDIR.
turn_scratch_note() {
  cat <<NOTE
Where to put files:
- Put every clone, worktree and temporary file under this directory (it is also
  \$TMPDIR), never directly in /tmp or your home directory:
    $1
  It is deleted when this turn ends.
NOTE
}

# remove_tree <dir> removes a tree that may hold read-only directories, such as
# a Go module cache. A leftover is logged and never fails a turn.
remove_tree() {
  [[ -e "$1" || -L "$1" ]] || return 0
  rm -rf -- "$1" 2>/dev/null && return 0
  chmod -R u+rwX -- "$1" 2>/dev/null || true
  rm -rf -- "$1" 2>/dev/null || log "could not remove $1"
}

# sweep_checkouts removes leftover git checkouts from SWEEP_DIR: its entries
# that are a checkout or hold one directly, hidden ones included. Never one
# this worker runs from or keeps its state in.
sweep_checkouts() {
  [[ -n "$SWEEP_DIR" && -d "$SWEEP_DIR" ]] || return 0
  local entry real keep dir found
  # The dot patterns also match . and ..; the case guards keep those out.
  for entry in "$SWEEP_DIR"/*/ "$SWEEP_DIR"/.*/; do
    entry="${entry%/}"
    case "${entry##*/}" in .|..) continue ;; esac
    [[ -d "$entry" && ! -L "$entry" && -O "$entry" ]] || continue
    found=0
    for dir in "$entry" "$entry"/* "$entry"/.*; do
      case "${dir##*/}" in .|..) continue ;; esac
      [[ ! -e "$dir/.git" ]] || { found=1; break; }
    done
    (( found )) || continue
    real="$(cd "$entry" 2>/dev/null && pwd -P)" || continue
    for keep in "$ROOT_DIR" "$WORKDIR" "$STATE" "${HOME:-/}" "$PWD"; do
      keep="$(cd "$keep" 2>/dev/null && pwd -P)" || continue
      [[ "$keep/" != "$real/"* ]] || continue 2
    done
    remove_tree "$entry"
  done
}

# end_turn_files <scratch dir> <turn's exit status> clears what the turn left.
# A review has nothing to keep. A turn that pushes and did not end well may
# hold work that was not pushed: its files stay until the next turn starts.
end_turn_files() {
  [[ "$ROLE" == "reviewer" || "$2" == 0 ]] || return 0
  remove_tree "$1"
  sweep_checkouts
}

# review_turn_check <worker-id> - whether a reviewer turn could start here and
# sign in to its model: asked before any pull request is claimed. Builds the
# turn's environment once, for no repository, and removes it again.
review_turn_check() {
  local dir broker_dir="" rc=0
  dir="$(review_turn_dir "$1")"
  review_turn_ready || return 1
  if [[ -z "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]]; then
    broker_dir="$dir-broker"
    review_turn_broker_start "$broker_dir" hive/startup-check "$(turn_token_file "$1")" || rc=1
  fi
  if [[ "$rc" == 0 && -z "${HIVE_REVIEWER_FARM_AGENT_CMD:-}" ]]; then
    (
      unset HIVE_REVIEWER_TOKEN HIVE_SCANNER_TOKEN HIVE_SCANNER_TOKEN_FILE
      review_turn_env "$dir" "$broker_dir" hive/startup-check || exit 1
      review_turn_backend_ready "${HIVE_REVIEWER_FARM_AGENT_BIN:-claude}"
    ) || rc=1
  fi
  rm -rf "$dir" "$STATE/turn-token-$1"
  [[ -z "$broker_dir" ]] || review_turn_broker_stop "$broker_dir"
  return "$rc"
}

# turn_token_file <worker-id> prints the file a review turn's broker reads the
# worker's token from: the worker's own token file, or, when the worker was
# given the token itself, a private copy under the state directory (removed in
# cleanup_worker). The turn is not told this path.
turn_token_file() {
  local copy="$STATE/turn-token-$1"
  if [[ -z "${HIVE_REVIEWER_TOKEN:-}" ]]; then
    printf '%s' "${HIVE_REVIEWER_TOKEN_FILE:-$HOME/.config/hive/reviewer-token}"
    return
  fi
  ( umask 077 && printf '%s' "$HIVE_REVIEWER_TOKEN" >"$copy" )
  printf '%s' "$copy"
}

run_review() {
  local repo="$1" number="$2" sha="$3" title="$4" url="$5" source="$6" id="${7:-${WORKER_ID:-}}" prompt
  # A scanner turn's structured outcome (superseded / no_work_needed, for a
  # pull request with nothing left to push) is ONE line in a per-worker file
  # the prompt names, exactly as bin/scanner-worker.sh does it: the farm
  # cannot read the forge, so the agent's own line is the only channel for
  # the outcome the hub withholds the head on (clanker_lane_no_work.go).
  # Like the delivery log, it starts empty every turn: an outcome left by an
  # earlier turn must never count for this one.
  TURN_OUTCOME_FILE=""
  if [[ "$ROLE" == "scanner" ]]; then
    TURN_OUTCOME_FILE="$(scanner_turn_outcome "$id")"
    mkdir -p "$(dirname "$TURN_OUTCOME_FILE")"
    : >"$TURN_OUTCOME_FILE"
  fi
  prompt="$(build_prompt "$repo" "$number" "$sha" "$title" "$url" "$source")"
  # A reviewer turn only reads GitHub. A scanner turn pushes, and a brokered
  # one already holds no credential.
  local read_only=0
  [[ "$ROLE" == "scanner" ]] || clanker_broker_enabled || read_only=1
  if clanker_broker_enabled; then
    prompt+=$'\n\n'"$(clanker_broker_prompt_note)"
  elif (( read_only )); then
    prompt+=$'\n\n'"$(review_turn_prompt_note "$repo")"
  fi
  local scratch
  scratch="$(turn_scratch_dir "$id")"
  remove_tree "$scratch"
  if ( umask 077 && mkdir -p "$scratch" ); then
    prompt+=$'\n\n'"$(turn_scratch_note "$scratch")"
  else
    log "could not create $scratch; the turn uses the default temporary directory"
    scratch=""
  fi
  # There is no spool on this path (hivecommons/hive#25925). The off-pod
  # reviewer delivers over HTTP and the verdict API's answer is the completion
  # signal, so the farm hard-disables the spool shim for the agent
  # (bin/hive-review.sh refuses when HIVE_REVIEW_SPOOL_DISABLED=1) and points
  # the spool dir at a per-worker state path instead of the shared
  # /var/run/hive-metrics one. A file appearing there is therefore impossible
  # to miss: worker_once counts it after the turn and FAILS the turn, so a
  # turn can never report "finished" while its verdict sat in a file.
  export HIVE_REVIEW_SPOOL_DISABLED=1
  export HIVE_REVIEW_REQUEST_DIR="$(review_spool_dir "$id")"
  rm -rf "$HIVE_REVIEW_REQUEST_DIR"
  mkdir -p "$HIVE_REVIEW_REQUEST_DIR"
  # The verdict client's exit status is seen only by the agent. The farm must
  # know for itself whether the turn delivered, so the client records every
  # delivery outcome in this per-turn file and worker_once reads it after the
  # turn (hivecommons/hive#25963). It starts empty every turn: an outcome left
  # by an earlier turn must never count for this one. A scanner turn writes
  # nothing here — its result lands on the forge — so worker_once reads the
  # log for the reviewer role only.
  # A reviewer turn's own commands (hive-pr-read.sh, hive-review-verdict.sh)
  # read the token from a file. The environment never carries the token, but it
  # must name the file: with the path stripped the commands looked only in
  # ~/.config/hive/reviewer-token, and a worker whose token is mounted
  # elsewhere (every generated pod) reviewed in full and could deliver nothing.
  # review_turn_env names a file that cannot write: the operator's read-only
  # token, or the key of the turn's read-only broker, never the worker's own
  # token (hivecommons/hive#27876). A scanner turn has no such command and
  # gets no path.
  local turn_dir turn_broker_dir=""
  turn_dir="$(review_turn_dir "$id")"
  export HIVE_REVIEW_DELIVERY_LOG="$(review_delivery_log "$id")"
  mkdir -p "$(dirname "$HIVE_REVIEW_DELIVERY_LOG")"
  : >"$HIVE_REVIEW_DELIVERY_LOG"
  # The token is for the farm's own gate and queue reads only. Never hand it
  # to the lane agent. Both entrypoints' token names are stripped, not only
  # the reviewer's: a machine running this farm beside bin/scanner-worker.sh
  # can export HIVE_SCANNER_TOKEN(HIVE_SCANNER_TOKEN_FILE) too, and the
  # scanner agent is the one turn that processes untrusted lane text.
  #
  # The agent runs as a background job the worker waits on. bash runs a trap
  # only after a FOREGROUND child exits, so an agent in the foreground made a
  # SIGTERM wait for the whole review turn: the pod's grace period ran out
  # first and the worker was killed with its claim and presence row in place.
  # `wait` is interruptible, so the stop trap runs at once and ends the turn
  # (stop_agent). stdin is passed through as the foreground agent had it.
  local rc=0
  AGENT_PID=""
  local turn_env=(-u HIVE_REVIEWER_TOKEN -u HIVE_SCANNER_TOKEN -u HIVE_SCANNER_TOKEN_FILE)
  if (( read_only )); then
    if [[ -z "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]]; then
      turn_broker_dir="$turn_dir-broker"
      # The scratch directory is already this turn's: leave nothing of it
      # behind on the way out either.
      review_turn_broker_start "$turn_broker_dir" "$repo" "$(turn_token_file "$id")" ||
        { remove_tree "$scratch"; return 78; }
    fi
  else
    turn_env+=(-u HIVE_REVIEWER_TOKEN_FILE)
  fi
  local agent_cmd
  if [[ -n "${HIVE_REVIEWER_FARM_AGENT_CMD:-}" ]]; then
    agent_cmd=("$HIVE_REVIEWER_FARM_AGENT_CMD" "$prompt")
  else
    agent_attribution_args "${HIVE_REVIEWER_FARM_AGENT_BIN:-claude}"
    clanker_broker_agent_args "${HIVE_REVIEWER_FARM_AGENT_BIN:-claude}"
    agent_cmd=("$BIN_DIR/agent-launch.sh" --exec "${HIVE_REVIEWER_FARM_AGENT_BIN:-claude}"
      ${CLANKER_BROKER_AGENT_ARGS[@]+"${CLANKER_BROKER_AGENT_ARGS[@]}"}
      ${AGENT_ATTRIBUTION_ARGS[@]+"${AGENT_ATTRIBUTION_ARGS[@]}"} -p "$prompt")
  fi
  # The subshell keeps the turn's environment out of the worker's, and both
  # execs keep AGENT_PID the agent's own.
  (
    if (( read_only )); then
      review_turn_env "$turn_dir" "$turn_broker_dir" "$repo" || exit 78
    fi
    [[ -z "$scratch" ]] || export TMPDIR="$scratch"
    HIVE_REVIEW_MODEL="$(review_turn_model "${HIVE_REVIEWER_FARM_AGENT_BIN:-claude}" "${HIVE_REVIEWER_FARM_AGENT_CMD:-}")"
    export HIVE_REVIEW_MODEL
    exec env "${turn_env[@]}" "${agent_cmd[@]}"
  ) <&0 &
  AGENT_PID=$!
  wait "$AGENT_PID" || rc=$?
  AGENT_PID=""
  rm -rf "$turn_dir"
  end_turn_files "$scratch" "$rc"
  [[ -z "$turn_broker_dir" ]] || review_turn_broker_stop "$turn_broker_dir"
  return "$rc"
}

# stop_agent — end the agent turn this worker is running: SIGTERM to the agent
# and its direct children, AGENT_STOP_GRACE_SEC for it to exit, then SIGKILL.
# A stopped worker must not leave a reviewer running that would deliver a
# verdict (and refresh the presence row) after the sign-off.
stop_agent() {
  local pid="${AGENT_PID:-}" waited=0 limit
  [[ -n "$pid" ]] || return 0
  AGENT_PID=""
  kill -0 "$pid" 2>/dev/null || return 0
  if command -v pkill >/dev/null 2>&1; then
    pkill -TERM -P "$pid" 2>/dev/null || true
  fi
  kill -TERM "$pid" 2>/dev/null || true
  # Whole poll ticks, so the loop needs no fractional arithmetic.
  limit="$(awk -v grace="$AGENT_STOP_GRACE_SEC" -v tick="$AGENT_STOP_POLL_SEC" 'BEGIN { printf "%d", grace / tick }')"
  while kill -0 "$pid" 2>/dev/null && (( waited < limit )); do
    sleep "$AGENT_STOP_POLL_SEC"
    waited=$((waited + 1))
  done
  if kill -0 "$pid" 2>/dev/null; then
    if command -v pkill >/dev/null 2>&1; then
      pkill -KILL -P "$pid" 2>/dev/null || true
    fi
    kill -KILL "$pid" 2>/dev/null || true
  fi
  wait "$pid" 2>/dev/null || true
}

# nap <seconds> — a sleep the stop trap can interrupt. A foreground `sleep`
# defers the trap until it returns, so a worker idling through POLL_SEC (60 s
# by default) outlived its pod's grace period before it could sign off.
NAP_PID=""
nap() {
  sleep "$1" &
  NAP_PID=$!
  wait "$NAP_PID" 2>/dev/null || true
  NAP_PID=""
}

# spooled_requests prints the request files a reviewer turn left in this
# worker's private spool. Any file at all is a verdict that was written and
# never posted: the reviewer believed it had submitted, nothing drained the
# file, and the PR stays unreviewed. The farm must not call that a finished
# turn (the measured defect in hivecommons/hive#25925: 31 requests, 0 results).
spooled_requests() {
  local dir f
  dir="$(review_spool_dir "${1:-}")"
  [[ -d "$dir" ]] || return 0
  for f in "$dir"/*.json; do
    [[ -e "$f" ]] || continue
    printf '%s\n' "$f"
  done
}

# delivery_summary <worker id> <repo> <number> — what the verdict client
# recorded for this turn's PR, as three tab-separated fields:
#   delivered    outcomes that put a verdict on the hive (delivered, duplicate)
#   undelivered  failed outcomes no later delivery made good
#   last         the outcome word of the last such failure, empty when none
# A failure is made good when a LATER delivery in the same turn carried every
# perspective the failed call named (a refused report that was repaired and
# sent again, a call the agent repeated after an outage). A line that is not
# JSON, or that names another PR, is ignored: it proves nothing about this
# turn. A missing or empty file is "0 0": nothing was delivered.
delivery_summary() {
  local file summary
  file="$(review_delivery_log "${1:-}")"
  summary="$(jq -Rrn --arg repo "$2" --arg number "$3" '
    def landed: .outcome == "delivered" or .outcome == "duplicate";
    def names: (.perspectives // []) | if type == "array" then . else [] end;
    [inputs | (try fromjson catch empty) | objects
      | select(((.repo // "") | tostring | ascii_downcase) == ($repo | ascii_downcase)
               and ((.number // "") | tostring) == $number)]
    | to_entries as $entries
    | [$entries[] | select(.value | landed)] as $good
    | [$entries[] | select(.value | landed | not) | . as $failed
        | [$good[] | select(.key > $failed.key) | .value | names] as $later
        | select(($later | length) == 0 or ((($failed.value | names) - ($later | add)) | length) > 0)]
      as $lost
    | [($good | length), ($lost | length), (($lost | last | .value.outcome) // "")] | @tsv
  ' "$file" 2>/dev/null)" || summary=""
  [[ -n "$summary" ]] || summary=$'0\t0\t'
  printf '%s\n' "$summary"
}

# Release claims left by this worker ID before its new process starts work.
release_stale_claims() {
  local wid="$1" d name repo num holder
  for d in "$STATE"/claims/*/; do
    [ -d "$d" ] || continue
    name="$(basename "$d")"
    holder="$(sed -n '1p' "$d/claim" 2>/dev/null || true)"
    [ "$holder" = "$wid" ] || continue
    repo="$(printf '%s' "$name" | sed 's/_[0-9][0-9]*$//; s/_/\//')"
    num="$(printf '%s' "$name" | grep -o '[0-9][0-9]*$' || true)"
    [ -n "$repo" ] && [ -n "$num" ] || continue
    "$BIN_DIR/reviewer-claim.sh" release "$repo" "$num" "$wid" >/dev/null 2>&1 || true
  done
}

# rotation_poll_sec <lane json> prints how long to sleep before the next idle
# poll. It is POLL_SEC, except when the hive shares reviews round-robin across
# reviewer logins (hivecommons/hive#26271) and POLL_SEC would outlive the
# hive's turn bound: an idle worker counts as waiting for its login's turn
# only for that bound after a listing, so the worker then polls at the hive's
# own retry hint (`rotation.retry_after_s`) instead of never being waited for.
# The same rule as bin/scanner-worker.sh.
rotation_poll_sec() {
  local hint bound retry
  hint="$(printf '%s' "$1" | jq -r 'if (.rotation.waiting // false) then "\(.rotation.turn_pass_after_s // 0) \(.rotation.retry_after_s // 0)" else "0 0" end' 2>/dev/null || printf '0 0')"
  bound="${hint%% *}"
  retry="${hint##* }"
  if [[ "$POLL_SEC" =~ ^[0-9]+$ && "$bound" =~ ^[1-9][0-9]*$ && "$retry" =~ ^[1-9][0-9]*$ ]] && (( POLL_SEC >= bound )); then
    printf '%s\n' "$retry"
  else
    printf '%s\n' "$POLL_SEC"
  fi
}

# ROLE_REPOS_BODY and ROLE_REPOS_CODE hold the body and the HTTP status of
# GET /api/contribute/role-repos role_repos_fetch last answered.
ROLE_REPOS_BODY=""
ROLE_REPOS_CODE=""

# role_repos_fetch answers GET /api/contribute/role-repos in ROLE_REPOS_BODY
# and its HTTP status in ROLE_REPOS_CODE (000 when curl could not answer).
# Both answers are globals, not stdout: the caller reads the code after a
# FAILED fetch too, and a command substitution around the call would run this
# function in a subshell whose assignments never reach the caller — the code
# read empty and the fallback log said "(http )" with no status. The token
# rides a curl config on stdin, exactly as auth_curl carries it, so it never
# appears in the process table.
role_repos_fetch() {
  ROLE_REPOS_BODY=""
  ROLE_REPOS_CODE=""
  local out
  if out="$(printf 'header = "Authorization: Bearer %s"\n' "${TOKEN:-}" |
    curl -sS --connect-timeout 2 --max-time 15 --config - \
      --write-out '\n%{http_code}' \
      "$HIVE_URL/api/contribute/role-repos?role=$ROLE" 2>/dev/null)"; then
    ROLE_REPOS_CODE="${out##*$'\n'}"
    ROLE_REPOS_BODY="${out%$'\n'*}"
  else
    ROLE_REPOS_CODE="000"
    return 1
  fi
}

# resolve_lane_repos sets the farm's repository filter (REPOS, read by
# reviewable_rows) from the hive (hivecommons/hive#28769): the same
# GET /api/contribute/role-repos bin/scanner-worker.sh's produce adapter and
# lane filter read — every repository the hive manages for this role, minus
# those a pause holds back entirely (write-restricting settings are named in
# `restricted`, not dropped, because they hold back writes, not the review
# and fix work a farm turn is for). worker_once calls it every cycle, so a
# repository added to the hive is covered on the next poll with no
# worker-side change.
#
# The worker-side HIVE_REVIEWER_FARM_REPOS may only NARROW the hive's answer:
# a brokered farm's list is the read boundary the credential broker
# enforces, and a claim for a repository the broker does not list is a
# permanent 403 (bin/clanker-brokered-k8s.sh), so the hive's list cannot
# replace it. The narrowing is named in the log — reported, not silently
# honoured — which is the rule the issue states for a worker-side list. When
# the hive cannot be reached (or is too old to serve the route) the
# worker-side list is the fallback and the log says so.
#
# An answer that serves no repository at all is authoritative (REPOS empty
# with REPOS_HIVE_ANSWERED=1): the hive may manage nothing for this role or
# have paused everything, so no repository's row is taken and the fallback
# must not override it.
#
# Resolution lines are logged only when the resolved state changes, so a 60s
# poll does not repeat them forever.
resolve_lane_repos() {
  local body code hive_repos signature
  if [[ -n "${HIVE_REVIEWER_FARM_ROLE_REPOS_FILE:-}" ]]; then
    body="$(cat "$HIVE_REVIEWER_FARM_ROLE_REPOS_FILE" 2>/dev/null || true)"
    code=200
    [[ -n "$body" ]] || code=404
  else
    role_repos_fetch || true
    body="$ROLE_REPOS_BODY"
    code="$ROLE_REPOS_CODE"
  fi
  local refusal="" readable=0
  printf '%s' "$body" | jq -e 'type == "object"' >/dev/null 2>&1 && readable=1
  if [[ "$readable" == "1" ]]; then
    refusal="$(printf '%s' "$body" | jq -r '.refusal // ""' 2>/dev/null || true)"
  fi
  if [[ "$code" != "200" || "$readable" != "1" || -n "$refusal" ]]; then
    # Unreachable, unreadable, an older hive (404) or a refusal: the
    # worker-side list is the fallback, exactly as before the hive served
    # this route, and the log says so.
    REPOS="$REPOS_FALLBACK"
    REPOS_HIVE_ANSWERED=0
    signature="fallback|$code|$refusal|$REPOS_FALLBACK"
    if [[ "$signature" != "$LANE_REPOS_SIGNATURE" ]]; then
      if [[ -n "$refusal" ]]; then
        log "lane repository list refused by the hive ($refusal); keeping the worker-side list: ${REPOS_FALLBACK:-<none, every repository in the queue>}"
      elif [[ -n "$REPOS_FALLBACK" ]]; then
        log "lane repository list unavailable from the hive (http $code); keeping the worker-side list: $REPOS_FALLBACK"
      else
        log "lane repository list unavailable from the hive (http $code); no worker-side HIVE_REVIEWER_FARM_REPOS is set, so every repository in the queue is allowed"
      fi
      LANE_REPOS_SIGNATURE="$signature"
    fi
    return 0
  fi
  REPOS_HIVE_ANSWERED=1
  hive_repos="$(printf '%s' "$body" | jq -r '[.repos[]? | strings | select(length > 0)] | join(",")' 2>/dev/null || true)"
  local dropped=""
  if [[ -z "$REPOS_FALLBACK" ]]; then
    REPOS="$hive_repos"
  else
    # The worker-side list may only narrow: keep the managed repositories it
    # matches (owner/name, or owner/* for a whole owner — the same spelling
    # reviewable_rows matches) and name the ones it drops.
    REPOS="$(printf '%s' "$body" | jq -r --arg side "$REPOS_FALLBACK" '
      ($side | split(",") | map(gsub("^\\s+|\\s+$"; "")) | map(select(length > 0))) as $allow
      | [.repos[]? | strings | select(length > 0)]
      | map(select(. as $r | any($allow[]; . == $r
                                   or (endswith("/*") and ((.[0:-2] + "/") as $owner | $r | startswith($owner))))))
      | join(",")' 2>/dev/null || true)"
    dropped="$(printf '%s' "$body" | jq -r --arg side "$REPOS_FALLBACK" '
      ($side | split(",") | map(gsub("^\\s+|\\s+$"; "")) | map(select(length > 0))) as $allow
      | [.repos[]? | strings | select(length > 0)]
      | map(select((. as $r | any($allow[]; . == $r
                                   or (endswith("/*") and ((.[0:-2] + "/") as $owner | $r | startswith($owner))))) | not))
      | join(",")' 2>/dev/null || true)"
  fi
  signature="hive|$hive_repos|$REPOS_FALLBACK|$REPOS"
  if [[ "$signature" != "$LANE_REPOS_SIGNATURE" ]]; then
    [[ -z "$dropped" ]] || log "the worker-side HIVE_REVIEWER_FARM_REPOS narrows the hive's coverage for $ROLE; skipping managed repositories: $dropped"
    if [[ -n "$REPOS" ]]; then
      log "lane repositories from the hive: $REPOS"
    else
      log "the hive serves no repository for $ROLE: no lane item is taken"
    fi
    local restricted
    restricted="$(printf '%s' "$body" | jq -r '(.restricted // []) | map(.repo + " (" + .setting + ")") | join("; ")' 2>/dev/null || true)"
    [[ -z "$restricted" ]] || log "the hive restricts these managed repositories (a pause holds one out of the lane; the other settings hold back writes only): $restricted"
    LANE_REPOS_SIGNATURE="$signature"
  fi
  return 0
}

worker_once() {
  local id="$1" wid="worker-$1"
  TURN_FINISHED=0
  NEXT_POLL_SEC="$POLL_SEC"
  if ! gate_check; then
    log "$wid refused: $GATE_REASON"
    return 0
  fi
  # The lane's repository coverage comes from the hive every cycle
  # (hivecommons/hive#28769): a repository added to the hive is covered on
  # the next poll with no worker-side change, and one a setting restricts is
  # skipped (a pause) or named (the write-restricting settings) exactly as
  # bin/scanner-worker.sh's lists are.
  resolve_lane_repos
  local queue
  if ! queue="$(queue_json 2>/dev/null)"; then
    log "$wid could not read the $LANE_NOUN"
    return 1
  fi
  if [[ "$ROLE" == "reviewer" ]]; then
    NEXT_POLL_SEC="$(rotation_poll_sec "$queue")"
    if [[ "$NEXT_POLL_SEC" != "$POLL_SEC" ]]; then
      log "$wid next idle poll in ${NEXT_POLL_SEC}s (the hive's turn retry hint; POLL_SEC ${POLL_SEC}s is not shorter than its turn bound)"
    fi
  fi
  "$BIN_DIR/reviewer-claim.sh" prune "$CLAIM_TTL" || true

  # Unconfirmed hub claims this pass, and how many the pass may spend before
  # it stops asking a hub that is not answering.
  local pass_unconfirmed=0 pass_tries
  pass_tries="$(lane_claims_pass_tries)"
  # What a pass declines to start on an unconfirmed claim, named per role.
  local unconfirmed_noun="review"
  [[ "$ROLE" == "scanner" ]] && unconfirmed_noun="scanner turn"
  local repo number sha item_title item_url item_source
  local chosen_repo="" chosen_number="" chosen_sha="" chosen_title="" chosen_url="" chosen_source="" hub_claimed=0
  # The claim pass can take a while (every claim is a hive call), and until it
  # ends the worker holds nothing: the row says "claiming", not "idle". No
  # beat is sent for it; the presence loop's next one carries the word.
  presence_set_phase "$wid" claiming
  while IFS=$'\x1f' read -r repo number sha item_title item_url item_source; do
    [[ -n "$repo" && -n "$number" ]] || continue
    if "$BIN_DIR/reviewer-claim.sh" held "$repo" "$number"; then
      continue
    fi
    if ! "$BIN_DIR/reviewer-claim.sh" claim "$repo" "$number" "$wid" >/dev/null 2>&1; then
      continue
    fi
    # The local ledger only serializes this machine. Claim through the hub
    # before the turn: it is the one registry every machine shares.
    lane_claims_claim "$repo" "$number"
    case "$LANE_CLAIM_RESULT" in
      ok)
        hub_claimed=1
        ;;
      conflict)
        # Another machine's worker owns this PR. Release the local claim so
        # it does not shadow the hub's answer, and take the next row.
        "$BIN_DIR/reviewer-claim.sh" release "$repo" "$number" "$wid" || true
        local withheld=""
        withheld="$(printf '%s' "${LANE_CLAIMS_BODY:-}" | jq -r '.withheld_reason // ""' 2>/dev/null)" || withheld=""
        if [[ -n "$withheld" ]]; then
          # Asked for right before the turn, so a review that was completed
          # after the lane was read ends here and costs no tokens.
          log "$wid skipped $repo#$number: the hive no longer offers it ($withheld)"
        else
          log "$wid skipped $repo#$number: another holder has it in the hive"
        fi
        continue
        ;;
      at_cap)
        # This worker already holds its claim capacity (or an older hub is
        # capping the shared login). Nothing this cycle; retry after the poll.
        "$BIN_DIR/reviewer-claim.sh" release "$repo" "$number" "$wid" || true
        hub_warn_once "$wid" at_cap "the hive answered at_cap (this worker or the shared login already holds its claim capacity)"
        presence_set_phase "$wid" idle
        return 0
        ;;
      unavailable)
        if [[ "${LANE_CLAIM_WARN_KIND:-}" == "instance-unaware" ]]; then
          # An older hive keys claims on the bare login and cannot serialize
          # this login's workers across machines; the local ledger still
          # covers this machine, so continue on it, loudly — for either role:
          # it answered, and cannot serialize this login's workers whatever
          # the farm does.
          hub_warn_once "$wid" instance-unaware "hub claim for $repo#$number: ${LANE_CLAIM_WARN_DETAIL:-the hive does not key claims on the worker instance}; continuing on the local claim only, so workers on other machines may still pick the same PR until the hive is upgraded"
        elif [[ "$ROLE" != "scanner" && "$LOCAL_CLAIM_FALLBACK" == "1" ]]; then
          hub_warn_once "$wid" "${LANE_CLAIM_WARN_KIND:-unknown}" "hub claim unavailable: ${LANE_CLAIM_WARN_DETAIL:-the hub claim could not be relied on}; falling back to the local claim only because HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1 (single-machine mode), so workers on other machines may still pick the same PR"
        else
          # Fail closed. The local ledger is per machine, so a turn started
          # on it alone is a turn every other pod may be running too. A
          # scanner turn doubly so: its result lands on the forge — a pushed
          # head, a relay comment — and nothing refuses a duplicate there,
          # which is why the opt-in above stays reviewer-only.
          "$BIN_DIR/reviewer-claim.sh" release "$repo" "$number" "$wid" || true
          pass_unconfirmed=$((pass_unconfirmed + 1))
          if (( pass_unconfirmed >= pass_tries )); then
            log "$wid could not claim $repo#$number: ${LANE_CLAIM_WARN_DETAIL:-the hub claim was unavailable}; not starting the $unconfirmed_noun without a confirmed hub claim, and not asking for another row this pass"
            break
          fi
          # One row the hub did not confirm is no reason to wait on it: the
          # next row may be free, and waiting here is what left workers idle
          # beside unclaimed heads.
          log "$wid could not claim $repo#$number: ${LANE_CLAIM_WARN_DETAIL:-the hub claim was unavailable}; not starting the $unconfirmed_noun without a confirmed hub claim, trying the next candidate"
          continue
        fi
        ;;
    esac
    chosen_repo="$repo"; chosen_number="$number"; chosen_sha="$sha"
    chosen_title="$item_title"; chosen_url="$item_url"; chosen_source="$item_source"
    break
  done < <(printf '%s' "$queue" | lane_claims_order | farm_source_rows | reviewable_rows)

  if [[ -z "$chosen_repo" ]]; then
    # The pass took nothing: the worker is idle until its next poll.
    presence_set_phase "$wid" idle
    if (( pass_unconfirmed > 0 )); then
      # The whole pass confirmed no claim. A row another holder has (409) is
      # an answer and never counts here; only unconfirmed claims do.
      log "$wid confirmed no hub claim this pass ($pass_unconfirmed unconfirmed); backing off, then reading the lane again"
      return "$CLAIM_UNCONFIRMED"
    fi
    log "$wid found no reviewable $ITEM_NOUN"
    return 0
  fi

  # Re-check immediately before the review turn: a grant revoked between the
  # cycle's first check and the claim must not get one more review.
  if ! gate_check; then
    log "$wid refused after claim: $GATE_REASON; releasing $chosen_repo#$chosen_number"
    "$BIN_DIR/reviewer-claim.sh" release "$chosen_repo" "$chosen_number" "$wid" || true
    if [[ "$hub_claimed" == "1" ]]; then
      lane_claims_release "$chosen_repo" "$chosen_number" abandoned
    fi
    # The claim is gone, so the worker holds nothing: say idle, not the
    # "claiming" set before the pass, or the All-agents row keeps claiming.
    presence_set_phase "$wid" idle
    return 0
  fi

  CURRENT_REPO="$chosen_repo"
  CURRENT_NUMBER="$chosen_number"
  CURRENT_HUB_CLAIMED="$hub_claimed"
  local claim_note=""
  [[ "$hub_claimed" == "1" ]] && claim_note=" (hub claim held)"
  log "$wid claimed $chosen_repo#$chosen_number at ${chosen_sha:-unknown-head}$claim_note"

  # Announce the claimed PR at once; the presence loop keeps it fresh and
  # clears it when the turn ends. The hive lists this worker in "All agents"
  # with its active item; presence is display-only and never a claim.
  presence_set_item "$wid" "$chosen_repo" "$chosen_number" "$chosen_sha"
  # A reviewer turn sits "reviewing" (the verdict client later says
  # "delivering"); a scanner turn delivers no verdict, so its word is
  # "working" for the whole turn.
  if [[ "$ROLE" == "scanner" ]]; then
    presence_set_phase "$wid" working
  else
    presence_set_phase "$wid" reviewing
  fi
  presence_beat "$wid"

  # Keep the claim fresh for the whole turn. Without this a review longer than
  # CLAIM_TTL would be pruned and another worker could claim the same PR. The
  # hub claim is renewed at a third of the lifetime the hive granted (its
  # answer carries the live claim_ttl_s), which can be far shorter than the
  # local TTL.
  RENEW_PID=""
  # An explicit RENEW_SEC is clamped to that third, never left slower.
  local renew_sec
  renew_sec="$(lane_claims_heartbeat_sec "$RENEW_SEC" "$RENEW_SEC_EXPLICIT" "$hub_claimed" "$LANE_CLAIM_JSON")"
  if (( CLAIM_TTL > 0 )) || [[ "$hub_claimed" == "1" ]]; then
    (
      # The renewer must not outlive its worker: a worker killed with SIGKILL
      # (no trap runs) leaves this subshell orphaned, and an orphan that kept
      # renewing would hold the hub claim — and so the PR — away from the
      # whole fleet forever. The parent check stops it within one tick.
      parent=$$
      while sleep "$renew_sec"; do
        kill -0 "$parent" 2>/dev/null || exit 0
        if [[ "$hub_claimed" == "1" ]]; then
          # The hub lease renews FIRST: with CLAIM_TTL=0 another worker's
          # prune deletes the local claim mid-turn, and gating the hub
          # renewal on the local renew would stop this loop before the hub
          # was ever asked — the lease would lapse and another machine take
          # the PR over mid-turn. The hub claim is what serializes the
          # fleet; the local ledger only adds same-machine locking.
          if ! lane_claims_renew "$chosen_repo" "$chosen_number"; then
            # A new commit replaced the head under review: the verdict could
            # no longer be recorded, so end the turn instead of finishing it.
            if [[ "$(printf '%s' "${LANE_CLAIMS_BODY:-}" | jq -r '.withheld_reason // ""' 2>/dev/null)" == "$REVIEW_HEAD_MOVED" ]]; then
              kill -USR1 "$parent" 2>/dev/null || true
            fi
            exit 0
          fi
        fi
        if ! "$BIN_DIR/reviewer-claim.sh" renew "$chosen_repo" "$chosen_number" "$wid" >/dev/null 2>&1; then
          # The local ledger claim is gone (with CLAIM_TTL=0, another
          # worker's prune deletes it mid-turn). With the hub lease held,
          # keep beating: the hub claim still serializes every worker. A
          # local-only claim has no second lock, so its renewer stops.
          [[ "$hub_claimed" == "1" ]] || exit 0
        fi
      done
    ) &
    RENEW_PID=$!
  fi

  local review_rc=0
  run_review "$chosen_repo" "$chosen_number" "$chosen_sha" "$chosen_title" "$chosen_url" "$chosen_source" "$id" || review_rc=$?

  # Delivery is a fact the farm checks, not something it takes from the
  # agent's exit status — for the REVIEWER role. A reviewer turn's whole
  # result is the verdict it posts through bin/hive-review-verdict.sh, so the
  # farm verifies that delivery for itself: the verdict client's refusals are
  # seen only by the agent, and an agent that exits 0 after a refused or
  # unreachable POST used to be logged as finished and released as completed
  # (hivecommons/hive#25963). A scanner turn delivers no verdict at all — its
  # result lands on the forge (a pushed PR head, a relay comment) — so both
  # checks below are reviewer-only and the scanner turn's exit status is its
  # signal, exactly as bin/scanner-worker.sh treats it.
  local delivered_n=0 undelivered_n=0 last_failure="" release_outcome="failed"
  if [[ "$ROLE" != "scanner" ]]; then
    # A turn that left review requests in the spool did NOT deliver its
    # verdict, whatever the agent exited with. Fail the turn so the claim is
    # released and the PR is offered again, and say exactly why: silence here
    # is the defect this check exists to end (hivecommons/hive#25925).
    local spooled
    spooled="$(spooled_requests "$id")"
    if [[ -n "$spooled" ]]; then
      local spooled_n
      spooled_n="$(printf '%s\n' "$spooled" | wc -l | tr -d ' ')"
      log "$wid DELIVERY FAILED for $chosen_repo#$chosen_number: the turn left $spooled_n review request file(s) in the spool ($HIVE_REVIEW_REQUEST_DIR) instead of POSTing the verdict; nothing drains that directory, so the review was not recorded. The verdict must be delivered with hive-review-verdict.sh."
      [[ "$review_rc" == "0" ]] && review_rc="$TURN_NOT_DELIVERED"
    fi

    # The turn is finished only when the client recorded a delivery for THIS
    # PR and no perspective was left undelivered.
    IFS=$'\t' read -r delivered_n undelivered_n last_failure < <(delivery_summary "$id" "$chosen_repo" "$chosen_number") || true
    delivered_n="${delivered_n:-0}"; undelivered_n="${undelivered_n:-0}"
    if [[ "$review_rc" == "0" ]]; then
      if (( delivered_n == 0 )); then
        log "$wid NOT DELIVERED for $chosen_repo#$chosen_number: the agent exited 0 but hive-review-verdict.sh recorded no delivered verdict for this PR (last outcome: ${last_failure:-none, the command never reported one}); the review is not on the hive, so the turn is not finished"
        review_rc="$TURN_NOT_DELIVERED"
      elif (( undelivered_n > 0 )); then
        log "$wid NOT DELIVERED for $chosen_repo#$chosen_number: $delivered_n verdict call(s) were delivered but $undelivered_n were not (last outcome: ${last_failure:-unknown}); the head's coverage is incomplete, so the turn is not finished"
        review_rc="$TURN_NOT_DELIVERED"
      fi
    fi
    [[ "$review_rc" == "$TURN_NOT_DELIVERED" ]] && release_outcome="not_delivered"
  fi

  # The turn is over (finished or failed): clear the reported item at once so
  # the row shows idle. The row itself lapses with its TTL if the worker stops.
  presence_clear_item "$wid"
  presence_beat "$wid"

  if [[ -n "$RENEW_PID" ]]; then
    if kill "$RENEW_PID" 2>/dev/null; then
      wait "$RENEW_PID" 2>/dev/null || true
    fi
    RENEW_PID=""
  fi

  if [[ "$review_rc" == "0" ]]; then
    # A scanner turn's own account of "nothing left to push" is one line the
    # agent left in the outcome file the prompt named; it becomes the hub
    # release's outcome, exactly as bin/scanner-worker.sh reports it. The hub
    # verifies a superseded report against the forge and withholds the head
    # from the fix lanes (clanker_lane_no_work.go), so the row is not
    # re-offered to another worker for another full turn over work already
    # judged done (hivecommons/hive#25896 review). A reviewer turn has no
    # outcome file; its result is the delivered verdict, so it stays
    # "completed".
    local turn_outcome="completed" turn_outcome_arg=""
    if [[ "$ROLE" == "scanner" ]]; then
      read_scanner_turn_outcome "$id"
      turn_outcome="$TURN_OUTCOME"
      turn_outcome_arg="$TURN_OUTCOME_ARG"
      log "$wid finished $chosen_repo#$chosen_number (outcome=$turn_outcome${turn_outcome_arg:+: $turn_outcome_arg})"
    else
      log "$wid finished $chosen_repo#$chosen_number"
    fi
    if [[ "$hub_claimed" == "1" ]]; then
      # The verdict is recorded and the queue reads the verdict artifact live,
      # so the hub claim can go back now; for a REVIEWER turn the LOCAL claim
      # stays in place until the queue reports the verdict or the TTL expires
      # (unchanged), which keeps the same-machine race closed. A scanner
      # release carries the reported outcome: superseded names the merged
      # pull request as superseded-by, no_work_needed carries its one-line
      # reason — the two outcomes the hub acts on.
      case "$turn_outcome" in
        superseded) lane_claims_release "$chosen_repo" "$chosen_number" superseded "$turn_outcome_arg" ;;
        no_work_needed|not_writable|blocked) lane_claims_release "$chosen_repo" "$chosen_number" "$turn_outcome" "" "$turn_outcome_arg" ;;
        *) lane_claims_release "$chosen_repo" "$chosen_number" completed ;;
      esac
    fi
    if [[ "$ROLE" == "scanner" ]]; then
      # A scanner turn records its result on the forge (a pushed PR head, a
      # relay comment), never in a verdict artifact the queue re-reads, so
      # nothing ever reports the LOCAL claim's completion: release it with
      # the hub claim, as bin/scanner-worker.sh does, instead of holding the
      # item away from this machine for the full CLAIM_TTL.
      "$BIN_DIR/reviewer-claim.sh" release "$chosen_repo" "$chosen_number" "$wid" || true
    fi
    CURRENT_REPO=""
    CURRENT_NUMBER=""
    CURRENT_HUB_CLAIMED=0
    # TURN_FINISHED is what lets run_worker re-read the lane without its poll
    # nap. Only a REVIEWER turn may set it: its verdict settles the item, so
    # the next lane read genuinely differs from this one. A scanner turn's
    # result lands on the forge (a pushed PR head, a relay comment), and the
    # hub settles its row only on the superseded / no_work_needed outcome
    # words, which cover fix-lane PRs — an issue-lane item the agent completed
    # without opening a PR stays in the lane, so a nap-free re-read would
    # re-claim the same item and run unbounded back-to-back full turns over
    # work already done. bin/scanner-worker.sh, whose cycle this mirrors,
    # always sleeps between turns; so does the farm
    # (hivecommons/hive#25896 review).
    if [[ "$ROLE" != "scanner" ]]; then
      TURN_FINISHED=1
    fi
  else
    if [[ "$ROLE" == "scanner" ]]; then
      # A scanner turn delivers no verdict, so there is no delivery count to
      # report: the agent's exit status is the turn's signal.
      log "$wid $TURN_NOUN failed for $chosen_repo#$chosen_number; releasing the claim"
    else
      log "$wid reviewer turn failed for $chosen_repo#$chosen_number (outcome $release_outcome; $delivered_n verdict call(s) delivered); releasing the claim"
    fi
    "$BIN_DIR/reviewer-claim.sh" release "$chosen_repo" "$chosen_number" "$wid" || true
    if [[ "$hub_claimed" == "1" ]]; then
      # not_delivered tells the hub's release log that a review was produced
      # and never recorded, apart from a turn whose agent itself failed.
      lane_claims_release "$chosen_repo" "$chosen_number" "$release_outcome"
    fi
    CURRENT_REPO=""
    CURRENT_NUMBER=""
    CURRENT_HUB_CLAIMED=0
    return 1
  fi
  return 0
}

# sign_off_calls <instance> <hub outcome> — the hive-facing half of a
# worker's exit: give the hub claim back with an outcome that says how the
# turn ended, then remove the presence row. Each call is best-effort; the
# caller bounds the pair.
sign_off_calls() {
  local instance="$1" outcome="$2"
  if [[ -n "${CURRENT_REPO:-}" && -n "${CURRENT_NUMBER:-}" && "${CURRENT_HUB_CLAIMED:-0}" == "1" ]]; then
    # Give the hub claim back so the PR is offerable again immediately
    # instead of after the hub TTL.
    lane_claims_release "$CURRENT_REPO" "$CURRENT_NUMBER" "$outcome"
  fi
  presence_leave "$instance" || true
}

# sign_off <instance> <hub outcome> — run sign_off_calls inside
# SIGNOFF_TIMEOUT_SEC. The calls run in a background job and a watchdog kills
# it at the limit, so an unreachable or hanging hive can never hold a stopping
# worker past the bound: whatever was not confirmed lapses on the hive's own
# clocks (the claim TTL, the presence lifetime).
sign_off() {
  local instance="$1" outcome="$2" job dog rc=0
  sign_off_calls "$instance" "$outcome" &
  job=$!
  ( sleep "$SIGNOFF_TIMEOUT_SEC"; kill -KILL "$job" 2>/dev/null ) >/dev/null 2>&1 &
  dog=$!
  wait "$job" 2>/dev/null || rc=$?
  if kill -0 "$dog" 2>/dev/null; then
    if command -v pkill >/dev/null 2>&1; then
      pkill -P "$dog" 2>/dev/null || true
    fi
    kill "$dog" 2>/dev/null || true
  fi
  wait "$dog" 2>/dev/null || true
  if (( rc != 0 )); then
    log "$instance sign-off did not finish inside ${SIGNOFF_TIMEOUT_SEC}s; the hub claim lapses with its TTL and the presence row with its ${PRESENCE_TTL}s lifetime"
  fi
}

# cleanup_worker [hub outcome] — everything a worker does on its way out, in
# the order that matters: stop the loops that re-assert state FIRST (the
# presence heartbeat and the claim renewer, so neither can run after the
# sign-off), end the agent turn, release the local claim, then sign off with
# the hive. It runs once: the signal handler calls it and then exits, which
# fires the EXIT trap again.
WORKER_CLEANED=0
cleanup_worker() {
  local outcome="${1:-abandoned}" instance="worker-${WORKER_ID:-unknown}"
  [[ "$WORKER_CLEANED" == "1" ]] && return 0
  WORKER_CLEANED=1
  if [[ -n "${NAP_PID:-}" ]]; then
    kill "$NAP_PID" 2>/dev/null || true
    NAP_PID=""
  fi
  local had_presence="${PRESENCE_PID:-}"
  stop_presence_loop
  if [[ -n "${RENEW_PID:-}" ]]; then
    if kill "$RENEW_PID" 2>/dev/null; then
      wait "$RENEW_PID" 2>/dev/null || true
    fi
    RENEW_PID=""
  fi
  stop_agent
  # stop_agent ends the turn before run_review removes the turn's token copy.
  # A failed removal must not stop the claim release below (set -e).
  rm -rf "$(review_turn_dir "${WORKER_ID:-}")" || log "could not remove the review turn's token directory"
  review_turn_broker_stop "$(review_turn_dir "${WORKER_ID:-}")-broker" || log "could not remove the review turn's broker directory"
  [[ "$ROLE" != "reviewer" ]] || remove_tree "$(turn_scratch_dir "${WORKER_ID:-}")"
  if [[ -n "${CURRENT_REPO:-}" && -n "${CURRENT_NUMBER:-}" ]]; then
    "$BIN_DIR/reviewer-claim.sh" release "$CURRENT_REPO" "$CURRENT_NUMBER" "$instance" || true
    log "$instance stopping with $CURRENT_REPO#$CURRENT_NUMBER in hand; releasing the claim as $outcome"
  fi
  # Sign off only when this worker ever announced itself or holds a hub
  # claim: a worker that never loaded a token has nothing on the hive.
  if [[ -n "${WORKER_ID:-}" ]] && { [[ -n "$had_presence" ]] || [[ "${CURRENT_HUB_CLAIMED:-0}" == "1" ]]; }; then
    sign_off "$instance" "$outcome"
  fi
  CURRENT_REPO=""
  CURRENT_NUMBER=""
  CURRENT_HUB_CLAIMED=0
  rm -f "${WORKER_PID_FILE:-}" "$STATE/turn-token-${WORKER_ID:-unknown}" 2>/dev/null || true
}

# The hive's word for a review claim it ended because a new commit replaced the
# head (GET /api/contribute/role-work/renew, withheld_reason).
REVIEW_HEAD_MOVED="review_head_moved"

# on_review_head_moved ends the agent turn in progress and leaves the worker
# running: worker_once sees a failed turn, releases the claim and reads the lane
# again.
on_review_head_moved() {
  [[ -n "${AGENT_PID:-}" ]] || return 0
  log "worker ${WORKER_ID:-unknown}: a new commit replaced $CURRENT_REPO#$CURRENT_NUMBER's head; stopping this review, the pull request returns to the lane when its checks pass"
  stop_agent
}

# A signal must actually stop the worker. Releasing the claim without exiting
# would leave the loop running after `stop`.
on_worker_signal() {
  log "worker ${WORKER_ID:-unknown} received a stop signal; signing off"
  cleanup_worker "$OUTCOME_STOPPED"
  exit 143
}

# The lane kinds the hive reports for roles whose work is never a review turn
# (role-work `lane`): an adjudicator delivers a verdict, a ci-maintainer pushes
# a fix to the pull request's own head, and a cadence-lane producer's turn is
# the lane's one item (hivecommons/hive#26319 step 5).
ADJUDICATION_LANE_KIND="adjudication_queue"
CI_LANE_KIND="ci_queue"
CADENCE_LANE_KIND="cadence"
FARM_LANE_KIND=""

# farm_lane_kind prints the lane kind the hive resolves for this farm's role,
# or nothing when the hive did not answer 200 (unreachable, or the role is not
# permitted yet).
farm_lane_kind() {
  auth_curl "$HIVE_URL/api/contribute/role-work?role=$ROLE&limit=1" 2>/dev/null | jq -r '.lane // empty' 2>/dev/null
}

# hand_over_to_lane_worker <id> replaces this worker with scanner-worker.sh
# running the farm's role. exec keeps the PID, so the pid file this worker
# wrote (and anything probing it) stays true; the traps are dropped first so
# the pid file is not removed on the way out. The token is handed over through
# the environment or its file, never on a command line.
hand_over_to_lane_worker() {
  local id="$1" once_arg=()
  log "worker $id: role $ROLE works the ${FARM_LANE_KIND:-lane worker} lane, not the review queue; handing over to scanner-worker.sh"
  trap - EXIT INT TERM
  export HIVE_SCANNER_ROLE="$ROLE"
  export HIVE_SCANNER_WORKER_ID="$id"
  export HIVE_SCANNER_WORKER_STATE="$STATE/lane-worker-$id"
  export HIVE_SCANNER_LEDGER="$STATE/lane-ledger"
  export HIVE_SCANNER_POLL_SEC="$POLL_SEC"
  # The farm's worker-side repo allowlist bounds the lane worker too. The
  # FALLBACK value is handed down, never a list this farm resolved from the
  # hive: the lane worker resolves the hive's answer itself, and this list is
  # the boundary it narrows that answer by (a brokered farm's list is the
  # read boundary the broker enforces).
  export HIVE_SCANNER_REPOS="${REPOS_FALLBACK:-${HIVE_SCANNER_REPOS:-}}"
  export HIVE_SCANNER_CONFIG="${HIVE_SCANNER_CONFIG:-/dev/null}"
  if [[ -n "${HIVE_REVIEWER_TOKEN:-}" ]]; then
    export HIVE_SCANNER_TOKEN="$HIVE_REVIEWER_TOKEN"
  else
    export HIVE_SCANNER_TOKEN_FILE="${HIVE_REVIEWER_TOKEN_FILE:-$HOME/.config/hive/reviewer-token}"
  fi
  if [[ -n "${HIVE_REVIEWER_FARM_AGENT_CMD:-}" ]]; then
    export HIVE_SCANNER_AGENT_CMD="$HIVE_REVIEWER_FARM_AGENT_CMD"
  fi
  if [[ -n "${HIVE_REVIEWER_FARM_AGENT_BIN:-}" ]]; then
    export HIVE_SCANNER_AGENT_BIN="$HIVE_REVIEWER_FARM_AGENT_BIN"
  fi
  if [[ -n "${HIVE_REVIEW_MODEL:-}" ]]; then
    export HIVE_REVIEW_MODEL
  fi
  [[ -n "${FARM_WORKER_ONCE:-}" ]] && once_arg=(--once)
  exec "$BIN_DIR/scanner-worker.sh" run ${once_arg[@]+"${once_arg[@]}"}
}

run_worker() {
  local id="$1" once="${2:-}"
  FARM_WORKER_ONCE="$once"
  WORKER_ID="$id"
  WORKER_PID_FILE="$PID_DIR/worker-$id.pid"
  CURRENT_REPO=""
  CURRENT_NUMBER=""
  CURRENT_HUB_CLAIMED=0
  RENEW_PID=""
  PRESENCE_PID=""
  AGENT_PID=""
  mkdir -p "$LOG_DIR" "$PID_DIR"
  printf '%s\n' "$$" >"$WORKER_PID_FILE"
  trap cleanup_worker EXIT
  trap on_worker_signal INT TERM
  trap on_review_head_moved USR1
  log "worker $id starting (role=$ROLE, once=${once:-no})"
  farm_source_log "worker-$id"
  # Refuse here rather than claim pull requests whose turns cannot start. This
  # is asked for the reviewer role only: a lane role is handed over later and
  # its turns keep their login, so they never read
  # HIVE_REVIEW_TURN_TOKEN_FILE (a review turn that runs before the handover
  # still refuses, per turn).
  if [[ "$ROLE" == "reviewer" ]] && ! clanker_broker_enabled; then
    # A worker that was killed can have left its last turn's broker running.
    review_turn_broker_stop "$(review_turn_dir "$id")-broker"
    review_turn_check "$id" || exit 78
    if [[ -z "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]]; then
      log "WARNING: no read-only token is set (HIVE_REVIEW_TURN_TOKEN_FILE). Review turns read and deliver through a read-only broker instead, and gh has no login in them"
    fi
  fi
  # The worker is visible to the hive for its whole life, not only while it
  # holds a claim: hive-review-verdict.sh refreshes this same instance after a
  # verdict (HIVE_WORKER_INSTANCE), and an idle farm still lists its runners.
  export HIVE_WORKER_ROLE="$ROLE"
  export HIVE_WORKER_INSTANCE="worker-$id"
  # The verdict client refreshes this same row after a verdict; it must ask
  # for the farm's lifetime, not a longer one of its own.
  export HIVE_WORKER_PRESENCE_TTL="$PRESENCE_TTL"
  # Where the verdict client records that it is delivering, so the row can
  # say so while a verdict is being posted (or held through a hive outage).
  export HIVE_WORKER_PRESENCE_PHASE_FILE
  HIVE_WORKER_PRESENCE_PHASE_FILE="$(presence_phase_file "worker-$id")"
  # The hub-side claim holder's instance for this worker (composed by
  # lane_claims_instance). hive-review-verdict.sh sends it with the verdict so
  # the hub can refuse a STALE holder's late verdict after another worker of
  # the same login took the PR over.
  LANE_CLAIMS_INSTANCE="$(lane_claims_instance "$id")"
  export HIVE_LANE_CLAIM_INSTANCE="$LANE_CLAIMS_INSTANCE"
  presence_clear_item "worker-$id"
  release_stale_claims "worker-$id"
  # Workers that start together (a fleet restart) must not all poll and claim
  # in the same second.
  local start_wait claim_failures=0 cycle_rc retry_wait
  start_wait="$(jittered 0 "$START_JITTER_SEC")"
  if (( start_wait > 0 )); then
    log "worker $id waiting ${start_wait}s before its first poll (start jitter)"
    nap "$start_wait"
  fi
  while :; do
    # The token is read here, not only in start/gate: a worker started on its
    # own (or after a token rotation) must load it before auth_curl reads it
    # under set -u.
    if ! load_token; then
      log "worker $id cannot read a reviewer token"
      [[ -n "$once" ]] && return 1
      nap "$POLL_SEC"
      continue
    fi
    # A role whose lane is the adjudication or CI queue, or the cadence
    # lane, does not review: it is handed to the lane worker, which runs that
    # lane's own turn contract (an adjudication verdict, a CI fix pushed to
    # the head, a producer turn). Asked once the hive answers (a refused gate
    # answers nothing, so it is asked again next cycle); never asked for the
    # reviewer role itself.
    if [[ "$ROLE" != "reviewer" && -z "$FARM_LANE_KIND" ]]; then
      FARM_LANE_KIND="$(farm_lane_kind || true)"
      if [[ "$FARM_LANE_KIND" == "$ADJUDICATION_LANE_KIND" || "$FARM_LANE_KIND" == "$CI_LANE_KIND" || "$FARM_LANE_KIND" == "$CADENCE_LANE_KIND" ]]; then
        hand_over_to_lane_worker "$id"
      fi
    fi
    # Start the presence heartbeat once the token exists: every beat carries
    # the worker's current item, so the hive lists the runner whether it is
    # idle or reviewing.
    if [[ -z "$PRESENCE_PID" ]]; then
      start_presence_loop "worker-$id"
    fi
    cycle_rc=0
    worker_once "$id" || cycle_rc=$?
    if [[ -n "$once" ]]; then
      log "worker $id exiting after one cycle"
      return 0
    fi
    if [[ "$cycle_rc" == "$CLAIM_UNCONFIRMED" ]]; then
      claim_failures=$((claim_failures + 1))
      retry_wait="$(claim_retry_wait "$claim_failures")"
      log "worker $id retrying the claim in ${retry_wait}s (no hub claim confirmed in $claim_failures pass(es) in a row)"
      nap "$retry_wait"
      continue
    fi
    claim_failures=0
    # A worker that just delivered a review is the one worker known to be
    # free, and the lane it read is a turn old: read it again now and take
    # the next head, instead of idling POLL_SEC beside unclaimed work. This
    # cannot spin: the nap is skipped only after a REVIEWER turn that ran to
    # a delivered verdict (worker_once leaves TURN_FINISHED=0 for a scanner
    # turn, whose item may stay in the lane), and the next pass naps as soon
    # as it takes nothing. A failed or NOT DELIVERED turn (cycle_rc != 0,
    # TURN_FINISHED=0) still naps, so a broken agent or an unreachable hive
    # is not retried hot.
    if [[ "$TURN_FINISHED" == "1" && "$cycle_rc" == "0" ]]; then
      log "worker $id finished a turn; reading the lane again without waiting"
      continue
    fi
    nap "${NEXT_POLL_SEC:-$POLL_SEC}"
  done
}

# worker_spawn_command <worker-id> <log-file> — the command tmux runs for one
# worker. The role is embedded IN the command string, not exported in this
# process: tmux executes the string through the server's shell, and a server
# that was already running does not inherit this process's environment, so an
# export here would reach only a farm that started the tmux server itself.
# Without it, `start --role scanner` — the documented entry point for the
# scanner lane — passed the scanner gate and then spawned workers that
# defaulted back to reviewer and worked the review queue, the exact broken
# state this role support exists to fix (hivecommons/hive#25896 review).
worker_spawn_command() {
  local id="$1" log_file="$2"
  printf "exec env HIVE_REVIEWER_FARM_ROLE='%s' '%s' worker '%s' >>'%s' 2>&1" \
    "$ROLE" "$SELF" "$id" "$log_file"
}

start_farm() {
  mkdir -p "$STATE" "$LOG_DIR"
  if [[ -f "$STOP_MARKER" && "${FORCE_START:-0}" != "1" ]]; then
    echo "reviewer-farm: the farm is stopped ($STOP_MARKER); run 'start --force' to resume"
    return 0
  fi
  load_token || exit 1
  if ! gate_check; then
    echo "reviewer-farm: refusing to start: $GATE_REASON" >&2
    echo "reviewer-farm: an owner must grant role '$ROLE' to this identity in the hive's contributor settings" >&2
    exit 2
  fi
  # A worker refuses this too, but inside its tmux session, where this start
  # would still report success. It is reviewer-only there as here; `start`
  # itself admits only the reviewer and scanner roles.
  [[ "$ROLE" != "reviewer" ]] || clanker_broker_enabled || review_turn_check start || exit 78
  # A live farm cannot change role. The workers already running carry their
  # role in the tmux spawn command (worker_spawn_command), so `start --role
  # scanner` over a running reviewer farm would spawn nothing — every session
  # answers "already running" — while rewriting farm.env to ROLE=scanner:
  # the reviewers kept working the review queue while status, the sessions
  # file and every LaunchAgent restart spoke of a scanner farm. Refuse before
  # farm.env is touched; the operator stops the farm first. A role change
  # with no live session is exactly the restart that makes it real.
  if tmux list-sessions -F '#{session_name}' 2>/dev/null | grep -q '^reviewer-farm-'; then
    local live_role=""
    if [[ -r "$STATE/farm.env" ]]; then
      live_role="$(sed -n 's/^ROLE=//p' "$STATE/farm.env" | tail -n 1)"
    fi
    if [[ "$live_role" != "$ROLE" ]]; then
      echo "reviewer-farm: refusing to start: a farm is already running${live_role:+ as role '$live_role'}; run 'stop' before starting role '$ROLE'" >&2
      exit 2
    fi
  fi
  : >"$STATE/sessions"
  printf 'WORKERS=%s\nROLE=%s\n' "$WORKERS" "$ROLE" >"$STATE/farm.env"
  local i sess log_file
  for ((i = 1; i <= WORKERS; i++)); do
    sess="reviewer-farm-$i"
    log_file="$LOG_DIR/worker-$i.log"
    printf '%s\n' "$sess" >>"$STATE/sessions"
    if tmux has-session -t "$sess" 2>/dev/null; then
      echo "reviewer-farm: worker $i already running"
      continue
    fi
    tmux new-session -d -s "$sess" "$(worker_spawn_command "$i" "$log_file")"
    echo "reviewer-farm: started worker $i (session $sess, log $log_file, role $ROLE)"
  done
  # Clear the durable stop only after the token and gate validated AND the
  # workers started. A failed `start --force` must not resume the farm on the
  # LaunchAgent's next plain start.
  rm -f "$STOP_MARKER"
}

status_farm() {
  if [[ -r "$STATE/farm.env" ]]; then
    # shellcheck source=/dev/null
    source "$STATE/farm.env"
  fi
  if [[ -f "$STOP_MARKER" ]]; then
    echo "state: stopped (start --force to resume)"
  else
    echo "state: started"
  fi
  load_token >/dev/null 2>&1 || true
  if gate_check; then
    echo "gate: allowed (role=$ROLE)"
  else
    echo "gate: REFUSED (role=$ROLE): $GATE_REASON"
  fi
  echo "workers:"
  local i sess
  for ((i = 1; i <= WORKERS; i++)); do
    sess="reviewer-farm-$i"
    if tmux has-session -t "$sess" 2>/dev/null; then
      printf '  %s: running\n' "$sess"
    else
      printf '  %s: stopped\n' "$sess"
    fi
    local log_file="$LOG_DIR/worker-$i.log"
    [[ -r "$log_file" ]] && printf '    %s\n' "$(tail -n 1 "$log_file")"
  done
  echo "claims:"
  "$BIN_DIR/reviewer-claim.sh" list | sed 's/^/  /'
}

stop_farm() {
  mkdir -p "$STATE"
  # Discover what is ACTUALLY running, not just the last requested count: a
  # restart with fewer workers must not orphan the extra sessions. The state
  # file covers a tmux server that is already gone; list-sessions covers any
  # session a previous start created.
  local sessions=()
  local sess
  if [[ -r "$SESSIONS_FILE" ]]; then
    while IFS= read -r sess; do
      [[ -n "$sess" ]] && sessions+=("$sess")
    done <"$SESSIONS_FILE"
  fi
  while IFS= read -r sess; do
    [[ -n "$sess" ]] && sessions+=("$sess")
  done < <(tmux list-sessions -F '#{session_name}' 2>/dev/null | grep '^reviewer-farm-' || true)

  local seen=" "
  # Guard the expansion: macOS ships bash 3.2, where "${arr[@]}" on an empty
  # array under set -u is an unbound-variable error.
  if (( ${#sessions[@]} > 0 )); then
    for sess in "${sessions[@]}"; do
      [[ "$seen" == *" $sess "* ]] && continue
      seen+="$sess "
      if tmux has-session -t "$sess" 2>/dev/null; then
        tmux kill-session -t "$sess" 2>/dev/null || true
        echo "reviewer-farm: stopped $sess"
      fi
    done
  fi
  rm -f "$SESSIONS_FILE"

  # A hand-started `worker <id>` is not in tmux and not in the sessions file.
  # Every worker writes a PID file, so stop can reach those too.
  local pid_file pid cmdline
  shopt -s nullglob
  for pid_file in "$PID_DIR"/*.pid; do
    pid="$(tr -d '\r\n' <"$pid_file" 2>/dev/null || true)"
    if [[ "$pid" =~ ^[0-9]+$ ]]; then
      cmdline="$(ps -p "$pid" -o command= 2>/dev/null || true)"
      if [[ "$cmdline" == *"reviewer-farm.sh"* && "$cmdline" == *"worker"* ]]; then
        kill -TERM "$pid" 2>/dev/null || true
        echo "reviewer-farm: stopped worker pid $pid"
      fi
    fi
    rm -f "$pid_file"
  done

  # A durable stop: the LaunchAgent re-runs `start` on a timer, and start
  # honours this marker, so a stopped farm stays stopped until `start --force`.
  date +%s >"$STOP_MARKER"
  echo "reviewer-farm: farm stopped; run 'start --force' to resume"
}

usage() {
  # The header's Configuration block ends at the `#   environment` line; the
  # range must reach it or help loses the line saying the environment
  # overrides the config file (hivecommons/hive#25896 review).
  sed -n '2,67p' "$0" | sed 's/^# \{0,1\}//'
}

main() {
  local cmd="${1:-}"
  shift || true
  case "$cmd" in
    start)
      while [[ $# -gt 0 ]]; do
        case "$1" in
          --workers) WORKERS="$2"; shift 2 ;;
          --role) ROLE="$2"; shift 2 ;;
          --force) FORCE_START=1; shift ;;
          *) echo "unknown flag: $1" >&2; exit 2 ;;
        esac
      done
      # The role is embedded in the tmux spawn command (worker_spawn_command),
      # so it must be a known word before it reaches a shell string.
      case "$ROLE" in
        reviewer|scanner) ;;
        *) echo "unknown role: $ROLE (reviewer or scanner)" >&2; exit 2 ;;
      esac
      start_farm
      ;;
    status) status_farm ;;
    stop) stop_farm ;;
    gate)
      while [[ $# -gt 0 ]]; do
        case "$1" in
          --role) ROLE="$2"; shift 2 ;;
          *) echo "unknown flag: $1" >&2; exit 2 ;;
        esac
      done
      case "$ROLE" in
        reviewer|scanner) ;;
        *) echo "unknown role: $ROLE (reviewer or scanner)" >&2; exit 2 ;;
      esac
      load_token || exit 1
      if gate_check; then
        echo "allowed (role=$ROLE)"
      else
        echo "refused (role=$ROLE): $GATE_REASON" >&2
        exit 2
      fi
      ;;
    worker)
      local id="${1:?worker id required}"; shift || true
      local once=""
      [[ "${1:-}" == "--once" ]] && once=1
      run_worker "$id" "$once"
      ;;
    ""|-h|--help|help) usage ;;
    *) echo "unknown command: $cmd" >&2; usage >&2; exit 2 ;;
  esac
}

main "$@"
