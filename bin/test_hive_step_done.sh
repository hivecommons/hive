#!/usr/bin/env bash
# Tests for sandbox and in-pod hive-step-done transports.
# Run: bash bin/test_hive_step_done.sh
set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/hive-step-done.sh"
TMPDIR_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMPDIR_ROOT"' EXIT
SPOOL="$TMPDIR_ROOT/spool"
QUEUE="$TMPDIR_ROOT/queue"
KEY="0123456789abcdef0123456789abcdef"
mkdir -p "$SPOOL" "$QUEUE"
PASS=0; FAIL=0
check() {
  if [ "$2" = "$3" ]; then
    echo "  PASS: $1"; PASS=$((PASS + 1))
  else
    echo "  FAIL: $1 (want '$2', got '$3')"; FAIL=$((FAIL + 1))
  fi
}
in_sandbox() {
  env HIVE_AGENT=deps HIVE_SANDBOX_REQUEST_DIR="$SPOOL" HIVE_SANDBOX_SPOOL_KEY="$KEY" \
    HIVE_STEP_REQUEST_DIR="$QUEUE" bash "$SCRIPT" --run run-1 --step build --attempt 2 --status succeeded "$@"
}
newest() { { ls -t "$SPOOL"/deps-step-*.json 2>/dev/null || true; } | { grep -v '\.result\.json$' || true; } | head -1; }

# A timeout leaves the signed request queued, even if a pod queue exists.
rc=0; in_sandbox --result 'done' --timeout 0 >/dev/null 2>&1 || rc=$?
check 'timeout fails' 1 "$rc"
REQ="$(newest)"
check 'sandbox takes precedence over pod queue' 0 "$(find "$QUEUE" -type f | wc -l | tr -d ' ')"
if [ -n "$REQ" ]; then
  check 'signed envelope and payload' ok "$(python3 - "$REQ" "$KEY" <<'PY'
import hashlib, hmac, json, sys
env = json.load(open(sys.argv[1]))
req = json.loads(env['request'])
mac = hmac.new(sys.argv[2].encode(), ('step\n' + env['request']).encode(), hashlib.sha256).hexdigest()
expected = {'agent': 'deps', 'run': 'run-1', 'step': 'build', 'attempt': 2, 'status': 'succeeded', 'result': 'done'}
print('ok' if env['kind'] == 'step' and hmac.compare_digest(env['mac'], mac) and req == expected and sys.argv[2] not in json.dumps(env) else 'bad')
PY
)"
else
  check 'signed envelope and payload' ok missing
fi
rm -f "$SPOOL"/*.json

reply() {
  ( for _ in $(seq 1 50); do
      r="$(newest)"
      if [ -n "$r" ]; then printf '%s' "$1" > "${r%.json}.result.json"; exit 0; fi
      sleep 0.1
    done; exit 1 ) &
}
reply '{"ok":true}'
OUT="$(in_sandbox --timeout 10)"; wait
check 'success is reported' 'hive-step-done: reported' "$OUT"
rm -f "$SPOOL"/*.json
reply '{"ok":false,"error":"wrong agent"}'
rc=0; OUT="$(in_sandbox --timeout 10 2>&1)" || rc=$?; wait
check 'refusal fails' 1 "$rc"
check 'refusal explains why' 'hive-step-done: the hive refused: wrong agent' "$OUT"
rm -f "$SPOOL"/*.json

rc=0; env -u HIVE_SANDBOX_SPOOL_KEY -u HIVE_REVIEW_SPOOL_KEY HIVE_SANDBOX_REQUEST_DIR="$SPOOL" HIVE_STEP_REQUEST_DIR="$QUEUE" bash "$SCRIPT" --run r --step s --attempt 1 --status failed --timeout 0 >/dev/null 2>&1 || rc=$?
check 'missing sandbox key fails closed' 1 "$rc"
check 'missing key writes no pod request' 0 "$(find "$QUEUE" -type f | wc -l | tr -d ' ')"

# Existing pod transport remains a plain request and removes it on timeout.
rc=0; env -u HIVE_SANDBOX_REQUEST_DIR -u HIVE_SANDBOX_SPOOL_KEY -u HIVE_REVIEW_REQUEST_DIR -u HIVE_REVIEW_SPOOL_KEY HIVE_STEP_REQUEST_DIR="$QUEUE" bash "$SCRIPT" --run r --step s --attempt 1 --status failed --timeout 0 >/dev/null 2>&1 || rc=$?
check 'pod timeout fails' 1 "$rc"
check 'pod timeout removes request' 0 "$(find "$QUEUE" -type f | wc -l | tr -d ' ')"

echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
