#!/usr/bin/env bash
# v7-sync-gap-guard.sh — a v7-sync run must not report success while the
# v6 -> v7 gap is still open.
#
# WHY THIS SCRIPT EXISTS
#
# The sync workflow's job used to end at "a sync PR is open and refreshed":
# every run that found the previous sync PR still unmerged force-pushed a new
# merge onto it and exited 0. While that PR was blocked (a red gate, a
# missing lgtm, the needs-human hold), the workflow kept going green on every
# v6 push and v7 silently fell further behind — a green run that syncs
# nothing (observed 2026-12-21: v7 107 commits behind v6 through roughly
# twenty consecutive green refreshes of an unmergeable PR #25688).
#
# The contract is now: a run is green only when it advanced v7 (nothing to
# sync) or moved the sync forward (it opened the first sync PR for the gap,
# which then waits on CI and a merge), or it stopped loudly for a human
# (conflict, stale pin — those paths already exit non-zero). Refreshing an
# already-open sync PR means the previous sync never landed, so this script
# fails the run with the PR number and the action needed. The refresh itself
# still happens before this runs — the branch stays current — the run just
# refuses to call that state success.
#
# Env:
#   PR_NUMBER  the sync PR this run opened or refreshed (empty: none was)
#   REFRESHED  true when the PR already existed and this run only refreshed it
#   BEHIND     commits v7 was behind v6 when this run started
set -euo pipefail

PR_NUMBER="${PR_NUMBER:-}"
REFRESHED="${REFRESHED:-false}"
BEHIND="${BEHIND:-0}"

if [ -z "${PR_NUMBER}" ]; then
  # No PR was opened or refreshed on this run (behind=0, or the conflict /
  # stale-pin paths, which fail loudly on their own); nothing to verify.
  echo "v7-sync-gap-guard: no sync PR to verify; nothing to do."
  exit 0
fi

if [ "${REFRESHED}" != "true" ]; then
  echo "v7-sync-gap-guard: sync PR #${PR_NUMBER} opened for a ${BEHIND}-commit gap; v7 advances when it merges with a merge commit."
  exit 0
fi

echo "::error::v6 -> v7 sync did not land: sync PR #${PR_NUMBER} is still open, so v7 remains about ${BEHIND} commit(s) behind v6. This run refreshed the branch and restarted its checks, but the workflow does not report success while the gap persists. Merge PR #${PR_NUMBER} with a merge commit (never a squash or a rebase), or fix whatever is blocking it (a red gate, a missing lgtm, a needs-human hold)."
exit 1
