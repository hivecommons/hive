#!/usr/bin/env bash
# Exercises the real `just contribute-hive claude` container recipe against a
# stubbed runtime and a populated fake ~/.claude, and asserts what the
# container actually receives (#7836).
#
# The defect was behavioral, not textual: the recipe staged the contributor's
# ENTIRE ~/.claude — every Claude Code transcript on the machine, the full
# prompt history, paste cache, file history, plans, per-project memory and the
# private CLAUDE.md, 137 MB on the reporting host — into the sandbox where
# third-party test suites run for real. A grep for an allowlist would pass
# while a `cp -a` two lines later put the whole directory back, so the stub
# runtime lists the staged ~/.claude from inside the `run` call, before the
# recipe's cleanup trap removes it. No image, daemon, credential, or network
# is used.
#
# Run: bash src/deploy/test_contributor_claude_staging.sh
set -uo pipefail

PASS=0
FAIL=0
# Shared skip discipline (#5388): CI guarantees `just`, so a missing binary
# there is a broken test rather than a permissible skip.
# shellcheck source=src/deploy/test_lib.sh
. "$(cd "$(dirname "$0")" && pwd)/test_lib.sh"
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && [ -n "${2:-}" ] && echo "        $2"
  FAIL=$((FAIL + 1))
}
check() {
  local label="$1" want="$2" got="$3"
  if [ "$want" = "$got" ]; then pass "$label"; else fail "$label" "want: '$want'  got: '$got'"; fi
}
contains() {
  local label="$1" haystack="$2" needle="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then pass "$label"
  else fail "$label" "missing: '$needle'"; fi
}
lacks() {
  local label="$1" haystack="$2" needle="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then fail "$label" "unexpectedly present: '$needle'"
  else pass "$label"; fi
}

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
if ! command -v just >/dev/null 2>&1; then
  hive_test_skip "'just' not installed; cannot exercise the recipe"
  hive_test_report; exit $?
fi
# The recipe needs jq to stage the Claude login without its refresh token
# (#22403); without jq it stages no credential at all.
if ! command -v jq >/dev/null 2>&1; then
  hive_test_skip "'jq' not installed; cannot exercise the refresh-less Claude staging"
  hive_test_report; exit $?
fi

echo "=== contributor container stages an allowlist of ~/.claude (#7836) ==="

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAKE_HOME="$WORK/home"
STUB_BIN="$WORK/bin"
CAPTURE="$WORK/runtime-argv"
FAKE_RUNTIME_DIR="$WORK/runtime-dir"
# The recipe creates its staging dir under ${TMPDIR:-/tmp}. Pointing that at a
# private dir makes "nothing left behind" checkable.
FAKE_TMP="$WORK/tmp"
mkdir -p "$FAKE_HOME/.config/hive" "$FAKE_HOME/.config/claude-code" "$STUB_BIN" "$FAKE_RUNTIME_DIR" "$FAKE_TMP"

printf '%s\n' \
  'HIVE_HUB=wss://hive.example.test/contribute' \
  'HIVE_REGISTRATION_TOKEN=placeholder-registration-token' \
  'AGENT_BACKEND=claude' \
  > "$FAKE_HOME/.config/hive/contributor.env"
printf '%s\n' 'GH_TOKEN=placeholder-github-token' \
  > "$FAKE_HOME/.config/hive/gh-auth.env"
printf '%s\n' '{}' > "$FAKE_HOME/.config/claude-code/config.json"

