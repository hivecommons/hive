#!/usr/bin/env bash
# test_fakehub_fixture.sh — the fake-hub fixture contract suite (#24541).
#
# bin/test_backend_smoke.sh already drives the real relay against an INLINE
# fake hub, but that hub lives inside the test file: every client built on
# the relay protocol had to copy it and drift. #24541 publishes the fake hub
# (bin/fakehub/fakehub.js) and a fake AI tool (bin/fakehub/fake-claude) as a
# versioned fixture; this suite pins the fixture's own contract, which is the
# issue's "Done when" list:
#
#   F0  /_fake/state serves the state document with a schema version.
#   F1  the HTTP endpoints clients read serve fixture data.
#   F2  fake-claude behaves like the CLI at the relay's seams (verdict
#       sentinel, exit codes, login wall, quota refusal, readiness chrome)
#       — asserted against the REAL classifier, not a copied regex.
#   F3  the REAL relay, driven with the fakeclaude backend, completes a task
#       against the fake hub and the hub then holds NO lease for the
#       contributor (read off /_fake/state, not scraped logs).
#   F4  capability tokens are fixture-switchable (the "older hive" path).
#   F5  scripted faults: revoke, disconnect, quota refusal, login wall.
#   F6  the no-work path answers a ready with task_unavailable.
#
# Keyless and offline: no hive, no credential, no AI quota. The only tools
# are node, npm (for the one `ws` dependency, installed into a scratch dir),
# jq and curl.
#
# Run: bash bin/test_fakehub_fixture.sh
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
  if grep -qF -- "$needle" <<<"$haystack"; then pass "$label"
  else fail "$label" "missing: '$needle'"; fi
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
FAKEHUB="$ROOT/bin/fakehub/fakehub.js"
FAKE_CLAUDE="$ROOT/bin/fakehub/fake-claude"
RELAY="$ROOT/bin/contributor-relay.js"

echo "=== fake-hub fixture contract (#24541) ==="

# ── Rig ──────────────────────────────────────────────────────────────────────
RIG_OK=1
for tool in node npm jq curl; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "  SKIP: '$tool' not installed; the fixture contract suite cannot run"
    RIG_OK=0
  fi
done

WORK=""
FAKEHUB_PID=""
RELAY_PID=""
cleanup() {
  [ -n "$RELAY_PID" ] && kill "$RELAY_PID" 2>/dev/null
  [ -n "$FAKEHUB_PID" ] && kill "$FAKEHUB_PID" 2>/dev/null
  [ -n "$WORK" ] && rm -rf "$WORK"
}
trap cleanup EXIT

if [ "$RIG_OK" = "1" ]; then
  WORK="$(mktemp -d)"
  # The fixture server's one npm dependency, installed into the scratch dir
  # and resolved through NODE_PATH — the same shape bin/test_backend_smoke.sh
  # and src/Dockerfile.contributor use for the relay's `ws`.
  if ! (cd "$WORK" && node -e "require('ws')" 2>/dev/null); then
    # Pinned to the version src/Dockerfile.fakehub (and the relay image)
    # ships, so the suite tests the ws the published image actually runs.
    (cd "$WORK" && npm install --no-fund --no-audit ws@8.18.0 >/dev/null 2>&1)
    export NODE_PATH="$WORK/node_modules${NODE_PATH:+:$NODE_PATH}"
  fi
  if ! (cd "$WORK" && node -e "require('ws')" 2>/dev/null); then
    echo "  SKIP: npm install ws failed; the fixture contract suite cannot run"
    RIG_OK=0
  fi
fi

# In CI a missing rig is a failure, not a skip: otherwise every section is
# skipped and the suite reports green without running the contract.
if [ "$RIG_OK" != "1" ] && [ "${CI:-}" = "true" ]; then
  echo "=== fake-hub fixture contract: rig not ready under CI=true; failing ==="
  exit 1
fi

