#!/usr/bin/env bash
# Verify the named systemd units for host-install-gate.yml (#26016).
set -euo pipefail

# Pass 1: load each unit with its dependencies. A unit that cannot load, a
# missing executable or a missing cross-referenced unit fails here.
systemd-analyze verify "$@"

# Pass 2: systemd-analyze verify exits 0 on warnings (an unknown directive,
# a value it ignores) unless --recursive-errors is given. "no" fails on a
# warning in the named units only and does not load their dependencies, so
# the runner's own units cannot fail the gate. Pass 1 keeps the dependency
# checks.
systemd-analyze verify --recursive-errors=no "$@"
