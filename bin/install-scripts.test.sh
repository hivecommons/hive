#!/usr/bin/env bash
# Functional tests for the root install.sh / uninstall.sh (#26090).
#
# Runs both scripts against a scratch tree (HIVE_INSTALL_ROOT) with id,
# install's -o/-g, systemctl and sudo stubbed on PATH, so it needs no root,
# no systemd and touches nothing on the host. Covers: single-instance and
# --instance modes, every error exit, rendered unit content and file modes,
# the env file left untouched at 0600, idempotent re-runs, and uninstall
# removing exactly what install created.
#
# Run: bash bin/install-scripts.test.sh

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/install-scripts-test.XXXXXX")"
STUB_DIR="$WORK_DIR/stubs"
REAL_INSTALL="$(command -v install)"
REAL_ID="$(command -v id)"
PASSED=0
FAILED=0

# shellcheck disable=SC2329 # invoked via EXIT trap
cleanup() { rm -rf "$WORK_DIR"; }
trap cleanup EXIT

SCRIPTS=(supervisor.sh agent-launch.sh agent-healthcheck.sh kick-agents.sh
  kick-governor.sh notify.sh supervisor-kick.sh hive-config.sh gh-wrapper.sh)

mkdir -p "$STUB_DIR"

# id: `id -u` reports FAKE_UID; `id <user>` succeeds only for FAKE_USER.
cat >"$STUB_DIR/id" <<STUB
#!/usr/bin/env bash
if [ "\${1:-}" = "-u" ] && [ \$# -eq 1 ]; then echo "\${FAKE_UID:-0}"; exit 0; fi
if [ \$# -eq 1 ] && [ "\${1#-}" = "\$1" ]; then [ "\$1" = "\${FAKE_USER:-}" ]; exit; fi
exec "$REAL_ID" "\$@"
STUB

# install: record and drop -o/-g (chown needs root), keep everything else.
cat >"$STUB_DIR/install" <<STUB
#!/usr/bin/env bash
args=()
while [ \$# -gt 0 ]; do
  case "\$1" in
    -o|-g) echo "\$1 \$2" >>"\$STUB_LOG/install-owner"; shift 2 ;;
    *) args+=("\$1"); shift ;;
  esac
done
exec "$REAL_INSTALL" "\${args[@]}"
STUB

for cmd in systemctl sudo; do
  cat >"$STUB_DIR/$cmd" <<STUB
#!/usr/bin/env bash
echo "\$*" >>"\$STUB_LOG/$cmd"
STUB
done
chmod +x "$STUB_DIR"/*

pass() { PASSED=$((PASSED + 1)); echo "  PASS: $1"; }
fail() { FAILED=$((FAILED + 1)); echo "  FAIL: $1" >&2; }
check() { # check <description> <command...>
  local desc="$1"; shift
  if "$@"; then pass "$desc"; else fail "$desc"; fi
}

# new_root: fresh scratch root + stub log dir; sets ROOT, STUB_LOG.
new_root() {
  ROOT="$(mktemp -d "$WORK_DIR/root.XXXXXX")"
  STUB_LOG="$ROOT.log"
  mkdir -p "$STUB_LOG" "$ROOT/etc/hive" "$ROOT/usr/local/bin" "$ROOT/etc/systemd/system"
}

# write_env <name>: a valid, token-bearing env file at mode 0600.
write_env() {
  local f="$ROOT/etc/hive/$1"
  cat >"$f" <<ENV
AGENT_USER=hiveagent
AGENT_WORKDIR=$ROOT/work
AGENT_LAUNCH_CMD=true
AGENT_LOOP_PROMPT=loop
AGENT_LOG_FILE=$ROOT/var/log/hive/agent.log
AGENT_SESSION_NAME=hive-test
GH_TOKEN=ghp_not_a_real_token
ENV
  chmod 0600 "$f"
}

# run <script> [args...]: run with stubs; sets RC, OUT (stdout+stderr).
run() {
  local script="$1"; shift
  set +e
  OUT="$(PATH="$STUB_DIR:$PATH" HIVE_INSTALL_ROOT="$ROOT" STUB_LOG="$STUB_LOG" \
    FAKE_UID="${FAKE_UID:-0}" FAKE_USER="${FAKE_USER-hiveagent}" \
    bash "$ROOT_DIR/$script" "$@" 2>&1)"
  RC=$?
  set -e
}

snapshot() { (cd "$ROOT" && find . -mindepth 1 | LC_ALL=C sort); }
mode_of() { stat -c '%a' "$1"; }
contains() { grep -qF -- "$2" <<<"$1"; }
log_has() { [ -f "$STUB_LOG/$1" ] && grep -qxF -- "$2" "$STUB_LOG/$1"; }
lacks() { ! grep -qF -- "$2" "$1"; }
no_scripts_installed() { [ -z "$(ls -A "$ROOT/usr/local/bin")" ]; }

echo "== install.sh error paths"

new_root; write_env agent.env
FAKE_UID=1000 run install.sh
check "non-root exits 1" [ "$RC" -eq 1 ]
check "non-root names sudo" contains "$OUT" "must run as root"
check "non-root installs nothing" no_scripts_installed

new_root
run install.sh
check "missing env file exits 1" [ "$RC" -eq 1 ]
check "missing env file is named" contains "$OUT" "Missing $ROOT/etc/hive/agent.env"
check "missing env file installs nothing" no_scripts_installed

new_root
run install.sh --instance ghost
check "missing instance env names it" contains "$OUT" "Missing $ROOT/etc/hive/ghost.env"

new_root; write_env agent.env
run install.sh --bogus
check "unknown flag exits 1" [ "$RC" -eq 1 ]
check "unknown flag prints usage" contains "$OUT" "usage:"

new_root; write_env agent.env
sed -i '/^AGENT_LOOP_PROMPT=/d' "$ROOT/etc/hive/agent.env"
run install.sh
check "missing required var exits 1" [ "$RC" -eq 1 ]
check "missing required var is named" contains "$OUT" "AGENT_LOOP_PROMPT is empty"
check "missing required var installs nothing" no_scripts_installed

new_root; write_env agent.env
FAKE_USER=someoneelse run install.sh
check "unknown AGENT_USER exits 1" [ "$RC" -eq 1 ]
check "unknown AGENT_USER is named" contains "$OUT" "AGENT_USER 'hiveagent' does not exist"
check "unknown AGENT_USER installs nothing" no_scripts_installed

echo "== install.sh single-instance"

new_root; write_env agent.env
env_sum="$(sha256sum <"$ROOT/etc/hive/agent.env")"
touch "$ROOT/usr/local/bin/agent-supervisor.sh" "$ROOT/usr/local/bin/agent-pause.sh"
before="$(snapshot | grep -v -e agent-supervisor.sh -e agent-pause.sh)"
run install.sh
check "single-instance exits 0" [ "$RC" -eq 0 ]
for s in "${SCRIPTS[@]}"; do
  check "$s installed 0755" [ "$(mode_of "$ROOT/usr/local/bin/$s" 2>/dev/null)" = 755 ]
  check "$s matches repo copy" cmp -s "$ROOT_DIR/bin/$s" "$ROOT/usr/local/bin/$s"
done
check "legacy agent-supervisor.sh removed" [ ! -e "$ROOT/usr/local/bin/agent-supervisor.sh" ]
check "legacy agent-pause.sh removed" [ ! -e "$ROOT/usr/local/bin/agent-pause.sh" ]
unit="$ROOT/etc/systemd/system/hive.service"
check "hive.service installed 0644" [ "$(mode_of "$unit" 2>/dev/null)" = 644 ]
check "hive.service is the rendered template" \
  cmp -s "$unit" <(sed "s/__AGENT_USER__/hiveagent/g" "$ROOT_DIR/systemd/hive.service")
check "no __AGENT_USER__ placeholder left" lacks "$unit" __AGENT_USER__
check "templated unit not installed" [ ! -e "$ROOT/etc/systemd/system/hive@.service" ]
check "log dir created 0755" [ "$(mode_of "$ROOT/var/log/hive" 2>/dev/null)" = 755 ]
check "log dir owned by AGENT_USER" log_has install-owner "-o hiveagent"
check "systemctl daemon-reload" log_has systemctl "daemon-reload"
check "systemctl enables hive.service" log_has systemctl "enable --now hive.service"
check "env file still 0600" [ "$(mode_of "$ROOT/etc/hive/agent.env")" = 600 ]
check "env file unchanged" [ "$(sha256sum <"$ROOT/etc/hive/agent.env")" = "$env_sum" ]

after_install="$(snapshot)"
run install.sh
check "re-run exits 0" [ "$RC" -eq 0 ]
check "re-run leaves the same tree" [ "$(snapshot)" = "$after_install" ]

echo "== uninstall.sh full"

touch "$ROOT/usr/local/bin/unrelated-tool" "$ROOT/etc/systemd/system/unrelated.service"
: >"$STUB_LOG/systemctl"
run uninstall.sh
check "full uninstall exits 0" [ "$RC" -eq 0 ]
check "removes exactly what install created (log dir and env kept)" \
  [ "$(snapshot | grep -v -e unrelated-tool -e unrelated.service)" = \
    "$(printf '%s\n' "$before" ./var ./var/log ./var/log/hive | LC_ALL=C sort)" ]
check "unrelated bin file kept" [ -e "$ROOT/usr/local/bin/unrelated-tool" ]
check "unrelated unit kept" [ -e "$ROOT/etc/systemd/system/unrelated.service" ]
check "env file kept at 0600" [ "$(mode_of "$ROOT/etc/hive/agent.env")" = 600 ]
check "disables hive.service" log_has systemctl "disable --now hive.service"
check "daemon-reload after removal" log_has systemctl "daemon-reload"
check "kills the agent tmux session" log_has sudo "-u hiveagent tmux kill-session -t hive-test"

after_uninstall="$(snapshot)"
run uninstall.sh
check "uninstall re-run exits 0" [ "$RC" -eq 0 ]
check "uninstall re-run leaves the same tree" [ "$(snapshot)" = "$after_uninstall" ]

echo "== install.sh / uninstall.sh --instance"

new_root; write_env alpha.env; write_env beta.env
run install.sh --instance alpha
check "--instance alpha exits 0" [ "$RC" -eq 0 ]
tunit="$ROOT/etc/systemd/system/hive@.service"
check "hive@.service installed 0644" [ "$(mode_of "$tunit" 2>/dev/null)" = 644 ]
check "hive@.service is the rendered template" \
  cmp -s "$tunit" <(sed "s/__AGENT_USER__/hiveagent/g" "$ROOT_DIR/systemd/hive@.service")
check "single-instance unit not installed" [ ! -e "$ROOT/etc/systemd/system/hive.service" ]
check "enables hive@alpha.service" log_has systemctl "enable --now hive@alpha.service"
run install.sh --instance=beta
check "--instance=beta exits 0" [ "$RC" -eq 0 ]
check "enables hive@beta.service" log_has systemctl "enable --now hive@beta.service"
check "instance env files still 0600" \
  [ "$(mode_of "$ROOT/etc/hive/alpha.env")$(mode_of "$ROOT/etc/hive/beta.env")" = 600600 ]

after_install="$(snapshot)"
run uninstall.sh --instance alpha
check "uninstall --instance exits 0" [ "$RC" -eq 0 ]
check "uninstall --instance disables hive@alpha.service" \
  log_has systemctl "disable --now hive@alpha.service"
check "uninstall --instance leaves beta running" \
  lacks "$STUB_LOG/systemctl" "disable --now hive@beta"
check "uninstall --instance keeps shared files" [ "$(snapshot)" = "$after_install" ]

echo "== uninstall.sh error paths"

new_root
FAKE_UID=1000 run uninstall.sh
check "uninstall non-root exits 1" [ "$RC" -eq 1 ]
check "uninstall non-root names sudo" contains "$OUT" "must run as root"
run uninstall.sh --bogus
check "uninstall unknown flag exits 1" [ "$RC" -eq 1 ]
check "uninstall unknown flag is named" contains "$OUT" "unknown flag: --bogus"

echo
echo "install-scripts tests: $PASSED passed, $FAILED failed"
[ "$FAILED" -eq 0 ]
