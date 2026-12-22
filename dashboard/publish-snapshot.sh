#!/usr/bin/env bash
# Build dashboard snapshots (light + classic) and push to the docs repo.
# Creates a PR and merges with a normal squash (auto-merge fallback) — never --admin.
#
# Produces:
#   public/live/hive/index.html        — default (light mode)
#   public/live/hive/light/index.html   — light mode
#   public/live/hive/classic/index.html — classic mode
#
# Usage: ./publish-snapshot.sh
# Env vars:
#   HIVE_DASHBOARD_URL  — dashboard URL (default: http://localhost:3001)
#   DOCS_REPO_DIR       — local clone of kubestellar/docs (default: /tmp/kubestellar-docs-snapshot)
#   NTFY_TOPIC          — optional ntfy topic; when set, ANY non-zero exit sends
#                         one alert (NTFY_SERVER overrides the ntfy.sh default)

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
DASHBOARD_URL="${HIVE_DASHBOARD_URL:-http://localhost:3001}"
DOCS_REPO="${DOCS_REPO_DIR:-/tmp/kubestellar-docs-snapshot}"
DOCS_REPO_SLUG="kubestellar/docs"

# ── Failure alerting (#26070) ────────────────────────────────────────────────
# Before this block, only the two Netlify branches at the very end of the
# script sent the optional ntfy alert. Every earlier failure — the missing App
# token below, an unreachable dashboard API in build-snapshot.mjs, a clone or
# fetch failure, a rejected `gh pr create` — exited under `set -e` with nothing
# but a journald line for a system oneshot unit running as the unprivileged
# dev user, and the public /live/hive
# pages silently kept serving the last successful build. One trap on EXIT is
# now the single alert path for every non-zero exit: the branches below only
# record context in FAILURE_CONTEXT and exit; only notify_failure sends.
FAILURE_CONTEXT=""
capture_failure_context() {
  FAILURE_CONTEXT="command failed: ${BASH_COMMAND}"
}
trap capture_failure_context ERR

notify_failure() {
  local rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "ERROR: snapshot publish failed (exit ${rc}): ${FAILURE_CONTEXT:-unspecified failure}" >&2
    if [ -n "${NTFY_TOPIC:-}" ]; then
      curl -s -d "Hive snapshot publish failed (exit ${rc}): ${FAILURE_CONTEXT:-unspecified failure}" \
        -H "Title: Hive snapshot publisher failed" -H "Priority: high" \
        "${NTFY_SERVER:-https://ntfy.sh}/${NTFY_TOPIC}" >/dev/null 2>&1 || true
    fi
  fi
  return "$rc"
}
trap notify_failure EXIT

# systemd delivers SIGTERM when TimeoutStartSec hits. Without a TERM trap the
# script dies inside the Netlify wait loop without running the EXIT trap,
# dropping the alert — the exact silent path #26070 files. exit 143 = 128+15
# keeps the journal informative and funnels through notify_failure above.
trap 'exit 143' TERM
trap 'exit 130' INT

GH_APP_TOKEN_FILE="/var/run/hive-metrics/gh-app-token.cache"
if [ -f "$GH_APP_TOKEN_FILE" ]; then
  GH_APP_TOKEN=$(cat "$GH_APP_TOKEN_FILE")
  DOCS_REMOTE="https://x-access-token:${GH_APP_TOKEN}@github.com/${DOCS_REPO_SLUG}.git"
  export GH_TOKEN="$GH_APP_TOKEN"
else
  echo "ERROR: no GitHub App token at $GH_APP_TOKEN_FILE"
  FAILURE_CONTEXT="no GitHub App token at $GH_APP_TOKEN_FILE"
  exit 1
fi

# Ensure docs repo clone exists
if [ ! -d "$DOCS_REPO/.git" ]; then
  git clone --depth 1 --single-branch -b main "$DOCS_REMOTE" "$DOCS_REPO"
fi

cd "$DOCS_REPO"
git remote set-url origin "$DOCS_REMOTE"
git fetch origin main
git checkout main 2>/dev/null || git checkout -b main origin/main
git reset --hard origin/main

# Build all three snapshots from the same API data
mkdir -p public/live/hive/light public/live/hive/classic public/live/hive/api-docs

node "${SCRIPT_DIR}/build-snapshot.mjs" --mode light "$DASHBOARD_URL" public/live/hive/light/index.html
node "${SCRIPT_DIR}/build-snapshot.mjs" --mode classic "$DASHBOARD_URL" public/live/hive/classic/index.html
cp public/live/hive/light/index.html public/live/hive/index.html

# Build static Redoc API docs page with inline spec
SPEC_JSON=$(curl -sf "${DASHBOARD_URL}/api/openapi.json" || cat "${SCRIPT_DIR}/openapi.json")
cat > public/live/hive/api-docs/index.html <<REDOC_EOF
<!DOCTYPE html>
<html><head>
  <title>Hive API Reference</title>
  <meta charset="utf-8"/>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link href="https://fonts.googleapis.com/css?family=Montserrat:300,400,700|Roboto:300,400,700" rel="stylesheet">
  <style>body { margin: 0; padding: 0; }</style>
