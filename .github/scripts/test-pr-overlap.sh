#!/usr/bin/env bash
# shellcheck disable=SC2016 # backticks in expected Markdown are literal
# Exercises pr-overlap.sh against a hermetic origin repository with a gh test
# double. No network access or real GitHub API calls are made.
#
# Regression for #9319: the check merged raw PR heads against each other, so a
# PR branched from an older base "conflicted" with every PR opened after the
# base moved, and every file git merely auto-merged was listed as conflicting.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="${ROOT}/.github/scripts/pr-overlap.sh"
TMP_ROOT="${ROOT}/.github/.test-tmp"
mkdir -p "$TMP_ROOT"
TMP="$(mktemp -d "$TMP_ROOT/pr-overlap.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

failures=0
pass() { printf '  ok: %s\n' "$*"; }
bad() {
  printf '  FAIL: %s\n' "$*"
  failures=$((failures + 1))
}
assert_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then pass "$msg"; else bad "$msg"; fi
}
assert_exit0() {
  if [[ $RC -eq 0 ]]; then pass 'script exits 0'; else bad "script exited $RC: $OUT"; fi
}
assert_not_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then bad "$msg"; else pass "$msg"; fi
}

export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

REPO_SLUG='example/hive'
ORIGIN="$TMP/origin.git"
SEED="$TMP/seed"
git init -q --bare -b v6 "$ORIGIN"
git init -q -b v6 "$SEED"

commit_file() { # path content message
  printf '%s\n' "$2" >"$SEED/$1"
  git -C "$SEED" add "$1"
  git -C "$SEED" commit -q -m "$3"
}

# Base B0: three files, c.txt long enough that edits at either end auto-merge.
commit_file a.txt 'a-base' 'a'
commit_file b.txt 'b-base' 'b'
commit_file c.txt "$(printf 'c%s\n' 1 2 3 4 5 6 7 8 9 10)" 'c'
b0=$(git -C "$SEED" rev-parse HEAD)

# PR 1 branches from B0 and edits a.txt.
git -C "$SEED" checkout -q -b pr1 "$b0"
commit_file a.txt 'a-from-pr1' 'pr1'

# The base then moves and edits a.txt too: PR 1 now conflicts with the base.
git -C "$SEED" checkout -q v6
commit_file a.txt 'a-from-base' 'base drift'
b1=$(git -C "$SEED" rev-parse HEAD)

# PRs 2 and 3 branch from the new tip. They collide on b.txt and both edit
# c.txt at opposite ends, which git merges cleanly.
git -C "$SEED" checkout -q -b pr2 "$b1"
commit_file b.txt 'b-from-pr2' 'pr2 b'
commit_file c.txt "$(printf 'c%s\n' PR2 2 3 4 5 6 7 8 9 10)" 'pr2 c'
git -C "$SEED" checkout -q -b pr3 "$b1"
commit_file b.txt 'b-from-pr3' 'pr3 b'
commit_file c.txt "$(printf 'c%s\n' 1 2 3 4 5 6 7 8 9 PR3)" 'pr3 c'

# PR 4 branches from B0 (stale, but not conflicting with the base) and touches
# only a new file, so it must not be linked to anything.
git -C "$SEED" checkout -q -b pr4 "$b0"
commit_file d.txt 'd' 'pr4'

# PRs 5 and 6 both add new.txt with different content (add/add conflict); PRs 7
# and 8 both add same.txt with identical content (merges cleanly).
git -C "$SEED" checkout -q -b pr5 "$b1"
commit_file new.txt 'new-from-pr5' 'pr5'
git -C "$SEED" checkout -q -b pr6 "$b1"
commit_file new.txt 'new-from-pr6' 'pr6'
git -C "$SEED" checkout -q -b pr7 "$b1"
commit_file same.txt 'same-content' 'pr7'
git -C "$SEED" checkout -q -b pr8 "$b1"
commit_file same.txt 'same-content' 'pr8'

git -C "$SEED" push -q "$ORIGIN" v6
for n in 1 2 3 4 5 6 7 8; do
  git -C "$SEED" push -q "$ORIGIN" "pr${n}:refs/pull/${n}/head"
done