# A credential the recipe's #5088 gate accepts (non-empty accessToken, no
# expiry), so the populated runs exercise the normal launch path. It carries a
# refresh token and an MCP login so the #22403 stripping is observable.
CRED_FIXTURE='{"claudeAiOauth":{"accessToken":"stub-access-token","refreshToken":"stub-refresh-token","refreshTokenExpiresAt":0,"expiresAt":0,"scopes":["user:inference"]},"mcpOAuth":{"srv":{"refreshToken":"stub-mcp-refresh"}}}'
# What the container must receive (#22403): the claudeAiOauth block with the
# access token, without the rotating refresh token, and nothing else.
STAGED_CRED_WANT='{"claudeAiOauth":{"accessToken":"stub-access-token","expiresAt":0,"scopes":["user:inference"]}}'
# An expired access token the HOST can refresh by itself (it has a refresh
# token). The container cannot, because it never receives that token.
EXPIRED_CRED_FIXTURE='{"claudeAiOauth":{"accessToken":"stub-access-token","refreshToken":"stub-refresh-token","expiresAt":1000}}'
SETTINGS_FIXTURE='{"model":"settings-fixture"}'

# populate_claude_home lays out ~/.claude the way the reporting host's looked.
# Everything outside the allowlist carries a LEAK marker, so a regression is
# attributable to a file, not just to a count.
populate_claude_home() {
  local dir="$FAKE_HOME/.claude"
  rm -rf "$dir"
  mkdir -p "$dir/projects/-home-someone-unrelated-repo/memory" \
    "$dir/paste-cache" "$dir/file-history/abc" "$dir/plans" "$dir/backups" \
    "$dir/todos" "$dir/statsig" "$dir/shell-snapshots" "$dir/session-env" \
    "$dir/plugins/repos"
  printf '%s\n' "$CRED_FIXTURE" > "$dir/.credentials.json"
  chmod 600 "$dir/.credentials.json"
  printf '%s\n' "$SETTINGS_FIXTURE" > "$dir/settings.json"
  printf '%s\n' '{"display":"LEAK-history: a prompt typed into an unrelated project"}' > "$dir/history.jsonl"
  printf '%s\n' '{"type":"user","message":"LEAK-transcript"}' > "$dir/projects/-home-someone-unrelated-repo/abc.jsonl"
  printf '%s\n' 'LEAK-memory' > "$dir/projects/-home-someone-unrelated-repo/memory/MEMORY.md"
  printf '%s\n' 'LEAK-claude-md: private global instructions' > "$dir/CLAUDE.md"
  printf '%s\n' 'LEAK-paste' > "$dir/paste-cache/1.txt"
  printf '%s\n' 'LEAK-file-history' > "$dir/file-history/abc/1.txt"
  printf '%s\n' 'LEAK-plan' > "$dir/plans/plan.md"
  printf '%s\n' 'LEAK-backup' > "$dir/backups/settings.json.bak"
  printf '%s\n' 'LEAK-todo' > "$dir/todos/1.json"
  printf '%s\n' 'LEAK-statsig' > "$dir/statsig/cache"
  printf '%s\n' 'LEAK-snapshot' > "$dir/shell-snapshots/snap.sh"
  printf '%s\n' 'LEAK-session-env' > "$dir/session-env/1.env"
  printf '%s\n' 'LEAK-plugin' > "$dir/plugins/installed_plugins.json"
}

