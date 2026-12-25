#!/usr/bin/env bash
# Behavioural tests for the worker git hooks (hivecommons/hive#26730):
# bin/lib/ai-trailers.sh (the match list), bin/lib/agent-git-hook.sh (the
# commit-msg and pre-push steps) and agent_git_hooks_env in
# bin/lib/git-identity.sh (how a launch path installs them).
# Run: bash bin/test_agent_git_hook.sh
#
# Every case runs real git in a scratch repository with the environment a
# launch path exports, so what is asserted is what a worker's commit and push
# do, not what the scripts print.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
LIB="${REPO_ROOT}/bin/lib"

PASS=0
FAIL=0
ok() { PASS=$((PASS + 1)); echo "  ok: $1"; }
bad() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

for tool in git bash; do
  command -v "$tool" >/dev/null 2>&1 || { echo "SKIP: $tool not installed"; exit 0; }
done

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# A private git world: no system or user config, no inherited GIT_* state.
while IFS= read -r name; do unset "$name"; done < <(env | sed -n 's/^\(GIT_[A-Za-z0-9_]*\)=.*/\1/p')
unset HIVE_AGENT_AI_ATTRIBUTION_FILTER XDG_STATE_HOME
export HOME="${WORK}/home"
export GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL="${HOME}/gitconfig"
mkdir -p "$HOME"
git config --global user.name octo
git config --global user.email "123+octo@users.noreply.github.com"
git config --global init.defaultBranch work
git config --global commit.gpgsign false

OWN="Signed-off-by: octo <123+octo@users.noreply.github.com>"
HUMAN="Co-authored-by: dana <4+dana@users.noreply.github.com>"
TOOL_COAUTHOR="Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
TOOL_SIGNOFF="Signed-off-by: Claude Opus 5.5 <noreply@anthropic.com>"

# shellcheck source=bin/lib/ai-trailers.sh
source "${LIB}/ai-trailers.sh"
# shellcheck source=bin/lib/git-identity.sh
source "${LIB}/git-identity.sh"

echo "the match list"
while IFS= read -r identity; do
  [[ -n "$identity" ]] || continue
  if ai_trailer_is_tool "$identity"; then ok "tool: $identity"; else bad "not matched as a tool: $identity"; fi
done <<'EOF'
Claude Opus 5.5 <noreply@anthropic.com>
claude sonnet 4 <someone@example.com>
Claude Code
CLAUDE CODE <x@example.com>
Claude <noreply@anthropic.com>
Anthropic <team@example.com>
Copilot <223556219+Copilot@users.noreply.github.com>
GitHub Copilot
somebody <198982749+copilot-swe-agent[bot]@users.noreply.github.com>
Codex <codex@openai.com>
OpenAI Codex
OpenAI
Gemini <gemini@example.com>
Goose
Cursor Agent <cursoragent@cursor.com>
EOF
while IFS= read -r identity; do
  [[ -n "$identity" ]] || continue
  if ai_trailer_is_tool "$identity"; then bad "a person matched as a tool: $identity"; else ok "person: $identity"; fi
done <<'EOF'
Claude Dupont <claude.dupont@example.com>
Claude <claude@example.com>
Gemini Rossi <gemini.rossi@example.com>
Dana Copilot <dana@example.com>
Codex Smith <codex.smith@openai.com>
Ada Goose <ada@example.com>
Sam Anthropic <sam@anthropic.com>
octo <123+octo@users.noreply.github.com>
claudette <7+claudette@users.noreply.github.com>
EOF
if ai_trailer_line_matches "> ${TOOL_COAUTHOR}"; then bad "a quoted trailer matched"; else ok "a quoted trailer is left alone"; fi
if ai_trailer_line_matches "Generated with care by the release script"; then bad "a sentence matched as a footer"; else ok "a sentence starting with Generated with is not a footer"; fi

# new_repo <name>: a scratch repository with one base commit, made without hooks.
new_repo() {
  local dir="${WORK}/$1"
  git init -q "$dir"
  git -C "$dir" -c core.hooksPath=/dev/null commit -q --allow-empty -m "base" -m "$OWN"
  printf '%s' "$dir"
}

HOOK_ENV=()
while IFS= read -r kv; do
  [[ -n "$kv" ]] && HOOK_ENV+=("$kv")
done < <(agent_git_hooks_env "${LIB}/agent-git-hook.sh")
# worker <dir> <git args>: git as a launched worker runs it.
worker() {
  local dir="$1"
  shift
  env "${HOOK_ENV[@]}" git -C "$dir" "$@"
}
message() { git -C "$1" log -1 --format=%B "${2:-HEAD}"; }

