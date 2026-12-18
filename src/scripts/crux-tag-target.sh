#!/usr/bin/env bash
# crux-tag-target.sh — find the commit on hivecommons/crux main whose tree is
# the publish tree crux-publish.sh just built, so a `crux/vX.Y.Z` tag run can
# tag it without moving main.
#
# Usage: crux-tag-target.sh <hive-sha>   (run inside the crux checkout, after
#        crux-publish.sh and `git add -A`)
#
# Prints the matching commit and exits 0, or prints nothing and exits 1.
#
# Two files always differ between syncs of the same src/crux tree, because
# crux-publish.sh stamps the hive commit into them: .hive-sync (also a
# timestamp) and docs/MODULE.md (its header and pinned doc links). A tag on a
# hive commit later than the last src/crux change is the normal case, so
# .hive-sync is ignored and docs/MODULE.md is compared with the candidate's
# own synced hive sha replaced by <hive-sha>.
set -euo pipefail

HIVE_SHA="${1:?usage: crux-tag-target.sh <hive-sha>}"

module_md_matches() {
  local c="$1" synced
  if ! git cat-file -e "$c:docs/MODULE.md" 2>/dev/null; then
    ! git cat-file -e ":docs/MODULE.md" 2>/dev/null
    return
  fi
  git cat-file -e ":docs/MODULE.md" 2>/dev/null || return 1
  synced="$(git show "$c:.hive-sync" 2>/dev/null | sed -n 's/^hive_sha=//p')"
  [ -n "$synced" ] || return 1
  cmp -s <(git show "$c:docs/MODULE.md" | sed "s/${synced}/${HIVE_SHA}/g") <(git show ":docs/MODULE.md")
}

for c in $(git rev-list -n 200 HEAD); do
  if git diff --cached --quiet "$c" -- . ':!.hive-sync' ':!docs/MODULE.md' && module_md_matches "$c"; then
    echo "$c"
    exit 0
  fi
done
exit 1
