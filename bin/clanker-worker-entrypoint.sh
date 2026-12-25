#!/bin/bash
# clanker-worker-entrypoint.sh - stage the agent turn's GitHub credential for
# ONE Clanker worker pod (lane or farm), then exec the worker loop.
#
# bin/clanker-worker-k8s.sh runs this as the pod command in front of
# bin/scanner-worker.sh or bin/reviewer-farm.sh. The worker loops keep their
# own gate/lane/claim token for themselves and strip its env before launching
# the agent (bin/scanner-worker.sh run_agent, bin/reviewer-farm.sh), so
# without this wrapper the agent turn in a fresh pod holds no GitHub
# credential at all - no gh auth, no git credential helper, no git identity -
# and cannot push or open the PR its policy asks for. This is the lane/farm
# counterpart of the staging bin/producer-entrypoint.sh does for a producer
# turn, from the same mounted Secret the worker itself reads:
#
#   HIVE_AGENT_TOKEN_CACHE  a 0600 copy of the role's own token at
#                           ~/.config/hive/worker-gh-token.cache. The gh
#                           wrapper reads the PATH per call and injects the
#                           token itself (bin/gh-wrapper.sh), so no token
#                           value ever sits in the environment; git reads the
#                           same cache through the helper below.
#   git identity            HIVE_CONTRIBUTOR_USERNAME (the login the token
#                           belongs to; set it in the worker ConfigMap), the
#                           producer's own <login>@users.noreply.github.com
#                           shape.
#   git credential helper   a generated helper scoped to github.com only,
#                           answering from the cache: the helper hands out
#                           the worker's GitHub token, so it must answer no
#                           other host the turn's git may contact.
#
# The relay's agent environment is matched (HIVE_AGENT_ID=contributor,
# HIVE_CONTRIBUTOR_MODE=true, a session name) so the image's gh wrapper and
# the repo's test-suite guards behave exactly as they do for a relay or
# producer turn (bin/contributor-agent.sh, bin/producer-entrypoint.sh).
#
# Usage: clanker-worker-entrypoint.sh <worker-command> [args...]
#
# Environment:
#   HIVE_SCANNER_TOKEN_FILE / HIVE_REVIEWER_TOKEN_FILE  the role's own token
#       file from the mounted Secret (the generator sets one of them; one is
#       required)
#   HIVE_CONTRIBUTOR_USERNAME  optional: the login the token belongs to.
#       Without it gh is still authenticated, but the agent's git commits and
#       pushes stay unconfigured.
set -euo pipefail

CFG="${HOME:-/home/dev}/.config/hive"
mkdir -p "$CFG"

die() { echo "clanker-worker-entrypoint: $*" >&2; exit 4; }

# The role's own token file: the scanner worker's for a lane pod, the farm's
# for a reviewer pod (the generator sets exactly one).
TOKEN_FILE="${HIVE_SCANNER_TOKEN_FILE:-${HIVE_REVIEWER_TOKEN_FILE:-}}"
[[ -n "$TOKEN_FILE" ]] || die "no token file (set HIVE_SCANNER_TOKEN_FILE or HIVE_REVIEWER_TOKEN_FILE)"
[[ -r "$TOKEN_FILE" && -s "$TOKEN_FILE" ]] ||
  die "token file '$TOKEN_FILE' is missing, unreadable or empty"

# Stage the credential ONCE, from a value this script reads directly - never
# typed by the agent. The cache is a 0600 copy in the worker's own config
# dir; HIVE_AGENT_TOKEN_CACHE is a PATH, not a credential, and is
# deliberately not scrubbed from the agent env (bin/agent-env-scrub.sh): the
# gh wrapper and git read it per call, so the token value itself never
# reaches the environment.
GH_CACHE="$CFG/worker-gh-token.cache"
cp "$TOKEN_FILE" "$GH_CACHE"
chmod 600 "$GH_CACHE"
export HIVE_AGENT_TOKEN_CACHE="$GH_CACHE"
unset GH_TOKEN GITHUB_TOKEN

# Match the relay's agent environment: the contributor identity for the gh
# wrapper, and the session marker its contributor-mode gates and the repo's
# test-suite guards key on.
export HIVE_AGENT_ID="contributor"
export HIVE_CONTRIBUTOR_MODE="true"
SESSION_ROLE="${HIVE_SCANNER_ROLE:-${HIVE_REVIEWER_FARM_ROLE:-worker}}"
export HIVE_AGENT_SESSION="${HIVE_AGENT_SESSION:-clanker-worker-$SESSION_ROLE}"

# Git identity + credential helper: what a fix turn's push owes (the same
# staging bin/producer-entrypoint.sh does). Without a username the gh calls
# still work; only the git commits and pushes stay unconfigured.
GIT_USER="${HIVE_CONTRIBUTOR_USERNAME:-${CONTRIBUTOR_USERNAME:-}}"
if [[ -n "$GIT_USER" ]]; then
  git config --global user.name "$GIT_USER"
  git config --global user.email "${GIT_USER}@users.noreply.github.com"
  CRED="$CFG/git-credential-worker.sh"
  cat > "$CRED" <<CREDEOF
#!/bin/bash
echo "username=${GIT_USER}"
echo "password=\$(cat '${GH_CACHE}')"
CREDEOF
  chmod 700 "$CRED"
  git config --global credential.https://github.com.helper "$CRED"
else
  echo "clanker-worker-entrypoint: HIVE_CONTRIBUTOR_USERNAME is not set: gh is authenticated, but the agent's git commits and pushes are not configured (set it in the worker ConfigMap)" >&2
fi

# exec so the worker loop IS the pod process: TERM reaches it directly and
# the pod's termination grace period is all it has to release its claim.
exec "$@"
