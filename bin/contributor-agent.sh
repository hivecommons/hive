#!/bin/bash
# contributor-agent.sh — Entrypoint for the contributor container.
#
# 1. Detects which CLI backend is authenticated
# 2. Starts contributor-relay.js — ClankeR, the contributor relay (WebSocket client) — in the background
# 3. Launches the CLI agent in a tmux session
# 4. The relay feeds tasks into the tmux session and reports results
#
# Knowledge contract: ${HOME}/agent.md is created only after the hub returns a
# verified live knowledge export. If the export cannot be fetched or validated,
# the file is absent rather than populated with placeholder text.
#
# Environment (from ~/.config/hive/contributor.env):
#   HIVE_HUB                  — WebSocket URL; comma-separated URLs subscribe to multiple hubs
#   HIVE_REGISTRATION_TOKEN   — contributor's token; for multiple hubs, one comma-separated token
#                               per hub in the same order as HIVE_HUB
#   HIVE_COMMONS_STRATEGY     — commons hub routing strategy (e.g. "neediest"); optional
#   HIVE_CONTRIBUTOR_STRATEGY — alias for HIVE_COMMONS_STRATEGY; optional
#   AGENT_BACKEND             — preferred CLI backend

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
source "${SCRIPT_DIR}/lib/contributor-agent-env.sh"
CONFIG_DIR="${HOME}/.config/hive"
CONFIG_FILE="${CONFIG_DIR}/contributor.env"
TMUX_SESSION="contributor"

# Save env vars passed via docker -e (before config file overrides them)
_DOCKER_BACKEND="${AGENT_BACKEND:-}"
_DOCKER_MODEL="${AGENT_MODEL:-}"
_DOCKER_EFFORT="${AGENT_REASONING_EFFORT:-}"
_DOCKER_MAX_PARALLEL_FIXES="${HIVE_MAX_PARALLEL_FIXES:-}"
_DOCKER_FIX_PR_TIMEOUT_MS="${HIVE_FIX_PR_TIMEOUT_MS:-}"
_DOCKER_QUOTA_POOL_DIR="${HIVE_CONTRIBUTOR_QUOTA_POOL_DIR:-}"

# Load contributor config
if [[ -f "$CONFIG_FILE" ]]; then
  # shellcheck source=/dev/null
  source "$CONFIG_FILE"
fi

# `just contribute-hive` mounts the host's quota pool directory into the
# container and passes the mount point with -e. A contributor.env line names
# the HOST path, which does not exist in here, so the -e value must win or
# the relay and `just contribute-quota` on the host never meet.
if [[ -n "$_DOCKER_QUOTA_POOL_DIR" ]]; then
  export HIVE_CONTRIBUTOR_QUOTA_POOL_DIR="$_DOCKER_QUOTA_POOL_DIR"
fi
unset _DOCKER_QUOTA_POOL_DIR
if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_QUOTA_POOL_DIR:-}" == "1" ]]; then
  echo "HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=${HIVE_CONTRIBUTOR_QUOTA_POOL_DIR:-}"
  exit 0
fi

# Docker -e takes precedence over config file
export HIVE_HUB="${HIVE_HUB:-wss://hive.hivecommons.dev/contribute}"
# The hosted fleet moved apex from *.hive.kubestellar.io to
# *.hive.hivecommons.dev (2026-09-04); the old wildcard is no longer in the
# served certificate, so a contributor.env written before the move fails every
# TLS handshake. Relocate the apex in-memory (the per-hive label is kept) so
# the knowledge-export fetch below and the relay dial the live host, and say
# where the stale value lives. bin/contributor-relay.js applies the same rule.
relocate_retired_hive_hosts() {
  local hubs="$1"
  hubs="${hubs//.hive.kubestellar.io/.hive.hivecommons.dev}"
  hubs="${hubs//\/\/hive.kubestellar.io\//\/\/hive.hivecommons.dev\/}"
  printf '%s' "$hubs"
}
_RELOCATED_HUB="$(relocate_retired_hive_hosts "$HIVE_HUB")"
if [[ "$_RELOCATED_HUB" != "$HIVE_HUB" ]]; then
  echo "WARNING: HIVE_HUB=${HIVE_HUB} uses the retired hive.kubestellar.io domain; connecting to ${_RELOCATED_HUB} instead." >&2
  echo "         Update the HIVE_HUB line in ${CONFIG_FILE} (or re-run 'just contribute-setup') to silence this." >&2
  export HIVE_HUB="$_RELOCATED_HUB"
fi
unset _RELOCATED_HUB
if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_RELOCATE_HUB:-}" == "1" ]]; then
  echo "HIVE_HUB=${HIVE_HUB}"
  exit 0
fi
export HIVE_REGISTRATION_TOKEN="${HIVE_REGISTRATION_TOKEN:?Not registered — run 'just contribute-setup' first}"
# Export the commons routing strategy so a relay started here (not just one
# reloaded via SIGUSR1) honors HIVE_COMMONS_STRATEGY / HIVE_CONTRIBUTOR_STRATEGY
# from contributor.env from its first solicitation.
export HIVE_HUB_DISABLED="${HIVE_HUB_DISABLED:-}"
# Per-hive console diagnostics opt-in (#22606); unset keeps it off.
[[ -n "${HIVE_CONSOLE_DIAGNOSTICS:-}" ]] && export HIVE_CONSOLE_DIAGNOSTICS || true
[[ -n "${HIVE_COMMONS_STRATEGY:-}" ]] && export HIVE_COMMONS_STRATEGY || true
[[ -n "${HIVE_CONTRIBUTOR_STRATEGY:-}" ]] && export HIVE_CONTRIBUTOR_STRATEGY || true
HIVE_MAX_PARALLEL_FIXES="${_DOCKER_MAX_PARALLEL_FIXES:-${HIVE_MAX_PARALLEL_FIXES:-}}"
HIVE_FIX_PR_TIMEOUT_MS="${_DOCKER_FIX_PR_TIMEOUT_MS:-${HIVE_FIX_PR_TIMEOUT_MS:-}}"
[[ -n "$HIVE_MAX_PARALLEL_FIXES" ]] && export HIVE_MAX_PARALLEL_FIXES || true
[[ -n "$HIVE_FIX_PR_TIMEOUT_MS" ]] && export HIVE_FIX_PR_TIMEOUT_MS || true
export AGENT_BACKEND="${_DOCKER_BACKEND:-${AGENT_BACKEND:-claude}}"
export AGENT_MODEL="${_DOCKER_MODEL:-${AGENT_MODEL:-}}"
export AGENT_REASONING_EFFORT="${_DOCKER_EFFORT:-${AGENT_REASONING_EFFORT:-}}"
unset _DOCKER_MODEL _DOCKER_EFFORT
export HIVE_AGENT_SESSION="$TMUX_SESSION"
export HIVE_AGENT_ID="contributor"
export HIVE_CONTRIBUTOR_MODE="true"
export HIVE_CONTRIBUTOR_CLI="$AGENT_BACKEND"

# shellcheck source=lib/knowledge-export.sh
source "${SCRIPT_DIR}/lib/knowledge-export.sh"

# Task-delivery mode (kubestellar/hive#2538). "interactive" (default) launches
# the CLI in a tmux pane and the relay types tasks into it; "headless" skips the
# tmux/CLI launch entirely and the relay drives a one-shot CLI per task with no
# TTY — suitable for an unattended / future Kubernetes contributor (#2549).
# Only the two literals are accepted; anything else falls back to interactive.
CONTRIBUTOR_MODE="${CONTRIBUTOR_MODE:-interactive}"
# cline, opencode and openhands run headless only: the relay has no pane
# classifier for them. cline and opencode are listed in HEADLESS_ONLY_BACKENDS
# in contributor-relay.js; openhands is not (the launchers force its mode), so
# this entrypoint block is what makes openhands headless in the container.
if [[ "${AGENT_BACKEND:-}" == "cline" || "${AGENT_BACKEND:-}" == "opencode" || "${AGENT_BACKEND:-}" == "openhands" ]]; then CONTRIBUTOR_MODE="headless"; fi
if [[ "$CONTRIBUTOR_MODE" != "headless" ]]; then
  CONTRIBUTOR_MODE="interactive"
