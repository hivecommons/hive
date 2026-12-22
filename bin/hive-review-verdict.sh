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
#
# Delivery is the HTTP answer, nothing else. A verdict is DELIVERED when the
# hive answers 2xx (or refuses a repeat at the same head as `duplicate`, which
# means it is already recorded). There is no request spool and no result file:
# a reviewer farm measured 31 requested reviews and zero recorded verdicts
# because a spool file nothing drained was treated as a submission
# (hivecommons/hive#25925). The API's own duplicate guard is what makes the
# POST exactly-once, so a repeat is a success, never a retry.
#
# Exit status, so no caller can mistake one outcome for another:
#   0  delivered (recorded now, or already recorded: 409 duplicate)
#   1  not delivered: refused for a reason a retry cannot fix (a stale_head
#      refusal says the PR moved: re-review the current head), an answer that
#      is not the hive's JSON, or an unreachable hive
#   3  not delivered: red_ci. The head's gating check is red and the review
#      swarm leaves red heads to the fix lane. Re-review a green head; do not
#      retry this head.
#   4  not delivered: 422 malformed even after the summary repair below.
# Any refusal prints the reason to stderr and the JSON response to stdout.
#
# Rate limiting: a 429 rate_limited answer carries retry_after_s, how long
# until a slot frees in the window that refused. Rather than discarding the
# finished review, the script HOLDS the verdict and redelivers the same
# payload after that wait, so a reviewer farm sharing one login's budget
# still lands every verdict (hivecommons/hive#25951). Two knobs bound the
# hold: HIVE_REVIEWER_VERDICT_MAX_ATTEMPTS deliveries per call (default 3)
# and HIVE_REVIEWER_VERDICT_MAX_WAIT_SEC, the longest single wait honoured
# (default 1800). A wait longer than that, or a limit that survives the last
# attempt, prints the response and exits not-delivered (1); re-running the
# same command after the named interval redelivers, because the verdict file
# is untouched.

# The hive's verdict schema bounds report.summary at this many characters
# (outputschema MaxSummaryLength). A longer summary is refused as
# `422 malformed`, and the farm's summaries routinely run 2300-2800, so a
# complete review was dropped on shape alone (#25460). The review COMMENT is
# not bounded, so the record is truncated while the PR still gets every word.
MAX_VERDICT_SUMMARY_CHARS=2000
TRUNCATION_MARK=" ...[truncated in the verdict record; full text in the review comment]"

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
PRESENCE_TTL=120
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

TOKEN="${HIVE_REVIEWER_TOKEN:-}"
if [ -z "$TOKEN" ]; then
  TOKEN_FILE="${HIVE_REVIEWER_TOKEN_FILE:-$HOME/.config/hive/reviewer-token}"
  if [ -r "$TOKEN_FILE" ]; then
    TOKEN="$(tr -d '\r\n' <"$TOKEN_FILE")"
  fi
fi
[ -n "$TOKEN" ] || die "no reviewer token (set HIVE_REVIEWER_TOKEN or HIVE_REVIEWER_TOKEN_FILE)"

# HIVE_LANE_CLAIM_INSTANCE, when set, is the reviewer-farm worker instance
# that claimed this PR's review lane (the same login#instance the hub's
# role-work claim registry holds). It rides along with the role so the hub
# can refuse a STALE holder's verdict: if this worker's claim expired after
# it died and another worker took the PR over, the late verdict is refused
# instead of racing the new holder's turn. Empty keeps the verdict claim-free
# (an on-pod or one-off reviewer), which the hive accepts unchanged.
CLAIM_ROLE="${HIVE_WORKER_ROLE:-reviewer}"
CLAIM_INSTANCE="${HIVE_LANE_CLAIM_INSTANCE:-}"

