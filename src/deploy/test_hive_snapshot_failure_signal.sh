#!/usr/bin/env bash
# The public snapshot publisher's failure signal must not end in journald
# (hivecommons/hive#26070). Run: bash src/deploy/test_hive_snapshot_failure_signal.sh
#
# WHAT THE BUG WAS. hive-snapshot.timer publishes the read-only /live/hive
# pages every 15 minutes via dashboard/publish-snapshot.sh, and most of that
# script's failure modes — a missing GitHub App token, an unreachable
# dashboard API, a docs clone/fetch failure, a rejected `gh pr create` —
# exited under `set -euo pipefail` writing nothing but a journald line for a
# system oneshot unit running as the unprivileged dev user. The optional
# ntfy push was wired only into the two
# Netlify branches at the very end of the script, and those never ran either:
# hive-snapshot.service set TimeoutStartSec=120 while the script polls the
# deploy-preview check for NETLIFY_TIMEOUT_SECONDS=600, so systemd SIGTERMed
# the script mid-loop — snapshot PR left open, auto-merge never enabled, the
# script's own timeout branch (the one path that would have alerted) never
# executed, and no trap on TERM, no OnFailure=, no freshness check anywhere.
# A token expiry, a flaky check or a moved docs branch flipped the public
# pages permanently stale with zero signal.
#
# WHY THIS RUNS THE PROBE INSTEAD OF GREPPING FOR IT. The property that
# matters is a verdict: does a stale published page read as NOT-fresh on the
# dashboard health surface? A grep for "snapshot" in health-check.sh would
# pass against a probe that always prints 1, or parses the wrong constant, or
# compares the timestamp to itself. So the behavioural blocks below execute
# the real dashboard/snapshot-freshness.sh against synthesized pages carrying
# the same `const _snapTs = '<ISO8601>'` constant build-snapshot.mjs bakes
# in, driven through file:// URLs so no network is involved.
set -uo pipefail

PASS=0
FAIL=0
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/test_lib.sh"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
UNIT="${ROOT}/systemd/hive-snapshot.service"
SCRIPT="${ROOT}/dashboard/publish-snapshot.sh"
PROBE="${ROOT}/dashboard/snapshot-freshness.sh"
HEALTH="${ROOT}/dashboard/health-check.sh"

echo "=== the snapshot publisher's failure signal reaches somewhere (#26070) ==="

for f in "$UNIT" "$SCRIPT" "$PROBE" "$HEALTH"; do
  if [ ! -f "$f" ]; then
    hive_test_fail "locate $f" "the layout moved — this test cannot verify anything"
    hive_test_report
    exit 1
  fi
done

# --- the unit timeout no longer preempts the script's own alerting ----------
echo ""
echo "--- TimeoutStartSec vs the Netlify wait ---"

# Read both numbers out of the files that own them, so a change to either side
# is judged here instead of drifting silently.
SCRIPT_WAIT="$(grep -oE 'NETLIFY_TIMEOUT_SECONDS=[0-9]+' "$SCRIPT" | head -1 | cut -d= -f2)"
UNIT_TIMEOUT="$(grep -E '^TimeoutStartSec=' "$UNIT" | head -1 | cut -d= -f2)"
if [ -n "$SCRIPT_WAIT" ] && [ -n "$UNIT_TIMEOUT" ] \
   && [ "$UNIT_TIMEOUT" -gt "$SCRIPT_WAIT" ] 2>/dev/null; then
  hive_test_pass "unit TimeoutStartSec (${UNIT_TIMEOUT}s) exceeds the script's Netlify wait (${SCRIPT_WAIT}s)"
else
  hive_test_fail "unit TimeoutStartSec (${UNIT_TIMEOUT:-unset}) exceeds the script's Netlify wait (${SCRIPT_WAIT:-unset})" \
    "at or below the script's own wait, systemd SIGTERMs the script inside its Netlify loop: the PR is left open, auto-merge is never enabled, and the script's timeout branch — the one path that alerts — never executes"
fi

# --- every non-zero exit has exactly one alert path ---------------------------
echo ""
echo "--- the single alert path ---"

# bash does not run the EXIT trap for an untrapped fatal signal, so without a
# TERM trap a systemd timeout kill still drops the alert.
if grep -Eq "^trap 'exit [0-9]+' TERM$" "$SCRIPT"; then
  hive_test_pass "publish-snapshot.sh traps TERM, so the EXIT trap survives a systemd kill"
else
  hive_test_fail "publish-snapshot.sh traps TERM" \
    "an untrapped SIGTERM kills the script without running the EXIT trap — the alert is dropped exactly when the unit times out"
fi

