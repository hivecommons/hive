# Shared with contributor-relay.js. Keep the parent launcher and relay intact.
read -r -a contributor_relay_only_env < "${BASH_SOURCE[0]%/*}/contributor-relay-only-env.txt"

contributor_agent_exec() (
  unset "${contributor_relay_only_env[@]}"
  "$@"
)

contributor_agent_require_tmux() {
  local version
  version=$(tmux -V 2>/dev/null) || version=unavailable
  if [[ "$version" =~ ^tmux[[:space:]]+(next-)?([0-9]+)\.([0-9]+) ]] &&
    (( BASH_REMATCH[2] > 3 || (BASH_REMATCH[2] == 3 && BASH_REMATCH[3] >= 2) )); then
    return 0
  fi
  printf 'ERROR: Interactive contributors require tmux 3.2+ to mask relay credentials (found %s).\n' "$version" >&2
  return 1
}

# Filter a new server's process environment, mask the new session, and
# remove relay-only values from any pre-existing server's global environment.
contributor_agent_tmux_new_session() {
  local name
  local -a mask=()
  for name in "${contributor_relay_only_env[@]}"; do
    mask+=(-e "${name}=")
  done
  contributor_agent_exec tmux new-session "$@" "${mask[@]}" || return
  for name in "${contributor_relay_only_env[@]}"; do
    contributor_agent_exec tmux set-environment -gu "$name" || return
  done
}

contributor_agent_pane_command() {
  # The launch argument must be a single simple command, as supplied by both launchers.
  # exec env: the CLI replaces bash (older bash forks it), and env accepts the
  # VAR=value words at the front of AGENT_LAUNCH_CMD.
  local cwd=$1 launch='cd -- "$1" && exec env '"$2" name
  local -a clean=(env)
  for name in "${contributor_relay_only_env[@]}"; do
    clean+=(-u "$name")
  done
  # The pane's default shell only needs to invoke env; Bash interprets the launch.
  printf "%s bash -c '%s' bash '%s'" "${clean[*]}" "${launch//\'/\'\\\'\'}" "${cwd//\'/\'\\\'\'}"
}

# hivecommons/hive#25110: HIVE_LITELLM_API_KEY stays with the relay, so an
# operator who set only that key now gives Claude no inference key.
contributor_agent_warn_litellm_key() {
  if [[ -n "${HIVE_LITELLM_API_KEY:-}" && -z "${ANTHROPIC_API_KEY:-}" && -z "${ANTHROPIC_AUTH_TOKEN:-}" ]]; then
    printf '%s\n' \
      "WARNING: HIVE_LITELLM_API_KEY is set but ANTHROPIC_API_KEY is not set." \
      "  Claude Code no longer receives HIVE_LITELLM_API_KEY for inference (hivecommons/hive#25110)." \
      "  If your LiteLLM proxy requires a key, export ANTHROPIC_API_KEY as well (ANTHROPIC_AUTH_TOKEN if it takes a bearer token)." >&2
  fi
  return 0
}
