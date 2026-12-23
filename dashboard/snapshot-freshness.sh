#!/bin/bash
# Snapshot freshness probe (#26070).
#
# hive-snapshot.timer publishes the read-only /live/hive pages every 15
# minutes via dashboard/publish-snapshot.sh. Before #26070 the publisher's
# failure signal ended in journald: the public pages silently kept serving
# the last successful build, and the only staleness marker was the build
# timestamp baked into the HTML, which a human had to notice by eye. This
# probe closes that loop: it fetches the published page, reads the build
# timestamp build-snapshot.mjs bakes in (const _snapTs = '<ISO8601>'), and
# compares it to now.
#
# Prints 1 (fresh) or 0 (stale or unverifiable) and always exits 0 — a probe
# that cannot run must read as NOT-fresh on the health surface, the same way
# dashboard/health-check.sh treats a failed gh call, never as an error.
#
# Env vars:
#   HEALTH_SNAPSHOT_URL             — page to probe (default: the hivecommons
#                                     home). The original default,
#                                     kubestellar.io/live/hive, was retired by
#                                     kubestellar/docs#6838 and now answers
#                                     HTTP 301 to https://hive.hivecommons.dev/,
#                                     so the default points at the redirect
#                                     target and curl follows redirects (-L):
#                                     a target that moves must not read as
#                                     stale while it is really fresh. file://
#                                     URLs work, which is how the contract
#                                     test in
#                                     src/deploy/test_hive_snapshot_failure_signal.sh
#                                     drives this probe without network.
#   HEALTH_SNAPSHOT_MAX_AGE_SECONDS — freshness window (default: 2700, three
#                                     15-minute timer runs, so one skipped or
#                                     slow run does not page anyone).
set +e

SNAPSHOT_URL="${HEALTH_SNAPSHOT_URL:-https://hive.hivecommons.dev/}"
MAX_AGE="${HEALTH_SNAPSHOT_MAX_AGE_SECONDS:-2700}"

page="$(curl -sfL --max-time 10 "$SNAPSHOT_URL" 2>/dev/null)"
ts="$(printf '%s' "$page" | grep -o "_snapTs *= *'[^']*'" | head -1 | cut -d "'" -f2)"

if [ -z "$ts" ]; then
  # Unreachable page, or a page without the baked timestamp: not verifiable
  # as fresh, so report 0.
  echo 0
  exit 0
fi

# The timestamp is JS toISOString(): UTC, always Z-suffixed. GNU date parses
# it directly; BSD date (macOS dev machines) needs an explicit format with
# the fractional seconds stripped — the same dual shape health-check.sh uses.
epoch="$(date -u -d "$ts" +%s 2>/dev/null)"
if [ -z "$epoch" ]; then
  epoch="$(date -ujf "%Y-%m-%dT%H:%M:%S" "${ts%%.*}" +%s 2>/dev/null)"
fi

now="$(date -u +%s)"
if [ -n "$epoch" ] && [ $((now - epoch)) -le "$MAX_AGE" ]; then
  echo 1
else
  echo 0
fi
