#!/usr/bin/env bash
# Every non-test script directly under bin/ must have a first-column row in
# bin/README.md (#28893).
#
# CONTRIBUTING.md points contributors at bin/README.md as "the
# script-by-script index" of the deterministic layer, and the index has
# drifted at least four times (#5972, #5253, #8213, #28893): a script ships,
# CI stays green because nothing FAILS when a file simply never gets a row,
# and the next reader tracing a deployment cannot find what they are looking
# at. An operator debugging a brokered relay, or an agent asking why `go
# test` is blocked in a pod, both end at an index that stopped listing
# scripts. Each omission was invisible for the same reason the unwired
# suites of #4363 were: the file exists, it looks maintained, and nothing
# fails when the index simply never names it.
#
# The rule: a file directly under bin/ that is not the README itself and not
# a test suite (`*.test.*`, `test_*`) must appear as a first-column row —
# `| `name` | … |` — in bin/README.md. A mention inside another row's
# description does not count: the index's job is to be scannable, and a
# script named only in prose is a script a reader scans past.
#
# This guard is itself a bin/ test suite and is wired like any other
# (shell-gate.yml, next to its siblings).
#
# Run: bash bin/test_bin_readme_index.sh
# Exit codes: 0 every non-test script is indexed, 1 at least one is not.

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
INDEX="${ROOT}/bin/README.md"

failures=0
checked=0

printf '=== bin/ non-test scripts are indexed in bin/README.md (#28893) ===\n\n'

shopt -s nullglob
for path in "${ROOT}"/bin/*; do
  name="$(basename "$path")"

  # Only files directly under bin/: the subdirectories (lib/, fakehub/,
  # testdata/) are libraries and fixtures reached through the scripts that
  # ARE indexed, and the index itself is not a script.
  [[ -f "$path" ]] || continue
  [[ "$name" == "README.md" ]] && continue

  # Test suites are deliberately listed in their own table and churn with
  # every PR; this guard keeps to the production scripts, whose omission is
  # what sends a reader to the index in the first place.
  case "$name" in
    *.test.*|test_*) continue ;;
  esac

  checked=$((checked + 1))

  # A first-column row, not a mention in prose: every table renders as
  # `| `name` | <stage> | <purpose> |`.
  if grep -qF -- "| \`$name\` |" "$INDEX"; then
    printf '  PASS: %s\n' "$name"
    continue
  fi

  printf '  FAIL: %s has no row in bin/README.md\n' "$name"
  printf '        Add a first-column row to the matching table:\n'
  printf '          | \`%s\` | <stage> | <purpose> |\n' "$name"
  printf '        If the file is a test suite the patterns missed, name it\n'
  printf '        test_*.sh or *.test.* instead of adding a production row.\n'
  failures=$((failures + 1))
done

printf '\nChecked %d script(s), %d unindexed.\n' "$checked" "$failures"
[[ "$failures" -eq 0 ]] || exit 1
exit 0
