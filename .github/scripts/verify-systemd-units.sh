#!/usr/bin/env bash
# Verify the named systemd units for host-install-gate.yml (#26016).
set -euo pipefail

# Pass 1: load each unit with its dependencies. A unit that cannot load, a
# missing executable or a missing cross-referenced unit fails here.
systemd-analyze verify "$@"
