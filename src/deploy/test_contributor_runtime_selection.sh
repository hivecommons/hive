#!/usr/bin/env bash
# Exercises the real `just contribute-hive` container recipe against stubbed
# Docker and Podman CLIs to pin runtime selection and the launch arguments for
# rootful Docker, rootless Docker, Podman, and the permission-failure fallback
# (#19076). It also drives a fake image store to pin the post-pull cleanup
# (#21924): the superseded image is removed, an in-use image is kept, an
# unrelated image is untouched, and a failed pull removes nothing. No image,
# daemon, credential, or network is used.
#
# Run: bash src/deploy/test_contributor_runtime_selection.sh
set -uo pipefail

# shellcheck source=src/deploy/test_lib.sh
. "$(cd "$(dirname "$0")" && pwd)/test_lib.sh"
PASS=0
FAIL=0
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && [ -n "${2:-}" ] && echo "        $2"
  FAIL=$((FAIL + 1))
}
has() { # label file needle
  if grep -qF -- "$3" "$2" 2>/dev/null; then pass "$1"; else fail "$1" "missing: '$3'"; fi
}
hasnt() {
  if grep -qF -- "$3" "$2" 2>/dev/null; then fail "$1" "unexpectedly present: '$3'"; else pass "$1"; fi
}
store_has() { # id label
  if [ -f "$STUB_STORE/images/$1" ]; then pass "$2"; else fail "$2" "image $1 is missing from the fake store"; fi
}
store_lacks() {
  if [ -f "$STUB_STORE/images/$1" ]; then fail "$2" "image $1 is still in the fake store"; else pass "$2"; fi
}

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
if ! command -v just >/dev/null 2>&1; then
  hive_test_skip "'just' not installed; cannot exercise the recipe"
  hive_test_report; exit $?
fi

echo "=== contributor runtime selection (#19076) and image cleanup (#21924) ==="

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAKE_HOME="$WORK/home"
STUB_BIN="$WORK/bin"
CALLS="$WORK/calls"
LEDGER="$WORK/state/contributor-images"
STUB_STORE="$WORK/store"
mkdir -p "$FAKE_HOME/.config/hive" "$STUB_BIN" "$WORK/runtime-dir"
printf '%s\n' 'HIVE_HUB=wss://hive.example.test/contribute' \
  'HIVE_REGISTRATION_TOKEN=placeholder-registration-token' 'AGENT_BACKEND=codex' \
  > "$FAKE_HOME/.config/hive/contributor.env"
chmod 600 "$FAKE_HOME/.config/hive/contributor.env"
printf '%s\n' 'GH_TOKEN=placeholder-github-token' > "$FAKE_HOME/.config/hive/gh-auth.env"

# Fake image store. `images/<id>` is an image; `current` is what the
# contributor tag resolves to; `tagged` lists images still holding a repository
# tag; `in_use` lists images a container references. The unrelated image
# `cccccccccccc` is seeded in every scenario and must survive all of them.
reset_imagestore() {
  rm -rf "$STUB_STORE"
  mkdir -p "$STUB_STORE/images"
  if [ -z "${SEED_NO_CURRENT:-}" ]; then
    printf 'aaaaaaaaaaaa\n' > "$STUB_STORE/current"
    printf 'aaaaaaaaaaaa\n' > "$STUB_STORE/tagged"
    : > "$STUB_STORE/images/aaaaaaaaaaaa"
  else
    : > "$STUB_STORE/current"
    : > "$STUB_STORE/tagged"
  fi
  : > "$STUB_STORE/in_use"
  : > "$STUB_STORE/images/cccccccccccc"
  local id
  # shellcheck disable=SC2086 # these are test-local ID lists
  for id in ${SEED_IMAGES:-}; do : > "$STUB_STORE/images/$id"; done
  # shellcheck disable=SC2086
  for id in ${SEED_TAGGED:-}; do printf '%s\n' "$id" >> "$STUB_STORE/tagged"; done
  # shellcheck disable=SC2086
  for id in ${SEED_IN_USE:-}; do printf '%s\n' "$id" >> "$STUB_STORE/in_use"; done
}

