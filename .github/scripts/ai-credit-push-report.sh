#!/usr/bin/env bash
# ai-credit-push-report.sh: report the lines crediting an AI tool in the commits
# a push put on a release branch (hivecommons/hive#28257).
#
# The pull request check (src/scripts/check-squash-signoff-attribution.sh)
# fails on such a line in any commit of a pull request, its merge commits
# included. It cannot see the message of the commit GitHub creates by merging:
# whoever merges types that message, or their tool does, after every pull
# request check has run. #27576 put a credit line on v6 that way. A pushed
# commit cannot be repaired, so this warns and never fails: a red branch would
# hold up everybody's merges over something nobody can fix.
#
# Usage: ai-credit-push-report.sh <before>..<after> [exclude-ref...]
# Commits reachable from an exclude-ref are skipped: they landed on another
# release line, whose own push reported them.
set -euo pipefail

range="${1:?usage: ai-credit-push-report.sh <before>..<after> [exclude-ref...]}"
shift
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=bin/lib/ai-trailers.sh
. "$root/bin/lib/ai-trailers.sh"

excludes=()
for ref in "$@"; do
  if git rev-parse --verify --quiet "${ref}^{commit}" > /dev/null; then
    excludes+=("^${ref}")
  fi
done

commits="$(git rev-list "$range" ${excludes[@]+"${excludes[@]}"})"
found=0
while IFS= read -r sha; do
  [ -n "$sha" ] || continue
  lines="$(git log -1 --format=%B "$sha" | ai_trailer_lines "$AI_TRAILER_KIND_ATTRIBUTION")"
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    found=$((found + 1))
    echo "WARN ${sha} ai-attribution ${line}"
    # The line is commit text: "%" would start an escape in the annotation.
    echo "::warning title=AI credit line on a release branch::commit ${sha} carries '${line//%/%25}'. Write merge messages without it."
  done <<< "$lines"
done <<< "$commits"
echo "${found} AI credit line(s) in the pushed commits"
