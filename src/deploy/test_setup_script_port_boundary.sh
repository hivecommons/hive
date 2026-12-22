#!/usr/bin/env bash
# The generated-compose published-port boundary for bin/hive-setup.sh (#26078).
# Run: bash src/deploy/test_setup_script_port_boundary.sh
#
# src/deploy/test_standalone_service_contract.sh (#4204) asserts this boundary
# for the tracked compose stack and says why it needs a guard at all:
#
#     A Podman asset that publishes 7681 still starts and still serves the
#     dashboard; it just also serves an unauthenticated root shell.
#
# src/deploy/test_quadlet_port_boundary.sh (#4375) does the same for the
# Quadlet units. Neither can see bin/hive-setup.sh, which writes its OWN
# docker-compose file from a heredoc on every fresh install — and that template
# published 7681 (the raw writable ttyd terminal of the credential-holding
# container) for exactly as long as the tracked files did not, regressing the
# SECURITY decision recorded in src/docker-compose.yaml on every host it set
# up. This is the same set of invariants for the generated file.
#
# What is asserted, and why each one is invisible at runtime when it breaks:
#
#   - The generated compose publishes host 3001 -> container 3001 and nothing
#     else. A second ports entry is the edit that turns a fresh install into a
#     remotely reachable terminal, and the dashboard keeps working while it
#     does. The exposure is latent today only because entrypoint.sh defaults
#     ttyd to a Unix socket — it goes live the moment an operator sets
#     HIVE_TTYD_BIND, a switch the entrypoint itself documents.
#   - No mapping carries 7681 on either side, swept over every entry in the
#     ports block, not just the first.
#   - The install's success message routes the operator to the authenticated
#     terminal path (:3001/terminal through the proxy), never to a raw ttyd
#     port. An operator pointed at :7681 will find it dark after this fix and
#     reach for HIVE_TTYD_BIND — the one switch that makes the published port
#     live.
#
# Pure text analysis of bin/hive-setup.sh: nothing is started, no image is
# pulled, and Docker does not have to be installed.

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SETUP_SCRIPT="${ROOT}/bin/hive-setup.sh"

PASS=0
FAIL=0

pass() { printf '  PASS: %s\n' "$1"; PASS=$((PASS + 1)); }
fail() {
  printf '  FAIL: %s\n' "$1"
  [[ $# -gt 1 ]] && printf '        %s\n' "$2"
  FAIL=$((FAIL + 1))
}

printf '=== setup-script published-port boundary (#26078) ===\n\n'

if [[ ! -f "$SETUP_SCRIPT" ]]; then
  printf '  FAIL: bin/hive-setup.sh exists — not found at %s\n' "$SETUP_SCRIPT"
  exit 1
fi

# --- 1. Extract the generated compose from the COMPEOF heredoc ---------------
#
# The template lives between the `<< COMPEOF` redirection and the terminating
# delimiter line. Comment lines are stripped first because the template
# discusses the 7681 decision in prose — a grep over the raw heredoc would
# match the warning not to publish it, the same way the Quadlet units do.

if ! grep -qE '<<[[:space:]]*COMPEOF' "$SETUP_SCRIPT"; then
  fail "bin/hive-setup.sh contains a COMPEOF compose heredoc" \
       "the Phase 6 template moved or was renamed — this guard must follow it"
  printf '\n=== Results: %d passed, %d failed ===\n' "$PASS" "$FAIL"
  exit 1
fi

# Prints the ports mappings ("host:container") of the generated compose, one
# per line, with quotes stripped and any bind address or protocol dropped.
compose_publish_pairs() {
  awk '
    /<<[[:space:]]*COMPEOF/ { in_heredoc = 1; next }
    in_heredoc && /^COMPEOF[[:space:]]*$/ { exit }
    in_heredoc {
      line = $0
      sub(/\r$/, "", line)
      if (line ~ /^[[:space:]]*#/) next
      if (line ~ /^[[:space:]]*$/) next
      if (line ~ /^[[:space:]]*ports:[[:space:]]*$/) { in_ports = 1; next }
      if (in_ports) {
        if (line ~ /^[[:space:]]*-[[:space:]]*/) {
          sub(/^[[:space:]]*-[[:space:]]*/, "", line)
          gsub(/["\x27]/, "", line)
          sub(/\/.*$/, "", line)
          print line
        } else {
          in_ports = 0
        }
      }
    }
  ' "$SETUP_SCRIPT"
}

# --- 2. Exposure boundary ----------------------------------------------------

printf '\n--- exposure boundary ---\n'

pairs="$(compose_publish_pairs)"

if [[ "$pairs" == "3001:3001" ]]; then
  pass "the generated compose publishes exactly one port, host 3001 -> container 3001"
else
  fail "the generated compose publishes exactly one port, host 3001 -> container 3001" \
       "got $(printf '%q' "$pairs") — the authenticating dashboard port is the only one an install may publish"
fi

offenders=""
while IFS= read -r mapping; do
  [[ -n "$mapping" ]] || continue
  host="${mapping%:*}"
  container="${mapping##*:}"
  if [[ "$host" == "7681" || "$container" == "7681" ]]; then
    offenders+="${mapping} "
  fi
done <<<"$pairs"
if [[ -z "$offenders" ]]; then
  pass "no ports entry of the generated compose carries the raw ttyd port 7681"
else
  fail "no ports entry of the generated compose carries the raw ttyd port 7681" \
       "got ${offenders}— this publishes an unauthenticated shell into the credential-holding container"
fi

# --- 3. The success message points at the authenticated terminal -------------

printf '\n--- success messaging ---\n'

terminal_lines="$(grep -n 'Terminal:' "$SETUP_SCRIPT" || true)"
if [[ -n "$terminal_lines" ]] \
  && ! grep -v ':3001/terminal' <<<"$terminal_lines" | grep -q .; then
  pass "every Terminal: hint routes through the authenticated :3001/terminal path"
else
  fail "every Terminal: hint routes through the authenticated :3001/terminal path" \
       "got $(printf '%q' "$terminal_lines") — an operator pointed anywhere else will reach for the raw port"
fi

raw_url_logs="$(grep -nE 'log[[:space:]]+"[^"]*(:[0-9]+)?7681' "$SETUP_SCRIPT" || true)"
if [[ -z "$raw_url_logs" ]]; then
  pass "no install-time log line prints a raw :7681 address"
else
  fail "no install-time log line prints a raw :7681 address" \
       "got $(printf '%q' "$raw_url_logs") — the raw terminal is reached through :3001/terminal, which authenticates first"
fi

printf '\n=== Results: %d passed, %d failed ===\n' "$PASS" "$FAIL"
[[ "$FAIL" -eq 0 ]]
