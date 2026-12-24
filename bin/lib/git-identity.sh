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
  git config --global init.templateDir "$template"
}
