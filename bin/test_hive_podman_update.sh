#!/usr/bin/env bash
# Contract tests for bin/hive-podman-update.sh (#4378).
# Run: bash bin/test_hive_podman_update.sh
#
# Every input is mocked. Stub `systemctl`, `podman`, `skopeo`, and `sudo`
# answer from files under a temporary directory, and the Quadlet drop-in
# directory is a real temporary directory pointed at by
# HIVE_UPDATE_QUADLET_DIR. The whole matrix therefore runs on a host with no
# Podman, no Quadlet, and no privileges, and never pulls an image or restarts
# a service.
#
# The cases that matter are the ones about a FAILED update, because that is
# the case the feature exists for. A rollback that only works from a healthy
# unit is not a rollback, so there are cases here asserting that rollback
# skips the entry that just failed, that it stops the failing unit before
# starting (a start job queued behind a bad one waits out TimeoutStartSec),
# and that it refuses rather than half-applies when the earlier image is no
# longer pullable.

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
UPDATE="${ROOT}/bin/hive-podman-update.sh"
BASH_BIN="$(command -v bash)"
TEST_TMP="$(mktemp -d)"
# HIVE_TEST_KEEP_TMP=1 leaves the mocked drop-in directory and call logs behind,
# which is the only way to see what a failing case actually wrote.
if [ -z "${HIVE_TEST_KEEP_TMP:-}" ]; then
  trap 'rm -rf "$TEST_TMP"' EXIT
else
  trap 'printf "kept: %s\n" "$TEST_TMP"' EXIT
fi

FAKE_BIN="${TEST_TMP}/bin"
mkdir -p "$FAKE_BIN"

DIGEST_OLD="sha256:1111111111111111111111111111111111111111111111111111111111111111"
DIGEST_NEW="sha256:2222222222222222222222222222222222222222222222222222222222222222"
DIGEST_BAD="sha256:3333333333333333333333333333333333333333333333333333333333333333"
# The per-architecture manifest digest of the same tag. Resolving a tag through
# `podman image inspect ... RepoDigests` returns THIS, and pinning it produces
# an amd64-only pin. No case may ever end up writing it.
DIGEST_ARCH="sha256:4444444444444444444444444444444444444444444444444444444444444444"
REPO="ghcr.io/hivecommons/hive"

# systemctl: unit state lives in files so `restart` can change it, which is
# what lets the suite exercise the report the script makes AFTER a restart
# rather than only the command it issued. A successful restart also moves the
# recorded running image to whatever the drop-in now names, the way a real
# recreate does.
cat >"${FAKE_BIN}/systemctl" <<'EOF'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >>"$SYSTEMCTL_CALL_LOG"
args=("$@")
[ "${args[0]:-}" = "--user" ] && args=("${args[@]:1}")
sd="$STATE_DIR"
dropin_image() {
  grep -m1 '^Image=' "${QUADLET_DIR}/hive.container.d/10-image.conf" 2>/dev/null | sed 's/^Image=//'
}
case "${args[0]:-}" in
  show)
    prop=""
    for a in "${args[@]}"; do
      case "$a" in -p) prop="__next__" ;; *) [ "$prop" = "__next__" ] && { prop="$a"; break; } ;; esac
    done
    [ -f "$sd/$prop" ] && cat "$sd/$prop" || printf '\n'
    ;;
  cat)
    # `cat <unit>`: the gateway (#4493) and hive are modelled separately, so a
    # case can remove one without the other.
    if [ "${args[1]:-}" = "hive-gateway.service" ]; then
      [ "${FAKE_GATEWAY_UNIT_KNOWN:-yes}" = "yes" ] || exit 1
      printf '# generated\n[Service]\nExecStart=/usr/bin/podman run --name hive-gateway --rm docker.io/library/nginx@sha256:aaaa\n'
      exit 0
    fi
    [ "${FAKE_UNIT_KNOWN:-yes}" = "yes" ] || exit 1
    img="$(dropin_image)"
    [ -n "$img" ] || img="ghcr.io/hivecommons/hive:stable"
    printf '# /run/user/1000/systemd/generator/hive.service\n'
    printf '[Service]\nExecStart=/usr/bin/podman run --name hive --rm %s\n' "$img"
    ;;
  daemon-reload) : ;;
  show-environment) exit "${FAKE_USER_BUS_RC:-0}" ;;
  is-enabled|is-active)
    if [ "${args[1]:-}" = hive-upgrade.path ]; then
      [ -f "$sd/bridge-enabled" ]; exit $?
    fi
    # podman-auto-update.timer (#4411). FAKE_TIMER_STATE is what the manager
    # reports; FAKE_TIMER_RC lets a case model a host with no podman systemd
    # units installed, which is the `enable` failure path.
    printf '%s\n' "${FAKE_TIMER_STATE:-disabled}"
    [ "${FAKE_TIMER_STATE:-disabled}" = "enabled" ] || exit 1
    ;;
  enable|disable)
    if [ "${args[*]}" = 'enable --now hive-upgrade.path' ]; then
      [ "${FAKE_TIMER_RC:-0}" = 0 ] || exit "$FAKE_TIMER_RC"
      touch "$sd/bridge-enabled"
    fi
    printf '%s\n' "${args[*]}" >>"${sd}/timer.log"
    exit "${FAKE_TIMER_RC:-0}"
    ;;
  stop)
    printf 'inactive\n' >"$sd/ActiveState"; printf 'dead\n' >"$sd/SubState"
    printf 'success\n' >"$sd/Result"
    ;;
  restart|start)
    # The gateway is its own unit with its own start outcome (#4493); its
    # start must never overwrite hive's recorded state.
    if [ "${args[1]:-}" = "hive-gateway.service" ]; then
      exit "${FAKE_GATEWAY_START_RC:-0}"
    fi
    if [ "${FAKE_RESTART_RC:-0}" = "0" ]; then
      printf 'active\n' >"$sd/ActiveState"; printf 'running\n' >"$sd/SubState"
      printf 'success\n' >"$sd/Result"
      dropin_image >"$sd/running_image"
      exit 0
    fi
    printf 'failed\n' >"$sd/ActiveState"; printf 'failed\n' >"$sd/SubState"
    printf 'timeout\n' >"$sd/Result"
    dropin_image >"$sd/running_image"
    exit "${FAKE_RESTART_RC}"
    ;;
  *) exit 0 ;;
esac
EOF

# podman: `pull` fails for any reference containing FAKE_PULL_FAIL_SUBSTR, so a
# rollback target that is no longer in the registry can be tested without one.
# `images --digests` is the fallback resolution path and deliberately reports
# the manifest-LIST digest, while `image inspect` reports the per-arch one --
# the same disagreement measured on the real registry.
cat >"${FAKE_BIN}/podman" <<'EOF'
#!/usr/bin/env bash
printf 'podman %s\n' "$*" >>"$PODMAN_CALL_LOG"
case "${1:-}" in
  unshare)
    shift
    if [ "${1:-}" = stat ]; then
      [ -d "${!#}" ] || exit 1
      printf '0:%s\n' "${HIVE_SETUP_LAUNCH_GID:-1002}"
    elif [ "${1:-}" != chown ]; then
      exec "$@"
    fi
    ;;
  pull)
    ref="${!#}"
    if [ -n "${FAKE_PULL_FAIL_SUBSTR:-}" ] && [ "${ref#*"$FAKE_PULL_FAIL_SUBSTR"}" != "$ref" ]; then
      printf 'Error: pulling %s: manifest unknown\n' "$ref" >&2; exit 125
    fi
    printf '%s\n' "$ref"
    ;;
  images)  printf '%s %s\n' "${FAKE_TAG_REF}" "${FAKE_TAG_LIST_DIGEST}" ;;
  inspect)
    case "$*" in
      *ImageName*)      cat "${STATE_DIR}/running_image" 2>/dev/null ;;
      *io.containers.autoupdate*) printf '%s\n' "${FAKE_AUTOUPDATE_LABEL:-}" ;;
      *)                printf '%s@%s\n' "${FAKE_TAG_REF%:*}" "${FAKE_TAG_ARCH_DIGEST}" ;;
    esac
    ;;
  # podman-auto-update.timer's own trigger (#4411), and now also `upgrade`'s
  # registry-tracked path (#10421). FAKE_AUTO_UPDATE_UPDATED models the
  # UPDATED column podman reports for OUR unit: true, false, or "rolled back".
  auto-update)
    printf 'hive.service|hive|%s@%s|registry|%s\n' \
      "${FAKE_TAG_REF%:*}" "${FAKE_TAG_LIST_DIGEST}" \
      "${FAKE_AUTO_UPDATE_UPDATED:-true}"
    exit "${FAKE_AUTO_UPDATE_RC:-0}"
    ;;
  exec) printf 'hive 3.0.0 (commit deadbee, branch v4)\n' ;;
  *) exit 0 ;;
esac
EOF

cat >"${FAKE_BIN}/skopeo" <<'EOF'
#!/usr/bin/env bash
printf 'skopeo %s\n' "$*" >>"$SKOPEO_CALL_LOG"
[ "${FAKE_SKOPEO_RC:-0}" = "0" ] || exit "$FAKE_SKOPEO_RC"
printf '%s\n' "${FAKE_TAG_LIST_DIGEST}"
EOF

# curl: the host-side end-to-end probe of the gateway's published port
# (#4493). FAKE_GATEWAY_CURL_RC=7 models the measured lie: hive healthy,
# gateway unit up or startable, and the dashboard port dead anyway.
cat >"${FAKE_BIN}/curl" <<'EOF'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >>"$CURL_CALL_LOG"
exit "${FAKE_GATEWAY_CURL_RC:-0}"
EOF

cat >"${FAKE_BIN}/sudo" <<'EOF'
#!/usr/bin/env bash
printf 'sudo %s\n' "$*" >>"$SUDO_CALL_LOG"
while [ "${1:-}" = "-n" ]; do shift; done
exec "$@"
EOF

