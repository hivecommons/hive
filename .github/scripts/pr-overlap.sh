#!/usr/bin/env bash
set -euo pipefail

MARKER='<!-- hive-pr-overlap -->'
LABEL='conflicts-with-open-pr'
LABEL_COLOR='d93f0b'
MAX_OPEN_PRS=60
DRY_RUN=0
TARGET_PR=''
REPO="${GITHUB_REPOSITORY:-hivecommons/hive}"
EVENT_NAME="${GITHUB_EVENT_NAME:-}"
EVENT_ACTION="${GITHUB_EVENT_ACTION:-}"
BASE_BRANCH="${GITHUB_BASE_REF:-${GITHUB_REF_NAME:-}}"

# Sibling PR state, cached per run: one GET per conflicting sibling, reused
# for the row and the blocking decision (#21222). The result is returned in
# SIBLING_STATE_LAST so the cache write survives the call (a $(...) capture
# would run the function in a subshell and discard it).
declare -A SIBLING_STATE_CACHE=()
SIBLING_STATE_LAST=''

usage() {
  cat <<USAGE
Usage: $0 [--dry-run] [--repo owner/repo] [--pr number] [--base branch]
USAGE
}

while (($#)); do
  case "$1" in
    --dry-run) DRY_RUN=1; shift ;;
    --repo) REPO="$2"; shift 2 ;;
    --pr) TARGET_PR="$2"; EVENT_NAME='pull_request'; shift 2 ;;
    --base) BASE_BRANCH="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

need() { command -v "$1" >/dev/null 2>&1 || { echo "missing required command: $1" >&2; exit 1; }; }
need gh
need git
need jq

if [[ -z "$EVENT_NAME" ]]; then
  EVENT_NAME='pull_request'
fi

# A refused API call is the budget failing, not this PR. On 2026-12-22 the
# workflow token's hourly budget was spent (82 PRs opened in 30 minutes; this
# script alone makes two or more calls per open PR on every push to a base
# branch) and each refused call ended the job red on a PR with nothing to fix.
# api() records a rate-limit refusal; on_exit then ends the run green with a
# named warning. The report is advisory and is recomputed by the next push to
# the base branch and by the scheduled pass, so nothing is lost by not posting
# it now. Any other failure still fails the job.
RATE_LIMIT_PATTERN='API rate limit exceeded|secondary rate limit'
RATE_LIMITED_FLAG="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/pr-overlap-rate-limited.$$"
rm -f "$RATE_LIMITED_FLAG"

api() {
  local err rc=0
  err=$(mktemp)
  gh api "$@" 2>"$err" || rc=$?
  if ((rc)) && grep -qiE "$RATE_LIMIT_PATTERN" "$err"; then
    : >"$RATE_LIMITED_FLAG"
  fi
  cat "$err" >&2
  rm -f "$err"
  return "$rc"
}

on_exit() {
  local rc=$?
  if [[ -e "$RATE_LIMITED_FLAG" ]]; then
    rm -f "$RATE_LIMITED_FLAG"
    echo "::warning::Rate limited: the GitHub API budget of this workflow's token is spent, so the overlap report was not updated (exit ${rc} ignored). This is not a verdict on any PR: the next push to the base branch and the scheduled pass recompute it."
    exit 0
  fi
  exit "$rc"
}
trap on_exit EXIT

# The open PRs carrying the overlap label, as " 1 2 3 ", once a pass has
# listed them (LABELED_KNOWN=1). A push pass walks up to MAX_OPEN_PRS PRs and
# used to send one label DELETE per PR, nearly all of them for a label that
# was never there; with the set known, only labeled PRs are unlabeled.
LABELED_KNOWN=0
LABELED_SET=' '

ensure_base() {
  local base=$1
  git fetch --no-tags origin "+refs/heads/${base}:refs/remotes/origin/${base}" >/dev/null
}

