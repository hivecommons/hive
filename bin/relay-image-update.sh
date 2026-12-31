#!/usr/bin/env bash
# Opt-in auto-update for container-mode contributor relays (#26601).
#
# A container relay runs the relay and the agent CLI from the contributor
# image, so the relay's own auto-update (HIVE_RELAY_AUTO_UPDATE, which updates
# a git checkout) has nothing to update there. The launcher does it instead.
# With HIVE_RELAY_AUTO_UPDATE on, `just contribute-hive` runs
# relay_image_update_watch in the background. Each pass:
#
#   1. pulls the contributor image and compares it with the image the running
#      container was created from;
#   2. when the pulled image is newer, asks the relay to drain: the request is
#      the same relay-control.json file `hivectl relay drain` writes (#24535),
#      so the current task runs to completion and no new one is taken;
#   3. once the relay reports that it is drained and holds no task, checks the
#      image once more (the status and control files are writable from inside
#      the container, so they alone never cause a restart), creates the
#      restart marker and stops the container. The launcher sees the marker
#      when the container has stopped and starts itself again, which runs the
#      new image.
#
# Nothing here interrupts a task, and nothing here removes an image: the
# launcher's own image bookkeeping (bin/hive-contributor-image.sh) does that
# at the next launch. A drain, pause or hand-back request an operator placed
# is never replaced and never turned into a restart. When the image is no
# longer newer at the re-check, the drain request this library wrote is
# withdrawn (removed, as `hivectl relay resume` removes it), so an unattended
# relay is not left drained with no restart coming.

RELAY_IMAGE_UPDATE_CONTROL_SCHEMA="hive.relay.control/v1"
RELAY_IMAGE_UPDATE_REQUESTED_BY="launcher-auto-update"
# Set by relay_image_update_once while this launcher's drain request stands.
RELAY_IMAGE_UPDATE_PENDING=""

# relay_image_update_newer <runtime> <image> <container> : pull <image>;
# return 0 when the pulled image is not the one <container> was created from.
# A failed pull or an ID the runtime cannot report returns 1 (no update).
relay_image_update_newer() {
  local runtime="$1" image="$2" container="$3" latest running
  "$runtime" pull "$image" >/dev/null 2>&1 || return 1
  latest="$("$runtime" image inspect -f '{{.Id}}' "$image" 2>/dev/null | head -n 1)" || return 1
  running="$("$runtime" inspect -f '{{.Image}}' "$container" 2>/dev/null | head -n 1)" || return 1
  latest="${latest#sha256:}"
  running="${running#sha256:}"
  [ -n "$latest" ] && [ -n "$running" ] && [ "$latest" != "$running" ]
}

