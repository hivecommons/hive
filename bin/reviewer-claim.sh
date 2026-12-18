#!/bin/bash
# reviewer-claim.sh — atomic claim ledger for the local reviewer farm.
#
# Several reviewer workers share one laptop, so two of them must never review
# the same PR at the same time. A claim is a directory under the farm state
# directory, and the exclusion is the exclusive creation (O_CREAT|O_EXCL) of
# the `owner` file inside it, done by bash's noclobber redirection so the
# kernel, not the installed mkdir binary, guarantees exactly one winner for a
# given key. Plain `mkdir dir` used to be the mutex, but the uutils coreutils
# that ubuntu 26.04 ships treats EEXIST on an existing directory as success,
# so two concurrent claims could both exit 0 (hivecommons/hive#25250).
# A claim is keyed by repo and PR number only, because a new head is a new
# review and the queue row already reports Reviewed for the current head.
#
# Usage:
#   reviewer-claim.sh claim <owner/repo> <number> <worker-id>
#   reviewer-claim.sh renew <owner/repo> <number> <worker-id>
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
    # The directory may already exist: created by a racing worker, or by a
    # mkdir that reports EEXIST as success (uutils). Either way the kernel's
    # O_EXCL on the owner file decides the winner, so only fail here when the
    # directory could not be created at all.
    mkdir "$dir" 2>/dev/null || [[ -d "$dir" ]] || exit 1
    if ! ( set -o noclobber; printf '%s\n' "$worker" >"$dir/owner" ) 2>/dev/null; then
      exit 1
    fi
    # Write the claim through a temp file and rename it into place. The owner
    # file is the atomic exclusion; the rename keeps a concurrent prune from
    # ever reading a half-written file.
    tmp="$dir/.claim.$$"
    printf '%s\n%s\n' "$worker" "$(date +%s)" >"$tmp"
    mv -f "$tmp" "$dir/claim"
    printf '%s\n' "$dir"
    exit 0
    ;;
  renew)
    repo="${2:?repo required}"
    number="${3:?number required}"
    worker="${4:?worker id required}"
    dir="$CLAIMS/$(claim_key "$repo" "$number")"
    [[ -d "$dir" ]] || exit 1
    holder="$(sed -n '1p' "$dir/claim" 2>/dev/null || true)"
    [[ "$holder" == "$worker" ]] || exit 1
    # Same atomic write as claim: a long reviewer turn must keep its stamp
    # fresh so prune cannot expire a live claim and let another worker in.
    tmp="$dir/.claim.$$"
    printf '%s\n%s\n' "$worker" "$(date +%s)" >"$tmp"
    mv -f "$tmp" "$dir/claim"
    exit 0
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
      [[ -d "$dir" && ! -L "$dir" ]] || continue
      stamp="$(sed -n '2p' "$dir/claim" 2>/dev/null || true)"
      if ! [[ "$stamp" =~ ^[0-9]+$ ]]; then
        # The directory exists but the claim file does not yet: mkdir won the
        # race and the writer is between mkdir and rename. Age it by the
        # directory's own mtime, never by zero, so prune cannot delete a live
        # claim in that window.
        if stat -c %Y "$dir" >/dev/null 2>&1; then
          stamp="$(stat -c %Y "$dir")"
        else
          stamp="$(stat -f %m "$dir" 2>/dev/null || date +%s)"
        fi
      fi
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
    echo "usage: reviewer-claim.sh {claim|renew|release|held|prune|list} ..." >&2
    exit 2
    ;;
esac
