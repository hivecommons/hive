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
CONFIG_DIR="${HOME}/.config/hive"
CONFIG_FILE="${CONFIG_DIR}/contributor.env"
TMUX_SESSION="contributor"

# Save env vars passed via docker -e (before config file overrides them)
_DOCKER_BACKEND="${AGENT_BACKEND:-}"
_DOCKER_MAX_PARALLEL_FIXES="${HIVE_MAX_PARALLEL_FIXES:-}"
_DOCKER_FIX_PR_TIMEOUT_MS="${HIVE_FIX_PR_TIMEOUT_MS:-}"

# Load contributor config
if [[ -f "$CONFIG_FILE" ]]; then
  # shellcheck source=/dev/null
  source "$CONFIG_FILE"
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
[[ -n "${HIVE_COMMONS_STRATEGY:-}" ]] && export HIVE_COMMONS_STRATEGY || true
[[ -n "${HIVE_CONTRIBUTOR_STRATEGY:-}" ]] && export HIVE_CONTRIBUTOR_STRATEGY || true
HIVE_MAX_PARALLEL_FIXES="${_DOCKER_MAX_PARALLEL_FIXES:-${HIVE_MAX_PARALLEL_FIXES:-}}"
HIVE_FIX_PR_TIMEOUT_MS="${_DOCKER_FIX_PR_TIMEOUT_MS:-${HIVE_FIX_PR_TIMEOUT_MS:-}}"
[[ -n "$HIVE_MAX_PARALLEL_FIXES" ]] && export HIVE_MAX_PARALLEL_FIXES || true
[[ -n "$HIVE_FIX_PR_TIMEOUT_MS" ]] && export HIVE_FIX_PR_TIMEOUT_MS || true
export AGENT_BACKEND="${_DOCKER_BACKEND:-${AGENT_BACKEND:-claude}}"
export HIVE_AGENT_SESSION="$TMUX_SESSION"
export HIVE_AGENT_ID="contributor"
export HIVE_CONTRIBUTOR_MODE="true"
export HIVE_CONTRIBUTOR_CLI="$AGENT_BACKEND"

knowledge_export_looks_valid() {
  local path="$1"
  local first_line

  [[ -s "$path" ]] || return 1
  IFS= read -r first_line < "$path" || return 1
  [[ "$first_line" == "# Agent Knowledge" ]] || return 1
  grep -qx "This file is auto-generated from the hive knowledge base\\." "$path"
}