# start_fakehub NAME [FIXTURE] — starts one fake hub; sets HUB_PORT/HUB_BASE.
start_fakehub() {
  local name="$1" fixture="${2:-}" portfile="$WORK/hub-$1.port"
  rm -f "$portfile"
  # shellcheck disable=SC2086
  node "$FAKEHUB" "$portfile" $fixture >"$WORK/hub-$name.out" 2>&1 &
  FAKEHUB_PID=$!
  for _ in $(seq 1 50); do
    [ -s "$portfile" ] && { HUB_PORT="$(cat "$portfile")"; HUB_BASE="http://127.0.0.1:$HUB_PORT"; return 0; }
    sleep 0.1
  done
  echo "  fake hub '$name' never wrote its port" >&2
  cat "$WORK/hub-$name.out" >&2 || true
  return 1
}

stop_fakehub() {
  [ -n "$FAKEHUB_PID" ] && kill "$FAKEHUB_PID" 2>/dev/null
  FAKEHUB_PID=""
  wait 2>/dev/null
}

# fake_state JQ_EXPR — reads /_fake/state of the running hub through jq.
fake_state() {
  curl -fsS "$HUB_BASE/_fake/state" | jq -r "$1" 2>/dev/null
}

# wait_state JQ_EXPR [DEADLINE_S] — polls /_fake/state until the jq
# expression is true. The state endpoint is the assertion surface, so waiting
# on it (rather than on log lines) is also part of what is under test.
wait_state() {
  local expr="$1" deadline="${2:-60}" start=$SECONDS
  while [ $((SECONDS - start)) -lt "$deadline" ]; do
    if curl -fsS "$HUB_BASE/_fake/state" 2>/dev/null | jq -e "$expr" >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  return 1
}

# run_relay_fixture HOME_DIR NAME — starts the REAL relay in headless mode
# against the running fake hub with the fakeclaude backend. Mirrors the smoke
# test's run_relay_headless rig: same env contract, only the backend and the
# hub differ, because the point of the fixture is that nothing else changes.
# The live-relay state vars are unset first: on a contributor machine (a host
# running a real relay) they point at that relay's config dir and PID record,
# and the relay under test would refuse to start beside it.
# The fake hub supplies no quota reading; without the opt-out the relay holds
# every task as quota_unmeasurable (#24882), as in test_backend_smoke.sh.
run_relay_fixture() {
  local home="$1" name="$2"
  RELAY_LOG="$WORK/relay-$name.log"
  mkdir -p "$home" "$WORK/ws-$name"
  (
    cd "$ROOT" || exit 1
    unset HIVE_CONTRIBUTOR_CONFIG_DIR HIVE_CONTRIBUTOR_ENV HIVE_CONTRIBUTOR_INSTANCE \
          HIVE_RELAY_PID_FILE HIVE_HUBS_SEEN_FILE HIVE_RELAY_LOG_FILE \
          HIVE_RELAY_ACTIVITY_FILE HIVE_RELAY_AUDIT_DIR HIVE_MCP_CONFIG_FILE \
          HIVE_GH_TOKEN_CACHE HIVE_HUB HIVE_REGISTRATION_TOKEN
    export PATH="$ROOT/bin/fakehub:$PATH"
    HOME="$home" \
    HIVE_CONTRIBUTOR_INSTANCE="fakehub-$name" \
    AGENT_BACKEND=fakeclaude \
    CONTRIBUTOR_MODE=headless \
    HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit \
    HIVE_HUB="ws://127.0.0.1:$HUB_PORT/contribute" \
    HIVE_REGISTRATION_TOKEN=fake-registration-token \
    HIVE_WORKSPACE_DIR="$WORK/ws-$name" \
    HIVE_HEADLESS_STATUS_FILE="$WORK/status-$name.json" \
    HIVE_HEADLESS_TASK_TIMEOUT_MS=120000 \
    HIVE_TASK_FILE="$WORK/task-$name.json" \
    HIVE_GH_TOKEN_CACHE="$WORK/gh-$name.cache" \
    exec node "$RELAY"
  ) >"$RELAY_LOG" 2>&1 &
  RELAY_PID=$!
}

