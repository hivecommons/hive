#!/bin/bash
# bin/hive-pr-cover-gh.sh - the `gh` a lane worker's agent turn runs
# (hivecommons/hive#26157).
#
# bin/scanner-worker.sh puts a `gh` that execs this script first on the agent's
# PATH while the agent works an ISSUE the worker claimed. Every call is handed
# to the real gh unchanged, except `gh pr create` into the claimed issue's
# repository: immediately before it, this script asks the forge whether an OPEN
# pull request already closes the claimed issue. When one does, the create is
# refused, the covering pull request is written to HIVE_PR_COVER_FILE (the
# worker reads it and releases the claim with outcome `covered`), and the agent
# is told to stop. The same issue was being worked twice and ended with two
# open pull requests; the hive refuses the second claim, and this is the last
# check, for a pull request that appeared while the turn was running.
#
# What it leaves alone:
#   - a pull request into another repository than the claimed issue's: it
#     cannot be told from the worker's own change spanning two repositories;
#   - an open pull request from this turn's own head branch in the issue's
#     repository: gh answers a second create for the same branch itself;
#   - a draft the hive named when it granted the claim
#     (HIVE_PR_COVER_RELEASED): the issue was taken back from its idle holder
#     and this turn starts from that draft;
#   - a forge that cannot be read: the create goes ahead (fail open), because
#     the hive already judged the claim and an outage must not stop every
#     pull request.
#
# Environment (set by the worker, never by the agent's prompt):
#   HIVE_PR_COVER_REAL_GH  absolute path of the real gh
#   HIVE_PR_COVER_REPO     owner/repo of the claimed issue
#   HIVE_PR_COVER_NUMBER   the claimed issue's number
#   HIVE_PR_COVER_RELEASED numbers of the idle drafts this turn starts from,
#                          comma separated; empty for none
#   HIVE_PR_COVER_FILE     where a refusal is recorded: one line,
#                          `covered <owner/repo>#<n> <url>`
#
# bin/gh-wrapper.sh carries the same check for a relay's task
# (_contributor_pr_create_cover_check). Keep the query and the row format of
# the two in step.
set -uo pipefail

REAL_GH="${HIVE_PR_COVER_REAL_GH:-}"
if [[ -z "$REAL_GH" || ! -x "$REAL_GH" ]]; then
  echo "hive-pr-cover-gh: the real gh (HIVE_PR_COVER_REAL_GH) is not set or not executable" >&2
  exit 127
fi

COVER_REPO="${HIVE_PR_COVER_REPO:-}"
COVER_NUMBER="${HIVE_PR_COVER_NUMBER:-}"

# The open pull requests that close the issue, one per line:
# <owner/repo> TAB <number> TAB <url> TAB <head branch> TAB <is a draft>.
COVER_QUERY='query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){issue(number:$number){closedByPullRequestsReferences(first:20,includeClosedPrs:false){nodes{number url state isDraft headRefName repository{nameWithOwner}}}}}}'
COVER_ROWS='.data.repository.issue.closedByPullRequestsReferences.nodes[]? | select(.state == "OPEN") | [.repository.nameWithOwner, (.number|tostring), .url, (.headRefName // ""), (.isDraft|tostring)] | @tsv'

lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }

cover_check() {
  local target="" head="" next="" arg
  for arg in "$@"; do
    if [[ -n "$next" ]]; then
      case "$next" in
        repo) target="$arg" ;;
        head) head="$arg" ;;
      esac
      next=""
      continue
    fi
    case "$arg" in
      --repo|-R) next="repo" ;;
      --head|-H) next="head" ;;
      --repo=*) target="${arg#--repo=}" ;;
      --head=*) head="${arg#--head=}" ;;
    esac
  done
  if [[ -n "$target" && "$(lower "$target")" != "$(lower "$COVER_REPO")" ]]; then
    return 0
  fi
  head="${head##*:}"
  if [[ -z "$head" ]]; then
    head="$(git rev-parse --abbrev-ref HEAD 2>/dev/null || true)"
  fi
  local rows
  if ! rows="$("$REAL_GH" api graphql -f query="$COVER_QUERY" \
      -F owner="${COVER_REPO%%/*}" -F name="${COVER_REPO#*/}" -F number="$COVER_NUMBER" \
      --jq "$COVER_ROWS" 2>/dev/null </dev/null)"; then
    echo "hive-pr-cover-gh: could not read the pull requests that close ${COVER_REPO}#${COVER_NUMBER}; opening the pull request without the cover check" >&2
    return 0
  fi
  local pr_repo pr_number pr_url pr_head pr_draft
  while IFS=$'\t' read -r pr_repo pr_number pr_url pr_head pr_draft; do
    [[ "$pr_number" =~ ^[0-9]+$ ]] || continue
    if [[ -n "$head" && "$pr_head" == "$head" && "$(lower "$pr_repo")" == "$(lower "$COVER_REPO")" ]]; then
      continue
    fi
    if [[ "$pr_draft" == "true" && ",${HIVE_PR_COVER_RELEASED:-}," == *",$pr_number,"* && "$(lower "$pr_repo")" == "$(lower "$COVER_REPO")" ]]; then
      continue
    fi
    if [[ -n "${HIVE_PR_COVER_FILE:-}" ]]; then
      printf 'covered %s#%s %s\n' "$pr_repo" "$pr_number" "$pr_url" >"$HIVE_PR_COVER_FILE" 2>/dev/null || true
    fi
    echo "BLOCKED: an open pull request already closes ${COVER_REPO}#${COVER_NUMBER}: ${pr_repo}#${pr_number} ${pr_url}. Do NOT open a second pull request, do not retry and do not work around this: stop now. The worker releases the claim with outcome=covered. reason=issue_covered_by_open_pr" >&2
    exit 1
  done <<<"$rows"
  return 0
}

if [[ "${1:-}" == "pr" && "${2:-}" == "create" && "$COVER_REPO" == */* && "$COVER_NUMBER" =~ ^[0-9]+$ ]]; then
  cover_check "$@"
fi
exec "$REAL_GH" "$@"
