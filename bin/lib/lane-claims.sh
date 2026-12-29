#!/bin/bash
# bin/lib/lane-claims.sh — the hive's lane-claim client, shared by every
# Clanker entrypoint (bin/reviewer-farm.sh, bin/scanner-worker.sh, and any
# future lane worker). SOURCE it; never execute it.
#
# THE CONTRACT — one mechanism for every role's lane (issues, review, CI,
# cadence turns):
#   1. SCALE     a scaler reads a role's OFFERABLE depth (lane items no live
#                claim holds), never the raw lane size, and a role at zero
#                replicas loses nothing: a claim is bookkeeping with a TTL,
#                the work itself stays in the lane.
#   2. CLAIM     acquire through the hub before doing any work: exactly one
#                runner can hold an item. The holder is login#instance, so
#                many workers sharing one login still serialize.
#   3. UNIQUE    two runners never work the same item: a lost race answers
#                409 and the worker picks the next item.
#   4. RELEASE   the holder releases explicitly on success, failure and
#                abort, so the item is immediately offerable again.
#   5. TIMEOUT   the claim is a lease: the holder renews it at a third of
#                the TTL the hub granted (a heartbeat for as long as the
#                worker lives), and when the holder disappears the lease
#                lapses and ANY runner may take the item; a dead holder's
#                late result is refused as stale so it cannot double-post.
#
# This library is MECHANICS ONLY. It classifies every answer and never fails
# a turn on its own; the POLICY around a classification — fall back to a
# local ledger, retry the cycle, skip the item — belongs to the entrypoint.
#
# Environment the caller provides:
#   HIVE_URL              hive base URL (no trailing slash)
#   LANE_CLAIMS_TOKEN     bearer token for the claim calls (falls back to
#                         $TOKEN). Sent to curl through a config on stdin,
#                         never on the command line, never logged.
#   LANE_CLAIMS_ROLE      the agent role claiming (falls back to $ROLE)
#   LANE_CLAIMS_INSTANCE  this worker's machine-unique instance id;
#                         lane_claims_instance builds one
# Optional:
#   HIVE_LANE_CLAIM_INSTANCE_HOST  machine name lane_claims_instance uses