# ── F0/F1: state document + HTTP fixture endpoints ──────────────────────────
if [ "$RIG_OK" = "1" ]; then
  echo ""
  echo "-- F0: /_fake/state serves a schema-versioned state document --"
  if start_fakehub f0 "$ROOT/bin/fakehub/fixture.example.json"; then
    check "state document carries the fixture schema version" "1" "$(fake_state '.schema')"
    check "state document lists the fixture's tasks as pending" "5" "$(fake_state '.tasks | length')"
    check "a fresh hub holds no leases" "0" "$(fake_state '.leases.by_task | length')"
    check "fixture source is reported" "fixture.example.json" \
          "$(fake_state '.fixture.source // "" | split("/") | last')"
    stop_fakehub
  else
    fail "fake hub started (F0)"
  fi

  echo ""
  echo "-- F1: the HTTP endpoints clients read serve fixture data --"
  if start_fakehub f1 "$ROOT/bin/fakehub/fixture.example.json"; then
    # GET /api/hives is hivectl's federation front door: it treats a missing
    # or empty hives list as a malformed registry, so the fixture must serve
    # the fixture's list verbatim.
    check "/api/hives serves the fixture hive" "Fake Hive" \
          "$(curl -fsS "$HUB_BASE/api/hives" | jq -r '.hives[0].project_name')"
    check "/api/hives entries carry a hub_url" "http://127.0.0.1:1/contribute" \
          "$(curl -fsS "$HUB_BASE/api/hives" | jq -r '.hives[0].hub_url')"
    check "/api/contribute/status says the hub is online" "online" \
          "$(curl -fsS "$HUB_BASE/api/contribute/status" | jq -r '.hub')"
    check "/api/contribute/status serves fixture counts" "5" \
          "$(curl -fsS "$HUB_BASE/api/contribute/status" | jq -r '.actionable_items')"
    check "/api/contribute/status surface is the fixture's" "hub" \
          "$(curl -fsS "$HUB_BASE/api/contribute/status" | jq -r '.surface')"
    check "/api/contribute/check allows the fixture backend" "true" \
          "$(curl -fsS "$HUB_BASE/api/contribute/check?backend=fakeclaude" | jq -r '.allowed')"
    check "/api/contribute/repositories serves the fixture repository" "github.com/hivecommons/example" \
          "$(curl -fsS "$HUB_BASE/api/contribute/repositories" | jq -r '.repositories[0].id')"
    check "POST /api/contribute/register returns the fixture token" "fake-registration-token" \
          "$(curl -fsS -X POST -d '{"github_username":"fixture-user"}' "$HUB_BASE/api/contribute/register" | jq -r '.registration_token')"
    check "unknown routes 404 loudly" "404" \
          "$(curl -s -o /dev/null -w '%{http_code}' "$HUB_BASE/api/nope")"
    stop_fakehub
  else
    fail "fake hub started (F1)"
  fi
fi

# ── F2: fake-claude at the relay's seams ─────────────────────────────────────
if [ "$RIG_OK" = "1" ]; then
  echo ""
  echo "-- F2: fake-claude behaves like the CLI at the relay's seams --"
  OUT="$("$FAKE_CLAUDE" -p 'fixture probe')" ; CODE=$?
  check "one-shot exits 0" "0" "$CODE"
  contains "one-shot ends on the HIVE_VERDICT sentinel" "$OUT" "HIVE_VERDICT: no_work_needed — fake-claude fixture"
  # The relay builds the claude-shaped argv [flags...] -p <prompt>; the flags
  # a real launch carries must not derail the prompt parsing.
  OUT="$(AGENT_MODEL=fake-model "$FAKE_CLAUDE" --model fake-model --effort low -p 'second probe')" ; CODE=$?
  check "flag-laden one-shot exits 0" "0" "$CODE"
  contains "flag-laden one-shot ends on the sentinel" "$OUT" "HIVE_VERDICT:"
  OUT="$("$FAKE_CLAUDE" -p 'HIVE_FAKE: verdict="complete — fixture PR" mode=work work_ms=0')"
  check "quoted verdict preserves the whole reason" "HIVE_VERDICT: complete — fixture PR" "${OUT##*$'\n'}"
  touch "$WORK/verdict=expanded"
  OUT="$(cd "$WORK" && "$FAKE_CLAUDE" -p 'HIVE_FAKE: work_ms=0 verdict=*')"
  check "bare verdict values are not globbed" "HIVE_VERDICT: *" "${OUT##*$'\n'}"
  OUT="$("$FAKE_CLAUDE" -p 'HIVE_FAKE: mode=fail exit_code=7
