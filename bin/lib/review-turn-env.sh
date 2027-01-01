# shellcheck shell=bash
# review-turn-env.sh - the GitHub environment of a REVIEW turn
# (hivecommons/hive#27876). Sourced by bin/reviewer-farm.sh.
#
# A review turn reads a pull request whose author controls its text, and it has
# nothing to write on GitHub. So its agent gets no credential that can write:
# not the worker's GitHub login (gh, the git credential helper, SSH), and not
# the path of the worker's token file. It gets one of two things:
#
#   - HIVE_REVIEW_TURN_TOKEN_FILE set: the operator's READ-ONLY GitHub token of
#     the same login. The turn's gh, git and hive commands use it. A token that
#     GitHub says can write is refused.
#   - Unset (the default): a read-only broker (bin/clanker-broker.js, role
#     reviewer) that the worker runs on loopback for the length of the turn.
#     The broker holds the worker's token and adds it to what its allowlist
#     lets through: the hive's review routes, and reads and fetches of the one
#     repository under review. gh has no login in this mode.
#
# This removes the login from what the turn's gh and git take from the
# environment and from the system and user git config. It is not a sandbox:
# git still reads ~/.netrc by itself (it has no setting to ignore it), a
# repository's own .git/config can hold a URL with a token in it, and a proxy
# URL with credentials is kept, since the turn may need the proxy. A process of
# the same user can also go looking for a credential file, the worker's token
# file included. So the worker's own token should be read-only too, or the
# worker brokered from another pod (src/docs/clanker-isolation.md).

# Stored as the turn's gh "token" when it has none. gh reads the OS keyring when
# its config names no token, so the turn's config must name one.
REVIEW_TURN_NO_LOGIN="review-turn-has-no-github-login"
REVIEW_TURN_BROKER="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/clanker-broker.js"
REVIEW_TURN_BROKER_WAIT_TENTHS=100
REVIEW_TURN_PROBE_TIMEOUT_SEC=60
REVIEW_TURN_BROKER_PID=""
REVIEW_TURN_BROKER_PORT=""

# review_turn_scopes <token-file> - the OAuth scopes GitHub reports for the
# token, comma separated. Fails when GitHub does not say: a fine-grained token
# has no scopes, and GitHub may be out of reach. The token goes to curl on
# stdin and is never printed.
review_turn_scopes() {
  local api="https://api.github.com" headers
  [[ -z "${GH_HOST:-}" || "$GH_HOST" == "github.com" ]] || api="https://$GH_HOST/api/v3"
  api="${HIVE_REVIEW_TURN_SCOPE_API:-$api}" # test seam
  headers="$(printf 'header = "Authorization: Bearer %s"\n' "$(tr -d '\r\n' <"$1")" |
    curl -sS --max-time 10 --config - -o /dev/null -D - "$api/user" 2>/dev/null)" || return 1
  grep -qi '^x-oauth-scopes:' <<<"$headers" || return 1
  sed -n 's/^[Xx]-[Oo][Aa][Uu][Tt][Hh]-[Ss][Cc][Oo][Pp][Ee][Ss]:[[:space:]]*//p' <<<"$headers" | tr -d '\r '
}

