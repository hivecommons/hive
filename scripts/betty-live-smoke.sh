#!/usr/bin/env bash
# Betty live smoke: run the production meeting persona against a real
# meetings model (and optionally live docs and web sources) through the
# meeting engine. Manual only; CI runs the deterministic conversation suite
# in pkg/meetings/betty against fakes instead.
#
# Requirements: a Go toolchain and a meetings model in the environment,
# either
#   HIVE_MEETING_LLM_ENDPOINT + HIVE_MEETING_LLM_MODEL (+ ..._API_KEY)
# or
#   HIVE_MEETING_LLM_BACKEND=claude (+ its CLI sign-in)
#
# Optional:
#   BETTY_SMOKE_LINES="Betty, what is a spoke?|Betty, what does the governor do?"
#   BETTY_SMOKE_WEB=1 BETTY_SMOKE_SEARXNG_URL=http://127.0.0.1:8080
#   BETTY_SMOKE_DOCS_SITE_ID=... BETTY_SMOKE_DOCS_KEY=... BETTY_SMOKE_DOCS_URL=...
#   BETTY_SMOKE_PRIVATE="hivecommons,hive"
#
# Usage: scripts/betty-live-smoke.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root/src"

if ! command -v go >/dev/null 2>&1; then
  echo "betty-live-smoke: go is not on PATH" >&2
  exit 1
fi

if [[ -z "${HIVE_MEETING_LLM_ENDPOINT:-}" && -z "${HIVE_MEETING_LLM_BACKEND:-}" ]]; then
  echo "betty-live-smoke: set HIVE_MEETING_LLM_ENDPOINT and HIVE_MEETING_LLM_MODEL," >&2
  echo "or HIVE_MEETING_LLM_BACKEND, to name the live model." >&2
  exit 1
fi

exec go test -tags integration -count=1 -run '^TestLiveBettyPersonaSmoke$' -v ./pkg/meetings/betty
