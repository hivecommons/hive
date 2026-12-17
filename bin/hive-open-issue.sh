#!/bin/bash
# hive-open-issue.sh — create/comment/close an issue via the HIVE, not gh.
#
# Agents call this INSTEAD of `gh issue create` / `gh issue comment`. It writes
# a request file that the hive's issue-request watcher executes with the App
# installation token — server-side, retried with backoff, deduped by exact
# open-issue title. The direct path rode the agent's shell tool: one GHE
# secondary-rate-limit stall, network blip, or mangled multiline command and
# the finding was silently lost (root-caused live 2026-08-21 on a hosted hive:
# sec-check's `gh issue create` timed out mid-flight — repeatedly — and the
# findings survived only as beads). This path makes the agent's job "record
# the request" (a local file write, milliseconds, cannot fail on network); the
# hive owns delivery.
#
# The watcher enforces the SAME per-agent mode gate (CanCreateIssues) + UID
# forge-resistance as the gh wrapper; this shim adds no privilege.
#
# Usage (drop-in for the common gh shapes):
#   hive-open-issue --repo <owner/repo> --title "<t>" [--body "<b>"|--body-file f] [--label a,b] [--parent <n|owner/repo#n>] [--blocked-by <n[,n]>] [--close-on-merge] [--needs-decision] [--no-consolidate <reason>] [--bundle-directive <consolidate|separate|parallel>]
#   hive-open-issue comment --repo <owner/repo> <number|url> --body "<b>" [--needs-decision|--withdraw-decision] [--blocked-by <n[,n]>] [--blocked-on-pr <n|owner/repo#n>] [--not-agent-work <verdict>]
#   hive-open-issue claim   --repo <owner/repo> <number|url>
#   hive-open-issue close   --repo <owner/repo> <number|url> [--state-reason <completed|not_planned>] [--override-reason "..."]
#   hive-open-issue label   --repo <owner/repo> <number|url> [--label a,b] [--remove-label c]
#   hive-open-issue request-review --repo <owner/repo> <number|url> [--reviewer a,b] [--team-reviewer t]
#   hive-open-issue edit-pr --repo <owner/repo> <number|url> [--title "<t>"] [--body "<b>"|--body-file f]
#
# --parent <n> links the new issue as a GitHub sub-issue of issue <n> in the
# same repo (hivecommons/hive#9435), so the parent shows it in a native
# sub-issue list with a completion progress bar. Use it when splitting a
# large issue into child issues; keep the "Part of #<n>" line in the body too
# so the link still reads in plain text. A failed link (parent missing, at
# GitHub's sub-issue cap, …) does not stop the child issue from being created.
#
# --parent <owner/repo#n> (or the parent's issue URL) names a parent in
# ANOTHER repo (hivecommons/hive#18680). File each child in the managed repo
# where its work lives (--repo) and point --parent at the tracker: the
# watcher links it across repos, writes `Part of owner/repo#n` and a
# cross-repo `hive:parent` marker, and counts it in the tracker's progress.
# When --repo is not a repo this hive manages, the child is filed in the
# parent's repo instead (the result's repo_fallback_from says so).
#
# --blocked-by <n[,n]> (repeatable) records each issue <n> in the same repo as
# a GitHub "blocked by" dependency of the new issue (hivecommons/hive#9839).
# Use it when a split has an order: the hive keeps a blocked child out of the
# ready work until its blockers close, and lifts it automatically when they do
# — write the order here, not only in a comment. A blocker that cannot be
# linked is reported in the result and does not stop the create.
# On `comment` it links the existing issue the same way: use it when a park
# only defers to another parked issue's decision ("answer on #511; the same
# choice applies here"), so the owner sees one ask, not two.
#
# --close-on-merge appends the legacy `hive: close-on-merge` marker to the new
# issue's body (hivecommons/hive#10304). Close-on-merge is now the default, so
# the marker is usually redundant; it remains accepted as a bypass when a hive
# has opted back into reporter confirmation. Only meaningful for a create; the
# marker is not added twice if the body already carries it.
#
# --needs-decision parks the new issue on a maintainer decision
# (hivecommons/hive#11215): the watcher applies the hive's configured
# needs-decision label (hard_suppress_labels.needs_decision) itself, so the
# issue gets the "What to reply" notice and stays out of the actionable queue
# until the maintainer answers with /hive approve, /hive decision or /hive
# done. Use it whenever the body asks the maintainer to choose or approve
# before work can start; do not name the label yourself. On `comment` it parks
# the EXISTING issue the same way (hivecommons/hive#12329): use it when your
# diagnosis ends in a step only the owner can take, and say the exact step in
# the body. Either shape tags the text so the notice offers /hive done; the
# owner's /hive done reply records the done decision, and the lane that next
# picks the issue up re-checks the step and closes it once verified.
#
# --withdraw-decision (comment only) takes back a decision park you placed
# yourself, when the question is gone: a fix you or another lane found needs
# no choice, or an open PR already carries the answer and closes the issue.
# The body says why in one or two sentences. The watcher refuses it unless
# the issue is parked on a decision (not `needs-human`) and the newest park
# text is yours; it then lifts the park, removes the "What to reply" notice
# and marks the comment, so the issue leaves the owner's queue without an
# owner reply. Never withdraw a park another lane or a person placed.
#
# --no-consolidate <reason> (issue only) asks the watcher not to fold this
# request into an existing open issue (hivecommons/hive#14360); use it when the
# request is unrelated work that merely shares a file or component with one.
# The reason is required, and the watcher records it in the result.
#
# --bundle-directive <consolidate|separate|parallel> (issue only, requires
# --parent) rules how the family you are decomposing groups at dispatch time
# (hivecommons/hive#22364). The watcher stamps the directive on the ROOT when
# it files this child, so the whole family is one work package - one claim on
# the root, one PR carrying a Fixes keyword per child - from the moment the
# children exist. That is also the default with no flag: a decomposition
# consolidates. Pass separate (or its synonym parallel, for deliberately
# parallel concerns the author asked to keep independent) to stamp the
# separate marker instead, so every child stays its own PR. A root that
# already carries a directive - yours from an earlier child, or a
# maintainer's ruling - is left alone unless your instruction is explicit;
# the last marker on the root wins, so a maintainer can always re-rule.
#
# --ready-branch <branch> (issue only) says the fix is already on that pushed
# branch (hivecommons/hive#24890): the issue is filed without the
# filed-for-help marker, so your own claim to open the PR is admitted, and it
# is never offered to outside contributors (hivecommons/hive#24891).
#
# --blocked-on-pr <n|owner/repo#n> (comment only) parks the issue on open PR
# <n> in the same repo, or on owner/repo#n in another one
# (hivecommons/hive#13093): use it when the code a finding names exists only
# in an unmerged PR, so there is nothing to ship until it lands.
# The watcher prefixes the note with the blocked-on marker, strips any
# @-mentions (the PR's author is not asked to do the hive's work), adds the
# `blocked` label and removes `help wanted`; the hive lifts the label itself
# once the PR merges or closes. Never @-mention the PR author in the note.
#
# --not-agent-work <verdict> (comment only) records a triage verdict that the
# issue is not agent work (hivecommons/hive#18675): `not-a-defect` (a
# configuration condition or expected behaviour), `needs-human` (a person's
# action, access or judgement), or `needs-environment` (real logins, hardware,
# a live meeting). The watcher posts the note once with a marker and parks the
# issue on `needs-human`, so it leaves the Actionable lane and the scanner's
# work list; the same verdict again with no human comment since is dropped
# (already_existed). A person's later comment re-queues the issue.
#
# Every shape accepts --dry-run (-n): validate the arguments, print the exact
# request that WOULD be written, and exit 0 without writing it — nothing is
# created. USE IT TO TEST. A live call (no --dry-run) creates a real GitHub
# issue/comment/label change under the hive's App identity that you cannot
# undo yourself; never "smoke-test" the relay with a made-up repo or a
# placeholder title. --repo is validated BEFORE anything is written: it must
# be a real `owner/name` (letters, digits, `-`, `_`, `.`), must not be a
# documentation placeholder (`owner/repo`, `org/repo`, `OWNER/REPO`,
# `example/…`, `your-org/…`, `<owner>/<repo>` …), and when $HIVE_REPOS is set
# must be one of the repos listed there (your hive's configured repo set).
# Any of these exits 2 with the reason and writes nothing — including under
# --dry-run. Live on 2026-10-22, eleven `owner/repo` smoke-test requests from
# three agents cost the hive three hours of retries against a repository that
# cannot exist. A flag this shim does not understand is REFUSED (exit 2), never
# silently dropped: the original parser swallowed unknown flags, so an agent
# probing its access with `gh issue create --dry-run` filed a real issue with
# the body "placeholder" that its create-only token could not then edit,
# comment on, or close (hivecommons/hive#7400 / #7393). To retract an issue
# you filed by mistake, use `hive-open-issue close --repo <r> <number>`.
#
# "claim" records that this agent is starting work on an issue: the watcher
# applies a `hive/claimed-by-<agent>` LABEL (App bots cannot be GitHub
# assignees, so a label is the visible, auditable ownership signal) and audits
# it as agent_issue_claimed. No body/title needed.
#
# "label" adds and/or removes plain labels on an existing issue or PR through
# the audited write surface (hivecommons/hive#9587) instead of a direct
# `gh issue edit --add-label`. It refuses hive-controlled labels in both
# directions — the merge-queue label, hold labels, the `hive/` namespace and
# the human-decision labels — because those are inputs to hive automation or
# records of a person's verdict, not descriptions of the item. Use
# `hive-open-issue claim` for ownership.
#
# "request-review" asks users (--reviewer) and/or teams (--team-reviewer) to
# review an existing PR through the audited write surface
# (hivecommons/hive#9587) instead of a direct `gh pr edit --add-reviewer`.
# The watcher audits it as agent_review_requested.
#
# "edit-pr" replaces the title (--title) and/or body (--body/--body-file) of a
# PR through the audited write surface (hivecommons/hive#19399) instead of a
# direct `gh pr edit --title/--body`. Use it to keep a hive PR's description
# true after a follow-up commit changes what the PR does, whichever lane
# opened it. The watcher edits only PRs one of this hive's accounts opened,
# never a human's or a merged one, and audits it as agent_pr_edited. The body
# replaces the whole description: start from the current one
# (`gh pr view <n> --json body -q .body`) and change only the stale parts.
#
# "close" routes manual issue closes through the same opt-in
# reporter-confirmation gate as merge closes. Human-filed bug-family issues
# close by default; issues carrying `hive: needs-confirmation` (or hives with
# reporter_confirmation enabled) stay open unless they carry the
# reporter-confirmed marker or the request includes an explicit
# --override-reason for legitimate duplicate/not-a-bug/reporter-requested closes.
#
# On success it prints the request path and returns 0. The issue/comment/close is
# fulfilled asynchronously (within one ~10s watcher tick); poll the .result.json
# next to the request for the number/URL.

