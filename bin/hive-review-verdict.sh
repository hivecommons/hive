#!/bin/bash
# hive-review-verdict.sh — deliver an outside reviewer's verdict to the hive.
#
# A reviewer running OUTSIDE the hive (a ClankeR on an operator's laptop, a
# local reviewer farm worker) can post a GitHub comment, but the hive's
# Activity Monitor counts perspectives only from the verdicts it records
# itself. This command submits one structured verdict, or one array of them,
# to POST /api/contribute/review-verdict so the counter, the audit trail and
# every downstream scoring see the review exactly as a resident verdict.
#
# The hive authorizes the caller server-side: the token below is validated
# against GitHub, and the resulting login must hold the reviewer role in
# review.external_verdicts.grants. An unknown identity or an ungranted one is
# refused with the reason, never silently dropped.
#
# Usage:
#   hive-review-verdict.sh --repo <owner/repo> --number <N> [--head <sha>] \
#     (--verdict-file <report.json> | --verdicts-file <reports.json>) \
#     [--body-file <text>]
#
#   --verdict-file  one JSON verdict object for one perspective at the
#                   reviewed head. The head comes from the report's own
#                   head_sha; --head, if given, is only a confirmation and a
#                   mismatch is refused.
#   --defer-comment with --verdict-file: record this one perspective and post
#                   nothing (also accepted as --no-comment). This is how a
#                   fan-out reviewer delivers each judgement the moment its
#                   sub-agent returns, so the hive's "Review n/5" chevrons
#                   advance while the turn is still working. The submission
#                   that completes the head's perspective coverage (the last
#                   one to arrive, whether it is sent with this flag or
#                   plainly) posts the ONE aggregated comment for the whole
#                   set; no call ever posts one comment per perspective. A
#                   deferred call may omit --body-file, because nothing is
#                   posted.
#   --verdicts-file one JSON array with one verdict object per perspective,
#                   for a reviewer that fanned out to a sub-agent per
#                   perspective and collected their reports. All elements
#                   must judge the same PR, name the same head, and use
#                   distinct perspective names. The hive validates every
#                   element, posts ONE comment-only review for the whole
#                   array, and records every perspective.
#
#                   A perspective already recorded for this head (by an
#                   earlier single-perspective turn, for example) is SKIPPED,
#                   not refused: the new perspectives are recorded and posted
#                   in one comment, and the response names both sets.
#                   "perspectives" lists what was recorded and "skipped" lists
#                   what a prior verdict already covered. An array whose
#                   perspectives are ALL already recorded is answered
#                   "duplicate" and exits 0: the verdict is already on the
#                   hive, so the repeat is a delivered set, not a failure, and
#                   re-sending it would only spend another rate-limit slot to
#                   be told the same thing.
#   --progressive   with --verdicts-file: deliver the perspectives one at a
#                   time instead of in one combined call, so the hive's
#                   "Review n/5" chevrons advance after each judgement rather
#                   than jumping from 0/5 to 5/5. Each perspective except the
#                   last is submitted with post_comment:false (recorded, no
#                   comment); the last is submitted with the aggregated body
#                   and the hive posts its ONE comment-only review for the
#                   whole set. The body, the footer and the recorded verdicts
#                   are the same as the combined call produces.
#
#                   Before it starts, the script probes the hive's capability
#                   (GET on the verdict path). A hive that predates the option
#                   is answered by today's single combined call instead, never
#                   by one comment per perspective. A perspective an earlier
#                   turn already recorded is reported and skipped, so a
#                   resumed fan-out still completes. A final perspective an
#                   earlier turn already recorded is not an error either: the
#                   run re-sends it suppressed so the hive posts any
#                   aggregated comment it still owes.
#   --body-file     the review comment text. Defaults to the report summary,
#                   or to one labelled summary per perspective for an array.
#                   The hive neutralises slash commands, the dashboard
#                   approval shape and hive markers before posting, and posts
#                   it as a COMMENT review, never an approval.
#
# Configuration:
#   HIVE_URL                     hive base URL (default http://127.0.0.1:8080)
#   HIVE_REVIEWER_TOKEN          GitHub token, sent to curl on stdin only
#   HIVE_REVIEWER_TOKEN_FILE     file holding that token
#                                (default ~/.config/hive/reviewer-token)
#   HIVE_CLANKER_BROKER_URL      opt-in credential broker mode: the verdict
#                                goes to <broker>/hive with no token of its
#                                own, and the two token settings are ignored
#
#   HIVE_REVIEW_VERDICT_MAX_ATTEMPTS      POSTs per call before giving up on a
#                                hive that cannot be reached, answers 5xx or
#                                answers 429 (default 9)
#   HIVE_REVIEW_VERDICT_RETRY_BASE_S      first backoff wait; doubles each
#                                attempt (default 5)
#   HIVE_REVIEW_VERDICT_RETRY_CAP_S       longest single backoff wait
#                                (default 60)
#   HIVE_REVIEW_VERDICT_RETRY_BUDGET_S    most seconds one call may spend
#                                waiting, backoff and Retry-After together
#                                (default 540)
#   HIVE_REVIEW_MODEL            the model that wrote this review, for example
#                                claude-sonnet-5.5. Recorded with the verdict
#                                and named in the public review comment. Unset,
#                                the report is sent as it was written, and a
#                                report that names no model is recorded as
#                                unknown.
#   HIVE_REVIEW_DELIVERY_LOG     when set, a file this command appends one
#                                JSON line to for every delivery outcome
#                                (delivered, duplicate, red_ci, stale_head,
#                                stale_holder, malformed, rate_limited,
#                                unreachable, refused). The reviewer farm sets
#                                it per turn and reads it afterwards, so the
#                                farm itself knows whether the turn delivered
#                                (hivecommons/hive#25963).
#
# Delivery is the HTTP answer, nothing else. A verdict is DELIVERED when the
# hive answers 2xx with its own JSON success answer (ok:true and recorded), or
# refuses a repeat at the same head as `duplicate`, which means it is already
# recorded. A 2xx whose body is anything else (a proxy's HTML page) is NOT a
# delivery. There is no request spool and no result file:
# a reviewer farm measured 31 requested reviews and zero recorded verdicts
# because a spool file nothing drained was treated as a submission
# (hivecommons/hive#25925). The API's own duplicate guard is what makes the
# POST exactly-once, so a repeat is a success, never a retry.
#
# A finished verdict is HELD, not discarded, while the hive is away. A hive
# that is restarting (connection refused, timeout, any 5xx) is retried with a
# doubling backoff, and a 429 waits for the hive's Retry-After header (or the
# retry_after_s field, or the backoff when neither is sent) and redelivers.
# Both are bounded by the attempt count and the wait budget above; the
# duplicate guard makes a repeat POST safe. A refusal a retry cannot change
# (duplicate, red_ci, stale_head, stale_holder, malformed, 401/403) is never
# retried.
#
# Exit status, so no caller can mistake one outcome for another:
#   0  delivered (recorded now, or already recorded: 409 duplicate)
#   1  not delivered: refused for a reason a retry cannot fix (a stale_head
#      refusal says the PR moved: re-review the current head), an answer that
#      is not the hive's JSON, or a hive that stayed unreachable, kept
#      answering 5xx or kept answering 429 until the retry bounds ran out
#   3  not delivered: red_ci. The head's gating check is red and the review
#      swarm leaves red heads to the fix lane. Re-review a green head; do not
#      retry this head.
#   4  not delivered: 422 malformed even after the summary repair below.
# Any refusal prints the reason to stderr and the JSON response to stdout.

