#!/bin/bash
# clanker-run.test.sh - tests for the multi-role local Clanker launcher.
#
# The launcher must start several role groups at once, give each instance its
# own identity, refuse to double-start a live instance by reading the entry
# point's OWN pid record, and stop the same set. tmux is not available in CI,
# so HIVE_CLANKER_NO_TMUX is the documented seam and the fake entry points
# write the same pid records the real relay and farm write.
set -euo pipefail

TEST_DIR="$(cd "$(dirname "$0")" && pwd)"
LAUNCHER="$TEST_DIR/clanker-run.sh"

tmp="$(mktemp -d)"
pids=()
cleanup() {
  for pid in "${pids[@]:-}"; do
    [[ -n "$pid" ]] && kill "$pid" 2>/dev/null || true
  done
  rm -rf "$tmp"
}
trap cleanup EXIT

export HIVE_CLANKER_CONFIG_DIR="$tmp/config"
export HIVE_CLANKER_STATE="$tmp/state"
export HIVE_REVIEWER_FARM_STATE="$tmp/farm-state"
export HIVE_CLANKER_NO_TMUX=1
mkdir -p "$HIVE_CLANKER_CONFIG_DIR" "$HIVE_CLANKER_STATE" "$HIVE_REVIEWER_FARM_STATE/pids"

pass=0
fail=0
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s\n' "$1"; }

# The relay stub's filename contains "contributor-relay" because
# hive_live_local_relay checks the process command line, exactly as it does
# for the real relay.
relay_stub="$tmp/contributor-relay-stub.sh"
cat >"$relay_stub" <<'STUB'
#!/bin/bash
printf '{\n  "pid": %d\n}\n' "$$" > "$HIVE_RELAY_PID_FILE"
sleep 300
STUB
chmod +x "$relay_stub"

# The fake just accepts the recipe call and becomes the relay stub.
just_stub="$tmp/just"
cat >"$just_stub" <<STUB
#!/bin/bash
exec "$relay_stub"
STUB
chmod +x "$just_stub"
export HIVE_CLANKER_JUST="$just_stub"

# The farm stub writes the worker pid record the farm worker writes, and is
# named so the launcher's process-identity check accepts it.
farm_stub="$tmp/reviewer-farm-stub.sh"
cat >"$farm_stub" <<'STUB'
#!/bin/bash
# args: worker <id>
printf '%s\n' "$$" > "$HIVE_REVIEWER_FARM_STATE/pids/worker-$2.pid"
sleep 300
STUB
chmod +x "$farm_stub"
export HIVE_CLANKER_REVIEWER_FARM="$farm_stub"

# wait_for FILE - poll for a file an asynchronously started child writes.
wait_for() {
  local f="$1" i
  for ((i = 0; i < 100; i++)); do
    [[ -s "$f" ]] && return 0
    sleep 0.05
  done
  return 1
}

relay_record() { printf '%s/contributor-relay.%s.pid\n' "$HIVE_CLANKER_CONFIG_DIR" "$1"; }
farm_record() { printf '%s/pids/worker-%s.pid\n' "$HIVE_REVIEWER_FARM_STATE" "$1"; }
record_pid() { sed -n 's/^[[:space:]]*"pid":[[:space:]]*\([0-9]*\).*/\1/p' "$1" | head -n 1; }

# ── 1. one group at a quantity starts N runners on distinct instances ──────
out="$("$LAUNCHER" --role scanner --count 2 2>&1)"
started=0
for instance in scanner-1 scanner-2; do
  if wait_for "$(relay_record "$instance")"; then
    started=$((started + 1))
    pids+=("$(record_pid "$(relay_record "$instance")")")
  fi
done
if [[ "$started" == "2" ]]; then
  ok "two scanner runners started on distinct instance records"
else
  bad "started $started of 2 scanner runners; output: $out"
fi
if [[ "$out" == *"scanner-1"* && "$out" == *"scanner-2"* ]]; then
  ok "the launcher reports each instance it started"
else
  bad "start output does not name both instances: $out"
fi

# ── 2. a second start refuses to double-start the live instances ───────────
out2="$("$LAUNCHER" --role scanner --count 2 2>&1)"
if [[ "$out2" == *"already running"* ]] && (( $(grep -c "already running" <<<"$out2") == 2 )); then
  ok "a live instance is refused (its own pid record), not restarted"
else
  bad "double start was not refused for both instances: $out2"
fi
same=1
for instance in scanner-1 scanner-2; do
  before="$instance"
  pid="$(record_pid "$(relay_record "$instance")")"
  kill -0 "$pid" 2>/dev/null || same=0
