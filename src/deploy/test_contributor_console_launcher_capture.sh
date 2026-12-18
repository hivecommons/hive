#!/usr/bin/env bash
# Exercises the real `just contribute-hive` container recipe against a
# stubbed Docker to pin that the launcher's OWN failure diagnostics — the
# container-startup-failure report and the post-run non-zero-exit report —
# reach the opt-in console-diagnostics spool via bin/lib/contributor-console.js
# (hivecommons/hive#22606). Before this, those two reports printed to the
# terminal only; an opted-in hive's spool stayed silent on exactly the runs
# most worth diagnosing. No image, daemon, credential, or network is used.
#
# Run: bash src/deploy/test_contributor_console_launcher_capture.sh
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

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
if ! command -v just >/dev/null 2>&1; then
  hive_test_skip "'just' not installed; cannot exercise the recipe"
  hive_test_report; exit $?
fi
if ! command -v node >/dev/null 2>&1; then
  hive_test_skip "'node' not installed; cannot exercise the console-diagnostics capture"
  hive_test_report; exit $?
fi

echo "=== launcher failure diagnostics reach the console-diagnostics spool (#22606) ==="

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAKE_HOME="$WORK/home"
STUB_BIN="$WORK/bin"
CALLS="$WORK/calls"
mkdir -p "$FAKE_HOME/.config/hive" "$STUB_BIN"
printf '%s\n' 'HIVE_HUB=wss://hive.example.test/contribute' \
  'HIVE_REGISTRATION_TOKEN=placeholder-registration-token' 'AGENT_BACKEND=codex' \
  > "$FAKE_HOME/.config/hive/contributor.env"
chmod 600 "$FAKE_HOME/.config/hive/contributor.env"
printf '%s\n' 'GH_TOKEN=placeholder-github-token' > "$FAKE_HOME/.config/hive/gh-auth.env"

# A minimal docker stub: just enough for the container recipe to reach the
# startup-failure report (STUB_DOCKER_RUNNING=false) or the post-run report
# (the default: running, then "logs -f" returns and ExitCode reports 1 — this
# stub never models a clean exit, which is fine: both reports are what this
# test is pinning).
cat > "$STUB_BIN/docker" <<'STUB'
#!/usr/bin/env bash
echo "docker $*" >> "$STUB_CALLS"
case "${1:-}" in
  info) echo "[name=seccomp,profile=builtin]" ;;
  run) echo stub-id ;;
  inspect)
    case "$*" in
      *'.State.Running'*) echo "${STUB_DOCKER_RUNNING:-true}" ;;
      *'.State.ExitCode'*) echo 1 ;;
      *'.State.OOMKilled'*) echo false ;;
      *) exit 1 ;;
    esac ;;
  logs) echo "${STUB_DOCKER_LOGS:-}"; exit 0 ;;
  rm) exit 0 ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$STUB_BIN/docker"
printf '#!/usr/bin/env bash\n[ "${1:-} ${2:-}" = "api user" ] && echo test-contributor\nexit 0\n' > "$STUB_BIN/gh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$STUB_BIN/sleep"
chmod +x "$STUB_BIN/gh" "$STUB_BIN/sleep"

# scenario [VAR=value...]; output lands in $OUT, the spool (if any) in $SPOOL.
scenario() {
  : > "$CALLS"
  SPOOL="$FAKE_HOME/.config/hive/contributor-console-launcher.jsonl"
  rm -f "$SPOOL"
  OUT="$(cd "$ROOT" && env -u HIVE_CONSOLE_DIAGNOSTICS -u HIVE_CONSOLE_SPOOL_FILE \
    HOME="$FAKE_HOME" PATH="$STUB_BIN:$PATH" \
    STUB_CALLS="$CALLS" HIVE_CONTAINER_RUNTIME=docker \
    HIVE_SKIP_VERSION_CHECK=true HIVE_SKIP_PULL=true \
    "$@" just contribute-hive codex 2>&1)"
  RC=$?
}

echo ""
echo "-- diagnostics off (default): startup failure is on the terminal only, no spool --"
scenario STUB_DOCKER_RUNNING=false STUB_DOCKER_LOGS='plain startup failure, no secrets here'
has "terminal still reports the startup failure" <(echo "$OUT") "ERROR: the contributor container exited during startup."
if [ -f "$SPOOL" ]; then fail "no spool file is created without opt-in" "found: $SPOOL"; else pass "no spool file is created without opt-in"; fi

echo ""
echo "-- diagnostics on: startup failure reaches the spool, sanitized --"
scenario HIVE_CONSOLE_DIAGNOSTICS=1 \
  STUB_DOCKER_RUNNING=false \
  STUB_DOCKER_LOGS='ERROR: codex CLI not found. token=ghp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'
has "terminal still reports the startup failure" <(echo "$OUT") "ERROR: the contributor container exited during startup."
has "terminal still names the CLI-not-found cause" <(echo "$OUT") "does not ship the codex CLI"
if [ ! -f "$SPOOL" ]; then
  fail "spool file is created when opted in" "missing: $SPOOL"
else
  pass "spool file is created when opted in"
  has "spool record is tagged launcher origin" "$SPOOL" '"origin":"launcher"'
  has "spool carries the startup-failure headline" "$SPOOL" 'the contributor container exited during startup'
  has "spool carries the CLI-not-found cause" "$SPOOL" 'does not ship the codex CLI'
  has "spool carries the re-run hint" "$SPOOL" 'HIVE_KEEP_CONTAINER=true'
  hasnt "the container's token is not in the spool verbatim" "$SPOOL" 'ghp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'
  has "the container's token is redacted, not dropped" "$SPOOL" '[redacted]'
fi

echo ""
echo "-- diagnostics on: a non-zero post-run exit also reaches the spool --"
scenario HIVE_CONSOLE_DIAGNOSTICS=1 STUB_DOCKER_RUNNING=true
has "terminal still reports the post-run exit code" <(echo "$OUT") "exited with code 1."
if [ ! -f "$SPOOL" ]; then
  fail "spool file is created when opted in" "missing: $SPOOL"
else
  pass "spool file is created when opted in"
  has "spool carries the post-run exit report" "$SPOOL" 'exited with code 1'
fi

hive_test_report
