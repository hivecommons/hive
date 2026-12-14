#!/usr/bin/env bash
# Test for the test-rest affected-package selector logic.
# This mirrors the selector step in v2-tests.yml test-rest job, including the
# non-code diff classification gate, and exercises
# .github/scripts/non-code-diff.sh against the real path shapes of
# hivecommons/hive#23896 (docs/deploy/changelog) and #23898 (workflows only).
set -uo pipefail

# Selector function extracted from the workflow (FIXED VERSION)
selector() {
  local SELECTION="$1"
  local PKGS="$2"
  local NON_CODE="${3:-false}"
  # Trim whitespace from all variables (bash parameter expansion)
  # Remove leading whitespace
  SELECTION="${SELECTION#"${SELECTION%%[![:space:]]*}"}"
  # Remove trailing whitespace
  SELECTION="${SELECTION%"${SELECTION##*[![:space:]]}"}"
  PKGS="${PKGS#"${PKGS%%[![:space:]]*}"}"
  PKGS="${PKGS%"${PKGS##*[![:space:]]}"}"
  NON_CODE="${NON_CODE#"${NON_CODE%%[![:space:]]*}"}"
  NON_CODE="${NON_CODE%"${NON_CODE##*[![:space:]]}"}"

  if [ "$NON_CODE" = true ]; then
    echo "run=false"
    return 0
  elif [ "$SELECTION" = partial ] && [ -z "$PKGS" ]; then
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

# --- Non-code diff classification (#23896/#23898 follow-up) ---
#
# classify <paths...> pipes the paths to the real classifier script and
# prints its verdict; the fixtures are the actual changed paths of
# hivecommons/hive#23896 (runner-pool docs PR that paid the full matrix)
# and #23898 (workflows-only PR).
CLASSIFIER="$(cd "$(dirname "$0")" && pwd)/non-code-diff.sh"

classify() {
  printf '%s\n' "$@" | bash "$CLASSIFIER"
}

# Test 9: docs-only diff (the #23896 shape) classifies non-code, so every
# heavy lane skips regardless of what the dependency analysis selected
# (affected-go-packages.sh fails closed to the full suite for out-of-src
# paths, which is why SELECTION is full here).
result=$(classify \
  "changelog.d/changed-23896-ci-runner-pool-b.md" \
  "src/deploy/ci-runners/lke/hive-runners-lke-b-values.yaml" \
  "src/deploy/ci-runners/lke/terraform/main.tf" \
  "src/deploy/ci-runners/lke/terraform/variables.tf" \
  "README.md")
assert_equal "non-code" "$result" "docs-only diff (#23896 shape) classifies non-code"

# ... and the selector honors it even on a full selection with packages.
result=$(selector "full" "github.com/hivecommons/hive/pkg/config" true)
assert_equal "run=false" "$result" "docs-only diff skips the shard on a full selection"

result=$(selector "full" "github.com/hivecommons/hive/pkg/config" " true ")
assert_equal "run=false" "$result" "docs-only diff skips the shard with padded non-code flag"

# Test 10: a one-line Go change classifies code and runs everything.
result=$(classify "src/pkg/config/config.go")
assert_equal "code" "$result" "one-line Go change classifies code"

result=$(selector "full" "github.com/hivecommons/hive/pkg/config" false)
assert_equal "run=true" "$result" "one-line Go change runs the shard"

result=$(selector "partial" "github.com/hivecommons/hive/pkg/config" false)
assert_equal "run=true" "$result" "one-line Go change runs the shard on a partial selection"

# Test 11: a workflow-only diff (the #23898 shape) stays code: workflow
# changes are harness changes and must keep the full current behavior
# (fail closed toward running, never toward skipping).
result=$(classify \
  ".github/workflows/dco-post-merge.yml" \
  ".github/workflows/pr-auto-update.yml" \
  "changelog.d/changed-23898.md")
assert_equal "code" "$result" "workflow-only diff (#23898 shape) classifies code"

result=$(selector "full" "github.com/hivecommons/hive/pkg/hub/spoke" false)
assert_equal "run=true" "$result" "workflow-only diff runs the Go shards (fail closed)"

# Test 12: an empty diff on a full selection still runs everything (the
# classifier fails closed on an empty changed-file list).
result=$(classify "")
assert_equal "code" "$result" "empty changed-file list classifies code (fail closed)"

result=$(selector "full" "github.com/hivecommons/hive/pkg/hub/spoke" false)
assert_equal "run=true" "$result" "empty diff on a full selection runs everything"

# Test 13: the allowlist is narrow. Each of these single-path diffs must
# classify code so the heavy lanes keep running.
for path in \
  "src/pkg/hub/spoke/spoke.go" \
  "src/Dockerfile" \
  "src/Dockerfile.contributor" \
  ".github/workflows/v2-tests.yml" \
  ".github/scripts/affected-go-packages.sh" \
  ".github/scripts/non-code-diff.sh" \
  "src/deploy/entrypoint.sh" \
  "src/deploy/hive.yaml" \
  "src/deploy/ci-runners/Dockerfile" \
  "src/deploy/ci-runners/runner-image-patch.yaml" \
  "src/docs/env-vars.md" \
  "src/pkg/dashboard/webstatic/app.js" \
  "bin/hive-gh" \
  "config/hive.yaml" \
  "Justfile" \
  "dashboard/openapi.json" \
  "NOTICE"
do
  result=$(classify "$path")
  assert_equal "code" "$result" "single-path diff '$path' classifies code"
done

# Test 14: every safe path class from the allowlist, mixed, is non-code.
result=$(classify \
  "changelog.d/fixed-12345-example.md" \
  "CHANGELOG.md" \
  "docs/agent-configuration.md" \
  "docs/podman-ci-runner-map.md" \
  "README.md" \
  "UPGRADE.md" \
  ".github/PULL_REQUEST_TEMPLATE.md" \
  "src/deploy/ci-runners/lke/README.md" \
  "src/deploy/ci-runners/lke/hive-runners-lke-values.yaml")
assert_equal "non-code" "$result" "mixed safe-path diff classifies non-code"

# Test 15: one code path anywhere in the diff flips the whole verdict.
result=$(classify \
  "README.md" \
  "docs/agent-configuration.md" \
  "changelog.d/changed-example.md" \
  "src/cmd/hive/main.go")
assert_equal "code" "$result" "one Go file among docs flips the verdict to code"

# Test 16: a missing classifier is a test-harness error, not a silent pass.
if [ ! -f "$CLASSIFIER" ]; then
  echo "FAIL: classifier script not found at $CLASSIFIER"
  failed=$((failed + 1))
else
  echo "PASS: classifier script present"
  passed=$((passed + 1))
fi

echo ""
echo "Results: $passed passed, $failed failed"
if [ "$failed" -gt 0 ]; then
  exit 1
fi
exit 0
