#!/bin/bash
# ai-trailers.sh: which commit message lines name an AI coding tool
# (hivecommons/hive#26730). The one shell copy of the match list: the worker
# git hooks (agent-git-hook.sh), the contributor container's commit-msg hook
# (contributor-commit-msg.sh), the relay's lent push (fix-push.js) and the
# pull request check (src/scripts/check-squash-signoff-attribution.sh) all
# read it from here. The Go copy is src/crux/prosefilter/attribution.go; a
# test there (TestShellAITrailerTwinIsExhaustive) compares every list and
# fails when the two disagree.
#
# Two kinds of line, with different rules:
#   - signoff: a Signed-off-by naming a tool or a model. Always matched. A
#     sign-off certifies origin under the DCO and a tool cannot do that
#     (CONTRIBUTING.md, "Multi-author and agent PRs": never add a bot
#     Signed-off-by).
#   - attribution: a Co-authored-by, Assisted-by or Generated-by naming a
#     tool or a model, or a line that is only a footer crediting one
#     ("Generated with <tool>" and the like). Matched unless
#     the operator sets HIVE_AGENT_STRIP_AI_COAUTHORS
#     (AI_TRAILER_COAUTHORS_ENV) to false, 0, off or no
#     (hivecommons/hive#28004): a squash merge copies these lines onto the
#     protected branch, where they cannot be removed.
# A tool is known by its name read as a whole phrase (_ai_trailer_name_kind),
# its own address (AI_TRAILER_TOOL_ADDRESSES) or its GitHub account in a
# noreply address (AI_TRAILER_TOOL_LOGINS). Every word of the name must be a
# tool's name, a word tools put beside it or a version, so a person is never
# matched by one word: "Claude Dupont", "Gemini Rossi" and somebody at an AI
# vendor's domain are people. A tool name that is also a given name (Claude)
# stands for the tool when it has no address, which a person's credit has -
# except in a trailer people do not credit each other with (Assisted-by,
# Generated-by), where "Claude" is the tool even with one.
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

# Words that name a tool wherever they stand in a name made only of the words
# below ("GPT-5 via Codex CLI").
AI_TRAILER_TOOL_WORD_RE='^(anthropic|copilot|codex|openai|(chat)?gpt[0-9a-z.]*|gemini|cursor|aider|goose|opencode|claudecode|cline|codewhale|grok|kiro|litellm|openclaw|openhands|qwen[0-9.]*|windsurf)$'

# Tool names that are also given names. Alone beside an address they are a
# person ("Claude <claude@example.com>").
AI_TRAILER_GIVEN_NAMES="claude|devin|jules"

# Words that beside a given name mean the tool, address or not ("Claude Code").
AI_TRAILER_PRODUCT_WORDS="code|cli|ai|agent|assistant|opus|sonnet|haiku|fable|instant"

# Words that say nothing alone but may stand in a tool's name.
AI_TRAILER_FILLER_WORDS="assist|bot|app|chat|desktop|web|model|llm|github|google|microsoft|amazon|aws|pro|flash|ultra|nano|mini|max|turbo|preview|latest|low|medium|high|xhigh|thinking|reasoning|sol|swe|coding|developer|action|actions|autofix|powered|a|an|and|by|in|the|using|via|with"

# Word pairs that name a tool only together, "|"-separated: "Amazon Q" is the
# tool, while "amazon" alone is a vendor's name and "q" alone says nothing.
# The Go twin (src/crux/prosefilter/attribution.go) reads the same pairs.
AI_TRAILER_TOOL_PAIRS="amazon q"

# A version or a model number: 5, 5.5, v2, 4o, 1m, o3, 20251001.
AI_TRAILER_VERSION_RE='^(v?[0-9]+([.][0-9]+)*[a-z]?|o[0-9]+)$'

# The exact addresses tools sign with. Whole vendor domains are not matched.
AI_TRAILER_TOOL_ADDRESSES="noreply@anthropic.com|claude@anthropic.com|noreply@openai.com|codex@openai.com|cursoragent@cursor.com|noreply@cursor.com|noreply@aider.chat|aider@aider.chat"

# GitHub accounts of tools, matched as the login of a GitHub noreply address.
AI_TRAILER_TOOL_LOGINS="copilot|copilot-swe-agent|copilot-swe-agent[bot]|copilot-pull-request-reviewer|copilot-pull-request-reviewer[bot]|claude[bot]|chatgpt-codex-connector[bot]|openai-codex[bot]|gemini-code-assist[bot]|google-labs-jules[bot]|devin-ai-integration[bot]|cursor[bot]|cursoragent|amazon-q-developer[bot]"

AI_TRAILER_GITHUB_NOREPLY_DOMAIN="users.noreply.github.com"

# The trailers that credit somebody.
AI_TRAILER_CREDIT_RE='^(co-?authored|assisted|generated)[- ]by[[:space:]]*:(.*)$'

# A "Generated with <tool>" footer: the whole line, with or without a leading
# emoji, a Markdown link or "This commit was". A quoted line is not one.
# Groups read by ai_trailer_line_kind: 5 is the verb, 7 what follows "with".
# A group added before either one shifts both.
AI_TRAILER_FOOTER_RE='^[^[:alnum:]`">]*((this|the)[[:space:]]+(commit|change|patch|code|message|pr|pull[[:space:]]+request)[[:space:]]+(was|is)[[:space:]]+)?(generated|created|made|written|built|authored)[[:space:]]+(with|by|using|via)[[:space:]]+(.*)$'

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

