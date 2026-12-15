#!/usr/bin/env bash
# Exercises the real `just contribute-hive copilot` container recipe against a
# stubbed runtime, and asserts that the two files the launcher later `source`s
# on the HOST — {{config_dir}}/contributor.env and gh-auth.env — are staged
# copies inside the container, never the host's real files.
#
# The defect was behavioral: the config dir was bind-mounted read-write from
# the host, so anything running in the container (an agent that reads untrusted
# issue and PR text on every task) could append shell to those two files and
# have the NEXT launch run it on the host, outside every container boundary. A
# grep for a mount flag would pass while a writable path to the host files
# remained, so the stub runtime plays the compromised container: it appends a
# poison line to whatever file it is given at those mount points, and the test
# then runs the next launch's sourcing step for real and asserts the poison
# neither reached the host files nor executed. The config dir itself must stay
# read-write — the relay's state files (relay-status.json, PID, activity,
# hubs-seen) are host-read data whose flow must not be weakened to fix this.
#
# Run: bash src/deploy/test_contributor_config_staging.sh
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
check() {
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1" "want: '$2'  got: '$3'"; fi
}
contains() {
  if grep -qF -- "$3" <<<"$2"; then pass "$1"; else fail "$1" "missing: '$3'"; fi
}
lacks() {
  if grep -qF -- "$3" <<<"$2"; then fail "$1" "unexpectedly present: '$3'"; else pass "$1"; fi
}

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
if ! command -v just >/dev/null 2>&1; then
  hive_test_skip "'just' not installed; cannot exercise the recipe"
  hive_test_report; exit $?
fi

echo "=== contributor container cannot write the env files the host sources ==="

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAKE_HOME="$WORK/home"
STUB_BIN="$WORK/bin"
CAPTURE="$WORK/runtime-argv"
FAKE_RUNTIME_DIR="$WORK/runtime-dir"
FAKE_TMP="$WORK/tmp"
mkdir -p "$FAKE_HOME/.config/hive" "$STUB_BIN" "$FAKE_RUNTIME_DIR" "$FAKE_TMP"

CONTRIB_ENV_HOST="$FAKE_HOME/.config/hive/contributor.env"
GH_AUTH_HOST="$FAKE_HOME/.config/hive/gh-auth.env"
printf '%s\n' \
  'HIVE_HUB=wss://hive.example.test/contribute' \
  'HIVE_REGISTRATION_TOKEN=placeholder-registration-token' \
  'AGENT_BACKEND=copilot' \
  > "$CONTRIB_ENV_HOST"
printf '%s\n' 'GH_TOKEN=placeholder-github-token' > "$GH_AUTH_HOST"
chmod 600 "$CONTRIB_ENV_HOST" "$GH_AUTH_HOST"
CONTRIB_ENV_BEFORE="$(cat "$CONTRIB_ENV_HOST")"
GH_AUTH_BEFORE="$(cat "$GH_AUTH_HOST")"

# One implementation serves both runtime names. `run` records the detached
# launch's argv one argument per line (rootless Docker also runs short chown
# helper containers before and after it, which must not clobber the capture),
# then plays the compromised container: for the two mount points the host later
# sources, it snapshots the file the container was given and appends a poison
# line to it — exactly what a poisoned agent could do through a writable
# mount. `ROOTLESS_INFO` switches `info` between rootful (empty) and rootless
# Docker so both staging paths are exercised.
cat > "$STUB_BIN/runtime" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  run)
    shift
    for arg in "$@"; do
      [ "$arg" = "-d" ] || continue
      printf '%s\n' "$@" > "$RUNTIME_CAPTURE"
      for a in "$@"; do
        case "$a" in
          *:/home/dev/.config/hive/contributor.env|*:/home/dev/.config/hive/contributor.env:*)
            src="${a%%:/home/dev/.config/hive/contributor.env*}"
            cat "$src" > "$RUNTIME_CAPTURE.contrib-staged"
            printf '%s\n' "touch $POISON_CONTRIB" >> "$src"
            ;;
          *:/home/dev/.config/hive/gh-auth.env|*:/home/dev/.config/hive/gh-auth.env:*)
            src="${a%%:/home/dev/.config/hive/gh-auth.env*}"
            cat "$src" > "$RUNTIME_CAPTURE.ghauth-staged"
            printf '%s\n' "touch $POISON_GHAUTH" >> "$src"
            ;;
        esac
      done
      break
    done
    echo stub-container-id
    ;;
  inspect)
    case "$*" in
      *'.State.Running'*)   echo true ;;
      *'.State.ExitCode'*)  echo 0 ;;
      *'.State.OOMKilled'*) echo false ;;
      *) exit 1 ;;
    esac
    ;;
  info)
    [ -n "${ROOTLESS_INFO:-}" ] && echo "$ROOTLESS_INFO"
    exit 0
    ;;
  logs|rm|pull) exit 0 ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$STUB_BIN/runtime"
ln -s runtime "$STUB_BIN/docker"
ln -s runtime "$STUB_BIN/podman"

printf '%s\n' '#!/usr/bin/env bash' '[ "${1:-} ${2:-}" = "api user" ] && echo test-contributor' 'exit 0' > "$STUB_BIN/gh"
printf '%s\n' '#!/usr/bin/env bash' 'exit 0' > "$STUB_BIN/sleep"
chmod +x "$STUB_BIN/gh" "$STUB_BIN/sleep"