# lane_claims_instance <worker-id> — the instance id that makes ONE worker
# process unique across the whole fleet. Worker ids repeat across machines
# (worker-1 on every pod), so the machine name is prefixed; in Kubernetes
# $HOSTNAME is the pod name, unique per pod. The hub composes the claim
# holder as login#instance and bounds the instance to 64 characters of
# letters, digits, dots, underscores and dashes, so the id is sanitized and
# the WHOLE composed instance bounded here: an over-long id would be refused
# 400 on every claim, which the claim classifier reads as "unavailable", and
# the worker would retry its lane forever without ever taking an item.
lane_claims_instance() {
  local host="${HIVE_LANE_CLAIM_INSTANCE_HOST:-${HOSTNAME:-$(hostname 2>/dev/null || printf 'host')}}"
  host="$(printf '%s' "$host" | tr -c 'A-Za-z0-9._-' '_' | cut -c1-40)"
  # "-worker-" is 8 characters; the worker fragment gets whatever of the 64
  # the host prefix leaves, so the composed id always fits. The fragment is
  # sanitized with the same alphabet as the host: the hub refuses anything
  # outside it.
  local max=$(( 64 - 8 - ${#host} ))
  (( max < 1 )) && max=1
  printf '%s-worker-%s' "$host" "$(printf '%s' "$1" | tr -c 'A-Za-z0-9._-' '_' | cut -c1-"$max")"
}

# lane_claims_post <url> <body> — POST body with the token in a curl config
# on stdin. The response body lands in LANE_CLAIMS_BODY and the HTTP status
# in LANE_CLAIMS_HTTP_CODE, both plain globals: this function is always
# called OUTSIDE command substitution, because an assignment made inside a
# $(...) subshell never reaches the caller. A transport failure sets 000 and
# returns 1. The HTTP status is classified by the caller, not curl: the
# claim endpoint answers 409 with a reasoned body the worker must read.
lane_claims_post() {
  local url="$1" body="$2" out
  LANE_CLAIMS_BODY=""
  LANE_CLAIMS_HTTP_CODE="000"
  if ! out="$(printf 'header = "Authorization: Bearer %s"\nheader = "Content-Type: application/json"\n' "${LANE_CLAIMS_TOKEN:-${TOKEN:-}}" |
    curl -sS --connect-timeout 5 --max-time 15 --config - -X POST \
      --write-out '\n%{http_code}' --data-binary "$body" "$url" 2>/dev/null)"; then
    return 1
  fi
  LANE_CLAIMS_HTTP_CODE="${out##*$'\n'}"
  LANE_CLAIMS_BODY="${out%$'\n'*}"
}

lane_claims_role() { printf '%s' "${LANE_CLAIMS_ROLE:-${ROLE:-}}"; }

lane_claims_claim_body() { # <repo> <number>
  jq -cn --arg role "$(lane_claims_role)" --arg repo "$1" --argjson number "$2" \
    --arg instance "${LANE_CLAIMS_INSTANCE:?LANE_CLAIMS_INSTANCE must be set}" \
    --arg lent "${HIVE_REVIEW_LOAN:-}" \
    '{role:$role,repo:$repo,number:$number,instance:$instance} + (if $lent == "1" then {lent:true} else {} end)'
}

lane_claims_release_body() { # <repo> <number> <outcome> [superseded-by] [reason] [next-step] [head-sha] [issues-filed] [issues-verified]
  jq -cn --arg role "$(lane_claims_role)" --arg repo "$1" --argjson number "$2" \
    --arg instance "${LANE_CLAIMS_INSTANCE:?LANE_CLAIMS_INSTANCE must be set}" \
    --arg outcome "$3" --arg by "${4:-}" --arg reason "${5:-}" --arg step "${6:-}" --arg head "${7:-}" \
    --argjson filed "${8:--1}" --argjson verified "${9:--1}" \
    '{role:$role,repo:$repo,number:$number,instance:$instance,outcome:$outcome}
     + (if $by != "" then {superseded_by:$by} else {} end)
     + (if $reason != "" then {reason:$reason} else {} end)
     + (if $step != "" then {next_step:$step} else {} end)
     + (if $head != "" then {head_sha:$head} else {} end)
     + (if $filed >= 0 then {issues_filed:$filed} else {} end)
     + (if $verified >= 0 then {issues_verified:$verified} else {} end)'
}

# lane_claims_claim <repo> <number> — acquire the item through the hub's
# serialised role-work registry (contract properties 2 and 3). Sets
# LANE_CLAIM_RESULT:
#   ok          this worker holds the lease (LANE_CLAIM_JSON carries it)
#   conflict    another holder owns the item (409 held / settling /
#               not_in_lane): pick the next item
#   at_cap      this worker already holds its claim capacity; retry later
#   unavailable the hub claim cannot be relied on right now (unreachable, a
#               refused request, or an older hive that keys claims on the
#               bare login and so cannot serialize one login's workers);
#               the entrypoint decides the policy
# LANE_CLAIM_STATUS and LANE_CLAIM_HELD_BY carry the hub's own words (held,
# settling, not_in_lane, at_cap, claimed, renewed, released, not_held) for
# entrypoints whose policy distinguishes them.
lane_claims_claim() {
  local repo="$1" number="$2" url body resp status holder
  LANE_CLAIM_RESULT="unavailable"
  LANE_CLAIM_JSON=""
  LANE_CLAIM_STATUS=""
  LANE_CLAIM_HELD_BY=""
  LANE_CLAIM_WARN_KIND=""
  LANE_CLAIM_WARN_DETAIL=""
  url="${HIVE_URL:?HIVE_URL must be set}/api/contribute/role-work/claim"
  body="$(lane_claims_claim_body "$repo" "$number")"
  if ! lane_claims_post "$url" "$body"; then
    LANE_CLAIM_WARN_KIND="unreachable"
    LANE_CLAIM_WARN_DETAIL="the claim endpoint was unreachable (HTTP $LANE_CLAIMS_HTTP_CODE)"
    return 0
  fi
  resp="$LANE_CLAIMS_BODY"
  case "$LANE_CLAIMS_HTTP_CODE" in
    200) ;;
    409)
      LANE_CLAIM_RESULT="conflict"
      LANE_CLAIM_STATUS="$(printf '%s' "$resp" | jq -r '.status // "held"' 2>/dev/null || printf 'held')"
      LANE_CLAIM_HELD_BY="$(printf '%s' "$resp" | jq -r '.held_by // ""' 2>/dev/null || printf '')"
      return 0
      ;;
    429) LANE_CLAIM_RESULT="at_cap"; LANE_CLAIM_STATUS="at_cap"; return 0 ;;
    *)
      LANE_CLAIM_WARN_KIND="http-$LANE_CLAIMS_HTTP_CODE"
      LANE_CLAIM_WARN_DETAIL="the claim endpoint answered HTTP $LANE_CLAIMS_HTTP_CODE"
      return 0
      ;;
  esac
  status="$(printf '%s' "$resp" | jq -r '.status // ""' 2>/dev/null || printf '')"
  LANE_CLAIM_STATUS="$status"
  case "$status" in
    claimed|renewed) ;;
    held|settling|not_in_lane)
      LANE_CLAIM_RESULT="conflict"
      LANE_CLAIM_HELD_BY="$(printf '%s' "$resp" | jq -r '.held_by // ""' 2>/dev/null || printf '')"
      return 0
      ;;
    at_cap) LANE_CLAIM_RESULT="at_cap"; return 0 ;;
    *)
      LANE_CLAIM_WARN_KIND="status-${status:-none}"
      LANE_CLAIM_WARN_DETAIL="the claim answer had status '${status:-none}'"
      return 0
      ;;
  esac
  holder="$(printf '%s' "$resp" | jq -r '.claim.holder // ""' 2>/dev/null || printf '')"
  if [[ "$holder" != *"#${LANE_CLAIMS_INSTANCE}" ]]; then
    # The hive granted the claim but keyed it on the shared login alone: it
    # is an older hive without instance-aware holders, so it cannot
    # serialize one login's workers. Give the useless claim back (it would
    # count against the login's capacity and idle other workers) and report
    # it; the entrypoint decides whether to fall back or retry.
    lane_claims_release "$repo" "$number" abandoned >/dev/null 2>&1 || true
    LANE_CLAIM_WARN_KIND="instance-unaware"
    LANE_CLAIM_WARN_DETAIL="the hive's claim answer names holder '${holder:-unknown}' rather than this worker's instance, so it does not serialize workers sharing one login (an older hive?)"
    return 0
  fi
  LANE_CLAIM_JSON="$resp"
  LANE_CLAIM_RESULT="ok"
}

