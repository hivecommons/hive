#!/usr/bin/env bash
# Every test suite under src/scripts/ must be run by something (#26015).
#
# This is the src/scripts/ sibling of bin/test_bin_suites_wired.sh (#4363) and
# src/deploy/test_deploy_suites_wired.sh (#5529), and it exists because the
# same hole was measurably open here. src/scripts/ suites are wired
# INDIVIDUALLY, by name, in a workflow step, and the bin/ guards that look for
# orphaned suites stop at bin/ — their SEARCH_PATHS and file discovery never
# look at src/scripts/. An omission therefore produces no failure: nothing
# fails when a test file is simply never named. The suite passes locally, the
# file looks maintained, and CI is green because it never ran.
#
# Four live instances, all found by accident rather than by a gate (#26015):
#
#   test-comment-merged-refs.sh          — pins scripts/comment-merged-refs.sh,
#                                          which refs-sweep.yml and
#                                          issue-confirm-fixed.yml run in
#                                          production automation;
#                                          src/docs/notifications.md even says
#                                          this suite pins that behaviour.
#   test-derive-release-version.sh       — pins scripts/derive-release-version.sh,
#                                          which tagged-release.yml and v2-ci.yml
#                                          depend on for version derivation.
#   test-gh-quota-report.sh              — pins the operator-facing
#                                          scripts/gh-quota-report.sh.
#   test-hive-open-pr-coauthors.sh       — pins the coauthor seam of
#                                          bin/hive-open-pr.sh while its
#                                          identity-resolution sibling
#                                          (test-issue-coauthor.sh) WAS wired,
#                                          which made the omission look
#                                          accidental rather than deliberate.
#
# The bar is "referenced ANYWHERE a suite can legitimately be run from" — a
# workflow, the Justfile, or a githook — not "referenced in v2-ci.yml".
# Several suites live correctly in specialised lanes (docs-link-check.yml,
# cli-pin-bump.yml, dco-post-merge.yml, monthly-outcomes.yml) because those
# workflows own the scripts under test. Demanding v2-ci.yml specifically would
# fail them for being in the right place.
#
# Run: bash src/scripts/test-scripts-suites-wired.sh
# Exit codes: 0 every suite is wired, 1 at least one is orphaned.

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_ROOT="$(cd "${ROOT}/.." && pwd)"

# Places a suite can legitimately be run from. Same set the bin/ guard (#4363)
# searches, so a suite wired by a `just` recipe or a hook counts here exactly
# as it counts there.
SEARCH_PATHS=(".github" "Justfile" "githooks")

# Files matching test-* that are NOT suites and must not be required to be
# wired as one. Format: filename|reason.
NOT_A_SUITE=(
)

# Real suites deliberately not in CI. Format: filename|reason. Keep the reason
# specific enough that a reviewer can judge whether it still holds; an empty
# list is the healthy state.
UNWIRED_ON_PURPOSE=(
  "test-crux-publish-keep.sh|v7 retired the crux-sync mirror that ran it (#23890): crux is the source of truth and v7 consumes it as a module, so no v7 workflow runs crux-publish.sh. v6 still wires this suite in crux-sync.yml."
  "test-crux-tag-target.sh|v7 retired the crux-sync mirror that ran it (#23890): crux is the source of truth and v7 consumes it as a module, so no v7 workflow tags crux releases from a hive sync. v6 still wires this suite in crux-sync.yml."
)

failures=0
checked=0

is_exempt() {
  local name="$1" entry
  for entry in "${UNWIRED_ON_PURPOSE[@]}"; do
    [[ "${entry%%|*}" == "$name" ]] && return 0
  done
  return 1
}

is_not_a_suite() {
  local name="$1" entry
  for entry in "${NOT_A_SUITE[@]}"; do
    [[ "${entry%%|*}" == "$name" ]] && return 0
  done
  return 1
}

