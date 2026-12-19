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
# existing entry point:
#
#   reviewer   bin/reviewer-farm.sh worker <id>, the farm's own loop, which
#              re-checks the hive gate every cycle and claims one PR at a time.
#   <other>    the relay, through `just contribute-hive <backend> local`, with
#              HIVE_AGENT_ROLE=<role> and HIVE_CONTRIBUTOR_INSTANCE=<role>-<n>.
#
# Instance identity is <role>-<n> (n starts at 1). Liveness comes from the
# entry point's OWN pid record, never from a tmux session that may be stale:
#
#   relay      contributor-relay.<role>-<n>.pid, read by
#              bin/contributor-local-relay.sh (hive_live_local_relay), the same
#              record the relay atomically claims at startup.
#   reviewer   <reviewer-farm-state>/pids/worker-<role>-<n>.pid, written by the
#              farm worker itself.
#
# A start refuses to double-start an instance whose record is live, reports
# every instance it started, and leaves the rest of the set alone.
#
# Configuration (environment):
#   HIVE_CLANKER_BACKEND          relay backend for non-reviewer roles (default claude;
#                                 --backend overrides it)
#   HIVE_CLANKER_CONFIG_DIR       relay config dir (default ~/.config/hive)
#   HIVE_CLANKER_STATE            this launcher's records and logs
#                                 (default ~/.local/state/hive/clanker-run)
#   HIVE_REVIEWER_FARM_STATE      the farm's state dir (read for worker pid records)
#   HIVE_CLANKER_REVIEWER_FARM    farm script (default bin/reviewer-farm.sh)
#   HIVE_CLANKER_JUST             just binary (default just)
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
CONFIG_DIR="${HIVE_CLANKER_CONFIG_DIR:-${HOME}/.config/hive}"
STATE="${HIVE_CLANKER_STATE:-${HOME}/.local/state/hive/clanker-run}"
FARM="${HIVE_CLANKER_REVIEWER_FARM:-$BIN_DIR/reviewer-farm.sh}"
JUST_BIN="${HIVE_CLANKER_JUST:-just}"
FARM_STATE="${HIVE_REVIEWER_FARM_STATE:-${HOME}/.local/state/hive/reviewer-farm}"
RECORD_DIR="$STATE/instances"
LOG_DIR="$STATE/logs"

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

# instance_live ROLE INSTANCE prints "PID" when the instance is live.
instance_live() {
  local role="$1" instance="$2" info
  if [[ "$role" == "reviewer" ]]; then
    worker_live "$instance"
    return
  fi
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

# record_instance ROLE INSTANCE SESSION - one small file per instance, so a
# repeated start cannot duplicate a record and --all can walk the live set.
record_instance() {
  mkdir -p "$RECORD_DIR"
  printf 'role=%s\nsession=%s\n' "$1" "$3" >"$RECORD_DIR/$2"
}

forget_instance() { rm -f "$RECORD_DIR/$1"; }

start_instance() {
  local role="$1" n="$2" instance session log_file live workdir="$PWD"
  local -a cmd
  instance="$(instance_of "$role" "$n")"
  session="$(session_name "$instance")"
  if live="$(instance_live "$role" "$instance")"; then
    log "$instance already running (PID $live); leaving it alone"
    record_instance "$role" "$instance" "$session"
    return 0
  fi
  mkdir -p "$LOG_DIR"
  if [[ "$role" == "reviewer" ]]; then
    log_file="$FARM_STATE/logs/worker-$instance.log"
    mkdir -p "$FARM_STATE/logs" "$FARM_STATE/pids"
    # The farm's own worker loop; the id keeps the role prefix so it can never
    # collide with a worker the farm itself started.
    cmd=(env "HIVE_REVIEWER_FARM_ROLE=$role" "$FARM" worker "$instance")
  else
    log_file="$LOG_DIR/$instance.log"
    # The relay recipe owns every backend, sandbox and credential decision;
    # this launcher only names the role and the instance. The explicit
    # per-instance pid and log paths are the ones contributor-local-relay.sh
    # derives, handed over so the launcher and the relay agree on the record.
    workdir="$ROOT_DIR"
    cmd=(env "HIVE_AGENT_ROLE=$role" "HIVE_CONTRIBUTOR_CONFIG_DIR=$CONFIG_DIR" "HIVE_CONTRIBUTOR_INSTANCE=$instance" "HIVE_RELAY_LOG_FILE=$(relay_log_file "$instance")" "HIVE_RELAY_PID_FILE=$(relay_pid_file "$instance")" "$JUST_BIN" contribute-hive "$BACKEND" local)
  fi
  if ! spawn "$session" "$workdir" "$log_file" "${cmd[@]}"; then
    log "$instance FAILED to start (see $log_file)"
    return 1
  fi
  record_instance "$role" "$instance" "$session"
  log "started $instance (role $role, session $session, log $log_file)"
  return 0
}

stop_instance() {
  local role="$1" instance="$2" pid pid_file session
  session="$(session_name "$instance")"
  if [[ "$role" == "reviewer" ]]; then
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
  else
    # The relay's own stop path: SIGTERM, grace, then its record and session.
    if hive_stop_local_relay "$(relay_pid_file "$instance")"; then
      log "stopped $instance"
    else
      log "$instance already stopped"
    fi
  fi
  if command -v tmux >/dev/null 2>&1; then
    tmux kill-session -t "=$session" 2>/dev/null || true
  fi
  forget_instance "$instance"
}

show_instance() {
  local role="$1" instance="$2"
  if pid="$(instance_live "$role" "$instance")"; then
    printf '  %s (%s): running, PID %s\n' "$instance" "$role" "$pid"
  else
    printf '  %s (%s): stopped\n' "$instance" "$role"
  fi
}

run_start() {
  local i n failed=0
  if (( ${#roles[@]} == 0 )); then
    echo "clanker-run: nothing to start; give at least one --role" >&2
    exit 2
  fi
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
  case "$mode" in
    start) run_start ;;
    stop) run_stop ;;
    status) run_status ;;
  esac
}

main "$@"
