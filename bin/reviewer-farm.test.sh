#!/bin/bash
# reviewer-farm.test.sh — tests for the local reviewer farm and its trust gate.
#
# Most cases use local JSON files for the gate and queue so they run without a
# hive. One case starts a stub HTTP server and exercises the real auth_curl
# path, including loading the token from a file, so a worker that never loads
# its token cannot pass.
set -euo pipefail

TEST_DIR="$(cd "$(dirname "$0")" && pwd)"
FARM="$TEST_DIR/reviewer-farm.sh"
CLAIM="$TEST_DIR/reviewer-claim.sh"

tmp="$(mktemp -d)"
cleanup() {
  if [[ -n "${stub_pid:-}" ]]; then
    kill "$stub_pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT
export HIVE_REVIEWER_FARM_CONFIG=/dev/null
export HIVE_REVIEWER_FARM_STATE="$tmp/state"
export HIVE_REVIEWER_FARM_POLL_SEC=1
export HIVE_REVIEWER_FARM_CLAIM_TTL=1800
export HIVE_REVIEWER_TOKEN=test-token

pass=0
fail=0
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s\n' "$1"; }

# ── 1. claim is atomic: exactly one of N concurrent claims wins ─────────────
mkdir -p "$tmp/claims-race"
: >"$tmp/claims-race/wins"
for i in $(seq 1 10); do
  ( "$CLAIM" claim "acme/widget" 7 "worker-$i" >/dev/null 2>&1 && echo win >>"$tmp/claims-race/wins" ) &
done
wait
wins="$(wc -l <"$tmp/claims-race/wins" | tr -d ' ')"
if [[ "$wins" == "1" ]]; then ok "exactly one concurrent claim wins"; else bad "concurrent claims: got $wins winners, want 1"; fi
rm -rf "$tmp/state/claims"
mkdir -p "$tmp/state/claims"

# ── 2. prune cannot delete a live claim in the mkdir/write window ──────────
live_dir="$tmp/state/claims/acme_widget_11"
mkdir -p "$live_dir" # deliberately no claim file yet
if "$CLAIM" prune 1800 && [[ -d "$live_dir" ]]; then
  ok "prune keeps a fresh claim directory with no claim file yet"
else
  bad "prune deleted a fresh claim directory"
fi
stale_dir="$tmp/state/claims/acme_widget_12"
mkdir -p "$stale_dir"
touch -t 202001010000 "$stale_dir"
if "$CLAIM" prune 60 && [[ ! -d "$stale_dir" ]]; then
  ok "prune removes a stale claim"
else
  bad "prune kept a stale claim"
fi
rm -rf "$tmp/state/claims"
mkdir -p "$tmp/state/claims"

# ── helpers for worker tests ────────────────────────────────────────────────
stub_agent="$tmp/stub-agent.sh"
cat >"$stub_agent" <<'STUB'
#!/bin/bash
echo INVOKED >>"$INVOCATIONS"
STUB
chmod +x "$stub_agent"
export HIVE_REVIEWER_FARM_AGENT_CMD="$stub_agent"
export INVOCATIONS="$tmp/invocations.txt"
: >"$INVOCATIONS"

queue_unreviewed="$tmp/queue-unreviewed.json"
cat >"$queue_unreviewed" <<'JSON'
{"items":[
  {"position":1,"repo":"acme/widget","number":7,"head_sha":"abc123","reviewed":false},
  {"position":2,"repo":"acme/widget","number":8,"head_sha":"def456","reviewed":true}
]}
JSON
export HIVE_REVIEWER_FARM_QUEUE_FILE="$queue_unreviewed"

gate_allow="$tmp/gate-allow.json"
printf '{"allowed":true,"role":"reviewer"}\n' >"$gate_allow"
export HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow"

# ── 3. N workers cannot review one PR twice ────────────────────────────────
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
"$FARM" worker 1 --once >"$tmp/w1.log" 2>&1 &
p1=$!
"$FARM" worker 2 --once >"$tmp/w2.log" 2>&1 &
p2=$!
wait "$p1" "$p2"
invocations="$(wc -l <"$INVOCATIONS" | tr -d ' ')"
if [[ "$invocations" == "1" ]]; then ok "two workers review one unreviewed PR exactly once"; else bad "workers invoked the agent $invocations times, want 1"; fi
if "$CLAIM" list | grep -q 'acme_widget_7'; then ok "the claim names the unreviewed queue row"; else bad "wrong PR was claimed"; fi
if "$CLAIM" list | grep -q 'acme_widget_8'; then bad "an already-reviewed PR was claimed"; else ok "the already-reviewed row was never claimed"; fi

# ── 4. an already-reviewed PR is skipped ───────────────────────────────────
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
cat >"$tmp/queue-reviewed.json" <<'JSON'
{"items":[{"position":1,"repo":"acme/widget","number":8,"head_sha":"def456","reviewed":true}]}
JSON
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-reviewed.json" "$FARM" worker 3 --once >"$tmp/w3.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]]; then ok "a PR with a current verdict is skipped"; else bad "reviewed PR was claimed and reviewed"; fi
if grep -q 'found no reviewable PRs' "$tmp/w3.log"; then ok "worker reports an empty reviewable set"; else bad "worker did not report an empty reviewable set"; fi

