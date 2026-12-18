#!/usr/bin/env bash
# Every bin/ node test suite must be run by a workflow (#24949).
#
# bin/lib/test-agent-pane-guard.test.js shipped in #24886 and no workflow ran
# it: .github/workflows/v2-ci.yml lists the bin/ node tests one by one, the
# new file was not in the list, and nothing failed. The suite passed locally,
# the file looked maintained, and CI was green because it never ran — the
# same invisible omission bin/test_bin_suites_wired.sh (#4363) closes for the
# bin/*.test.sh half. This guard closes the *.test.js half.
#
# The rule: a bin/**/*.test.js file must be executed by a node invocation in
# a workflow — named exactly (`node --test bin/foo.test.js`, or a plain
# `node bin/foo.test.js` for the self-executing assert-style suites), or
# covered by a glob argument such as `node --test bin/lib/*.test.js`. Deliberate
# exceptions go in UNWIRED_ON_PURPOSE with a reason, so "not in CI" stays a
# decision someone wrote down rather than something that happened.
#
# Run: bash bin/test_bin_js_suites_wired.sh
# Exit codes: 0 every suite is wired, 1 at least one is orphaned.

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# The only place a node suite is legitimately run from: a workflow file. The
# Justfile and githooks run shell suites, not node ones.
shopt -s nullglob
WORKFLOWS=("${ROOT}"/.github/workflows/*.yml "${ROOT}"/.github/workflows/*.yaml)

# Suites deliberately not run by any workflow. Format: path|reason, with the
# path relative to the repository root. Keep the reason specific enough that
# a reviewer can judge whether it still holds; an empty list is the healthy
# state.
UNWIRED_ON_PURPOSE=(
)

failures=0
checked=0

is_exempt() {
  local path="$1" entry
  for entry in "${UNWIRED_ON_PURPOSE[@]}"; do
    [[ "${entry%%|*}" == "$path" ]] && return 0
  done
  return 1
}

exempt_reason() {
  local path="$1" entry
  for entry in "${UNWIRED_ON_PURPOSE[@]}"; do
    if [[ "${entry%%|*}" == "$path" ]]; then
      printf '%s' "${entry#*|}"
      return 0
    fi
  done
  printf 'no reason recorded'
}

# node_args prints, one per line, every argument of a node invocation found
# in the workflow files: for `node --test a b` every non-flag token after
# --test, and for `node <path>` the path itself. `node --check x.js` and
# `node --version` contribute nothing — their first token is a flag, not a
# path being executed as a test.
node_args() {
  local line tokens i arg
  while IFS= read -r line; do
    read -r -a tokens <<< "$line"
    for ((i = 0; i < ${#tokens[@]}; i++)); do
      [[ "${tokens[$i]}" == "node" ]] || continue
      if [[ "$((i + 1))" -lt "${#tokens[@]}" && "${tokens[$((i + 1))]}" == "--test" ]]; then
        for arg in "${tokens[@]:$((i + 2))}"; do
          [[ "$arg" == -* ]] || printf '%s\n' "$arg"
        done
      elif [[ "$((i + 1))" -lt "${#tokens[@]}" ]]; then
        arg="${tokens[$((i + 1))]}"
        [[ "$arg" == -* ]] || printf '%s\n' "$arg"
      fi
    done
  done < <(grep -h '\bnode\b' "${WORKFLOWS[@]}" 2>/dev/null)
}

# covers reports whether arg runs path: either it names the file exactly, or
# it is a glob (contains *) that matches it — `bin/lib/*.test.js` covers
# bin/lib/test-agent-pane-guard.test.js.
covers() {
  local path="$1" arg="$2"
  [[ "$arg" == "./"* ]] && arg="${arg#./}"
  [[ "$arg" == "$path" ]] && return 0
  if [[ "$arg" == *"*"* ]]; then
    case "$path" in
      $arg) return 0 ;;
    esac
  fi
  return 1
}

printf '=== bin/ node test suites are wired into a workflow (#24949) ===\n\n'

mapfile -t ARGS < <(node_args)

while IFS= read -r path; do
  rel="${path#"$ROOT"/}"
  checked=$((checked + 1))

  wired=0
  for arg in "${ARGS[@]}"; do
    if covers "$rel" "$arg"; then
      wired=1
      break
    fi
  done

  if [[ "$wired" -eq 1 ]]; then
    printf '  PASS: %s\n' "$rel"
    continue
  fi

  if is_exempt "$rel"; then
    printf '  SKIP: %s — unwired on purpose: %s\n' "$rel" "$(exempt_reason "$rel")"
    continue
  fi

  printf '  FAIL: %s is not run by any workflow\n' "$rel"
  printf '        Add a step next to its siblings in .github/workflows/v2-ci.yml:\n'
  printf '          node --test %s\n' "$rel"
  printf '        (a glob like "node --test %s/*.test.js" also counts). If it\n' "$(dirname "$rel")"
  printf '        genuinely should not run in CI, add it to UNWIRED_ON_PURPOSE\n'
  printf '        in this file with the reason.\n'
  failures=$((failures + 1))
done < <(find "${ROOT}/bin" -name '*.test.js' | sort)

printf '\nChecked %d node suite(s), %d orphaned.\n' "$checked" "$failures"
[[ "$failures" -eq 0 ]] || exit 1
exit 0
