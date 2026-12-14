#!/usr/bin/env bash
# #21648, #21649: the entrypoint gives every agent a user and private group
# named hive-<name>. For an agent named launch that group is hive-launch, which
# gates the setuid-root su-exec helper, so the boot loop used to add the
# agent's user to it. Reserved names must be skipped before any provisioning.
# Run: bash src/deploy/test_entrypoint_reserved_agent_names.sh
set -uo pipefail

PASS=0
FAIL=0
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENTRYPOINT="$HERE/entrypoint.sh"
WORK="$HERE/.test-entrypoint-reserved-agent-names-$$"

ok() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
bad() { echo "  FAIL: $1"; [ -n "${2:-}" ] && echo "        $2"; FAIL=$((FAIL + 1)); }
cleanup() { command rm -rf "$WORK"; }
trap cleanup EXIT

mkdir -p "$WORK"
LOOP="$WORK/loop.sh"
awk '/^hive_agent_name_reserved\(\) \{/{f=1} f{print} f&&/^}$/{exit}' "$ENTRYPOINT" > "$LOOP"
awk '/read -r agent_name AGENT_UID; do$/{f=1} f{print} f&&/^    done$/{exit}' "$ENTRYPOINT" >> "$LOOP"
if ! grep -q 'usermod -aG' "$LOOP"; then
  bad "the per-agent provisioning loop is extractable from entrypoint.sh"
  echo "Results: $PASS passed, $FAIL failed"
  exit 1
fi

# Every system call the loop makes is stubbed to a log, so the test runs
# unprivileged and records what would have been provisioned.
CALLS="$WORK/calls"
for cmd in hive_ensure_agent_user hive_reown_agent_paths_if_needed \
  hive_reown_agent_token_caches_if_needed hive_uid_isolation_marker_path \
  hive_uid_isolation_marker_matches mkdir stat rm chmod chown getent groupadd \
  usermod touch; do
  eval "$cmd() { echo \"$cmd \$*\" >> \"\$CALLS\"; return 0; }"
done

AGENT_UID_LINES="$(printf 'launch\t2001\nscanner\t2002\ntranscribe\t2003\nlauncher\t2004\n')"
HIVE_UID_ISOLATION_REVISION=2
# shellcheck disable=SC1090
# Intentionally execute the extracted shipped loop.
out="$(. "$LOOP" 2>&1)"

if grep -qE 'hive-(launch|transcribe)([ :]|$)' "$CALLS"; then
  bad "reserved agent names are not provisioned" "$(grep -E 'hive-(launch|transcribe)([ :]|$)' "$CALLS")"
else
  ok "reserved agent names are not provisioned"
fi
if grep -qE '^hive_ensure_agent_user (launch|transcribe) ' "$CALLS"; then
  bad "no OS user is created for a reserved agent name"
else
  ok "no OS user is created for a reserved agent name"
fi
if grep -qx 'usermod -aG hive-scanner hive-scanner' "$CALLS" \
   && grep -qx 'usermod -aG hive-launcher hive-launcher' "$CALLS"; then
  ok "ordinary agents, including launcher, still join their private group"
else
  bad "ordinary agents, including launcher, still join their private group" "$(cat "$CALLS")"
fi
if grep -q 'agent name launch is reserved' <<<"$out"; then
  ok "a reserved agent name is reported at boot"
else
  bad "a reserved agent name is reported at boot" "$out"
fi

# The background ownership migration must skip the same names.
# Capture first: piping sed into grep -q breaks sed's pipe on an early match,
# which pipefail turns into a failure.
migration="$(sed -n '/^hive_run_uid_isolation_migration() {/,/^}/p' "$ENTRYPOINT")"
if grep -q 'hive_agent_name_reserved "\$_agent_name" && continue' <<<"$migration"; then
  ok "the UID-isolation migration skips reserved agent names"
else
  bad "the UID-isolation migration skips reserved agent names"
fi

echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