echo "agent_git_hooks_env"
if [[ "${#HOOK_ENV[@]}" -eq 3 && "${HOOK_ENV[0]}" == "GIT_CONFIG_COUNT=1" && "${HOOK_ENV[1]}" == "GIT_CONFIG_KEY_0=core.hooksPath" ]]; then
  ok "prints one core.hooksPath pair"
else
  bad "unexpected environment: ${HOOK_ENV[*]:-<none>}"
fi
HOOK_DIR="${HOOK_ENV[2]#GIT_CONFIG_VALUE_0=}"
if [[ -x "${HOOK_DIR}/commit-msg" && -x "${HOOK_DIR}/pre-push" && -x "${HOOK_DIR}/pre-commit" ]]; then
  ok "writes an executable shim per hook name"
else
  bad "shims missing under ${HOOK_DIR}"
fi
appended="$(GIT_CONFIG_COUNT=2 agent_git_hooks_env "${LIB}/agent-git-hook.sh" | tr '\n' ' ')"
if [[ "$appended" == "GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_2=core.hooksPath GIT_CONFIG_VALUE_2="* ]]; then
  ok "appends after the pairs the environment already carries"
else
  bad "did not append: $appended"
fi
if [[ -z "$(HIVE_AGENT_AI_ATTRIBUTION_FILTER=off agent_git_hooks_env "${LIB}/agent-git-hook.sh")" ]]; then
  ok "prints nothing when the filter is switched off"
else
  bad "printed an environment with the filter off"
fi
if agent_git_hooks_env "${LIB}/no-such-hook.sh" >/dev/null 2>&1; then bad "accepted a missing hook script"; else ok "refuses a missing hook script"; fi

echo "commit-msg"
repo="$(new_repo strip)"
out="$(worker "$repo" commit --allow-empty -s -m "fix: a

Why.