# post_verdict submits one verdict payload. It prints nothing: the answer is
# the HTTP_CODE / POST_RESPONSE globals, the single channel every classifier
# below reads (a caller that wanted stdout would see a response that diverges
# from the globals after the 422 repair's second POST).
#   $1  the verdict report: one JSON object, or an array of them
#   $2  post_comment: "true", "false", or "" to omit the field entirely (the
#       historic payload shape, which every hive accepts)
#   $3  the review body text for this call
# Sets HTTP_CODE (the status the hive answered, 000 when it could not be
# reached) and POST_RESPONSE (the body) so the caller can classify the
# outcome without a second request. curl runs WITHOUT --fail on purpose: a
# 4xx body carries the hive's {ok,status,reason} and that is the answer.
HTTP_CODE=""
POST_RESPONSE=""
post_verdict() {
  local report="$1" post_comment="$2" body="$3" payload out code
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
    HTTP_CODE="000"; POST_RESPONSE=""
    return 0
  }
  out="$(mktemp "${TMPDIR:-/tmp}/hive-review-verdict.XXXXXX")"
  code="$(printf 'header = "Authorization: Bearer %s"\nheader = "Content-Type: application/json"\n' "$TOKEN" |
    curl -sS --max-time 30 --config - -o "$out" -w '%{http_code}' \
      -X POST "$HIVE_URL/api/contribute/review-verdict" \
      --data-binary "$payload" 2>/dev/null)" || code="000"
  HTTP_CODE="$code"
  POST_RESPONSE="$(cat "$out" 2>/dev/null || true)"
  rm -f "$out"
  return 0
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

# post_and_hold submits one payload and, while the hive answers rate_limited,
# holds the verdict and redelivers the SAME payload after the retry_after_s
# the refusal names, so a finished review is never discarded over a shared
# login's budget (hivecommons/hive#25951). The hold is bounded by
# MAX_ATTEMPTS deliveries and the MAX_WAIT_SEC cap; when either is exhausted
# the rate_limited response is left in RESPONSE/HTTP_CODE for the caller's
# refusal handling — the verdict file is untouched, so re-running the same
# command redelivers. An unreachable hive (HTTP_CODE 000, no body) is not
# rate_limited and is likewise left for refuse_or_exit. Sets RESPONSE and
# HTTP_CODE from the final attempt.
post_and_hold() {
  local report="$1" post_comment="$2" body="$3" attempt=1 wait
  post_verdict "$report" "$post_comment" "$body" >/dev/null
  RESPONSE="$POST_RESPONSE"
  while [ "$(response_status "$RESPONSE")" = "rate_limited" ]; do
    # No retry_after_s (an older hive): back off a minute rather than
    # busy-retrying.
    wait="$(response_retry_after "$RESPONSE")"
    [ -n "$wait" ] || wait=60
    if [ "$attempt" -ge "$MAX_ATTEMPTS" ]; then
      echo "hive-review-verdict: still rate limited after $MAX_ATTEMPTS attempts; the verdict was NOT discarded — re-run this same command after the wait the reason names" >&2
      return 0
    fi
    if [ "$wait" -gt "$MAX_WAIT_SEC" ]; then
      echo "hive-review-verdict: rate limited with a retry-after of ${wait}s, longer than the HIVE_REVIEWER_VERDICT_MAX_WAIT_SEC cap of ${MAX_WAIT_SEC}s; the verdict was NOT discarded — re-run this same command in ${wait}s" >&2
      return 0
    fi
    echo "hive-review-verdict: rate limited, holding the verdict and redelivering in ${wait}s (attempt $attempt of $MAX_ATTEMPTS): $(response_reason "$RESPONSE")" >&2
    sleep "$wait"
    attempt=$((attempt + 1))
    post_verdict "$report" "$post_comment" "$body" >/dev/null
    RESPONSE="$POST_RESPONSE"
  done
}

