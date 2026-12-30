#!/usr/bin/env bash
# test_backend_smoke.sh — end-to-end smoke for the contributor agent backends.
#
# The vendor coding-agent CLIs hive drives (claude, codex, …) are an
# integration surface hive does not control: vendors ship CLI updates on their
# own schedule, and what breaks is the seam — completion detection (#5376),
# CODEX_HOME handling (#5335), readiness regexes that matched nothing on real
# output (see the codex arm of getCLIState in bin/contributor-relay.js). Every
# existing test pins that seam against captured fixtures, so a vendor change
# ships green here and fails in production. This suite is the live complement:
# it drives the REAL relay against a fake hub and, where credentials exist,
# the REAL backend CLI on a one-line task, and asserts the machine-checkable
# contract — the task_complete/task_failed wire shape, the HIVE_VERDICT
# sentinel, and completion_signal=verdict rather than the chrome_idle fallback.
#
# Sections:
#   A  static drift checks — keyless, deterministic, always run:
#      A1 HEADLESS_BACKENDS (relay) vs KNOWN_BACKENDS (backends.conf), a pair
#         kept in sync by comment only before this test existed;
#      A4 the Justfile preflight gate derives from KNOWN_BACKENDS (#13262);
#      A2/A3 codex + claude version pins agree across src/Dockerfile and
#         src/Dockerfile.contributor;
#      A5 bin/hive.sh's host auto-install pins agree with the image pins, and
#         the auto-install no longer names the removed copilot package
#         (#28542).
#   S  stub wire-contract scenarios — keyless, deterministic: a stub backend
#      binary on PATH drives the full relay↔hub loop, locking the wire shape
#      the live scenarios (and the hub) rely on, with zero API spend. S4 is
#      the task-prompt DELIVERY check (#9078): a real tmux pane, a raw-mode
#      bracketed-paste stub, exactly-once byte-for-byte submission.
#   B  live per-backend scenarios (needs the CLI + a credential; skips
#      otherwise — fatally under HIVE_TEST_REQUIRE_BACKEND_SMOKE=1):
#      B0 detect_cli health probe (contributor-agent.sh's own seam);
#      B1 headless end-to-end: real relay, real CLI one-shot, fake hub;
#      B2 interactive end-to-end: real CLI in tmux, the relay scraping the
#         pane — the exact surface the thirteen chrome issues lived on;
#      B3 (codex) task-sized prompt delivery (#9078): the real CLI must
#         record exactly one turn carrying the ~6.8 KB prompt byte for byte.
#
# Env knobs:
#   HIVE_SMOKE_BACKENDS              space-separated, default "claude codex"
#   HIVE_SMOKE_MODEL_CLAUDE          default claude-haiku-4-5 (cheapest tier —
#                                    the plumbing is under test, not the model)
#   HIVE_SMOKE_MODEL_CODEX           default gpt-5.5 (gpt-5.4-mini left the
#                                    bundled catalog in codex 0.155.0)
#   HIVE_TEST_REQUIRE_BACKEND_SMOKE  1 = skips become failures (the CI lane
#                                    inversion, same shape as
#                                    HIVE_TEST_REQUIRE_BEHAVIOURAL in
#                                    src/deploy/test_entrypoint_*.sh)
#   HIVE_SMOKE_CLAUDE_CREDENTIALS_B64 / HIVE_SMOKE_CODEX_AUTH_B64
#                                    base64 subscription-login blobs, used
#                                    when no API key is set — see
#                                    seed_backend_auth for sources, order,
#                                    and the staleness caveat
#
# Run: bash bin/test_backend_smoke.sh          (keyless: A + S run, B skips)
#      ANTHROPIC_API_KEY=... bash bin/test_backend_smoke.sh   (full claude arm)
set -uo pipefail

PASS=0
FAIL=0

pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && [ -n "${2:-}" ] && echo "        $2"
  FAIL=$((FAIL + 1))
}
check() {
  local label="$1" want="$2" got="$3"
  if [ "$want" = "$got" ]; then pass "$label"; else fail "$label" "want: '$want'  got: '$got'"; fi
}
contains() {
  local label="$1" haystack="$2" needle="$3"
  # A here-string, not `printf | grep -q`: under pipefail, grep -q exiting on
  # the first match leaves printf's remaining line-buffered writes with EPIPE,
  # and the pipeline — hence the assertion — fails on text that DID match.
  if grep -qF -- "$needle" <<<"$haystack"; then pass "$label"
  else fail "$label" "missing: '$needle'"; fi
}

REQUIRE="${HIVE_TEST_REQUIRE_BACKEND_SMOKE:-0}"
# skip(): green-but-loud on a laptop, a real failure in the scheduled lane.
# Without the inversion this suite is the guard-that-cannot-fail: a runner
# missing every credential would skip every live scenario and stay green,
# which is exactly the state the scheduled workflow exists to rule out.
skip() {
  if [ "$REQUIRE" = "1" ]; then
    fail "SKIP escalated (HIVE_TEST_REQUIRE_BACKEND_SMOKE=1): $1"
  else
    echo "  SKIP: $1"
  fi
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RELAY="$ROOT/bin/contributor-relay.js"
# The fake hub has no quota reading; without the opt-out the relay holds (#24538).
export HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit
REAL_HOME="$HOME"

SMOKE_BACKENDS="${HIVE_SMOKE_BACKENDS:-claude codex}"
MODEL_CLAUDE="${HIVE_SMOKE_MODEL_CLAUDE:-claude-haiku-4-5}"
MODEL_CODEX="${HIVE_SMOKE_MODEL_CODEX:-gpt-5.5}"

# shellcheck source=../config/backends.conf disable=SC1091
source "$ROOT/config/backends.conf"

echo "=== backend smoke: contributor CLI integration (A: drift, S: wire, B: live) ==="

echo ""
echo "-- A0: contains() survives a match followed by a long tail --"
# Regression guard for the pipefail/EPIPE false negative: a needle on the first
# line of a haystack with thousands of trailing lines let grep -q exit before
# printf had finished writing, and the old pipeline form reported "missing".
contains "a needle before a long tail is still found" \
  "::warning first"$'\n'"$(seq 1 20000)" "::warning"

# ── A. Static drift checks ───────────────────────────────────────────────────
echo ""
echo "-- A1: HEADLESS_BACKENDS (relay) agrees with KNOWN_BACKENDS (backends.conf) --"
# Extract the real table from the shipped relay source, the same
# read-the-shipped-artifact technique src/deploy/test_entrypoint_*.sh use on
# entrypoint.sh. A backend added to either list without a headless decision
# now fails a test instead of drifting silently.
HEADLESS_KEYS="$(sed -n '/^const HEADLESS_BACKENDS = {$/,/^};$/p' "$RELAY" \
  | grep -E '^  [a-z]+: \{' | sed -E 's/^  ([a-z]+):.*/\1/')"
if [ -z "$HEADLESS_KEYS" ]; then
  fail "HEADLESS_BACKENDS table extracted from bin/contributor-relay.js" \
       "the sed/grep anchors matched nothing — did the table's formatting change?"
else
  pass "HEADLESS_BACKENDS table extracted ($(echo "$HEADLESS_KEYS" | wc -l) backends)"
  for k in $HEADLESS_KEYS; do
    case " $KNOWN_BACKENDS " in
      *" $k "*) pass "headless backend '$k' is in KNOWN_BACKENDS" ;;
      *) fail "headless backend '$k' is in KNOWN_BACKENDS" \
              "relay lists '$k' but config/backends.conf KNOWN_BACKENDS does not" ;;
    esac
  done
  # The complement is a decision, not an accident: aider and bob drive an
  # interactive TUI with no one-shot entry point; OMP remains interactive-only
  # until its one-shot argv and exit semantics are separately demonstrated.
  NON_HEADLESS=""
  for k in $KNOWN_BACKENDS; do
    case "
