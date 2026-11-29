#!/bin/bash
# hive-status.sh: read agent health from the HIVE (hivecommons/hive#20372).
#
# The supervisor reports which agents are unhealthy, but it holds no
# dashboard token and /data/hive-state.json is restart backup state, not an
# interface. This tool asks the hive instead: it drops a request in the
# status-requests queue, the hive answers from its live agent statuses, and
# the tool prints the answer.
#
# It runs AS THE AGENT (under the agent's UID), so the request file it writes
# is owned by that UID, which the hive checks. Only an agent with the
# supervisor role is answered.
#
# Usage:
#   hive-status agents [--json]   # every agent: enabled, paused, watchdog
#                                 # conditions, last kick, restart count
#   hive-status faults            # one line per enabled, unpaused agent with a
#                                 # False condition, or "no faults"
#   # --timeout <seconds> bounds the wait for the hive (default 60).
#
# The --json output is the hive's answer as written, versioned by its
# schema_version field; the schema is in src/docs/hive-status.md.
#
# Exit codes: 0 answered (faults or not), 1 refused or no answer in time,
# 2 usage error.

set -euo pipefail

REQ_DIR="/var/run/hive-metrics/status-requests"
POLL_SECONDS=1
DEFAULT_TIMEOUT_SECONDS=60
# Per-agent UIDs start here (crux/agent uid map); lower UIDs are not agents.
FIRST_AGENT_UID=2001

usage() {
  echo "usage: hive-status agents [--json] | hive-status faults  [--timeout <seconds>]" >&2
  exit 2
}

[ $# -gt 0 ] || usage
OP="$1"; shift
case "$OP" in agents|faults) ;; -h|--help) usage;; *) echo "hive-status: unknown subcommand $OP" >&2; usage;; esac

JSON="false"; TIMEOUT="$DEFAULT_TIMEOUT_SECONDS"
while [ $# -gt 0 ]; do
  case "$1" in
    --json)
      [ "$OP" = "agents" ] || { echo "hive-status: --json is for agents" >&2; exit 2; }
      JSON="true"; shift;;
    --timeout)
      [ $# -ge 2 ] || { echo "hive-status: --timeout needs a value" >&2; exit 2; }
      TIMEOUT="$2"; shift 2;;
    --timeout=*) TIMEOUT="${1#*=}"; shift;;
    *) echo "hive-status: unknown argument $1" >&2; usage;;
  esac
done
case "$TIMEOUT" in ''|*[!0-9]*) echo "hive-status: --timeout must be a number of seconds" >&2; exit 2;; esac
if ! command -v python3 >/dev/null 2>&1; then
  echo "hive-status: python3 is required to read the hive's answer" >&2
  exit 1
fi
if [ ! -d "$REQ_DIR" ]; then
  echo "hive-status: $REQ_DIR does not exist; this hive does not serve hive-status" >&2
  exit 1
fi

# Identify the requesting agent (informational; the hive re-derives the
# owner from the FILE's UID). Fall back to HIVE_AGENT.
AGENT="${HIVE_AGENT:-agent}"
UID_NOW="$(id -u 2>/dev/null || echo 0)"
UID_MAP="/var/run/hive/uid-map.json"
if [ "$UID_NOW" -ge "$FIRST_AGENT_UID" ] && [ -f "$UID_MAP" ]; then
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

REQ_FILE="$REQ_DIR/${AGENT//[^A-Za-z0-9_.-]/_}-$(date +%s%N).json"
RESULT="${REQ_FILE%.json}.result.json"
python3 - "$REQ_FILE" "$AGENT" <<'PY'
import json, os, sys
path, agent = sys.argv[1:3]
tmp = path + ".tmp"
with open(tmp, "w") as f:
    json.dump({"agent": agent}, f)
os.rename(tmp, path)
PY

# The queue is shared, so another agent could plant a result next to this
# request. Trust a result only when it is a regular file owned by the owner
# of the queue directory, which is the hive.
HIVE_UID="$(stat -c %u "$REQ_DIR")"
waited=0
while :; do
  if [ -f "$RESULT" ] && [ ! -L "$RESULT" ]; then
    if [ "$(stat -c %u "$RESULT")" != "$HIVE_UID" ]; then
      echo "hive-status: $RESULT is not the hive's (not owned by uid $HIVE_UID); refusing it" >&2
      rm -f "$REQ_FILE"
      exit 1
    fi
    # The hive writes the result and then settles the request.
    [ -f "$REQ_FILE" ] || break
  fi
  if [ "$waited" -ge "$TIMEOUT" ]; then
    rm -f "$REQ_FILE"
    echo "hive-status: no answer from the hive within ${TIMEOUT}s" >&2
    exit 1
  fi
  sleep "$POLL_SECONDS"
  waited=$((waited + POLL_SECONDS))
done
# The result (and a .denied/.bad request) is the hive's file in a sticky
# queue, so this agent cannot delete it; the hive sweeps settled files after a
# few minutes.

python3 - "$RESULT" "$OP" "$JSON" <<'PY'
import json, sys
path, op, as_json = sys.argv[1], sys.argv[2], sys.argv[3] == "true"
try:
    resp = json.load(open(path))
except Exception as e:
    sys.stderr.write("hive-status: unreadable answer: %s\n" % e)
    sys.exit(1)
if not resp.get("ok"):
    sys.stderr.write("hive-status: the hive refused: %s\n" % (resp.get("error") or "no reason given"))
    sys.exit(1)
if op == "agents":
    if as_json:
        print(json.dumps({k: resp.get(k) for k in ("schema_version", "at", "agents", "faults")}, indent=2))
        sys.exit(0)
    for a in resp.get("agents") or []:
        state = "disabled" if not a.get("enabled") else ("paused" if a.get("paused") else "enabled")
        conds = " ".join("%s=%s" % (c.get("type"), c.get("status")) for c in a.get("conditions") or [])
        kick = a.get("last_kick") or "never"
        outcome = a.get("last_kick_outcome") or "-"
        print("%s %s %s last_kick=%s outcome=%s restarts=%d" % (
            a.get("name"), state, conds, kick, outcome, a.get("restart_count") or 0))
    sys.exit(0)
faults = resp.get("faults") or []
if not faults:
    print("no faults")
for f in faults:
    detail = f.get("reason") or "no reason"
    if f.get("message"):
        detail += ": " + f["message"]
    print("%s %s=False %s" % (f.get("agent"), f.get("condition"), " ".join(detail.split())))
PY
