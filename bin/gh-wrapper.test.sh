#!/usr/bin/env bash
# Author: RawNuke
# Copyright (c) 2026 RawNuke. All rights reserved.
#
# Regression tests for kubestellar/hive#3072 and #3096: gh-wrapper --author gate.
# Creates a temporary copy of the wrapper with a mock gh binary so tests
# can run without requiring /usr/bin/gh.
#
# Run: bash bin/gh-wrapper.test.sh

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WRAPPER="${ROOT_DIR}/bin/gh-wrapper.sh"
WORK_DIR="${ROOT_DIR}/.gh-wrapper-test-work-$$"
MOCK_GH="${WORK_DIR}/mock-gh"
TEST_WRAPPER="${WORK_DIR}/gh-wrapper-test.sh"
PASSED=0
FAILED=0

# shellcheck disable=SC2329 # invoked via EXIT trap
cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

mkdir -p "$WORK_DIR"

cat >"$MOCK_GH" <<'MOCK'
#!/usr/bin/env bash
# Record this invocation's argv when asked. One file per argument, byte for
# byte: bodies are multi-line and contain quotes, backticks and emoji, so any
# line- or quote-based recording would corrupt exactly what the body tests
# need to read back.
if [[ -n "${MOCK_GH_ARGV_DIR:-}" ]]; then
  _n=$(( $(cat "${MOCK_GH_ARGV_DIR}/count" 2>/dev/null || echo 0) + 1 ))
  printf '%s\n' "$_n" >"${MOCK_GH_ARGV_DIR}/count"
  _d="${MOCK_GH_ARGV_DIR}/inv-${_n}"
  mkdir -p "$_d"
  printf '%s\n' "$#" >"${_d}/argc"
  _i=0
  _prev=""
  for _a in "$@"; do
    printf '%s' "$_a" >"${_d}/arg-${_i}"
    _i=$((_i + 1))
    # Read a `-F -` body the way gh does, so a second call finds stdin spent.
    if [[ "$_a" = "-" && ( "$_prev" = "-F" || "$_prev" = "--body-file" ) ]]; then
      cat >"${_d}/stdin"
    fi
    _prev="$_a"
  done
fi
if [[ "${1:-}" = "repo" && "${2:-}" = "view" ]]; then
  echo "${MOCK_GH_DEFAULT_BRANCH:-}"
  exit 0
fi
# `gh pr view … --json author|body`: the PR's author login and current body,
# for the own-PR checks on the edit path.
if [[ "${1:-}" = "pr" && "${2:-}" = "view" ]]; then
  # The `gh pr ready` check: run its real --jq program over the fixture.
  if [[ "$*" == *isDraft* ]]; then
    [[ -n "${MOCK_GH_PR_JSON:-}" ]] || exit 1
    _jq=""
    while [[ $# -gt 0 ]]; do
      [[ "$1" = "--jq" ]] && _jq="$2"
      shift
    done
    printf '%s' "$MOCK_GH_PR_JSON" | jq -r "$_jq"
    exit
  fi
  for _a in "$@"; do
    case "$_a" in
      author) echo "${MOCK_GH_PR_AUTHOR:-}"; exit 0 ;;
      body) [[ -n "${MOCK_GH_PR_BODY_FILE:-}" ]] && cat "$MOCK_GH_PR_BODY_FILE"; exit 0 ;;
    esac
  done
  exit 0
fi
if [[ "${MOCK_GH_FAIL_ADD_LABEL:-}" = "true" ]]; then
  for _a in "$@"; do
    if [[ "$_a" = "--add-label" ]]; then
      echo "mock: could not add label: 'contributor/test-contributor' not found" >&2
      exit 1
    fi
  done
fi
# `gh api graphql`: the pre-create cover query (hivecommons/hive#26157). One
# TSV row per open pull request that closes the task's issue.
if [[ "${1:-}" = "api" && "${2:-}" = "graphql" ]]; then
  if [[ "${MOCK_GH_COVER_FAIL:-}" = "true" ]]; then
    echo "mock: HTTP 502" >&2
    exit 1
  fi
  printf '%b' "${MOCK_GH_COVER_ROWS:-}"
  exit 0
fi
if [[ "${1:-}" = "api" && "${2:-}" = "user" ]]; then
  if [[ "${MOCK_GH_FAIL_IDENTITY:-}" = "true" ]]; then
    echo "mock identity failure" >&2
    exit 42
  fi
  echo "${MOCK_GH_LOGIN:-test-bot[bot]}"
  exit 0
fi
exit 0
MOCK
chmod +x "$MOCK_GH"

# Point the wrapper at the mock gh via the HIVE_GH_WRAPPER_REAL_GH override
# (exported below) rather than rewriting REAL_GH with sed — the override is the
# supported seam for pointing the wrapper at a stub binary.
# Production deliberately has no environment-variable override for this trust
# boundary (#3249). Redirect the marker only in the temporary test copy, via a
# rewrite of the constant (portable across GNU/BSD sed).
# The write-surface enforce list (#9587) is a constant for the same reason, and
# is redirected the same way: the sandbox check must not be answerable by a
# path the enforced agent chooses.
WRITE_SURFACE_FILE="${WORK_DIR}/write-surface-enforce.json"
sed -e "s|CONTRIBUTOR_MODE_MARKER=\"/etc/hive/contributor-mode\"|CONTRIBUTOR_MODE_MARKER=\"${WORK_DIR}/contributor-marker\"|" \
    -e "s|WRITE_SURFACE_ENFORCE_FILE=\"/var/run/hive-metrics/write-surface-enforce.json\"|WRITE_SURFACE_ENFORCE_FILE=\"${WRITE_SURFACE_FILE}\"|" \
    "$WRAPPER" >"$TEST_WRAPPER"
if ! grep -q "CONTRIBUTOR_MODE_MARKER=\"${WORK_DIR}/contributor-marker\"" "$TEST_WRAPPER"; then
  echo "FATAL: failed to redirect CONTRIBUTOR_MODE_MARKER in the test copy — wrapper constant changed?" >&2
  exit 1
fi
if ! grep -q "WRITE_SURFACE_ENFORCE_FILE=\"${WRITE_SURFACE_FILE}\"" "$TEST_WRAPPER"; then
  echo "FATAL: failed to redirect WRITE_SURFACE_ENFORCE_FILE in the test copy — wrapper constant changed?" >&2
  exit 1
fi
chmod +x "$TEST_WRAPPER"

export GH_TOKEN="test-token-mock"
# The production wrapper fails closed without its per-agent scoped token file.
# Exercise the author gate behind that boundary instead of accidentally passing
# cases because the earlier token-delivery guard rejected every invocation.
TOKEN_CACHE="${WORK_DIR}/scoped-token"
printf '%s\n' "test-token-mock" >"$TOKEN_CACHE"
export HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE"
# All _run_test* invocations inherit this, so the wrapper resolves REAL_GH to the
# mock instead of the real /opt/hive/bin/gh-real (absent in CI).
export HIVE_GH_WRAPPER_REAL_GH="${MOCK_GH}"

