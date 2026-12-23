#!/usr/bin/env bash
# clanker-relay-task.sh - the TASK-POD entrypoint of the brokered contributor
# relay (hivecommons/hive#26330).
#
# Opt-in: only the manifests bin/clanker-relay-brokered-k8s.sh generates name
# this script, and a relay that does not set
# HIVE_CONTRIBUTOR_REMOTE_TASKS=1 never spawns a task pod at all. Design and
# threat model: src/docs/clanker-isolation.md.
#
# This pod is the SANDBOXED half of the split. It must hold no hive, GitHub
# or model credential, in its environment or its files — clanker_broker_enter
# (bin/lib/clanker-broker.sh) refuses to start if it finds one, and points
# every client at the credential broker instead:
#
#   git fetch/push   https://github.com/... rewritten to <broker>/git/...
#   GitHub REST      $HIVE_CLANKER_GITHUB_API (curl, GET + the fixer writes)
#   model            $ANTHROPIC_BASE_URL / $OPENAI_BASE_URL = <broker>/model
#
# What is deliberately NOT here: the contributor relay (no websocket, no
# registration token), the git credential helper the plain container
# entrypoint writes (nothing to put in it), gh (no login exists in this pod
# and none can be created), and any hive URL (the relay-role broker serves no
# hive routes; a task pod has no business calling the hive).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=bin/lib/clanker-broker.sh
source "$SCRIPT_DIR/lib/clanker-broker.sh"
# shellcheck source=bin/lib/knowledge-export.sh
source "$SCRIPT_DIR/lib/knowledge-export.sh"

# Fail closed on any credential in reach, then point every client at the
# broker. A broker that is down means a failed call, never a direct one.
clanker_broker_enter "relay task runner"

# The relay-role broker has no /hive family, and nothing in this pod may call
# the hive directly (the network policy would refuse it anyway): unset rather
# than leave a dead URL an agent could waste a turn on.
unset HIVE_URL

# The workspace layout every task prompt names: $HIVE_WORKSPACE_DIR/<owner>/<name>.
export HIVE_WORKSPACE_DIR="${HIVE_WORKSPACE_DIR:-${HOME}/workspace}"
mkdir -p "$HIVE_WORKSPACE_DIR"

# The hive knowledge export arrives with each task claim (the relay keeps it
# fresh; the download needs a registration token this pod must never hold).
# The runner overwrites $HOME/agent.md per task; the backend-specific context
# links made here keep pointing at that path for the life of the pod, exactly
# as the headless container entrypoint links them (bin/contributor-agent.sh).
mkdir -p "$HOME"
touch "$HOME/agent.md"
link_backend_knowledge "${AGENT_BACKEND:-claude}" "$HOME/agent.md" "$HOME"

exec node "$SCRIPT_DIR/clanker-relay-task.js"
