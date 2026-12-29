#!/bin/bash
# contributor-commit-msg.sh: the commit-msg hook of a contributor container
# (hivecommons/hive#26730). configure_container_commit_hook in git-identity.sh
# installs it into every clone the container makes.
#
# A contributor pushes straight to GitHub, so neither the hub's push broker nor
# its egress proxy sees these commits. This hook keeps the trailers right
# without depending on the prompt:
#   - a commit made AS a coding tool ("Claude Code <noreply@anthropic.com>") is
#     refused: a squash merge turns its author into a co-author, which no
#     message edit can prevent;
#   - a Co-authored-by or Assisted-by naming a coding tool and a "Generated
#     with" footer are removed, unless HIVE_AGENT_STRIP_AI_COAUTHORS is off; a
#     human's Co-authored-by is kept;
#   - every Signed-off-by except one for the committer is removed. If none is
#     left the commit is refused: only the committer may add a sign-off.
# A commit someone else authored (cherry-pick, rebase) keeps its message.
set -euo pipefail

msg_file="$1"

ident() { git var "$1" | sed -E 's/ [0-9]+ [+-][0-9]{4}$//'; }

trim() {
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  printf '%s' "${s%"${s##*[![:space:]]}"}"
}

email_of() {
  local e="${1##*<}"
  printf '%s' "${e%%>*}"
}

# The match list is bin/lib/ai-trailers.sh, the one shell copy;
# configure_container_commit_hook installs it beside this hook.
# shellcheck source=bin/lib/ai-trailers.sh
if ! source "$(dirname "${BASH_SOURCE[0]}")/ai-trailers.sh"; then
  echo "WARNING: commit-msg hook: ai-trailers.sh is missing beside the hook; commit trailers are not checked (hivecommons/hive#26730)." >&2
  exit 0
fi
is_coding_tool() { ai_trailer_is_tool "$1"; }

committer="$(ident GIT_COMMITTER_IDENT)"
author="$(ident GIT_AUTHOR_IDENT)"
committer_email="$(email_of "$committer")"
account_email="$(git config --global --get user.email || true)"

# The container's own configured account is never refused, whatever its login.
if [[ "${committer_email,,}" != "${account_email,,}" ]] && is_coding_tool "$committer"; then
  echo "commit refused: the committer is ${committer}, a coding tool. Commit as the contributor's GitHub account: drop any user.name/user.email or GIT_AUTHOR_*/GIT_COMMITTER_* override. If git then reports no identity, stop and report it; do not invent one (hivecommons/hive#26730)." >&2
  exit 1
fi

author_email="$(email_of "$author")"
[[ "${author_email,,}" == "${committer_email,,}" ]] || exit 0

tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
signed=0
dropped_signoff=0
while IFS= read -r line || [[ -n "$line" ]]; do
  case "${line,,}" in
    signed-off-by:*)
      signer="$(trim "${line#*:}")"
      if [[ "${signer,,}" != "${committer,,}" ]]; then
        dropped_signoff=1
        continue
      fi
      if [[ "$signed" == 1 ]]; then continue; fi
      signed=1 ;;
    *)
      if ai_trailer_coauthors_enabled && ai_trailer_line_matches "$line" "$AI_TRAILER_KIND_ATTRIBUTION"; then continue; fi ;;
  esac
  printf '%s\n' "$line"
done < "$msg_file" > "$tmp"

if [[ "$dropped_signoff" == 1 && "$signed" == 0 ]]; then
  echo "commit refused: its only Signed-off-by is not for the committer, ${committer}. Remove it and commit with git commit -s (hivecommons/hive#26730)." >&2
  exit 1
fi
cat "$tmp" > "$msg_file"
