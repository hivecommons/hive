#!/usr/bin/env bash
# check-warning-budget-ratchet.sh — report-only static-warning budget for the
# hive Go modules (hivecommons/hive#21518), modeled on
# check-go-file-size-ratchet.sh.
#
# Counts the file:line:col diagnostics each tool reports and compares the
# absolute count per tool with the baseline:
#
#   - over the baseline: a ::warning annotation;
#   - under the baseline: a ::notice with the exact line to edit;
#   - no baseline entry: a ::notice with the line to add;
#   - tool missing, or failed without reporting a finding: skipped, never
#     counted as zero.
#
# REPORT-ONLY: the exit status is always 0, including for a missing or
# malformed baseline. Enforcement and auto-tightening are follow-ups.
#
# Baseline format: one "<count> <tool>" entry per line; blank lines and lines
# starting with # are ignored.
#
# Usage: scripts/check-warning-budget-ratchet.sh [baseline]
#   Run from src/ (the module root). The baseline defaults to
#   .warning-budget-ratchet.txt.
set -uo pipefail

BASELINE="${1:-.warning-budget-ratchet.txt}"
TOOLS="go-vet staticcheck"

if [ ! -f "$BASELINE" ]; then
  echo "::warning::warning-budget ratchet: baseline $BASELINE not found; nothing compared"
  exit 0
fi

# A malformed or duplicate entry is reported and ignored.
awk -v tools="$TOOLS" '
  BEGIN { n = split(tools, t, " "); for (i = 1; i <= n; i++) known[t[i]] = 1 }
  /^[[:space:]]*(#|$)/ { next }
  NF != 2 || $1 !~ /^[0-9]+$/ || !($2 in known) { printf "::warning::%s:%d: malformed entry ignored: %s\n", FILENAME, FNR, $0; next }
  seen[$2]++ { printf "::warning::%s:%d: duplicate entry ignored for %s\n", FILENAME, FNR, $2 }
' "$BASELINE"

patterns=(./...)
[ -f crux/go.mod ] && patterns+=(./crux/...)

out="$(mktemp)"
trap 'rm -f "$out"' EXIT

for tool in $TOOLS; do
  case "$tool" in
    go-vet) cmd=(go vet) ;;
    staticcheck) cmd=(staticcheck) ;;
  esac
  if ! command -v "${cmd[0]}" >/dev/null 2>&1; then
    echo "::notice::warning-budget ratchet: $tool skipped, ${cmd[0]} is not installed"
    continue
  fi

  rc=0
  "${cmd[@]}" "${patterns[@]}" >"$out" 2>&1 || rc=$?
  count="$(grep -cE '\.go:[0-9]+:[0-9]+:' "$out")"
  if [ "$rc" -ne 0 ] && [ "$count" -eq 0 ]; then
    echo "::warning::warning-budget ratchet: $tool skipped, it exited $rc without reporting a finding"
    tail -n 20 "$out"
    continue
  fi
  cat "$out"

  # First valid entry wins.
  base="$(awk -v tool="$tool" 'NF == 2 && $1 ~ /^[0-9]+$/ && $2 == tool { print $1; exit }' "$BASELINE")"
  if [ -z "$base" ]; then
    echo "::notice::warning-budget ratchet: $tool reports $count warnings and has no baseline. Add to $BASELINE: $count $tool"
  elif [ "$count" -gt "$base" ]; then
    echo "::warning::warning-budget ratchet: $tool reports $count warnings, over its budget of $base (report-only)"
  elif [ "$count" -lt "$base" ]; then
    echo "::notice::warning-budget ratchet: $tool is down to $count warnings. Lower its baseline in $BASELINE: change \"$base $tool\" to \"$count $tool\""
  else
    echo "warning-budget ratchet: $tool ok ($count warnings, budget $base)"
  fi
done

exit 0
