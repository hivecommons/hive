#!/bin/bash
# hive-setup.sh — Bootstrap a fresh Ubuntu 24.04 LXC into a Hive instance (Docker-based).
#
# This is the all-in-one setup script. It does everything bootstrap-lxc.sh does,
# plus generates a project-specific hive.yaml and .env file.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/hivecommons/hive/<tag-or-sha>/bin/hive-setup.sh \
#     | HIVE_GITHUB_TOKEN=ghp_xxx bash -s -- --repo org/repo
#   # Fetch at an immutable ref — a release tag or full commit SHA, never a
#   # moving branch/HEAD ref: the script runs as root, so the revision that
#   # executes must be fixed and auditable (#26007).
#   # or
#   HIVE_GITHUB_TOKEN=ghp_xxx ./hive-setup.sh [--level 2] --repo org/repo
#   # Run from a terminal with no token supplied and the script prompts for
#   # it quietly instead of requiring it up front.
#
# Secrets are read from the environment — HIVE_GITHUB_TOKEN,
# HIVE_DASHBOARD_TOKEN, ANTHROPIC_API_KEY — never from the command line: a
# value passed as a flag is world-readable in ps(1) for the whole install
# (apt plus a Docker build: minutes) and is saved verbatim in the operator's
# shell history (#26058). The --gh-token family below remains as an escape
# hatch for automation that cannot set env vars, but each use prints a
# warning.
#
# Options:
#   --level N           ACMM maturity level (default: 2 = analysis only, no PRs)
#   --repo org/repo     Target repository (required)
#   --agents "list"     Space-separated agent list (default: per-level defaults)
#   --gh-token TOKEN    GitHub PAT (legacy: visible in ps(1) and shell history;
#                       prefer HIVE_GITHUB_TOKEN, #26058)
#   --dashboard-token T Dashboard auth token (default: env, else auto-generated)
#   --anthropic-key KEY Anthropic API key for Claude Code (optional; prefer
#                       ANTHROPIC_API_KEY)
#   --compose FILE      Compose file name (default: docker-compose.yaml)
#   --branch BRANCH     Hive repo branch to clone (default: v4, or $HIVE_BRANCH)
#   --skip-build        Skip Docker image build (use pre-built image)
#   --dry-run           Print what would be done without executing
#
# ACMM Levels and default agents:
#   L1: (local tooling only — no hive needed)
#   L2: supervisor scanner reviewer (analysis + issue filing, NO PRs)
#   L3: supervisor scanner reviewer architect (opens PRs)
#   L4: supervisor scanner reviewer architect outreach sec-check (autonomous)
#   L5+: supervisor scanner reviewer architect outreach sec-check strategist quality

set -euo pipefail

ACMM_LEVEL=2
TARGET_REPO=""
AGENTS=""
GH_TOKEN_ARG=""
DASHBOARD_TOKEN_ARG=""
ANTHROPIC_KEY_ARG=""
COMPOSE_FILE="docker-compose.yaml"
SKIP_BUILD=false
DRY_RUN=false
HIVE_REPO_URL="https://github.com/hivecommons/hive.git"
HIVE_BRANCH="${HIVE_BRANCH:-v4}"
HIVE_DIR=/opt/hive

while [[ $# -gt 0 ]]; do
  case "$1" in
    --level)           ACMM_LEVEL="$2"; shift 2 ;;
    --repo)            TARGET_REPO="$2"; shift 2 ;;
    --agents)          AGENTS="$2"; shift 2 ;;
    --gh-token)        GH_TOKEN_ARG="$2"; shift 2 ;;
    --dashboard-token) DASHBOARD_TOKEN_ARG="$2"; shift 2 ;;
    --anthropic-key)   ANTHROPIC_KEY_ARG="$2"; shift 2 ;;
    --compose)         COMPOSE_FILE="$2"; shift 2 ;;
    --branch)          HIVE_BRANCH="$2"; shift 2 ;;
    --skip-build)      SKIP_BUILD=true; shift ;;
    --dry-run)         DRY_RUN=true; shift ;;
    *)                 echo "Unknown option: $1"; exit 1 ;;
  esac
done

