#!/usr/bin/env bash
# Regression test for #29063: kick-agents.sh must normalize deploy job names
# to match dashboard/health-check.sh (tr '-' '_') and pass the key via jq --arg.
# Run: bash bin/test_kick_agents_deploy_key.sh
set -euo pipefail

PASS=0
FAIL=0
BIN_DIR="$(cd "$(dirname "$0")" && pwd)"
KICK_AGENTS="${BIN_DIR}/kick-agents.sh"
HEALTH_CHECK="${BIN_DIR}/../dashboard/health-check.sh"

pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() { echo "  FAIL: $1"; [ $# -gt 1 ] && echo "        $2"; FAIL=$((FAIL + 1)); }

if ! command -v jq >/dev/null 2>&1; then
  echo "harness-error: jq is required"
  exit 1
fi

echo "=== #29063: kick-agents.sh deploy-job RED key lookup ==="

if grep -qF "job_key=\$(echo \"\$job_name\" | tr '-' '_')" "$HEALTH_CHECK"; then
  pass "dashboard/health-check.sh normalizes deploy job keys with tr '-' '_'"
else
  fail "dashboard/health-check.sh normalizes deploy job keys with tr '-' '_'"
fi

LOOP_BODY="$(sed -n '/^for _dk in \$_deploy_job_names; do$/,/^done$/p' "$KICK_AGENTS" | tr -d '\r')"
if [ -z "$LOOP_BODY" ]; then
  fail "extracted deploy-job lookup loop from kick-agents.sh"
  echo "=== $PASS passed, $FAIL failed ==="
  exit 1
fi

assert_case() {
  local label="$1" json="$2" names="$3" expected="$4" actual
  actual="$(_rh_json="$json" _deploy_job_names="$names" _rh_reds="" \
    bash -c 'set -uo pipefail; eval "$1"; printf "%s" "$_rh_reds"' _ "$LOOP_BODY")"
  if [ "$actual" = "$expected" ]; then
    pass "$label"
  else
    fail "$label" "expected '$expected', got '$actual'"
  fi
}

assert_case "hyphenated failing deploy job triggers RED" \
  '{"deploy_staging":0}' "deploy-staging" " deploy:deploy-staging=RED"
assert_case "multi-hyphen failing deploy job triggers RED" \
  '{"deploy_pok_prod":0}' "deploy-pok-prod" " deploy:deploy-pok-prod=RED"
assert_case "hyphenated passing deploy job stays green" \
  '{"deploy_prod":1}' "deploy-prod" ""
assert_case "missing deploy job key does not trigger false RED" \
  '{}' "deploy-canary" ""
assert_case "mixed deploy jobs report only failing job" \
  '{"deploy_staging":0,"deploy_prod":1}' "deploy-staging deploy-prod" " deploy:deploy-staging=RED"
assert_case "non-hyphenated failing deploy job triggers RED" \
  '{"deploy":0}' "deploy" " deploy:deploy=RED"

echo
echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ] || exit 1
