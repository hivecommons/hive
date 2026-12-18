#!/usr/bin/env bash
# The browser terminal must not attach to a tmux server an agent planted.
# Run: bash src/deploy/test_ttyd_socket_owner_trust.sh
#
# THE BUG. ttyd-tmux.sh resolves a session by walking every
# $TMUX_TMPDIR/tmux-* directory and taking the FIRST socket whose server has
# the session, then attaches as that socket's owner. With per-agent UIDs an
# agent can start its own tmux server at /tmp/tmux-<its-uid>/hive-<other-agent>
# holding a session named hive-<other-agent>; when its uid sorts first, the
# operator who opens the other agent's terminal is attached to a server the
# first agent controls. The default-socket fallback trusted any
# /tmp/tmux-*/default the same way, and the agent-session attach inherited the
# hive process's whole environment (credentials included) into the client that
# runs as the agent's uid.
#
# HOW THIS TESTS IT. `stat` is stubbed on PATH so candidate sockets report an
# owner uid other than the test runner's, a uid map names the uid's agent, and
# a fake `su-exec` records what the helper asked it to run. A real tmux server
# holds the bait session. The helper must refuse the bait socket (before any
# su-exec call, with a message on stderr), accept the socket whose owner the
# map assigns to exactly that agent, fail closed when the map cannot be read,
# keep the historical behaviour when no map exists, and scrub the attach
# environment (env -i) whenever it crosses uids.
set -uo pipefail

PASS=0
FAIL=0
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() { echo "  FAIL: $1"; [ $# -gt 1 ] && echo "        $2"; FAIL=$((FAIL + 1)); }
finish() {
  echo ""
  echo "=== Results: $PASS passed, $FAIL failed ==="
  [ "$FAIL" -eq 0 ]
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ATTACH="${ROOT}/src/deploy/ttyd-tmux.sh"

echo "=== ttyd-tmux.sh does not trust a socket by name alone ==="

if [ ! -f "$ATTACH" ]; then
  fail "locate $ATTACH" "the layout moved — this test cannot verify anything"
  finish; exit $?
fi
if ! command -v tmux >/dev/null 2>&1; then
  echo "  SKIP: tmux not installed — these assertions need a real tmux server"
  if [ "${HIVE_TEST_REQUIRE_BEHAVIOURAL:-}" = "1" ]; then
    fail "tmux is required when HIVE_TEST_REQUIRE_BEHAVIOURAL=1"
  fi
  finish; exit $?
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "  SKIP: python3 not installed — the uid map check needs it"
  if [ "${HIVE_TEST_REQUIRE_BEHAVIOURAL:-}" = "1" ]; then
    fail "python3 is required when HIVE_TEST_REQUIRE_BEHAVIOURAL=1"
  fi
  finish; exit $?
fi
if command -v su-exec >/dev/null 2>&1 && [ -x "$(command -v su-exec)" ]; then
  # A real su-exec would actually try to change uid; the test needs the fake
  # one on PATH below to observe what the helper runs across uids.
  echo "  SKIP: a real su-exec is on PATH — the fake would be shadowed"
  finish; exit $?
fi

# UIDs for the fixture: agent "bait" owns 2001, agent "victim" owns 2002,
# neither is the test runner's uid (the stub would not engage otherwise).
BAIT_UID=2001
VICTIM_UID=2002
FAKE_GID=2000

WORK="$(mktemp -d)"
SOCKET_ROOT="${WORK}/sockets"
STUB_BIN="${WORK}/bin"
mkdir -p "$SOCKET_ROOT" "$STUB_BIN"
SU_EXEC_LOG="${WORK}/su-exec.log"
: > "$SU_EXEC_LOG"
declare -a SERVERS=()
cleanup() {
  local s
  for s in "${SERVERS[@]+"${SERVERS[@]}"}"; do
    tmux -S "$s" kill-server 2>/dev/null
  done
  rm -rf "$WORK"
}
trap cleanup EXIT

# stat stub: `stat -c '%u' PATH` (and '%g') answers from a PATH.uid / PATH.gid
# sidecar when one exists, so a socket can be presented as owned by any uid.
# Every other form falls through to the real stat.
cat > "${STUB_BIN}/stat" <<'STUB'
#!/usr/bin/env bash
if [ "$1" = "-c" ] && [ "$#" -ge 3 ]; then
  case "$2" in
    %u) if [ -f "$3.uid" ]; then cat "$3.uid"; exit 0; fi ;;
    %g) if [ -f "$3.gid" ]; then cat "$3.gid"; exit 0; fi ;;
  esac
fi
exec /usr/bin/stat "$@"
STUB
chmod +x "${STUB_BIN}/stat"

# su-exec stub: record the argv it was asked to run, then run the command
# (everything after the user-spec) unchanged, as the real su-exec would.
cat > "${STUB_BIN}/su-exec" <<'STUB'
#!/usr/bin/env bash
echo "su-exec $*" >> "${SU_EXEC_LOG}"
shift
exec "$@"
STUB
chmod +x "${STUB_BIN}/su-exec"
export SU_EXEC_LOG

# uid map naming both agents (the format the entrypoint writes).
write_uid_map() {
  local state="$1"
  case "$state" in
    ok) printf '{"agents": {"bait": %d, "victim": %d}, "proxy_uid": 1001, "base_uid": 2001}\n' "$BAIT_UID" "$VICTIM_UID" > "${WORK}/uid-map.json" ;;
    unreadable) printf 'not json at all' > "${WORK}/uid-map.json" ;;
    absent) rm -f "${WORK}/uid-map.json" ;;
  esac
}

