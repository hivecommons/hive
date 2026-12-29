# shellcheck shell=bash
# review-turn-env.sh - the GitHub environment of a REVIEW turn
# (hivecommons/hive#27876). Sourced by bin/reviewer-farm.sh.
#
# A review turn reads a pull request whose author controls its text, and it has
# nothing to write on GitHub: the pull request comes from hive-pr-read.sh and
# the verdict goes to the hive. So its agent does not get the worker's GitHub
# login (gh, the git credential helper, SSH), which could push, comment or
# relabel.
#
#   HIVE_REVIEW_TURN_TOKEN_FILE  optional: a file holding a READ-ONLY GitHub
#                                token of the same login. The turn's gh, git and
#                                hive commands use it. Unset: no GitHub login.
#
# This removes the login from what the turn's gh and git take from the
# environment and from the system and user git config. It is not a sandbox:
# git still reads ~/.netrc by itself (it has no setting to ignore it), a
# repository's own .git/config can hold a URL with a token in it, and a proxy
# URL with credentials is kept, since the turn may need the proxy. A process of
# the same user can also open a credential file, including the worker's token
# file, which the turn is told about for its hive commands unless a read-only
# one is set. So the worker's own token should be read-only too.

# Stored as the turn's "token" when there is none. gh reads the OS keyring when
# its config names no token, so the turn's config must name one.
REVIEW_TURN_NO_LOGIN="review-turn-has-no-github-login"