fi
export CONTRIBUTOR_MODE
# Username is extracted from contributor.env (set during registration)
export HIVE_CONTRIBUTOR_USERNAME="${CONTRIBUTOR_USERNAME:-unknown}"

# Source backends.conf before the downstream hook seam so hooks see the default
# backend helpers and can deliberately override them before backend detection.
BACKENDS_CONF="${SCRIPT_DIR}/../config/backends.conf"
if [[ -f "$BACKENDS_CONF" ]]; then
  # shellcheck source=../config/backends.conf disable=SC1091
  source "$BACKENDS_CONF"
elif [[ -f /usr/local/etc/hive/backends.conf ]]; then
  # shellcheck source=/usr/local/etc/hive/backends.conf disable=SC1091
  source /usr/local/etc/hive/backends.conf
fi

# Extension seam for downstream images (kubestellar/hive#2393 item 4). A derived
# image (e.g. projectbluefin/donate-clanker) can drop *.sh into
# /etc/hive/entrypoint.d/ and/or set HIVE_PRE_AGENT_HOOK to run setup here —
# after the full contributor env and default backend helpers are available,
# before backend detection and the tmux launch — WITHOUT forking this entrypoint
# and re-implementing the tmux wait/attach logic. Sourced (not exec'd) so hooks
# can export env the agent sees and can override backend_binary(),
# backend_perm_flag(), or other shell helpers without being clobbered later.
ENTRYPOINT_HOOK_DIR="${HIVE_ENTRYPOINT_HOOK_DIR:-/etc/hive/entrypoint.d}"
if [[ -d "$ENTRYPOINT_HOOK_DIR" ]]; then
  for _hook in "$ENTRYPOINT_HOOK_DIR"/*.sh; do
    [[ -r "$_hook" ]] || continue
    echo "Running entrypoint hook: $_hook"
    # shellcheck source=/dev/null
    source "$_hook"
  done
fi
if [[ -n "${HIVE_PRE_AGENT_HOOK:-}" ]]; then
  echo "Running HIVE_PRE_AGENT_HOOK"
  eval "$HIVE_PRE_AGENT_HOOK"
fi

# LiteLLM backend: Claude Code pointed at the contributor's own LiteLLM proxy.
# Claude uses ANTHROPIC_API_KEY for inference, not the relay's model-info key.
if [[ "$AGENT_BACKEND" == "litellm" ]]; then
  if [[ -z "${HIVE_LITELLM_ENDPOINT:-}" ]]; then
    echo "ERROR: AGENT_BACKEND=litellm but HIVE_LITELLM_ENDPOINT is not set."
    echo "Run: HIVE_LITELLM_ENDPOINT=https://your-litellm-host:4000 just contribute-setup litellm"
    exit 1
  fi
  export ANTHROPIC_BASE_URL="$HIVE_LITELLM_ENDPOINT"
  contributor_agent_warn_litellm_key
fi

# Local model server (#25051 H19): the launcher passes one endpoint, already
# rewritten to the container's host alias, and this maps it onto the backend's
# own base-URL variable. The key, when there is one, is a name-only -e.
if [[ -n "${HIVE_LOCAL_MODEL_ENDPOINT:-}" ]]; then
  case "$AGENT_BACKEND" in
    claude)
      export ANTHROPIC_BASE_URL="$HIVE_LOCAL_MODEL_ENDPOINT"
      if [[ -n "${HIVE_LOCAL_MODEL_KEY:-}" ]]; then export ANTHROPIC_API_KEY="$HIVE_LOCAL_MODEL_KEY"; fi
      ;;
    codex|opencode)
      export OPENAI_BASE_URL="$HIVE_LOCAL_MODEL_ENDPOINT"
      if [[ -n "${HIVE_LOCAL_MODEL_KEY:-}" ]]; then export OPENAI_API_KEY="$HIVE_LOCAL_MODEL_KEY"; fi
      ;;
    *)
      echo "ERROR: ${AGENT_BACKEND} has no base-URL route for a local model server (claude, codex and opencode have)."
      exit 1
      ;;
  esac
  unset HIVE_LOCAL_MODEL_KEY
fi

# ── Materialize a delivered Claude credential (#5103) ──
# A K8s contributor pod cannot mount the operator's ~/.claude, so `just
# contribute-k8s` ships the operator's logged-in .credentials.json base64-
# wrapped in one Secret-backed env var. Written before anything launches the
# CLI, with the strict mode claude expects; decoded to a temp file first so a
# corrupt value leaves no half-written credential behind. The variable is
# unset afterwards — the relay and CLI children have no reason to inherit a
# second copy of the credential in their environment.
# The marker beside the materialized file tells hive-quota-publisher this
# login is the launcher's own, so it may refresh an expired access token
# there (#23422); a stale marker from an earlier run is removed first so a
# credential this launcher did not write is never treated as its own.
rm -f "${HOME}/.claude/.credentials.json.hive-launcher" 2>/dev/null || true
if [[ -n "${HIVE_CLAUDE_CREDENTIALS_B64:-}" ]]; then
  mkdir -p "${HOME}/.claude"
  _cred_tmp="$(mktemp "${HOME}/.claude/.credentials.json.tmp.XXXXXX")"
  if printf '%s' "$HIVE_CLAUDE_CREDENTIALS_B64" | base64 -d > "$_cred_tmp" 2>/dev/null \
      && [[ -s "$_cred_tmp" ]]; then
    chmod 600 "$_cred_tmp"
    mv "$_cred_tmp" "${HOME}/.claude/.credentials.json"
    ( umask 077 && : > "${HOME}/.claude/.credentials.json.hive-launcher" )
    echo "Claude credential materialized from the delivered secret."
  else
    rm -f "$_cred_tmp"
    echo "WARNING: HIVE_CLAUDE_CREDENTIALS_B64 was set but did not decode to a non-empty file; ignoring it." >&2
  fi
  unset HIVE_CLAUDE_CREDENTIALS_B64 _cred_tmp
else
  # An isolated container (src/examples/contributor-isolated) keeps its own
  # login in a dedicated HOME volume that no host CLI shares, signed in once
  # with `claude auth login`. Its compose file opts in so the publisher may
  # refresh that login once the access token expires while idle (#25243).
  # Only a regular file owned by this uid is marked, never a symlink: a
  # mounted host ~/.claude stays the host CLI's to refresh (#7922, #22403).
  # Accepts the same truthy spellings as is_truthy (config/backends.conf),
  # which this launcher may run without, and names any other value instead of
  # silently ignoring it.
  _cred_opt_in=0
  case "${HIVE_CLAUDE_CREDENTIALS_CONTAINER_OWNED:-}" in
    1|true|TRUE|yes|YES|on|ON) _cred_opt_in=1 ;;
    ""|0|false|FALSE|no|NO|off|OFF) ;;
    *) echo "WARNING: HIVE_CLAUDE_CREDENTIALS_CONTAINER_OWNED=${HIVE_CLAUDE_CREDENTIALS_CONTAINER_OWNED} is not a recognized boolean; treating it as off." >&2 ;;
  esac
  if [[ "$_cred_opt_in" == "1" ]]; then
    _cred="${HOME}/.claude/.credentials.json"
    if [[ -f "$_cred" && ! -L "$_cred" && -O "$_cred" && ! -L "${HOME}/.claude" ]]; then
      ( umask 077 && : > "${_cred}.hive-launcher" )
      echo "Claude credential in this container's own HOME marked as launcher-owned."
    elif [[ ! -e "$_cred" && ! -L "$_cred" ]]; then
      # No Claude login in this HOME (e.g. a Codex-only setup): nothing to
      # mark, and nothing the operator needs to act on.
      :
    else
      echo "WARNING: HIVE_CLAUDE_CREDENTIALS_CONTAINER_OWNED is set but ${_cred} is not a regular file owned by this user; not marking it." >&2
    fi
    unset _cred
  fi
  unset _cred_opt_in
fi

if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_RESOLVE_BACKEND:-}" == "1" ]]; then
  echo "backend_binary=$(backend_binary "$AGENT_BACKEND")"
  echo "backend_perm_flag=$(backend_perm_flag "$AGENT_BACKEND")"
  exit 0
fi

if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_FETCH:-}" == "1" ]]; then
  AGENT_MD="${HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_DEST:-${HOME}/agent.md}"
  if [[ -n "${HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_URL:-}" ]]; then
    KNOWLEDGE_EXPORT_URLS=("$HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_URL")
    KNOWLEDGE_EXPORT_TOKENS=("${HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_TOKEN:-$HIVE_REGISTRATION_TOKEN}")
  else
    KNOWLEDGE_EXPORT_URLS=()
    while IFS= read -r KNOWLEDGE_EXPORT_URL; do
      KNOWLEDGE_EXPORT_URLS+=("$KNOWLEDGE_EXPORT_URL")
    done < <(hub_knowledge_export_urls "$HIVE_HUB")
    KNOWLEDGE_EXPORT_TOKENS=()
    while IFS= read -r KNOWLEDGE_EXPORT_TOKEN; do
      KNOWLEDGE_EXPORT_TOKENS+=("$KNOWLEDGE_EXPORT_TOKEN")
    done < <(hub_registration_tokens "$HIVE_REGISTRATION_TOKEN")
  fi
  for KNOWLEDGE_EXPORT_INDEX in "${!KNOWLEDGE_EXPORT_URLS[@]}"; do
    KNOWLEDGE_EXPORT_URL="${KNOWLEDGE_EXPORT_URLS[$KNOWLEDGE_EXPORT_INDEX]}"
    if fetch_knowledge_export "$KNOWLEDGE_EXPORT_URL" "$AGENT_MD" "$(knowledge_export_token_for_index "$KNOWLEDGE_EXPORT_INDEX")"; then
      echo "knowledge_fetch=installed from ${KNOWLEDGE_EXPORT_URL}"
      exit 0
    fi
    echo "knowledge_fetch=unavailable ${KNOWLEDGE_FETCH_REASON}" >&2
  done
  rm -f "$AGENT_MD"
  exit 1
fi

# The directory the interactive CLI is launched from. The comment above the
# tmux launch further down says why it is neither $HOME nor the workspace.
contributor_agent_cwd() {
  printf '%s\n' "${XDG_STATE_HOME:-${HOME}/.local/state}/hive/agent-cwd"
}

# Context filenames link_backend_knowledge can place in a directory. Used only
# to retire the container's old $HOME links (below); never a user's own file.
CONTAINER_KNOWLEDGE_LINK_NAMES=(CLAUDE.md AGENTS.md .goosehints .goose-instructions.md copilot-instructions.md COPILOT.md)

# link_container_knowledge BACKEND AGENT_MD AGENT_CWD
#
# Places the knowledge export where the container's CLI actually reads it.
#
# Interactive mode launches the CLI in AGENT_CWD (an empty, non-git
# directory under $HOME), so the context links go there, the same as
# `just contribute-hive local` does (Justfile). They used to go into $HOME.
# Claude still found ~/CLAUDE.md because it reads CLAUDE.md from every parent
# directory, but Codex reads AGENTS.md only from the git root down to its cwd
# (plus $CODEX_HOME/AGENTS.md, the user's own file, which Hive never writes),
# so a Codex contributor ran every task with none of the hive's knowledge.
# The backend's global files (~/.bob/AGENTS.md, the goose config seed,
# ~/.copilot) still go into $HOME.
#
# The old $HOME links are removed once the new ones exist, but only symlinks
# that point at this export: a CLI that walks parent directories (Claude, Pi)
# would otherwise load the same export twice, once from AGENT_CWD and once
# from $HOME.
#
# Headless mode is unchanged: the relay spawns that CLI in the workspace, not
# in AGENT_CWD, so its links stay in $HOME.
link_container_knowledge() {
  local backend="$1"
  local agent_md="$2"
  local agent_cwd="$3"
  local name link target

  if [[ "${CONTRIBUTOR_MODE:-interactive}" == "headless" || "$agent_cwd" == "$HOME" ]]; then
    link_backend_knowledge "$backend" "$agent_md" "$HOME"
    return
  fi

  mkdir -p "$agent_cwd"
  link_backend_knowledge "$backend" "$agent_md" "$agent_cwd" "$HOME"

  for name in "${CONTAINER_KNOWLEDGE_LINK_NAMES[@]}"; do
    link="${HOME}/${name}"
    [[ -L "$link" ]] || continue
    target="$(readlink "$link")"
    if [[ "$target" == "$agent_md" || "$target" == "${HOME}/agent.pi-context.md" ]]; then
      rm -f "$link"
    fi
  done
}

if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_LINK_KNOWLEDGE:-}" == "1" ]]; then
  # With KNOWLEDGE_LINK_DIR set, call link_backend_knowledge directly, as
  # `just contribute-hive local` does. Without it, run the container path.
  if [[ -n "${HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_LINK_DIR:-}" ]]; then
    link_backend_knowledge "$AGENT_BACKEND" "${HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_DEST:-${HOME}/agent.md}" "$HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_LINK_DIR"
  else
    link_container_knowledge "$AGENT_BACKEND" "${HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_DEST:-${HOME}/agent.md}" "$(contributor_agent_cwd)"
  fi
  exit 0
fi

validate_pi_selection() {
  if [[ "${AGENT_MODEL:-}" == mlx/* ]]; then
    node "${SCRIPT_DIR}/mlx-backend.js" check "${AGENT_MODEL}" --endpoint-only >&2 || return
  fi
  node "${SCRIPT_DIR}/pi-backend.js" "${AGENT_MODEL:-}"
}

if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_PI_SELECTION:-}" == "1" ]]; then
  validate_pi_selection
  exit $?
fi

codex_auth_file() {
  local codex_home="${CODEX_HOME:-${HOME}/.codex}"
  echo "${codex_home}/auth.json"
}

codex_auth_json_has_credentials() {
  local auth_file="$1"
  python3 - "$auth_file" <<'PY'
import json
import sys
from pathlib import Path

try:
    data = json.loads(Path(sys.argv[1]).read_text())
except Exception:
    sys.exit(1)

if not isinstance(data, dict):
    sys.exit(1)

def nonempty_string(value):
    return isinstance(value, str) and bool(value.strip())

tokens = data.get("tokens")
if isinstance(tokens, dict):
    for key in ("access_token", "refresh_token", "id_token"):
        if nonempty_string(tokens.get(key)):
            sys.exit(0)

for key in ("OPENAI_API_KEY", "api_key", "openai_api_key"):
    if nonempty_string(data.get(key)):
        sys.exit(0)

sys.exit(1)
PY
}

codex_is_authenticated() {
  local auth_file
  if [[ -n "${CODEX_API_KEY:-}" || -n "${OPENAI_API_KEY:-}" ]]; then
    return 0
  fi
  auth_file="$(codex_auth_file)"
  [[ -f "$auth_file" ]] && codex_auth_json_has_credentials "$auth_file"
}

# Detect CLI authentication
detect_cli() {
  local backend="$1"
  local cmd
  cmd=$(backend_binary "$backend" 2>/dev/null || echo "$backend")

  if ! command -v "$cmd" &>/dev/null; then
    echo "NOT_INSTALLED"
    return
  fi

  case "$backend" in
    cline)
      if "${HIVE_CLINE_RUNNER:-crux}" cline-turn --model "${AGENT_MODEL:-}" --check >/dev/null 2>&1; then
        echo "UNVERIFIED"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    claude)
      if claude --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
      ;;
    litellm)
      # Auth is the LiteLLM endpoint/key, not a claude login — binary presence is enough
      if claude --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
      ;;
    copilot)
      if copilot --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
      ;;
    bob)
      # `bob --version` exits 0 with no key at all, so probing the binary
      # alone would report OK for a CLI the entrypoint then refuses to start
      # (backend_bob_prepare_env requires the key). Probe the credential bob
      # documents: the BOB_API_KEY env (BOBSHELL_API_KEY is the 1.x alias
      # the entrypoint fills in both directions).
      if ! bob --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${BOB_API_KEY:-}" || -n "${BOBSHELL_API_KEY:-}" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    goose)
      if goose --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
      ;;
    codex)
      if ! codex --version &>/dev/null; then
        echo "BROKEN"
      elif codex_is_authenticated; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    omp)
      # OMP supports several provider credential mechanisms. A version probe
      # proves only that the CLI is present, so do not claim authentication.
      if omp --version &>/dev/null; then echo "UNVERIFIED"; else echo "NOT_INSTALLED"; fi
      ;;
    pi)
      if pi --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
      ;;
    agy)
      if agy --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
      ;;
    opencode)
      if opencode --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
      ;;
    kilo)
      # Credentials are environment-only; never mount a whole Kilo home.
      if kilo --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
      ;;
    openhands)
      # `openhands --version` is an argparse version action: it exits 0 with
      # no credential at all, so the binary alone proves nothing. Probe the
      # credential the CLI itself documents: LLM_API_KEY (honoured with
      # --override-with-envs, which hive passes) or the persisted
      # ~/.openhands/agent_settings.json an interactive first run writes.
      if ! openhands --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${LLM_API_KEY:-}" || -s "${OPENHANDS_PERSISTENCE_DIR:-${HOME}/.openhands}/agent_settings.json" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    muse)
      # `muse --version` answers 0 with NO credential at all, so probing the
      # binary alone would report OK for a CLI that exits 1 on the first real
      # task. Check the credential muse itself documents: META_API_KEY (which
      # muse says "always takes priority over the account login") or the
      # auth.json `muse login` / `muse auth set` writes.
      if ! muse --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${META_API_KEY:-}" || -s "${HOME}/.config/muse/auth.json" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    omnigent)
      # `omnigent --version` is a Click version action: it exits 0 with
      # no credential at all, so the binary alone proves nothing. Probe the
      # credential Omnigent documents: ambient provider keys (ANTHROPIC_API_KEY,
      # OPENAI_API_KEY, GEMINI_API_KEY), Databricks auth (~/.databrickscfg,
      # DATABRICKS_TOKEN), or persisted session tokens (~/.omnigent/auth_tokens.json
      # or ~/.omnigent/config.yaml).
      if ! omnigent --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${ANTHROPIC_API_KEY:-}" || -n "${OPENAI_API_KEY:-}" || -n "${GEMINI_API_KEY:-}" || -n "${DATABRICKS_TOKEN:-}" || -n "${OMNIGENT_API_KEY:-}" || -s "${HOME}/.omnigent/auth_tokens.json" || -s "${HOME}/.omnigent/config.yaml" || -s "${HOME}/.databrickscfg" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    qwen)
      # `qwen --version` exits 0 with no credential selected, so probing the
      # binary alone would report OK for a CLI whose first one-shot run fails
      # with "No auth type is selected". Probe the documented credentials:
      # OPENAI_API_KEY / DASHSCOPE_API_KEY / QWEN_API_KEY env (the OpenAI
      # compatible path also takes --openai-api-key) or a non-empty
      # ~/.qwen/settings.json.
      if ! qwen --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${OPENAI_API_KEY:-}" || -n "${DASHSCOPE_API_KEY:-}" || -n "${QWEN_API_KEY:-}" || -s "${HOME}/.qwen/settings.json" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    crush)
      # `crush --version` exits 0 with no provider configured; a first run
      # then fails with "No providers configured". Probe the config file
      # crush itself reads (~/.config/crush/crush.json, see `crush dirs`)
      # or an ambient provider key.
      if ! crush --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -s "${HOME}/.config/crush/crush.json" || -n "${ANTHROPIC_API_KEY:-}" || -n "${OPENAI_API_KEY:-}" || -n "${GEMINI_API_KEY:-}" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    droid)
      # `droid --version` exits 0 with no credential; a first exec run then
      # fails with "Authentication failed... set a valid FACTORY_API_KEY".
      # Probe the documented env credential; a browser /login on the host
      # is the other supported path and is not probed here.
      if ! droid --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${FACTORY_API_KEY:-}" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    codewhale)
      # `codewhale --version` exits 0 with no provider key; a first exec run
      # fails at provider preflight naming the provider env var (default
      # deepseek: DEEPSEEK_API_KEY). Probe the common provider env vars or
      # a populated secret store (a failed fresh-HOME run creates neither
      # config nor secrets, so the directory existing is a real signal).
      if ! codewhale --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${DEEPSEEK_API_KEY:-}" || -n "${OPENAI_API_KEY:-}" || -n "${ANTHROPIC_API_KEY:-}" ]] || [[ -d "${HOME}/.codewhale/secrets" && -n "$(ls -A "${HOME}/.codewhale/secrets" 2>/dev/null)" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    kiro)
      # `kiro-cli --version` exits 0 logged out. Probe the documented env
      # credential or ask whoami (exit 1 logged out, verified against
      # 3.10.2). Do not probe config file existence: kiro-cli creates
      # settings and a data store even when logged out.
      if ! kiro-cli --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${KIRO_API_KEY:-}" ]] || kiro-cli whoami &>/dev/null; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    grok)
      # `grok --version` and `grok models` exit 0 with no credential. Probe
      # the documented resolution order: XAI_API_KEY env fallback or the
      # session token file a login writes (verified against 1.0.112).
      if ! grok --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${XAI_API_KEY:-}" || -s "${HOME}/.grok/auth.json" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    hermes)
      # `hermes --version` exits 0 with no provider configured; a first -z
      # run then fails with "No LLM provider configured". Probe the
      # documented credential sources: a provider env key, or the pooled
      # auth / env files under HERMES_HOME (default ~/.hermes). Presence is
      # not validity, matching the other env-key probes.
      if ! hermes --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${OPENROUTER_API_KEY:-}" || -n "${OPENAI_API_KEY:-}" || -n "${ANTHROPIC_API_KEY:-}" || -n "${GEMINI_API_KEY:-}" || -n "${DEEPSEEK_API_KEY:-}" || -s "${HERMES_HOME:-${HOME}/.hermes}/.env" || -s "${HERMES_HOME:-${HOME}/.hermes}/auth.json" ]]; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    openclaw)
      # `openclaw --version` exits 0 with no credential, and a no-key
      # `agent exec` run only fails after ~16-20 s, so neither is a probe.
      # Ask the CLI's own credential resolver instead: `openclaw models
      # status` (without --probe, so it stays a local read) lists every
      # effective auth source — stored profiles and provider env keys alike
      # — as `... effective=...` lines, and lists none when no
      # route-compatible source is configured (verified against 2026.12.13
      # with a fresh HOME: empty listing; OPENAI_API_KEY set:
      # `openai effective=env:...`). Its exit status is always 0, so the
      # listing is the signal, not the code.
      #
      # This passes when ANY provider has an effective credential, not
      # necessarily the provider the configured --model routes to: the only
      # verified output sample is the single `openai effective=env:...` line
      # above, and how a --model value maps to a listed provider is not
      # documented, so matching per provider would mean guessing the format.
      # A wrong-provider setup still fails at run time, bounded by the relay
      # startup deadline (HEADLESS_STREAMING_BACKENDS).
      #
      # The CLI is a Node program with a slow startup, so bound the probe
      # (20 s) where `timeout` exists; a probe that times out has printed no
      # effective= line and reports NOT_AUTHED.
      local -a openclaw_status=(openclaw models status)
      if command -v timeout &>/dev/null; then
        openclaw_status=(timeout 20 openclaw models status)
      fi
      if ! openclaw --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif "${openclaw_status[@]}" </dev/null 2>/dev/null | grep -q 'effective='; then
        echo "OK"
      else
        echo "NOT_AUTHED"
      fi
      ;;
    *)
      echo "UNKNOWN"
      ;;
  esac
}

if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_DETECT_CLI:-}" == "1" ]]; then
  contributor_agent_exec detect_cli "$AGENT_BACKEND"
  exit 0
fi

# seed_claude_config pre-answers the first-run gates Claude Code raises in
# ${HOME}/.claude.json, so none of them can park the tmux pane on a menu that
# nothing inside a container is there to answer. Mirrors the hub's
# inferenceUserConfigSeed (src/crux/agent/manager.go) and the same seed
# bin/test_backend_smoke.sh writes for its throwaway HOME.
#
# hasCompletedOnboarding matters for EVERY claude contributor, not just the
# API-key ones. Claude Code keeps authentication in two files and needs both:
# ${HOME}/.claude/.credentials.json holds the OAuth token, and
# ${HOME}/.claude.json holds the session state. A container that mounts a
# staged ${HOME}/.claude gets a perfectly good, unexpired credential — plus a
# ${HOME}/.claude.json the CLI writes for itself on first start, carrying
# oauthAccount but NOT hasCompletedOnboarding. The CLI then re-runs onboarding
# and draws "Select login method" on top of working credentials. That two-file
# split is documented for hub-side agents in
# src/crux/agent/claude_session_state.go (#4596); the contributor relay walks
# into the same wall from the other direction.
#
# This seeding used to run only for litellm, or for claude when an
# ANTHROPIC_API_KEY was delivered (#5103, the K8s contributor path).
# Subscription/OAuth claude — the default `just contribute-hive claude` path —
# matched neither branch, and so was the one configuration that never got the
# flag it needed most.
#
# The customApiKeyResponses half stays keyed on a key actually being present.
# It is stored both in full and as its last 20 chars because
# customApiKeyResponses matching differs across Claude Code versions.
seed_claude_config() {
  # Colima cannot bind-mount files, so an operator-supplied .claude.json
  # arrives as a copy in the hive config dir rather than as a mount. The merge
  # below runs after it and preserves whatever keys it carries.
  if [[ "$AGENT_BACKEND" == "claude" ]] && [[ -f "${CONFIG_DIR}/claude-config.json" ]]; then
    cp "${CONFIG_DIR}/claude-config.json" "${HOME}/.claude.json"
    chmod 600 "${HOME}/.claude.json"
  fi

  python3 - <<'SEEDEOF' 2>/dev/null || true
import json, os
p = os.path.join(os.path.expanduser('~'), '.claude.json')
d = {}
if os.path.exists(p):
    try:
        with open(p) as f:
            d = json.load(f)
    except Exception:
        d = {}
d['hasCompletedOnboarding'] = True
d['autoUpdates'] = False
d['installMethod'] = 'npm'
key = os.environ.get('ANTHROPIC_API_KEY', '')
if key:
    resp = d.setdefault('customApiKeyResponses', {'approved': [], 'rejected': []})
    approved = resp.setdefault('approved', [])
    for k in (key, key[-20:]):
        if k and k not in approved:
            approved.append(k)
with open(p, 'w') as f:
    json.dump(d, f, indent=2)
SEEDEOF
  chmod 600 "${HOME}/.claude.json" 2>/dev/null || true

  # Pre-accept Claude Code's "Bypass Permissions mode" consent (#19049). The
  # dialog's default selection is "No, exit", so a bare Enter from any dismissal
  # loop makes claude exit to the shell. The documented switch is the user-scope
  # setting skipDangerousModePermissionPrompt in ${HOME}/.claude/settings.json
  # (https://code.claude.com/docs/en/permission-modes). It is written only when
  # this launch already runs claude in bypass mode (the container's own
  # --dangerously-skip-permissions --permission-mode bypassPermissions): it
  # answers the prompt for a posture the relay already asked for and grants
  # nothing new. The file is merged, never replaced, so the contributor's own
  # staged keys (proxy env, model, permissions) survive; an unreadable file is
  # left untouched rather than overwritten.
  #
  # The same merge turns off Claude Code's commit and PR attribution on every
  # launch (hivecommons/hive#26730), with the keys the hub seeds for its own
  # agents (src/crux/agent/claude_attribution.go) and the same posture: only
  # when absent, so an explicit value in the contributor's settings wins.
  python3 - <<'SETTINGSEOF' 2>/dev/null || true
import json, os
d = os.path.join(os.path.expanduser('~'), '.claude')
p = os.path.join(d, 'settings.json')
settings = {}
if os.path.exists(p):
    try:
        with open(p) as f:
            settings = json.load(f)
    except Exception:
        raise SystemExit(0)
    if not isinstance(settings, dict):
        raise SystemExit(0)
if os.environ.get('SEED_CLAUDE_BYPASS_CONSENT') == '1':
    settings['skipDangerousModePermissionPrompt'] = True
settings.setdefault('attribution', {'commit': '', 'pr': ''})
settings.setdefault('includeCoAuthoredBy', False)
os.makedirs(d, exist_ok=True)
tmp = p + '.tmp'
with open(tmp, 'w') as f:
    json.dump(settings, f, indent=2)
os.chmod(tmp, 0o600)
os.replace(tmp, p)
SETTINGSEOF
}

if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_SEED_CLAUDE_CONFIG:-}" == "1" ]]; then
  seed_claude_config
  exit 0
fi

# A mode name or mistyped backend has no CLI to run locally and should
# be rejected before contacting any hive.
if [[ -n "${KNOWN_BACKENDS:-}" && " ${KNOWN_BACKENDS} " != *" ${AGENT_BACKEND} "* ]]; then
  echo "ERROR: $AGENT_BACKEND CLI not found."
  echo "'$AGENT_BACKEND' is not a supported backend. Supported: ${KNOWN_BACKENDS}"
  exit 1
fi

# goose gets no --model flag: it reads GOOSE_MODEL. The relay reports
# AGENT_MODEL to the hub first, so that is the model goose has to run.
if [[ "$AGENT_BACKEND" == "goose" && -n "${AGENT_MODEL:-}" ]]; then GOOSE_MODEL="$AGENT_MODEL"; fi

# Check the settings the CLI and relay will inherit before either starts.
# Direct container and Kubernetes launches have no host preflight.
export GOOSE_MODEL
node "${SCRIPT_DIR}/contributor-relay.js" --check-admission

echo "=== Hive Contributor Agent (ClankeR) ==="
echo "Hub:     $HIVE_HUB"
echo "Backend: $AGENT_BACKEND"
echo ""

# Pi has no official PI_PROVIDER/PI_MODEL environment contract. Hive accepts
# exactly one contributor preference, AGENT_MODEL=provider/model, and Pi itself
# resolves that canonical token. Validate before the relay authenticates so a
# missing/malformed selection cannot claim ready and fail only after assignment.
if [[ "$AGENT_BACKEND" == "pi" ]]; then
  if ! PI_SELECTION_JSON="$(validate_pi_selection)"; then
    echo "ERROR: Pi requires AGENT_MODEL=provider/model (for example, openai/gpt-5)."
    exit 1
  fi
  echo "Pi selection: ${PI_SELECTION_JSON}"
  while IFS= read -r name; do
    if [[ -n "$name" ]]; then unset "$name"; fi
  done < <(node "${SCRIPT_DIR}/pi-backend.js" --unselected-env-names "${AGENT_MODEL}")
fi

# Check CLI readiness
if [[ "$AGENT_BACKEND" == "cline" ]]; then
  if [[ -n "${HIVE_CLINE_PROVIDERS_B64:-}" ]]; then
    CLINE_SETTINGS="${HOME}/.cline/data/settings"
    mkdir -p "$CLINE_SETTINGS"
    (umask 077; printf '%s' "$HIVE_CLINE_PROVIDERS_B64" | base64 -d > "$CLINE_SETTINGS/providers.json") || exit 1
    chmod 600 "$CLINE_SETTINGS/providers.json"
    unset HIVE_CLINE_PROVIDERS_B64 CLINE_SETTINGS
  fi
  "${HIVE_CLINE_RUNNER:-crux}" cline-turn --model "${AGENT_MODEL:-}" --check || exit 1
fi
STATUS=$(contributor_agent_exec detect_cli "$AGENT_BACKEND")
case "$STATUS" in
  NOT_INSTALLED)
    echo "ERROR: $AGENT_BACKEND CLI not found."
    # Inside the contributor image "install it" is not something the operator
    # can do — the image is what ships the CLI, and the host copy that
    # `just contribute-setup` probed is not mounted. Say so, and print the
    # command that does run: local mode uses the host CLI (#7661). The
    # predicate is the root-owned marker src/Dockerfile.contributor bakes in,
    # the same one the codex sandbox probe keys off.
    if declare -F codex_inside_contributor_container >/dev/null 2>&1 \
        && codex_inside_contributor_container; then
      echo "$AGENT_BACKEND is not in the contributor image, so container mode cannot run it."
      echo "(Your host's $AGENT_BACKEND, if any, is not what the container sees.)"
      _UNCONFINED_VAR=""
      if declare -F unconfined_local_backend_env_var >/dev/null 2>&1; then
        _UNCONFINED_VAR="$(unconfined_local_backend_env_var "$AGENT_BACKEND")"
      fi
      if [[ -n "$_UNCONFINED_VAR" ]]; then
        echo "To run it with the host CLI instead (no sandbox — see docs/backend-setup.md):"
        echo "  ${_UNCONFINED_VAR}=1 just contribute-hive $AGENT_BACKEND local"
      else
        echo "To run it with the host CLI instead: just contribute-hive $AGENT_BACKEND local"
      fi
    else
      echo "Install it and try again."
    fi
    exit 1
    ;;
  NOT_AUTHED)
    if [[ "$AGENT_BACKEND" == "codex" ]]; then
      echo "ERROR: codex CLI is installed but not authenticated."
      echo "Run: CODEX_HOME=\${CODEX_HOME:-\$HOME/.codex} codex login --device-auth"
      exit 1
    else
      echo "WARNING: $AGENT_BACKEND CLI may not be authenticated."
      echo "You may need to log in. The agent will start and prompt if needed."
    fi
    ;;
  BROKEN)
    echo "ERROR: $AGENT_BACKEND CLI is installed but did not run successfully."
    exit 1
    ;;
  UNVERIFIED)
    echo "$AGENT_BACKEND CLI is installed; authentication remains unverified until its first request."
    ;;
  OK)
    if [[ "$AGENT_BACKEND" == "pi" ]]; then
      echo "pi CLI binary is present; authentication remains unverified until a request succeeds."
    else
      echo "$AGENT_BACKEND CLI detected and ready."
    fi
    ;;
esac

# Fail before an unattended Bob waits indefinitely for a key. Export both
# names for Bob 1.x/2.x compatibility without printing either value.
if [[ "$AGENT_BACKEND" == "bob" ]] && ! backend_bob_prepare_env; then
  echo "ERROR: backend 'bob' requires BOB_API_KEY (or legacy BOBSHELL_API_KEY) to be set."
  echo "  Get a key at https://bob.ibm.com (Scope: Inference), then:"
  echo "    export BOB_API_KEY=..."
  echo "  The key stays on your machine and is never sent to the hive."
  exit 1
fi

# Ensure metrics directory exists for gh-wrapper token injection
mkdir -p /var/run/hive-metrics 2>/dev/null || true

# Configure git credentials so push works (fork + PR model).
# GH_TOKEN is the contributor's personal token — enough to fork and push.
#
# It is expanded with a ":-" default because this script runs under `set -u`:
# an unset GH_TOKEN would otherwise abort the entrypoint here with
# "GH_TOKEN: unbound variable", before the CLI or the relay ever start.
# An absent token is a normal, supported state — `just contribute-run` passes
# -e GH_TOKEN="${GH_TOKEN}" and sets it to "" whenever `gh auth token` fails,
# and the hub also injects a per-task token over the WebSocket at dispatch
# time (task_assign.github_token -> injectGhToken). Only git push needs this
# helper, so an empty value must degrade rather than kill the container.
#
# Remote-task mode (hivecommons/hive#26330) skips the helper and the commit
# identity entirely: this pod is the TRUSTED half of the split — it runs the
# relay and no coding CLI, so nothing here pushes or commits, and the task
# pod that does holds no credential to put in a helper (its wrapper disables
# credential.helper on purpose). GH_TOKEN stays in this pod's environment for
# the relay's own gh calls (the pre-task fork sync).
if [[ "${HIVE_CONTRIBUTOR_REMOTE_TASKS:-}" != "1" ]]; then
CRED_HELPER="${HOME}/.git-credential-hive"
cat > "$CRED_HELPER" <<CRED
#!/bin/sh
# Git credential helper protocol: only respond to "get" requests
case "\$1" in
  get)
    echo "protocol=https"
    echo "host=github.com"
    echo "username=x-access-token"
    echo "password=${GH_TOKEN:-}"
    ;;
esac
CRED
chmod +x "$CRED_HELPER"
git config --global credential.helper "$CRED_HELPER"
# Commit identity: the authenticated account's GitHub noreply address, as in
# local mode. Never the "unknown" placeholder above: GitHub credits that to an
# unrelated real account, and the sign-off gate then fails the PR
# (hivecommons/hive#24909). With no real identity the container still starts
# (GH_TOKEN may legitimately be empty here), but git refuses to commit.
# shellcheck source=lib/git-identity.sh
source "${SCRIPT_DIR}/lib/git-identity.sh"
configure_container_git_identity "${CONTRIBUTOR_USERNAME:-}" || true
# One sign-off and no coding-tool co-author on the agent's commits
# (hivecommons/hive#26730).
configure_container_commit_hook "${SCRIPT_DIR}/lib/contributor-commit-msg.sh" ||
  echo "WARNING: environment: the commit-msg hook could not be installed; commit trailers will not be checked (hivecommons/hive#26730)." >&2
# The template above reaches only the clones made from here on. A clone left
# in the workspace by an earlier run, and a repository that sets its own
# core.hooksPath, are reached through the environment instead: the worker git
# hooks remove a tool's or a model's Signed-off-by at commit time, refuse a
# push that still carries one, and then run the repository's own hooks (the
# template's included).
if _hook_env="$(agent_git_hooks_env "${SCRIPT_DIR}/lib/agent-git-hook.sh")"; then
  while IFS= read -r _kv; do
    if [[ -n "$_kv" ]]; then export "${_kv?}"; fi
  done <<< "$_hook_env"
else
  echo "WARNING: environment: the worker git hooks could not be installed; a clone made before this launch keeps its old hooks (hivecommons/hive#26730)." >&2
fi
unset _hook_env _kv
fi

# Disable Claude auto-updates inside container (no npm write permission)
if [[ "$AGENT_BACKEND" == "claude" ]] && [[ -f "${HOME}/.claude.json" ]]; then
  python3 -c "
import json
p = '${HOME}/.claude.json'
with open(p) as f: d = json.load(f)
d['autoUpdates'] = False
d['installMethod'] = 'npm'
with open(p, 'w') as f: json.dump(d, f, indent=2)
" 2>/dev/null || true
fi

if [[ "$CONTRIBUTOR_MODE" == "interactive" ]] && ! contributor_agent_require_tmux; then
  exit 1
fi
contributor_agent_record_prs
trap contributor_agent_clear_prs EXIT

# Download agent knowledge base from hub, then refresh it every 10 minutes
AGENT_MD="${HOME}/agent.md"
knowledge_export_sync_start "$AGENT_MD"

# Make agent.md visible to the selected CLI backend, in the directory the CLI
# is launched from (HIVE_AGENT_CWD, exported here so the links and the launch
# below agree on it; see the comment at the launch for why it is this
# directory).
HIVE_AGENT_CWD="$(contributor_agent_cwd)"
export HIVE_AGENT_CWD
mkdir -p "$HIVE_AGENT_CWD"
link_container_knowledge "$AGENT_BACKEND" "$AGENT_MD" "$HIVE_AGENT_CWD"

# Prepare a concrete workspace directory for the agent (kubestellar/hive#2545).
# Previously the tmux session inherited the bare $HOME (/home/dev in the stock
# container) with no working directory prepared, while the assignment prompt's
# only repository instruction was a fork WITHOUT a clone
# ('gh repo fork ... --clone=false'). Nothing on either side promised the agent
# a real checkout, so a session could sit fully idle — no repo on disk, task
# slot still held — until a human intervened. HIVE_WORKSPACE_DIR gives the
# agent (and the assignment prompt built in contribute_ws.go) one fixed,
# known-to-exist directory to clone into; the tmux session itself is started
# rooted there via -c so any 'cd ~/workspace' step is redundant, not required.
export HIVE_WORKSPACE_DIR="${HIVE_WORKSPACE_DIR:-${HOME}/workspace}"
mkdir -p "$HIVE_WORKSPACE_DIR"

# Bob has no sandbox: write its host-state command denials (settings plus the
# PreToolUse guard hook) into the directories it works from (#24445). Fails
# closed; a Bob without them must not start unattended.
if [[ "$AGENT_BACKEND" == "bob" ]] && ! bob_local_guard_install "$HIVE_AGENT_CWD" "$HIVE_WORKSPACE_DIR"; then
  exit 1
fi

# Create the tmux session for the agent — INTERACTIVE mode only. In headless
# mode (kubestellar/hive#2538) the relay spawns a one-shot CLI per task and
# there is no persistent pane to attach to or type into, so we skip the session
# entirely rather than leave an idle tmux CLI sitting at a prompt.
if [[ "$CONTRIBUTOR_MODE" == "interactive" ]]; then
  tmux kill-session -t "$TMUX_SESSION" 2>/dev/null || true
  # hivecommons/hive#7866: nothing in the container advertises true colour —
  # neither the runtime's `run` line nor tmux exports COLORTERM — so every TUI
  # backend (omp, claude, codex) falls back to a flatter 256-colour palette than
  # the same CLI shows on the host. Export COLORTERM before the server starts so
  # the pane inherits it, and tell tmux to pass RGB through. Cosmetic only:
  # `capture-pane -p` output is colour-free, so the relay's pane reads are
  # unaffected. Honour an operator's own value if one is already set.
  export COLORTERM="${COLORTERM:-truecolor}"
  contributor_agent_tmux_new_session -d -s "$TMUX_SESSION" -c "$HIVE_WORKSPACE_DIR" -x 200 -y 50
  tmux set-option -s -a terminal-overrides ',*:Tc' 2>/dev/null || true
fi

# kubestellar/hive#4046: a long-lived tmux SERVER (this container can run one
# for its whole lifetime) keeps its own working directory, and every pane it
# forks afterward inherits it — even a pane started with an explicit, valid
# `-c`, if the server's own cwd is already gone. That is exactly the shape of
# directory HIVE_WORKSPACE_DIR is: agents clone into subdirectories of it
# (contribute_ws.go's assignment prompt), so pinning the launch's `cd` at
# HIVE_WORKSPACE_DIR itself would re-create the trap the moment that directory
# is ever removed and recreated out from under a still-running server. Use a
# dedicated directory instead — nothing in the task lifecycle deletes or
# recreates it — so the CLI always starts somewhere resolvable regardless of
# what happens to the workspace subtree underneath it; the CLI's own per-task
# `cd` into $HIVE_WORKSPACE_DIR/<repo> (per the assignment prompt) is unchanged.
#
# NOT $HOME. The requirement above is only "stable", and $HOME satisfies it, but
# the agent is launched with its backend's skip-permissions flag and runs
# unattended, so its cwd is where every relative `ls`, `grep -r`, `find .` and
# relative write lands by default. On the host (local mode) $HOME holds .ssh,
# .gnupg and the contributor's own registration token in
# .config/hive/contributor.env. Rooting an unattended agent there makes reaching
# them the path of least resistance. This is defence in depth, not a boundary —
# cwd grants nothing, the process runs as the user either way — but an empty
# dedicated directory costs nothing and is not a git repo, which is what keeps
# the agent from adopting its cwd as a checkout (#4168).
#
# HIVE_AGENT_CWD itself is exported above, before the knowledge export is
# linked into it, because that is where the CLI reads its context files.

# Start the contributor's own quota reading publisher (hivecommons/hive#10299).
#
# The relay's quota guard evaluates a reading; something has to produce it. In
# server mode the `hive` process publishes it, but this container runs no hive
# process, so the guard found no source, reported that it was not guarding
# anything and admitted work — an unattended contributor had to maintain a
# custom reader or run a full Hive server just to protect its own subscription
# headroom. The publisher probes THIS contributor's backend with THIS
# contributor's credentials and writes the reading where the relay already
# reads it. It decides for itself whether to publish (opt-out, guard off,
# explicitly configured external reading source, unsupported backend) and exits
# 0 after saying why when it does not, so this launch is unconditional.
#
# Opt out with HIVE_CONTRIBUTOR_QUOTA_PUBLISH=0.
QUOTA_PUBLISHER_PID=""
if command -v hive-quota-publisher >/dev/null 2>&1; then
  hive-quota-publisher &
  QUOTA_PUBLISHER_PID=$!
else
  echo "NOTE: hive-quota-publisher not found in this image — the quota guard has no reading source." >&2
fi

# Start the relay in the background
echo "Starting ClankeR relay connection to hub..."
node "${SCRIPT_DIR}/contributor-relay.js" &
RELAY_PID=$!


# Launch the CLI in the tmux session
CMD=$(backend_binary "$AGENT_BACKEND")
# _shell variant: PERM_FLAG's only use here is interpolation into the tmux
# send-keys shell line below, and the claude deny list (#4938) contains (),*
# — raw, bash dies at the first paren before the CLI starts. The raw
# backend_perm_flag stays for argv consumers; see backends.conf.
PERM_FLAG=$(backend_perm_flag_shell "$AGENT_BACKEND")
# Model and effort flags come from backends.conf's backend_selection_flags_shell,
# the same function local mode uses and the relay's builder is pinned against
# (#16222). A private copy here drifted: it gave agy no --effort, so agy ran at
# its own default whatever AGENT_REASONING_EFFORT asked for (#23982).
SELECTION_FLAGS=$(backend_selection_flags_shell "$AGENT_BACKEND" "${AGENT_MODEL:-}" "${AGENT_REASONING_EFFORT:-}")
if [[ "$AGENT_BACKEND" == "pi" && "${AGENT_MODEL:-}" == mlx/* ]]; then
  SELECTION_FLAGS+=" --extension $(printf %q "${SCRIPT_DIR}/mlx-pi-extension.js")"
fi

# Seed Claude Code's first-run config for every backend that drives the claude
# CLI. See seed_claude_config above for why OAuth/subscription claude needs
# this just as much as the API-key paths do.
if [[ "$AGENT_BACKEND" == "litellm" || "$AGENT_BACKEND" == "claude" ]]; then
  # Pre-accept the bypass consent only when this launch really is bypass mode.
  case "$PERM_FLAG" in
    *bypassPermissions*|*--dangerously-skip-permissions*) export SEED_CLAUDE_BYPASS_CONSENT=1 ;;
  esac
  seed_claude_config
fi

# seed_copilot_attribution turns off the Co-authored-by trailer the Copilot CLI
# adds to the commits it makes, for an operator who set
# HIVE_AGENT_STRIP_AI_COAUTHORS (hivecommons/hive#26730); by default that
# trailer is welcome and nothing is written. The key is includeCoAuthoredBy
# (boolean, default true) in the CLI's user settings file, settings.json
# under COPILOT_HOME or ~/.copilot, per GitHub's "Copilot CLI configuration
# directory" reference. Merged in only when absent, so an explicit value the
# contributor staged wins, and an unreadable file is left untouched.
seed_copilot_attribution() {
  python3 - <<'COPILOTEOF' 2>/dev/null || true
import json, os
d = os.environ.get('COPILOT_HOME') or os.path.join(os.path.expanduser('~'), '.copilot')
p = os.path.join(d, 'settings.json')
settings = {}
if os.path.exists(p):
    try:
        with open(p) as f:
            settings = json.load(f)
    except Exception:
        raise SystemExit(0)
    if not isinstance(settings, dict):
        raise SystemExit(0)
if 'includeCoAuthoredBy' in settings:
    raise SystemExit(0)
settings['includeCoAuthoredBy'] = False
os.makedirs(d, exist_ok=True)
tmp = p + '.tmp'
with open(tmp, 'w') as f:
    json.dump(settings, f, indent=2)
os.chmod(tmp, 0o600)
os.replace(tmp, p)
COPILOTEOF
}

if [[ "$AGENT_BACKEND" == "copilot" ]] && strip_ai_coauthors_enabled; then
  seed_copilot_attribution
fi

# Launch the interactive CLI and auto-dismiss its startup prompts — INTERACTIVE
# mode only. Headless mode (kubestellar/hive#2538) has no persistent pane; the
# relay launches a one-shot CLI per task, and one-shot invocations do not draw
# the trust/theme/onboarding dialogs this loop dismisses.
if [[ "$CONTRIBUTOR_MODE" == "interactive" ]]; then
  # kubestellar/hive#4046: `-c` on new-session above is NOT sufficient once the
  # server's own cwd is already gone — verified: new-session with a valid `-c`
  # still forks the pane into the dead directory. The `cd` in the literal
  # launch line is what actually carries the fix; -c is defense-in-depth for a
  # healthy server.
  tmux send-keys -t "$TMUX_SESSION" "$(contributor_agent_pane_command "$HIVE_AGENT_CWD" "$CMD $PERM_FLAG $SELECTION_FLAGS")" Enter

  # Auto-dismiss startup prompts (workspace trust, theme picker, etc.)
  AUTO_DISMISS_ATTEMPTS=10
  AUTO_DISMISS_INTERVAL=3
  (
    for _attempt in $(seq 1 $AUTO_DISMISS_ATTEMPTS); do
      sleep "$AUTO_DISMISS_INTERVAL"
      PANE=$(tmux capture-pane -t "$TMUX_SESSION" -p -S -10 2>/dev/null || true)
      if echo "$PANE" | grep -q "Bypass Permissions mode" && echo "$PANE" | grep -q "No, exit" && echo "$PANE" | grep -q "Yes, I accept"; then
        # Claude Code's bypass consent (#19049). It ALSO prints "Enter to
        # confirm", and its default selection is "No, exit": the generic
        # branch below would send a bare Enter and make claude exit. Move to
        # "Yes, I accept" first and press Enter only once the pane shows the
        # cursor there. The settings seed normally keeps this from appearing.
        if ! echo "$PANE" | grep -Eq "^[[:space:]]*(❯|>|›)[[:space:]]*([0-9]+\.[[:space:]]*)?Yes, I accept"; then
          tmux send-keys -t "$TMUX_SESSION" Down 2>/dev/null || true
          sleep 1
          PANE=$(tmux capture-pane -t "$TMUX_SESSION" -p -S -10 2>/dev/null || true)
        fi
        if echo "$PANE" | grep -Eq "^[[:space:]]*(❯|>|›)[[:space:]]*([0-9]+\.[[:space:]]*)?Yes, I accept"; then
          tmux send-keys -t "$TMUX_SESSION" Enter 2>/dev/null || true
        fi
      elif echo "$PANE" | grep -q "trust this folder\|trust the files\|Confirm folder trust\|Enter to confirm"; then
        tmux send-keys -t "$TMUX_SESSION" Enter 2>/dev/null || true
      elif echo "$PANE" | grep -q "Do you trust the contents of this directory"; then
        # Codex's own directory-trust prompt: a numbered menu ("1. Yes,
        # continue" / "2. No, quit"), distinct wording and shape from the
        # generic "trust this folder" pattern above — needs an explicit "1"
        # selection, not a bare Enter (Enter alone just re-renders the menu).
        tmux send-keys -t "$TMUX_SESSION" "1" Enter 2>/dev/null || true
      elif echo "$PANE" | grep -q "Choose the text style"; then
        tmux send-keys -t "$TMUX_SESSION" "1" Enter 2>/dev/null || true
      elif echo "$PANE" | grep -q "Share anonymous usage data\|help improve goose\|Would you like"; then
        tmux send-keys -t "$TMUX_SESSION" Enter 2>/dev/null || true
      elif echo "$PANE" | grep -q "Choose a provider\|Select.*provider\|Which provider"; then
        tmux send-keys -t "$TMUX_SESSION" Enter 2>/dev/null || true
      elif echo "$PANE" | grep -qi "custom API key"; then
        # Claude Code asks whether to use ANTHROPIC_API_KEY (litellm backend)
        tmux send-keys -t "$TMUX_SESSION" "1" Enter 2>/dev/null || true
      elif echo "$PANE" | grep -q "bypass permissions\|autopilot\|goose>\|G >\|❯\|›\|/ commands\|> *$"; then
        break
      fi
    done
  ) &
fi

echo ""
CONTAINER_NAME="${HIVE_CONTAINER_NAME:-hive-contributor}"
# The engine that launched this container, passed in by the `just contribute-hive`
# recipe from the runtime it resolved (kubestellar/hive#5145). A container cannot
# see its own launcher, so without this the attach hint below guessed "docker" and
# was simply wrong on every podman run — the operator pasted it and got a
# docker-socket permission error, or "no such container" if docker also happened to
# be running. Defaulting to docker keeps a bare-docker launch, or an image started
# by something older than the recipe that passes this, printing exactly what it
# printed before.
CONTAINER_RUNTIME="${HIVE_CONTAINER_RUNTIME:-docker}"
# Apptainer/Singularity attach to a named instance and do not accept -it.
case "$CONTAINER_RUNTIME" in
  apptainer|singularity)
    ATTACH_COMMAND="$CONTAINER_RUNTIME exec instance://$CONTAINER_NAME tmux attach -t $TMUX_SESSION"
    ;;
  *)
    ATTACH_COMMAND="$CONTAINER_RUNTIME exec -it $CONTAINER_NAME tmux attach -t $TMUX_SESSION"
    ;;
esac
echo "Contributor agent is running."
echo "  Mode:    $CONTRIBUTOR_MODE"
echo "  CLI:     $CMD"
echo "  ClankeR: PID $RELAY_PID"
if [[ -n "$QUOTA_PUBLISHER_PID" ]]; then
  echo "  Quota:   publisher PID $QUOTA_PUBLISHER_PID (HIVE_CONTRIBUTOR_QUOTA_PUBLISH=0 to opt out)"
fi
# Interactive krun mode (#12202): the krun handler refuses exec, so the
# launcher starts this container with a TTY and the session is shown on the
# VM console instead, reached with `<runtime> attach`.
KRUN_CONSOLE=false
if [[ "$CONTRIBUTOR_MODE" == "interactive" && "${HIVE_ISOLATION_CLASS:-}" == "microvm-krun" && -t 0 ]]; then
  KRUN_CONSOLE=true
fi
if [[ "$KRUN_CONSOLE" == "true" ]]; then
  echo "  Console: $CONTAINER_RUNTIME attach $CONTAINER_NAME (detach: Ctrl-P Ctrl-Q)"
elif [[ "$CONTRIBUTOR_MODE" == "interactive" ]]; then
  echo "  Tmux:    $ATTACH_COMMAND"
else
  # Headless: no pane to attach to. The relay drives a one-shot CLI per task and
  # writes its lifecycle state (waiting/working/done/failed) here for a probe.
  echo "  Status:  ${HIVE_HEADLESS_STATUS_FILE:-/tmp/contributor-headless-status.json}"
fi
echo ""

# Keep running until interrupted
cleanup() {
  echo "Shutting down..."
  kill "$RELAY_PID" 2>/dev/null || true
  # Wait for the relay before ending the container. This script is PID 1, so
  # its exit SIGKILLs everything left, and a relay stopped just after an
  # agent's verdict is still writing that task's task_complete. The relay bounds
  # that wait itself, inside the runtime's stop timeout. tmux goes after it,
  # because the relay's own shutdown still stops the agent in that session.
  wait "$RELAY_PID" 2>/dev/null || true
  # The publisher starts and stops with the contributor (#10299): a survivor
  # would keep refreshing this pool's presence marker and tell the next relay a
  # reading is coming that nothing will write.
  [[ -n "$QUOTA_PUBLISHER_PID" ]] && kill "$QUOTA_PUBLISHER_PID" 2>/dev/null || true
  tmux kill-session -t "$TMUX_SESSION" 2>/dev/null || true
  exit 0
}
trap cleanup SIGTERM SIGINT

# `hivectl hives use` signals the container's PID 1 (this script) with USR1; the
# relay's profile-switch handler lives in the child, so forward it (#12225).
forward_usr1() {
  kill -USR1 "$RELAY_PID" 2>/dev/null || true
}
trap forward_usr1 SIGUSR1

# Keep a tmux client on the console for as long as the relay runs, so an
# attach always lands in the session and a tmux detach just reattaches. It
# runs in the background, so this script keeps handling signals; stdin is
# redirected explicitly because a background job otherwise reads /dev/null.
if [[ "$KRUN_CONSOLE" == "true" ]]; then
  (
    while kill -0 "$RELAY_PID" 2>/dev/null; do
      tmux attach -t "$TMUX_SESSION" || sleep 2
    done
  ) <&0 &
fi

# A trapped signal makes `wait` return early (128+signal), so re-wait until the
# relay has really exited and keep its exit code.
while true; do
  wait "$RELAY_PID"
  rc=$?
  kill -0 "$RELAY_PID" 2>/dev/null || break
done
exit "$rc"