# _ai_trailer_name_kind <name>: sets AI_TRAILER_NAME_KIND to tool, given (a
# tool name that is also a given name, nothing else beside it that decides) or
# nothing (a person, or no tool at all). The caller has nocasematch on.
_ai_trailer_name_kind() {
  local name="$1" word prev="" given=0 tool=0 product=0 c
  local -a words
  AI_TRAILER_NAME_KIND=""
  # A Markdown link keeps its text; its target and a bare URL say nothing.
  while [[ "$name" =~ \]\([^\)]*\) ]]; do name="${name/"${BASH_REMATCH[0]}"/ }"; done
  while [[ "$name" =~ https?://[^[:space:]\)]* ]]; do name="${name/"${BASH_REMATCH[0]}"/ }"; done
  for c in '🤖' '(' ')' '[' ']' '{' '}' '/' ',' ':' ';' '+' '_' '-' '*' '|' '&' '@'; do
    name="${name//"$c"/ }"
  done
  read -r -a words <<< "$name" || true
  [[ "${#words[@]}" -gt 0 ]] || return 0
  for word in "${words[@]}"; do
    while [[ "$word" == *. ]]; do word="${word%.}"; done
    [[ -n "$word" ]] || continue
    if [[ "$word" =~ $AI_TRAILER_TOOL_WORD_RE ]]; then
      tool=1
    elif _ai_trailer_in "$word" "$AI_TRAILER_GIVEN_NAMES"; then
      given=1
    elif _ai_trailer_in "$prev $word" "$AI_TRAILER_TOOL_PAIRS"; then
      tool=1
    elif [[ "$word" =~ $AI_TRAILER_VERSION_RE ]] || _ai_trailer_in "$word" "$AI_TRAILER_PRODUCT_WORDS"; then
      product=1
    elif ! _ai_trailer_in "$word" "$AI_TRAILER_FILLER_WORDS"; then
      return 0
    fi
    prev="$word"
  done
  if [[ "$tool" == 1 || ( "$given" == 1 && "$product" == 1 ) ]]; then
    AI_TRAILER_NAME_KIND="tool"
  elif [[ "$given" == 1 ]]; then
    AI_TRAILER_NAME_KIND="given"
  fi
}

# ai_trailer_is_tool "<name> <<email>>" [assisted|footer]: exit 0 when the
# identity is a coding tool. The address is optional. "assisted" is for a
# trailer people do not credit each other with (Assisted-by, Generated-by):
# "Claude" there is the tool even with an address. "footer" is for free text,
# where only a name that is all tool counts.
ai_trailer_is_tool() {
  local value="$1" context="${2:-}" name email="" login had=0 rc=1
  local address_re='<([^<>]*)>' claude_re='^claude[[:space:]]+(code|opus|sonnet|haiku|fable|instant)([^a-z0-9_]|$)'
  shopt -q nocasematch && had=1
  shopt -s nocasematch
  value="${value//$'\t'/ }"
  value="${value//$'\r'/}"
  name="$value"
  if [[ "$value" =~ $address_re ]]; then
    email="${BASH_REMATCH[1]}"
    name="${value/"${BASH_REMATCH[0]}"/ }"
  fi
  _ai_trailer_trim "$email"
  email="$AI_TRAILER_TRIMMED"
  _ai_trailer_trim "$name"
  name="$AI_TRAILER_TRIMMED"
  _ai_trailer_name_kind "$name"
  if [[ "$AI_TRAILER_NAME_KIND" == tool ]] || [[ "$context" != footer && "$name" =~ $claude_re ]]; then
    rc=0
  elif [[ "$AI_TRAILER_NAME_KIND" == given ]] && [[ "$email" != *@* || ( "$context" == assisted && "$name" == claude ) ]]; then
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
  local line="${1//$'\r'/}" had=0 context="" value verb
  local signoff_re='^signed-off-by[[:space:]]*:(.*)$'
  AI_TRAILER_KIND=""
  shopt -q nocasematch && had=1
  shopt -s nocasematch
  _ai_trailer_trim "$line"
  line="$AI_TRAILER_TRIMMED"
  if [[ "$line" =~ $signoff_re ]]; then
    ai_trailer_is_tool "${BASH_REMATCH[1]}" && AI_TRAILER_KIND="$AI_TRAILER_KIND_SIGNOFF"
  elif [[ "$line" =~ $AI_TRAILER_CREDIT_RE ]]; then
    value="${BASH_REMATCH[2]}"
    [[ "${BASH_REMATCH[1]}" == co* ]] || context="assisted"
    ai_trailer_is_tool "$value" "$context" && AI_TRAILER_KIND="$AI_TRAILER_KIND_ATTRIBUTION"
  elif [[ "$line" =~ $AI_TRAILER_FOOTER_RE ]]; then
    verb="${BASH_REMATCH[5]}"
    value="${BASH_REMATCH[7]}"
    if ai_trailer_is_tool "$value" footer; then
      # "Written by Claude" can be a person; "Generated with Claude" is not.
      [[ "$AI_TRAILER_NAME_KIND" == given && "$verb" != generated ]] || AI_TRAILER_KIND="$AI_TRAILER_KIND_ATTRIBUTION"
    fi
  fi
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