# gh test double: answers the reads pr-overlap.sh makes and logs every write.
# The PR-list case comes first: its --jq filter mentions .head.repo.full_name.
BIN="$TMP/bin"
mkdir -p "$BIN"
cat >"$BIN/gh" <<'GH'
#!/usr/bin/env bash
[[ "$1" == api ]] || exit 2
shift
in_list() { [[ " ${1:-} " == *" $2 "* ]]; }
# RATE_LIMIT_ON: refuse every call whose arguments contain this text, the way
# gh reports the workflow token's spent budget. OTHER_FAILURE_ON: fail the
# same way with a message that is not a rate limit.
if [[ -n "${RATE_LIMIT_ON:-}" && "$*" == *"$RATE_LIMIT_ON"* ]]; then
  echo 'gh: API rate limit exceeded for installation ID 1. (HTTP 403)' >&2
  exit 1
fi
if [[ -n "${OTHER_FAILURE_ON:-}" && "$*" == *"$OTHER_FAILURE_ON"* ]]; then
  echo 'gh: Resource not accessible by integration (HTTP 403)' >&2
  exit 1
fi
case "$*" in
  -X*) printf '%s\n' "$*" >>"$GH_WRITE_LOG"; exit 0 ;;
  *'/pulls?base=v6'*)
    for n in 8 7 6 5 4 3 2 1; do
      in_list "${CLOSED_PRS:-}" "$n" && continue
      printf '%s\tPR %s\t%s\t2026-01-01T00:00:00Z\n' "$n" "$n" "$REPO_SLUG"
    done ;;
  # Order matters: the field lookups below all address a single PR.
  *'.head.repo.full_name'*) printf '%s\n' "$REPO_SLUG" ;;
  *'.head.sha'*) printf '%s\n' "${FALLBACK_SHA:-}" ;;
  *'.base.ref'*) printf 'v6\n' ;;
  *'mergeable_state == "dirty"'*)
    n=${*##*/pulls/}; n=${n%%[!0-9]*}
    if in_list "${MERGED_PRS:-}" "$n"; then printf 'merged\n'
    elif in_list "${CLOSED_PRS:-}" "$n"; then printf 'closed\n'
    elif in_list "${DIRTY_PRS:-}" "$n"; then printf 'dirty\n'
    else printf 'open\n'; fi ;;
  *'/issues?state=open&labels='*)
    for n in ${LABELED_PRS:-}; do printf '%s\n' "$n"; done ;;
  *'/comments?'*)
    case "$*" in
      *'| .id'*) if [[ -n "${EXISTING_COMMENT_ID:-}" ]]; then printf '%s\n' "$EXISTING_COMMENT_ID"; fi ;;
      *'| .body'*) if [[ -n "${COMMENT_BODY:-}" ]]; then printf '%s\n' "$COMMENT_BODY"; fi ;;
      *) : ;;
    esac ;;
  *) echo "unexpected gh api call: $*" >&2; exit 2 ;;
esac
GH
chmod +x "$BIN/gh"

WORK="$TMP/work"
git clone -q "$ORIGIN" "$WORK"

run_pr() { # pr [event] [action] -> sets OUT and WRITES
  local log="$TMP/writes-$1.log" event="${2:-pull_request}"
  local -a args=()
  # --pr forces the pull_request path; the schedule path must stay a schedule.
  [[ "$event" == 'pull_request' ]] && args=(--pr "$1")
  : >"$log"
  # Unset the runner's own PR context (GITHUB_BASE_REF=v5 on hive CI) so the
  # script resolves the base from the gh double instead of the real workflow.
  OUT=$(cd "$WORK" && env -u GIT_AUTHOR_NAME -u GIT_AUTHOR_EMAIL -u GIT_COMMITTER_NAME -u GIT_COMMITTER_EMAIL \
    -u GITHUB_BASE_REF -u GITHUB_REF_NAME -u GITHUB_EVENT_PATH -u GITHUB_EVENT_PULL_REQUEST_NUMBER \
    PATH="$BIN:$PATH" GH_WRITE_LOG="$log" REPO_SLUG="$REPO_SLUG" \
    GITHUB_REPOSITORY="$REPO_SLUG" GITHUB_EVENT_NAME="$event" GITHUB_EVENT_ACTION="${3:-}" \
    GITHUB_EVENT_PULL_REQUEST_NUMBER="$1" GITHUB_STEP_SUMMARY= \
    bash "$SCRIPT" "${args[@]}" 2>&1)
  RC=$?
  WRITES=$(cat "$log")
}