fetch_pr_ref() {
  local number=$1 sha
  if git fetch --no-tags origin "+pull/${number}/head:refs/heads/pr-${number}" >/dev/null; then
    return 0
  fi
  # GitHub can list an open PR before its synthetic pull ref is available.
  # Fetch the API's exact head instead; never silently skip a PR or use a
  # stale local ref when either lookup or fetch fails.
  sha=$(pr_field "$number" 'head.sha') || return $?
  if [[ ! "$sha" =~ ^[0-9a-fA-F]{40}$ ]]; then
    printf 'Invalid head SHA for PR #%s: %s\n' "$number" "$sha" >&2
    return 1
  fi
  printf 'PR #%s pull ref unavailable; fetching head %s\n' "$number" "$sha" >&2
  git fetch --no-tags origin "+${sha}:refs/heads/pr-${number}" >/dev/null
}

pr_field() {
  local number=$1 field=$2
  api "repos/${REPO}/pulls/${number}" --jq ".${field}"
}

# sibling_state <number> prints merged|closed|dirty|open. A sibling that is
# merged, closed or unmergeable cannot land, so it must not keep a parked PR's
# `conflicts-with-open-pr` label alive (#21222). Unknown reads fall back to
# "open": a label is cleared only on positive evidence that no sibling can
# land.
sibling_state() {
  local n=$1 st
  st=${SIBLING_STATE_CACHE[$n]:-}
  if [[ -z "$st" ]]; then
    st=$(api "repos/${REPO}/pulls/${n}" --jq \
      'if .merged == true then "merged" elif .state == "closed" then "closed" elif (.mergeable == false or .mergeable_state == "dirty") then "dirty" else "open" end' 2>/dev/null) || st='open'
    [[ -n "$st" ]] || st='open'
    SIBLING_STATE_CACHE[$n]=$st
  fi
  SIBLING_STATE_LAST=$st
}

# list_labeled_prs prints the numbers of open PRs carrying the overlap label.
# Cheap on the scheduled pass: only the PRs already parked are re-read.
list_labeled_prs() {
  api "repos/${REPO}/issues?state=open&labels=${LABEL}&per_page=100" --paginate \
    --jq '.[] | select(.pull_request != null) | .number'
}

overlap_comment_body() {
  local n=$1
  api "repos/${REPO}/issues/${n}/comments?per_page=100" --paginate \
    --jq ".[] | select(.body | contains(\"${MARKER}\")) | .body"
}

list_open_prs() {
  local base=$1
  api "repos/${REPO}/pulls?base=${base}&state=open&sort=updated&direction=desc&per_page=100" --paginate \
    --jq '.[] | [.number, (.title | gsub("[\t\r\n]"; " ")), .head.repo.full_name, .updated_at] | @tsv'
}

changed_files() {
  local base=$1 ref=$2
  local mb
  mb=$(git merge-base "origin/${base}" "$ref")
  git diff --no-renames --name-only "${mb}...${ref}" | sort -u
}