hub_knowledge_export_urls() {
  local hubs="${1:-$HIVE_HUB}"
  local hub

  while IFS= read -r hub; do
    hub="${hub#"${hub%%[![:space:]]*}"}"
    hub="${hub%"${hub##*[![:space:]]}"}"
    [[ -n "$hub" ]] || continue
    hub="${hub/#wss:\/\//https://}"
    hub="${hub/#ws:\/\//http://}"
    hub="${hub%/contribute}"
    printf '%s/api/knowledge/export\n' "$hub"
  done < <(printf '%s\n' "$hubs" | tr ',' '\n')
}

# hub_registration_tokens splits HIVE_REGISTRATION_TOKEN the same way
# hub_knowledge_export_urls splits HIVE_HUB, so index N of one lines up with
# index N of the other (contributor.env's documented one-token-per-hub
# ordering). Each knowledge fetch must use only its own hub's token
# (hivecommons/hive#9442) - the combined comma-separated value is never a
# valid registration token for any single hub.
hub_registration_tokens() {
  local tokens="${1:-$HIVE_REGISTRATION_TOKEN}"
  local token

  while IFS= read -r token; do
    token="${token#"${token%%[![:space:]]*}"}"
    token="${token%"${token##*[![:space:]]}"}"
    printf '%s\n' "$token"
  done < <(printf '%s\n' "$tokens" | tr ',' '\n')
}

# knowledge_export_token_for_index picks the bearer for the hub at index N of
# KNOWLEDGE_EXPORT_TOKENS, never falling back to the combined comma-separated
# HIVE_REGISTRATION_TOKEN: with exactly one configured token every hub gets it
# (the single-token fleet case), while with several tokens a hub beyond the end
# of the list gets an EMPTY token and its fetch is skipped — sending the joined
# value there would hand every other hub's registration token to that hub.
knowledge_export_token_for_index() {
  local index="$1"
  if [[ "${#KNOWLEDGE_EXPORT_TOKENS[@]}" -eq 1 ]]; then
    printf '%s\n' "${KNOWLEDGE_EXPORT_TOKENS[0]}"
    return 0
  fi
  printf '%s\n' "${KNOWLEDGE_EXPORT_TOKENS[$index]:-}"
}

# KNOWLEDGE_FETCH_REASON is set by fetch_knowledge_export whenever it returns
# non-zero: one line naming the URL, the HTTP status (or the curl exit code
# when no status came back) and why the body was rejected. Before #8294 the
# status was captured and thrown away, so a 302 to the login page, a 200 that
# was really the hub's HTML landing page, a 404 and a network timeout all
# produced the same "Agent knowledge unavailable" line.
KNOWLEDGE_FETCH_REASON=""

# knowledge_fetch_failure_reason prints the one-line diagnosis for a failed
# fetch. Arguments: url, curl exit code, HTTP status, redirect target (empty
# when none), path of the body curl wrote.
knowledge_fetch_failure_reason() {
  local url="$1" curl_rc="$2" http_code="$3" redirect_url="$4" body="$5"
  local status reason first_line=""

  if [[ "$curl_rc" -ne 0 ]]; then
    status="no response (curl exit ${curl_rc})"
    reason="the request failed before a status was received"
  else
    status="HTTP ${http_code}"
    case "$http_code" in
      200)
        if [[ -s "$body" ]]; then
          IFS= read -r first_line < "$body" || true
        fi
        case "$first_line" in
          '<!DOCTYPE'*|'<!doctype'*|'<html'*|'<HTML'*)
            # The hub (hive.hivecommons.dev) has no knowledge-export handler;
            # the request falls through to its single-page-app catch-all and
            # comes back 200 with the landing page. This is what an unset or
            # hub-pointed HIVE_HUB looks like - the default in the Justfile.
            reason="body is an HTML page, not a knowledge export; HIVE_HUB points at the hub, not a hosted spoke; knowledge export is served by the spoke"
            ;;
          *)
            reason="body is not a knowledge export (expected it to start with '# Agent Knowledge')"
            ;;
        esac
        ;;
      301|302|303|307|308)
        # Redirects are deliberately not followed (#3013): the login page must
        # never be written into agent.md. A hosted spoke behind the hub's
        # auth-proxy answers this way when the path is not allowlisted.
        case "$redirect_url" in
          *login*) reason="redirected to the login page instead of serving the export (${redirect_url})" ;;
          "") reason="redirected instead of serving the export" ;;
          *) reason="redirected instead of serving the export (${redirect_url})" ;;
        esac
        ;;
      *)
        reason="status is not 200"
        ;;
    esac
  fi

  printf 'knowledge export fetch failed: %s -> %s: %s\n' "$url" "$status" "$reason"
}

