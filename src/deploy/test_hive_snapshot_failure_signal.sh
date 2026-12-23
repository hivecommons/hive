#!/usr/bin/env bash
# The public snapshot publisher's failure signal must not end in journald
# (hivecommons/hive#26070). Run: bash src/deploy/test_hive_snapshot_failure_signal.sh
#
# WHAT THIS FILE OWNS. The publisher-side contracts — the single EXIT-trap
# alert path, the TERM/INT traps, and TimeoutStartSec above the script's own
# Netlify wait — are pinned since #26154 by
# src/deploy/test_hive_snapshot_unit_contract.sh; this suite does not repeat
# them. What it owns is the freshness probe: that a stale published page
# reads as NOT-fresh on the dashboard health surface, that the probe does
# not read stale merely because its target moved (the defect the first
# review on this PR filed: dashboard/snapshot-freshness.sh defaulted to
# kubestellar.io/live/hive, which kubestellar/docs#6838 retired — the URL
# answers HTTP 301 to https://hive.hivecommons.dev/, and the probe's curl
# ran without -L, so the page body never arrived), and — the defect the
# second review filed — that a page which is not a snapshot page reads
# UNVERIFIABLE (-1), not a false red: the redirect target serves the live
# dashboard with no baked timestamp, so a "stale" verdict there would be
# permanently false in the default configuration.
#
# WHY THIS RUNS THE PROBE INSTEAD OF GREPPING FOR IT. The property that
# matters is a verdict: does a stale published page read as NOT-fresh on the
# dashboard health surface? A grep for "snapshot" in health-check.sh would
# pass against a probe that always prints 1, or parses the wrong constant, or
# compares the timestamp to itself. So the behavioural blocks below execute
# the real dashboard/snapshot-freshness.sh against synthesized pages carrying
# the same `const _snapTs = '<ISO8601>'` constant build-snapshot.mjs bakes
# in, driven through file:// URLs so no network is involved — and, for the
# redirect contract, through a local HTTP server that answers 301 exactly the
# way the retired public URL does.
set -uo pipefail

PASS=0
FAIL=0
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/test_lib.sh"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
PROBE="${ROOT}/dashboard/snapshot-freshness.sh"
HEALTH="${ROOT}/dashboard/health-check.sh"

echo "=== the snapshot freshness probe reads the truth (#26070) ==="

for f in "$PROBE" "$HEALTH"; do
  if [ ! -f "$f" ]; then
    hive_test_fail "locate $f" "the layout moved — this test cannot verify anything"
    hive_test_report
    exit 1
  fi
done

# --- the probe's default URL must not be a 301 --------------------------------
echo ""
echo "--- the default URL (the 301 regression) ---"

# The default is pinned to the redirect TARGET, not the retired URL. If
# someone points it back at kubestellar.io/live/hive — or any other host that
# answers with a redirect — the probe is back to reading stale on every run
# regardless of publish health, which is the defect the review filed. This is
# a textual pin on purpose: the real URL's redirect lives in the docs repo's
# netlify.toml, not here, so no hermetic run can observe it; what this suite
# can observe is that the default is the URL the redirect resolves to.
DEFAULT_URL="$(grep -oE 'HEALTH_SNAPSHOT_URL:-[^}]*' "$PROBE" | head -1 | sed 's/^HEALTH_SNAPSHOT_URL:-//')"
if [ "$DEFAULT_URL" = "https://hive.hivecommons.dev/" ]; then
  hive_test_pass "the probe's default URL is the post-move home (https://hive.hivecommons.dev/)"
else
  hive_test_fail "the probe's default URL is the post-move home (https://hive.hivecommons.dev/)" \
    "default is '${DEFAULT_URL:-unset}': kubestellar.io/live/hive answers HTTP 301 (kubestellar/docs#6838 retired it), so a default left there makes the probe read stale on every run"
fi

# And whatever the default is, the fetch must follow redirects: the defect
# was curl exiting on the 301 with an empty body. Pinned textually as a cheap
# backstop for lanes that cannot run the behavioural redirect block below.
CURL_LINE="$(grep -E 'curl ' "$PROBE" | grep -v '^\s*#' | head -1)"
if printf '%s' "$CURL_LINE" | grep -qE -- '-[a-zA-Z]*L'; then
  hive_test_pass "the probe's curl follows redirects (-L)"
