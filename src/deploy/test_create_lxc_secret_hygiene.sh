#!/usr/bin/env bash
# #26048: create-lxc.sh must never echo the container's root SSH password,
# and must never suggest a command line that carries it.
#
# The script provisions the root password via `pct create --password`, the
# only Proxmox-supported non-interactive way to set it — that flow is not
# what this pins. What it pins is everything the script does with the value
# AFTER that: the password must never be interpolated into a line the script
# prints (terminal scrollback, tmux session capture and the operator's shell
# history all outlive the bootstrap), and the suggested follow-up command
# must not be `sshpass -p <pw>`, which puts the credential into the Proxmox
# host's shell history and into the process list (ps) for the length of the
# call, readable by any other local user on the hypervisor.
#
# The script needs a real Proxmox host to execute, so these invariants are
# pinned STATICALLY on the shipped source, the same approach as
# test_entrypoint_token_access_audit.sh (#6287).
#
# Run: bash src/deploy/test_create_lxc_secret_hygiene.sh
set -uo pipefail

PASS=0
FAIL=0
HERE="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="${HERE}/create-lxc.sh"

ok() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
bad() { echo "  FAIL: $1"; [ -n "${2:-}" ] && echo "        $2"; FAIL=$((FAIL + 1)); }

echo "=== #26048: create-lxc.sh does not echo the root password ==="

# 0. The script must still parse; a hygiene edit that breaks it helps nobody.
if bash -n "$SCRIPT" 2>/dev/null; then
  ok "create-lxc.sh parses (bash -n)"
else
  bad "create-lxc.sh no longer parses (bash -n)"
fi

# 1. No line the script prints interpolates \${PASSWORD}. The variable itself
#    must keep flowing to `pct create --password` (that is how the container
#    receives the credential); only printed output is off limits.
leaks="$(grep -nE 'echo .*\$\{PASSWORD\}' "$SCRIPT" || true)"
if [ -z "$leaks" ]; then
  ok "no printed line echoes \${PASSWORD}"
else
  bad "a printed line echoes \${PASSWORD}" "$leaks"
fi

# 2. `sshpass -p` is never suggested — not with the real value, not with a
#    placeholder in the usage header. -p exposes the credential in argv
#    (process list) and in shell history; the file form (-f) avoids both.
if grep -n 'sshpass -p' "$SCRIPT" >/dev/null; then
  bad "the script suggests sshpass -p (password in argv/history)"
  grep -n 'sshpass -p' "$SCRIPT" | sed 's/^/        /'
else
  ok "sshpass -p is never suggested"
fi

# 3. The suggested SSH follow-up reads the password from a 0600 file created
#    under umask 077, so the credential never appears in argv or history.
if grep -q 'echo .*sshpass -f ' "$SCRIPT" && grep -q 'echo .*umask 077' "$SCRIPT"; then
  ok "the suggested sshpass invocation uses -f with a umask 077 file"
else
  bad "the password-mode follow-up does not steer to sshpass -f <0600 file> (#26048)"
fi

# 3a. The password is typed at a hidden read -rs prompt inside a subshell,
#     never on the command line: a pasted line carrying the value would put
#     it straight into the Proxmox host's shell history (#26048).
if grep -q 'echo .*read -rs' "$SCRIPT"; then
  ok "the suggested follow-up reads the password with read -rs (hidden prompt, not a command line)"
else
  bad "the suggested follow-up does not read the password with read -rs (#26048)"
fi

# 3b. No printed line may carry a literal '<password>' placeholder: whatever
#     the operator substitutes for it would land in their shell history the
#     moment they paste the line (#26048).
placeholder="$(grep -nE "echo .*'<password>'" "$SCRIPT" || true)"
if [ -z "$placeholder" ]; then
  ok "no printed line carries a '<password>' placeholder to paste the value into"
else
  bad "a printed line carries a '<password>' placeholder (#26048)" "$placeholder"
fi

# 3c. The password file must not stay on disk after the bootstrap follow-up
#     runs: the suggested command removes it (#26048).
if grep -q 'echo .*rm -f /root/.hive-ct-' "$SCRIPT"; then
  ok "the suggested follow-up removes the password file after use"
else
  bad "the suggested follow-up does not remove the password file after use (#26048)"
fi

# 4. The password-mode summary still tells the operator which auth mode
#    applies, without printing the value (regression guard for the redaction:
#    the line must exist, only without the credential).
if grep -qE 'echo "SSH:.*password:' "$SCRIPT"; then
  ok "password-mode SSH summary names the auth mode without the value"
else
  bad "password-mode SSH summary line is gone — redaction removed the line, not just the value"
fi

# 5. The printed warning steers operators to the key-only mode that already
#    exists (--no-password --ssh-key), so password auth stays what it claims
#    to be: a temporary bootstrap path.
if grep -q 'echo .*--no-password --ssh-key' "$SCRIPT"; then
  ok "printed warning points at the key-only mode"
else
  bad "no printed pointer to --no-password --ssh-key"
fi

echo
echo "=== ${PASS} passed, ${FAIL} failed ==="
[ "$FAIL" -eq 0 ] || exit 1
