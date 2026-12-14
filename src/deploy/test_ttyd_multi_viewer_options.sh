#!/usr/bin/env bash
# The browser terminal's tmux options must survive one viewer leaving while
# another is still watching (#23428).
# Run: bash src/deploy/test_ttyd_multi_viewer_options.sh
#
# THE BUG. ttyd-tmux.sh turns `mouse` on (wheel scrollback, #3694) and installs
# the labelled status line (#4399) on attach, and used to put the saved values
# back when THAT client left. Those options are session and server state shared
# by every client, and sessions are multi-viewer by design (a keyboard holder,
# read-only watchers, a keyboard hand-over that re-attaches clients), so the
# first viewer to leave switched scrolling and the status line off under all the
# others. An unset session-level `mouse` was also saved as "" and written back
# as `mouse ""`, which tmux takes as off.
#
# HOW THIS TESTS IT. A real tmux server runs where the helper looks for it, and
# the helper is run for real, twice, each on a pty of its own (python's
# pty.fork, as ttyd does), owned by this uid so no su-exec is involved. Viewer A
# is hung up while viewer B is still attached, and the test reads the options
# tmux actually holds; then B is hung up and the pre-attach values must be back
# exactly. Both the container helper (src/deploy) and the single-uid local copy
# (bin) carry the same scheme and are both exercised.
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
SESSION="hive-multiviewer-test"
# How long an attach or detach may take; only absorbs runner jitter.
SETTLE_SEC=10
# A pre-attach status-right with a quote, a comma and a nested format: the
# restore must hand it back byte for byte, not re-expanded or re-parsed.
ORIG_STATUS="orig '#{session_name}', #{?pane_in_mode,x,y} %H"

echo "=== ttyd-tmux.sh keeps its options while any viewer remains (#23428) ==="

for tool in tmux python3; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "  SKIP: $tool not installed — this test runs real tmux clients on ptys"
    if [ "${HIVE_TEST_REQUIRE_BEHAVIOURAL:-}" = "1" ]; then
      fail "$tool is required when HIVE_TEST_REQUIRE_BEHAVIOURAL=1"
    fi
    finish; exit $?
  fi
done

