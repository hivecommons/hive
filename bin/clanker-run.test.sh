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
# No worker token within reach, so the launcher's best-effort lane read cannot
# ask anything and every role keeps the relay fallback unless a case says
# otherwise: the cases that DO ask point these at their own stub.
export HIVE_REVIEWER_TOKEN_FILE="$tmp/no-token"
export HIVE_SCANNER_TOKEN_FILE="$tmp/no-token"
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
if [[ "$out3" == *"scanner-1 (scanner, relay): running"* && "$out3" == *"scanner-2 (scanner, relay): running"* ]]; then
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

# ── 8. a role whose lane the relay is refused starts the lane worker ───────
# ci-maintainer's lane (ci_queue) is served only by the role-work REST
# surface: the launcher must ask the hive for the role's lane and start
# scanner-worker.sh, never a relay that would sit refused. A stub hive answers
# the lane read; the lane worker stub writes the same pid record the real
# worker writes and is named so the launcher's process-identity check accepts
# it.
ci_dir="$tmp/ci-lane"
mkdir -p "$ci_dir"
cat >"$ci_dir/stub.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlparse
port_file, paths_file = sys.argv[1], sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        with open(paths_file, "a") as f: f.write("GET " + self.path + "\n")
        path = urlparse(self.path).path
        if path == "/api/contribute/role-work":
            data = json.dumps({"role": "ci-maintainer", "lane": "ci_queue", "total": 0, "items": []}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        else:
            self.send_response(404)
            self.end_headers()
srv = HTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
: >"$ci_dir/paths"
python3 -I "$ci_dir/stub.py" "$ci_dir/port" "$ci_dir/paths" &
ci_stub_pid=$!
pids+=("$ci_stub_pid")
for _ in $(seq 1 50); do [[ -s "$ci_dir/port" ]] && break; sleep 0.1; done

lane_stub="$tmp/scanner-worker-stub.sh"
cat >"$lane_stub" <<'STUB'
#!/bin/bash
# args: run
mkdir -p "$HIVE_SCANNER_WORKER_STATE"
printf '%s\n' "$$" > "$HIVE_SCANNER_WORKER_STATE/worker.pid"
sleep 300
STUB
chmod +x "$lane_stub"

lane_record() { printf '%s/lane-workers/%s/worker.pid\n' "$HIVE_CLANKER_STATE" "$1"; }
if [[ ! -s "$ci_dir/port" ]]; then
  bad "the lane-kind stub hive did not start"
else
  out8="$(HIVE_URL="http://127.0.0.1:$(cat "$ci_dir/port")" HIVE_CLANKER_TOKEN=test-token \
    HIVE_CLANKER_LANE_WORKER="$lane_stub" "$LAUNCHER" --role ci-maintainer --count 2 2>&1)"
  started=0
  for instance in ci-maintainer-1 ci-maintainer-2; do
    if wait_for "$(lane_record "$instance")"; then
      started=$((started + 1))
      pids+=("$(cat "$(lane_record "$instance")")")
    fi
  done
  if [[ "$started" == "2" ]]; then
    ok "two ci-maintainer runners started as lane workers on distinct records"
  else
    bad "started $started of 2 lane workers; output: $out8"
  fi
  # The relay record must NOT exist: the relay is refused this lane's work.
  if [[ ! -e "$(relay_record ci-maintainer-1)" ]]; then
    ok "a ci_queue role starts no relay"
  else
    bad "a ci_queue role started a relay: $(relay_record ci-maintainer-1)"
  fi
  # The lane read happened, once per role, with the launcher's token.
  if [[ "$(grep -c '^GET /api/contribute/role-work?role=ci-maintainer' "$ci_dir/paths")" -eq 1 ]]; then
    ok "the lane kind was read once for the role group"
  else
    bad "the lane kind was read $(grep -c '^GET /api/contribute/role-work?role=ci-maintainer' "$ci_dir/paths") times, want 1"
  fi
  # The instance record names the mechanism, so stop and status need no ask.
  if grep -q '^mechanism=lane$' "$HIVE_CLANKER_STATE/instances/ci-maintainer-1" 2>/dev/null; then
    ok "the instance record names the lane mechanism"
  else
    bad "the instance record does not name the mechanism: $(cat "$HIVE_CLANKER_STATE/instances/ci-maintainer-1" 2>/dev/null)"
  fi
  # Status reads the record, not the hive: it reports the lane mechanism even
  # with the stub hive gone from the environment.
  out8s="$("$LAUNCHER" --status --role ci-maintainer --count 2 2>&1)"
  if [[ "$out8s" == *"ci-maintainer-1 (ci-maintainer, lane): running"* ]]; then
    ok "status reports the lane worker from its record"
  else
    bad "status did not report the lane worker: $out8s"
  fi
  # Stop ends the workers and clears the records.
  stop_pids=()
  for instance in ci-maintainer-1 ci-maintainer-2; do
    stop_pids+=("$(cat "$(lane_record "$instance")" 2>/dev/null || true)")
  done
  "$LAUNCHER" --stop --role ci-maintainer --count 2 >/dev/null 2>&1
  alive=0
  for pid in "${stop_pids[@]}"; do
    [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null && alive=$((alive + 1))
  done
  if [[ "$alive" == "0" && ! -e "$(lane_record ci-maintainer-1)" ]]; then
    ok "stop ended both lane workers and removed their records"
  else
    bad "stop left $alive lane worker(s) running or the pid record behind"
  fi
fi
kill "$ci_stub_pid" 2>/dev/null || true
wait "$ci_stub_pid" 2>/dev/null || true

# ── 8b. a slow writer cannot turn a cached lane into a second read ──────────
# Bash writes a multi-line printf one line per write(). A reader that stops at
# the first match (grep -q) can leave before the last write, which then dies on
# SIGPIPE, and pipefail reports the match as a miss. Slow each line down so the
# race happens every time.
ci_dir3="$tmp/ci-lane-3"
mkdir -p "$ci_dir3"
: >"$ci_dir3/paths"
: >"$ci_dir3/port"
python3 -I "$ci_dir/stub.py" "$ci_dir3/port" "$ci_dir3/paths" &
ci_stub3b_pid=$!
pids+=("$ci_stub3b_pid")
for _ in $(seq 1 50); do [[ -s "$ci_dir3/port" ]] && break; sleep 0.1; done
(
  printf() {
    if [[ "$1" == '%s\n' && $# -eq 2 && "$2" == *$'\n'* ]]; then
      local line
      while IFS= read -r line; do
        builtin printf '%s\n' "$line" || return
        sleep 0.2
      done <<<"$2"
    else
      builtin printf "$@"
    fi
  }
  export -f printf
  HIVE_URL="http://127.0.0.1:$(cat "$ci_dir3/port")" HIVE_CLANKER_TOKEN=test-token \
    HIVE_CLANKER_LANE_WORKER="$lane_stub" "$LAUNCHER" --role ci-maintainer --count 2 >/dev/null 2>&1
) || true
for instance in ci-maintainer-1 ci-maintainer-2; do
  if wait_for "$(lane_record "$instance")"; then
    pids+=("$(cat "$(lane_record "$instance")")")
  fi
done
reads="$(grep -c '^GET /api/contribute/role-work?role=ci-maintainer' "$ci_dir3/paths" || true)"
if [[ "$reads" == "1" ]]; then
  ok "a slow writer does not repeat the lane read"
else
  bad "a slow writer repeated the lane read: $reads reads, want 1"
fi
"$LAUNCHER" --stop --role ci-maintainer --count 2 >/dev/null 2>&1
kill "$ci_stub3b_pid" 2>/dev/null || true
wait "$ci_stub3b_pid" 2>/dev/null || true

# ── 9. a lane the hive cannot name keeps the relay fallback ────────────────
# The lane read is best-effort: an unreachable hive (or no token) must not
# block a start, and the role then runs the relay exactly as before.
out9="$(HIVE_URL="http://127.0.0.1:1" HIVE_CLANKER_TOKEN=test-token \
  "$LAUNCHER" --role quality --count 1 2>&1)"
if wait_for "$(relay_record quality-1)" && [[ "$out9" == *"mechanism relay"* ]]; then
  ok "an unreadable lane starts the relay as before"
  pids+=("$(record_pid "$(relay_record quality-1)")")
else
  bad "an unreadable lane did not fall back to the relay: $out9"
fi
"$LAUNCHER" --stop --role quality --count 1 >/dev/null 2>&1

# ── 10. a start of a dead instance re-resolves the mechanism ────────────────
# The record's mechanism is for stop and status of a LIVE instance; a start
# that finds the instance dead must ask again. Otherwise one start while the
# hive was unreachable records the relay fallback and every later start
# relaunches the refused relay until a stop clears the record.
# Step 1: start with the hive unreachable, so the record says relay.
out10="$(HIVE_URL="http://127.0.0.1:1" HIVE_CLANKER_TOKEN=test-token \
  "$LAUNCHER" --role quality --count 1 2>&1)"
if wait_for "$(relay_record quality-1)" && [[ "$out10" == *"mechanism relay"* ]]; then
  ok "step 1: an unreachable hive starts the relay and records it"
  relay_pid="$(record_pid "$(relay_record quality-1)")"
  pids+=("$relay_pid")
else
  bad "step 1 did not start the relay: $out10"
  relay_pid=""
fi
# Step 2: the relay dies without a stop, so its record (mechanism=relay) is
# what a later start finds.
if [[ -n "$relay_pid" ]]; then
  kill "$relay_pid" 2>/dev/null || true
  wait "$relay_pid" 2>/dev/null || true
fi
# Step 3: the hive now answers ci_queue for the role; the start must pick the
# lane worker, not replay the recorded relay.
ci_dir2="$tmp/ci-lane-2"
mkdir -p "$ci_dir2"
cat >"$ci_dir2/stub.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlparse
port_file = sys.argv[1]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        if urlparse(self.path).path == "/api/contribute/role-work":
            data = json.dumps({"role": "quality", "lane": "ci_queue", "total": 0, "items": []}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        else:
            self.send_response(404)
            self.end_headers()
srv = HTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
: >"$ci_dir2/port"
python3 -I "$ci_dir2/stub.py" "$ci_dir2/port" &
ci_stub2_pid=$!
pids+=("$ci_stub2_pid")
for _ in $(seq 1 50); do [[ -s "$ci_dir2/port" ]] && break; sleep 0.1; done
if [[ ! -s "$ci_dir2/port" ]]; then
  bad "the step-3 stub hive did not start"
else
  out10b="$(HIVE_URL="http://127.0.0.1:$(cat "$ci_dir2/port")" HIVE_CLANKER_TOKEN=test-token \
    HIVE_CLANKER_LANE_WORKER="$lane_stub" "$LAUNCHER" --role quality --count 1 2>&1)"
  if wait_for "$(lane_record quality-1)" && [[ "$out10b" == *"mechanism lane"* ]]; then
    ok "a start of a dead instance re-asks and starts the lane worker"
    pids+=("$(cat "$(lane_record quality-1)")")
  else
    bad "the dead instance's recorded relay was replayed: $out10b"
  fi
  if grep -q '^mechanism=lane$' "$HIVE_CLANKER_STATE/instances/quality-1" 2>/dev/null; then
    ok "the re-resolved start records the lane mechanism"
  else
    bad "the record still names the old mechanism: $(cat "$HIVE_CLANKER_STATE/instances/quality-1" 2>/dev/null)"
  fi
fi
kill "$ci_stub2_pid" 2>/dev/null || true
wait "$ci_stub2_pid" 2>/dev/null || true
"$LAUNCHER" --stop --role quality --count 1 >/dev/null 2>&1

# ── 11. the bridged token never rides the command line ──────────────────────
# The lane worker is handed the farm's token through a file it reads
# (HIVE_SCANNER_TOKEN_FILE), never as a value on the argv of the spawned
# command: process listings and the tmux pane start command would both show
# an argv token. The worker stub records whether a token VALUE reached its
# environment and whether the file it was pointed at holds the token.
secret_stub="$tmp/scanner-worker-token-stub.sh"
cat >"$secret_stub" <<'STUB'
#!/bin/bash
# args: run
mkdir -p "$HIVE_SCANNER_WORKER_STATE"
if [[ -n "${HIVE_SCANNER_TOKEN:-}" ]]; then
  printf 'value\n' > "$HIVE_SCANNER_WORKER_STATE/token-shape"
elif [[ -n "${HIVE_SCANNER_TOKEN_FILE:-}" && "$(cat "$HIVE_SCANNER_TOKEN_FILE" 2>/dev/null)" == "super-secret-token-value" ]]; then
  printf 'file\n' > "$HIVE_SCANNER_WORKER_STATE/token-shape"
else
  printf 'none\n' > "$HIVE_SCANNER_WORKER_STATE/token-shape"
fi
printf '%s\n' "$$" > "$HIVE_SCANNER_WORKER_STATE/worker.pid"
sleep 300
STUB
chmod +x "$secret_stub"
: >"$ci_dir2/port"
python3 -I "$ci_dir2/stub.py" "$ci_dir2/port" &
ci_stub3_pid=$!
pids+=("$ci_stub3_pid")
for _ in $(seq 1 50); do [[ -s "$ci_dir2/port" ]] && break; sleep 0.1; done
if [[ ! -s "$ci_dir2/port" ]]; then
  bad "the token-case stub hive did not start"
else
  HIVE_URL="http://127.0.0.1:$(cat "$ci_dir2/port")" HIVE_CLANKER_TOKEN=test-token \
    HIVE_REVIEWER_TOKEN=super-secret-token-value HIVE_SCANNER_TOKEN_FILE='' \
    HIVE_CLANKER_LANE_WORKER="$secret_stub" \
    "$LAUNCHER" --role quality --count 1 >/dev/null 2>&1
  shape=""
  for _ in $(seq 1 50); do
    [[ -s "$HIVE_CLANKER_STATE/lane-workers/quality-1/token-shape" ]] && break
    sleep 0.1
  done
  shape="$(cat "$HIVE_CLANKER_STATE/lane-workers/quality-1/token-shape" 2>/dev/null || true)"
  if [[ "$shape" == "file" ]]; then
    ok "the lane worker reads the bridged token from its file, not its environment or argv"
    pids+=("$(cat "$(lane_record quality-1)" 2>/dev/null || true)")
  else
    bad "the bridged token reached the worker as: ${shape:-nothing}"
  fi
  token_file="$HIVE_CLANKER_STATE/lane-workers/quality-1/token"
  perms="$(stat -c %a "$token_file" 2>/dev/null || true)"
  if [[ "$perms" == "600" ]]; then
    ok "the bridged token file is owner-only"
  else
    bad "the bridged token file perms are ${perms:-missing}, want 600"
  fi
  "$LAUNCHER" --stop --role quality --count 1 >/dev/null 2>&1
  if [[ ! -e "$token_file" ]]; then
    ok "stop removes the bridged token file"
  else
    bad "stop left the bridged token file behind"
  fi
  # The leftover case: the lane start that wrote the token is gone and a later
  # start re-resolved to the relay (the hive was unreachable, say), re-recording
  # the instance under that mechanism. The stop that follows must still remove
  # the bridged token — removal must not depend on the recorded mechanism.
  mkdir -p "$(dirname "$token_file")"
  ( umask 077 && printf 'super-secret-token-value' >"$token_file" )
  printf 'role=quality\nsession=stub\nmechanism=relay\n' \
    >"$HIVE_CLANKER_STATE/instances/quality-1"
  "$LAUNCHER" --stop --role quality --count 1 >/dev/null 2>&1
  if [[ ! -e "$token_file" ]]; then
    ok "stop removes the bridged token file under a relay-mechanism record too"
  else
    bad "a relay-mechanism stop left the bridged token file behind"
  fi
fi
kill "$ci_stub3_pid" 2>/dev/null || true
wait "$ci_stub3_pid" 2>/dev/null || true

# ── 12. a cadence-lane role starts the lane worker ─────────────────────────
# hivecommons/hive#26319 step 5: a producer role with no item lane
# (strategist, redteam) resolves to the cadence lane, whose one item is the
# role's due turn - work only the role-work REST surface serves, so the
# launcher must start the lane worker for it exactly as it does for
# ci_queue, never a relay that would sit refused.
cad_dir="$tmp/cadence-lane"
mkdir -p "$cad_dir"
cat >"$cad_dir/stub.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlparse
port_file, paths_file = sys.argv[1], sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        with open(paths_file, "a") as f: f.write("GET " + self.path + "\n")
        path = urlparse(self.path).path
        if path == "/api/contribute/role-work":
            data = json.dumps({"role": "strategist", "lane": "cadence", "total": 0, "items": []}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        else:
            self.send_response(404)
            self.end_headers()
srv = HTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
: >"$cad_dir/paths"
python3 -I "$cad_dir/stub.py" "$cad_dir/port" "$cad_dir/paths" &
cad_stub_pid=$!
pids+=("$cad_stub_pid")
for _ in $(seq 1 50); do [[ -s "$cad_dir/port" ]] && break; sleep 0.1; done
if [[ ! -s "$cad_dir/port" ]]; then
  bad "the cadence-lane stub hive did not start"
else
  out12="$(HIVE_URL="http://127.0.0.1:$(cat "$cad_dir/port")" HIVE_CLANKER_TOKEN=test-token     HIVE_CLANKER_LANE_WORKER="$lane_stub" "$LAUNCHER" --role strategist --count 1 2>&1)"
  if wait_for "$(lane_record strategist-1)"; then
    ok "a cadence-lane role (strategist) starts the lane worker"
    pids+=("$(cat "$(lane_record strategist-1)")")
  else
    bad "a cadence-lane role did not start the lane worker: $out12"
  fi
  if [[ ! -e "$(relay_record strategist-1)" ]]; then
    ok "a cadence-lane role starts no relay"
  else
    bad "a cadence-lane role started a relay: $(relay_record strategist-1)"
  fi
  if grep -q '^mechanism=lane$' "$HIVE_CLANKER_STATE/instances/strategist-1" 2>/dev/null; then
    ok "the cadence instance record names the lane mechanism"
  else
    bad "the cadence instance record does not name the mechanism: $(cat "$HIVE_CLANKER_STATE/instances/strategist-1" 2>/dev/null)"
  fi
  "$LAUNCHER" --stop --role strategist --count 1 >/dev/null 2>&1
fi
kill "$cad_stub_pid" 2>/dev/null || true
wait "$cad_stub_pid" 2>/dev/null || true

# ── 13. an issue-lane role moves to the lane worker only when confined ──────
# hivecommons/hive#26319: the lane worker answers `serves-issues`; yes starts
# it for the issue role, anything else keeps the sandboxed relay.
iss_worker="$tmp/scanner-worker-issue-stub.sh"
cat >"$iss_worker" <<'STUB'
#!/bin/bash
if [[ "$1" == "serves-issues" ]]; then exit "${STUB_SERVES_ISSUES:-1}"; fi
mkdir -p "$HIVE_SCANNER_WORKER_STATE"
printf '%s\n' "$$" > "$HIVE_SCANNER_WORKER_STATE/worker.pid"
# keep the script name in the process command line for lane_worker_live
sleep 300
true
STUB
chmod +x "$iss_worker"
iss_dir="$tmp/issue-lane"
mkdir -p "$iss_dir"
cat >"$iss_dir/stub.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlparse
port_file, paths_file = sys.argv[1], sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        with open(paths_file, "a") as f: f.write("GET " + self.path + "\n")
        path = urlparse(self.path).path
        if path == "/api/contribute/role-work":
            data = json.dumps({"role": "scanner", "lane": "issue_lane", "total": 0, "items": []}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        else:
            self.send_response(404)
            self.end_headers()
srv = HTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
: >"$iss_dir/paths"
python3 -I "$iss_dir/stub.py" "$iss_dir/port" "$iss_dir/paths" &
iss_stub_pid=$!
pids+=("$iss_stub_pid")
for _ in $(seq 1 50); do [[ -s "$iss_dir/port" ]] && break; sleep 0.1; done
if [[ ! -s "$iss_dir/port" ]]; then
  bad "the issue-lane stub hive did not start"
else
  # start_iss SERVES ENV... - start scanner-1 with the worker answering SERVES.
  start_iss() {
    local serves="$1"
    shift
    env HIVE_URL="http://127.0.0.1:$(cat "$iss_dir/port")" HIVE_CLANKER_TOKEN=test-token \
      HIVE_SCANNER_TOKEN=test-token HIVE_CLANKER_LANE_WORKER="$iss_worker" \
      STUB_SERVES_ISSUES="$serves" "$@" "$LAUNCHER" --role scanner --count 1 2>&1
  }
  stop_iss() { "$LAUNCHER" --stop --role scanner --count 1 >/dev/null 2>&1; }
  # expect_iss MECHANISM NAME OUTPUT
  expect_iss() {
    local record
    if [[ "$1" == "lane" ]]; then record="$(lane_record scanner-1)"; else record="$(relay_record scanner-1)"; fi
    if wait_for "$record" && grep -q "^mechanism=$1\$" "$HIVE_CLANKER_STATE/instances/scanner-1" 2>/dev/null; then
      ok "$2"
      if [[ "$1" == "lane" ]]; then pids+=("$(cat "$record")"); else pids+=("$(record_pid "$record")"); fi
    else
      bad "$2: $3"
    fi
    stop_iss
  }
  out13="$(start_iss 0)"
  expect_iss lane "a confined issue-lane role (scanner) starts the lane worker" "$out13"
  out13="$(start_iss 1)"
  expect_iss relay "an unconfined issue-lane role keeps the relay" "$out13"
  out13="$(start_iss 0 HIVE_CLANKER_ISSUE_ROLES=relay)"
  expect_iss relay "HIVE_CLANKER_ISSUE_ROLES=relay keeps the relay" "$out13"
  out13="$(start_iss 0 HIVE_CLANKER_BACKEND=codex)"
  expect_iss relay "a non-claude backend keeps the relay" "$out13"
  out13="$(start_iss 0 HIVE_SCANNER_TOKEN= HOME="$iss_dir/no-home")"
  expect_iss relay "no readable worker token keeps the relay" "$out13"
  rc=0
  HIVE_CLANKER_ISSUE_ROLES=both "$LAUNCHER" --role scanner >/dev/null 2>&1 || rc=$?
  if [[ "$rc" == "2" ]]; then ok "an unknown HIVE_CLANKER_ISSUE_ROLES is refused"; else bad "unknown issue-roles value exited $rc, want 2"; fi
  # A non-scanner issue role takes the same path as the scanner: the worker
  # answers `serves-issues` for that role (its turn confined AND a policy of
  # the role's own), and the launcher follows the answer — a yes starts the
  # lane worker with HIVE_SCANNER_ROLE=quality, a no keeps the relay.
  start_q() {
    env HIVE_URL="http://127.0.0.1:$(cat "$iss_dir/port")" HIVE_CLANKER_TOKEN=test-token \
      HIVE_SCANNER_TOKEN=test-token HIVE_CLANKER_LANE_WORKER="$iss_worker" \
      STUB_SERVES_ISSUES="$1" "$LAUNCHER" --role quality --count 1 2>&1
  }
  out13q="$(start_q 0)"
  if wait_for "$(lane_record quality-1)" \
    && grep -q '^mechanism=lane$' "$HIVE_CLANKER_STATE/instances/quality-1" 2>/dev/null; then
    ok "a confined non-scanner issue-lane role (quality) starts the lane worker"
    pids+=("$(cat "$(lane_record quality-1)")")
  else
    bad "a confined quality role did not start the lane worker: $out13q"
  fi
  if [[ -e "$HIVE_CLANKER_STATE/logs/quality-lane-check.log" ]]; then
    ok "the launcher asks the worker whether it serves the quality role's issues"
  else
    bad "the launcher never asked the worker about the quality role"
  fi
  "$LAUNCHER" --stop --role quality --count 1 >/dev/null 2>&1
  out13q="$(start_q 1)"
  if wait_for "$(relay_record quality-1)" \
    && grep -q '^mechanism=relay$' "$HIVE_CLANKER_STATE/instances/quality-1" 2>/dev/null; then
    ok "a non-scanner issue-lane role the worker refuses keeps the relay"
    pids+=("$(record_pid "$(relay_record quality-1)")")
  else
    bad "a refused quality role did not keep the relay: $out13q"
  fi
  if [[ "$out13q" == *"quality: the lane worker cannot take this role's issue turns here"* ]]; then
    ok "the start output names why the role keeps the relay"
  else
    bad "the start output does not name the reason: $out13q"
  fi
  "$LAUNCHER" --stop --role quality --count 1 >/dev/null 2>&1
fi
kill "$iss_stub_pid" 2>/dev/null || true
wait "$iss_stub_pid" 2>/dev/null || true

# ── 14. which token file a lane worker is handed ───────────────────────────
# A scanner-token file must not be overridden by the reviewer-token path.
env_stub="$tmp/scanner-worker-env-stub.sh"
cat >"$env_stub" <<'STUB'
#!/bin/bash
mkdir -p "$HIVE_SCANNER_WORKER_STATE"
printf '%s\n' "${HIVE_SCANNER_TOKEN_FILE:-unset}" > "$HIVE_SCANNER_WORKER_STATE/token-file-seen"
STUB
chmod +x "$env_stub"
# token_seen CASE REVIEWER_TOKEN FILE... - start a cadence-lane worker in a
# fresh HOME holding the named token files (with HIVE_REVIEWER_TOKEN exported
# when REVIEWER_TOKEN is non-empty) and print the HIVE_SCANNER_TOKEN_FILE it
# was handed.
token_seen() {
  local home="$tmp/token-$1" exported="$2" f seen
  shift 2
  mkdir -p "$home/.config/hive"
  for f in "$@"; do printf 'tok\n' >"$home/.config/hive/$f"; done
  seen="$home/state/lane-workers/strategist-1/token-file-seen"
  env -u HIVE_SCANNER_TOKEN -u HIVE_SCANNER_TOKEN_FILE -u HIVE_REVIEWER_TOKEN_FILE \
    HIVE_REVIEWER_TOKEN="$exported" \
    HOME="$home" HIVE_CLANKER_STATE="$home/state" HIVE_CLANKER_TOKEN=test-token \
    HIVE_URL="http://127.0.0.1:$(cat "$tok_dir/port")" \
    HIVE_CLANKER_LANE_WORKER="$env_stub" "$LAUNCHER" --role strategist >/dev/null 2>&1
  wait_for "$seen" || { echo "not started"; return 0; }
  sed "s|$home/||" "$seen"
}
tok_dir="$tmp/token-hive"
mkdir -p "$tok_dir"
sed 's/"lane": "issue_lane"/"lane": "cadence"/' "$iss_dir/stub.py" >"$tok_dir/stub.py"
python3 -I "$tok_dir/stub.py" "$tok_dir/port" "$tok_dir/paths" &
tok_stub_pid=$!
pids+=("$tok_stub_pid")
for _ in $(seq 1 50); do [[ -s "$tok_dir/port" ]] && break; sleep 0.1; done
got="$(token_seen scanner-only '' scanner-token)"
if [[ "$got" == "unset" ]]; then ok "a scanner-token file is left as the worker's default"; else bad "scanner-token only: worker handed $got"; fi
got="$(token_seen both '' scanner-token reviewer-token)"
if [[ "$got" == "unset" ]]; then ok "a scanner-token file wins over a reviewer-token file"; else bad "both files: worker handed $got"; fi
got="$(token_seen reviewer-only '' reviewer-token)"
if [[ "$got" == ".config/hive/reviewer-token" ]]; then ok "a lone reviewer-token file is bridged"; else bad "reviewer-token only: worker handed $got"; fi
# An exported reviewer token follows the same rule as the file bridge: it is
# not handed to the worker over a scanner-token file the worker would read on
# its own, and it is bridged into the worker's state when no scanner token
# exists.
got="$(token_seen exported-over-file reviewer-tok scanner-token)"
if [[ "$got" == "unset" ]]; then ok "an exported reviewer token is not bridged over a scanner-token file"; else bad "exported reviewer token + scanner-token: worker handed $got"; fi
got="$(token_seen exported-alone reviewer-tok)"
if [[ "$got" == "state/lane-workers/strategist-1/token" ]]; then ok "an exported reviewer token is bridged into the worker's state"; else bad "exported reviewer token alone: worker handed $got"; fi
kill "$tok_stub_pid" 2>/dev/null || true
wait "$tok_stub_pid" 2>/dev/null || true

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
prepos="$tmp/role-repos.json"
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
if [ -e "$tmp/producer-turn-output" ]; then cat "$tmp/producer-turn-output"; else echo "FILED: none"; fi
# A turn that fails, for the turn-report test (hivecommons/hive#26195).
if [ -e "$tmp/producer-turn-fail" ]; then exit 7; fi
STUB
chmod +x "$pwork/hive/bin/agent-launch.sh"

# The fake hive: role-trust always admits; producer-allowed serves whatever
# $panswer holds (or the status code in $panswer.code); role-repos serves
# whatever $prepos holds, and 404s while no such file exists (the older hive
# the fallback is for). Every request line is appended to $pseen with whether
# it carried the bearer token.
pport_file="$tmp/producer-port"
python3 - "$pport_file" "$panswer" "$prepos" "$pseen" <<'PY' &
import http.server, json, os, sys
port_file, answer, repos_answer, seen = sys.argv[1:5]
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
        elif self.path.startswith("/api/contribute/role-repos"):
            if os.path.exists(repos_answer + ".code"):
                code = int(open(repos_answer + ".code").read().strip())
            elif os.path.exists(repos_answer):
                code = 200
            body = open(repos_answer, "rb").read() if os.path.exists(repos_answer) else b"{}"
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    # POST /api/contribute/role-turn (hivecommons/hive#26195): each report is
    # appended to <answer>.turns as one line "auth=<yes|no> <json body>", and
    # answered with the status code in <answer>.turncode (200 by default).
    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length") or 0)).decode()
        code = 404
        if self.path == "/api/contribute/role-turn":
            code = 200
            if os.path.exists(answer + ".turncode"):
                code = int(open(answer + ".turncode").read().strip())
            with open(answer + ".turns", "a") as f:
                f.write("auth=%s %s\n" % ("yes" if self.headers.get("Authorization") == "Bearer not-a-real-token" else "no", " ".join(raw.split())))
        body = b'{"ok":true,"recorded":true}'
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
# (exit code) and pout (combined output). PRODUCER_TEST_REPOS overrides the
# worker-side repository list; set it empty to run with none (the fresh-hive
# case: the list must come from the hive alone).
run_producer() {
  rm -f "$tmp/producer-turn-ran" "$pseen" "$panswer.turns"
  rm -rf "$phome/.config"
  prc=0
  pout="$(env -i PATH="$PATH" HOME="$phome" \
    HIVE_PRODUCER_ROLE="$1" \
    HIVE_PRODUCER_SECRETS_DIR="$psecrets" HIVE_PRODUCER_PROMPTS_DIR="$pprompts" \
    HIVE_PRODUCER_WORK_DIR="$pwork" HIVE_PRODUCER_REPOS="${PRODUCER_TEST_REPOS-myorg/repo1}" \
    HIVE_PRODUCER_TURN_TIMEOUT_S=30 HIVE_URL="http://127.0.0.1:$pport" \
    HIVE_PRODUCER_MAX_ISSUES="${HIVE_PRODUCER_MAX_ISSUES:-}" \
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
if grep -q '^/api/contribute/producer-allowed?role=quality&repos=myorg/repo1 auth=yes$' "$pseen"; then ok "drain: asks producer-allowed for its role and names its repositories, and nothing else, with the bearer token"; else bad "drain: producer-allowed request not as expected: $(cat "$pseen" 2>/dev/null)"; fi

# dedupe runs through this same entry point (its job is a "producer" job by
# name only). It resolves work, so the hive allows its turn during Drain mode
# and the entry point runs it, with nothing set on the job to say so.
cat >"$panswer" <<'JSON'
{"role":"dedupe","allowed":true,"queue_effect":"resolves",
 "drain":{"engaged":true,"until":"2026-12-22T16:30:00Z"}}
JSON
run_producer dedupe
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=dedupe status=ok ' <<<"$pout"; then ok "drain: a dedupe turn the hive allows runs during Drain mode"; else bad "drain: dedupe exit $prc, turn marker $([[ -e "$tmp/producer-turn-ran" ]] && echo present || echo absent): $pout"; fi
if grep -q '^/api/contribute/producer-allowed?role=dedupe&repos=myorg/repo1 auth=yes$' "$pseen"; then ok "drain: the dedupe turn asks for its own role with no kind"; else bad "drain: dedupe request not as expected: $(cat "$pseen" 2>/dev/null)"; fi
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

# -- Hive issue cap (hivecommons/hive#28748) -----------------------------------
# The producer-allowed answer carries the hive's producer_max_issues for the
# role. The LOWER of it and the job's own HIVE_PRODUCER_MAX_ISSUES is the cap
# (default 2), so whoever runs the machine keeps the final say. A hive that
# states no number, or an older hive whose answer has no field, changes
# nothing. The starting-turn log line names the cap that took effect.

# No field on the answer: the job's own default (2) stays the cap.
printf '{"role":"quality","allowed":true}\n' >"$panswer"
run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q 'starting one quality turn (focus=myorg/repo1 cap=2 ' <<<"$pout"; then ok "issue cap: an answer with no number keeps the job's own cap of 2"; else bad "issue cap: no-field answer: exit $prc: $pout"; fi
if grep -q 'hive producer_max_issues' <<<"$pout"; then bad "issue cap: a no-field answer must not log a hive number: $pout"; else ok "issue cap: a no-field answer logs no hive number"; fi

# The hive's number is LOWER than the job's own: it caps the turn.
printf '{"role":"quality","allowed":true,"producer_max_issues":1}\n' >"$panswer"
run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q 'starting one quality turn (focus=myorg/repo1 cap=1 ' <<<"$pout"; then ok "issue cap: a lower hive number (1 below the job's 2) caps the turn"; else bad "issue cap: lower hive number: exit $prc: $pout"; fi
if grep -q '^\[producer\] hive producer_max_issues=1 caps this turn below the job'"'"'s HIVE_PRODUCER_MAX_ISSUES=2$' <<<"$pout"; then ok "issue cap: the log says the hive's number capped the turn"; else bad "issue cap: no capped-below log line: $pout"; fi

# The hive's number is HIGHER than the job's own: the job's stays (the lower wins).
printf '{"role":"quality","allowed":true,"producer_max_issues":5}\n' >"$panswer"
run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q 'starting one quality turn (focus=myorg/repo1 cap=2 ' <<<"$pout"; then ok "issue cap: a higher hive number (5 over the job's 2) leaves the job's cap in force"; else bad "issue cap: higher hive number: exit $prc: $pout"; fi
if grep -q '^\[producer\] hive producer_max_issues=5; the job'"'"'s own cap 2 stays (the lower wins)$' <<<"$pout"; then ok "issue cap: the log says the job's own cap stays"; else bad "issue cap: no own-cap-stays log line: $pout"; fi

# The job's own number is raised (3): a hive number below it caps, above it does not.
printf '{"role":"quality","allowed":true,"producer_max_issues":2}\n' >"$panswer"
HIVE_PRODUCER_MAX_ISSUES=3 run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q 'starting one quality turn (focus=myorg/repo1 cap=2 ' <<<"$pout"; then ok "issue cap: a hive 2 below the job's 3 caps the turn"; else bad "issue cap: hive 2 vs job 3: exit $prc: $pout"; fi
printf '{"role":"quality","allowed":true,"producer_max_issues":5}\n' >"$panswer"
HIVE_PRODUCER_MAX_ISSUES=3 run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q 'starting one quality turn (focus=myorg/repo1 cap=3 ' <<<"$pout"; then ok "issue cap: a hive 5 over the job's 3 leaves the job's cap in force"; else bad "issue cap: hive 5 vs job 3: exit $prc: $pout"; fi
unset HIVE_PRODUCER_MAX_ISSUES

# An older hive (404 on the check) keeps its own number: no field to read.
printf '404' >"$panswer.code"
HIVE_PRODUCER_MAX_ISSUES=3 run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q 'starting one quality turn (focus=myorg/repo1 cap=3 ' <<<"$pout"; then ok "issue cap: an older hive runs with the job's own cap untouched"; else bad "issue cap: older hive: exit $prc: $pout"; fi
unset HIVE_PRODUCER_MAX_ISSUES
rm -f "$panswer.code"

# -- Repository weighting (hivecommons/hive#28991) -----------------------------
# The answer may carry repo_weighting. The turn then works on the first of
# focus_order and its prompt names repos, both kept to the job's own list.
PRODUCER_TEST_REPOS="myorg/full, myorg/free"
printf 'focus @@REPO_OF_RUN@@ list @@REPOS@@\n' >"$pprompts/architect.md"
pprompt="$phome/.config/hive/producer-prompt.md"
printf '{"role":"architect","allowed":true,"repo_weighting":{"focus_order":["other/repo","myorg/free","myorg/full"],"repos":["other/repo","myorg/free"]}}\n' >"$panswer"
run_producer architect
if [[ "$prc" == "0" ]] && grep -qx 'focus myorg/free list myorg/free' "$pprompt"; then ok "weighting: the turn works where the hive says, and never outside the job's own list"; else bad "weighting: exit $prc prompt=$(cat "$pprompt" 2>/dev/null): $pout"; fi
if grep -q '^/api/contribute/producer-allowed?role=architect&repos=myorg/full,myorg/free auth=yes$' "$pseen"; then ok "weighting: the job's list is sent without spaces"; else bad "weighting: request $(cat "$pseen" 2>/dev/null)"; fi
printf '{"role":"architect","allowed":true,"repo_weighting":{"focus_order":["myorg/full"],"repos":["myorg/free"]}}\n' >"$panswer"
run_producer architect
if grep -qx 'focus myorg/full list myorg/full,myorg/free' "$pprompt"; then ok "weighting: a held-back repository whose turn it is joins the list"; else bad "weighting: held-back focus: $(cat "$pprompt" 2>/dev/null)"; fi
# No repo_weighting, or one that cannot be read: the job's own list and rotation.
for panswer_body in '{"role":"architect","allowed":true}' '{"role":"architect","allowed":true,"repo_weighting":"broken"}' '{"role":"architect","allowed":true,"repo_weighting":{"focus_order":["other/repo"],"repos":["other/repo"]}}'; do
  printf '%s\n' "$panswer_body" >"$panswer"
  run_producer architect
  if [[ "$prc" == "0" ]] && grep -qE '^focus .*myorg/(full|free) list myorg/full, myorg/free$' "$pprompt" && ! grep -q 'the hive weighs' <<<"$pout"; then ok "weighting: without a usable answer the run rotates over its own list"; else bad "weighting: fallback for $panswer_body: exit $prc prompt=$(cat "$pprompt" 2>/dev/null): $pout"; fi
done
unset PRODUCER_TEST_REPOS

# -- Governor cadence (hivecommons/hive#26195) ---------------------------------
# The scheduler's schedule is only a polling tick: the hive's answer carries
# the governor's cadence for the role, and the entry point starts NOTHING when
# it is not time. An allowed answer names the turn the hive started, and the
# entry point reports that turn's start and end. The answers below are the
# hive's own shape (producerAllowedResponse with its cadence block).
pturns="$panswer.turns"
turn_field() { # turn_field <line-number> <key>: a field of the Nth report
  sed -n "${1}p" "$pturns" 2>/dev/null | sed 's/^auth=[a-z]* //' | python3 -c 'import json,sys
try: print(json.load(sys.stdin).get(sys.argv[1], ""))
except Exception: print("")' "$2"
}

# Not time yet: exit 0, status=cadence_wait with the next allowed time.
cat >"$panswer" <<'JSON'
{"role":"quality","allowed":false,"refusal":"governor_cadence","mode":"busy",
 "reason":"the governor cadence for role quality in busy mode is 30m (governor.modes.busy cadence); its last turn started 2026-12-22T15:00:00Z; the next turn is due 2026-12-22T15:30:00Z",
 "next_allowed_at":"2026-12-22T15:30:00Z","queue_effect":"produces",
 "cadence":{"role":"quality","mode":"busy","enforced":true,"cadence":"30m","source":"mode_cadence","paused":false,"due":false,
  "refusal":"governor_cadence","next_allowed_at":"2026-12-22T15:30:00Z",
  "last_turn":{"turn_id":"quality-20261222T150000-aa","started_at":"2026-12-22T15:00:00Z","status":"ok","issues_filed":2,"issues_verified":2,"reported":true}}}
JSON
run_producer quality
if [[ "$prc" == "0" ]]; then ok "cadence: a run that is not due exits 0 so the scheduler does not retry it"; else bad "cadence: exit $prc, want 0: $pout"; fi
if grep -q '^PRODUCER_RESULT role=quality status=cadence_wait next=2026-12-22T15:30:00Z mode=busy cadence=30m refusal=governor_cadence$' <<<"$pout"; then ok "cadence: logs status=cadence_wait with next, mode and cadence"; else bad "cadence: result line not as expected: $pout"; fi
if grep -q 'governor cadence: not starting a quality turn. the governor cadence for role quality in busy mode is 30m' <<<"$pout"; then ok "cadence: the log carries the hive's reason"; else bad "cadence: reason not logged: $pout"; fi
if [[ ! -e "$tmp/producer-turn-ran" ]]; then ok "cadence: the agent turn is not started"; else bad "cadence: the agent turn ran before its cadence elapsed"; fi
if [[ ! -e "$phome/.config/hive/producer-gh-token.cache" ]]; then ok "cadence: no GitHub credential is staged for a waiting run"; else bad "cadence: a GitHub token cache was staged for a waiting run"; fi
if [[ ! -e "$pturns" ]]; then ok "cadence: a waiting run reports no turn"; else bad "cadence: a waiting run reported a turn: $(cat "$pturns")"; fi

# A lane worker holds the role's due turn (hivecommons/hive#26319 step 5):
# exit 0, status=turn_claimed, no turn - the turn is that worker's claim, so
# this run is a skip, not a failure, and the next tick asks again.
cat >"$panswer" <<'JSON'
{"role":"quality","allowed":false,"refusal":"turn_claimed",
 "reason":"a lane worker already holds this role's due turn (alice#host-worker-1 until 2026-12-22T15:30:00Z); the turn is that claim, so this entry point skips it and asks again on its next tick",
 "queue_effect":"produces"}
JSON
run_producer quality
if [[ "$prc" == "0" && ! -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=turn_claimed ' <<<"$pout"; then ok "turn_claimed: a lane worker holding the turn is a quiet skip that runs nothing"; else bad "turn_claimed: exit $prc: $pout"; fi
if grep -q 'a lane worker already holds the quality due turn' <<<"$pout"; then ok "turn_claimed: the log says who holds the turn"; else bad "turn_claimed: the holder is not named: $pout"; fi
if [[ ! -e "$pturns" ]]; then ok "turn_claimed: a skipped run reports no turn"; else bad "turn_claimed: a skipped run reported a turn: $(cat "$pturns")"; fi

# Paused by the governor in this mode: exit 0, status=governor_paused, no time.
cat >"$panswer" <<'JSON'
{"role":"quality","allowed":false,"refusal":"governor_paused","mode":"surge",
 "reason":"the governor pauses role quality in surge mode (governor.modes.surge.policies). It resumes when the mode or the cadence changes.",
 "cadence":{"role":"quality","mode":"surge","enforced":true,"cadence":"pause","source":"mode_policy","paused":true,"due":false,"refusal":"governor_paused"}}
JSON
run_producer quality
if [[ "$prc" == "0" && ! -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=governor_paused next=none mode=surge cadence=pause refusal=governor_paused$' <<<"$pout"; then ok "paused: a role the governor pauses exits 0 with status=governor_paused and runs no turn"; else bad "paused: exit $prc: $pout"; fi
cat >"$panswer" <<'JSON'
{"role":"quality","allowed":false,"refusal":"governor_cadence_invalid","mode":"busy","reason":"the governor cadence is invalid",
 "cadence":{"mode":"busy","cadence":"sometimes","enforced":true,"due":false}}
JSON
run_producer quality
if [[ "$prc" == "0" && ! -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=governor_paused .*refusal=governor_cadence_invalid$' <<<"$pout"; then ok "paused: an invalid governor cadence is a quiet skip that names its refusal"; else bad "invalid cadence: exit $prc: $pout"; fi

# Due: the hive allows the turn and names it; the run reports its start and
# its end with the outcome, quoting that turn id, with the bearer token.
cat >"$panswer" <<'JSON'
{"role":"quality","allowed":true,"mode":"busy","turn_id":"quality-20261222T153000-bb","queue_effect":"produces",
 "cadence":{"role":"quality","mode":"busy","enforced":true,"cadence":"30m","source":"mode_cadence","paused":false,"due":true}}
JSON
run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=ok ' <<<"$pout"; then ok "due: the turn runs and reports status=ok"; else bad "due: exit $prc: $pout"; fi
if grep -q 'governor: mode=busy cadence=30m enforced=True turn=quality-20261222T153000-bb' <<<"$pout"; then ok "due: the log names the mode, the cadence and the turn"; else bad "due: no governor line: $pout"; fi
if [[ "$(wc -l <"$pturns" 2>/dev/null | tr -d ' ')" == "2" ]] && ! grep -qv '^auth=yes ' "$pturns"; then ok "due: exactly two turn reports, both with the bearer token"; else bad "due: turn reports not as expected: $(cat "$pturns" 2>/dev/null)"; fi
if [[ "$(turn_field 1 phase)" == "started" && "$(turn_field 1 turn_id)" == "quality-20261222T153000-bb" && "$(turn_field 1 role)" == "quality" ]]; then ok "due: the first report is the start of the hive's turn"; else bad "due: start report: $(sed -n 1p "$pturns" 2>/dev/null)"; fi
if [[ -n "$(turn_field 1 instance)" ]]; then ok "due: the report names the worker, so the dashboard can list it while it runs"; else bad "due: the start report names no worker: $(sed -n 1p "$pturns" 2>/dev/null)"; fi
if [[ "$(turn_field 2 phase)" == "finished" && "$(turn_field 2 status)" == "ok" && "$(turn_field 2 turn_id)" == "quality-20261222T153000-bb" && "$(turn_field 2 issues_filed)" == "0" && "$(turn_field 2 issues_verified)" == "0" ]]; then ok "due: the second report is the finish, with status and issues filed"; else bad "due: finish report: $(sed -n 2p "$pturns" 2>/dev/null)"; fi
if [[ ! -e "$phome/.config/hive/role-turn-header.txt" ]]; then ok "due: the report's bearer header file is removed"; else bad "due: the report's bearer header file was left behind"; fi

if [[ "$(turn_field 1 repo)" == "myorg/repo1" ]]; then ok "due: the reports name the repository the turn focuses on"; else bad "due: focus repository not reported: $(sed -n 1p "$pturns" 2>/dev/null)"; fi

# What the turn opened: the issues it reports, and the pull requests its output
# links that this contributor created since the turn began.
pgh="$tmp/producer-gh"
mkdir -p "$pgh"
cat >"$pgh/gh" <<'STUB'
#!/bin/bash
case "$1 $2 $3" in
  "issue view 7") echo '{}' ;;
  "pr view https://github.com/myorg/repo1/pull/8") echo "octocat 2999-01-01T00:00:00Z" ;;
  "pr view https://github.com/myorg/repo1/pull/9") echo "octocat 2000-01-01T00:00:00Z" ;;
  "pr view https://github.com/myorg/repo1/pull/10") echo "somebody 2999-01-01T00:00:00Z" ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$pgh/gh"
printf 'opened https://github.com/myorg/repo1/pull/8 after https://github.com/myorg/repo1/pull/9 and https://github.com/myorg/repo1/pull/10\nFILED: myorg/repo1#7\nFILED: myorg/repo1#404\n' >"$tmp/producer-turn-output"
PATH="$pgh:$PATH" run_producer quality
rm -f "$tmp/producer-turn-output"
if [[ "$(turn_field 2 issues)" == "['myorg/repo1#7']" && "$(turn_field 2 issues_filed)" == "2" ]]; then ok "opened: the finish report names the issue that was found, and counts both"; else bad "opened: issues not as expected: $(sed -n 2p "$pturns" 2>/dev/null) $pout"; fi
if [[ "$(turn_field 2 pulls)" == "['myorg/repo1#8']" ]]; then ok "opened: only this turn's own pull request is named, not an older or somebody else's"; else bad "opened: pulls not as expected: $(sed -n 2p "$pturns" 2>/dev/null) $pout"; fi

# A failed turn is reported as it ended, and still exits 3.
: >"$tmp/producer-turn-fail"
run_producer quality
rm -f "$tmp/producer-turn-fail"
if [[ "$prc" == "3" && "$(turn_field 2 phase)" == "finished" && "$(turn_field 2 status)" == "turn_failed" ]]; then ok "failed turn: exits 3 and reports the turn finished as turn_failed"; else bad "failed turn: exit $prc reports: $(cat "$pturns" 2>/dev/null)"; fi

# A hive that cannot take the report does not fail the run.
printf '500' >"$panswer.turncode"
run_producer quality
rm -f "$panswer.turncode"
if [[ "$prc" == "0" ]] && grep -q '^PRODUCER_RESULT role=quality status=ok ' <<<"$pout" && grep -q 'could not report turn quality-20261222T153000-bb finished to the hive (http 500)' <<<"$pout"; then ok "report failure: the run still ends status=ok and says the report failed"; else bad "report failure: exit $prc: $pout"; fi

# A hive without the cadence fields (no turn_id): the run behaves as before
# and reports nothing.
printf '{"role":"quality","allowed":true}\n' >"$panswer"
run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" && ! -e "$pturns" ]] && ! grep -q 'governor:' <<<"$pout"; then ok "older hive: no turn_id, so the turn runs as before and nothing is reported"; else bad "older hive (no turn_id): exit $prc reports: $(cat "$pturns" 2>/dev/null): $pout"; fi

# Worker launcher auth (hivecommons/hive#28668): the turn's plain `gh` works
# with no token handling in the prompt. The stub launcher runs bare `gh`; a
# stub "real" gh on PATH records the token it was handed and whether the
# credential-scrub variables reached it.
ghstub="$tmp/gh-stub-bin"
mkdir -p "$ghstub"
cat >"$ghstub/gh" <<'STUB'
#!/bin/bash
echo "gh args=$* token=${GH_TOKEN:-unset} bash_env=${BASH_ENV:-unset}" >> "$GH_STUB_LOG"
STUB
chmod +x "$ghstub/gh"
cp "$pwork/hive/bin/agent-launch.sh" "$tmp/agent-launch.keep"
cat >"$pwork/hive/bin/agent-launch.sh" <<'STUB'
#!/bin/bash
gh issue view 1 --repo myorg/repo1
echo "FILED: none"
STUB
printf '{"role":"quality","allowed":true}\n' >"$panswer"
rm -f "$tmp/gh-stub.log"
rm -rf "$phome/.config"
grc=0
gout="$(env -i PATH="$ghstub:$PATH" HOME="$phome" BASH_ENV=/nonexistent GH_STUB_LOG="$tmp/gh-stub.log" \
  HIVE_PRODUCER_ROLE=quality HIVE_PRODUCER_SECRETS_DIR="$psecrets" HIVE_PRODUCER_PROMPTS_DIR="$pprompts" \
  HIVE_PRODUCER_WORK_DIR="$pwork" HIVE_PRODUCER_REPOS="myorg/repo1" HIVE_PRODUCER_TURN_TIMEOUT_S=30 \
  HIVE_URL="http://127.0.0.1:$pport" bash "$ENTRY" 2>&1)" || grc=$?
if [[ "$grc" == "0" ]] && grep -q '^gh args=issue view 1 --repo myorg/repo1 token=not-a-real-token bash_env=unset$' "$tmp/gh-stub.log"; then ok "launcher: the turn's bare gh reaches the real gh with the scoped token and no scrub hook"; else bad "launcher gh shim: exit $grc log: $(cat "$tmp/gh-stub.log" 2>/dev/null): $gout"; fi
if ! grep -q 'not-a-real-token' <<<"$gout"; then ok "launcher: the token is not printed in the run output"; else bad "launcher: the run output carries the token"; fi
mv "$tmp/agent-launch.keep" "$pwork/hive/bin/agent-launch.sh"

# -- The repository list comes from the hive (hivecommons/hive#28769) ---------
# The entry point asks GET /api/contribute/role-repos for the role's managed
# repositories and rotates over THAT list; the worker-side
# HIVE_PRODUCER_REPOS is only the fallback for a hive that cannot be reached,
# and the log says so when it is used. The default $prepos state is absent,
# so every case above ran against the fallback (the older hive) already.
printf '{"role":"quality","allowed":true}\n' >"$panswer"

# The hive serves a list of three, one of them restricted by a setting; the
# worker-side list names a different repository. The hive's list must win:
# the prompt's focus comes from it, the restricted repository is named in the
# log, and the worker-side value is not consulted.
cat >"$prepos" <<'JSON'
{"role":"quality","repos":["myorg/one","myorg/two"],
 "restricted":[{"repo":"myorg/three","setting":"paused"}]}
JSON
PRODUCER_TEST_REPOS="handkept/legacy" run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=ok ' <<<"$pout"; then ok "hive list: the turn runs on the hive's list"; else bad "hive list: exit $prc: $pout"; fi
if grep -q 'repositories from the hive: myorg/one,myorg/two' <<<"$pout"; then ok "hive list: the log names the hive's repositories"; else bad "hive list: no hive-repositories line: $pout"; fi
if grep -q 'myorg/three (paused)' <<<"$pout"; then ok "hive list: a restricted repository is named with its setting"; else bad "hive list: the restricted repository is not named: $pout"; fi
if grep -Eq 'repo myorg/(one|two) cap 2' "$phome/.config/hive/producer-prompt.md" 2>/dev/null; then ok "hive list: the prompt's focus repository comes from the hive's list"; else bad "hive list: the prompt does not carry the hive's repositories: $(cat "$phome/.config/hive/producer-prompt.md" 2>/dev/null | tr '\n' ' ')"; fi
if grep -q 'handkept/legacy' "$phome/.config/hive/producer-prompt.md" 2>/dev/null; then bad "hive list: the worker-side list leaked into the prompt"; else ok "hive list: the worker-side list is not consulted"; fi
if grep -q '^/api/contribute/role-repos?role=quality auth=yes$' "$pseen"; then ok "hive list: asks role-repos for its role with the bearer token"; else bad "hive list: role-repos request not as expected: $(cat "$pseen" 2>/dev/null)"; fi
if grep -q '^/api/contribute/producer-allowed?role=quality&repos=myorg/one,myorg/two auth=yes$' "$pseen"; then ok "hive list: the turn question names the hive's list, so repo weighting weighs it (#28991)"; else bad "hive list: producer-allowed does not name the hive's list: $(cat "$pseen" 2>/dev/null)"; fi
if [[ ! -e "$phome/.config/hive/role-repos-header.txt" ]]; then ok "hive list: the repos bearer header file is removed"; else bad "hive list: the repos bearer header file was left behind"; fi

# A fresh worker with NO worker-side list at all: the hive's list alone runs
# the turn (the acceptance case — coverage with no worker-side setting).
PRODUCER_TEST_REPOS="" run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=ok ' <<<"$pout"; then ok "hive list: no worker-side list is needed when the hive serves one"; else bad "hive list: no worker-side list: exit $prc: $pout"; fi

# The hive serves no repository for the role: an authoritative empty answer,
# so the fallback must NOT run the worker-side list (the hive may have paused
# everything). A quiet skip, like a drained run.
printf '{"role":"quality","repos":[],"restricted":[{"repo":"myorg/one","setting":"paused"},{"repo":"myorg/two","setting":"open_prs:off"}]}\n' >"$prepos"
run_producer quality
if [[ "$prc" == "0" && ! -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=no_repos ' <<<"$pout"; then ok "no repos: an empty hive answer is a quiet skip that runs nothing"; else bad "no repos: exit $prc: $pout"; fi
if grep -q 'the hive serves no repository for quality this turn' <<<"$pout"; then ok "no repos: the log says the hive covers nothing this turn"; else bad "no repos: no such line: $pout"; fi
if [[ ! -e "$phome/.config/hive/producer-prompt.md" ]]; then ok "no repos: no prompt is rendered, so the worker-side list ran nothing"; else bad "no repos: the worker-side fallback ran a turn the hive held back: $(cat "$phome/.config/hive/producer-prompt.md" | tr '\n' ' ')"; fi

# The list is unreachable and no worker-side list is set: a setup failure
# that names the HTTP code, not an unbound-variable death.
rm -f "$prepos"
printf '500' >"$prepos.code"
PRODUCER_TEST_REPOS="" run_producer quality
rm -f "$prepos.code"
if [[ "$prc" == "4" && ! -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=setup_failed reason=no-repositories-http-500$' <<<"$pout"; then ok "unreachable: no list from the hive and none worker-side is a named setup failure"; else bad "unreachable: exit $prc: $pout"; fi

# The list is unreachable but a worker-side list exists: the fallback runs
# and SAYS so in the turn's log (#28769: reported, not silently honoured).
printf '{"role":"quality","allowed":true}\n' >"$panswer"
printf '404' >"$prepos.code"
run_producer quality
rm -f "$prepos.code"
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q '^PRODUCER_RESULT role=quality status=ok ' <<<"$pout"; then ok "fallback: an unreachable list still runs the turn on the worker-side value"; else bad "fallback: exit $prc: $pout"; fi
if grep -q "repository list is unavailable (http 404); falling back to the worker-side HIVE_PRODUCER_REPOS: myorg/repo1" <<<"$pout"; then ok "fallback: the log says the worker-side list was used and why"; else bad "fallback: no fallback line: $pout"; fi

# A 200 body that is not a JSON object is a broken answer, not "covers
# nothing": the fallback runs and says so, as for an unreachable list (the
# lane worker's adapter guards the same shape with jq).
printf '[]' >"$prepos"
run_producer quality
if [[ "$prc" == "0" && -e "$tmp/producer-turn-ran" ]] && grep -q "falling back to the worker-side HIVE_PRODUCER_REPOS: myorg/repo1" <<<"$pout"; then ok "shape: a non-object answer falls back to the worker-side list, not to no_repos"; else bad "shape: exit $prc: $pout"; fi
rm -f "$prepos"

printf '\n%d passed, %d failed\n' "$pass" "$fail"
(( fail == 0 ))
