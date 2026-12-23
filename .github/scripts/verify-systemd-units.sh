#!/usr/bin/env bash
# Verify the named systemd units for host-install-gate.yml (#26016).
set -euo pipefail

# Pass 1: load each unit WITH its dependencies (default
# --recursive-errors=yes). A unit that cannot load, a missing executable or a
# missing cross-referenced unit fails here. Warnings do not change the exit
# status, so the output is captured and scanned: any line that mentions a
# named unit, or reports a unit that is missing or failed to load, fails the
# gate. Warnings about the runner's own unrelated units are not ours to fail.
out="$(mktemp)"
trap 'rm -f "$out"' EXIT

rc=0
systemd-analyze verify "$@" >"$out" 2>&1 || rc=$?
cat "$out"
if [ "$rc" -ne 0 ]; then
  exit "$rc"
fi

for name in "$@"; do
  if grep -qF -- "$name" "$out"; then
    echo "::error::systemd-analyze reported a warning for $name" >&2
    exit 1
  fi
done
if grep -qiE 'not found|failed to load|no such file|dependency failed' "$out"; then
  echo "::error::systemd-analyze reported a missing or unloadable unit" >&2
  exit 1
fi

# Pass 2: --recursive-errors=no fails on a warning in the named units only
# (an unknown directive, a value it ignores) without letting the runner's own
# units fail the gate.
systemd-analyze verify --recursive-errors=no "$@"