# The hive's verdict schema bounds report.summary at this many characters
# (outputschema MaxSummaryLength). A longer summary is refused as
# `422 malformed`, and the farm's summaries routinely run 2300-2800, so a
# complete review was dropped on shape alone (#25460). The review COMMENT is
# not bounded, so the record is truncated while the PR still gets every word.
MAX_VERDICT_SUMMARY_CHARS=2000
TRUNCATION_MARK=" ...[truncated in the verdict record; full text in the review comment]"

# Retry bounds for a hive that is away (restart, upgrade) or rate limiting.
# The defaults wait 5+10+20+40+60+60+60+60 = 315 s across nine attempts, which
# covers a hive restart of several minutes, and the budget keeps one call
# under ten minutes even when the hive names a long Retry-After.
DEFAULT_MAX_ATTEMPTS=9
DEFAULT_RETRY_BASE_S=5
DEFAULT_RETRY_CAP_S=60
DEFAULT_RETRY_BUDGET_S=540
# Longest one POST may take, and longest the capability probe may take.
POST_TIMEOUT_S=30
PROBE_TIMEOUT_S=10
# The status curl reports when no HTTP answer arrived at all.
HTTP_CODE_NONE="000"
HTTP_TOO_MANY_REQUESTS="429"

EXIT_NOT_DELIVERED=1
EXIT_RED_CI=3
EXIT_MALFORMED=4

set -euo pipefail

HIVE_URL="${HIVE_URL:-http://127.0.0.1:8080}"
HIVE_URL="${HIVE_URL%/}"

REPO=""; NUMBER=""; HEAD=""; VERDICT_FILE=""; VERDICTS_FILE=""; BODY_FILE=""; BODY=""
PROGRESSIVE=0
DEFER_COMMENT=0
while [ $# -gt 0 ]; do
  case "$1" in
    --progressive) PROGRESSIVE=1; shift;;
    --defer-comment|--no-comment) DEFER_COMMENT=1; shift;;
    --repo|-R) REPO="$2"; shift 2;;
    --repo=*) REPO="${1#*=}"; shift;;
    --number|-n) NUMBER="$2"; shift 2;;
    --number=*) NUMBER="${1#*=}"; shift;;
    --head) HEAD="$2"; shift 2;;
    --head=*) HEAD="${1#*=}"; shift;;
    --verdict-file) VERDICT_FILE="$2"; shift 2;;
    --verdict-file=*) VERDICT_FILE="${1#*=}"; shift;;
    --verdicts-file) VERDICTS_FILE="$2"; shift 2;;
    --verdicts-file=*) VERDICTS_FILE="${1#*=}"; shift;;
    --body-file|-F) BODY_FILE="$2"; shift 2;;
    --body-file=*) BODY_FILE="${1#*=}"; shift;;
    --body|-b) BODY="$2"; shift 2;;
    --body=*) BODY="${1#*=}"; shift;;
    *)
      if [ -z "$NUMBER" ]; then
        case "$1" in
          http://*|https://*) NUMBER="$(printf '%s' "$1" | sed -n 's#.*/\(issues\|pull\)/\([0-9][0-9]*\).*#\2#p')";;
          [0-9]*) NUMBER="$1";;
        esac
      fi
      shift;;
  esac
done

die() { echo "hive-review-verdict: $*" >&2; exit 2; }

# uint_or <value> <default> prints value when it is a whole non-negative
# number and the default otherwise, so a mistyped knob cannot turn the retry
# loop into an arithmetic error or an unbounded wait.
uint_or() {
  case "$1" in
    ''|*[!0-9]*) printf '%s' "$2" ;;
    *) printf '%s' "$1" ;;
  esac
}
MAX_ATTEMPTS="$(uint_or "${HIVE_REVIEW_VERDICT_MAX_ATTEMPTS:-}" "$DEFAULT_MAX_ATTEMPTS")"
[ "$MAX_ATTEMPTS" -ge 1 ] || MAX_ATTEMPTS=1
RETRY_BASE_S="$(uint_or "${HIVE_REVIEW_VERDICT_RETRY_BASE_S:-}" "$DEFAULT_RETRY_BASE_S")"
RETRY_CAP_S="$(uint_or "${HIVE_REVIEW_VERDICT_RETRY_CAP_S:-}" "$DEFAULT_RETRY_CAP_S")"
RETRY_BUDGET_S="$(uint_or "${HIVE_REVIEW_VERDICT_RETRY_BUDGET_S:-}" "$DEFAULT_RETRY_BUDGET_S")"
DELIVERY_LOG="${HIVE_REVIEW_DELIVERY_LOG:-}"

