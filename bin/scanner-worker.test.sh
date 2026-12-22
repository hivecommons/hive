#!/bin/bash
# scanner-worker.test.sh - tests for the local scanner lane worker.
#
# Every case runs against a stub hive that serves the real routes the worker
# uses: GET /api/contribute/role-trust, GET /api/contribute/role-work and
# POST /api/contribute/role-work/{claim,renew,release}. The gate and the lane
# are read from JSON files the case rewrites, so a case can flip either one
# without restarting anything. No go toolchain is involved.
set -euo pipefail

TEST_DIR="$(cd "$(dirname "$0")" && pwd)"
WORKER="$TEST_DIR/scanner-worker.sh"
CLAIM="$TEST_DIR/reviewer-claim.sh"

tmp="$(mktemp -d)"
cleanup() {
  if [[ -n "${stub_pid:-}" ]]; then
    kill "$stub_pid" 2>/dev/null || true
    wait "$stub_pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT

export HIVE_SCANNER_CONFIG=/dev/null
export HIVE_SCANNER_POLL_SEC=1
export HIVE_SCANNER_CLAIM_TTL=1800
export HIVE_SCANNER_TOKEN=test-token
# The claim-mechanics cases below use generic lane rows without a `source`, so
# they opt into "every source". The channel-disjointness cases (11-13) clear
# this to exercise the real default, which is lane-only (`rework_author_owned`).
export HIVE_SCANNER_REST_SOURCES="*"
# `stop` tidies a tmux session by name; keep that away from any server the
# caller is running.
export TMUX_TMPDIR="$tmp/tmux"
mkdir -p "$TMUX_TMPDIR"

pass=0
fail=0
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s\n' "$1"; }

# ── stub hive ───────────────────────────────────────────────────────────────
mkdir -p "$tmp/stub"
gate_file="$tmp/gate.json"
lane_file="$tmp/lane.json"
requests="$tmp/requests.jsonl"
port_file="$tmp/port"
: >"$requests"

cat >"$tmp/stub/server.py" <<'PY'
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

port_file, requests_file, gate_file, lane_file = sys.argv[1:5]
claims = {}

def read_json(path, default):
    try:
        with open(path, encoding="utf-8") as fh:
            return json.load(fh)
    except Exception:
        return default

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def record(self, body):
        with open(requests_file, "a", encoding="utf-8") as fh:
            fh.write(json.dumps({"method": self.command, "path": self.path, "body": body}) + "\n")

    def send(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.record(None)
        if self.path.startswith("/api/contribute/role-trust"):
            self.send(200, read_json(gate_file, {"allowed": False, "reason": "no gate file"}))
        elif self.path.startswith("/api/contribute/role-work"):
            self.send(200, read_json(lane_file, {"total": 0, "items": []}))
        else:
            self.send(404, {"error": "not found"})

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b"{}"
        try:
            body = json.loads(raw or b"{}")
        except Exception:
            body = {}
        self.record(body)
        if self.path.startswith("/api/contribute/worker-presence"):
            self.send(200, {"ok": True})
            return
        action = self.path.rsplit("/", 1)[-1].split("?")[0]
        repo, number = body.get("repo", ""), int(body.get("number") or 0)
        key = "%s#%s" % (repo, number)
        # The hive composes the claim holder as login#instance, so the many
        # workers sharing one login serialize; the stub answers the same way.
        holder = "tester#" + body.get("instance", "")
        if action == "claim":
            current = claims.get(key)
            if current and current != holder:
                self.send(409, {"ok": False, "status": "held", "held_by": current,
                                "reason": "already claimed by " + current})
                return
            status = "renewed" if current else "claimed"
            claims[key] = holder
            self.send(200, {"ok": True, "status": status,
                            "claim": {"repo": repo, "number": number, "source": "issues",
                                      "holder": holder},
                            "claim_ttl_s": 1800})
            return
        if action == "renew":
            current = claims.get(key)
            if current is None:
                self.send(200, {"ok": False, "status": "not_held"})
                return
            if current != holder:
                self.send(409, {"ok": False, "status": "held", "held_by": current})
                return
            self.send(200, {"ok": True, "status": "renewed"})
            return
        if action == "release":
            current = claims.get(key)
            if current is None:
                self.send(200, {"ok": False, "status": "not_held"})
                return
            if current != holder:
                self.send(409, {"ok": False, "status": "held", "held_by": current})
                return
            del claims[key]
            self.send(200, {"ok": True, "status": "released"})
            return
        self.send(404, {"error": "no such action"})

server = HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY
python3 -I "$tmp/stub/server.py" "$port_file" "$requests" "$gate_file" "$lane_file" &
stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$port_file" ]] && break
  sleep 0.1
done
if [[ ! -s "$port_file" ]]; then
  echo "FAIL stub hive did not start" >&2
  exit 1
fi
export HIVE_URL="http://127.0.0.1:$(cat "$port_file")"

printf '{"allowed":true,"role":"scanner","github_username":"tester"}\n' >"$gate_file"

# ── agent stub ──────────────────────────────────────────────────────────────
stub_agent="$tmp/stub/agent.sh"
cat >"$stub_agent" <<'STUB'
#!/bin/bash
printf '%s\n' "$1" | sed -n 's/^Item: \(.*\)$/\1/p' >>"$INVOCATIONS"
if [[ -n "${STUB_OUTCOME:-}" ]]; then
  # Leave the structured outcome where the prompt says to.
  printf '%s\n' "$STUB_OUTCOME" >"$(printf '%s\n' "$1" | sed -n 's/^Outcome file: \(.*\)$/\1/p')"
fi
if [[ -n "${STUB_SLEEP:-}" ]]; then
  # Sleep as a child the stub can take down when the worker aborts the turn.
  sleep "$STUB_SLEEP" &
  trap 'kill $! 2>/dev/null; exit 143' TERM
  wait $!
fi
exit "${STUB_RC:-0}"
STUB
chmod +x "$stub_agent"
export HIVE_SCANNER_AGENT_CMD="$stub_agent"
export INVOCATIONS="$tmp/invocations.txt"
: >"$INVOCATIONS"

instance() {
  # One fresh instance state dir (and the shared ledger) per case.
  local name="$1"
  mkdir -p "$tmp/$name"
  printf '%s' "$tmp/$name/state"
}

lane() {
  cat >"$lane_file"
}

count_requests() {
  # count_requests <method> <regex matched against path and body>
  local method="$1" needle="$2"
  jq -r --arg m "$method" --arg n "$needle" \
    'select((.method == $m) and (((.path // "") + " " + ((.body // {})|tostring))|test($n))) | .method' \
    "$requests" 2>/dev/null | wc -l | tr -d ' '
}

reset_requests() { : >"$requests"; }

# ── 1. an item already claimed by the lane is skipped, the next one taken ───
state="$(instance case1)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":2,"items":[
  {"repo":"acme/widget","number":1,"claim_key":"k1","claimed_by":"someone-else"},
  {"repo":"acme/widget","number":2,"claim_key":"k2"}
]}
JSON
HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case1/ledger" \
  "$WORKER" run --once >"$tmp/case1/out.log" 2>&1
if [[ "$(cat "$INVOCATIONS")" == "acme/widget#2" ]]; then
  ok "a claimed top item is skipped and the next item is taken"
else
  bad "worker took '$(cat "$INVOCATIONS")', want acme/widget#2"
fi
if [[ "$(count_requests POST 'acme/widget.*1' )" == "0" ]]; then
  ok "the held item is never claimed"
else
  bad "the worker posted a claim for the held item"
fi
if [[ "$(grep -c 'held acme/widget#1' "$tmp/case1/state/logs/worker.log")" == "1" ]]; then
  ok "the held item is logged once"
else
  bad "the held item was not logged exactly once"
fi

# ── 2. a failed turn releases the claim (hive and local ledger) ─────────────
state="$(instance case2)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":5,"claim_key":"k5"}
]}
JSON
STUB_RC=1 HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case2/ledger" \
  "$WORKER" run --once >"$tmp/case2/out.log" 2>&1
