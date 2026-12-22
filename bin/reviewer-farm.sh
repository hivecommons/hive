#!/bin/bash
# reviewer-farm.sh — run N background reviewer workers on an operator's laptop.
#
# Each worker runs in its own detached tmux session, which is the same survival
# mechanism the repo's agent supervisor uses: closing the terminal does not
# stop it. A worker loop re-checks the hive authorization gate on every cycle,
# reads the reviewer role-work lane from the hive (the claimable heads only,
# not the ranked review queue), atomically claims one PR, and runs one
# reviewer turn for it.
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
# the next row. If the hub claim endpoint is unreachable (or is an older hive
# that ignores the worker instance), the worker falls back to today's
# local-only behaviour with one logged warning, never a failed turn.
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
#   HIVE_REVIEWER_FARM_WORKERS      number of workers (default 5)
#   HIVE_REVIEWER_FARM_ROLE         reviewer (default) or scanner
#   HIVE_REVIEWER_FARM_REPOS        optional comma-separated allowlist of repos
#                                   (owner/name). Empty (default) means every
#                                   repo in the queue.
#   HIVE_REVIEWER_FARM_STATE        state directory
#   HIVE_REVIEWER_FARM_POLL_SEC     idle poll interval seconds (default 60)
#   HIVE_REVIEWER_FARM_CLAIM_TTL    local claim expiry seconds (default 1800)
#   HIVE_REVIEWER_FARM_INSTANCE_HOST machine name folded into the hub claim's
#                                   instance id (default: $HOSTNAME / hostname).
#                                   Worker ids repeat across machines, so the
#                                   machine name is what makes one worker's
#                                   hub claim unique across the fleet.
#   HIVE_REVIEWER_FARM_AGENT_CMD    executable that receives the review prompt as $1.
#                                   Default: agent-launch.sh --exec claude -p
#   HIVE_REVIEWER_FARM_FANOUT       1 makes each worker fan out one read-only
#                                   sub-agent per configured perspective and
#                                   submit the collected array once (default 0:
#                                   one agent turn reviews every perspective
#                                   serially, exactly as before)
#
# The token is sent to curl through --config on stdin, never on the command
# line, and is unset for the reviewer agent process. Nothing in this script
# writes it to a log.
#
# Test seams (do not set in production): HIVE_REVIEWER_FARM_GATE_FILE and
# HIVE_REVIEWER_FARM_QUEUE_FILE make the gate and queue come from local JSON
# files instead of the hive.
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

HIVE_URL="${HIVE_URL:-http://127.0.0.1:8080}"
HIVE_URL="${HIVE_URL%/}"
# The reviewer agent delivers through bin/hive-review-verdict.sh, which reads
# HIVE_URL from its own environment. Export it so the worker's child process
# talks to the same hive this farm just passed the gate against.
export HIVE_URL
WORKERS="${HIVE_REVIEWER_FARM_WORKERS:-5}"
ROLE="${HIVE_REVIEWER_FARM_ROLE:-reviewer}"
# Optional comma-separated allowlist of owner/name repos. reviewable_rows reads
# it through REPOS to skip queue rows the farm's grant does not cover.
REPOS="${HIVE_REVIEWER_FARM_REPOS:-}"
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
PRESENCE_SEC="${HIVE_REVIEWER_FARM_PRESENCE_SEC:-30}"
PRESENCE_TTL="${HIVE_REVIEWER_FARM_PRESENCE_TTL:-120}"
(( PRESENCE_SEC < 5 )) && PRESENCE_SEC=5
WORKDIR="${HIVE_REVIEWER_FARM_WORKDIR:-$ROOT_DIR}"
POLICY="${HIVE_REVIEWER_FARM_POLICY:-$ROOT_DIR/src/policies/reviewer-queue.md}"
# Opt-in only. Off is today's behaviour: one agent turn judges every
# perspective in one session, serially.
FANOUT="${HIVE_REVIEWER_FARM_FANOUT:-0}"
LOG_DIR="$STATE/logs"
export HIVE_REVIEWER_FARM_STATE="$STATE"
# The turn's own exit status when the reviewer delivered nothing: the agent
# may have exited 0, but its verdict went to a spool file instead of the hive.
# Distinct from 1 (the agent itself failed) so a log reader can tell them apart.
TURN_NOT_DELIVERED=75

