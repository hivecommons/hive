#!/usr/bin/env bash
# check-squash-signoff-attribution.sh — reject a PR whose commits carry a
# Signed-off-by that names someone OTHER than the commit author, because the
# squash merge turns that into a permanent mismatched-signoff.
#
# WHY THIS EXISTS (#6798, generalised in #6971)
#
# GitHub's squash merge writes a NEW commit whose author is the pull request's
# author while carrying the branch commit's message — and therefore its
# Signed-off-by trailer. If that trailer names anyone other than the person the
# squash will be attributed to, the commit that lands on the protected branch
# is a mismatched-signoff on history that can no longer be rewritten.
#
# There are two shapes of this, and this gate must catch BOTH:
#
#   1. Signed off as a BOT (#6798, d8f376e8). Branch commit f222e73e was
#      authored AND signed off by Copilot — internally consistent, and skipped
#      by the post-merge monitor's DCO_SKIP_BOT_AUTHORS — but the squash of
#      #6796 produced `author=Andy Anderson <andy@clubanderson.com>
#      signed-off-by=223556219+copilot@users.noreply.github.com`.
#
#   2. Signed off as a DIFFERENT HUMAN (#6971, 01bd2469). The branch commit was
#      authored by Andy Anderson <andy@clubanderson.com> but signed off as
#      danathar@users.noreply.github.com — another person's GitHub noreply, not
#      a bot. The old rule only looked for bot identities, so this sailed
#      through and became a permanent mismatched-signoff on v5.
#
# The post-merge monitor already reasoned about shape 2 (its self-tests cover
# "noreply for the authoring account is accepted" and "noreply for a different
# account is rejected"); the pre-merge side was simply behind it. The rule here
# is now the general one: at least one Signed-off-by must name the author. The
# branch is still writable at PR time, which is the only moment it can be fixed.
#
# MULTI-AUTHOR PRS AND AGENT COMMITS
#
# Several humans (and hive agents) may push to one PR. GitHub's squash merge
# attributes the result to the PR author and adds a `Co-authored-by` trailer
# for every other commit author, so every human who pushed is represented in
# the landed commit. The rule is therefore identity based, not "must be the PR
# author":
#
#   * A commit passes when it carries a Signed-off-by from a HUMAN identity
#     (not a bot/app, not actions-user) that is represented in the squash: the
#     PR author, the author of any non-bot commit in the PR, or a human named
#     in a Co-authored-by trailer anywhere in the PR.
#   * A commit authored by an agent (bot identity) passes the same way: it
#     needs a represented human's Signed-off-by (the owner/dispatcher); an
#     Assisted-by or Co-authored-by agent trailer is never read as
#     a sign-off.
#   * Still rejected: a bot's own Signed-off-by standing in for a human, and a
#     sign-off whose address is tied to no commit author, PR author or
#     co-author of the PR (impersonation guard).
#
# Usage: check-squash-signoff-attribution.sh <base-ref> <head-ref> [pr-author-login]
#
# Environment:
#   PR_AUTHOR_LOGIN   Pull request author's login, when not passed as $3. It is
#                     the login the squash will be attributed to, so a sign-off
#                     that is this account's GitHub noreply is accepted. If it
#                     is itself a bot, the check is skipped: a bot-authored PR
#                     squashes to a bot-authored commit, which the monitor
#                     skips, so no mismatch is created.
#   PR_MERGE_METHOD   "merge" when the PR wears the hive's `merge-method/merge`
#                     label (dco-squash-attribution.yml sets it). The hive puts
#                     it on a PR whose head mixes authors — its own App-signed
#                     fix commits (#12897), or a trusted merger's self-signed
#                     fix on someone else's PR (#24908) — each commit signed
#                     off by its own author, and merges it with a merge commit;
#                     a commit that signs off as itself lands unchanged there,
#                     so it is accepted. Only that shape: a contributor's
#                     commit still needs the contributor's sign-off, and a
#                     sign-off naming a different person still fails. Any other
#                     value (or unset) keeps the squash rule.