# relay_image_update_ours <status> <control> : return this launcher's drain
# request for the run <status> describes, or fail if it belongs to anyone else.
relay_image_update_ours() {
  local status="$1" control="$2"
  command -v jq >/dev/null 2>&1 || return 1
  [ -f "$status" ] && [ -f "$control" ] && [ ! -L "$control" ] || return 1
  jq -ce --slurpfile c "$control" --arg schema "$RELAY_IMAGE_UPDATE_CONTROL_SCHEMA" --arg by "$RELAY_IMAGE_UPDATE_REQUESTED_BY" '
    ($c[0] // {}) as $r
    | select(($r | type) == "object" and $r.schema == $schema and $r.directive == "drain"
      and $r.requested_by == $by and $r.pid == .pid and $r.started_at == .started_at)
    | $r' "$status" 2>/dev/null
}

# relay_image_update_request_drain <status> <control> : write a drain request
# for the relay run <status> describes. Returns 1, and writes nothing, when jq
# is missing, when <status> does not name a run, or when <control> already
# holds a drain, pause or hand-back request for that run (an operator's hold,
# or this launcher's own earlier request).
#
# The directory is writable from inside the container, so the write never
# follows a link the container planted: the temporary file is created with
# O_EXCL (noclobber) under a name the container cannot predict, mode 0600 from
# the umask, and the rename replaces a link at <control> instead of following
# it (GNU mv -T, BSD/macOS mv -h; with neither, nothing is written).
relay_image_update_request_drain() {
  local status="$1" control="$2" request
  command -v jq >/dev/null 2>&1 || return 1
  [ -f "$status" ] || return 1
  if [ -L "$control" ] || [ -d "$control" ]; then return 1; fi
  if [ -f "$control" ] && jq -e --slurpfile c "$control" '
      ($c[0] // {}) as $r
      | ($r | type) == "object" and $r.pid == .pid and $r.started_at == .started_at
        and ($r.directive == "drain" or $r.directive == "pause" or $r.directive == "hand_back")' \
      "$status" >/dev/null 2>&1; then
    return 1
  fi
  request="$(jq -ce --arg schema "$RELAY_IMAGE_UPDATE_CONTROL_SCHEMA" --arg by "$RELAY_IMAGE_UPDATE_REQUESTED_BY" \
      --arg at "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" '
    select((.pid | type) == "number" and (.started_at | type) == "string" and .started_at != "")
    | {schema: $schema, directive: "drain", pid: .pid, started_at: .started_at, requested_at: $at, requested_by: $by}' \
    "$status" 2>/dev/null)" || return 1
  [ -n "$request" ] || return 1
  relay_image_update_write_control "$control" "$request"
}

relay_image_update_write_control() {
  local control="$1" request="$2" tmp
  tmp="${control}.auto-update.$$.${RANDOM}${RANDOM}.tmp"
  ( umask 077; set -o noclobber; printf '%s\n' "$request" > "$tmp" ) 2>/dev/null || return 1
  if mv -fT "$tmp" "$control" 2>/dev/null || mv -fh "$tmp" "$control" 2>/dev/null; then
    return 0
  fi
  rm -f "$tmp"
  return 1
}

# relay_image_update_idle <status> : return 0 when the relay reports that it
# honours a drain and holds no task, primary or parallel.
relay_image_update_idle() {
  local status="$1"
  command -v jq >/dev/null 2>&1 || return 1
  [ -f "$status" ] || return 1
  jq -e '.drain == true and .current_task == null and ((.tasks // []) | length) == 0' "$status" >/dev/null 2>&1
}

# relay_image_update_once <runtime> <image> <container> <status> <control> <marker> :
# one pass, as described at the top of this file. Prints one line when it asks
# for the drain, one when it withdraws the request, and one when it stops the
# container. Always returns 0.
relay_image_update_once() {
  local runtime="$1" image="$2" container="$3" status="$4" control="$5" marker="$6" checked=""
  [ -e "$marker" ] && return 0
  if relay_image_update_ours "$status" "$control" >/dev/null; then
    RELAY_IMAGE_UPDATE_PENDING=1
  else
    RELAY_IMAGE_UPDATE_PENDING=""
    relay_image_update_newer "$runtime" "$image" "$container" || return 0
    checked=1
    relay_image_update_request_drain "$status" "$control" || return 0
    RELAY_IMAGE_UPDATE_PENDING=1
    echo "[$(date -u '+%H:%M:%S')] Auto-update: a newer contributor image is ready. This relay finishes its current task, takes no new one, then restarts on the new image (#26601)."
  fi
  relay_image_update_idle "$status" || return 0
  # relay-status.json and relay-control.json are both writable from inside
  # the container, so they alone never lead to a stop and a restart: a
  # container could forge this launcher's drain request and an idle status.
  # Before the marker is created, the image is checked again (pulled once
  # more) unless this pass has just done so. When it is no longer newer, the
  # drain request is withdrawn — removed, as `hivectl relay resume` removes
  # it (#24535), so the relay takes work again — because no restart is
  # coming. Only this launcher's own request ever reaches here, so an
  # operator's drain, pause or hand-back is never withdrawn.
  if [ -z "$checked" ] && ! relay_image_update_newer "$runtime" "$image" "$container"; then
    rm -f "$control" 2>/dev/null || true
    RELAY_IMAGE_UPDATE_PENDING=""
    echo "[$(date -u '+%H:%M:%S')] Auto-update: the newer contributor image is gone before the restart; the drain request is withdrawn and this relay takes work again (#26601)."
    return 0
  fi
  ( umask 077; : > "$marker" ) 2>/dev/null || return 0
  # A drain can be withdrawn. Only now is the launcher actually stopping
  # this run for an update. The display hint is best effort (#29197).
  local request
  if request="$(relay_image_update_ours "$status" "$control")" &&
      request="$(jq -ce '. + {update_restart: true}' <<< "$request" 2>/dev/null)"; then
    relay_image_update_write_control "$control" "$request" || true
  fi
  echo "[$(date -u '+%H:%M:%S')] Auto-update: the relay is drained and idle; stopping the container to restart on the new image (#26601)."
  "$runtime" stop "$container" >/dev/null 2>&1 || true
  return 0
}

# relay_image_update_watch <runtime> <image> <container> <status> <control> <marker> <interval-seconds> [pending-seconds] :
# loop relay_image_update_once until killed, until the restart marker exists,
# or until the launcher that started it is gone. It sleeps <interval-seconds>
# between passes, and [pending-seconds] (default 15) while its drain request
# stands, so the restart follows the end of the task closely. Run in the
# background by the launcher. In the launcher's background subshell "$$" is
# still the launcher's own PID, not the subshell's.
relay_image_update_watch() {
  local runtime="$1" image="$2" container="$3" status="$4" control="$5" marker="$6"
  local interval="$7" pending="${8:-15}" launcher="$$" pause
  pause="$interval"
  while sleep "$pause"; do
    kill -0 "$launcher" 2>/dev/null || return 0
    [ -e "$marker" ] && return 0
    relay_image_update_once "$runtime" "$image" "$container" "$status" "$control" "$marker"
    if [ -n "$RELAY_IMAGE_UPDATE_PENDING" ]; then pause="$pending"; else pause="$interval"; fi
  done
}