set -euo pipefail

REQ_DIR="/var/run/hive-metrics/issue-requests"
# Inside a sandbox (Podman or a Kubernetes Job) the pod-local relay dir is not
# reachable. Hive sets HIVE_SANDBOX_REQUEST_DIR to the kick's request spool and
# HIVE_SANDBOX_SPOOL_KEY to a per-run key (hivecommons/hive#18573); the request
# is then written there as {"kind": "issue", "request": "<request JSON>",
# "mac": "<hex HMAC-SHA256(key, "issue\n" + request JSON)>"}. The relay runs it
# through the same issue handler and gates, attributed to the kick's own agent
# whatever "agent" says. The older HIVE_REVIEW_* names are accepted too.
SPOOL_DIR="${HIVE_SANDBOX_REQUEST_DIR:-${HIVE_REVIEW_REQUEST_DIR:-}}"
SPOOL_KEY="${HIVE_SANDBOX_SPOOL_KEY:-${HIVE_REVIEW_SPOOL_KEY:-}}"
if [ -n "$SPOOL_DIR" ] && [ -n "$SPOOL_KEY" ]; then
  REQ_DIR="$SPOOL_DIR"
  export HIVE_OPEN_ISSUE_SPOOL_KEY="$SPOOL_KEY"
fi

KIND="issue"
case "${1:-}" in
  comment) KIND="comment"; shift;;
  claim) KIND="claim"; shift;;
  close) KIND="close"; shift;;
  label) KIND="label"; shift;;
  request-review|request_review) KIND="request_review"; shift;;
  edit-pr|edit_pr) KIND="edit_pr"; shift;;