# One implementation serves both runtime names. `run` records its argv one
# argument per line and, before returning, lists the directory that will be
# mounted at /home/dev/.claude — the recipe deletes it on exit, so this is the
# only moment the container's view of ~/.claude can be observed.
cat > "$STUB_BIN/runtime" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  run)
    shift
    printf '%s\n' "$@" > "$RUNTIME_CAPTURE"
    for arg in "$@"; do
      case "$arg" in
        *:/home/dev/.claude|*:/home/dev/.claude:*)
          src="${arg%%:/home/dev/.claude*}"
          ( cd "$src" && find . -mindepth 1 | LC_ALL=C sort ) > "$RUNTIME_CAPTURE.claude-tree"
          if [ -f "$src/.credentials.json" ]; then
            cat "$src/.credentials.json" > "$RUNTIME_CAPTURE.claude-cred"
            ( stat -c %a "$src/.credentials.json" 2>/dev/null || stat -f %Lp "$src/.credentials.json" ) > "$RUNTIME_CAPTURE.claude-mode"
          fi
          ;;
      esac
    done
    echo stub-container-id
    ;;
  inspect)
    case "$*" in
      *'.State.Running'*)   echo true ;;
      *'.State.ExitCode'*)  echo 0 ;;
      *'.State.OOMKilled'*) echo false ;;
      *) exit 1 ;;
    esac
    ;;
  logs)
    # #22412: simulate the host's Claude Code refreshing its login while the
    # container runs. The recipe's re-stage watcher is already running when it
    # tails the relay logs, so rewrite the host credential here and wait (up
    # to ~10s) for the staged copy the container reads to follow it.
    if [ -n "${RESTAGE_HOST_FIXTURE:-}" ]; then
      src="$(grep -E ':/home/dev/\.claude(:|$)' "$RUNTIME_CAPTURE" | head -n 1)"
      src="${src%%:/home/dev/.claude*}"
      printf '%s\n' "$RESTAGE_HOST_FIXTURE" > "$HOME/.claude/.credentials.json"
      for _ in $(seq 1 100); do
        [ "$(cat "$src/.credentials.json" 2>/dev/null)" = "${RESTAGE_WANT:-}" ] && break
        command -p sleep 0.1
      done
      cat "$src/.credentials.json" > "$RUNTIME_CAPTURE.restaged" 2>/dev/null
      ( stat -c %a "$src/.credentials.json" 2>/dev/null || stat -f %Lp "$src/.credentials.json" ) > "$RUNTIME_CAPTURE.restaged-mode"
      ( cd "$src" && find . -mindepth 1 | LC_ALL=C sort ) > "$RUNTIME_CAPTURE.restaged-tree"
    fi
    exit 0
    ;;
  rm|pull) exit 0 ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$STUB_BIN/runtime"
ln -s runtime "$STUB_BIN/docker"
ln -s runtime "$STUB_BIN/podman"

cat > "$STUB_BIN/gh" <<'EOF'
#!/usr/bin/env bash
[ "${1:-} ${2:-}" = "api user" ] && echo test-contributor
exit 0
EOF
cat > "$STUB_BIN/sleep" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
chmod +x "$STUB_BIN/gh" "$STUB_BIN/sleep"

run_contributor() {
  local runtime="$1"
  shift
  rm -f "$CAPTURE" "$CAPTURE.claude-tree" "$CAPTURE.claude-cred" "$CAPTURE.claude-mode" \
    "$CAPTURE.restaged" "$CAPTURE.restaged-mode" "$CAPTURE.restaged-tree"
  (
    cd "$ROOT" || exit 1
    # ANTHROPIC_API_KEY would short-circuit the credential gate; CONTRIBUTOR_MODE
    # is set per case below.
    env -u ANTHROPIC_API_KEY -u CONTRIBUTOR_MODE \
      -u HIVE_CONTAINER_MEMORY -u HIVE_CONTAINER_CPUS \
      HOME="$FAKE_HOME" PATH="$STUB_BIN:$PATH" TMPDIR="$FAKE_TMP" \
      XDG_RUNTIME_DIR="$FAKE_RUNTIME_DIR" \
      RUNTIME_CAPTURE="$CAPTURE" HIVE_CONTAINER_RUNTIME="$runtime" \
      HIVE_SKIP_VERSION_CHECK=true HIVE_SKIP_PULL=true \
      "$@" just contribute-hive claude 2>&1
  )
}

# claude_mount_source prints the host path the recipe mounted at
# /home/dev/.claude (with any :Z suffix stripped), or nothing.
claude_mount_source() {
  local line
  line="$(grep -E ':/home/dev/\.claude(:|$)' "$CAPTURE" 2>/dev/null | head -n 1)"
  printf '%s' "${line%%:/home/dev/.claude*}"
}

staged_tree() { cat "$CAPTURE.claude-tree" 2>/dev/null; }