if [[ "$(count_requests POST 'acme/widget.*5.*failed')" == "1" ]]; then
  ok "a failed turn releases the hive claim with outcome=failed"
else
  bad "the failed turn did not release the hive claim"
fi
if HIVE_SCANNER_LEDGER="$tmp/case2/ledger" "$CLAIM" list | grep -q 'acme_widget_5'; then
  bad "the failed turn left the local claim behind"
else
  ok "the failed turn releases the local claim"
fi
if grep -q 'releasing the claim' "$tmp/case2/state/logs/worker.log"; then
  ok "the failed turn says it is releasing the claim"
else
  bad "the failed turn did not report the release"
fi

# ── 3. a refused gate stops the worker without claiming anything ────────────
state="$(instance case3)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":7,"claim_key":"k7"}
]}
JSON
printf '{"allowed":false,"role":"scanner","reason":"no explicit contributor-setting grant for agent role \\"scanner\\""}\n' >"$gate_file"
HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case3/ledger" \
  "$WORKER" run --once >"$tmp/case3/out.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]]; then
  ok "a refused gate runs no agent turn"
else
  bad "a refused gate still ran the agent"
fi
if [[ "$(count_requests POST 'acme/widget')" == "0" ]]; then
  ok "a refused gate posts no claim"
else
  bad "a refused gate posted a claim"