🤖 Generated with [Claude Code](https://claude.com/claude-code)

${TOOL_SIGNOFF}

${TOOL_COAUTHOR}
Co-Authored-By: Claude Code
${HUMAN}" 2>&1)"
want="fix: a

Why.

${HUMAN}
${OWN}"
if [[ "$(message "$repo")" == "$want" ]]; then
  ok "tool lines are removed; the human co-author and the committer's sign-off stay"
else
  bad "message after the hook:"
  message "$repo" | sed 's/^/      | /'
fi
if grep -qF "removed an AI tool line from this commit message: ${TOOL_COAUTHOR}" <<<"$out"; then
  ok "the hook says which line it removed"
else
  bad "no removal notice in: $out"
fi

repo="$(new_repo human)"
clean="fix: b

Signed-off-by: Claude Dupont <claude.dupont@example.com>
${HUMAN}
${OWN}"
worker "$repo" commit -q --allow-empty -m "$clean"
if [[ "$(message "$repo")" == "$clean" ]]; then
  ok "a person whose name holds a tool's word keeps every trailer"
else
  bad "a human trailer was changed:"
  message "$repo" | sed 's/^/      | /'
fi

repo="$(new_repo other-author)"
theirs="fix: theirs

${TOOL_COAUTHOR}
Signed-off-by: dana <dana@example.com>"
worker "$repo" commit -q --allow-empty --author "dana <dana@example.com>" -m "$theirs"
if [[ "$(message "$repo")" == "$theirs" ]]; then
  ok "a commit somebody else authored keeps its message"
else
  bad "another author's message was changed"
fi

repo="$(new_repo existing-clone)"
worker "$repo" commit -q --allow-empty -s -m "fix: c

${TOOL_COAUTHOR}" 2>/dev/null
if [[ "$(message "$repo")" == "fix: c

${OWN}" ]]; then
  ok "a repository that existed before the launch is covered"
else
  bad "the hook did not run in a pre-existing repository"
fi

repo="$(new_repo off)"
HIVE_AGENT_AI_ATTRIBUTION_FILTER=off worker "$repo" commit -q --allow-empty -m "fix: d

${TOOL_COAUTHOR}
${OWN}"
if message "$repo" | grep -qF "$TOOL_COAUTHOR"; then
  ok "HIVE_AGENT_AI_ATTRIBUTION_FILTER=off leaves the message alone"
else
  bad "the switch did not turn the hook off"
fi

echo "the repository's own hooks"
repo="$(new_repo own-hooks)"
cat > "${repo}/.git/hooks/commit-msg" <<'EOF'
#!/bin/sh
cp "$1" "$(git rev-parse --git-dir)/seen-by-own-hook"
grep -q 'REJECT' "$1" && exit 7
exit 0
EOF
chmod +x "${repo}/.git/hooks/commit-msg"
worker "$repo" commit -q --allow-empty -s -m "fix: e

${TOOL_COAUTHOR}" 2>/dev/null
if [[ -f "${repo}/.git/seen-by-own-hook" ]] && ! grep -qF "$TOOL_COAUTHOR" "${repo}/.git/seen-by-own-hook"; then
  ok "the repository's commit-msg hook still runs, on the cleaned message"
else
  bad "the repository's own commit-msg hook did not run after the worker's"
fi
if worker "$repo" commit -q --allow-empty -s -m "REJECT" >/dev/null 2>&1; then
  bad "the repository's own refusal was lost"
else
  ok "the repository's own hook can still refuse a commit"
fi

repo="$(new_repo own-hookspath)"
mkdir -p "${repo}/.husky"
cat > "${repo}/.husky/pre-commit" <<'EOF'
#!/bin/sh
echo ran > "$(git rev-parse --git-dir)/husky-ran"
EOF
chmod +x "${repo}/.husky/pre-commit"
git -C "$repo" config core.hooksPath .husky
worker "$repo" commit -q --allow-empty -s -m "fix: f"
if [[ -f "${repo}/.git/husky-ran" ]]; then
  ok "a repository's own core.hooksPath is honoured"
else
  bad "the hook in the repository's own core.hooksPath did not run"
fi

echo "pre-push"
# push_repo <name>: a repository with a bare origin holding the base commit.
push_repo() {
  local dir
  dir="$(new_repo "$1")"
  git init -q --bare "${WORK}/$1.git"
  git -C "$dir" remote add origin "${WORK}/$1.git"
  git -C "$dir" -c core.hooksPath=/dev/null push -q origin work
  printf '%s' "$dir"
}

repo="$(push_repo push-refused)"
git -C "$repo" -c core.hooksPath=/dev/null commit -q --allow-empty -m "fix: g

${TOOL_SIGNOFF}
${OWN}"
sha="$(git -C "$repo" rev-parse HEAD)"
out="$(worker "$repo" push origin work 2>&1)"
rc=$?
if [[ "$rc" -ne 0 ]] && grep -qF "push refused: commit ${sha:0:12} (fix: g) carries an AI tool line: ${TOOL_SIGNOFF}" <<<"$out"; then
  ok "a push of the committer's own commit with a tool sign-off is refused, naming commit and line"
else
  bad "push was not refused (rc=${rc}): $out"
fi
if [[ "$(git -C "${WORK}/push-refused.git" rev-parse work)" != "$sha" ]]; then
  ok "nothing reached the remote"
else
  bad "the refused commit reached the remote"
fi
worker "$repo" commit -q --allow-empty --amend --no-edit 2>/dev/null
if worker "$repo" push -q origin work 2>/dev/null && ! message "$repo" | grep -qF "$TOOL_SIGNOFF"; then
  ok "amending the commit removes the line and the push goes through"
else
  bad "the push still fails after the amend the refusal asks for"
fi

repo="$(push_repo push-others)"
git -C "$repo" -c core.hooksPath=/dev/null -c user.name=dana -c user.email=dana@example.com \
  commit -q --allow-empty -m "fix: h

${TOOL_COAUTHOR}
Signed-off-by: dana <dana@example.com>"
if worker "$repo" push -q origin work 2>/dev/null; then
  ok "another committer's commit is not judged"
else
  bad "a push carrying somebody else's commit was refused"
fi

repo="$(push_repo push-clean)"
worker "$repo" commit -q --allow-empty -s -m "fix: i

Signed-off-by: Claude Dupont <claude.dupont@example.com>"
if worker "$repo" push -q origin work:refs/heads/new-branch 2>/dev/null; then
  ok "a clean commit pushes to a new branch"
else
  bad "a clean push was refused"
fi

repo="$(push_repo push-own-hook)"
cat > "${repo}/.git/hooks/pre-push" <<'EOF'
#!/bin/sh
cat > "$(git rev-parse --git-dir)/pre-push-stdin"
echo "sandbox: git push refused" >&2
exit 1
EOF
chmod +x "${repo}/.git/hooks/pre-push"
worker "$repo" commit -q --allow-empty -s -m "fix: j"
out="$(worker "$repo" push origin work 2>&1)"
rc=$?
if [[ "$rc" -ne 0 ]] && grep -qF "sandbox: git push refused" <<<"$out" && grep -q "refs/heads/work" "${repo}/.git/pre-push-stdin"; then
  ok "the repository's own pre-push hook still runs, with the push lines on stdin, and can refuse"
else
  bad "the repository's own pre-push hook was bypassed (rc=${rc}): $out"
fi

echo
echo "passed: ${PASS}, failed: ${FAIL}"
[[ "$FAIL" -eq 0 ]]