for runtime in docker podman; do
  echo ""
  echo "-- $runtime: a populated ~/.claude --"
  populate_claude_home
  OUT="$(run_contributor "$runtime")"; RC=$?
  check "$runtime: recipe exits successfully" "0" "$RC"
  TREE="$(staged_tree)"
  check "$runtime: the container's ~/.claude holds exactly the credential and settings" \
    "$(printf '%s\n%s' ./.credentials.json ./settings.json)" "$TREE"
  for leak in history.jsonl projects CLAUDE.md paste-cache file-history plans \
      backups todos statsig shell-snapshots session-env plugins; do
    lacks "$runtime: $leak does not reach the container" "$TREE" "$leak"
  done
  check "$runtime: the staged credential is the host's access token without the refresh token (#22403)" \
    "$STAGED_CRED_WANT" "$(cat "$CAPTURE.claude-cred" 2>/dev/null)"
  lacks "$runtime: no refresh token reaches the container (#22403)" \
    "$(cat "$CAPTURE.claude-cred" 2>/dev/null)" "refresh"
  check "$runtime: the host's credential is left exactly as it was" \
    "$CRED_FIXTURE" "$(cat "$FAKE_HOME/.claude/.credentials.json")"
  contains "$runtime: the relay is told its Claude login is access-only (#22403)" \
    "$(cat "$CAPTURE" 2>/dev/null)" "HIVE_CLAUDE_LOGIN_STAGING=access-only"
  contains "$runtime: the operator is told the refresh token stayed on the host" \
    "$OUT" "access token only: the refresh token stays with the host login"
  check "$runtime: the staged credential keeps its 0600 mode" \
    "600" "$(cat "$CAPTURE.claude-mode" 2>/dev/null)"
  SRC="$(claude_mount_source)"
  case "$SRC" in
    "$FAKE_HOME/.claude")
      fail "$runtime: mounts the staged copy, not the host's ~/.claude" "the host directory itself is mounted" ;;
    "$FAKE_TMP"/hive-cli-stage.*/.claude)
      pass "$runtime: mounts the staged copy, not the host's ~/.claude" ;;
    *)
      fail "$runtime: mounts the staged copy, not the host's ~/.claude" "mount source: '$SRC'" ;;
  esac
  contains "$runtime: ~/.config/claude-code is still mounted" \
    "$(cat "$CAPTURE" 2>/dev/null)" ":/home/dev/.config/claude-code"
  contains "$runtime: the operator is told what was staged" \
    "$OUT" "Staged:    .credentials.json settings.json from $FAKE_HOME/.claude"
  lacks "$runtime: a usable credential raises no login warning" "$OUT" "No usable Claude credential"
done

echo ""
echo "-- two containers from one host login (#22403) --"
# Neither run may hand its container a refresh token, so neither container can
# rotate the login out from under the host or the other container.
populate_claude_home
run_contributor docker >/dev/null; RC1=$?
FIRST="$(cat "$CAPTURE.claude-cred" 2>/dev/null)"
run_contributor podman >/dev/null; RC2=$?
SECOND="$(cat "$CAPTURE.claude-cred" 2>/dev/null)"
check "both launches succeed" "0 0" "$RC1 $RC2"
check "the first container holds the access token only" "$STAGED_CRED_WANT" "$FIRST"
check "the second container holds the access token only" "$STAGED_CRED_WANT" "$SECOND"
check "the host's login is untouched by both" "$CRED_FIXTURE" "$(cat "$FAKE_HOME/.claude/.credentials.json")"

echo ""
echo "-- an expired host access token with a refresh token (#22403) --"
populate_claude_home
printf '%s\n' "$EXPIRED_CRED_FIXTURE" > "$FAKE_HOME/.claude/.credentials.json"
OUT="$(run_contributor docker)"; RC=$?
check "an interactive run still launches" "0" "$RC"
lacks "the container is not given the refresh token to refresh with" \
  "$(cat "$CAPTURE.claude-cred" 2>/dev/null)" "refresh"
contains "the #5088 warning fires: the container cannot refresh an expired token" \
  "$OUT" "No usable Claude credential"
