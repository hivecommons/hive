#!/usr/bin/env bash
# contribute-funnel-canary.sh — check the public /contribute join funnel the way
# a newcomer sees it (#29125, spec in #28125).
#
# Fetches the landing page, takes every https://…/contribute link on it, and
# GETs <base>/api/contribute/status for each. Only HTTP 200 passes; redirects are
# not followed. Listed URLs are self-reported by hives, so they are validated,
# always quoted and never evaluated.
#
# Env: HIVE_LANDING_URL (default https://hive.hivecommons.dev/contribute),
#      HIVE_CANARY_RETRY_DELAY seconds between attempts (default 20).
# Exit: 0 all healthy, 1 any failure.
set -uo pipefail

LANDING="${HIVE_LANDING_URL:-https://hive.hivecommons.dev/contribute}"
DELAY="${HIVE_CANARY_RETRY_DELAY:-20}"
ATTEMPTS=3

resp="$(curl -sS --max-time 15 -w '\n%{http_code}' "$LANDING" 2>/dev/null)"
code="${resp##*$'\n'}"
body="${resp%$'\n'*}"
if [ "$code" != 200 ]; then
  echo "landing unavailable: $LANDING returned HTTP ${code:-000}"
  exit 1
fi

mapfile -t bases < <(printf '%s\n' "$body" \
  | grep -oE 'href="https://[A-Za-z0-9._:-]+(/[A-Za-z0-9._~/-]*)?/contribute"' \
  | sed -E 's/^href="//; s#/contribute"$##' | sort -u)
if [ "${#bases[@]}" -eq 0 ]; then
  echo "no hives listed on $LANDING"
  exit 1
fi

failed=0
for base in "${bases[@]}"; do
  status=000
  for ((i = 1; i <= ATTEMPTS; i++)); do
    status="$(curl -sS --max-time 10 -o /dev/null -w '%{http_code}' "$base/api/contribute/status" 2>/dev/null)"
    [ "$status" = 200 ] && break
    [ "$i" -lt "$ATTEMPTS" ] && sleep "$DELAY"
  done
  if [ "$status" = 200 ]; then
    echo "OK $base"
  else
    echo "UNREACHABLE $base (last status ${status:-000} after $ATTEMPTS attempts)"
    failed=1
  fi
done
exit "$failed"