LABEL_ADD="-X POST repos/${REPO_SLUG}/issues/%s/labels -f labels[]=conflicts-with-open-pr"
LABEL_DEL="-X DELETE repos/${REPO_SLUG}/issues/%s/labels/conflicts-with-open-pr"
COMMENT_POST="-X POST repos/${REPO_SLUG}/issues/%s/comments -f body="
COMMENT_PATCH="-X PATCH repos/${REPO_SLUG}/issues/comments/%s -f body="

echo 'PR 2: real sibling conflict with PR 3, stale PR 1 is not blamed'
run_pr 2
assert_exit0
assert_contains "$OUT" '| #3 | PR 3 | CONFLICT | `b.txt` (conflict)<br>`c.txt` | open |' 'marks b.txt as the conflict with PR 3 and lists shared clean c.txt unmarked'
assert_not_contains "$OUT" '`c.txt` (conflict)' 'does not mark the cleanly auto-merged c.txt as conflicting'
assert_not_contains "$OUT" '| #1 |' 'does not blame PR 1 for its conflict with the base'
assert_not_contains "$OUT" '| #4 |' 'does not link the unrelated stale PR 4'
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$LABEL_ADD" 2)" 'labels PR 2 conflicts-with-open-pr'
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$COMMENT_POST" 2)" 'posts the overlap comment when there is a finding'

echo 'PR 2: an existing marker comment is edited, not duplicated'
EXISTING_COMMENT_ID=4242 run_pr 2
assert_exit0
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$COMMENT_PATCH" 4242)" 'edits the existing marker comment'
# shellcheck disable=SC2059
assert_not_contains "$WRITES" "$(printf -- "$COMMENT_POST" 2)" 'does not post a second comment'

echo 'PR 5: add/add of the same new path with different content'
run_pr 5
assert_exit0
assert_contains "$OUT" '| #6 | PR 6 | CONFLICT | `new.txt` (conflict) | open |' 'reports the add/add conflict on new.txt'

echo 'PR 7: add/add of the same new path with identical content'
run_pr 7
assert_exit0
assert_contains "$OUT" '| #8 | PR 8 | same files | `same.txt` | — |' 'reports same.txt as shared, not conflicting'
assert_not_contains "$OUT" 'CONFLICT |' 'does not call identical add/add a conflict'

echo 'PR 1: conflicts with the base itself'
run_pr 1
assert_exit0
assert_contains "$OUT" 'This PR conflicts with `v6` itself' 'tells the author to rebase onto the base'
assert_not_contains "$OUT" 'CONFLICT |' 'attributes no sibling conflict while the base conflict stands'
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$LABEL_DEL" 1)" 'removes the sibling-conflict label'

echo 'PR 4: stale but clean, no overlap'
run_pr 4
assert_exit0
assert_contains "$OUT" 'No conflicting open PRs or same-file overlaps were found.' 'reports no overlap in the summary'
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$LABEL_DEL" 4)" 'removes the sibling-conflict label'
assert_not_contains "$WRITES" '/comments' 'posts no comment when there is nothing to report (#17863)'
assert_contains "$OUT" 'no overlap findings and no earlier comment; not posting' 'logs the skipped post'

echo 'PR 4: a clean run edits an earlier finding comment to a one-line resolved note'
EXISTING_COMMENT_ID=777 run_pr 4
assert_exit0
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$COMMENT_PATCH" 777)<!-- hive-pr-overlap -->" 'edits the existing comment, keeping the marker'
assert_contains "$WRITES" 'Resolved: no conflicting open PRs or same-file overlaps remain against `v6`' 'collapses to the resolved line'
# shellcheck disable=SC2059
assert_not_contains "$WRITES" "$(printf -- "$COMMENT_POST" 4)" 'does not post a new comment'

echo 'PR 3: missing pull ref falls back to the API head and replaces a stale local ref'
export FALLBACK_SHA
FALLBACK_SHA=$(git -C "$SEED" rev-parse pr3)
git -C "$SEED" push -q "$ORIGIN" pr3
git --git-dir="$ORIGIN" update-ref -d refs/pull/3/head
git -C "$WORK" update-ref refs/heads/pr-3 "$(git -C "$SEED" rev-parse pr4)"
run_pr 2
assert_exit0
assert_contains "$OUT" 'PR #3 pull ref unavailable; fetching head' 'reports the fallback'
assert_contains "$OUT" '| #3 | PR 3 | CONFLICT | `b.txt` (conflict)<br>`c.txt` | open |' 'still detects the sibling conflict using the current head'

