#!/usr/bin/env bash
# Local-mode contributor helpers, sourced by the Justfile's contribute-hive
# (local branch), contribute-stop and named-instance recipes. Kept in one file so the logic is
# exercised by tests (src/pkg/dashboard/contribute_local_relay_preflight_test.go)
# instead of living only inside recipe bodies.
#
#   hive_relay_instance_key         key of THIS relay instance's pid record
#   hive_relay_pid_file [key]       path of the instance's pid record
#   hive_relay_log_file [key]       path of the instance's relay watch log
#   hive_local_relay_pid_files [dir] every pid record in dir (all instances)
#   hive_instance_name NAME         validated, lowercased instance identity
#   hive_instance_tmux_session NAME tmux session name for an instance
#   hive_live_local_relay [file]    "PID SESSION" of a live local relay, or rc 1
#   hive_refuse_if_local_relay_running [file]
#                                   rc 1 + message when a local relay is live
#   hive_stop_local_relay [file]    stop the live local relay; rc 1 if none
#   hive_stop_local_relays [dir]    stop every recorded local relay in dir
#   hive_report_running_copies NAME name the copies of NAME that still run
#   hive_local_sandbox_probe        run `true` through a bubblewrap sandbox
#   hive_local_sandbox_preflight BACKEND
#                                   rc 1 + remediation when the probe fails

# Instance record key (concurrent isolated relays, #24315): the sanitized
# HIVE_CONTRIBUTOR_INSTANCE, else "default". It matches relayInstanceKey() in
# bin/contributor-relay.js, so the shell guard and the relay name the SAME
# per-instance record. Distinct keys are distinct instances and may run side by
# side; one key is one record, and two processes must never share it (#14833).
hive_relay_instance_key() {
  local raw="${HIVE_CONTRIBUTOR_INSTANCE:-}"
  raw="$(printf '%s' "$raw" | LC_ALL=C tr -cd 'A-Za-z0-9._-' | cut -c1-64)"
  printf '%s\n' "${raw:-default}"
}

# The same path bin/contributor-relay.js writes (RELAY_PID_FILE): the explicit
# HIVE_RELAY_PID_FILE, else the per-instance record. The default instance keeps
# the legacy contributor-relay.pid name; a named instance gets
# contributor-relay.<instance>.pid. hivectl reads the default name plus every
# per-instance record (RelayPIDPaths in src/pkg/hivectl/profiles.go).
hive_relay_pid_file() {
  local key="${1:-}"
  [[ -n "$key" ]] || key="$(hive_relay_instance_key)"
  local dir="${HIVE_CONTRIBUTOR_CONFIG_DIR:-${HOME}/.config/hive}"
  if [[ "$key" == "default" ]]; then
    printf '%s\n' "${HIVE_RELAY_PID_FILE:-${dir}/contributor-relay.pid}"
  else
    printf '%s\n' "${HIVE_RELAY_PID_FILE:-${dir}/contributor-relay.${key}.pid}"
  fi
}

# The relay watch log path (HIVE_RELAY_LOG_FILE, mirrored by the relay through
# bin/lib/contributor-relay-log.js). An explicit value wins - a launcher
# running several relays exports one path per instance, and that per-instance
# value must survive this recipe. Otherwise the default is per instance, the
# same shape hive_relay_pid_file uses: contributor-relay.log for the default
# instance, contributor-relay.<key>.log for a named one, so the log pairs with
# its instance's pid record. The mirror TRUNCATES the file on open, so two
# instances must never share one path: they would interleave into one file and
# each restart would wipe it.
hive_relay_log_file() {
  local key="${1:-}"
  [[ -n "$key" ]] || key="$(hive_relay_instance_key)"
  local dir="${HIVE_CONTRIBUTOR_CONFIG_DIR:-${HOME}/.config/hive}"
  if [[ "$key" == "default" ]]; then
    printf '%s\n' "${HIVE_RELAY_LOG_FILE:-${dir}/contributor-relay.log}"
  else
    printf '%s\n' "${HIVE_RELAY_LOG_FILE:-${dir}/contributor-relay.${key}.log}"
  fi
}

# hive_local_relay_pid_files [dir] lists every pid record in dir: the default
# contributor-relay.pid plus every per-instance contributor-relay.<key>.pid.
# One config dir can hold several isolated relays (#24315), so stop/report paths
# walk the whole set instead of assuming one record.
hive_local_relay_pid_files() {
  local dir="${1:-${HIVE_CONTRIBUTOR_CONFIG_DIR:-${HOME}/.config/hive}}"
  local f
  [[ -f "${dir}/contributor-relay.pid" ]] && printf '%s\n' "${dir}/contributor-relay.pid"
  for f in "${dir}"/contributor-relay.*.pid; do
    [[ -f "$f" ]] && printf '%s\n' "$f"
  done
  return 0
}

