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

expect "agents without replicas are listed as-is" "quality scanner" <<'YAML'
agents:
  scanner: {backend: claude}
  quality: {backend: claude, replicas: 1}
YAML

expect "replicas: 3 adds <agent>-2 and <agent>-3" "code-reviewer code-reviewer-2 code-reviewer-3 scanner" <<'YAML'
agents:
  code-reviewer: {backend: claude, replicas: 3}
  scanner: {backend: codex}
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
# so the entrypoint pre-creates those names for every agent the lane can
# resolve to (config.ReviewerAutoscaleLane). The dashboard and the admin MCP
# can raise `max` without a restart, and the autoscaler then starts
# <lane>-<max> under the UID the entrypoint gave that name, so the names go up
# to the replica cap (config.MaxAgentReplicas, 5), never only to the `max` in
# the config at boot.
expect "autoscale max 2 provisions the lane up to the replica cap" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5 scanner" <<'YAML'
agents:
  scanner: {backend: codex}
  reviewer: {backend: claude, role: reviewer}
review:
  reviewers:
    autoscale: {enabled: true, max: 2}
YAML

expect "autoscale expands the keyword-admitted reviewer lane to the cap" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5 scanner" <<'YAML'
agents:
  scanner: {backend: codex}
  reviewer: {backend: claude, role: reviewer, replicas: 2}
review:
  reviewers:
    autoscale: {enabled: true, max: 3}
YAML

expect "autoscale with no max, declared replicas at the cap" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5" <<'YAML'
agents:
  reviewer: {backend: claude, role: reviewer, replicas: 5}
review:
  reviewers:
    autoscale: {enabled: true}
YAML

expect "autoscale honours an explicit lane agent and the replica cap" "critic critic-2 critic-3 critic-4 critic-5 scanner" <<'YAML'
agents:
  scanner: {backend: claude}
  critic: {backend: codex}
review:
  reviewer_agents: [critic]
  reviewers:
    autoscale: {enabled: true, agent: critic, max: 9}
YAML

# The lane is a reviewer the swarm dispatches to, never a role:reviewer agent
# review.reviewer_agents leaves out: its replicas could not take a review.
expect "autoscale skips a role:reviewer agent the reviewer list leaves out" "adjudicator reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5" <<'YAML'
agents:
  adjudicator: {backend: claude, role: reviewer}
  reviewer: {backend: claude, role: reviewer}
review:
  reviewer_agents: [reviewer]
  reviewers:
    autoscale: {enabled: true, max: 2}
YAML

# The dashboard can move the lane to another listed reviewer without a
# restart, so every listed reviewer gets its replica names up front.
expect "autoscale pre-creates every listed reviewer's replicas" "critic critic-2 critic-3 critic-4 critic-5 reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5 scanner" <<'YAML'
agents:
  scanner: {backend: claude}
  critic: {backend: codex}
  reviewer: {backend: claude, role: reviewer}
review:
  reviewer_agents: [reviewer, critic]
  reviewers:
    autoscale: {enabled: true, agent: reviewer, max: 3}
YAML

expect "autoscale uses the first review.reviewer_agents entry" "qa qa-2 qa-3 qa-4 qa-5" <<'YAML'
agents:
  qa: {backend: claude}
review:
  reviewer_agents: [qa]
  reviewers:
    autoscale: {enabled: true}
YAML

expect "autoscale off expands nothing extra" "reviewer reviewer-2" <<'YAML'
agents:
  reviewer: {backend: claude, role: reviewer, replicas: 2}
review:
  reviewers:
    autoscale: {enabled: false, max: 4}
YAML

expect "an empty config prints nothing" "" <<'YAML'
YAML

# #21236: scanner.autoscale grows the scanner lane to `max` at runtime, so
# the entrypoint pre-creates those names (mirrors config.ScannerAutoscaleAgent
# and DefaultScannerAutoscaleMax), independently of the reviewer lane.
expect "scanner autoscale expands to max" "reviewer scanner scanner-2 scanner-3" <<'YAML'
agents:
  scanner: {backend: claude, replicas: 1}
  reviewer: {backend: claude, role: reviewer}
scanner:
  autoscale: {enabled: true, max: 3}
YAML

expect "scanner and reviewer lanes expand independently" "reviewer reviewer-2 reviewer-3 reviewer-4 reviewer-5 scanner scanner-2" <<'YAML'
agents:
  scanner: {backend: claude}
  reviewer: {backend: claude, role: reviewer}
scanner:
  autoscale: {enabled: true, max: 2}
review:
  reviewers:
    autoscale: {enabled: true, max: 2}
YAML

expect "scanner autoscale default max is 4 and honours the replica cap" "scanner scanner-2 scanner-3 scanner-4 scanner-5" <<'YAML'
agents:
  scanner: {backend: claude, replicas: 5}
scanner:
  autoscale: {enabled: true, max: 9}
YAML

expect "scanner autoscale off expands nothing extra" "scanner scanner-2" <<'YAML'
agents:
  scanner: {backend: claude, replicas: 2}
scanner:
  autoscale: {enabled: false, max: 4}
YAML

# #16803: the runtime applies the ACMM pack from the config's acmm_level or the
# persisted level (planACMMBoot), not only HIVE_LEVEL, so pack agents need a
# pre-created token cache in all three cases.
expect "no ACMM level adds no pack agents" "scanner" <<'YAML'
agents:
  scanner: {backend: claude}
YAML

expect "config acmm_level adds the pack agents" "architect scanner strategist" <<'YAML'
acmm_level: 5
agents:
  scanner: {backend: claude}
YAML

printf '{"acmm_level": 5}\n' > "$HIVE_STATE_FILE"
expect "persisted acmm_level adds the pack agents" "architect scanner strategist" <<'YAML'
agents:
  scanner: {backend: claude}
YAML
rm -f "$HIVE_STATE_FILE"

HIVE_LEVEL=5 expect "HIVE_LEVEL adds the pack agents" "architect scanner strategist" <<'YAML'
agents:
  scanner: {backend: claude}
YAML

echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