fetch_knowledge_export() {
  local url="$1"
  local dest="$2"
  local token="${3:-}"
  local tmp_body tmp_status http_code redirect_url curl_rc
  local -a proto_redir_args

  KNOWLEDGE_FETCH_REASON=""
  if [[ -z "$token" ]]; then
    # Never substitute the combined comma-separated HIVE_REGISTRATION_TOKEN
    # here: it carries every hub's registration token, and presenting it to
    # one hub discloses the others' credentials to that hub.
    KNOWLEDGE_FETCH_REASON="no registration token configured for this hub (HIVE_REGISTRATION_TOKEN has fewer entries than HIVE_HUB)"
    return 1
  fi
  mkdir -p "$(dirname "$dest")"
  tmp_body=$(mktemp "${dest}.tmp.XXXXXX") || return 1
  tmp_status=$(mktemp "${dest}.status.XXXXXX") || {
    rm -f "$tmp_body"
    return 1
  }

  proto_redir_args=(--proto-redir "=http,https")
  if [[ "$url" == https://* ]]; then
    proto_redir_args=(--proto-redir "=https")
  fi

  curl_rc=0
  curl --silent --show-error "${proto_redir_args[@]}" \
    --max-time "${KNOWLEDGE_FETCH_MAX_TIME:-15}" \
    --header "Authorization: Bearer ${token}" \
    --output "$tmp_body" \
    --write-out "%{http_code} %{redirect_url}" \
    "$url" > "$tmp_status" 2>/dev/null || curl_rc=$?

  http_code=""
  redirect_url=""
  read -r http_code redirect_url < "$tmp_status" 2>/dev/null || true
  http_code="${http_code:-000}"
  if [[ "$curl_rc" -eq 0 && "$http_code" == "200" ]] && knowledge_export_looks_valid "$tmp_body"; then
    if [[ -e "$dest" ]] && cmp -s "$tmp_body" "$dest"; then
      rm -f "$tmp_body"
    else
      mv "$tmp_body" "$dest"
    fi
    rm -f "$tmp_status"
    return 0
  fi

  KNOWLEDGE_FETCH_REASON="$(knowledge_fetch_failure_reason "$url" "$curl_rc" "$http_code" "$redirect_url" "$tmp_body")"
  rm -f "$tmp_body" "$tmp_status"
  return 1
}

DEFAULT_CONTRIBUTOR_KNOWLEDGE_TOKEN_BUDGET=12000

budget_backend_knowledge() {
  local backend="$1"
  local agent_md="$2"
  local budgeted_agent_md

  if [[ "$backend" != "pi" || ! -s "$agent_md" ]]; then
    printf '%s\n' "$agent_md"
    return 0
  fi

  budgeted_agent_md="${HOME}/agent.pi-context.md"
  HIVE_KNOWLEDGE_SOURCE="$agent_md" \
  HIVE_KNOWLEDGE_DEST="$budgeted_agent_md" \
  HIVE_KNOWLEDGE_FULL_EXPORT_PATH="${agent_md/#$HOME/\~}" \
  HIVE_KNOWLEDGE_TOKEN_BUDGET="${HIVE_CONTRIBUTOR_KNOWLEDGE_TOKEN_BUDGET:-$DEFAULT_CONTRIBUTOR_KNOWLEDGE_TOKEN_BUDGET}" \
  python3 <<'PY'
import os
import re
from pathlib import Path

DEFAULT_TOKEN_BUDGET = 12000
CHARS_PER_TOKEN = 4
TRUNCATION_MARKER = (
    "\n\n[Hive knowledge truncated: token budget reached. Full export: {full_path}. "
    "Fetch more on demand with `hive knowledge` or the Hive MCP knowledge tool.]\n"
)

def parse_budget(raw):
    try:
        value = int(str(raw).strip())
    except Exception:
        return DEFAULT_TOKEN_BUDGET
    return value if value > 0 else DEFAULT_TOKEN_BUDGET

def estimate_tokens(text):
    return (len(text) + CHARS_PER_TOKEN - 1) // CHARS_PER_TOKEN

def task_terms(env):
    text = " ".join(env.get(name, "") for name in (
        "HIVE_TASK_TITLE",
        "HIVE_TASK_BODY",
        "HIVE_ISSUE_TITLE",
        "HIVE_ISSUE_BODY",
        "HIVE_ASSIGNMENT_TITLE",
        "HIVE_ASSIGNMENT_BODY",
    ))
    return {
        token.lower()
        for token in re.findall(r"[A-Za-z0-9][A-Za-z0-9_.-]{3,}", text)
        if not token.isdigit()
    }

def repo_needles(env):
    out = []
    for name in ("HIVE_REPO", "HIVE_REPOSITORY", "HIVE_TASK_REPO", "GITHUB_REPOSITORY"):
        value = env.get(name, "").strip().lower()
        if not value:
            continue
        out.append(value)
        if "/" in value:
            out.append(value.rsplit("/", 1)[-1])
    return [value for i, value in enumerate(out) if value and value not in out[:i]]

def split_entries(text):
    lines = text.splitlines(keepends=True)
    prefix_lines = []
    entries = []
    current_section = ""
    current_entry = None
    for line in lines:
        if line.startswith("## ") and not line.startswith("### "):
            if current_entry is not None:
                entries.append((len(entries), current_section, "".join(current_entry)))
                current_entry = None
            current_section = line
            continue
        if line.startswith("### "):
            if current_entry is not None:
                entries.append((len(entries), current_section, "".join(current_entry)))
            current_entry = [line]
            continue
        if current_entry is None:
            prefix_lines.append(line)
        else:
            current_entry.append(line)
    if current_entry is not None:
        entries.append((len(entries), current_section, "".join(current_entry)))
    prefix = "".join(prefix_lines)
    if entries:
        return prefix, entries
    return text, []

def render():
    source = Path(os.environ["HIVE_KNOWLEDGE_SOURCE"])
    dest = Path(os.environ["HIVE_KNOWLEDGE_DEST"])
    full_path = os.environ.get("HIVE_KNOWLEDGE_FULL_EXPORT_PATH", "~/agent.md")
    source_text = source.read_text(encoding="utf-8")
    budget = parse_budget(os.environ.get("HIVE_KNOWLEDGE_TOKEN_BUDGET"))
    max_chars = budget * CHARS_PER_TOKEN
    marker = TRUNCATION_MARKER.format(full_path=full_path)
    pointer = (
        "\nStartup context is budgeted for this backend. "
        f"Budget: ~{budget} tokens. "
        f"Full export: {full_path}; fetch more with `hive knowledge` or the Hive MCP knowledge tool.\n\n"
    )
    prefix, entries = split_entries(source_text)
    header = prefix.rstrip() + pointer
    needles = repo_needles(os.environ)
    terms = task_terms(os.environ)

    def score(entry):
        idx, _section, body = entry
        lower = body.lower()
        repo_score = 10000 if any(needle in lower for needle in needles) else 0
        term_score = sum(1 for term in terms if term in lower)
        return (-repo_score, -term_score, idx)

    entries = sorted(entries, key=score)
    out = header
    seen_sections = set()
    truncated = False
    for _idx, section, body in entries:
        candidate = ""
        if section and section not in seen_sections:
            candidate += section
        candidate += body
        if len(out) + len(candidate) <= max_chars:
            out += candidate
            if section:
                seen_sections.add(section)
            continue
        remaining = max_chars - len(out) - len(marker)
        if remaining > 80:
            out += candidate[:remaining].rstrip()
        truncated = True
        break
    if not entries and len(out) > max_chars:
        remaining = max_chars - len(marker)
        out = out[:max(0, remaining)].rstrip()
        truncated = True
    if truncated or len(out) > max_chars:
        marker_budget = max_chars - len(marker)
        out = out[:max(0, marker_budget)].rstrip() + marker
    if estimate_tokens(out) > budget:
        marker_budget = max_chars - len(marker)
        out = out[:max(0, marker_budget)].rstrip() + marker
    dest.write_text(out, encoding="utf-8")

render()
PY
  printf '%s\n' "$budgeted_agent_md"
}

link_backend_knowledge() {
  local backend="$1"
  local agent_md="$2"
  local backend_agent_md="$agent_md"

  case "$backend" in
    claude|litellm)
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    copilot)
      mkdir -p "${HOME}/.copilot"
      ln -sf "$agent_md" "${HOME}/copilot-instructions.md"
      ln -sf "$agent_md" "${HOME}/COPILOT.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    goose)
      # Goose reads AGENTS.md and .goosehints; .goose-instructions.md / CLAUDE.md
      # are NOT names it looks for (unless CONTEXT_FILE_NAMES is overridden), so
      # without these two the knowledge export downloaded above never reached the
      # model. Keep the old names for backward-compat, but add the ones Goose
      # actually reads. (kubestellar/hive#2393 item 1.)
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/.goosehints"
      ln -sf "$agent_md" "${HOME}/.goose-instructions.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      mkdir -p "${HOME}/.config/goose"
      # Write the config only if the contributor/derived image hasn't provided one,
      # so a downstream can add Goose extensions (MCP servers) or other settings
      # without it being clobbered on every start. (kubestellar/hive#2393 item 3.)
      if [ ! -f "${HOME}/.config/goose/config.yaml" ]; then
        cat > "${HOME}/.config/goose/config.yaml" <<GOOSECFG
GOOSE_PROVIDER: ${GOOSE_PROVIDER:-ollama}
GOOSE_MODEL: ${GOOSE_MODEL:-phi4}
GOOSECFG
        echo "Goose config: provider=${GOOSE_PROVIDER:-ollama} model=${GOOSE_MODEL:-phi4}"
      else
        echo "Goose config: keeping existing ${HOME}/.config/goose/config.yaml"
      fi
      ;;
    omp)
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    codex)
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    pi)
      backend_agent_md="$(budget_backend_knowledge "$backend" "$agent_md")"
      ln -sf "$backend_agent_md" "${HOME}/AGENTS.md"
      ln -sf "$backend_agent_md" "${HOME}/CLAUDE.md"
      ;;
    bob)
      # Bobshell 1.0.6 defaults to AGENTS.md and documents ~/.bob/AGENTS.md as
      # its global context file. It does not load ~/CLAUDE.md. Keep the latter
      # compatibility link while also installing the export where Bob reads it.
      mkdir -p "${HOME}/.bob"
      ln -sf "$agent_md" "${HOME}/.bob/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    agy)
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    opencode)
      # opencode reads AGENTS.md (https://opencode.ai/docs/rules/). Keep the
      # CLAUDE.md compatibility link too, matching codex/pi above.
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    kilo)
      # Kilo reads AGENTS.md-compatible project instructions.
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    openhands)
      # OpenHands reads AGENTS.md at the repository root and also recognizes
      # CLAUDE.md as model-specific context (docs.openhands.dev, Skills).
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    muse)
      # Muse Code reads AGENTS.md (its settings panel names "Agents.md", and
      # AGENTS.md dominates the binary's own instruction-file strings). Keep
      # the CLAUDE.md compatibility link too, matching codex/opencode/kilo.
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    omnigent)
      # Omnigent orchestrates Claude, Codex, Cursor, Pi, and custom harnesses.
      # Link both AGENTS.md and CLAUDE.md for harness compatibility.
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    freebuff)
      # Freebuff (Codebuff) reads AGENTS.md / CLAUDE.md project instructions.
      ln -sf "$agent_md" "${HOME}/AGENTS.md"
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
    *)
      ln -sf "$agent_md" "${HOME}/CLAUDE.md"
      ;;
  esac
}

