#!/bin/bash
# ai-trailers.sh: which commit message lines name an AI coding tool
# (hivecommons/hive#26730). The one shell copy of the match list: the worker
# git hooks (agent-git-hook.sh), the contributor container's commit-msg hook
# (contributor-commit-msg.sh), the relay's lent push (fix-push.js) and the
# pull request check (src/scripts/check-squash-signoff-attribution.sh) all
# read it from here. The Go copy is src/crux/prosefilter/attribution.go; a
# test there (TestShellAITrailerListMatchesGo) fails when the two disagree.
#
# Two kinds of line, with different rules:
#   - signoff: a Signed-off-by naming a tool or a model. Always matched. A
#     sign-off certifies origin under the DCO and a tool cannot do that
#     (CONTRIBUTING.md, "Multi-author and agent PRs": never add a bot
#     Signed-off-by).
#   - attribution: a Co-authored-by or Assisted-by naming a tool or a model,
#     or a line that is only a "Generated with <tool>" footer. Matched unless
#     the operator sets HIVE_AGENT_STRIP_AI_COAUTHORS
#     (AI_TRAILER_COAUTHORS_ENV) to false, 0, off or no
#     (hivecommons/hive#28004): a squash merge copies these lines onto the
#     protected branch, where they cannot be removed.
# A tool is known by its exact name (AI_TRAILER_TOOL_NAMES), a Claude model
# name (AI_TRAILER_MODEL_NAME_RE), its own address (AI_TRAILER_TOOL_ADDRESSES)
# or its GitHub account in a noreply address (AI_TRAILER_TOOL_LOGINS). A person
# is never matched by a word in their name: "Claude Dupont", "Gemini Rossi" and
# somebody at an AI vendor's domain are people.
#
# Sourced for the functions, or run:
#   ai-trailers.sh lines              print the lines of the message on stdin
#                                     that the current settings match
#   ai-trailers.sh lines <kind>       print every line of that kind (signoff
#                                     or attribution), whatever the settings
#   ai-trailers.sh strip <file>       remove the matched lines from <file>,
#                                     printing each one
#   ai-trailers.sh is-tool <id>       exit 0 when "<name> <<email>>" is a tool
# Written for bash 3.2 (the macOS system bash) on purpose.

# Names that are a tool whatever the address, lower case, "|" separated. A
# name that is also a given name (Claude, Devin) is left to the address rules.
AI_TRAILER_TOOL_NAMES="claude code|anthropic|copilot|github copilot|codex|openai codex|openai|chatgpt|gemini|gemini cli|gemini code assist|cursor|cursor agent|aider|goose|opencode"

# A Claude model as a name: "Claude Opus 5.5", "Claude Sonnet 4".
AI_TRAILER_MODEL_NAME_RE='^claude[[:space:]]+(opus|sonnet|haiku|fable|instant)([^a-z0-9_]|$)'

# The exact addresses tools sign with. Whole vendor domains are not matched.
AI_TRAILER_TOOL_ADDRESSES="noreply@anthropic.com|claude@anthropic.com|noreply@openai.com|codex@openai.com|cursoragent@cursor.com|noreply@cursor.com|noreply@aider.chat|aider@aider.chat"

# GitHub accounts of tools, matched as the login of a GitHub noreply address.
AI_TRAILER_TOOL_LOGINS="copilot|copilot-swe-agent|copilot-swe-agent[bot]|copilot-pull-request-reviewer|copilot-pull-request-reviewer[bot]|claude[bot]|chatgpt-codex-connector[bot]|openai-codex[bot]|gemini-code-assist[bot]|google-labs-jules[bot]|devin-ai-integration[bot]|cursor[bot]|cursoragent|amazon-q-developer[bot]"

AI_TRAILER_GITHUB_NOREPLY_DOMAIN="users.noreply.github.com"

# A "Generated with <tool>" footer: the whole line, with or without a leading
# emoji and a Markdown link.
AI_TRAILER_GENERATED_WITH_RE='^[^[:alnum:][]*generated[[:space:]]+with[[:space:]]+\[?[[:space:]]*(claude[[:space:]]+code|claude|github[[:space:]]+copilot|copilot([[:space:]]+cli)?|openai[[:space:]]+codex|codex([[:space:]]+cli)?|gemini([[:space:]]+cli)?|cursor|aider)[[:space:]]*\]?(\([^[:space:]]*\))?[[:space:]]*\.?$'