# deliver submits one call and applies the one repair the API's shape check
# can need: a summary over the cap is truncated and the SAME call submitted
# once more. Exactly one retry, never a loop; a second malformed answer is
# reported by the caller. A rate_limited answer is held and redelivered
# first (post_and_hold). Sets RESPONSE, HTTP_CODE, TRUNCATED.
RESPONSE=""
TRUNCATED=0
deliver() {
  local report="$1" post_comment="$2" body="$3" repaired
  TRUNCATED=0
  post_and_hold "$report" "$post_comment" "$body"
  if [ "$HTTP_CODE" = "422" ] && summary_refused "$RESPONSE"; then
    repaired="$(truncate_reports "$report")" ||
      die "could not truncate the verdict summaries to the ${MAX_VERDICT_SUMMARY_CHARS}-character cap"
    echo "hive-review-verdict: the hive refused the verdict as malformed because a summary exceeds the ${MAX_VERDICT_SUMMARY_CHARS}-character cap; truncating the verdict record (the review comment keeps the full text) and submitting once more" >&2
    TRUNCATED=1
    post_and_hold "$repaired" "$post_comment" "$body"
  fi
  printf '%s\n' "$RESPONSE"
}

# supports_post_comment probes the hive for the progressive-delivery option
# before the first perspective is submitted. The probe is a read (GET on the
# verdict path) that records and posts nothing, so a hive that predates the
# option is discovered here rather than by a comment per perspective.
# Returns 0 when supported, 1 when the hive answered without the option, and 2
# when the hive could not be reached, so an outage is never reported as a hive
# that predates post_comment.
supports_post_comment() {
  local probe
  probe="$(printf 'header = "Authorization: Bearer %s"\n' "$TOKEN" |
    curl -sS --max-time 10 --config - "$HIVE_URL/api/contribute/review-verdict" 2>/dev/null)" || return 2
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
  [ "$probe_rc" -eq 2 ] && die "could not reach the hive at $HIVE_URL to check post_comment support; retry once it is reachable"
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

# response_ok is true when the hive answered ok:true.
response_ok() {
  json_body "$1" || return 1
  printf '%s' "$1" | jq -e '.ok == true' >/dev/null 2>&1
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

# delivered is the completion contract: the hive answered 2xx, or answered
# ok:true. Most callers see the two coincide; checking both means a future
# success status that adds no `ok` field still counts as delivered, and a
# body-less 2xx can never be read as a lost verdict. A body-less FAILURE is
# never delivered: json_body refuses the empty string, because jq -e over no
# input exits 0 and would read an unreachable hive as a recorded verdict.
delivered() {
  case "$HTTP_CODE" in
    2??) return 0 ;;
  esac
  json_body "$RESPONSE" || return 1
  printf '%s' "$RESPONSE" | jq -e '.ok == true' >/dev/null 2>&1
}

# response_reason prints the hive's refusal reason.
response_reason() {
  printf '%s' "$1" | jq -r '.reason // "the hive refused the verdict with no reason"' 2>/dev/null ||
    printf '%s' "the hive refused the verdict"
}

# response_retry_after prints the retry_after_s a rate_limited answer carries,
# empty when the hive sent none. A non-numeric value reads as empty so a bad
# payload degrades to the default backoff instead of a sleep(1) busy-loop.
response_retry_after() {
  local s
  s="$(printf '%s' "$1" | jq -r '.retry_after_s // ""' 2>/dev/null)" || return 0
  case "$s" in ''|*[!0-9]*) printf '' ;; *) printf '%s' "$s" ;; esac
}

# MAX_ATTEMPTS deliveries of one payload, and the longest single wait
# honoured, bound the rate-limit hold (see the header). Both are knobs so a
# constrained caller can refuse to wait at all.
MAX_ATTEMPTS="${HIVE_REVIEWER_VERDICT_MAX_ATTEMPTS:-3}"
MAX_WAIT_SEC="${HIVE_REVIEWER_VERDICT_MAX_WAIT_SEC:-1800}"

# unreachable reports an answer that never arrived. A transport failure is not
# a refusal, and it must never read as a recorded verdict.
unreachable() {
  [ "$HTTP_CODE" = "000" ] || [ -z "$RESPONSE" ]
}