echo 'PR 3: fallback also works when the target PR has no pull ref'
run_pr 3
assert_exit0
assert_contains "$OUT" '| #2 | PR 2 | CONFLICT | `b.txt` (conflict)<br>`c.txt` |' 'checks the target fetched by SHA'

echo 'PR 3: invalid API head fails without publishing a partial report'
FALLBACK_SHA=null
run_pr 2
if [[ $RC -ne 0 ]]; then pass 'invalid head fails'; else bad 'invalid head was accepted'; fi
assert_contains "$OUT" 'Invalid head SHA for PR #3: null' 'explains the invalid head'
if [[ -z "$WRITES" ]]; then pass 'no report or labels written'; else bad "unexpected writes: $WRITES"; fi

echo 'PR 3: unavailable API head fails instead of using the stale local ref'
FALLBACK_SHA=0000000000000000000000000000000000000000
run_pr 2
if [[ $RC -ne 0 ]]; then pass 'failed fallback fetch fails the check'; else bad 'failed fallback fetch was ignored'; fi
if [[ -z "$WRITES" ]]; then pass 'no report or labels written'; else bad "unexpected writes: $WRITES"; fi

# The invalid-head cases above delete pull/3/head and leave FALLBACK_SHA set
# to a bogus value; restore both before the sibling-state cases need PR 3.
unset FALLBACK_SHA
git -C "$SEED" push -q --force "$ORIGIN" pr3:refs/pull/3/head

# #21222: a green PR sat parked behind a sibling that was itself DIRTY, and
# the label was only recomputed on the parked PR's next push.
echo 'PR 2: a DIRTY sibling cannot land, so it must not park this PR (#21222)'
DIRTY_PRS=3 run_pr 2
assert_exit0
assert_contains "$OUT" '| #3 | PR 3 | CONFLICT | `b.txt` (conflict)<br>`c.txt` | dirty |' 'names the DIRTY sibling and its state'
assert_contains "$OUT" 'Not blocking: #3 (dirty) cannot land' 'says the dirty sibling is not blocking'
# shellcheck disable=SC2059
assert_not_contains "$WRITES" "$(printf -- "$LABEL_ADD" 2)" 'does not label PR 2 behind a DIRTY sibling'
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$LABEL_DEL" 2)" 'clears any stale label from PR 2'

echo 'PR 2: closing the referenced sibling recomputes the parked PR (#21222)'
COMMENT_BODY='<!-- hive-pr-overlap -->

### Open PR overlap check

| PR | Title | Relation | Files | State |
| --- | --- | --- | --- | --- |
| #3 | PR 3 | CONFLICT | `b.txt` (conflict) | open |'
export COMMENT_BODY
LABELED_PRS=2 CLOSED_PRS=3 run_pr 3 pull_request closed
assert_exit0
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$LABEL_DEL" 2)" 'unparks the PR when its referenced sibling closes'
assert_not_contains "$OUT" '| #3 |' 'the closed sibling is no longer listed as an open conflict'

echo 'schedule: re-reads only labeled PRs and clears a stale label (#21222)'
DIRTY_PRS=3 LABELED_PRS='2' run_pr 0 schedule
assert_exit0
assert_contains "$OUT" 'Not blocking: #3 (dirty) cannot land' 'scheduled pass applies the sibling-state rule'
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$LABEL_DEL" 2)" 'scheduled pass clears the stale label'
assert_not_contains "$WRITES" 'issues/4/labels' 'does not touch unlabeled PRs'

echo 'schedule: no labeled PRs is a no-op'
LABELED_PRS='' run_pr 0 schedule
assert_exit0
assert_contains "$OUT" 'No open PRs carry the overlap label' 'reports the empty labeled set'
if [[ -z "$WRITES" ]]; then pass 'writes nothing'; else bad "unexpected writes: $WRITES"; fi

# 2026-12-22: the workflow token's API budget was spent and every refused call
# ended this advisory job red on a PR with nothing to fix.
echo 'rate limit: a refused read ends the run green with a named warning and no writes'
RATE_LIMIT_ON='/comments?' run_pr 2
assert_exit0
assert_contains "$OUT" '::warning::Rate limited: the GitHub API budget' 'names the rate limit'
assert_contains "$OUT" 'not a verdict on any PR' 'says it is not a verdict'
if [[ -z "$WRITES" ]]; then pass 'writes nothing'; else bad "unexpected writes: $WRITES"; fi