$HEADLESS_KEYS
" in
      *"
$k
"*) ;;
      *) NON_HEADLESS="$NON_HEADLESS $k" ;;
    esac
  done
  check "backends without a headless mode are exactly the documented set" \
        "aider bob omnigent omp" "$(echo "$NON_HEADLESS" | tr ' ' '\n' | grep -v '^$' | sort | tr '\n' ' ' | sed 's/ $//')"
fi

echo ""
echo "-- A4: Justfile contribute-check-backend derives its gate from KNOWN_BACKENDS (#13262, #13263) --"
JUSTFILE="$ROOT/Justfile"
CHECK_RECIPE="$(sed -n '/^contribute-check-backend backend=/,/^[a-z][a-z-]* .*:$/p' "$JUSTFILE")"
if grep -q 'source .*config/backends.conf' <<<"$CHECK_RECIPE"; then
  pass "contribute-check-backend sources config/backends.conf"
else
  fail "contribute-check-backend sources config/backends.conf" \
       "the recipe must read KNOWN_BACKENDS rather than hard-code the list"
fi
if grep -qE 'Supported: [a-z]+,' <<<"$CHECK_RECIPE"; then
  fail "no hard-coded supported list in contribute-check-backend" \
       "the error message must print \$KNOWN_BACKENDS"
else
  pass "no hard-coded supported list in contribute-check-backend"
fi
PROBE_LABELS="$(printf '%s\n' "$CHECK_RECIPE" | grep -E '^      [a-z]+\)$' | sed -E 's/^ +([a-z]+)\)$/\1/')"
for k in $PROBE_LABELS; do
  case " $KNOWN_BACKENDS " in
    *" $k "*) pass "probe '$k' is in KNOWN_BACKENDS" ;;
    *) fail "probe '$k' is in KNOWN_BACKENDS" \
            "contribute-check-backend probes '$k' but KNOWN_BACKENDS does not list it" ;;
  esac
done
for k in $KNOWN_BACKENDS; do
  case "
$PROBE_LABELS
" in
    *"
$k
"*) pass "KNOWN_BACKENDS entry '$k' has a preflight probe" ;;
    *) fail "KNOWN_BACKENDS entry '$k' has a preflight probe" \
            "contribute-check-backend has no case for '$k'" ;;
  esac
done

echo ""
echo "-- A2/A3: CLI version pins agree across both Dockerfiles --"
pin() { grep -m1 "^ARG $2=" "$ROOT/$1" | cut -d= -f2; }
check "codex pin: src/Dockerfile == src/Dockerfile.contributor" \
      "$(pin src/Dockerfile CODEX_VERSION)" "$(pin src/Dockerfile.contributor CODEX_VERSION)"
check "claude pin: src/Dockerfile == src/Dockerfile.contributor" \
      "$(pin src/Dockerfile CLAUDE_CODE_VERSION)" "$(pin src/Dockerfile.contributor CLAUDE_CODE_VERSION)"

echo ""
echo "-- A5: bin/hive.sh auto-install pins agree with the images (#28542) --"
# bin/hive.sh pins the versions its HIVE_AUTO_INSTALL block installs on a
# host; cli-pin-bump.sh moves copilot/claude together with the image ARGs, so
# drift here means a bump skipped the host path.
hive_pin() { grep -m1 "^$2=" "$ROOT/bin/hive.sh" | cut -d= -f2- | tr -d '"'; }
check "copilot auto-install pin: bin/hive.sh == src/Dockerfile" \
      "$(hive_pin COPILOT_VERSION)" "$(pin src/Dockerfile COPILOT_VERSION)"
check "claude auto-install pin: bin/hive.sh == src/Dockerfile" \
      "$(hive_pin CLAUDE_CODE_VERSION)" "$(pin src/Dockerfile CLAUDE_CODE_VERSION)"
check "litellm auto-install pin: bin/hive.sh == src/Dockerfile" \
      "$(hive_pin LITELLM_VERSION)" "$(pin src/Dockerfile LITELLM_VERSION)"
# No image installs a Gemini CLI, so the pin's presence is all that can be
# asserted: an empty value would float the install back to `latest`.
[ -n "$(hive_pin GEMINI_CLI_VERSION)" ] \
  && pass "gemini auto-install pin: bin/hive.sh pins a version (no image pin to track)" \
  || fail "gemini auto-install pin: bin/hive.sh pins a version (no image pin to track)" \
          "no GEMINI_CLI_VERSION= line in bin/hive.sh"
if grep -q '@github/copilot-cli' "$ROOT/bin/hive.sh"; then
  fail "copilot auto-install names a live package" \
       "bin/hive.sh still references @github/copilot-cli, which was removed from npm — the auto-install can never succeed"
else
  pass "copilot auto-install names a live package"
fi

# ── Shared rig for S and B ───────────────────────────────────────────────────
RIG_OK=1
for tool in node npm jq python3; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    skip "'$tool' not installed; wire-contract and live scenarios cannot run"
    RIG_OK=0
  fi
done

WORK=""
FAKEHUB_PID=""
RELAY_PID=""
TMUX_SESS=""
cleanup() {
  [ -n "$RELAY_PID" ] && kill "$RELAY_PID" 2>/dev/null
  [ -n "$FAKEHUB_PID" ] && kill "$FAKEHUB_PID" 2>/dev/null
  [ -n "$TMUX_SESS" ] && tmux kill-session -t "$TMUX_SESS" 2>/dev/null
  [ -n "$WORK" ] && rm -rf "$WORK"
}
trap cleanup EXIT

if [ "$RIG_OK" = "1" ]; then
  WORK="$(mktemp -d)"

  # The relay's one npm dependency. Same install-into-scratch + NODE_PATH shape
  # the Justfile relay recipe and src/Dockerfile.contributor use. Resolution is
  # checked FROM $WORK: the fake hub script lives there, and a ws that only
  # resolves from the repo root (a stray node_modules in the checkout) would
  # pass a cwd-based check and still leave the hub unable to start.
  if ! (cd "$WORK" && node -e "require('ws')" 2>/dev/null); then
    (cd "$WORK" && npm install --no-fund --no-audit ws >/dev/null 2>&1)
    export NODE_PATH="$WORK/node_modules${NODE_PATH:+:$NODE_PATH}"
  fi
  if ! (cd "$WORK" && node -e "require('ws')" 2>/dev/null); then
    skip "npm install ws failed; wire-contract and live scenarios cannot run"
    RIG_OK=0
  fi