# lane_claims_release <repo> <number> <outcome> [superseded-by] [reason]
#   [next-step] [head-sha] — give
# the lease back (contract property 4). Outcomes are advisory words the hub
# records: completed, failed, abandoned. Three more are acted on for a pull
# request on a fix lane: `superseded` (with the merged pull request that
# carries the change as superseded-by, which the hub verifies itself),
# `no_work_needed` and `not_writable` (each with a one-line reason; a
# `not_writable` reason says what the head still owes, because this worker
# may not push to its branch); the hub then withholds that head from the fix
# lanes until it moves, instead of handing it to the next worker
# (hivecommons/hive#25999, #26624). The head-sha, when the caller knows it
# (a CI item carries the head it was handed), keys the report on that head
# and settles a `head_pushed` release at it. Best-effort: never fails a turn.
lane_claims_release() {
  local repo="$1" number="$2" outcome="$3" by="${4:-}" reason="${5:-}" step="${6:-}" head="${7:-}" url body
  local filed="${8:--1}" verified="${9:--1}"
  LANE_CLAIM_STATUS=""
  url="${HIVE_URL:?HIVE_URL must be set}/api/contribute/role-work/release"
  body="$(lane_claims_release_body "$repo" "$number" "$outcome" "$by" "$reason" "$step" "$head" "$filed" "$verified")"
  lane_claims_post "$url" "$body" || true
  LANE_CLAIM_STATUS="$(printf '%s' "${LANE_CLAIMS_BODY:-}" | jq -r '.status // ""' 2>/dev/null || printf '')"
}