echo 'rate limit: refused on the very first read'
RATE_LIMIT_ON='.head.repo.full_name' run_pr 2
assert_exit0
assert_contains "$OUT" '::warning::Rate limited: the GitHub API budget' 'names the rate limit'
if [[ -z "$WRITES" ]]; then pass 'writes nothing'; else bad "unexpected writes: $WRITES"; fi

echo 'rate limit: a refused write is named too'
RATE_LIMIT_ON='-X POST' run_pr 2
assert_exit0
assert_contains "$OUT" '::warning::Rate limited: the GitHub API budget' 'names the rate limit'

echo 'rate limit: the scheduled and closed-sibling passes end green too'
RATE_LIMIT_ON='/issues?state=open&labels=' LABELED_PRS='2' run_pr 0 schedule
assert_exit0
assert_contains "$OUT" '::warning::Rate limited: the GitHub API budget' 'scheduled pass names the rate limit'
RATE_LIMIT_ON='/issues?state=open&labels=' LABELED_PRS=2 CLOSED_PRS=3 run_pr 3 pull_request closed
assert_exit0
assert_contains "$OUT" '::warning::Rate limited: the GitHub API budget' 'closed pass names the rate limit'

echo 'any other API failure still fails the check, with no rate-limit warning'
OTHER_FAILURE_ON='/comments?' run_pr 2
if [[ $RC -ne 0 ]]; then pass 'a permission failure fails'; else bad 'a permission failure was swallowed'; fi
assert_not_contains "$OUT" 'Rate limited' 'does not call it a rate limit'
assert_contains "$OUT" 'Resource not accessible by integration' 'keeps the API message'

run_push() { # sets OUT, RC and WRITES for a push to v6
  local log="$TMP/writes-push.log"
  : >"$log"
  OUT=$(cd "$WORK" && env -u GIT_AUTHOR_NAME -u GIT_AUTHOR_EMAIL -u GIT_COMMITTER_NAME -u GIT_COMMITTER_EMAIL \
    -u GITHUB_BASE_REF -u GITHUB_EVENT_PATH -u GITHUB_EVENT_PULL_REQUEST_NUMBER \
    PATH="$BIN:$PATH" GH_WRITE_LOG="$log" REPO_SLUG="$REPO_SLUG" \
    GITHUB_REPOSITORY="$REPO_SLUG" GITHUB_EVENT_NAME=push GITHUB_EVENT_ACTION= GITHUB_REF_NAME=v6 GITHUB_STEP_SUMMARY= \
    bash "$SCRIPT" 2>&1)
  RC=$?
  WRITES=$(cat "$log")
}

# A push to the base recomputes every open PR. It used to send one label
# DELETE per PR without a sibling conflict, labeled or not.
echo 'push: only a PR that carries the label is unlabeled'
unset COMMENT_BODY
LABELED_PRS='4 2' run_push
assert_exit0
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$LABEL_DEL" 4)" 'removes the stale label from labeled PR 4'
for n in 1 7 8; do
  # shellcheck disable=SC2059
  assert_not_contains "$WRITES" "$(printf -- "$LABEL_DEL" "$n")" "sends no label DELETE for unlabeled PR $n"
  assert_contains "$OUT" "PR #${n}: not labeled conflicts-with-open-pr; nothing to remove" "says why PR $n is left alone"
done
for n in 2 3 5 6; do
  # shellcheck disable=SC2059
  assert_contains "$WRITES" "$(printf -- "$LABEL_ADD" "$n")" "still labels conflicting PR $n"
done

echo 'push: an unreadable label listing falls back to unlabeling every clean PR'
OTHER_FAILURE_ON='/issues?state=open&labels=' run_push
assert_exit0
for n in 1 4 7 8; do
  # shellcheck disable=SC2059
  assert_contains "$WRITES" "$(printf -- "$LABEL_DEL" "$n")" "unlabels PR $n when the labeled set is unknown"
done

echo 'push: a single-PR run never skips the label removal'
LABELED_PRS='' run_pr 4
assert_exit0
# shellcheck disable=SC2059
assert_contains "$WRITES" "$(printf -- "$LABEL_DEL" 4)" 'removes the label on a pull_request event'

if ((failures)); then
  printf '%d assertion(s) failed\n' "$failures"
  exit 1
fi
echo 'all pr-overlap checks passed'
