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
#
# Two settings are covered. By default only a Signed-off-by naming a tool or a
# model is removed or refused, and an agent Co-authored-by or Assisted-by
# passes untouched (CONTRIBUTING.md welcomes it). With
# HIVE_AGENT_STRIP_AI_COAUTHORS=false those are left alone.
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
unset HIVE_AGENT_AI_ATTRIBUTION_FILTER HIVE_AGENT_STRIP_AI_COAUTHORS XDG_STATE_HOME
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
TOOL_ASSISTED="Assisted-by: Claude Code"
TOOL_FOOTER="🤖 Generated with [Claude Code](https://claude.com/claude-code)"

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
if ai_trailer_line_matches "> ${TOOL_SIGNOFF}"; then bad "a quoted trailer matched"; else ok "a quoted trailer is left alone"; fi
if ai_trailer_line_matches "Generated with care by the release script" attribution; then bad "a sentence matched as a footer"; else ok "a sentence starting with Generated with is not a footer"; fi

echo "the shared table of credit lines"
while IFS='|' read -r kind line; do
  case "$kind" in tool|person) ;; *) continue ;; esac
  found=person
  if ai_trailer_line_matches "$line" attribution; then found=tool; fi
  if [[ "$found" == "$kind" ]]; then ok "${kind}: ${line}"; else bad "the table says ${kind}, the matcher ${found}: ${line}"; fi
done < "${LIB}/../../testdata/ai-credit-lines.txt"

echo "the two kinds of line"
if ai_trailer_line_matches "$TOOL_SIGNOFF"; then ok "a model's Signed-off-by matches by default"; else bad "a model's Signed-off-by did not match"; fi
for line in "$TOOL_COAUTHOR" "$TOOL_ASSISTED" "$TOOL_FOOTER"; do
  if ai_trailer_line_matches "$line"; then ok "matched by default: $line"; else bad "not matched by default: $line"; fi
  if HIVE_AGENT_STRIP_AI_COAUTHORS=false ai_trailer_line_matches "$line"; then bad "matched with the setting off: $line"; else ok "left alone with HIVE_AGENT_STRIP_AI_COAUTHORS=false: $line"; fi
  if ai_trailer_line_matches "$line" attribution; then ok "reported as attribution: $line"; else bad "not reported as attribution: $line"; fi
done
if ai_trailer_line_matches "$HUMAN"; then bad "a human co-author matched"; else ok "a human co-author never matches"; fi
# Both copies of the switch: on unless explicitly off.
for value in false 0 off no OFF; do
  if HIVE_AGENT_STRIP_AI_COAUTHORS="$value" ai_trailer_line_matches "$TOOL_COAUTHOR"; then bad "HIVE_AGENT_STRIP_AI_COAUTHORS='${value}' did not turn the co-author rule off"; else ok "HIVE_AGENT_STRIP_AI_COAUTHORS='${value}' turns the co-author rule off"; fi
  if (HIVE_AGENT_STRIP_AI_COAUTHORS="$value"; strip_ai_coauthors_enabled); then bad "strip_ai_coauthors_enabled ignores '${value}'"; else ok "strip_ai_coauthors_enabled is off for '${value}'"; fi
done
for value in true 1 on "" maybe; do
  if HIVE_AGENT_STRIP_AI_COAUTHORS="$value" ai_trailer_line_matches "$TOOL_COAUTHOR" && (HIVE_AGENT_STRIP_AI_COAUTHORS="$value"; strip_ai_coauthors_enabled); then ok "HIVE_AGENT_STRIP_AI_COAUTHORS='${value}' leaves the rule on"; else bad "HIVE_AGENT_STRIP_AI_COAUTHORS='${value}' turned the rule off"; fi
done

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
credited="fix: a

Why.

${TOOL_FOOTER}

${TOOL_SIGNOFF}

${TOOL_COAUTHOR}
${TOOL_ASSISTED}
Signed-off-by: Claude Code
${HUMAN}"

repo="$(new_repo default)"
out="$(worker "$repo" commit --allow-empty -s -m "$credited" 2>&1)"
want="fix: a

Why.

${HUMAN}
${OWN}"
if [[ "$(message "$repo")" == "$want" ]]; then
  ok "by default every tool line is removed; the human co-author and the committer's sign-off stay"
else
  bad "message after the hook (default):"
  message "$repo" | sed 's/^/      | /'
fi
if grep -qF "removed from this commit message: ${TOOL_SIGNOFF}" <<<"$out" && grep -qF "removed from this commit message: ${TOOL_COAUTHOR}" <<<"$out"; then
  ok "the hook says which lines it removed"