_run_test() {
  local expected_rc="$1"
  local desc="$2"
  shift 2

  local output rc=0
  rm -f "${WORK_DIR}/contributor-marker"
  output="$(env \
    HIVE_AGENT="scanner" \
    HIVE_AGENT_DISPLAY_NAME="scanner" \
    HIVE_AGENT_ID="scanner" \
    MOCK_GH_LOGIN="${MOCK_GH_LOGIN:-test-bot[bot]}" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

# _run_test with the output checked too: the staff-agent enumeration denial
# must name the reads that still work.
_run_test_staff_gate() {
  local expected_rc="$1" want_match="$2" want_absent="$3" desc="$4"
  shift 4

  local output rc=0
  rm -f "${WORK_DIR}/contributor-marker"
  output="$(env \
    HIVE_AGENT="ci-maintainer" \
    HIVE_AGENT_DISPLAY_NAME="ci-maintainer" \
    HIVE_AGENT_ID="ci-maintainer" \
    MOCK_GH_LOGIN="${MOCK_GH_LOGIN:-test-bot[bot]}" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [[ "$want_match" != "-" ]] && ! grep -qE -- "$want_match" <<<"$output"; then
    echo "FAIL: $desc"
    echo "  expected output to match /${want_match}/"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [[ "$want_absent" != "-" ]] && grep -qE -- "$want_absent" <<<"$output"; then
    echo "FAIL: $desc"
    echo "  expected output NOT to match /${want_absent}/"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_run_test_spoof() {
  local expected_rc="$1"
  local desc="$2"
  shift 2

  local output rc=0
  rm -f "${WORK_DIR}/contributor-marker"
  output="$(env \
    HIVE_AGENT="octocat" \
    HIVE_AGENT_DISPLAY_NAME="octocat" \
    HIVE_AGENT_ID="scanner" \
    MOCK_GH_LOGIN="scanner[bot]" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_run_test_identity_failure() {
  local expected_rc="$1"
  local desc="$2"
  shift 2

  local output rc=0
  rm -f "${WORK_DIR}/contributor-marker"
  output="$(env \
    HIVE_AGENT="scanner" \
    HIVE_AGENT_DISPLAY_NAME="scanner" \
    HIVE_AGENT_ID="scanner" \
    MOCK_GH_FAIL_IDENTITY="true" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_run_test_cached_env_spoof() {
  local expected_rc="$1"
  local desc="$2"
  shift 2

  local output rc=0
  rm -f "${WORK_DIR}/contributor-marker"
  output="$(env \
    HIVE_AGENT="scanner" \
    HIVE_AGENT_DISPLAY_NAME="scanner" \
    HIVE_AGENT_ID="scanner" \
    HIVE_AUTH_LOGIN_CACHED="octocat" \
    MOCK_GH_LOGIN="test-bot[bot]" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_run_test_contributor() {
  local expected_rc="$1"
  local desc="$2"
  shift 2

  local output rc=0
  touch "${WORK_DIR}/contributor-marker"
  output="$(env \
    HIVE_CONTRIBUTOR_MODE="true" \
    HIVE_CONTRIBUTOR_USERNAME="test-contributor" \
    HIVE_AGENT="scanner" \
    HIVE_AGENT_DISPLAY_NAME="scanner" \
    HIVE_AGENT_ID="scanner" \
    MOCK_GH_LOGIN="${MOCK_GH_LOGIN:-test-bot[bot]}" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?
  rm -f "${WORK_DIR}/contributor-marker"

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

# Like _run_test_contributor, but also asserts WHICH gate answered.
#
# Exit code alone cannot tell "blocked by the gh auth gate" from "blocked by the
# surface allowlist" — both are 1 — and that distinction is the entirety of
# kubestellar/hive#6659. A test that only checked the code would have passed
# throughout the bug's life and would pass again if it came back.
#
# want_match / want_absent are grep -E patterns; pass "-" to skip either.
#
# HERMETIC AGENT NAME, deliberately. These cases run `pr create` / `issue
# create`, which are the first in this file to reach the mode gate — and that
# gate reads `/tmp/.hive-mode-<agent-name>`, a world-writable path named after
# the agent. On a machine that happens to have `/tmp/.hive-mode-scanner` (a
# developer box or CI runner that has also run a hive), the shared "scanner"
# name the helpers above use silently supplies a MODE and the create is refused
# by ADVISORY rather than reaching the gate under test. A name nothing else
# writes, plus an explicit empty mode and ACMM level 0, reproduces what a real
# contributor container actually has.
GATE_AGENT="ghwrapper-test-6659-$$"
_run_test_contributor_gate() {
  local expected_rc="$1" want_match="$2" want_absent="$3" desc="$4"
  shift 4

  local output rc=0
  touch "${WORK_DIR}/contributor-marker"
  output="$(env \
    HIVE_CONTRIBUTOR_MODE="true" \
    HIVE_CONTRIBUTOR_USERNAME="test-contributor" \
    HIVE_AGENT="$GATE_AGENT" \
    HIVE_AGENT_DISPLAY_NAME="$GATE_AGENT" \
    HIVE_AGENT_ID="$GATE_AGENT" \
    HIVE_AGENT_MODE="" \
    HIVE_ACMM_LEVEL="0" \
    MOCK_GH_LOGIN="${MOCK_GH_LOGIN:-test-bot[bot]}" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?
  rm -f "${WORK_DIR}/contributor-marker"

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [[ "$want_match" != "-" ]] && ! grep -qE "$want_match" <<<"$output"; then
    echo "FAIL: $desc"
    echo "  expected output to match /${want_match}/"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [[ "$want_absent" != "-" ]] && grep -qE "$want_absent" <<<"$output"; then
    echo "FAIL: $desc"
    echo "  expected output NOT to match /${want_absent}/"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_run_test_env_only() {
  local expected_rc="$1"
  local desc="$2"
  shift 2

  local output rc=0
  rm -f "${WORK_DIR}/contributor-marker"
  touch "${WORK_DIR}/untrusted-contributor-marker"
  output="$(env \
    HIVE_CONTRIBUTOR_MODE="true" \
    HIVE_CONTRIBUTOR_MODE_MARKER="${WORK_DIR}/untrusted-contributor-marker" \
    HIVE_AGENT="scanner" \
    HIVE_AGENT_DISPLAY_NAME="scanner" \
    HIVE_AGENT_ID="scanner" \
    MOCK_GH_LOGIN="${MOCK_GH_LOGIN:-test-bot[bot]}" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?
  rm -f "${WORK_DIR}/untrusted-contributor-marker"

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_run_test_marker_only() {
  local expected_rc="$1"
  local desc="$2"
  shift 2

  local output rc=0
  touch "${WORK_DIR}/contributor-marker"
  output="$(env \
    HIVE_AGENT="scanner" \
    HIVE_AGENT_DISPLAY_NAME="scanner" \
    HIVE_AGENT_ID="scanner" \
    MOCK_GH_LOGIN="${MOCK_GH_LOGIN:-test-bot[bot]}" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || rc=$?
  rm -f "${WORK_DIR}/contributor-marker"

  if [[ "$rc" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $rc"
    echo "  output: $output"
    FAILED=$((FAILED + 1))
    return 1
  fi

  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

echo "=== Non-contributor agent tests ==="

_run_test 1 "issue list without --author (blocked)" \
  issue list --repo test/repo

_run_test 1 "pr list without --author (blocked)" \
  pr list --repo test/repo

_run_test 1 "issue list --author foreign-user (blocked)" \
  issue list --repo test/repo --author foreign-user

_run_test 1 "issue list with global --repo before subcommand and --author foreign-user (blocked)" \
  --repo test/repo issue list --author foreign-user

_run_test 1 "pr list with global -R before subcommand and --author foreign-user (blocked)" \
  -R test/repo pr list --author foreign-user

_run_test 1 "issue list -A foreign-user (blocked, short author flag)" \
  issue list --repo test/repo -A foreign-user

_run_test 1 "issue list duplicate --author with unsafe effective author (blocked)" \
  issue list --repo test/repo --author @me --author octocat

_run_test 1 "pr list --author=foreign-user (blocked, equals form)" \
  pr list --repo test/repo --author=foreign-user

_run_test 0 "issue list --author test-bot[bot] (allowed, exact match)" \
  issue list --repo test/repo --author "test-bot[bot]"

_run_test 0 "pr list --author=test-bot[bot] (allowed, equals form)" \
  pr list --repo test/repo --author="test-bot[bot]"

_run_test 0 "issue list --author test-bot (allowed, without [bot] suffix)" \
  issue list --repo test/repo --author test-bot

_run_test 0 "issue list with global -R before subcommand and --author test-bot (allowed)" \
  -R test/repo issue list --author test-bot

_run_test 0 "issue list -A test-bot (allowed, short author flag)" \
  issue list --repo test/repo -A test-bot

_run_test 0 "issue list duplicate --author with safe effective author (allowed)" \
  issue list --repo test/repo --author octocat --author @me

_run_test 0 "issue list --author @me (allowed, server-side token identity)" \
  issue list --repo test/repo --author @me

_run_test 0 "issue list --author TEST-BOT (allowed, case-insensitive without [bot] suffix)" \
  issue list --repo test/repo --author TEST-BOT

_run_test 0 "issue list --author test-bot[bot] with spoofed HIVE_AGENT (allowed by token identity)" \
  issue list --repo test/repo --author "test-bot[bot]"

_run_test 1 "issue list --author scanner from HIVE_AGENT env (blocked)" \
  issue list --repo test/repo --author scanner

_run_test_spoof 1 "issue list --author octocat with spoofed HIVE_AGENT (blocked)" \
  issue list --repo test/repo --author octocat

_run_test_identity_failure 1 "issue list --author test-bot[bot] when identity lookup fails (blocked)" \
  issue list --repo test/repo --author "test-bot[bot]"

_run_test_cached_env_spoof 1 "issue list --author env-seeded identity cache octocat (blocked)" \
  issue list --repo test/repo --author octocat

echo ""
echo "=== Staff agents may list merged PRs; the denial names the reads that work ==="

# Danathar/dns-failover#152: ci-maintainer could not run the repo's agent audit
# (`gh pr list --state merged --json ... | node scripts/ai-audit-report.mjs`)
# and parked "say which PR it flags" for the owner. Merged PRs are history,
# not a work queue.
ENUM_DENY='reason=enumeration_disabled'
_run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list --state merged --json (allowed: the audit script's input)" \
  pr list --repo test/repo --state merged --limit 500 --json number,title,body,author,mergedBy,baseRefName,mergedAt
_run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list --state=merged (allowed, equals form)" \
  pr list --repo test/repo --state=merged
_run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list -s merged (allowed, short flag)" \
  pr list --repo test/repo -s merged
_run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list -sMERGED (allowed, attached short flag, any case)" \
  pr list --repo test/repo -sMERGED
_run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list -R before the subcommand --state merged (allowed)" \
  -R test/repo pr list --state merged
_run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list --state open --state merged (allowed: the last --state wins, as in gh)" \
  pr list --repo test/repo --state open --state merged

# Everything that could still reach open work stays refused.
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state open (blocked)" \
  pr list --repo test/repo --state open
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state all (blocked)" \
  pr list --repo test/repo --state all
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state closed (blocked: closed-unmerged can be reopened work)" \
  pr list --repo test/repo --state closed
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state merged --state open (blocked: the last --state wins)" \
  pr list --repo test/repo --state merged --state open
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state merged --search 'is:open' (blocked: search qualifiers bypass --state)" \
  pr list --repo test/repo --state merged --search 'is:open'
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state merged -S review (blocked: short search flag)" \
  pr list --repo test/repo --state merged -S review
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state merged --search=x (blocked: equals search flag)" \
  pr list --repo test/repo --state merged --search=x
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list --state open statusCheckRollup with HIVE_BASELINE_CHECK=1 (allowed: baseline helper's sibling lookup)" \
  pr list --repo test/repo --state open --limit 100 --json number,headRefOid,isCrossRepository,statusCheckRollup
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list with baseRefName and HIVE_BASELINE_CHECK=1 (allowed: siblings are filtered by base, #20654)" \
  pr list --repo test/repo --state open --limit 100 --json number,headRefOid,isCrossRepository,baseRefName,statusCheckRollup
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list -R before the subcommand, equals/short forms with HIVE_BASELINE_CHECK=1 (allowed: same projection)" \
  -R test/repo pr list --state=open -L50 --json=number,statusCheckRollup
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state open --search with HIVE_BASELINE_CHECK=1 (blocked)" \
  pr list --repo test/repo --state open --search foo
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --label actionable with HIVE_BASELINE_CHECK=1 (blocked: flag outside the allowlist)" \
  pr list --repo test/repo --state open --label actionable --limit 100 --json number,headRefOid,isCrossRepository,statusCheckRollup
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --json number,title,statusCheckRollup with HIVE_BASELINE_CHECK=1 (blocked: field outside the projection)" \
  pr list --repo test/repo --state open --limit 100 --json number,title,statusCheckRollup
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --json title --json number with HIVE_BASELINE_CHECK=1 (blocked: gh accumulates repeated --json, every occurrence is checked)" \
  pr list --repo test/repo --state open --limit 100 --json title --json number
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 0 "-" "$ENUM_DENY" "pr list --json number --json statusCheckRollup with HIVE_BASELINE_CHECK=1 (allowed: repeated --json, all fields in the projection)" \
  pr list --repo test/repo --state open --limit 100 --json number --json statusCheckRollup
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --limit 500 with HIVE_BASELINE_CHECK=1 (blocked: over the helper's 100)" \
  pr list --repo test/repo --state open --limit 500 --json number,headRefOid,isCrossRepository,statusCheckRollup
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state open without --json with HIVE_BASELINE_CHECK=1 (blocked: no projection)" \
  pr list --repo test/repo --state open --limit 100
HIVE_BASELINE_CHECK=1 _run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state all with HIVE_BASELINE_CHECK=1 (blocked: --state open required)" \
  pr list --repo test/repo --state all --limit 100 --json number,statusCheckRollup
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state open --json statusCheckRollup without HIVE_BASELINE_CHECK (blocked)" \
  pr list --repo test/repo --state open --json statusCheckRollup
_run_test_staff_gate 1 "$ENUM_DENY" "-" "pr list --state with no value (blocked)" \
  pr list --repo test/repo --state
_run_test_staff_gate 1 "$ENUM_DENY" "-" "issue list --state merged (blocked: issues are never merged)" \
  issue list --repo test/repo --state merged
_run_test_staff_gate 1 "author_mismatch" "-" "pr list --state merged --author foreign-user (still the --author gate)" \
  pr list --repo test/repo --state merged --author foreign-user

# The denial names the reads that still work, so "listing is blocked" is not
# read as "no way to look up merged PRs".
_run_test_staff_gate 1 "gh pr list --state merged' \\(merged PRs only" "-" "denial names the merged-PR listing" \
  pr list --repo test/repo
_run_test_staff_gate 1 "gh search prs\\|issues --repo <owner/repo> <terms>' without --author" "-" "denial names authorless search" \
  pr list --repo test/repo
_run_test_staff_gate 1 "gh api repos/<owner/repo>/pulls\\?state=closed' \\(GET\\)" "-" "denial names the GET api read" \
  issue list --repo test/repo

# ...and those reads really are allowed.
_run_test_staff_gate 0 "-" "BLOCKED" "authorless search prs --merged (allowed, as the denial says)" \
  search prs --repo test/repo --merged audit
_run_test_staff_gate 0 "-" "BLOCKED" "GET api repos/<o>/<r>/pulls?state=closed (allowed, as the denial says)" \
  api 'repos/test/repo/pulls?state=closed&per_page=100'

echo ""
echo "=== Contributor mode tests ==="

_run_test_contributor 0 "issue list contributor mode (allowed without --author)" \
  issue list --repo test/repo

_run_test_contributor 0 "pr list contributor mode (allowed without --author)" \
  pr list --repo test/repo

_run_test_contributor 1 "issue list contributor mode --author octocat (blocked)" \
  issue list --repo test/repo --author octocat

_run_test_contributor 1 "issue list contributor mode -A octocat (blocked)" \
  issue list --repo test/repo -A octocat

_run_test_contributor 1 "issue list contributor mode global -R --author octocat (blocked)" \
  -R test/repo issue list --author octocat

_run_test_contributor 1 "issue list contributor mode duplicate --author with unsafe effective author (blocked)" \
  issue list --repo test/repo --author @me --author octocat

_run_test_contributor 0 "issue list contributor mode --author @me (allowed)" \
  issue list --repo test/repo --author @me

_run_test_contributor 0 "issue list contributor mode --author token login (allowed)" \
  issue list --repo test/repo --author test-bot

_run_test_contributor 1 "issue list contributor mode --author unverified contributor username (blocked)" \
  issue list --repo test/repo --author test-contributor

MOCK_GH_LOGIN="test-contributor" _run_test_contributor 0 "issue list contributor mode --author verified contributor token login (allowed)" \
  issue list --repo test/repo --author test-contributor

echo ""
echo "=== gh auth gate matches the SUBCOMMAND, not the argv text (#6659) ==="

# The gate used to be `case "$*" in *"auth "*)` — a substring match over the
# FLATTENED argument string — so any gh call whose arguments merely MENTIONED
# authentication was refused. The reported failure: a contributor finished a
# [sec-check] task about keeping a registry token out of skopeo's argv (the fix
# replaces --creds with an auth FILE), and could not open the PR, because the
# body said "auth file". Work done, pushed, slot held, nothing landed.
AUTH_GATE='gh auth is disabled for contributor agents'

_run_test_contributor_gate 0 "-" "$AUTH_GATE" \
  "pr create whose body says 'auth file' is NOT blocked (the reported failure)" \
  pr create --repo test/repo --title 'sec: keep nightly registry token out of skopeo argv' \
  --body 'skopeo --creds puts the token in argv. Use an auth file instead.'

_run_test_contributor_gate 0 "-" "$AUTH_GATE" \
  "issue create with 'auth' in both title and body is NOT blocked" \
  issue create --repo test/repo --title 'auth bug' --body 'gh auth login fails here'

# The trailing space in the old pattern was load-bearing in the worst way:
# `authfile` passed and `auth file` did not. Two spellings of the same idea must
# now reach the same verdict.
_run_test_contributor_gate 0 "-" "$AUTH_GATE" \
  "a search term containing 'auth file' is NOT blocked" \
  pr list --repo test/repo --search 'auth file'
_run_test_contributor_gate 0 "-" "$AUTH_GATE" \
  "a search term containing 'authfile' is NOT blocked (same verdict as 'auth file')" \
  pr list --repo test/repo --search 'authfile'

# ...and the gate itself must still hold, in every form gh accepts.
_run_test_contributor_gate 1 "$AUTH_GATE" "-" \
  "gh auth login is still blocked" \
  auth login
_run_test_contributor_gate 1 "$AUTH_GATE" "-" \
  "gh auth token is still blocked (it would print the credential)" \
  auth token
_run_test_contributor_gate 1 "$AUTH_GATE" "-" \
  "bare 'gh auth' is still blocked" \
  auth
_run_test_contributor_gate 1 "$AUTH_GATE" "-" \
  "gh auth status with a flag after the subcommand is still blocked" \
  auth status --hostname github.com
# The N7 lesson, applied to this gate: a SEPARATED flag value does not begin
# with '-', so a parser that skipped only '-'-prefixed tokens would read
# 'github.com' as the subcommand and let the auth call through.
_run_test_contributor_gate 1 "$AUTH_GATE" "-" \
  "a value-taking flag before the subcommand does not hide 'auth'" \
  --hostname github.com auth token

# Staff agents never had this gate — theirs is the deny-by-default surface
# allowlist, which does not list 'auth' at all. Pin that removing the substring
# match did not open gh auth for them.
_run_test 1 "non-contributor gh auth token is blocked by the surface allowlist" \
  auth token

# hivecommons/hive#20040: the default policies tell agents they cannot re-run
# CI and route a re-run to a maintainer or the [shared-ci] sweep. That text is
# only true while the wrapper refuses both re-run commands; whoever adds a
# re-run route must update the policies too.
_run_test_staff_gate 1 "reason=surface_allowlist" "-" "gh run rerun --failed is refused by the surface allowlist" \
  run rerun 1 --failed
_run_test_staff_gate 1 "reason=surface_allowlist" "-" "gh workflow run is refused by the surface allowlist" \
  workflow run ci.yml

echo ""
echo "=== Marker trust boundary regression tests ==="

_run_test_env_only 1 "issue list with env mode and agent-selected marker (blocked, env vars ignored)" \
  issue list --repo test/repo

_run_test_marker_only 0 "issue list with marker present and no env var (allowed, marker alone grants contributor mode)" \
  issue list --repo test/repo

echo ""
echo "=== Identity footer injection knows every body spelling (#7937) ==="

# The wrapper used to recognise exactly two spellings of the body, --body and
# --body=, and to ADD `--body <footer>` when it saw neither. Every other
# spelling therefore reached gh with TWO body flags:
#
#   -F <file> → "specify only one of --body or --body-file"; nothing posted.
#   -b <text> → two --body flags, gh keeps the LAST, so the comment posted as
#               the footer alone and the agent's text vanished silently.
#
# These cases assert on the argv the wrapper actually hands to gh, because the
# second failure mode exits 0: a test that only checked the exit code would
# have passed throughout the bug's life and would pass again if it came back.
BODY_AGENT="ghwrapper-test-7937-$$"
CAPTURE_SEQ=0
CAPTURE_DIR=""

BODY_FILE="${WORK_DIR}/comment-body.md"
printf '%s\n' \
  'Multi-paragraph review note.' \
  '' \
  'Second paragraph with `backticks` and "quotes".' >"$BODY_FILE"
STDIN_BODY_FILE="${WORK_DIR}/stdin-body.md"
printf '%s\n' 'Body piped through stdin.' >"$STDIN_BODY_FILE"
MISSING_BODY_FILE="${WORK_DIR}/no-such-body.md"
rm -f "$MISSING_BODY_FILE"

# Run the wrapper with argv recording on, leaving the recorded invocations in
# $CAPTURE_DIR.
#
# Contributor mode deliberately: the comment and create arms relay through
# `hive-open-issue` when it is on PATH and the agent is NOT a contributor, and
# `exec`ing the relay replaces the process before the mock could record the
# rewritten argv — so on a machine that has hive installed these cases would
# measure nothing. `_inject_identity` runs BEFORE that fork, so the argv
# asserted here is the same argv the relay would have received. The hermetic
# agent name, empty mode and ACMM 0 are for the reason documented on
# GATE_AGENT above: /tmp/.hive-mode-<agent> is a world-writable path.
_capture_run() {
  local stdin_file="$1"
  shift
  CAPTURE_RC=0
  CAPTURE_SEQ=$((CAPTURE_SEQ + 1))
  CAPTURE_DIR="${WORK_DIR}/argv-${CAPTURE_SEQ}"
  mkdir -p "$CAPTURE_DIR"
  touch "${WORK_DIR}/contributor-marker"
  env \
    HIVE_CONTRIBUTOR_MODE="true" \
    HIVE_CONTRIBUTOR_USERNAME="test-contributor" \
    HIVE_AGENT="$BODY_AGENT" \
    HIVE_AGENT_DISPLAY_NAME="$BODY_AGENT" \
    HIVE_AGENT_ID="$BODY_AGENT" \
    HIVE_AGENT_MODE="" \
    HIVE_ACMM_LEVEL="0" \
    MOCK_GH_LOGIN="test-bot[bot]" \
    GH_TOKEN="test-token-mock" \
    MOCK_GH_ARGV_DIR="$CAPTURE_DIR" \
    "${CAPTURE_EXTRA_ENV[@]}" \
    bash "$TEST_WRAPPER" "$@" <"$stdin_file" >/dev/null 2>"${CAPTURE_DIR}/stderr" || CAPTURE_RC=$?
  rm -f "${WORK_DIR}/contributor-marker"
}
# Extra `NAME=value` settings for the next _capture_run calls, and the exit
# status of the last one (0 unless the wrapper refused).
CAPTURE_EXTRA_ENV=()
CAPTURE_RC=0

# Print the directory of the recorded `gh <subcmd> <action> ...` invocation.
# Matching on the first two arguments skips the wrapper's own bookkeeping
# calls (`gh api user`, `gh label create`, the post-comment `gh pr edit`).
_capture_invocation() {
  local want_sub="$1" want_act="$2" total n d
  total="$(cat "${CAPTURE_DIR}/count" 2>/dev/null || echo 0)"
  for ((n = 1; n <= total; n++)); do
    d="${CAPTURE_DIR}/inv-${n}"
    [[ -f "${d}/arg-1" ]] || continue
    if [[ "$(cat "${d}/arg-0")" == "$want_sub" && "$(cat "${d}/arg-1")" == "$want_act" ]]; then
      printf '%s' "$d"
      return 0
    fi
  done
  return 1
}

# Count the arguments gh would read as a body flag, in every spelling.
_count_body_flags() {
  local d="$1" argc i a n=0
  argc="$(cat "${d}/argc")"
  for ((i = 0; i < argc; i++)); do
    a="$(cat "${d}/arg-${i}")"
    case "$a" in
      --body|--body=*|-b|-b?*|--body-file|--body-file=*|-F|-F?*) n=$((n + 1)) ;;
    esac
    # Skip a separated value so a body that happens to start with "-b" is not
    # counted as another flag.
    case "$a" in
      --body|-b|--body-file|-F) i=$((i + 1)) ;;
    esac
  done
  printf '%s' "$n"
}

# Print the value of the first --body argument (separated or =-joined).
_capture_body() {
  local d="$1" argc i a
  argc="$(cat "${d}/argc")"
  for ((i = 0; i < argc; i++)); do
    a="$(cat "${d}/arg-${i}")"
    case "$a" in
      --body)
        if ((i + 1 < argc)); then
          cat "${d}/arg-$((i + 1))"
          return 0
        fi ;;
      --body=*) printf '%s' "${a#--body=}"; return 0 ;;
    esac
  done
  return 1
}

_show_args() {
  local d="$1" argc i
  argc="$(cat "${d}/argc")"
  for ((i = 0; i < argc; i++)); do printf '[%s] ' "$(cat "${d}/arg-${i}")"; done
}

_body_fail() {
  echo "FAIL: $1"
  shift
  local line
  for line in "$@"; do echo "  $line"; done
  FAILED=$((FAILED + 1))
}

# Assert the recorded `gh <sub> <act>` call carries exactly ONE body flag, that
# it is a --body, and that its value contains the footer plus every expected
# substring of the caller's own text.
_expect_injected_body() {
  local desc="$1" sub="$2" act="$3"
  shift 3
  local inv flags body want
  if ! inv="$(_capture_invocation "$sub" "$act")"; then
    _body_fail "$desc" "no recorded 'gh ${sub} ${act}' invocation — the call never reached gh"
    return 1
  fi
  flags="$(_count_body_flags "$inv")"
  if [[ "$flags" != "1" ]]; then
    _body_fail "$desc" "expected exactly 1 body flag, got ${flags}" "argv: $(_show_args "$inv")"
    return 1
  fi
  if ! body="$(_capture_body "$inv")"; then
    _body_fail "$desc" "the single body flag is not a --body" "argv: $(_show_args "$inv")"
    return 1
  fi
  for want in "$@" '**Hive Agent**' "$BODY_AGENT"; do
    if ! grep -qF -- "$want" <<<"$body"; then
      _body_fail "$desc" "body is missing: ${want}" "body: ${body}"
      return 1
    fi
  done
  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_capture_run /dev/null pr comment 42 --repo test/repo -F "$BODY_FILE"
_expect_injected_body "pr comment -F <file> keeps the body and adds the footer (the reported failure)" \
  pr comment 'Multi-paragraph review note.' 'Second paragraph with `backticks`'

_capture_run /dev/null pr comment 42 --repo test/repo --body-file "$BODY_FILE"
_expect_injected_body "pr comment --body-file <file> keeps the body and adds the footer" \
  pr comment 'Multi-paragraph review note.'

_capture_run /dev/null pr comment 42 --repo test/repo --body-file="$BODY_FILE"
_expect_injected_body "pr comment --body-file=<file> keeps the body and adds the footer" \
  pr comment 'Multi-paragraph review note.'

_capture_run /dev/null pr comment 42 --repo test/repo "-F${BODY_FILE}"
_expect_injected_body "pr comment -F<file> (attached short form) keeps the body and adds the footer" \
  pr comment 'Multi-paragraph review note.'

_capture_run "$STDIN_BODY_FILE" issue comment 42 --repo test/repo -F -
_expect_injected_body "issue comment -F - reads stdin once and adds the footer" \
  issue comment 'Body piped through stdin.'

_capture_run /dev/null pr comment 42 --repo test/repo -b 'Short comment via the short flag.'
_expect_injected_body "pr comment -b <text> keeps the text (it used to post the footer alone)" \
  pr comment 'Short comment via the short flag.'

_capture_run /dev/null pr comment 42 --repo test/repo -b'Attached short flag text.'
_expect_injected_body "pr comment -b<text> (attached short form) keeps the text" \
  pr comment 'Attached short flag text.'

# ── Bodies that would post nothing a reader can use (projectbluefin/testsuite) ──
# #1036/#1054/#1056 opened with the footer alone: the PR-create autoclose step
# read a `-F -` body from stdin and returned without handing it on, so
# _inject_identity found stdin empty. #1053 was blanked by the unlabeled retry
# of an edit whose labeled try had consumed stdin. #908 got a literal
# "@/tmp/issue_comment_908.txt", #838 the footer alone.
AUTOCLOSE_TASK="${WORK_DIR}/contributor-task.json"
printf '%s\n' '{"kind":"issue","repo":"test/repo","number":7}' >"$AUTOCLOSE_TASK"
CLOSES_BODY_FILE="${WORK_DIR}/closes-body.md"
printf '%s\n' 'Fix the widget.' '' 'Closes #7' >"$CLOSES_BODY_FILE"
PLAIN_BODY_FILE="${WORK_DIR}/plain-body.md"
printf '%s\n' 'Fix the widget on the release branch.' >"$PLAIN_BODY_FILE"

# Assert the last command was refused with reason=<code> and never reached gh
# as `gh <sub> <act>`.
_expect_refused() {
  local desc="$1" code="$2" sub="$3" act="$4"
  if [[ "$CAPTURE_RC" -eq 0 ]]; then
    _body_fail "$desc" "the wrapper did not refuse (exit 0)"
    return 1
  fi
  if ! grep -qF -- "reason=${code}" "${CAPTURE_DIR}/stderr"; then
    _body_fail "$desc" "stderr has no reason=${code}" "stderr: $(cat "${CAPTURE_DIR}/stderr")"
    return 1
  fi
  if _capture_invocation "$sub" "$act" >/dev/null; then
    _body_fail "$desc" "'gh ${sub} ${act}' still reached gh"
    return 1
  fi
  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

# Assert every recorded `gh <sub> <act>` call carries `want` in its --body.
_expect_every_body() {
  local desc="$1" sub="$2" act="$3" want="$4"
  local total n d body seen=0
  total="$(cat "${CAPTURE_DIR}/count" 2>/dev/null || echo 0)"
  for ((n = 1; n <= total; n++)); do
    d="${CAPTURE_DIR}/inv-${n}"
    [[ -f "${d}/arg-1" ]] || continue
    [[ "$(cat "${d}/arg-0")" == "$sub" && "$(cat "${d}/arg-1")" == "$act" ]] || continue
    seen=$((seen + 1))
    if ! body="$(_capture_body "$d")" || ! grep -qF -- "$want" <<<"$body"; then
      _body_fail "$desc" "call ${n} sent no body with: ${want}" "argv: $(_show_args "$d")"
      return 1
    fi
  done
  if [[ "$seen" -lt 2 ]]; then
    _body_fail "$desc" "expected the labeled try and the unlabeled retry, saw ${seen} call(s)"
    return 1
  fi
  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main")
_capture_run "$CLOSES_BODY_FILE" pr create --repo test/repo --title 'Fix' -F -
_expect_injected_body "pr create -F - whose body already closes the task issue keeps the body" \
  pr create 'Fix the widget.' 'Closes #7'

_capture_run "$PLAIN_BODY_FILE" pr create --repo test/repo --base release --title 'Fix' -F -
_expect_injected_body "pr create -F - to a non-default base keeps the body" \
  pr create 'Fix the widget on the release branch.'

# #24605: recognize explicit partial wording on the task's own reference line.
for partial_body in \
  'Refs #7 — partial: the docs part remains open.' \
  'Refs #7 (partial)' \
  'Refs #7 — first slice: `relay status` and `relay stop`. Still open on the issue: `relay start` (porting the container launch recipe out of the Justfile), and `drain` / `pause` / `resume` / `hand-back`, which need a control channel the relay owns in its instance directory. Listing the verbs in `hivectl capabilities` depends on #24536.' \
  'Refs #7. Still to do: advertise `github.sign_in_stdin` in `hivectl capabilities`. v6 does not have that command yet; open PR #24548 adds it.' \
  'Refs #7. Still open on the issue: listing `hive.result` in `hivectl capabilities`. The command comes in open PR #24548, and `hivectl.Features()` there is the one list to extend. The `relay` verbs come in #24545, which can wrap them with the same `reportsResult` helper.' \
  'Refs #7 — first slice: relay status and relay stop.' \
  'Refs #7 — first part: relay status.' \
  'Refs #7 — first step: relay status.' \
  'Refs #7. Still to come: relay start.' \
  'Refs #7. To do next: relay start.' \
  'Refs #7. The rest of the relay commands will ship separately.'
do
  _capture_run /dev/null pr create --repo test/repo --title 'Fix' --body "$partial_body"
  body=""
  if inv="$(_capture_invocation pr create)" && body="$(_capture_body "$inv")" && [[ "$body" == *"$partial_body"* && "$body" != *'Closes #7'* ]]; then
    echo "PASS: pr create keeps the issue open for '$partial_body'"
    PASSED=$((PASSED + 1))
  else
    _body_fail "pr create keeps the issue open for '$partial_body'" "body: ${body:-<none>}"
  fi
done

for complete_body in \
  'Refs #7' \
  'Refs #7 (reporter confirmation required).' \
  'Refs #7. The relay still reports its status.' \
  $'Refs #7\nRefs #70. Still to do: update the separate dashboard.'
do
  _capture_run /dev/null pr create --repo test/repo --title 'Fix' --body "$complete_body"
  _expect_injected_body "pr create still closes the task issue for '$complete_body' (#10826)" \
    pr create "$complete_body" 'Closes #7'
done

# No task file, so the autoclose step adds no Closes line and the create
# really has no body flag.
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${WORK_DIR}/no-such-task.json")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --fill
if [[ "$CAPTURE_RC" -eq 0 ]] && _capture_invocation pr create >/dev/null; then
  echo "PASS: pr create --fill with no body flag is not refused"
  PASSED=$((PASSED + 1))
else
  _body_fail "pr create --fill with no body flag is not refused" "rc=${CAPTURE_RC} stderr: $(cat "${CAPTURE_DIR}/stderr")"
fi
CAPTURE_EXTRA_ENV=()

# ── `gh pr ready` only on a draft that is the hive's to finish (#27622) ──
# Marking a draft ready puts it on the merge path. A worker may do that to its
# own login's draft and to nobody else's; a held, draft-first or fact-checked
# draft stays a draft.
_draft_json() { # [jq edit]
  jq -nc '{number: 9, url: "https://github.com/test/repo/pull/9", state: "OPEN",
    isDraft: true, author: {login: "someone", is_bot: false},
    labels: [{name: "do-not-merge/work-in-progress"}, {name: "size/S"}],
    body: "Fixes #7\n\n-- hive: backend=claude model=m", comments: [], reviews: []}
    | '"${1:-.}"
}
READY_NO_TASK="${WORK_DIR}/no-such-task.json"
_ready_run() { # <task file> <jq edit> [gh args...]
  local task="$1" edit="$2"
  shift 2
  [[ $# -gt 0 ]] || set -- pr ready 9 --repo test/repo
  CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${task}" "MOCK_GH_PR_JSON=$(_draft_json "$edit")")
  _capture_run /dev/null "$@"
  CAPTURE_EXTRA_ENV=()
}
_expect_readied() {
  local desc="$1"
  if [[ "$CAPTURE_RC" -eq 0 ]] && _capture_invocation pr ready >/dev/null; then
    echo "PASS: $desc"
    PASSED=$((PASSED + 1))
  else
    _body_fail "$desc" "rc=${CAPTURE_RC} stderr: $(cat "${CAPTURE_DIR}/stderr")"
  fi
}
# The mock's own login is test-bot[bot]; gh names an App "app/<slug>".
READY_OWN='.author = {login: "app/test-bot", is_bot: true}'
READY_APP='.author = {login: "app/some-hive", is_bot: true}'

_ready_run "$READY_NO_TASK" .
_expect_refused "pr ready leaves another author's draft alone, hive trailer or not" pr_ready_not_owned pr ready
_ready_run "$READY_NO_TASK" . pr ready -Rtest/repo -- 9
_expect_refused "pr ready with other argument forms is checked too" pr_ready_not_owned pr ready
_ready_run "$READY_NO_TASK" . pr --repo test/repo ready 9 --undo --undo=false
_expect_refused "pr ready --undo=false is checked like pr ready" pr_ready_not_owned pr ready
_ready_run "$READY_NO_TASK" '.author.login = "test-bot"'
_expect_refused "a user named like the App's slug is not the App" pr_ready_not_owned pr ready
_ready_run "$READY_NO_TASK" "$READY_OWN"
_expect_readied "pr ready goes through for the identity's own draft"
_ready_run "$READY_NO_TASK" "$READY_APP"
_expect_refused "another App's draft stays a draft in a contributor image, hive mark or not" pr_ready_not_owned pr ready

# The caller sets HIVE_TASK_FILE and can write the file, so a task that names
# the draft proves nothing.
READY_TASK="${WORK_DIR}/ready-task.json"
printf '%s\n' '{"kind":"issue","repo":"test/repo","number":7,"finish_pr":9}' >"$READY_TASK"
_ready_run "$READY_TASK" .
_expect_refused "a task file naming another author's draft does not open it" pr_ready_not_owned pr ready
_ready_run "$READY_TASK" "$READY_OWN"
_expect_readied "pr ready goes through for an own draft the task names"
printf '%s\n' '{"kind":"fix-pr","repo":"test/repo","number":9,"fix_prs":[{"repo":"test/repo","number":9,"reason":"own-draft-idle"}]}' >"$READY_TASK"
_ready_run "$READY_TASK" .
_expect_refused "a fix-pr task file does not open another author's draft" pr_ready_not_owned pr ready

for held_label in sentinel-alert needs-human ready-for-review decision-needed hold on-hold hold/review hive-pause/some-hive do-not-merge do-not-merge/hold Do-Not-Merge/Needs-Rebase; do
  _ready_run "$READY_NO_TASK" "$READY_OWN"' | .labels += [{name: "'"$held_label"'"}]'
  _expect_refused "an own draft labelled ${held_label} stays a draft" pr_ready_held pr ready
done
_ready_run "$READY_NO_TASK" "$READY_OWN"' | .body += "\n\n<!-- hive:draft-first -->"'
_expect_refused "a draft-first draft stays a draft" pr_ready_held pr ready
_ready_run "$READY_NO_TASK" "$READY_OWN"' | .reviews = [{body: "ok\n<!-- hive:factcheck round=1 verdict=pass head=0123456 -->"}]'
_expect_refused "a fact-checked draft stays a draft" pr_ready_held pr ready
_ready_run "$READY_NO_TASK" "$READY_OWN"' | .comments = [{body: "<!-- hive:factcheck-needs-human -->"}]'
_expect_refused "a draft the fact-check handed to a person stays a draft" pr_ready_held pr ready

_ready_run "$READY_NO_TASK" '.isDraft = false' pr ready 9 --repo test/repo --undo
_expect_refused "pr ready --undo leaves another author's pull request alone" pr_ready_not_owned pr ready
_ready_run "$READY_NO_TASK" "$READY_OWN"' | .isDraft = false | .labels += [{name: "hold"}]' pr ready 9 --repo test/repo --undo
_expect_readied "pr ready --undo goes through for an own pull request on hold"
_ready_run "$READY_NO_TASK" . pr ready 9 --repo test/repo --undo
_expect_readied "pr ready --undo on a draft is left to gh"
_ready_run "$READY_NO_TASK" '.isDraft = false'
_expect_readied "pr ready on a pull request that is no draft is left to gh"
_capture_run /dev/null pr ready 9 --repo test/repo
_expect_refused "a pull request that cannot be read stays a draft" pr_ready_unverified pr ready

# ── One issue, one pull request: the pre-create cover check (#26157) ──
# The same issue was worked twice and ended with two open pull requests. A
# contributor's `gh pr create` into its task's repository is refused when an
# OPEN pull request already closes the task's issue.
COVER_ROW='test/repo\t81\thttps://github.com/test/repo/pull/81\tfix/other-branch\n'
_expect_created() {
  local desc="$1"
  if [[ "$CAPTURE_RC" -eq 0 ]] && _capture_invocation pr create >/dev/null; then
    echo "PASS: $desc"
    PASSED=$((PASSED + 1))
  else
    _body_fail "$desc" "rc=${CAPTURE_RC} stderr: $(cat "${CAPTURE_DIR}/stderr")"
  fi
}
_expect_no_cover_read() {
  local desc="$1"
  if _capture_invocation api graphql >/dev/null; then
    _body_fail "$desc" "the cover query still reached gh"
  else
    echo "PASS: $desc"
    PASSED=$((PASSED + 1))
  fi
}

CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "MOCK_GH_COVER_ROWS=${COVER_ROW}")
_capture_run "$CLOSES_BODY_FILE" pr create --repo test/repo --title 'Fix' -F -
_expect_refused "pr create is refused when an open pull request already closes the task issue" \
  issue_covered_by_open_pr pr create
if grep -qF 'test/repo#81 https://github.com/test/repo/pull/81' "${CAPTURE_DIR}/stderr" \
  && grep -qF "HIVE_VERDICT: no_work_needed - already covered by https://github.com/test/repo/pull/81" "${CAPTURE_DIR}/stderr"; then
  echo "PASS: the cover refusal names the pull request and the verdict to report"
  PASSED=$((PASSED + 1))
else
  _body_fail "the cover refusal names the pull request and the verdict to report" "stderr: $(cat "${CAPTURE_DIR}/stderr")"
fi

# A draft the hive names in the task is where the task starts
# (hivecommons/hive#28005): it is no cover, as the prompt promises. Every other
# open pull request still is, and so is that one once it is ready for review.
RELEASED_TASK="${WORK_DIR}/released-draft-task.json"
printf '%s\n' '{"kind":"issue","repo":"test/repo","number":7,"released_drafts":[81,"82"]}' >"$RELEASED_TASK"
_cover_row() { # <repo> <number> <is a draft>
  printf '%s\\t%s\\thttps://github.com/%s/pull/%s\\tfix/idle\\t%s\\n' "$1" "$2" "$1" "$2" "$3"
}
_released_run() { # <task file> <cover rows>
  CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=$1" "MOCK_GH_DEFAULT_BRANCH=main" "MOCK_GH_COVER_ROWS=$2")
  _capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
}
_released_run "$RELEASED_TASK" "$(_cover_row test/repo 81 true)"
_expect_created "a draft the hive released the issue from does not refuse the pull request"
_released_run "$AUTOCLOSE_TASK" "$(_cover_row test/repo 81 true)"
_expect_refused "the same draft refuses it when the task does not name it" issue_covered_by_open_pr pr create
_released_run "$RELEASED_TASK" "$(_cover_row test/repo 81 false)"
_expect_refused "a released draft that is ready for review refuses it" issue_covered_by_open_pr pr create
_released_run "$RELEASED_TASK" "$(_cover_row test/repo 81 true)$(_cover_row test/repo 82 true)"
_expect_refused "another draft beside the released one refuses it" issue_covered_by_open_pr pr create
_released_run "$RELEASED_TASK" "$(_cover_row test/docs 81 true)"
_expect_refused "the same number in another repository refuses it" issue_covered_by_open_pr pr create
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "MOCK_GH_COVER_ROWS=${COVER_ROW}")

# With no --repo the create targets the clone's repository, the task's.
_capture_run /dev/null pr create --title 'Fix' --body 'Fixes #7'
_expect_refused "pr create with no --repo is judged by the task issue's cover" \
  issue_covered_by_open_pr pr create

# Cover in ANOTHER repository (a docs pull request that closes the issue).
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" 'MOCK_GH_COVER_ROWS=test/docs\t9\thttps://github.com/test/docs/pull/9\tfix/mine\n')
_capture_run /dev/null pr create --repo test/repo --head fix/mine --title 'Fix' --body 'Fixes #7'
_expect_refused "a covering pull request in another repository refuses the create, whatever its branch is called" \
  issue_covered_by_open_pr pr create

# The task's own head branch is not cover: gh answers that create itself.
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" 'MOCK_GH_COVER_ROWS=test/repo\t82\thttps://github.com/test/repo/pull/82\tfix/mine\n')
_capture_run /dev/null pr create --repo test/repo --head me:fix/mine --title 'Fix' --body 'Fixes #7'
_expect_created "pr create is not refused for the task's own head branch"

# Nothing closes the issue.
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "pr create goes through when no open pull request closes the task issue"

# An unreadable forge does not block the pull request.
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "MOCK_GH_COVER_FAIL=true" "MOCK_GH_COVER_ROWS=${COVER_ROW}")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "pr create goes through when the cover read fails"

# A pull request into another repository is not judged, and not even read.
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "MOCK_GH_COVER_ROWS=${COVER_ROW}")
_capture_run /dev/null pr create --repo test/docs --title 'Docs' --body 'Refs test/repo#7'
_expect_created "pr create into another repository is not judged by the task issue's cover"
_expect_no_cover_read "pr create into another repository makes no cover read"

# Switched off by the operator.
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "MOCK_GH_COVER_ROWS=${COVER_ROW}" "HIVE_PR_COVER_CHECK=off")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "HIVE_PR_COVER_CHECK=off disables the cover check"
_expect_no_cover_read "HIVE_PR_COVER_CHECK=off makes no cover read"

# A fix-pr task pushes to an existing pull request: nothing to check.
FIX_PR_TASK="${WORK_DIR}/fix-pr-task.json"
printf '%s\n' '{"kind":"fix-pr","repo":"test/repo","number":7}' >"$FIX_PR_TASK"
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${FIX_PR_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "MOCK_GH_COVER_ROWS=${COVER_ROW}")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "a task that is not an issue is not judged by the cover check"
_expect_no_cover_read "a task that is not an issue makes no cover read"

# No task file: nothing to check.
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${WORK_DIR}/no-such-task.json" "MOCK_GH_COVER_ROWS=${COVER_ROW}")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "pr create with no task file is not judged by the cover check"
CAPTURE_EXTRA_ENV=()

# ── Ask the hive claim before the pull request opens (hivecommons/hive#26375) ──
# The cover check above asks GitHub; this check asks the hive through the
# relay's ask directory. A refusal stops the agent with no_work_needed; a
# grant, a missing channel and an unanswered ask all let the create through.
CLAIM_ASK_DIR="${WORK_DIR}/pr-ask"
_start_fake_relay() {
  local dir="$1" answer="$2"
  # One relay at a time: a watcher left from the previous case would answer
  # this case's ask with the previous answer.
  _stop_fake_relays
  rm -f "${dir}"/ask-*.json "${dir}"/ask-*.json.result
  # A relay that answers asks: the marker file the wrapper requires, plus a
  # short-lived watcher that answers every ask file it sees. Mode 700: the
  # wrapper only trusts an ask directory its relay owns with no group or
  # other bits (hivecommons/hive#26388 review). chmod rather than
  # mkdir -m: with -p, -m reaches only the last component (SC2174).
  mkdir -p "$dir"
  chmod 700 "$dir"
  printf '%s\n' '{"pid":12345,"session":"test","at":"2026-12-23T00:00:00Z"}' >"${dir}/relay.json"
  (
    for _ in $(seq 1 100); do
      for ask in "${dir}"/ask-*.json; do
        [[ -f "$ask" ]] || continue
        printf '%s\n' "$answer" >"${ask}.result"
        rm -f "$ask"
      done
      sleep 0.1
    done
  ) &
  CLAIM_ASK_WATCHERS+=("$!")
}
_stop_fake_relays() {
  local pid
  for pid in "${CLAIM_ASK_WATCHERS[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  CLAIM_ASK_WATCHERS=()
}
CLAIM_ASK_WATCHERS=()

# A refused ask stops the create and tells the agent to report no_work_needed.
_start_fake_relay "$CLAIM_ASK_DIR" '{"allowed":false,"reason":"this worker holds no task for the issue: the claim has lapsed or was revoked"}'
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "HIVE_PR_ASK_DIR=${CLAIM_ASK_DIR}")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_refused "pr create is refused when the hive refuses the claim ask" pr_open_claim_refused pr create
if grep -qF 'HIVE_VERDICT: no_work_needed - the hive claim is not live for test/repo#7' "${CAPTURE_DIR}/stderr"; then
  echo "PASS: the claim refusal names the verdict to report"
  PASSED=$((PASSED + 1))
else
  _body_fail "the claim refusal names the verdict to report" "stderr: $(cat "${CAPTURE_DIR}/stderr")"
fi
if grep -qF 'leave it in place: the hive opens the pull request from it' "${CAPTURE_DIR}/stderr"; then
  echo "PASS: the claim refusal says to leave the pushed branch in place"
  PASSED=$((PASSED + 1))
else
  _body_fail "the claim refusal says to leave the pushed branch in place" "stderr: $(cat "${CAPTURE_DIR}/stderr")"
fi

# A granted ask lets the create through.
_start_fake_relay "$CLAIM_ASK_DIR" '{"allowed":true,"reason":""}'
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "pr create goes through when the hive grants the claim ask"

# An ask the relay never answers fails open, with a notice, once the timeout
# (shortened for the test) passes.
_stop_fake_relays
rm -rf "$CLAIM_ASK_DIR"
mkdir -p "$CLAIM_ASK_DIR"
chmod 700 "$CLAIM_ASK_DIR"
printf '%s\n' '{"pid":12345,"session":"test","at":"2026-12-23T00:00:00Z"}' >"${CLAIM_ASK_DIR}/relay.json"
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "HIVE_PR_ASK_DIR=${CLAIM_ASK_DIR}" "HIVE_PR_CLAIM_ASK_TIMEOUT=1")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "pr create goes through when the relay does not answer the claim ask"
if grep -qF 'without the claim ask' "${CAPTURE_DIR}/stderr"; then
  echo "PASS: the unanswered claim ask leaves a notice"
  PASSED=$((PASSED + 1))
else
  _body_fail "the unanswered claim ask leaves a notice" "stderr: $(cat "${CAPTURE_DIR}/stderr")"
fi

# A relay without the ask channel (no marker) does not make the create wait.
rm -rf "$CLAIM_ASK_DIR"
mkdir -p "$CLAIM_ASK_DIR"
chmod 700 "$CLAIM_ASK_DIR"
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "HIVE_PR_ASK_DIR=${CLAIM_ASK_DIR}" "HIVE_PR_CLAIM_ASK_TIMEOUT=1")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "pr create does not wait on a relay without the ask channel"

# An ask directory another local user could have pre-created (the /tmp name
# is predictable) is not a channel: the wrapper writes no ask into it and the
# create goes through rather than trusting the marker it finds there
# (hivecommons/hive#26388 review).
rm -rf "$CLAIM_ASK_DIR"
mkdir -p "$CLAIM_ASK_DIR"
chmod 700 "$CLAIM_ASK_DIR"
printf '%s\n' '{"pid":12345,"session":"test","at":"2026-12-23T00:00:00Z"}' >"${CLAIM_ASK_DIR}/relay.json"
chmod 777 "$CLAIM_ASK_DIR"
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "HIVE_PR_ASK_DIR=${CLAIM_ASK_DIR}" "HIVE_PR_CLAIM_ASK_TIMEOUT=1")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "pr create does not wait on a world-writable ask directory"
if compgen -G "${CLAIM_ASK_DIR}/ask-*.json" >/dev/null; then
  _body_fail "a world-writable ask directory is never asked" "ask files left behind"
else
  echo "PASS: a world-writable ask directory is never asked"
  PASSED=$((PASSED + 1))
fi

# A symlinked ask directory is not a channel either, however plausible the
# target looks.
rm -rf "$CLAIM_ASK_DIR" "${CLAIM_ASK_DIR}.real"
mkdir -p "${CLAIM_ASK_DIR}.real"
chmod 700 "${CLAIM_ASK_DIR}.real"
printf '%s\n' '{"pid":12345,"session":"test","at":"2026-12-23T00:00:00Z"}' >"${CLAIM_ASK_DIR}.real/relay.json"
ln -s "${CLAIM_ASK_DIR}.real" "$CLAIM_ASK_DIR"
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "HIVE_PR_ASK_DIR=${CLAIM_ASK_DIR}" "HIVE_PR_CLAIM_ASK_TIMEOUT=1")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "pr create does not wait on a symlinked ask directory"
rm -rf "$CLAIM_ASK_DIR" "${CLAIM_ASK_DIR}.real"

# Switched off by the operator, and not judged for another repository or a
# non-issue task, with no ask file left behind either way.
_start_fake_relay "$CLAIM_ASK_DIR" '{"allowed":false,"reason":"must not be asked"}'
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "HIVE_PR_ASK_DIR=${CLAIM_ASK_DIR}" "HIVE_PR_CLAIM_ASK=off")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "HIVE_PR_CLAIM_ASK=off disables the claim ask"
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${AUTOCLOSE_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "HIVE_PR_ASK_DIR=${CLAIM_ASK_DIR}")
_capture_run /dev/null pr create --repo test/docs --title 'Docs' --body 'Refs test/repo#7'
_expect_created "pr create into another repository is not judged by the claim ask"
if compgen -G "${CLAIM_ASK_DIR}/ask-*.json" >/dev/null; then
  _body_fail "pr create into another repository leaves no ask file" "ask files left behind"
else
  echo "PASS: pr create into another repository leaves no ask file"
  PASSED=$((PASSED + 1))
fi
CAPTURE_EXTRA_ENV=("HIVE_TASK_FILE=${FIX_PR_TASK}" "MOCK_GH_DEFAULT_BRANCH=main" "HIVE_PR_ASK_DIR=${CLAIM_ASK_DIR}")
_capture_run /dev/null pr create --repo test/repo --title 'Fix' --body 'Fixes #7'
_expect_created "a task that is not an issue is not judged by the claim ask"
_stop_fake_relays
CAPTURE_EXTRA_ENV=()

CAPTURE_EXTRA_ENV=("MOCK_GH_FAIL_ADD_LABEL=true")
_capture_run "$STDIN_BODY_FILE" issue edit 42 --repo test/repo -F -
_expect_every_body "issue edit -F - sends the body on the labeled try AND the unlabeled retry" \
  issue edit 'Body piped through stdin.'
CAPTURE_EXTRA_ENV=()

_capture_run /dev/null issue edit 42 --repo test/repo --body ''
_expect_refused "issue edit --body '' is refused instead of blanking the issue" blanking_edit issue edit

_capture_run /dev/null issue edit 42 --repo test/repo --body-file /dev/null
_expect_refused "issue edit --body-file <empty file> is refused" blanking_edit issue edit

_capture_run /dev/null issue comment 42 --repo test/repo --body '@/tmp/issue_comment_908.txt'
_expect_refused "issue comment --body @<path> is refused, not posted literally" body_file_reference issue comment

_capture_run /dev/null issue comment 42 --repo test/repo
_expect_refused "issue comment with no body is refused instead of posting the footer alone" empty_body issue comment

_capture_run /dev/null pr comment 42 --repo test/repo --body $'  \n\t '
_expect_refused "pr comment with a whitespace-only body is refused" empty_body pr comment

_capture_run /dev/null issue create --repo test/repo --title 'Thing'
_expect_refused "a contributor's issue create with no body is refused" empty_body issue create

_capture_run /dev/null pr review 42 --repo test/repo --approve
if [[ "$CAPTURE_RC" -eq 0 ]] && ! grep -qF 'reason=empty_body' "${CAPTURE_DIR}/stderr"; then
  echo "PASS: pr review --approve with no body is not refused"
  PASSED=$((PASSED + 1))
else
  _body_fail "pr review --approve with no body is not refused" "rc=${CAPTURE_RC} stderr: $(cat "${CAPTURE_DIR}/stderr")"
fi

# hivecommons/hive#12539: the hive id travels in the body as the origin
# marker, never as a hive/<id> label. The footer still prints the Instance.
_origin_run() {
  local stdin_file="$1"
  shift
  CAPTURE_SEQ=$((CAPTURE_SEQ + 1))
  CAPTURE_DIR="${WORK_DIR}/argv-${CAPTURE_SEQ}"
  mkdir -p "$CAPTURE_DIR"
  touch "${WORK_DIR}/contributor-marker"
  env \
    HIVE_CONTRIBUTOR_MODE="true" \
    HIVE_CONTRIBUTOR_USERNAME="test-contributor" \
    HIVE_AGENT="$BODY_AGENT" \
    HIVE_AGENT_DISPLAY_NAME="$BODY_AGENT" \
    HIVE_AGENT_ID="$BODY_AGENT" \
    HIVE_AGENT_MODE="" \
    HIVE_ACMM_LEVEL="0" \
    HIVE_ID="hosted-test-12539" \
    MOCK_GH_LOGIN="test-bot[bot]" \
    GH_TOKEN="test-token-mock" \
    MOCK_GH_ARGV_DIR="$CAPTURE_DIR" \
    bash "$TEST_WRAPPER" "$@" <"$stdin_file" >/dev/null 2>&1 || true
  rm -f "${WORK_DIR}/contributor-marker"
}
_origin_run /dev/null pr comment 42 --repo test/repo -b 'Origin marker check.'
_expect_injected_body "pr comment with HIVE_ID carries the origin marker and the Instance footer" \
  pr comment 'Origin marker check.' '**Instance:** `hosted-test-12539`' '<!-- hive:origin hive=hosted-test-12539 at='
_origin_all_args="$(for d in "${CAPTURE_DIR}"/inv-*/; do [ -f "${d}/argc" ] && _show_args "$d"; done)"
if ! grep -qF '[comment]' <<<"$_origin_all_args"; then
  echo "FAIL: origin-marker run recorded no gh invocations"
  FAILED=$((FAILED + 1))
elif grep -qF 'hive/hosted-test-12539' <<<"$_origin_all_args"; then
  echo "FAIL: the retired hive/<id> label is still written or created"
  echo "  argv: $_origin_all_args"
  FAILED=$((FAILED + 1))
else
  echo "PASS: no gh call writes or creates the retired hive/<id> label"
  PASSED=$((PASSED + 1))
fi

# Both formats retain the origin marker as the final line.
_origin_inv="$(_capture_invocation pr comment)"
_origin_body="$(_capture_body "$_origin_inv")"
if [[ "$_origin_body" == *'🐝 **Hive Agent**:'* ]]; then
  echo "PASS: identity footer defaults to the emoji form"
  PASSED=$((PASSED + 1))
else
  _body_fail "identity footer defaults to the emoji form" "body: $_origin_body"
fi

HIVE_PLAIN_TEXT_AGENT_FOOTER=true _origin_run /dev/null pr comment 42 --repo test/repo -b 'Plain footer check.'
_plain_inv="$(_capture_invocation pr comment)"
_plain_body="$(_capture_body "$_plain_inv")"
if [[ "$_plain_body" == *'**Hive Agent**:'* && "$_plain_body" != *'🐝'* && "${_plain_body##*$'\n'}" == '<!-- hive:origin hive=hosted-test-12539 at='*' -->' ]]; then
  echo "PASS: plain identity footer has no emoji and ends with the origin marker"
  PASSED=$((PASSED + 1))
else
  _body_fail "plain identity footer has no emoji and ends with the origin marker" "body: $_plain_body"
fi

# A long-lived contributor session reads the latest assignment, not its
# inherited environment. One-shot children must ignore that shared file.
_footer_file="${WORK_DIR}/contributor-footer"
printf 'true\n' > "$_footer_file"
HIVE_AGENT_SESSION=footer-test HIVE_CONTRIBUTOR_FOOTER_FILE="$_footer_file" HIVE_PLAIN_TEXT_AGENT_FOOTER=false _origin_run /dev/null pr comment 42 --repo test/repo -b 'Interactive plain.'
_footer_body="$(_capture_body "$(_capture_invocation pr comment)")"
if [[ "$_footer_body" == *'**Hive Agent**:'* && "$_footer_body" != *'🐝'* ]]; then
  echo "PASS: interactive contributor reads the current plain footer setting"
  PASSED=$((PASSED + 1))
else
  _body_fail "interactive contributor reads the current plain footer setting" "body: $_footer_body"
fi
printf 'false\n' > "$_footer_file"
HIVE_AGENT_SESSION=footer-test HIVE_CONTRIBUTOR_FOOTER_FILE="$_footer_file" HIVE_PLAIN_TEXT_AGENT_FOOTER=true _origin_run /dev/null pr comment 42 --repo test/repo -b 'Interactive emoji.'
_footer_body="$(_capture_body "$(_capture_invocation pr comment)")"
if [[ "$_footer_body" == *'🐝 **Hive Agent**:'* ]]; then
  echo "PASS: interactive contributor observes the next assignment"
  PASSED=$((PASSED + 1))
else
  _body_fail "interactive contributor observes the next assignment" "body: $_footer_body"
fi
HIVE_AGENT_SESSION=footer-test HIVE_CONTRIBUTOR_FOOTER_FILE="$_footer_file" HIVE_CONTRIBUTOR_FOOTER_MODE=environment HIVE_PLAIN_TEXT_AGENT_FOOTER=true _origin_run /dev/null pr comment 42 --repo test/repo -b 'Parallel plain.'
_footer_body="$(_capture_body "$(_capture_invocation pr comment)")"
if [[ "$_footer_body" == *'**Hive Agent**:'* && "$_footer_body" != *'🐝'* ]]; then
  echo "PASS: parallel contributor uses its own footer setting"
  PASSED=$((PASSED + 1))
else
  _body_fail "parallel contributor uses its own footer setting" "body: $_footer_body"
fi
rm -f "$_footer_file"
HIVE_AGENT_SESSION=footer-test HIVE_CONTRIBUTOR_FOOTER_FILE="$_footer_file" HIVE_PLAIN_TEXT_AGENT_FOOTER=true _origin_run /dev/null pr comment 42 --repo test/repo -b 'No assignment.'
_footer_body="$(_capture_body "$(_capture_invocation pr comment)")"
if [[ "$_footer_body" == *'🐝 **Hive Agent**:'* ]]; then
  echo "PASS: missing session setting defaults to emoji"
  PASSED=$((PASSED + 1))
else
  _body_fail "missing session setting defaults to emoji" "body: $_footer_body"
fi

_capture_run /dev/null pr create --repo test/repo --title 'a fix' -F "$BODY_FILE"
_expect_injected_body "pr create -F <file> keeps the body and adds the footer" \
  pr create 'Multi-paragraph review note.'

# `pr review` reaches gh with the INJECTED argv, not the original: the review
# deserves the same footer, and after the wrapper has consumed a `-F -` body
# the original `-` would hand gh a stdin that is already at EOF.
_capture_run /dev/null pr review 42 --repo test/repo --comment -F "$BODY_FILE"
_expect_injected_body "pr review -F <file> reaches gh with the injected body" \
  pr review 'Multi-paragraph review note.'

# The two spellings that always worked must keep working.
_capture_run /dev/null pr comment 42 --repo test/repo --body 'Long flag body.'
_expect_injected_body "pr comment --body <text> still gets exactly one footer" \
  pr comment 'Long flag body.'

_capture_run /dev/null pr comment 42 --repo test/repo --body='Equals form body.'
_expect_injected_body "pr comment --body=<text> still gets exactly one footer" \
  pr comment 'Equals form body.'

# The footer opens with a `---` rule. Markdown treats `---` directly under a
# paragraph as a setext H2 underline, which rendered the last paragraph of
# every agent comment as a large bold heading. A blank line must separate the
# body from the footer, and exactly one even when the body file ends with
# trailing newlines.
_expect_footer_separated() {
  local desc="$1" sub="$2" act="$3" last_para="$4"
  local inv body
  if ! inv="$(_capture_invocation "$sub" "$act")"; then
    _body_fail "$desc" "no recorded 'gh ${sub} ${act}' invocation"
    return 1
  fi
  body="$(_capture_body "$inv")"
  # Pattern matching on the whole string: grep -F would split a multi-line
  # pattern into one pattern per line, and an empty line matches anything.
  if [[ "$body" == *"${last_para}"$'\n---'* ]]; then
    _body_fail "$desc" "'---' sits directly under the last paragraph (renders as an H2 heading)" "body: ${body}"
    return 1
  fi
  if [[ "$body" == *"${last_para}"$'\n\n\n---'* ]]; then
    _body_fail "$desc" "more than one blank line before the footer" "body: ${body}"
    return 1
  fi
  if [[ "$body" != *"${last_para}"$'\n\n---'* ]]; then
    _body_fail "$desc" "expected '<last paragraph>\\n\\n---' before the footer" "body: ${body}"
    return 1
  fi
  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_capture_run /dev/null pr comment 42 --repo test/repo --body 'Final paragraph.'
_expect_footer_separated "pr comment --body <text>: one blank line separates the body from the footer rule" \
  pr comment 'Final paragraph.'

TRAILING_NL_BODY_FILE="${WORK_DIR}/trailing-nl-body.md"
printf 'First paragraph.\n\nFinal paragraph.\n\n\n' >"$TRAILING_NL_BODY_FILE"
_capture_run /dev/null issue comment 42 --repo test/repo -F "$TRAILING_NL_BODY_FILE"
_expect_footer_separated "issue comment -F <file ending in blank lines>: still exactly one blank line before the footer" \
  issue comment 'Final paragraph.'

# Agents also write their own `---` directly under text (`*Filed by …*\n---`),
# which turned THAT line into a heading too. Every dash rule that follows text
# gets a blank line; headings, existing blank-separated rules, and `---` inside
# a fenced block are left exactly as written.
INBODY_RULES_FILE="${WORK_DIR}/inbody-rules.md"
printf '%s\n' '## Resolved' '' 'Closing; will re-file if it recurs.' '---' '*Filed by agent*' '' '---' 'kept' '```yaml' '---' 'key: v' '```' >"$INBODY_RULES_FILE"
_capture_run /dev/null issue comment 42 --repo test/repo -F "$INBODY_RULES_FILE"
if inv="$(_capture_invocation issue comment)" && body="$(_capture_body "$inv")"; then
  desc="issue comment -F <file with in-body --- rules>: dash rules under text get a blank line, fences and headings untouched"
  if [[ "$body" == *$'recurs.\n\n---\n*Filed by agent*\n\n---\nkept\n```yaml\n---\nkey: v\n```\n\n---\n'* && "$body" == $'## Resolved\n\nClosing'* ]]; then
    echo "PASS: $desc"; PASSED=$((PASSED + 1))
  else
    _body_fail "$desc" "unexpected normalisation" "body: ${body}"
  fi
else
  _body_fail "in-body --- rules" "no recorded 'gh issue comment' invocation"
fi

# A needs-human report naming a capability the App lacks gets the structured
# blocker marker pkg/blocker reads (hivecommons/hive#15099): the dashboard
# then parks the item on "App lacks workflows permission" instead of a bare
# needs-human that "Let hive decide" un-parks and the scanner re-parks.
BLOCKER_BODY_FILE="${WORK_DIR}/blocker-body.md"
printf '%s\n' 'Verified: the Dockerfile wrappers are gone.' '' 'The remaining retry wrappers live in `.github/workflows/v2-ci.yml`, which the App token cannot push (no `workflows` permission); needs a human.' >"$BLOCKER_BODY_FILE"
_capture_run /dev/null issue comment 42 --repo test/repo -F "$BLOCKER_BODY_FILE"
if inv="$(_capture_invocation issue comment)" && body="$(_capture_body "$inv")"; then
  desc="issue comment -F <needs-human: App lacks workflows permission>: gets <!-- hive:blocker kind=capability:workflows-permission --> before the footer"
  if [[ "$body" == *'<!-- hive:blocker kind=capability:workflows-permission -->'* && "$body" == *'rejection alone does not establish'* && "$body" == *'trusted-tier agent'* && "$body" == *'App settings'* ]]; then
    echo "PASS: $desc"; PASSED=$((PASSED + 1))
  else
    _body_fail "$desc" "marker missing or misplaced" "body: ${body}"
  fi
else
  _body_fail "blocker marker" "no recorded 'gh issue comment' invocation"
fi

# A body that already carries a marker, and a needs-human that names no
# capability, are left exactly as written: a wrong kind is worse than none.
_capture_run /dev/null issue comment 42 --repo test/repo --body 'The App cannot push workflow files; needs a human. <!-- hive:blocker kind=capability:repo-write -->'
if inv="$(_capture_invocation issue comment)" && body="$(_capture_body "$inv")"; then
  desc="issue comment --body <already marked>: no second blocker marker"
  if [[ "$(printf '%s' "$body" | grep -c 'hive:blocker')" == "1" ]]; then
    echo "PASS: $desc"; PASSED=$((PASSED + 1))
  else
    _body_fail "$desc" "expected exactly one marker" "body: ${body}"
  fi
fi
_capture_run /dev/null issue comment 42 --repo test/repo --body 'needs-human: the flaky test touches workflows and a maintainer should look.'
if inv="$(_capture_invocation issue comment)" && body="$(_capture_body "$inv")"; then
  desc="issue comment --body <needs-human without a capability gap>: no blocker marker"
  if [[ "$body" != *'hive:blocker'* ]]; then
    echo "PASS: $desc"; PASSED=$((PASSED + 1))
  else
    _body_fail "$desc" "unexpected marker" "body: ${body}"
  fi
fi

# No body at all used to get `--body <footer>`, which posted the footer alone
# (projectbluefin/testsuite#838). It is refused now; see the empty_body cases.
_capture_run /dev/null pr comment 42 --repo test/repo
_expect_refused "pr comment with no body flag is refused, not posted as the footer alone" empty_body pr comment

# `--delete-last` posts nothing, and gh refuses a body alongside it, so the
# wrapper must neither refuse the missing body nor inject the footer (#15031).
for _dl_sub in issue pr; do
  _capture_run /dev/null "$_dl_sub" comment 42 --repo test/repo --delete-last --yes
  if [[ "$CAPTURE_RC" -ne 0 ]] || grep -qF 'reason=empty_body' "${CAPTURE_DIR}/stderr"; then
    _body_fail "${_dl_sub} comment --delete-last without a body is not refused" "refused (rc=${CAPTURE_RC})" "$(cat "${CAPTURE_DIR}/stderr")"
  elif inv="$(_capture_invocation "$_dl_sub" comment)"; then
    flags="$(_count_body_flags "$inv")"
    if [[ "$flags" == "0" ]]; then
      echo "PASS: ${_dl_sub} comment --delete-last reaches gh with no injected --body footer"
      PASSED=$((PASSED + 1))
    else
      _body_fail "${_dl_sub} comment --delete-last reaches gh with no injected --body footer" "expected 0 body flags, got ${flags}"
    fi
  else
    _body_fail "${_dl_sub} comment --delete-last" "no recorded 'gh ${_dl_sub} comment' invocation"
  fi
done

# An unreadable body file stays the caller's error: the wrapper must not stack
# a --body on top of it and turn "file not found" into a flag conflict.
_capture_run /dev/null pr comment 42 --repo test/repo -F "$MISSING_BODY_FILE"
if inv="$(_capture_invocation pr comment)"; then
  flags="$(_count_body_flags "$inv")"
  if [[ "$flags" == "1" ]] && ! _capture_body "$inv" >/dev/null 2>&1; then
    echo "PASS: pr comment -F <missing file> passes the flag through without adding a second body"
    PASSED=$((PASSED + 1))
  else
    _body_fail "pr comment -F <missing file> passes the flag through without adding a second body" \
      "expected 1 body flag and no --body, got ${flags} body flag(s)" \
      "argv: $(_show_args "$inv")"
  fi
else
  _body_fail "pr comment -F <missing file> passes the flag through without adding a second body" \
    "no recorded 'gh pr comment' invocation"
fi

# The injected agent/<...> label is consumed by the scheduler's PR-ownership
# check and the classifier's label routing, both of which compare the suffix
# to the LANE name. A display name that differs from the lane must therefore
# never leak into the label; it belongs in the footer only (#8927).
_capture_agent_label() {
  local d="$1" argc i a
  argc="$(cat "${d}/argc")"
  for ((i = 0; i < argc; i++)); do
    a="$(cat "${d}/arg-${i}")"
    if [[ "$a" == "--label" ]] && ((i + 1 < argc)); then
      cat "${d}/arg-$((i + 1))"
      return 0
    fi
  done
  return 1
}
CAPTURE_SEQ=$((CAPTURE_SEQ + 1))
CAPTURE_DIR="${WORK_DIR}/argv-${CAPTURE_SEQ}"
mkdir -p "$CAPTURE_DIR"
touch "${WORK_DIR}/contributor-marker"
env \
  HIVE_CONTRIBUTOR_MODE="true" \
  HIVE_CONTRIBUTOR_USERNAME="test-contributor" \
  HIVE_AGENT="$BODY_AGENT" \
  HIVE_AGENT_DISPLAY_NAME="Code Scanner ${BODY_AGENT}" \
  HIVE_AGENT_ID="$BODY_AGENT" \
  HIVE_AGENT_MODE="" \
  HIVE_ACMM_LEVEL="0" \
  MOCK_GH_LOGIN="test-bot[bot]" \
  GH_TOKEN="test-token-mock" \
  MOCK_GH_ARGV_DIR="$CAPTURE_DIR" \
  bash "$TEST_WRAPPER" pr create --repo test/repo --title 'a fix' --body 'x' >/dev/null 2>&1 || true
rm -f "${WORK_DIR}/contributor-marker"
if inv="$(_capture_invocation pr create)"; then
  labels="$(_capture_agent_label "$inv" || true)"
  case ",${labels}," in
    *",agent/${BODY_AGENT},"*)
      echo "PASS: pr create labels agent/<lane> even when the display name differs"
      PASSED=$((PASSED + 1)) ;;
    *)
      _body_fail "pr create labels agent/<lane> even when the display name differs" \
        "expected agent/${BODY_AGENT} in --label, got: ${labels}" \
        "argv: $(_show_args "$inv")" ;;
  esac