scripted failure task')" ; CODE=$?
  check "fail mode exits with the scripted code" "7" "$CODE"
  # The login wall goes to stderr the way a real CLI reports it; capture both.
  OUT="$("$FAKE_CLAUDE" -p 'HIVE_FAKE: mode=login-wall' 2>&1)" ; CODE=$?
  check "login-wall mode exits non-zero" "1" "$CODE"
  contains "login-wall prints the signed-out wording" "$OUT" "Not logged in"
  OUT="$("$FAKE_CLAUDE" -p 'HIVE_FAKE: mode=quota-refusal')" ; CODE=$?
  check "quota-refusal mode exits non-zero" "1" "$CODE"
  contains "quota-refusal prints the CLI's limit wording" "$OUT" "You've hit your monthly limit."
  # The seams above are only real if the relay's OWN classifier reads them
  # that way — assert against bin/lib/pane-classifier.js, not a copied regex.
  # readiness: login wall vs ready chrome (fakeclaude shares claude's branch)
  check "classifier reads the login wall as needs-login" "needs-login" \
        "$(printf 'Not logged in — please run /login to authenticate fake-claude.\n' | node -e '
          const { classifyReadiness } = require(process.argv[1]);
          process.stdout.write(classifyReadiness(require("fs").readFileSync(0, "utf8"), "fakeclaude"));
        ' "$ROOT/bin/lib/pane-classifier.js")"
  check "classifier reads the ready chrome as ready" "ready" \
        "$(printf '✻ Welcome back to fake-claude (bypass permissions on)\n' | node -e '
          const { classifyReadiness } = require(process.argv[1]);
          process.stdout.write(classifyReadiness(require("fs").readFileSync(0, "utf8"), "fakeclaude"));
        ' "$ROOT/bin/lib/pane-classifier.js")"
  # headless quota: the relay's headlessQuotaExhaustion must book the
  # quota-refusal output as a quota hold, not a task failure. It receives the
  # LAST output line of the one-shot run, exactly as runHeadlessTask passes it.
  check "headless quota classifier books the refusal" "quota" \
        "$("$FAKE_CLAUDE" -p 'HIVE_FAKE: mode=quota-refusal' 2>&1 | node -e '
          const { headlessQuotaExhaustion } = require(process.argv[1]);
          const lines = require("fs").readFileSync(0, "utf8").split("\n").filter(Boolean);
          const q = headlessQuotaExhaustion(lines[lines.length - 1], "fakeclaude");
          process.stdout.write(q ? "quota" : "none");
        ' "$ROOT/bin/lib/pane-classifier.js")"
fi