# start_server SOCKET SESSION OWNER_UID: a real tmux server at SOCKET holding
# SESSION, presented as owned by OWNER_UID.
start_server() {
  local socket="$1" session="$2" owner_uid="$3"
  mkdir -p "$(dirname "$socket")"
  tmux -S "$socket" new-session -d -s "$session" >/dev/null 2>&1
  SERVERS+=("$socket")
  printf '%s\n' "$owner_uid" > "${socket}.uid"
  printf '%s\n' "$FAKE_GID" > "${socket}.gid"
}

# run_attach SESSION: run the real helper with the stubbed PATH and socket
# root; HIVE_TTYD_WAIT_SEC=0 so a refused socket is not retried.
run_attach() {
  local session="$1"
  : > "$SU_EXEC_LOG"
  env PATH="${STUB_BIN}:${PATH}" \
      TMUX_TMPDIR="$SOCKET_ROOT" \
      HIVE_UID_MAP_RUNTIME="${WORK}/uid-map.json" \
      HIVE_UID_MAP_PERSISTED="${WORK}/uid-map.json" \
      HIVE_TTYD_WAIT_SEC=0 HIVE_TTYD_POLL_SEC=1 \
      bash "$ATTACH" "$session"
}

VICTIM=hive-victim

# --- Case 1: another agent's uid serving hive-victim is refused -------------
write_uid_map ok
BAIT_SOCKET="${SOCKET_ROOT}/tmux-${BAIT_UID}/${VICTIM}"
start_server "$BAIT_SOCKET" "$VICTIM" "$BAIT_UID"
OUT="$(run_attach "$VICTIM" 2>&1)"
RC=$?
if [ "$RC" -ne 0 ] && grep -q "refusing" <<<"$OUT"; then
  pass "bait socket (uid ${BAIT_UID}, session ${VICTIM}) is refused"
else
  fail "bait socket must be refused with a message" "rc=${RC}, output: ${OUT}"
fi
if [ ! -s "$SU_EXEC_LOG" ]; then
  pass "no su-exec call is made against the bait socket"
else
  fail "the helper ran commands as the bait socket's owner" "$(head -1 "$SU_EXEC_LOG")"
fi

# --- Case 2: the same bait under a default socket name is refused -----------
BAIT_DEFAULT="${SOCKET_ROOT}/tmux-${BAIT_UID}/default"
start_server "$BAIT_DEFAULT" "$VICTIM" "$BAIT_UID"
OUT="$(run_attach "$VICTIM" 2>&1)"
RC=$?
if [ "$RC" -ne 0 ] && grep -q "refusing" <<<"$OUT"; then
  pass "bait socket on the default-socket fallback is refused"
else
  fail "default-socket bait must be refused with a message" "rc=${RC}, output: ${OUT}"
fi

# --- Case 3: the agent's own uid serving its own session is allowed ---------
VICTIM_SOCKET="${SOCKET_ROOT}/tmux-${VICTIM_UID}/${VICTIM}"
start_server "$VICTIM_SOCKET" "$VICTIM" "$VICTIM_UID"
OUT="$(run_attach "$VICTIM" 2>&1)"
if [ -s "$SU_EXEC_LOG" ]; then
  pass "socket owned by the session's own agent is attached (via su-exec)"
else
  fail "matching-owner socket must be selected" "output: ${OUT}"
fi
# The attach that crosses uids must scrub the environment (env -i).
if grep -q "env -i" "$SU_EXEC_LOG"; then
  pass "agent-session attach crosses uids with env -i"
else
  fail "agent-session attach must run under env -i" "su-exec was called as: $(head -1 "$SU_EXEC_LOG")"
fi

# --- Case 4: a map that exists but cannot be read fails closed -------------
write_uid_map unreadable
OUT="$(run_attach "$VICTIM" 2>&1)"
RC=$?
if [ "$RC" -ne 0 ] && grep -q "cannot be read" <<<"$OUT" && [ ! -s "$SU_EXEC_LOG" ]; then
  pass "unreadable uid map refuses a foreign-owned socket"
else
  fail "unreadable uid map must fail closed" "rc=${RC}, output: ${OUT}"
fi

# --- Case 5: no uid map keeps the historical behaviour ----------------------
write_uid_map absent
OUT="$(run_attach "$VICTIM" 2>&1)"
if [ -s "$SU_EXEC_LOG" ]; then
  pass "no uid map: foreign-owned socket still attaches (single-uid deployments)"
else
  fail "no uid map must keep the historical behaviour" "output: ${OUT}"
fi

finish