command -v jq >/dev/null 2>&1 || die "jq is required"
[ -n "$REPO" ] || die "--repo is required"
[ -n "$NUMBER" ] || die "--number (or a PR URL) is required"
if [ -n "$VERDICT_FILE" ] && [ -n "$VERDICTS_FILE" ]; then
  die "--verdict-file and --verdicts-file are mutually exclusive"
fi
[ -n "$VERDICT_FILE" ] || [ -n "$VERDICTS_FILE" ] || die "one of --verdict-file or --verdicts-file is required"
if [ "$PROGRESSIVE" = "1" ] && [ -z "$VERDICTS_FILE" ]; then
  die "--progressive delivers a perspective set one call at a time and needs --verdicts-file"
fi
if [ "$DEFER_COMMENT" = "1" ] && [ -n "$VERDICTS_FILE" ]; then
  die "--defer-comment records ONE perspective and needs --verdict-file; use --progressive for a whole array"
fi

if [ -n "$VERDICTS_FILE" ]; then
  [ -f "$VERDICTS_FILE" ] || die "verdicts file not found: $VERDICTS_FILE"
  REPORT="$(cat "$VERDICTS_FILE")"
  # A non-array would be accepted by the hive as a single object; this flag
  # promises a set, so a mistyped object is refused here rather than recorded
  # as one perspective and silently missing the rest.
  if ! printf '%s' "$REPORT" | jq -e 'type == "array" and length > 0' >/dev/null 2>&1; then
    die "verdicts file must hold a non-empty JSON array of perspective verdicts"
  fi
  if ! printf '%s' "$REPORT" | jq -e '[.[] | type == "object"] | all' >/dev/null 2>&1; then
    die "every element of the verdicts array must be a JSON object"
  fi
  REPORT_HEAD="$(printf '%s' "$REPORT" | jq -r '.[0].head_sha // ""')"
  [ -n "$REPORT_HEAD" ] || die "the first verdict has no head_sha; every verdict must name the commit it judged"
  # One submission judges one head. The hive refuses an array whose elements
  # name different heads, but a caller that assembled the wrong set should
  # hear it before the round trip.
  OFF_HEAD="$(printf '%s' "$REPORT" | jq -r --arg h "$REPORT_HEAD" '[.[] | select((.head_sha // "") != $h)] | length')"
  [ "$OFF_HEAD" = "0" ] || die "$OFF_HEAD verdict(s) in the array do not carry head_sha $REPORT_HEAD; every verdict must judge the same head"
  DUPLICATE="$(printf '%s' "$REPORT" | jq -r '[.[].perspective] | group_by(.) | map(select(length > 1)) | map(.[0]) | join(", ")')"
  [ -z "$DUPLICATE" ] || die "these perspectives appear more than once in the array: $DUPLICATE"
else
  [ -f "$VERDICT_FILE" ] || die "verdict file not found: $VERDICT_FILE"
  REPORT="$(cat "$VERDICT_FILE")"
  if ! printf '%s' "$REPORT" | jq -e 'type == "object"' >/dev/null 2>&1; then
    die "verdict file must hold one JSON object (one perspective), not an array or other JSON; use --verdicts-file for an array"
  fi
  REPORT_HEAD="$(printf '%s' "$REPORT" | jq -r '.head_sha // ""')"
  [ -n "$REPORT_HEAD" ] || die "the verdict file has no head_sha; it must name the commit the review judged"
fi
if [ -n "${HIVE_REVIEW_MODEL:-}" ]; then
  # Set in the report itself, a field every hive already reads. What the
  # operator configured beats what the agent believes it is.
  REPORT="$(printf '%s' "$REPORT" | jq -c --arg model "$HIVE_REVIEW_MODEL" \
    'if type == "array" then map(.review_model = $model) else .review_model = $model end')" ||
    die "could not add the review model to the verdict"
fi
# A --head the caller supplies may only confirm the report, never point the
# recorder at a different commit than the one that was reviewed.
if [ -n "$HEAD" ]; then
  case "$REPORT_HEAD" in
    "$HEAD"|"$HEAD"*) ;;
    *) die "--head $HEAD does not match the report's head_sha $REPORT_HEAD" ;;
  esac
fi
HEAD="$REPORT_HEAD"

if [ -n "$BODY_FILE" ]; then
  if [ "$BODY_FILE" = "-" ]; then
    BODY="$(cat)"
  elif [ -f "$BODY_FILE" ]; then
    BODY="$(cat "$BODY_FILE")"
  else
    die "body file not found: $BODY_FILE"
  fi
fi
if [ -z "$BODY" ]; then
  if [ -n "$VERDICTS_FILE" ]; then
    # One comment covering several judgements: label each summary with the
    # perspective it came from, or the reader cannot tell them apart.
    BODY="$(printf '%s' "$REPORT" | jq -r 'map("**" + (.perspective // "unknown") + "**: " + (if (.summary // "") == "" then "no summary supplied." else .summary end)) | join("\n\n")')"
  else
    BODY="$(printf '%s' "$REPORT" | jq -r '.summary // ""')"
  fi
fi

# announce_presence refreshes this worker's presence after a verdict, so the
# hive's "All agents" view keeps a running external reviewer listed even when
# the caller is not the reviewer farm. It is DISPLAY ONLY, best-effort, and
# never changes the verdict's exit status. Set HIVE_WORKER_PRESENCE=0 to skip.
#
# The payload OMITS items rather than sending []: an omitted items list only
# refreshes the TTL and leaves the record's current work untouched, while an
# empty array is an explicit clear. Under the reviewer farm this script runs
# with HIVE_WORKER_INSTANCE set to the farm's own instance, so sending [] used
# to wipe the PR the farm had just claimed until its next heartbeat. The farm
# still clears the row itself when a turn ends.
# The lease asked for is the caller's (the reviewer farm exports the lifetime
# of its own heartbeat as HIVE_WORKER_PRESENCE_TTL, so this refresh never
# outlives what the farm would have asked for); a one-off reviewer gets the
# default.
DEFAULT_PRESENCE_TTL=120
PRESENCE_TTL="${HIVE_WORKER_PRESENCE_TTL:-$DEFAULT_PRESENCE_TTL}"
case "$PRESENCE_TTL" in
  ''|*[!0-9]*) PRESENCE_TTL="$DEFAULT_PRESENCE_TTL" ;;
