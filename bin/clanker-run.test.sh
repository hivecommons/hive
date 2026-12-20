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

printf '\n%d passed, %d failed\n' "$pass" "$fail"
(( fail == 0 ))