# Task-delivery mode (kubestellar/hive#2538). "interactive" (default) launches
# the CLI in a tmux pane and the relay types tasks into it; "headless" skips the
# tmux/CLI launch entirely and the relay drives a one-shot CLI per task with no
# TTY — suitable for an unattended / future Kubernetes contributor (#2549).
# Only the two literals are accepted; anything else falls back to interactive.
CONTRIBUTOR_MODE="${CONTRIBUTOR_MODE:-interactive}"
if [[ "${AGENT_BACKEND:-}" == "cline" ]]; then CONTRIBUTOR_MODE="headless"; fi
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
# The endpoint comes from HIVE_LITELLM_ENDPOINT (persisted in contributor.env);
# the API key is env-only (HIVE_LITELLM_API_KEY) and is never written to disk
# by setup. Exported here so the tmux session and CLI inherit them.
if [[ "$AGENT_BACKEND" == "litellm" ]]; then
  if [[ -z "${HIVE_LITELLM_ENDPOINT:-}" ]]; then
    echo "ERROR: AGENT_BACKEND=litellm but HIVE_LITELLM_ENDPOINT is not set."
    echo "Run: HIVE_LITELLM_ENDPOINT=https://your-litellm-host:4000 just contribute-setup litellm"
    exit 1
  fi
  export ANTHROPIC_BASE_URL="$HIVE_LITELLM_ENDPOINT"
  if [[ -n "${HIVE_LITELLM_API_KEY:-}" ]]; then
    export ANTHROPIC_API_KEY="$HIVE_LITELLM_API_KEY"
  fi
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
      if ( umask 077 && : > "${_cred}.hive-launcher" ) 2>/dev/null; then
        echo "Claude credential in this container's own HOME marked as launcher-owned."
      else
        echo "WARNING: could not create the launcher-owned marker next to ${_cred} (is ~/.claude writable?); leaving the Claude credential unrefreshed." >&2
      fi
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