# review_turn_token_ok - what a review turn is given must exist and be unable
# to write. GitHub reports the scopes of every token but a fine-grained one, so
# only that kind is taken on the operator's word: any other token without an
# answer is refused. There is no fallback to the worker's login.
review_turn_token_ok() {
  local scopes scope
  if [[ -z "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]]; then
    if ! command -v node >/dev/null 2>&1 || [[ ! -r "$REVIEW_TURN_BROKER" ]]; then
      echo "review-turn: a review turn is not given the worker's token, so it needs either node (for the read-only broker, $REVIEW_TURN_BROKER) or a read-only token in HIVE_REVIEW_TURN_TOKEN_FILE; this worker has neither" >&2
      return 1
    fi
    return 0
  fi
  if [[ ! -r "$HIVE_REVIEW_TURN_TOKEN_FILE" || -z "$(tr -d '\r\n' <"$HIVE_REVIEW_TURN_TOKEN_FILE" 2>/dev/null)" ]]; then
    echo "review-turn: HIVE_REVIEW_TURN_TOKEN_FILE '$HIVE_REVIEW_TURN_TOKEN_FILE' is missing, unreadable or empty" >&2
    return 1
  fi
  if ! scopes="$(review_turn_scopes "$HIVE_REVIEW_TURN_TOKEN_FILE")"; then
    if [[ "$(tr -d '\r\n' <"$HIVE_REVIEW_TURN_TOKEN_FILE")" == github_pat_* ]]; then
      echo "review-turn: the token in HIVE_REVIEW_TURN_TOKEN_FILE is fine-grained, and GitHub does not say what those may do; using it as the read-only token it is set as" >&2
      return 0
    fi
    echo "review-turn: GitHub did not say what the token in HIVE_REVIEW_TURN_TOKEN_FILE may do, so it may be able to write; not using it. Try again when GitHub answers, or unset the variable to use the read-only broker" >&2
    return 1
  fi
  while IFS= read -r scope; do
    case "$scope" in
      "" | read:* | user:email | copilot) ;;
      *)
        echo "review-turn: the token in HIVE_REVIEW_TURN_TOKEN_FILE can write (scope '$scope'); a review turn takes a read-only token. Unset the variable to use the read-only broker instead" >&2
        return 1
        ;;
    esac
  done < <(tr ',' '\n' <<<"$scopes")
}

# review_turn_ready - whether this machine can start a review turn at all.
review_turn_ready() { review_turn_git_ok && review_turn_token_ok; }

# review_turn_backend_ready <agent-bin> - whether the backend can sign in to its
# model from a review turn. Copilot can use the GitHub login a review turn does
# not get, so without a token of its own it is asked one small question here,
# in the turn's environment (call it after review_turn_env): with no login it
# exits non-zero at once.
review_turn_backend_ready() {
  local bin="${1:-}" pid watchdog rc=0
  [[ "$(basename "$bin")" == copilot* && -z "${COPILOT_GITHUB_TOKEN:-}" && ! -s /data/copilot-token-pat ]] || return 0
  "$bin" -p 'Reply with OK.' </dev/null >/dev/null 2>&1 &
  pid=$!
  (sleep "$REVIEW_TURN_PROBE_TIMEOUT_SEC" && kill -KILL "$pid") >/dev/null 2>&1 &
  watchdog=$!
  wait "$pid" 2>/dev/null || rc=$?
  kill "$watchdog" 2>/dev/null || true
  [[ "$rc" != 0 ]] || return 0
  echo "review-turn: Copilot cannot sign in from a review turn, which does not get GITHUB_TOKEN, GH_TOKEN or the worker's gh login. Set COPILOT_GITHUB_TOKEN to a fine-grained token with only the 'Copilot Requests' permission, or run 'copilot login' once as this user" >&2
  return 1
}