esac
announce_presence() {
  case "${HIVE_WORKER_PRESENCE:-1}" in
    0|false|no) return 0 ;;
  esac
  local role="${HIVE_WORKER_ROLE:-reviewer}"
  local instance="${HIVE_WORKER_INSTANCE:-reviewer-$$}"
  local payload
  payload="$(jq -cn --arg role "$role" --arg instance "$instance" \
    --argjson ttl "$PRESENCE_TTL" \
    '{role: $role, instance: $instance, ttl_s: $ttl}' 2>/dev/null)" || return 0
  printf 'header = "Authorization: Bearer %s"\nheader = "Content-Type: application/json"\n' "$TOKEN" |
    curl -sS --max-time 5 --config - -X POST \
      "$HIVE_URL/api/contribute/worker-presence" --data-binary "$payload" >/dev/null 2>&1 || true
  return 0
}

if [ -n "${HIVE_CLANKER_BROKER_URL:-}" ]; then
  # Credential broker mode (src/docs/clanker-isolation.md): this process holds
  # no token and must not look for one. The broker adds the real credential;
  # if it is down the delivery fails and is retried, it never falls back to a
  # direct call.
  # shellcheck source=bin/lib/clanker-broker.sh
  . "$(cd "$(dirname "$0")" && pwd)/lib/clanker-broker.sh" || die "broker mode is set but lib/clanker-broker.sh is missing"
  HIVE_URL="$(clanker_broker_url)/hive"
  TOKEN="$CLANKER_BROKER_PLACEHOLDER"
else
  TOKEN="${HIVE_REVIEWER_TOKEN:-}"
  if [ -z "$TOKEN" ]; then
    TOKEN_FILE="${HIVE_REVIEWER_TOKEN_FILE:-$HOME/.config/hive/reviewer-token}"
    if [ -r "$TOKEN_FILE" ]; then
      TOKEN="$(tr -d '\r\n' <"$TOKEN_FILE")"
    fi
  fi
  [ -n "$TOKEN" ] || die "no reviewer token (set HIVE_REVIEWER_TOKEN or HIVE_REVIEWER_TOKEN_FILE)"
fi

# HIVE_LANE_CLAIM_INSTANCE, when set, is the reviewer-farm worker instance
# that claimed this PR's review lane (the same login#instance the hub's
# role-work claim registry holds). It rides along with the role so the hub
# can refuse a STALE holder's verdict: if this worker's claim expired after
# it died and another worker took the PR over, the late verdict is refused
# instead of racing the new holder's turn. Empty keeps the verdict claim-free
# (an on-pod or one-off reviewer), which the hive accepts unchanged.
CLAIM_ROLE="${HIVE_WORKER_ROLE:-reviewer}"
CLAIM_INSTANCE="${HIVE_LANE_CLAIM_INSTANCE:-}"

# post_verdict_once submits one verdict payload, once. It prints nothing: the
# answer is the HTTP_CODE / POST_RESPONSE / RETRY_AFTER_S globals, the single
# channel every classifier below reads (a caller that wanted stdout would see
# a response that diverges from the globals after the 422 repair's second
# POST).
#   $1  the verdict report: one JSON object, or an array of them
#   $2  post_comment: "true", "false", or "" to omit the field entirely (the
#       historic payload shape, which every hive accepts)
#   $3  the review body text for this call
# Sets HTTP_CODE (the status the hive answered, 000 when it could not be
# reached), POST_RESPONSE (the body) and RETRY_AFTER_S (the whole seconds of a
# Retry-After response header, empty when absent or not a number of seconds)
# so the caller can classify the outcome without a second request. curl runs
# WITHOUT --fail on purpose: a 4xx body carries the hive's {ok,status,reason}
# and that is the answer.
HTTP_CODE=""
POST_RESPONSE=""
RETRY_AFTER_S=""
post_verdict_once() {
  local report="$1" post_comment="$2" body="$3" payload out headers code
  RETRY_AFTER_S=""
  payload="$(jq -cn \
    --arg repo "$REPO" \
    --argjson number "$NUMBER" \
    --arg head "$HEAD" \
    --arg body "$body" \
    --argjson report "$report" \
    --arg role "$CLAIM_ROLE" \
    --arg instance "$CLAIM_INSTANCE" \
    --arg post_comment "$post_comment" \
    '{repo: $repo, number: $number, head_sha: $head, body: $body, report: $report, role: $role, instance: $instance}
     | if $post_comment == "" then . else . + {post_comment: ($post_comment == "true")} end')" || {
    HTTP_CODE="$HTTP_CODE_NONE"; POST_RESPONSE=""
    return 0
  }
  out="$(mktemp "${TMPDIR:-/tmp}/hive-review-verdict.XXXXXX")"
  headers="$(mktemp "${TMPDIR:-/tmp}/hive-review-verdict.XXXXXX")"
  code="$(printf 'header = "Authorization: Bearer %s"\nheader = "Content-Type: application/json"\n' "$TOKEN" |
    curl -sS --max-time "$POST_TIMEOUT_S" --config - -o "$out" -D "$headers" -w '%{http_code}' \
      -X POST "$HIVE_URL/api/contribute/review-verdict" \
      --data-binary "$payload" 2>/dev/null)" || code="$HTTP_CODE_NONE"
  HTTP_CODE="$code"
  POST_RESPONSE="$(cat "$out" 2>/dev/null || true)"
  # Header names are case-insensitive and a proxy may add its own copy, so the
  # last one wins. Only the delta-seconds form is honoured; an HTTP-date falls
  # back to the body field or the backoff.
  RETRY_AFTER_S="$(tr -d '\r' <"$headers" 2>/dev/null |
    sed -n 's/^[Rr][Ee][Tt][Rr][Yy]-[Aa][Ff][Tt][Ee][Rr]:[[:space:]]*\([0-9][0-9]*\)[[:space:]]*$/\1/p' | tail -n 1 || true)"
  rm -f "$out" "$headers"
  return 0
}