# ── F3: the real relay completes a task and the hub holds nothing after ─────
if [ "$RIG_OK" = "1" ]; then
  echo ""
  echo "-- F3: real relay + fakeclaude backend completes a task against the fake hub --"
  # A one-task happy-path fixture: the assertion target is the LEASE
  # lifecycle, so nothing else may be in flight.
  cat > "$WORK/fixture-happy.json" <<'JSON'
{
  "schema": 1,
  "hub": {
    "contributor_id": "fake-contributor",
    "trust_tier": "contributor",
    "registration_token": "fake-registration-token",
    "protocol_version": "1.4"
  },
  "tasks": [
    {
      "task_id": "happy-1",
      "task_gen": 1,
      "kind": "issue",
      "repo": "hivecommons/example",
      "number": 1,
      "title": "happy path",
      "prompt": "This is a fake-hub fixture task. Do not read, create or modify any files. Reply with exactly this single line and nothing else: HIVE_VERDICT: no_work_needed — fakehub fixture"
    }
  ],
  "http": { "status": { "surface": "hub" } }
}
JSON
  if start_fakehub f3 "$WORK/fixture-happy.json"; then
    run_relay_fixture "$WORK/home-f3" f3
    if wait_state '.tasks[] | select(.task_id == "happy-1") | .state == "completed"'; then
      pass "the relay drove the task to completion"
      check "task outcome is recorded with its verdict" "no_work_needed" \
            "$(fake_state '.tasks[] | select(.task_id == "happy-1") | .outcome.verdict')"
      check "the hub holds no task for the contributor after completion" "0" \
            "$(fake_state '.leases.by_contributor["fake-contributor"] // [] | length')"
      check "the hub holds no lease at all after completion" "0" \
            "$(fake_state '.leases.by_task | length')"
      check "the relay accepted the assignment" "task_accepted" \
            "$(fake_state '.connections[0].frames_received | map(select(.frame.type == "task_accepted")) | first | .frame.type // "missing"')"
      # The relay re-advertises ready after a completion; with the fixture's
      # single task spent, the hub must have answered task_unavailable.
      if wait_state '.connections[0].frames_sent | map(select(.frame.type == "task_unavailable")) | length > 0' 30; then
        pass "the hub answered the post-completion ready with task_unavailable"
      else
        fail "the hub answered the post-completion ready with task_unavailable"
      fi
    else
      fail "relay completed the fixture task within 60s"
      echo "        ---- relay log tail ----"
      tail -n 20 "$RELAY_LOG" 2>/dev/null | sed 's/^/        relay| /'
      echo "        ---- hub output ----"
      tail -n 10 "$WORK/hub-f3.out" 2>/dev/null | sed 's/^/        hub  | /'
    fi
    [ -n "$RELAY_PID" ] && kill "$RELAY_PID" 2>/dev/null
    RELAY_PID=""
    stop_fakehub
  else
    fail "fake hub started (F3)"
  fi
fi

