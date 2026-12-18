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

# Filter a new server's process environment, and mask values in the global
# environment of an already-running server without changing other sessions.
contributor_agent_tmux_new_session() {
  local name
  local -a mask=()
  for name in "${contributor_relay_only_env[@]}"; do
    mask+=(-e "${name}=")
  done
  contributor_agent_exec tmux new-session "$@" "${mask[@]}"
}

contributor_agent_pane_command() {
  local cwd=$1 launch='cd -- "$1" && '"$2" name
  local -a clean=(env)
  for name in "${contributor_relay_only_env[@]}"; do
    clean+=(-u "$name")
  done
  # The pane's default shell only needs to invoke env; Bash interprets the launch.
  printf "%s bash -c '%s' bash '%s'" "${clean[*]}" "${launch//\'/\'\\\'\'}" "${cwd//\'/\'\\\'\'}"
}