contains "the warning names the host refresh as the fix" "$OUT" "no /login needed"
OUT="$(run_contributor docker CONTRIBUTOR_MODE=headless)"; RC=$?
check "a headless run refuses rather than stopping at Login expired" "1" "$RC"
contains "the headless refusal names the host refresh" "$OUT" "no /login needed"

echo ""
echo "-- an expired login with no refresh token (#22403) --"
populate_claude_home
printf '%s\n' '{"claudeAiOauth":{"accessToken":"stub-access-token","expiresAt":1000}}' > "$FAKE_HOME/.claude/.credentials.json"
OUT="$(run_contributor docker CONTRIBUTOR_MODE=headless)"; RC=$?
check "a headless run refuses" "1" "$RC"
contains "the refusal asks for /login on the host" "$OUT" "claude   # then /login"
lacks "it does not promise a refresh the host cannot do" "$OUT" "no /login needed"

echo ""
echo "-- jq cannot strip the refresh token (#22403) --"
# Fail closed: a jq that fails must leave the container with no credential,
# never with the full file.
JQ_FAIL_BIN="$WORK/jq-fail-bin"
mkdir -p "$JQ_FAIL_BIN"
printf '%s\n' '#!/usr/bin/env bash' 'exit 3' > "$JQ_FAIL_BIN/jq"
chmod +x "$JQ_FAIL_BIN/jq"
populate_claude_home
OUT="$(run_contributor docker PATH="$JQ_FAIL_BIN:$STUB_BIN:$PATH")"; RC=$?
check "the run still launches" "0" "$RC"
check "the container's ~/.claude holds no credential" "./settings.json" "$(staged_tree)"
contains "the operator is told the credential was not staged" "$OUT" ".credentials.json NOT staged"

echo ""
echo "-- a host with a credential but no settings.json --"
populate_claude_home
rm -f "$FAKE_HOME/.claude/settings.json"
OUT="$(run_contributor docker)"; RC=$?
check "recipe exits successfully" "0" "$RC"
check "the container's ~/.claude holds only the credential" "./.credentials.json" "$(staged_tree)"
contains "the operator is told only the credential was staged" \
  "$OUT" "Staged:    .credentials.json from $FAKE_HOME/.claude"

echo ""
echo "-- a host that has never run Claude Code (no ~/.claude) --"
rm -rf "$FAKE_HOME/.claude"
OUT="$(run_contributor docker)"; RC=$?
check "an interactive run still launches" "0" "$RC"
if [ -f "$CAPTURE.claude-tree" ]; then
  check "the container gets an empty, writable ~/.claude" "" "$(staged_tree)"
else
  fail "the container gets an empty, writable ~/.claude" "nothing was mounted at /home/dev/.claude"
fi
contains "the operator is told nothing was staged" "$OUT" "Staged:    nothing from $FAKE_HOME/.claude"
contains "the #5088 warning still fires" "$OUT" "No usable Claude credential"

echo ""
echo "-- headless with no credential (#5088) --"
OUT="$(run_contributor docker CONTRIBUTOR_MODE=headless)"; RC=$?
check "a headless run with nothing to stage refuses to start" "1" "$RC"
check "no container was started" "" "$(cat "$CAPTURE" 2>/dev/null)"