chmod +x "${FAKE_BIN}"/*

PASS=0
FAIL=0

# Defaults describe a host with the units installed, Hive running and healthy
# on DIGEST_OLD, and every pull succeeding. Each case overrides only what it
# needs to break.
reset_env() {
  export SYSTEMCTL_CALL_LOG="${TEST_TMP}/systemctl.log"
  export PODMAN_CALL_LOG="${TEST_TMP}/podman.log"
  export SKOPEO_CALL_LOG="${TEST_TMP}/skopeo.log"
  export SUDO_CALL_LOG="${TEST_TMP}/sudo.log"
  export CURL_CALL_LOG="${TEST_TMP}/curl.log"
  : >"$SYSTEMCTL_CALL_LOG"; : >"$PODMAN_CALL_LOG"
  : >"$SKOPEO_CALL_LOG";    : >"$SUDO_CALL_LOG"
  : >"$CURL_CALL_LOG"

  export QUADLET_DIR="${TEST_TMP}/quadlet"
  export HIVE_UPDATE_QUADLET_DIR="$QUADLET_DIR"
  rm -rf "$QUADLET_DIR"; mkdir -p "$QUADLET_DIR"

  # The managed-file destinations (#6078). These MUST be redirected: without
  # them `pin` writes the refreshed gateway config into the real
  # ~/.config/hive/nginx.conf of whoever runs the suite, and `status` compares
  # against their actual host. Every managed-file case below drives these three
  # directories instead.
  export CONF_DIR="${TEST_TMP}/conf"
  export HIVE_UPDATE_CONF_DIR="$CONF_DIR"
  rm -rf "$CONF_DIR"; mkdir -p "$CONF_DIR"
  export BOOT_UNIT_DIR="${TEST_TMP}/systemd-user"
  export HIVE_UPDATE_SYSTEMD_UNIT_DIR="$BOOT_UNIT_DIR"
  rm -rf "$BOOT_UNIT_DIR"; mkdir -p "$BOOT_UNIT_DIR"
  # The real checkout by default, so the comparison runs against the files this
  # PR actually ships; cases that want a host with no repo override it.
  export HIVE_UPDATE_SRC_ROOT="$ROOT"
  export HIVE_UPDATE_BIN_DIR="${TEST_TMP}/installed-bin"
  rm -rf "$HIVE_UPDATE_BIN_DIR"; mkdir -p "$HIVE_UPDATE_BIN_DIR"
  unset HIVE_SETUP_LAUNCH_GID || true

  export STATE_DIR="${TEST_TMP}/state"
  rm -rf "$STATE_DIR"; mkdir -p "$STATE_DIR"
  printf 'active\n'  >"$STATE_DIR/ActiveState"
  printf 'running\n' >"$STATE_DIR/SubState"
  printf 'success\n' >"$STATE_DIR/Result"
  printf '%s@%s\n' "$REPO" "$DIGEST_OLD" >"$STATE_DIR/running_image"

  export FAKE_UNIT_KNOWN=yes
  export FAKE_RESTART_RC=0
  export FAKE_PULL_FAIL_SUBSTR=""
  export FAKE_SKOPEO_RC=0
  export FAKE_TAG_REF="${REPO}:stable"
  export FAKE_TAG_LIST_DIGEST="$DIGEST_NEW"
  export FAKE_TAG_ARCH_DIGEST="$DIGEST_ARCH"
  export FAKE_TIMER_STATE=disabled
  export FAKE_TIMER_RC=0
  export FAKE_AUTOUPDATE_LABEL=""
  export FAKE_AUTO_UPDATE_UPDATED="true"
  export FAKE_AUTO_UPDATE_RC=0
  export FAKE_USER_BUS_RC=0
  # The gateway (#4493): known, startable, and answering by default; each case
  # breaks exactly the link it is about. Retries are collapsed so a dead
  # gateway costs the suite nothing.
  export FAKE_GATEWAY_UNIT_KNOWN=yes
  export FAKE_GATEWAY_START_RC=0
  export FAKE_GATEWAY_CURL_RC=0
  export HIVE_UPDATE_GATEWAY_RETRIES=2
  export HIVE_UPDATE_GATEWAY_DELAY=0
  # The opt-in file the script installs. Pointed at the tracked one so a case
  # that renames or deletes it fails here rather than on a host.
  export HIVE_UPDATE_AUTOUPDATE_SRC="${ROOT}/src/deploy/quadlet/optional/hive-autoupdate.conf"
  rm -f "${STATE_DIR}/timer.log"
  unset HIVE_UPDATE_SKOPEO || true
}

dropin() { printf '%s/hive.container.d/10-image.conf' "$QUADLET_DIR"; }

# Seeds a drop-in with a given Image= and history, as an earlier run would have
# left it. History lines are given newest-first, one per argument.
seed_dropin() {
  local image="$1"; shift
  mkdir -p "$(dirname "$(dropin)")"
  {
    printf '# seeded by the test suite\n#\n'
    local h; for h in "$@"; do printf '# HIVE-PIN %s\n' "$h"; done
    printf '\n[Container]\nImage=%s\n' "$image"
  } >"$(dropin)"
}

run_update() {
  PATH="${FAKE_BIN}:${PATH}" NO_COLOR=1 "$BASH_BIN" "$UPDATE" "$@" 2>&1
}

# name, expected exit, expected-substring, args...
case_expect() {
  local name="$1" want_rc="$2" want_txt="$3"; shift 3
  local out rc why=""
  out="$(run_update "$@")"; rc=$?
  [ "$rc" != "$want_rc" ] && why="exit $rc, wanted $want_rc"
  # herestring, not a pipe: grep -q closing the pipe early would EPIPE printf
  # and, under pipefail, turn a successful match into a spurious FAIL (#5969)
  if [ -n "$want_txt" ] && ! grep -qF -- "$want_txt" <<<"$out"; then
    why="${why:+$why; }missing text: $want_txt"
  fi
  if [ -z "$why" ]; then
    PASS=$((PASS + 1)); printf 'ok   %s\n' "$name"
  else
    FAIL=$((FAIL + 1)); printf 'FAIL %s (%s)\n' "$name" "$why"
    printf '%s\n' "$out" | sed 's/^/       | /'
  fi
}

check() {
  local name="$1" cond="$2"
  if eval "$cond"; then
    PASS=$((PASS + 1)); printf 'ok   %s\n' "$name"
  else
    FAIL=$((FAIL + 1)); printf 'FAIL %s\n' "$name"
  fi
}

# Asserts that `first` appears before `second` in a call log.
ordered_in() {
  local log="$1" first="$2" second="$3" a b
  a="$(grep -nF -- "$first" "$log" | head -1 | cut -d: -f1)"
  b="$(grep -nF -- "$second" "$log" | head -1 | cut -d: -f1)"
  [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ]
}

echo "== status =="
reset_env
case_expect "no drop-in says the unit is on a floating tag" 0 "no drop-in" status
reset_env
case_expect "no drop-in explains why a floating tag cannot be rolled back to" 0 "cannot be rolled back to" status
reset_env; seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
case_expect "a pinned unit reports its digest" 0 "$DIGEST_OLD" status
reset_env; seed_dropin "${REPO}@${DIGEST_NEW}" "pending 2026-08-21T00:00:00Z ${DIGEST_NEW} ${REPO}:stable"
case_expect "a pin not yet restarted into is called out" 0 "NOT on the pinned image" status
reset_env; seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
case_expect "one healthy pin only means rollback has nowhere to go" 0 "nowhere to go" status
reset_env
run_update status >/dev/null
check "status pulls nothing and restarts nothing" \
  '! grep -q "pull" "$PODMAN_CALL_LOG" && ! grep -qE "systemctl (restart|stop|start)" "$SYSTEMCTL_CALL_LOG"'

echo
echo "== resolve: a tag must become the manifest LIST digest, never the per-arch one =="
reset_env
case_expect "a tag resolves to the registry's list digest" 0 "${REPO}@${DIGEST_NEW}" resolve "${REPO}:stable"
reset_env
out="$(run_update resolve "${REPO}:stable")"
check "resolve never returns the per-architecture digest" '! grep -q "$DIGEST_ARCH" <<<"$out"'
reset_env; export HIVE_UPDATE_SKOPEO="skopeo-not-installed"
case_expect "without skopeo it falls back to the podman digest column, still the list digest" 0 "${REPO}@${DIGEST_NEW}" resolve "${REPO}:stable"
reset_env
run_update resolve "${REPO}@${DIGEST_OLD}" >/dev/null
check "a reference that is already a digest contacts no registry" \
  '[ ! -s "$SKOPEO_CALL_LOG" ] && ! grep -q "pull" "$PODMAN_CALL_LOG"'
reset_env; export FAKE_SKOPEO_RC=1 FAKE_TAG_REF="${REPO}:nope" HIVE_UPDATE_SKOPEO=skopeo
export FAKE_PULL_FAIL_SUBSTR="nope"
case_expect "an unresolvable tag is a finding, not a silent tag pin" 78 "could not resolve" resolve "${REPO}:nope"
# image_repo carries a deliberate comment about why `${ref%:*}` would eat
# everything after `localhost` in a ported registry ref; this is the case that
# keeps that comment honest.
reset_env; export FAKE_TAG_REF="localhost:5000/hive:v1"
case_expect "resolve keeps a registry port in the repo part" 0 "localhost:5000/hive@${DIGEST_NEW}" resolve "localhost:5000/hive:v1"

echo
echo "== pin =="
reset_env
case_expect "pin writes a digest and reports it serving" 0 "updated to $DIGEST_NEW" pin "${REPO}:stable"
reset_env
run_update pin "${REPO}:stable" >/dev/null
check "the drop-in pins by digest, never by the tag it was given" \
  'grep -q "^Image=${REPO}@${DIGEST_NEW}\$" "$(dropin)" && ! grep -q "^Image=.*:stable" "$(dropin)"'
check "the tag it came from is kept as provenance in the history" \
  'grep -q "^# HIVE-PIN healthy .* ${DIGEST_NEW} ${REPO}:stable\$" "$(dropin)"'
check "pin pulls BEFORE it restarts, so the pull is not spent inside TimeoutStartSec" \
  'grep -q "podman pull" "$PODMAN_CALL_LOG" \
   && [ "$(grep -c . "$PODMAN_CALL_LOG")" -gt 0 ] \
   && awk "/podman pull/{p=NR} END{exit !(p>0)}" "$PODMAN_CALL_LOG" \
   && ordered_in "$SYSTEMCTL_CALL_LOG" "daemon-reload" "restart"'
reset_env
run_update pin "${REPO}:stable" >/dev/null
check "pin runs daemon-reload before the restart" \
  'ordered_in "$SYSTEMCTL_CALL_LOG" "daemon-reload" "restart"'
reset_env; export FAKE_PULL_FAIL_SUBSTR="$DIGEST_NEW"
case_expect "a pull that fails stops the update before anything is touched" 78 "nothing has been changed" pin "${REPO}:stable"
check "a failed pull leaves no drop-in behind" '[ ! -f "$(dropin)" ]'
check "a failed pull restarts nothing" '! grep -q "systemctl restart" "$SYSTEMCTL_CALL_LOG"'
reset_env; export FAKE_UNIT_KNOWN=no
case_expect "an uninstalled unit is a finding, not a crash" 78 "is not known to this manager" pin "${REPO}:stable"

echo
echo "== a FAILED update, which is the case the feature exists for =="
reset_env; export FAKE_RESTART_RC=1
case_expect "an image that never becomes healthy exits non-zero" 78 "did not become healthy" pin "${REPO}:stable"
reset_env; export FAKE_RESTART_RC=1
case_expect "a failed update names the rollback command" 78 "rollback" pin "${REPO}:stable"
reset_env; export FAKE_RESTART_RC=1
case_expect "a failed update says the unit will keep retrying it" 78 "keep retrying" pin "${REPO}:stable"
reset_env; export FAKE_RESTART_RC=1
run_update pin "${REPO}:stable" >/dev/null
check "the failed pin is recorded as failed, not as healthy" \
  'grep -q "^# HIVE-PIN failed .* ${DIGEST_NEW} " "$(dropin)"'
check "the drop-in still names the failed digest, so status tells the truth" \
  'grep -q "^Image=${REPO}@${DIGEST_NEW}\$" "$(dropin)"'

echo
echo "== rollback =="
reset_env
seed_dropin "${REPO}@${DIGEST_BAD}" \
  "failed  2026-08-21T10:00:00Z ${DIGEST_BAD} ${REPO}:stable" \
  "healthy 2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
case_expect "rollback from a FAILED update returns to the last healthy digest" 0 "rolled back to ${DIGEST_OLD}" rollback
reset_env
seed_dropin "${REPO}@${DIGEST_BAD}" \
  "failed  2026-08-21T10:00:00Z ${DIGEST_BAD} ${REPO}:stable" \
  "healthy 2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
run_update rollback >/dev/null
check "rollback skips the entry that just failed" \
  'grep -q "^Image=${REPO}@${DIGEST_OLD}\$" "$(dropin)"'
check "rollback stops the failing unit before starting, rather than queueing behind it" \
  'ordered_in "$SYSTEMCTL_CALL_LOG" "stop" "restart"'
check "rollback records the restored pin as healthy" \
  'grep -q "^# HIVE-PIN healthy .* ${DIGEST_OLD} " "$(dropin)"'
reset_env
seed_dropin "${REPO}@${DIGEST_BAD}" \
  "failed  2026-08-21T10:00:00Z ${DIGEST_BAD} ${REPO}:stable" \
  "failed  2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
case_expect "with no HEALTHY predecessor rollback refuses rather than guessing" 78 "nowhere to roll back to" rollback
reset_env
case_expect "rollback with no drop-in at all refuses" 78 "nowhere to roll back to" rollback
reset_env
seed_dropin "${REPO}@${DIGEST_BAD}" \
  "failed  2026-08-21T10:00:00Z ${DIGEST_BAD} ${REPO}:stable" \
  "healthy 2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
export FAKE_PULL_FAIL_SUBSTR="$DIGEST_OLD"
# shellcheck disable=SC2034 # read back inside the single-quoted check below
before="$(cat "$(dropin)")"
case_expect "a rollback target that no longer pulls refuses" 78 "nothing has been changed" rollback
check "and leaves the drop-in byte-identical" '[ "$before" = "$(cat "$(dropin)")" ]'
check "and restarts nothing" '! grep -q "systemctl restart" "$SYSTEMCTL_CALL_LOG"'
# The worst state the tool can leave a host in: the rollback target ALSO never
# becomes healthy, and Hive stays DOWN. The report must say so, and the history
# must not pretend the restored pin worked.
reset_env; export FAKE_RESTART_RC=1
seed_dropin "${REPO}@${DIGEST_BAD}" \
  "failed  2026-08-21T10:00:00Z ${DIGEST_BAD} ${REPO}:stable" \
  "healthy 2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
case_expect "a rollback target that also fails to become healthy exits 78" 78 "did not become healthy either" rollback
check "a double failure marks the restored pin failed, not healthy" \
  'grep -q "^# HIVE-PIN failed .* ${DIGEST_OLD} " "$(dropin)"'
# An interrupted pin leaves a `pending` entry on top of the history. rollback
# must skip it the same way it skips `failed`: pending was never seen healthy.
reset_env
seed_dropin "${REPO}@${DIGEST_BAD}" \
  "failed  2026-08-21T10:00:00Z ${DIGEST_BAD} ${REPO}:stable" \
  "pending 2026-08-21T09:00:00Z ${DIGEST_NEW} ${REPO}:stable" \
  "healthy 2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
case_expect "rollback skips a pending entry from an interrupted pin" 0 "rolled back to ${DIGEST_OLD}" rollback

echo
echo "== rollback restores the WHOLE deployment, gateway included (#4493) =="
# The measured hole: after a failed update, Requires= has already stopped
# hive-gateway.service, and `systemctl restart hive.service` only cycles
# dependents that are ACTIVE when the job runs -- so nothing ever started the
# gateway again, and the script said "and it is serving" over a dead :3001.
seed_failed_over_healthy() {
  seed_dropin "${REPO}@${DIGEST_BAD}" \
    "failed  2026-08-21T10:00:00Z ${DIGEST_BAD} ${REPO}:stable" \
    "healthy 2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
}
reset_env; seed_failed_over_healthy
case_expect "rollback from a failed update claims end to end, not just hive" 0 "healthy end to end" rollback
check "and it actually STARTED the gateway rather than assuming restart would" \
  'grep -q "systemctl --user start hive-gateway.service" "$SYSTEMCTL_CALL_LOG"'
check "and it probed the gateway's published port from the host" \
  'grep -q "127.0.0.1:3001/api/health" "$CURL_CALL_LOG"'
# The gateway's port belongs to the INSTALLED unit, not to a constant: a host
# that publishes elsewhere must be probed where it publishes.
reset_env; seed_failed_over_healthy
printf '[Container]\nPublishPort=8443:3001\n' >"${QUADLET_DIR}/hive-gateway.container"
run_update rollback >/dev/null
check "the probe reads the published port out of the installed gateway unit" \
  'grep -q "127.0.0.1:8443/api/health" "$CURL_CALL_LOG"'
# THE LYING SUCCESS, verbatim from the issue: hive healthy, dashboard dead.
# The exact state the old script blessed with PASS and exit 0.
reset_env; seed_failed_over_healthy
export FAKE_GATEWAY_CURL_RC=7
out="$(run_update rollback)"; rc=$?
check "a rollback whose gateway never answers exits 78, not 0" '[ "$rc" = "78" ]'
check "and never prints 'and it is serving'" '! grep -q "and it is serving" <<<"$out"'
check "and says the gateway did not answer" 'grep -q "the gateway did not answer" <<<"$out"'
check "while the restored digest is still recorded healthy -- hive itself served on it" \
  'grep -q "^# HIVE-PIN healthy .* ${DIGEST_OLD} " "$(dropin)"'
reset_env; seed_failed_over_healthy
export FAKE_GATEWAY_START_RC=1
case_expect "a gateway that will not START is a finding, not a footnote" 78 \
  "nothing an operator can reach" rollback
# A deployment installed without the gateway unit has nothing to restore; the
# script must say the end-to-end check could not run rather than fail or lie.
reset_env; seed_failed_over_healthy
export FAKE_GATEWAY_UNIT_KNOWN=no
case_expect "no gateway unit at all is a warning, not a failure" 0 \
  "no end-to-end check can run" rollback
# pin has the same two obligations: verify end to end on success, and say the
# gateway went down with hive on failure (Requires= took it down too).
reset_env
run_update pin "${REPO}:stable" >/dev/null
check "a successful pin also starts and probes the gateway" \
  'grep -q "systemctl --user start hive-gateway.service" "$SYSTEMCTL_CALL_LOG" \
   && grep -q "127.0.0.1:3001/api/health" "$CURL_CALL_LOG"'
reset_env; export FAKE_GATEWAY_CURL_RC=7
case_expect "a pin whose gateway never answers exits 78" 78 "DEPLOYMENT is not serving" pin "${REPO}:stable"
check "but the digest is still recorded healthy -- the fault is in front of hive" \
  'grep -q "^# HIVE-PIN healthy .* ${DIGEST_NEW} " "$(dropin)"'
reset_env; export FAKE_RESTART_RC=1
case_expect "a failed update says the gateway has stopped with it" 78 \
  "hive-gateway.service has stopped with it" pin "${REPO}:stable"
check "a failed update does not try to start the gateway over a broken hive" \
  '! grep -q "start hive-gateway.service" "$SYSTEMCTL_CALL_LOG"'
reset_env; export FAKE_GATEWAY_CURL_RC=7
seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
case_expect "unpin whose gateway never answers exits 78" 78 "did not answer" unpin

echo
echo "== history =="
reset_env
hist=()
for i in $(seq 1 14); do
  hist+=("healthy 2026-08-0${i}T00:00:00Z sha256:$(printf '%064d' "$i") ${REPO}:t$i")
done
seed_dropin "${REPO}@${DIGEST_OLD}" "${hist[@]}"
run_update pin "${REPO}:stable" >/dev/null
check "the history is capped rather than growing without bound" \
  '[ "$(grep -cE "^# HIVE-PIN [a-z]+ [0-9]{4}-" "$(dropin)")" -le 10 ]'
check "the newest entry survives the cap" \
  'grep -q "^# HIVE-PIN healthy .* ${DIGEST_NEW} " "$(dropin)"'

# Captured at each stage rather than piped, for the same reason as case_expect:
# `grep -qv` stops at its first non-matching line, and the EPIPE that sends
# upstream turns the pipeline false under pipefail whatever was actually found.
status_out="$(run_update status)"
# shellcheck disable=SC2034 # consumed by the single-quoted condition below,
# which check() eval's -- shellcheck cannot see through that, the same reason
# every other condition in this file reports SC2016.
pin_history_block="$(grep -A3 "Pin history" <<<"$status_out")"
check "the header prose is not parsed as a history entry" \
  'grep -qv "newest first; the top" <<<"$pin_history_block"'

echo
echo "== unpin =="
reset_env; seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
case_expect "unpin warns that the floating tag cannot be rolled back to" 0 "cannot be rolled back to" unpin
check "unpin removes the drop-in" '[ ! -f "$(dropin)" ]'
reset_env
case_expect "unpin with nothing pinned is not an error" 0 "no drop-in to remove" unpin
# unpin removes the pin BEFORE restarting, so a restart that fails leaves the
# unit on the floating tag and down. That must be an exit-78 finding, not a 0.
reset_env; export FAKE_RESTART_RC=1
seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
case_expect "unpin whose restart fails exits 78" 78 "" unpin

echo
echo "== rootful drives the system manager through sudo =="
reset_env
run_update status --rootful >/dev/null
check "rootful reads the system manager through sudo" 'grep -q "sudo systemctl" "$SUDO_CALL_LOG"'
# The write path, not just the read one: write_dropin and mark_top_outcome must
# go through `sudo install` and still land the same pinned Image=. The drop-in
# directory is pre-created because seed-less writes into a missing directory
# are the BSD-install nuance the pin cases already own; this case is about
# sudo, not about -D.
reset_env
mkdir -p "$(dirname "$(dropin)")"
run_update pin "${REPO}:stable" --rootful >/dev/null
check "rootful pin writes the drop-in through sudo install" \
  'grep -q "sudo install" "$SUDO_CALL_LOG" && grep -q "^Image=${REPO}@${DIGEST_NEW}\$" "$(dropin)"'

echo
echo "== autoupdate (#4411) =="

au_dropin() { printf '%s/hive.container.d/20-autoupdate.conf' "$QUADLET_DIR"; }

reset_env
case_expect "off by default -- #4188 requires opt-in" 0 "auto-update is OFF" autoupdate status
reset_env
check "the tracked opt-in drop-in exists and carries the policy" \
  'grep -q "^AutoUpdate=registry$" "$HIVE_UPDATE_AUTOUPDATE_SRC"'

reset_env
run_update autoupdate on >/dev/null
check "on installs 20-autoupdate.conf beside the pin drop-in" '[ -f "$(au_dropin)" ]'
check "the installed file is the tracked one, comments and all" \
  'diff -q "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)" >/dev/null'
check "on enables the timer" 'grep -q "enable --now podman-auto-update.timer" "${STATE_DIR}/timer.log"'
check "on restarts so the container is recreated with the label" \
  'grep -q "systemctl --user restart hive.service" "$SYSTEMCTL_CALL_LOG"'

reset_env
case_expect "on names the measured detection signal, not ActiveState" 0 \
  "start-job result" autoupdate on
reset_env
case_expect "on states the per-bad-update cost" 0 "one full TimeoutStartSec" autoupdate on
reset_env
case_expect "on states that a bad tag repeats on every firing" 0 "REPEATS on every timer firing" autoupdate on

# THE PIN CONFLICT. Measured: with a digest in Image=, auto-update reports
# UPDATED=false and does nothing, so a pinned host with the timer on looks
# healthy and never updates. Refusing is the only honest outcome.
reset_env; seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
case_expect "REFUSES to arm auto-update over a digest pin" 78 "would do nothing" autoupdate on
reset_env; seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
case_expect "the refusal names both ways out" 78 "unpin" autoupdate on
reset_env; seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
run_update autoupdate on >/dev/null
check "the refusal changes nothing on disk" '[ ! -f "$(au_dropin)" ]'
check "the refusal touches no timer" '[ ! -s "${STATE_DIR}/timer.log" ]'

# Both files present is not something `on` can produce, but an operator can
# reach it by pinning after arming -- which is exactly what a manual rollback
# does. It must be visible without being asked about.
reset_env; seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
case_expect "plain status flags pin+autoupdate without being asked" 0 "nothing to poll" status
reset_env; seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
case_expect "autoupdate status says it reads as 'up to date'" 0 "already up to date" autoupdate status

reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
run_update autoupdate off >/dev/null
check "off removes the drop-in" '[ ! -f "$(au_dropin)" ]'
check "off disables the timer" 'grep -q "disable --now podman-auto-update.timer" "${STATE_DIR}/timer.log"'
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
run_update autoupdate off >/dev/null
check "off leaves the image pin alone" '[ -f "$(dropin)" ]'
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T00:00:00Z ${DIGEST_OLD} ${REPO}:stable"
run_update unpin >/dev/null
check "unpin leaves auto-update alone (separate files, separate decisions)" '[ -f "$(au_dropin)" ]'

# A host with no podman systemd units must still get the drop-in, with an
# honest note -- the drop-in is what makes the unit eligible; the timer is only
# one way to fire it.
reset_env
FAKE_TIMER_RC=1 run_update autoupdate on >/dev/null
check "a missing podman-auto-update.timer still installs the drop-in" '[ -f "$(au_dropin)" ]'
reset_env
FAKE_TIMER_RC=1 case_expect "and says how to fire it without the timer" 0 \
  "podman auto-update --rollback=true" autoupdate on

reset_env
case_expect "autoupdate rejects a bad action" 64 "autoupdate takes on, off, or status" autoupdate sideways
reset_env
run_update autoupdate status >/dev/null
check "autoupdate status restarts nothing" '! grep -q "restart" "$SYSTEMCTL_CALL_LOG"'
check "autoupdate status pulls nothing" '! grep -q "^podman pull" "$PODMAN_CALL_LOG"'

reset_env
FAKE_AUTOUPDATE_LABEL=registry FAKE_TIMER_STATE=enabled \
  case_expect "status reports the label the RUNNING container carries" 0 "registry" autoupdate status

echo
echo "== upgrade: the tracking-aware entry point (#10344 gap 3) =="

# With tracking OFF, `upgrade` must be indistinguishable from `pin`: same
# drop-in, same restart, same report.
reset_env
case_expect "tracking OFF: upgrade behaves exactly like pin" 0 "updated to $DIGEST_NEW" upgrade "${REPO}:stable"
reset_env
run_update upgrade "${REPO}:stable" >/dev/null
check "tracking OFF: upgrade writes the same digest drop-in pin would" \
  'grep -q "^Image=${REPO}@${DIGEST_NEW}\$" "$(dropin)"'

# With tracking ON and the SAME tag the unit already names, `upgrade` must run
# podman auto-update instead -- and must NOT write a pin, which is the one
# thing that would shadow the timer.
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
case_expect "tracking ON + tracked tag: upgrade runs podman auto-update" 0 \
  "registry-tracked upgrade completed" upgrade "${REPO}:stable"
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
run_update upgrade "${REPO}:stable" >/dev/null
check "tracking ON + tracked tag: upgrade actually calls podman auto-update" \
  'grep -q "podman auto-update --rollback=true" "$PODMAN_CALL_LOG"'
check "tracking ON + tracked tag: upgrade writes NO digest pin" '[ ! -f "$(dropin)" ]'
check "tracking ON + tracked tag: the timer drop-in is untouched" '[ -f "$(au_dropin)" ]'

# A ref that is not the tracked tag -- a digest, or a different tag -- cannot
# be served by auto-update (it polls one tag) and must be REFUSED, not
# silently pinned over the top of a tracked host.
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
case_expect "tracking ON + a digest ref: upgrade refuses rather than pinning silently" 78 \
  "refusing to pin" upgrade "${REPO}@${DIGEST_NEW}"
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
case_expect "the refusal names the override" 78 "--force-pin" upgrade "${REPO}@${DIGEST_NEW}"
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
run_update upgrade "${REPO}@${DIGEST_NEW}" >/dev/null
check "the refusal changes nothing -- no pin, no podman auto-update call" \
  '[ ! -f "$(dropin)" ] && ! grep -q "auto-update" "$PODMAN_CALL_LOG"'

# `--force-pin` is the explicit override: it accepts the trade-off and pins
# anyway, leaving the timer's drop-in in place but with nothing left to poll.
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
case_expect "--force-pin pins over tracking, as asked" 0 "updated to $DIGEST_NEW" \
  upgrade "${REPO}@${DIGEST_NEW}" --force-pin
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
run_update upgrade "${REPO}@${DIGEST_NEW}" --force-pin >/dev/null
check "--force-pin writes the digest pin" 'grep -q "^Image=${REPO}@${DIGEST_NEW}\$" "$(dropin)"'

# podman's own rollback signal (the UPDATED column reading "rolled back", per
# src/docs/podman-auto-update.md) must surface as a FAILED upgrade here too,
# not a silent success.
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
export FAKE_AUTO_UPDATE_UPDATED="rolled back"
case_expect "podman rolling the image back is reported as a failed upgrade" 78 \
  "rolled back" upgrade "${REPO}:stable"
reset_env
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
export FAKE_GATEWAY_CURL_RC=7
case_expect "a registry-tracked upgrade whose gateway never answers exits 78" 78 \
  "DEPLOYMENT is not serving" upgrade "${REPO}:stable"

echo
echo "== reconcile: the files this host RUNS FROM, not the image (#6078) =="

# Puts the host in the state a fresh install leaves it in: every repo-owned
# file copied out of the checkout. Cases then age exactly one file, so a
# failure names the file that stopped being reconciled rather than reporting
# that "something" drifted.
seed_managed_host() {
  install -Dm644 "${ROOT}/src/deploy/nginx.conf" "${CONF_DIR}/nginx.conf"
  local u
  for u in hive.network hive-data.volume hive.container hive-gateway.container; do
    install -Dm644 "${ROOT}/src/deploy/quadlet/${u}" "${QUADLET_DIR}/${u}"
  done
  for u in hive-boot.target hive-boot-gate.service; do
    install -Dm644 "${ROOT}/src/deploy/systemd/${u}" "${BOOT_UNIT_DIR}/${u}"
  done
  if [ -f "${ROOT}/src/deploy/systemd/hive-upgrade.path" ]; then
    for u in hive-upgrade.path hive-upgrade.service; do
      install -Dm644 "${ROOT}/src/deploy/systemd/${u}" "${BOOT_UNIT_DIR}/${u}"
    done
    for u in hive-upgrade-request.sh hive-podman-update.sh; do
      install -Dm755 "${ROOT}/bin/${u}" "${HIVE_UPDATE_BIN_DIR}/${u}"
    done
  fi
}

# The operator files reconcile must never write. Seeded with contents no
# template contains, so "was it preserved" is a content check rather than a
# timestamp one.
seed_operator_files() {
  printf 'dashboard:\n  port: 3002\n# an operator edit\n' >"${CONF_DIR}/hive.yaml"
  printf 'HIVE_DASHBOARD_TOKEN=deadbeefcafe\n' >"${CONF_DIR}/hive.env"
  mkdir -p "${CONF_DIR}/secrets"
  printf 'private-key-material\n' >"${CONF_DIR}/secrets/id_ed25519"
}

reset_env; seed_managed_host
case_expect "a host that matches the checkout reconciles clean" 0 \
  "every repo-owned file on this host matches the checkout" reconcile
reset_env; seed_managed_host
case_expect "check is the default action" 0 "Managed files" reconcile check

# THE REPORTED BUG. An install from 2026-08-22 keeps serving that day's
# nginx.conf while the image rolls forward, so the WebSocket fix in #5200 was
# merged, released, reported present in served_sha, and still dark on the host.
reset_env; seed_managed_host
printf 'user nginx;\n# the 2026-08-22 gateway config\n' >"${CONF_DIR}/nginx.conf"
case_expect "a stale gateway config is reported as stale" 78 \
  "STALE   gateway config" reconcile check
reset_env; seed_managed_host
printf 'user nginx;\n# the 2026-08-22 gateway config\n' >"${CONF_DIR}/nginx.conf"
case_expect "and check exits non-zero so a monitor can read it" 78 \
  "this host is running files older than the checkout" reconcile check

# check must be READ-ONLY. A "reporting" command that quietly fixed things
# would make the drift invisible again, one level up.
reset_env; seed_managed_host
printf 'stale\n' >"${CONF_DIR}/nginx.conf"
run_update reconcile check >/dev/null
check "check writes nothing" '[ "$(cat "${CONF_DIR}/nginx.conf")" = "stale" ]'
check "check restarts nothing" '! grep -qE "systemctl (restart|stop|start)" "$SYSTEMCTL_CALL_LOG"'

reset_env; seed_managed_host
printf 'stale\n' >"${CONF_DIR}/nginx.conf"
case_expect "apply rewrites the stale gateway config" 0 \
  "wrote   gateway config" reconcile apply
check "apply put the checkout's gateway config on the host" \
  'cmp -s "${ROOT}/src/deploy/nginx.conf" "${CONF_DIR}/nginx.conf"'
check "apply restarted the gateway onto it" \
  'grep -qF "restart hive-gateway.service" "$SYSTEMCTL_CALL_LOG"'

# The second instance from the issue thread, and the more dangerous one: a
# stale Image= breaks NOTHING observable. podman auto-update polls the old
# registry path, finds it unchanged, prints UPDATED=false and exits 0 -- which
# is byte-identical to a host that is genuinely current.
stale_image_unit() {
  sed 's|ghcr.io/hivecommons/hive:stable|ghcr.io/kubestellar/hive:stable|' \
    "${ROOT}/src/deploy/quadlet/hive.container" >"${QUADLET_DIR}/hive.container"
}

reset_env; seed_managed_host; stale_image_unit
case_expect "a hive.container pointing at the moved registry org is reported" 78 \
  "STALE   quadlet unit" reconcile check

reset_env; seed_managed_host; stale_image_unit
run_update reconcile apply >/dev/null
check "apply puts the current image reference on the host" \
  'grep -qF "Image=ghcr.io/hivecommons/hive:stable" "${QUADLET_DIR}/hive.container"'
check "a unit rewrite is followed by daemon-reload" \
  'grep -qF "daemon-reload" "$SYSTEMCTL_CALL_LOG"'

reset_env; seed_managed_host; stale_image_unit
case_expect "and apply says the running container has NOT moved yet" 0 \
  "the running container still uses the reference it was created with" reconcile apply

reset_env; seed_managed_host
rm -f "${BOOT_UNIT_DIR}/hive-boot-gate.service"
case_expect "a missing boot unit is reported, not silently ignored" 78 \
  "missing boot unit" reconcile check

# A host whose gateway unit is not installed on this manager: the file still
# belongs on disk, so writing it is right and failing the run is not. This is
# the same judgement ensure_gateway_serving already makes.
reset_env; seed_managed_host
printf 'stale\n' >"${CONF_DIR}/nginx.conf"
FAKE_GATEWAY_UNIT_KNOWN=no \
  case_expect "apply still places the config when the gateway unit is unknown" 0 \
  "nothing was restarted" reconcile apply
check "and the file is on disk even though nothing was restarted" \
  'cmp -s "${ROOT}/src/deploy/nginx.conf" "${CONF_DIR}/nginx.conf"'

# The reason this command exists instead of `setup --force`: that path re-copies
# hive.yaml and hive.env too, and regenerating hive.env takes the dashboard
# token with it. If reconcile ever grows the same reach, these three fail.
reset_env; seed_managed_host; seed_operator_files
printf 'stale\n' >"${CONF_DIR}/nginx.conf"
run_update reconcile apply >/dev/null
check "apply preserves an operator's hive.yaml" \
  'grep -qF "an operator edit" "${CONF_DIR}/hive.yaml"'
check "apply preserves the generated dashboard token" \
  'grep -qF "HIVE_DASHBOARD_TOKEN=deadbeefcafe" "${CONF_DIR}/hive.env"'
check "apply preserves key material under secrets/" \
  'grep -qF "private-key-material" "${CONF_DIR}/secrets/id_ed25519"'
reset_env; seed_managed_host; seed_operator_files
case_expect "and it names what it will not touch before writing" 0 \
  "these hold operator edits" reconcile check

# A host with no checkout must say it did not compare. Reporting "matches"
# there would be the same lie as the served_sha that hid #6078 for two weeks.
reset_env; export HIVE_UPDATE_SRC_ROOT="${TEST_TMP}/not-a-checkout"
case_expect "reconcile refuses without a checkout" 78 \
  "there is nothing to compare the host against" reconcile check
reset_env; export HIVE_UPDATE_SRC_ROOT="${TEST_TMP}/not-a-checkout"
case_expect "and it says how to get one" 78 "git clone" reconcile check

reset_env
case_expect "reconcile rejects a bad action" 64 "reconcile takes check or apply" reconcile sideways

echo
echo "== existing-install upgrade bridge migration (#10419) =="

# A complete bridge checkout fixture keeps these tests independent of whether
# #10416 has merged yet. No fixture unit is ever loaded by a real manager.
seed_bridge_checkout() {
  export HIVE_UPDATE_SRC_ROOT="${TEST_TMP}/bridge-checkout"
  rm -rf "$HIVE_UPDATE_SRC_ROOT"
  mkdir -p "$HIVE_UPDATE_SRC_ROOT/src/deploy" "$HIVE_UPDATE_SRC_ROOT/bin"
  cp -R "$ROOT/src/deploy/quadlet" "$ROOT/src/deploy/systemd" "$HIVE_UPDATE_SRC_ROOT/src/deploy/"
  cp "$ROOT/src/deploy/nginx.conf" "$HIVE_UPDATE_SRC_ROOT/src/deploy/"
  cp "$UPDATE" "$HIVE_UPDATE_SRC_ROOT/bin/hive-podman-update.sh"
  printf '#!/bin/sh\nexit 0\n' >"$HIVE_UPDATE_SRC_ROOT/bin/hive-upgrade-request.sh"
  chmod +x "$HIVE_UPDATE_SRC_ROOT/bin/hive-upgrade-request.sh"
  printf '[Path]\nPathExistsGlob=%%E/hive/upgrade-requests/*.request\n' >"$HIVE_UPDATE_SRC_ROOT/src/deploy/systemd/hive-upgrade.path"
  printf '[Service]\nType=oneshot\n' >"$HIVE_UPDATE_SRC_ROOT/src/deploy/systemd/hive-upgrade.service"
  # Strip any real mount before adding exactly one fixture mount.
  sed -i '\|^Volume=%E/hive/upgrade-requests:|d' "$HIVE_UPDATE_SRC_ROOT/src/deploy/quadlet/hive.container"
  printf 'Volume=%%E/hive/upgrade-requests:/run/hive/upgrade-requests:rw,Z\n' >>"$HIVE_UPDATE_SRC_ROOT/src/deploy/quadlet/hive.container"
}

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
printf '# keep this comment\nUNRELATED=value with spaces\nHIVE_DEPLOYMENT_RUNTIME=unknown\n HIVE_DEPLOYMENT_RUNTIME=compose\nHIVE_DEPLOYMENT_PODMAN_MODE=rootful\nHIVE_DEPLOYMENT_UPGRADE_REQUEST_DIR=/wrong\n' >>"$CONF_DIR/hive.env"
grep -vE '^[[:space:]]*HIVE_(DEPLOYMENT_|SELF_IMAGE)' "$CONF_DIR/hive.env" >"$TEST_TMP/unrelated.env"
cp "$CONF_DIR/hive.yaml" "$TEST_TMP/operator.yaml"
cp "$CONF_DIR/secrets/id_ed25519" "$TEST_TMP/operator.key"
case_expect "one command migrates a pre-bridge rootless host" 0 "migration complete" reconcile migrate
check "runtime is repaired without duplicate conflicting lines" \
  '[ "$(grep -c HIVE_DEPLOYMENT_RUNTIME= "$CONF_DIR/hive.env")" = 1 ] && grep -qx HIVE_DEPLOYMENT_RUNTIME=podman-quadlet "$CONF_DIR/hive.env"'
check "rootless mode and container-side request directory are repaired" \
  'grep -qx HIVE_DEPLOYMENT_PODMAN_MODE=rootless "$CONF_DIR/hive.env" && grep -qx HIVE_DEPLOYMENT_UPGRADE_REQUEST_DIR=/run/hive/upgrade-requests "$CONF_DIR/hive.env"'
grep -vE '^[[:space:]]*HIVE_(DEPLOYMENT_|SELF_IMAGE)' "$CONF_DIR/hive.env" >"$TEST_TMP/unrelated.after"
check "non-Hive env lines and token are byte-preserved" 'cmp -s "$TEST_TMP/unrelated.env" "$TEST_TMP/unrelated.after"'
check "yaml and secrets are untouched" 'cmp -s "$TEST_TMP/operator.yaml" "$CONF_DIR/hive.yaml" && cmp -s "$TEST_TMP/operator.key" "$CONF_DIR/secrets/id_ed25519"'
check "request directory is private and mapped in the Podman namespace" \
  '[ "$(stat -c %a "$CONF_DIR/upgrade-requests")" = 770 ] && grep -q "podman unshare chown 0:1002" "$PODMAN_CALL_LOG"'
check "both host helpers are installed executable" \
  '[ -x "$HIVE_UPDATE_BIN_DIR/hive-upgrade-request.sh" ] && [ -x "$HIVE_UPDATE_BIN_DIR/hive-podman-update.sh" ]'
check "only the path is enabled and Hive is recreated" \
  'grep -q "enable --now hive-upgrade.path" "$SYSTEMCTL_CALL_LOG" && ! grep -q "enable.*hive-upgrade.service" "$SYSTEMCTL_CALL_LOG" && grep -q "restart hive.service" "$SYSTEMCTL_CALL_LOG"'
find "$CONF_DIR" "$QUADLET_DIR" "$BOOT_UNIT_DIR" "$HIVE_UPDATE_BIN_DIR" -type f -printf '%p %T@\n' | sort >"$TEST_TMP/before.times"
: >"$SYSTEMCTL_CALL_LOG"; : >"$PODMAN_CALL_LOG"
case_expect "second migration is already current and exits zero" 0 "already current" reconcile migrate
find "$CONF_DIR" "$QUADLET_DIR" "$BOOT_UNIT_DIR" "$HIVE_UPDATE_BIN_DIR" -type f -printf '%p %T@\n' | sort >"$TEST_TMP/after.times"
check "second migration writes no files" 'cmp -s "$TEST_TMP/before.times" "$TEST_TMP/after.times"'
check "second migration reloads/restarts/enables nothing" \
  '! grep -qE "(restart|daemon-reload|enable --now)" "$SYSTEMCTL_CALL_LOG" && ! grep -q chown "$PODMAN_CALL_LOG"'

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
export HIVE_SETUP_LAUNCH_GID="$(id -g)"
case_expect "rootful migration succeeds through sudo" 0 "migration complete" reconcile migrate --rootful
check "rootful metadata and ownership match the system manager" \
  'grep -qx HIVE_DEPLOYMENT_PODMAN_MODE=rootful "$CONF_DIR/hive.env" && [ "$(stat -c %g "$CONF_DIR/upgrade-requests")" = "$HIVE_SETUP_LAUNCH_GID" ] && grep -q "sudo systemctl restart hive.service" "$SUDO_CALL_LOG"'
case_expect "rootful migration is idempotent too" 0 "already current" reconcile migrate --rootful

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
export FAKE_RESTART_RC=1
case_expect "failed recreation fails migration" 78 "" reconcile migrate
export FAKE_RESTART_RC=0
case_expect "retry recreates even when files already match" 0 "migration complete" reconcile migrate
check "successful retry clears pending migration" '[ ! -e "$CONF_DIR/.upgrade-bridge-migration-pending" ]'

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
rm "$HIVE_UPDATE_SRC_ROOT/src/deploy/systemd/hive-upgrade.path"
cp "$CONF_DIR/hive.env" "$TEST_TMP/preflight.env"
case_expect "incomplete bridge checkout fails before modifying the install" 78 "migration needs the host bridge" reconcile migrate
check "failed bridge preflight preserves env and creates no request directory" \
  'cmp -s "$TEST_TMP/preflight.env" "$CONF_DIR/hive.env" && [ ! -e "$CONF_DIR/upgrade-requests" ]'

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
export FAKE_TIMER_RC=1
case_expect "path activation failure is not reported as success" 78 "" reconcile migrate
check "path activation failure keeps a retry marker" '[ -f "$CONF_DIR/.upgrade-bridge-migration-pending" ]'
export FAKE_TIMER_RC=0
case_expect "path activation failure can be retried" 0 "migration complete" reconcile migrate

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
secrets_mode="$(stat -c %a "$CONF_DIR/secrets")"
ln -s "$CONF_DIR/secrets" "$CONF_DIR/upgrade-requests"
case_expect "symlinked request directories are rejected" 78 "refuses symlinked" reconcile migrate
check "symlink rejection never changes secrets permissions" '[ "$(stat -c %a "$CONF_DIR/secrets")" = "$secrets_mode" ]'

reset_env; seed_managed_host; seed_bridge_checkout
case_expect "migration refuses an absent operator env rather than provisioning" 78 "needs an existing" reconcile migrate
check "absent env remains absent" '[ ! -e "$CONF_DIR/hive.env" ]'

echo
echo "== migrate records self-image env and preflights the user bus (#11296) =="

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
mkdir -p "$(dirname "$(au_dropin)")"; cp "$HIVE_UPDATE_AUTOUPDATE_SRC" "$(au_dropin)"
printf 'Image=%s:edge\n' "$REPO" >"$QUADLET_DIR/hive.container.d/10-image.conf"
case_expect "migrating a registry-tracked unit succeeds" 0 "migration complete" reconcile migrate
check "migrate records the effective image and registry tracking" \
  'grep -qx "HIVE_SELF_IMAGE=${REPO}:edge" "$CONF_DIR/hive.env" && grep -qx HIVE_SELF_IMAGE_TRACKING=registry "$CONF_DIR/hive.env"'

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
mkdir -p "$QUADLET_DIR/hive.container.d"; printf 'Image=%s@%s\n' "$REPO" "$DIGEST_OLD" >"$QUADLET_DIR/hive.container.d/10-image.conf"
case_expect "migrating a digest-pinned unit succeeds" 0 "migration complete" reconcile migrate
check "migrate leaves the self-image env to the pin path for a digest pin" \
  '! grep -q "^HIVE_SELF_IMAGE" "$CONF_DIR/hive.env"'

reset_env; seed_managed_host; seed_operator_files; seed_bridge_checkout
export FAKE_USER_BUS_RC=1
cp "$CONF_DIR/hive.env" "$TEST_TMP/nobus.env"
case_expect "rootless migrate without a user bus fails with a hint" 78 "XDG_RUNTIME_DIR" reconcile migrate
check "a missing user bus is caught before any managed file is written" \
  'cmp -s "$TEST_TMP/nobus.env" "$CONF_DIR/hive.env" && [ ! -e "$CONF_DIR/upgrade-requests" ] && [ ! -e "$CONF_DIR/.upgrade-bridge-migration-pending" ] && ! grep -q daemon-reload "$SYSTEMCTL_CALL_LOG"'
export FAKE_USER_BUS_RC=0

echo
echo "== drift is visible without being asked for (#6078) =="

# The half of the issue that survives whatever fix lands: `podman auto-update`
# is a timer calling podman, so no script can hook it. status is where an
# operator or a monitor finds out the host stopped moving.
reset_env; seed_managed_host
printf 'stale\n' >"${CONF_DIR}/nginx.conf"
case_expect "status flags a stale managed file without being asked" 0 \
  "STALE   gateway config" status
reset_env; seed_managed_host
printf 'stale\n' >"${CONF_DIR}/nginx.conf"
case_expect "status points at the command that fixes it" 0 \
  "reconcile apply" status
reset_env; seed_managed_host
case_expect "a current host says so explicitly" 0 \
  "every repo-owned file on this host matches" status

# "not checked" and "up to date" must not print the same. This is the exact
# confusion the issue is about, so status refuses to imply the second.
reset_env; export HIVE_UPDATE_SRC_ROOT="${TEST_TMP}/not-a-checkout"
case_expect "status distinguishes 'not checked' from 'up to date'" 0 \
  "this is not 'up to date': it is 'not checked'" status

reset_env; seed_managed_host
printf 'stale\n' >"${CONF_DIR}/nginx.conf"
run_update status >/dev/null
check "status still writes nothing while reporting drift" \
  '[ "$(cat "${CONF_DIR}/nginx.conf")" = "stale" ]'

echo
echo "== pin carries the gateway config with the image (#6078) =="

# The issue's second preference, applied to the one path a script can reach:
# an explicit update must not leave the gateway on the config it was installed
# with. The image and the config ship in the same commit; they must land
# together.
reset_env; seed_managed_host
printf 'user nginx;\n# the config this host was installed with\n' >"${CONF_DIR}/nginx.conf"
case_expect "pin refreshes a stale gateway config" 0 \
  "refreshed the gateway config" pin "${REPO}:stable"
check "pin left the checkout's gateway config on the host" \
  'cmp -s "${ROOT}/src/deploy/nginx.conf" "${CONF_DIR}/nginx.conf"'

# The discriminating half: an in-sync host must not be rewritten or have its
# gateway bounced for nothing.
reset_env; seed_managed_host
out="$(run_update pin "${REPO}:stable")"
check "pin says nothing about the gateway config when it already matches" \
  '! grep -qF "refreshed the gateway config" <<<"$out"'

echo
echo "== the refreshed gateway config can be taken back =="

# `rollback` moves the image. It did not move the config, so a config that
# broke the deployment survived the rollback sent to undo it, and the config
# it replaced existed nowhere on the host.
reset_env; seed_managed_host
# An earlier healthy pin, so rollback has somewhere to go -- the whole point is
# the pairing between the image it returns to and the config that shipped with it.
seed_dropin "${REPO}@${DIGEST_OLD}" "healthy 2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
printf 'user nginx;\n# the config this host was installed with\n' >"${CONF_DIR}/nginx.conf"
run_update pin "${REPO}:stable" >/dev/null
check "pin keeps the config it replaced" \
  '[ -f "${CONF_DIR}/nginx.conf.prev" ]'
check "and what it kept is the config that was there before" \
  'grep -qF "the config this host was installed with" "${CONF_DIR}/nginx.conf.prev"'

out="$(run_update rollback)"
check "rollback puts the saved gateway config back" \
  'cmp -s <(printf "user nginx;\n# the config this host was installed with\n") "${CONF_DIR}/nginx.conf"'
check "and says so" \
  'grep -qF "restored the gateway config" <<<"$out"'
# Consumed, not kept: it describes one step back, and after that step it would
# describe a state no longer adjacent to the host.
check "and does not leave the backup behind to be restored twice" \
  '[ ! -f "${CONF_DIR}/nginx.conf.prev" ]'

# A host no pin ever touched has nothing to restore, and that is not a fault.
reset_env; seed_managed_host
seed_dropin "${REPO}@${DIGEST_BAD}" \
  "failed  2026-08-21T10:00:00Z ${DIGEST_BAD} ${REPO}:stable" \
  "healthy 2026-08-20T10:00:00Z ${DIGEST_OLD} ${REPO}:b35e9cc"
out="$(run_update rollback)"
check "rollback with no saved config says so rather than failing" \
  'grep -qF "no saved gateway config to restore" <<<"$out"'

# The branch where the refreshed config is a live suspect: Hive healthy, the
# thing in front of it not. The operator is deciding what to try here, so the
# revert has to be on screen rather than discovered after rollback fails to
# undo it.
reset_env; seed_managed_host; export FAKE_GATEWAY_CURL_RC=7
printf 'user nginx;\n# the config this host was installed with\n' >"${CONF_DIR}/nginx.conf"
out="$(run_update pin "${REPO}:stable")"
check "a pin that leaves the deployment not serving names the config it changed" \
  'grep -qF "rollback does not undo that" <<<"$out"'
check "and prints the command that puts it back" \
  'grep -qF "nginx.conf.prev ${CONF_DIR}/nginx.conf" <<<"$out"'
unset FAKE_GATEWAY_CURL_RC

# Unit files are reported, never rewritten by pin: a unit change needs a
# container recreate to mean anything, and rewriting hive.container under an
# active pin edits the file the pin exists to leave alone.
reset_env; seed_managed_host; stale_image_unit
case_expect "pin reports stale unit files rather than rewriting them" 0 \
  "were NOT rewritten" pin "${REPO}:stable"
check "pin left the stale unit exactly as it found it" \
  'grep -qF "Image=ghcr.io/kubestellar/hive:stable" "${QUADLET_DIR}/hive.container"'

# Operator state is not pin's to touch either.
reset_env; seed_managed_host; seed_operator_files
printf 'stale\n' >"${CONF_DIR}/nginx.conf"
run_update pin "${REPO}:stable" >/dev/null
check "pin preserves the dashboard token while refreshing the gateway" \
  'grep -qF "HIVE_DASHBOARD_TOKEN=deadbeefcafe" "${CONF_DIR}/hive.env"'

# A host with no checkout must still be able to pin. The refresh is a bonus on
# that path, not a precondition for updating an image.
reset_env; export HIVE_UPDATE_SRC_ROOT="${TEST_TMP}/not-a-checkout"
case_expect "pin still works when run from outside a checkout" 0 \
  "serving end to end" pin "${REPO}:stable"

echo
echo "== the two scripts' file lists cannot drift apart (#6078) =="

# bin/hive-podman-setup.sh decides what an install PUTS on the host;
# bin/hive-podman-update.sh decides what reconcile KEEPS current. A unit added
# to the first and forgotten in the second is installed once and then frozen
# forever -- which is #6078 again, for a file that does not exist yet. Compared
# here rather than trusted to review.
array_literal() {
  sed -n 's/^'"$2"'=(\(.*\))$/\1/p' "$1" | head -n1
}
setup_units() { array_literal "${ROOT}/bin/hive-podman-setup.sh" "$1"; }
update_units() { array_literal "$UPDATE" "$1"; }

check "setup's UNITS list was found at all" '[ -n "$(setup_units UNITS)" ]'
check "update's MANAGED_UNITS list was found at all" '[ -n "$(update_units MANAGED_UNITS)" ]'
check "reconcile covers exactly the quadlet units setup installs" \
  '[ "$(setup_units UNITS)" = "$(update_units MANAGED_UNITS)" ]'
check "setup's BOOT_UNITS list was found at all" '[ -n "$(setup_units BOOT_UNITS)" ]'
check "reconcile covers exactly the boot units setup installs" \
  '[ "$(setup_units BOOT_UNITS)" = "$(update_units MANAGED_BOOT_UNITS)" ]'

# The gateway config is the file the issue was filed about, so it must be in
# the managed set; the operator files must never appear there.
reset_env; seed_managed_host
out="$(run_update reconcile check)"
check "nginx.conf is one of the files reconcile manages" \
  'grep -qF "match   gateway config" <<<"$out"'
check "hive.yaml is never listed as a managed file" \
  '! grep -qE "(match|STALE|missing) +[a-z ]*: .*hive[.]yaml" <<<"$out"'
check "hive.env is never listed as a managed file" \
  '! grep -qE "(match|STALE|missing) +[a-z ]*: .*hive[.]env" <<<"$out"'

echo "== upgrade-request archive never follows a container-planted symlink =="

# bin/hive-upgrade-request.sh drains a directory the Hive CONTAINER writes
# into, as the HOST user (root on a rootful install). Everything in that
# directory is untrusted — including symlinks. These cases plant the links a
# container could and assert the drain refuses to write through any of them.
REQUEST_SCRIPT="${ROOT}/bin/hive-upgrade-request.sh"
run_request() {
  NO_COLOR=1 HIVE_UPGRADE_REQUEST_DIR="$REQ_DIR" HIVE_PODMAN_UPDATE_SCRIPT="$FAKE_UPDATE" \
    "$BASH_BIN" "$REQUEST_SCRIPT" "$@" 2>&1
}
request_expect() {
  local name="$1" want_rc="$2" want_txt="$3"; shift 3
  local out rc why=""
  out="$(run_request "$@")"; rc=$?
  [ "$rc" != "$want_rc" ] && why="exit $rc, wanted $want_rc"
  if [ -n "$want_txt" ] && ! grep -qF -- "$want_txt" <<<"$out"; then
    why="${why:+$why; }missing text: $want_txt"
  fi
  if [ -z "$why" ]; then
    PASS=$((PASS + 1)); printf 'ok   %s\n' "$name"
  else
    FAIL=$((FAIL + 1)); printf 'FAIL %s (%s)\n' "$name" "$why"
    printf '%s\n' "$out" | sed 's/^/       | /'
  fi
}
reset_request() {
  export REQ_DIR="${TEST_TMP}/upgrade-requests"
  export FAKE_UPDATE="${TEST_TMP}/fake-update.sh"
  export VICTIM="${TEST_TMP}/host-victim"
  export HOST_DIR="${TEST_TMP}/host-dir"
  rm -rf "$REQ_DIR" "$VICTIM" "$HOST_DIR"; mkdir -p "$REQ_DIR" "$HOST_DIR"
  printf 'host file\n' >"$VICTIM"
  printf '#!/bin/sh\nexit %s\n' "${1:-0}" >"$FAKE_UPDATE"; chmod +x "$FAKE_UPDATE"
}

# Pin the archive timestamp for this case so the test does not race the drain
# against the wall clock. Other date calls (including request-age checks) use
# the real date command.
REQUEST_STAMP="20260101T000000Z"
STAMP_BIN="${TEST_TMP}/request-stamp-bin"
REAL_DATE="$(command -v date)"
mkdir -p "$STAMP_BIN"
cat >"${STAMP_BIN}/date" <<'EOF'
#!/bin/sh
if [ "$#" -eq 2 ] && [ "$1" = "-u" ] && [ "$2" = "+%Y%m%dT%H%M%SZ" ]; then
  printf '%s\n' "20260101T000000Z"
else
  exec "$REAL_DATE" "$@"
fi
EOF
chmod +x "${STAMP_BIN}/date"

# A pre-planted `<stamp>-<name>.result` symlink must match the archive stamp,
# regardless of how long the drain takes.
reset_request 1
mkdir -p "$REQ_DIR/failed"
ln -s "$VICTIM" "$REQ_DIR/failed/${REQUEST_STAMP}-evil.json.result"
printf '{"target_ref":"not-an-allowed-ref"}\n' >"$REQ_DIR/evil.json"
REAL_DATE="$REAL_DATE" PATH="${STAMP_BIN}:${PATH}" \
  request_expect "a planted .result symlink is not written through" 78 "something already occupied" apply --rootless
check "the host file behind the planted .result link is untouched" '[ "$(cat "$VICTIM")" = "host file" ]'
check "the rejected request is still removed from the watched directory" '[ -z "$(find "$REQ_DIR" -maxdepth 1 -name "*.json")" ]'

# done/ or failed/ replaced by a symlink to a host directory: the archived
# request file carries container-authored bytes and must not land there.
reset_request 1
ln -s "$HOST_DIR" "$REQ_DIR/failed"
printf '{"target_ref":"not-an-allowed-ref"}\n' >"$REQ_DIR/payload.json"
request_expect "a symlinked failed/ archive is refused" 78 "not a real directory" apply --rootless
check "nothing is written into the directory the link points at" '[ -z "$(ls -A "$HOST_DIR")" ]'
check "the request is deleted rather than left to replay" '[ ! -e "$REQ_DIR/payload.json" ]'

reset_request 0
ln -s "$HOST_DIR" "$REQ_DIR/done"
printf '{"target_ref":"%s:abc"}\n' "$REPO" >"$REQ_DIR/payload.json"
request_expect "a symlinked done/ archive is refused after a successful upgrade" 0 "not a real directory" apply --rootless
check "a successful upgrade still writes nothing through the done/ link" '[ -z "$(ls -A "$HOST_DIR")" ]'

# The request directory itself as a symlink: refuse the whole drain, and never
# call the update script.
reset_request 0
rm -rf "$REQ_DIR"; ln -s "$HOST_DIR" "$REQ_DIR"
printf '{"target_ref":"%s:abc"}\n' "$REPO" >"$HOST_DIR/payload.json"
printf '#!/bin/sh\ntouch "%s/update-ran"\nexit 0\n' "$TEST_TMP" >"$FAKE_UPDATE"
request_expect "a symlinked request directory is refused" 78 "request directory is a symlink" apply --rootless
check "no upgrade runs from a symlinked request directory" '[ ! -e "$TEST_TMP/update-ran" ]'
rm -f "$REQ_DIR"

# The regular case still archives and records, so the guard costs nothing.
reset_request 0
printf '{"target_ref":"%s:abc","requester":"op\033[31mRED\033[0m","requested_at":"2026-01-01T00:00:00Z"}\n' "$REPO" >"$REQ_DIR/ok.json"
out="$(run_request apply --rootless)"; rc=$?
check "a real archive directory is created and the upgrade applied" '[ "$rc" = 0 ] && grep -qF "completed and ended healthy" <<<"$out"'
check "the handled request is archived under done/" '[ -n "$(find "$REQ_DIR/done" -maxdepth 1 -name "*-ok.json")" ]'
check "the result file records the upgrade" 'grep -qF "ok: upgraded to ${REPO}:abc" "$REQ_DIR"/done/*-ok.json.result'
check "the requester is still reported, minus the escape bytes" 'grep -qF "requested by op[31mRED[0m at 2026-01-01T00:00:00Z" <<<"$out"'
check "control bytes in advisory fields never reach the log" '! grep -q "$(printf "\033")" <<<"$out"'

# #11291: on rootless Podman the request is owned by a container subuid and the
# drain user cannot read it. That must fail loudly, never as a `<missing>`
# ref, and the drain must first retry through `podman unshare`. Root reads
# anything, so these only mean something as an unprivileged user.
if [ "$(id -u)" != 0 ]; then
  UNSHARE_BIN="${TEST_TMP}/unshare-bin"
  rm -rf "$UNSHARE_BIN"; mkdir -p "$UNSHARE_BIN"
  printf '#!/bin/sh\nexit 125\n' >"$UNSHARE_BIN/podman"; chmod +x "$UNSHARE_BIN/podman"
  reset_request 0
  printf '{"target_ref":"%s:abc"}\n' "$REPO" >"$REQ_DIR/locked.json"; chmod 000 "$REQ_DIR/locked.json"
  out="$(PATH="${UNSHARE_BIN}:${PATH}" run_request apply --rootless)"; rc=$?
  check "an unreadable request is EX_CONFIG with a permission-denied reason" \
    '[ "$rc" = 78 ] && grep -qF "cannot read request: permission denied (owner uid $(id -u), drain uid $(id -u))" <<<"$out"'
  check "an unreadable request is never reported as a missing ref" '! grep -qF "<missing>" <<<"$out"'
  check "an unreadable request is archived as unreadable" 'grep -qF "rejected: unreadable request" "$REQ_DIR"/failed/*-locked.json.result'

  printf '#!/bin/sh\n[ "$1 $2 $3" = "unshare cat --" ] || exit 125\nprintf %%s "{\\"target_ref\\":\\"%s:abc\\"}"\n' "$REPO" >"$UNSHARE_BIN/podman"
  reset_request 0
  printf '{"target_ref":"%s:abc"}\n' "$REPO" >"$REQ_DIR/subuid.json"; chmod 000 "$REQ_DIR/subuid.json"
  out="$(PATH="${UNSHARE_BIN}:${PATH}" run_request apply --rootless)"; rc=$?
  check "a rootless request the drain cannot read is read through podman unshare" \
    '[ "$rc" = 0 ] && grep -qF "read through podman unshare" <<<"$out" && grep -qF "completed and ended healthy" <<<"$out"'
  check "archive directories are created private to the host user" '[ "$(stat -c %a "$REQ_DIR/done")" = 700 ]'
  chmod -R u+rw "$REQ_DIR" 2>/dev/null
fi

echo "== a restart request restarts hive.service with fixed argv and nothing else (#21686) =="

# systemctl is stubbed through PATH and records its argv one bracketed word
# at a time, so the assertion is on the exact words it received. The update
# script is armed to leave a marker: a restart must never reach it.
RESTART_BIN="${TEST_TMP}/restart-bin"
export RESTART_LOG="${TEST_TMP}/restart-systemctl.log"
rm -rf "$RESTART_BIN"; mkdir -p "$RESTART_BIN"
cat >"${RESTART_BIN}/systemctl" <<'EOF'
#!/bin/sh
for a in "$@"; do printf '[%s]' "$a"; done >>"$RESTART_LOG"
printf '\n' >>"$RESTART_LOG"
exit "${FAKE_RESTART_SYSTEMCTL_RC:-0}"
EOF
chmod +x "${RESTART_BIN}/systemctl"
reset_restart() {
  reset_request 0
  printf '#!/bin/sh\ntouch "%s/update-ran"\nexit 0\n' "$TEST_TMP" >"$FAKE_UPDATE"
  rm -f "$TEST_TMP/update-ran"
  : >"$RESTART_LOG"
  export FAKE_RESTART_SYSTEMCTL_RC=0
}
run_restart() { PATH="${RESTART_BIN}:${PATH}" run_request apply "$@"; }

reset_restart
printf '{"action":"restart","requester":"owner-test","requested_at":"2026-12-05T00:00:00Z"}\n' >"$REQ_DIR/restart.json"
out="$(run_restart --rootless)"; rc=$?
check "a rootless restart request is applied" '[ "$rc" = 0 ] && grep -qF "restart of hive.service completed" <<<"$out"'
check "a rootless restart runs exactly systemctl --user restart hive.service, once" \
  '[ "$(cat "$RESTART_LOG")" = "[--user][restart][hive.service]" ]'
check "a restart never runs the podman update script" '[ ! -e "$TEST_TMP/update-ran" ]'
check "the handled restart is archived under done/ with its result" \
  'grep -qFx "ok: restarted hive.service" "$REQ_DIR"/done/*-restart.json.result'
check "the requester of a restart is reported" 'grep -qF "requested by owner-test at 2026-12-05T00:00:00Z" <<<"$out"'

# No replay: draining again after the request was handled does nothing.
: >"$RESTART_LOG"
out="$(run_restart --rootless)"; rc=$?
check "a handled restart request is not replayed" \
  '[ "$rc" = 0 ] && [ ! -s "$RESTART_LOG" ] && grep -qF "no pending requests" <<<"$out"'

reset_restart
printf '{"action":"restart","requester":"owner-test","requested_at":"2026-12-05T00:00:00Z"}\n' >"$REQ_DIR/restart.json"
out="$(run_restart --rootful)"; rc=$?
check "a rootful restart runs exactly systemctl restart hive.service, once" \
  '[ "$rc" = 0 ] && [ "$(cat "$RESTART_LOG")" = "[restart][hive.service]" ]'

reset_restart
export FAKE_RESTART_SYSTEMCTL_RC=1
printf '{"action":"restart"}\n' >"$REQ_DIR/restart.json"
out="$(run_restart --rootless)"; rc=$?
check "a restart that does not end healthy is EX_CONFIG and archived to failed/" \
  '[ "$rc" = 78 ] && grep -qFx "failed: restart hive.service" "$REQ_DIR"/failed/*-restart.json.result'

# Refusals: each body below must be archived to failed/ with systemctl and
# the update script never run.
restart_refused() {
  local name="$1" body="$2"
  reset_restart
  printf '%s\n' "$body" >"$REQ_DIR/restart.json"
  out="$(run_restart --rootless)"; rc=$?
  check "$name is refused" \
    '[ "$rc" = 78 ] && [ ! -s "$RESTART_LOG" ] && [ ! -e "$TEST_TMP/update-ran" ]'
  check "$name is archived to failed/ unapplied" \
    'grep -qFx "rejected: malformed restart request" "$REQ_DIR"/failed/*-restart.json.result && [ ! -e "$REQ_DIR/restart.json" ]'
}
restart_refused "a restart request with an extra field" \
  '{"action":"restart","requester":"o","requested_at":"t","unit":"sshd.service"}'
restart_refused "a restart request with an image ref" \
  "{\"action\":\"restart\",\"target_ref\":\"${REPO}:abc\"}"
restart_refused "a restart request with a legacy ref" \
  "{\"ref\":\"${REPO}:abc\",\"action\":\"restart\"}"
restart_refused "a restart request with a duplicated action" \
  '{"action":"restart","action":"restart"}'
restart_refused "a restart request with a nested value" \
  '{"action":"restart","requester":{"login":"o"}}'
restart_refused "a restart request with an escaped quote" \
  '{"action":"restart","requester":"o\",\"unit\":\"x"}'

reset_restart
printf '{"action":"restart","requester":"owner-test"}\n' >"$REQ_DIR/restart.json"
touch -d '2 hours ago' "$REQ_DIR/restart.json"
out="$(run_restart --rootless)"; rc=$?
check "a stale restart request is archived unapplied" \
  '[ "$rc" = 78 ] && [ ! -s "$RESTART_LOG" ] && grep -qF "rejected: stale" "$REQ_DIR"/failed/*-restart.json.result'
# The dashboard cannot read the 0700 archives, so the result of its own
# restart requests is also published in the request directory.
reset_restart
printf '{"action":"restart"}\n' >"$REQ_DIR/hive-restart-1.json"
out="$(umask 077; run_restart --rootless)"; rc=$?
check "a dashboard restart result is published for the container to read" \
  '[ "$rc" = 0 ] && grep -qFx "ok: restarted hive.service" "$REQ_DIR/hive-restart-1.json.result" && [ "$(stat -c %a "$REQ_DIR/hive-restart-1.json.result")" = 644 ]'

reset_restart
ln -s "$VICTIM" "$REQ_DIR/hive-restart-2.json.result"
printf '{"action":"restart"}\n' >"$REQ_DIR/hive-restart-2.json"
out="$(run_restart --rootless)"; rc=$?
check "publishing a result replaces a planted link without writing through it" \
  '[ "$(cat "$VICTIM")" = "host file" ] && [ ! -L "$REQ_DIR/hive-restart-2.json.result" ]'

# Pruning must treat a result name holding a newline as one path.
reset_restart
PRUNE_CWD="${TEST_TMP}/prune-cwd"
rm -rf "$PRUNE_CWD"; mkdir -p "$PRUNE_CWD"
: >"$PRUNE_CWD/bystander.json.result"
odd="$REQ_DIR/hive-restart-odd"$'\n'"bystander.json.result"
: >"$odd"
touch -d '2 hours ago' "$odd"
printf '{"action":"restart"}\n' >"$REQ_DIR/hive-restart-3.json"
out="$(cd "$PRUNE_CWD" && HIVE_UPGRADE_REQUEST_ARCHIVE_KEEP=1 run_restart --rootless)"; rc=$?
check "pruning published results removes only entries in the request directory" \
  '[ "$rc" = 0 ] && [ -e "$PRUNE_CWD/bystander.json.result" ] && [ ! -e "$odd" ]'
check "publishing a result leaves no temporary file behind" \
  '[ -z "$(find "$REQ_DIR" -name ".publish-*")" ]'

# Draining must treat a request name holding a newline as one path too, and
# never act on a path spelled inside the name, resolved against its cwd.
reset_restart
rm -rf "$PRUNE_CWD"; mkdir -p "$PRUNE_CWD"
printf 'host file\n' >"$PRUNE_CWD/bystander"
odd="$REQ_DIR/odd"$'\n'"1 bystander"$'\n'".json"
printf 'x\n' >"$odd"
out="$(cd "$PRUNE_CWD" && run_restart --rootless)"; rc=$?
check "a request name holding a newline never reaches a file outside the request directory" \
  '[ "$(cat "$PRUNE_CWD/bystander" 2>/dev/null)" = "host file" ] && [ ! -e "$odd" ]'

unset RESTART_LOG FAKE_RESTART_SYSTEMCTL_RC
unset REQ_DIR FAKE_UPDATE VICTIM HOST_DIR

echo "== invocation =="
reset_env
case_expect "an unknown command is EX_USAGE" 64 "unknown command" nonsense
reset_env
case_expect "an unknown option is EX_USAGE" 64 "unknown option" --nonsense
reset_env
case_expect "two commands are EX_USAGE" 64 "two commands given" status rollback
reset_env
case_expect "pin with no reference is EX_USAGE" 64 "pin needs a reference" pin
reset_env
case_expect "no command at all is EX_USAGE" 64 "Run: bin/hive-podman-update.sh"

echo
printf '%d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] || exit 1
