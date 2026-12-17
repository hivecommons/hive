#!/bin/bash
# hive-step-progress.sh: publish progress for a running task workflow step
# (hivecommons/hive#24452, src/docs/task-workflows.md).
#
# A long step calls this while it works; the run page and the status API show
# the latest message, percent and log link. It rides the same transport as
# hive-step-done: a file in the hive's step queue in the pod, a signed spool
# request in a sandbox. Progress never ends the step; report the outcome with
# hive-step-done.
#
# Usage:
#   hive-step-progress --run <run_id> --step <step_id> --attempt <n> \
#     [--message <text>] [--percent <0-100>] [--log-url <http(s) url>]
#   # --timeout <seconds> bounds the wait for the hive (default 20).
#
# At most one report every 2 seconds is accepted per attempt; the message is
# limited to 500 bytes. Exit codes: 0 accepted, 1 refused or no answer in
# time, 2 usage error.

set -euo pipefail

REQ_DIR="${HIVE_STEP_REQUEST_DIR:-/var/run/hive-metrics/step-requests}"
SPOOL_DIR="${HIVE_SANDBOX_REQUEST_DIR:-${HIVE_REVIEW_REQUEST_DIR:-}}"
SPOOL_KEY="${HIVE_SANDBOX_SPOOL_KEY:-${HIVE_REVIEW_SPOOL_KEY:-}}"
POLL_SECONDS=1
DEFAULT_TIMEOUT_SECONDS=20
# Per-agent UIDs start here (crux/agent uid map); lower UIDs are not agents.
FIRST_AGENT_UID=2001

usage() {
  echo "usage: hive-step-progress --run <run_id> --step <step_id> --attempt <n> [--message <text>] [--percent <0-100>] [--log-url <url>] [--timeout <seconds>]" >&2
  exit 2
}

RUN=""; STEP=""; ATTEMPT=""; MESSAGE=""; PERCENT=""; LOG_URL=""; TIMEOUT="$DEFAULT_TIMEOUT_SECONDS"
need() { [ $# -ge 2 ] || { echo "hive-step-progress: $1 needs a value" >&2; exit 2; }; }
while [ $# -gt 0 ]; do
  case "$1" in
    --run) need "$@"; RUN="$2"; shift 2;;
    --run=*) RUN="${1#*=}"; shift;;
    --step) need "$@"; STEP="$2"; shift 2;;
    --step=*) STEP="${1#*=}"; shift;;
    --attempt) need "$@"; ATTEMPT="$2"; shift 2;;
    --attempt=*) ATTEMPT="${1#*=}"; shift;;
    --message) need "$@"; MESSAGE="$2"; shift 2;;
    --message=*) MESSAGE="${1#*=}"; shift;;
    --percent) need "$@"; PERCENT="$2"; shift 2;;
    --percent=*) PERCENT="${1#*=}"; shift;;
    --log-url) need "$@"; LOG_URL="$2"; shift 2;;
    --log-url=*) LOG_URL="${1#*=}"; shift;;
    --timeout) need "$@"; TIMEOUT="$2"; shift 2;;
    --timeout=*) TIMEOUT="${1#*=}"; shift;;
    -h|--help) usage;;
    *) echo "hive-step-progress: unknown argument $1" >&2; usage;;
  esac
done
[ -n "$RUN" ] && [ -n "$STEP" ] && [ -n "$ATTEMPT" ] || usage
[ -n "$MESSAGE" ] || [ -n "$PERCENT" ] || [ -n "$LOG_URL" ] || { echo "hive-step-progress: give --message, --percent or --log-url" >&2; exit 2; }
case "$ATTEMPT" in ''|*[!0-9]*) echo "hive-step-progress: --attempt must be a number" >&2; exit 2;; esac
case "$TIMEOUT" in ''|*[!0-9]*) echo "hive-step-progress: --timeout must be a number of seconds" >&2; exit 2;; esac
if [ -n "$PERCENT" ]; then
  case "$PERCENT" in ''|*[!0-9]*) echo "hive-step-progress: --percent must be a whole number from 0 to 100" >&2; exit 2;; esac
  [ "$PERCENT" -le 100 ] || { echo "hive-step-progress: --percent must be a whole number from 0 to 100" >&2; exit 2; }
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "hive-step-progress: python3 is required" >&2; exit 1
fi
if [ -n "$SPOOL_DIR" ] || [ -n "$SPOOL_KEY" ]; then
  if [ -z "$SPOOL_DIR" ] || [ -z "$SPOOL_KEY" ]; then
    echo "hive-step-progress: sandbox spool directory and key are both required" >&2
    exit 1
  fi
  REQ_DIR="$SPOOL_DIR"
  mkdir -p "$REQ_DIR"
  SANDBOX=1
elif [ ! -d "$REQ_DIR" ]; then
  echo "hive-step-progress: $REQ_DIR does not exist; task workflows are not enabled on this hive" >&2
  exit 1
else
  SANDBOX=0
fi

# Informational; the hive re-derives the agent from the file's UID (pod) or
# the signed spool manifest (sandbox).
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

REQ_FILE="$REQ_DIR/${AGENT//[^A-Za-z0-9_.-]/_}-step-progress-$(date +%s%N).json"
RESULT_JSON="${REQ_FILE%.json}.result.json"
export HIVE_STEP_SPOOL_KEY="$SPOOL_KEY"
python3 - "$REQ_FILE" "$AGENT" "$RUN" "$STEP" "$ATTEMPT" "$MESSAGE" "$PERCENT" "$LOG_URL" "$SANDBOX" <<'PY'
import hashlib, hmac, json, os, sys
path, agent, run, step, attempt, message, percent, log_url, sandbox = sys.argv[1:10]
req = {"agent": agent, "run": run, "step": step, "attempt": int(attempt), "op": "progress"}
if message:
    req["message"] = message
if percent:
    req["percent"] = int(percent)
if log_url:
    req["log_url"] = log_url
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
  # The spool relay leaves the request in place until the kick finishes, so
  # a timeout does not cancel it.
  waited=0
  while [ ! -f "$RESULT_JSON" ]; do
    if [ "$waited" -ge "$TIMEOUT" ]; then
      echo "hive-step-progress: no answer from the hive within ${TIMEOUT}s; request stays queued at $REQ_FILE" >&2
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
        echo "hive-step-progress: $RESULT_JSON is not the hive's (not owned by uid $HIVE_UID); refusing it" >&2
        rm -f "$REQ_FILE"
        exit 1
      fi
      [ -f "$REQ_FILE" ] || break
    fi
    if [ "$waited" -ge "$TIMEOUT" ]; then
      rm -f "$REQ_FILE"
      echo "hive-step-progress: no answer from the hive within ${TIMEOUT}s" >&2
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
    sys.stderr.write("hive-step-progress: unreadable answer: %s\n" % e)
    sys.exit(1)
if not resp.get("ok"):
    sys.stderr.write("hive-step-progress: the hive refused: %s\n" % (resp.get("error") or "no reason given"))
    sys.exit(1)
print("hive-step-progress: reported")
PY
