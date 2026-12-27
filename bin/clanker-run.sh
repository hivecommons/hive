#!/usr/bin/env bash
# clanker-run.sh - start or stop SEVERAL local Clanker role groups at once.
#
# One command can start any number of runners of several roles, each group at
# its own quantity:
#
#   clanker-run.sh --role reviewer --count 4 --role scanner --count 2
#   clanker-run.sh --status --role reviewer --count 4 --role scanner --count 2
#   clanker-run.sh --stop --role reviewer --count 4 --role scanner --count 2
#   clanker-run.sh --stop --all
#
# This is a LAUNCHER, not a second worker loop. Each role group runs the repo's
# existing entry point, picked by where the role's work is:
#
#   reviewer   bin/reviewer-farm.sh worker <id>, the farm's own loop, which
#              re-checks the hive gate every cycle and claims one PR at a time.
#   ci_queue   bin/scanner-worker.sh run, the role-generic lane worker, for a
#   adjudica-  role whose hive lane is ci_queue (ci-maintainer) or
#   tion_queue adjudication_queue (adjudicator): the relay is REFUSED work for
#              those lanes (agent_role_no_work_lane), so the lane worker is
#              their only runnable entry point.
#   issue_lane bin/scanner-worker.sh run as well, for the SCANNER only
#              (hivecommons/hive#26319), and only while the worker answers
#              `serves-issues` (its turn is confined: Claude's native sandbox,
#              the contributor container or the broker), the backend is claude
#              and a worker token is readable. Otherwise the relay, whose local
#              mode confines the turn. The other issue roles (quality, guide,
#              ...) always keep the relay: its task payload carries the role's
#              own prompt, while the worker's issue turn runs ONE policy
#              (HIVE_SCANNER_POLICY, default the scanner's) — a local fleet of
#              another issue role runs bin/scanner-worker.sh directly with
#              HIVE_SCANNER_ROLE and that role's policy.
#              HIVE_CLANKER_ISSUE_ROLES=relay keeps the scanner on the relay
#              too.
#   <other>    the relay, through `just contribute-hive <backend> local`, with
#              HIVE_AGENT_ROLE=<role> and HIVE_CONTRIBUTOR_INSTANCE=<role>-<n>.
#
# The lane is read once per role, best-effort (GET /api/contribute/role-work
# ?role=<role>&limit=1, `.lane`), with any of the Clanker worker tokens; a
# hive that cannot be asked keeps the fallback above (reviewer the farm, every
# other role the relay). The entry point chosen at start is recorded with the
# instance, so stop and status do not depend on asking again; a start that
# finds the instance NOT live resolves the entry point afresh instead of
# replaying a record a start wrote while the hive was unreachable.
#
# Instance identity is <role>-<n> (n starts at 1). Liveness comes from the
# entry point's OWN pid record, never from a tmux session that may be stale:
#
#   relay      contributor-relay.<role>-<n>.pid, read by
#              bin/contributor-local-relay.sh (hive_live_local_relay), the same
#              record the relay atomically claims at startup.
#   reviewer   <reviewer-farm-state>/pids/worker-<role>-<n>.pid, written by the
#              farm worker itself.
#   lane       <clanker-state>/lane-workers/<role>-<n>/worker.pid, written by
#              the lane worker itself.
#
# A start refuses to double-start an instance whose record is live, reports
# every instance it started, and leaves the rest of the set alone.
#
# Configuration (environment):
#   HIVE_CLANKER_ISSUE_ROLES      entry point for the scanner's issue_lane
#                                 work: lane (default, subject to the
#                                 conditions above) or relay. The other issue
#                                 roles always run the relay (the worker's
#                                 issue turn runs one policy, the scanner's)
#   HIVE_CLANKER_BACKEND          relay backend (default claude; --backend
#                                 overrides it). A backend other than claude
#                                 keeps the scanner on the relay. Lane-worker
#                                 roles ignore it: their agent is picked by
#                                 the worker itself (HIVE_SCANNER_AGENT_BIN,
#                                 default claude, or HIVE_SCANNER_AGENT_CMD),
#                                 not by the relay recipe.
#   HIVE_CLANKER_CONFIG_DIR       relay config dir (default ~/.config/hive)
#   HIVE_CLANKER_STATE            this launcher's records and logs
#                                 (default ~/.local/state/hive/clanker-run)
#   HIVE_REVIEWER_FARM_STATE      the farm's state dir (read for worker pid records)
#   HIVE_CLANKER_REVIEWER_FARM    farm script (default bin/reviewer-farm.sh)
#   HIVE_CLANKER_LANE_WORKER      lane worker script (default bin/scanner-worker.sh)
#   HIVE_CLANKER_JUST             just binary (default just)
#   HIVE_URL                     hive base URL for the lane read
#                                 (default http://127.0.0.1:8080)
#   HIVE_CLANKER_TOKEN            token for the lane read; else the reviewer or
#                                 scanner worker token (HIVE_REVIEWER_TOKEN /
#                                 HIVE_SCANNER_TOKEN, or their files)
#   HIVE_CLANKER_NO_TMUX          test seam: run children with nohup instead of
#                                 tmux, for hosts and CI without a tmux server
#
# Note: farm reviewers talk to the hive over HTTP only and hold no relay
# connection, so `--role reviewer` is neither counted nor capped by a grant's
# max_runners; the role-work claim surface still applies the cap per claim.
set -euo pipefail

