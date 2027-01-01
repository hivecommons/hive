#!/usr/bin/env bash
# #13166: the entrypoint provisions a user, private token group and token
# cache file for every name hive_collect_agent_names prints. `replicas:`
# copies (<agent>-2 .. <agent>-N) exist only in memory, so they must be
# derived from the config here or the replica can never read its token.
# Run: bash src/deploy/test_entrypoint_replica_names.sh
set -uo pipefail

PASS=0
FAIL=0
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENTRYPOINT="$HERE/entrypoint.sh"
WORK="$HERE/.test-entrypoint-replica-names-$$"

ok() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
bad() { echo "  FAIL: $1"; [ -n "${2:-}" ] && echo "        $2"; FAIL=$((FAIL + 1)); }
cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT

mkdir -p "$WORK"
HELPERS="$WORK/collect.sh"
awk '/^hive_collect_agent_names\(\) \{/{f=1} f{print} f&&/^}$/{exit}' "$ENTRYPOINT" > "$HELPERS"
if [ ! -s "$HELPERS" ]; then
  bad "hive_collect_agent_names is extractable from entrypoint.sh"
  echo "Results: $PASS passed, $FAIL failed"
  exit 1
fi
# shellcheck disable=SC1090
# Intentionally execute the extracted shipped helper.
. "$HELPERS"
unset HIVE_LEVEL
export HIVE_STATE_FILE="$WORK/hive-state.json"
export HIVE_PACK_DIRS="$WORK/packs"
mkdir -p "$HIVE_PACK_DIRS"
cat > "$HIVE_PACK_DIRS/level-5.yaml" <<'YAML'
level: 5
agents:
  - name: strategist
  - name: architect
YAML

expect() {
  local desc="$1" want="$2" cfg="$WORK/hive.yaml" got
  cat > "$cfg"
  got="$(hive_collect_agent_names "$cfg" | paste -sd' ' -)"
  if [ "$got" = "$want" ]; then
    ok "$desc"
  else
    bad "$desc" "got '$got', want '$want'"
  fi
}

expect "agents without replicas are listed as-is" "fixer quality" <<'YAML'
agents:
  fixer: {backend: claude}
  quality: {backend: claude, replicas: 1}
YAML

expect "replicas: 3 adds <agent>-2 and <agent>-3" "code-reviewer code-reviewer-2 code-reviewer-3 fixer" <<'YAML'
agents:
  code-reviewer: {backend: claude, replicas: 3}
  fixer: {backend: codex}
YAML

expect "replicas: 5 (the maximum) expands fully" "a a-2 a-3 a-4 a-5" <<'YAML'
agents:
  a: {replicas: 5}
YAML

expect "out-of-range or malformed counts expand to nothing" "a b c d" <<'YAML'
agents:
  a: {replicas: 6}
  b: {replicas: -1}
  c: {replicas: many}
  d: null
YAML

# max_agent_replicas mirrors config.MaxAgentReplicasCap: it raises the
# provisioning cap; unset, malformed or non-positive keeps the default 5.
expect "max_agent_replicas raises the provisioning cap" "a a-2 a-3 a-4 a-5 a-6 a-7 a-8" <<'YAML'
max_agent_replicas: 8
agents:
  a: {replicas: 8}
YAML

expect "max_agent_replicas still bounds out-of-range counts" "a" <<'YAML'
max_agent_replicas: 8
agents:
  a: {replicas: 9}
YAML

expect "malformed max_agent_replicas keeps the default cap" "a" <<'YAML'
max_agent_replicas: many
agents:
  a: {replicas: 6}
YAML

expect "non-positive max_agent_replicas keeps the default cap" "a a-2 a-3 a-4 a-5" <<'YAML'
max_agent_replicas: -3
agents:
  a: {replicas: 5}
YAML

expect "max_agent_replicas raises review-head provisioning too" "r r-claude-sonnet-5-5-1 r-claude-sonnet-5-5-2 r-claude-sonnet-5-5-3 r-claude-sonnet-5-5-4 r-claude-sonnet-5-5-5 r-claude-sonnet-5-5-6" <<'YAML'
max_agent_replicas: 6
agents:
  r:
    review_heads:
      - {backend: claude, model: claude-sonnet-5-5, replicas: 6}
YAML

expect "max_agent_replicas raises autoscale lane provisioning" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5 reviewer-6 reviewer-7 reviewer-8" <<'YAML'
max_agent_replicas: 8
agents:
  reviewer: {backend: claude, role: reviewer}
review:
  reviewers:
    autoscale: {enabled: true, max: 3}
YAML

expect "list-form agents expand too" "fixer fixer-2" <<'YAML'
agents:
  - name: fixer
    replicas: 2
YAML

# #13542: review_heads derive <base>-<alias>-<n>, mirroring
# config.ReviewHeadAgentName (pkg/config/review_heads_test.go uses the same cases).
expect "review_heads expand per head and replica" "code-reviewer code-reviewer-claude-sonnet-5-5-1 code-reviewer-claude-sonnet-5-5-2 code-reviewer-codex-gpt-6-sol-1 code-reviewer-sol-6-1" <<'YAML'
agents:
  code-reviewer:
    backend: claude
    review_heads:
      - {backend: claude, model: claude-sonnet-5-5, replicas: 2}
      - {backend: codex, model: gpt-6-sol}
      - {backend: codex, model: gpt-6-sol, alias: Sol_6}
YAML

