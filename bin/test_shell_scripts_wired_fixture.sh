#!/usr/bin/env bash
# Fixture test for bin/test_shell_scripts_wired.sh (#26040): a workflow's
# trigger path filter names files that START a lane, not files the lane
# runs, so it must not count as a script being wired. A run step must.
#
# Run: bash bin/test_shell_scripts_wired_fixture.sh
# Exit codes: 0 every assertion holds, 1 at least one failed.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/bin" "$work/dashboard" "$work/scripts" "$work/.github/workflows"
cp "${ROOT}/bin/test_shell_scripts_wired.sh" "$work/bin/test_shell_scripts_wired.sh"
printf '#!/usr/bin/env bash\n' >"$work/bin/zz-fixture-trigger-only.sh"
printf '#!/usr/bin/env bash\n' >"$work/bin/zz-fixture-run-step.sh"
cat >"$work/.github/workflows/fixture.yml" <<'YAML'
on:
  pull_request:
    paths:
      - 'bin/zz-fixture-trigger-only.sh'
      - bin/zz-fixture-run-step.sh
jobs:
  fixture:
    steps:
      - run: bash bin/zz-fixture-run-step.sh
YAML

out="$(bash "$work/bin/test_shell_scripts_wired.sh" 2>&1)"

failures=0
check() {
  local what="$1" want="$2"
  if printf '%s\n' "$out" | grep -qF -- "$want"; then
    printf '  PASS: %s\n' "$what"
  else
    printf '  FAIL: %s (the guard did not print: %s)\n' "$what" "$want"
    failures=$((failures + 1))
  fi
}

printf '=== inventory guard fixture: trigger path filters are not wiring (#26040) ===\n\n'
check "trigger path filter is not wiring" "  FAIL: bin/zz-fixture-trigger-only.sh is not run by any workflow"
check "run step is wiring" "  PASS: bin/zz-fixture-run-step.sh"

printf '\n%d assertion(s) failed.\n' "$failures"
[[ "$failures" -eq 0 ]] || exit 1
exit 0