esac

REPO=""; TITLE=""; BODY=""; BODY_FILE=""; NUMBER=""
OVERRIDE_REASON=""; STATE_REASON=""
PARENT=""
BLOCKED_BY=()
CLOSE_ON_MERGE=0
NEEDS_DECISION=0
WITHDRAW_DECISION=0
STEP_KIND=""; RELEASE_TAG=""; RELEASE_TARGET=""; STEP_REQUESTED=0
BLOCKED_ON_PR=""
BLOCKED_ON_PR_REPO=""
NOT_AGENT_WORK=""
READY_BRANCH=""
NO_CONSOLIDATE=""
NO_CONSOLIDATE_SET=0
BUNDLE_DIRECTIVE=""
DRY_RUN=0
LABELS=()
REMOVE_LABELS=()
REVIEWERS=()
TEAM_REVIEWERS=()
SUPPORTED_FLAGS="--repo/-R, --title/-t, --body/-b, --body-file/-F, --label/-l, --remove-label, --reviewer, --team-reviewer, --number, --parent, --blocked-by, --close-on-merge, --needs-decision, --withdraw-decision, --no-consolidate, --blocked-on-pr, --not-agent-work, --ready-branch, --bundle-directive, --step-kind, --release-tag, --release-target, --override-reason, --state-reason, --dry-run/-n (plus the ignored gh flags --assignee/-a, --milestone/-m, --project/-p, --template/-T, --web/-w, --editor/-e)"
while [ $# -gt 0 ]; do
  case "$1" in
    --repo|-R) REPO="$2"; shift 2;;
    --title|-t) TITLE="$2"; shift 2;;
    --body|-b) BODY="$2"; shift 2;;
    --body-file|-F) BODY_FILE="$2"; shift 2;;
    --label|-l|--add-label) LABELS+=("$2"); shift 2;;
    --remove-label) REMOVE_LABELS+=("$2"); shift 2;;
    --reviewer|--add-reviewer) REVIEWERS+=("$2"); shift 2;;
    --team-reviewer) TEAM_REVIEWERS+=("$2"); shift 2;;
    --number) NUMBER="$2"; shift 2;;
    --parent) PARENT="$2"; shift 2;;
    --blocked-by) BLOCKED_BY+=("$2"); shift 2;;
    --override-reason) OVERRIDE_REASON="$2"; shift 2;;
    --repo=*) REPO="${1#*=}"; shift;;
    --title=*) TITLE="${1#*=}"; shift;;
    --body=*) BODY="${1#*=}"; shift;;
    --body-file=*) BODY_FILE="${1#*=}"; shift;;
    --label=*|--add-label=*) LABELS+=("${1#*=}"); shift;;
    --remove-label=*) REMOVE_LABELS+=("${1#*=}"); shift;;
    --reviewer=*|--add-reviewer=*) REVIEWERS+=("${1#*=}"); shift;;
    --team-reviewer=*) TEAM_REVIEWERS+=("${1#*=}"); shift;;
    --number=*) NUMBER="${1#*=}"; shift;;
    --parent=*) PARENT="${1#*=}"; shift;;
    --blocked-by=*) BLOCKED_BY+=("${1#*=}"); shift;;
    --override-reason=*) OVERRIDE_REASON="${1#*=}"; shift;;
    --state-reason|--state-reason=*)
      if [ "$KIND" != "close" ]; then
        echo "hive-open-issue: --state-reason only applies to close; nothing was written." >&2
        exit 2
      fi
      if [ "$1" = "--state-reason" ]; then
        shift
        STATE_REASON="${1:-}"
      else
        STATE_REASON="${1#*=}"
      fi
      case "$STATE_REASON" in
        completed|not_planned) ;;
        *)
          echo "hive-open-issue: --state-reason requires completed or not_planned; nothing was written." >&2
          exit 2;;
      esac
      shift;;
    --close-on-merge) CLOSE_ON_MERGE=1; shift;;
    --needs-decision) NEEDS_DECISION=1; shift;;
    --withdraw-decision) WITHDRAW_DECISION=1; shift;;
    --step-kind|--release-tag|--release-target)
      STEP_REQUESTED=1
      if [ $# -lt 2 ] || [ -z "$2" ] || [[ "$2" == --* ]]; then
        echo "hive-open-issue: $1 requires a value; nothing was written." >&2
        exit 2
      fi
      case "$1" in
        --step-kind) STEP_KIND="$2";;
        --release-tag) RELEASE_TAG="$2";;
        --release-target) RELEASE_TARGET="$2";;
      esac
      shift 2;;
    --step-kind=*) STEP_KIND="${1#*=}"; STEP_REQUESTED=1; shift;;
    --release-tag=*) RELEASE_TAG="${1#*=}"; STEP_REQUESTED=1; shift;;
    --release-target=*) RELEASE_TARGET="${1#*=}"; STEP_REQUESTED=1; shift;;
    --no-consolidate) NO_CONSOLIDATE_SET=1; NO_CONSOLIDATE="${2:-}"; shift $(( $# > 1 ? 2 : 1 ));;
    --no-consolidate=*) NO_CONSOLIDATE_SET=1; NO_CONSOLIDATE="${1#*=}"; shift;;
    --bundle-directive) BUNDLE_DIRECTIVE="$2"; shift 2;;
    --bundle-directive=*) BUNDLE_DIRECTIVE="${1#*=}"; shift;;
    --blocked-on-pr) BLOCKED_ON_PR="$2"; shift 2;;
    --blocked-on-pr=*) BLOCKED_ON_PR="${1#*=}"; shift;;
    --ready-branch) READY_BRANCH="$2"; shift 2;;
    --ready-branch=*) READY_BRANCH="${1#*=}"; shift;;
    --not-agent-work) NOT_AGENT_WORK="$2"; shift 2;;
    --not-agent-work=*) NOT_AGENT_WORK="${1#*=}"; shift;;
    --dry-run|-n) DRY_RUN=1; shift;;
    # Tolerate gh flags we don't need; skip a following value only for flags
    # that take one, so a bare flag can't swallow the next real argument.
    # These are the only flags that are accepted and IGNORED: an App bot
    # cannot be an assignee, and web/editor/template are interactive gh
    # affordances with no server-side meaning.
    --assignee|-a|--milestone|-m|--project|-p|--template|-T) shift 2;;
    --assignee=*|--milestone=*|--project=*|--template=*) shift;;
    --web|-w|--editor|-e) shift;;
    -*)
      # Anything else that looks like a flag is refused, not swallowed. A
      # flag whose whole purpose may be to PREVENT a write (--dry-run before
      # this shim knew it; gh's --edit-last, --create-if-none, --recover …)
      # must never be ignored on the way to a write the agent cannot undo
      # (hivecommons/hive#7400).
      echo "hive-open-issue: unsupported flag: $1 (supported: $SUPPORTED_FLAGS). Unknown gh flags are refused rather than silently dropped; nothing was created." >&2
      exit 2;;
    *)
      # A bare positional for a comment/claim is the issue/PR number or URL.
      if { [ "$KIND" = "comment" ] || [ "$KIND" = "claim" ] || [ "$KIND" = "close" ] || [ "$KIND" = "label" ] || [ "$KIND" = "request_review" ] || [ "$KIND" = "edit_pr" ]; } && [ -z "$NUMBER" ]; then
        case "$1" in
          http://*|https://*) NUMBER="$(printf '%s' "$1" | sed -n 's#.*/\(issues\|pull\)/\([0-9][0-9]*\).*#\2#p')";;
          [0-9]*) NUMBER="$1";;
        esac
      fi
      shift;;
  esac
