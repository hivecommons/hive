#!/bin/bash
# hive-step-done.sh: report a task workflow step to the HIVE
# (hivecommons/hive#20642, src/docs/design/task-workflows.md).
#
# A task workflow kick tells the agent its run, step and attempt and asks it
# to report with this command when the step is finished. In the hive pod the
# request is attributed to the file's UID; in a sandbox it is signed into the
# kick's spool and attributed to the agent in the trusted kick manifest.
# No token is needed, and nothing listens on the network.
#
# Usage:
#   hive-step-done --run <run_id> --step <step_id> --attempt <n> \
#     --status succeeded|failed [--result <text> | --result-file <path>]
#   # --timeout <seconds> bounds the wait for the hive (default 60).
#
# Exit codes: 0 accepted, 1 refused or no answer in time, 2 usage error.

set -euo pipefail

REQ_DIR="${HIVE_STEP_REQUEST_DIR:-/var/run/hive-metrics/step-requests}"
SPOOL_DIR="${HIVE_SANDBOX_REQUEST_DIR:-${HIVE_REVIEW_REQUEST_DIR:-}}"
SPOOL_KEY="${HIVE_SANDBOX_SPOOL_KEY:-${HIVE_REVIEW_SPOOL_KEY:-}}"
POLL_SECONDS=1
DEFAULT_TIMEOUT_SECONDS=60
# The hive keeps at most this much of a result (taskworkflow.MaxResultBytes).
MAX_RESULT_BYTES=16384
# Per-agent UIDs start here (crux/agent uid map); lower UIDs are not agents.
FIRST_AGENT_UID=2001

usage() {
  echo "usage: hive-step-done --run <run_id> --step <step_id> --attempt <n> --status succeeded|failed [--result <text> | --result-file <path>] [--timeout <seconds>]" >&2
  exit 2
}

RUN=""; STEP=""; ATTEMPT=""; STATUS=""; RESULT=""; RESULT_FILE=""; TIMEOUT="$DEFAULT_TIMEOUT_SECONDS"
need() { [ $# -ge 2 ] || { echo "hive-step-done: $1 needs a value" >&2; exit 2; }; }
while [ $# -gt 0 ]; do
  case "$1" in
    --run) need "$@"; RUN="$2"; shift 2;;
    --run=*) RUN="${1#*=}"; shift;;
    --step) need "$@"; STEP="$2"; shift 2;;
    --step=*) STEP="${1#*=}"; shift;;
    --attempt) need "$@"; ATTEMPT="$2"; shift 2;;
    --attempt=*) ATTEMPT="${1#*=}"; shift;;
    --status) need "$@"; STATUS="$2"; shift 2;;
    --status=*) STATUS="${1#*=}"; shift;;
    --result) need "$@"; RESULT="$2"; shift 2;;
    --result=*) RESULT="${1#*=}"; shift;;
    --result-file) need "$@"; RESULT_FILE="$2"; shift 2;;
    --result-file=*) RESULT_FILE="${1#*=}"; shift;;
    --timeout) need "$@"; TIMEOUT="$2"; shift 2;;
    --timeout=*) TIMEOUT="${1#*=}"; shift;;
    -h|--help) usage;;
    *) echo "hive-step-done: unknown argument $1" >&2; usage;;
  esac
done
[ -n "$RUN" ] && [ -n "$STEP" ] && [ -n "$ATTEMPT" ] && [ -n "$STATUS" ] || usage
case "$STATUS" in succeeded|failed) ;; *) echo "hive-step-done: --status must be succeeded or failed" >&2; exit 2;; esac
case "$ATTEMPT" in ''|*[!0-9]*) echo "hive-step-done: --attempt must be a number" >&2; exit 2;; esac
case "$TIMEOUT" in ''|*[!0-9]*) echo "hive-step-done: --timeout must be a number of seconds" >&2; exit 2;; esac
if [ -n "$RESULT" ] && [ -n "$RESULT_FILE" ]; then
  echo "hive-step-done: use --result or --result-file, not both" >&2; exit 2
fi
if [ -n "$RESULT_FILE" ] && [ ! -r "$RESULT_FILE" ]; then
  echo "hive-step-done: cannot read $RESULT_FILE" >&2; exit 2
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "hive-step-done: python3 is required" >&2; exit 1
fi
if [ -n "$SPOOL_DIR" ] || [ -n "$SPOOL_KEY" ]; then
  if [ -z "$SPOOL_DIR" ] || [ -z "$SPOOL_KEY" ]; then
    echo "hive-step-done: sandbox spool directory and key are both required" >&2
    exit 1
  fi
  REQ_DIR="$SPOOL_DIR"
  mkdir -p "$REQ_DIR"
  SANDBOX=1
