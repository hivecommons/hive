#!/usr/bin/env bash
# check-branch-protection.sh - fail closed when a release branch loses
# protection (GHSA-cjrc-j8qw-hv72).
#
# WHY. The hub mints per-task GitHub App installation tokens at the relay's
# trust tier. From the contributor tier up, permissionsForTier
# (src/pkg/github/app.go) grants Contents: write. An installation token is
# scoped to one repository, never to one branch, so for as long as it lives
# (about an hour) it can push to any UNPROTECTED branch of that repository.
# The relay hands it to the agent's gh and git (injectGhToken in
# bin/contributor-relay.js), and the agent reads untrusted issue and PR text.
# On 2026-12-18 v6 (the default branch) and v7 had no branch protection and
# no rulesets, so a prompt-injected agent push would have landed on the
# release branch with no review, no CI gate and no merge queue. v4 and v5
# were protected. This check turns "somebody removed the protection" from a
# silent state into a red branch-protection-guard run.
#
# WHAT IT READS. GET /repos/{repo}/branches/{branch} and its "protected"
# boolean. That one field covers BOTH protection mechanisms GitHub has: the
# classic branch-protection API and rulesets (the List branches "protected"
# filter is documented as "branches protected by branch protections or
# rulesets", and a ruleset-only branch reports protected: true the same
# way). The dedicated endpoints cannot serve this check: /rules/branches
# returns an empty array for a branch protected only by classic protection
# (verified against v5 on 2026-12-18), and /branches/{b}/protection needs
# administration rights the CI token does not have.
#
# FAIL CLOSED, SKIP HONESTLY. A branch that answers and reports
# protected: false fails the check, and so does a branch that has vanished
# from the repository. A token that cannot read the repository at all
# (401/403 without a rate-limit message) skips with a notice instead of
# failing: a fork pull request can hold a token without that reach, and a
# red fork run would be noise, not a verdict. A rate limit or a 5xx says
# nothing about protection, so those are retried and then reported as
# errors, never quietly treated as protected or unprotected.
#
# Usage: src/scripts/check-branch-protection.sh <owner/repo> <branch> [<branch>...]
#        GH_TOKEN (or GITHUB_TOKEN) must identify a token that can read the
#        repository.
#
# Exit 0 = every listed branch is protected, or none could be read (skip).
# Exit 1 = at least one branch is readable and unprotected or missing, or
#          the API stayed erroneous after retries.
# Exit 2 = usage.
set -uo pipefail

# Named constants rather than magic numbers (see the repository's code
# quality rules): how many times a transient API error is retried, and the
# base sleep between attempts, growing linearly.
PROTECTION_RETRY_ATTEMPTS=3
PROTECTION_RETRY_SLEEP_SECONDS=1

if [[ $# -lt 2 ]]; then
  echo "usage: $0 <owner/repo> <branch> [<branch>...]" >&2
  exit 2
fi

REPO="$1"
shift

ERR_FILE="$(mktemp)"
trap 'rm -f "$ERR_FILE"' EXIT

fail=0
read_any=0
skip_any=0
last_err=""

note_fail()   { echo "  FAIL: $*"; fail=1; }
note_ok()     { echo "  ok: $*"; }
note_notice() { echo "::notice::$*"; }

# probe_branch <branch>
#   0 = protected, 1 = unprotected, 2 = branch or repository missing,
#   3 = unreadable (skip), 4 = API error after retries.
# gh's error text carries the HTTP status in parentheses, which is how
# check-action-pins.sh distinguishes verdicts from transient noise too.
probe_branch() {
  local branch="$1" out err attempt
  for attempt in $(seq 1 "$PROTECTION_RETRY_ATTEMPTS"); do
    if out="$(gh api "repos/${REPO}/branches/${branch}" --jq '.protected' 2>"$ERR_FILE")"; then
      case "$out" in
        true)  return 0 ;;
        false) return 1 ;;
        *)
          # A 200 whose body is not the expected boolean is a contract
          # change, not a protection verdict: fail closed with it on show.
          last_err="branches/${branch} returned '${out}' instead of true/false"
          return 4 ;;
      esac
    fi
    err="$(cat "$ERR_FILE")"
    case "$err" in
      *"(HTTP 404)"*)
        # The branch is gone (or the repository name is wrong, which a
        # usage error should surface as loudly as a missing branch).
        last_err="$err"
        return 2 ;;
      *"(HTTP 401)"*|*"(HTTP 403)"*)
        case "$err" in
          *"rate limit"*|*"rate_limit"*)
            ;; # retried below like any transient error
          *)
            # The token cannot read this repository: no verdict is possible.
            last_err="$err"
            return 3 ;;
        esac
        ;;
      *"(HTTP 429)"*)
        ;; # retried below
    esac
    [[ "$attempt" -lt "$PROTECTION_RETRY_ATTEMPTS" ]] && sleep "$((PROTECTION_RETRY_SLEEP_SECONDS * attempt))"
  done
  last_err="$err"
  return 4
}

echo "== Branch protection guard: ${REPO} =="

for branch in "$@"; do
  probe_branch "$branch"
  case $? in
    0) note_ok "${REPO}:${branch} is protected"; read_any=1 ;;
    1) note_fail "${REPO}:${branch} is NOT protected - any installation token with contents:write can push to it (GHSA-cjrc-j8qw-hv72). See src/docs/branch-protection-runbook.md" ;;
    2) note_fail "${REPO}:${branch} was not found - a guarded release branch must exist. $(printf '%s' "$last_err" | head -1)" ;;
    3) note_notice "${REPO}:${branch} could not be read by this token; skipping it (no verdict possible). $(printf '%s' "$last_err" | head -1)"; skip_any=1 ;;
    4) note_fail "${REPO}:${branch}: the GitHub API stayed erroneous after ${PROTECTION_RETRY_ATTEMPTS} attempts. $(printf '%s' "$last_err" | head -1)" ;;
  esac
done

if [[ $fail -ne 0 ]]; then
  exit 1
fi
if [[ $read_any -eq 0 && $skip_any -eq 1 ]]; then
  note_notice "no branch could be read; the guard has no verdict this run"
fi
exit 0