done

if [ -n "$BODY_FILE" ]; then
  if [ "$BODY_FILE" = "-" ]; then
    BODY="$(cat)"
  elif [ -f "$BODY_FILE" ]; then
    BODY="$(cat "$BODY_FILE")"
  else
    echo "hive-open-issue: body file not found: $BODY_FILE" >&2
    exit 2
  fi
fi

if [ "$CLOSE_ON_MERGE" -eq 1 ] && [ "$KIND" != "issue" ]; then
  echo "hive-open-issue: --close-on-merge only applies when creating an issue; nothing was written." >&2
  exit 2
fi

if [ "$NEEDS_DECISION" -eq 1 ] && [ "$KIND" != "issue" ] && [ "$KIND" != "comment" ]; then
  echo "hive-open-issue: --needs-decision only applies when creating an issue or commenting on one; nothing was written." >&2
  exit 2
fi

if [ "$WITHDRAW_DECISION" -eq 1 ] && [ "$KIND" != "comment" ]; then
  echo "hive-open-issue: --withdraw-decision only applies to a comment; nothing was written." >&2
  exit 2
fi
if [ "$WITHDRAW_DECISION" -eq 1 ] && [ "$NEEDS_DECISION" -eq 1 ]; then
  echo "hive-open-issue: --withdraw-decision and --needs-decision cannot be combined; nothing was written." >&2
  exit 2
fi

if [ "$NO_CONSOLIDATE_SET" -eq 1 ] && [ "$KIND" != "issue" ]; then
  echo "hive-open-issue: --no-consolidate only applies when creating an issue; nothing was written." >&2
  exit 2
fi
if [ "$NO_CONSOLIDATE_SET" -eq 1 ] && [ -z "${NO_CONSOLIDATE//[[:space:]]/}" ]; then
  echo "hive-open-issue: --no-consolidate needs a non-empty reason; nothing was written." >&2
  exit 2
fi

if [ -n "${BUNDLE_DIRECTIVE:-}" ]; then
  if [ "$KIND" != "issue" ]; then
    echo "hive-open-issue: --bundle-directive only applies when creating an issue; nothing was written." >&2
    exit 2
  fi
  if [ -z "${PARENT:-}" ] || [ "$PARENT" = "0" ]; then
    echo "hive-open-issue: --bundle-directive rules a decomposition family, so it requires --parent; nothing was written." >&2
    exit 2
  fi
  BUNDLE_DIRECTIVE="$(printf '%s' "$BUNDLE_DIRECTIVE" | tr '[:upper:]' '[:lower:]')"
  if ! [[ "$BUNDLE_DIRECTIVE" =~ ^(consolidate|separate|parallel)$ ]]; then
    echo "hive-open-issue: --bundle-directive needs consolidate, separate or parallel (parallel is accepted as separate); nothing was written." >&2
    exit 2
  fi
fi

if [ -n "${READY_BRANCH:-}" ] && [ "$KIND" != "issue" ]; then
  echo "hive-open-issue: --ready-branch only applies to a new issue; nothing was written." >&2
  exit 2
fi
if [ -n "${READY_BRANCH:-}" ] && ! [[ "$READY_BRANCH" =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]]; then
  echo "hive-open-issue: --ready-branch needs a branch name; nothing was written." >&2
  exit 2
