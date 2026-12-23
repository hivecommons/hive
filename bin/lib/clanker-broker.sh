# shellcheck shell=bash
# clanker-broker.sh - the TASK side of the opt-in ClankeR credential broker.
#
# Sourced by the worker entry points and the hive clients they hand to the
# coding agent (bin/reviewer-farm.sh, bin/scanner-worker.sh,
# bin/hive-pr-read.sh, bin/hive-review-verdict.sh). It does nothing unless
# HIVE_CLANKER_BROKER_URL is set. When it is set, the process is the
# sandboxed half of a split worker: it holds NO hive, GitHub or model
# credential, and reaches all three through bin/clanker-broker.js, which runs
# outside the sandbox and holds them. Design: src/docs/clanker-isolation.md.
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

# clanker_broker_push_prefix prints the branch prefix this brokered worker
# may push to and open pull requests from (HIVE_CLANKER_BROKER_PUSH_PREFIX,
# informational only: the broker enforces it). Empty means the broker serves
# a role that cannot write.
clanker_broker_push_prefix() {
  printf '%s' "${HIVE_CLANKER_BROKER_PUSH_PREFIX:-}"
}

# clanker_broker_valid_push_prefix VALUE - the shape the broker accepts for
# its HIVE_BROKER_PUSH_PREFIX: one to three branch-name segments, no "." or
# "..". The task side validates the prefix it was handed with the same rule,
# both to fail closed on a typo and because the prompt note interpolates the
# value (a shape this narrow cannot carry shell syntax).
clanker_broker_valid_push_prefix() {
  local prefix="$1" seg
  [[ "$prefix" =~ ^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+){0,2}$ ]] || return 1
  local IFS='/'
  for seg in $prefix; do
    [[ "$seg" == "." || "$seg" == ".." ]] && return 1
  done
  return 0
}

# clanker_broker_prompt_note_scanner is the scanner's paragraph: unlike the
# reviewer, its turn DELIVERS on the forge, so it has to be told how to push
# and to open the pull request through the broker's narrow write routes.
clanker_broker_prompt_note_scanner() {
  local prefix
  prefix="$(clanker_broker_push_prefix)"
  cat <<NOTE
Credential broker mode (this overrides any instruction above about gh and
pushes):
- This process holds no GitHub, hive or model credential, on purpose. Do not
  look for one and do not try to log gh in: gh has no login here and none can
  be created.
- The hive commands named above work unchanged; they go through the broker.
- Read-only routes, for the repositories this worker may work on:
    git clone / git fetch https://github.com/<owner>/<repo>   (fetch only)
    curl -sS "\$HIVE_CLANKER_GITHUB_API/repos/<owner>/<repo>/..."   (GitHub REST, GET only)
- Pushing: name every branch you create and push ${prefix}/<name> (for
  example ${prefix}/fix-123). The broker forwards a push only to
  refs/heads/${prefix}/...; the default branch, tags and every other branch
  are refused. Never push to a branch this hive did not author.
- Opening the pull request (gh does not work here; use curl):
    curl -sS -X POST "\$HIVE_CLANKER_GITHUB_API/repos/<owner>/<repo>/pulls" \\
      -H 'Content-Type: application/json' \\
      -d '{"title":"...","head":"${prefix}/<name>","base":"<base>","body":"..."}'
  The head must be the same ${prefix}/<name> branch you pushed. Before
  creating it, check whether an open pull request already closes this issue
  (GET \$HIVE_CLANKER_GITHUB_API/repos/<owner>/<repo>/pulls?state=open); if
  one does, do not open a duplicate: stop and say so in your exit message.
- Every other host and every other write is refused by design. If the change
  needs something those routes cannot give, say so in your exit message; do
  not work around the refusal.
NOTE
}