else
  _body_fail "pr create labels agent/<lane> even when the display name differs" \
    "no recorded 'gh pr create' invocation"
fi

echo ""
echo "=== Label/reviewer edits route through the issue-request relays (#9773) ==="

# A PURE `gh issue edit --add-label` / `gh pr edit --add-reviewer` must become
# a label / request-review relay request instead of a direct gh call, with the
# same fall-through-to-gh behavior as the other relay redirects when the edit
# mixes in flags the relays cannot express, names no explicit item, or comes
# from a contributor. These cases assert BOTH sides: the relay argv the stub
# recorded, and whether the mock gh saw the edit at all.
RELAY_AGENT="ghwrapper-test-9773-$$"
RELAY_BIN="${WORK_DIR}/relay-bin"
RELAY_LOG="${WORK_DIR}/relay-log"
mkdir -p "$RELAY_BIN"
cat >"${RELAY_BIN}/hive-open-issue" <<'STUB'
#!/usr/bin/env bash
# Record each relay invocation as one line of shell-quoted argv, so the
# assertions can compare the exact request shape the wrapper built.
python3 -c 'import shlex, sys; print(" ".join(shlex.quote(a) for a in sys.argv[1:]))' "$@" >>"$HIVE_OPEN_ISSUE_LOG"
# `--body-file -` reads the body from stdin, as the real shim does; record
# what arrived so a test can check the wrapper passed stdin through.
_prev=""
for _a in "$@"; do
  if [[ "$_prev" == "--body-file" && "$_a" == "-" ]]; then
    cat >"${HIVE_OPEN_ISSUE_LOG}.stdin"
  fi
  _prev="$_a"
