#!/usr/bin/env bash
# v7-sync-pin-crux.sh — pin v7's external Crux module to the tip of
# hivecommons/crux main, by commit.
#
# `go get github.com/hivecommons/crux@main` asks the module proxy, which
# caches what a branch name resolves to. A sync that runs soon after a Crux
# port merges then pins the commit before the port and fails the build on API
# main already has (#27380: crux#405 merged at 11:46Z, the 11:54Z run still
# pinned its parent). The tip is read from the repository instead, and a full
# commit sha never resolves to an older commit.
#
# Run from the directory holding the go.mod to pin (src/), with GOWORK and
# GOFLAGS set by the caller. Env: CRUX_REMOTE and GO_BIN are test seams.
set -euo pipefail

CRUX_MODULE='github.com/hivecommons/crux'
CRUX_REMOTE="${CRUX_REMOTE:-https://github.com/hivecommons/crux}"
GO_BIN="${GO_BIN:-go}"

tip="$(git ls-remote "${CRUX_REMOTE}" refs/heads/main | cut -f1)"
if ! printf '%s' "${tip}" | grep -qE '^[0-9a-f]{40}$'; then
  echo "v7-sync-pin-crux: cannot read refs/heads/main of ${CRUX_REMOTE}" >&2
  exit 1
fi
echo "v7-sync-pin-crux: pinning ${CRUX_MODULE} to main's tip ${tip}" >&2
"${GO_BIN}" get "${CRUX_MODULE}@${tip}"
