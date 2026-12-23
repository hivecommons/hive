#!/bin/bash
# hive-pr-read.sh — read one pull request through the hive instead of `gh`.
#
# A reviewer outside the hive pod used to spend a review turn on `gh pr view`,
# `gh pr diff`, `gh pr checks` and a fresh checkout, all charged to the same
# shared GitHub budget the fleet works from. The hive serves those facts itself
# at GET /api/contribute/pr-read: the PR's metadata (repo, number, head SHA,
# title, author, base), every changed file with its patch hunks, and the head's
# check summary. The hive reads them with its own GitHub App credential, so
# this command needs no GitHub credential of its own.
#
# The hive authorizes the caller server-side, exactly as the verdict route
# does: the token is validated against GitHub, and the resulting login must
# hold the Clanker reviewer grant and a reviewer grant that names the
# repository. An unknown identity, an ungranted role, or a repository outside
# the grant is refused with the reason, never silently.
#
# Usage:
#   hive-pr-read.sh --repo <owner/repo> --number <N> [--head <sha>]
#
#   --head  the SHA the caller was assigned. The hive still answers with the
#           CURRENT head and sets head_mismatch:true when the PR has moved, so
#           a stale queue row cannot make you re-review a head the hive has
#           already judged.
#
# Configuration:
#   HIVE_URL                     hive base URL (default http://127.0.0.1:8080)
#   HIVE_REVIEWER_TOKEN          GitHub token, sent to curl on stdin only
#   HIVE_REVIEWER_TOKEN_FILE     file holding that token
#                                (default ~/.config/hive/reviewer-token)
#   HIVE_CLANKER_BROKER_URL      opt-in credential broker mode: the read goes
#                                to <broker>/hive with no token of its own,
#                                and the two token settings are ignored
#
# Output: the JSON payload on stdout, pretty-printed when jq is available.
# Exit status: 0 only when the hive answers 200. A refusal prints the hive's
# reason to stderr and the body to stdout, so a caller cannot mistake it for a
# read.

set -euo pipefail

HIVE_URL="${HIVE_URL:-http://127.0.0.1:8080}"
HIVE_URL="${HIVE_URL%/}"

REPO=""; NUMBER=""; HEAD=""
while [ $# -gt 0 ]; do
  case "$1" in
    --repo|-R) REPO="$2"; shift 2;;
    --repo=*) REPO="${1#*=}"; shift;;
    --number|-n) NUMBER="$2"; shift 2;;
    --number=*) NUMBER="${1#*=}"; shift;;
    --head) HEAD="$2"; shift 2;;
    --head=*) HEAD="${1#*=}"; shift;;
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

die() { echo "hive-pr-read: $*" >&2; exit 2; }

[ -n "$REPO" ] || die "--repo is required"
[ -n "$NUMBER" ] || die "--number (or a PR URL) is required"
case "$NUMBER" in
  ''|*[!0-9]*) die "--number must be a positive pull request number";;
esac

if [ -n "${HIVE_CLANKER_BROKER_URL:-}" ]; then
  # Credential broker mode (src/docs/clanker-isolation.md): this process holds
  # no token and must not look for one. The broker adds the real credential;
  # if it is down the read fails, it never falls back to a direct call.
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

URL="$HIVE_URL/api/contribute/pr-read?repo=$(printf '%s' "$REPO" | sed 's# #%20#g')&number=$NUMBER"
if [ -n "$HEAD" ]; then
  URL="$URL&head=$HEAD"
fi

BODY_FILE="$(mktemp)"
trap 'rm -f "$BODY_FILE"' EXIT

STATUS="$(
  printf 'header = "Authorization: Bearer %s"\n' "$TOKEN" |
    curl -sS --max-time 60 --config - -o "$BODY_FILE" -w '%{http_code}' "$URL"
)" || die "could not reach the hive at $HIVE_URL/api/contribute/pr-read"

if [ "$STATUS" != "200" ]; then
  cat "$BODY_FILE"
  REASON=""
  if command -v jq >/dev/null 2>&1; then
    REASON="$(jq -r '.error // ""' "$BODY_FILE" 2>/dev/null || true)"
  fi
  echo "hive-pr-read: the hive refused the read (HTTP $STATUS)${REASON:+: $REASON}" >&2
  exit 1
fi

if command -v jq >/dev/null 2>&1; then
  jq . "$BODY_FILE"
else
  cat "$BODY_FILE"
fi