echo ""
echo "-- the host refreshes its login while the container runs (#22412) --"
# A later access token than the staged one, with a NEW refresh token: what the
# host's Claude Code writes after a refresh.
FUTURE_MS="$(( ($(date +%s) + 7200) * 1000 ))"
REFRESHED_HOST='{"claudeAiOauth":{"accessToken":"stub-access-token-2","refreshToken":"stub-refresh-token-2","refreshTokenExpiresAt":0,"expiresAt":'"$FUTURE_MS"',"scopes":["user:inference"]},"mcpOAuth":{"srv":{"refreshToken":"stub-mcp-refresh"}}}'
RESTAGED_WANT='{"claudeAiOauth":{"accessToken":"stub-access-token-2","expiresAt":'"$FUTURE_MS"',"scopes":["user:inference"]}}'
populate_claude_home
OUT="$(run_contributor docker RESTAGE_HOST_FIXTURE="$REFRESHED_HOST" RESTAGE_WANT="$RESTAGED_WANT")"; RC=$?
check "the run succeeds" "0" "$RC"
contains "the launch says the login is re-staged while it runs" "$OUT" "Re-stage: the host's Claude login is checked every 60s"
check "the container was launched with the first access token" "$STAGED_CRED_WANT" "$(cat "$CAPTURE.claude-cred" 2>/dev/null)"
check "the running container now holds the host's new access token, refresh-less" \
  "$RESTAGED_WANT" "$(cat "$CAPTURE.restaged" 2>/dev/null)"
lacks "still no refresh token in the container" "$(cat "$CAPTURE.restaged" 2>/dev/null)" "refresh"
check "the re-staged credential keeps mode 0600" "600" "$(cat "$CAPTURE.restaged-mode" 2>/dev/null)"
check "the re-stage leaves no temporary file behind in the container's ~/.claude" \
  "./.credentials.json
./settings.json" "$(cat "$CAPTURE.restaged-tree" 2>/dev/null)"
contains "the re-stage is audited" "$OUT" "Re-staged the host's Claude login into the container: access token only"
lacks "the audit carries no token material" "$OUT" "stub-access-token-2"
lacks "the audit carries no refresh token" "$OUT" "stub-refresh-token"

populate_claude_home
OUT="$(run_contributor docker HIVE_CLAUDE_RESTAGE_SECONDS=0)"; RC=$?
check "re-staging can be turned off" "0" "$RC"
contains "the launch says re-staging is off" "$OUT" "Re-stage: off (HIVE_CLAUDE_RESTAGE_SECONDS=0)"

echo ""
echo "-- bin/claude-login-restage.sh, one pass at a time (#22412) --"
# shellcheck source=bin/claude-login-restage.sh
. "$ROOT/bin/claude-login-restage.sh"
RS="$WORK/restage"
mkdir -p "$RS"
NOW_MS="$(( $(date +%s) * 1000 ))"
HOST="$RS/host.json"; STAGED="$RS/staged.json"
host_cred() { printf '{"claudeAiOauth":{"accessToken":"%s","refreshToken":"%s","expiresAt":%s}}\n' "$1" "$2" "$3"; }
staged_cred() { printf '{"claudeAiOauth":{"accessToken":"%s","expiresAt":%s}}\n' "$1" "$2"; }
mode_of() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"; }

# A host refresh during a run.
host_cred tok-1 ref-1 "$(( NOW_MS + 60000 ))" > "$HOST"
claude_refreshless_login "$HOST" "$STAGED"
host_cred tok-2 ref-2 "$(( NOW_MS + 3600000 ))" > "$HOST"
CLAUDE_RESTAGE_WARNED_FOR=""
OUT="$(claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" 2>&1)"
check "a newer host access token is re-staged" "$(staged_cred tok-2 "$(( NOW_MS + 3600000 ))")" "$(cat "$STAGED")"
check "the re-staged file is 0600" "600" "$(mode_of "$STAGED")"
contains "the re-stage prints an audit line" "$OUT" "Re-staged the host's Claude login"
lacks "the audit line has no access token" "$OUT" "tok-2"
lacks "the audit line has no refresh token" "$OUT" "ref-2"
check "a second pass finds it current" "current" "$(claude_restage_state "$HOST" "$STAGED" "$NOW_MS" | cut -d' ' -f1)"
check "no temporary file is left beside it" "host.json staged.json" "$(cd "$RS" && echo *)"