done
if [[ -n "${HIVE_OPEN_ISSUE_FAIL:-}" ]]; then
  exit "$HIVE_OPEN_ISSUE_FAIL"
fi
exit 0
STUB
chmod +x "${RELAY_BIN}/hive-open-issue"

RELAY_RC=0
_relay_run() {
  local marker="$1"
  shift
  : >"$RELAY_LOG"
  CAPTURE_SEQ=$((CAPTURE_SEQ + 1))
  CAPTURE_DIR="${WORK_DIR}/argv-${CAPTURE_SEQ}"
  mkdir -p "$CAPTURE_DIR"
  if [[ "$marker" == "contributor" ]]; then
    touch "${WORK_DIR}/contributor-marker"
  else
    rm -f "${WORK_DIR}/contributor-marker"
  fi
  RELAY_RC=0
  env \
    PATH="${RELAY_BIN}:${PATH}" \
    HIVE_OPEN_ISSUE_LOG="$RELAY_LOG" \
    HIVE_OPEN_ISSUE_FAIL="${HIVE_OPEN_ISSUE_FAIL:-}" \
    HIVE_AGENT="$RELAY_AGENT" \
    HIVE_AGENT_DISPLAY_NAME="$RELAY_AGENT" \
    HIVE_AGENT_ID="$RELAY_AGENT" \
    HIVE_AGENT_MODE="" \
    HIVE_ACMM_LEVEL="0" \
    MOCK_GH_LOGIN="test-bot[bot]" \
    GH_TOKEN="test-token-mock" \
    MOCK_GH_ARGV_DIR="$CAPTURE_DIR" \
    bash "$TEST_WRAPPER" "$@" >/dev/null 2>&1 || RELAY_RC=$?
  rm -f "${WORK_DIR}/contributor-marker"
}