not_a_suite_reason() {
  local name="$1" entry
  for entry in "${NOT_A_SUITE[@]}"; do
    if [[ "${entry%%|*}" == "$name" ]]; then
      printf '%s' "${entry#*|}"
      return 0
    fi
  done
  printf 'no reason recorded'
}

exempt_reason() {
  local name="$1" entry
  for entry in "${UNWIRED_ON_PURPOSE[@]}"; do
    if [[ "${entry%%|*}" == "$name" ]]; then
      printf '%s' "${entry#*|}"
      return 0
    fi
  done
  printf 'no reason recorded'
}

printf '=== src/scripts/ test suites are wired into something (#26015) ===\n\n'

# A checker aimed at a path matching no files exits 0 and reports success,
# which is indistinguishable from "everything is wired" (#5388). Every search
# path that exists and the suite glob are therefore asserted non-empty BEFORE
# any per-suite verdict is printed.
search_roots=()
for where in "${SEARCH_PATHS[@]}"; do
  if [[ -e "${REPO_ROOT}/${where}" ]]; then
    search_roots+=("${REPO_ROOT}/${where}")
  fi
done
if [[ "${#search_roots[@]}" -eq 0 ]]; then
  printf 'FATAL: none of %s exist — nothing to check references against.\n' \
    "${SEARCH_PATHS[*]}"
  exit 1
fi

shopt -s nullglob
suites=("${ROOT}"/scripts/test-*.sh "${ROOT}"/scripts/test-*.py)
if [[ "${#suites[@]}" -eq 0 ]]; then
  printf 'FATAL: no src/scripts/test-* suites matched — the glob is wrong,\n'
  printf '       not the tree. Passing here would assert nothing.\n'
  exit 1
fi

printf 'Scanning %s for %d suite(s).\n\n' "${SEARCH_PATHS[*]}" "${#suites[@]}"

for path in "${suites[@]}"; do
  name="$(basename "$path")"

  # Helpers are excluded before counting: they are not suites, so they are
  # neither "checked" nor eligible to be orphaned.
  if is_not_a_suite "$name"; then
    printf '  ----: %s — not a suite: %s\n' "$name" "$(not_a_suite_reason "$name")"
    continue
  fi

  # This guard is itself a suite and is checked like any other; skipping it
  # would be the exact hole it exists to close.
  checked=$((checked + 1))

  # Fixed-string grep for the basename anywhere a suite can be invoked from.
  # Grep rather than parsing YAML on purpose: a `run:` line, a matrix entry, a
  # `just` recipe and a hook all name the file the same way, and a reference
  # that is only a comment still tells a reader where to look. -F so a name is
  # never read as a pattern.
  refs=0
  for where in "${search_roots[@]}"; do
    if grep -rqF -- "$name" "$where" 2>/dev/null; then
      refs=1
      break
    fi
  done

  if [[ "$refs" -eq 1 ]]; then
    printf '  PASS: %s\n' "$name"
    continue
  fi

  if is_exempt "$name"; then
    printf '  SKIP: %s — unwired on purpose: %s\n' "$name" "$(exempt_reason "$name")"
    continue
  fi

  printf '  FAIL: %s is not run by any workflow, Justfile target, or hook\n' "$name"
  printf '        Add a step next to its siblings in .github/workflows/v2-ci.yml:\n'
  printf '          - name: <what it guards>\n'
  printf '            run: bash scripts/%s\n' "$name"
  printf '        A specialised lane that owns the script under test\n'
  printf '        (docs-link-check.yml, cli-pin-bump.yml, ...) counts too.\n'
  printf '        If it genuinely should not run in CI, add it to\n'
  printf '        UNWIRED_ON_PURPOSE in this file with the reason.\n'
  failures=$((failures + 1))
done

printf '\nChecked %d suite(s), %d orphaned.\n' "$checked" "$failures"
[[ "$failures" -eq 0 ]] || exit 1
exit 0