# A host whose own login has expired, with a refresh token: nothing to stage.
host_cred tok-3 ref-3 1000 > "$HOST"
staged_cred tok-2 "$(( NOW_MS + 300000 ))" > "$STAGED"
BEFORE="$(cat "$STAGED")"
CLAUDE_RESTAGE_WARNED_FOR=""
OUT="$(claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" 2>&1)"
check "an expired host token is not staged over a live one" "$BEFORE" "$(cat "$STAGED")"
contains "the operator is warned ahead of the staged expiry" "$OUT" "the host's own access token has expired too"
contains "the warning names starting claude on the host" "$OUT" "Start claude on this host once"
check "the launcher does not touch the host's login" "$(host_cred tok-3 ref-3 1000)" "$(cat "$HOST")"
check "the warning fires once per staged expiry" "" \
  "$(CLAUDE_RESTAGE_WARNED_FOR="$(( NOW_MS + 300000 ))"; claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" 2>&1)"

# A host whose login has expired with no refresh token.
printf '{"claudeAiOauth":{"accessToken":"tok-3","expiresAt":1000}}\n' > "$HOST"
CLAUDE_RESTAGE_WARNED_FOR=""
OUT="$(claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" 2>&1)"
contains "with no refresh token the warning asks for /login on the host" "$OUT" "Run claude on this host and /login"
check "the staged copy is still untouched" "$BEFORE" "$(cat "$STAGED")"

# Far from expiry: no warning.
host_cred tok-2 ref-2 "$(( NOW_MS + 3600000 ))" > "$HOST"
staged_cred tok-2 "$(( NOW_MS + 3600000 ))" > "$STAGED"
CLAUDE_RESTAGE_WARNED_FOR=""
check "a staged token far from expiry raises nothing" "" "$(claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" 2>&1)"

# A token from a /login inside the container that outlives the host's.
host_cred tok-5 ref-5 "$(( NOW_MS + 600000 ))" > "$HOST"
printf '{"claudeAiOauth":{"accessToken":"container-login","refreshToken":"container-ref","expiresAt":%s}}\n' "$(( NOW_MS + 7200000 ))" > "$STAGED"
BEFORE="$(cat "$STAGED")"
check "a later container /login token is kept" "kept" "$(claude_restage_state "$HOST" "$STAGED" "$NOW_MS" | cut -d' ' -f1)"
claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" >/dev/null 2>&1
check "and left as it is" "$BEFORE" "$(cat "$STAGED")"

# Claude Code in the container emptied its credential file after a failed
# login: the host's live token is staged again.
: > "$STAGED"
claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" >/dev/null 2>&1
check "an emptied staged file is re-staged from the host" "$(staged_cred tok-5 "$(( NOW_MS + 600000 ))")" "$(cat "$STAGED")"

# Fail closed: a jq that cannot strip the refresh token leaves the staged
# copy as it was rather than writing the host's file.
host_cred tok-6 ref-6 "$(( NOW_MS + 7200000 ))" > "$HOST"
BEFORE="$(cat "$STAGED")"
check "a failing jq writes nothing" "1" "$(PATH="$JQ_FAIL_BIN:$PATH" claude_refreshless_login "$HOST" "$STAGED"; echo $?)"
check "the staged copy is unchanged" "$BEFORE" "$(cat "$STAGED")"
check "and no temporary file is left" "host.json staged.json" "$(cd "$RS" && echo *)"