# retryable_answer reports whether the last answer is one a later POST can
# change: no answer at all, any 5xx (the hive is restarting behind its proxy,
# or it recorded the verdict and failed a later step, which a repeat settles
# through the duplicate guard), or a 429. Every other answer is the hive's
# decision about this verdict and is never retried.
retryable_answer() {
  case "$HTTP_CODE" in
    "$HTTP_CODE_NONE"|5??|"$HTTP_TOO_MANY_REQUESTS") return 0 ;;
  esac
  return 1
}

# backoff_wait_s <attempt> prints the doubling backoff for the wait that
# follows the given attempt (1-based), bounded by the cap.
backoff_wait_s() {
  local attempt="$1" wait_s="$RETRY_BASE_S" i=1
  while [ "$i" -lt "$attempt" ] && [ "$wait_s" -lt "$RETRY_CAP_S" ]; do
    wait_s=$((wait_s * 2))
    i=$((i + 1))
  done
  [ "$wait_s" -le "$RETRY_CAP_S" ] || wait_s="$RETRY_CAP_S"
  printf '%s' "$wait_s"
}

# rate_limit_wait_s <attempt> prints how long a 429 asks the client to hold
# the verdict: the Retry-After header, else the body's retry_after_s, else the
# backoff (a hive that sends neither, or one whose limit can never admit the
# submission and so omits both).
rate_limit_wait_s() {
  local attempt="$1" field
  if [ -n "$RETRY_AFTER_S" ]; then
    printf '%s' "$RETRY_AFTER_S"
    return 0
  fi
  field="$(printf '%s' "$POST_RESPONSE" | jq -r '(.retry_after_s // empty) | select(type == "number" and . >= 0) | ceil' 2>/dev/null || true)"
  if [ -n "$(uint_or "$field" "")" ]; then
    printf '%s' "$field"
    return 0
  fi
  backoff_wait_s "$attempt"
}

# post_verdict submits one verdict payload and HOLDS it across an outage: a
# retryable answer (see retryable_answer) is waited out and the same payload
# sent again, until an answer that is not retryable arrives, the attempts run
# out, or the next wait would pass the wait budget. The verdict is never
# dropped on the first refused connection: a hive upgrade restarts the hive
# for minutes while reviewers are mid-review (hivecommons/hive#25963).
# Sets ATTEMPTS and RETRY_GAVE_UP (the reason the loop stopped on a retryable
# answer, empty otherwise) beside post_verdict_once's globals.
ATTEMPTS=0
RETRY_GAVE_UP=""
post_verdict() {
  local attempt=1 waited=0 wait_s why
  RETRY_GAVE_UP=""
  while :; do
    post_verdict_once "$@"
    ATTEMPTS="$attempt"
    retryable_answer || return 0
    if [ "$HTTP_CODE" = "$HTTP_TOO_MANY_REQUESTS" ]; then
      wait_s="$(rate_limit_wait_s "$attempt")"
      why="the hive is rate limiting this reviewer (HTTP $HTTP_CODE)"
    else
      wait_s="$(backoff_wait_s "$attempt")"
      if [ "$HTTP_CODE" = "$HTTP_CODE_NONE" ]; then
        why="the hive could not be reached"
      else
        why="the hive answered HTTP $HTTP_CODE"
      fi
    fi
    if [ "$attempt" -ge "$MAX_ATTEMPTS" ]; then
      RETRY_GAVE_UP="gave up after $attempt attempt(s)"
      return 0
    fi
    if [ $((waited + wait_s)) -gt "$RETRY_BUDGET_S" ]; then
      RETRY_GAVE_UP="gave up after $attempt attempt(s): the next wait of ${wait_s}s would pass the ${RETRY_BUDGET_S}s wait budget"
      return 0
    fi
    echo "hive-review-verdict: $why on attempt $attempt/$MAX_ATTEMPTS; holding the verdict and sending it again in ${wait_s}s" >&2
    sleep "$wait_s"
    waited=$((waited + wait_s))
    attempt=$((attempt + 1))
  done
}