fi
if [ -n "${BLOCKED_ON_PR:-}" ] && [ "$KIND" != "comment" ]; then
  echo "hive-open-issue: --blocked-on-pr only applies to a comment; nothing was written." >&2
  exit 2
fi
# owner/repo#n names a PR in another repository: split it into the number
# and the repo the watcher reads it from.
if [ -n "${BLOCKED_ON_PR:-}" ] && [[ "$BLOCKED_ON_PR" =~ ^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([0-9]+)$ ]]; then
  BLOCKED_ON_PR_REPO="${BASH_REMATCH[1]}"
  BLOCKED_ON_PR="${BASH_REMATCH[2]}"
fi
if [ -n "${NOT_AGENT_WORK:-}" ] && [ "$KIND" != "comment" ]; then
  echo "hive-open-issue: --not-agent-work only applies to a comment; nothing was written." >&2
  exit 2
fi
if [ -n "${NOT_AGENT_WORK:-}" ] && ! [[ "$NOT_AGENT_WORK" =~ ^(not-a-defect|needs-human|needs-environment)$ ]]; then
  echo "hive-open-issue: --not-agent-work needs one of not-a-defect, needs-human, needs-environment; nothing was written." >&2
  exit 2
fi
if [ -n "${BLOCKED_ON_PR:-}" ] && ! [[ "$BLOCKED_ON_PR" =~ ^[0-9]+$ && "$BLOCKED_ON_PR" -gt 0 ]]; then
  echo "hive-open-issue: --blocked-on-pr needs a positive PR number or owner/repo#n; nothing was written." >&2
  exit 2
fi

if [ "$KIND" = "issue" ]; then
  # --body stays required (matching the original shim contract pinned by
  # bin/test_hive_open_issue.sh): an issue with an empty body is always an
  # agent bug, and catching it here beats a watcher-side .bad quarantine.
  if [ -z "$REPO" ] || [ -z "$TITLE" ] || [ -z "$BODY" ]; then
    echo "hive-open-issue: --repo, --title, and --body are required" >&2
    exit 2
  fi
  if [ "$CLOSE_ON_MERGE" -eq 1 ] && ! printf '%s' "$BODY" | grep -qi 'hive: close-on-merge'; then
    BODY="$BODY"$'\n\n''hive: close-on-merge'
  fi
