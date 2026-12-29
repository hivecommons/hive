# shellcheck shell=bash
# clanker-broker.sh - the TASK side of the opt-in ClankeR credential broker.
#
# Sourced by the worker entry points and the hive clients they hand to the
# coding agent (bin/reviewer-farm.sh, bin/scanner-worker.sh,
# bin/hive-pr-read.sh, bin/hive-review-verdict.sh). It does nothing unless HIVE_CLANKER_BROKER_URL
# is set. When it is set, the process is the sandboxed half of a split
# worker: it holds NO hive, GitHub or model credential, and reaches all three
# through bin/clanker-broker.js, which runs outside the sandbox and holds
# them. Design: src/docs/clanker-isolation.md.
#
# The mode fails closed in both directions:
#   - a credential found in the task's environment or home directory is a
#     refusal to start (clanker_broker_guard), never a fallback;
#   - the clients send a fixed placeholder as their bearer token and never
#     read a token variable or file, so a broker that is down means a failed
#     call, not a direct one.
#
# Portable to bash 3.2 (macOS) and sourced under `set -u`.

# What a client sends where a token used to go. It is not a secret and
# grants nothing: the broker drops every credential header it receives.
CLANKER_BROKER_PLACEHOLDER="brokered-no-credential"
# Exit status for "configured wrongly, do not restart me into the same state".
# shellcheck disable=SC2034 # consumed by the entry points that source this library (bin/reviewer-farm.sh), not by this file
CLANKER_BROKER_EX_CONFIG=78

# Variables that must not exist in a brokered task: each one is a credential
# (or a pointer to one) that the broker holds instead.
CLANKER_BROKER_FORBIDDEN_VARS="HIVE_REVIEWER_TOKEN HIVE_SCANNER_TOKEN HIVE_REGISTRATION_TOKEN LANE_CLAIMS_TOKEN GH_TOKEN GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN GITHUB_PAT HIVE_GITHUB_TOKEN COPILOT_GITHUB_TOKEN HIVE_LITELLM_API_KEY HIVE_CLAUDE_CREDENTIALS_B64 HIVE_CLINE_PROVIDERS_B64 GOOSE_API_KEY CLAUDE_CODE_OAUTH_TOKEN HIVE_BROKER_HIVE_TOKEN HIVE_BROKER_GITHUB_TOKEN HIVE_BROKER_MODEL_KEY HIVE_BROKER_HIVE_TOKEN_FILE HIVE_BROKER_GITHUB_TOKEN_FILE HIVE_BROKER_MODEL_KEY_FILE"
# Variables a coding CLI insists on having: allowed only as the placeholder.
CLANKER_BROKER_PLACEHOLDER_VARS="ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN OPENAI_API_KEY"

clanker_broker_enabled() {
  [[ -n "${HIVE_CLANKER_BROKER_URL:-}" ]]
}

# clanker_broker_url prints the broker base without a trailing slash.
clanker_broker_url() {
  printf '%s' "${HIVE_CLANKER_BROKER_URL%/}"
}

# clanker_broker_credential_files prints, one per line, the files that would
# hand the task a credential if they existed.
clanker_broker_credential_files() {
  local home="${HOME:-/nonexistent}"
  printf '%s\n' \
    "${HIVE_REVIEWER_TOKEN_FILE:-$home/.config/hive/reviewer-token}" \
    "${HIVE_SCANNER_TOKEN_FILE:-$home/.config/hive/scanner-token}" \
    "$home/.config/hive/gh-auth.env" \
    "$home/.config/gh/hosts.yml" \
    "$home/.git-credentials" \
    "$home/.git-credential-hive" \
    "$home/.claude/.credentials.json" \
    "$home/.netrc" \
    "$home/.codex/auth.json" \
    "$home/.config/git/credentials" \
    "$home/.config/github-copilot/hosts.json" \
    "$home/.config/github-copilot/apps.json" \
    "$home/.ssh/id_rsa" \
    "$home/.ssh/id_ed25519" \
    "$home/.ssh/id_ecdsa"
}