WORK="$(mktemp -d)"
SOCKET_DIR="${WORK}/tmux-$(id -u)"
# 0700: tmux refuses a default-socket directory anyone else can read, and the
# bin helper finds its server through exactly that lookup.
mkdir -p "$SOCKET_DIR" && chmod 700 "$SOCKET_DIR"
RUNNERS=()
cleanup() {
  for s in "$SOCKET_DIR"/*; do tmux -S "$s" kill-server 2>/dev/null; done
  for r in ${RUNNERS[@]+"${RUNNERS[@]}"}; do kill -KILL "$r" 2>/dev/null; done
  rm -rf "$WORK"
}
trap cleanup EXIT

# Set per helper by check_helper.
SOCKET=""
ATTACH=""
tmx() { tmux -S "$SOCKET" "$@" 2>/dev/null; }
eff() { tmx display-message -p -t "$SESSION" "#{$1}"; }
clients() { tmx list-clients -t "$SESSION" | grep -c .; }
wait_clients() {
  for _ in $(seq 1 $((SETTLE_SEC * 10))); do
    [ "$(clients)" -eq "$1" ] && return 0
    sleep 0.1
  done
  return 1
}

# start_viewer NAME: runs the helper on a fresh pty as its own session leader
# (what ttyd does) and records its pid in $WORK/NAME.pid. TMUX is dropped so
# the bin helper's bare `tmux` finds the scratch default socket, not the
# server this test may itself be running under.
start_viewer() {
  env -u TMUX TMUX_TMPDIR="$WORK" HIVE_TTYD_WAIT_SEC=5 HIVE_TTYD_POLL_SEC=1 TERM=xterm-256color \
    python3 - "${WORK}/$1.pid" "$ATTACH" "$SESSION" <<'PY' &
import os, pty, sys
pidfile, helper, session = sys.argv[1:4]
pid, fd = pty.fork()
if pid == 0:
    os.execvp("bash", ["bash", helper, session])
with open(pidfile, "w") as f:
    f.write(str(pid))
while True:
    try:
        if not os.read(fd, 4096):
            break
    except OSError:
        break
os.waitpid(pid, 0)
PY
  RUNNERS+=("$!")
}

# hang_up NAME: what ttyd does when that browser tab closes.
hang_up() { kill -HUP "$(cat "${WORK}/$1.pid")"; }
# wait_exit NAME: the helper touches the options only after its client is
# gone, so wait for the helper itself to exit before reading them.
wait_exit() {
  for _ in $(seq 1 $((SETTLE_SEC * 10))); do
    kill -0 "$(cat "${WORK}/$1.pid")" 2>/dev/null || return 0
    sleep 0.1
  done
  fail "viewer $1's helper exits after its hang-up" "still running after ${SETTLE_SEC}s"
}

# check_helper LABEL TAG HELPER SOCKET: the whole multi-viewer scenario against
# one helper and a fresh tmux server at SOCKET. TAG names the viewers' pid
# files, so it must be a plain word.
check_helper() {
  local label="$1" tag="$2"
  ATTACH="$3"
  SOCKET="$4"
  echo "--- ${label} ---"
  if [ ! -f "$ATTACH" ]; then
    fail "${label}: locate $ATTACH" "the layout moved"
    return
  fi
  # -f /dev/null: measure tmux's own defaults, not the developer's ~/.tmux.conf.
  if ! tmux -S "$SOCKET" -f /dev/null new-session -d -s "$SESSION" -x 120 -y 30 'sleep 600' 2>/dev/null; then
    fail "${label}: start a tmux server at $SOCKET" "tmux refused to start a server in the scratch dir"
    return
  fi
  tmx set-option -g status-right "$ORIG_STATUS"
  # The pre-attach state under test: mouse OFF globally and unset on the
  # session (tmux's default for `mouse` differs across versions, so pin it),
  # the state whose "" snapshot used to be written back.
  tmx set-option -g mouse off
  local orig_len orig_interval leftover
  orig_len="$(tmx show-option -gv status-right-length)"
  orig_interval="$(tmx show-option -gv status-interval)"

  start_viewer "${tag}-a"
  if ! wait_clients 1; then
    fail "${label}: viewer A attaches" "no client within ${SETTLE_SEC}s"
    return
  fi
  start_viewer "${tag}-b"
  if ! wait_clients 2; then
    fail "${label}: viewer B attaches alongside A" "$(clients) client(s) after ${SETTLE_SEC}s"
    return
  fi
  [ "$(eff mouse)" = "1" ] \
    && pass "${label}: two viewers attached, mouse on" \
    || fail "${label}: mouse is on while both watch" "mouse=$(eff mouse)"

  hang_up "${tag}-a"
  if ! wait_clients 1; then
    fail "${label}: viewer A detaches on hang-up" "$(clients) client(s) after ${SETTLE_SEC}s"
    return
  fi
  wait_exit "${tag}-a"
  [ "$(eff mouse)" = "1" ] \
    && pass "${label}: B keeps wheel scrolling after A leaves (mouse still on)" \
    || fail "${label}: B keeps wheel scrolling after A leaves" "mouse=$(eff mouse) — the first viewer to leave turned it off"
  grep -q "SCROLLBACK" <<<"$(tmx show-option -gv status-right)" \
    && pass "${label}: B keeps the labelled scrollback status line after A leaves" \
    || fail "${label}: B keeps the labelled status line after A leaves" "status-right=$(tmx show-option -gv status-right)"
  [ "$(tmx show-option -gv status-interval)" != "$orig_interval" ] \
    && pass "${label}: B keeps the live clock interval after A leaves" \
    || fail "${label}: B keeps the live clock interval after A leaves" "status-interval back to ${orig_interval}"

  hang_up "${tag}-b"
  if ! wait_clients 0; then
    fail "${label}: viewer B detaches on hang-up" "$(clients) client(s) after ${SETTLE_SEC}s"
    return
  fi
  wait_exit "${tag}-b"
  [ "$(eff mouse)" = "0" ] \
    && pass "${label}: the last viewer leaving restores mouse to its pre-attach value (off)" \
    || fail "${label}: the last viewer leaving restores mouse" "mouse=$(eff mouse)"
  [ "$(tmx show-option -gv status-right)" = "$ORIG_STATUS" ] \
    && pass "${label}: the last viewer leaving restores status-right byte for byte" \
    || fail "${label}: the last viewer leaving restores status-right byte for byte" "got '$(tmx show-option -gv status-right)'"
  [ "$(tmx show-option -gv status-right-length)" = "$orig_len" ] \
    && [ "$(tmx show-option -gv status-interval)" = "$orig_interval" ] \
    && pass "${label}: status-right-length and status-interval are restored" \
    || fail "${label}: status-right-length and status-interval are restored" \
            "length=$(tmx show-option -gv status-right-length) interval=$(tmx show-option -gv status-interval)"
  leftover="$(tmx show-options -t "$SESSION" | grep '^@hive-ttyd' || true)"
  [ -z "$leftover" ] \
    && pass "${label}: the viewer count and snapshot are cleared once nobody watches" \
    || fail "${label}: the viewer count and snapshot are cleared" "$leftover"

  # A session whose own `mouse` was already on (an agent CLI that manages it)
  # keeps it after the browsers leave: the snapshot is the real prior value.
  tmx set-option -t "$SESSION" mouse on
  start_viewer "${tag}-c"
  wait_clients 1 || fail "${label}: viewer C attaches" "no client within ${SETTLE_SEC}s"
  hang_up "${tag}-c"
  wait_clients 0 || fail "${label}: viewer C detaches on hang-up" "$(clients) client(s) after ${SETTLE_SEC}s"
  wait_exit "${tag}-c"
  [ "$(eff mouse)" = "1" ] \
    && pass "${label}: a session that had mouse on keeps it on after its viewers leave" \
    || fail "${label}: a session that had mouse on keeps it on" "mouse=$(eff mouse)"
  tmx kill-server
}

# The container helper finds a per-session socket; the local copy uses tmux's
# default socket under $TMUX_TMPDIR.
check_helper "src/deploy/ttyd-tmux.sh" deploy "${ROOT}/src/deploy/ttyd-tmux.sh" "${SOCKET_DIR}/${SESSION}"
check_helper "bin/ttyd-tmux.sh" bin "${ROOT}/bin/ttyd-tmux.sh" "${SOCKET_DIR}/default"

finish
