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
#      HIVE_CANARY_RETRY_DELAY seconds between attempts (default 20),
#      HIVE_CANARY_DEADLINE seconds for the whole run (default 1500).
# Exit: 0 all healthy, 1 any failure.
set -uo pipefail

LANDING="${HIVE_LANDING_URL:-https://hive.hivecommons.dev/contribute}"
DELAY="${HIVE_CANARY_RETRY_DELAY:-20}"
ATTEMPTS=3
PROBE_TIMEOUT=10
# Whole-run deadline, default 25 min under the workflow's 30-min job timeout:
# a job that hits timeout-minutes is cancelled, and the failure-report steps
# do not run on a cancelled run (#29135). Stop probing in time to always
# finish with a recorded list; a hive past the deadline is reported as
# NOT PROBED, never silently dropped.
DEADLINE="${HIVE_CANARY_DEADLINE:-1500}"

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
# Worst case for one hive: every attempt runs the full --max-time and every
# gap sleeps the full retry delay.
per_hive=$((ATTEMPTS * PROBE_TIMEOUT + (ATTEMPTS - 1) * DELAY))
for base in "${bases[@]}"; do
  if [ $((SECONDS + per_hive)) -gt "$DEADLINE" ]; then
    echo "NOT PROBED $base (run deadline ${DEADLINE}s reached)"
    failed=1
    continue
  fi
  status=000
  for ((i = 1; i <= ATTEMPTS; i++)); do
    status="$(curl -sS --max-time "$PROBE_TIMEOUT" -o /dev/null -w '%{http_code}' "$base/api/contribute/status" 2>/dev/null)"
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