# The ntfy send must exist once, inside the EXIT trap. Before #26070 the send
# was duplicated inline in the two Netlify branches and nowhere else, which is
# why every early exit alerted nothing; a second send site would mean some
# paths double-alert and the count is how that regression shows up.
EXIT_TRAPS="$(grep -cE '^trap [A-Za-z_]+ EXIT$' "$SCRIPT")"
NTFY_SEND_SITES="$(grep -cF '${NTFY_TOPIC}' "$SCRIPT")"
if [ "$EXIT_TRAPS" -ge 1 ] && [ "$NTFY_SEND_SITES" -eq 1 ]; then
  hive_test_pass "exactly one ntfy send site, inside an EXIT trap covering every non-zero exit"
else
  hive_test_fail "exactly one ntfy send site inside an EXIT trap" \
    "found ${NTFY_SEND_SITES} send site(s) and ${EXIT_TRAPS} EXIT trap line(s); early exits alert nothing unless the only send lives in the trap"
fi

# --- a stale published page reads as NOT-fresh -------------------------------
echo ""
echo "--- the freshness probe, run for real ---"

# Synthesizing a page needs GNU date (-d @epoch); the probe itself carries a
# BSD fallback for parsing, but the test fixtures do not.
if ! date -u -d '@0' +%s >/dev/null 2>&1; then
  hive_test_skip "GNU date unavailable — cannot synthesize snapshot pages for the behavioural blocks"
else
  WORK="$(mktemp -d)"
  trap 'rm -rf "$WORK"' EXIT

  snap_page() { # $1 = how many seconds old the baked build timestamp is
    printf "const _snapTs = '%s';\n" \
      "$(date -u -d "@$(( $(date -u +%s) - $1 ))" '+%Y-%m-%dT%H:%M:%S.000Z')"
  }

  run_probe() { HEALTH_SNAPSHOT_URL="file://$1" bash "$PROBE"; }

  snap_page 60 > "${WORK}/fresh.html"
  snap_page 7200 > "${WORK}/stale.html"
  echo '<html>no baked timestamp</html>' > "${WORK}/nots.html"

  if [ "$(run_probe "${WORK}/fresh.html")" = "1" ]; then
    hive_test_pass "a page built a minute ago reads fresh"
  else
    hive_test_fail "a page built a minute ago reads fresh" \
      "the probe cannot recognize a fresh page, so every deployment shows a stale dot"
  fi

  if [ "$(run_probe "${WORK}/stale.html")" = "0" ]; then
    hive_test_pass "a page built two hours ago reads stale"
  else
    hive_test_fail "a page built two hours ago reads stale" \
      "a stale public page reads fresh — the exact silent-stale window #26070 files"
  fi

  if [ "$(run_probe "${WORK}/nots.html")" = "0" ]; then
    hive_test_pass "a page without the baked timestamp reads not-fresh"
  else
    hive_test_fail "a page without the baked timestamp reads not-fresh" \
      "a page that cannot be verified as fresh must not read fresh"
  fi

  if [ "$(run_probe "${WORK}/missing.html")" = "0" ]; then
    hive_test_pass "an unreachable page reads not-fresh"
  else
    hive_test_fail "an unreachable page reads not-fresh" \
      "a publisher that stopped publishing at all is the stale case that must show"
  fi
fi

# --- the verdict is carried and surfaced --------------------------------------
echo ""
echo "--- wiring the verdict into the health surface ---"

# health-check.sh must emit the verdict in BOTH output shapes: the main JSON
# and the no-token fallback. A missing App token is itself one of the
# publisher's silent early-exit failures, and it is exactly then that every
# other check falls back — the freshness dot must not fall back with them.
if grep -qF 'snapshot-freshness.sh' "$HEALTH" \
   && [ "$(grep -cF '"snapshot":' "$HEALTH")" -ge 2 ]; then
  hive_test_pass "health-check.sh emits the freshness verdict in both JSON shapes"
else
  hive_test_fail "health-check.sh emits the freshness verdict in both JSON shapes" \
    "without the key in the no-token fallback, the one failure mode that kills every other check also blinds the freshness dot"
fi

# A verdict nothing renders is journald with extra steps: server.js must
# register the health field (and the default stat item that renders it as a
# dot), and index.html must carry its label for the health badge hover and
# the debug grid.
if grep -qE "fields: \[[^]]*'snapshot'" "${ROOT}/dashboard/server.js" \
   && grep -qF "field: 'snapshot'" "${ROOT}/dashboard/server.js"; then
  hive_test_pass "server.js registers 'snapshot' as a health field with a default stat item"
else
  hive_test_fail "server.js registers 'snapshot' as a health field with a default stat item" \
    "the probe's verdict lands in the JSON but no surface renders it"
fi

if grep -qF "snapshot: 'Snapshot'" "${ROOT}/dashboard/index.html"; then
  hive_test_pass "index.html labels the snapshot health field"
else
  hive_test_fail "index.html labels the snapshot health field" \
    "the badge hover and debug grid would show a raw key instead of a name"
fi

hive_test_report