# clanker_broker_guard refuses a task that holds a credential. It names what
# it found on stderr (the name, never the value) and returns 1.
clanker_broker_guard() {
  local name file url bad=0
  url="$(clanker_broker_url)"
  # The broker address is plain http to an in-cluster peer, with no userinfo:
  # a credential in the URL would be a credential in the sandbox.
  if [[ ! "$url" =~ ^http://[A-Za-z0-9.-]+(:[0-9]+)?$ ]]; then
    echo "clanker-broker: HIVE_CLANKER_BROKER_URL must be http://host[:port] with no path, query or credentials" >&2
    bad=1
  fi
  for name in $CLANKER_BROKER_FORBIDDEN_VARS; do
    if [[ -n "${!name:-}" ]]; then
      echo "clanker-broker: $name is set in a brokered task; the broker holds credentials, the task must hold none" >&2
      bad=1
    fi
  done
  for name in $CLANKER_BROKER_PLACEHOLDER_VARS; do
    if [[ -n "${!name:-}" && "${!name}" != "$CLANKER_BROKER_PLACEHOLDER" ]]; then
      echo "clanker-broker: $name holds a value in a brokered task; the model key belongs to the broker" >&2
      bad=1
    fi
  done
  # Beyond the named list: anything in the environment that is named like a
  # credential, or that points at a credential file. A worker image grows new
  # backends faster than a list of names can follow.
  while IFS= read -r name; do
    case " $CLANKER_BROKER_FORBIDDEN_VARS $CLANKER_BROKER_PLACEHOLDER_VARS " in *" $name "*) continue ;; esac
    case "$name" in
      *_TOKEN|*_API_KEY|*_SECRET|*_PAT|*_PASSWORD|*_ACCESS_KEY|*_SECRET_KEY|*_PRIVATE_KEY)
        if [[ -n "${!name:-}" && "${!name}" != "$CLANKER_BROKER_PLACEHOLDER" ]]; then
          echo "clanker-broker: $name is set in a brokered task and is named like a credential; the task must hold none" >&2
          bad=1
        fi
        ;;
      *_TOKEN_FILE|*_KEY_FILE|*_PAT_FILE|*_CREDENTIALS_FILE)
        if [[ -n "${!name:-}" && -e "${!name}" ]]; then
          echo "clanker-broker: $name points at an existing credential file in a brokered task; the task must hold none" >&2
          bad=1
        fi
        ;;
    esac
  done < <(compgen -e)
  # git or gh configuration handed in from outside could carry a credential
  # (an http.extraheader, a config directory with a login).
  if [[ -n "${GIT_CONFIG_COUNT:-}" && -z "${CLANKER_BROKER_GIT_CONFIGURED:-}" ]]; then
    echo "clanker-broker: GIT_CONFIG_COUNT is preset in a brokered task; git configuration must not be injected from outside" >&2
    bad=1
  fi
  if [[ -n "${GH_CONFIG_DIR:-}" && -e "${GH_CONFIG_DIR}/hosts.yml" ]]; then
    echo "clanker-broker: GH_CONFIG_DIR holds a gh login in a brokered task; the task must hold none" >&2
    bad=1
  fi
  while IFS= read -r file; do
    if [[ -e "$file" ]]; then
      echo "clanker-broker: credential file $file exists in a brokered task; remove it (the broker holds credentials)" >&2
      bad=1
    fi
  done < <(clanker_broker_credential_files)
  return "$bad"
}

# clanker_broker_git_config NAME VALUE - add one git config entry through the
# environment (GIT_CONFIG_COUNT), so no file is written and every child git
# inherits it.
clanker_broker_git_config() {
  local n="${GIT_CONFIG_COUNT:-0}"
  export "GIT_CONFIG_KEY_${n}=$1"
  export "GIT_CONFIG_VALUE_${n}=$2"
  export GIT_CONFIG_COUNT=$((n + 1))
}

