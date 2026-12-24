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
#   - a Co-authored-by naming a coding tool is removed, a human's is kept;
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

# is_coding_tool "<name> <<email>>" mirrors isAICoauthor in
# src/crux/prosefilter/attribution.go; keep the two lists in step.
is_coding_tool() {
  local id="${1,,}" name email login
  local model_re='^claude[[:space:]]+(opus|sonnet|haiku|fable|instant)([^a-z0-9_]|$)'
  name="$(trim "${id%%<*}")"
  email="$(email_of "$id")"
  [[ "$name" =~ $model_re ]] && return 0
  case "$name" in
    "claude code"|anthropic|copilot|"github copilot"|codex|"openai codex"|chatgpt|gemini|"gemini code assist"|"cursor agent"|aider) return 0 ;;
  esac
  case "$email" in
    noreply@anthropic.com|claude@anthropic.com|noreply@openai.com|codex@openai.com|cursoragent@cursor.com|noreply@cursor.com|noreply@aider.chat|aider@aider.chat) return 0 ;;
    *@users.noreply.github.com)
      login="${email%@*}"
      case "${login#*+}" in
        copilot|copilot-swe-agent|"copilot-swe-agent[bot]"|copilot-pull-request-reviewer|"copilot-pull-request-reviewer[bot]"|"claude[bot]"|"chatgpt-codex-connector[bot]"|"openai-codex[bot]"|"gemini-code-assist[bot]"|"google-labs-jules[bot]"|"devin-ai-integration[bot]"|"cursor[bot]"|cursoragent|"amazon-q-developer[bot]") return 0 ;;
      esac ;;
  esac
  return 1
}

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
    co-authored-by:*)
      if is_coding_tool "$(trim "${line#*:}")"; then continue; fi ;;
    signed-off-by:*)
      signer="$(trim "${line#*:}")"
      if [[ "${signer,,}" != "${committer,,}" ]]; then
        dropped_signoff=1
        continue
      fi
      if [[ "$signed" == 1 ]]; then continue; fi
      signed=1 ;;
  esac
  printf '%s\n' "$line"
done < "$msg_file" > "$tmp"

if [[ "$dropped_signoff" == 1 && "$signed" == 0 ]]; then
  echo "commit refused: its only Signed-off-by is not for the committer, ${committer}. Remove it and commit with git commit -s (hivecommons/hive#26730)." >&2
  exit 1
fi
cat "$tmp" > "$msg_file"
