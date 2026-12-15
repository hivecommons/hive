#!/usr/bin/env bash
# The transport decision the entrypoint computes must reach the CHILD PROCESSES
# under the name they read, with a value (#23978 export regression).
# Run: bash src/deploy/test_ttyd_transport_export.sh
#
# THE BUG. The block below computes the decision into a LOCAL named
# TTYD_TRANSPORT, then ended with a bare `export HIVE_TTYD_TRANSPORT` — the
# right NAME, exported, but never assigned. `export NAME` with no assignment
# exports an EMPTY value, so:
#
#   ttyd            started with -i /var/run/hive/ttyd.sock (it reads the local)
#   Go dashboard    read HIVE_TTYD_TRANSPORT="" → ttydSocketMode() false →
#                   dialed TCP 127.0.0.1:7681, where nothing listens
#   Node proxy      read the same empty value → same wrong transport
#
# and every GET /terminal/ answered 502 "Terminal unavailable" on a hive whose
# ttyd was running and whose socket worked when curled directly.
#
# WHY THIS EXECUTES THE REAL BLOCK INSTEAD OF GREPPING FOR THE NAME. The buggy
# line contains the string "HIVE_TTYD_TRANSPORT"; a grep for the name passes on
# it, and a grep for `export HIVE_TTYD_TRANSPORT` passes too — the value, not
# the spelling, is what was missing. So this extracts the real decision block
# out of entrypoint.sh, sources it in a CHILD bash, and reads the child's own
# environment back (`exec env`). The assertion is on what a child process
# actually inherits, once per transport configuration, because the export sits
# after a branch and both branches have to carry it.
#
# The name is not restated here either: it is read out of the Go proxy
# (ttydTransportEnv in src/pkg/dashboard/terminal_proxy.go), so this test fails
# if the two ever disagree about what the variable is called — the second
# source of truth that made the bug invisible in the first place.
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
ENTRYPOINT="${ROOT}/src/deploy/entrypoint.sh"
GOPROXY="${ROOT}/src/pkg/dashboard/terminal_proxy.go"

echo "=== the entrypoint exports its ttyd transport decision to its children (#23978 export regression) ==="

for f in "$ENTRYPOINT" "$GOPROXY"; do
  if [ ! -f "$f" ]; then
    fail "locate $f" "the layout moved — this test cannot verify anything"
    finish; exit $?
  fi
done

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# --- the name the consumer actually reads ------------------------------------
# From the Go source, not from this test: `const ttydTransportEnv = "..."`.
TRANSPORT_ENV="$(
  sed -n 's/^const ttydTransportEnv = "\([A-Za-z_][A-Za-z0-9_]*\)".*/\1/p' "$GOPROXY" | head -n 1
)"
if [ -z "$TRANSPORT_ENV" ]; then
  fail "read the transport variable name out of terminal_proxy.go" \
       "ttydTransportEnv moved or changed shape — this test cannot know what to look for"
  finish; exit $?
fi
pass "the Go proxy reads ${TRANSPORT_ENV} (name taken from terminal_proxy.go)"

# --- extract the real block --------------------------------------------------
# From the section banner down to the line before the Go binary starts, so the
# extract carries the decision AND its export whatever form the export takes
# (the buggy bare form included — that is the point).
EXTRACT="${WORK}/ttyd-transport.sh"
sed -n '/^# ── ttyd transport decision/,/^echo "\[entrypoint\] Starting Go binary/p' "$ENTRYPOINT" \
  | sed '$d' > "$EXTRACT"
if ! grep -q '^TTYD_TRANSPORT=' "$EXTRACT"; then
  fail "extract the ttyd transport decision from entrypoint.sh" \
       "the anchors moved — this test cannot verify the real decision"
  finish; exit $?
fi
pass "transport decision extracted from src/deploy/entrypoint.sh (not restated here)"

# child_env <VAR=VAL...> -> the environment a child process of the entrypoint
# inherits, one NAME=VALUE per line. HIVE_* inputs are cleared first so the
# developer's own environment cannot change what is measured.
child_env() {
  (
    unset HIVE_TTYD_BIND HIVE_TTYD_SOCKET HIVE_TTYD_PORT HIVE_TTYD_CREDENTIAL \
          HIVE_DASHBOARD_TOKEN HIVE_API_PORT "${TRANSPORT_ENV?}"
    for kv in "$@"; do export "${kv?}"; done
    # shellcheck disable=SC2016 # $1 is expanded by the CHILD bash, not here.
    bash -c '. "$1" >/dev/null 2>&1; exec env' _ "$EXTRACT"
  ) 2>/dev/null
}

