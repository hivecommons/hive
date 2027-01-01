#!/bin/bash
# agent-git-hook.sh: the git hooks of a hive worker (hivecommons/hive#26730).
#
# A Signed-off-by certifies origin under the DCO, and a tool or a model cannot
# do that: a worker's commit is signed off by the committer alone
# (CONTRIBUTING.md, "Multi-author and agent PRs"). The prompt asks for that;
# this is what holds when a model adds its own sign-off anyway.
# agent_git_hooks_env (git-identity.sh) points core.hooksPath at a directory of
# one-line shims, through the worker's environment only, so every repository
# the worker touches runs this script, including a clone that existed before
# the worker started, and nothing is written to the host's git config.
#
#   agent-git-hook.sh <hook-name> [the hook's own arguments]
#
#   prepare-commit-msg and commit-msg remove a Signed-off-by naming a tool or a model
#               (bin/lib/ai-trailers.sh) from the message of a commit the
#               committer authored, and says which. Every other line is left
#               as written. It never refuses a commit; when no sign-off is
#               left it says so, and the DCO check is what judges that.
#               prepare-commit-msg also runs when git commit uses --no-verify.
#   pre-push    the last gate for a worker that pushes straight to the forge:
#               refuses the push when one of the outgoing commits the committer
#               both authored and committed still carries such a line (made
#               with --no-verify, or before the hook was there), naming the
#               commit and the line. Other people's commits and merges are not
#               judged.
#
# A Co-authored-by or Assisted-by naming a tool, and a "Generated with"
# footer, are treated like the sign-off by both steps (hivecommons/hive#28004).
# HIVE_AGENT_STRIP_AI_COAUTHORS=false (0, off, no) leaves them alone.
#
# Then, for every hook name, the repository's own hook runs as it would have
# without this script: the one in its hooks directory, or in the core.hooksPath
# its own configuration names. Its exit status is this script's.
#
# Fail open: an error in this script never blocks a commit or a push.
# HIVE_AGENT_AI_ATTRIBUTION_FILTER (false, 0, off or no), the switch of the
# hub's own filters, turns both steps off; the repository's own hooks still run.