# lane_claims_renew <repo> <number> — the lease heartbeat (contract property
# 5). Returns 0 while the claim is live (renewed) or the answer is not a
# positive refusal (the hub could not be asked, answered a transient 5xx, or
# returned a body the classifier cannot read: the lease may still be live, so
# keep beating — one blip must not lapse the claim and hand the item to
# another machine mid-turn); returns 1 only when the hive POSITIVELY no
# longer recognizes this worker's claim (held by another holder, or gone), so
# a renewal loop stops instead of fighting the new holder.
lane_claims_renew() {
  local repo="$1" number="$2" url body resp status attempt=1
  local tries="${LANE_CLAIMS_RENEW_TRIES:-$LANE_CLAIMS_DEFAULT_RENEW_TRIES}"
  local gap="${LANE_CLAIMS_RENEW_RETRY_S:-$LANE_CLAIMS_DEFAULT_RENEW_RETRY_S}"
  [[ "$tries" =~ ^[0-9]+$ ]] && (( tries >= 1 )) || tries="$LANE_CLAIMS_DEFAULT_RENEW_TRIES"
  [[ "$gap" =~ ^[0-9]+$ ]] || gap="$LANE_CLAIMS_DEFAULT_RENEW_RETRY_S"
  url="${HIVE_URL:?HIVE_URL must be set}/api/contribute/role-work/renew"
  body="$(lane_claims_claim_body "$repo" "$number")"
  while :; do
    status=""
    if lane_claims_post "$url" "$body"; then
      resp="$LANE_CLAIMS_BODY"
      status="$(printf '%s' "$resp" | jq -r '.status // ""' 2>/dev/null || printf '')"
    fi
    LANE_CLAIM_STATUS="$status"
    case "$status" in
      renewed|claimed) return 0 ;;
      # The hub's own positive refusals: another holder owns the item (held),
      # or this worker's claim is gone (not_held). Only these stop the
      # heartbeat.
      held|not_held) return 1 ;;
    esac
    # Anything else (no answer, a 500, a 429, a 401, a proxy's error page, an
    # unreadable body) is not the hub refusing the renewal, and the lease is
    # still running down: ask again after a short pause instead of waiting a
    # whole heartbeat interval, which let one slow answer plus one refused
    # one lapse the claim under a live worker (hivecommons/hive#26188).
    (( attempt >= tries )) && break
    attempt=$((attempt + 1))
    sleep "$gap"
  done
  # Still unanswered: keep beating. The lease lapses on its own if the claim
  # really is gone.
  return 0
}

# lane_claims_renew_sec <claim-json> — the heartbeat interval: a third of
# the lifetime the hub just granted (the claim answer carries the live
# claim_ttl_s), floored at 5s so a short lease is still renewed inside
# itself. Prints nothing when the answer carried no usable lifetime.
lane_claims_renew_sec() {
  local secs
  secs="$(printf '%s' "$1" | jq -r '.claim_ttl_s // empty' 2>/dev/null || true)"
  if [[ "$secs" =~ ^[0-9]+$ ]] && (( secs >= 15 )); then
    secs=$(( secs / 3 ))
    (( secs < 5 )) && secs=5
    printf '%s\n' "$secs"
    return 0
  fi
  return 1
}

# lane_claims_local_renew_sec <ttl-seconds> — the renewal interval to start
# from, before any claim answer carries the hub's own claim_ttl_s: a third
# of the LOCAL ledger's TTL, floored at 30s so a long turn cannot outrun the
# heartbeat. Both entrypoints compute this through the one helper so the
# two cannot drift; lane_claims_renew_sec overrides it once the hub speaks.
lane_claims_local_renew_sec() {
  local secs=$(( $1 / 3 ))
  (( secs < 30 )) && secs=30
  printf '%s\n' "$secs"
}

# lane_claims_heartbeat_sec <renew-sec> <explicit 0|1> <hub-claimed 0|1> <claim-json>
# — the interval a worker's renewer actually beats at, shared by both
# entrypoints so the rule lives in one place. Without a hub claim it is the
# configured interval. With one, a derived interval is replaced by a third of
# the hub's granted claim_ttl_s; an explicit (operator or test) interval is
# honoured but never LONGER than that third, because a heartbeat slower than
# the hub lease lets the claim lapse mid-turn and another machine take the
# item over — the race the lease exists to close. A shorter explicit value is
# kept as given.
lane_claims_heartbeat_sec() {
  local sec="$1" explicit="$2" hub_claimed="$3" hub_sec
  if [[ "$hub_claimed" == "1" ]] && hub_sec="$(lane_claims_renew_sec "$4")"; then
    if [[ "$explicit" != "1" ]] || ! [[ "$sec" =~ ^[0-9]+$ ]] || (( sec > hub_sec )); then
      sec="$hub_sec"
    fi
  fi
  printf '%s\n' "$sec"
}

