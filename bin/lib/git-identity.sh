#!/bin/bash
# git-identity.sh: the commit identity a LOCAL-mode contributor's agent uses.
# Sourced by the Justfile contribute-hive local branch. Defines functions only.
#
# Container mode writes user.name/user.email into the container's own global
# git config (bin/contributor-agent.sh). Local mode runs on the contributor's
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