fi
if grep -q 'no explicit contributor-setting grant' "$tmp/case3/state/logs/worker.log"; then
  ok "the refusal names the missing grant"
else
  bad "the refusal did not name the missing grant"
fi
printf '{"allowed":true,"role":"scanner"}\n' >"$gate_file"

# ── 4. the claim is renewed during a long turn ──────────────────────────────
state="$(instance case4)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":9,"claim_key":"k9"}
]}
JSON
STUB_SLEEP=3 HIVE_SCANNER_RENEW_SEC=1 \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case4/ledger" \
  "$WORKER" run --once >"$tmp/case4/out.log" 2>&1
renewals="$(count_requests POST 'renew')"
if (( renewals >= 2 )); then
  ok "a long turn renews its claim ($renewals renewals across a 3s turn)"
else
  bad "the long turn renewed its claim $renewals times, want at least 2"
fi
if [[ "$(count_requests POST 'acme/widget.*9.*completed')" == "1" ]]; then
  ok "the renewed claim is released with outcome=completed after the turn"
else
  bad "the renewed claim was not released as completed"
fi

# ── 5. priority: the lane order is taken, never a lower item first ──────────
state="$(instance case5)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":3,"items":[
  {"repo":"acme/widget","number":11,"claim_key":"k11"},
  {"repo":"acme/widget","number":12,"claim_key":"k12"},
  {"repo":"acme/widget","number":13,"claim_key":"k13"}
]}
JSON
HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case5/ledger" \
  "$WORKER" run --once >"$tmp/case5/out.log" 2>&1
first_claim="$(jq -r 'select(.method == "POST" and (.path|endswith("/claim"))) | .body.number' "$requests" | head -1)"
if [[ "$first_claim" == "11" && "$(cat "$INVOCATIONS")" == "acme/widget#11" ]]; then
  ok "the top item of the lane is claimed and worked, not a lower one"
else
  bad "first claim was #$first_claim, want #11"
fi

# A held top item moves to the next, still never skipping to a cheaper item
# further down.
state="$(instance case5b)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":3,"items":[
  {"repo":"acme/widget","number":21,"claim_key":"k21","claimed_by":"other"},
  {"repo":"acme/widget","number":22,"claim_key":"k22"},
  {"repo":"acme/widget","number":23,"claim_key":"k23"}
]}
JSON
HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case5b/ledger" \
  "$WORKER" run --once >"$tmp/case5b/out.log" 2>&1
if [[ "$(cat "$INVOCATIONS")" == "acme/widget#22" ]]; then
  ok "a held top item moves to the next item, not past it"
else
  bad "worker took '$(cat "$INVOCATIONS")', want acme/widget#22"
fi

# ── 6. an empty lane is measured: no claim, no agent, one clear line ────────
state="$(instance case6)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":0,"items":[]}
JSON
HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case6/ledger" \
  "$WORKER" run --once >"$tmp/case6/out.log" 2>&1
