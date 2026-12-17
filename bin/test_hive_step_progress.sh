#!/usr/bin/env bash
# Tests for the hive-step-progress transports.
# Run: bash bin/test_hive_step_progress.sh
set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/hive-step-progress.sh"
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
    HIVE_STEP_REQUEST_DIR="$QUEUE" bash "$SCRIPT" --run run-1 --step build --attempt 2 "$@"
}
newest() { { ls -t "$SPOOL"/deps-step-progress-*.json 2>/dev/null || true; } | { grep -v '\.result\.json$' || true; } | head -1; }

rc=0; in_sandbox --percent 101 >/dev/null 2>&1 || rc=$?
check 'percent over 100 is a usage error' 2 "$rc"
rc=0; in_sandbox >/dev/null 2>&1 || rc=$?
check 'nothing to report is a usage error' 2 "$rc"

rc=0; in_sandbox --message 'building' --percent 40 --log-url https://ci.example/1 --timeout 0 >/dev/null 2>&1 || rc=$?
check 'timeout fails' 1 "$rc"
REQ="$(newest)"
check 'sandbox takes precedence over pod queue' 0 "$(find "$QUEUE" -type f | wc -l | tr -d ' ')"
if [ -n "$REQ" ]; then
  check 'signed progress envelope' ok "$(python3 - "$REQ" "$KEY" <<'PY'
import hashlib, hmac, json, sys
env = json.load(open(sys.argv[1]))
req = json.loads(env['request'])
mac = hmac.new(sys.argv[2].encode(), ('step\n' + env['request']).encode(), hashlib.sha256).hexdigest()
expected = {'agent': 'deps', 'run': 'run-1', 'step': 'build', 'attempt': 2, 'op': 'progress',
            'message': 'building', 'percent': 40, 'log_url': 'https://ci.example/1'}
print('ok' if env['kind'] == 'step' and hmac.compare_digest(env['mac'], mac) and req == expected else 'bad')
PY
)"
else
  check 'signed progress envelope' ok missing
fi
rm -f "$SPOOL"/*.json

( for _ in $(seq 1 50); do
    r="$(newest)"
    if [ -n "$r" ]; then printf '%s' '{"ok":true}' > "${r%.json}.result.json"; exit 0; fi
    sleep 0.1
  done; exit 1 ) &
OUT="$(in_sandbox --message hi --timeout 10)"; wait
check 'success is reported' 'hive-step-progress: reported' "$OUT"

rc=0; env -u HIVE_SANDBOX_REQUEST_DIR -u HIVE_SANDBOX_SPOOL_KEY -u HIVE_REVIEW_REQUEST_DIR -u HIVE_REVIEW_SPOOL_KEY HIVE_STEP_REQUEST_DIR="$QUEUE" bash "$SCRIPT" --run r --step s --attempt 1 --message x --timeout 0 >/dev/null 2>&1 || rc=$?
check 'pod timeout fails' 1 "$rc"
check 'pod timeout removes request' 0 "$(find "$QUEUE" -type f | wc -l | tr -d ' ')"

echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