# check_case <label> <want: socket|tcp> [VAR=VAL...]
check_case() {
  local label="$1" want="$2" out rc
  shift 2
  out="${WORK}/env.$$"
  child_env "$@" > "$out"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    fail "${label}: the transport block runs cleanly" "child exited ${rc}"
    rm -f "$out"
    return
  fi
  local seen
  seen="$(grep -E "^${TRANSPORT_ENV}=" "$out" || true)"
  if [ "$seen" = "${TRANSPORT_ENV}=${want}" ]; then
    pass "${label}: the child process sees ${TRANSPORT_ENV}=${want}"
  else
    fail "${label}: the child process sees ${TRANSPORT_ENV}=${want}" \
         "got '${seen:-<not exported at all>}' — an unassigned \`export ${TRANSPORT_ENV}\` exports an empty value, and the Go proxy then dials TCP :7681 while ttyd is on the socket"
  fi
  rm -f "$out"
}

echo ""
echo "--- the transport a child of the entrypoint inherits ---"

# A scratch socket dir the decision can actually accept (0700, this uid).
SOCK_DIR="${WORK}/ttyd-sockdir"
mkdir -p "$SOCK_DIR"
chmod 700 "$SOCK_DIR"
SOCK_ENV="HIVE_TTYD_SOCKET=${SOCK_DIR}/ttyd.sock"

# The configuration the production hive was in: no HIVE_TTYD_BIND, a usable
# 0700 socket dir. THIS is the branch that was broken.
check_case "socket mode" socket "$SOCK_ENV"

# An explicit HIVE_TTYD_BIND keeps the legacy TCP mode, and must carry the
# decision too — the export is after the branch, so it has to cover both sides.
check_case "HIVE_TTYD_BIND (tcp)" tcp HIVE_TTYD_BIND=127.0.0.1

# The socket dir is unusable: the block falls back to TCP, and the exported
# value must follow the fallback rather than the intent, or the Go proxy and
# ttyd would end up on different transports again.
#
# The fixture must be one the block CANNOT normalize: it runs `mkdir -p` and
# `chmod 700` on the parent before it stats it, so a merely-misspelled mode
# (a 0755 directory) is repaired into 0700 and correctly yields socket. A
# regular file in the parent's place is not repairable — mkdir and chmod both
# fail, the path is not a directory, and the fallback is the only outcome.
BLOCKED_PARENT="${WORK}/ttyd-blocked"
printf 'not a directory\n' > "$BLOCKED_PARENT"
check_case "unusable socket dir falls back to tcp" tcp "HIVE_TTYD_SOCKET=${BLOCKED_PARENT}/ttyd.sock"

# --- the same class of bug on sibling exports --------------------------------
# A bare `export NAME` is legitimate in this script (the value is assigned on a
# nearby line), so the defect is not the form — it is exporting a name the
# script never assigns anywhere. Every name a bare export names must therefore
# have an assignment somewhere in the script. HIVE_TTYD_TRANSPORT had none.
echo ""
echo "--- bare exports name a variable the script actually assigns ---"
sibling_bad=0
while IFS=: read -r lineno stmt; do
  for name in ${stmt#*export }; do
    if ! grep -qE "(^|[^A-Za-z0-9_])${name}=" "$ENTRYPOINT"; then
      fail "${name} is exported (line ${lineno}) but never assigned" \
           "an unassigned export is exported EMPTY — this is the #23978 export bug class"
      sibling_bad=1
    fi
  done
done < <(grep -nE '^[[:space:]]*export[[:space:]]+[A-Za-z_][A-Za-z0-9_]*([[:space:]]+[A-Za-z_][A-Za-z0-9_]*)*[[:space:]]*$' "$ENTRYPOINT")
[ "$sibling_bad" -eq 0 ] \
  && pass "every bare \`export NAME\` in entrypoint.sh names an assigned variable"

finish