set -u -o pipefail

# Shared sign-off identity helpers (lower, GitHub noreply matching, author
# login lookup), also used by the post-merge monitor check-dco-trailers.sh.
# One copy on purpose: #6971 slipped through here because this gate's idea of
# "an acceptable sign-off" had drifted behind the monitor's.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=src/scripts/lib-dco-identity.sh
. "$SCRIPT_DIR/lib-dco-identity.sh"

base_ref="${1:-}"
head_ref="${2:-HEAD}"
pr_author="${3:-${PR_AUTHOR_LOGIN:-}}"
merge_method="$(printf '%s' "${PR_MERGE_METHOD:-}" | tr '[:upper:]' '[:lower:]')"

if [ -z "$base_ref" ]; then
  echo "usage: check-squash-signoff-attribution.sh <base-ref> <head-ref> [pr-author-login]" >&2
  exit 2
fi

for ref in "$base_ref" "$head_ref"; do
  if ! git rev-parse --verify --quiet "${ref}^{commit}" >/dev/null; then
    echo "ref does not resolve to a commit: $ref" >&2
    exit 2
  fi
done

lower() { tr '[:upper:]' '[:lower:]'; }

# Matches the identity shapes GitHub uses for automation. Kept deliberately
# broad: a false positive costs a contributor one trailer edit on an unmerged
# branch, a false negative costs a permanent waiver on protected history.
#
# hive-release@hive.kubestellar.io is the address cli-pin-bump.yml,
# v5-topup.yml and v6-topup.yml commit as (`hive-release[bot]`). It is not a
# registered GitHub account, so the commits API returns author.login=null for
# it and this gate runs its degraded path — which only fails a sign-off this
# function recognises. Missing it let the squashes of #11407 and #11408 land as
# mismatched-signoffs (#11412) without this gate ever regressing.
is_bot_identity() {
  case "$(printf '%s' "$1" | lower)" in
    *'[bot]'*|*copilot@users.noreply.github.com|*'+copilot@users.noreply.github.com'| \
    *github-actions*|*'hive-release-bot'*|actions@github.com|*actions-user*|*noreply@anthropic.com| \
    hive-release@hive.kubestellar.io)
      return 0
      ;;
    *) return 1 ;;
  esac
}

# is_bot_person <name> <email>: either half naming automation makes it a bot.
is_bot_person() {
  is_bot_identity "$1" || is_bot_identity "$2" || is_bot_identity "$1 $2"
}

# Pass 1 state: the humans the squash will represent. Newline-delimited,
# lower-cased; grep -x membership keeps this portable to bash 3.2.
rep_emails=''
rep_logins=''
login_cache=''