# Secret resolution (#26058): environment first, command line as a warned
# legacy escape hatch. The install spends minutes in apt and a Docker build
# with the PAT, dashboard token and API key sitting in /proc/<pid>/cmdline
# for every local user to read, and the documented invocation also persisted
# them in the operator's shell history — the same local-user threat the
# umask-077 .env write below already defends against.
warn_argv_secret() {
  echo "WARNING: $1 passed on the command line is world-readable in ps(1) for" \
       "the whole install and is saved in the shell history; pass it via the" \
       "$2 environment variable instead (#26058)" >&2
}
[[ -n "$GH_TOKEN_ARG" ]]        && warn_argv_secret "--gh-token" "HIVE_GITHUB_TOKEN"
[[ -n "$DASHBOARD_TOKEN_ARG" ]] && warn_argv_secret "--dashboard-token" "HIVE_DASHBOARD_TOKEN"
[[ -n "$ANTHROPIC_KEY_ARG" ]]   && warn_argv_secret "--anthropic-key" "ANTHROPIC_API_KEY"

GH_TOKEN="${GH_TOKEN_ARG:-${HIVE_GITHUB_TOKEN:-}}"
DASHBOARD_TOKEN="${DASHBOARD_TOKEN_ARG:-${HIVE_DASHBOARD_TOKEN:-}}"
ANTHROPIC_KEY="${ANTHROPIC_KEY_ARG:-${ANTHROPIC_API_KEY:-}}"

# Validate required args
if [[ -z "$TARGET_REPO" ]]; then
  echo "ERROR: --repo org/repo is required"
  echo "Usage: HIVE_GITHUB_TOKEN=ghp_xxx $0 --repo org/repo [--level 2]"
  exit 1
fi

# An operator running from a terminal never needs to put the PAT on the
# command line: with nothing from env or argv and a TTY on stdin, ask for it
# quietly. The curl|bash form is never a TTY, so a piped install with no
# token still fails loudly below rather than hanging on a hidden prompt.
if [[ -z "$GH_TOKEN" && -t 0 ]]; then
  read -rs -p "GitHub PAT for ${TARGET_REPO} (input hidden): " GH_TOKEN
  echo >&2
fi

if [[ -z "$GH_TOKEN" ]]; then
  echo "ERROR: a GitHub PAT with repo read access is required."
  echo "Pass it via the environment: HIVE_GITHUB_TOKEN=ghp_xxx $0 --repo org/repo"
  echo "or run from a terminal and enter it at the prompt. --gh-token works but"
  echo "exposes the token to other local users via ps(1) and to shell history (#26058)."
  exit 1
fi

# Test seam for bin/hive-setup.test.sh: everything below this point installs
# packages and drives Docker, which CI cannot do, so the test stops at this
# boundary and asserts on the parsing and secret resolution above. The
# summary names each secret's SOURCE, never its value — a mode that prints
# secret values out of an installer would be its own security finding.
if [[ "${HIVE_SETUP_PARSE_ONLY:-0}" = "1" ]]; then
  secret_src() {
    if   [[ -n "$1" ]]; then echo argv
    elif [[ -n "$2" ]]; then echo env
    else                      echo none
    fi
  }
  echo "repo=${TARGET_REPO}"
  echo "gh-token=$(secret_src "$GH_TOKEN_ARG" "${HIVE_GITHUB_TOKEN:-}")"
  echo "dashboard-token=$(secret_src "$DASHBOARD_TOKEN_ARG" "${HIVE_DASHBOARD_TOKEN:-}")"
  echo "anthropic-key=$(secret_src "$ANTHROPIC_KEY_ARG" "${ANTHROPIC_API_KEY:-}")"
  exit 0
fi

# Default agents by ACMM level
if [[ -z "$AGENTS" ]]; then
  case "$ACMM_LEVEL" in
    1) echo "L1 is local tooling — no hive server needed."; exit 0 ;;
    2) AGENTS="supervisor scanner reviewer" ;;
    3) AGENTS="supervisor scanner reviewer architect" ;;
    4) AGENTS="supervisor scanner reviewer architect outreach sec-check" ;;
    *) AGENTS="supervisor scanner reviewer architect outreach sec-check strategist quality" ;;
  esac
fi