# The switch the hub's own filters read (src/docs/outbound-prose.md): on
# unless set to one of these. Off turns every match here off as well.
AI_TRAILER_FILTER_ENV="HIVE_AGENT_AI_ATTRIBUTION_FILTER"
AI_TRAILER_FILTER_OFF_VALUES="false|0|off|no"

# The switch for the attribution kind: on unless set to one of these.
AI_TRAILER_COAUTHORS_ENV="HIVE_AGENT_STRIP_AI_COAUTHORS"
AI_TRAILER_COAUTHORS_OFF_VALUES="false|0|off|no"

AI_TRAILER_KIND_SIGNOFF="signoff"
AI_TRAILER_KIND_ATTRIBUTION="attribution"

# _ai_trailer_env_value <variable-name>: prints its value, lower case, no blanks.
_ai_trailer_env_value() {
  printf '%s' "${!1:-}" | tr '[:upper:]' '[:lower:]' | tr -d '[:space:]'
}

# ai_trailer_filter_enabled: exit 0 unless the operator turned the filter off.
ai_trailer_filter_enabled() {
  local value
  value="$(_ai_trailer_env_value "$AI_TRAILER_FILTER_ENV")"
  [[ -n "$value" ]] || return 0
  ! _ai_trailer_in "$value" "$AI_TRAILER_FILTER_OFF_VALUES"
}

# ai_trailer_coauthors_enabled: exit 0 unless the operator turned matching of
# the attribution kind off.
ai_trailer_coauthors_enabled() {
  ! _ai_trailer_in "$(_ai_trailer_env_value "$AI_TRAILER_COAUTHORS_ENV")" "$AI_TRAILER_COAUTHORS_OFF_VALUES"
}

# _ai_trailer_in <word> <list>: exact, case-insensitive membership in a "|"
# separated list. The caller has nocasematch on.
_ai_trailer_in() {
  [[ -n "$1" && "$1" != *"|"* ]] || return 1
  case "|$2|" in
    *"|$1|"*) return 0 ;;
  esac
  return 1
}

# _ai_trailer_trim <text>: sets AI_TRAILER_TRIMMED to <text> without leading
# and trailing whitespace.
_ai_trailer_trim() {
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  AI_TRAILER_TRIMMED="${s%"${s##*[![:space:]]}"}"
}

# ai_trailer_is_tool "<name> <<email>>": exit 0 when the identity is a coding
# tool. The address is optional ("Claude Code" alone is a tool).
ai_trailer_is_tool() {
  local value="$1" name email="" login had=0 rc=1
  shopt -q nocasematch && had=1
  shopt -s nocasematch
  value="${value//$'\t'/ }"
  value="${value//$'\r'/}"
  _ai_trailer_trim "$value"
  value="$AI_TRAILER_TRIMMED"
  if [[ "$value" == *"<"*">" ]]; then
    email="${value##*<}"
    email="${email%>}"
    name="${value%<*}"
  else
    name="$value"
  fi
  _ai_trailer_trim "$name"
  name="$AI_TRAILER_TRIMMED"
  while [[ "$name" == *"  "* ]]; do name="${name//  / }"; done
  _ai_trailer_trim "$email"
  email="$AI_TRAILER_TRIMMED"
  if [[ "$name" =~ $AI_TRAILER_MODEL_NAME_RE ]] || _ai_trailer_in "$name" "$AI_TRAILER_TOOL_NAMES"; then
    rc=0
  elif [[ "$email" == *@* ]]; then
    if _ai_trailer_in "$email" "$AI_TRAILER_TOOL_ADDRESSES"; then
      rc=0
    elif [[ "$email" == *"@${AI_TRAILER_GITHUB_NOREPLY_DOMAIN}" ]]; then
      login="${email%@*}"
      [[ "$login" == *+* ]] && login="${login#*+}"
      _ai_trailer_in "$login" "$AI_TRAILER_TOOL_LOGINS" && rc=0
    fi
  fi
  [[ "$had" == 1 ]] || shopt -u nocasematch
  return "$rc"
}

# ai_trailer_line_kind <line>: sets AI_TRAILER_KIND to signoff, attribution
# or nothing, whatever the settings.
ai_trailer_line_kind() {
  local line="${1//$'\r'/}" had=0
  AI_TRAILER_KIND=""
  shopt -q nocasematch && had=1
  shopt -s nocasematch
  _ai_trailer_trim "$line"
  line="$AI_TRAILER_TRIMMED"
  case "$line" in
    signed-off-by:*)
      ai_trailer_is_tool "${line#*:}" && AI_TRAILER_KIND="$AI_TRAILER_KIND_SIGNOFF" ;;
    co-authored-by:*|assisted-by:*)
      ai_trailer_is_tool "${line#*:}" && AI_TRAILER_KIND="$AI_TRAILER_KIND_ATTRIBUTION" ;;
    *generated*)
      [[ "$line" =~ $AI_TRAILER_GENERATED_WITH_RE ]] && AI_TRAILER_KIND="$AI_TRAILER_KIND_ATTRIBUTION" ;;
  esac
  [[ "$had" == 1 ]] || shopt -u nocasematch
  return 0
}