# ── reading a listed claim record ───────────────────────────────────────────
#
# LANE_CLAIMS_EXPIRY_JQ is a jq prelude (definitions only) every entrypoint
# puts in front of the program that reads a lane listing. It defines
# lane_claim_expiry: the epoch seconds of a claim_expires_at string, or null
# when the value cannot be read.
#
# jq's own fromdateiso8601 accepts ONLY the "...Z" form. The hive has
# serialised this field with a local offset ("2026-12-22T08:30:00-05:00"), and
# a filter that mapped the failed parse to "expired" read EVERY live claim as
# lapsed: workers spent their claim calls on rows other workers held. So this
# reads "Z", "+HH:MM" / "-HH:MM" (and "+HHMM"), with or without fractional
# seconds, and answers null for anything else. The rule for a caller: a
# record of ANOTHER holder whose expiry is null is HELD, never lapsed. Only an
# expiry that was read and has passed makes a row takeable.
# shellcheck disable=SC2016 # a jq program; nothing here is for the shell
LANE_CLAIMS_EXPIRY_JQ='
def lane_claim_expiry:
  if type != "string" then null
  else
    ([capture("^(?<date>[0-9]{4}-[0-9]{2}-[0-9]{2})T(?<time>[0-9]{2}:[0-9]{2}:[0-9]{2})(?:[.][0-9]+)?(?:(?<utc>[Zz])|(?<sign>[+-])(?<oh>[0-9]{2}):?(?<om>[0-9]{2}))$")] | first // null) as $m
    | if $m == null then null
      else
        (try (($m.date + "T" + $m.time + "Z") | fromdateiso8601) catch null) as $wall
        | if $wall == null then null
          elif $m.sign == null then $wall
          else
            ((($m.oh | tonumber) * 3600) + (($m.om | tonumber) * 60)) as $offset
            | if $m.sign == "-" then $wall + $offset else $wall - $offset end
          end
      end
  end;
'

# ── spreading a fleet over one lane ─────────────────────────────────────────
#
# Every worker of a role reads the SAME lane listing. Walking it top-down made
# the whole fleet ask for the first item at once: one worker won, the rest
# spent a claim call each on a 409, and every one of those calls made the hub
# rebuild its queue, which is what pushed the claim endpoint past the worker's
# own curl limit (hivecommons/hive#26024: 15 reviewer workers, 82 "another
# holder has it" and 42 "HTTP 000" in 30 minutes, 9 workers idle beside 9
# unclaimed heads). Two rules, shared by every entrypoint:
#
#   ORDER  lane_claims_order gives each worker its OWN walk of the lane. The
#          hive's priority still leads: a run of neighbouring items with the
#          same priority / end_user / priority_tier keeps its place, and only
#          the order INSIDE a run differs per worker, ranked by a hash of the
#          worker's instance and the item. `priority` is the hive's mark for a
#          starred, end-user or high-priority item (hub.priority_items,
#          hivecommons/hive#26224): without it in the key every row of a
#          reviewer lane, and every PR row of an issue lane, was one run, so
#          a starred PR was as likely to be walked last as first. The order
#          is a pure function of the two, so one worker walks a given lane
#          the same way every pass, and two workers start on different
#          items. An item this worker's own instance still holds comes
#          first: the hub answers the holder's own claim as a renewal, so
#          a restarted worker resumes its item.
#   TRIES  a claim the hub did not confirm (unreachable, 5xx) is no reason to
#          wait on that one item while others sit unclaimed: the entrypoint
#          takes the next candidate, at most lane_claims_pass_tries
#          unconfirmed claims in one pass, so a hub that is down for everyone
#          is not asked once per lane item before the worker backs off.
#
# Optional:
#   HIVE_LANE_CLAIM_SPREAD      0 walks the lane exactly as the hive listed it
#                               (one worker, or a test that pins lane order);
#                               default 1
#   HIVE_LANE_CLAIM_PASS_TRIES  unconfirmed claims one pass may spend before
#                               it backs off; default 3, minimum 1
LANE_CLAIMS_DEFAULT_PASS_TRIES=3
# A renewal the hub did not answer is asked again this many times in all,
# this many seconds apart, before the heartbeat waits for its next tick
# (LANE_CLAIMS_RENEW_TRIES / LANE_CLAIMS_RENEW_RETRY_S override them).
LANE_CLAIMS_DEFAULT_RENEW_TRIES=3
LANE_CLAIMS_DEFAULT_RENEW_RETRY_S=2
# The string hash the order ranks on: h = (h * FACTOR + byte) mod MODULUS from
# SEED. The modulus is the largest prime below 2^25, so the product of two
# hashes stays an exact integer in jq's double arithmetic (below 2^53).
LANE_CLAIMS_HASH_SEED=5381
LANE_CLAIMS_HASH_FACTOR=33
LANE_CLAIMS_HASH_MODULUS=33554393

lane_claims_spread_on() {
  case "${HIVE_LANE_CLAIM_SPREAD:-1}" in
    0|false|no|off) return 1 ;;
  esac
  return 0
}

