# Shared with contributor-relay.js. Keep the parent launcher and relay intact.
read -r -a contributor_relay_only_env < "${BASH_SOURCE[0]%/*}/contributor-relay-only-env.txt"

contributor_agent_exec() (
  unset "${contributor_relay_only_env[@]}"
  "$@"
)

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
