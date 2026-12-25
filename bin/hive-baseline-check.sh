#!/usr/bin/env bash
# hive-baseline-check.sh — distinguish a PR-local check failure from a shared
# repository incident by comparing the exact check on the default branch and
# across open sibling PRs — and say what the agent should DO about it.
#
# hivecommons/hive#7397: the original shared/local bit misrouted both ways.
#   * A check gated on wall-clock time (a generated artifact stamped with
#     today's date) keeps a green conclusion recorded on the default branch
#     forever while every fresh run is red. Trusting that stored green called
#     a real incident "PR-local" and sent an agent to repair 18 innocent PRs.
#   * The sibling arm counted red siblings without asking whether they were
#     merely BEHIND the default branch. Seven PRs six commits behind a green
#     base tripped the >=3 threshold and were called an incident; merging
#     base cleared them.
# So the decision now also looks at (a) how old the default-branch conclusion
# is, (b) whether the red siblings — and the PR under triage, when given —
# are behind the default branch, and (c) whether the PR's head lives in a
# fork the hive cannot push to. It emits the action the agent needs, not just
# a bit.
#
# hivecommons/hive#11609: a fork that syncs from an upstream project fails
# whenever upstream is broken, and nothing in the fork can repair that. The
# helper now also reads the same check on the upstream repository's default
# branch (the GitHub fork parent, or --upstream) and, when it is red there,
# returns DEFER_EXTERNAL with a head-pinned marker the hive honours.
#
# hivecommons/hive#19191: two false incidents (#19190, #19191) were filed from
# siblings whose reds were their own. (d) A sibling whose failing check says
# in its annotations that it is a "per-PR provider verdict, not a shared CI
# incident" (native-queue-policy relaying the PR's own red provider), or that
# its red is "PR state, not a CI failure" (native-queue-policy refusing a
# held, draft or moved PR, #18134), is not evidence of a shared failure and
# is not counted — six needs-human-held siblings tripped the threshold and
# filed a false incident that way (hivecommons/hive#26783). (e) A check with
# no result on the default branch at all (a PR-only check) has no baseline
# to compare against, so behind or unreadable siblings cannot make it shared: it takes
# THRESHOLD up-to-date red siblings, otherwise base is merged first.
#
# A dependency bot's branch (a renovate/ head ref or a dependency-bot author)
# is never merged into: the bot rebases it itself and stops for good once
# another identity commits to it (projectbluefin/utah#1471, a scanner
# MERGE_BASE onto a Renovate branch). A behind branch such a bot owns gets
# BOT_REBASE whatever its drift, before the merge-base threshold is applied
# (hivecommons/hive#24958).

set -u -o pipefail