add_rep_email() { [ -n "$1" ] && rep_emails="${rep_emails}${1}
"; return 0; }
add_rep_login() { [ -n "$1" ] && rep_logins="${rep_logins}${1}
"; return 0; }

# add_rep_identity <name> <email>: represent a human by address and, when the
# address is a GitHub noreply, by account. Bots are never represented.
add_rep_identity() {
  ri_email=$(printf '%s' "$2" | lower)
  is_bot_person "$1" "$ri_email" && return 0
  add_rep_email "$ri_email"
  add_rep_login "$(github_noreply_login "$ri_email" 2>/dev/null || true)"
  return 0
}

# A plain-address sign-off by a represented ACCOUNT (an agent commit signed by
# its owner, who authored nothing in the PR) cannot be tied to that account
# from the PR alone. Learn the account's addresses from commits it already
# authored in this repository, the same evidence the post-merge monitor trusts,
# once and only when a sign-off needs it. A failed lookup adds nothing.
history_emails_loaded=0
load_history_emails() {
  [ "$history_emails_loaded" -eq 0 ] || return 0
  history_emails_loaded=1
  he_repo=$(github_repository)
  [ -n "$he_repo" ] || return 0
  he_logins=$(printf '%s' "$rep_logins" | sort -u)
  while IFS= read -r he_login; do
    [ -n "$he_login" ] || continue
    he_json=$(github_api_get "repos/${he_repo}/commits?author=${he_login}&per_page=10" || true)
    [ -n "$he_json" ] || continue
    he_found=$(printf '%s' "$he_json" | python3 -c 'import json,sys
want = sys.argv[1]
try:
    for c in json.load(sys.stdin):
        if ((c.get("author") or {}).get("login") or "").lower() == want:
            print(((c.get("commit") or {}).get("author") or {}).get("email", "").lower())
except Exception:
    pass
' "$he_login" 2>/dev/null || true)
    while IFS= read -r he_email; do
      [ -n "$he_email" ] || continue
      is_bot_identity "$he_email" || add_rep_email "$he_email"
    done <<EOF_HE
$he_found
EOF_HE
  done <<EOF_HL
$he_logins
EOF_HL
}

# signoff_is_represented <signoff-email-lc>
signoff_is_represented() {
  so_email="$1"
  printf '%s' "$rep_emails" | grep -qxF "$so_email" && return 0
  so_login=$(github_noreply_login "$so_email" 2>/dev/null || true)
  [ -n "$so_login" ] && printf '%s' "$rep_logins" | grep -qxF "$so_login" && return 0
  if [ -z "$so_login" ]; then
    load_history_emails
    printf '%s' "$rep_emails" | grep -qxF "$so_email" && return 0
  fi
  return 1
}

# Commits that already landed on a protected line are out of scope (#6919).
#
# This gate's whole premise is that "the branch is still writable at PR time".
# That is true for a commit original to the PR, and false for one that already
# merged. A sync pull request (v4 -> v5) carries every v4 commit that v5 has not
# seen yet: those are reachable from the default branch but not from this PR's
# base, so base..head enumerates them and re-flags bot sign-offs that already
# passed this same gate on their own pull request. The advice it then prints -
# amend and force-push - is impossible on protected history.
#
# Excluding them is not a bypass: to be reachable from the default branch a
# commit must already have merged through this check.
landed_excludes=()
for landed_ref in ${LANDED_REFS:-origin/v4 v4}; do
  if git rev-parse --verify --quiet "${landed_ref}^{commit}" >/dev/null; then
    landed_excludes+=("^${landed_ref}")
  fi
done

# A tool's or a model's sign-off beside a real one (hivecommons/hive#26730).
#
# The rule below accepts a commit as soon as one represented human signed it,
# so a second `Signed-off-by: Claude ...` beside the real sign-off passed, and
# the squash then copied it onto the protected branch (e5e9de273, the squash
# of #26674; 30d48a87b7 on #26994 is the same shape). Pass 2 now fails such a
# commit as `tool-signoff`. The match list is bin/lib/ai-trailers.sh, the one
# the worker git hooks use; it names AI coding tools and models only, so a
# hive lane's own bot sign-off beside its owner's is still accepted.
#
# An agent `Co-authored-by` or `Assisted-by` is judged only when the
# repository asks for it: AI_TRAILER_CHECK_MODE=warn annotates, `fail` makes them a failure.
# Unset or `off` (the default) says nothing about them. This repository runs
# with `fail`: Tide lets GitHub compose the squash message from every commit,
# so a line on any one of them lands.
#
# Both modes read merge commits too, and a commit AUTHORED under a tool's own
# address: GitHub turns the author into a `Co-authored-by` on the squash
# whatever the message says (the squash of #26674 got its line that way, from
# a merge commit). GitHub accounts of agents (Copilot) are not judged as
# authors; only the addresses in AI_TRAILER_TOOL_ADDRESSES are.
ai_trailer_mode=$(printf '%s' "${AI_TRAILER_CHECK_MODE:-off}" | lower)
ai_trailer_lib="$SCRIPT_DIR/../../bin/lib/ai-trailers.sh"
ai_trailer_ready=0
ai_trailer_failed=0
if [ -r "$ai_trailer_lib" ]; then
  # shellcheck source=bin/lib/ai-trailers.sh
  . "$ai_trailer_lib" && ai_trailer_ready=1
fi
if [ "$ai_trailer_ready" -eq 1 ] && { [ "$ai_trailer_mode" = "warn" ] || [ "$ai_trailer_mode" = "fail" ]; }; then
  ai_trailer_found=0
  while IFS= read -r sha; do
    [ -n "$sha" ] || continue
    at_lines=$(git log -1 --format=%B "$sha" | ai_trailer_lines attribution)
    if _ai_trailer_in "$(git log -1 --format=%ae "$sha")" "$(printf '%s' "$AI_TRAILER_TOOL_ADDRESSES" | lower)"; then
      at_lines="${at_lines:+${at_lines}
}author $(git log -1 --format='%an <%ae>' "$sha")"
    fi
    [ -n "$at_lines" ] || continue
    while IFS= read -r at_line; do
      [ -n "$at_line" ] || continue
      ai_trailer_found=1
      if [ "$ai_trailer_mode" = "fail" ]; then
        echo "FAIL ${sha} ai-attribution ${at_line}"
      else
        echo "WARN ${sha} ai-attribution ${at_line}"
        echo "::warning title=AI tool attribution::commit ${sha} carries '${at_line}' (AI_TRAILER_CHECK_MODE=warn)."
      fi
    done <<EOF_AT
$at_lines
EOF_AT
  done < <(git rev-list "${base_ref}..${head_ref}" ${landed_excludes[@]+"${landed_excludes[@]}"})
  if [ "$ai_trailer_found" -eq 1 ] && [ "$ai_trailer_mode" = "fail" ]; then
    # The command below names the base branch, so only a plain name is used.
    ai_base="${PR_BASE_REF:-}"
    [[ "$ai_base" =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]] || ai_base="<base branch>"
    cat >&2 <<EXPLAIN_AI

This repository does not land credit lines for AI tools. The squash merge
copies them from every commit above onto the protected branch, where they
cannot be removed. Fix it while the branch is still writable. On your own
branch, checked out at its current head:

    git fetch https://github.com/${GITHUB_REPOSITORY:-hivecommons/hive} ${ai_base}
    git show FETCH_HEAD:bin/lib/ai-trailers.sh | bash -s -- rewrite FETCH_HEAD
    git push --force-with-lease

It changes commit messages only: files, authors, dates and sign-offs stay.
For a line that says "author", the commit was written under the tool's own
address. Make it yours: git commit --amend --reset-author -s

A hive worker leaves these lines out by itself unless
HIVE_AGENT_STRIP_AI_COAUTHORS is off. In Claude Code, set
"attribution": {"commit": "", "pr": ""} in the settings. Co-authored-by lines
for people are welcome and are not affected.
EXPLAIN_AI
    ai_trailer_failed=1
  fi
fi

if [ -n "$pr_author" ] && is_bot_identity "$pr_author"; then
  echo "PR author ${pr_author} is a bot; squash will stay bot-authored, nothing to check."
  exit "$ai_trailer_failed"
fi

# is_release_commit <sha> <author-name> <author-email-lc> <signoff-emails>
# True only for the exact shape tagged-release.yml commits: authored by
# hive-release-bot <actions@github.com>, signed off with that same address,
# and touching nothing outside CHANGELOG.md and changelog.d/.
is_release_commit() {
  rc_sha="$1"
  rc_author_name="$2"
  rc_author_lc="$3"
  rc_signoffs="$4"

  [ "$rc_author_name" = "hive-release-bot" ] || return 1
  [ "$rc_author_lc" = "actions@github.com" ] || return 1
  printf '%s\n' "$rc_signoffs" | grep -qxF "$rc_author_lc" || return 1

  rc_paths=$(git diff-tree --no-commit-id --name-only -r "$rc_sha")
  [ -n "$rc_paths" ] || return 1
  while IFS= read -r rc_path; do
    case "$rc_path" in
      CHANGELOG.md|changelog.d/*) ;;
      *) return 1 ;;
    esac
  done <<EOF
$rc_paths
EOF
  return 0
}

# Pass 1: who will the squash represent? The PR author, every non-bot commit
# author (GitHub adds a Co-authored-by trailer for each), and every human a
# Co-authored-by trailer names. Landed commits are excluded here too: they are
# not part of this PR's squash.
pr_author_lc=$(printf '%s' "$pr_author" | lower)
if [ -n "$pr_author_lc" ]; then
  add_rep_login "$pr_author_lc"
fi
while IFS= read -r sha; do
  [ -n "$sha" ] || continue
  if [ "$(git rev-list --parents -n 1 "$sha" | awk '{print NF-1}')" -gt 1 ]; then
    continue
  fi
  p1_name=$(git log -1 --format=%an "$sha")
  p1_email=$(git log -1 --format=%ae "$sha")
  if ! is_bot_person "$p1_name" "$p1_email"; then
    p1_login=$(author_login_for_commit "$sha")
    login_cache="${login_cache}${sha}=${p1_login}
"
    if [ -n "$p1_login" ] && ! is_bot_identity "$p1_login"; then
      add_rep_login "$p1_login"
    fi
    add_rep_identity "$p1_name" "$p1_email"
  fi
  p1_trailers=$(git log -1 --format=%B "$sha" | awk 'tolower($0) ~ /^co-authored-by:[[:space:]]*/ { line=$0; sub(/^[^:]+:[[:space:]]*/, "", line); if (match(line, /<[^<>[:space:]]+@[^<>[:space:]]+>/)) print line }')
  while IFS= read -r p1_trailer; do
    [ -n "$p1_trailer" ] || continue
    p1_co_name=${p1_trailer%% <*}
    p1_co_email=${p1_trailer##*<}
    add_rep_identity "$p1_co_name" "${p1_co_email%>}"
  done <<EOF
$p1_trailers
EOF
done < <(git rev-list "${base_ref}..${head_ref}" ${landed_excludes[@]+"${landed_excludes[@]}"})

failures=''
checked=0
skipped_landed=0

while IFS= read -r sha; do
  [ -n "$sha" ] || continue
  # Merge commits are not squashed into the result message.
  if [ "$(git rev-list --parents -n 1 "$sha" | awk '{print NF-1}')" -gt 1 ]; then
    continue
  fi
  checked=$((checked + 1))

  author_name=$(git log -1 --format=%an "$sha")
  author_email=$(git log -1 --format=%ae "$sha")
  author_lc=$(printf '%s' "$author_email" | lower)
  subject=$(git log -1 --format=%s "$sha")

  # Every Signed-off-by email on the commit, lower-cased. Co-authored-by and
  # other trailers are intentionally NOT collected: crediting an agent (or a
  # co-author) with Co-authored-by is correct and must never be read as a
  # sign-off.
  signoff_emails=$(git log -1 --format=%B "$sha" |
    awk '
      tolower($0) ~ /^signed-off-by:[[:space:]]*/ {
        line=$0
        sub(/^[^:]+:[[:space:]]*/, "", line)
        if (match(line, /<[^<>[:space:]]+@[^<>[:space:]]+>/)) {
          print tolower(substr(line, RSTART + 1, RLENGTH - 2))
        }
      }')

  # No sign-off at all is the pre-merge DCO app's job, not this gate's. This
  # gate only decides whether an EXISTING sign-off will still name the right
  # person after GitHub rewrites the author during the squash.
  [ -n "$signoff_emails" ] || continue

  # The automated release commit is the one PR commit GitHub never rewrites:
  # tagged-release.yml authors and signs it as hive-release-bot and merges
  # its PR with merge_method=merge, so the commit lands on v5 exactly as it
  # is here and the squash mismatch this gate exists for cannot arise. The
  # PR itself is opened with RELEASE_PR_TOKEN, i.e. by a human login, so the
  # bot-PR skip above does not cover it and the generic rule reads the bot's
  # own sign-off as foreign. The exemption is deliberately narrow: the bot
  # identity, a self-sign-off, AND a diff confined to CHANGELOG.md and
  # changelog.d/ (what the release step stages) — a changelog-only commit
  # cannot carry code, so forging this shape onto a real PR buys nothing.
  if is_release_commit "$sha" "$author_name" "$author_lc" "$signoff_emails"; then
    echo "Skipping ${sha}: release commit authored and signed by hive-release-bot; its PR merges with a merge commit, not a squash."
    continue
  fi

  author_login=$(printf '%s' "$login_cache" | awk -F= -v s="$sha" '$1 == s { print substr($0, length(s) + 2); exit }')

  # The hive's merge-commit election (`merge-method/merge`): a commit whose
  # sign-off names its OWN author — bot or human — is internally consistent
  # and a merge commit lands it exactly as it is, so the squash mismatch
  # this gate exists for cannot arise. That covers the App's self-signed fix
  # beside a contributor's commits (#12897) and a human maintainer's own
  # signed-off fix pushed onto someone else's PR (#24908): both keep their
  # author and sign-off under a merge commit. Deliberately narrow — the
  # sign-off must name the commit's own author, by address or by that
  # author's GitHub noreply — so a human commit signed off by a bot (or by
  # another person) is still rejected whatever the label says, and any other
  # method value (a squash) keeps the full rule below.
  if [ "$merge_method" = "merge" ]; then
    # The squash pass does not look up bot authors.
    if is_bot_person "$author_name" "$author_lc"; then
      author_login=$(author_login_for_commit "$sha")
    fi
    merge_self_signed=0
    while IFS= read -r merge_signoff; do
      [ -n "$merge_signoff" ] || continue
      if [ "$merge_signoff" = "$author_lc" ]; then
        merge_self_signed=1
        break
      fi
      if [ -n "$author_login" ] && github_noreply_matches_login "$merge_signoff" "$author_login"; then
        merge_self_signed=1
        break
      fi
    done <<EOF
$signoff_emails
EOF
    if [ "$merge_self_signed" -eq 1 ]; then
      if is_bot_person "$author_name" "$author_lc"; then
        echo "Skipping ${sha}: bot-authored and self-signed; the PR carries merge-method/merge and lands this commit unchanged."
      else
        echo "Skipping ${sha}: authored and self-signed; the PR carries merge-method/merge and lands this commit unchanged."
      fi
      continue
    fi
  fi

  # A sign-off certifies origin, so it has to name a HUMAN the squash will
  # represent (see the header): the PR author, a commit author in this PR, or a
  # Co-authored-by human. A bot's sign-off never counts, even on a commit the
  # bot authored; an agent commit needs its owning human's sign-off.
  human_signed=0
  any_bot=0
  rendered=""
  while IFS= read -r signoff_email; do
    [ -n "$signoff_email" ] || continue
    rendered="${rendered:+${rendered},}${signoff_email}"
    # A bot signing off as its own author address is a bot sign-off even when
    # the address itself is unfamiliar: the author NAME (`foo[bot]`) is what
    # identifies it.
    if is_bot_identity "$signoff_email" ||
       { [ "$signoff_email" = "$author_lc" ] && is_bot_identity "$author_name"; }; then
      any_bot=1
    elif signoff_is_represented "$signoff_email"; then
      human_signed=1
    fi
  done <<EOF
$signoff_emails
EOF

  if [ "$human_signed" -eq 1 ]; then
    # A real sign-off does not excuse a tool's or a model's beside it: the
    # squash would carry both onto the protected branch (see the header of
    # the AI trailer section above).
    if [ "$ai_trailer_ready" -eq 1 ]; then
      tool_signoffs=$(git log -1 --format=%B "$sha" | ai_trailer_lines signoff | tr '\n' ';' | sed 's/;$//')
      if [ -n "$tool_signoffs" ]; then
        failures="${failures}FAIL ${sha} tool-signoff ${tool_signoffs} subject=${subject}
"
      fi
    fi
    continue
  fi

  # Degrade safely when a human author's login could NOT be resolved (an API
  # hiccup, or a run with neither token nor map): the author may have signed
  # with a noreply the address comparison cannot tie to them, so do not block a
  # contributor on a guess. Only an unambiguous BOT sign-off fails then; the
  # post-merge monitor remains the backstop.
  if [ -z "$author_login" ] && ! is_bot_person "$author_name" "$author_lc"; then
    if [ "$any_bot" -eq 1 ]; then
      failures="${failures}FAIL ${sha} bot-signoff signed-off-by=${rendered} subject=${subject}
"
    fi
    continue
  fi

  if [ "$any_bot" -eq 1 ]; then
    failures="${failures}FAIL ${sha} bot-signoff signed-off-by=${rendered} subject=${subject}
"
  else
    failures="${failures}FAIL ${sha} foreign-signoff author=${author_name} <${author_email}> signed-off-by=${rendered} subject=${subject}
"
  fi
done < <(git rev-list "${base_ref}..${head_ref}" ${landed_excludes[@]+"${landed_excludes[@]}"})

if [ "${#landed_excludes[@]}" -gt 0 ]; then
  all_count="$(git rev-list --no-merges --count "${base_ref}..${head_ref}")"
  skipped_landed=$((all_count - checked))
fi

if [ "$skipped_landed" -gt 0 ]; then
  printf 'Skipped %s commit(s) already reachable from %s: they have landed on protected history and were checked on their own pull request.\n' \
    "$skipped_landed" "$(printf '%s ' "${landed_excludes[@]#^}" | sed 's/ $//')"
fi

printf 'Squash sign-off attribution check inspected %s non-merge commits in %s..%s.\n' \
  "$checked" "$base_ref" "$head_ref"

if [ -n "$failures" ]; then
  printf '%s' "$failures"
  cat >&2 <<'EXPLAIN'

Every commit needs a Signed-off-by from a HUMAN who is represented in the
squash commit: the PR author, the author of any commit in this PR (GitHub adds
a Co-authored-by trailer for each), or a human named in a Co-authored-by
trailer. These commits have a sign-off that is a bot's (bot-signoff), that is
tied to nobody in this PR (foreign-signoff, the impersonation guard), or that
names an AI tool or a model beside the real one (tool-signoff): remove that
line, a tool does not sign off.

Fix it now, while the branch is still writable:

  * Your own commit: sign off as yourself.
        git commit --amend -s --no-edit
        git push --force-with-lease
  * A commit an agent authored for you: add YOUR Signed-off-by (the human who
    owns or dispatched it). An agent trailer is never a sign-off.
  * A bot's commit you started your branch from (a hive candidate branch, a
    closed hive PR): make it yours. On that commit run
        git commit --amend --reset-author -s
    and change the bot's Signed-off-by line to Co-authored-by.
  * A collaborator's commit: they sign it themselves, or add a
    `Co-authored-by: Name <email>` trailer for them so the squash represents
    them. Never sign off for someone else, and never add a bot Signed-off-by.

Signed-off-by is a certification of origin under the DCO. See
CONTRIBUTING.md ("Multi-author and agent PRs") and
src/docs/dco-multi-author-signoff.md.
EXPLAIN
  exit 1
fi

if [ "$ai_trailer_failed" -ne 0 ]; then
  exit 1
fi

echo "Squash sign-off attribution check passed."