rc=$?
if [[ "$rc" == "0" && ! -s "$INVOCATIONS" && "$(count_requests POST 'acme/widget')" == "0" ]]; then
  ok "an empty lane exits 0 with no claim and no agent turn"
else
  bad "an empty lane behaved unexpectedly (rc=$rc)"
fi
if grep -q 'lane empty: 0 items offered' "$tmp/case6/state/logs/worker.log"; then
  ok "an empty lane is stated plainly in the log"
else
  bad "an empty lane was not reported"
fi

# ── 7. every item held: no claim, no turn, each hold logged once ────────────
state="$(instance case7)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":2,"items":[
  {"repo":"acme/widget","number":31,"claim_key":"k31","claimed_by":"worker-a"},
  {"repo":"acme/widget","number":32,"claim_key":"k32","claimed_by":"worker-b"}
]}
JSON
for _ in 1 2; do
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case7/ledger" \
    "$WORKER" run --once >"$tmp/case7/out.log" 2>&1
done
if [[ ! -s "$INVOCATIONS" && "$(count_requests POST 'acme/widget')" == "0" ]]; then
  ok "an all-held lane claims nothing and runs no turn across two polls"
else
  bad "an all-held lane claimed something"
fi
if [[ "$(grep -c 'held acme/widget#31' "$tmp/case7/state/logs/worker.log")" == "1" \
   && "$(grep -c 'held acme/widget#32' "$tmp/case7/state/logs/worker.log")" == "1" ]]; then
  ok "each held item is logged once across repeated polls"
else
  bad "held items were logged more than once"
fi
if [[ "$(grep -c 'none of the 2 offered item(s) are claimable: 2 held' "$tmp/case7/state/logs/worker.log")" == "1" ]]; then
  ok "an all-held lane reports the summary once, not every poll"
else
  bad "the all-held summary was repeated or missing"
fi

# ── 8. two instances sharing one identity cannot take the same item ─────────
mkdir -p "$tmp/case8a" "$tmp/case8b"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":41,"claim_key":"k41"}
]}
JSON
STUB_SLEEP=1 HIVE_SCANNER_WORKER_STATE="$tmp/case8a/state" HIVE_SCANNER_LEDGER="$tmp/case8/ledger" \
  "$WORKER" run --once >"$tmp/case8a/out.log" 2>&1 &
a=$!
STUB_SLEEP=1 HIVE_SCANNER_WORKER_STATE="$tmp/case8b/state" HIVE_SCANNER_LEDGER="$tmp/case8/ledger" \
  "$WORKER" run --once >"$tmp/case8b/out.log" 2>&1 &
b=$!
wait "$a" "$b" || true
invocations="$(wc -l <"$INVOCATIONS" | tr -d ' ')"
if [[ "$invocations" == "1" ]]; then
  ok "two instances on one identity work the item exactly once"
else
  bad "two instances invoked the agent $invocations times, want 1"
fi

# ── 9. stop during a turn aborts it, kills the renewer, releases the claim ──
state="$(instance case9)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":51,"claim_key":"k51"}
]}
JSON
STUB_SLEEP=60 HIVE_SCANNER_RENEW_SEC=1 \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case9/ledger" \
  "$WORKER" run >"$tmp/case9/out.log" 2>&1 &
worker9=$!
# Wait until the turn is under way and the claim has been renewed at least
# once, so the stop lands mid-turn with a live renewer.
for _ in $(seq 1 100); do
  (( $(count_requests POST 'renew') >= 1 )) && [[ -s "$state/agent.pid" && -s "$state/renewer.pid" ]] && break
  sleep 0.1
done
agent9="$(cat "$state/agent.pid" 2>/dev/null || true)"
renewer9="$(cat "$state/renewer.pid" 2>/dev/null || true)"
HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case9/ledger" \
  "$WORKER" stop >"$tmp/case9/stop.log" 2>&1 || true
rc9=0
wait "$worker9" 2>/dev/null || rc9=$?
if [[ "$rc9" == "143" ]]; then
  ok "stop during a turn ends the worker through its TERM handler (rc=143)"