if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_LINK_KNOWLEDGE:-}" == "1" ]]; then
  link_backend_knowledge "$AGENT_BACKEND" "${HIVE_CONTRIBUTOR_AGENT_TEST_KNOWLEDGE_DEST:-${HOME}/agent.md}"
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
      if bob --version &>/dev/null; then echo "OK"; else echo "NOT_AUTHED"; fi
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
      # ~/.openhands/settings.json an interactive first run writes.
      if ! openhands --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -n "${LLM_API_KEY:-}" || -s "${OPENHANDS_PERSISTENCE_DIR:-${HOME}/.openhands}/settings.json" ]]; then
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
    freebuff)
      # `freebuff --version` exits 0 with no credential at all (verified
      # against 0.2.38 with an empty HOME), so the binary alone proves
      # nothing. Probe the sign-in Freebuff writes after its browser login:
      # ~/.config/manicode/credentials.json (Codebuff's historical name).
      if ! freebuff --version &>/dev/null; then
        echo "NOT_AUTHED"
      elif [[ -s "${HOME}/.config/manicode/credentials.json" ]]; then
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
  detect_cli "$AGENT_BACKEND"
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
  if [[ "${SEED_CLAUDE_BYPASS_CONSENT:-}" == "1" ]]; then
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
settings['skipDangerousModePermissionPrompt'] = True
os.makedirs(d, exist_ok=True)
tmp = p + '.tmp'
with open(tmp, 'w') as f:
    json.dump(settings, f, indent=2)