# truncate_reports caps every summary field the verdict schema bounds, keeping
# the first characters and appending an explicit marker. Nothing is dropped
# silently: the record says it was truncated and where the full text lives.
# The object/array shape is preserved, so a --verdicts-file set stays a set.
truncate_reports() {
  printf '%s' "$1" | jq -c \
    --argjson cap "$MAX_VERDICT_SUMMARY_CHARS" \
    --arg mark "$TRUNCATION_MARK" '
    def capstr($n):
      if (type == "string") and (length > $n)
      then .[0:($n - ($mark | length))] + $mark
      else . end;
    def capfindings:
      if ((.findings // []) | type) == "array"
      then .findings |= map(if has("summary") then .summary |= capstr($cap) else . end)
      else . end;
    def capreport:
      (if has("summary") then .summary |= capstr($cap) else . end) | capfindings;
    if type == "array" then map(capreport) else capreport end'
}

# summary_refused reports whether a response is the 422 the summary cap
# produces, so only THAT malformed reason earns the truncating repair; any
# other shape refusal is reported as is and never retried.
summary_refused() {
  json_body "$1" || return 1
  printf '%s' "$1" | jq -e '
    ((.status // "") == "malformed")
    and ((.reason // "") | test("summary"; "i"))
    and ((.reason // "") | test("at most"; "i"))' >/dev/null 2>&1
}

# deliver submits one call and applies the one repair the API's shape check
# can need: a summary over the cap is truncated and the SAME call submitted
# once more. Exactly one retry, never a loop; a second malformed answer is
# reported by the caller. Sets RESPONSE, HTTP_CODE, TRUNCATED and LAST_REPORT
# (the report this call carried, which journal_outcome names).
RESPONSE=""
TRUNCATED=0
LAST_REPORT=""
deliver() {
  local report="$1" post_comment="$2" body="$3" repaired
  TRUNCATED=0
  LAST_REPORT="$report"
  post_verdict "$report" "$post_comment" "$body" >/dev/null
  RESPONSE="$POST_RESPONSE"
  if [ "$HTTP_CODE" = "422" ] && summary_refused "$RESPONSE"; then
    repaired="$(truncate_reports "$report")" ||
      die "could not truncate the verdict summaries to the ${MAX_VERDICT_SUMMARY_CHARS}-character cap"
    echo "hive-review-verdict: the hive refused the verdict as malformed because a summary exceeds the ${MAX_VERDICT_SUMMARY_CHARS}-character cap; truncating the verdict record (the review comment keeps the full text) and submitting once more" >&2
    TRUNCATED=1
    post_verdict "$repaired" "$post_comment" "$body" >/dev/null
    RESPONSE="$POST_RESPONSE"
  fi
  printf '%s\n' "$RESPONSE"
}

# supports_post_comment probes the hive for the progressive-delivery option
# before the first perspective is submitted. The probe is a read (GET on the
# verdict path) that records and posts nothing, so a hive that predates the
# option is discovered here rather than by a comment per perspective.
# Returns 0 when supported, 1 when the hive answered without the option, and 2
# when the hive could not be reached, so an outage is never reported as a hive
# that predates post_comment. A hive that is away (no answer, or a 5xx from
# the proxy in front of it) is waited out with the same bounds as the POST: a
# probe that gave up at once would discard the finished verdict before the
# POST's own retry ever ran.
supports_post_comment() {
  local probe out code attempt=1 waited=0 wait_s
  while :; do
    out="$(mktemp "${TMPDIR:-/tmp}/hive-review-verdict.XXXXXX")"
    code="$(printf 'header = "Authorization: Bearer %s"\n' "$TOKEN" |
      curl -sS --max-time "$PROBE_TIMEOUT_S" --config - -o "$out" -w '%{http_code}' \
        "$HIVE_URL/api/contribute/review-verdict" 2>/dev/null)" || code="$HTTP_CODE_NONE"
    probe="$(cat "$out" 2>/dev/null || true)"
    rm -f "$out"
    case "$code" in
      "$HTTP_CODE_NONE"|5??) ;;
      *) break ;;
    esac
    [ "$attempt" -lt "$MAX_ATTEMPTS" ] || return 2
    wait_s="$(backoff_wait_s "$attempt")"
    [ $((waited + wait_s)) -le "$RETRY_BUDGET_S" ] || return 2
    echo "hive-review-verdict: the hive did not answer the capability probe (HTTP $code) on attempt $attempt/$MAX_ATTEMPTS; holding the verdict and probing again in ${wait_s}s" >&2
    sleep "$wait_s"
    waited=$((waited + wait_s))
    attempt=$((attempt + 1))
  done
  [ -n "$probe" ] || return 1
  printf '%s' "$probe" | jq -e '.post_comment == true' >/dev/null 2>&1
}

if [ "$PROGRESSIVE" = "1" ] && ! supports_post_comment; then
  # Degrade to today's behaviour exactly: one combined submission, one
  # comment for the whole set. Never one comment per perspective.
  echo "hive-review-verdict: this hive does not support post_comment; submitting the perspective set in one combined call" >&2
  PROGRESSIVE=0
fi
if [ "$DEFER_COMMENT" = "1" ]; then
  probe_rc=0
  supports_post_comment || probe_rc=$?
  [ "$probe_rc" -eq 2 ] && die "could not reach the hive at $HIVE_URL to check post_comment support; the verdict file is untouched, so run the same command again once the hive is reachable"
fi
if [ "$DEFER_COMMENT" = "1" ] && [ "${probe_rc:-0}" -ne 0 ]; then
  # A single deferred perspective cannot be emulated: on a hive without the
  # option it would post a comment of its own, which is the one thing this
  # path must never do. Refuse and tell the caller how to degrade.
  die "this hive does not support post_comment, so a deferred perspective would post its own comment; collect the perspectives and submit them once with --verdicts-file instead"
fi

# json_body <text> — succeeds only when the text is one non-empty JSON value.
# jq -e over EMPTY input exits 0, so every `jq -e` predicate below would
# otherwise read a body that never arrived (curl failed; HTTP_CODE 000) as
# the predicate's success: an unreachable hive counted as a recorded verdict
# and the run exited 0 (found in review rework on #25928). The guard lives
# here once instead of in every caller.
json_body() {
  [ -n "$1" ] || return 1
  printf '%s' "$1" | jq -e 'type != null' >/dev/null 2>&1
}

# response_ok is true when the last answer is a delivery. Every caller passes
# the response deliver just set, so it is the same question delivered answers.
response_ok() {
  [ "$1" = "$RESPONSE" ] && delivered
}

# response_status prints the hive's status field, empty when absent. A body
# that is not the hive's JSON (a proxy's HTML 502 page, an empty reply) must
# print empty, never kill the script: jq's parse error would otherwise end the
# run under set -e with jq's own exit 4 — the code documented as "malformed
# after the summary repair" — and no message, so a transport failure read as a
# bad report (found in review of #25928).
response_status() {
  printf '%s' "$1" | jq -r '.status // ""' 2>/dev/null || printf ''
}

# delivered is the completion contract: a 2xx status AND the route's own JSON
# success answer. The route answers a recorded verdict with ok:true,
# status:"recorded" and recorded:true, and a recovered aggregated comment with
# ok:true and status:"comment_recovered"; nothing else is a delivery. A 2xx
# alone proves only that SOMETHING answered: a proxy's 200 HTML page (a login
# wall, a maintenance page, a misrouted HIVE_URL) used to read as a recorded
# verdict (hivecommons/hive#25963). An empty body is never delivered either:
# jq -e over no input exits 0, which json_body refuses.
delivered() {
  case "$HTTP_CODE" in
    2??) ;;
    *) return 1 ;;
  esac
  json_body "$RESPONSE" || return 1
  printf '%s' "$RESPONSE" | jq -e '
    type == "object" and .ok == true
    and (.recorded == true or .status == "recorded" or .status == "comment_recovered")' >/dev/null 2>&1
}

# response_reason prints the hive's refusal reason.
response_reason() {
  printf '%s' "$1" | jq -r '.reason // "the hive refused the verdict with no reason"' 2>/dev/null ||
    printf '%s' "the hive refused the verdict"
}

# unreachable reports an answer that never arrived. A transport failure is not
# a refusal, and it must never read as a recorded verdict. An answer that DID
# arrive with an empty body is a different outcome (not the hive's JSON) and is
# reported with its HTTP status.
unreachable() {
  [ "$HTTP_CODE" = "$HTTP_CODE_NONE" ]
}

# is_duplicate reports the API's duplicate guard: this verdict is ALREADY
# recorded for this head, so the submission succeeded. Treating it as a
# failure is what made a worker retry a review that had already landed.
# An empty body is no duplicate (jq -e over no input exits 0; see json_body).
is_duplicate() {
  json_body "$1" || return 1
  printf '%s' "$1" | jq -e '((.status // "") == "duplicate")' >/dev/null 2>&1
}

# journal_outcome <outcome> appends this call's delivery outcome to the
# per-turn delivery log when a caller asked for one (HIVE_REVIEW_DELIVERY_LOG,
# set by the reviewer farm). The exit status is seen only by the agent that
# ran this command; the log is what lets the farm itself tell a delivered turn
# from one whose agent exited 0 after a refusal (hivecommons/hive#25963). It
# names the perspectives of the report the last deliver call carried. Best
# effort and never fatal: a line that cannot be written leaves the farm with
# no delivery on record, which it treats as not delivered.
journal_outcome() {
  [ -n "$DELIVERY_LOG" ] || return 0
  local line
  line="$(jq -cn \
    --arg outcome "$1" \
    --arg repo "$REPO" \
    --arg number "$NUMBER" \
    --arg head "$HEAD" \
    --arg code "$HTTP_CODE" \
    --arg attempts "$ATTEMPTS" \
    --arg report "$LAST_REPORT" '
    ($report | try fromjson catch null) as $r
    | {at: (now | floor | todate), outcome: $outcome, repo: $repo,
       number: ($number | tonumber? // $number), head_sha: $head,
       http_code: $code, attempts: ($attempts | tonumber? // 0),
       perspectives: [(if ($r | type) == "array" then $r[] else $r end)
                      | objects | .perspective // empty | strings]}' 2>/dev/null)" || return 0
  printf '%s\n' "$line" >>"$DELIVERY_LOG" 2>/dev/null || true
  return 0
}

# gave_up_note prints why the retry loop stopped, as a message suffix, when
# the last answer was one it had been retrying.
gave_up_note() {
  [ -z "$RETRY_GAVE_UP" ] || printf '; %s' "$RETRY_GAVE_UP"
}

# refuse_or_exit <response> — never returns when the response is a refusal.
# Each outcome gets its own message, journal word and exit code. The hive's
# own decisions about the verdict are final here: a retry cannot turn a red
# head green, a repeated duplicate is still a duplicate, a stale holder stays
# stale, and a shape refusal needs a different report, not another POST. The
# outage answers (unreachable, 5xx, 429) reach this point only after
# post_verdict's bounded retries ran out.
refuse_or_exit() {
  local response="$1" status
  status="$(response_status "$response")"
  if unreachable; then
    echo "hive-review-verdict: NOT DELIVERED: could not reach $HIVE_URL/api/contribute/review-verdict$(gave_up_note). The verdict file is untouched: run the same command again once the hive is back." >&2
    journal_outcome unreachable
    exit "$EXIT_NOT_DELIVERED"
  fi
  case "$status" in
    red_ci)
      echo "hive-review-verdict: NOT DELIVERED (red_ci): $(response_reason "$response")" >&2
      echo "hive-review-verdict: the head's gating check is red, so this verdict was refused rather than lost. Retrying this head cannot succeed: the fix lane owns red heads. Re-review once a green head exists." >&2
      journal_outcome red_ci
      exit "$EXIT_RED_CI"
      ;;
    stale_head)
      # A head-mismatch refusal: the verdict judged a head the PR has left.
      # Nothing about the report is wrong, so it is not EXIT_MALFORMED — the
      # remedy is to re-review the current head, not to repair the report.
      echo "hive-review-verdict: NOT DELIVERED (stale_head; HTTP $HTTP_CODE): $(response_reason "$response")" >&2
      echo "hive-review-verdict: the PR has moved past the head this verdict judged; re-review the current head and submit that verdict instead" >&2
      journal_outcome stale_head
      exit "$EXIT_NOT_DELIVERED"
      ;;
    stale_holder)
      # This worker's lane claim lapsed and a coworker of the same login took
      # the PR over. The new holder owns the review now; sending this verdict
      # again would only race it.
      echo "hive-review-verdict: NOT DELIVERED (stale_holder; HTTP $HTTP_CODE): $(response_reason "$response")" >&2
      echo "hive-review-verdict: another worker holds this PR's review now; do not retry, the new holder delivers the verdict" >&2
      journal_outcome stale_holder
      exit "$EXIT_NOT_DELIVERED"
      ;;
    malformed)
      echo "hive-review-verdict: NOT DELIVERED (malformed; HTTP $HTTP_CODE): $(response_reason "$response")" >&2
      journal_outcome malformed
      exit "$EXIT_MALFORMED"
      ;;
    rate_limited)
      echo "hive-review-verdict: NOT DELIVERED (rate_limited; HTTP $HTTP_CODE): $(response_reason "$response")$(gave_up_note)" >&2
      echo "hive-review-verdict: the verdict was held for the waits the hive asked for and is still refused. The verdict file is untouched: run the same command again later; do not re-review." >&2
      journal_outcome rate_limited
      exit "$EXIT_NOT_DELIVERED"
      ;;
    *)
      if [ -n "$status" ]; then
        echo "hive-review-verdict: NOT DELIVERED ($status; HTTP $HTTP_CODE): $(response_reason "$response")$(gave_up_note)" >&2
      else
        echo "hive-review-verdict: NOT DELIVERED (HTTP $HTTP_CODE): the answer is not the hive's JSON (a proxy or gateway page), so the verdict was not recorded$(gave_up_note)" >&2
      fi
      case "$HTTP_CODE" in
        5??) journal_outcome unreachable ;;
        "$HTTP_TOO_MANY_REQUESTS") journal_outcome rate_limited ;;
        *) journal_outcome refused ;;
      esac
      exit "$EXIT_NOT_DELIVERED"
      ;;
  esac
}

