#!/usr/bin/env bash
# test-check-changelog-fragment.sh — drives src/scripts/check-changelog-fragment.sh
# over fixture git histories and pins the fragment name it hands a failing PR
# (#24596), because changelog-fragment-guard.yml's autofix creates exactly
# that file:
#
#   - the category comes from the PR title, else the branch, else `changed`;
#   - the id is the PR number plus a slug of the branch's last segment, reduced
#     to [a-z0-9-] and capped at 48 characters with no trailing dash, so a
#     hostile branch name can neither leave changelog.d/ nor carry shell syntax;
#   - SUGGESTED_OUT is written only for a true "no fragment" failure: a
#     misnamed fragment fails with a `git mv` hint and no suggestion, so the
#     autofix never adds a twin next to it; a valid fragment passes with none.
#
# Usage: src/scripts/test-check-changelog-fragment.sh
set -uo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
guard="$script_dir/check-changelog-fragment.sh"
tmp_root=${TMPDIR:-"$script_dir/../.test-tmp"}
mkdir -p "$tmp_root"
tmp=$(mktemp -d "$tmp_root/check-changelog-fragment.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

fail=0
note_fail() { echo "  FAIL: $*"; fail=1; }
note_ok()   { echo "  ok: $*"; }

# new_repo NAME [FILE...] — a repo whose HEAD adds src/pkg/x.go plus FILEs on
# top of a base commit; prints its directory. BASE_SHA is HEAD~1.
new_repo() {
  local dir="$tmp/$1"
  shift
  git init -q "$dir"
  git -C "$dir" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false commit -q --allow-empty -m base
  mkdir -p "$dir/src/pkg" "$dir/changelog.d"
  echo 'package pkg' > "$dir/src/pkg/x.go"
  local f
  for f in "$@"; do
    printf -- '- an entry.\n' > "$dir/$f"
  done
  git -C "$dir" add -A
  git -C "$dir" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false commit -q -m change
  printf '%s' "$dir"
}

# run_guard DIR PR_NUMBER PR_TITLE HEAD_REF — runs the guard; sets $status,
# $out and $suggested (empty when SUGGESTED_OUT was not written).
run_guard() {
  local dir=$1 sfile="$1.suggested"
  rm -f "$sfile"
  # GITHUB_HEAD_REF is the guard's fallback for an empty HEAD_REF and is set
  # on the CI runner, so drop it to keep the fixture's branch the only input.
  out=$(cd "$dir" && env -u GITHUB_HEAD_REF -u HAS_NO_CHANGELOG_LABEL BASE_REF=v6 BASE_SHA=HEAD~1 \
    PR_NUMBER="$2" PR_TITLE="$3" HEAD_REF="$4" SUGGESTED_OUT="$sfile" bash "$guard" 2>&1)
  status=$?
  suggested=""
  [ -s "$sfile" ] && suggested=$(cat "$sfile")
}

# expect_suggestion CASE PR TITLE HEAD_REF WANT
expect_suggestion() {
  local dir
  dir=$(new_repo "$1")
  run_guard "$dir" "$2" "$3" "$4"
  if [ "$status" -ne 1 ]; then
    note_fail "$1: exit $status, want 1"
  elif [ "$suggested" != "$5" ]; then
    note_fail "$1: suggested '$suggested', want '$5'"
  elif ! grep -qF "create $5" <<<"$out"; then
    note_fail "$1: error does not name $5"
  else
    note_ok "$1 -> $5"
  fi
}

echo "category and id of the suggested fragment"
expect_suggestion title-fix      42 '🐛 hub: stop a crash' 'feat/hub-crash'    'changelog.d/fixed-42-hub-crash.md'
expect_suggestion title-feat     42 '✨ add a knob'        'fix/knob'          'changelog.d/added-42-knob.md'
expect_suggestion title-security 42 'harden CVE-2026-1 path' 'x/sec-path'    'changelog.d/security-42-sec-path.md'
expect_suggestion branch-only    42 'Rework the loop'      'fix/Loop_Rework'   'changelog.d/fixed-42-loop-rework.md'
expect_suggestion default        42 'Rework the loop'      'lane/loop'         'changelog.d/changed-42-loop.md'
expect_suggestion no-branch      42 'Rework the loop'      ''                  'changelog.d/changed-42.md'
expect_suggestion long-slug      42 'Rework' "lane/$(printf 'a%.0s' {1..47})-bbbb" \
  "changelog.d/changed-42-$(printf 'a%.0s' {1..47}).md"

echo "hostile branch names stay inside changelog.d/"
dir=$(new_repo hostile)
run_guard "$dir" 7 'Rework' 'lane/..$(touch pwned);`id`..'
if [ "$status" -ne 1 ] || ! grep -qE '^changelog\.d/changed-7-[a-z0-9-]+\.md$' <<<"$suggested"; then
  note_fail "hostile: exit $status, suggested '$suggested'"
elif [ -e "$dir/pwned" ] || [ -e pwned ]; then
  note_fail "hostile: the branch name was executed"
else
  note_ok "hostile -> $suggested"
fi

echo "only a missing fragment produces a suggestion"
dir=$(new_repo misnamed changelog.d/fix-crash.md)
run_guard "$dir" 42 '🐛 fix' 'fix/crash'
if [ "$status" -ne 1 ] || [ -n "$suggested" ]; then
  note_fail "misnamed: exit $status, suggested '$suggested'; want exit 1 and no suggestion"
elif ! grep -qF 'git mv changelog.d/fix-crash.md changelog.d/fixed-crash.md' <<<"$out"; then
  note_fail "misnamed: no git mv hint in: $out"
else
  note_ok "misnamed fragment names the rename, suggests nothing"
fi

dir=$(new_repo present changelog.d/fixed-42-crash.md)
run_guard "$dir" 42 '🐛 fix' 'fix/crash'
if [ "$status" -ne 0 ] || [ -n "$suggested" ]; then
  note_fail "present: exit $status, suggested '$suggested'; want exit 0 and no suggestion"
else
  note_ok "valid fragment passes, suggests nothing"
fi

if [ "$fail" -ne 0 ]; then
  echo "FAILED"
  exit 1
fi
echo "PASS"