fi

if [ "$RIG_OK" = "1" ]; then
  # A fake hub speaking the five message types the relay needs (the ws port of
  # src/deploy/test_contribute_move.sh's fakehub.py): challenge, accept auth,
  # assign one task with SMOKE_PROMPT verbatim, answer pings, and append every
  # inbound relay message as JSONL for the suite to assert on.
  cat > "$WORK/fakehub-ws.js" <<'JS'
const WebSocket = require('ws');
const fs = require('fs');
const portFile = process.argv[2];
const logFile = process.argv[3];
const prompt = process.env.SMOKE_PROMPT || 'missing SMOKE_PROMPT';
let done = false;
const wss = new WebSocket.Server({ host: '127.0.0.1', port: 0 }, () => {
  fs.writeFileSync(portFile, String(wss.address().port));
});
wss.on('connection', (ws) => {
  const send = (o) => { try { ws.send(JSON.stringify(o)); } catch (_) {} };
  let assigned = false;
  let completionGrace = null;
  send({ type: 'auth_challenge' });
  ws.on('message', (data) => {
    let msg;
    try { msg = JSON.parse(data.toString()); } catch (_) { return; }
    fs.appendFileSync(logFile, JSON.stringify(msg) + '\n');
    if (msg.type === 'auth_response') {
      send({ type: 'auth_ok', contributor_id: 'smoke', trust_tier: 'contributor' });
    } else if (msg.type === 'ready' && !assigned) {
      assigned = true;
      send({ type: 'task_assign', task_id: 'smoke-1', task_gen: 1, kind: 'issue',
             repo: 'hivecommons/hive', number: 0, title: 'backend smoke', prompt });
    } else if (msg.type === 'ping') {
      send({ type: 'pong' });
    } else if (msg.type === 'task_complete' || msg.type === 'task_failed') {
      done = true;
      // Hold the socket open for the relay's ready re-advertisement: S1
      // asserts it as the last logged frame, and on a loaded runner the
      // relay's post-completion bookkeeping can trail the terminal frame by
      // more than a fixed 500ms window (#25894). Exit shortly after the
      // re-advertisement lands, or after a 10s grace if it never does — the
      // assertion then fails with the hub log intact as evidence.
      completionGrace = setTimeout(() => process.exit(0), 10000);
    } else if (msg.type === 'ready' && completionGrace) {
      clearTimeout(completionGrace);
      setTimeout(() => process.exit(0), 500);
    }
  });
});
setTimeout(() => process.exit(done ? 0 : 3),
           Number(process.env.SMOKE_HUB_TIMEOUT_MS || 600000));
JS
fi

# start_fakehub NAME — starts a hub instance; sets HUB_PORT/HUB_LOG/FAKEHUB_PID.
start_fakehub() {
  local name="$1" portfile="$WORK/hub-$1.port"
  HUB_LOG="$WORK/hub-$name.jsonl"
  rm -f "$portfile" "$HUB_LOG"
  SMOKE_PROMPT="$SMOKE_PROMPT" SMOKE_HUB_TIMEOUT_MS="${SMOKE_HUB_TIMEOUT_MS:-600000}" \
    node "$WORK/fakehub-ws.js" "$portfile" "$HUB_LOG" >"$WORK/hub-$name.out" 2>&1 &
  FAKEHUB_PID=$!
  for _ in $(seq 1 50); do
    [ -s "$portfile" ] && { HUB_PORT="$(cat "$portfile")"; return 0; }
    sleep 0.1
  done
  echo "  fake hub '$name' never wrote its port" >&2
  return 1
}

# wait_for_terminal LOG DEADLINE_S — waits for a task_complete or task_failed
# to land in the hub's JSONL.
wait_for_terminal() {
  local log="$1" deadline="$2" start=$SECONDS
  while [ $((SECONDS - start)) -lt "$deadline" ]; do
    if [ -f "$log" ] && jq -e -s \
         'map(select(.type == "task_complete" or .type == "task_failed")) | length > 0' \
         "$log" >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  return 1
}

# last_type LOG — the type of the last inbound frame in the hub's JSONL.
last_type() {
  jq -r -s 'last | .type // ""' "$1" 2>/dev/null
}

# wait_for_last_type LOG WANT DEADLINE_S — waits for the last inbound frame in
# the hub's JSONL to be of type WANT. The relay re-advertises ready
# asynchronously AFTER task_complete, so reading the last frame the moment a
# terminal frame lands races the ready frame; S1 waits for it instead (#25894).
wait_for_last_type() {
  local log="$1" want="$2" deadline="$3" start=$SECONDS
  while [ $((SECONDS - start)) -lt "$deadline" ]; do
    [ "$(last_type "$log")" = "$want" ] && return 0
    sleep 1
  done
  return 1
}

# msg_field LOG TYPE JQ_EXPR — extracts a field from the first message of TYPE.
msg_field() {
  jq -r -s --arg t "$2" "map(select(.type == \$t)) | first | $3" "$1" 2>/dev/null
}

msg_seen() {
  jq -e -s --arg t "$2" 'map(select(.type == $t)) | length > 0' "$1" >/dev/null 2>&1
}

# dump_evidence NAME RELAY_LOG — the escalation-package rule: a red run must
# carry its own raw evidence into the workflow log, so the filed issue's linked
# run answers "what did it actually print" without a rerun.
dump_evidence() {
  echo "  ---- evidence: $1 ----"
  [ -n "${2:-}" ] && [ -f "$2" ] && tail -n 30 "$2" | sed 's/^/  relay| /'
  [ -f "${HUB_LOG:-}" ] && tail -n 10 "$HUB_LOG" | sed 's/^/  hub  | /'
  if [ -n "$TMUX_SESS" ]; then
    tmux capture-pane -t "$TMUX_SESS" -p 2>/dev/null | tail -n 20 | sed 's/^/  pane | /'
  fi
  echo "  ---- end evidence ----"
}

stop_scenario() {
  [ -n "$RELAY_PID" ] && kill "$RELAY_PID" 2>/dev/null
  [ -n "$FAKEHUB_PID" ] && kill "$FAKEHUB_PID" 2>/dev/null
  RELAY_PID=""
  FAKEHUB_PID=""
  if [ -n "$TMUX_SESS" ]; then
    tmux kill-session -t "$TMUX_SESS" 2>/dev/null
    TMUX_SESS=""
  fi
  wait 2>/dev/null
}

# The one prompt every live scenario sends. It IS the sentinel contract from
# buildTaskPromptBody (src/pkg/dashboard/contribute_ws.go) in miniature: one
# model turn, no file access, and the exact HIVE_VERDICT line
# detectHiveVerdict() parses. A backend that cannot follow this has broken the
# completion contract — precisely what the suite exists to catch.
SMOKE_PROMPT='This is an automated integration check. Do not read, create, or modify any files. Reply with exactly this single line and nothing else: HIVE_VERDICT: no_work_needed — backend smoke'