# Profile names are unique case-insensitively and hivectl resolves them that
# way, so an instance's identity (its config dir, container and tmux session)
# is the lowercased name: every spelling of one profile addresses one instance.
hive_instance_name() {
  local name="${1:-}"
  if [[ ! "$name" =~ ^[A-Za-z0-9._-]{1,64}$ || "$name" == "." || "$name" == ".." ]]; then
    echo "ERROR: Invalid hive profile name '${name}'." >&2
    return 1
  fi
  printf '%s\n' "$name" | LC_ALL=C tr 'A-Z' 'a-z'
}

# Dots are tmux target separators; escape underscores first to avoid collisions
# between names such as acme.prod and acme_2eprod.
hive_instance_tmux_session() {
  local name="${1//_/_5f}"
  printf 'hive-%s\n' "${name//./_2e}"
}

# _hive_relay_pid_field FILE KEY prints one scalar field of the JSON record the
# relay writes (writeRelayPidFile: one key per line). No jq dependency: the
# record's shape is ours.
_hive_relay_pid_field() {
  sed -n "s/^[[:space:]]*\"$2\":[[:space:]]*\"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}[[:space:]]*\$/\1/p" "$1" 2>/dev/null | head -n 1
}

# hive_live_local_relay prints "PID SESSION" (SESSION may be empty) when the pid
# record names a LIVE local relay, and returns 1 otherwise. Same liveness rules
# as hivectl's SignalRunningRelay: a missing or stale record is "not running",
# and a container-mode record (container_name set) is not a local relay — the
# container cleanup owns it. The process must also still be a
# contributor-relay, so a recycled PID is never signalled.
hive_live_local_relay() {
  local file pid container session args
  file="${1:-}"
  [[ -n "$file" ]] || file="$(hive_relay_pid_file)"
  [[ -f "$file" ]] || return 1
  container="$(_hive_relay_pid_field "$file" container_name)"
  [[ -z "$container" ]] || return 1
  pid="$(_hive_relay_pid_field "$file" pid)"
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 1
  kill -0 "$pid" 2>/dev/null || return 1
  # Minimal Linux hosts may lack ps (or a ps with these options). Keep the
  # process-identity check before signalling, using procfs when ps cannot
  # supply a command line. Translate NUL separators before shell substitution.
  if ! args="$(ps -o args= -p "$pid" 2>/dev/null)" || [[ -z "$args" ]]; then
    args=""
    if [[ -r "/proc/${pid}/cmdline" ]]; then
      args="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null || true)"
    fi
  fi
  [[ "$args" == *contributor-relay* ]] || return 1
  session="$(_hive_relay_pid_field "$file" agent_session)"
  if [[ -z "$session" && -r "/proc/${pid}/environ" ]]; then
    session="$(tr '\0' '\n' < "/proc/${pid}/environ" 2>/dev/null | sed -n 's/^HIVE_AGENT_SESSION=//p' | head -n 1)"
  fi
  printf '%s %s\n' "$pid" "$session"
}

# hive_refuse_if_local_relay_running returns 1, with the message an operator
# needs, when a local relay is already running ON THIS INSTANCE RECORD. It is a
# per-INSTANCE guard, not a per-contributor one: a distinct instance
# (HIVE_CONTRIBUTOR_INSTANCE, as the named-instance recipes set) has its own
# record and starts freely, while two processes that would share one record do
# not, or the second would overwrite the only record of the first (#14833). The
# relay repeats the check atomically at startup.
#
# Capacity stays bounded and explicit (#24315): one config dir runs at most
# HIVE_LOCAL_RELAY_MAX_INSTANCES live isolated relays (default below). Past it
# the guard refuses loudly and names the knob.
HIVE_LOCAL_RELAY_MAX_INSTANCES_DEFAULT=32
hive_local_relay_max_instances() {
  local value="${HIVE_LOCAL_RELAY_MAX_INSTANCES:-}"
  if [[ "$value" =~ ^[1-9][0-9]*$ ]]; then
    printf '%s\n' "$value"
  else
    printf '%s\n' "$HIVE_LOCAL_RELAY_MAX_INSTANCES_DEFAULT"
  fi
}

hive_refuse_if_local_relay_running() {
  local file info pid session dir live f limit
  file="${1:-}"
  [[ -n "$file" ]] || file="$(hive_relay_pid_file)"
  if info="$(hive_live_local_relay "$file")"; then
    pid="${info%% *}"
    session="${info#* }"
    echo "A local relay is already running on this instance record (PID ${pid}, tmux session ${session:-unknown}). Run \`just contribute-stop\` first, or start this relay as a different instance (HIVE_CONTRIBUTOR_INSTANCE)."
    return 1
  fi
  dir="$(dirname -- "$file")"
  live=0
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    hive_live_local_relay "$f" >/dev/null && live=$((live + 1))
  done < <(hive_local_relay_pid_files "$dir")
  limit="$(hive_local_relay_max_instances)"
  if (( live >= limit )); then
    echo "Already running ${live} isolated local relays in ${dir}, the maximum (${limit}). Stop one (\`just contribute-stop\`), or raise HIVE_LOCAL_RELAY_MAX_INSTANCES."
    return 1
  fi
  return 0
}