# Auto-generate dashboard token if not provided. The token is the dashboard's
# only credential, so generation must never silently downgrade to a predictable
# value (#26059): the old `|| echo "hive-$(date +%s)"` fallback produced a token
# guessable from the install time whenever openssl was missing — and openssl's
# stderr was discarded, so the operator never saw the downgrade. Try openssl
# first, then /dev/urandom, and fail closed (require --dashboard-token) when
# neither strong source is available. stderr is deliberately not silenced: a
# degraded path must be visible in the install log.
generate_dashboard_token() {
  local hex=""
  if command -v openssl >/dev/null 2>&1; then
    hex="$(openssl rand -hex 16)" || hex=""
  else
    echo "hive-setup: openssl not found; generating dashboard token from /dev/urandom" >&2
  fi
  if [[ "$hex" =~ ^[0-9a-f]{32}$ ]]; then
    printf '%s\n' "$hex"
    return 0
  fi
  if [[ -n "$hex" ]]; then
    echo "hive-setup: openssl rand failed; generating dashboard token from /dev/urandom" >&2
  fi
  hex="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')" || hex=""
  if [[ "$hex" =~ ^[0-9a-f]{32}$ ]]; then
    printf '%s\n' "$hex"
    return 0
  fi
  return 1
}

if [[ -z "$DASHBOARD_TOKEN" ]]; then
  if ! DASHBOARD_TOKEN="$(generate_dashboard_token)"; then
    echo "ERROR: cannot generate a strong dashboard auth token (no openssl, no readable /dev/urandom)"
    echo "       Pass --dashboard-token explicitly."
    exit 1
  fi
fi

TARGET_ORG="${TARGET_REPO%%/*}"
TARGET_REPO_NAME="${TARGET_REPO##*/}"

log() { echo "[hive-setup] $*"; }
run() {
  if $DRY_RUN; then
    echo "[dry-run] $*"
  else
    eval "$@"
  fi
}

# ── Supply-chain pin (issue #28541) ─────────────────────────────────────────
# SHA-256 of Docker's APT signing key, as published at
# https://download.docker.com/linux/ubuntu/gpg — pinned 2026-12-30. apt trusts
# this key for packages installed as root, so it only reaches the path the apt
# source names once its digest matches. The same pin is in bin/hive-setup.sh,
# bin/hive-prereq-check.sh and src/deploy/bootstrap-lxc.sh (each must run
# standalone, so none can source a shared file);
# src/deploy/test_supply_chain_pins.sh keeps them in lockstep. Before bumping,
# re-verify the new key against Docker's documented fingerprint
# (9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88):
#   curl -fsSL https://download.docker.com/linux/ubuntu/gpg | gpg --show-keys --with-fingerprint
#   curl -fsSL https://download.docker.com/linux/ubuntu/gpg | sha256sum
DOCKER_APT_KEY_SHA256="1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570"

# fetch_verified <url> <expected-sha256> <dest-file>
# Downloads url to <dest-file>.unverified and renames it to dest (mode 0644)
# only if its SHA-256 matches the pin. On download failure or mismatch it
# returns non-zero and leaves dest untouched; a rejected download stays at
# <dest-file>.unverified, which nothing reads, for inspection.
fetch_verified() {
  local url="$1" expected="$2" dest="$3" got
  if ! curl -fsSL -o "${dest}.unverified" "$url"; then
    echo "ERROR: download failed: $url" >&2
    return 1
  fi
  got="$(sha256sum "${dest}.unverified" | awk '{print $1}')"
  if [[ "$got" != "$expected" ]]; then
    echo "ERROR: SHA-256 mismatch for $url — refusing to use it (expected ${expected}, got ${got}). If upstream legitimately changed, review the new content and refresh the pin." >&2
    return 1
  fi
  chmod 0644 "${dest}.unverified" && mv -f "${dest}.unverified" "$dest"
}

log "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
log "Hive Setup (Docker-based)"
log "  Target:  ${TARGET_REPO}"
log "  Branch:  ${HIVE_BRANCH}"
log "  Level:   L${ACMM_LEVEL}"
log "  Agents:  ${AGENTS}"
log "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo ""

# Fix locale (common LXC issue)
export DEBIAN_FRONTEND=noninteractive
locale-gen en_US.UTF-8 2>/dev/null || true
export LANG=en_US.UTF-8

# ── Phase 1: System packages ──────────────────────────────────────
log "Phase 1/8: Installing system packages..."
run "apt-get update -qq"
run "apt-get install -y -qq ca-certificates curl gnupg lsb-release git jq"

# ── Phase 2: Docker Engine ───────────────────────────────────────
log "Phase 2/8: Installing Docker..."

if ! command -v docker &>/dev/null; then
  run "install -m 0755 -d /etc/apt/keyrings"
  # Fails closed: a mismatch aborts the setup (set -e) before apt trusts the key.
  run "fetch_verified https://download.docker.com/linux/ubuntu/gpg ${DOCKER_APT_KEY_SHA256} /etc/apt/keyrings/docker.asc"
  run 'echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo $VERSION_CODENAME) stable" > /etc/apt/sources.list.d/docker.list'
  run "apt-get update -qq"
  run "apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-compose-plugin"