# The container can write its ~/.claude, so a link it plants at the staged
# path must not redirect the host-side write outside the staging dir.
PLANT="$WORK/planted"; VICTIM="$WORK/victim"
mkdir -p "$PLANT"; printf 'host file\n' > "$VICTIM"
rm -f "$STAGED"; ln -s "$PLANT" "$STAGED"
CLAUDE_RESTAGE_WARNED_FOR=""
OUT="$(claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" 2>&1)"
check "a symlink to a directory at the staged path receives nothing" "" "$(cd "$PLANT" && find . -mindepth 1)"
lacks "and no re-stage is claimed for it" "$OUT" "Re-staged"
contains "the refused re-stage is reported" "$OUT" "could not re-stage"
rm -f "$STAGED"; ln -s "$VICTIM" "$STAGED"
OUT="$(claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" 2>&1)"
check "a symlink to a file at the staged path is not written through" "host file" "$(cat "$VICTIM")"
lacks "and no re-stage is claimed for that either" "$OUT" "Re-staged"
rm -f "$STAGED"; mkdir "$STAGED"
OUT="$(claude_restage_once "$HOST" "$STAGED" 600000 "$NOW_MS" 2>&1)"
check "a directory at the staged path receives nothing" "" "$(cd "$STAGED" && find . -mindepth 1)"
rmdir "$STAGED"
# A link swapped in after the check: the rename replaces the link itself.
printf 'x\n' > "$RS/swap.tmp"; ln -s "$PLANT" "$RS/swap"
claude_restage_rename "$RS/swap.tmp" "$RS/swap"
check "the rename does not move into a linked directory" "" "$(cd "$PLANT" && find . -mindepth 1)"
check "the rename replaces the link with the file" "file x" \
  "$([ -f "$RS/swap" ] && [ ! -L "$RS/swap" ] && echo file) $(cat "$RS/swap" 2>/dev/null)"
rm -f "$RS/swap"
# The temporary file was the same target (#22436): the container can swap any
# entry of its own ~/.claude for a symlink between mktemp and the write. This
# mktemp does that to a file it creates in the staged directory, so a
# temporary file made there sends the token into the host file the link names.
SWAP_BIN="$WORK/mktemp-swap-bin"
mkdir -p "$SWAP_BIN"
cat > "$SWAP_BIN/mktemp" <<'EOF'
#!/usr/bin/env bash
[ -n "${REAL_MKTEMP:-}" ] && [ ! "$REAL_MKTEMP" -ef "$0" ] || exit 1
p="$("$REAL_MKTEMP" "$@")" || exit 1
if [ "$(cd "$(dirname "$p")" && pwd -P)" = "$SWAP_DIR" ]; then rm -f "$p"; ln -s "$SWAP_TARGET" "$p"; fi
printf '%s\n' "$p"
EOF
chmod +x "$SWAP_BIN/mktemp"
REAL_MKTEMP="$(command -v mktemp)"; SWAP_DIR="$(cd "$RS" && pwd -P)"; SWAP_TARGET="$VICTIM"
printf 'host file\n' > "$VICTIM"
rm -f "$STAGED"
host_cred tok-7 ref-7 "$(( NOW_MS + 7200000 ))" > "$HOST"
RC="$(export REAL_MKTEMP SWAP_DIR SWAP_TARGET
  PATH="$SWAP_BIN:$PATH" claude_refreshless_login "$HOST" "$STAGED"; echo $?)"
check "a temporary file swapped for a symlink cannot redirect the write" "host file" "$(cat "$VICTIM")"
check "the temporary file is made outside the staged directory, so the write lands" \
  "0 file $(staged_cred tok-7 "$(( NOW_MS + 7200000 ))")" \
  "$RC $([ -f "$STAGED" ] && [ ! -L "$STAGED" ] && echo file) $(cat "$STAGED" 2>/dev/null)"
check "and no temporary file is left in the stage root" "" "$(find "$WORK" -maxdepth 1 -name '.claude-restage.*')"
# A stage root others can write is no safer than the staged directory.
mkdir -p "$WORK/loose/claude"; chmod 777 "$WORK/loose"
check "a group- or world-writable stage root writes nothing" "1 " \
  "$(claude_refreshless_login "$HOST" "$WORK/loose/claude/staged.json"; echo "$? $(cd "$WORK/loose" && find . -mindepth 1 ! -name claude)")"

echo ""
echo "-- nothing left behind --"
LEFT="$(find "$FAKE_TMP" -maxdepth 1 -name 'hive-cli-stage.*' 2>/dev/null | wc -l | tr -d ' ')"
check "every run removed its staging dir, including the headless refusal" "0" "$LEFT"

hive_test_report