else
  bad "stop during a turn ended the worker with rc=$rc9, want 143"
fi
if [[ -n "$agent9" ]] && ! kill -0 "$agent9" 2>/dev/null; then
  ok "stop during a turn aborts the agent child"
else
  bad "the agent child (pid '${agent9:-none}') survived stop"
fi
if [[ -n "$renewer9" ]] && ! kill -0 "$renewer9" 2>/dev/null; then
  ok "stop during a turn ends the renewer"
else
  bad "the renewer (pid '${renewer9:-none}') survived stop"
fi
if [[ "$(count_requests POST 'acme/widget.*51.*abandoned')" == "1" ]]; then
  ok "stop during a turn releases the hive claim with outcome=abandoned"
else
  bad "stop during a turn did not release the hive claim"
fi
if HIVE_SCANNER_LEDGER="$tmp/case9/ledger" "$CLAIM" list | grep -q 'acme_widget_51'; then
  bad "stop during a turn left the local claim behind"
else
  ok "stop during a turn releases the local claim"
fi
# With RENEW_SEC=1 a surviving renewer would post at least twice in this window.
renewals_at_stop="$(count_requests POST 'renew')"
sleep 2.5
renewals_after="$(count_requests POST 'renew')"
if [[ "$renewals_after" == "$renewals_at_stop" ]]; then
  ok "no renew request arrives after stop ($renewals_at_stop before, $renewals_after after a 2.5s window)"
else
  bad "the claim kept being renewed after stop ($renewals_at_stop before, $renewals_after after)"
fi
if grep -q 'stopping during the turn for acme/widget#51' "$state/logs/worker.log"; then
  ok "stop during a turn is logged as an aborted turn"
else
  bad "the aborted turn was not logged"
fi

# ── 10. two workers on two machines take two different items ────────────────
# Separate state dirs AND separate ledgers: two machines, so nothing local
# can arbitrate and only the hub's instance-keyed claim (login#instance) can
# keep the two workers off the same issue. The stub's single thread
# serializes the two claim POSTs, so exactly one worker wins #31; the other
# reads the 409, logs the item as held by the winner, and takes #32.
race_agent="$tmp/race-agent.sh"
cat >"$race_agent" <<'STUB'
#!/bin/bash
# Wait until the stub hub has recorded two claim POSTs (both workers have
# been through the claim endpoint), so both turns are open at once and
# neither winner has released yet.
for _ in $(seq 1 100); do
  n="$(grep -c 'role-work/claim' "$REQUESTS_FILE" 2>/dev/null || true)"
  [ "${n:-0}" -ge 2 ] && break
  sleep 0.1
done
printf '%s\n' "$1" | sed -n 's/^Item: \(.*\)$/\1/p' >>"$INVOCATIONS"
STUB
chmod +x "$race_agent"
export REQUESTS_FILE="$requests"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":2,"items":[
  {"repo":"acme/widget","number":31,"claim_key":"k31"},
  {"repo":"acme/widget","number":32,"claim_key":"k32"}
]}
JSON
mkdir -p "$tmp/race-a" "$tmp/race-b"
HIVE_SCANNER_WORKER_STATE="$tmp/race-a/state" HIVE_SCANNER_LEDGER="$tmp/race-a/ledger" \
  HIVE_SCANNER_WORKER_ID=sw-a HIVE_SCANNER_AGENT_CMD="$race_agent" \
  "$WORKER" run --once >"$tmp/race-a/out.log" 2>&1 &
race_a=$!
HIVE_SCANNER_WORKER_STATE="$tmp/race-b/state" HIVE_SCANNER_LEDGER="$tmp/race-b/ledger" \
  HIVE_SCANNER_WORKER_ID=sw-b HIVE_SCANNER_AGENT_CMD="$race_agent" \
  "$WORKER" run --once >"$tmp/race-b/out.log" 2>&1 &
race_b=$!
wait "$race_a" "$race_b"
took_31="$(grep -cx 'acme/widget#31' "$INVOCATIONS" 2>/dev/null || true)"
took_32="$(grep -cx 'acme/widget#32' "$INVOCATIONS" 2>/dev/null || true)"
if [[ "$took_31" == "1" && "$took_32" == "1" ]]; then
  ok "two scanner workers on two machines take two different items"