# ── F4: capability tokens are switchable ─────────────────────────────────────
if [ "$RIG_OK" = "1" ]; then
  echo ""
  echo "-- F4: server capabilities come from the fixture (the older-hive path) --"
  # Same hub, quota_hold_v1 switched off: a client tests the code path where
  # the relay must NOT send quota_hold frames. Asserted with a direct WS
  # probe reading auth_ok — the frame a client actually negotiates on.
  cat > "$WORK/fixture-older.json" <<'JSON'
{
  "schema": 1,
  "hub": {
    "contributor_id": "fake-contributor",
    "registration_token": "fake-registration-token",
    "server_capabilities": ["token_refresh"]
  },
  "tasks": [],
  "http": {}
}
JSON
  if start_fakehub f4 "$WORK/fixture-older.json"; then
    CAPS="$(node -e '
      const WebSocket = require("ws");
      const ws = new WebSocket(process.argv[1]);
      const timer = setTimeout(() => { console.error("probe timeout"); process.exit(1); }, 10000);
      ws.on("message", (data) => {
        const msg = JSON.parse(data.toString());
        if (msg.type === "auth_ok") {
          clearTimeout(timer);
          console.log((msg.server_capabilities || []).join(","));
          ws.close();
          process.exit(0);
        }
        if (msg.type === "auth_challenge") {
          ws.send(JSON.stringify({ type: "auth_response", registration_token: "fake-registration-token" }));
        }
      });
    ' "ws://127.0.0.1:$HUB_PORT/contribute")"
    check "switched-off capability is absent from auth_ok" "token_refresh" "$CAPS"
    stop_fakehub
  else
    fail "fake hub started (F4)"
  fi
  # And the default fixture advertises the full current set, including the
  # tokens the issue names.
  if start_fakehub f4b "$ROOT/bin/fakehub/fixture.example.json"; then
    # The advertised set is asserted over WS the same way as F4's probe.
    CAPS="$(node -e '
      const WebSocket = require("ws");
      const ws = new WebSocket(process.argv[1]);
      const timer = setTimeout(() => { console.error("probe timeout"); process.exit(1); }, 10000);
      ws.on("message", (data) => {
        const msg = JSON.parse(data.toString());
        if (msg.type === "auth_ok") {
          clearTimeout(timer);
          console.log((msg.server_capabilities || []).join(","));
          ws.close();
          process.exit(0);
        }
        if (msg.type === "auth_challenge") {
          ws.send(JSON.stringify({ type: "auth_response", registration_token: "fake-registration-token" }));
        }
      });
    ' "ws://127.0.0.1:$HUB_PORT/contribute")"
    contains "default fixture advertises quota_hold_v1" "$CAPS" "quota_hold_v1"
    contains "default fixture advertises repo_scope_v1" "$CAPS" "repo_scope_v1"
    check "default fixture advertises the protocol version" "1.4" \
          "$(node -e '
            const WebSocket = require("ws");
            const ws = new WebSocket(process.argv[1]);
            const timer = setTimeout(() => process.exit(1), 10000);
            ws.on("message", (data) => {
              const msg = JSON.parse(data.toString());
              if (msg.type === "auth_ok") { console.log(msg.protocol_version || ""); ws.close(); process.exit(0); }
              if (msg.type === "auth_challenge") ws.send(JSON.stringify({ type: "auth_response", registration_token: "fake-registration-token" }));
            });
          ' "ws://127.0.0.1:$HUB_PORT/contribute")"
    stop_fakehub
  else
    fail "fake hub started (F4b)"
  fi
fi