join_files() {
  local sep=${1:-'<br>'}; shift || true
  local out='' f
  for f in "$@"; do
    [[ -n "$f" ]] || continue
    f=${f//'|'/'\|'}
    if [[ -z "$out" ]]; then out="\`${f}\`"; else out+="${sep}\`${f}\`"; fi
  done
  [[ -n "$out" ]] && printf '%s' "$out" || printf '—'
}

intersect_files() {
  local -n left=$1
  local -n right=$2
  local f g
  for f in "${left[@]}"; do
    for g in "${right[@]}"; do
      [[ "$f" == "$g" ]] && printf '%s\n' "$f"
    done
  done | sort -u
}

# Lists the union of conflicted and shared paths, marking the conflicted ones,
# so a CONFLICT row never hides shared paths that merged cleanly.
join_shared_files() {
  local -n conflicts=$1
  local -n shared=$2
  local f out='' item
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    item=$(join_files '' "$f")
    if printf '%s\n' "${conflicts[@]}" | grep -qxF -- "$f"; then item+=' (conflict)'; fi
    if [[ -z "$out" ]]; then out=$item; else out+="<br>${item}"; fi
  done < <(printf '%s\n' "${conflicts[@]}" "${shared[@]}" | sort -u)
  [[ -n "$out" ]] && printf '%s' "$out" || printf '—'
}

# Prints the paths `git merge-tree` reports as conflicted when merging $a and
# $b; prints nothing when they merge cleanly. With --name-only, a conflicted
# merge prints the tree OID, then one conflicted path per line, then a blank
# line followed by informational messages ("Auto-merging <path>", "CONFLICT
# ..."). Only the section before the blank line lists conflicts: an
# "Auto-merging" path merged cleanly and must not be reported (#9319).
merge_conflicts() {
  local a=$1 b=$2 out status
  set +e
  out=$(git merge-tree --write-tree --name-only "$a" "$b" 2>&1)
  status=$?
  set -e
  if [[ $status -eq 1 ]]; then
    sed -n '2,/^$/{/^$/!p;}' <<<"$out" | sort -u
  elif [[ $status -ne 0 ]]; then
    printf '%s\n' "$out" >&2
    return "$status"
  fi
}

# Materializes PR $number merged onto the tip of $base as refs/heads/pr-N-on-base
# and prints that ref; prints nothing when the PR conflicts with $base itself.
#
# Sibling conflicts are checked between these merged refs, never between raw
# PR heads. Two raw heads branched from different points of $base merge
# against their OLDEST common ancestor, so every commit $base gained in between
# is replayed as if the newer PR had authored it: a PR that merely needs a
# rebase "conflicts" with every PR opened after it. On the v6 queue that turned
# 6 real pairwise conflicts into 108 and labelled 20 of 22 PRs (#9319).
pr_on_base_ref() {
  local pr=$1 base=$2 out status tree commit
  local ref="pr-${pr}-on-base"
  set +e
  out=$(git merge-tree --write-tree "origin/${base}" "pr-${pr}" 2>&1)
  status=$?
  set -e
  if [[ $status -eq 1 ]]; then
    return 0
  elif [[ $status -ne 0 ]]; then
    printf '%s\n' "$out" >&2
    return "$status"
  fi
  tree=${out%%$'\n'*}
  commit=$(GIT_AUTHOR_NAME=pr-overlap GIT_AUTHOR_EMAIL=pr-overlap@localhost \
    GIT_COMMITTER_NAME=pr-overlap GIT_COMMITTER_EMAIL=pr-overlap@localhost \
    git commit-tree "$tree" -p "origin/${base}" -p "pr-${pr}" -m "pr-${pr} on ${base}")
  git update-ref "refs/heads/${ref}" "$commit"
  printf '%s\n' "$ref"
}

make_report_for_pr() {
  local target=$1 base=$2 rows_var=$3 has_conflicts_var=$4 has_any_var=$5 base_conflict_var=$6 nonblocking_var=${7:-}
  local target_ref="pr-${target}" target_on_base
  fetch_pr_ref "$target"
  # shellcheck disable=SC2034 # consumed by intersect_files via nameref
  mapfile -t target_files < <(changed_files "$base" "$target_ref")
  target_on_base=$(pr_on_base_ref "$target" "$base")

  local report_rows='' report_has_conflicts=0 report_has_any=0 report_base_conflict=0
  local report_nonblocking=''
  [[ -n "$target_on_base" ]] || report_base_conflict=1
  local number title other_ref other_on_base relation files_md state
  while IFS=$'\t' read -r number title _head_repo _updated; do
    [[ -n "${number:-}" ]] || continue
    [[ "$number" == "$target" ]] && continue
    if [[ -n "${CHECK_PR_SET:-}" && "${CHECK_PR_SET}" != *" ${number} "* ]]; then
      continue
    fi
    other_ref="pr-${number}"
    fetch_pr_ref "$number"
    conflict_files=()
    if [[ -n "$target_on_base" ]]; then
      other_on_base=$(pr_on_base_ref "$number" "$base")
      if [[ -n "$other_on_base" ]]; then
        mapfile -t conflict_files < <(merge_conflicts "$target_on_base" "$other_on_base")
      fi
    fi
    # shellcheck disable=SC2034 # consumed by intersect_files via nameref
    mapfile -t other_files < <(changed_files "$base" "$other_ref")
    mapfile -t overlap_files < <(intersect_files target_files other_files)
    if ((${#conflict_files[@]})); then
      relation='CONFLICT'
      sibling_state "$number"
      state=$SIBLING_STATE_LAST
      # Only a sibling that can still land blocks this PR. A merged, closed
      # or DIRTY sibling cannot, so it is named but must not set the label
      # (hivecommons/hive#21222: a green PR sat parked behind a DIRTY one).
      if [[ "$state" == 'open' ]]; then
        report_has_conflicts=1
      else
        if [[ -z "$report_nonblocking" ]]; then
          report_nonblocking="#${number} (${state})"
        else
          report_nonblocking+=", #${number} (${state})"
        fi
      fi
      report_has_any=1
      files_md=$(join_shared_files conflict_files overlap_files)
      report_rows+="| #${number} | ${title//'|'/'\|'} | ${relation} | ${files_md} | ${state} |"$'\n'
      continue
    fi
    if ((${#overlap_files[@]})); then
      relation='same files'
      report_has_any=1
      files_md=$(join_files '<br>' "${overlap_files[@]}")
      report_rows+="| #${number} | ${title//'|'/'\|'} | ${relation} | ${files_md} | — |"$'\n'
    fi
  done < <(list_open_prs "$base")

  printf -v "$rows_var" '%s' "$report_rows"
  printf -v "$has_conflicts_var" '%s' "$report_has_conflicts"
  printf -v "$has_any_var" '%s' "$report_has_any"
  printf -v "$base_conflict_var" '%s' "$report_base_conflict"
  if [[ -n "$nonblocking_var" ]]; then printf -v "$nonblocking_var" '%s' "$report_nonblocking"; fi
  return 0
}

report_body() {
  local pr=$1 base=$2 rows=$3 truncated=${4:-0} base_conflict=${5:-0} nonblocking=${6:-}
  {
    printf '%s\n\n' "$MARKER"
    printf '### Open PR overlap check\n\n'
    printf '%s%s%s\n\n' 'Base branch: `' "$base" '`'
    if [[ "$truncated" == '1' ]]; then
      printf '> More than %d open PRs target %s%s%s; checked only the %d most recently updated.\n\n' "$MAX_OPEN_PRS" '`' "$base" '`' "$MAX_OPEN_PRS"
    fi
    if [[ "$base_conflict" == '1' ]]; then
      printf '> This PR conflicts with %s%s%s itself. Rebase it first: until it merges cleanly into the base, conflicts with other open PRs cannot be told apart from base drift, so only same-file overlaps are listed.\n\n' '`' "$base" '`'
    fi
    printf 'Conflicts are checked with every PR merged onto the current tip of %s%s%s, so a PR that only needs a rebase is not reported as conflicting with its siblings.\n\n' '`' "$base" '`'
    printf 'Recomputed when this PR is pushed, when a sibling is closed or merged, and by a scheduled sweep, so the label cannot outlive the condition it describes. Only a sibling that can still land blocks this PR; a merged, closed or unmergeable (`dirty`) sibling does not.\n\n'
    if [[ -n "$nonblocking" ]]; then
      printf '> Not blocking: %s cannot land (merged, closed or unmergeable), so it does not park this PR.\n\n' "$nonblocking"
    fi
    if [[ -z "$rows" ]]; then
      printf 'No conflicting open PRs or same-file overlaps were found.\n'
    else
      printf '| PR | Title | Relation | Files | State |\n'
      printf '| --- | --- | --- | --- | --- |\n'
      printf '%s' "$rows"
    fi
  }
}

# One-line body the existing marker comment is edited to once a PR that had
# overlaps no longer has any. A PR that never had a finding gets no comment
# at all: the full clean report goes to the step summary only (#17863).
resolved_body() {
  local base=$1
  # shellcheck disable=SC2016 # backticks are literal Markdown
  printf '%s\n\n### Open PR overlap check\n\n✅ Resolved: no conflicting open PRs or same-file overlaps remain against `%s`.\n' "$MARKER" "$base"
}

upsert_comment_and_label() {
  local pr=$1 body=$2 has_conflicts=$3 has_any=${4:-1} base=${5:-}
  if ((DRY_RUN)); then
    printf 'DRY RUN: would update PR #%s comment and label=%s findings=%s\n' "$pr" "$has_conflicts" "$has_any"
    printf '%s\n' "$body"
    return 0
  fi

  local comment_id
  comment_id=$(api "repos/${REPO}/issues/${pr}/comments?per_page=100" --paginate \
    --jq ".[] | select(.body | contains(\"${MARKER}\")) | .id" | head -n1)
  if [[ "$has_any" != '1' ]]; then
    if [[ -n "$comment_id" ]]; then
      api -X PATCH "repos/${REPO}/issues/comments/${comment_id}" -f body="$(resolved_body "$base")" >/dev/null
    else
      printf 'PR #%s: no overlap findings and no earlier comment; not posting\n' "$pr"
    fi
  elif [[ -n "$comment_id" ]]; then
    api -X PATCH "repos/${REPO}/issues/comments/${comment_id}" -f body="$body" >/dev/null
  else
    api -X POST "repos/${REPO}/issues/${pr}/comments" -f body="$body" >/dev/null
  fi

  if [[ "$has_conflicts" == '1' ]]; then
    api -X POST "repos/${REPO}/labels" -f name="$LABEL" -f color="$LABEL_COLOR" -f description='Open PR has a merge conflict with another open PR' >/dev/null 2>&1 || true
    api -X POST "repos/${REPO}/issues/${pr}/labels" -f labels[]="$LABEL" >/dev/null
  elif ((LABELED_KNOWN)) && [[ "$LABELED_SET" != *" ${pr} "* ]]; then
    printf 'PR #%s: not labeled %s; nothing to remove\n' "$pr" "$LABEL"
  else
    api -X DELETE "repos/${REPO}/issues/${pr}/labels/${LABEL}" >/dev/null 2>&1 || true
  fi
}

write_summary() {
  local text=$1
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    printf '%s\n' "$text" >> "$GITHUB_STEP_SUMMARY"
  else
    printf '%s\n' "$text"
  fi
}

run_for_one_pr() {
  local pr=$1 base=$2 writable=$3 truncated=${4:-0}
  local rows has_conflicts has_any base_conflict nonblocking body
  make_report_for_pr "$pr" "$base" rows has_conflicts has_any base_conflict nonblocking
  body=$(report_body "$pr" "$base" "$rows" "$truncated" "$base_conflict" "$nonblocking")
  write_summary "$body"
  if [[ "$writable" == '1' ]]; then
    upsert_comment_and_label "$pr" "$body" "$has_conflicts" "$has_any" "$base"
  fi
}

# Recompute a parked PR when the PR it references is closed or merged. A push
# to the base already recomputes every open PR; this covers a sibling closed
# without merging, which moves no base ref (#21222).
recompute_prs_referencing() {
  local closed=$1 number base body head_repo writable
  while IFS= read -r number; do
    [[ -n "$number" ]] || continue
    [[ "$number" == "$closed" ]] && continue
    body=$(overlap_comment_body "$number" 2>/dev/null) || continue
    [[ -n "$body" ]] || { write_summary "PR #${number}: no overlap comment; nothing to recompute."; continue; }
    grep -qE "^\|[[:space:]]*#${closed}[[:space:]]*\|" <<<"$body" || continue
    base=$(pr_field "$number" 'base.ref') || continue
    [[ -n "$base" ]] || continue
    ensure_base "$base"
    head_repo=$(pr_field "$number" 'head.repo.full_name') || continue
    writable=0
    if [[ "$head_repo" == "$REPO" && $DRY_RUN -eq 0 ]]; then writable=1; fi
    run_for_one_pr "$number" "$base" "$writable"
  done < <(list_labeled_prs)
}

if [[ "$EVENT_NAME" == 'pull_request' ]]; then
  TARGET_PR="${TARGET_PR:-${GITHUB_EVENT_PULL_REQUEST_NUMBER:-}}"
  if [[ -z "$TARGET_PR" && -n "${GITHUB_EVENT_PATH:-}" && -f "${GITHUB_EVENT_PATH}" ]]; then
    TARGET_PR=$(jq -r '.pull_request.number' "$GITHUB_EVENT_PATH")
    BASE_BRANCH=${BASE_BRANCH:-$(jq -r '.pull_request.base.ref' "$GITHUB_EVENT_PATH")}
  fi
  if [[ -z "$EVENT_ACTION" && -n "${GITHUB_EVENT_PATH:-}" && -f "${GITHUB_EVENT_PATH}" ]]; then
    EVENT_ACTION=$(jq -r '.action // empty' "$GITHUB_EVENT_PATH" 2>/dev/null || true)
  fi
  if [[ -z "$TARGET_PR" ]]; then
    echo 'pull_request event requires a PR number' >&2
    exit 1
  fi
  if [[ "$EVENT_ACTION" == 'closed' ]]; then
    # The PR itself is gone; recompute the open PRs parked behind it.
    ensure_base "${BASE_BRANCH:-$(pr_field "$TARGET_PR" 'base.ref')}"
    recompute_prs_referencing "$TARGET_PR"
    exit 0
  fi
  BASE_BRANCH=${BASE_BRANCH:-$(pr_field "$TARGET_PR" 'base.ref')}
  ensure_base "$BASE_BRANCH"
  head_repo=$(pr_field "$TARGET_PR" 'head.repo.full_name')
  writable=0
  if [[ "$head_repo" == "$REPO" && $DRY_RUN -eq 0 ]]; then
    writable=1
  fi
  run_for_one_pr "$TARGET_PR" "$BASE_BRANCH" "$writable"
  exit 0
fi

if [[ "$EVENT_NAME" == 'push' ]]; then
  BASE_BRANCH=${BASE_BRANCH:-${GITHUB_REF_NAME:-}}
  if [[ -z "$BASE_BRANCH" ]]; then
    echo 'push event requires GITHUB_REF_NAME or --base' >&2
    exit 1
  fi
  ensure_base "$BASE_BRANCH"
  mapfile -t all_prs < <(list_open_prs "$BASE_BRANCH")
  truncated=0
  if ((${#all_prs[@]} > MAX_OPEN_PRS)); then
    truncated=1
    all_prs=("${all_prs[@]:0:MAX_OPEN_PRS}")
    write_summary "Checked only the ${MAX_OPEN_PRS} most recently updated open PRs for ${BASE_BRANCH}."
  fi
  CHECK_PR_SET=' '
  for line in "${all_prs[@]}"; do
    IFS=$'\t' read -r number _ <<<"$line"
    CHECK_PR_SET+="${number} "
  done
  export CHECK_PR_SET
  # One listing instead of one label DELETE per unlabeled PR. If it cannot be
  # read the set stays unknown and every PR is unlabeled as before.
  if labeled_now=$(list_labeled_prs); then
    LABELED_KNOWN=1
    LABELED_SET=" $(tr '\n' ' ' <<<"$labeled_now")"
  fi
  for line in "${all_prs[@]}"; do
    IFS=$'\t' read -r number _ <<<"$line"
    run_for_one_pr "$number" "$BASE_BRANCH" '1' "$truncated"
  done
  exit 0
fi

if [[ "$EVENT_NAME" == 'schedule' ]]; then
  # Bounded: only PRs already carrying the overlap label are re-read, so a
  # scheduled pass never walks the whole open queue (#21222).
  mapfile -t labeled_prs < <(list_labeled_prs)
  truncated=0
  if ((${#labeled_prs[@]} > MAX_OPEN_PRS)); then
    truncated=1
    labeled_prs=("${labeled_prs[@]:0:MAX_OPEN_PRS}")
    write_summary "Checked only the ${MAX_OPEN_PRS} labeled PRs for overlap."
  fi
  if ((${#labeled_prs[@]} == 0)); then
    write_summary 'No open PRs carry the overlap label.'
    exit 0
  fi
  for number in "${labeled_prs[@]}"; do
    base=$(pr_field "$number" 'base.ref') || continue
    [[ -n "$base" ]] || continue
    ensure_base "$base"
    head_repo=$(pr_field "$number" 'head.repo.full_name') || continue
    writable=0
    if [[ "$head_repo" == "$REPO" && $DRY_RUN -eq 0 ]]; then writable=1; fi
    run_for_one_pr "$number" "$base" "$writable" "$truncated"
  done
  exit 0
fi

echo "event ${EVENT_NAME} is not handled" >&2
exit 1