log() { printf '%s [reviewer-farm] %s\n' "$(date '+%Y-%m-%dT%H:%M:%S')" "$*"; }

load_token() {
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

# presence_body <instance> <repo> <number> <kind> — the heartbeat JSON. An empty
# repo means "no active items", which is how a worker clears its row's work
# when the turn ends or the claim is released.
presence_body() {
  local instance="$1" repo="${2:-}" number="${3:-0}" kind="${4:-}"
  jq -cn \
    --arg role "$ROLE" \
    --arg instance "$instance" \
    --argjson ttl "$PRESENCE_TTL" \
    --arg repo "$repo" \
    --argjson number "$number" \
    --arg kind "$kind" \
    '{role: $role, instance: $instance, ttl_s: $ttl,
      items: (if $repo == "" then []
              else [{repo: $repo, number: $number, kind: $kind, state: "working"}]
              end)}'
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

# presence_item_file <instance> — the per-worker file holding "repo number" for
# the item the worker holds right now. Empty (or absent) means idle. The
# presence loop re-reads it on every beat, so the worker only writes it when
# its work changes and a beat always reports the current item.
presence_item_file() { printf '%s/presence-%s.item' "$STATE" "$1"; }

# presence_set_item <instance> <repo> <number> — record the claimed PR. The
# write is tmp-plus-mv so a concurrent beat never reads a half-written row.
presence_set_item() {
  local f
  f="$(presence_item_file "$1")"
  printf '%s %s\n' "$2" "$3" >"$f.tmp" && mv "$f.tmp" "$f"
}

# presence_clear_item <instance> — the turn ended or never started: report
# idle from the next beat on.
presence_clear_item() {
  : >"$(presence_item_file "$1")" 2>/dev/null || true
}

# presence_beat <instance> — one heartbeat for the worker's current state: the
# claimed PR while a turn runs, "no active items" while idle.
presence_beat() {
  local instance="$1" line repo="" number=0
  line="$(cat "$(presence_item_file "$instance")" 2>/dev/null || true)"
  if [[ -n "$line" ]]; then
    repo="${line%% *}"
    number="${line##* }"
  fi
  presence_post "$instance" "$(presence_body "$instance" "$repo" "$number" review)"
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

# stop_presence_loop <instance> — stop the refresher and clear the reported
# item with a final heartbeat, so a stopped worker shows idle immediately and
# disappears when its TTL lapses.
stop_presence_loop() {
  local instance="$1"
  if [[ -n "${PRESENCE_PID:-}" ]]; then
    kill "$PRESENCE_PID" 2>/dev/null || true
    wait "$PRESENCE_PID" 2>/dev/null || true
    PRESENCE_PID=""
  fi
  presence_clear_item "$instance"
  presence_beat "$instance"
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
queue_json() {
  if [[ -z "${HIVE_REVIEWER_FARM_QUEUE_FILE:-}" && "$ROLE" == "reviewer" ]]; then
    auth_curl "$HIVE_URL/api/contribute/role-work?role=$ROLE&limit=$QUEUE_LIMIT"
    return
  fi
  if [[ -n "${HIVE_REVIEWER_FARM_QUEUE_FILE:-}" ]]; then
    cat "$HIVE_REVIEWER_FARM_QUEUE_FILE"
    return
  fi
  auth_curl "$HIVE_URL/api/contribute/review-queue?limit=$QUEUE_LIMIT"
}

# reviewable_rows prints: repo<TAB>number<TAB>head_sha for every queue row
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
# takeable and must not be skipped. The same goes for a record with no
# readable expiry (the hub claim decides), and for a record this very worker
# left behind (claimed_by ends in #<its own instance>): the hive answers the
# holder's own claim as a renewal, so a restarted worker picks its PR back up
# instead of waiting out its own lease.
reviewable_rows() {
  jq -r --arg repos "${REPOS:-}" --arg self "${SELF_LOGIN:-}" --arg self_owner "${SELF_IS_OWNER:-false}" '
    ($repos | split(",") | map(gsub("^\\s+|\\s+$"; "")) | map(select(. != ""))) as $allow
    | .items[]?
    | select(.reviewed != true or .review_incomplete == true)
    | select(((.claimed_by // "") == "")
        or ((env.HIVE_LANE_CLAIM_INSTANCE // "") as $me | ($me != "") and (.claimed_by | endswith("#" + $me)))
        or (((.claim_expires_at // "") | sub("\\.[0-9]+"; "") | (try fromdateiso8601 catch 0)) <= now))
    | select((.pending_since // "") == "")
    | select(($allow | length) == 0 or (.repo as $r | $allow | index($r)))
    | select(($self_owner == "true") or ($self | length) == 0 or ((.author // "") | ascii_downcase) != ($self | ascii_downcase))
    | [.repo, (.number|tostring), (.head_sha // "")] | @tsv'
}

# ── the hub claim: the fleet-wide authority ─────────────────────────────────
#
# The local ledger cannot serialize workers across machines, and every pod in
# this fleet presents the SAME reviewer login, so the hub's role-work claim
# must key on the worker INSTANCE, not the login alone (the hub composes the
# holder as login#instance). bin/lib/lane-claims.sh is the mechanics; this
# block is this farm's POLICY: a conflict takes the next row, at_cap waits
# for the next cycle, and a hub claim that cannot be relied on falls back to
# the local ledger with one warning per worker and kind, never a failed turn.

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

build_prompt() {
  local repo="$1" number="$2" sha="$3"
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

run_review() {
  local repo="$1" number="$2" sha="$3" prompt
  prompt="$(build_prompt "$repo" "$number" "$sha")"
  # There is no spool on this path (hivecommons/hive#25925). The off-pod
  # reviewer delivers over HTTP and the verdict API's answer is the completion
  # signal, so the farm hard-disables the spool shim for the agent
  # (bin/hive-review.sh refuses when HIVE_REVIEW_SPOOL_DISABLED=1) and points
  # the spool dir at a per-worker state path instead of the shared
  # /var/run/hive-metrics one. A file appearing there is therefore impossible
  # to miss: worker_once counts it after the turn and FAILS the turn, so a
  # turn can never report "finished" while its verdict sat in a file.
  export HIVE_REVIEW_SPOOL_DISABLED=1
  export HIVE_REVIEW_REQUEST_DIR="$(review_spool_dir "${WORKER_ID:-}")"
  rm -rf "$HIVE_REVIEW_REQUEST_DIR"
  mkdir -p "$HIVE_REVIEW_REQUEST_DIR"
  # The token is for the farm's own gate and queue reads only. Never hand it to
  # the reviewer agent.
  if [[ -n "${HIVE_REVIEWER_FARM_AGENT_CMD:-}" ]]; then
    env -u HIVE_REVIEWER_TOKEN -u HIVE_REVIEWER_TOKEN_FILE "$HIVE_REVIEWER_FARM_AGENT_CMD" "$prompt"
  else
    env -u HIVE_REVIEWER_TOKEN -u HIVE_REVIEWER_TOKEN_FILE \
      "$BIN_DIR/agent-launch.sh" --exec "${HIVE_REVIEWER_FARM_AGENT_BIN:-claude}" -p "$prompt"
  fi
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

worker_once() {
  local id="$1" wid="worker-$1"
  if ! gate_check; then
    log "$wid refused: $GATE_REASON"
    return 0
  fi
  local queue
  if ! queue="$(queue_json 2>/dev/null)"; then
    log "$wid could not read the review queue"
    return 1
  fi
  "$BIN_DIR/reviewer-claim.sh" prune "$CLAIM_TTL" || true

  local repo number sha chosen_repo="" chosen_number="" chosen_sha="" hub_claimed=0
  while IFS=$'\t' read -r repo number sha; do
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
        log "$wid skipped $repo#$number: another holder has it in the hive"
        continue
        ;;
      at_cap)
        # This worker already holds its claim capacity (or an older hub is
        # capping the shared login). Nothing this cycle; retry after the poll.
        "$BIN_DIR/reviewer-claim.sh" release "$repo" "$number" "$wid" || true
        hub_warn_once "$wid" at_cap "the hive answered at_cap (this worker or the shared login already holds its claim capacity)"
        return 0
        ;;
      unavailable)
        hub_warn_once "$wid" "${LANE_CLAIM_WARN_KIND:-unknown}" "hub claim unavailable: ${LANE_CLAIM_WARN_DETAIL:-the hub claim could not be relied on}; falling back to the local claim only, so workers on other machines may still pick the same PR until this is fixed"
        # Fall back to today's behaviour: the local claim stands, the turn
        # runs, and the warning (once per worker) says what is not protected.
        ;;
    esac
    chosen_repo="$repo"; chosen_number="$number"; chosen_sha="$sha"
    break
  done < <(printf '%s' "$queue" | reviewable_rows)

  if [[ -z "$chosen_repo" ]]; then
    log "$wid found no reviewable PRs"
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
  presence_set_item "$wid" "$chosen_repo" "$chosen_number"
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
          lane_claims_renew "$chosen_repo" "$chosen_number" || exit 0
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
  run_review "$chosen_repo" "$chosen_number" "$chosen_sha" || review_rc=$?

  # A turn that left review requests in the spool did NOT deliver its verdict,
  # whatever the agent exited with. Fail the turn so the claim is released and
  # the PR is offered again, and say exactly why: silence here is the defect
  # this check exists to end (hivecommons/hive#25925).
  local spooled
  spooled="$(spooled_requests "$id")"
  if [[ -n "$spooled" ]]; then
    local spooled_n
    spooled_n="$(printf '%s\n' "$spooled" | wc -l | tr -d ' ')"
    log "$wid DELIVERY FAILED for $chosen_repo#$chosen_number: the turn left $spooled_n review request file(s) in the spool ($HIVE_REVIEW_REQUEST_DIR) instead of POSTing the verdict; nothing drains that directory, so the review was not recorded. The verdict must be delivered with hive-review-verdict.sh."
    [[ "$review_rc" == "0" ]] && review_rc="$TURN_NOT_DELIVERED"
  fi

  # The turn is over (finished or failed): clear the reported item at once so
  # the row shows idle. The row itself lapses with its TTL if the worker stops.
  presence_clear_item "$wid"
  presence_beat "$wid"

  if [[ -n "$RENEW_PID" ]]; then
    kill "$RENEW_PID" 2>/dev/null || true
    wait "$RENEW_PID" 2>/dev/null || true
    RENEW_PID=""
  fi

  if [[ "$review_rc" == "0" ]]; then
    log "$wid finished $chosen_repo#$chosen_number"
    if [[ "$hub_claimed" == "1" ]]; then
      # The verdict is recorded and the queue reads the verdict artifact live,
      # so the hub claim can go back now; the LOCAL claim stays in place until
      # the queue reports the verdict or the TTL expires (unchanged), which
      # keeps the same-machine race closed.
      lane_claims_release "$chosen_repo" "$chosen_number" completed
    fi
    CURRENT_REPO=""
    CURRENT_NUMBER=""
    CURRENT_HUB_CLAIMED=0
  else
    log "$wid reviewer turn failed for $chosen_repo#$chosen_number; releasing the claim"
    "$BIN_DIR/reviewer-claim.sh" release "$chosen_repo" "$chosen_number" "$wid" || true
    if [[ "$hub_claimed" == "1" ]]; then
      lane_claims_release "$chosen_repo" "$chosen_number" failed
    fi
    CURRENT_REPO=""
    CURRENT_NUMBER=""
    CURRENT_HUB_CLAIMED=0
    return 1
  fi
  return 0
}

cleanup_worker() {
  if [[ -n "${WORKER_ID:-}" && -n "${PRESENCE_PID:-}" ]]; then
    stop_presence_loop "worker-$WORKER_ID"
  elif [[ -n "${PRESENCE_PID:-}" ]]; then
    kill "$PRESENCE_PID" 2>/dev/null || true
    wait "$PRESENCE_PID" 2>/dev/null || true
    PRESENCE_PID=""
  fi
  if [[ -n "${RENEW_PID:-}" ]]; then
    kill "$RENEW_PID" 2>/dev/null || true
    wait "$RENEW_PID" 2>/dev/null || true
    RENEW_PID=""
  fi
  if [[ -n "${CURRENT_REPO:-}" && -n "${CURRENT_NUMBER:-}" ]]; then
    "$BIN_DIR/reviewer-claim.sh" release "$CURRENT_REPO" "$CURRENT_NUMBER" "worker-${WORKER_ID:-unknown}" || true
    if [[ "${CURRENT_HUB_CLAIMED:-0}" == "1" ]]; then
      # A signal ended the turn mid-flight: give the hub claim back too, so
      # the PR is offerable again immediately instead of after the hub TTL.
      lane_claims_release "$CURRENT_REPO" "$CURRENT_NUMBER" abandoned
    fi
  fi
  rm -f "${WORKER_PID_FILE:-}" 2>/dev/null || true
}

# A signal must actually stop the worker. Releasing the claim without exiting
# would leave the loop running after `stop`.
on_worker_signal() {
  cleanup_worker
  exit 143
}

run_worker() {
  local id="$1" once="${2:-}"
  WORKER_ID="$id"
  WORKER_PID_FILE="$PID_DIR/worker-$id.pid"
  CURRENT_REPO=""
  CURRENT_NUMBER=""
  CURRENT_HUB_CLAIMED=0
  RENEW_PID=""
  PRESENCE_PID=""
  mkdir -p "$LOG_DIR" "$PID_DIR"
  printf '%s\n' "$$" >"$WORKER_PID_FILE"
  trap cleanup_worker EXIT
  trap on_worker_signal INT TERM
  log "worker $id starting (role=$ROLE, once=${once:-no})"
  # The worker is visible to the hive for its whole life, not only while it
  # holds a claim: hive-review-verdict.sh refreshes this same instance after a
  # verdict (HIVE_WORKER_INSTANCE), and an idle farm still lists its runners.
  export HIVE_WORKER_ROLE="$ROLE"
  export HIVE_WORKER_INSTANCE="worker-$id"
  # The hub-side claim holder's instance for this worker (composed by
  # lane_claims_instance). hive-review-verdict.sh sends it with the verdict so
  # the hub can refuse a STALE holder's late verdict after another worker of
  # the same login took the PR over.
  LANE_CLAIMS_INSTANCE="$(lane_claims_instance "$id")"
  export HIVE_LANE_CLAIM_INSTANCE="$LANE_CLAIMS_INSTANCE"
  presence_clear_item "worker-$id"
  release_stale_claims "worker-$id"
  while :; do
    # The token is read here, not only in start/gate: a worker started on its
    # own (or after a token rotation) must load it before auth_curl reads it
    # under set -u.
    if ! load_token; then
      log "worker $id cannot read a reviewer token"
      [[ -n "$once" ]] && return 1
      sleep "$POLL_SEC"
      continue
    fi
    # Start the presence heartbeat once the token exists: every beat carries
    # the worker's current item, so the hive lists the runner whether it is
    # idle or reviewing.
    if [[ -z "$PRESENCE_PID" ]]; then
      start_presence_loop "worker-$id"
    fi
    worker_once "$id" || true
    if [[ -n "$once" ]]; then
      log "worker $id exiting after one cycle"
      return 0
    fi
    sleep "$POLL_SEC"
  done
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
    tmux new-session -d -s "$sess" "exec '$SELF' worker '$i' >>'$log_file' 2>&1"
    echo "reviewer-farm: started worker $i (session $sess, log $log_file)"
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
  sed -n '2,51p' "$0" | sed 's/^# \{0,1\}//'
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