else
  hive_test_fail "the probe's curl follows redirects (-L)" \
    "got: ${CURL_LINE:-no curl line} — without -L a moved target answers 301 and the probe reads stale even right after a successful publish"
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
  echo "const _snapTs = 'not-a-date';" > "${WORK}/badts.html"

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

  # The default URL serves the live dashboard, not a snapshot page: a served
  # page without the baked timestamp must read UNVERIFIABLE (-1), not stale —
  # a false red there is permanently wrong in the default configuration,
  # which is the defect the second review filed.
  if [ "$(run_probe "${WORK}/nots.html")" = "-1" ]; then
    hive_test_pass "a page without the baked timestamp reads unverifiable (-1)"
  else
    hive_test_fail "a page without the baked timestamp reads unverifiable (-1)" \
      "a served page that is not a snapshot page reads stale (0): at the default URL that is a permanently false red — it must read gray (-1) instead"
  fi

  if [ "$(run_probe "${WORK}/badts.html")" = "-1" ]; then
    hive_test_pass "a page with an unparseable timestamp reads unverifiable (-1)"
  else
    hive_test_fail "a page with an unparseable timestamp reads unverifiable (-1)" \
      "a timestamp that cannot be parsed is no evidence of age; reporting stale (0) claims evidence the probe does not have"
  fi

  if [ "$(run_probe "${WORK}/missing.html")" = "0" ]; then
    hive_test_pass "an unreachable page reads not-fresh"
  else
    hive_test_fail "an unreachable page reads not-fresh" \
      "a publisher that stopped publishing at all is the stale case that must show"
  fi

  # --- a fresh page behind a 301 reads fresh -----------------------------------
  echo ""
  echo "--- a fresh page behind a 301 redirect ---"

  # The exact shape of the regression: the target URL answers 301 and the
  # page lives at the Location. A probe that does not follow redirects reads
  # the empty 301 body as "no timestamp" and reports stale. The server below
  # is local, so no network is involved; python3 serves it because the POSIX
  # toolbox has no redirect-capable HTTP server.
  if ! command -v python3 >/dev/null 2>&1; then
    hive_test_skip "python3 unavailable — cannot serve a local 301 for the redirect block"
  else
    REDIR_PORT_FILE="${WORK}/port"
    python3 - "$WORK" "$REDIR_PORT_FILE" <<'PYEOF' &
import datetime
import http.server
import sys

work = sys.argv[1]
port_file = sys.argv[2]

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/moved":
            self.send_response(301)
            self.send_header("Location", "/fresh.html")
            self.end_headers()
            return
        if self.path == "/moved-stale":
            self.send_response(301)
            self.send_header("Location", "/stale.html")
            self.end_headers()
            return
        name = "fresh.html" if self.path == "/fresh.html" else "stale.html"
        with open(f"{work}/{name}", "rb") as fh:
            body = fh.read()
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass

