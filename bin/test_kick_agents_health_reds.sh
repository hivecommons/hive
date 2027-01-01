#!/usr/bin/env bash
# Contract tests for the deploy-job RED lookup in bin/kick-agents.sh.
# Run: bash bin/test_kick_agents_health_reds.sh
#
# kick-agents.sh builds the ci-maintainer kick's "URGENT — RED INDICATORS"
# preamble from dashboard/health-check.sh's JSON. For deploy jobs it reads the
# configured job names from HEALTH_DEPLOY_JOBS and looks each one up in the
# health JSON. The producer emits each job under a key with hyphens converted
# to underscores (health-check.sh: job_key=$(echo "$job_name" | tr '-' '_')),
# and the documented config shape is a hyphenated name
# (config/hive-project.yaml.example: - name: "deploy-staging"). Before #29063
# the consumer interpolated the RAW name into the jq program (".${_dk} // -1"):
# a hyphenated name is a jq COMPILE ERROR (.deploy-staging parses as
# subtraction of undefined variables), the error was hidden by 2>/dev/null and
# || echo -1, and even a correctly quoted lookup would have missed the key
# because producer and consumer spelled it differently. A red deploy job was
# therefore silently dropped from the alert the ci-maintainer agent is told to
# fix first — the indicator could never fire.
#
# kick-agents.sh itself cannot be executed in CI (it kicks real agents through
# tmux and the live hive checkout at /tmp/hive), so like
# test_agent_git_hook.sh this EXTRACTS the deploy-job block from the script
# (sed markers around the loop, asserted to have landed) and evals it with the
# same variables kick-agents.sh has at that point: _rh_json holding
# health-check.sh's output shape, HEALTH_DEPLOY_JOBS holding the configured
# array, _rh_reds accumulating the RED labels. The assertions run the real
# python3 name extraction and the real jq lookup, not a reimplementation.
#
# Doctrine (audit 6/7): every RED assertion sits next to a contrasting green
# or absent case, so a lookup that reports everything red — or nothing at all,
# the exact #29063 failure — cannot pass. Hermetic: no network, never touches
# /var/run, /data or /tmp/hive.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="${REPO_ROOT}/bin/kick-agents.sh"

PASS=0
FAIL=0

pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && echo "        $2"
  FAIL=$((FAIL + 1))
}

# A missing harness dependency must be red, not a silent exit 0 (#5388
# doctrine). ubuntu-latest ships jq and python3; the block under test needs
# both (python3 for the HEALTH_DEPLOY_JOBS name extraction, jq for the lookup).
for dep in jq python3; do
  if ! command -v "$dep" >/dev/null 2>&1; then
    echo "harness-error: $dep is required (the block under test uses it)"
    exit 1
  fi
done

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# ── Extract the deploy-job block ─────────────────────────────────────────────
# Bounded by the block's leading comment and the coverage lookup that follows
# it (dropped with sed '$d'). A refactor that moves or renames either must
# fail here loudly, not silently assert nothing.
BLOCK="$(sed -n '/^# Read deploy job names from HEALTH_DEPLOY_JOBS/,/^_rh_cvg=/p' "$SCRIPT" | sed '$d')"
if [ -z "$BLOCK" ] \
   || ! printf '%s\n' "$BLOCK" | grep -qF 'for _dk in' \
   || ! printf '%s\n' "$BLOCK" | grep -qF 'deploy:${_dk}=RED'; then
  echo "harness-error: block extraction did not land — kick-agents.sh's deploy-job loop moved; update the sed markers"
  exit 1
fi

# Run the extracted block the way kick-agents.sh runs it. HEALTH_DEPLOY_JOBS
# is a plain shell variable there (the block expands it inside the python
# double-quoted string), _rh_json holds health-check.sh's JSON, _rh_reds
# accumulates the RED labels the preamble inlines. The two disables are the
# price of eval: shellcheck cannot see the eval'd block read these.
run_block() {
  local json="$1" jobs="$2"
  (
    # shellcheck disable=SC2034  # read by the eval'd block below
    HEALTH_DEPLOY_JOBS="$jobs"
    # shellcheck disable=SC2034  # read by the eval'd block below
    _rh_json="$json"
    _rh_reds=""
    eval "$BLOCK"
    printf '%s\n' "$_rh_reds"
  )
}

# assert_reds <desc> <health json> <HEALTH_DEPLOY_JOBS> <expected _rh_reds>
assert_reds() {
  local desc="$1" json="$2" jobs="$3" expect="$4"
  local out
  out="$(run_block "$json" "$jobs")"
  if [ "$out" = "$expect" ]; then
    pass "$desc"
  else
    fail "$desc" "expected _rh_reds '${expect}', got '${out}'"
  fi
}

printf '=== kick-agents.sh deploy-job RED lookup (#29063) ===\n\n'

# ── The #29063 case: hyphenated job name, producer key with underscores ──────
# Before the fix this produced NO red at all: the jq program ".deploy-staging
# // -1" is a compile error, and the emitted key is deploy_staging anyway.
assert_reds \
  "hyphenated deploy job RED is reported (compile error + key mismatch, #29063)" \
  '{"ci":100,"deploy_staging":0}' \
  '[{"name": "deploy-staging"}]' \
  ' deploy:deploy-staging=RED'

assert_reds \
  "hyphenated deploy job green stays silent" \
  '{"ci":100,"deploy_staging":1}' \
  '[{"name": "deploy-staging"}]' \
  ''

assert_reds \
  "hyphenated deploy job absent from health JSON stays silent (no crash)" \
  '{"ci":100}' \
  '[{"name": "deploy-staging"}]' \
  ''

# ── Contrasts: the shapes that already worked before #29063 ─────────────────
assert_reds \
  "underscore-free job name RED still reported (positive control)" \
  '{"ci":100,"pokprod":0}' \
  '[{"name": "pokprod"}]' \
  ' deploy:pokprod=RED'

assert_reds \
  "plain-string HEALTH_DEPLOY_JOBS entry (not a dict) RED is reported" \
  '{"ci":100,"pokprod":0}' \
  '["pokprod"]' \
  ' deploy:pokprod=RED'

# ── Multiple jobs: only the red one appears, under its raw configured name ───
assert_reds \
  "mixed fleet reports only the red job, by its raw hyphenated name" \
  '{"ci":100,"deploy_staging":1,"deploy_prod":0}' \
  '[{"name": "deploy-staging"}, {"name": "deploy-prod"}]' \
  ' deploy:deploy-prod=RED'

# ── Empty config: no deploy jobs, nothing reported, no crash ─────────────────
assert_reds \
  "empty HEALTH_DEPLOY_JOBS reports nothing" \
  '{"ci":100,"deploy_staging":0}' \
  '[]' \
  ''

printf '\n'
if [ "$FAIL" -eq 0 ]; then
  echo "OK: ${PASS} assertion(s) passed"
  exit 0
fi
echo "FAILED: ${FAIL} assertion(s) failed, ${PASS} passed"
exit 1