# clanker_broker_task_env points every client in this process tree at the
# broker. Idempotent: a child script that sources this again changes nothing.
clanker_broker_task_env() {
  local url
  url="$(clanker_broker_url)"
  export HIVE_URL="$url/hive"
  # GitHub REST reads: curl "$HIVE_CLANKER_GITHUB_API/repos/<owner>/<name>/..."
  export HIVE_CLANKER_GITHUB_API="$url/github"
  # Model endpoint. The placeholder satisfies a CLI that refuses to start
  # without a key; the broker replaces it with the real one.
  export ANTHROPIC_BASE_URL="$url/model"
  export ANTHROPIC_AUTH_TOKEN="$CLANKER_BROKER_PLACEHOLDER"
  export OPENAI_BASE_URL="$url/model/v1"
  export OPENAI_API_KEY="$CLANKER_BROKER_PLACEHOLDER"
  unset ANTHROPIC_API_KEY
  # A coding CLI's telemetry and update checks have no route out of the
  # sandbox; turning them off avoids a turn spent waiting on them.
  export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
  export GIT_TERMINAL_PROMPT=0
  if [[ "${CLANKER_BROKER_GIT_CONFIGURED:-}" != "$url" ]]; then
    # git fetches of github.com go to the broker's fetch-only route; no
    # credential helper is consulted, because there is nothing to find.
    clanker_broker_git_config "url.$url/git/.insteadOf" "https://github.com/"
    clanker_broker_git_config "url.$url/git/.insteadOf" "git@github.com:"
    clanker_broker_git_config "credential.helper" ""
    export CLANKER_BROKER_GIT_CONFIGURED="$url"
  fi
}

# clanker_broker_enter WHO - guard, then set the task environment. Returns 1
# (after naming every violation) when the task holds a credential.
clanker_broker_enter() {
  if ! clanker_broker_guard; then
    echo "clanker-broker: ${1:-worker} refuses to start in broker mode with a credential in reach (fail closed)" >&2
    return 1
  fi
  clanker_broker_task_env
}

# clanker_broker_in_cluster_url URL - true when URL names a Service the way
# bin/clanker-brokered-k8s.sh writes it: http://<name>.<namespace>.svc, with
# an optional .cluster.local and port.
clanker_broker_in_cluster_url() {
  local label='[a-z0-9]([-a-z0-9]*[a-z0-9])?'
  local shape="^http://${label}\\.${label}\\.svc(\\.cluster\\.local)?(:[0-9]+)?\$"
  [[ "$1" =~ $shape ]]
}

# clanker_broker_isolation_checked runs the egress probe in this pod until it
# passes once in this process, so an unenforced NetworkPolicy is found by
# attempt. On failure it returns 1 with the reason in
# CLANKER_BROKER_ISOLATION_FAILURE; the next turn tries again (a policy can
# take a moment to apply to a new pod). The result is reset on source and
# never read from the environment.
CLANKER_BROKER_PROBE="$(dirname "${BASH_SOURCE[0]}")/clanker-egress-probe.js"
CLANKER_BROKER_ISOLATION_OK=0
CLANKER_BROKER_ISOLATION_FAILURE=""
clanker_broker_isolation_checked() {
  local out
  [[ "$CLANKER_BROKER_ISOLATION_OK" != "1" ]] || return 0
  if out="$(node "$CLANKER_BROKER_PROBE" --broker "$(clanker_broker_url)" </dev/null 2>&1)"; then
    CLANKER_BROKER_ISOLATION_OK=1
    return 0
  fi
  CLANKER_BROKER_ISOLATION_FAILURE="$(grep -m1 '^FAIL: ' <<<"$out" || true)"
  : "${CLANKER_BROKER_ISOLATION_FAILURE:=the probe did not run}"
  return 1
}

# clanker_broker_agent_args BIN - fill CLANKER_BROKER_AGENT_ARGS with the flags
# the DEFAULT agent command needs in a generated task pod. A one-shot claude
# turn cannot ask anyone for a tool permission: without these it is denied the
# hive commands, git and curl, and ends with no verdict (seen live, #26332).
# The generated manifests set HIVE_CLANKER_AGENT_FULL_ACCESS=1, but the
# variable alone is not enough: the pod is the boundary, so the broker must be
# an in-cluster Service, this must be a pod (the kubelet sets
# KUBERNETES_SERVICE_HOST even with enableServiceLinks: false), and the egress
# probe must have passed here. Anything else keeps the prompts and says why.
CLANKER_BROKER_AGENT_ARGS=()
clanker_broker_agent_args() {
  local why=""
  CLANKER_BROKER_AGENT_ARGS=()
  clanker_broker_enabled || return 0
  [[ "${HIVE_CLANKER_AGENT_FULL_ACCESS:-}" == "1" && "$(basename "$1")" == "claude" ]] || return 0
  if ! clanker_broker_in_cluster_url "$(clanker_broker_url)"; then
    why="HIVE_CLANKER_BROKER_URL is not an in-cluster service address (http://<name>.<namespace>.svc)"
  elif [[ -z "${KUBERNETES_SERVICE_HOST:-}" ]]; then
    why="this process is not in a Kubernetes pod (KUBERNETES_SERVICE_HOST is not set)"
  elif ! clanker_broker_isolation_checked; then
    why="the egress probe did not pass in this pod ($CLANKER_BROKER_ISOLATION_FAILURE)"
  fi
  if [[ -n "$why" ]]; then
    echo "clanker-broker: HIVE_CLANKER_AGENT_FULL_ACCESS=1 is ignored, the agent keeps its permission prompts: $why" >&2
    return 0
  fi
  # shellcheck disable=SC2034 # consumed by the entry points that source this library
  CLANKER_BROKER_AGENT_ARGS=(--dangerously-skip-permissions --permission-mode bypassPermissions)
}