elif [ ! -d "$REQ_DIR" ]; then
  echo "hive-step-done: $REQ_DIR does not exist; task workflows are not enabled on this hive" >&2
  exit 1
else
  SANDBOX=0
fi

# Identify the reporting agent (informational; the hive re-derives the
# owner from the FILE's UID). Fall back to HIVE_AGENT.
AGENT="${HIVE_AGENT:-agent}"
UID_NOW="$(id -u 2>/dev/null || echo 0)"
UID_MAP="/var/run/hive/uid-map.json"
if [ "$SANDBOX" -eq 0 ] && [ "$UID_NOW" -ge "$FIRST_AGENT_UID" ] && [ -f "$UID_MAP" ]; then
  MAPPED="$(python3 - "$UID_MAP" "$UID_NOW" <<'PY' 2>/dev/null || true
import json, sys
try:
    m = json.load(open(sys.argv[1])).get("agents", {})
    for n, u in m.items():
        if u == int(sys.argv[2]):
            print(n)
            break
except Exception:
    pass
PY
)"
  [ -n "$MAPPED" ] && AGENT="$MAPPED"
fi

REQ_FILE="$REQ_DIR/${AGENT//[^A-Za-z0-9_.-]/_}-step-$(date +%s%N).json"
RESULT_JSON="${REQ_FILE%.json}.result.json"
export HIVE_STEP_SPOOL_KEY="$SPOOL_KEY"
python3 - "$REQ_FILE" "$AGENT" "$RUN" "$STEP" "$ATTEMPT" "$STATUS" "$RESULT" "$RESULT_FILE" "$MAX_RESULT_BYTES" "$SANDBOX" <<'PY'
import hashlib, hmac, json, os, sys
path, agent, run, step, attempt, status, result, result_file, cap, sandbox = sys.argv[1:11]
cap = int(cap)
if result_file:
    with open(result_file, "rb") as f:
        result = f.read(cap + 1).decode("utf-8", "replace")
if len(result.encode("utf-8")) > cap:
    result = result.encode("utf-8")[:cap].decode("utf-8", "ignore")
    sys.stderr.write("hive-step-done: result truncated to %d bytes\n" % cap)
req = {"agent": agent, "run": run, "step": step, "attempt": int(attempt),
       "status": status, "result": result}
if sandbox == "1":
    data = json.dumps(req)
    mac = hmac.new(os.environ["HIVE_STEP_SPOOL_KEY"].encode(),
                   ("step\n" + data).encode(), hashlib.sha256).hexdigest()
    req = {"kind": "step", "request": data, "mac": mac}
tmp = path + ".tmp"
with open(tmp, "w") as f:
    json.dump(req, f)
os.replace(tmp, path)
PY

if [ "$SANDBOX" -eq 1 ]; then
  # Sandbox results are written by the spool relay, which leaves the request
  # in place until the kick finishes. A timeout must not cancel the request.
  waited=0
  while [ ! -f "$RESULT_JSON" ]; do
    if [ "$waited" -ge "$TIMEOUT" ]; then
      echo "hive-step-done: no answer from the hive within ${TIMEOUT}s; request stays queued at $REQ_FILE" >&2
      exit 1
    fi
    sleep "$POLL_SECONDS"
    waited=$((waited + POLL_SECONDS))
  done
else
  # Trust a result only when it is a regular file owned by the owner of the
  # queue directory, which is the hive.
  HIVE_UID="$(stat -c %u "$REQ_DIR")"
  waited=0
  while :; do
    if [ -f "$RESULT_JSON" ] && [ ! -L "$RESULT_JSON" ]; then
      if [ "$(stat -c %u "$RESULT_JSON")" != "$HIVE_UID" ]; then
        echo "hive-step-done: $RESULT_JSON is not the hive's (not owned by uid $HIVE_UID); refusing it" >&2
        rm -f "$REQ_FILE"
        exit 1
      fi
      [ -f "$REQ_FILE" ] || break
    fi
    if [ "$waited" -ge "$TIMEOUT" ]; then
      rm -f "$REQ_FILE"
      echo "hive-step-done: no answer from the hive within ${TIMEOUT}s" >&2
      exit 1
    fi
    sleep "$POLL_SECONDS"
    waited=$((waited + POLL_SECONDS))
  done
fi

python3 - "$RESULT_JSON" <<'PY'
import json, sys
try:
    resp = json.load(open(sys.argv[1]))
except Exception as e:
    sys.stderr.write("hive-step-done: unreadable answer: %s\n" % e)
    sys.exit(1)
if not resp.get("ok"):
    sys.stderr.write("hive-step-done: the hive refused: %s\n" % (resp.get("error") or "no reason given"))
    sys.exit(1)
print("hive-step-done: reported")
PY