done
if [[ "$same" == "1" ]]; then
  ok "the live runners kept their original PIDs"
else
  bad "a refused double start disturbed a running instance"
fi

# ── 3. status reports the set ──────────────────────────────────────────────
out3="$("$LAUNCHER" --status --role scanner --count 2 2>&1)"
if [[ "$out3" == *"scanner-1 (scanner): running"* && "$out3" == *"scanner-2 (scanner): running"* ]]; then
  ok "status reports both runners as running"
else
  bad "status did not report both runners: $out3"
fi

# ── 4. stop the same set ───────────────────────────────────────────────────
# Read the PIDs BEFORE stopping: stop deletes the records, so reading them
# afterwards would leave nothing to signal and the liveness check could never
# fail.
stop_pids=()
for instance in scanner-1 scanner-2; do
  stop_pids+=("$(record_pid "$(relay_record "$instance")")")
done
if [[ "${#stop_pids[@]}" == "2" && -n "${stop_pids[0]}" && -n "${stop_pids[1]}" ]]; then
  ok "both relay PIDs were recorded before stop"
else
  bad "could not read both relay PIDs before stop: ${stop_pids[*]}"
fi
"$LAUNCHER" --stop --role scanner --count 2 >/dev/null 2>&1
stopped=0
for instance in scanner-1 scanner-2; do
  [[ -f "$(relay_record "$instance")" ]] || stopped=$((stopped + 1))
done
if [[ "$stopped" == "2" ]]; then
  ok "stop removed both instance records"
else
  bad "stop left $((2 - stopped)) instance record(s)"
