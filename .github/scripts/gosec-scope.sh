#!/usr/bin/env bash
# Package arguments for the gosec scans in go-security-analysis.yml.
#
# Usage (from src/, merge-ref checkout with fetch-depth >= 2):
#   gosec-scope.sh <out-dir>
#
# Writes <out-dir>/gosec-src.args and <out-dir>/gosec-crux.args, each ONE line
# of gosec package arguments: `./...` (scan the whole module) or the sorted
# package dirs the diff can affect, relative to that module root. The crux
# file may also hold the word `none`: no Crux package is affected, so the
# caller scans nothing and writes an empty report for the HIGH gate.
#
# Selection is affected-go-packages.sh (changed packages, reverse dependencies,
# tree-scanning packages), resolved next to THIS script rather than through
# GITHUB_WORKSPACE (#29013): the gosec job runs both from a trusted tree
# extracted from the base branch, outside the checkout, so a pull request
# cannot narrow its own scan by editing either. Every fallback of that
# script, every non-PR event, HIVE_AFFECTED_TEST_SELECTION=off, an empty
# selection and any error here yield the full `./...` scan for both modules.
set -uo pipefail

out=$(cd "${1:?output directory}" && pwd -P) || exit 0
printf './...\n' > "$out/gosec-src.args"
printf './...\n' > "$out/gosec-crux.args"

[ "${GITHUB_EVENT_NAME:-}" = pull_request ] || exit 0
[ "${INTEGRATION_CANDIDATE:-}" != true ] || exit 0
[ "${SELECTION_SWITCH:-}" != off ] || exit 0
[ -n "${PR_HEAD_SHA:-}" ] || exit 0
[ "$(git rev-parse -q --verify 'HEAD^2' || true)" = "$PR_HEAD_SHA" ] || exit 0

sel=$out/gosec-pkgs.txt
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P) || exit 0
(cd src && bash "$here/affected-go-packages.sh" 'HEAD^1' HEAD "$sel") || exit 0
[ -s "$sel" ] && [ "$(head -n1 "$sel")" != all ] || exit 0

pkgs=()
while IFS= read -r l; do pkgs+=("$l"); done < "$sel"
dirs=$(cd src && go list -f '{{.Dir}}' "${pkgs[@]}" 2>/dev/null) || exit 0
[ -n "$dirs" ] || exit 0

src_args=
crux_args=
src_root="$GITHUB_WORKSPACE/src"
for d in $dirs; do
  case "$d" in
    "$src_root"/crux/*) crux_args="$crux_args ./${d#"$src_root"/crux/}" ;;
    "$src_root"/crux) crux_args="$crux_args ." ;;
    "$src_root"/*) src_args="$src_args ./${d#"$src_root"/}" ;;
    *) exit 0 ;;
  esac
done
[ -n "$src_args" ] && printf '%s\n' "${src_args# }" > "$out/gosec-src.args"
if [ -n "$crux_args" ]; then
  printf '%s\n' "${crux_args# }" > "$out/gosec-crux.args"
else
  printf 'none\n' > "$out/gosec-crux.args"
fi
# An empty src selection with a crux one still scans the src module in full:
# the tree-scanning packages always select, so this is only reachable on error.
exit 0
