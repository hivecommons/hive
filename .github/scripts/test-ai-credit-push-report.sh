#!/usr/bin/env bash
# Tests for ai-credit-push-report.sh, in a throwaway repository.
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ai-credit-push-report.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cd "$work"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=Ada GIT_AUTHOR_EMAIL=ada@example.com GIT_COMMITTER_NAME=Ada GIT_COMMITTER_EMAIL=ada@example.com
credit='Co-Authored-By: Claude Code <noreply@anthropic.com>'
fail() { echo "FAIL: $1" >&2; exit 1; }

git init -q -b v6 .
git commit -q --allow-empty -m "base"
base="$(git rev-parse HEAD)"
git checkout -q -b side
git commit -q --allow-empty -m "clean change" -m "Co-authored-by: Claude Dupont <claude.dupont@example.com>"
git checkout -q v6

# The message of the merge itself, which no pull request check sees.
git merge -q --no-ff side -m "Merge pull request #1" -m "$credit"
merge="$(git rev-parse HEAD)"
out="$(bash "$script" "${base}..${merge}")" || fail "a credit line must not fail the push run"
grep -qF "WARN ${merge} ai-attribution ${credit}" <<< "$out" || fail "the merge commit's credit line is not reported: $out"
grep -qF "::warning " <<< "$out" || fail "no annotation: $out"
grep -qxF "1 AI credit line(s) in the pushed commits" <<< "$out" || fail "a person was counted as a tool: $out"

# Already on another release line: reported there, not again.
git branch v5
out="$(bash "$script" "${base}..${merge}" v5 no-such-ref)"
grep -qxF "0 AI credit line(s) in the pushed commits" <<< "$out" || fail "a commit of another line is reported again: $out"

# A range that cannot be read is an error, not a clean report.
if bash "$script" "no-such-ref..${merge}" > /dev/null 2>&1; then fail "an unreadable range passed"; fi
echo "PASS"