# ── F5: scripted faults ──────────────────────────────────────────────────────
if [ "$RIG_OK" = "1" ]; then
  echo ""
  echo "-- F5a: scripted revoke takes the lease back --"
  cat > "$WORK/fixture-revoke.json" <<'JSON'
{
  "schema": 1,
  "hub": {
    "contributor_id": "fake-contributor",
    "registration_token": "fake-registration-token"
  },
  "tasks": [
    {
      "task_id": "revoke-1",
      "task_gen": 1,
      "kind": "issue",
      "repo": "hivecommons/example",
      "number": 1,
      "title": "revoked task",
      "prompt": "HIVE_FAKE: mode=work work_ms=30000\nA long task the hub revokes mid-flight.",
      "faults": { "revoke_after_ms": 3000 }
    }
  ],
  "http": {}
}
JSON
  if start_fakehub f5a "$WORK/fixture-revoke.json"; then
    run_relay_fixture "$WORK/home-f5a" f5a
    if wait_state '.tasks[] | select(.task_id == "revoke-1") | .state == "revoked"'; then
      pass "the hub revoked the task as scripted"
      check "the revoked task's lease is released" "0" "$(fake_state '.leases.by_task | length')"
      contains "the relay logged the revoke" "$(cat "$WORK/relay-f5a.log" 2>/dev/null)" "Task revoked"
    else
      fail "the hub revoked the task within 60s"
      tail -n 15 "$WORK/relay-f5a.log" 2>/dev/null | sed 's/^/        relay| /'
    fi
    [ -n "$RELAY_PID" ] && kill "$RELAY_PID" 2>/dev/null
    RELAY_PID=""
    stop_fakehub
  else
    fail "fake hub started (F5a)"
  fi

  echo ""
  echo "-- F5b: scripted disconnect reclaims the lease --"
  cat > "$WORK/fixture-disconnect.json" <<'JSON'
{
  "schema": 1,
  "hub": {
    "contributor_id": "fake-contributor",
    "registration_token": "fake-registration-token"
  },
  "tasks": [
    {
      "task_id": "disconnect-1",
      "task_gen": 1,
      "kind": "issue",
      "repo": "hivecommons/example",
      "number": 1,
      "title": "disconnect task",
      "prompt": "HIVE_FAKE: mode=work work_ms=30000\nA long task the hub interrupts by dropping the socket.",
      "faults": { "disconnect_after_ms": 2000 }
    }
  ],
  "http": {}
}
JSON
  if start_fakehub f5b "$WORK/fixture-disconnect.json"; then
    run_relay_fixture "$WORK/home-f5b" f5b
    # The disconnect fault closes the socket mid-task; the hub must reclaim
    # the lease (state disconnected) even though no completion ever arrives.
    if wait_state '.tasks[] | select(.task_id == "disconnect-1") | .state == "disconnected"'; then
      pass "the hub dropped the connection as scripted"
      check "the disconnected task's lease is reclaimed" "0" "$(fake_state '.leases.by_task | length')"
      kill "$RELAY_PID" 2>/dev/null
      wait "$RELAY_PID" 2>/dev/null
      RELAY_PID=""
      # Use a fresh client: the relay resumes local work rather than asking
      # for a new assignment if it reconnects while still working.
      if node -e '
        const WebSocket = require("ws");
        const ws = new WebSocket(process.argv[1]);
        const send = (msg) => ws.send(JSON.stringify(msg));
        const deadline = setTimeout(() => process.exit(1), 10000);
        let completion;
        ws.on("message", (data) => {
          const msg = JSON.parse(data.toString());
          if (msg.type === "auth_challenge") send({ type: "auth_response", registration_token: "fake-registration-token" });
          if (msg.type === "auth_ok") send({ type: "ready" });
          if (msg.type === "task_assign" && msg.task_id === "disconnect-1") {
            // Hold the re-offered lease beyond its original fault delay.
            completion = setTimeout(() => {
              send({ type: "task_complete", task_id: msg.task_id, task_gen: msg.task_gen });
              ws.close();
            }, 3000);
          }
        });
        ws.on("close", () => { clearTimeout(completion); clearTimeout(deadline); });
      ' "ws://127.0.0.1:$HUB_PORT/contribute"; then
        check "the re-offered task completes without a second scripted disconnect" "completed" \
              "$(fake_state '.tasks[] | select(.task_id == "disconnect-1") | .state')"
      else
        fail "the fresh client received and completed the re-offered task"
      fi
    else
      fail "the hub disconnected and reclaimed the lease within 60s"
      tail -n 15 "$WORK/relay-f5b.log" 2>/dev/null | sed 's/^/        relay| /'
    fi
    [ -n "$RELAY_PID" ] && kill "$RELAY_PID" 2>/dev/null
    RELAY_PID=""
    stop_fakehub
  else
    fail "fake hub started (F5b)"
  fi

  echo ""
  echo "-- F5c: quota refusal reports task_failed, not completion --"
  cat > "$WORK/fixture-quota.json" <<'JSON'
{
  "schema": 1,
  "hub": {
    "contributor_id": "fake-contributor",
    "registration_token": "fake-registration-token"
  },
  "tasks": [
    {
      "task_id": "quota-1",
      "task_gen": 1,
      "kind": "issue",
      "repo": "hivecommons/example",
      "number": 1,
      "title": "quota refusal task",
      "prompt": "HIVE_FAKE: mode=quota-refusal\nThe fake AI tool refuses on quota."
    }
  ],
  "http": {}
}
JSON
  if start_fakehub f5c "$WORK/fixture-quota.json"; then
    run_relay_fixture "$WORK/home-f5c" f5c
    if wait_state '.tasks[] | select(.task_id == "quota-1") | .state == "failed"'; then
      pass "the quota refusal surfaced as a task failure on the wire"
      check "the failed task's lease is released" "0" "$(fake_state '.leases.by_task | length')"
      contains "the relay entered a quota hold" "$(cat "$WORK/relay-f5c.log" 2>/dev/null)" "quota"
    else
      fail "the quota refusal reached the hub as task_failed within 60s"
      tail -n 15 "$WORK/relay-f5c.log" 2>/dev/null | sed 's/^/        relay| /'
    fi
    [ -n "$RELAY_PID" ] && kill "$RELAY_PID" 2>/dev/null
    RELAY_PID=""
    stop_fakehub
  else
    fail "fake hub started (F5c)"
  fi

  echo ""
  echo "-- F5d: wrong registration token is refused --"
  cat > "$WORK/fixture-token.json" <<'JSON'
{
  "schema": 1,
  "hub": {
    "contributor_id": "fake-contributor",
    "registration_token": "the-right-token"
  },
  "tasks": [],
  "http": {}
}
JSON
  if start_fakehub f5d "$WORK/fixture-token.json"; then
    REPLY="$(node -e '
      const WebSocket = require("ws");
      const ws = new WebSocket(process.argv[1]);
      const timer = setTimeout(() => { console.log("timeout"); process.exit(0); }, 10000);
      ws.on("message", (data) => {
        const msg = JSON.parse(data.toString());
        if (msg.type === "auth_failed" || msg.type === "auth_ok") {
          clearTimeout(timer);
          console.log(msg.type);
          ws.close();
          process.exit(0);
        }
        if (msg.type === "auth_challenge") {
          ws.send(JSON.stringify({ type: "auth_response", registration_token: "the-wrong-token" }));
        }
      });
    ' "ws://127.0.0.1:$HUB_PORT/contribute")"
    check "a wrong token is answered with auth_failed" "auth_failed" "$REPLY"
    stop_fakehub
  else
    fail "fake hub started (F5d)"
  fi