# presence_phase <word> — tell the reviewer farm's heartbeat where this turn
# is. The farm names a per-worker file in HIVE_WORKER_PRESENCE_PHASE_FILE and
# sends its one word with every presence beat; the delivery below is the one
# part of a turn the farm cannot see, and it can last minutes when the hive is
# away and the verdict is held. Display only and best-effort: it never changes
# what is delivered or this command's exit status, and without the variable
# (any caller but the farm) it does nothing.
presence_phase() {
  [ -n "${HIVE_WORKER_PRESENCE_PHASE_FILE:-}" ] || return 0
  { printf '%s\n' "$1" >"$HIVE_WORKER_PRESENCE_PHASE_FILE.tmp.$$" &&
    mv "$HIVE_WORKER_PRESENCE_PHASE_FILE.tmp.$$" "$HIVE_WORKER_PRESENCE_PHASE_FILE"; } 2>/dev/null || true
  return 0
}
# Whatever way this command ends (delivered, refused, given up), the turn is
# back to reviewing: the farm clears the row itself when the turn finishes.
trap 'presence_phase reviewing' EXIT
presence_phase delivering

RESPONSE=""
if [ "$PROGRESSIVE" = "1" ]; then
  COUNT="$(printf '%s' "$REPORT" | jq 'length')"
  INDEX=0
  while [ "$INDEX" -lt "$COUNT" ]; do
    ONE="$(printf '%s' "$REPORT" | jq -c ".[$INDEX]")"
    if [ "$INDEX" -eq $((COUNT - 1)) ]; then
      # The last perspective completes coverage: it carries the aggregated
      # body and the hive posts the one comment covering every perspective.
      deliver "$ONE" "true" "$BODY"
      if ! response_ok "$RESPONSE"; then
        if ! is_duplicate "$RESPONSE"; then
          refuse_or_exit "$RESPONSE"
        fi
        # The final perspective landed in an earlier turn (a resumed fan-out).
        # The aggregated comment may still be owed, so re-send the SAME
        # perspective suppressed: the hive posts the still-owed comment and
        # answers comment_recovered, or refuses a harmless duplicate when the
        # comment is already on the PR. Either way the set is complete.
        deliver "$ONE" "false" "$BODY"
        if response_ok "$RESPONSE"; then
          echo "hive-review-verdict: final perspective was already recorded; the hive posted the aggregated comment it still owed" >&2
          journal_outcome duplicate
        elif is_duplicate "$RESPONSE"; then
          echo "hive-review-verdict: perspective $COUNT/$COUNT was already recorded and its comment is on the PR; nothing to do" >&2
          journal_outcome duplicate
        else
          refuse_or_exit "$RESPONSE"
        fi
      else
        journal_outcome delivered
      fi
    else
      deliver "$ONE" "false" ""
      if response_ok "$RESPONSE"; then
        journal_outcome delivered
      elif is_duplicate "$RESPONSE"; then
        journal_outcome duplicate
        # An earlier turn already recorded this perspective at this head; it
        # is already counted, so the rest of the set still proceeds.
        echo "hive-review-verdict: perspective $((INDEX + 1))/$COUNT already recorded at this head; continuing" >&2
      else
        refuse_or_exit "$RESPONSE"
      fi
    fi
    INDEX=$((INDEX + 1))
  done