# One stub serves both names. Every invocation appends one line:
#   <runtime> <args...>
# and `chown` helper runs also record the mode of the staged contributor.env.
cat > "$STUB_BIN/runtime" <<'STUB'
#!/usr/bin/env bash
name="$(basename "$0")"
echo "$name $*" >> "$STUB_CALLS"
store="$STUB_STORE"
current_id() { cat "$store/current" 2>/dev/null; }
case "${1:-}" in
  info) echo "${STUB_INFO:-[name=seccomp,profile=builtin]}" ;;
  run)
    case "$*" in
      *"--entrypoint chown"*)
        for a in "$@"; do
          case "$a" in
            *hive-config-stage*:/stage/*)
              src="${a%%:/stage/*}"
              { stat -c '%a' "$src/contributor.env" 2>/dev/null \
                || stat -f '%Lp' "$src/contributor.env"; } >> "$STUB_CALLS.mode"
              ;;
          esac
        done ;;
    esac
    echo stub-id ;;
  inspect)
    running="true"
    [ "$name" = "docker" ] && running="${STUB_DOCKER_RUNNING:-true}"
    case "$*" in
      *'.State.Running'*) echo "$running" ;;
      *'.State.ExitCode'*) echo 1 ;;
      *'.State.OOMKilled'*) echo false ;;
      *) exit 1 ;;
    esac ;;
  logs) [ "$name" = "docker" ] && echo "${STUB_DOCKER_LOGS:-}"; exit 0 ;;
  image)
    [ "${2:-}" = inspect ] || exit 1
    ref=""
    for a in "$@"; do ref="$a"; done
    case "$ref" in
      *hive-contributor*) id="$(current_id)"; [ -n "$id" ] || exit 1 ;;
      *) id="$ref" ;;
    esac
    case "$*" in
      *RepoTags*)
        if grep -qxF "$id" "$store/tagged" 2>/dev/null; then
          echo "[ghcr.io/hivecommons/hive-contributor:latest]"
        else
          echo "[]"
        fi ;;
      *) echo "$id" ;;
    esac ;;
  pull)
    [ -n "${STUB_PULL_FAIL:-}" ] && exit 1
    if [ -z "${STUB_SAME_ID:-}" ]; then
      old="$(current_id)"
      new="${STUB_NEW_ID:-bbbbbbbbbbbb}"
      if [ -n "$old" ] && [ "$old" != "$new" ]; then
        grep -vxF "$old" "$store/tagged" > "$store/tagged.tmp" 2>/dev/null \
          || : > "$store/tagged.tmp"
        mv "$store/tagged.tmp" "$store/tagged"
        : > "$store/images/$old"
      fi
      printf '%s\n' "$new" > "$store/current"
      : > "$store/images/$new"
      grep -qxF "$new" "$store/tagged" 2>/dev/null || printf '%s\n' "$new" >> "$store/tagged"
    fi
    exit 0 ;;
  ps)
    id=""
    for a in "$@"; do
      case "$a" in ancestor=*) id="${a#ancestor=}" ;; esac
    done
    [ -n "${STUB_PS_FAIL:-}" ] && exit 1
    if [ -n "$id" ] && grep -qxF "$id" "$store/in_use" 2>/dev/null; then echo c0ffee; fi
    exit 0 ;;
  rm) exit 0 ;;
  rmi)
    id="${2:-}"
    [ -n "$id" ] || exit 1
    if grep -qxF "$id" "$store/in_use" 2>/dev/null; then exit 1; fi
    rm -f "$store/images/$id"
    grep -vxF "$id" "$store/tagged" > "$store/tagged.tmp" 2>/dev/null \
      || : > "$store/tagged.tmp"
    mv "$store/tagged.tmp" "$store/tagged"
    exit 0 ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$STUB_BIN/runtime"
ln -s runtime "$STUB_BIN/docker"
ln -s runtime "$STUB_BIN/podman"
printf '#!/usr/bin/env bash\n[ "${1:-} ${2:-}" = "api user" ] && echo test-contributor\nexit 0\n' > "$STUB_BIN/gh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$STUB_BIN/sleep"
chmod +x "$STUB_BIN/gh" "$STUB_BIN/sleep"

# scenario <forced-runtime-or-empty> [VAR=value...]; output lands in $OUT.
# SEED_LEDGER / SEED_IMAGES / SEED_TAGGED / SEED_IN_USE / SEED_NO_CURRENT seed
# the fake store for one call. Everything is reset before each run.
scenario() {
  local forced="$1"; shift
  : > "$CALLS"; rm -f "$CALLS.mode"
  mkdir -p "$(dirname "$LEDGER")"; rm -f "$LEDGER"
  reset_imagestore
  if [ -n "${SEED_LEDGER:-}" ]; then
    # shellcheck disable=SC2086 # test-local ID list
    printf '%s\n' $SEED_LEDGER > "$LEDGER"
  fi
  OUT="$(cd "$ROOT" && env -u HIVE_CONTAINER_RUNTIME -u HIVE_RUNTIME_FALLBACK \
    HOME="$FAKE_HOME" PATH="$STUB_BIN:$PATH" XDG_RUNTIME_DIR="$WORK/runtime-dir" \
    STUB_CALLS="$CALLS" STUB_STORE="$STUB_STORE" \
    HIVE_CONTRIBUTOR_IMAGE_STATE="$LEDGER" \
    HIVE_SKIP_VERSION_CHECK=true HIVE_SKIP_PULL=true \
    ${forced:+HIVE_CONTAINER_RUNTIME=$forced} "$@" just contribute-hive codex 2>&1)"
  RC=$?
  unset SEED_LEDGER SEED_IMAGES SEED_TAGGED SEED_IN_USE SEED_NO_CURRENT
}
runline() { grep -E "^$1 run -d" "$CALLS" | head -1; }

echo ""
echo "-- rootful docker: unchanged --"
scenario docker
L="$(runline docker)"; echo "$L" > "$WORK/l"
has "uses docker" "$WORK/l" "docker run -d"
hasnt "no userns flag" "$WORK/l" "--userns"
has "mounts the real config dir" "$WORK/l" "-v $FAKE_HOME/.config/hive:/home/dev/.config/hive "
hasnt "no stage helper" "$CALLS" "--entrypoint chown"

echo ""
echo "-- rootless docker: staged, chowned through the userns, modes kept --"
scenario docker STUB_INFO='[name=seccomp,profile=builtin name=rootless name=cgroupns]'
L="$(runline docker)"; echo "$L" > "$WORK/l"
has "chown helper runs as userns root" "$CALLS" "--user 0:0 --entrypoint chown"
has "helper chowns to uid 1000" "$CALLS" "-R 1000:1000"
hasnt "container does not mount the real config dir" "$WORK/l" "-v $FAKE_HOME/.config/hive:"
has "container mounts the staged config dir" "$WORK/l" "hive-config-stage."
has "staged contributor.env stays 0600" "$CALLS.mode" "600"
has "operator is told why" <(echo "$OUT") "Rootless Docker detected"

echo ""
echo "-- podman: unchanged --"
scenario podman
L="$(runline podman)"; echo "$L" > "$WORK/l"
has "keep-id pinned to uid 1000" "$WORK/l" "--userns=keep-id:uid=1000,gid=1000"
has "real config dir with SELinux label" "$WORK/l" "-v $FAKE_HOME/.config/hive:/home/dev/.config/hive:Z"
hasnt "no stage helper" "$CALLS" "--entrypoint chown"

echo ""
echo "-- auto-detect: docker wins; permission failure falls back to podman --"
scenario ""
has "auto-detect picks docker first" "$CALLS" "docker run -d"
scenario "" STUB_DOCKER_RUNNING=false STUB_DOCKER_LOGS='source: /home/dev/.config/hive/contributor.env: Permission denied'
has "docker attempted first" "$CALLS" "docker run -d"
has "podman launched after the failure" "$CALLS" "podman run -d"
has "one-line reason printed" <(echo "$OUT") "retrying with podman"

echo ""
echo "-- explicit runtime is never overridden --"
scenario docker STUB_DOCKER_RUNNING=false STUB_DOCKER_LOGS='contributor.env: Permission denied'
hasnt "no podman fallback when docker was forced" "$CALLS" "podman run -d"

echo ""
echo "-- a successful pull removes the image it replaced (#21924) --"
scenario docker HIVE_SKIP_PULL=false
has "removes the superseded image ID" "$CALLS" "docker rmi aaaaaaaaaaaa"
hasnt "never forces the removal" "$CALLS" "rmi -f"
store_lacks aaaaaaaaaaaa "superseded image is gone from the store"
store_has bbbbbbbbbbbb "the newly pulled image is present"
store_has cccccccccccc "an unrelated image is untouched"
hasnt "never targets the unrelated image" "$CALLS" "rmi cccccccccccc"
has "logs what it removed" <(echo "$OUT") "Removed Hive-owned contributor image aaaaaaaaaaaa"

echo ""
echo "-- an image a container still uses is kept --"
SEED_IN_USE=aaaaaaaaaaaa scenario docker HIVE_SKIP_PULL=false
hasnt "does not call rmi for an in-use image" "$CALLS" "docker rmi aaaaaaaaaaaa"
store_has aaaaaaaaaaaa "the in-use image survives"
has "explains why it was left" <(echo "$OUT") "is used by a container; left in place"

echo ""
echo "-- an unreadable in-use state is treated as in use --"
scenario docker HIVE_SKIP_PULL=false STUB_PS_FAIL=1
hasnt "no rmi when the engine cannot confirm the image is unused" "$CALLS" "rmi aaaaaaaaaaaa"
store_has aaaaaaaaaaaa "the image survives an unknown in-use result"

echo ""
echo "-- a failed pull removes nothing --"
scenario docker HIVE_SKIP_PULL=false STUB_PULL_FAIL=1
has "the pull was attempted" "$CALLS" "docker pull"
hasnt "no rmi when the pull failed" "$CALLS" "rmi"
store_has aaaaaaaaaaaa "the old image is still present"
has "the launcher continues on the local image" <(echo "$OUT") "Pull failed — using local image"

echo ""
echo "-- no removal when nothing changed --"
scenario docker HIVE_SKIP_PULL=false STUB_SAME_ID=1
hasnt "no rmi when the image ID did not change" "$CALLS" "rmi"
store_has aaaaaaaaaaaa "the unchanged image is kept"
SEED_NO_CURRENT=1 scenario docker HIVE_SKIP_PULL=false
hasnt "no rmi when there was no previous image" "$CALLS" "rmi"
store_has bbbbbbbbbbbb "the first image is still recorded"

echo ""
echo "-- HIVE_SKIP_PULL=true neither pulls nor removes --"
scenario docker HIVE_SKIP_PULL=true
hasnt "no pull" "$CALLS" "docker pull"
hasnt "no rmi" "$CALLS" "rmi"

echo ""
echo "-- podman goes through the Hive cleanup guard --"
scenario podman HIVE_SKIP_PULL=false
has "podman removes the superseded ID" "$CALLS" "podman rmi aaaaaaaaaaaa"
hasnt "podman removal is not forced" "$CALLS" "rmi -f"
store_lacks aaaaaaaaaaaa "the superseded podman image is gone"

echo ""
echo "-- bounded sweep: only stale, dangling, Hive-owned images --"
SEED_LEDGER="aaaaaaaaaaaa dddddddddddd eeeeeeeeeeee" \
  SEED_IMAGES="dddddddddddd eeeeeeeeeeee" SEED_TAGGED="eeeeeeeeeeee" \
  scenario docker HIVE_SKIP_PULL=false
store_lacks dddddddddddd "a stale dangling ledger image is pruned"
store_has eeeeeeeeeeee "a still-tagged ledger image is kept"
store_has cccccccccccc "an image absent from the ledger is untouched"
store_has bbbbbbbbbbbb "the current image is kept"
has "logs the swept image" <(echo "$OUT") "Removed Hive-owned contributor image dddddddddddd"
hasnt "never sweeps the unrelated image" "$CALLS" "rmi cccccccccccc"
hasnt "never sweeps a tagged image" "$CALLS" "rmi eeeeeeeeeeee"

echo ""
echo "-- auto-update restarts leave no old launcher behind (#28226) --"
if ! command -v jq >/dev/null 2>&1 || [ ! -r "/proc/$$/status" ]; then
  hive_test_skip "jq or /proc not available; cannot exercise the auto-update restart"
else
  RESTARTS=3
  # A copy of the checkout, so each "update" can change the launcher's text.
  CHECKOUT="$WORK/checkout"; UPD="$WORK/update"; UPD_BIN="$UPD/bin"
  mkdir -p "$CHECKOUT" "$UPD_BIN" "$UPD/runtime-dir"
  for entry in "$ROOT"/*; do
    [ "${entry##*/}" = Justfile ] || ln -s "$entry" "$CHECKOUT/"
  done
  cp "$ROOT/Justfile" "$CHECKOUT/Justfile"
  cp "$STUB_BIN/gh" "$STUB_BIN/sleep" "$UPD_BIN/"
  printf '%s\n' '{"pid":1,"started_at":"x","drain":true,"current_task":null,"tasks":[]}' \
    > "$FAKE_HOME/.config/hive/relay-status.json"
  # The image stays newer for $RESTARTS launches. `run -d` records what is left
  # over: launcher processes above the runtime, and just's temp folders.
  cat > "$UPD_BIN/docker" <<'STUB'
