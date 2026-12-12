#!/usr/bin/env bash
# Checks the hive-action-smoke workflow (#12964) on the line it runs on.
#
# Two shapes exist and the test asserts whichever one the checkout has:
#
#   pinned  (v5 default-branch shim) the workflow pins hivecommons/hive's
#           composite action to a v6 commit and passes an `app_handle` input.
#   local   (v6, and therefore v7) the workflow uses ./.github/actions/hive
#           directly and passes a `mention_login` input, which the action
#           resolves to the relay mention (falling back to vars.HIVE_APP_HANDLE,
#           then hivecommons-hive).
#
# In both cases the test runs the action's real run: block with a gh test
# double, so it proves the comment the workflow would post starts with
# "@<login> status". The pinned shape fetches the pinned commit when it is not
# already present; no GitHub API calls are made.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SMOKE_YML="${ROOT}/.github/workflows/hive-action-smoke.yml"
TMP_ROOT="${ROOT}/.github/.test-tmp"
mkdir -p "$TMP_ROOT"
TMP="$(mktemp -d "$TMP_ROOT/hive-action-smoke.XXXXXX")"
trap 'rm -rf "$TMP"; rmdir "$TMP_ROOT" 2>/dev/null || true' EXIT

failures=0
pass() { printf '  ok: %s\n' "$*"; }
bad() {
  printf '  FAIL: %s\n' "$*"
  failures=$((failures + 1))
}
assert_eq() {
  local got="$1" want="$2" msg="$3"
  if [[ "$got" == "$want" ]]; then pass "$msg"; else bad "$msg (got '$got', want '$want')"; fi
}
assert_grep() {
  local pattern="$1" msg="$2"
  if grep -qE -- "$pattern" "$SMOKE_YML"; then pass "$msg"; else bad "$msg"; fi
}

# input_default prints the default: of one workflow_dispatch input.
input_default() {
  awk -v name="      $1:" '
    $0 == name { found = 1; next }
    found && /^      [a-z_]+:$/ { exit }
    found && /^        default:/ {
      sub(/^        default: */, "")
      gsub(/^['\'']|['\'']$/, "")
      print
      exit
    }
  ' "$SMOKE_YML"
}

LOCAL_ACTION=0
if grep -qF 'uses: ./.github/actions/hive' "$SMOKE_YML"; then
  LOCAL_ACTION=1
fi

echo 'workflow_dispatch inputs'
inputs=(issue prompt transport hive_url audience)
if [[ $LOCAL_ACTION -eq 1 ]]; then
  inputs+=(mention_login)
else
  inputs+=(app_handle)
fi
for input in "${inputs[@]}"; do
  assert_grep "^      ${input}:\$" "input ${input} is declared"
done
assert_grep '^  workflow_dispatch:$' 'workflow is dispatchable'
assert_eq "$(input_default transport)" 'comment' 'transport defaults to comment'

echo "composite action ($([[ $LOCAL_ACTION -eq 1 ]] && echo local || echo pinned))"
if [[ $LOCAL_ACTION -eq 1 ]]; then
  pass 'workflow uses the in-repo action at ./.github/actions/hive'
  assert_eq "$(input_default mention_login)" '' \
    'mention_login defaults to empty so vars.HIVE_APP_HANDLE can decide'
  assert_grep 'mention_login: \$\{\{ inputs\.mention_login \|\| vars\.HIVE_APP_HANDLE \}\}' \
    'mention_login is passed to the action, then vars.HIVE_APP_HANDLE'
  ACTION_DIR="${ROOT}/.github/actions/hive"
  if [[ -f "${ACTION_DIR}/action.yml" ]]; then
    pass 'in-repo action.yml is present'
  else
    bad 'could not read .github/actions/hive/action.yml'
  fi
else
  assert_eq "$(input_default app_handle)" 'hivecommons-hive' 'app_handle defaults to hivecommons-hive'
  assert_grep 'app_handle: \$\{\{ inputs\.app_handle \|\| vars\.HIVE_APP_HANDLE \}\}' \
    'app_handle is passed to the action, then vars.HIVE_APP_HANDLE'
  ACTION_SHA="$(sed -nE 's|^ *uses: hivecommons/hive/\.github/actions/hive@([0-9a-f]{40}) # v6.*|\1|p' "$SMOKE_YML")"
  if [[ -n "$ACTION_SHA" ]]; then pass "action pinned to ${ACTION_SHA}"; else bad 'action is not pinned to a v6 commit SHA'; fi
  if [[ -n "$ACTION_SHA" ]]; then
    ACTION_DIR="${TMP}/action"
    if ! git -C "$ROOT" cat-file -e "${ACTION_SHA}^{commit}" 2>/dev/null; then
      git -C "$ROOT" fetch --quiet --depth=1 origin "$ACTION_SHA" >/dev/null 2>&1 || true
    fi
    mkdir -p "$ACTION_DIR"
    if git -C "$ROOT" archive "$ACTION_SHA" .github/actions/hive | tar -x -C "$ACTION_DIR" 2>/dev/null; then
      ACTION_DIR="${ACTION_DIR}/.github/actions/hive"
      pass 'fetched the pinned action'
    else
      bad "could not fetch .github/actions/hive at ${ACTION_SHA}"
    fi
  else
    ACTION_DIR=""
  fi
fi