else
  bad "scanner race: #31 taken ${took_31:-0} time(s), #32 ${took_32:-0}; want 1 each"
fi
if grep -q 'held acme/widget#31' "$tmp/race-a/state/logs/worker.log" 2>/dev/null \
  || grep -q 'held acme/widget#31' "$tmp/race-b/state/logs/worker.log" 2>/dev/null; then
  ok "the claim-race loser is told the item is held and takes the next one"
else
  bad "no worker saw the 409 on the contested item"
fi
if grep -q 'instance' "$requests" 2>/dev/null; then
  ok "scanner claims carry the worker instance (login#instance holders)"
else
  bad "scanner claims do not name the worker instance"
fi

# The lease heartbeat: an explicit RENEW_SEC slower than a third of the hub's
# claim_ttl_s is clamped to that third, a faster one is kept, and without a
# hub claim the configured value stands.
hb_json='{"claim_ttl_s":60}'
hb_slow="$(bash -c 'source "$1"; lane_claims_heartbeat_sec 600 1 1 "$2"' _ "$TEST_DIR/lib/lane-claims.sh" "$hb_json")"
hb_fast="$(bash -c 'source "$1"; lane_claims_heartbeat_sec 5 1 1 "$2"' _ "$TEST_DIR/lib/lane-claims.sh" "$hb_json")"
hb_local="$(bash -c 'source "$1"; lane_claims_heartbeat_sec 600 1 0 "$2"' _ "$TEST_DIR/lib/lane-claims.sh" "$hb_json")"
if [[ "$hb_slow" == "20" && "$hb_fast" == "5" && "$hb_local" == "600" ]]; then
  ok "an explicit renew interval never beats the hub lease slower than a third of claim_ttl_s"
else
  bad "heartbeat clamp: slow=$hb_slow fast=$hb_fast local=$hb_local, want 20 5 600"
fi

# ── 11. channel disjointness: lane-only rework is taken, issues are not ─────
state="$(instance case11)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":2,"offerable_total":2,"items":[
  {"repo":"acme/widget","number":61,"claim_key":"k61","source":"issue_lane"},
  {"repo":"acme/widget","number":62,"claim_key":"k62","source":"rework_author_owned","stage":"stage/072-returned-to-contributor"}
]}
JSON
env -u HIVE_SCANNER_REST_SOURCES \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case11/ledger" \
  "$WORKER" run --once >"$tmp/case11/out.log" 2>&1
if [[ "$(cat "$INVOCATIONS")" == "acme/widget#62" ]]; then
  ok "the REST poll claims lane-only rework and leaves issue_lane to the websocket"
else
  bad "worker took '$(cat "$INVOCATIONS")', want acme/widget#62 (rework only)"
fi
if [[ "$(count_requests POST 'acme/widget.*61' )" == "0" ]]; then
  ok "an issue_lane row is never claimed by the REST poll (websocket path unchanged)"
else
  bad "the REST poll claimed an issue_lane row the websocket owns"
fi
if grep -q 'source' "$tmp/case11/state/logs/worker.log"; then
  ok "the claim log names the lane source it took"
else
  bad "the claim log does not name the lane source"
fi

# ── 12. a withheld row is never claimed ─────────────────────────────────────
state="$(instance case12)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":2,"offerable_total":1,"items":[
  {"repo":"acme/widget","number":63,"claim_key":"k63","source":"rework_author_owned"}
],"withheld":[
  {"repo":"acme/widget","number":64,"reason":"operator_hold","short":"operator hold"}
]}
JSON
env -u HIVE_SCANNER_REST_SOURCES \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case12/ledger" \
  "$WORKER" run --once >"$tmp/case12/out.log" 2>&1
if [[ "$(cat "$INVOCATIONS")" == "acme/widget#63" && "$(count_requests POST 'acme/widget.*64')" == "0" ]]; then
  ok "a withheld row is not claimed while the offerable rework row is"
else
  bad "the worker touched a withheld row or missed the offerable one"
fi

