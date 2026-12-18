#!/usr/bin/env bash
# The ttyd attach path must not hand the agent uid the hive's environment
# (GHSA-4gvf-ww8h-xwq9).
# Run: bash src/deploy/test_ttyd_attach_env_scrub.sh
#
# ttyd is started by the entrypoint, which holds the dashboard token in its
# environment; ttyd and every ttyd-tmux.sh it forks inherit it. The attach to
# an AGENT's tmux socket runs as the agent's uid through su-exec — and a uid
# can read the environment of its own processes (/proc/<pid>/environ). The
# user-session branch already scrubbed with env -i; the agent branch did not,
# so every browser terminal attach exposed the full hive environment,
# dashboard token included, to the agent being attached to.
#
# This is a static check: the su-exec agent path needs a second uid inside
# the container, which the test environments do not have. What it pins is the
# SHAPE of the attach command in the agent branch — `su-exec <spec>` must be
# followed by `env -i` and a minimal variable list, never a bare exec that
# inherits everything.
set -uo pipefail

PASS=0
FAIL=0
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() { echo "  FAIL: $1"; [ $# -gt 1 ] && echo "        $2"; FAIL=$((FAIL + 1)); }

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ATTACH="${ROOT}/src/deploy/ttyd-tmux.sh"

echo "=== the ttyd attach scrubs the environment before su-exec (GHSA-4gvf-ww8h-xwq9) ==="

if [ ! -f "$ATTACH" ]; then
  fail "locate $ATTACH" "the layout moved — this test cannot verify anything"
  echo ""
  echo "=== Results: $PASS passed, $FAIL failed ==="
  exit 1
fi
pass "attach script located"

# The agent-attach branch: the elif that su-exec's as the socket owner when
# it is not the current uid. Extracted as the attach_with call in that branch.
AGENT_ATTACH="$(grep -A 8 '^elif .*SOCK_OWNER_UID.*su-exec' "$ATTACH" | grep 'attach_with su-exec' | head -1 || true)"
if [ -z "$AGENT_ATTACH" ]; then
  fail "find the agent-attach su-exec branch" "the branch shape changed — update this test"
elif printf '%s' "$AGENT_ATTACH" | grep -q 'env -i'; then
  pass "the agent attach runs under env -i (no inherited hive environment)"
else
  fail "the agent attach runs under env -i" \
       "got: ${AGENT_ATTACH} — a bare su-exec hands the agent uid the hive's full environment"
fi

# The minimal variable list must contain PATH and TERM, like the user-session
# branch: without PATH the tmux client cannot be found.
if printf '%s' "$AGENT_ATTACH" | grep -q 'PATH=' && printf '%s' "$AGENT_ATTACH" | grep -q 'TERM='; then
  pass "the scrubbed attach keeps PATH and TERM"
else
  fail "the scrubbed attach keeps PATH and TERM" "got: ${AGENT_ATTACH}"
fi

# The two branches must not drift: the user-session attach and the agent
# attach scrub identically.
USER_ATTACH="$(grep 'attach_with su-exec .* env -i' "$ATTACH" | head -1 || true)"
if [ -n "$USER_ATTACH" ] && [ "$USER_ATTACH" = "$(grep 'attach_with su-exec .* env -i' "$ATTACH" | tail -1)" ]; then
  pass "user-session and agent attaches scrub identically"
else
  fail "user-session and agent attaches scrub identically" "the two env -i lists differ"
fi

# No attach may carry a named hive credential into the su-exec environment.
if grep -E 'attach_with su-exec' "$ATTACH" | grep -qE 'DASHBOARD|TOKEN|SECRET|KEY'; then
  fail "no attach passes a credential variable to the agent uid" \
       "an explicit credential in the su-exec env would be readable there"
else
  pass "no attach passes a credential variable to the agent uid"
fi

echo ""
echo "=== Results: $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
