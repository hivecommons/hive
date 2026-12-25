#!/bin/bash
# git-identity.sh: the commit identity a contributor's agent uses.
# Sourced by the Justfile contribute-hive local branch (local mode) and by
# bin/contributor-agent.sh (container mode). Defines functions only.
#
# Container mode writes user.name/user.email into the container's own global
# git config (configure_container_git_identity below). Local mode runs on the contributor's
# host, so it must not touch that config, and before hivecommons/hive#22728 it
# set nothing at all: on a host with no global identity every task's first
# commit failed with "Author identity unknown" and the agent then picked an
# identity of its own (and wrote it into the clone's shared .git/config).

# local_git_identity_vars <dir> <github-id> <github-login>
#
# Prints one VAR=value line per GIT_AUTHOR_*/GIT_COMMITTER_* variable the agent
# needs, derived from the authenticated GitHub account: name <login>, email
# <id>+<login>@users.noreply.github.com (GitHub's noreply form, which the DCO
# check accepts for that account). Nothing is printed for a field the host
# already provides, either through git config as seen from <dir> or through an
# existing GIT_* environment variable, so a configured identity always wins.
# Prints nothing when the login is unknown or malformed.
local_git_identity_vars() {
  local dir="$1" id="$2" login="$3"
  local name email cfg_name cfg_email

  [[ "$login" =~ ^[A-Za-z0-9](-?[A-Za-z0-9])*$ ]] || return 0
  name="$login"
  if [[ "$id" =~ ^[0-9]+$ ]]; then
    email="${id}+${login}@users.noreply.github.com"
  else
    email="${login}@users.noreply.github.com"
  fi

  cfg_name="$(git -C "$dir" config --get user.name 2>/dev/null || true)"
  cfg_email="$(git -C "$dir" config --get user.email 2>/dev/null || true)"

  if [[ -z "$cfg_name" ]]; then
    [[ -n "${GIT_AUTHOR_NAME:-}" ]] || printf 'GIT_AUTHOR_NAME=%s\n' "$name"
    [[ -n "${GIT_COMMITTER_NAME:-}" ]] || printf 'GIT_COMMITTER_NAME=%s\n' "$name"
  fi
  if [[ -z "$cfg_email" ]]; then
    [[ -n "${GIT_AUTHOR_EMAIL:-}" ]] || printf 'GIT_AUTHOR_EMAIL=%s\n' "$email"
    [[ -n "${GIT_COMMITTER_EMAIL:-}" ]] || printf 'GIT_COMMITTER_EMAIL=%s\n' "$email"
  fi
}

# The placeholder bin/contributor-agent.sh exports as HIVE_CONTRIBUTOR_USERNAME
# when registration supplied no username. It is not a login: a real GitHub
# account named "unknown" exists, and commits authored as
# unknown@users.noreply.github.com are credited to it (hivecommons/hive#24909).
HIVE_PLACEHOLDER_LOGIN="unknown"

# container_git_identity <github-id> <github-login> <registered-username>
#
# Prints "<name> <email>" for a CONTAINER-mode contributor, or nothing when no
# real identity is known. The authenticated account (`gh api user`) wins, as in
# local mode: name <login>, email <id>+<login>@users.noreply.github.com. The
# registered username is a fallback only when it is a well-formed login and not
# the "unknown" placeholder.
container_git_identity() {
  local id="$1" login="$2" registered="$3"
  local re='^[A-Za-z0-9](-?[A-Za-z0-9])*$'

  if ! [[ "$login" =~ $re ]]; then
    id=""
    login=""
    if [[ "$registered" =~ $re && "$registered" != "$HIVE_PLACEHOLDER_LOGIN" ]]; then
      login="$registered"
    fi
  fi
  [[ -n "$login" ]] || return 0
  if [[ "$id" =~ ^[0-9]+$ ]]; then
    printf '%s %s\n' "$login" "${id}+${login}@users.noreply.github.com"
  else
    printf '%s %s\n' "$login" "${login}@users.noreply.github.com"
  fi
}

# configure_container_git_identity <registered-username>
#
# Writes the container's global user.name/user.email from
# container_git_identity, reading the authenticated account with `gh api user`
# (GH_TOKEN). user.useConfigOnly is always set, so git never invents an
# identity from the hostname. When no real identity is found, any existing
# global identity is removed (an older entrypoint wrote the "unknown"
# placeholder there), an error is printed, and it returns 1: commits then fail
# with "Author identity unknown" instead of being credited to a stranger.
configure_container_git_identity() {
  local registered="$1" gh_id="" gh_login="" identity

  read -r gh_id gh_login < <(timeout 20 gh api user --jq '"\(.id) \(.login)"' 2>/dev/null || true) || true
  identity="$(container_git_identity "$gh_id" "$gh_login" "$registered")"

  git config --global user.useConfigOnly true
  if [[ -z "$identity" ]]; then
    git config --global --unset-all user.name 2>/dev/null || true
    git config --global --unset-all user.email 2>/dev/null || true
    echo "ERROR: environment: no git identity for this contributor: the GitHub account could not be read (gh api user) and CONTRIBUTOR_USERNAME is not a real login. Commits and pushes will fail until GH_TOKEN or CONTRIBUTOR_USERNAME is set (hivecommons/hive#24909)." >&2
    return 1
  fi
  git config --global user.name "${identity%% *}"
  git config --global user.email "${identity#* }"
  echo "Git identity: ${identity%% *} <${identity#* }>"
}