else
  bad "removal notice wrong: $out"
fi

repo="$(new_repo no-verify)"
worker "$repo" commit -q --no-verify --allow-empty -s -m "$credited" 2>/dev/null
if [[ "$(message "$repo")" == "$want" ]]; then
  ok "a commit made with --no-verify still keeps only the human trailers"
else
  bad "prepare-commit-msg left unexpected trailers"
fi

repo="$(new_repo lenient)"
HIVE_AGENT_STRIP_AI_COAUTHORS=false worker "$repo" commit -q --allow-empty -s -m "$credited" 2>/dev/null
want="fix: a

Why.

${TOOL_FOOTER}

${TOOL_COAUTHOR}
${TOOL_ASSISTED}
${HUMAN}
${OWN}"
if [[ "$(message "$repo")" == "$want" ]]; then
  ok "with HIVE_AGENT_STRIP_AI_COAUTHORS=false only the model's sign-offs are removed"
else
  bad "message after the hook (setting off):"
  message "$repo" | sed 's/^/      | /'
fi

repo="$(new_repo unsigned)"
out="$(worker "$repo" commit --allow-empty -m "fix: only the model signed

${TOOL_SIGNOFF}" 2>&1)"
rc=$?
if [[ "$rc" -eq 0 ]] && ! message "$repo" | grep -qi "signed-off-by" && grep -qF "now has no Signed-off-by" <<<"$out"; then
  ok "a model's sign-off is never left standing in for the committer's: it is removed and the hook says a sign-off is owed"
else
  bad "only-sign-off case (rc=${rc}): $out"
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

${TOOL_SIGNOFF}
Signed-off-by: dana <dana@example.com>"
worker "$repo" commit -q --allow-empty --author "dana <dana@example.com>" -m "$theirs"
if [[ "$(message "$repo")" == "$theirs" ]]; then
  ok "a commit somebody else authored keeps its message"
else
  bad "another author's message was changed"
fi

repo="$(new_repo existing-clone)"
worker "$repo" commit -q --allow-empty -s -m "fix: c