BIN_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT_DIR="$(cd "$BIN_DIR/.." && pwd)"

BACKEND="${HIVE_CLANKER_BACKEND:-claude}"
ISSUE_ROLES="${HIVE_CLANKER_ISSUE_ROLES:-lane}"
CONFIG_DIR="${HIVE_CLANKER_CONFIG_DIR:-${HOME}/.config/hive}"
STATE="${HIVE_CLANKER_STATE:-${HOME}/.local/state/hive/clanker-run}"
FARM="${HIVE_CLANKER_REVIEWER_FARM:-$BIN_DIR/reviewer-farm.sh}"
LANE_WORKER="${HIVE_CLANKER_LANE_WORKER:-$BIN_DIR/scanner-worker.sh}"
JUST_BIN="${HIVE_CLANKER_JUST:-just}"
FARM_STATE="${HIVE_REVIEWER_FARM_STATE:-${HOME}/.local/state/hive/reviewer-farm}"
HIVE_URL="${HIVE_URL:-http://127.0.0.1:8080}"
HIVE_URL="${HIVE_URL%/}"
RECORD_DIR="$STATE/instances"
LOG_DIR="$STATE/logs"
# The lane kinds whose work only the role-work REST surface serves: the relay
# is refused these lanes outright, so the lane worker is the entry point. The
# cadence lane joins them: its one item is the role's due turn, which a lane
# worker claims (the relay is handed no turn), so a producer role with no
# item lane (strategist, redteam) starts the lane worker too.
LANE_WORKER_KINDS="ci_queue adjudication_queue cadence"
# role_lane's per-run cache, one "role:lane" line per role asked (the lane is
# empty on the line once asked and unanswered). bash 3.2 — what macOS still
# ships — has no associative arrays, and `declare -A` under set -e would exit
# the launcher for every role, so the cache is a plain newline-separated
# string. Role names are [a-z0-9-] (add_role), so a "role:" prefix can never
# match a line it did not write. Every mechanism lookup runs inside a command
# substitution, and a subshell cannot write a variable back to its parent, so
# the FIRST ask for a role must happen in the main shell (prime_role_lanes)
# or every substitution would ask the hive again.
ROLE_LANE_CACHE=""
# issue_role_on_lane's per-run cache, "role:yes" or "role:no" lines, filled in
# the main shell for the same reason: one sandbox preflight per role.
ISSUE_LANE_CACHE=""

# shellcheck source=/dev/null
source "$BIN_DIR/contributor-local-relay.sh"

roles=()
counts=()
mode="start"
stop_all=0

log() { printf 'clanker-run: %s\n' "$*"; }

usage() {
  # Print the header comment up to the first blank non-comment line.
  sed -n '2,/^[^#]/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
}

# check_backend NAME - the relay backend reaches `just contribute-hive` as one
# argv word, and that recipe refuses any name it does not support, so the
# launcher only insists on a plain token here (from --backend or
# HIVE_CLANKER_BACKEND) instead of keeping a second copy of the recipe's list.
check_backend() {
  local backend="$1"
  if [[ ! "$backend" =~ ^[a-z0-9][a-z0-9_-]{0,31}$ ]]; then
    echo "clanker-run: invalid backend $backend (lower-case letters, digits, dashes and underscores only)" >&2
    exit 2
  fi
}