# ── 5. a PR with a pending swarm dispatch is skipped ───────────────────────
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
cat >"$tmp/queue-dispatched.json" <<'JSON'
{"items":[{"position":1,"repo":"acme/widget","number":10,"head_sha":"aaa111","reviewed":false,"pending_since":"2026-12-17T00:00:00Z","redispatch_count":1}]}
JSON
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-dispatched.json" "$FARM" worker 5 --once >"$tmp/w5.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]]; then ok "a dispatched, unreviewed PR is skipped"; else bad "dispatched PR was claimed and reviewed"; fi

# ── 6. a worker that finds no queue exits cleanly ──────────────────────────
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
printf '{"items":[]}\n' >"$tmp/queue-empty.json"
set +e
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-empty.json" "$FARM" worker 4 --once >"$tmp/w4.log" 2>&1
rc=$?
set -e
if [[ "$rc" == "0" ]]; then ok "worker with no queue exits 0"; else bad "worker with no queue exited $rc, want 0"; fi

# ── 7. the real auth_curl path: worker loads a token from a 0600 file ──────
# A stub HTTP server serves the gate and the queue, and records the
# Authorization header. No GATE_FILE/QUEUE_FILE override is set here, so a
# worker that never calls load_token fails under set -u.
port_file="$tmp/port"
auth_file="$tmp/auth.txt"
cat >"$tmp/stub-server.py" <<'PY'
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

port_file, auth_file = sys.argv[1], sys.argv[2]

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        with open(auth_file, "a", encoding="utf-8") as fh:
            fh.write(self.headers.get("Authorization", "") + "\n")
        if self.path.startswith("/api/contribute/role-trust"):
            body = {"allowed": True, "role": "reviewer"}
        elif self.path.startswith("/api/contribute/review-queue"):
            body = {"items": [
                {"position": 1, "repo": "acme/widget", "number": 9,
                 "head_sha": "abc", "reviewed": False},
            ]}
        else:
            self.send_response(404)
            self.end_headers()
            return
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

server = HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY
rm -f "$port_file" "$auth_file"
python3 -I "$tmp/stub-server.py" "$port_file" "$auth_file" &
stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$port_file" ]] && break
  sleep 0.1
done
if [[ ! -s "$port_file" ]]; then
  bad "stub server did not start"
else
  port="$(cat "$port_file")"
  token_file="$tmp/token"
  printf 'file-token\n' >"$token_file"
  chmod 600 "$token_file"
  : >"$INVOCATIONS"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  set +e
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    HIVE_REVIEWER_TOKEN_FILE="$token_file" \
    HIVE_REVIEWER_TOKEN= \
    HIVE_URL="http://127.0.0.1:$port" \
    "$FARM" worker 6 --once >"$tmp/w6.log" 2>&1
  rc=$?
  set -e
  kill "$stub_pid" 2>/dev/null || true
  wait "$stub_pid" 2>/dev/null || true
  stub_pid=""
  if [[ "$rc" == "0" ]]; then ok "worker succeeds against a real HTTP gate and queue"; else bad "worker exited $rc against a real HTTP server"; fi
  if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then ok "real-HTTP worker ran the reviewer agent once"; else bad "real-HTTP worker did not run the agent"; fi
  if grep -q '^Bearer file-token$' "$auth_file"; then ok "worker loaded the token from the 0600 file"; else bad "worker did not present the file token"; fi