# review_turn_broker_start <dir> <owner/repo> <worker-token-file> - run the
# read-only broker for one turn. Sets REVIEW_TURN_BROKER_PID and _PORT, and
# leaves the turn's key for it in <dir>/key, and as a header line for curl in
# <dir>/header. The key must stay out of every URL and command line: any local
# user can read those with ps.
review_turn_broker_start() {
  local dir="$1" repo="$2" token_file="$3" tenths=0 api="" git_url="" proxy no_proxy_hosts=""
  if [[ -n "${GH_HOST:-}" && "$GH_HOST" != "github.com" ]]; then
    api="https://$GH_HOST/api/v3"
    git_url="https://$GH_HOST"
  fi
  # The broker reads its own proxy settings and refuses a NO_PROXY without one.
  proxy="${HIVE_BROKER_HTTPS_PROXY:-${HTTPS_PROXY:-${https_proxy:-}}}"
  [[ -z "$proxy" ]] || no_proxy_hosts="${HIVE_BROKER_NO_PROXY:-${NO_PROXY:-${no_proxy:-}}}"
  rm -rf "$dir"
  (
    umask 077
    mkdir -p "$dir" && od -An -N32 -tx1 /dev/urandom | tr -d ' \n' >"$dir/key" &&
      printf 'Authorization: Bearer %s\n' "$(cat "$dir/key")" >"$dir/header" && : >"$dir/log"
  ) || return 1
  [[ -s "$dir/key" ]] || return 1
  env -u HIVE_REVIEWER_TOKEN -u HIVE_BROKER_HIVE_TOKEN -u HIVE_BROKER_GITHUB_TOKEN \
    HIVE_BROKER_ROLE=reviewer HIVE_BROKER_REPOS="$repo" \
    HIVE_BROKER_LISTEN_HOST=127.0.0.1 HIVE_BROKER_LISTEN_PORT=0 \
    HIVE_BROKER_TASK_KEY_FILE="$dir/key" \
    HIVE_BROKER_HIVE_URL="${HIVE_URL:-http://127.0.0.1:8080}" \
    HIVE_BROKER_HIVE_TOKEN_FILE="$token_file" HIVE_BROKER_GITHUB_TOKEN_FILE="$token_file" \
    HIVE_BROKER_GITHUB_API_URL="${HIVE_BROKER_GITHUB_API_URL:-$api}" \
    HIVE_BROKER_GITHUB_GIT_URL="${HIVE_BROKER_GITHUB_GIT_URL:-$git_url}" \
    HIVE_BROKER_HTTPS_PROXY="$proxy" HIVE_BROKER_NO_PROXY="$no_proxy_hosts" \
    node "$REVIEW_TURN_BROKER" </dev/null >"$dir/log" 2>&1 &
  REVIEW_TURN_BROKER_PID=$!
  printf '%s\n' "$REVIEW_TURN_BROKER_PID" >"$dir/pid"
  while ((tenths++ < REVIEW_TURN_BROKER_WAIT_TENTHS)); do
    REVIEW_TURN_BROKER_PORT="$(sed -n 's/.* listening on 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$dir/log")"
    [[ -z "$REVIEW_TURN_BROKER_PORT" ]] || return 0
    kill -0 "$REVIEW_TURN_BROKER_PID" 2>/dev/null || break
    sleep 0.1
  done
  echo "review-turn: the read-only broker did not start: $(tail -n 1 "$dir/log")" >&2
  review_turn_broker_stop "$dir"
  return 1
}