# add_role ROLE - push a role group with the default quantity of 1.
add_role() {
  local role="$1"
  if [[ ! "$role" =~ ^[a-z0-9][a-z0-9-]{0,31}$ ]]; then
    echo "clanker-run: invalid role $role (lower-case letters, digits and dashes only)" >&2
    exit 2
  fi
  roles+=("$role")
  counts+=(1)
}

# set_last_count N - set the quantity of the most recent --role.
set_last_count() {
  local n="$1"
  if [[ ! "$n" =~ ^[1-9][0-9]*$ ]]; then
    echo "clanker-run: --count must be a positive integer, got $n" >&2
    exit 2
  fi
  if (( ${#roles[@]} == 0 )); then
    echo "clanker-run: --count must follow a --role" >&2
    exit 2
  fi
  counts[$(( ${#roles[@]} - 1 ))]="$n"
}

instance_of() { printf '%s-%s\n' "$1" "$2"; }

# relay_pid_file INSTANCE - the relay's own per-instance pid record. The
# launcher never inherits HIVE_RELAY_PID_FILE: one value for every instance
# would make them share one record, which is exactly what #14833 forbids.
relay_pid_file() {
  local instance="$1"
  (
    unset HIVE_RELAY_PID_FILE
    HIVE_CONTRIBUTOR_CONFIG_DIR="$CONFIG_DIR" HIVE_CONTRIBUTOR_INSTANCE="$instance"
    hive_relay_pid_file "$instance"
  )
}

relay_log_file() {
  local instance="$1"
  (
    unset HIVE_RELAY_LOG_FILE
    HIVE_CONTRIBUTOR_CONFIG_DIR="$CONFIG_DIR" HIVE_CONTRIBUTOR_INSTANCE="$instance"
    hive_relay_log_file "$instance"
  )
}

worker_pid_file() { printf '%s/pids/worker-%s.pid\n' "$FARM_STATE" "$1"; }

# worker_live ID prints the live farm worker's PID and returns 0, or returns 1.
# The pid record alone is not enough: a recycled PID must never be signalled.
worker_live() {
  local id="$1" pid_file pid cmdline
  pid_file="$(worker_pid_file "$id")"
  [[ -f "$pid_file" ]] || return 1
  pid="$(tr -d '\r\n' <"$pid_file" 2>/dev/null || true)"
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 1
  kill -0 "$pid" 2>/dev/null || return 1
  cmdline="$(ps -p "$pid" -o command= 2>/dev/null || true)"
  [[ "$cmdline" == *"reviewer-farm"* && "$cmdline" == *"worker"* ]] || return 1
  printf '%s\n' "$pid"
}

# The lane worker's own records, one state directory per instance, exactly as
# the farm's hand-over (bin/reviewer-farm.sh) lays them out.
lane_state_dir() { printf '%s/lane-workers/%s\n' "$STATE" "$1"; }
lane_worker_pid_file() { printf '%s/worker.pid\n' "$(lane_state_dir "$1")"; }

# lane_worker_live INSTANCE prints the live lane worker's PID and returns 0, or
# returns 1, with the same recycled-PID guard as worker_live.
lane_worker_live() {
  local instance="$1" pid_file pid cmdline
  pid_file="$(lane_worker_pid_file "$instance")"
  [[ -f "$pid_file" ]] || return 1
  pid="$(tr -d '\r\n' <"$pid_file" 2>/dev/null || true)"
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 1
  kill -0 "$pid" 2>/dev/null || return 1
  cmdline="$(ps -p "$pid" -o command= 2>/dev/null || true)"
  [[ "$cmdline" == *"scanner-worker"* && "$cmdline" == *"run"* ]] || return 1
  printf '%s\n' "$pid"
}

# clanker_token prints a token the lane read may authenticate with: the
# launcher's own, else the ones the farm and the lane worker read. The relay
# recipe owns its own credentials and is never asked.
clanker_token() {
  local f
  if [[ -n "${HIVE_CLANKER_TOKEN:-}" ]]; then printf '%s' "$HIVE_CLANKER_TOKEN"; return 0; fi
  if [[ -n "${HIVE_REVIEWER_TOKEN:-}" ]]; then printf '%s' "$HIVE_REVIEWER_TOKEN"; return 0; fi
  if [[ -n "${HIVE_SCANNER_TOKEN:-}" ]]; then printf '%s' "$HIVE_SCANNER_TOKEN"; return 0; fi
  for f in "${HIVE_REVIEWER_TOKEN_FILE:-$HOME/.config/hive/reviewer-token}" \
           "${HIVE_SCANNER_TOKEN_FILE:-$HOME/.config/hive/scanner-token}"; do
    if [[ -r "$f" ]]; then
      tr -d '\r\n' <"$f"
      return 0
    fi
  done
  return 1
}

# role_lane ROLE prints the lane kind the hive resolves for this role, or
# nothing when it cannot be asked (no token, no jq, unreachable, or the role
# is not permitted for this identity). One best-effort read per role per run:
# the launcher only picks the entry point, never any work. The token goes to
# curl through --config on stdin, never on the command line.
role_lane() {
  local role="$1" token body lane
  if printf '%s\n' "$ROLE_LANE_CACHE" | grep -q "^$role:"; then
    printf '%s\n' "$ROLE_LANE_CACHE" | sed -n "s/^$role://p" | tail -n 1
    return 0
  fi
  # Mark the role asked before the read, so a failed read is also the final
  # answer for this run; the answer, when one comes, is appended as a second
  # line and the lookup above takes the last one.
  ROLE_LANE_CACHE="$ROLE_LANE_CACHE
$role:"
  command -v jq >/dev/null 2>&1 || return 0
  token="$(clanker_token)" || return 0
  if ! body="$(printf 'header = "Authorization: Bearer %s"\n' "$token" |
    curl -sS --connect-timeout 2 --max-time 5 --config - \
      "$HIVE_URL/api/contribute/role-work?role=$role&limit=1" 2>/dev/null)"; then
    return 0
  fi
  lane="$(printf '%s' "$body" | jq -r '.lane // ""' 2>/dev/null || true)"
  ROLE_LANE_CACHE="$ROLE_LANE_CACHE
$role:$lane"
  printf '%s' "$lane"
}

# worker_token_readable: the lane worker reads its own token (scanner, or the
# reviewer one bridged at start); HIVE_CLANKER_TOKEN serves the lane read only.
worker_token_readable() {
  [[ -n "${HIVE_SCANNER_TOKEN:-}" || -n "${HIVE_REVIEWER_TOKEN:-}" ]] && return 0
  if [[ -n "${HIVE_SCANNER_TOKEN_FILE:-}" ]]; then
    [[ -r "$HIVE_SCANNER_TOKEN_FILE" ]]
    return
  fi
  [[ -r "$HOME/.config/hive/scanner-token" ||
     -r "${HIVE_REVIEWER_TOKEN_FILE:-$HOME/.config/hive/reviewer-token}" ]]
}

# issue_role_on_lane ROLE - may this issue_lane role start the lane worker? The
# scanner only: the worker's issue turn runs ONE policy (HIVE_SCANNER_POLICY,
# default the scanner's own), so another issue role would silently run scanner
# behaviour on the lane, while the relay's task payload carries the role's own
# prompt — that role keeps the relay until the worker can take a per-role
# policy (a local fleet of one runs bin/scanner-worker.sh directly with
# HIVE_SCANNER_ROLE and HIVE_SCANNER_POLICY). For the scanner, the worker
# itself answers whether its turn is confined; any other answer, including a
# worker that does not know the question, keeps the relay.
issue_role_on_lane() {
  local role="$1" state answer=no
  if printf '%s\n' "$ISSUE_LANE_CACHE" | grep -q "^$role:"; then
    printf '%s\n' "$ISSUE_LANE_CACHE" | grep -qx "$role:yes"
    return
  fi
  if [[ "$role" != "scanner" ]]; then
    log "$role: the lane worker's issue turn runs the scanner's policy, so this role keeps the relay (run bin/scanner-worker.sh directly with HIVE_SCANNER_ROLE and HIVE_SCANNER_POLICY for a local fleet of it)" >&2
  elif [[ "$ISSUE_ROLES" == "lane" && "$BACKEND" == "claude" ]] && worker_token_readable; then
    state="$(lane_state_dir "$(instance_of "$role" 1)")"
    mkdir -p "$state" "$LOG_DIR"
    if env "HIVE_SCANNER_ROLE=$role" "HIVE_SCANNER_WORKER_STATE=$state" \
      "$LANE_WORKER" serves-issues >>"$LOG_DIR/$role-lane-check.log" 2>&1; then
      answer=yes
    else
      log "$role: the lane worker cannot confine an issue turn here; using the relay (see $LOG_DIR/$role-lane-check.log)" >&2
    fi
  fi
  ISSUE_LANE_CACHE="$ISSUE_LANE_CACHE
$role:$answer"
  [[ "$answer" == "yes" ]]
}

# mechanism_for ROLE prints the entry point a start uses: farm, lane or relay.
# reviewer keeps the farm (its lane is the review queue the farm serves). A
# role whose hive lane only the role-work REST surface serves gets the
# role-generic lane worker, as does an issue_lane role issue_role_on_lane
# admits. Everything else, and any role whose lane could not be read, keeps the
# relay.
mechanism_for() {
  local role="$1" lane
  if [[ "$role" == "reviewer" ]]; then
    printf 'farm'
    return 0
  fi
  lane="$(role_lane "$role")"
  # An unreadable lane (empty) must not match: the guard names the kind.
  if [[ -n "$lane" && " $LANE_WORKER_KINDS " == *" $lane "* ]]; then
    printf 'lane'
  elif [[ "$lane" == "issue_lane" ]] && issue_role_on_lane "$role"; then
    printf 'lane'
  else
    printf 'relay'
  fi
}

# prime_role_lanes asks the hive for every named role's lane once, in the
# main shell, before any start runs: the mechanism lookups inside
# start_instance each run in a command substitution, and a subshell inherits
# the cache but cannot write to it, so without this primer every substitution
# would ask the hive again (six reads for a --count 2 group, not one).
# reviewer never reads a lane (mechanism_for short-circuits it to the farm),
# so it is not asked.
prime_role_lanes() {
  local i role
  for i in "${!roles[@]}"; do
    role="${roles[i]}"
    if [[ "$role" != "reviewer" ]]; then
      role_lane "$role" >/dev/null
      # Same main-shell rule for the issue roles' sandbox preflight.
      mechanism_for "$role" >/dev/null
    fi
  done
}

# recorded_mechanism INSTANCE prints the entry point a previous start
# recorded, or nothing.
recorded_mechanism() {
  [[ -f "$RECORD_DIR/$1" ]] || return 0
  sed -n 's/^mechanism=//p' "$RECORD_DIR/$1" | head -n 1
}

# mechanism_for_instance ROLE INSTANCE prefers what the instance's own record
# says (a stop or status must not depend on asking the hive again), else what
# the role resolves to now.
mechanism_for_instance() {
  local m
  m="$(recorded_mechanism "$2")"
  if [[ -n "$m" ]]; then
    printf '%s' "$m"
    return 0
  fi
  mechanism_for "$1"
}

# instance_live ROLE INSTANCE prints "PID" when the instance is live.
instance_live() {
  local role="$1" instance="$2" info m
  m="$(mechanism_for_instance "$role" "$instance")"
  case "$m" in
    farm)
      worker_live "$instance"
      return
      ;;
    lane)
      lane_worker_live "$instance"
      return
      ;;
  esac
  info="$(hive_live_local_relay "$(relay_pid_file "$instance")")" || return 1
  printf '%s\n' "${info%% *}"
}

session_name() { printf 'clanker-%s\n' "$1"; }

# spawn SESSION WORKDIR LOG_FILE COMMAND... - run the child detached in
# WORKDIR with its output appended to LOG_FILE. The command is an argv array,
# never a string a shell re-parses, so a quote or metacharacter in a path, a
# backend name or an environment value cannot escape its argument. tmux is the
# survival mechanism the farm and the relay recipe already use; the no-tmux
# seam exists for CI and for a host with no tmux server.
spawn() {
  local session="$1" workdir="$2" log_file="$3"
  shift 3
  if [[ "${HIVE_CLANKER_NO_TMUX:-0}" == "1" ]]; then
    ( cd "$workdir" && exec nohup "$@" >>"$log_file" 2>&1 ) &
    return 0
  fi
  if ! command -v tmux >/dev/null 2>&1; then
    echo "clanker-run: tmux is required to keep $session running (or set HIVE_CLANKER_NO_TMUX=1)" >&2
    return 1
  fi
  # tmux runs one shell command; hand it a literal bash -c whose arguments
  # arrive as positional parameters, so nothing from them is re-parsed.
  # shellcheck disable=SC2016
  tmux new-session -d -s "$session" -c "$workdir" bash -c 'exec "$@" >>"$0" 2>&1' "$log_file" "$@"
}

# record_instance ROLE INSTANCE SESSION MECHANISM - one small file per
# instance, so a repeated start cannot duplicate a record and --all can walk
# the live set. The mechanism names the entry point this start chose, so stop
# and status read it back instead of asking the hive again.
record_instance() {
  mkdir -p "$RECORD_DIR"
  printf 'role=%s\nsession=%s\nmechanism=%s\n' "$1" "$3" "$4" >"$RECORD_DIR/$2"
}

forget_instance() { rm -f "$RECORD_DIR/$1"; }

start_instance() {
  local role="$1" n="$2" instance session log_file live workdir="$PWD" mechanism token_file
  local -a cmd
  instance="$(instance_of "$role" "$n")"
  session="$(session_name "$instance")"
  mechanism="$(mechanism_for_instance "$role" "$instance")"
  if live="$(instance_live "$role" "$instance")"; then
    log "$instance already running (PID $live); leaving it alone"
    record_instance "$role" "$instance" "$session" "$mechanism"
    return 0
  fi
  mkdir -p "$LOG_DIR"
  # The record's mechanism describes the start that wrote it, and that start
  # is not live: resolve the entry point again instead of replaying the
  # record, so one start while the hive was unreachable does not pin a role
  # to the relay fallback (or the lane worker) for every later start until a
  # stop clears the record. The per-run lane cache still bounds this to one
  # hive read per role.
  mechanism="$(mechanism_for "$role")"
  case "$mechanism" in
    farm)
      log_file="$FARM_STATE/logs/worker-$instance.log"
      mkdir -p "$FARM_STATE/logs" "$FARM_STATE/pids"
      # The farm's own worker loop; the id keeps the role prefix so it can never
      # collide with a worker the farm itself started.
      cmd=(env "HIVE_REVIEWER_FARM_ROLE=$role" "$FARM" worker "$instance")
      ;;
    lane)
      # The role-generic lane worker (bin/scanner-worker.sh run): the role's
      # lane is served only by the role-work REST surface, which the relay is
      # refused, so this is the role's runnable entry point. The worker writes
      # its own pid record in its own state directory and re-checks the gate
      # on every cycle.
      log_file="$LOG_DIR/$instance.log"
      mkdir -p "$(lane_state_dir "$instance")"
      cmd=(env "HIVE_SCANNER_ROLE=$role" "HIVE_SCANNER_WORKER_ID=$instance" "HIVE_SCANNER_WORKER_STATE=$(lane_state_dir "$instance")" "HIVE_SCANNER_LEDGER=$STATE/lane-ledger")
      # The lane worker reads the scanner token settings; bridge the farm's,
      # as the farm's own hand-over does, when the operator set those instead.
      # A token VALUE never rides the command line (process listings and the
      # tmux pane start command would both show it): the worker reads it from
      # a file — the same way its own token settings reach it — so argv only
      # ever carries a path.
      if [[ -z "${HIVE_SCANNER_TOKEN:-}" && -z "${HIVE_SCANNER_TOKEN_FILE:-}" ]]; then
        # The same rule guards both bridges: only when there is no scanner
        # token file, whose default the worker reads on its own
        # (~/.config/hive/scanner-token). Overriding it would hand the worker
        # another credential for the scanner's work.
        if [[ -n "${HIVE_REVIEWER_TOKEN:-}" && ! -r "$HOME/.config/hive/scanner-token" ]]; then
          token_file="$(lane_state_dir "$instance")/token"
          ( umask 077 && printf '%s' "$HIVE_REVIEWER_TOKEN" >"$token_file" )
          cmd+=("HIVE_SCANNER_TOKEN_FILE=$token_file")
        else
          token_file="${HIVE_REVIEWER_TOKEN_FILE:-$HOME/.config/hive/reviewer-token}"
          if [[ -r "$token_file" && ! -r "$HOME/.config/hive/scanner-token" ]]; then
            cmd+=("HIVE_SCANNER_TOKEN_FILE=$token_file")
          fi
        fi
      fi
      cmd+=("$LANE_WORKER" run)
      ;;
    *)
      mechanism="relay"
      log_file="$LOG_DIR/$instance.log"
      # The relay recipe owns every backend, sandbox and credential decision;
      # this launcher only names the role and the instance. The explicit
      # per-instance pid and log paths are the ones contributor-local-relay.sh
      # derives, handed over so the launcher and the relay agree on the record.
      workdir="$ROOT_DIR"
      cmd=(env "HIVE_AGENT_ROLE=$role" "HIVE_CONTRIBUTOR_CONFIG_DIR=$CONFIG_DIR" "HIVE_CONTRIBUTOR_INSTANCE=$instance" "HIVE_RELAY_LOG_FILE=$(relay_log_file "$instance")" "HIVE_RELAY_PID_FILE=$(relay_pid_file "$instance")" "$JUST_BIN" contribute-hive "$BACKEND" local)
      ;;
  esac
  if ! spawn "$session" "$workdir" "$log_file" "${cmd[@]}"; then
    log "$instance FAILED to start (see $log_file)"
    return 1
  fi
  record_instance "$role" "$instance" "$session" "$mechanism"
  log "started $instance (role $role, mechanism $mechanism, session $session, log $log_file)"
  return 0
}

stop_instance() {
  local role="$1" instance="$2" pid pid_file session mechanism f child
  session="$(session_name "$instance")"
  mechanism="$(mechanism_for_instance "$role" "$instance")"
  case "$mechanism" in
    farm)
      pid_file="$(worker_pid_file "$instance")"
      if pid="$(worker_live "$instance")"; then
        kill -TERM "$pid" 2>/dev/null || true
        for _ in $(seq 1 20); do
          kill -0 "$pid" 2>/dev/null || break
          sleep 0.25
        done
        kill -0 "$pid" 2>/dev/null && kill -KILL "$pid" 2>/dev/null || true
        log "stopped $instance (PID $pid)"
      else
        log "$instance already stopped"
      fi
      rm -f "$pid_file"
      ;;
    lane)
      # TERM reaches the lane worker's own stop handling: it aborts a turn in
      # progress, kills its agent child and renewer, and releases its claim
      # before it exits. Anything it left recorded (a worker killed before its
      # cleanup ran) is finished off from the pids it wrote, the same order
      # its own `stop` uses.
      pid_file="$(lane_worker_pid_file "$instance")"
      if pid="$(lane_worker_live "$instance")"; then
        kill -TERM "$pid" 2>/dev/null || true
        # The worker's own stop bound (bin/scanner-worker.sh stop): its run
        # loop may be mid-poll-sleep when TERM arrives, and its cleanup (kill
        # the agent, release the claim) runs when the sleep yields.
        for _ in $(seq 1 60); do
          kill -0 "$pid" 2>/dev/null || break
          sleep 0.25
        done
        kill -0 "$pid" 2>/dev/null && kill -KILL "$pid" 2>/dev/null || true
        log "stopped $instance (PID $pid)"
      else
        log "$instance already stopped"
      fi
      for f in "$(lane_state_dir "$instance")/renewer.pid" "$(lane_state_dir "$instance")/agent.pid"; do
        [[ -r "$f" ]] || continue
        child="$(tr -d '\r\n' <"$f" 2>/dev/null || true)"
        if [[ "$child" =~ ^[1-9][0-9]*$ ]] && kill -0 "$child" 2>/dev/null; then
          kill -TERM "$child" 2>/dev/null || true
          sleep 0.5
          kill -KILL "$child" 2>/dev/null || true
          log "stopped $instance leftover $(basename "${f%.pid}") pid $child"
        fi
        rm -f "$f"
      done
      rm -f "$pid_file"
      ;;
    *)
      # The relay's own stop path: SIGTERM, grace, then its record and session.
      if hive_stop_local_relay "$(relay_pid_file "$instance")"; then
        log "stopped $instance"
      else
        log "$instance already stopped"
      fi
      ;;
  esac
  # The bridged token a lane start wrote for the worker, if it wrote one:
  # the operator's token should not outlive the instance it was handed to.
  # This is unconditional on purpose — a start that resolved to the relay (the
  # hive was unreachable, say) re-records the instance under that mechanism,
  # and the token an earlier lane start left must still not survive the stop.
  rm -f "$(lane_state_dir "$instance")/token"
  if command -v tmux >/dev/null 2>&1; then
    tmux kill-session -t "=$session" 2>/dev/null || true
  fi
  forget_instance "$instance"
}