#!/usr/bin/env bash
launches() { cat "$UPD/launches" 2>/dev/null | wc -l | tr -d ' '; }
case "${1:-}" in
  info) echo '[name=seccomp,profile=builtin]' ;;
  run)
    pid=$PPID; depth=0; justs=0
    while [ "$pid" -gt 1 ] && [ "$pid" != "$UPD_ROOT_PID" ]; do
      depth=$((depth + 1))
      [ "$(cat "/proc/$pid/comm")" = just ] && justs=$((justs + 1))
      pid="$(awk '/^PPid:/{print $2}' "/proc/$pid/status")"
    done
    dirs="$(find "$XDG_RUNTIME_DIR" -type d -name 'just-*' | wc -l | tr -d ' ')"
    echo "processes=$depth just=$justs tempdirs=$dirs" >> "$UPD/launches"
    echo stub-id ;;
  inspect)
    case "$*" in
      *'.State.Running'*) echo true ;;
      *'.State.ExitCode'*) echo 0 ;;
      *'.Image'*) echo sha256:old ;;
      *) echo false ;;
    esac ;;
  image)
    if [ "$(launches)" -le "$RESTARTS" ]; then echo sha256:new; else echo sha256:old; fi ;;
  stop)
    sed "s/echo \"Watch it[^:]*:/echo \"Watch it (update $(launches)):/" "$UPD_JUSTFILE" > "$UPD/Justfile.next"
    cp "$UPD/Justfile.next" "$UPD_JUSTFILE"
    : > "$UPD/stopped.$(launches)" ;;
  logs)
    # Follow until the image watcher stops the container, as the real one does.
    n="$(launches)"
    if [ "$n" -le "$RESTARTS" ]; then
      for _ in $(seq 300); do [ -e "$UPD/stopped.$n" ] && break; /bin/sleep 0.1; done
    fi ;;
  *) exit 0 ;;