os.chmod(tmp, 0o600)
os.replace(tmp, p)
SETTINGSEOF
  fi
}

if [[ "${HIVE_CONTRIBUTOR_AGENT_TEST_SEED_CLAUDE_CONFIG:-}" == "1" ]]; then
  seed_claude_config
  exit 0
fi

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
STATUS=$(detect_cli "$AGENT_BACKEND")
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
git config --global user.email "${HIVE_CONTRIBUTOR_USERNAME:-contributor}@users.noreply.github.com"
git config --global user.name "${HIVE_CONTRIBUTOR_USERNAME:-Hive Contributor}"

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

# Download agent knowledge base from hub
AGENT_MD="${HOME}/agent.md"
KNOWLEDGE_EXPORT_URLS=()
while IFS= read -r KNOWLEDGE_EXPORT_URL; do
  KNOWLEDGE_EXPORT_URLS+=("$KNOWLEDGE_EXPORT_URL")
done < <(hub_knowledge_export_urls "$HIVE_HUB")
KNOWLEDGE_EXPORT_TOKENS=()
while IFS= read -r KNOWLEDGE_EXPORT_TOKEN; do
  KNOWLEDGE_EXPORT_TOKENS+=("$KNOWLEDGE_EXPORT_TOKEN")
done < <(hub_registration_tokens "$HIVE_REGISTRATION_TOKEN")
KNOWLEDGE_EXPORT_URL=""
for KNOWLEDGE_EXPORT_INDEX in "${!KNOWLEDGE_EXPORT_URLS[@]}"; do
  KNOWLEDGE_EXPORT_CANDIDATE_URL="${KNOWLEDGE_EXPORT_URLS[$KNOWLEDGE_EXPORT_INDEX]}"
  if fetch_knowledge_export "$KNOWLEDGE_EXPORT_CANDIDATE_URL" "$AGENT_MD" "$(knowledge_export_token_for_index "$KNOWLEDGE_EXPORT_INDEX")"; then
    KNOWLEDGE_EXPORT_URL="$KNOWLEDGE_EXPORT_CANDIDATE_URL"
    echo "Agent knowledge downloaded from ${KNOWLEDGE_EXPORT_URL} ($(wc -l < "$AGENT_MD") lines)"
    break
  fi
  echo "Agent knowledge unavailable from ${KNOWLEDGE_EXPORT_CANDIDATE_URL}. ${KNOWLEDGE_FETCH_REASON}"
done
if [[ -z "$KNOWLEDGE_EXPORT_URL" ]]; then
  rm -f "$AGENT_MD"
  echo "Agent knowledge unavailable; ${AGENT_MD} left absent."
fi

