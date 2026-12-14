#!/usr/bin/env bash
# Test for the test-rest affected-package selector logic.
# This mirrors the selector step in v2-tests.yml test-rest job.
set -uo pipefail

# Selector function extracted from the workflow (FIXED VERSION)
selector() {
  local SELECTION="$1"
  local PKGS="$2"
  # Trim whitespace from both variables (bash parameter expansion)
  # Remove leading whitespace
  SELECTION="${SELECTION#"${SELECTION%%[![:space:]]*}"}"
  # Remove trailing whitespace
  SELECTION="${SELECTION%"${SELECTION##*[![:space:]]}"}"
  PKGS="${PKGS#"${PKGS%%[![:space:]]*}"}"
  PKGS="${PKGS%"${PKGS##*[![:space:]]}"}"
  
  if [ "$SELECTION" = partial ] && [ -z "$PKGS" ]; then
    echo "run=false"
    return 0
  else
    echo "run=true"
    return 0
  fi
}

# Test counter
passed=0
failed=0

assert_equal() {
  local expected="$1"
  local actual="$2"
  local test_name="$3"
  if [ "$expected" = "$actual" ]; then
    echo "PASS: $test_name"
    passed=$((passed + 1))
  else
    echo "FAIL: $test_name (expected '$expected', got '$actual')"
    failed=$((failed + 1))
  fi
}

# Test 1: partial selection with empty PKGS -> run=false
result=$(selector "partial" "")
assert_equal "run=false" "$result" "partial selection with empty PKGS"

# Test 2: partial selection with non-empty PKGS -> run=true
result=$(selector "partial" "github.com/hivecommons/hive/pkg/config")
assert_equal "run=true" "$result" "partial selection with non-empty PKGS"

# Test 3: full selection with empty PKGS -> run=true (should not happen, but fail closed)
result=$(selector "full" "")
assert_equal "run=true" "$result" "full selection with empty PKGS (fail closed)"

# Test 4: full selection with non-empty PKGS -> run=true
result=$(selector "full" "github.com/hivecommons/hive/pkg/config")
assert_equal "run=true" "$result" "full selection with non-empty PKGS"

# Test 5: unknown selection with empty PKGS -> run=true (fail closed)
result=$(selector "unknown" "")
assert_equal "run=true" "$result" "unknown selection with empty PKGS (fail closed)"

# Test 6: partial selection with whitespace-only PKGS -> run=false (trimmed)
result=$(selector "partial" "   ")
assert_equal "run=false" "$result" "partial selection with whitespace-only PKGS"

# Test 7: partial selection with leading/trailing whitespace PKGS -> run=true
result=$(selector "partial" " github.com/hivecommons/hive/pkg/config ")
assert_equal "run=true" "$result" "partial selection with whitespace-padded PKGS"

# Test 8: SELECTION with whitespace -> should be trimmed
result=$(selector " partial " "")
assert_equal "run=false" "$result" "partial selection with whitespace (trimmed)"

echo ""
echo "Results: $passed passed, $failed failed"
if [ "$failed" -gt 0 ]; then
  exit 1
fi
exit 0