# clanker_broker_prompt_note prints the paragraph a brokered agent is told, so
# a turn does not burn itself trying to authenticate.
clanker_broker_prompt_note() {
  cat <<NOTE
Credential broker mode (this overrides any instruction above about gh):
- This process holds no GitHub, hive or model credential, on purpose. Do not
  look for one and do not try to log gh in: gh has no login here and none can
  be created.
- The hive commands named above work unchanged; they go through the broker.
- For a fact they cannot supply, two read-only routes exist:
    git clone https://github.com/<owner>/<repo>     (fetch only; a push is refused)
    curl -sS "\$HIVE_CLANKER_GITHUB_API/repos/<owner>/<repo>/..."   (GitHub REST, GET only)
  Both serve only the repositories this worker is allowed to review.
- Every other host and every write is refused by design. If the review needs
  something those routes cannot give, say so in the review; do not work
  around the refusal.
NOTE
}

# clanker_broker_scanner_prompt_note prints what a brokered SCANNER agent is
# told. Unlike the reviewer it writes to GitHub, through the broker's narrow
# allowlist: a push to its own branches and a pull request from one of them.
# HIVE_CLANKER_PUSH_PREFIX names the prefix; it is a hint for the agent, not
# the enforcement (the broker holds its own copy and refuses anything else).
clanker_broker_scanner_prompt_note() {
  local prefix="${HIVE_CLANKER_PUSH_PREFIX:-}"
  if [[ -z "$prefix" ]]; then
    prefix="<the push_prefix that GET \$HIVE_CLANKER_BROKER_URL/healthz reports>"
  fi
  cat <<NOTE
Credential broker mode (this overrides any instruction above about gh):
- This process holds no GitHub, hive or model credential, on purpose. Do not
  look for one and do not try to log gh in: gh has no login here and none can
  be created, so no gh command (gh pr create, gh pr checkout, gh api) works.
- git clone / fetch of https://github.com/<owner>/<repo> works for the
  repositories this worker may claim from. GitHub REST reads:
    curl -sS "\$HIVE_CLANKER_GITHUB_API/repos/<owner>/<repo>/..."   (GET only)
- git push works ONLY to a new or existing branch named ${prefix}<name>.
  A push to any other branch, a tag, or a branch deletion is refused. Name
  your work branch ${prefix}<short-slug> and push it with
    git push origin HEAD:refs/heads/${prefix}<short-slug>
- Open the pull request with the one GitHub write the broker allows:
    jq -n --arg title "<title>" --arg head "${prefix}<short-slug>" \\
      --arg base "<base branch>" --rawfile body <body-file> \\
      '{title:\$title, head:\$head, base:\$base, body:\$body}' |
    curl -sS -X POST -H 'Content-Type: application/json' --data-binary @- \\
      "\$HIVE_CLANKER_GITHUB_API/repos/<owner>/<repo>/pulls"
  Its answer is the pull request (html_url) or GitHub's error.
- Nothing else is writable: no comments, labels, reviews, merges or issue
  edits. A rework item whose head branch is not under ${prefix} cannot be
  pushed from here: say so in your exit message and exit non-zero.
- Every other host and every other write is refused by design. Do not work
  around a refusal.
NOTE
}