esac
STUB
  chmod +x "$UPD_BIN/docker"
  OUT="$(cd "$CHECKOUT" && env -u HIVE_RUNTIME_FALLBACK -u HIVE_LAUNCHER_RENDER -u HIVE_CONTRIBUTOR_INSTANCE \
    HOME="$FAKE_HOME" PATH="$UPD_BIN:$PATH" XDG_RUNTIME_DIR="$UPD/runtime-dir" \
    UPD="$UPD" UPD_ROOT_PID="$$" UPD_JUSTFILE="$CHECKOUT/Justfile" RESTARTS="$RESTARTS" \
    HIVE_CONTRIBUTOR_IMAGE_STATE="$UPD/images" HIVE_CONTAINER_RUNTIME=docker \
    HIVE_SKIP_VERSION_CHECK=true HIVE_SKIP_PULL=false HIVE_RELAY_AUTO_UPDATE=1 \
    just contribute-hive codex 2>&1)"
  RC=$?
  if [ "$RC" -eq 0 ]; then pass "the relaunched relay exits cleanly"; else fail "the relaunched relay exits cleanly" "exit $RC: $OUT"; fi
  if [ "$(wc -l < "$UPD/launches" 2>/dev/null | tr -d ' ')" = "$((RESTARTS + 1))" ]; then
    pass "the relay restarted $RESTARTS times"
  else
    fail "the relay restarted $RESTARTS times" "$OUT"
  fi
  if [ "$(sort -u "$UPD/launches" 2>/dev/null | wc -l | tr -d ' ')" = 1 ]; then
    pass "same launcher processes and temp folders after every restart"
  else
    fail "same launcher processes and temp folders after every restart" "$(tr '\n' ';' < "$UPD/launches")"
  fi
  has "each restart runs the updated checkout's launcher" <(echo "$OUT") "Watch it (update $RESTARTS):"
fi

hive_test_report