# run_relay_headless BACKEND MODEL HOME_DIR EXTRA_PATH — starts the real relay
# in headless mode against the current fake hub. EXTRA_PATH prepends a stub
# directory (S scenarios); empty for real CLIs.
run_relay_headless() {
  local b="$1" model="$2" home="$3" extra_path="$4"
  RELAY_LOG="$WORK/relay-$b-headless.log"
  mkdir -p "$home" "$WORK/ws-$b"
  (
    cd "$ROOT" || exit 1
    [ -n "$extra_path" ] && export PATH="$extra_path:$PATH"
    HOME="$home" \
    AGENT_BACKEND="$b" \
    AGENT_MODEL="$model" \
    CONTRIBUTOR_MODE=headless \
    HIVE_HUB="ws://127.0.0.1:$HUB_PORT/contribute" \
    HIVE_REGISTRATION_TOKEN=smoke-token \
    HIVE_WORKSPACE_DIR="$WORK/ws-$b" \
    HIVE_HEADLESS_STATUS_FILE="$WORK/status-$b.json" \
    HIVE_HEADLESS_TASK_TIMEOUT_MS=300000 \
    HIVE_TASK_FILE="$WORK/task-$b.json" \
    HIVE_GH_TOKEN_CACHE="$WORK/gh-$b.cache" \
    exec node "$RELAY"
  ) >"$RELAY_LOG" 2>&1 &
  RELAY_PID=$!
}

# ── S. Stub wire-contract scenarios (keyless, no API spend) ──────────────────
if [ "$RIG_OK" = "1" ]; then
  echo ""
  echo "-- S1: stub backend, happy path — task_complete carries the verdict --"
  STUB="$WORK/stub-ok"
  mkdir -p "$STUB"
  # A stand-in "claude" that behaves like a compliant one-shot CLI: prints the
  # sentinel and exits 0. Everything else in the loop — handshake, assignment,
  # execFile, verdict parsing, wire reporting — is the real relay.
  printf '#!/bin/sh\necho "HIVE_VERDICT: no_work_needed — stub smoke"\nexit 0\n' > "$STUB/claude"
  chmod +x "$STUB/claude"
  if start_fakehub s1; then
    run_relay_headless claude "" "$WORK/home-s1" "$STUB"
    if wait_for_terminal "$HUB_LOG" 60; then
      if msg_seen "$HUB_LOG" task_accepted; then pass "relay accepted the task"; else fail "relay accepted the task"; fi
      check "task_complete result" "completed" "$(msg_field "$HUB_LOG" task_complete .result)"
      check "verdict parsed off the one-shot output" "no_work_needed" \
            "$(msg_field "$HUB_LOG" task_complete .verdict)"
      # The fake hub holds its socket open for this frame (see the hub source
      # above): wait for it instead of racing the read (#25894).
      if wait_for_last_type "$HUB_LOG" ready 15; then
        pass "relay re-advertised ready after completing"
      else
        fail "relay re-advertised ready after completing" \
             "want: 'ready'  got: '$(last_type "$HUB_LOG")'"
      fi
      check "headless status file settled" "waiting" \
            "$(jq -r '.state' "$WORK/status-claude.json" 2>/dev/null)"
    else
      fail "stub happy path reached a terminal message within 60s"
      dump_evidence "S1" "$RELAY_LOG"
    fi
  else
    fail "fake hub started (S1)"
  fi
  stop_scenario

  echo ""
  echo "-- S2: stub backend, failure path — task_failed carries the exit code --"
  STUB_BAD="$WORK/stub-bad"
  mkdir -p "$STUB_BAD"
  printf '#!/bin/sh\necho "stub detonation" >&2\nexit 42\n' > "$STUB_BAD/claude"
  chmod +x "$STUB_BAD/claude"
  if start_fakehub s2; then
    run_relay_headless claude "" "$WORK/home-s2" "$STUB_BAD"
    if wait_for_terminal "$HUB_LOG" 60; then
      check "task_failed result" "failed" "$(msg_field "$HUB_LOG" task_failed .result)"
      check "failure is not permanent (retryable elsewhere)" "false" \
            "$(msg_field "$HUB_LOG" task_failed .permanent)"
      contains "reason names the exit code" \
               "$(msg_field "$HUB_LOG" task_failed .reason)" "code 42"
      contains "reason preserves the CLI's own last line" \
               "$(msg_field "$HUB_LOG" task_failed .reason)" "stub detonation"
    else
      fail "stub failure path reached a terminal message within 60s"
      dump_evidence "S2" "$RELAY_LOG"
    fi
  else
    fail "fake hub started (S2)"
  fi
  stop_scenario

  echo ""
  echo "-- S3: OMP interactive stub — task_complete follows its verdict --"
  if command -v tmux >/dev/null 2>&1; then
    STUB_OMP="$WORK/stub-omp"
    mkdir -p "$STUB_OMP" "$WORK/ws-omp"
    cat > "$STUB_OMP/omp" <<'OMP'