# review_turn_token_ok - a configured read-only token must be usable. There is
# no fallback to the worker's login.
review_turn_token_ok() {
  [[ -n "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]] || return 0
  if [[ ! -r "$HIVE_REVIEW_TURN_TOKEN_FILE" || -z "$(tr -d '\r\n' <"$HIVE_REVIEW_TURN_TOKEN_FILE" 2>/dev/null)" ]]; then
    echo "review-turn: HIVE_REVIEW_TURN_TOKEN_FILE '$HIVE_REVIEW_TURN_TOKEN_FILE' is missing, unreadable or empty" >&2
    return 1
  fi
}

# review_turn_git_ok - an older git ignores GIT_CONFIG_GLOBAL without a word,
# which would leave the real ~/.gitconfig and its logins in the turn.
review_turn_git_ok() {
  local v major minor
  v="$(git version 2>/dev/null)"
  v="${v#git version }"
  major="${v%%.*}"
  v="${v#*.}"
  minor="${v%%.*}"
  if [[ "$major" =~ ^[0-9]+$ && "$minor" =~ ^[0-9]+$ ]] &&
    ((10#$major > 2 || (10#$major == 2 && 10#$minor >= 32))); then
    return 0
  fi
  echo "review-turn: git 2.32 or newer is needed to keep the git login out of a review turn" >&2
  return 1
}

_review_turn_git_config() {
  local n="${GIT_CONFIG_COUNT:-0}"
  export "GIT_CONFIG_KEY_${n}=$1"
  export "GIT_CONFIG_VALUE_${n}=$2"
  export GIT_CONFIG_COUNT=$((n + 1))
}

# _review_turn_git_file <out> - copy the system, user and environment
# (GIT_CONFIG_*) git config without the entries that log git in, and make the
# copy the only one of those git reads. No later setting overrides an insteadOf
# rule, so one that carries a token has to be left out of the file.
# GIT_CONFIG_GLOBAL needs git 2.32.
_review_turn_git_file() {
  local out="$1" scope entry key value
  : >"$out" || return 1
  while IFS= read -r -d '' scope && IFS= read -r -d '' entry; do
    [[ "$scope" == system || "$scope" == global || "$scope" == command ]] || continue
    key="${entry%%$'\n'*}"
    value=true
    [[ "$entry" != *$'\n'* ]] || value="${entry#*$'\n'}"
    case "$key" in
      include.* | includeif.* | credential.* | core.askpass) continue ;;
      http.*extraheader | http.*cookiefile) continue ;;
      url.*://*@*) continue ;;
    esac
    git config -f "$out" --add "$key" "$value" || return 1
  done < <(git config --list --show-scope --includes -z 2>/dev/null)
  export GIT_CONFIG_GLOBAL="$out" GIT_CONFIG_NOSYSTEM=1
  unset GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS
}

# review_turn_env <dir> - rewrite THIS process's environment for one review
# turn, so call it only in the subshell that execs the agent. <dir> is the
# worker's private directory for the turn's gh config and token.
review_turn_env() {
  local dir="$1" token="$REVIEW_TURN_NO_LOGIN" host hosts="github.com"
  review_turn_git_ok && review_turn_token_ok || return 1
  [[ -z "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]] || token="$(tr -d '\r\n' <"$HIVE_REVIEW_TURN_TOKEN_FILE")"
  [[ -z "${GH_HOST:-}" || "$GH_HOST" == "github.com" ]] || hosts+=" $GH_HOST"

  rm -rf "$dir"
  (
    umask 077
    mkdir -p "$dir/gh" &&
      printf '%s\n' "$token" >"$dir/token" &&
      printf 'version: "1"\n' >"$dir/gh/config.yml" &&
      for host in $hosts; do
        printf '%s:\n    oauth_token: %s\n    user: review-turn\n    users:\n        review-turn:\n            oauth_token: %s\n' \
          "$host" "$token" "$token"
      done >"$dir/gh/hosts.yml"
  ) || return 1

  # COPILOT_GITHUB_TOKEN stays on purpose: a copilot backend signs in to its
  # model with it, and agent-env-scrub.sh drops it from the agent's commands.
  unset GH_TOKEN GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN \
    GITHUB_PAT HIVE_GITHUB_TOKEN SSH_AUTH_SOCK GIT_ASKPASS SSH_ASKPASS
  export GH_CONFIG_DIR="$dir/gh"
  export GH_PROMPT_DISABLED=1
  # The gh wrapper and git-credential-hive.sh read this file, and a set path
  # keeps agent-launch.sh from logging gh in with a token from the hive config.
  export HIVE_AGENT_TOKEN_CACHE="$dir/token"
  export GIT_TERMINAL_PROMPT=0
  export GIT_SSH_COMMAND=false
  _review_turn_git_file "$dir/gitconfig" || return 1

  # Empty values clear the helpers, headers, cookie files and askpass program
  # that a repository's own config added.
  _review_turn_git_config core.askPass ""
  _review_turn_git_config credential.helper ""
  _review_turn_git_config http.extraheader ""
  _review_turn_git_config http.cookiefile ""
  # git takes these from the narrowest matching http.<url> key, so the resets
  # for every URL and for a host do not reach one set for an owner or
  # repository: clear each key configured where the worker stands by name. A key
  # set only in the config of another checkout is not seen here.
  local key
  while IFS= read -r key; do
    _review_turn_git_config "$key" ""
  done < <(git config --name-only --get-regexp '^http\..+\.(extraheader|cookiefile)$' 2>/dev/null | sort -u)
  for host in $hosts; do
    _review_turn_git_config "credential.https://$host.helper" ""
    _review_turn_git_config "http.https://$host/.extraheader" ""
    _review_turn_git_config "http.https://$host/.cookiefile" ""
    _review_turn_git_config "url.https://$host/.insteadOf" "git@$host:"
    _review_turn_git_config "url.https://$host/.insteadOf" "ssh://git@$host/"
    if [[ -n "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]]; then
      # shellcheck disable=SC2016 # git's shell expands this, not this one
      _review_turn_git_config "credential.https://$host.helper" \
        '!f() { test "$1" = get && printf "username=x-access-token\npassword=%s\n" "$(cat "$HIVE_AGENT_TOKEN_CACHE")"; }; f'
    fi
  done
}

# review_turn_prompt_note - what an agent with no GitHub login is told, so a
# turn does not burn itself trying to authenticate.
review_turn_prompt_note() {
  cat <<NOTE
No GitHub login in this turn (this overrides any instruction above about gh):
- A review only reads, so this turn holds no GitHub login, on purpose: gh calls
  fail and nothing can be pushed, commented or labelled. Do not try to log in
  and do not look for a token.
- The hive commands named above work unchanged.
- A public repository can still be read without a login:
    git clone https://github.com/<owner>/<repo>
    curl -sS https://api.github.com/repos/<owner>/<repo>/...
- If the review needs something you cannot read, say so in the review; do not
  work around it.
NOTE
}