# review_turn_broker_stop <dir> - end the turn's broker, or one that a killed
# worker left behind, and remove its key.
review_turn_broker_stop() {
  local pid
  pid="$(cat "$1/pid" 2>/dev/null || true)"
  if [[ "$pid" =~ ^[0-9]+$ && "$(ps -p "$pid" -o command= 2>/dev/null)" == *clanker-broker.js* ]]; then
    kill -KILL "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  REVIEW_TURN_BROKER_PID=""
  REVIEW_TURN_BROKER_PORT=""
  rm -rf "$1"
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

# review_turn_env <dir> [<broker-dir> <owner/repo>] - rewrite THIS process's
# environment for one review turn, so call it only in the subshell that execs
# the agent. <dir> is the worker's private directory for the turn's gh config
# and token. <broker-dir> names the broker started for the turn; the caller
# passes it whenever no read-only token is set.
review_turn_env() {
  local dir="$1" broker_dir="${2:-}" repo="${3:-}" broker_url="" token="$REVIEW_TURN_NO_LOGIN" host hosts="github.com"
  review_turn_git_ok || return 1
  if [[ -n "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]]; then
    [[ -s "$HIVE_REVIEW_TURN_TOKEN_FILE" && -r "$HIVE_REVIEW_TURN_TOKEN_FILE" ]] || return 1
    export HIVE_REVIEWER_TOKEN_FILE="$HIVE_REVIEW_TURN_TOKEN_FILE"
  else
    # Nothing to read or deliver with: refuse, never name the worker's token.
    [[ -s "$broker_dir/key" && -s "$broker_dir/header" && -n "$REVIEW_TURN_BROKER_PORT" ]] || return 1
    broker_url="http://127.0.0.1:$REVIEW_TURN_BROKER_PORT"
    export HIVE_REVIEWER_TOKEN_FILE="$broker_dir/key"
    export HIVE_URL="$broker_url/hive"
    export HIVE_REVIEW_GITHUB_API="$broker_url/github"
    export HIVE_REVIEW_GITHUB_HEADER="$broker_dir/header"
    # curl must reach the broker itself, whatever proxy the turn uses.
    export NO_PROXY="127.0.0.1${NO_PROXY:+,$NO_PROXY}" no_proxy="127.0.0.1${no_proxy:+,$no_proxy}"
  fi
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
    else
      # The repository under review is fetched through the broker, so a private
      # one can be read. Its name ends in .git here: a rule matches a prefix,
      # and a bare name would also match a sibling such as <repo>-docs.
      for key in "https://$host/$repo.git" "git@$host:$repo.git" "ssh://git@$host/$repo.git"; do
        _review_turn_git_config "url.$broker_url/git/$repo.git.insteadOf" "$key"
      done
    fi
  done
  # From the environment, so the key is in no URL git passes to its helpers.
  [[ -z "$broker_url" ]] || _review_turn_git_config "http.$broker_url/.extraheader" "$(cat "$broker_dir/header")"
}

# review_turn_model <agent-binary> [<custom-command>] - the model name a review
# turn's verdict carries: HIVE_REVIEW_MODEL, or for the default claude launch
# the model ANTHROPIC_MODEL pins in the worker's environment. Prints nothing
# when neither says for certain: a custom command or another binary, an alias
# such as "opus" (it has no version), sub-agents set to another model, or a
# value that is not a plain model id (an ARN holds an account number, and the
# name is posted in public).
review_turn_model() {
  local model="${HIVE_REVIEW_MODEL:-}" subagent
  if [[ -n "$model" || -n "${2:-}" || "$(basename "$1")" != "claude" ]]; then
    printf '%s' "$model"
    return 0
  fi
  # printenv, not the shell variable: one set but not exported by the worker's
  # config file never reaches claude.
  model="$(printenv ANTHROPIC_MODEL || true)"
  subagent="$(printenv CLAUDE_CODE_SUBAGENT_MODEL || true)"
  [[ -z "$subagent" || "$subagent" == "$model" ]] || return 0
  model="${model%%\[*}"
  [[ "$model" =~ ^[A-Za-z][A-Za-z0-9._-]*$ && "$model" == *[0-9]* ]] || return 0
  printf '%s' "$model"
}

# review_turn_prompt_note [<owner/repo>] - what the agent is told about its
# GitHub access, so a turn does not burn itself trying to authenticate.
review_turn_prompt_note() {
  if [[ -n "${HIVE_REVIEW_TURN_TOKEN_FILE:-}" ]]; then
    cat <<'NOTE'
Read-only GitHub login in this turn (this overrides any instruction above about gh):
- gh and git can read and cannot push, comment or label. The hive commands
  named above work unchanged.
NOTE
    return
  fi
  cat <<NOTE
No GitHub login in this turn (this overrides any instruction above about gh):
- A review only reads, so this turn holds no GitHub login, on purpose: gh calls
  fail and nothing can be pushed, commented or labelled. Do not try to log in
  and do not look for a token.
- The hive commands named above work unchanged.
- The repository under review can be read, also when it is private:
    git clone https://github.com/${1:-<owner>/<repo>}.git     (keep the .git)
    curl -sS -H @"\$HIVE_REVIEW_GITHUB_HEADER" "\$HIVE_REVIEW_GITHUB_API/repos/${1:-<owner>/<repo>}/..."
- Any other public repository can be cloned without a login.
- If the review needs something you cannot read, say so in the review; do not
  work around it.
NOTE
}
