#!/usr/bin/env bash
set -euo pipefail

# bootstrap-lxc.sh — Bootstrap a Proxmox LXC for Hive (Docker-based).
#
# Run this INSIDE the LXC after creation with create-lxc.sh.
#
# What it does:
#   1. Installs Docker Engine + Compose plugin
#   2. Clones the hive repo (HIVE_BRANCH, default v4)
#   3. Builds the hive Docker image
#   4. Creates a template .env file for tokens
#
# Prerequisites:
#   - Ubuntu 24.04 LXC created with create-lxc.sh
#   - LXC config includes: lxc.apparmor.profile: unconfined
#     (create-lxc.sh does this automatically)
#   - curl installed (create-lxc.sh instructions include this)
#
# Usage:
#   apt-get update -qq && apt-get install -y -qq curl
#   curl -fsSL https://raw.githubusercontent.com/hivecommons/hive/<tag-or-sha>/src/deploy/bootstrap-lxc.sh | bash
#
# Fetch this script at an immutable ref — a release tag or full commit SHA,
# never a moving branch/HEAD ref: it runs as root, so the revision that
# executes must be fixed and auditable (#26007). create-lxc.sh prints the
# command with the tag already pinned.
#
# After bootstrap, edit /opt/hive/.env and run:
#   cd /opt/hive/src/deploy && docker compose -f docker-compose.yaml --env-file /opt/hive/.env up -d

HIVE_DIR=/opt/hive
HIVE_BRANCH="${HIVE_BRANCH:-v4}"
ENV_FILE="${HIVE_DIR}/.env"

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

# Fix locale warnings (common in LXC containers)
export DEBIAN_FRONTEND=noninteractive
locale-gen en_US.UTF-8 2>/dev/null || true
export LANG=en_US.UTF-8
export LC_ALL=en_US.UTF-8

echo "=== Phase 1: System packages ==="
apt-get update -qq
apt-get install -y -qq ca-certificates curl gnupg lsb-release git jq

echo "=== Phase 2: Docker Engine ==="
install -m 0755 -d /etc/apt/keyrings
# Fails closed: a mismatch aborts the bootstrap (set -e) before apt trusts the key.
fetch_verified https://download.docker.com/linux/ubuntu/gpg "$DOCKER_APT_KEY_SHA256" /etc/apt/keyrings/docker.asc

echo \
  "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu \
  $(. /etc/os-release && echo "$VERSION_CODENAME") stable" > /etc/apt/sources.list.d/docker.list

apt-get update -qq
apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-compose-plugin

echo "=== Phase 3: Clone hive repo ==="
if [ -d "${HIVE_DIR}/.git" ]; then
  echo "Hive repo already exists at ${HIVE_DIR}, pulling latest..."
  cd "${HIVE_DIR}" && git pull --rebase origin "${HIVE_BRANCH}"
else
  git clone --branch "${HIVE_BRANCH}" --single-branch https://github.com/hivecommons/hive.git "${HIVE_DIR}"
fi

echo "=== Phase 4: Build Docker image ==="
cd "${HIVE_DIR}"
docker compose -f src/docker-compose.yaml build

echo "=== Phase 5: Create .env template ==="
if [ ! -f "${ENV_FILE}" ]; then
  # The operator fills real tokens into this file — create it under umask 077
  # so it is 0600 from the first byte, never world-readable, before or after
  # the tokens go in.
  (
  umask 077
  cat > "${ENV_FILE}" <<'ENVEOF'
# Hive environment — fill in before running docker compose up
#
# HIVE_GITHUB_TOKEN: GitHub PAT or App token with repo access
#   - For public repos: fine-grained PAT with "Public Repositories (read-only)"
#   - For org repos: classic PAT with repo scope, or use GitHub App auth
HIVE_GITHUB_TOKEN=

# HIVE_DASHBOARD_TOKEN: protects the dashboard API (generate: openssl rand -hex 32)
HIVE_DASHBOARD_TOKEN=

# ANTHROPIC_API_KEY: for Claude Code CLI inside container (optional if using Copilot backend)
ANTHROPIC_API_KEY=

# NTFY_SERVER: self-hosted ntfy URL for push notifications (optional)
NTFY_SERVER=

# NTFY_TOPIC: notification topic name (e.g., hive-myproject)
NTFY_TOPIC=
ENVEOF
  )
  echo ">>> EDIT ${ENV_FILE} with your tokens before starting <<<"
else
  # Bootstraps before this fix created the file with the default umask (0644),
  # so a re-run on an upgraded host must tighten the existing tokens too.
  chmod 600 "${ENV_FILE}"
  echo ".env already exists, skipping (permissions tightened to 0600)"
fi

echo ""
echo "============================================="
echo "  Hive bootstrap complete"
echo "============================================="
echo ""
echo "Next steps:"
echo ""
echo "  1. Edit ${ENV_FILE} with your tokens"
echo ""
echo "  2. (Optional) Create a project-specific hive.yaml:"
echo "     cp ${HIVE_DIR}/src/deploy/hive.yaml ${HIVE_DIR}/src/deploy/hive-myproject.yaml"
echo "     # Edit org, repos, agents, governor thresholds"
echo ""
echo "  3. Start hive:"
echo "     cd ${HIVE_DIR}/src/deploy"
echo "     docker compose -f docker-compose.yaml --env-file ${ENV_FILE} up -d"
echo ""
echo "  4. Check health:"
echo "     curl -sf http://localhost:3001/api/health"
echo "     docker logs -f hive"
echo ""
echo "  5. Dashboard: http://<this-lxc-ip>:3001"
echo ""