# Refresh agent.md every 10 minutes in the background. Every failed refresh is
# logged with the same diagnosis as the startup fetch, and a refresh that
# succeeds after a failure says so - before #8294 this loop swallowed both, so
# a contributor could run for days with no knowledge and nothing in the log
# after the one startup line.
KNOWLEDGE_REFRESH_SECS=600
(
  knowledge_refresh_failing=0
  [[ -e "$AGENT_MD" ]] || knowledge_refresh_failing=1
  while true; do
    sleep "$KNOWLEDGE_REFRESH_SECS"
    knowledge_refresh_succeeded=0
    for KNOWLEDGE_EXPORT_INDEX in "${!KNOWLEDGE_EXPORT_URLS[@]}"; do
      KNOWLEDGE_EXPORT_CANDIDATE_URL="${KNOWLEDGE_EXPORT_URLS[$KNOWLEDGE_EXPORT_INDEX]}"
      if fetch_knowledge_export "$KNOWLEDGE_EXPORT_CANDIDATE_URL" "$AGENT_MD" "$(knowledge_export_token_for_index "$KNOWLEDGE_EXPORT_INDEX")"; then
        KNOWLEDGE_EXPORT_URL="$KNOWLEDGE_EXPORT_CANDIDATE_URL"
        knowledge_refresh_succeeded=1
        if [[ "$knowledge_refresh_failing" -eq 1 ]]; then
          echo "Agent knowledge refresh recovered from ${KNOWLEDGE_EXPORT_URL}; ${AGENT_MD} installed ($(wc -l < "$AGENT_MD") lines)"
          knowledge_refresh_failing=0
        fi
        break
      fi
      echo "Agent knowledge refresh unavailable from ${KNOWLEDGE_EXPORT_CANDIDATE_URL}. ${KNOWLEDGE_FETCH_REASON}" >&2
    done
    if [[ "$knowledge_refresh_succeeded" -eq 0 ]]; then
      if [[ -e "$AGENT_MD" ]]; then
        echo "Agent knowledge refresh failed; keeping the previous ${AGENT_MD}." >&2
      else
        echo "Agent knowledge refresh failed; ${AGENT_MD} still absent." >&2
      fi
      knowledge_refresh_failing=1
    fi
  done
) &

# Make agent.md visible to the selected CLI backend.
link_backend_knowledge "$AGENT_BACKEND" "$AGENT_MD"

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
  tmux new-session -d -s "$TMUX_SESSION" -c "$HIVE_WORKSPACE_DIR" -x 200 -y 50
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
export HIVE_AGENT_CWD="${XDG_STATE_HOME:-${HOME}/.local/state}/hive/agent-cwd"
mkdir -p "$HIVE_AGENT_CWD"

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
MODEL_FLAG=""
if [[ -n "${AGENT_MODEL:-}" ]]; then
  case "$AGENT_BACKEND" in
    # goose takes its model from config/env, not a --model flag.
    #
    # bob is excluded because --model is actively FATAL, not merely unused:
    # bob auto-selects its own model, and passing one leaves its model config
    # undefined so every prompt dies with
    # "🛑 Cannot read properties of undefined (reading 'maxTokens')".
    # Verified against bobshell 1.0.6. PR #2249 removed it hub-side; this is
    # the same fix on the contributor-relay path.
    goose|bob) ;;
    *) MODEL_FLAG="--model $AGENT_MODEL" ;;
  esac
fi
if [[ "$AGENT_BACKEND" == "pi" && "${AGENT_MODEL:-}" == mlx/* ]]; then
  MODEL_FLAG+=" --extension $(printf %q "${SCRIPT_DIR}/mlx-pi-extension.js")"
fi
REASONING_FLAG=""
if [[ "$AGENT_BACKEND" == "codex" && -n "${AGENT_REASONING_EFFORT:-}" ]]; then
  REASONING_FLAG="-c 'model_reasoning_effort=\"${AGENT_REASONING_EFFORT}\"'"
fi
# claude takes `--effort low|medium|high|xhigh|max` (hivecommons/hive#8377).
# Same drop-not-fail rule as the relay: a value claude does not accept is
# logged and left off rather than handed to a CLI that would refuse it.
if [[ "$AGENT_BACKEND" == "claude" && -n "${AGENT_REASONING_EFFORT:-}" ]]; then
  case "$AGENT_REASONING_EFFORT" in
    low|medium|high|xhigh|max) REASONING_FLAG="--effort ${AGENT_REASONING_EFFORT}" ;;
    *) echo "contributor-agent: ignoring AGENT_REASONING_EFFORT='${AGENT_REASONING_EFFORT}' (claude accepts low|medium|high|xhigh|max)" >&2 ;;
  esac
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
  tmux send-keys -t "$TMUX_SESSION" "cd $(printf %q "$HIVE_AGENT_CWD") && $CMD $PERM_FLAG $MODEL_FLAG $REASONING_FLAG" Enter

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
if [[ "$CONTRIBUTOR_MODE" == "interactive" ]]; then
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

# A trapped signal makes `wait` return early (128+signal), so re-wait until the
# relay has really exited and keep its exit code.
while true; do
  wait "$RELAY_PID"
  rc=$?
  kill -0 "$RELAY_PID" 2>/dev/null || break
done
exit "$rc"
