#!/usr/bin/env bash
# Exercises check-root-files.sh against hermetic throwaway git repositories:
# no network, and no writes outside one mktemp dir. Each case builds a repo
# (or a plain directory, where the case is about missing git metadata),
# runs the check, and asserts the exit status and the verdict printed.
#
# The check's job is to fail when a file that is not in the allowlist is
# tracked at a repository root. In CI it only ever sees this repository's
# own (clean) root, so the failure branch, the stale-entry notice, the
# malformed-allowlist exits, the subdirectory and untracked exclusions and
# the not-a-repo refusal would otherwise run for the first time on the day
# they matter. This test runs them on every change to the script (#29400).
#
# Usage: bash src/scripts/test-check-root-files.sh   (from the repository root)
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="${ROOT}/src/scripts/check-root-files.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/check-root-files-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

failures=0
pass() { printf '  ok: %s\n' "$*"; }
bad() {
  printf '  FAIL: %s\n' "$*"
  failures=$((failures + 1))
}
# Here-strings, not pipes, so a grep that stops reading early cannot turn
# pipefail into a false FAIL.
assert_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then pass "$msg"; else bad "$msg (missing: $needle)"; fi
}
assert_exit() {
  local want="$1" got="$2" msg="$3"
  if [ "$want" = "$got" ]; then pass "$msg (exit $got)"; else bad "$msg (want exit $want, got $got)"; fi
}

# run <dir> — the check under test. Prints its combined output and exits
# with its status, so a caller's command substitution sees both.
run() {
  local out status=0
  out="$(bash "$SCRIPT" "$1" 2>&1)" || status=$?
  printf '%s\n' "$out"
  return "$status"
}

# new_repo <dir> — a git repository with nothing staged yet.
new_repo() {
  git -c init.defaultBranch=main init -q "$1"
}

# allowlist <dir> <entry>... — write the allowlist fixture. Write it before
# staging: the staging helper's `git add -A` picks it up like any root file.
allowlist() {
  local dir="$1" entry
  shift
  {
    echo "# fixture allowlist"
    for entry in "$@"; do printf '%s\n' "$entry"; done
  } >"$dir/.root-files-allowlist.txt"
}

# stage <dir> <path>... — create the named files (empty, parent dirs must
# exist) and stage everything, the allowlist included.
stage() {
  local dir="$1" f
  shift
  for f in "$@"; do
    : >"$dir/$f"
  done
  git -C "$dir" add -A
}

echo "case 1: a root where every tracked file is allowed passes"
R="$TMP/case1"; new_repo "$R"; mkdir -p "$R/sub"
allowlist "$R" .root-files-allowlist.txt README.md
stage "$R" README.md sub/inner.txt
out="$(run "$R")"; assert_exit 0 "$?" "clean root passes"
assert_contains "$out" "root-files allowlist: ok" "clean root reports ok"

echo "case 2: a tracked root file missing from the allowlist fails, named"
R="$TMP/case2"; new_repo "$R"
allowlist "$R" .root-files-allowlist.txt README.md
stage "$R" README.md ci-watch.log
out="$(run "$R")"; assert_exit 1 "$?" "unallowed tracked root file fails"
assert_contains "$out" "ci-watch.log is tracked at the repository root but is not in" "failure names the stray file"
assert_contains "$out" "extend .gitignore" "failure names both ways out"

echo "case 3: allowing the file deliberately makes the same root pass"
R="$TMP/case3"; new_repo "$R"
allowlist "$R" .root-files-allowlist.txt README.md ci-watch.log
stage "$R" README.md ci-watch.log
out="$(run "$R")"; assert_exit 0 "$?" "allowlisted root passes"

echo "case 4: a stale allowlist entry passes with the line to remove"
R="$TMP/case4"; new_repo "$R"
allowlist "$R" .root-files-allowlist.txt README.md gone.txt
stage "$R" README.md
out="$(run "$R")"; assert_exit 0 "$?" "stale entry does not fail"
assert_contains "$out" "gone.txt no longer exists at the repository root" "stale entry prints a notice"

echo "case 5: files under a subdirectory are outside the gate"
R="$TMP/case5"; new_repo "$R"; mkdir -p "$R/sub/deep"
allowlist "$R" .root-files-allowlist.txt README.md
stage "$R" README.md sub/deep/inner.txt sub/another.txt
out="$(run "$R")"; assert_exit 0 "$?" "subdirectory files are not flagged"

echo "case 6: an untracked scratch file is invisible to the gate"
R="$TMP/case6"; new_repo "$R"
allowlist "$R" .root-files-allowlist.txt README.md
stage "$R" README.md
: >"$R/notes-scratch.txt"
out="$(run "$R")"; assert_exit 0 "$?" "untracked scratch is not flagged"

echo "case 7: dotfiles are gated like any other root file"
R="$TMP/case7"; new_repo "$R"
allowlist "$R" .root-files-allowlist.txt README.md
stage "$R" README.md .clomonitor.yml
out="$(run "$R")"; assert_exit 1 "$?" "unallowed dotfile fails"
assert_contains "$out" ".clomonitor.yml is tracked at the repository root" "failure names the dotfile"

echo "case 8: a duplicate allowlist entry is malformed"
R="$TMP/case8"; new_repo "$R"
allowlist "$R" .root-files-allowlist.txt README.md README.md
stage "$R" README.md
out="$(run "$R")"; assert_exit 2 "$?" "duplicate entry exits 2"
assert_contains "$out" "duplicate entry for README.md" "duplicate is reported"

echo "case 9: an allowlist entry with a directory part is malformed"
R="$TMP/case9"; new_repo "$R"
allowlist "$R" .root-files-allowlist.txt README.md sub/inner.txt
stage "$R" README.md
out="$(run "$R")"; assert_exit 2 "$?" "entry with a slash exits 2"
assert_contains "$out" "entry must name a root file, no directory part" "slash entry is reported"

echo "case 10: a missing allowlist is a usage error, not a silent pass"
R="$TMP/case10"; new_repo "$R"
stage "$R" README.md
out="$(run "$R")"; assert_exit 2 "$?" "missing allowlist exits 2"
assert_contains "$out" ".root-files-allowlist.txt not found" "missing allowlist is reported"

echo "case 11: a directory that is not a git work tree is refused"
R="$TMP/case11"; mkdir -p "$R"
allowlist "$R" README.md
out="$(run "$R")"; assert_exit 2 "$?" "non-repo directory exits 2"
assert_contains "$out" "is not a git work tree" "non-repo is reported"

echo
if [ "$failures" -eq 0 ]; then
  echo "check-root-files: all cases passed"
else
  echo "check-root-files: $failures case(s) failed"
fi
exit $((failures > 0 ? 1 : 0))