# lane_claims_pass_tries: how many unconfirmed claims one pass may spend.
lane_claims_pass_tries() {
  local tries="${HIVE_LANE_CLAIM_PASS_TRIES:-}"
  if [[ "$tries" =~ ^[0-9]+$ ]] && (( tries >= 1 )); then
    printf '%s\n' "$tries"
  else
    printf '%s\n' "$LANE_CLAIMS_DEFAULT_PASS_TRIES"
  fi
}

# lane_claims_order: a filter. The lane listing (the role-work answer, an
# object with .items) on stdin, the same listing on stdout with .items in THIS
# worker's order (LANE_CLAIMS_INSTANCE). Nothing is added or dropped: which
# rows are claimable stays the entrypoint's rule. The rank is the item's hash
# cubed times the instance's hash squared, both mod the modulus: neighbouring
# issue numbers and pod names that differ in one character hash to
# neighbouring values, and the powers keep them from ranking as neighbours;
# the product (rather than a sum) makes two workers' orders different
# permutations, not one order rotated, so workers that lose the same race do
# not all fall through to the same second item. A listing jq cannot
# read, a listing without .items, spreading turned off, or no instance, all
# pass through untouched.
lane_claims_order() {
  local lane me="${LANE_CLAIMS_INSTANCE:-}"
  lane="$(cat)"
  if [[ -z "$me" ]] || ! lane_claims_spread_on; then
    printf '%s\n' "$lane"
    return 0
  fi
  printf '%s' "$lane" | jq -c --arg me "$me" \
    --argjson seed "$LANE_CLAIMS_HASH_SEED" --argjson factor "$LANE_CLAIMS_HASH_FACTOR" \
    --argjson mod "$LANE_CLAIMS_HASH_MODULUS" '
    def lane_hash: explode | reduce .[] as $c ($seed; (. * $factor + $c) % $mod);
    def lane_tier: [(.priority // false), (.end_user // false), (.priority_tier // 0)];
    def lane_mine: ((.claimed_by // "") | endswith("#" + $me));
    def lane_rank($mine):
      ("\(.repo // "")#\(.number // 0)" | lane_hash) as $item
      | (((($item * $item) % $mod) * $item) % $mod + 1) * $mine % $mod;
    if (.items | type) == "array" then
      ($me | lane_hash | (. * .) % $mod + 1) as $mine
      | .items |= (
          [.[] | select(lane_mine)]
          + ([.[] | select(lane_mine | not)]
             | reduce .[] as $item ([];
                 ($item | lane_tier) as $tier
                 | if length > 0 and .[-1].tier == $tier
                   then .[:-1] + [.[-1] | .items += [$item]]
                   else . + [{tier: $tier, items: [$item]}] end)
             | map(.items | sort_by(lane_rank($mine)))
             | add // []))
    else . end' 2>/dev/null || printf '%s\n' "$lane"
}

# ── one review turn by an idle scanner worker (hivecommons/hive#27875) ─────
# A scanner worker whose lane had nothing for it asks the hive whether reviews
# are waiting. The hive answers with an assignment only when this login may
# review and its own reviewers are busy; the worker then runs ONE pass of
# reviewer-farm.sh as a reviewer, which takes its own gate check, hub claim and
# verdict delivery, and goes back to its own lane.
#
# HIVE_CLANKER_REVIEW_LOAN=0 keeps a worker on its own role. A brokered worker
# never asks: its broker admits one role.
REVIEW_LOAN_PID=""

# review_loan_policy <root dir> prints the reviewer policy a lent turn reads:
# the checkout's, or the one the contributor image ships. A lent worker's own
# HIVE_REVIEWER_FARM_POLICY is the scanner's, so it is not used.
review_loan_policy() {
  local f
  for f in "${HIVE_CLANKER_REVIEW_LOAN_POLICY:-}" "$1/src/policies/reviewer-queue.md" "$1/share/hive/policies/reviewer-queue.md"; do
    if [[ -n "$f" && -r "$f" ]]; then
      printf '%s' "$f"
      return 0
    fi
  done
  return 1
}

# REVIEW_LOAN_STOPPED is set after a lent review that was not delivered:
# whatever kept the verdict from the hive would keep the next one too.
REVIEW_LOAN_STOPPED=0

review_loan_enabled() { # <root dir>
  [[ "$(lane_claims_role)" == "scanner" && "${HIVE_CLANKER_REVIEW_LOAN:-1}" != "0" ]] || return 1
  [[ "$REVIEW_LOAN_STOPPED" == "0" && -z "${HIVE_CLANKER_BROKER_URL:-}" && -x "$1/bin/reviewer-farm.sh" ]] || return 1
  review_loan_policy "$1" >/dev/null
}

# review_loan_offered asks the hive; 0 means take one review turn. Anything
# but a clear yes (an older hive, no answer) is a no. REVIEW_LOAN_REASON
# carries the hive's reason.
review_loan_offered() {
  local answer
  answer="$(printf 'header = "Authorization: Bearer %s"\n' "${LANE_CLAIMS_TOKEN:-${TOKEN:-}}" |
    curl -sS --fail --connect-timeout 5 --max-time 30 --config - \
      "${HIVE_URL:?HIVE_URL must be set}/api/contribute/role-work?role=scanner&limit=1&review_loan=${LANE_CLAIMS_INSTANCE:?}" 2>/dev/null)" || return 1
  [[ "$(printf '%s' "$answer" | jq -r '.assignment.role // ""' 2>/dev/null)" == "reviewer" ]] || return 1
  # shellcheck disable=SC2034 # read by the scripts that source this file
  REVIEW_LOAN_REASON="$(printf '%s' "$answer" | jq -r '.assignment.reason // ""' 2>/dev/null || true)"
}

# review_loan_turn <root dir> <worker id> <state dir> <repos> — one reviewer
# pass, in a child process the caller's stop trap can end (review_loan_stop).
# The caller exports the token and agent settings under the farm's names. The
# scanner's own prompt and lane source settings do not apply to a review.
# Returns 0 when a review was delivered. A review that ran and was not
# delivered ends loans for this worker.
review_loan_turn() {
  local root="$1" id="$2" state="$3/review-loan" repos="$4" result
  mkdir -p "$state"
  rm -f "$state/result"
  env HIVE_REVIEW_LOAN=1 HIVE_REVIEW_LOAN_RESULT_FILE="$state/result" \
    HIVE_REVIEWER_FARM_CONFIG=/dev/null HIVE_REVIEWER_FARM_ROLE=reviewer \
    HIVE_REVIEWER_FARM_STATE="$state" HIVE_REVIEWER_FARM_REPOS="$repos" \
    HIVE_REVIEWER_FARM_POLICY="$(review_loan_policy "$root")" HIVE_REVIEWER_FARM_SOURCES="" \
    HIVE_REVIEWER_FARM_SOURCES_EXCLUDE="" HIVE_REVIEWER_FARM_PREFER_SOURCES="" \
    HIVE_REVIEWER_FARM_START_JITTER_SEC=0 HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=0 \
    "$root/bin/reviewer-farm.sh" worker "$id" --once </dev/null &
  REVIEW_LOAN_PID=$!
  wait "$REVIEW_LOAN_PID" || true
  REVIEW_LOAN_PID=""
  result="$(cat "$state/result" 2>/dev/null || true)"
  if [[ "$result" == "failed" ]]; then
    REVIEW_LOAN_STOPPED=1
    log "the lent review was not delivered to the hive; this worker takes no more reviews until it restarts (see the reviewer-farm lines above)"
  fi
  [[ "$result" == "delivered" ]]
}

# review_loan_stop ends a review turn in progress; the child releases its claim
# and signs off by itself.
review_loan_stop() {
  local pid="$REVIEW_LOAN_PID"
  [[ -n "$pid" ]] || return 0
  REVIEW_LOAN_PID=""
  kill -TERM "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}
