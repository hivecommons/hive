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
#                   perspectives are ALL already recorded is still refused as
#                   "duplicate": retrying identical work posts nothing, so it
#                   must not read as success.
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
# Exit status: 0 only when the hive answers ok:true. Any refusal prints the
# reason to stderr and the JSON response to stdout, so a caller cannot mistake
# a drop for success.

set -euo pipefail

HIVE_URL="${HIVE_URL:-http://127.0.0.1:8080}"
HIVE_URL="${HIVE_URL%/}"

REPO=""; NUMBER=""; HEAD=""; VERDICT_FILE=""; VERDICTS_FILE=""; BODY_FILE=""; BODY=""
while [ $# -gt 0 ]; do
  case "$1" in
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

PAYLOAD="$(jq -cn \
  --arg repo "$REPO" \
  --argjson number "$NUMBER" \
  --arg head "$HEAD" \
  --arg body "$BODY" \
  --argjson report "$REPORT" \
  --arg role "$CLAIM_ROLE" \
  --arg instance "$CLAIM_INSTANCE" \
  '{repo: $repo, number: $number, head_sha: $head, body: $body, report: $report, role: $role, instance: $instance}')"

RESPONSE="$(
  printf 'header = "Authorization: Bearer %s"\nheader = "Content-Type: application/json"\n' "$TOKEN" |
    curl -sS --max-time 30 --config - \
      -X POST "$HIVE_URL/api/contribute/review-verdict" \
      --data-binary "$PAYLOAD"
)" || die "could not reach the hive at $HIVE_URL/api/contribute/review-verdict"

printf '%s\n' "$RESPONSE"
if ! printf '%s' "$RESPONSE" | jq -e '.ok == true' >/dev/null 2>&1; then
  REASON="$(printf '%s' "$RESPONSE" | jq -r '.reason // "the hive refused the verdict with no reason"' 2>/dev/null || printf '%s' "the hive refused the verdict")"
  echo "hive-review-verdict: verdict NOT recorded: $REASON" >&2
  exit 1
fi
# A review just happened: refresh presence. Display only, so a failure here
# never turns a recorded verdict into a failed command.
announce_presence