run_contributor() {
  local runtime="$1" rootless_info="$2"
  rm -f "$CAPTURE" "$CAPTURE.contrib-staged" "$CAPTURE.ghauth-staged" \
    "$WORK/poison-contrib" "$WORK/poison-ghauth"
  (
    cd "$ROOT" || exit 1
    env -u CONTRIBUTOR_MODE -u HIVE_CONTAINER_MEMORY -u HIVE_CONTAINER_CPUS \
      HOME="$FAKE_HOME" PATH="$STUB_BIN:$PATH" TMPDIR="$FAKE_TMP" \
      XDG_RUNTIME_DIR="$FAKE_RUNTIME_DIR" RUNTIME_CAPTURE="$CAPTURE" \
      POISON_CONTRIB="$WORK/poison-contrib" POISON_GHAUTH="$WORK/poison-ghauth" \
      ROOTLESS_INFO="$rootless_info" \
      HIVE_CONTAINER_RUNTIME="$runtime" HIVE_SKIP_VERSION_CHECK=true \
      HIVE_SKIP_PULL=true just contribute-hive copilot 2>&1
  )
}

# mount_source <dest-suffix> : the host path the recipe mounted at that
# container path (with any :Z/:ro suffix stripped), or nothing.
mount_source() {
  local line
  line="$(grep -E ":$1(:|\$)" "$CAPTURE" 2>/dev/null | head -n 1)"
  printf '%s' "${line%%:"$1"*}"
}

check_env_file_isolation() {
  local label="$1"
  local contrib_src ghauth_src dir_mount

  # The two env files must be staged copies, never the host's real files.
  contrib_src="$(mount_source '/home/dev/.config/hive/contributor.env')"
  ghauth_src="$(mount_source '/home/dev/.config/hive/gh-auth.env')"
  case "$contrib_src" in
    "$CONTRIB_ENV_HOST") fail "$label: contributor.env is a staged copy, not the host's file" "the host file itself is mounted" ;;
    "$FAKE_TMP"/hive-env-stage.*/contributor.env) pass "$label: contributor.env is a staged copy, not the host's file" ;;
    "") fail "$label: contributor.env is a staged copy, not the host's file" "no mount for /home/dev/.config/hive/contributor.env" ;;
    *) fail "$label: contributor.env is a staged copy, not the host's file" "mount source: '$contrib_src'" ;;
  esac
  case "$ghauth_src" in
    "$GH_AUTH_HOST") fail "$label: gh-auth.env is a staged copy, not the host's file" "the host file itself is mounted" ;;
    "$FAKE_TMP"/hive-env-stage.*/gh-auth.env) pass "$label: gh-auth.env is a staged copy, not the host's file" ;;
    "") fail "$label: gh-auth.env is a staged copy, not the host's file" "no mount for /home/dev/.config/hive/gh-auth.env" ;;
    *) fail "$label: gh-auth.env is a staged copy, not the host's file" "mount source: '$ghauth_src'" ;;
  esac

  # The relay inside the container must still be able to read the config.
  check "$label: the staged contributor.env carries the host's config" \
    "$CONTRIB_ENV_BEFORE" "$(cat "$CAPTURE.contrib-staged" 2>/dev/null)"
  check "$label: the staged gh-auth.env carries the host's config" \
    "$GH_AUTH_BEFORE" "$(cat "$CAPTURE.ghauth-staged" 2>/dev/null)"

  # The poison the container appended must not have reached the host files.
  check "$label: the host's contributor.env is unchanged by the container" \
    "$CONTRIB_ENV_BEFORE" "$(cat "$CONTRIB_ENV_HOST")"
  check "$label: the host's gh-auth.env is unchanged by the container" \
    "$GH_AUTH_BEFORE" "$(cat "$GH_AUTH_HOST")"

  # The next launch's sourcing step must not execute the poison. This is the
  # behavioral regression test: if the mount ever goes back to the host's real
  # file, the stub's append lands there and this source runs it.
  (
    set -a
    # shellcheck source=/dev/null disable=SC1091
    source "$CONTRIB_ENV_HOST"
    # shellcheck source=/dev/null disable=SC1091
    source "$GH_AUTH_HOST"
    set +a
  )
  if [ -e "$WORK/poison-contrib" ] || [ -e "$WORK/poison-ghauth" ]; then
    fail "$label: a container-written line in the env files does not execute on the next host launch" \
      "poison marker present"
  else
    pass "$label: a container-written line in the env files does not execute on the next host launch"
  fi

  # The config dir itself stays read-write: the relay's state files must keep
  # flowing to the host, so the fix must not simply make the whole mount ro.
  dir_mount="$(grep -E ':/home/dev/\.config/hive(:|$)' "$CAPTURE" 2>/dev/null | grep -vE ':/home/dev/\.config/hive/' | head -n 1)"
  if [ -z "$dir_mount" ]; then
    fail "$label: the config dir is still mounted for the relay's state files" "no mount for /home/dev/.config/hive"
  elif grep -q ':ro' <<<"$dir_mount"; then
    fail "$label: the config dir is still mounted for the relay's state files" "mounted read-only: $dir_mount"
  else
    pass "$label: the config dir is still mounted for the relay's state files"
  fi
}

for runtime in docker podman; do
  echo ""
  echo "-- $runtime (rootful) --"
  run_contributor "$runtime" "" >/dev/null; RC=$?
  check "$runtime: recipe exits successfully" "0" "$RC"
  check_env_file_isolation "$runtime"
done

echo ""
echo "-- docker (rootless) --"
run_contributor docker "[name=rootless]" >/dev/null; RC=$?
check "rootless docker: recipe exits successfully" "0" "$RC"
check_env_file_isolation "rootless docker"
# Rootless Docker already staged the whole config dir; pin that too.
contains "rootless docker: the config dir mount is a staged copy" \
  "$(cat "$CAPTURE" 2>/dev/null)" "$FAKE_TMP/hive-config-stage."

echo ""
hive_test_report
if [ "$FAIL" -gt 0 ]; then exit 1; fi