#!/usr/bin/env node
process.stdout.write('π > ⬢ github-copilot/gpt-5.6-luna >\n');
process.stdin.resume();
process.stdin.once('data', () => {
  process.stdout.write('HIVE_VERDICT: complete — OMP interactive stub\n');
  process.stdout.write('π > ⬢ github-copilot/gpt-5.6-luna >\n');
  setInterval(() => {}, 60000);
});
OMP
    chmod +x "$STUB_OMP/omp"
    TMUX_SESS="hive-smoke-omp"
    tmux kill-session -t "$TMUX_SESS" 2>/dev/null || true
    if start_fakehub s3 && tmux new-session -d -s "$TMUX_SESS" -c "$WORK/ws-omp"; then
      tmux send-keys -t "$TMUX_SESS" "$(printf %q "$STUB_OMP/omp") --model github-copilot/gpt-5.6-luna" Enter
      RELAY_LOG="$WORK/relay-omp-interactive.log"
      (
        cd "$ROOT" || exit 1
        PATH="$STUB_OMP:$PATH" \
        HIVE_RELAY_TEST_TIMING=1 \
        HOME="$WORK/home-s3" \
        AGENT_BACKEND=omp \
        AGENT_MODEL=github-copilot/gpt-5.6-luna \
        HIVE_AGENT_SESSION="$TMUX_SESS" \
        HIVE_AGENT_CWD="$WORK/ws-omp" \
        HIVE_HUB="ws://127.0.0.1:$HUB_PORT/contribute" \
        HIVE_REGISTRATION_TOKEN=smoke-token \
        HIVE_WORKSPACE_DIR="$WORK/ws-omp" \
        HIVE_TASK_FILE="$WORK/task-omp.json" \
        AGENT_LAUNCH_CMD="$(printf %q "$STUB_OMP/omp") --model github-copilot/gpt-5.6-luna" \
        HIVE_GH_TOKEN_CACHE="$WORK/gh-omp.cache" \
        exec node "$RELAY"
      ) >"$RELAY_LOG" 2>&1 &
      RELAY_PID=$!
      if wait_for_terminal "$HUB_LOG" 30; then
        check "OMP interactive task_complete result" "completed" \
              "$(msg_field "$HUB_LOG" task_complete .result)"
        contains "OMP interactive completion carries its verdict sentinel" \
                 "$(msg_field "$HUB_LOG" task_complete .tmux_output)" "HIVE_VERDICT: complete"
        check "OMP interactive completion signal is verdict" "verdict" \
              "$(msg_field "$HUB_LOG" task_complete .completion_signal)"
      else
        fail "OMP interactive stub reached task_complete only after its verdict"
        dump_evidence "S3" "$RELAY_LOG"
      fi
    else
      fail "fake hub + tmux session started (S3)"
    fi
    stop_scenario
  else
    skip "tmux not installed — OMP interactive stub scenario skipped"
  fi

  # S4 (#9078): task-prompt DELIVERY through a real tmux pane into a real
  # raw-mode TUI. The unit suite stubs child_process, so nothing there can show
  # that a CLI actually consumed a prompt — which is exactly the seam that
  # broke: codex 0.157.1 held a ~6.8 KB `send-keys -l` burst invisibly, the
  # Enters started nothing, and a truncated "[Pasted Content 4096 chars]"
  # surfaced seconds later. The stub below is a fixture of THAT captured
  # behaviour, the way bin/testdata/pane-fixtures are fixtures of captured
  # panes: it enables bracketed paste like the real TUI, takes an explicit
  # bracketed paste as one composer edit and submits it on Enter, and treats a
  # large raw burst the way the live CLI was observed to — buffered off-screen,
  # Enter swallowed, placeholder late and short. It records every SUBMITTED
  # turn as JSONL so the scenario can assert exactly-once, full-length
  # delivery. Two prompts: task-sized (the failure) and short (the control).
  echo ""
  echo "-- S4: codex-shaped stub — task-sized prompt is delivered as one bracketed paste and starts exactly one turn --"
  if command -v tmux >/dev/null 2>&1; then
    STUB_CODEX="$WORK/stub-codex"
    mkdir -p "$STUB_CODEX" "$WORK/ws-codex"
    cat > "$STUB_CODEX/codex" <<'CODEX'