usage() {
  cat <<'EOF'
Usage: hive-baseline-check.sh <owner/repo> <check-name> [<pr-number>] [options]

Options:
  --threshold N              red sibling PRs needed to call the check shared
                             (default 3, or HIVE_BASELINE_SIBLING_THRESHOLD)
  --max-baseline-age-hours H how old a green default-branch conclusion may be
                             before it stops counting as evidence when every
                             red sibling is behind the default branch
                             (default 24, or HIVE_BASELINE_MAX_AGE_HOURS)
  --upstream OWNER/REPO      repository this one syncs from (default: the
                             GitHub fork parent, when the repository is a fork)
  --json                     machine-readable output

Exit status:
  0  shared failure: red on the default branch, or red on N sibling PRs at
     least one of which is up to date with the default branch (N of which,
     when the check has no result on the default branch at all), or red on
     the upstream repository's default branch (DEFER_EXTERNAL). Siblings
     whose failure annotation calls it a per-PR verdict or per-PR state are
     not counted.
  1  PR-local: the evidence does not point at a repository incident. The
     `action` says what to do — FIX_DIFF, MERGE_BASE (the branch is behind
     the default branch; merge it before diagnosing), BOT_REBASE (behind,
     but a dependency bot owns the branch; do not merge or push), or
     NOT_REACHABLE_FORK (the head is in a fork; comment, do not push)
  2  unknown: invalid input, missing dependency, GitHub/API failure, or
     RERUN_BASELINE — the default-branch green is older than the evidence
     against it and every red sibling is behind base, so a stale-green
     baseline cannot be told apart from branch drift; diagnose by hand, or
     ask a maintainer once to re-run the check on the default branch (agents
     cannot re-run CI), before repairing PRs

Actions (also in --json as "action"):
  DEFER_TO_INCIDENT  shared: one repository incident, not one failure per PR
  DEFER_EXTERNAL     red upstream too: nothing in this repository can fix it;
                     comment once with the evidence and the external_marker
  MERGE_BASE         the branch is far behind the default branch (at least
                     HIVE_BASELINE_MERGE_BASE_MIN_BEHIND commits, default 10,
                     for a PR-local red); merge it first. A smaller drift is
                     FIX_DIFF: do not merge base just to retry
  BOT_REBASE         behind, but a dependency bot owns the branch and rebases
                     it itself; never merge the default branch in or push,
                     leave the rebase to the bot (if the branch stalls the
                     hive asks the bot, or hands the PR to a person), unless
                     your work list hands you this PR as ADOPTED or with a
                     rebase-resolve attempt
  FIX_DIFF           PR-local: diagnose this PR's own diff
  NOT_REACHABLE_FORK the head is in a fork; you cannot push — comment only
  RERUN_BASELINE     the default-branch green is stale; ask a maintainer to re-run it first

Transient triage (no action of its own): when your diagnosis finds the
failure transient or infrastructure-related, not caused by the diff, and you
cannot re-run the check, end the triage comment with the transient_marker
value (--json, with a PR argument; it is
<!-- hive-ci-transient head=<sha> check=<encoded name> run=<check run id> -->
pinned like external_marker) verbatim; the dependency-bot red-CI hand-off then asks for
a re-run instead of blaming the bump (hivecommons/hive#12977).
EOF
}

error() {
  echo "hive-baseline-check: $*" >&2
  exit 2
}

if [[ $# -lt 2 ]]; then
  usage >&2
  exit 2
fi

REPO="$1"
CHECK_NAME="$2"
shift 2

PR_NUMBER=""
THRESHOLD="${HIVE_BASELINE_SIBLING_THRESHOLD:-3}"
MAX_AGE_HOURS="${HIVE_BASELINE_MAX_AGE_HOURS:-24}"
# How many red siblings to test for drift against base. Each costs one
# compare call; the sample is enough to tell "everyone is behind" from
# "someone up to date is red too".
DRIFT_SAMPLE="${HIVE_BASELINE_DRIFT_SAMPLE:-10}"
# How many red siblings to inspect for a per-PR verdict annotation. Each
# costs one annotations call.
VERDICT_SAMPLE="${HIVE_BASELINE_VERDICT_SAMPLE:-20}"
# The phrase a check writes into its failure annotation when its red is the
# PR's own verdict rather than a shared incident (native-queue-policy, #18280).
PER_PR_VERDICT_MARKER="not a shared CI incident"
# native-queue-policy's ineligibility verdict is the other per-PR red: the PR
# is held, a draft, or its head or base moved, and its annotation says
# "PR state, not a CI failure" instead of the marker above (#18134). Held and
# draft siblings trip the sibling threshold as easily as provider verdicts
# and filed a false shared-CI incident (#26783), so either phrase excuses a
# sibling.
PER_PR_STATE_MARKER="PR state, not a CI failure"
JSON_OUTPUT=false
UPSTREAM=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --threshold)
      [[ $# -ge 2 ]] || error "--threshold requires a value"
      THRESHOLD="$2"
      shift 2
      ;;
    --max-baseline-age-hours)
      [[ $# -ge 2 ]] || error "--max-baseline-age-hours requires a value"
      MAX_AGE_HOURS="$2"
      shift 2
      ;;
    --upstream)
      [[ $# -ge 2 ]] || error "--upstream requires a value"
      UPSTREAM="$2"
      shift 2
      ;;
    --json)
      JSON_OUTPUT=true
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    -*)
      error "unknown argument: $1"
      ;;
    *)
      # A bare positional after the two required ones is the PR number.
      [[ -z "$PR_NUMBER" ]] || error "unexpected argument: $1"
      PR_NUMBER="$1"
      shift
      ;;
  esac
done

# How far behind base a PR-local red must be before base is merged. 0 or 1
# merges on any drift, as before (#20654).
MERGE_BASE_MIN_BEHIND="${HIVE_BASELINE_MERGE_BASE_MIN_BEHIND:-10}"
[[ "$REPO" =~ ^[^/[:space:]]+/[^/[:space:]]+$ ]] || error "repository must be owner/name"
[[ -n "$CHECK_NAME" ]] || error "check name must not be empty"
[[ "$THRESHOLD" =~ ^[1-9][0-9]*$ ]] || error "threshold must be a positive integer"
# Invalid knobs are refused, never silently swapped for the default: a typo
# used to coerce to 10 and quietly change which PRs merge base.
[[ "$MERGE_BASE_MIN_BEHIND" =~ ^[0-9]+$ ]] ||
  error "HIVE_BASELINE_MERGE_BASE_MIN_BEHIND must be a non-negative integer"
[[ "$MAX_AGE_HOURS" =~ ^[0-9]+$ ]] || error "max baseline age must be a non-negative integer (hours)"
[[ "$DRIFT_SAMPLE" =~ ^[0-9]+$ ]] || error "HIVE_BASELINE_DRIFT_SAMPLE must be a non-negative integer"
[[ "$VERDICT_SAMPLE" =~ ^[0-9]+$ ]] || error "HIVE_BASELINE_VERDICT_SAMPLE must be a non-negative integer"
[[ -z "$PR_NUMBER" || "$PR_NUMBER" =~ ^[1-9][0-9]*$ ]] || error "PR number must be a positive integer"
[[ -z "$UPSTREAM" || "$UPSTREAM" =~ ^[^/[:space:]]+/[^/[:space:]]+$ ]] || error "--upstream must be owner/name"
command -v gh >/dev/null 2>&1 || error "gh is required"
command -v jq >/dev/null 2>&1 || error "jq is required"

if ! REPO_JSON="$(gh api "repos/$REPO")"; then
  error "could not read repository metadata for $REPO"
fi
if ! BASE_BRANCH="$(jq -er '.default_branch | select(type == "string" and length > 0)' <<<"$REPO_JSON")"; then
  error "repository metadata did not contain a default branch"
fi

# hivecommons/hive#20654: a PR is measured against the branch it targets, not
# the default branch. A PR on another release line compared with the default
# branch reads hundreds of commits behind and gets MERGE_BASE, which would
# push a cross-line merge. With no PR given, the default branch is the base.
# An isolated red on a PR behind base by fewer commits than
# MERGE_BASE_MIN_BEHIND is the PR's own (FIX_DIFF); merging base would only
# restart CI.
PR_FORK=false
PR_DEPENDENCY_BOT=false
PR_BEHIND_BY="unknown"
PR_OID=""
if [[ -n "$PR_NUMBER" ]]; then
  if ! PR_JSON="$(gh pr view "$PR_NUMBER" --repo "$REPO" --json number,headRefOid,isCrossRepository,headRefName,author,baseRefName)"; then
    error "could not read PR $REPO#$PR_NUMBER"
  fi
  PR_FORK="$(jq -r 'if .isCrossRepository == true then "true" else "false" end' <<<"$PR_JSON")"
  # The same test as the hive's github.DependencyBotBranch
  # (src/pkg/github/dependency_bot.go; keep the bot list in step): a
  # renovate/ head ref, or a dependency-bot author. gh names an App author
  # app/<slug> where the REST API says <slug>[bot]; both are accepted, and a
  # plain user login of the same name is not, as in IsDependencyBotAuthor.
  PR_DEPENDENCY_BOT="$(jq -r '
      ((.headRefName // "") | startswith("renovate/")) as $ref
      | ((.author.login // "") | ascii_downcase) as $login
      | (["renovate", "dependabot", "mergeraptor"] | map(. + "[bot]", "app/" + .)) as $bots
      | if $ref or ($bots | index($login)) != null then "true" else "false" end
    ' <<<"$PR_JSON" 2>/dev/null || echo false)"
  PR_OID="$(jq -r '.headRefOid // ""' <<<"$PR_JSON")"
  PR_BASE="$(jq -r '.baseRefName // ""' <<<"$PR_JSON")"
  [[ -n "$PR_BASE" ]] && BASE_BRANCH="$PR_BASE"
fi

# A commit may contain older attempts of the same named check after a rerun.
# Select the newest attempt so a successful rerun clears an earlier failure.
if ! BASE_RUNS_JSON="$(gh api "repos/$REPO/commits/$BASE_BRANCH/check-runs?per_page=100")"; then
  error "could not read checks for $REPO@$BASE_BRANCH"
fi
if ! BASE_RUN_JSON="$(jq -cer --arg check "$CHECK_NAME" '
    [.check_runs[]? | select(.name == $check)]
    | sort_by(.completed_at // .started_at // "")
    | (last // {})
  ' <<<"$BASE_RUNS_JSON")"; then
  error "invalid check-run response for $REPO@$BASE_BRANCH"
fi
BASE_CONCLUSION="$(jq -r '(.conclusion // .status // "missing")' <<<"$BASE_RUN_JSON")"
BASE_CONCLUSION="${BASE_CONCLUSION,,}"
BASE_COMPLETED_AT="$(jq -r '(.completed_at // .started_at // "")' <<<"$BASE_RUN_JSON")"
# Age of the recorded default-branch conclusion, in whole hours; -1 when it
# cannot be dated. HIVE_BASELINE_NOW (epoch seconds) pins "now" for tests.
BASE_AGE_HOURS=-1
if [[ -n "$BASE_COMPLETED_AT" ]]; then
  BASE_AGE_HOURS="$(jq -rn --arg ts "$BASE_COMPLETED_AT" --arg now "${HIVE_BASELINE_NOW:-}" '
      (try ($ts | fromdateiso8601) catch null) as $t
      | if $t == null then -1
        else ((if $now == "" then now else ($now | tonumber) end) - $t) / 3600 | floor
        end' 2>/dev/null || echo -1)"
fi
BASE_STALE=false
if (( BASE_AGE_HOURS > MAX_AGE_HOURS )); then
  BASE_STALE=true
fi

# Open sibling PRs come from the REST pulls endpoint, never `gh pr list`: the
# agent gh wrapper refuses `gh pr list` for staff agents (the work-list ban),
# so this lookup — the one listing the scanner policy exempts — failed every
# time and every verdict came back unknown (hivecommons/hive#11608). A GET on
# repos/<repo>/pulls is the read-only path the wrapper and the proxy both
# allow. The check rollup `gh pr list` returned in one GraphQL call is rebuilt
# per PR from the exact-name check-run lookup, falling back to commit statuses
# (contexts) only when no check run carries the name: one call per open PR in
# the common case. Any unreadable PR fails the whole lookup, as before.
if ! PULLS_JSON="$(gh api "repos/$REPO/pulls?state=open&per_page=100")"; then
  error "could not read open PRs for $REPO"
fi
# Only siblings targeting the same base are evidence (#20654): a PR on
# another release line runs against different code.
if ! PRS_JSON="$(jq -ce --arg base "$BASE_BRANCH" '[.[] | select((.base.ref // $base) == $base) | {number, headRefOid: (.head.sha // "")}]' <<<"$PULLS_JSON")"; then
  error "invalid open PR response for $REPO"
fi

RED_STATES='["failure","error","cancelled","timed_out","action_required","startup_failure","stale"]'
CHECK_NAME_URI="$(jq -rn --arg s "$CHECK_NAME" '$s | @uri')"

# check_red_at <head-oid> → exit 0 when the exact check is red at that commit,
# 1 when it is not (green, pending or absent), 2 when it could not be read.
# On a red check run it also sets RED_RUN_ID to the job id at the end of the
# run's Actions details URL ("" for a non-Actions check or a status context),
# which the per-PR verdict filter below reads.
check_red_at() {
  local runs verdict statuses
  RED_RUN_ID=""
  runs="$(gh api "repos/$REPO/commits/$1/check-runs?check_name=$CHECK_NAME_URI&per_page=100")" || return 2
  verdict="$(jq -r --arg check "$CHECK_NAME" --argjson red "$RED_STATES" '
      [.check_runs[]? | select(.name == $check)] as $runs
      | if ($runs | length) == 0 then "none"
        elif any($runs[]; ((.conclusion // "") | ascii_downcase) as $s | ($red | index($s)) != null) then "red"
        else "not-red" end
    ' <<<"$runs" 2>/dev/null)"
  case "$verdict" in
    red)
      RED_RUN_ID="$(jq -r --arg check "$CHECK_NAME" --argjson red "$RED_STATES" '
          [.check_runs[]? | select(.name == $check)
           | select(((.conclusion // "") | ascii_downcase) as $s | ($red | index($s)) != null)
           | (.details_url // "") | capture("/job/(?<id>[0-9]+)")? | .id] | (last // "")
        ' <<<"$runs" 2>/dev/null)"
      return 0 ;;
    not-red) return 1 ;;
    none) ;;
    *) return 2 ;;
  esac
  statuses="$(gh api "repos/$REPO/commits/$1/status?per_page=100")" || return 2
  verdict="$(jq -r --arg check "$CHECK_NAME" --argjson red "$RED_STATES" '
      if any(.statuses[]?; .context == $check and (((.state // "") | ascii_downcase) as $s | ($red | index($s)) != null))
      then "red" else "not-red" end
    ' <<<"$statuses" 2>/dev/null)"
  case "$verdict" in
    red) return 0 ;;
    not-red) return 1 ;;
    *) return 2 ;;
  esac
}

SIBLING_PRS='[]'
SIBLING_RUN_IDS='{}'
while IFS=$'\t' read -r sib_number sib_oid; do
  [[ -n "$sib_number" ]] || continue
  [[ -n "$sib_oid" ]] || error "open PR $REPO#$sib_number has no head commit"
  check_red_at "$sib_oid"
  case $? in
    0)
      SIBLING_PRS="$(jq -c --argjson n "$sib_number" '. + [$n]' <<<"$SIBLING_PRS")"
      SIBLING_RUN_IDS="$(jq -c --arg n "$sib_number" --arg id "$RED_RUN_ID" '. + {($n): $id}' <<<"$SIBLING_RUN_IDS")"
      ;;
    1) ;;
    *) error "could not read check \"$CHECK_NAME\" for $REPO#$sib_number" ;;
  esac
done < <(jq -r '.[] | [(.number | tostring), .headRefOid] | @tsv' <<<"$PRS_JSON")
SIBLING_PRS="$(jq -c 'unique' <<<"$SIBLING_PRS")"
SIBLING_COUNT="$(jq -r 'length' <<<"$SIBLING_PRS")"

# per_pr_verdict <owner/repo> <check-run-id> → succeeds when the check run's
# annotations say its red is the PR's own verdict or state. Any API failure
# answers "no": an unreadable annotation list must not hide a real shared
# failure.
per_pr_verdict() {
  local annotations_json
  annotations_json="$(gh api "repos/$1/check-runs/$2/annotations" 2>/dev/null)" || return 1
  jq -e --arg verdict "$PER_PR_VERDICT_MARKER" --arg state "$PER_PR_STATE_MARKER" \
    'any(.[]?; ((.message // "") | contains($verdict) or contains($state)))' <<<"$annotations_json" >/dev/null 2>&1
}

# Drop red siblings whose failure is a per-PR verdict or PR state (#19191,
# case d; #26783). The check run id is the job id at the end of an Actions
# detailsUrl; a status context or a non-Actions check has none and is kept
# as evidence.
PER_PR_SIBLINGS='[]'
if (( SIBLING_COUNT >= THRESHOLD && VERDICT_SAMPLE > 0 )); then
  while IFS=$'\t' read -r sib_number sib_run_id; do
    [[ -n "$sib_number" && -n "$sib_run_id" ]] || continue
    if per_pr_verdict "$REPO" "$sib_run_id"; then
      PER_PR_SIBLINGS="$(jq -c --argjson n "$sib_number" '. + [$n] | unique' <<<"$PER_PR_SIBLINGS")"
    fi
  done < <(jq -r --argjson reds "$SIBLING_PRS" --argjson ids "$SIBLING_RUN_IDS" --argjson n "$VERDICT_SAMPLE" '
      [.[] | select(.number as $num | $reds | index($num) != null)]
      | .[:$n][]
      | [(.number | tostring), ($ids[(.number | tostring)] // "")] | @tsv
    ' <<<"$PRS_JSON")
  SIBLING_PRS="$(jq -c --argjson drop "$PER_PR_SIBLINGS" '[.[] | select(. as $n | $drop | index($n) == null)]' <<<"$SIBLING_PRS")"
  SIBLING_COUNT="$(jq -r 'length' <<<"$SIBLING_PRS")"
fi

# behind_by <owner/repo> <base> <head-oid> → prints the commit count the head
# is behind base, or "unknown" when the compare call fails. Never fatal: a
# compare that cannot be read must not turn evidence into a verdict either way.
behind_by() {
  local compare_json
  if compare_json="$(gh api "repos/$1/compare/$2...$3" 2>/dev/null)"; then
    jq -r '.behind_by // "unknown"' <<<"$compare_json"
  else
    echo unknown
  fi
}

# Drift sample over the red siblings (hivecommons/hive#7397, case 2): a red
# sibling that is UP TO DATE with base carries base's own state and its red is
# real evidence against the baseline green; a red sibling that is BEHIND base
# may simply be drifting. Counted only when the sibling arm is in play.
SIBLINGS_BEHIND=0
SIBLINGS_CURRENT=0
SIBLINGS_UNKNOWN=0
SIBLINGS_SAMPLED=0
if (( SIBLING_COUNT >= THRESHOLD && DRIFT_SAMPLE > 0 )); then
  while IFS=$'\t' read -r sib_number sib_oid; do
    [[ -n "$sib_number" ]] || continue
    (( SIBLINGS_SAMPLED++ )) || true
    if [[ -z "$sib_oid" ]]; then
      (( SIBLINGS_UNKNOWN++ )) || true
      continue
    fi
    case "$(behind_by "$REPO" "$BASE_BRANCH" "$sib_oid")" in
      0) (( SIBLINGS_CURRENT++ )) || true ;;
      unknown) (( SIBLINGS_UNKNOWN++ )) || true ;;
      *) (( SIBLINGS_BEHIND++ )) || true ;;
    esac
  done < <(jq -r --argjson reds "$SIBLING_PRS" --argjson n "$DRIFT_SAMPLE" '
      [.[] | select(.number as $num | $reds | index($num) != null)]
      | .[:$n][]
      | [(.number|tostring), (.headRefOid // "")] | @tsv
    ' <<<"$PRS_JSON")
fi

# The PR under triage, when given: is its head in a fork (unpushable), and is
# it behind base (merge base before diagnosing anything)?
if [[ -n "$PR_NUMBER" ]]; then
  if [[ -n "$PR_OID" ]]; then
    PR_BEHIND_BY="$(behind_by "$REPO" "$BASE_BRANCH" "$PR_OID")"
  fi
fi

# The upstream repository this one syncs from (hivecommons/hive#11609): the
# GitHub fork parent unless --upstream names one. The same check, red on the
# upstream default branch, means the failure arrives from upstream and no
# change in this repository can turn it green. Upstream evidence is extra:
# any lookup failure leaves it "unknown" and the local verdict stands.
if [[ -z "$UPSTREAM" ]]; then
  UPSTREAM="$(jq -r '.parent.full_name // ""' <<<"$REPO_JSON")"
fi
UPSTREAM_BRANCH=""
UPSTREAM_CONCLUSION=""
UPSTREAM_COMPLETED_AT=""
UPSTREAM_RED=false
if [[ -n "$UPSTREAM" ]]; then
  UPSTREAM_CONCLUSION="unknown"
  if UPSTREAM_JSON="$(gh api "repos/$UPSTREAM" 2>/dev/null)" &&
    UPSTREAM_BRANCH="$(jq -er '.default_branch | select(type == "string" and length > 0)' <<<"$UPSTREAM_JSON" 2>/dev/null)" &&
    UPSTREAM_RUNS_JSON="$(gh api "repos/$UPSTREAM/commits/$UPSTREAM_BRANCH/check-runs?check_name=$CHECK_NAME_URI&per_page=100" 2>/dev/null)" &&
    UPSTREAM_RUN_JSON="$(jq -ce --arg check "$CHECK_NAME" '
        [.check_runs[]? | select(.name == $check)]
        | sort_by(.completed_at // .started_at // "")
        | (last // {})
      ' <<<"$UPSTREAM_RUNS_JSON" 2>/dev/null)"; then
    UPSTREAM_CONCLUSION="$(jq -r '(.conclusion // .status // "missing")' <<<"$UPSTREAM_RUN_JSON")"
    UPSTREAM_CONCLUSION="${UPSTREAM_CONCLUSION,,}"
    UPSTREAM_COMPLETED_AT="$(jq -r '(.completed_at // .started_at // "")' <<<"$UPSTREAM_RUN_JSON")"
  fi
  case "$UPSTREAM_CONCLUSION" in
    failure|error|cancelled|timed_out|action_required|startup_failure|stale)
      UPSTREAM_RED=true
      ;;
  esac
fi

BASE_RED=false
# No result for the check on the default branch at all: a PR-only check, so
# there is no baseline to compare the siblings against (#19191, case e).
BASE_MISSING=false
[[ "$BASE_CONCLUSION" == "missing" ]] && BASE_MISSING=true
case "$BASE_CONCLUSION" in
  failure|error|cancelled|timed_out|action_required|startup_failure|stale)
    BASE_RED=true
    ;;
esac

# Decision. SHARED is true/false/null (null = unknown, exit 2).
SHARED=false
REASON="isolated"
ACTION="FIX_DIFF"
EXIT=1
if [[ "$BASE_RED" == true ]]; then
  SHARED=true; REASON="default-branch"; ACTION="DEFER_TO_INCIDENT"; EXIT=0
elif (( SIBLING_COUNT >= THRESHOLD )); then
  if [[ "$BASE_MISSING" == true ]] && (( SIBLINGS_CURRENT < THRESHOLD )); then
    # Nothing on the base to corroborate the siblings, and too few of them
    # are up to date to stand in for it: drifting branches look exactly like
    # this. Merge base and re-run before anyone calls it an incident.
    SHARED=false; REASON="no-baseline"; ACTION="MERGE_BASE"; EXIT=1
  elif (( SIBLINGS_CURRENT > 0 )); then
    # An up-to-date sibling is red on a check the base calls green: the
    # base's green is not describing the current state. Shared, whatever
    # the stored conclusion's age.
    SHARED=true; REASON="sibling-prs"; ACTION="DEFER_TO_INCIDENT"; EXIT=0
  elif (( SIBLINGS_SAMPLED > 0 && SIBLINGS_BEHIND == SIBLINGS_SAMPLED )); then
    if [[ "$BASE_STALE" == true ]]; then
      # Every red sibling is behind base AND the base green is older than
      # the evidence against it. Stale-green baseline (case 1) and plain
      # drift (case 2) look identical from here; only a fresh base run
      # separates them. Say so instead of guessing.
      SHARED=null; REASON="stale-baseline"; ACTION="RERUN_BASELINE"; EXIT=2
    else
      SHARED=false; REASON="stale-branches"; ACTION="MERGE_BASE"; EXIT=1
    fi
  else
    # Mixed or unreadable drift sample: keep the original conservative
    # verdict. Repairing an incident per PR is the more expensive mistake.
    SHARED=true; REASON="sibling-prs"; ACTION="DEFER_TO_INCIDENT"; EXIT=0
  fi
fi
# The PR under triage refines a PR-local verdict: an unreachable fork head
# is never something to push to, a behind branch owned by a dependency bot is
# left to the bot, and any other branch behind base gets base merged before
# its diff is diagnosed.
if [[ "$EXIT" -eq 1 && -n "$PR_NUMBER" ]]; then
  if [[ "$PR_FORK" == true ]]; then
    ACTION="NOT_REACHABLE_FORK"
  elif [[ "$PR_DEPENDENCY_BOT" == true && "$PR_BEHIND_BY" != "unknown" && "$PR_BEHIND_BY" != "0" ]]; then
    # A dependency bot rebases its own branch, and stops doing that for good
    # once another identity commits to it: never send an agent to merge base,
    # however far behind the branch is. This arm sits above the behind-by
    # split below on purpose. Bot ownership is a property of the branch, not
    # of the drift, so any threshold or drift arm inserted under it can only
    # answer FIX_DIFF for the same branch and lose the guard (#1471,
    # projectbluefin/utah, #24958).
    ACTION="BOT_REBASE"
    [[ "$REASON" == "isolated" ]] && REASON="stale-branch"
  elif [[ "$PR_BEHIND_BY" != "unknown" && "$PR_BEHIND_BY" != "0" ]]; then
    if [[ "$REASON" == "isolated" && "$PR_BEHIND_BY" =~ ^[0-9]+$ ]] && (( PR_BEHIND_BY < MERGE_BASE_MIN_BEHIND )); then
      # Every base merge is a new head and a full CI run: a branch only a few
      # commits behind keeps its own red as its own.
      ACTION="FIX_DIFF"
    else
      ACTION="MERGE_BASE"
      [[ "$REASON" == "isolated" ]] && REASON="stale-branch"
    fi
  elif [[ "$REASON" == "no-baseline" && "$PR_BEHIND_BY" == "0" ]]; then
    # Already up to date with base: merging it changes nothing, the red is
    # this PR's own.
    ACTION="FIX_DIFF"
  fi
fi
# Red upstream outranks every local verdict but one: a fresh green on this
# repository's own default branch proves the check can pass here, so the
# PR-local analysis stands. Otherwise the failure is upstream's, and the
# marker pins that triage to this exact head and failing check run, so the
# hive stops re-listing the PR until either changes — a re-run of the check
# is a new run (hivecommons/hive#11609).
if [[ "$UPSTREAM_RED" == true && ! ( "$BASE_CONCLUSION" == "success" && "$BASE_STALE" == false ) ]]; then
  SHARED=true; REASON="upstream"; ACTION="DEFER_EXTERNAL"; EXIT=0
fi
# Two markers pin the PR head, the encoded check name and the PR's newest run
# of the check, which must be the red one they cover: external_marker only on
# DEFER_EXTERNAL, transient_marker on any verdict (the agent stamps it only
# after its own transient diagnosis). Neither when the run cannot be read or
# is not red (nothing to defer or triage yet).
EXTERNAL_MARKER=""
TRANSIENT_MARKER=""
if [[ "$PR_OID" =~ ^[0-9a-f]{40}$ ]] &&
  PR_RUNS_JSON="$(gh api "repos/$REPO/commits/$PR_OID/check-runs?check_name=$CHECK_NAME_URI&per_page=100" 2>/dev/null)"; then
  PR_RUN_ID="$(jq -r --arg check "$CHECK_NAME" --argjson red "$RED_STATES" '
      [.check_runs[]? | select(.name == $check)]
      | sort_by(.completed_at // .started_at // "")
      | last // {}
      | if ((.conclusion // "") | ascii_downcase) as $s | ($red | index($s)) != null
        then (.id // "" | tostring) else "" end
    ' <<<"$PR_RUNS_JSON" 2>/dev/null)"
  if [[ "$PR_RUN_ID" =~ ^[1-9][0-9]*$ ]]; then
    if [[ "$ACTION" == "DEFER_EXTERNAL" ]]; then
      EXTERNAL_MARKER="<!-- hive-ci-external head=$PR_OID check=$CHECK_NAME_URI run=$PR_RUN_ID -->"
    fi
    TRANSIENT_MARKER="<!-- hive-ci-transient head=$PR_OID check=$CHECK_NAME_URI run=$PR_RUN_ID -->"
  fi
fi

if [[ "$JSON_OUTPUT" == true ]]; then
  jq -cn \
    --arg repo "$REPO" \
    --arg check "$CHECK_NAME" \
    --arg base_branch "$BASE_BRANCH" \
    --arg base_conclusion "$BASE_CONCLUSION" \
    --arg base_completed_at "$BASE_COMPLETED_AT" \
    --argjson base_age_hours "$BASE_AGE_HOURS" \
    --argjson base_stale "$BASE_STALE" \
    --arg reason "$REASON" \
    --arg action "$ACTION" \
    --argjson shared "$SHARED" \
    --argjson threshold "$THRESHOLD" \
    --argjson sibling_prs "$SIBLING_PRS" \
    --argjson per_pr_siblings "$PER_PR_SIBLINGS" \
    --argjson siblings_sampled "$SIBLINGS_SAMPLED" \
    --argjson siblings_behind "$SIBLINGS_BEHIND" \
    --argjson siblings_current "$SIBLINGS_CURRENT" \
    --argjson siblings_unknown "$SIBLINGS_UNKNOWN" \
    --arg pr "$PR_NUMBER" \
    --argjson pr_fork "$PR_FORK" \
    --argjson pr_dependency_bot "$PR_DEPENDENCY_BOT" \
    --arg pr_behind_by "$PR_BEHIND_BY" \
    --arg upstream "$UPSTREAM" \
    --arg upstream_branch "$UPSTREAM_BRANCH" \
    --arg upstream_conclusion "$UPSTREAM_CONCLUSION" \
    --arg upstream_completed_at "$UPSTREAM_COMPLETED_AT" \
    --arg external_marker "$EXTERNAL_MARKER" \
    --arg transient_marker "$TRANSIENT_MARKER" \
    '{repo:$repo, check:$check, shared:$shared, reason:$reason, action:$action,
      base_branch:$base_branch, base_conclusion:$base_conclusion,
      base_completed_at:$base_completed_at, base_age_hours:$base_age_hours, base_stale:$base_stale,
      sibling_threshold:$threshold, sibling_prs:$sibling_prs, per_pr_verdict_prs:$per_pr_siblings,
      sibling_drift:{sampled:$siblings_sampled, behind:$siblings_behind, current:$siblings_current, unknown:$siblings_unknown},
      upstream:(if $upstream == "" then null else
          {repo:$upstream, branch:(if $upstream_branch == "" then null else $upstream_branch end),
           conclusion:$upstream_conclusion,
           completed_at:(if $upstream_completed_at == "" then null else $upstream_completed_at end)}
        end)}
     + (if $pr == "" then {} else
          {pr:($pr|tonumber), pr_fork:$pr_fork, pr_dependency_bot:$pr_dependency_bot,
           pr_behind_by:(if $pr_behind_by == "unknown" then null else ($pr_behind_by|tonumber) end)}
        end)
     + (if $external_marker == "" then {} else {external_marker:$external_marker} end)
     + (if $transient_marker == "" then {} else {transient_marker:$transient_marker} end)'
else
  # What to do about a branch that is behind: merge the default branch in,
  # unless the branch is a dependency bot's.
  MERGE_INTO="Merge \"$BASE_BRANCH\" into the branch before diagnosing."
  MERGE_FIRST="Merge \"$BASE_BRANCH\" first."
  if [[ "$ACTION" == "BOT_REBASE" ]]; then
    MERGE_INTO="A dependency bot owns PR #$PR_NUMBER's branch and rebases it itself: do not merge \"$BASE_BRANCH\" into it or push to it; leave the rebase to the bot (if the branch stalls the hive asks the bot, or hands the PR to a person), unless your work list hands you this PR as ADOPTED or with a rebase-resolve attempt."
    MERGE_FIRST="$MERGE_INTO"
  fi
  case "$REASON" in
    upstream)
      printf 'SHARED (%s): check "%s" is red (%s) on upstream %s default branch "%s" as well; the failure comes from upstream and nothing in %s can fix it. Comment once with the evidence; do not repair, retry or open a [shared-ci] incident.\n' \
        "$ACTION" "$CHECK_NAME" "$UPSTREAM_CONCLUSION" "$UPSTREAM" "$UPSTREAM_BRANCH" "$REPO"
      if [[ -n "$EXTERNAL_MARKER" ]]; then
        printf 'End that comment with this marker: %s\n' "$EXTERNAL_MARKER"
      fi
      ;;
    default-branch)
      printf 'SHARED (%s): check "%s" on %s default branch "%s" is red (%s).\n' \
        "$ACTION" "$CHECK_NAME" "$REPO" "$BASE_BRANCH" "$BASE_CONCLUSION"
      ;;
    sibling-prs)
      printf 'SHARED (%s): check "%s" is red on %s open sibling PR(s) in %s (threshold %s): %s; %s of %s sampled are up to date with "%s".\n' \
        "$ACTION" "$CHECK_NAME" "$SIBLING_COUNT" "$REPO" "$THRESHOLD" "$SIBLING_PRS" \
        "$SIBLINGS_CURRENT" "$SIBLINGS_SAMPLED" "$BASE_BRANCH"
      ;;
    stale-branches)
      printf 'NOT SHARED (%s): check "%s" is red on %s open sibling PR(s) in %s, but every sampled one (%s) is behind "%s", which is green (%sh ago). %s\n' \
        "$ACTION" "$CHECK_NAME" "$SIBLING_COUNT" "$REPO" "$SIBLINGS_SAMPLED" "$BASE_BRANCH" "$BASE_AGE_HOURS" "$MERGE_INTO"
      ;;
    no-baseline)
      printf 'NOT SHARED (%s): check "%s" has no result on %s default branch "%s" and is red on %s open sibling PR(s) (threshold %s), but only %s of %s sampled are up to date with "%s". Merge "%s" into the branch and re-run before calling it an incident.\n' \
        "$ACTION" "$CHECK_NAME" "$REPO" "$BASE_BRANCH" "$SIBLING_COUNT" "$THRESHOLD" \
        "$SIBLINGS_CURRENT" "$SIBLINGS_SAMPLED" "$BASE_BRANCH" "$BASE_BRANCH"
      ;;
    stale-baseline)
      printf 'UNKNOWN (%s): check "%s" is red on %s open sibling PR(s) in %s, all sampled (%s) behind "%s", and the green conclusion on "%s" is %sh old (older than %sh). A stale-green baseline cannot be told from branch drift; diagnose by hand, or ask a maintainer once to re-run "%s" on "%s" (agents cannot re-run CI), before repairing any PR.\n' \
        "$ACTION" "$CHECK_NAME" "$SIBLING_COUNT" "$REPO" "$SIBLINGS_SAMPLED" "$BASE_BRANCH" "$BASE_BRANCH" \
        "$BASE_AGE_HOURS" "$MAX_AGE_HOURS" "$CHECK_NAME" "$BASE_BRANCH"
      ;;
    stale-branch)
      printf 'ISOLATED (%s): check "%s" is %s on %s default branch "%s", red on %s open sibling PR(s) (threshold %s), and PR #%s is %s commit(s) behind "%s". %s\n' \
        "$ACTION" "$CHECK_NAME" "$BASE_CONCLUSION" "$REPO" "$BASE_BRANCH" "$SIBLING_COUNT" "$THRESHOLD" \
        "$PR_NUMBER" "$PR_BEHIND_BY" "$BASE_BRANCH" "$MERGE_FIRST"
      ;;
    *)
      if [[ "$ACTION" == "FIX_DIFF" && "$PR_BEHIND_BY" =~ ^[0-9]+$ ]] && (( PR_BEHIND_BY > 0 )); then
        # Say how far behind the branch is: the reader needs the number to
        # see why base was not merged (fewer than the threshold commits).
        printf 'ISOLATED (%s): check "%s" is %s on %s default branch "%s" and red on %s open sibling PR(s) (threshold %s). PR #%s is %s commit(s) behind "%s", under the %s needed to merge it; diagnose the diff on the branch instead.\n' \
          "$ACTION" "$CHECK_NAME" "$BASE_CONCLUSION" "$REPO" "$BASE_BRANCH" "$SIBLING_COUNT" "$THRESHOLD" \
          "$PR_NUMBER" "$PR_BEHIND_BY" "$BASE_BRANCH" "$MERGE_BASE_MIN_BEHIND"
      else
        printf 'ISOLATED (%s): check "%s" is %s on %s default branch "%s" and red on %s open sibling PR(s) (threshold %s).\n' \
          "$ACTION" "$CHECK_NAME" "$BASE_CONCLUSION" "$REPO" "$BASE_BRANCH" "$SIBLING_COUNT" "$THRESHOLD"
      fi
      ;;
  esac
  if [[ "$ACTION" == "NOT_REACHABLE_FORK" ]]; then
    printf 'PR #%s: head is in a fork — you cannot push to it. Comment with the finding; do not attempt a repair or push a branch of that name.\n' "$PR_NUMBER"
  fi
fi

exit "$EXIT"