fi

# ── F6: the no-work path ─────────────────────────────────────────────────────
if [ "$RIG_OK" = "1" ]; then
  echo ""
  echo "-- F6: an empty fixture answers a ready with task_unavailable --"
  cat > "$WORK/fixture-empty.json" <<'JSON'
{
  "schema": 1,
  "hub": {
    "contributor_id": "fake-contributor",
    "registration_token": "fake-registration-token"
  },
  "tasks": [],
  "http": {}
}
JSON
  if start_fakehub f6 "$WORK/fixture-empty.json"; then
    REPLY="$(node -e '
      const WebSocket = require("ws");
      const ws = new WebSocket(process.argv[1]);
      const timer = setTimeout(() => { console.log("timeout"); process.exit(0); }, 10000);
      ws.on("message", (data) => {
        const msg = JSON.parse(data.toString());
        if (msg.type === "task_unavailable" || msg.type === "task_assign") {
          clearTimeout(timer);
          console.log(msg.type + ":" + (msg.reason || ""));
          ws.close();
          process.exit(0);
        }
        if (msg.type === "auth_challenge") {
          ws.send(JSON.stringify({ type: "auth_response", registration_token: "fake-registration-token" }));
        }
        if (msg.type === "auth_ok") {
          ws.send(JSON.stringify({ type: "ready" }));
        }
      });
    ' "ws://127.0.0.1:$HUB_PORT/contribute")"
    check "an empty hub answers ready with task_unavailable" "task_unavailable:no_matching_work" "$REPLY"
    stop_fakehub
  else
    fail "fake hub started (F6)"
  fi
fi

echo ""
if [ "$PASS" -eq 0 ]; then
  # Zero checks run is never a pass, wherever the suite runs.
  echo "=== fake-hub fixture contract: no checks ran ($FAIL failed); failing ==="
  exit 1
fi
if [ "$FAIL" -eq 0 ]; then
  echo "=== fake-hub fixture contract: all $PASS checks passed ==="
  exit 0
fi
echo "=== fake-hub fixture contract: $FAIL failed, $PASS passed ==="
exit 1