# is_duplicate reports the API's duplicate guard: this verdict is ALREADY
# recorded for this head, so the submission succeeded. Treating it as a
# failure is what made a worker retry a review that had already landed.
# An empty body is no duplicate (jq -e over no input exits 0; see json_body).
is_duplicate() {
  json_body "$1" || return 1
  printf '%s' "$1" | jq -e '((.status // "") == "duplicate")' >/dev/null 2>&1
}

# refuse_or_exit <response> — never returns when the response is a refusal.
# The three measured outcomes each get their own message and exit code, and
# none of them is retried: a retry cannot turn a red head green, a repeated
# duplicate is still a duplicate, and a shape refusal needs a different
# report, not another POST.
refuse_or_exit() {
  local response="$1" status
  status="$(response_status "$response")"
  if unreachable; then
    echo "hive-review-verdict: NOT DELIVERED: could not reach $HIVE_URL/api/contribute/review-verdict" >&2
    exit "$EXIT_NOT_DELIVERED"
  fi
  case "$status" in
    red_ci)
      echo "hive-review-verdict: NOT DELIVERED (red_ci): $(response_reason "$response")" >&2
      echo "hive-review-verdict: the head's gating check is red, so this verdict was refused rather than lost. Retrying this head cannot succeed: the fix lane owns red heads. Re-review once a green head exists." >&2
      exit "$EXIT_RED_CI"
      ;;
    stale_head)
      # A head-mismatch refusal: the verdict judged a head the PR has left.
      # Nothing about the report is wrong, so it is not EXIT_MALFORMED — the
      # remedy is to re-review the current head, not to repair the report.
      echo "hive-review-verdict: NOT DELIVERED (stale_head; HTTP $HTTP_CODE): $(response_reason "$response")" >&2
      echo "hive-review-verdict: the PR has moved past the head this verdict judged; re-review the current head and submit that verdict instead" >&2
      exit "$EXIT_NOT_DELIVERED"
      ;;
    malformed)
      echo "hive-review-verdict: NOT DELIVERED (malformed; HTTP $HTTP_CODE): $(response_reason "$response")" >&2
      exit "$EXIT_MALFORMED"
      ;;
    *)
      if [ -n "$status" ]; then
        echo "hive-review-verdict: NOT DELIVERED ($status; HTTP $HTTP_CODE): $(response_reason "$response")" >&2
      else
        echo "hive-review-verdict: NOT DELIVERED (HTTP $HTTP_CODE): the hive answered with a body that is not its JSON refusal shape (a proxy or gateway error page); the verdict was not recorded" >&2
      fi
      exit "$EXIT_NOT_DELIVERED"
      ;;
  esac
}

RESPONSE=""
# PROGRESSIVE_SETTLED marks a run whose final perspective was already recorded
# in an earlier turn: the trailing ok check is satisfied by that recovery, not
# by this run's answer.
PROGRESSIVE_SETTLED=0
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
          PROGRESSIVE_SETTLED=1
        elif is_duplicate "$RESPONSE"; then
          echo "hive-review-verdict: perspective $COUNT/$COUNT was already recorded and its comment is on the PR; nothing to do" >&2
          PROGRESSIVE_SETTLED=1
        else
          refuse_or_exit "$RESPONSE"
        fi
      fi
    else
      deliver "$ONE" "false" ""
      if response_ok "$RESPONSE"; then
        :
      elif is_duplicate "$RESPONSE"; then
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
if [ "$PROGRESSIVE_SETTLED" != "1" ] && ! delivered; then
  if is_duplicate "$RESPONSE"; then
    # Exactly-once by construction: the API already holds this verdict for this
    # head. That is a delivered review, not a failure, and re-sending it would
    # only spend another rate-limit slot to be told the same thing.
    echo "hive-review-verdict: already recorded: $(response_reason "$RESPONSE")" >&2
    echo "hive-review-verdict: treating the duplicate as success; the verdict for $REPO#$NUMBER at $HEAD is on the hive" >&2
  else
    refuse_or_exit "$RESPONSE"
  fi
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
