#!/usr/bin/env bash
# Bounded contributor-image bookkeeping for `just contribute-hive` (#21924).
#
# The launcher pulls the configured contributor image on every start. When the
# reference resolves to a new image, the image the tag pointed at before the
# pull becomes untagged but stays in the store — 5-7 GB per launch. Left alone
# this filled one contributor host with 64 untagged images (~200 GB).
#
# This helper does two things, both bounded to images the launcher itself used:
#
#   1. After a successful pull whose image ID changed, remove the superseded
#      ID. The removal is a plain `rmi` (never `-f`), so a runtime refuses to
#      remove an image a container still uses, and an image referenced by
#      another tag is kept as well.
#   2. Sweep older IDs recorded in a per-user ownership ledger. Only IDs the
#      launcher observed as the contributor tag are in the ledger, and the
#      sweep additionally removes an entry only when it is still dangling (no
#      repository tag) and not used by any container, running or stopped.
#
# Nothing here takes `--all`, a wildcard, or `prune`. An image that was never
# the configured contributor tag cannot be selected by this code. Docker's and
# Podman's shared stores are never swept wholesale: on Podman every destructive
# command is also passed through hive_podman_cleanup_check (#4210).
#
# The cleanup is best-effort by contract: every function returns 0, a launch is
# never blocked or failed by bookkeeping, and an unreadable ID or an engine
# error leaves the store untouched.

HIVE_CONTRIBUTOR_IMAGE_HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# The Podman ownership guard is the single source of truth for Hive-owned
# cleanup (#4210). Sourcing it is optional: without it, Podman removals are
# skipped rather than run unchecked.
if ! declare -F hive_podman_cleanup_check >/dev/null 2>&1; then
  # shellcheck source=bin/hive-podman-cleanup.sh disable=SC1091
  . "${HIVE_CONTRIBUTOR_IMAGE_HERE}/hive-podman-cleanup.sh" 2>/dev/null || true
fi

# Keep the ledger small: it is an ownership record, not an audit log.
HIVE_CONTRIBUTOR_IMAGE_MAX_LEDGER="${HIVE_CONTRIBUTOR_IMAGE_MAX_LEDGER:-64}"

# The ledger overrides, in order: an explicit path, XDG state, then ~/.local.
# An empty result means "no durable state available"; bookkeeping is skipped.
hive_contributor_image_state_path() {
  if [[ -n "${HIVE_CONTRIBUTOR_IMAGE_STATE:-}" ]]; then
    printf '%s\n' "$HIVE_CONTRIBUTOR_IMAGE_STATE"
    return 0
  fi
  if [[ -n "${XDG_STATE_HOME:-}" ]]; then
    printf '%s/hive/contributor-images\n' "$XDG_STATE_HOME"
    return 0
  fi
  if [[ -n "${HOME:-}" ]]; then
    printf '%s/.local/state/hive/contributor-images\n' "$HOME"
    return 0
  fi
  return 1
}

# Image IDs come from the runtime, but validate anyway so a malformed value can
# never be read as a command-line option by `rmi`.
_hive_contributor_image_valid_id() {
  [[ "$1" =~ ^[A-Za-z0-9][A-Za-z0-9._:-]*$ ]]
}

# Print the image ID the reference currently resolves to; empty when the image
# is absent or the runtime cannot report it. Never fails.
hive_contributor_image_id() {
  local runtime="${1:-}" ref="${2:-}"
  [[ -n "$runtime" && -n "$ref" ]] || return 0
  "$runtime" image inspect --format '{{.Id}}' "$ref" 2>/dev/null | head -n 1 || true
}

# Record an image ID as Hive-owned. Appends only; the sweep compacts.
hive_contributor_image_record() {
  local id="${1:-}" path
  [[ -n "$id" ]] && _hive_contributor_image_valid_id "$id" || return 0
  path="$(hive_contributor_image_state_path)" || return 0

  mkdir -p "$(dirname "$path")" 2>/dev/null || return 0
  # Avoid unbounded duplicate lines from repeated launches of one image.
  if [[ -f "$path" ]] && [[ "$(tail -n 1 "$path" 2>/dev/null)" == "$id" ]]; then
    return 0
  fi
  printf '%s\n' "$id" >> "$path" 2>/dev/null || true
}

# Drop one ID from the ledger. Rewrites through a temp file so a concurrent
# reader never sees a partial line.
hive_contributor_image_forget() {
  local id="${1:-}" path tmp
  [[ -n "$id" ]] || return 0
  path="$(hive_contributor_image_state_path)" || return 0
  [[ -f "$path" ]] || return 0

  tmp="${path}.tmp.$$"
  grep -vxF -- "$id" "$path" > "$tmp" 2>/dev/null || : > "$tmp"
  mv "$tmp" "$path" 2>/dev/null || rm -f "$tmp"
}

# Keep the newest N unique ledger entries. Never fails.
hive_contributor_image_compact() {
  local path tmp
  path="$(hive_contributor_image_state_path)" || return 0
  [[ -f "$path" ]] || return 0

  tmp="${path}.tmp.$$"
  awk -v max="$HIVE_CONTRIBUTOR_IMAGE_MAX_LEDGER" '
    { line[NR] = $0 }
    END {
      n = 0
      for (i = NR; i >= 1; i--) {
        if (!seen[line[i]]++) {
          print line[i]
          if (++n >= max) break
        }
      }
    }
  ' "$path" > "$tmp" 2>/dev/null
  if [[ -s "$tmp" ]]; then
    mv "$tmp" "$path" 2>/dev/null || rm -f "$tmp"
  else
    rm -f "$tmp"
  fi
}

