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
# Prints a three-state verdict and always exits 0 — never an error, the same
# way dashboard/health-check.sh treats a failed gh call:
#   1   fresh         — the page carries a build timestamp inside the window.
#   0   stale         — the page carries a timestamp older than the window,
#                       or the target could not be fetched at all (fail
#                       closed: a target that is down must read as NOT-fresh).
#  -1   unverifiable  — the page was served but carries no baked timestamp
#                       (or an unparseable one), so its age cannot be judged.
#                       This is the default configuration's honest answer:
#                       HEALTH_SNAPSHOT_URL defaults to the hivecommons home,
#                       which serves the live dashboard, not a snapshot page
#                       (kubestellar/docs#6838 retired /live/hive and
#                       force-redirects it there), and reading that as stale
#                       would be a permanently false red on the health
#                       surface, which distinguishes gray (-1) from red (0).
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
#   HEALTH_SNAPSHOT_MAX_AGE_SECONDS — freshness window (default: 3600, the
#                                     same default health-check.sh's
#                                     repo-based probe uses so the window
#                                     does not change meaning with token
#                                     presence; four 15-minute timer runs).
set +e

SNAPSHOT_URL="${HEALTH_SNAPSHOT_URL:-https://hive.hivecommons.dev/}"
MAX_AGE="${HEALTH_SNAPSHOT_MAX_AGE_SECONDS:-3600}"

if ! page="$(curl -sfL --max-time 10 "$SNAPSHOT_URL" 2>/dev/null)"; then
  # Unreachable target or HTTP error: fail closed as NOT-fresh — a publisher
  # that stopped being served at all is the stale case that must show.
  echo 0
  exit 0
fi

ts="$(printf '%s' "$page" | grep -o "_snapTs *= *'[^']*'" | head -1 | cut -d "'" -f2)"

if [ -z "$ts" ]; then
  # A served page without the baked timestamp is not a snapshot page: there
  # is no age to read, so the only honest verdict is unverifiable.
  printf '%s\n' -1
  exit 0
fi

# The timestamp is JS toISOString(): UTC, always Z-suffixed. GNU date parses
# it directly; BSD date (macOS dev machines) needs an explicit format with
# the fractional seconds stripped — the same dual shape health-check.sh uses.
epoch="$(date -u -d "$ts" +%s 2>/dev/null)"
if [ -z "$epoch" ]; then
  epoch="$(date -ujf "%Y-%m-%dT%H:%M:%S" "${ts%%.*}" +%s 2>/dev/null)"
fi
if [ -z "$epoch" ]; then
  # A baked timestamp that cannot be parsed is still no evidence of age.
  printf '%s\n' -1
  exit 0
fi

now="$(date -u +%s)"
if [ $((now - epoch)) -le "$MAX_AGE" ]; then
  echo 1
else
  echo 0
fi