${TOOL_SIGNOFF}" 2>/dev/null
if [[ "$(message "$repo")" == "fix: c

${OWN}" ]]; then
  ok "a repository that existed before the launch is covered"
else
  bad "the hook did not run in a pre-existing repository"
fi

repo="$(new_repo off)"
HIVE_AGENT_AI_ATTRIBUTION_FILTER=off worker "$repo" commit -q --allow-empty -m "fix: d

${TOOL_SIGNOFF}
${OWN}"
if message "$repo" | grep -qF "$TOOL_SIGNOFF"; then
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

${TOOL_SIGNOFF}" 2>/dev/null
if [[ -f "${repo}/.git/seen-by-own-hook" ]] && ! grep -qF "$TOOL_SIGNOFF" "${repo}/.git/seen-by-own-hook"; then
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
if [[ "$rc" -ne 0 ]] && grep -qF "push refused: commit ${sha:0:12} (fix: g) carries: ${TOOL_SIGNOFF}" <<<"$out"; then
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

repo="$(push_repo push-coauthor)"
git -C "$repo" -c core.hooksPath=/dev/null commit -q --allow-empty -m "fix: credited

${TOOL_COAUTHOR}
${TOOL_ASSISTED}
${OWN}"
sha="$(git -C "$repo" rev-parse HEAD)"
out="$(worker "$repo" push origin work 2>&1)"
rc=$?
if [[ "$rc" -ne 0 ]] && grep -qF "push refused: commit ${sha:0:12} (fix: credited) carries: ${TOOL_COAUTHOR}" <<<"$out"; then
  ok "by default a push with a tool co-author is refused"
else
  bad "the co-author push was not refused (rc=${rc}): $out"
fi
if HIVE_AGENT_STRIP_AI_COAUTHORS=false worker "$repo" push -q origin work 2>/dev/null && [[ "$(git -C "${WORK}/push-coauthor.git" rev-parse work)" == "$sha" ]]; then
  ok "with HIVE_AGENT_STRIP_AI_COAUTHORS=false a push with a tool co-author and Assisted-by goes through unchanged"
else
  bad "the setting off did not let the co-author push through"
fi

repo="$(push_repo push-others)"
git -C "$repo" -c core.hooksPath=/dev/null -c user.name=dana -c user.email=dana@example.com \
  commit -q --allow-empty -m "fix: h

${TOOL_SIGNOFF}
Signed-off-by: dana <dana@example.com>"
if worker "$repo" push -q origin work 2>/dev/null; then
  ok "another committer's commit is not judged"
else
  bad "a push carrying somebody else's commit was refused"
fi

repo="$(push_repo push-rebased)"
# A rebase leaves the author's name on a commit the committer rewrote: it is
# not the committer's to reword, so the push is not refused over its message.
git -C "$repo" -c core.hooksPath=/dev/null commit -q --allow-empty \
  --author "dana <dana@example.com>" -m "fix: rebased

${TOOL_SIGNOFF}
Signed-off-by: dana <dana@example.com>"
if worker "$repo" push -q origin work 2>/dev/null; then
  ok "a rebased commit another author wrote is not judged, though the committer pushes it"
else
  bad "a push carrying a rebased commit of another author was refused"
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

# Every way the hive starts a worker, each with the switch unset and off
# (hivecommons/hive#28004). The scanner lane, the reviewer farm, the producer
# and the ClankeR roles built on them all start the CLI through agent-launch.sh.
echo "launch paths"
BIN="$(cd "${LIB}/.." && pwd)"
STUB="${WORK}/stub-cli"
cat > "$STUB" <<'EOF'
#!/bin/bash
git -C "$STUB_REPO" commit -q --allow-empty -s -m "$STUB_MESSAGE" 2>/dev/null
EOF
chmod +x "$STUB"
launched() { # launched <repo> [VAR=value...]: one commit by a CLI agent-launch.sh started
  local dir="$1"
  shift
  env "$@" STUB_REPO="$dir" STUB_MESSAGE="$credited" bash "${BIN}/agent-launch.sh" --exec "$STUB" </dev/null >/dev/null 2>&1
}
repo="$(new_repo launch-default)"
launched "$repo"
if message "$repo" | grep -qF "$HUMAN" && ! message "$repo" | grep -qi 'claude'; then
  ok "agent-launch.sh: a commit credits no tool by default"
else
  bad "agent-launch.sh default: $(message "$repo" | tr '\n' '|')"
fi
repo="$(new_repo launch-off)"
launched "$repo" HIVE_AGENT_STRIP_AI_COAUTHORS=false
if message "$repo" | grep -qF "$TOOL_COAUTHOR"; then
  ok "agent-launch.sh: an explicit off keeps the co-author"
else
  bad "agent-launch.sh off: $(message "$repo" | tr '\n' '|')"
fi

for script in scanner-worker.sh reviewer-farm.sh; do
  args() { # the claude arguments <script> adds, one per line
    HIVE_AGENT_STRIP_AI_COAUTHORS="$1" bash -c 'source "$1/lib/git-identity.sh"
      eval "$(sed -n "/^agent_attribution_args() {/,/^}/p" "$1/$2")"
      agent_attribution_args claude; printf "%s\n" "${AGENT_ATTRIBUTION_ARGS[@]+"${AGENT_ATTRIBUTION_ARGS[@]}"}"' bash "$BIN" "$script"
  }
  if args "" | grep -qF '"attribution":{"commit":"","pr":""}' && ! args off | grep -q 'attribution'; then
    ok "${script}: Claude Code's own attribution is off by default, untouched with the setting off"
  else
    bad "${script}: default '$(args "" | tr '\n' ' ')', off '$(args off | tr '\n' ' ')'"
  fi
done

copilot_seed() { # copilot_seed <home> <switch value>: the container's Copilot step
  HOME="$1" HIVE_AGENT_STRIP_AI_COAUTHORS="$2" AGENT_BACKEND=copilot bash -c 'source "$1/lib/git-identity.sh"
    eval "$(sed -n "/^seed_copilot_attribution() {/,/^fi/p" "$1/contributor-agent.sh")"' bash "$BIN"
}
mkdir -p "${WORK}/copilot-default" "${WORK}/copilot-off"
copilot_seed "${WORK}/copilot-default" ""
copilot_seed "${WORK}/copilot-off" "off"
if grep -q '"includeCoAuthoredBy": false' "${WORK}/copilot-default/.copilot/settings.json" 2>/dev/null && [[ ! -e "${WORK}/copilot-off/.copilot/settings.json" ]]; then
  ok "contributor container: the Copilot CLI's co-author is off by default, untouched with the setting off"
else
  bad "contributor container: the Copilot CLI seed does not follow the setting"
fi

# The container installs both hooks and local mode installs the worker hooks;
# the switch reaches them from the environment the container is started with.
if grep -q 'agent_git_hooks_env' "${BIN}/contributor-agent.sh" && grep -q 'configure_container_commit_hook' "${BIN}/contributor-agent.sh" \
  && grep -q 'agent_git_hooks_env' "${BIN}/../Justfile" && grep -q -- '-e HIVE_AGENT_STRIP_AI_COAUTHORS=' "${BIN}/../Justfile"; then
  ok "contributor container and local mode install the hooks, and the container is passed the switch"
else
  bad "a contributor launch path lost the hooks or the switch"
fi

# ai-trailers.sh rewrite (hivecommons/hive#28004): the message-only repair of a
# branch whose commits already credit a tool.
echo "rewrite"
raw_commit() { git -C "$1" -c core.hooksPath=/dev/null "${@:2}"; }
repo="$(new_repo rewrite)"
echo base > "${repo}/base.txt"
git -C "$repo" add base.txt
raw_commit "$repo" commit -q -m "landed

${TOOL_COAUTHOR}
${OWN}"
git -C "$repo" branch base
raw_commit "$repo" checkout -q -b side
echo side > "${repo}/side.txt"
git -C "$repo" add side.txt
raw_commit "$repo" -c user.name=dana -c user.email=dana@example.com commit -q -m "fix: side

${HUMAN}
${TOOL_COAUTHOR}
Signed-off-by: dana <dana@example.com>"
raw_commit "$repo" checkout -q work
echo one > "${repo}/one.txt"
git -C "$repo" add one.txt
raw_commit "$repo" commit -q -m "fix: clean first" -m "$OWN"
first="$(git -C "$repo" rev-parse HEAD)"
raw_commit "$repo" merge -q --no-ff side -m "merge side

${TOOL_ASSISTED}
${OWN}"
echo two > "${repo}/two.txt"
git -C "$repo" add two.txt
raw_commit "$repo" commit -q -m "fix: clean last" -m "$OWN"
before="$(git -C "$repo" rev-parse HEAD)"
facts() { git -C "$repo" log --topo-order --format='%s|%T|%an|%ae|%at|%cn|%ce|%ct' "base..$1"; }
if (cd "$repo" && bash "${LIB}/ai-trailers.sh" rewrite base) >"${WORK}/rewrite.out" 2>&1; then ok "rewrite succeeds"; else bad "rewrite failed: $(cat "${WORK}/rewrite.out")"; fi
after="$(git -C "$repo" rev-parse work)"
if [[ "$before" != "$after" && "$(facts "$before")" == "$(facts "$after")" && -z "$(git -C "$repo" status --porcelain)" ]]; then
  ok "every commit keeps its files, author, committer and dates, merge included, and the checkout stays clean"
else
  bad "the rewrite changed more than messages"
fi
if ! git -C "$repo" log --format=%B base..work | grep -qi claude && git -C "$repo" log --format=%B base..work | grep -qF "$HUMAN" \
  && git -C "$repo" log --format=%B base..work | grep -qF "Signed-off-by: dana <dana@example.com>"; then
  ok "the tool lines are gone; the human co-author and every sign-off stay"
else
  bad "messages after the rewrite: $(git -C "$repo" log --format=%B base..work | tr '\n' '|')"
fi
if git -C "$repo" merge-base --is-ancestor base work && git -C "$repo" merge-base --is-ancestor "$first" work; then
  ok "the base and the commits before the first credited one keep their ids"
else
  bad "the rewrite replaced commits it had no reason to touch"
fi
out="$(cd "$repo" && bash -s -- rewrite base < "${LIB}/ai-trailers.sh" 2>&1)"
if [[ "$(git -C "$repo" rev-parse work)" == "$after" ]] && grep -qF "nothing changed" <<<"$out"; then
  ok "run again, from stdin, it changes nothing"
else
  bad "the second run: $out"
fi
refused() { # refused <name> <author name> <author email> <message> <expected words>
  local dir out
  dir="$(new_repo "$1")"
  git -C "$dir" branch base
  raw_commit "$dir" commit -q --allow-empty --author "$2 <$3>" -m "$4"
  if out="$(cd "$dir" && bash "${LIB}/ai-trailers.sh" rewrite base 2>&1)"; then bad "$1 was rewritten"; return; fi
  if grep -qF -- "$5" <<<"$out"; then ok "$1 is refused: rewording cannot repair it"; else bad "$1: $out"; fi
}
refused "a commit written as a tool" "Claude Code" "noreply@anthropic.com" "fix: a

${OWN}" "--reset-author"
refused "a commit only a tool signed" "octo" "123+octo@users.noreply.github.com" "fix: a

${TOOL_SIGNOFF}" "own Signed-off-by"

echo
echo "passed: ${PASS}, failed: ${FAIL}"
[[ "$FAIL" -eq 0 ]]