# ── 13. an all-issue lane is the websocket's: this poll claims nothing ──────
state="$(instance case13)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"offerable_total":1,"items":[
  {"repo":"acme/widget","number":65,"claim_key":"k65","source":"issue_lane"}
]}
JSON
env -u HIVE_SCANNER_REST_SOURCES \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case13/ledger" \
  "$WORKER" run --once >"$tmp/case13/out.log" 2>&1
if [[ ! -s "$INVOCATIONS" && "$(count_requests POST 'acme/widget')" == "0" ]]; then
  ok "a lane of only websocket-served sources is left untouched by the REST poll"
else
  bad "the REST poll claimed websocket-served issue work"
fi
if grep -q 'none in the REST-only sources' "$tmp/case13/state/logs/worker.log"; then
  ok "the log names the two channels' split instead of calling the lane empty"
else
  bad "the REST-only split was not reported"
fi

# ── 14. presence registers an IDLE scanner (zero rows was the bug) ──────────
state="$(instance case14)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":0,"items":[]}
JSON
env -u HIVE_SCANNER_REST_SOURCES \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case14/ledger" \
  "$WORKER" run --once >"$tmp/case14/out.log" 2>&1
presence_posts="$(count_requests POST 'worker-presence')"
if (( presence_posts >= 1 )); then
  ok "an idle scanner registers presence ($presence_posts heartbeat(s))"
else
  bad "an idle scanner sent no presence heartbeat"
fi
if jq -e 'select(.method == "POST" and (.path|contains("worker-presence")))
          | .body | select(.role == "scanner" and (.instance|startswith("scanner-")))' \
    "$requests" >/dev/null 2>&1; then
  ok "the heartbeat names role=scanner and this worker's instance"
else
  bad "the presence heartbeat has the wrong role or instance"
fi

# ── 15. a turn that ends without pushing releases the claim ─────────────────
state="$(instance case15)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":66,"claim_key":"k66","source":"rework_author_owned"}
]}
JSON
env -u HIVE_SCANNER_REST_SOURCES \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case15/ledger" \
  "$WORKER" run --once >"$tmp/case15/out.log" 2>&1
if [[ "$(count_requests POST 'acme/widget.*66.*completed')" == "1" ]]; then
  ok "a turn that ends without pushing releases the hub claim immediately"
else
  bad "the no-push turn did not release the hub claim"
fi
if HIVE_SCANNER_LEDGER="$tmp/case15/ledger" "$CLAIM" list | grep -q 'acme_widget_66'; then
  bad "the no-push turn left the local claim behind"
else
  ok "the no-push turn releases the local claim too"
fi
if jq -e 'select(.method == "POST" and (.path|contains("worker-presence")))
          | .body | select((.items|length) == 0)' "$requests" >/dev/null 2>&1; then
  ok "the worker's final heartbeat clears its active item"
else
  bad "the worker never sent an idle heartbeat after the turn"
fi

# ── 16. a superseded pull request is reported, not released as a no-op ──────
# hivecommons/hive#25979: the agent found the change already merged through
# another pull request. It may not close anything, so it names that pull
# request and the worker hands the hive a structured outcome to verify.
state="$(instance case16)"
: >"$INVOCATIONS"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":70,"claim_key":"k70","source":"rework_author_owned"}
]}
JSON
STUB_OUTCOME="superseded acme/widget#71 merged yesterday" \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case16/ledger" \
  "$WORKER" run --once >"$tmp/case16/out.log" 2>&1
if jq -e 'select(.method == "POST" and (.path|endswith("/release")))
          | .body | select(.number == 70 and .outcome == "superseded" and .superseded_by == "acme/widget#71" and (has("reason")|not))' \
    "$requests" >/dev/null 2>&1; then
  ok "a superseded turn releases with outcome=superseded and the pull request it named"
else
  bad "the superseded turn did not release with the structured outcome"
fi
if grep -q 'finished acme/widget#70 (outcome=superseded: acme/widget#71)' "$tmp/case16/state/logs/worker.log"; then
  ok "the worker log names the superseding pull request"
else
  bad "the worker log does not name the superseding pull request"