HOOK_NAME="${1:-}"
[[ $# -gt 0 ]] && shift

LIB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" 2>/dev/null && pwd)"
# How many of the committer's outgoing commits one push reads at most.
PUSH_SCAN_MAX_COMMITS=200
# How much of a commit id a message shows.
SHORT_SHA_LEN=12
ISSUE_REF="hivecommons/hive#26730"

FILTER_READY=0
if [[ -n "$LIB_DIR" && -r "${LIB_DIR}/ai-trailers.sh" ]]; then
  # shellcheck source=bin/lib/ai-trailers.sh
  source "${LIB_DIR}/ai-trailers.sh" && ai_trailer_filter_enabled && FILTER_READY=1
fi

lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }

# ident_email <GIT_AUTHOR_IDENT|GIT_COMMITTER_IDENT>: the address, lower case.
ident_email() {
  local ident
  ident="$(git var "$1" 2>/dev/null)" || return 1
  ident="${ident##*<}"
  lower "${ident%%>*}"
}

# strip_commit_message <message-file>
strip_commit_message() {
  local file="$1" author committer removed line
  [[ -n "$file" && -f "$file" ]] || return 0
  # A commit somebody else authored (cherry-pick, rebase) keeps its message.
  author="$(ident_email GIT_AUTHOR_IDENT)" || author=""
  committer="$(ident_email GIT_COMMITTER_IDENT)" || committer=""
  if [[ -n "$author" && -n "$committer" && "$author" != "$committer" ]]; then
    return 0
  fi
  removed="$(ai_trailer_strip_file "$file")" || return 0
  [[ -n "$removed" ]] || return 0
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    echo "hive: removed from this commit message: ${line}. A commit neither credits an AI tool nor carries its sign-off (${ISSUE_REF})." >&2
  done <<EOF
$removed
EOF
  if ! grep -qi '^[[:space:]]*signed-off-by:' "$file" 2>/dev/null; then
    echo "hive: this commit now has no Signed-off-by. Add the committer's own: git commit --amend -s --no-edit." >&2
  fi
}

# check_push <remote> <stdin-copy>: exit 1 when an outgoing commit the
# committer both authored and committed carries a line the current settings
# match.
check_push() {
  local remote="$1" input="$2" committer zero_re='^0+$' refused=0
  local local_ref local_sha remote_ref remote_sha sha email author lines line subject
  local -a range
  committer="$(ident_email GIT_COMMITTER_IDENT)" || return 0
  [[ -n "$committer" ]] || return 0
  # shellcheck disable=SC2034  # the ref names are read to reach the ids
  while read -r local_ref local_sha remote_ref remote_sha; do
    [[ -n "$local_sha" && ! "$local_sha" =~ $zero_re ]] || continue
    if [[ -n "$remote_sha" && ! "$remote_sha" =~ $zero_re ]] && git cat-file -e "${remote_sha}^{commit}" 2>/dev/null; then
      range=("${remote_sha}..${local_sha}")
    elif git config --get "remote.${remote}.url" >/dev/null 2>&1; then
      range=("$local_sha" --not "--remotes=${remote}")
    else
      range=("$local_sha" --not --remotes)
    fi
    # Only a commit the committer also authored is judged: a commit somebody
    # else authored (rebased, cherry-picked) cannot be cleaned here either,
    # because strip_commit_message leaves its message as written.
    while read -r sha email author; do
      [[ -n "$sha" && "$(lower "$email")" == "$committer" && "$(lower "$author")" == "$committer" ]] || continue
      lines="$(git log -1 --format=%B "$sha" 2>/dev/null | ai_trailer_lines)" || continue
      [[ -n "$lines" ]] || continue
      subject="$(git log -1 --format=%s "$sha" 2>/dev/null)"
      while IFS= read -r line; do
        [[ -n "$line" ]] || continue
        echo "hive: push refused: commit ${sha:0:SHORT_SHA_LEN} (${subject}) carries: ${line}" >&2
      done <<EOF
$lines
EOF
      refused=1
    done < <(git log --no-merges "--max-count=${PUSH_SCAN_MAX_COMMITS}" --format='%H %ce %ae' "${range[@]}" 2>/dev/null)
  done < "$input"
  [[ "$refused" == 1 ]] || return 0
  cat >&2 <<EOF
hive: a commit neither credits an AI tool nor carries its sign-off; only the committer signs off (${ISSUE_REF}).
hive: remove the line and push again. For the last commit: git commit --amend --no-edit (the commit-msg hook removes it). For an earlier one: git rebase --exec 'git commit --amend --no-edit' <base>.
EOF
  return 1
}

# own_hook <hook-name>: prints the path of the hook the repository would have
# run without the worker's core.hooksPath, when there is one to run.
own_hook() {
  local dir self
  # Without the environment's config entries git answers from the files alone:
  # the repository's own core.hooksPath, the user's, or the default directory.
  dir="$(GIT_CONFIG_COUNT=0 git rev-parse --git-path hooks 2>/dev/null)" || return 1
  [[ -n "$dir" && -d "$dir" ]] || return 1
  dir="$(cd "$dir" 2>/dev/null && pwd -P)" || return 1
  self="$(cd "$(git rev-parse --git-path hooks 2>/dev/null)" 2>/dev/null && pwd -P)" || self=""
  [[ "$dir" != "$self" && "$dir" != "$LIB_DIR" ]] || return 1
  [[ -f "${dir}/$1" && -x "${dir}/$1" ]] || return 1
  printf '%s' "${dir}/$1"
}

[[ -n "$HOOK_NAME" ]] || exit 0

STDIN_COPY=""
if [[ "$HOOK_NAME" == "pre-push" && "$FILTER_READY" == 1 ]]; then
  # The repository's own pre-push hook reads the same lines after this one.
  STDIN_COPY="$(mktemp 2>/dev/null)" || STDIN_COPY=""
  if [[ -n "$STDIN_COPY" ]]; then
    trap 'rm -f "$STDIN_COPY"' EXIT
    cat > "$STDIN_COPY"
    if ! check_push "${1:-}" "$STDIN_COPY"; then
      exit 1
    fi
  fi
elif [[ "$FILTER_READY" == 1 && ( "$HOOK_NAME" == "prepare-commit-msg" || "$HOOK_NAME" == "commit-msg" ) ]]; then
  strip_commit_message "${1:-}"
fi

OWN_HOOK="$(own_hook "$HOOK_NAME")" || exit 0
if [[ -n "$STDIN_COPY" ]]; then
  "$OWN_HOOK" "$@" < "$STDIN_COPY"
  exit $?
fi
exec "$OWN_HOOK" "$@"