else
  log "  Docker already installed: $(docker --version)"
fi

# ── Phase 3: Clone hive repo ─────────────────────────────────────
log "Phase 3/8: Cloning hive repo..."

if [[ -d "${HIVE_DIR}/.git" ]]; then
  log "  Repo exists, pulling latest..."
  run "cd ${HIVE_DIR} && git pull --rebase origin ${HIVE_BRANCH}"
else
  run "git clone --branch ${HIVE_BRANCH} --single-branch ${HIVE_REPO_URL} ${HIVE_DIR}"
fi

# ── Phase 4: Build Docker image ──────────────────────────────────
if ! $SKIP_BUILD; then
  log "Phase 4/8: Building Docker image (this takes 2-5 minutes)..."
  run "cd ${HIVE_DIR} && docker compose -f src/docker-compose.yaml build"
else
  log "Phase 4/8: Skipping build (--skip-build)"
fi

# ── Phase 5: Generate hive.yaml ──────────────────────────────────
log "Phase 5/8: Generating project config..."

PR_ENABLED=false
[[ "$ACMM_LEVEL" -ge 3 ]] && PR_ENABLED=true

HIVE_YAML="${HIVE_DIR}/src/deploy/hive-${TARGET_REPO_NAME}.yaml"

# Build agents YAML block
AGENTS_YAML=""
for agent in $AGENTS; do
  case "$agent" in
    supervisor) MODEL="claude-sonnet-4-6"; STALE=3600 ;;
    scanner)    MODEL="claude-opus-4.6";   STALE=1800 ;;
    reviewer)   MODEL="claude-sonnet-4-6"; STALE=2400 ;;
    architect)  MODEL="claude-opus-4.6";   STALE=9000 ;;
    *)          MODEL="claude-sonnet-4-6"; STALE=2400 ;;
  esac
  AGENTS_YAML="${AGENTS_YAML}
  ${agent}:
    enabled: true
    backend: copilot
    model: ${MODEL}
    beads_dir: /data/beads/${agent}
    clear_on_kick: true
    cli_pinned: true
    stale_timeout: ${STALE}
    restart_strategy: immediate
    launch_cmd: \"agent-launch.sh --backend copilot --model ${MODEL}\"
    display_name: ${agent}"
done

cat > "$HIVE_YAML" << YAMLEOF
# Hive config for ${TARGET_REPO} (ACMM Level ${ACMM_LEVEL})
# Auto-generated by hive-setup.sh on $(date -u +%Y-%m-%dT%H:%M:%SZ)

project:
  org: ${TARGET_ORG}
  name: ${TARGET_REPO_NAME}
  repos:
    - ${TARGET_REPO_NAME}
  # ai_author: <bot-login>   # leave unset to author as the App bot; never a maintainer's own login
  primary_repo: ${TARGET_REPO_NAME}
  acmm_level: ${ACMM_LEVEL}
  open_prs: ${PR_ENABLED}

policies:
  repo: https://github.com/hivecommons/hive
  path: examples/${TARGET_REPO_NAME}/agents/
  local_dir: /data/policies
  poll_interval: 5m

agents:${AGENTS_YAML}

governor:
  eval_interval_s: 300
  modes:
    busy:
      threshold: 10
$(for a in $AGENTS; do echo "      ${a}: 15m"; done)
    quiet:
      threshold: 3
$(for a in $AGENTS; do echo "      ${a}: 30m"; done)
    idle:
      threshold: 0
$(for a in $AGENTS; do echo "      ${a}: 1h"; done)
  labels:
    exempt:
      - hold
      - do-not-merge
  sensing:
    gh_rate_patterns:
      - "API rate limit exceeded"
      - "secondary rate limit"
    cli_exclude_patterns:
      - "out of extra usage"
    ttl_seconds: 900
    pullback_seconds: 900
  health:
    healthcheck_interval: 300
    restart_cooldown: 60
    model_lock: false

github:
  token: \${HIVE_GITHUB_TOKEN}

notifications:
  ntfy:
    server: \${NTFY_SERVER}
    topic: \${NTFY_TOPIC}

dashboard:
  port: 3001
  auth_token: \${HIVE_DASHBOARD_TOKEN}

data:
  metrics_dir: /data/metrics
  logs_dir: /data/logs
  claude_sessions_dir: /data/home/.claude/projects