# 0 = in use by at least one container (running or stopped), 1 = not in use,
# 2 = the runtime could not tell us. Callers treat 2 as "leave it alone".
hive_contributor_image_in_use() {
  local runtime="${1:-}" id="${2:-}" out rc
  [[ -n "$runtime" && -n "$id" ]] || return 2

  out="$("$runtime" ps --all --filter "ancestor=$id" --format '{{.ID}}' 2>/dev/null)"
  rc=$?
  (( rc == 0 )) || return 2
  [[ -n "$out" ]] && return 0
  return 1
}

# 0 = dangling (no repository tag), 1 = still tagged, 2 = unknown. The sweep
# uses this so an image another tag (or another agent) still references is
# never considered stale, even if its ID reached the ledger.
hive_contributor_image_is_dangling() {
  local runtime="${1:-}" id="${2:-}" tags rc
  [[ -n "$runtime" && -n "$id" ]] || return 2

  tags="$("$runtime" image inspect --format '{{.RepoTags}}' "$id" 2>/dev/null)"
  rc=$?
  (( rc == 0 )) || return 2
  case "$tags" in
    ''|'[]'|'[<none>:<none>]'|'<none>'|'<none>:<none>') return 0 ;;
  esac
  return 1
}

# Remove exactly one Hive-owned image ID. Never forces, never follows a
# reference, and logs the outcome. Always returns 0.
hive_contributor_image_remove() {
  local runtime="${1:-}" id="${2:-}" rc
  [[ -n "$runtime" && -n "$id" ]] && _hive_contributor_image_valid_id "$id" || return 0

  hive_contributor_image_in_use "$runtime" "$id"
  rc=$?
  if (( rc == 0 )); then
    printf 'Contributor image %s is used by a container; left in place.\n' "$id"
    return 0
  fi
  if (( rc == 2 )); then
    printf 'Could not confirm contributor image %s is unused; left in place.\n' "$id"
    return 0
  fi

  # The #4210 guard rejects any Podman cleanup that is not an explicit
  # Hive-owned operand. If the guard is unavailable, skip rather than run an
  # unchecked destructive command.
  if [[ "$runtime" == "podman" ]]; then
    if ! declare -F hive_podman_cleanup_check >/dev/null 2>&1 \
       || ! hive_podman_cleanup_check "$runtime" rmi "$id" >/dev/null 2>&1; then
      printf 'Contributor image %s skipped: the Hive cleanup guard rejected the removal.\n' "$id"
      return 0
    fi
  fi

  # No -f: an in-use image or one referenced by another tag is refused by the
  # runtime, which is exactly the protection we want. Failure is not an error.
  if "$runtime" rmi "$id" >/dev/null 2>&1; then
    printf 'Removed Hive-owned contributor image %s.\n' "$id"
    hive_contributor_image_forget "$id"
  else
    printf 'Contributor image %s could not be removed (in use or still tagged); left in place.\n' "$id"
  fi
  return 0
}

# Sweep ledger entries other than the current tag. Only dangling, unused images
# are removed. If the current ID is unknown, do nothing: without it we could
# mistake the live image for a stale one.
hive_contributor_image_prune() {
  local runtime="${1:-}" current="${2:-}" path id rc
  [[ -n "$current" ]] && _hive_contributor_image_valid_id "$current" || return 0
  path="$(hive_contributor_image_state_path)" || return 0
  [[ -f "$path" ]] || return 0

  local -a ids=()
  while IFS= read -r id; do
    [[ -n "$id" ]] || continue
    [[ "$id" == "$current" ]] && continue
    ids+=("$id")
  done < <(awk '!seen[$0]++' "$path" 2>/dev/null)

  for id in "${ids[@]}"; do
    _hive_contributor_image_valid_id "$id" || continue
    hive_contributor_image_is_dangling "$runtime" "$id"
    rc=$?
    # Tagged (1) or unknown (2): not provably stale, so leave it untouched.
    (( rc == 0 )) || continue
    hive_contributor_image_remove "$runtime" "$id"
  done

  hive_contributor_image_compact
  return 0
}

# Entry point after a pull. `old_id` is the ID recorded before the pull (empty
# when the image was absent). Only a changed, non-empty pair triggers removal;
# if either ID is unreadable the store is left exactly as it was.
hive_contributor_image_maintain() {
  local runtime="${1:-}" ref="${2:-}" old_id="${3:-}" new_id=""
  [[ -n "$runtime" && -n "$ref" ]] || return 0

  new_id="$(hive_contributor_image_id "$runtime" "$ref")"
  hive_contributor_image_record "$new_id"

  if [[ -n "$old_id" && -n "$new_id" && "$old_id" != "$new_id" ]]; then
    hive_contributor_image_remove "$runtime" "$old_id"
  fi

  hive_contributor_image_prune "$runtime" "$new_id"
  return 0
}
