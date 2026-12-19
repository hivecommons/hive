#!/usr/bin/env bash
# test-check-branch-protection.sh - executes src/scripts/check-branch-protection.sh
# against a stubbed gh to prove it still detects the failures it exists to
# catch (GHSA-cjrc-j8qw-hv72).
#
# The guard's whole value is its red: a checker that has quietly stopped
# detecting an unprotected branch reports green forever, which is the one
# failure mode a guard cannot have (the release-line-guard self-test makes
# the same argument). Every case below drives the REAL guard script with a
# fake gh on PATH, so what is under test is the guard's own logic, not a
# copy of it. The fake gh recognises the branches the guard asks about and
# answers from a per-case table; the guard cannot tell it from the real
# client because it only ever speaks "gh api repos/<repo>/branches/<branch>
# --jq .protected" to it.
#
# Cases:
#   1. every branch protected -> exit 0
#   2. THE DEMONSTRATION: one branch unprotected -> exit 1, branch named
#   3. every branch unprotected -> exit 1
#   4. the default branch missing (404) -> exit 1, fail closed
#   5. token cannot read the repository (403) -> exit 0, skip, not red
#   6. one branch readable and protected, one 403 -> exit 0 with a notice
#   7. rate limit (403 with a rate-limit message) -> retried, then exit 1,
#      never silently skipped
#   8. a 200 that is not true/false -> exit 1, fail closed
#
# Usage: src/scripts/test-check-branch-protection.sh
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GUARD="${HERE}/check-branch-protection.sh"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fail=0
pass() { echo "  ok: $*"; }
bad()  { echo "  FAIL: $*"; fail=1; }

# The fake gh reads FAKE_GH_TABLE: whitespace-separated "branch:answer"
# pairs. An answer of true/false is a 200 with that boolean; 404, 403,
# ratelimit and garbage are scripted failures; anything else is an
# unscripted request, which fails the test rather than passing silently.
cat > "$TMP/gh" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
for arg in "$@"; do
  case "$arg" in
    repos/*/branches/*)
      branch="${arg##*/}"
      ;;
  esac
done
answer=""
for pair in $FAKE_GH_TABLE; do
  if [[ "${pair%%:*}" == "$branch" ]]; then
    answer="${pair#*:}"
  fi
done
if [[ -z "$answer" ]]; then
  echo "gh: unscripted request: $* (branch '${branch:-none}')" >&2
  exit 1
fi
case "$answer" in
  true|false) printf '%s\n' "$answer"; exit 0 ;;
  404)    echo "gh: Branch not found (HTTP 404)" >&2; exit 1 ;;
  403)    echo "gh: Resource not accessible by integration (HTTP 403)" >&2; exit 1 ;;
  ratelimit) echo "gh: API rate limit exceeded for installation (HTTP 403)" >&2; exit 1 ;;
  *)      printf '%s\n' "$answer"; exit 0 ;;
esac
STUB
chmod +x "$TMP/gh"

# expect <expected-exit> <description> <FAKE_GH_TABLE> -- <guard args...>
expect() {
  local want="$1" desc="$2" table="$3"; shift 4
  local out rc
  out="$(FAKE_GH_TABLE="$table" PATH="$TMP:$PATH" bash "$GUARD" "$@" 2>&1)"; rc=$?
  LAST_OUT="$out"
  if [[ $rc -eq $want ]]; then
    pass "$desc"
    return 0
  fi
  bad "$desc (guard exited ${rc}, expected ${want})"
  echo "$out" | sed 's/^/      | /'
  return 1
}

expect_mentions() {
  local needle="$1" desc="$2"
  if grep -qF -- "$needle" <<< "$LAST_OUT"; then
    pass "$desc"
  else
    bad "$desc (no mention of '${needle}' in the guard's output)"
    echo "$LAST_OUT" | sed 's/^/      | /'
  fi
}

echo "== Branch protection guard self-test =="

# ---------------------------------------------------------------------------
# 1. The healthy state: every guarded branch answers protected.
# ---------------------------------------------------------------------------
expect 0 "every branch protected passes" "v6:true v7:true" -- example/repo v6 v7

# ---------------------------------------------------------------------------
# 2. THE DEMONSTRATION. v6 answers protected: false, exactly the state the
#    advisory found on 2026-12-18. The guard must go red and name the branch.
# ---------------------------------------------------------------------------
expect 1 "an unprotected default branch fails" "v6:false v7:true" -- example/repo v6 v7
expect_mentions "v6 is NOT protected" "the failing branch is named"
expect_mentions "GHSA-cjrc-j8qw-hv72" "the failure points at the advisory and the runbook"

# ---------------------------------------------------------------------------
# 3. Everything unprotected: still one red verdict, one failure exit.
# ---------------------------------------------------------------------------
expect 1 "every branch unprotected fails" "v6:false v7:false" -- example/repo v6 v7

# ---------------------------------------------------------------------------
# 4. A missing branch is fail closed: the guarded branches are load-bearing,
#    and a deleted v6 is worse than an unprotected one.
# ---------------------------------------------------------------------------
expect 1 "a missing branch fails closed" "v6:404 v7:true" -- example/repo v6 v7
expect_mentions "v6 was not found" "the missing branch is named"

# ---------------------------------------------------------------------------
# 5. The fork-PR case: the token cannot read the repository at all. Skip,
#    not red: this run has no verdict, and a red fork run would be noise.
# ---------------------------------------------------------------------------
expect 0 "an unreadable repository skips" "v6:403 v7:403" -- example/repo v6 v7
expect_mentions "could not be read by this token" "the skip says why"

# ---------------------------------------------------------------------------
# 6. Partial readability: one verdict plus one skip is a pass with a notice,
#    but never a silent one.
# ---------------------------------------------------------------------------
expect 0 "one protected branch plus one unreadable skips the unreadable" "v6:true v7:403" -- example/repo v6 v7
expect_mentions "skipping it" "the partial skip is visible"

# ---------------------------------------------------------------------------
# 7. A rate limit is not a skip: it carries no verdict, so it is retried and
#    then reported as an error. Treating it as "protected" would let a
#    rate-limited run paint an unprotected branch green.
# ---------------------------------------------------------------------------
expect 1 "a persistent rate limit fails rather than skipping" "v6:ratelimit v7:true" -- example/repo v6 v7
expect_mentions "stayed erroneous" "the rate limit is reported as an API error"

# ---------------------------------------------------------------------------
# 8. A 200 whose body is not the expected boolean: a contract change in the
#    branches API must not be read as a protection verdict.
# ---------------------------------------------------------------------------
expect 1 "an unexpected body shape fails closed" "v6:null v7:true" -- example/repo v6 v7
expect_mentions "instead of true/false" "the shape change is reported"

echo
if [[ $fail -ne 0 ]]; then
  echo "SELF-TEST FAILED"
  exit 1
fi
echo "self-test passed"