YAMLEOF

log "  Config: ${HIVE_YAML}"

# ── Phase 6: Generate docker-compose override ────────────────────
log "Phase 6/8: Generating docker-compose file..."

COMPOSE_OUT="${HIVE_DIR}/src/deploy/docker-compose.${TARGET_REPO_NAME}.yaml"

cat > "$COMPOSE_OUT" << COMPEOF
services:
  hive:
    build:
      context: ../..
      dockerfile: src/Dockerfile
    container_name: hive-${TARGET_REPO_NAME}
    restart: unless-stopped
    ports:
      # SECURITY: only the authenticating dashboard port is published, matching
      # src/docker-compose.yaml. :7681 (the raw writable ttyd terminal) is
      # intentionally NOT published — the terminal is reached through
      # :3001/terminal, which authenticates first. Publishing 7681 exposed an
      # unauthenticated shell into the credential-holding container (#26078).
      - "3001:3001"
    volumes:
      - ./hive-${TARGET_REPO_NAME}.yaml:/etc/hive/hive.yaml:ro
      - hive-data:/data
      - ./secrets:/secrets:ro
    environment:
      - HIVE_GITHUB_TOKEN=\${HIVE_GITHUB_TOKEN}
      - HIVE_DASHBOARD_TOKEN=\${HIVE_DASHBOARD_TOKEN}
      - ANTHROPIC_API_KEY=\${ANTHROPIC_API_KEY}
      - NTFY_SERVER=\${NTFY_SERVER}
      - NTFY_TOPIC=\${NTFY_TOPIC}
    healthcheck:
      test: ["CMD", "curl", "-sf", "http://127.0.0.1:3001/api/health"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 120s

volumes:
  hive-data:
COMPEOF

log "  Compose: ${COMPOSE_OUT}"

# ── Phase 7: Create .env ─────────────────────────────────────────
log "Phase 7/8: Writing .env file..."

ENV_FILE="${HIVE_DIR}/.env"
# Contains live credentials. Remove any stale copy (an older run may have left
# it 0644) and create the new one under umask 077 so it is 0600 from the first
# byte — no touch-then-chmod window where another local user could open it.
rm -f "$ENV_FILE"
(
  umask 077
  cat > "$ENV_FILE" << ENVEOF
HIVE_GITHUB_TOKEN=${GH_TOKEN}
HIVE_DASHBOARD_TOKEN=${DASHBOARD_TOKEN}
ANTHROPIC_API_KEY=${ANTHROPIC_KEY}
NTFY_SERVER=
NTFY_TOPIC=hive-${TARGET_REPO_NAME}
ENVEOF
)

log "  .env: ${ENV_FILE}"

# ── Phase 8: Start container ────────────────────────────────────
log "Phase 8/8: Starting hive container..."

run "cd ${HIVE_DIR}/src/deploy && docker compose -f docker-compose.${TARGET_REPO_NAME}.yaml --env-file ${ENV_FILE} up -d"

# Wait for health
log "  Waiting for dashboard..."
HEALTH_OK=false
for i in $(seq 1 15); do
  if curl -sf http://127.0.0.1:3001/api/health &>/dev/null; then
    HEALTH_OK=true
    break
  fi
  sleep 2
done

echo ""
log "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
if $HEALTH_OK; then
  LXC_IP=$(ip -4 addr show eth0 2>/dev/null | grep -oP '(?<=inet )\d+\.\d+\.\d+\.\d+' || hostname -I | awk '{print $1}')
  log "Hive is running!"
  log ""
  log "  Dashboard:  http://${LXC_IP}:3001"
  # :3001/terminal is the authenticated proxy path to the ttyd terminal
  # (src/proxy/README.md); the raw :7681 port is deliberately not published.
  log "  Terminal:   http://${LXC_IP}:3001/terminal"
  log "  Container:  docker logs -f hive-${TARGET_REPO_NAME}"
  log ""
  log "  Target:     ${TARGET_REPO}"
  log "  Level:      L${ACMM_LEVEL}"
  log "  Agents:     ${AGENTS}"
else
  log "Container started but dashboard not yet healthy."
  log "Check logs: docker logs hive-${TARGET_REPO_NAME}"
fi
log ""
if [[ "$ACMM_LEVEL" -le 2 ]]; then
  log "  NOTE: L${ACMM_LEVEL} mode — agents analyze and file issues"
  log "  but will NOT open PRs or modify code."
fi
log "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