fi
if [[ ! -e "$tmp/case16/state/turn-outcome" ]]; then
  ok "the outcome file is consumed"
else
  bad "the outcome file was left behind for the next turn"
fi

# ── 17. no_work_needed carries its reason; junk is an ordinary completion ───
state="$(instance case17)"
reset_requests
STUB_OUTCOME="no_work_needed checks are green on this head" \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case17/ledger" \
  "$WORKER" run --once >"$tmp/case17/out.log" 2>&1
if jq -e 'select(.method == "POST" and (.path|endswith("/release")))
          | .body | select(.outcome == "no_work_needed" and .reason == "checks are green on this head" and (has("superseded_by")|not))' \
    "$requests" >/dev/null 2>&1; then
  ok "a no_work_needed turn releases with its reason"
else
  bad "the no_work_needed turn did not release with its reason"
fi
for junk in "superseded" "closed it myself #71"; do
  reset_requests
  STUB_OUTCOME="$junk" \
    HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case17/ledger" \
    "$WORKER" run --once >"$tmp/case17/out.log" 2>&1
  if jq -e 'select(.method == "POST" and (.path|endswith("/release")))
            | .body | select(.outcome == "completed" and (has("superseded_by")|not) and (has("reason")|not))' \
      "$requests" >/dev/null 2>&1; then
    ok "an outcome the hive cannot check ('$junk') is an ordinary completed release"
  else
    bad "the outcome line '$junk' was not released as completed"
  fi
done
# A stale outcome from an earlier turn must not be replayed on the next one.
reset_requests
mkdir -p "$state"
printf 'superseded acme/widget#71\n' >"$state/turn-outcome"
HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case17/ledger" \
  "$WORKER" run --once >"$tmp/case17/out.log" 2>&1
if [[ "$(count_requests POST 'acme/widget.*70.*completed')" == "1" ]]; then
  ok "a stale outcome file is cleared before the turn"
else
  bad "a stale outcome file was replayed as this turn's outcome"
fi

# ── 18. a turn that may not push says so, and the release carries it ────────
# hivecommons/hive#25999: the single word `not_writable` in the outcome file
# becomes the release's reason (the outcome stays completed), so the hive
# stops offering the head to workers that cannot act on it.
state="$(instance case18)"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":67,"claim_key":"k67","source":"rework_author_owned"}
]}
JSON
STUB_OUTCOME="not_writable" \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case18/ledger" \
  "$WORKER" run --once >"$tmp/case18/out.log" 2>&1
if jq -e 'select(.method == "POST" and (.path|endswith("/release")))
          | .body | select(.number == 67 and .outcome == "completed" and .reason == "not_writable" and (has("superseded_by")|not))' \
  "$requests" >/dev/null 2>&1; then
  ok "a turn that may not push releases with reason not_writable"
else
  bad "the not-writable turn did not release with reason not_writable"
fi
if [[ ! -e "$state/turn-outcome" ]]; then
  ok "the turn's outcome file is removed once it is read"
else
  bad "the turn's outcome file was left behind for the next turn"
fi

# ── 19. a stale outcome file never speaks for a later turn ───────────────────
state="$(instance case19)"
mkdir -p "$state"
printf 'not_writable\n' >"$state/turn-outcome"
reset_requests
lane <<'JSON'
{"role":"scanner","lane":"issues","total":1,"items":[
  {"repo":"acme/widget","number":68,"claim_key":"k68","source":"rework_author_owned"}
]}
JSON
env -u HIVE_SCANNER_REST_SOURCES \
  HIVE_SCANNER_WORKER_STATE="$state" HIVE_SCANNER_LEDGER="$tmp/case19/ledger" \
  "$WORKER" run --once >"$tmp/case19/out.log" 2>&1
if [[ "$(count_requests POST 'acme/widget.*68.*completed')" == "1" && "$(count_requests POST 'acme/widget.*68.*not_writable')" == "0" ]]; then
  ok "an outcome file left by an earlier turn is not sent as this turn's reason"
else
  bad "a stale outcome file leaked into this turn's release"
fi

printf '\n%d passed, %d failed\n' "$pass" "$fail"
[[ "$fail" == "0" ]]