#!/usr/bin/env node
// codex-shaped interactive stub for bin/test_backend_smoke.sh S4 (#9078).
// Raw-mode stdin, bracketed paste enabled, the real TUI's idle hint and
// working/placeholder chrome, and the observed 0.157.1 raw-burst behaviour.
const fs = require('fs');
const turnsLog = process.env.CODEX_STUB_TURNS;
const IDLE = '\u203a Ask Codex to do anything';
const LARGE_PASTE = 1000;           // codex LARGE_PASTE_CHAR_THRESHOLD
const RAW_BURST_QUIET_MS = 4000;    // observed: placeholder surfaced ~4 s later
const RAW_BURST_SHOWN = 4096;       // observed: "[Pasted Content 4096 chars]"
const out = (s) => process.stdout.write(s);
let composer = '';
let composerFromPaste = false;
let rawBurst = '';
let rawTimer = null;
let pending = '';
let inPaste = false;
let turns = 0;
process.stdin.setRawMode(true);
process.stdin.resume();
out('\x1b[?2004h');
out('\u256d\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u256e\n');
out('\u2502 >_ OpenAI Codex (v0.157.1)   \u2502\n');
out('\u2570\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u256f\n\n');
out(IDLE + '\n');
function submit() {
  const text = composer.replace(/\r\n?/g, '\n');
  composer = ''; composerFromPaste = false; rawBurst = '';
  turns++;
  fs.appendFileSync(turnsLog, JSON.stringify({ turn: turns, chars: text.length, text }) + '\n');
  // codex expands paste placeholders on submit and its history cell shows
  // the full user message, so the echo is the whole text, not the marker.
  out(`\u203a ${text}\n\n`);
  out('\u2022 Working (1s \u2022 esc to interrupt)\n');
  setTimeout(() => {
    out('\u2022 Ran echo ok\n');
    out(`HIVE_VERDICT: complete \u2014 codex paste stub turn ${turns} (${text.length} chars)\n\n`);
    out(IDLE + '\n');
  }, 1500);
}
function onPaste(text) {
  composer += text; composerFromPaste = true;
  out((composer.length > LARGE_PASTE ? `\u203a [Pasted Content ${composer.length} chars]` : `\u203a ${composer}`) + '\n');
}
function onRawChar(ch) {
  // A short typed line renders and submits like typing. A burst past the
  // large-paste threshold is what the live CLI mishandled: nothing renders,
  // Enter is swallowed, and a short placeholder appears after a quiet gap.
  rawBurst += ch;
  composer += ch;
  if (rawBurst.length <= LARGE_PASTE) return;
  clearTimeout(rawTimer);
  rawTimer = setTimeout(() => {
    out(`\u203a [Pasted Content ${Math.min(rawBurst.length, RAW_BURST_SHOWN)} chars]\n`);
  }, RAW_BURST_QUIET_MS);
}
process.stdin.on('data', (chunk) => {
  pending += chunk.toString('utf8');
  for (;;) {
    if (inPaste) {
      const end = pending.indexOf('\x1b[201~');
      if (end < 0) return;
      onPaste(pending.slice(0, end));
      pending = pending.slice(end + 6);
      inPaste = false;
      continue;
    }
    if (!pending) return;
    if (pending.startsWith('\x1b[200~')) { inPaste = true; pending = pending.slice(6); continue; }
    if (pending.startsWith('\x1b[')) {
      const m = /^\x1b\[[0-9;?]*[A-Za-z~]/.exec(pending);
      if (!m) return;                       // partial CSI sequence
      pending = pending.slice(m[0].length);
      continue;
    }
    const ch = pending[0];
    pending = pending.slice(1);
    if (ch === '\x03') process.exit(0);    // C-c
    if (ch === '\x1b' || ch === '\x01' || ch === '\x0b') continue;
    if (ch === '\r' || ch === '\n') {
      if (!composer) continue;             // Enter on an empty widget: no-op
      if (composerFromPaste || rawBurst.length <= LARGE_PASTE) submit();
      // else: the observed 0.157.1 behaviour — Enter after a large raw burst
      // starts nothing.
      continue;
    }
    onRawChar(ch);
  }
});
CODEX
    chmod +x "$STUB_CODEX/codex"
    LONG_PROMPT="$(node -e "process.stdout.write('Reply exactly HIVE_PASTE_CHECK_OK. Do not use tools. Inert padding: ' + 'padding '.repeat(850))")"
    SHORT_PROMPT='Reply exactly HIVE_PASTE_CHECK_OK. Do not use tools.'
    run_s4() {
      # run_s4 LABEL PROMPT — one relay + fake hub + tmux pane per prompt.
      local label="$1" prompt="$2" turns="$WORK/codex-turns-$1.jsonl"
      rm -f "$turns"
      TMUX_SESS="hive-smoke-codex-$label"
      tmux kill-session -t "$TMUX_SESS" 2>/dev/null || true
      local launch
      launch="CODEX_STUB_TURNS=$(printf %q "$turns") $(printf %q "$STUB_CODEX/codex")"
      if SMOKE_PROMPT="$prompt" start_fakehub "s4-$label" && \
         tmux new-session -d -s "$TMUX_SESS" -x 200 -y 50 -c "$WORK/ws-codex"; then
        tmux send-keys -t "$TMUX_SESS" "$launch" Enter
        RELAY_LOG="$WORK/relay-codex-$label.log"
        (
          cd "$ROOT" || exit 1
          PATH="$STUB_CODEX:$PATH" \
          HIVE_RELAY_TEST_TIMING=1 \
          HOME="$WORK/home-s4-$label" \
          AGENT_BACKEND=codex \
          HIVE_AGENT_SESSION="$TMUX_SESS" \
          HIVE_AGENT_CWD="$WORK/ws-codex" \
          HIVE_HUB="ws://127.0.0.1:$HUB_PORT/contribute" \
          HIVE_REGISTRATION_TOKEN=smoke-token \
          HIVE_WORKSPACE_DIR="$WORK/ws-codex" \
          HIVE_TASK_FILE="$WORK/task-codex-$label.json" \
          AGENT_LAUNCH_CMD="$launch" \
          HIVE_GH_TOKEN_CACHE="$WORK/gh-codex-$label.cache" \
          exec node "$RELAY"
        ) >"$RELAY_LOG" 2>&1 &
        RELAY_PID=$!
        if wait_for_terminal "$HUB_LOG" 60; then
          check "S4 [$label] task_complete result" "completed" \
                "$(msg_field "$HUB_LOG" task_complete .result)"
          check "S4 [$label] completion signal is verdict" "verdict" \
                "$(msg_field "$HUB_LOG" task_complete .completion_signal)"
          check "S4 [$label] the stub started exactly one turn" "1" \
                "$( [ -f "$turns" ] && wc -l < "$turns" | tr -d ' ' || echo 0)"
          check "S4 [$label] the turn carried the whole prompt (${#prompt} chars)" "${#prompt}" \
                "$(jq -r 'first(.chars)' "$turns" 2>/dev/null | head -n1)"
          check "S4 [$label] the turn's text is the prompt, byte for byte" "true" \
                "$(jq -r --arg p "$prompt" '.text == $p' "$turns" 2>/dev/null | head -n1)"
          contains "S4 [$label] the relay logged the delivery" \
                   "$(cat "$RELAY_LOG")" "Task prompt sent to CLI"
          check "S4 [$label] the relay confirmed the delivery (no 'delivery unconfirmed')" "0" \
                "$(grep -cF 'Task prompt delivery unconfirmed' "$RELAY_LOG" || true)"
        else
          fail "S4 [$label] reached a terminal message within 60s"
          dump_evidence "S4-$label" "$RELAY_LOG"
        fi
      else
        fail "fake hub + tmux session started (S4-$label)"
      fi
      stop_scenario
    }
    run_s4 long "$LONG_PROMPT"
    run_s4 short "$SHORT_PROMPT"
  else
    skip "tmux not installed — codex paste-delivery scenario skipped"
  fi
fi

# ── B. Live per-backend scenarios ────────────────────────────────────────────

# seed_backend_auth BACKEND HOME_DIR — puts a credential into a throwaway HOME.
# Three sources, in order of preference:
#   1. an API key (ANTHROPIC_API_KEY / OPENAI_API_KEY) — the scheduled lane's
#      first choice: keys never expire mid-schedule;
#   2. a base64-encoded subscription login blob
#      (HIVE_SMOKE_CLAUDE_CREDENTIALS_B64 = ~/.claude/.credentials.json,
#      HIVE_SMOKE_CODEX_AUTH_B64 = ~/.codex/auth.json) — for projects running
#      the lane on a Claude Pro/Max or ChatGPT account instead of metered
#      keys. Same shape as HIVE_CLAUDE_CREDENTIALS_B64 (#5103). CAVEAT: these
#      are OAuth tokens with rotating refresh chains, so the stored secret
#      goes stale after a while and must be re-captured from a fresh login —
#      a stale one surfaces as NOT_AUTHED-style live-scenario failures;
#   3. copying the operator's own logged-in credential from the real HOME, so
#      a maintainer's laptop run exercises the full arm with zero setup.
# Echoes "ok" or "missing".

# decode_b64_credential B64_VALUE DEST — the careful-decode shape from
# contributor-agent.sh (#5103): decode to a temp file first and discard on
# failure, so a corrupt secret leaves no half-written credential behind.
decode_b64_credential() {
  local b64="$1" dest="$2" tmp
  mkdir -p "$(dirname "$dest")"
  tmp="$(mktemp "$dest.tmp.XXXXXX")"
  if printf '%s' "$b64" | base64 -d > "$tmp" 2>/dev/null && [ -s "$tmp" ]; then
    chmod 600 "$tmp"
    mv "$tmp" "$dest"
    return 0
  fi
  rm -f "$tmp"
  # stderr: callers run inside command substitution, which would swallow (and
  # worse, capture) a stdout note into the ok/missing result.
  echo "  note: a base64 credential for $dest did not decode to a non-empty file; ignoring it" >&2
  return 1
}
seed_backend_auth() {
  local b="$1" home="$2"
  mkdir -p "$home"
  case "$b" in
    claude)
      if [ -n "${ANTHROPIC_API_KEY:-}" ]; then
        seeded=ok
      elif [ -n "${HIVE_SMOKE_CLAUDE_CREDENTIALS_B64:-}" ] \
          && decode_b64_credential "$HIVE_SMOKE_CLAUDE_CREDENTIALS_B64" "$home/.claude/.credentials.json"; then
        seeded=ok
      elif [ -f "$REAL_HOME/.claude/.credentials.json" ]; then
        mkdir -p "$home/.claude"
        cp "$REAL_HOME/.claude/.credentials.json" "$home/.claude/"
        chmod 600 "$home/.claude/.credentials.json" 2>/dev/null || true
        seeded=ok
      else
        seeded=missing
      fi
      if [ "$seeded" = "ok" ]; then
        # Pre-answer every first-run gate a fresh HOME raises, the way the
        # hub does (inferenceUserConfigSeed / inferenceSettingsSeed in
        # src/crux/agent/manager.go): onboarding + custom-API-key approval in
        # .claude.json, and — crucially — skipDangerousModePermissionPrompt
        # in .claude/settings.json, the only key that suppresses the "Bypass
        # Permissions mode" consent menu, whose default selection is
        # "No, exit". Without it, any dismissal loop that answers with a bare
        # Enter makes claude EXIT and the pane degrade to bash.
        HOME="$home" python3 - <<'PYEOF' 2>/dev/null || true
import json, os
home = os.path.expanduser('~')
d = {'hasCompletedOnboarding': True, 'autoUpdates': False, 'installMethod': 'npm',
     'bypassPermissionsModeAccepted': True}
key = os.environ.get('ANTHROPIC_API_KEY', '')
if key:
    d['customApiKeyResponses'] = {'approved': [k for k in (key, key[-20:]) if k], 'rejected': []}
with open(os.path.join(home, '.claude.json'), 'w') as f:
    json.dump(d, f, indent=2)
os.makedirs(os.path.join(home, '.claude'), exist_ok=True)
with open(os.path.join(home, '.claude', 'settings.json'), 'w') as f:
    json.dump({'permissions': {'allow': [], 'deny': []},
               'hasCompletedOnboarding': True,
               'bypassPermissions': True,
               'hasAcknowledgedDisclaimer': True,
               'skipDangerousModePermissionPrompt': True}, f, indent=2)
PYEOF
        chmod 600 "$home/.claude.json" 2>/dev/null || true
      fi
      echo "$seeded"
      ;;
    codex)
      # A minimal CODEX_HOME under the throwaway HOME. This deliberately walks
      # the fresh-CODEX_HOME surface the #5335 healing work covers, and the
      # auth.json shape matches codex_auth_json_has_credentials in
      # bin/contributor-agent.sh.
      if [ -n "${OPENAI_API_KEY:-}" ]; then
        mkdir -p "$home/.codex"
        printf '{"OPENAI_API_KEY": "%s"}\n' "$OPENAI_API_KEY" > "$home/.codex/auth.json"
        chmod 600 "$home/.codex/auth.json"
        echo ok
      elif [ -n "${HIVE_SMOKE_CODEX_AUTH_B64:-}" ] \
          && decode_b64_credential "$HIVE_SMOKE_CODEX_AUTH_B64" "$home/.codex/auth.json"; then
        echo ok
      elif [ -f "$REAL_HOME/.codex/auth.json" ]; then
        mkdir -p "$home/.codex"
        cp "$REAL_HOME/.codex/auth.json" "$home/.codex/"
        chmod 600 "$home/.codex/auth.json" 2>/dev/null || true
        echo ok
      else
        echo missing
      fi
      ;;
    *)
      echo missing
      ;;
  esac
}