# configure_container_commit_hook <hook-script>
#
# Installs <hook-script> as the commit-msg hook of every repository the
# container clones from here on (hivecommons/hive#26730). It goes through
# init.templateDir, not a global core.hooksPath: the latter would switch off
# the hooks a target repository installs for itself.
configure_container_commit_hook() {
  local hook="$1" template="${HOME}/.hive-git-template"

  mkdir -p "${template}/hooks" "${template}/info" || return 1
  # Start from git's own template so a clone still gets info/exclude.
  if [[ -d /usr/share/git-core/templates ]]; then
    cp -R /usr/share/git-core/templates/. "$template/" || return 1
  fi
  install -m 0755 "$hook" "${template}/hooks/commit-msg" || return 1
  # The hook reads its match list from the file beside it.
  install -m 0644 "$(dirname "$hook")/ai-trailers.sh" "${template}/hooks/ai-trailers.sh" || return 1
  git config --global init.templateDir "$template"
}

# The client-side hooks a worker's hook directory answers for. Each one runs
# bin/lib/agent-git-hook.sh, which does its own step for commit-msg and
# pre-push and then runs the repository's own hook of that name.
HIVE_AGENT_GIT_HOOK_NAMES="applypatch-msg pre-applypatch post-applypatch pre-commit pre-merge-commit prepare-commit-msg commit-msg post-commit pre-rebase post-checkout post-merge pre-push pre-auto-gc post-rewrite sendemail-validate post-index-change"

# Claude Code's own commit trailer and pull request footer, off for one launch:
# the --settings value of a worker that starts claude on a host whose settings
# file is not the hive's to write. Used only when the operator set
# HIVE_AGENT_STRIP_AI_COAUTHORS; by default the CLI's attribution is welcome.
# The keys are the ones the hub seeds (src/crux/agent/claude_attribution.go).
# shellcheck disable=SC2034  # read by the scripts that source this file
HIVE_CLAUDE_NO_ATTRIBUTION_SETTINGS='{"attribution":{"commit":"","pr":""},"includeCoAuthoredBy":false}'

# strip_ai_coauthors_enabled: exit 0 when HIVE_AGENT_STRIP_AI_COAUTHORS is
# true, 1, on or yes. Off by default: CONTRIBUTING.md welcomes a
# Co-authored-by or Assisted-by naming an agent, so the worker hooks, the lent
# push and the CLI attribution settings leave them alone unless the operator
# asks otherwise (src/docs/outbound-prose.md, "Worker git hooks").
strip_ai_coauthors_enabled() {
  case "$(printf '%s' "${HIVE_AGENT_STRIP_AI_COAUTHORS:-}" | tr '[:upper:]' '[:lower:]')" in
    true|1|on|yes) return 0 ;;
  esac
  return 1
}

# agent_git_hooks_env <hook-script> [hooks-dir]
#
# Prints the VAR=value lines that make every git command of a worker run
# <hook-script> (bin/lib/agent-git-hook.sh) as its hooks: one more
# GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> pair setting core.hooksPath to
# [hooks-dir], after any pair the environment already carries
# (hivecommons/hive#26730). It goes through the environment, not a config
# file: it reaches a clone that existed before the worker started, which
# init.templateDir does not, and leaves the host's own git config alone. The
# hook script runs the repository's own hooks afterwards, so they keep working.
#
# [hooks-dir] (default ~/.local/state/hive/git-hooks) is filled with one shim
# per name in HIVE_AGENT_GIT_HOOK_NAMES. Prints nothing and returns 1 when the
# script is missing or the directory cannot be written; prints nothing and
# returns 0 when HIVE_AGENT_AI_ATTRIBUTION_FILTER is off.
agent_git_hooks_env() {
  local hook="$1" dir="${2:-${XDG_STATE_HOME:-${HOME}/.local/state}/hive/git-hooks}"
  local name tmp count="${GIT_CONFIG_COUNT:-0}"

  [[ -f "$hook" ]] || return 1
  case "$(printf '%s' "${HIVE_AGENT_AI_ATTRIBUTION_FILTER:-}" | tr '[:upper:]' '[:lower:]')" in
    false|0|off|no) return 0 ;;
  esac
  hook="$(cd "$(dirname "$hook")" && pwd)/$(basename "$hook")" || return 1
  mkdir -p "$dir" || return 1
  dir="$(cd "$dir" && pwd)" || return 1
  for name in $HIVE_AGENT_GIT_HOOK_NAMES; do
    # Written beside the target and renamed, so a worker starting at the same
    # moment never runs a half-written shim.
    tmp="${dir}/.${name}.$$"
    printf '#!/bin/bash\nexec %q %q "$@"\n' "$hook" "$name" > "$tmp" || return 1
    chmod 0755 "$tmp" || return 1
    mv -f "$tmp" "${dir}/${name}" || return 1
  done
  [[ "$count" =~ ^[0-9]+$ ]] || count=0
  printf 'GIT_CONFIG_COUNT=%s\n' "$((count + 1))"
  printf 'GIT_CONFIG_KEY_%s=core.hooksPath\n' "$count"
  printf 'GIT_CONFIG_VALUE_%s=%s\n' "$count" "$dir"
}
