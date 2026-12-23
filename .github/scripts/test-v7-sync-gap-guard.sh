#!/usr/bin/env bash
# test-v7-sync-gap-guard.sh — exercises .github/scripts/v7-sync-gap-guard.sh
# (the v7-sync "never succeed while the gap persists" gate) plus the wiring
# that connects it, and the NOTICE regeneration, to .github/workflows/v7-sync.yml.
#
# The guard's decision table:
#   - no PR opened or refreshed  -> exit 0 (conflict / stale-pin / level runs
#     already stopped loudly on their own)
#   - PR opened by this run      -> exit 0 (the sync moved forward: the PR now
#     waits on CI and a merge commit)
#   - PR already open (refresh)  -> exit 1 with ::error:: naming the PR; the
#     previous sync never landed, so v7 is still behind v6
#
# The wiring assertions keep the guard and the NOTICE regeneration attached
# to the workflow: the 2026-12-21 incident was exactly a run that refreshed
# an unmergeable sync PR (stale NOTICE, no lgtm, needs-human) and exited
# green, so removing either wire silently restores the no-op.
set -euo pipefail

GUARD="$(cd "$(dirname "$0")" && pwd)/v7-sync-gap-guard.sh"
WORKFLOW="$(cd "$(dirname "$0")/.." && pwd)/workflows/v7-sync.yml"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
fail=0

run_guard() {
  local name="$1" want="$2"
  shift 2
  local rc=0
  ( env "$@" bash "${GUARD}" ) >"$WORK/$name.log" 2>&1 || rc=$?
  if [ "$want" = ok ] && [ "$rc" -ne 0 ]; then
    echo "FAIL $name (want ok, rc=$rc)"; sed 's/^/  /' "$WORK/$name.log"; fail=1
  elif [ "$want" = fail ] && [ "$rc" -eq 0 ]; then
    echo "FAIL $name (want fail, rc=0)"; sed 's/^/  /' "$WORK/$name.log"; fail=1
  else
    echo "ok   $name"
  fi
}

grep_log() {
  local name="$1" pattern="$2"
  if ! grep -q -- "$pattern" "$WORK/$name.log"; then
    echo "FAIL $name (output missing '$pattern')"; sed 's/^/  /' "$WORK/$name.log"; fail=1
  fi
}

# Decision table.
run_guard no-pr ok PR_NUMBER= REFRESHED=false BEHIND=107
run_guard opened ok PR_NUMBER=25688 REFRESHED=false BEHIND=107
grep_log opened 'sync PR #25688 opened'

run_guard refreshed fail PR_NUMBER=25688 REFRESHED=true BEHIND=107
grep_log refreshed '::error::'
grep_log refreshed '#25688'
grep_log refreshed 'merge commit'

run_guard refreshed-nonbot fail PR_NUMBER=25688 REFRESHED=true BEHIND=6
grep_log refreshed-nonbot '::error::'

# Defaults: an unset REFRESHED must never fail the guard (it means the caller
# did not refresh, not that the gap silently closed).
run_guard default-not-refreshed ok PR_NUMBER=25688 REFRESHED= BEHIND=107

# Wiring: the workflow must stage and run the guard, record whether the sync
# PR was only refreshed, and regenerate NOTICE in the resolved build step
# (the stale NOTICE is what kept the 2026-12-21 sync PR unmergeable).
[ -f "${WORKFLOW}" ] || { echo "FAIL missing ${WORKFLOW}"; exit 1; }

wiring() {
  local name="$1" pattern="$2"
  if ! grep -q -- "$pattern" "${WORKFLOW}"; then
    echo "FAIL wiring-$name (v7-sync.yml no longer contains '$pattern')"
    fail=1
  else
    echo "ok   wiring-$name"
  fi
}

wiring stage-guard 'cp "${gap}" "$RUNNER_TEMP/v7-sync-gap-guard.sh"'
wiring run-guard 'bash "$RUNNER_TEMP/v7-sync-gap-guard.sh"'
wiring refreshed-output 'refreshed=true'
wiring created-output 'refreshed=false'
wiring notice-regen 'generate-notice.sh'

if [ "$fail" -ne 0 ]; then
  echo "test-v7-sync-gap-guard.sh: FAILURES above"
  exit 1
fi
echo "test-v7-sync-gap-guard.sh: all cases passed"