expect "malformed or out-of-range heads expand to nothing" "r" <<'YAML'
agents:
  r:
    review_heads:
      - {backend: codex}
      - {backend: codex, model: m, replicas: 6}
      - not-a-head
YAML

# #14685: review.reviewers.autoscale grows the lane's base agent at runtime,
# so the entrypoint pre-creates those names (mirrors
# config.ReviewerAutoscaleAgent). #21682: `max` can be raised at runtime, so
# the lane is provisioned up to the fleet replica cap (default 5) whatever `max` says.
expect "autoscale provisions the role:reviewer lane to the replica cap" "fixer reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5" <<'YAML'
agents:
  fixer: {backend: codex}
  reviewer: {backend: claude, role: reviewer, replicas: 2}
review:
  reviewers:
    autoscale: {enabled: true, max: 3}
YAML

expect "autoscale with declared replicas at the cap" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5" <<'YAML'
agents:
  reviewer: {backend: claude, role: reviewer, replicas: 5}
review:
  reviewers:
    autoscale: {enabled: true}
YAML

expect "autoscale honours an explicit lane agent and the replica cap" "critic critic-2 critic-3 critic-4 critic-5 reviewer" <<'YAML'
agents:
  reviewer: {backend: claude, role: reviewer}
  critic: {backend: codex}
review:
  reviewers:
    autoscale: {enabled: true, agent: critic, max: 9}
YAML

expect "autoscale falls back to review.reviewer_agents[0]" "qa qa-2 qa-3 qa-4 qa-5" <<'YAML'
agents:
  qa: {backend: claude}
review:
  reviewer_agents: [qa]
  reviewers:
    autoscale: {enabled: true}
YAML

# #21682: the Settings switch, PUT /api/config/scanner and the admin MCP turn
# autoscale on without a restart (#21297, #21375), so a lane off at boot is
# provisioned too. Before the fix these printed only the declared replicas,
# and a replica started later could not read its token.
expect "reviewer autoscale off at boot still provisions the lane" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5" <<'YAML'
agents:
  reviewer: {backend: claude, role: reviewer, replicas: 2}
review:
  reviewers:
    autoscale: {enabled: false, max: 4}
YAML

expect "reviewer autoscale off falls back to review.reviewer_agents" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5" <<'YAML'
agents:
  reviewer: {backend: claude}
review:
  reviewer_agents: [reviewer]
  reviewers:
    autoscale: {enabled: false}
YAML

expect "no reviewer lane agent provisions no reviewer replicas" "fixer" <<'YAML'
agents:
  fixer: {backend: claude}
review:
  reviewers:
    autoscale: {enabled: false, agent: critic}
YAML

expect "an empty config prints nothing" "" <<'YAML'
YAML

# #21236: scanner.autoscale grows the scanner lane at runtime, so the
# entrypoint pre-creates those names (mirrors config.ScannerAutoscaleAgent),
# independently of the reviewer lane. #21682: up to the fleet replica cap,
# whatever `max` and the boot-time `enabled` say.
expect "scanner autoscale provisions to the replica cap" "fixer scanner scanner-2 scanner-3 scanner-4 scanner-5" <<'YAML'
agents:
  scanner: {backend: claude, replicas: 1}
  fixer: {backend: claude}
scanner:
  autoscale: {enabled: true, max: 3}
YAML

expect "scanner and reviewer lanes provision independently" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5 scanner scanner-2 scanner-3 scanner-4 scanner-5" <<'YAML'
agents:
  scanner: {backend: claude}
  reviewer: {backend: claude, role: reviewer}
scanner:
  autoscale: {enabled: true, max: 2}
review:
  reviewers:
    autoscale: {enabled: true, max: 2}
YAML

expect "scanner autoscale honours the replica cap" "scanner scanner-2 scanner-3 scanner-4 scanner-5" <<'YAML'
agents:
  scanner: {backend: claude, replicas: 5}
scanner:
  autoscale: {enabled: true, max: 9}
YAML

expect "scanner autoscale off at boot still provisions the lane" "scanner scanner-2 scanner-3 scanner-4 scanner-5" <<'YAML'
agents:
  scanner: {backend: claude, replicas: 2}
scanner:
  autoscale: {enabled: false, max: 4}
YAML

expect "scanner autoscale absent still provisions the lane" "scanner scanner-2 scanner-3 scanner-4 scanner-5" <<'YAML'
agents:
  scanner: {backend: claude}
YAML

expect "scanner autoscale off provisions a role:scanner lane" "scout scout-2 scout-3 scout-4 scout-5" <<'YAML'
agents:
  scout: {backend: claude, role: scanner}
YAML

# #16803: the runtime applies the ACMM pack from the config's acmm_level or the
# persisted level (planACMMBoot), not only HIVE_LEVEL, so pack agents need a
# pre-created token cache in all three cases.
expect "no ACMM level adds no pack agents" "fixer" <<'YAML'
agents:
  fixer: {backend: claude}
YAML

expect "config acmm_level adds the pack agents" "architect fixer strategist" <<'YAML'
acmm_level: 5
agents:
  fixer: {backend: claude}
YAML

printf '{"acmm_level": 5}\n' > "$HIVE_STATE_FILE"
expect "persisted acmm_level adds the pack agents" "architect fixer strategist" <<'YAML'
agents:
  fixer: {backend: claude}
YAML
rm -f "$HIVE_STATE_FILE"

HIVE_LEVEL=5 expect "HIVE_LEVEL adds the pack agents" "architect fixer strategist" <<'YAML'
agents:
  fixer: {backend: claude}
YAML

echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