else
  POST_COMMENT=""
  if [ "$DEFER_COMMENT" = "1" ]; then
    POST_COMMENT="false"
  fi
  deliver "$REPORT" "$POST_COMMENT" "$BODY"
fi
if [ "$PROGRESSIVE" = "1" ]; then
  # Every perspective was classified and journalled inside the loop, which
  # exits through refuse_or_exit on anything that is not a delivery.
  :
elif ! delivered; then
  if is_duplicate "$RESPONSE"; then
    # Exactly-once by construction: the API already holds this verdict for this
    # head. That is a delivered review, not a failure, and re-sending it would
    # only spend another rate-limit slot to be told the same thing.
    echo "hive-review-verdict: already recorded: $(response_reason "$RESPONSE")" >&2
    echo "hive-review-verdict: treating the duplicate as success; the verdict for $REPO#$NUMBER at $HEAD is on the hive" >&2
    journal_outcome duplicate
  else
    refuse_or_exit "$RESPONSE"
  fi
else
  journal_outcome delivered
fi
if [ "$TRUNCATED" = "1" ]; then
  echo "hive-review-verdict: recorded the verdict with its summaries truncated to $MAX_VERDICT_SUMMARY_CHARS characters; the posted comment carries the full text" >&2
fi
# A recorded verdict with comment_deferred set means this submission did not
# complete the head's perspective coverage, so the aggregated comment is still
# owed and nothing was posted. That is the normal answer to a --defer-comment
# step; it is a warning only when this call was expected to publish.
if json_body "$RESPONSE" && printf '%s' "$RESPONSE" | jq -e '.comment_deferred == true' >/dev/null 2>&1; then
  echo "hive-review-verdict: verdict recorded, no comment posted: the head's perspective coverage is not complete, so the aggregated comment is still owed. The submission that completes coverage posts it." >&2
fi
# A review just happened: refresh presence. Display only, so a failure here
# never turns a recorded verdict into a failed command.
announce_presence