_relay_fail() {
  echo "FAIL: $1"
  shift
  local line
  for line in "$@"; do echo "  $line"; done
  FAILED=$((FAILED + 1))
}

# Assert the stub recorded exactly the given relay invocation(s), in order,
# and that the mock gh never saw the `<sub> edit` itself.
_expect_relayed() {
  local desc="$1" sub="$2"
  shift 2
  local got want
  got="$(cat "$RELAY_LOG" 2>/dev/null || true)"
  want="$(printf '%s\n' "$@")"
  if [[ "$got" != "$want" ]]; then
    _relay_fail "$desc" "relay argv mismatch" "want: ${want//$'\n'/ | }" "got:  ${got//$'\n'/ | }"
    return 1
  fi
  if _capture_invocation "$sub" edit >/dev/null 2>&1; then
    _relay_fail "$desc" "the edit ALSO reached gh directly — the relay must replace the direct call"
    return 1
  fi
  if [[ "$RELAY_RC" != "0" ]]; then
    _relay_fail "$desc" "expected exit 0, got ${RELAY_RC}"
    return 1
  fi
  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

# Assert the relay was NOT used and the edit fell through to gh unchanged.
_expect_fell_through() {
  local desc="$1" sub="$2"
  if [[ -s "$RELAY_LOG" ]]; then
    _relay_fail "$desc" "unexpected relay call(s): $(cat "$RELAY_LOG")"
    return 1
  fi
  if ! _capture_invocation "$sub" edit >/dev/null 2>&1; then
    _relay_fail "$desc" "the edit never reached gh — fall-through must not lose the operation"
    return 1
  fi
  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

_relay_run agent issue edit 42 --repo test/repo --add-label bug,docs
_expect_relayed "issue edit --add-label relays through hive-open-issue label" issue \
  'label --repo test/repo 42 --label bug,docs'

_relay_run agent issue edit 42 -R test/repo --remove-label stale --add-label=triaged
_expect_relayed "issue edit add+remove labels relay in one label request" issue \
  'label --repo test/repo 42 --label triaged --remove-label stale'

_relay_run agent pr edit 7 --repo test/repo --add-reviewer alice --add-reviewer bob
_expect_relayed "pr edit --add-reviewer relays through hive-open-issue request-review" pr \
  'request-review --repo test/repo 7 --reviewer alice,bob'

_relay_run agent pr edit 7 --repo test/repo --add-label docs --add-reviewer alice
_expect_relayed "pr edit with labels AND reviewers issues both relay requests" pr \
  'label --repo test/repo 7 --label docs' \
  'request-review --repo test/repo 7 --reviewer alice'

_relay_run agent issue edit https://github.com/test/repo/issues/42 --repo test/repo --add-label bug
_expect_relayed "issue edit by URL relays with the URL as the item" issue \
  'label --repo test/repo https://github.com/test/repo/issues/42 --label bug'

# Mixed edits carry state the relays cannot express — they must reach gh
# whole, never be half-relayed (an L6 hive keeps its full direct surface).
_relay_run agent issue edit 42 --repo test/repo --add-label bug --title 'new title'
_expect_fell_through "issue edit mixing --add-label with --title falls through to gh" issue

_relay_run agent pr edit 7 --repo test/repo --remove-reviewer alice
_expect_fell_through "pr edit --remove-reviewer (no relay for it) falls through to gh" pr

_relay_run agent pr edit 7 --repo test/repo --add-reviewer alice --milestone v9
_expect_fell_through "pr edit mixing --add-reviewer with --milestone falls through to gh" pr

# No explicit item: gh resolves the current branch's PR, which the wrapper
# cannot, so the direct path keeps working.
_relay_run agent pr edit --repo test/repo --add-reviewer alice
_expect_fell_through "pr edit with no explicit number falls through to gh" pr

_relay_run agent pr edit my-branch --repo test/repo --add-label docs
_expect_fell_through "pr edit by branch name falls through to gh" pr

# Contributors edit under their own identity — no relay, same as the other
# relay redirects.
_relay_run contributor issue edit 42 --repo test/repo --add-label bug
_expect_fell_through "contributor issue edit --add-label is NOT relayed" issue

# Title/body edits (#19399): relayed through edit-pr only for a lane under
# write_surface.enforce, whose direct write is refused anyway. An unenforced
# lane keeps the direct path, because the relay edits only hive-authored PRs
# and a description touch-up on a contributor's PR must keep working.
rm -f "$WRITE_SURFACE_FILE"
_relay_run agent pr edit 7 --repo test/repo --body Updated
_expect_fell_through "unenforced pr edit --body keeps the direct path" pr

printf '{"version":1,"lanes":["%s"]}\n' "$RELAY_AGENT" >"$WRITE_SURFACE_FILE"
_relay_run agent pr edit 7 --repo test/repo --title Refreshed --body Updated
_expect_relayed "enforced pr edit --title/--body relays through hive-open-issue edit-pr" pr \
  'edit-pr --repo test/repo 7 --title Refreshed --body Updated'

_relay_run agent pr edit 7 --repo test/repo -F /work/body.md --add-label docs
_expect_relayed "enforced pr edit --body-file with a label issues both relay requests" pr \
  'label --repo test/repo 7 --label docs' \
  'edit-pr --repo test/repo 7 --body-file /work/body.md'

_relay_run agent pr edit 7 --repo test/repo --body=Updated
_expect_relayed "enforced pr edit --body=VALUE relays the body" pr \
  'edit-pr --repo test/repo 7 --body Updated'

# `-F -` (body on stdin): relayed as `--body-file -`, and the shim, which
# reads stdin for `-`, receives the body the caller piped in.
rm -f "${RELAY_LOG}.stdin"
printf 'Body from stdin\n' | _relay_run agent pr edit 7 --repo test/repo -F -
_expect_relayed "enforced pr edit -F - relays --body-file - to edit-pr" pr \
  'edit-pr --repo test/repo 7 --body-file -'
if [[ "$(cat "${RELAY_LOG}.stdin" 2>/dev/null)" == "Body from stdin" ]]; then
  echo "PASS: enforced pr edit -F - passes the piped body through to edit-pr"
  PASSED=$((PASSED + 1))
else
  _relay_fail "enforced pr edit -F - passes the piped body through to edit-pr" \
    "shim stdin: $(cat "${RELAY_LOG}.stdin" 2>/dev/null || echo '<none>')"
fi
rm -f "${RELAY_LOG}.stdin"

# `issue edit --title` has no relay: an enforced lane is refused, not relayed.
_relay_run agent issue edit 42 --repo test/repo --title Renamed
if [[ ! -s "$RELAY_LOG" && "$RELAY_RC" != "0" ]]; then
  echo "PASS: enforced issue edit --title is refused, never relayed as edit-pr"
  PASSED=$((PASSED + 1))
else
  _relay_fail "enforced issue edit --title is refused, never relayed as edit-pr" \
    "rc=${RELAY_RC} relay log: $(cat "$RELAY_LOG" 2>/dev/null)"
fi
rm -f "$WRITE_SURFACE_FILE"

# A refused relay request (reserved label, allowlist) must surface as a
# non-zero exit, not read as success.
HIVE_OPEN_ISSUE_FAIL=3 _relay_run agent issue edit 42 --repo test/repo --add-label lgtm
if [[ "$RELAY_RC" == "3" ]]; then
  echo "PASS: a failing relay request propagates its exit code to the caller"
  PASSED=$((PASSED + 1))
else
  _relay_fail "a failing relay request propagates its exit code to the caller" \
    "expected exit 3, got ${RELAY_RC}"
fi

echo ""
echo "=== write_surface.enforce refuses direct writes in the sandbox (#9587) ==="

# A lane the operator lists under write_surface.enforce has the audited relays
# as its only write path. The GitHub proxy refuses its direct writes (#9772);
# these cases assert the SAME refusal here in the sandbox, where the write is
# stopped before it is sent — and, just as importantly, that nothing changes
# for a lane that is not listed, that reads are never touched, and that the
# relays themselves keep working.
WS_AGENT="ghwrapper-test-9587-$$"
WS_RELAY_BIN="${WORK_DIR}/ws-relay-bin"
WS_OUTPUT=""
WS_RC=0

# _ws_publish writes the enforce list the hive would publish. "-" removes it,
# which is what a hive that enforces nothing (the default) looks like.
_ws_publish() {
  if [[ "$1" == "-" ]]; then
    rm -f "$WRITE_SURFACE_FILE"
    return 0
  fi
  printf '%s\n' "$1" >"$WRITE_SURFACE_FILE"
}

# _ws_run runs the wrapper as WS_AGENT. PATH deliberately excludes the relay
# stubs unless the caller puts them back, so a command with a relay redirect
# reaches the direct path the gate guards.
_ws_run() {
  WS_RC=0
  rm -f "${WORK_DIR}/contributor-marker"
  WS_OUTPUT="$(env \
    HIVE_AGENT="$WS_AGENT" \
    HIVE_AGENT_DISPLAY_NAME="$WS_AGENT" \
    HIVE_AGENT_ID="$WS_AGENT" \
    HIVE_AGENT_MODE="" \
    HIVE_ACMM_LEVEL="0" \
    MOCK_GH_LOGIN="test-bot[bot]" \
    GH_TOKEN="test-token-mock" \
    bash "$TEST_WRAPPER" "$@" 2>&1)" || WS_RC=$?
}

# _ws_expect asserts the exit code and whether the refusal answered.
# want_match / want_absent are grep -E patterns; pass "-" to skip either.
_ws_expect() {
  local expected_rc="$1" want_match="$2" want_absent="$3" desc="$4"
  if [[ "$WS_RC" != "$expected_rc" ]]; then
    echo "FAIL: $desc"
    echo "  expected exit code $expected_rc, got $WS_RC"
    echo "  output: $WS_OUTPUT"
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [[ "$want_match" != "-" ]] && ! grep -qE "$want_match" <<<"$WS_OUTPUT"; then
    echo "FAIL: $desc"
    echo "  expected output to match /${want_match}/"
    echo "  output: $WS_OUTPUT"
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [[ "$want_absent" != "-" ]] && grep -qE "$want_absent" <<<"$WS_OUTPUT"; then
    echo "FAIL: $desc"
    echo "  expected output NOT to match /${want_absent}/"
    echo "  output: $WS_OUTPUT"
    FAILED=$((FAILED + 1))
    return 1
  fi
  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

WS_ENFORCED="{\"version\":1,\"updated_at\":\"2026-09-30T00:00:00Z\",\"lanes\":[\"${WS_AGENT}\"]}"
WS_OTHER_LANE="{\"version\":1,\"updated_at\":\"2026-09-30T00:00:00Z\",\"lanes\":[\"someone-else\"]}"
WS_ALL_LANES="{\"version\":1,\"updated_at\":\"2026-09-30T00:00:00Z\",\"lanes\":[\"*\"]}"
WS_EMPTY="{\"version\":1,\"updated_at\":\"2026-09-30T00:00:00Z\",\"lanes\":[]}"
WS_FUTURE="{\"version\":99,\"updated_at\":\"2026-09-30T00:00:00Z\",\"lanes\":[\"${WS_AGENT}\"]}"

# Default off: no published list at all, and an explicitly empty one, both
# leave every direct write exactly as it was.
_ws_publish -
_ws_run api repos/test/repo/labels -X POST -f name=bug
_ws_expect 0 "-" "write_surface.enforce" "no published enforce list leaves a direct gh api write alone"

_ws_publish "$WS_EMPTY"
_ws_run api repos/test/repo/labels -X POST -f name=bug
_ws_expect 0 "-" "write_surface.enforce" "an empty enforce list leaves a direct gh api write alone"

_ws_publish "$WS_OTHER_LANE"
_ws_run api repos/test/repo/labels -X POST -f name=bug
_ws_expect 0 "-" "write_surface.enforce" "a list naming another lane does not enforce this one"

# An unrecognized schema version is not a licence to guess: the file is
# ignored, which leaves the lane as it was (the proxy refusal is unaffected).
_ws_publish "$WS_FUTURE"
_ws_run api repos/test/repo/labels -X POST -f name=bug
_ws_expect 0 "-" "write_surface.enforce" "an unknown file version is ignored rather than guessed"

# Listed: every direct write shape is refused, and the refusal names the relay.
_ws_publish "$WS_ENFORCED"
_ws_run api repos/test/repo/labels -X POST -f name=bug
_ws_expect 1 "write_surface.enforce" "-" "an enforced lane's direct gh api write is refused"

_ws_run api graphql -f 'query=mutation { addComment { id } }'
_ws_expect 1 "write_surface.enforce" "-" "an enforced lane's gh api POST to graphql is refused"

_ws_run issue reopen 42 --repo test/repo
_ws_expect 1 "write_surface.enforce" "-" "an enforced lane's gh issue reopen is refused"

_ws_run pr ready 7 --repo test/repo
_ws_expect 1 "write_surface.enforce" "-" "an enforced lane's gh pr ready is refused"

_ws_run label create shiny --repo test/repo
_ws_expect 1 "write_surface.enforce" "-" "an enforced lane's gh label create is refused"

_ws_run issue close 42 --repo test/repo
_ws_expect 1 "hive-open-issue close" "-" "a refused close names the relay that performs it"

_ws_run pr review 7 --repo test/repo --approve --body ok
_ws_expect 1 "hive-review" "-" "a refused review names hive-review"

_ws_publish "$WS_ALL_LANES"
_ws_run api repos/test/repo/labels -X POST -f name=bug
_ws_expect 1 "write_surface.enforce" "-" "a \"[*]\" list enforces every lane"

# Names are matched without regard to case, the same as config does.
_ws_publish "{\"version\":1,\"lanes\":[\"$(printf '%s' "$WS_AGENT" | tr '[:lower:]' '[:upper:]')\"]}"
_ws_run api repos/test/repo/labels -X POST -f name=bug
_ws_expect 1 "write_surface.enforce" "-" "an enforced lane is matched without regard to case"

# Reads are never touched — that is the whole point of enforcing the WRITE
# surface, and an agent that cannot read cannot work.
_ws_publish "$WS_ENFORCED"
_ws_run api repos/test/repo/labels
_ws_expect 0 "-" "write_surface.enforce" "an enforced lane still reads through gh api"

_ws_run issue view 42 --repo test/repo
_ws_expect 0 "-" "write_surface.enforce" "an enforced lane still views an issue"

_ws_run search issues --repo test/repo bug
_ws_expect 0 "-" "write_surface.enforce" "an enforced lane still searches"

# The relays are the point of the refusal, so they must keep working for an
# enforced lane: a close with the relay on PATH is relayed, never refused.
mkdir -p "$WS_RELAY_BIN"
cat >"${WS_RELAY_BIN}/hive-open-issue" <<'STUB'
#!/usr/bin/env bash
echo "relayed: $*"
exit 0
STUB
chmod +x "${WS_RELAY_BIN}/hive-open-issue"
WS_RC=0
WS_OUTPUT="$(env \
  PATH="${WS_RELAY_BIN}:${PATH}" \
  HIVE_AGENT="$WS_AGENT" \
  HIVE_AGENT_DISPLAY_NAME="$WS_AGENT" \
  HIVE_AGENT_ID="$WS_AGENT" \
  HIVE_AGENT_MODE="" \
  HIVE_ACMM_LEVEL="0" \
  MOCK_GH_LOGIN="test-bot[bot]" \
  GH_TOKEN="test-token-mock" \
  bash "$TEST_WRAPPER" issue close 42 --repo test/repo 2>&1)" || WS_RC=$?
_ws_expect 0 "relayed: close" "write_surface.enforce" \
  "an enforced lane still closes an issue through the relay"

# ── A body edit of the hive's own PR keeps its `— hive:` line ────────────────
# The PR-request watcher appends `— hive: agent=… backend=… model=…` when it
# opens the PR; `gh pr edit --body` replaces the whole body, and an agent that
# rewrote its description seconds later deleted the line
# (Danathar/arch-bootc#625). The wrapper re-appends the PR's current line.
echo ""
echo "-- pr edit --body keeps the hive attribution line --"
ATTR_TRAILER="— hive: agent=quality backend=claude model=claude-opus-5-5 effort=high"
ATTR_OLD_BODY="${WORK_DIR}/attr-old-body.md"
printf '%s\n\n%s\n' 'Old description: 18 failures.' "$ATTR_TRAILER" >"$ATTR_OLD_BODY"
ATTR_NO_TRAILER_BODY="${WORK_DIR}/attr-no-trailer-body.md"
printf '%s\n' 'Old description, opened by hand.' >"$ATTR_NO_TRAILER_BODY"
ATTR_NEW_FILE="${WORK_DIR}/attr-new-body.md"
printf '%s\n' 'New description: 16 failures.' >"$ATTR_NEW_FILE"
ATTR_PR=7795

# _attr_run <author> <current-body-file> <stdin-file> -- <wrapper args...>
_attr_run() {
  local author="$1" current="$2" stdin_file="$3"
  shift 4
  # The wrapper caches a "not ours" verdict per PR under /tmp; start clean.
  rm -f "/tmp/.hive-labels-ensured-owner-test_repo-${ATTR_PR}"
  CAPTURE_EXTRA_ENV=(MOCK_GH_PR_AUTHOR="$author" MOCK_GH_PR_BODY_FILE="$current")
  _capture_run "$stdin_file" "$@"
  CAPTURE_EXTRA_ENV=()
  rm -f "/tmp/.hive-labels-ensured-owner-test_repo-${ATTR_PR}"
}

# _expect_edit_body <desc> <want-body>: the recorded `gh pr edit` carries
# exactly one body flag whose value is exactly <want-body>.
_expect_edit_body() {
  local desc="$1" want="$2" inv flags body
  if [[ "$CAPTURE_RC" != "0" ]]; then
    _body_fail "$desc" "wrapper exited ${CAPTURE_RC}" "stderr: $(cat "${CAPTURE_DIR}/stderr")"
    return 1
  fi
  if ! inv="$(_capture_invocation pr edit)"; then
    _body_fail "$desc" "no recorded 'gh pr edit' invocation"
    return 1
  fi
  flags="$(_count_body_flags "$inv")"
  if [[ "$flags" != "1" ]]; then
    _body_fail "$desc" "expected exactly 1 body flag, got ${flags}" "argv: $(_show_args "$inv")"
    return 1
  fi
  # The trailing x keeps trailing newlines, so the comparison is exact.
  body="$(_capture_body "$inv" && printf x)" || body="<no --body>"
  body="${body%x}"
  if [[ "$body" != "$want" ]]; then
    _body_fail "$desc" "body: ${body}" "want: ${want}"
    return 1
  fi
  echo "PASS: $desc"
  PASSED=$((PASSED + 1))
}

ATTR_KEPT=$'New description: 16 failures.\n\n'"$ATTR_TRAILER"

_attr_run 'test-bot[bot]' "$ATTR_OLD_BODY" /dev/null -- pr edit "$ATTR_PR" --repo test/repo --body 'New description: 16 failures.'
_expect_edit_body "own PR, --body without the line: the line is re-appended" "$ATTR_KEPT"

_attr_run 'test-bot[bot]' "$ATTR_OLD_BODY" /dev/null -- pr edit "$ATTR_PR" --repo test/repo --body-file "$ATTR_NEW_FILE"
_expect_edit_body "own PR, --body-file without the line: the line is re-appended" "$ATTR_KEPT"

_attr_run 'test-bot[bot]' "$ATTR_OLD_BODY" "$ATTR_NEW_FILE" -- pr edit "$ATTR_PR" --repo test/repo -F -
_expect_edit_body "own PR, body on stdin without the line: the line is re-appended" "$ATTR_KEPT"

_attr_run 'test-bot[bot]' "$ATTR_OLD_BODY" /dev/null -- pr edit "$ATTR_PR" --repo test/repo '--body=New description: 16 failures.'
_expect_edit_body "own PR, --body= form without the line: the line is re-appended" "$ATTR_KEPT"

_attr_run 'test-bot[bot]' "$ATTR_OLD_BODY" /dev/null -- pr edit "$ATTR_PR" --repo test/repo --title '-b looks like a body' --body 'New description: 16 failures.'
# _count_body_flags would count the title value itself, so read the body.
if [[ "$CAPTURE_RC" = "0" ]] && _attr_inv="$(_capture_invocation pr edit)" &&
   [[ "$(_capture_body "$_attr_inv")" == "$ATTR_KEPT" && "$(cat "${_attr_inv}/arg-6")" == '-b looks like a body' ]]; then
  echo "PASS: a --title value that starts with -b is not read as the body"
  PASSED=$((PASSED + 1))
else
  _body_fail "a --title value that starts with -b is not read as the body" "argv: $(_show_args "${_attr_inv:-/nonexistent}" 2>/dev/null)"
fi

ATTR_OWN_LINE=$'New description.\n\n— hive: agent=quality backend=claude model=other'
_attr_run 'test-bot[bot]' "$ATTR_OLD_BODY" /dev/null -- pr edit "$ATTR_PR" --repo test/repo --body "$ATTR_OWN_LINE"
_expect_edit_body "own PR, new body carries its own line: left as written" "$ATTR_OWN_LINE"

ATTR_PROSE='The audit wants a `— hive:` signature line on every PR.'
_attr_run 'test-bot[bot]' "$ATTR_OLD_BODY" /dev/null -- pr edit "$ATTR_PR" --repo test/repo --body "$ATTR_PROSE"
_expect_edit_body "own PR, new body only mentions the prefix in its text: the line is re-appended" "${ATTR_PROSE}"$'\n\n'"$ATTR_TRAILER"

_attr_run 'someone-else' "$ATTR_OLD_BODY" /dev/null -- pr edit "$ATTR_PR" --repo test/repo --body 'New description: 16 failures.'
_expect_edit_body "a PR the hive did not open: body left as written" 'New description: 16 failures.'

_attr_run 'test-bot[bot]' "$ATTR_NO_TRAILER_BODY" /dev/null -- pr edit "$ATTR_PR" --repo test/repo --body 'New description: 16 failures.'
_expect_edit_body "own PR whose current body has no line: nothing is invented" 'New description: 16 failures.'

# GHE token handoff: gh reads GH_TOKEN only for github.com and authenticates
# any other GH_HOST from GH_ENTERPRISE_TOKEN, so the wrapper must export the
# scoped token under both names. Agents are non-interactive, so it must also
# set GH_PROMPT_DISABLED. A mock that prints what it inherited proves both
# reach the real gh.
ENV_MOCK="${WORK_DIR}/mock-gh-env"
cat >"$ENV_MOCK" <<'MOCK'
#!/usr/bin/env bash
printf 'ent=%s prompt=%s\n' "${GH_ENTERPRISE_TOKEN:-}" "${GH_PROMPT_DISABLED:-}"
MOCK
chmod +x "$ENV_MOCK"
GHE_CACHE="${WORK_DIR}/scoped-token-ghe"
printf '%s' "scoped-ghe-token" >"$GHE_CACHE"
GHE_RC=0
GHE_OUTPUT="$(env -u GH_ENTERPRISE_TOKEN -u GH_PROMPT_DISABLED \
  HIVE_GH_WRAPPER_REAL_GH="$ENV_MOCK" \
  HIVE_AGENT_TOKEN_CACHE="$GHE_CACHE" \
  HIVE_AGENT="scanner" \
  HIVE_AGENT_DISPLAY_NAME="scanner" \
  HIVE_AGENT_ID="scanner" \
  GH_HOST="ghe.example.test" \
  GH_TOKEN="ambient-token" \
  bash "$TEST_WRAPPER" pr view 1 --repo test/repo 2>&1)" || GHE_RC=$?
if [[ "$GHE_RC" = 0 && "$GHE_OUTPUT" == *"ent=scoped-ghe-token prompt=1"* ]]; then
  echo "PASS: scoped token is exported as GH_ENTERPRISE_TOKEN and prompts are disabled"
  PASSED=$((PASSED + 1))
else
  echo "FAIL: scoped token is exported as GH_ENTERPRISE_TOKEN and prompts are disabled"
  echo "  rc=$GHE_RC output: $GHE_OUTPUT"
  FAILED=$((FAILED + 1))
fi

echo ""
echo "Results: ${PASSED} passed, ${FAILED} failed"
if [[ "$FAILED" -gt 0 ]]; then
  exit 1
fi
exit 0
