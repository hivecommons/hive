#!/bin/bash
# reviewer-claim.sh — atomic claim ledger for the local reviewer farm.
#
# Several reviewer workers share one laptop, so two of them must never review
# the same PR at the same time. The claim is an atomic mkdir(2) under the farm
# state directory; the kernel guarantees exactly one winner for a given key.
# A claim is keyed by repo and PR number only, because a new head is a new
# review and the queue row already reports Reviewed for the current head.
#
# Usage:
#   reviewer-claim.sh claim <owner/repo> <number> <worker-id>
#   reviewer-claim.sh release <owner/repo> <number> <worker-id>
#   reviewer-claim.sh held <owner/repo> <number>
#   reviewer-claim.sh prune <ttl-seconds>
#   reviewer-claim.sh list
#
# Environment:
#   HIVE_REVIEWER_FARM_STATE  state directory (default ~/.local/state/hive/reviewer-farm)
#
# Output: `claim` prints the claim directory and exits 0 on success, exits 1
# when another worker already holds it. `held` exits 0 when held, 1 otherwise.
set -euo pipefail

STATE="${HIVE_REVIEWER_FARM_STATE:-$HOME/.local/state/hive/reviewer-farm}"
CLAIMS="$STATE/claims"
mkdir -p "$CLAIMS"

claim_key() {
  # Keep the key filesystem-safe and stable for the same repo/number.
  printf '%s#%s' "$1" "$2" | tr '/: #' '____'
}

cmd="${1:-}"
case "$cmd" in
  claim)
    repo="${2:?repo required}"
    number="${3:?number required}"
    worker="${4:?worker id required}"
    dir="$CLAIMS/$(claim_key "$repo" "$number")"
    if mkdir "$dir" 2>/dev/null; then
      printf '%s\n%s\n' "$worker" "$(date +%s)" >"$dir/claim"
      printf '%s\n' "$dir"
      exit 0
    fi
    exit 1
    ;;
  release)
    repo="${2:?repo required}"
    number="${3:?number required}"
    worker="${4:?worker id required}"
    dir="$CLAIMS/$(claim_key "$repo" "$number")"
    [[ -d "$dir" ]] || exit 0
    holder="$(sed -n '1p' "$dir/claim" 2>/dev/null || true)"
    if [[ "$holder" == "$worker" ]]; then
      rm -rf "$dir"
    fi
    exit 0
    ;;
  held)
    repo="${2:?repo required}"
    number="${3:?number required}"
    dir="$CLAIMS/$(claim_key "$repo" "$number")"
    [[ -d "$dir" ]] && exit 0
    exit 1
    ;;
  prune)
    ttl="${2:-1800}"
    now="$(date +%s)"
    shopt -s nullglob
    for dir in "$CLAIMS"/*; do
      [[ -d "$dir" ]] || continue
      stamp="$(sed -n '2p' "$dir/claim" 2>/dev/null || true)"
      [[ "$stamp" =~ ^[0-9]+$ ]] || stamp=0
      if (( now - stamp > ttl )); then
        rm -rf "$dir"
      fi
    done
    ;;
  list)
    shopt -s nullglob
    for dir in "$CLAIMS"/*; do
      [[ -d "$dir" ]] || continue
      holder="$(sed -n '1p' "$dir/claim" 2>/dev/null || true)"
      printf '%s %s\n' "$(basename "$dir")" "${holder:-unknown}"
    done
    ;;
  *)
    echo "usage: reviewer-claim.sh {claim|release|held|prune|list} ..." >&2
    exit 2
    ;;
esac
