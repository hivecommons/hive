#!/usr/bin/env bash
# Exercise the inventory on a scratch tree (#26040, #27919, #28039). Trigger
# paths alone leave scripts orphaned, run steps wire them, and testdata is
# ignored. src/scripts/ is inventoried too: its run steps and its own test-*
# suites wire a script, and a suite itself is not production inventory.
# hack/ is inventoried as well (#28216), without its installed node_modules.
#
# Run: bash bin/test_shell_scripts_wired_fixture.sh
# Exit codes: 0 every assertion holds, 1 at least one failed.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/bin/lib" "$work/dashboard" "$work/scripts/testdata" "$work/src/scripts" "$work/.github/workflows" \
  "$work/hack/tool/node_modules/dep"
# Replace the production census with a single declaration for this fixture.
sed '/^UNWIRED_ON_PURPOSE=(/,/^)/c\UNWIRED_ON_PURPOSE=("dashboard/manual.py|host-only fixture")' \
  "${ROOT}/bin/test_shell_scripts_wired.sh" >"$work/bin/test_shell_scripts_wired.sh"
printf '#!/usr/bin/env bash\n' >"$work/bin/zz-fixture-trigger-only.sh"
printf '#!/usr/bin/env bash\n' >"$work/bin/zz-fixture-run-step.sh"
printf '#!/usr/bin/env bash\n' >"$work/src/scripts/zz-fixture-orphan.sh"
printf '#!/usr/bin/env bash\n' >"$work/src/scripts/zz-fixture-run-step.sh"
printf '#!/usr/bin/env bash\n' >"$work/src/scripts/zz-fixture-suite-run.sh"
# A src/scripts test suite: corpus source, not production inventory.
cat >"$work/src/scripts/test-zz-fixture-suite.sh" <<'SUITE'
#!/usr/bin/env bash
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
bash "${script_dir}/zz-fixture-suite-run.sh"
SUITE
touch "$work/bin/lib/trigger-only.py" "$work/dashboard/orphan.py" "$work/dashboard/manual.py" \
  "$work/scripts/orphan-tool.py" "$work/scripts/run-step.py" "$work/scripts/testdata/fixture.py" \
  "$work/hack/tool/orphan-harness.py" "$work/hack/tool/orphan-record.sh" \
  "$work/hack/tool/node_modules/dep/vendored.sh"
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
      - run: bash src/scripts/zz-fixture-run-step.sh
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
  # A here-string, not `printf | grep -q`: grep -q exits on the first match,
  # and under `set -o pipefail` a printf that has not finished writing when
  # grep exits fails on SIGPIPE, turning a passing assertion into a failing
  # one (observed as "write error: Broken pipe" on the v6-to-v7 sync head
  # aebfd75c22, where it alone reddened the shellcheck ratchet job).
  if grep -qF -- "$want" <<<"$out"; then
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
check "src/scripts shell is inventoried" "  FAIL: src/scripts/zz-fixture-orphan.sh is not run by any workflow"
check "a src/scripts run step is wiring" "  PASS: src/scripts/zz-fixture-run-step.sh"
check "a src/scripts test suite is wiring" "  PASS: src/scripts/zz-fixture-suite-run.sh"
check "hack Python is inventoried" "  FAIL: hack/tool/orphan-harness.py is not run by any workflow"
check "hack shell is inventoried" "  FAIL: hack/tool/orphan-record.sh is not run by any workflow"
if [[ "$out" == *node_modules* ]]; then
  printf '  FAIL: node_modules entered the production inventory\n'
  failures=$((failures + 1))
fi
if [[ "$out" == *scripts/testdata/fixture.py* ]]; then
  printf '  FAIL: testdata entered the production inventory\n'
  failures=$((failures + 1))
fi
if [[ "$out" == *src/scripts/test-zz-fixture-suite.sh* ]]; then
  printf '  FAIL: a src/scripts test suite entered the production inventory\n'
  failures=$((failures + 1))
fi

printf '\n%d assertion(s) failed.\n' "$failures"
[[ "$failures" -eq 0 ]] || exit 1
exit 0
