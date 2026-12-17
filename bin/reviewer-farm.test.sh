#!/bin/bash
# reviewer-farm.test.sh — tests for the local reviewer farm and its trust gate.
#
# Runs without a hive or GitHub: the gate and queue are served from local JSON
# files and the reviewer agent is a stub.
set -euo pipefail

TEST_DIR="$(cd "$(dirname "$0")" && pwd)"
FARM="$TEST_DIR/reviewer-farm.sh"
CLAIM="$TEST_DIR/reviewer-claim.sh"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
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

# ── 2. N workers cannot review one PR twice ────────────────────────────────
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

# ── 3. an already-reviewed PR is skipped ───────────────────────────────────
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
cat >"$tmp/queue-reviewed.json" <<'JSON'
{"items":[{"position":1,"repo":"acme/widget","number":8,"head_sha":"def456","reviewed":true}]}
JSON
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-reviewed.json" "$FARM" worker 3 --once >"$tmp/w3.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]]; then ok "a PR with a current verdict is skipped"; else bad "reviewed PR was claimed and reviewed"; fi
if grep -q 'found no reviewable PRs' "$tmp/w3.log"; then ok "worker reports an empty reviewable set"; else bad "worker did not report an empty reviewable set"; fi

# ── 4. a worker that finds no queue exits cleanly ──────────────────────────
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
printf '{"items":[]}\n' >"$tmp/queue-empty.json"
set +e
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-empty.json" "$FARM" worker 4 --once >"$tmp/w4.log" 2>&1
rc=$?
set -e
if [[ "$rc" == "0" ]]; then ok "worker with no queue exits 0"; else bad "worker with no queue exited $rc, want 0"; fi

# ── 5. untrusted identity is refused before any worker starts ──────────────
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
  exit 1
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

# ── 6. an allowed identity starts the requested number of workers ──────────
: >"$tmp/tmux.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 3 >"$tmp/start-ok.out" 2>&1
started="$(grep -c 'new-session' "$tmp/tmux.log" || true)"
if [[ "$started" == "3" ]]; then ok "allowed identity starts exactly N workers"; else bad "started $started workers, want 3"; fi

printf '\n%d passed, %d failed\n' "$pass" "$fail"
[[ "$fail" == "0" ]]