smoke_model_for() {
  case "$1" in
    claude) normalize_model_for_backend claude "$MODEL_CLAUDE" ;;
    codex)  echo "$MODEL_CODEX" ;;
    *)      echo "" ;;
  esac
}

if [ "$RIG_OK" = "1" ]; then
  for b in $SMOKE_BACKENDS; do
    model="$(smoke_model_for "$b")"
    bhome="$WORK/home-$b"

    echo ""
    echo "-- B0 [$b]: detect_cli health probe --"
    # contributor-agent.sh's own detection, through its own test seam — the
    # probe every backend gets, normalizing the old asymmetry where only the
    # claude arm of `just contribute-check` did a real check.
    st="$(HOME="$bhome" HIVE_REGISTRATION_TOKEN=smoke-token \
          HIVE_CONTRIBUTOR_AGENT_TEST_DETECT_CLI=1 AGENT_BACKEND="$b" \
          bash "$ROOT/bin/contributor-agent.sh" 2>/dev/null | tail -1)"
    case "$st" in
      OK) pass "detect_cli($b) = OK" ;;
      NOT_INSTALLED)
        skip "$b CLI not installed — live scenarios for '$b' cannot run"
        continue
        ;;
      *)
        # NOT_AUTHED/BROKEN: report it, and let the credential check below
        # decide whether the live scenarios can still run (detect_cli reads
        # the real HOME's login state; the scenarios bring their own key).
        echo "  note: detect_cli($b) = ${st:-<empty>}"
        ;;
    esac

    if [ "$(seed_backend_auth "$b" "$bhome")" != "ok" ]; then
      skip "no credential for '$b' (need ANTHROPIC_API_KEY / OPENAI_API_KEY or an existing login) — live scenarios skipped"
      continue
    fi

    echo ""
    echo "-- B1 [$b]: headless end-to-end (real CLI one-shot, $model) --"
    if start_fakehub "b1-$b"; then
      run_relay_headless "$b" "$model" "$bhome" ""
      if wait_for_terminal "$HUB_LOG" 360; then
        if msg_seen "$HUB_LOG" task_accepted; then pass "relay accepted the task"; else fail "relay accepted the task"; fi
        if msg_seen "$HUB_LOG" task_complete; then
          check "task_complete result" "completed" "$(msg_field "$HUB_LOG" task_complete .result)"
          check "the $b CLI followed the sentinel contract" "no_work_needed" \
                "$(msg_field "$HUB_LOG" task_complete .verdict)"
        else
          fail "headless run completed" \
               "task_failed: $(msg_field "$HUB_LOG" task_failed .reason)"
          dump_evidence "B1-$b" "$RELAY_LOG"
        fi
      else
        fail "headless run reached a terminal message within 360s"
        dump_evidence "B1-$b" "$RELAY_LOG"
      fi
    else
      fail "fake hub started (B1-$b)"
    fi
    stop_scenario

    if ! command -v tmux >/dev/null 2>&1; then
      skip "tmux not installed — interactive scenario for '$b' skipped"
      continue
    fi

    # interactive_round LABEL PROMPT — one real-CLI interactive task: a fresh
    # tmux pane, the same launch line contributor-agent.sh types, the
    # first-run auto-dismiss loop, the real relay against a fake hub serving
    # PROMPT, and the common assertions (task_complete, completion_signal
    # verdict, the verdict on the wire). Leaves HUB_LOG/RELAY_LOG/TMUX_SESS
    # set and the scenario RUNNING so the caller can add checks before
    # stop_scenario. Returns 0 when the task completed.
    interactive_round() {
      local label="$1" prompt="$2" completed=1
      TMUX_SESS="hive-smoke-$b-$label"
      tmux kill-session -t "$TMUX_SESS" 2>/dev/null
      if SMOKE_PROMPT="$prompt" start_fakehub "$label-$b" && tmux new-session -d -s "$TMUX_SESS" -x 200 -y 50 -c "$WORK/ws-$b"; then
        CMD="$(backend_binary "$b")"
        PERM_FLAG="$(backend_perm_flag_shell "$b")"
        MODEL_FLAG=""
        case "$b" in goose|bob) ;; *) [ -n "$model" ] && MODEL_FLAG="--model $model" ;; esac
        # Same launch line contributor-agent.sh types, into the same kind of
        # fresh-HOME pane a new contributor gets.
        tmux send-keys -t "$TMUX_SESS" \
          "cd $(printf %q "$WORK/ws-$b") && HOME=$(printf %q "$bhome") CODEX_HOME=$(printf %q "$bhome/.codex") $CMD $PERM_FLAG $MODEL_FLAG" Enter

        # contributor-agent.sh's auto-dismiss loop, abbreviated: first-run
        # trust/theme/API-key dialogs must be cleared for readiness to be
        # reachable at all — their patterns going stale is itself a drift
        # failure this scenario would surface as a readiness timeout.
        (
          for _ in $(seq 1 10); do
            sleep 3
            PANE="$(tmux capture-pane -t "$TMUX_SESS" -p -S -10 2>/dev/null || true)"
            if grep -q "trust this folder\|trust the files\|Confirm folder trust\|Enter to confirm" <<<"$PANE"; then
              tmux send-keys -t "$TMUX_SESS" Enter 2>/dev/null || true
            elif grep -q "Do you trust the contents of this directory" <<<"$PANE"; then
              tmux send-keys -t "$TMUX_SESS" "1" Enter 2>/dev/null || true
            elif grep -q "Choose the text style" <<<"$PANE"; then
              tmux send-keys -t "$TMUX_SESS" "1" Enter 2>/dev/null || true
            elif grep -q "Bypass Permissions mode" <<<"$PANE"; then
              # Fallback only — the settings seed suppresses this menu. Its
              # default selection is "No, exit", so a bare Enter kills the CLI.
              tmux send-keys -t "$TMUX_SESS" "2" Enter 2>/dev/null || true
            elif grep -qi "custom API key" <<<"$PANE"; then
              tmux send-keys -t "$TMUX_SESS" "1" Enter 2>/dev/null || true
            elif grep -q "bypass permissions\|❯\|›\|/ commands\|> *$" <<<"$PANE"; then
              break
            fi
          done
        ) &
        DISMISS_PID=$!

        RELAY_LOG="$WORK/relay-$b-interactive-$label.log"
        (
          cd "$ROOT" || exit 1
          HOME="$bhome" \
          CODEX_HOME="$bhome/.codex" \
          AGENT_BACKEND="$b" \
          AGENT_MODEL="$model" \
          HIVE_AGENT_SESSION="$TMUX_SESS" \
          HIVE_AGENT_CWD="$WORK/ws-$b" \
          HIVE_HUB="ws://127.0.0.1:$HUB_PORT/contribute" \
          HIVE_REGISTRATION_TOKEN=smoke-token \
          HIVE_WORKSPACE_DIR="$WORK/ws-$b" \
          HIVE_TASK_FILE="$WORK/task-$b-$label.json" \
          HIVE_GH_TOKEN_CACHE="$WORK/gh-$b-$label.cache" \
          exec node "$RELAY"
        ) >"$RELAY_LOG" 2>&1 &
        RELAY_PID=$!

        # The interactive completion check runs on the relay's 120s progress
        # tick, so the floor here is ~2.5 minutes even for an instant reply.
        if wait_for_terminal "$HUB_LOG" 480; then
          if msg_seen "$HUB_LOG" task_complete; then
            completed=0
            sig="$(msg_field "$HUB_LOG" task_complete .completion_signal)"
            if [ "$sig" = "verdict" ]; then
              pass "[$label] completion_signal=verdict — the $b CLI honored the sentinel contract"
            else
              fail "[$label] completion_signal=verdict — the $b CLI honored the sentinel contract" \
                   "got '$sig': the task completed but only the chrome-idle fallback saved it; the HIVE_VERDICT contract is broken for $b"
              dump_evidence "$label-$b" "$RELAY_LOG"
            fi
            check "[$label] verdict on the wire" "no_work_needed" \
                  "$(msg_field "$HUB_LOG" task_complete .verdict)"
          else
            fail "[$label] interactive run completed" \
                 "task_failed: $(msg_field "$HUB_LOG" task_failed .reason)"
            dump_evidence "$label-$b" "$RELAY_LOG"
          fi
        else
          fail "[$label] interactive run reached a terminal message within 480s (readiness regexes may no longer match the real $b pane)"
          dump_evidence "$label-$b" "$RELAY_LOG"
        fi
        kill "$DISMISS_PID" 2>/dev/null
      else
        fail "fake hub + tmux session started ($label-$b)"
      fi
      return $completed
    }

    echo ""
    echo "-- B2 [$b]: interactive end-to-end (tmux pane, completion_signal) --"
    # The drift surface: readiness regexes against a REAL current pane,
    # first-run dialog auto-dismissal, and the #5376 completion contract —
    # completion_signal must be 'verdict'. chrome_idle here means the task
    # completed only because the fallback saved it: the sentinel contract is
    # broken for this backend and the fleet is one chrome restyle away from
    # the next #4127.
    interactive_round b2 "$SMOKE_PROMPT" || true
    stop_scenario

    if [ "$b" = "codex" ]; then
      echo ""
      echo "-- B3 [$b]: task-sized prompt is delivered whole and starts exactly one turn (#9078) --"
      # The seam #9078 broke, against the REAL CLI: a ~6.8 KB prompt (the
      # size the issue reproduced with, on the 200×50 pane the contributor
      # image runs) must reach codex as ONE bracketed paste and start ONE
      # turn. The B2 prompt above is the short control the issue reports as
      # working with either transport; this one is the size that did not.
      # Exactly-once and full-length delivery are read from codex's own
      # session rollout under the throwaway CODEX_HOME — the user message it
      # recorded is what the model was actually given — not from the pane.
      # Trailing whitespace is avoided so codex's default trim_submission
      # cannot change the text; the comparison below is byte-for-byte, not a
      # length, so the locale's idea of a character never enters into it.
      LONG_SMOKE_PROMPT="$SMOKE_PROMPT Inert padding, ignore it:$(node -e "process.stdout.write(' padding'.repeat(850))")"
      if interactive_round b3-long "$LONG_SMOKE_PROMPT"; then
        contains "[b3-long] the relay logged the delivery" \
                 "$(cat "$RELAY_LOG")" "Task prompt sent to CLI"
        check "[b3-long] the relay confirmed the delivery (no 'delivery unconfirmed')" "0" \
              "$(grep -cF 'Task prompt delivery unconfirmed' "$RELAY_LOG" || true)"
        # codex rollout lines carry the submitted prompt as either an
        # event_msg/user_message or a response_item user message; take both
        # shapes so a format shift in one does not read as a lost prompt.
        user_msgs="$(find "$bhome/.codex/sessions" -name '*.jsonl' -type f 2>/dev/null | xargs -r cat 2>/dev/null | jq -r '
          if .type == "event_msg" and .payload.type == "user_message" then .payload.message
          elif .type == "response_item" and .payload.type == "message" and .payload.role == "user"
            then ([.payload.content[]? | select(.type == "input_text") | .text] | join(""))
          else empty end' 2>/dev/null | grep -F 'Inert padding, ignore it:' || true)"
        if [ -z "$user_msgs" ]; then
          skip "[b3-long] codex recorded no user message for this prompt under $bhome/.codex/sessions — exactly-once cannot be read from the rollout (format drift?); the relay-side checks above stand"
        else
          check "[b3-long] codex recorded exactly one turn for the prompt" "1" \
                "$(printf '%s\n' "$user_msgs" | wc -l | tr -d ' ')"
          check "[b3-long] the recorded turn is the whole prompt, byte for byte" "true" \
                "$(printf '%s' "$user_msgs" | head -n1 | jq -R --arg p "$LONG_SMOKE_PROMPT" '. == $p')"
        fi
      else
        dump_evidence "B3-$b" "$RELAY_LOG"
      fi
      stop_scenario
    fi
  done
fi

echo ""
echo "=== Results: $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