server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PYEOF
    HTTP_PID=$!
    for _ in $(seq 1 50); do
      [ -s "$REDIR_PORT_FILE" ] && break
      sleep 0.1
    done

    if [ ! -s "$REDIR_PORT_FILE" ]; then
      hive_test_fail "a fresh page behind a 301 reads fresh" \
        "the local redirect server never came up"
    else
      REDIR_PORT="$(cat "$REDIR_PORT_FILE")"
      if [ "$(HEALTH_SNAPSHOT_URL="http://127.0.0.1:${REDIR_PORT}/moved" bash "$PROBE")" = "1" ]; then
        hive_test_pass "a fresh page behind a 301 reads fresh (curl follows the redirect)"
      else
        hive_test_fail "a fresh page behind a 301 reads fresh" \
          "the probe reads the empty 301 body instead of following Location — the exact defect the review filed: a moved target reads stale right after a successful publish"
      fi

      if [ "$(HEALTH_SNAPSHOT_URL="http://127.0.0.1:${REDIR_PORT}/moved-stale" bash "$PROBE")" = "0" ]; then
        hive_test_pass "a stale page behind a 301 still reads stale"
      else
        hive_test_fail "a stale page behind a 301 still reads stale" \
          "following the redirect must not turn a genuinely stale page fresh"
      fi
    fi
    kill "$HTTP_PID" 2>/dev/null
    wait "$HTTP_PID" 2>/dev/null
  fi
fi

# --- the verdict is carried and surfaced --------------------------------------
echo ""
echo "--- wiring the verdict into the health surface ---"

# health-check.sh must emit the verdict in BOTH output shapes: the main JSON
# and the no-token fallback. A missing App token is itself one of the
# publisher's silent early-exit failures, and it is exactly then that every
# other check falls back — the freshness dot must not fall back with them,
# which is why the page probe (the only one that needs no token) runs before
# the gate and feeds the fallback line.
if grep -qF 'snapshot-freshness.sh' "$HEALTH" \
   && [ "$(grep -cF '"snapshot":' "$HEALTH")" -ge 2 ]; then
  hive_test_pass "health-check.sh emits the freshness verdict in both JSON shapes"
else
  hive_test_fail "health-check.sh emits the freshness verdict in both JSON shapes" \
    "without the key in the no-token fallback, the one failure mode that kills every other check also blinds the freshness dot"
fi

# The no-token exit must run BEFORE the gate and carry the probe's verdict,
# not an unknown placeholder: 0 when the page probe saw a stale or
# unreachable target (in the no-token state the publisher is down too — it
# needs the same token), -1 when the probe could not verify. The exit is the
# pre-gate block that echoes $page_snapshot_ok; the gate's own no-token
# branch (snapshot:-1, from #26154) stays as the shadowed backstop.
if grep -Eq 'echo.*\$page_snapshot_ok' "$HEALTH"; then
  hive_test_pass "the pre-gate no-token exit emits the page probe's verdict"
else
  hive_test_fail "the pre-gate no-token exit emits the page probe's verdict" \
    "the no-token fallback hardcodes an unknown placeholder; in the no-token state the publisher is down too, so a genuinely stale target must still read red"
fi

# The probe's verdict must survive the wiring: health-check.sh normalizes the
# probe's output, and the normalization must pass -1 through. A guard that
# collapses everything non-1 to 0 turns the unverifiable case into the false
# red the review filed.
if grep -qF '1|0|-1)' "$HEALTH"; then
  hive_test_pass "health-check.sh preserves the probe's -1 (unverifiable) verdict"
else
  hive_test_fail "health-check.sh preserves the probe's -1 (unverifiable) verdict" \
    "the normalization squashes the probe's three-state verdict; the unverifiable case reads as a false red"
fi

# The freshness window must not change meaning with token presence: the page
# probe and the repo-based probe read the same HEALTH_SNAPSHOT_MAX_AGE_SECONDS
# env var, so their defaults must agree — two different defaults silently
# move the window by the difference depending on which probe answers.
PROBE_WINDOW="$(grep -oE 'HEALTH_SNAPSHOT_MAX_AGE_SECONDS:-[^}]*' "$PROBE" | head -1 | sed 's/^HEALTH_SNAPSHOT_MAX_AGE_SECONDS:-//')"
HEALTH_WINDOW="$(grep -oE 'HEALTH_SNAPSHOT_MAX_AGE_SECONDS:-[^}]*' "$HEALTH" | head -1 | sed 's/^HEALTH_SNAPSHOT_MAX_AGE_SECONDS:-//')"
if [ -n "$PROBE_WINDOW" ] && [ "$PROBE_WINDOW" = "$HEALTH_WINDOW" ]; then
  hive_test_pass "the page probe and the repo probe share one freshness-window default (${PROBE_WINDOW}s)"
else
  hive_test_fail "the page probe and the repo probe share one freshness-window default" \
    "page probe defaults to '${PROBE_WINDOW:-unset}'s, health-check.sh to '${HEALTH_WINDOW:-unset}'s: the window silently changes with token presence"
fi

# With a token present, the verdict must come from the repo-based probe
# #26154 added (a commit on the docs publish path is the signal that survives
# the redirect retirement), with the page probe as the pre-gate fallback.
if grep -qF 'HEALTH_SNAPSHOT_REPO' "$HEALTH"; then
  hive_test_pass "health-check.sh keeps the repo-based probe as the token-present verdict"
else
  hive_test_fail "health-check.sh keeps the repo-based probe as the token-present verdict" \
    "the public URL force-redirects (kubestellar/docs#6838), so only a commit on the docs publish path verifies a publish"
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