</head><body>
  <div id="redoc-container"></div>
  <!-- Pinned to a specific Redoc version with a Subresource Integrity hash so a
       compromise of the CDN or a silent 'latest'-tag update cannot execute
       arbitrary script. crossorigin is required for SRI to be enforced on a
       cross-origin script. Pin matches src/proxy/server.js. -->
  <script src="https://cdn.redoc.ly/redoc/v2.1.5/bundles/redoc.standalone.js"
          integrity="sha384-0GrsyTQc9Oqd8h+b2dbc4XdR2T/DYpy0tLNNstyx+LBMUyiBbcWPbEs9aRmUcaxD"
          crossorigin="anonymous"></script>
  <script>
    var spec = ${SPEC_JSON};
    Redoc.init(spec, {}, document.getElementById('redoc-container'));
  </script>
</body></html>
REDOC_EOF
echo "Redoc API docs written to public/live/hive/api-docs/index.html"

# Check if anything changed (tracked or untracked)
git add public/live/hive/
if git diff --cached --quiet -- public/live/hive/; then
  echo "No changes to snapshot — skipping."
  git reset HEAD -- public/live/hive/ >/dev/null 2>&1
  exit 0
fi
git reset HEAD -- public/live/hive/ >/dev/null 2>&1

TIMESTAMP=$(date -u '+%Y-%m-%d %H:%M UTC')
SNAPSHOT_BRANCH="chore/hive-snapshot-$(date -u '+%Y%m%d-%H%M%S')"

git checkout -b "$SNAPSHOT_BRANCH"
git add public/live/hive/
git commit -s -m "chore: update hive dashboard snapshot $TIMESTAMP"
git push origin "$SNAPSHOT_BRANCH"

PR_URL=$(gh pr create \
  --repo "$DOCS_REPO_SLUG" \
  --title "chore: hive dashboard snapshot $TIMESTAMP" \
  --body "Automated snapshot update from hive server." \
  --head "$SNAPSHOT_BRANCH" \
  --base main 2>&1)

PR_NUM=$(echo "$PR_URL" | grep -o '[0-9]*$')
echo "Created PR #${PR_NUM}: ${PR_URL}"

# Wait for Netlify deploy-preview before merging
NETLIFY_CHECK="netlify/kubestellar-docs/deploy-preview"
NETLIFY_TIMEOUT_SECONDS=600
NETLIFY_POLL_INTERVAL=15
elapsed=0
netlify_status="pending"

echo "Waiting for Netlify deploy-preview (timeout: ${NETLIFY_TIMEOUT_SECONDS}s)..."
while [ "$elapsed" -lt "$NETLIFY_TIMEOUT_SECONDS" ]; do
  checks_output=$(gh pr checks "$PR_NUM" --repo "$DOCS_REPO_SLUG" 2>/dev/null || true)
  netlify_line=$(echo "$checks_output" | grep -i "$NETLIFY_CHECK" || true)

  if [ -n "$netlify_line" ]; then
    if echo "$netlify_line" | grep -qi "pass"; then
      netlify_status="pass"
      break
    elif echo "$netlify_line" | grep -qi "fail"; then
      netlify_status="fail"
      break
    fi
  fi

  sleep "$NETLIFY_POLL_INTERVAL"
  elapsed=$((elapsed + NETLIFY_POLL_INTERVAL))
  echo "  ...waiting (${elapsed}s/${NETLIFY_TIMEOUT_SECONDS}s)"
done

if [ "$netlify_status" = "pass" ]; then
  echo "Netlify deploy-preview passed."
  # Never --admin: branch protection is the gate, not an obstacle. A plain
  # squash lands when required checks are green; otherwise queue auto-merge.
  if gh pr merge "$PR_NUM" --repo "$DOCS_REPO_SLUG" --squash --delete-branch 2>/dev/null; then
    echo "Snapshot published via PR #${PR_NUM}."
  else
    echo "Checks still pending — enabling auto-merge on PR #${PR_NUM}."
    gh pr merge "$PR_NUM" --repo "$DOCS_REPO_SLUG" --squash --auto --delete-branch
    echo "Auto-merge enabled on PR #${PR_NUM} — will merge when checks pass."
  fi
elif [ "$netlify_status" = "fail" ]; then
  echo "ERROR: Netlify deploy-preview FAILED for PR #${PR_NUM}. NOT merging."
  echo "Check: https://github.com/${DOCS_REPO_SLUG}/pull/${PR_NUM}"
  FAILURE_CONTEXT="Netlify deploy-preview FAILED for snapshot PR #${PR_NUM} — not merged. https://github.com/${DOCS_REPO_SLUG}/pull/${PR_NUM}"
  exit 1
else
  echo "WARNING: Netlify deploy-preview timed out after ${NETLIFY_TIMEOUT_SECONDS}s for PR #${PR_NUM}. NOT merging."
  echo "Check: https://github.com/${DOCS_REPO_SLUG}/pull/${PR_NUM}"
  FAILURE_CONTEXT="Netlify deploy-preview timed out after ${NETLIFY_TIMEOUT_SECONDS}s for snapshot PR #${PR_NUM} — not merged. https://github.com/${DOCS_REPO_SLUG}/pull/${PR_NUM}"
  exit 1
fi

# Reset back to main for next run
git checkout main
git reset --hard origin/main
