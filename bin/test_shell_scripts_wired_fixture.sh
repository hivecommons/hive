#!/usr/bin/env bash
# Exercise the inventory on a scratch tree (#26040, #27919). Trigger paths
# alone leave scripts orphaned, run steps wire them, and testdata is ignored.
#
# Run: bash bin/test_shell_scripts_wired_fixture.sh
# Exit codes: 0 every assertion holds, 1 at least one failed.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/bin/lib" "$work/dashboard" "$work/scripts/testdata" "$work/.github/workflows"
# Replace the production census with a single declaration for this fixture.
sed '/^UNWIRED_ON_PURPOSE=(/,/^)/c\UNWIRED_ON_PURPOSE=("dashboard/manual.py|host-only fixture")' \
  "${ROOT}/bin/test_shell_scripts_wired.sh" >"$work/bin/test_shell_scripts_wired.sh"
printf '#!/usr/bin/env bash\n' >"$work/bin/zz-fixture-trigger-only.sh"
printf '#!/usr/bin/env bash\n' >"$work/bin/zz-fixture-run-step.sh"
touch "$work/bin/lib/trigger-only.py" "$work/dashboard/orphan.py" "$work/dashboard/manual.py" \
  "$work/scripts/orphan-tool.py" "$work/scripts/run-step.py" "$work/scripts/testdata/fixture.py"
cat >"$work/.github/workflows/fixture.yml" <<'YAML'
on:
  pull_request:
    paths:
      - 'bin/zz-fixture-trigger-only.sh'
      - bin/zz-fixture-run-step.sh
      - 'bin/lib/trigger-only.py'
jobs:
  fixture:
    steps:
      - run: bash bin/zz-fixture-run-step.sh
      - run: python3 scripts/run-step.py
YAML

printf '=== inventory guard fixture (#26040, #27919) ===\n\n'
status=0
out="$(bash "$work/bin/test_shell_scripts_wired.sh" 2>&1)" || status=$?
if [[ "$status" -ne 1 ]]; then
  printf '  FAIL: expected the guard to reject orphaned scripts\n%s\n' "$out"
  exit 1
fi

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

check "trigger path filter is not wiring" "  FAIL: bin/zz-fixture-trigger-only.sh is not run by any workflow"
check "run step is wiring" "  PASS: bin/zz-fixture-run-step.sh"
check "a Python trigger path alone leaves an orphan" "  FAIL: bin/lib/trigger-only.py is not run by any workflow"
check "dashboard Python is inventoried" "  FAIL: dashboard/orphan.py is not run by any workflow"
check "a Python declaration records the reason" "  SKIP: dashboard/manual.py — unwired on purpose: host-only fixture"
check "scripts Python is inventoried" "  FAIL: scripts/orphan-tool.py is not run by any workflow"
check "a Python run step counts as wiring" "  PASS: scripts/run-step.py"
if [[ "$out" == *scripts/testdata/fixture.py* ]]; then
  printf '  FAIL: testdata entered the production inventory\n'
  failures=$((failures + 1))
fi

printf '\n%d assertion(s) failed.\n' "$failures"
[[ "$failures" -eq 0 ]] || exit 1
exit 0