show_instance() {
  local role="$1" instance="$2"
  if pid="$(instance_live "$role" "$instance")"; then
    printf '  %s (%s, %s): running, PID %s\n' "$instance" "$role" "$(mechanism_for_instance "$role" "$instance")" "$pid"
  else
    printf '  %s (%s, %s): stopped\n' "$instance" "$role" "$(mechanism_for_instance "$role" "$instance")"
  fi
}

run_start() {
  local i n failed=0
  if (( ${#roles[@]} == 0 )); then
    echo "clanker-run: nothing to start; give at least one --role" >&2
    exit 2
  fi
  prime_role_lanes
  for i in "${!roles[@]}"; do
    for (( n = 1; n <= counts[i]; n++ )); do
      start_instance "${roles[i]}" "$n" || failed=1
    done
  done
  return "$failed"
}

run_stop() {
  local i n f role
  if (( stop_all )); then
    if [[ -d "$RECORD_DIR" ]]; then
      for f in "$RECORD_DIR"/*; do
        [[ -f "$f" ]] || continue
        role="$(sed -n 's/^role=//p' "$f" | head -n 1)"
        [[ -n "$role" ]] || continue
        stop_instance "$role" "$(basename "$f")"
      done
    fi
    for i in "${!roles[@]}"; do
      for (( n = 1; n <= counts[i]; n++ )); do
        stop_instance "${roles[i]}" "$(instance_of "${roles[i]}" "$n")"
      done
    done
    return 0
  fi
  if (( ${#roles[@]} == 0 )); then
    echo "clanker-run: give --role groups to stop, or --all" >&2
    exit 2
  fi
  for i in "${!roles[@]}"; do
    for (( n = 1; n <= counts[i]; n++ )); do
      stop_instance "${roles[i]}" "$(instance_of "${roles[i]}" "$n")"
    done
  done
}

run_status() {
  local i n f role
  if (( ${#roles[@]} == 0 )); then
    if [[ -d "$RECORD_DIR" ]]; then
      for f in "$RECORD_DIR"/*; do
        [[ -f "$f" ]] || continue
        role="$(sed -n 's/^role=//p' "$f" | head -n 1)"
        [[ -n "$role" ]] || continue
        show_instance "$role" "$(basename "$f")"
      done
      return 0
    fi
    echo "clanker-run: no recorded instances" >&2
    return 1
  fi
  for i in "${!roles[@]}"; do
    for (( n = 1; n <= counts[i]; n++ )); do
      show_instance "${roles[i]}" "$(instance_of "${roles[i]}" "$n")"
    done
  done
}

main() {
  local arg
  while [[ $# -gt 0 ]]; do
    arg="$1"
    case "$arg" in
      --role) [[ $# -ge 2 ]] || { echo "clanker-run: --role needs a value" >&2; exit 2; }; add_role "$2"; shift 2 ;;
      --count) [[ $# -ge 2 ]] || { echo "clanker-run: --count needs a value" >&2; exit 2; }; set_last_count "$2"; shift 2 ;;
      --backend) [[ $# -ge 2 ]] || { echo "clanker-run: --backend needs a value" >&2; exit 2; }; BACKEND="$2"; shift 2 ;;
      --stop) mode="stop"; shift ;;
      --status) mode="status"; shift ;;
      --all) stop_all=1; shift ;;
      -h|--help|help) usage; exit 0 ;;
      *) echo "clanker-run: unknown argument $arg" >&2; usage >&2; exit 2 ;;
    esac
  done
  check_backend "$BACKEND"
  if [[ "$ISSUE_ROLES" != "lane" && "$ISSUE_ROLES" != "relay" ]]; then
    echo "clanker-run: HIVE_CLANKER_ISSUE_ROLES must be lane or relay, got $ISSUE_ROLES" >&2
    exit 2
  fi
  case "$mode" in
    start) run_start ;;
    stop) run_stop ;;
    status) run_status ;;
  esac
}

main "$@"