fi

# ── 8. untrusted identity is refused before any worker starts ──────────────
gate_deny="$tmp/gate-deny.json"
cat >"$gate_deny" <<'JSON'
{"allowed":false,"role":"reviewer","reason":"no explicit contributor-setting grant for agent role \"reviewer\""}
JSON
set +e
HIVE_REVIEWER_FARM_GATE_FILE="$gate_deny" "$FARM" gate --role reviewer >"$tmp/gate.out" 2>"$tmp/gate.err"
rc=$?
set -e
if [[ "$rc" != "0" ]]; then ok "gate refuses an ungranted identity"; else bad "gate admitted an ungranted identity"; fi
if grep -q 'no explicit contributor-setting grant' "$tmp/gate.err"; then ok "refusal names the missing grant"; else bad "refusal did not name the missing grant"; fi

# start must refuse before invoking tmux.
mkdir -p "$tmp/fakebin"
cat >"$tmp/fakebin/tmux" <<'FAKE'
#!/bin/bash
printf '%s\n' "$*" >>"$TMUX_LOG"
if [[ "${1:-}" == "has-session" ]]; then
  exit "${FAKE_HAS_SESSION_RC:-1}"
fi
if [[ "${1:-}" == "list-sessions" ]]; then
  for s in ${FAKE_SESSIONS:-}; do printf '%s\n' "$s"; done
  exit 0
fi
exit 0
FAKE
chmod +x "$tmp/fakebin/tmux"
: >"$tmp/tmux.log"
set +e
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_deny" "$FARM" start --workers 2 >"$tmp/start.out" 2>"$tmp/start.err"
rc=$?
set -e
if [[ "$rc" != "0" ]]; then ok "start refuses an untrusted identity"; else bad "start admitted an untrusted identity"; fi
if [[ ! -s "$tmp/tmux.log" ]]; then ok "start created no worker session when refused"; else bad "start invoked tmux despite refusal"; fi

# ── 9. an allowed identity starts the requested number of workers ──────────
: >"$tmp/tmux.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 3 >"$tmp/start-ok.out" 2>&1
started="$(grep -c 'new-session' "$tmp/tmux.log" || true)"
if [[ "$started" == "3" ]]; then ok "allowed identity starts exactly N workers"; else bad "started $started workers, want 3"; fi

# ── 10. stop is durable and authoritative across restarts ──────────────────
stop_state="$tmp/stopstate"
: >"$tmp/tmux-stop.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-stop.log" \
  FAKE_HAS_SESSION_RC=0 FAKE_SESSIONS="reviewer-farm-1 reviewer-farm-9" \
  HIVE_REVIEWER_FARM_STATE="$stop_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" stop >"$tmp/stop.out" 2>&1
if grep -q 'kill-session -t reviewer-farm-1' "$tmp/tmux-stop.log" && grep -q 'kill-session -t reviewer-farm-9' "$tmp/tmux-stop.log"; then
  ok "stop kills every discovered worker, including an orphan"
else
  bad "stop did not kill every discovered worker"
fi
if [[ -f "$stop_state/stopped" ]]; then ok "stop writes a durable stopped marker"; else bad "stop did not write a stopped marker"; fi

: >"$tmp/tmux-restart.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-restart.log" \
  HIVE_REVIEWER_FARM_STATE="$stop_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 2 >"$tmp/restart.out" 2>&1
if [[ ! -s "$tmp/tmux-restart.log" ]]; then ok "start honours the stopped marker"; else bad "start ignored the stopped marker"; fi
if grep -q 'start --force' "$tmp/restart.out"; then ok "start tells the operator how to resume"; else bad "start did not explain how to resume"; fi

: >"$tmp/tmux-force.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-force.log" \
  HIVE_REVIEWER_FARM_STATE="$stop_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --force --workers 2 >"$tmp/force.out" 2>&1
forced="$(grep -c 'new-session' "$tmp/tmux-force.log" || true)"
if [[ "$forced" == "2" ]]; then ok "start --force resumes a stopped farm"; else bad "start --force started $forced workers, want 2"; fi

printf '\n%d passed, %d failed\n' "$pass" "$fail"
[[ "$fail" == "0" ]]