# ai_trailer_line_matches <line> [kind]: exit 0 when the line is of [kind], or
# without one when the current settings match it: a signoff always, an
# attribution line unless HIVE_AGENT_STRIP_AI_COAUTHORS is off.
ai_trailer_line_matches() {
  ai_trailer_line_kind "$1"
  [[ -n "$AI_TRAILER_KIND" ]] || return 1
  if [[ -n "${2:-}" ]]; then
    [[ "$AI_TRAILER_KIND" == "$2" ]]
    return
  fi
  [[ "$AI_TRAILER_KIND" == "$AI_TRAILER_KIND_SIGNOFF" ]] || ai_trailer_coauthors_enabled
}

# ai_trailer_lines [kind]: prints, trimmed and in order, the lines of the
# message on stdin that ai_trailer_line_matches accepts.
ai_trailer_lines() {
  local line
  while IFS= read -r line || [[ -n "$line" ]]; do
    if ai_trailer_line_matches "$line" "${1:-}"; then
      _ai_trailer_trim "${line//$'\r'/}"
      printf '%s\n' "$AI_TRAILER_TRIMMED"
    fi
  done
}

# ai_trailer_strip_file <file>: removes the matching lines from <file> and
# prints each removed line. A blank line the removal leaves doubled, or
# trailing at the end, goes with it. A file with nothing to remove is not
# written. Exit 1 only when the file cannot be read or written.
ai_trailer_strip_file() {
  local file="$1" line blank last_blank=1 dropped=0 removed=0 count=0 i
  local -a kept=()
  [[ -r "$file" ]] || return 1
  while IFS= read -r line || [[ -n "$line" ]]; do
    if ai_trailer_line_matches "$line"; then
      _ai_trailer_trim "${line//$'\r'/}"
      printf '%s\n' "$AI_TRAILER_TRIMMED"
      dropped=1
      removed=1
      continue
    fi
    blank=0
    [[ "$line" =~ ^[[:space:]]*$ ]] && blank=1
    if [[ "$blank" == 1 && "$dropped" == 1 && "$last_blank" == 1 ]]; then
      continue
    fi
    [[ "$blank" == 1 ]] || dropped=0
    kept[count]="$line"
    count=$((count + 1))
    last_blank="$blank"
  done < "$file"
  [[ "$removed" == 1 ]] || return 0
  if [[ "$dropped" == 1 ]]; then
    while [[ "$count" -gt 0 && "${kept[count - 1]}" =~ ^[[:space:]]*$ ]]; do
      count=$((count - 1))
    done
  fi
  {
    for ((i = 0; i < count; i++)); do
      printf '%s\n' "${kept[i]}"
    done
  } > "$file" || return 1
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  case "${1:-}" in
    lines) ai_trailer_lines "${2:-}" ;;
    strip) ai_trailer_strip_file "${2:?usage: ai-trailers.sh strip <file>}" ;;
    is-tool) ai_trailer_is_tool "${2:-}" ;;
    *)
      echo "usage: ai-trailers.sh lines [signoff|attribution] | strip <file> | is-tool <identity>" >&2
      exit 2 ;;
  esac
fi