fi
alive=0
for pid in "${stop_pids[@]}"; do
  [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null && alive=$((alive + 1))
done
if [[ "$alive" == "0" ]]; then
  ok "stop ended both relay processes"
else
  bad "stop left $alive relay process(es) running (PIDs ${stop_pids[*]})"
fi

# ── 5. several roles at different quantities in one operation ──────────────
out5="$("$LAUNCHER" --role reviewer --count 1 --role scanner --count 2 2>&1)"
got=0
wait_for "$(farm_record reviewer-1)" && got=$((got + 1))
wait_for "$(relay_record scanner-1)" && got=$((got + 1))
wait_for "$(relay_record scanner-2)" && got=$((got + 1))
if [[ "$got" == "3" ]]; then
  ok "one command started reviewer x1 and scanner x2"
else
  bad "multi-role start produced $got of 3 instances: $out5"
fi
pids+=("$(cat "$(farm_record reviewer-1)" 2>/dev/null || true)")
pids+=("$(record_pid "$(relay_record scanner-1)")")
pids+=("$(record_pid "$(relay_record scanner-2)")")

# ── 6. --stop --all stops the whole recorded set ───────────────────────────
"$LAUNCHER" --stop --all >/dev/null 2>&1
left=0
for f in "$HIVE_CLANKER_STATE"/instances/*; do
  [[ -f "$f" ]] && left=$((left + 1))
done
if [[ "$left" == "0" ]] && [[ ! -f "$(farm_record reviewer-1)" ]] && [[ ! -f "$(relay_record scanner-2)" ]]; then
  ok "--stop --all stopped the whole set"
else
  bad "--stop --all left $left record(s)"
fi

# ── 7. invalid input is refused, not guessed ───────────────────────────────
rc=0
"$LAUNCHER" --role scanner --count 0 >/dev/null 2>&1 || rc=$?
if [[ "$rc" == "2" ]]; then ok "count 0 is refused"; else bad "count 0 exited $rc, want 2"; fi
rc=0
"$LAUNCHER" --role Scanner >/dev/null 2>&1 || rc=$?
if [[ "$rc" == "2" ]]; then ok "an invalid role name is refused"; else bad "invalid role exited $rc, want 2"; fi
rc=0
"$LAUNCHER" --count 2 >/dev/null 2>&1 || rc=$?
if [[ "$rc" == "2" ]]; then ok "--count without --role is refused"; else bad "--count without --role exited $rc, want 2"; fi
rc=0
"$LAUNCHER" --role scanner --backend "claude'; touch $tmp/pwned; '" >/dev/null 2>&1 || rc=$?
if [[ "$rc" == "2" && ! -e "$tmp/pwned" ]]; then ok "a backend that is not a plain token is refused"; else bad "shell-ish backend exited $rc, want 2 (pwned marker present: $([[ -e "$tmp/pwned" ]] && echo yes || echo no))"; fi
rc=0
HIVE_CLANKER_BACKEND='bad backend' "$LAUNCHER" --role scanner >/dev/null 2>&1 || rc=$?
if [[ "$rc" == "2" ]]; then ok "an invalid HIVE_CLANKER_BACKEND is refused"; else bad "invalid HIVE_CLANKER_BACKEND exited $rc, want 2"; fi

# -- Producer entry point and Drain mode (hivecommons/hive#26131) --------------
# bin/producer-entrypoint.sh is the one-shot producer turn a scheduler runs per
# role. It must ask the hive before a turn and start NOTHING while Drain mode
# is on: exit 0, log PRODUCER_RESULT ... status=drained, stage no GitHub
# credential and never launch the agent. A fake hive answers the two routes
# the script reads; the agent launcher is a stub that leaves a marker, so "the
# turn did not run" is observed, not inferred from the exit code.
ENTRY="$TEST_DIR/producer-entrypoint.sh"
phome="$tmp/producer-home"
psecrets="$tmp/producer-secrets"
pprompts="$tmp/producer-prompts"
pwork="$tmp/producer-work"
panswer="$tmp/producer-allowed.json"
pseen="$tmp/producer-requests.log"
mkdir -p "$phome" "$psecrets" "$pprompts" "$pwork/hive/.git" "$pwork/hive/bin"
printf 'HIVE_HUB=ws://unused/contribute\nHIVE_REGISTRATION_TOKEN=unused\nCONTRIBUTOR_USERNAME=octocat\n' >"$psecrets/contributor.env"
: >"$psecrets/litellm.env"
printf 'not-a-real-token' >"$psecrets/reviewer-token"
printf 'role @@ROLE@@ repo @@REPO_OF_RUN@@ cap @@MAX_ISSUES@@\n' >"$pprompts/quality.md"
cp "$pprompts/quality.md" "$pprompts/dedupe.md"
cat >"$pwork/hive/bin/agent-launch.sh" <<STUB
#!/bin/bash
echo ran >> "$tmp/producer-turn-ran"
echo "FILED: none"
STUB
chmod +x "$pwork/hive/bin/agent-launch.sh"

# The fake hive: role-trust always admits; producer-allowed serves whatever
# $panswer holds (or the status code in $panswer.code), and every request line
# is appended to $pseen with whether it carried the bearer token.
pport_file="$tmp/producer-port"
python3 - "$pport_file" "$panswer" "$pseen" <<'PY' &
import http.server, json, os, sys
port_file, answer, seen = sys.argv[1:4]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        with open(seen, "a") as f:
            f.write("%s auth=%s\n" % (self.path, "yes" if self.headers.get("Authorization") == "Bearer not-a-real-token" else "no"))
        code, body = 404, b"{}"
        if self.path.startswith("/api/contribute/role-trust"):
            code, body = 200, json.dumps({"allowed": True, "github_username": "octocat"}).encode()
        elif self.path.startswith("/api/contribute/producer-allowed"):
            code = 200
            if os.path.exists(answer + ".code"):
                code = int(open(answer + ".code").read().strip())
            body = open(answer, "rb").read() if os.path.exists(answer) else b"{}"
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
pids+=("$!")
for _ in $(seq 1 50); do [[ -s "$pport_file" ]] && break; sleep 0.1; done
pport="$(cat "$pport_file")"

# run_producer <role>: one entry-point run against the fake hive. Sets prc
# (exit code) and pout (combined output).
run_producer() {
  rm -f "$tmp/producer-turn-ran" "$pseen"
  rm -rf "$phome/.config"
  prc=0
  pout="$(env -i PATH="$PATH" HOME="$phome" \
    HIVE_PRODUCER_ROLE="$1" \
    HIVE_PRODUCER_SECRETS_DIR="$psecrets" HIVE_PRODUCER_PROMPTS_DIR="$pprompts" \
    HIVE_PRODUCER_WORK_DIR="$pwork" HIVE_PRODUCER_REPOS="myorg/repo1" \
    HIVE_PRODUCER_TURN_TIMEOUT_S=30 HIVE_URL="http://127.0.0.1:$pport" \
    bash "$ENTRY" 2>&1)" || prc=$?
}

# Drain mode on: the hive's own answer shape (producerAllowedResponse). The
# drain block carries no reason: the operator's free-text reason is
# owner-only (#23234), so the entry point can log only the deadline.
rm -f "$panswer.code"
cat >"$panswer" <<'JSON'
{"role":"quality","allowed":false,"refusal":"producer_drain",
 "reason":"Drain mode is on until 2026-12-22T16:30:00Z: the quality producer turn is paused so the backlog can empty. It resumes by itself when Drain mode ends.",
 "queue_effect":"produces","drain":{"engaged":true,"until":"2026-12-22T16:30:00Z"}}
JSON
run_producer quality
if [[ "$prc" == "0" ]]; then ok "drain: the entry point exits 0 so the scheduler does not retry a skipped run"; else bad "drain: exit $prc, want 0: $pout"; fi
if grep -q '^PRODUCER_RESULT role=quality status=drained ' <<<"$pout"; then ok "drain: logs PRODUCER_RESULT role=quality status=drained"; else bad "drain: no status=drained result line: $pout"; fi
if grep -q '^PRODUCER_RESULT .*until=2026-12-22T16:30:00Z$' <<<"$pout"; then ok "drain: the result line carries the hive's until"; else bad "drain: result line lacks until: $pout"; fi
if [[ ! -e "$tmp/producer-turn-ran" ]]; then ok "drain: the agent turn is not started"; else bad "drain: the agent turn ran while the hive was draining"; fi
if [[ ! -e "$phome/.config/hive/producer-gh-token.cache" ]]; then ok "drain: no GitHub credential is staged for a skipped run"; else bad "drain: a GitHub token cache was staged before the drain answer"; fi
if [[ ! -e "$phome/.config/hive/role-trust-header.txt" ]]; then ok "drain: the bearer header file is removed"; else bad "drain: the bearer header file was left behind"; fi
if grep -q '^/api/contribute/producer-allowed?role=quality auth=yes$' "$pseen"; then ok "drain: asks producer-allowed for its role, and nothing else, with the bearer token"; else bad "drain: producer-allowed request not as expected: $(cat "$pseen" 2>/dev/null)"; fi

# dedupe runs through this same entry point (its job is a "producer" job by
# name only). It resolves work, so the hive allows its turn during Drain mode
# and the entry point runs it, with nothing set on the job to say so.
cat >"$panswer" <<'JSON'
{"role":"dedupe","allowed":true,"queue_effect":"resolves",
 "drain":{"engaged":true,"until":"2026-12-22T16:30:00Z"}}
JSON
run_producer dedupe
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=dedupe status=ok ' <<<"$pout"; then ok "drain: a dedupe turn the hive allows runs during Drain mode"; else bad "drain: dedupe exit $prc, turn marker $([[ -e "$tmp/producer-turn-ran" ]] && echo present || echo absent): $pout"; fi
if grep -q '^/api/contribute/producer-allowed?role=dedupe auth=yes$' "$pseen"; then ok "drain: the dedupe turn asks for its own role with no kind"; else bad "drain: dedupe request not as expected: $(cat "$pseen" 2>/dev/null)"; fi
if grep -q 'Drain mode is on, and the hive allows this dedupe turn (class=resolves)' <<<"$pout"; then ok "drain: the log says the turn ran during Drain mode and why"; else bad "drain: no allowed-during-drain line: $pout"; fi
# Drain mode off: the turn runs and the run ends status=ok. This is the
# control that proves the skip above is the drain answer, not a broken run.
printf '{"role":"quality","allowed":true}\n' >"$panswer"
run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=ok ' <<<"$pout"; then ok "allowed: the turn runs and reports status=ok"; else bad "allowed: exit $prc, turn marker $([[ -e "$tmp/producer-turn-ran" ]] && echo present || echo absent): $pout"; fi

# A refusal that is not Drain mode is a refusal (exit 2), not a quiet skip.
printf '{"allowed":false,"refusal":"agent_role_not_permitted","reason":"no grant for quality"}\n' >"$panswer"
run_producer quality
if [[ "$prc" == "2" && ! -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=refused reason=no grant for quality$' <<<"$pout"; then ok "refused: a non-drain refusal exits 2 with the hive's reason and runs no turn"; else bad "refused: exit $prc: $pout"; fi

# A hive that cannot answer the check is not a reason to file blind.
printf '500' >"$panswer.code"
run_producer quality
if [[ "$prc" == "2" && ! -e "$tmp/producer-turn-ran" ]] && grep -q 'status=refused reason=producer-allowed-http-500' <<<"$pout"; then ok "unanswered: a failing producer check exits 2 and runs no turn"; else bad "unanswered: exit $prc: $pout"; fi

# A hive older than the check (404) has no Drain answer: the turn runs as before.
printf '404' >"$panswer.code"
run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q 'has no producer-allowed check' <<<"$pout"; then ok "older hive: a 404 on the check runs the turn and says Drain mode cannot be honoured"; else bad "older hive: exit $prc: $pout"; fi
rm -f "$panswer.code"

printf '\n%d passed, %d failed\n' "$pass" "$fail"
(( fail == 0 ))