elif [ "$KIND" = "label" ]; then
  # A label request needs the item AND at least one label to change; the
  # watcher would otherwise quarantine it as malformed.
  if [ -z "$REPO" ] || [ -z "$NUMBER" ]; then
    echo "hive-open-issue: label requires --repo and a number (or URL)" >&2
    exit 2
  fi
  if [ ${#LABELS[@]} -eq 0 ] && [ ${#REMOVE_LABELS[@]} -eq 0 ]; then
    echo "hive-open-issue: label requires at least one --label or --remove-label" >&2
    exit 2
  fi
elif [ "$KIND" = "request_review" ]; then
  if [ -z "$REPO" ] || [ -z "$NUMBER" ]; then
    echo "hive-open-issue: request-review requires --repo and a PR number (or URL)" >&2
    exit 2
  fi
  if [ ${#REVIEWERS[@]} -eq 0 ] && [ ${#TEAM_REVIEWERS[@]} -eq 0 ]; then
    echo "hive-open-issue: request-review requires at least one --reviewer or --team-reviewer" >&2
    exit 2
  fi
elif [ "$KIND" = "edit_pr" ]; then
  # An edit needs the PR and something to write; an empty body cannot be
  # written through the relay (the watcher would quarantine it).
  if [ -z "$REPO" ] || [ -z "$NUMBER" ]; then
    echo "hive-open-issue: edit-pr requires --repo and a PR number (or URL)" >&2
    exit 2
  fi
  if [ -z "${TITLE//[[:space:]]/}" ] && [ -z "${BODY//[[:space:]]/}" ]; then
    echo "hive-open-issue: edit-pr requires a non-empty --title or --body/--body-file; nothing was written." >&2
    exit 2
  fi
elif [ "$KIND" = "claim" ] || [ "$KIND" = "close" ]; then
  # A claim/close just needs the issue to point at — no body/title.
  if [ -z "$REPO" ] || [ -z "$NUMBER" ]; then
    echo "hive-open-issue: $KIND requires --repo and a number (or URL)" >&2
    exit 2
  fi
else
  if [ -z "$REPO" ] || [ -z "$NUMBER" ] || [ -z "$BODY" ]; then
    echo "hive-open-issue: comment requires --repo, a number (or URL), and --body" >&2
    exit 2
  fi
fi

# --repo gate (hivecommons/hive, live 2026-10-22). Mirrors the watcher's
# validateIssueRequestRepo in src/pkg/github/issue_request_errors.go — keep
# the placeholder lists in step. Every refusal writes nothing and exits 2, so
# a probe with a made-up repo cannot leave a request the hive will retry.
if ! [[ "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then
  echo "hive-open-issue: --repo must be owner/name (letters, digits, '-', '_', '.'), got '$REPO'; nothing was written. Name a real repo from \$HIVE_REPOS (${HIVE_REPOS:-unset})." >&2
  exit 2
fi
REPO_OWNER_LC="$(printf '%s' "${REPO%%/*}" | tr '[:upper:]' '[:lower:]')"
REPO_NAME_LC="$(printf '%s' "${REPO#*/}" | tr '[:upper:]' '[:lower:]')"
REPO_IS_PLACEHOLDER=0
case "$REPO_OWNER_LC" in
  owner|org|organization|orgname|org-name|example|example-org|exampleorg|your-org|yourorg|your_org|your-organization|my-org|myorg|my_org|acme|user|username|placeholder) REPO_IS_PLACEHOLDER=1;;
esac
case "$REPO_NAME_LC" in
  repo|repository|reponame|repo-name|your-repo|yourrepo|your_repo|your-repository|my-repo|myrepo|my_repo|example-repo|placeholder) REPO_IS_PLACEHOLDER=1;;
esac
REPO_IN_SCOPE=0
if [ -n "${HIVE_REPOS:-}" ]; then
  REPO_LC="$REPO_OWNER_LC/$REPO_NAME_LC"
  IFS=',' read -r -a HIVE_REPO_LIST <<< "${HIVE_REPOS},${HIVE_REPO:-}"
  for candidate in "${HIVE_REPO_LIST[@]}"; do
    candidate="$(printf '%s' "$candidate" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
    [ -n "$candidate" ] || continue
    if [ "$candidate" = "$REPO_LC" ]; then REPO_IN_SCOPE=1; break; fi
  done
fi
# A placeholder is refused unless the hive has literally configured that
# name as one of its repos (then it is real, whatever it is called).
if [ "$REPO_IS_PLACEHOLDER" -eq 1 ] && [ "$REPO_IN_SCOPE" -eq 0 ]; then
  echo "hive-open-issue: --repo '$REPO' is a documentation placeholder, not a repository; nothing was written. Name a real repo from \$HIVE_REPOS (${HIVE_REPOS:-unset}). To test this tool safely use --dry-run; a live call creates a real GitHub object." >&2
  exit 2
fi
if [ -n "${HIVE_REPOS:-}" ] && [ "$REPO_IN_SCOPE" -eq 0 ]; then
  echo "hive-open-issue: --repo '$REPO' is not in this hive's configured repo set (\$HIVE_REPOS=$HIVE_REPOS); nothing was written." >&2
  exit 2
fi

AGENT="${HIVE_AGENT:-agent}"
UID_NOW="$(id -u 2>/dev/null || echo 0)"
UID_MAP="/var/run/hive/uid-map.json"
if [ "$UID_NOW" -ge 2001 ] && [ -f "$UID_MAP" ] && command -v python3 >/dev/null 2>&1; then
  MAPPED="$(python3 -c "
import json
try:
    m=json.load(open('$UID_MAP')).get('agents',{})
    for n,u in m.items():
        if u==$UID_NOW: print(n); break
except Exception: pass
" 2>/dev/null || true)"
  [ -n "$MAPPED" ] && AGENT="$MAPPED"
fi

REQ_FILE="$REQ_DIR/${AGENT}-$(date +%s%N).json"
TEMP_FILE="${REQ_FILE}.tmp"

if ! command -v python3 >/dev/null 2>&1; then
  echo "hive-open-issue: python3 is required to encode the issue request safely" >&2
  exit 1
fi

if [ "$DRY_RUN" -eq 0 ]; then
  mkdir -p "$REQ_DIR" 2>/dev/null || true
fi

LABELS_JSON="$(printf '%s\n' "${LABELS[@]:-}" | python3 -c 'import json,sys; print(json.dumps([x.rstrip("\n") for x in sys.stdin if x.rstrip("\n")]))')"
REMOVE_LABELS_JSON="$(printf '%s\n' "${REMOVE_LABELS[@]:-}" | python3 -c 'import json,sys; print(json.dumps([x.rstrip("\n") for x in sys.stdin if x.rstrip("\n")]))')"
REVIEWERS_JSON="$(printf '%s\n' "${REVIEWERS[@]:-}" | python3 -c 'import json,sys; print(json.dumps([x.rstrip("\n") for x in sys.stdin if x.rstrip("\n")]))')"
TEAM_REVIEWERS_JSON="$(printf '%s\n' "${TEAM_REVIEWERS[@]:-}" | python3 -c 'import json,sys; print(json.dumps([x.rstrip("\n") for x in sys.stdin if x.rstrip("\n")]))')"
BLOCKED_BY_JSON="$(printf '%s\n' "${BLOCKED_BY[@]:-}" | python3 -c 'import json,sys; print(json.dumps([x.rstrip("\n") for x in sys.stdin if x.rstrip("\n")]))')"
python3 - "$TEMP_FILE" "$REQ_FILE" "$KIND" "$REPO" "$TITLE" "${OVERRIDE_REASON:-$BODY}" "$AGENT" "$LABELS_JSON" "${NUMBER:-0}" "$DRY_RUN" "${PARENT:-0}" "$REMOVE_LABELS_JSON" "$REVIEWERS_JSON" "$TEAM_REVIEWERS_JSON" "$BLOCKED_BY_JSON" "$NEEDS_DECISION" "${BLOCKED_ON_PR:-0}" "$STEP_KIND" "$RELEASE_TAG" "$RELEASE_TARGET" "$STEP_REQUESTED" "$NO_CONSOLIDATE" "$WITHDRAW_DECISION" "$BLOCKED_ON_PR_REPO" "${NOT_AGENT_WORK:-}" "${BUNDLE_DIRECTIVE:-}" "$STATE_REASON" "${READY_BRANCH:-}" <<'PY'
import json, os, re, sys
temporary, path, kind, repo, title, body, agent, labels, number, dry_run, parent, remove_labels, reviewers, team_reviewers, blocked_by, needs_decision, blocked_on_pr = sys.argv[1:18]
no_consolidate = sys.argv[22]
withdraw_decision = sys.argv[23]
blocked_on_pr_repo = sys.argv[24].strip()
not_agent_work = sys.argv[25]
bundle_directive = sys.argv[26]
state_reason = sys.argv[27]
ready_branch = sys.argv[28].strip()
labels = [part.strip() for value in json.loads(labels)
          for part in value.split(",") if part.strip()]
remove_labels = [part.strip() for value in json.loads(remove_labels)
                 for part in value.split(",") if part.strip()]
reviewers = [part.strip() for value in json.loads(reviewers)
             for part in value.split(",") if part.strip()]
team_reviewers = [part.strip() for value in json.loads(team_reviewers)
                  for part in value.split(",") if part.strip()]
req = {"kind": kind, "repo": repo, "agent": agent}


def parse_blockers():
    # --blocked-by accepts "12", "#12", "12,13" and repeated flags.
    blockers = []
    for value in json.loads(blocked_by):
        for part in value.split(","):
            part = part.strip().lstrip("#")
            if not part:
                continue
            if not part.isdigit():
                sys.stderr.write("hive-open-issue: --blocked-by expects issue numbers, got %r; nothing was written.\n" % part)
                sys.exit(2)
            n = int(part)
            if n > 0 and n not in blockers:
                blockers.append(n)
    return blockers


step_kind, release_tag, release_target = sys.argv[18:21]
if sys.argv[21] == "1":
    error = ""
    if needs_decision != "1" or kind not in ("issue", "comment"):
        error = "release step metadata requires --needs-decision on an issue or comment"
    elif step_kind != "release":
        error = "--step-kind must be release"
    elif not re.fullmatch(r"[0-9a-f]{40}", release_target):
        error = "--release-target must be a full lowercase 40-character commit SHA"
    elif (not release_tag or release_tag == "@" or release_tag.startswith("/") or release_tag.endswith("/")
          or any(x in release_tag for x in ("..", "@{", "//"))
          or any(ord(c) <= 32 or ord(c) >= 127 or c in '~^:?*[\\<>`' for c in release_tag)
          or any(p.startswith(".") or p.endswith((".", ".lock")) for p in release_tag.split("/"))):
        error = "--release-tag must be a valid release tag"
    elif re.search(r"<!-- hive:owner-step(?: [^>]*)? -->", body):
        error = "supply the owner step via flags, not also as a body marker"
    if error:
        sys.stderr.write("hive-open-issue: " + error + "; nothing was written.\n")
        sys.exit(2)
    req["owner_step"] = {"kind": step_kind, "tag": release_tag, "target": release_target}
if kind == "comment":
    req["number"] = int(number)
    req["body"] = body
    # --needs-decision on a comment parks the existing issue: the watcher adds
    # the configured needs-decision label before posting (hivecommons/hive#12329).
    if needs_decision == "1":
        req["needs_decision"] = True
    # --blocked-by on a comment links the existing issue: a park that only
    # defers to another issue's decision waits on that one instead of
    # counting as a second owner ask.
    blockers = parse_blockers()
    if blockers:
        req["blocked_by"] = blockers
    # --withdraw-decision takes back the caller's own decision park.
    if withdraw_decision == "1":
        req["withdraw_decision"] = True
elif kind == "claim":
    # The watcher applies the hive/claimed-by-<agent> label; number is all it
    # needs. No body/title/labels.
    req["number"] = int(number)
elif kind == "label":
    # Add and/or remove plain labels. The watcher refuses hive-controlled
    # labels in both directions (hivecommons/hive#9587).
    req["number"] = int(number)
    if labels:
        req["labels"] = labels
    if remove_labels:
        req["remove_labels"] = remove_labels
elif kind == "request_review":
    # Ask users and/or teams to review a PR (hivecommons/hive#9587).
    req["number"] = int(number)
    if reviewers:
        req["reviewers"] = reviewers
    if team_reviewers:
        req["team_reviewers"] = team_reviewers
elif kind == "edit_pr":
    # Replace a hive-authored PR's title and/or body (hivecommons/hive#19399).
    # An omitted field is left as it is on GitHub.
    req["number"] = int(number)
    if title.strip():
        req["title"] = title
    if body.strip():
        req["body"] = body
elif kind == "close":
    req["number"] = int(number)
    if body:
        req["override_reason"] = body
    if state_reason:
        req["state_reason"] = state_reason
else:
    req["title"] = title
    req["body"] = body
    # Always present (even empty) — the original shim contract, pinned by
    # bin/test_hive_open_issue.sh; the watcher accepts both shapes.
    req["labels"] = labels
    # --parent: link the new issue as a GitHub sub-issue of this number
    # (hivecommons/hive#9435). Only meaningful for a create.
    # (hivecommons/hive#18680) Also accepts "owner/repo#N" or an issue URL
    # for a parent in another repo.
    parent = parent.strip()
    parent_repo = ""
    m = re.match(r'^(?:https?://github\.com/)?([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)(?:#|/issues/)(\d+)/?$', parent)
    if m:
        parent_repo = m.group(1) + "/" + m.group(2)
        parent = m.group(3)
    parent = parent.lstrip("#")
    if not parent.isdigit():
        sys.exit("hive-open-issue: --parent must be N, #N, owner/repo#N or an issue URL")
    if int(parent) > 0:
        req["parent"] = int(parent)
        if parent_repo and parent_repo.lower() != repo.strip().lower():
            req["parent_repo"] = parent_repo
    # --blocked-by: record GitHub "blocked by" dependencies on the new issue
    # (hivecommons/hive#9839).
    blockers = parse_blockers()
    if blockers:
        req["blocked_by"] = blockers
    # --needs-decision: the watcher applies the configured needs-decision
    # label itself (hivecommons/hive#11215).
    if needs_decision == "1":
        req["needs_decision"] = True
    # --no-consolidate: the watcher skips open-issue consolidation and records
    # the reason (hivecommons/hive#14360).
    if no_consolidate.strip():
        req["no_consolidate_reason"] = no_consolidate.strip()
    # --bundle-directive: the watcher stamps this grouping instruction on the
    # root when it files this child (hivecommons/hive#22364). parallel is the
    # author-facing synonym for separate; the shim already lowercased and
    # validated the value.
    if bundle_directive.strip():
        req["bundle_directive"] = bundle_directive.strip()
if kind == "comment" and int(blocked_on_pr) > 0:
    # --blocked-on-pr: the watcher adds the marker and the `blocked` label
    # itself (hivecommons/hive#13093).
    req["blocked_on_pr"] = int(blocked_on_pr)
    if blocked_on_pr_repo:
        # owner/repo#n: the PR lives in another repository.
        req["blocked_on_pr_repo"] = blocked_on_pr_repo
if kind == "issue" and ready_branch:
    # --ready-branch: the fix is already on this pushed branch, so the
    # watcher files without the filed-for-help marker and stamps the
    # ready-branch marker (hivecommons/hive#24890, #24891).
    req["ready_branch"] = ready_branch
if kind == "comment" and not_agent_work:
    # --not-agent-work: the watcher adds the marker and parks the issue on
    # needs-human itself (hivecommons/hive#18675).
    req["not_agent_work"] = not_agent_work
if dry_run == "1":
    if kind == "issue":
        # Mirror the relay's report check using this process's settings; the
        # relay remains authoritative if its environment differs.
        subject = title.strip()
        tag = re.match(r"^\[([^\]\n]+)\]\s*", subject)
        if tag and re.fullmatch(r"[a-z0-9][a-z0-9_.-]*", tag.group(1).strip()):
            subject = subject[tag.end():].strip()
        def minimum(name, default):
            value = os.environ.get(name, "")
            if not re.fullmatch(r"[+-]?[0-9]+", value):
                return default
            n = int(value)
            return n if 0 < n <= sys.maxsize else default
        title_min = minimum("HIVE_ISSUE_MIN_TITLE_LENGTH", 8)
        body_min = minimum("HIVE_ISSUE_MIN_BODY_LENGTH", 20)
        if subject.lower() in ("x", "test", "foo"):
            sys.exit("hive-open-issue: issue title is a placeholder; say what is wrong in a sentence")
        if len(subject) < title_min:
            sys.exit("hive-open-issue: issue title must contain at least %d characters; say what is wrong in a sentence" % title_min)
        if len(body.strip()) < body_min:
            sys.exit("hive-open-issue: issue body must contain at least %d characters; describe the problem and its evidence" % body_min)
    # Honour --dry-run: show exactly what would be queued, write nothing.
    print("hive-open-issue: DRY RUN — no request written, nothing will be created. Would write %s:" % path)
    print(json.dumps(req, indent=2))
    sys.exit(0)
data = json.dumps(req)
# Sandbox spool: sign for this run. Read from the environment, never argv:
# argv is visible to every user.
key = os.environ.get("HIVE_OPEN_ISSUE_SPOOL_KEY", "")
if key:
    import hashlib, hmac
    mac = hmac.new(key.encode(), ("issue\n" + data).encode(), hashlib.sha256).hexdigest()
    data = json.dumps({"kind": "issue", "request": data, "mac": mac})
with open(temporary, "w") as fh:
    fh.write(data)
os.replace(temporary, path)
PY

if [ "$DRY_RUN" -eq 1 ]; then
  exit 0
fi

if [ "$KIND" = "comment" ]; then
  echo "hive-open-issue: requested comment on $REPO#$NUMBER as the App bot"
  if [ "$NEEDS_DECISION" -eq 1 ]; then
    echo "hive-open-issue: will park $REPO#$NUMBER on a maintainer decision (needs-decision label)"
  fi
  if [ "$WITHDRAW_DECISION" -eq 1 ]; then
    echo "hive-open-issue: will withdraw your decision park on $REPO#$NUMBER (refused if the park is not yours)"
  fi
  if [ -n "${BLOCKED_ON_PR:-}" ]; then
    echo "hive-open-issue: will park the issue on ${BLOCKED_ON_PR_REPO:-$REPO}#$BLOCKED_ON_PR (blocked label; help wanted removed; no one is @-mentioned)"
  fi
  if [ -n "${NOT_AGENT_WORK:-}" ]; then
    echo "hive-open-issue: will record the $NOT_AGENT_WORK verdict and park the issue on needs-human (an identical repeat is dropped)"
  fi
elif [ "$KIND" = "claim" ]; then
  echo "hive-open-issue: requested claim of $REPO#$NUMBER (hive/claimed-by-$AGENT label; a correlated child is claimed as its work bundle on the root: read redirected_from, bundle_children and bundle_note in the result)"
elif [ "$KIND" = "close" ]; then
  echo "hive-open-issue: requested close of $REPO#$NUMBER as the App bot"
elif [ "$KIND" = "label" ]; then
  echo "hive-open-issue: requested label change on $REPO#$NUMBER as the App bot"
elif [ "$KIND" = "request_review" ]; then
  echo "hive-open-issue: requested reviewers on $REPO#$NUMBER as the App bot"
elif [ "$KIND" = "edit_pr" ]; then
  echo "hive-open-issue: requested title/body edit of $REPO#$NUMBER as the App bot (refused unless one of this hive's accounts opened the PR)"
else
  echo "hive-open-issue: requested issue on $REPO as the App bot: $TITLE"
  if [ -n "$PARENT" ] && [ "$PARENT" != "0" ]; then
    case "$PARENT" in
      */*) echo "hive-open-issue: will link as a GitHub sub-issue of $PARENT" ;;
      *) echo "hive-open-issue: will link as a GitHub sub-issue of $REPO#${PARENT#\#}" ;;
    esac
  fi
  if [ "$NEEDS_DECISION" -eq 1 ]; then
    echo "hive-open-issue: will park the issue on a maintainer decision (needs-decision label)"
  fi
  if [ "$NO_CONSOLIDATE_SET" -eq 1 ]; then
    echo "hive-open-issue: will not consolidate into an existing issue: $NO_CONSOLIDATE"
  fi
  if [ -n "${BUNDLE_DIRECTIVE:-}" ]; then
    echo "hive-open-issue: will stamp the $BUNDLE_DIRECTIVE bundle directive on the root (parallel is accepted as separate)"
  fi
fi
echo "hive-open-issue: request $REQ_FILE (Hive validates and fulfills it within one watcher tick; result appears at ${REQ_FILE%.json}.result.json)"