RUN_SCRIPT="${TMP}/run.sh"
if [[ -n "${ACTION_DIR}" && -f "${ACTION_DIR}/action.yml" ]]; then
  awk '
    /^      run: \|$/ { inrun = 1; next }
    inrun && /^[^ ]/ { inrun = 0 }
    inrun { sub(/^        /, ""); print }
  ' "${ACTION_DIR}/action.yml" >"$RUN_SCRIPT"
fi
if [[ -s "$RUN_SCRIPT" ]]; then pass 'extracted the action run block'; else bad 'could not extract the action run block'; fi

mkdir -p "${TMP}/bin"
cat >"${TMP}/bin/gh" <<'GH'
#!/usr/bin/env bash
# Records the comment body the action would post.
for arg in "$@"; do
  case "$arg" in
    body=*) printf '%s' "${arg#body=}" >"${GH_BODY_FILE}" ;;
  esac
done
GH
chmod +x "${TMP}/bin/gh"

# relay_body <login> <var-name> [fallback-handle]
# Runs the action's run block with the mention supplied through var-name
# (HIVE_MENTION_LOGIN_INPUT or HIVE_APP_HANDLE_INPUT) and prints the comment
# body. fallback-handle, when given, sets HIVE_APP_HANDLE for that run so the
# vars.HIVE_APP_HANDLE path can be exercised.
relay_body() {
  local login="$1" var_name="$2" fallback="${3:-}"
  local out="${TMP}/body.txt"
  rm -f "$out"
  [[ -s "$RUN_SCRIPT" ]] || return 1
  (
    unset HIVE_APP_HANDLE HIVE_MENTION_LOGIN_INPUT HIVE_APP_HANDLE_INPUT
    [[ -n "$fallback" ]] && export HIVE_APP_HANDLE="$fallback"
    # The action reads both inputs under `set -u`; the workflow's env: block
    # always supplies both, so mirror that and leave the unused one empty.
    export HIVE_MENTION_LOGIN_INPUT='' HIVE_APP_HANDLE_INPUT=''
    export "$var_name=$login"
    PATH="${TMP}/bin:${PATH}" \
      GH_BODY_FILE="$out" \
      HIVE_COMMAND=status HIVE_ISSUE_INPUT=7 HIVE_PROMPT='manual smoke from workflow_dispatch' \
      HIVE_TRANSPORT=comment HIVE_DISPATCH_URL='' HIVE_AUDIENCE=hive \
      HIVE_ACTION_PATH="$ACTION_DIR" \
      GITHUB_REPOSITORY_NAME=example/hive GITHUB_EVENT_ISSUE_NUMBER='' GITHUB_EVENT_PR_NUMBER='' \
      GITHUB_RUN_ID_VALUE=42 GITHUB_RUN_ATTEMPT_VALUE=1 GITHUB_WORKFLOW_NAME=smoke GITHUB_ACTOR_LOGIN=alice \
      bash "$RUN_SCRIPT" >/dev/null 2>&1
  ) || return 1
  cat "$out"
}

echo 'relay comment body carries the mention login'
if [[ $LOCAL_ACTION -eq 1 ]]; then
  # Empty input and no vars.HIVE_APP_HANDLE: the action's built-in default.
  body="$(relay_body '' HIVE_MENTION_LOGIN_INPUT)"
  assert_eq "$(head -n 1 <<<"$body")" '@hivecommons-hive status manual smoke from workflow_dispatch' \
    'unset mention_login falls back to hivecommons-hive'
  # vars.HIVE_APP_HANDLE, as the workflow forwards it through the input.
  assert_eq "$(relay_body 'org-hive' HIVE_MENTION_LOGIN_INPUT | head -n 1)" \
    '@org-hive status manual smoke from workflow_dispatch' \
    'mention_login from vars.HIVE_APP_HANDLE is mentioned'
  assert_eq "$(relay_body '@other-hive[bot]' HIVE_MENTION_LOGIN_INPUT | head -n 1)" \
    '@other-hive status manual smoke from workflow_dispatch' \
    'a custom mention_login is normalized and mentioned'
  # The deprecated app_handle alias must still work.
  assert_eq "$(relay_body '@legacy-hive[bot]' HIVE_APP_HANDLE_INPUT | head -n 1)" \
    '@legacy-hive status manual smoke from workflow_dispatch' \
    'the deprecated app_handle alias still resolves'
  body="$(relay_body '' HIVE_MENTION_LOGIN_INPUT)"
else
  body="$(relay_body 'hivecommons-hive' HIVE_APP_HANDLE_INPUT)"
  assert_eq "$(head -n 1 <<<"$body")" '@hivecommons-hive status manual smoke from workflow_dispatch' \
    'default app_handle is the relay mention'
  assert_eq "$(relay_body '@other-hive[bot]' HIVE_APP_HANDLE_INPUT | head -n 1)" \
    '@other-hive status manual smoke from workflow_dispatch' \
    'a custom app_handle is normalized and mentioned'
fi
if grep -qF 'hive:source=action run_id=42 run_attempt=1' <<<"$body"; then pass 'relay body carries the action marker'; else bad 'relay body is missing the action marker'; fi

if [[ $failures -gt 0 ]]; then
  printf '%d failure(s)\n' "$failures"
  exit 1
fi
echo 'all hive-action-smoke tests passed'
