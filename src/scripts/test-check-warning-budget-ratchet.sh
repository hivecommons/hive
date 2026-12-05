#!/usr/bin/env bash
# test-check-warning-budget-ratchet.sh — exercises
# src/scripts/check-warning-budget-ratchet.sh (#21518) with stub `go` and
# `staticcheck` binaries, so no real analysis runs. Every case must exit 0:
# the ratchet is report-only.
#
# Usage: src/scripts/test-check-warning-budget-ratchet.sh
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GUARD="${HERE}/check-warning-budget-ratchet.sh"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin" "$TMP/mod"

# Each stub prints $<NAME>_OUT and exits $<NAME>_RC.
cat >"$TMP/bin/go" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "${VET_OUT:-}"
exit "${VET_RC:-0}"
STUB
cat >"$TMP/bin/staticcheck" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "${SC_OUT:-}"
exit "${SC_RC:-0}"
STUB
chmod +x "$TMP/bin/go" "$TMP/bin/staticcheck"

TWO=$'# example.com/p\na.go:1:2: first\nvet: ./b.go:3:4: second'

fail=0
LAST_OUT=""

# run <baseline contents>; tool behaviour comes from VET_*/SC_* variables.
run() {
  local rc
  printf '%s\n' "$1" >"$TMP/mod/baseline.txt"
  LAST_OUT="$(cd "$TMP/mod" && PATH="$TMP/bin:$PATH" bash "$GUARD" baseline.txt 2>&1)"; rc=$?
  if [[ $rc -ne 0 ]]; then
    echo "  FAIL: guard exited ${rc}; it must never fail"
    fail=1
  fi
}

expect_mentions() {
  local needle="$1" desc="$2"
  if grep -qF -- "$needle" <<< "$LAST_OUT"; then
    echo "  ok: $desc"
  else
    echo "  FAIL: $desc (no mention of '${needle}')"
    echo "$LAST_OUT" | sed 's/^/      | /'
    fail=1
  fi
}

export VET_OUT="$TWO" VET_RC=1 SC_OUT="" SC_RC=0

run $'2 go-vet\n0 staticcheck'
expect_mentions "go-vet ok (2 warnings, budget 2)" "count at budget"
expect_mentions "staticcheck ok (0 warnings, budget 0)" "clean tool"

run '1 go-vet'
expect_mentions "::warning::warning-budget ratchet: go-vet reports 2 warnings, over its budget of 1" "over budget warns"
expect_mentions "Add to baseline.txt: 0 staticcheck" "missing entry is reported"

run '5 go-vet'
expect_mentions 'change "5 go-vet" to "2 go-vet"' "under budget suggests the new line"

run $'nonsense\n2 go-vet\n3 go-vet'
expect_mentions "malformed entry ignored: nonsense" "malformed entry"
expect_mentions "duplicate entry ignored for go-vet" "duplicate entry"
expect_mentions "go-vet ok (2 warnings, budget 2)" "first entry wins"

VET_OUT="cannot load packages" VET_RC=2
run '0 go-vet'
expect_mentions "go-vet skipped, it exited 2" "broken tool is not counted as zero"

LAST_OUT="$(cd "$TMP/mod" && bash "$GUARD" absent.txt 2>&1)" || { echo "  FAIL: missing baseline failed the guard"; fail=1; }
expect_mentions "baseline absent.txt not found" "missing baseline"

exit "$fail"