# hive_stop_local_relays [dir] stops EVERY live local relay recorded in dir (the
# default record and every per-instance record), returning 0 when at least one
# was stopped. `just contribute-stop` with no instance uses it: one config dir
# can hold several isolated relays (#24315), and stopping only the first would
# leave the rest running with no UI telling the operator.
hive_stop_local_relays() {
  local dir="${1:-${HIVE_CONTRIBUTOR_CONFIG_DIR:-${HOME}/.config/hive}}"
  local file stopped=1
  while IFS= read -r file; do
    [[ -n "$file" ]] || continue
    if hive_stop_local_relay "$file"; then stopped=0; fi
  done < <(hive_local_relay_pid_files "$dir")
  return "$stopped"
}

# hive_stop_local_relay stops the live local relay named by the pid record:
# SIGTERM (the relay's own cleanup removes the record), SIGKILL after a grace
# period, then its tmux session, then the record if it survived. Returns 1 when
# no live local relay was recorded.
hive_stop_local_relay() {
  local file info pid session i
  file="${1:-}"
  [[ -n "$file" ]] || file="$(hive_relay_pid_file)"
  info="$(hive_live_local_relay "$file")" || return 1
  pid="${info%% *}"
  session="${info#* }"
  kill -TERM "$pid" 2>/dev/null || true
  for ((i = 0; i < 20; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.5
  done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL "$pid" 2>/dev/null || true
  fi
  if [[ -n "$session" ]] && command -v tmux >/dev/null 2>&1; then
    # "=" matches the name exactly; a bare name falls back to a prefix match
    # and would kill hive-acme-2 when hive-acme is already gone.
    tmux kill-session -t "=$session" 2>/dev/null || true
  fi
  rm -f "$file"
  echo "Stopped local relay (PID ${pid}${session:+, tmux session ${session}})."
}

# hive_report_running_copies INSTANCE names the copies of INSTANCE that still
# run (INSTANCE.2 to INSTANCE.32, started by `just contribute-relays`) and the
# command that stops them all. It prints nothing when no copy runs.
# `just contribute-stop INSTANCE` stops only INSTANCE itself.
hive_report_running_copies() {
  local instance="$1" rt name number running="" copies=""
  for rt in docker podman; do
    command -v "$rt" >/dev/null 2>&1 || continue
    running+="$("$rt" ps --format '{{.Names}}' 2>/dev/null || true)"$'\n'
  done
  # Walking the numbers sorts the copies and lists each one once, also when
  # docker is podman's shim and both runtimes report the same container.
  for ((number = 2; number <= 32; number++)); do
    name="${instance}.${number}"
    if grep -qxF -- "hive-contributor-${name}" <<<"$running"; then
      copies+=" ${name}"
    fi
  done
  [[ -n "$copies" ]] || return 0
  echo "Copies still running:${copies}"
  echo "Stop them all with: just contribute-relays ${instance} 0"
}

# hive_local_sandbox_probe runs one no-op through bubblewrap the way Claude
# Code's Linux sandbox runs every agent command: bwrap in a new user namespace,
# and inside it a NESTED user namespace whose setgroups/uid_map are written —
# the step Claude's apply-seccomp helper performs before each command. Ubuntu's
# /etc/apparmor.d/bwrap-userns-restrict confines bwrap's child with
# `audit deny capability`, so that nested write fails there even with
# kernel.apparmor_restrict_unprivileged_userns=0; a sysctl check alone cannot
# see it (hivecommons/hive#14832). Prints the failure output on rc != 0.
hive_local_sandbox_probe() {
  local out nested=(true)
  if command -v unshare >/dev/null 2>&1; then
    nested=(unshare --user --map-root-user true)
  fi
  if out="$(bwrap --ro-bind / / --dev /dev --unshare-user --unshare-pid --proc /proc --die-with-parent -- "${nested[@]}" 2>&1)"; then
    return 0
  fi
  printf '%s\n' "${out:-bwrap exited non-zero with no output}"
  return 1
}

# hive_local_sandbox_preflight BACKEND fails local-mode startup, before the
# relay advertises readiness, when a sandboxed `true` cannot run.
hive_local_sandbox_preflight() {
  local backend="${1:-claude}" out
  if out="$(hive_local_sandbox_probe)"; then
    return 0
  fi
  echo "ERROR: ${backend}'s OS sandbox cannot run commands on this host."
  echo "       A sandboxed no-op ('true' under bubblewrap, in the nested user"
  echo "       namespace the sandbox creates for every command) failed:"
  printf '%s\n' "$out" | sed 's/^/         /'
  echo "       On Ubuntu this is the AppArmor user-namespace restriction: the"
  echo "       /etc/apparmor.d/bwrap-userns-restrict profile (it denies this even"
  echo "       with kernel.apparmor_restrict_unprivileged_userns=0) and/or"
  echo "       kernel.apparmor_restrict_unprivileged_userns=1."
  echo "       Local mode would start and then every agent command would fail."
  echo "       Use container mode instead:"
  echo "         just contribute-hive ${backend}"
  return 1
}
