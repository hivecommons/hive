#!/usr/bin/env bash
# derived-conflict-merge.sh — merge a base branch into a PR head and resolve the
# conflict only when every conflicted file is a derived file with a known,
# deterministic step (hivecommons/hive#28957).
#
#   derived-conflict-merge.sh <base-ref> <trusted-base-dir>
#
# Run from the root of a checkout of the PR head, in a step that holds NO write
# credential. <base-ref> is the ref to merge (e.g. upstream/v6). <trusted-base-dir>
# is a checkout of the BASE branch: every script and the Go generator run from
# there, never from the PR, so a PR cannot make this step execute its own code.
# The PR's own tree only supplies data (static-src/, docs, cited Go files).
#
# Resolved files (any other conflicted file declines the whole merge):
#   - src/pkg/dashboard/static/index.html: regenerated from the merged
#     static-src/ by the base branch's generator.
#   - src/docs/api-reference.md and src/docs/api-reference/*.md, only when every
#     conflict hunk differs in `pkg/<file>:<line>` line numbers alone: citations
#     are rewritten with check-api-reference-citations.sh --fix.
#   - the pages docs-line-breaks.py --merge handles.
#
# Exit 0: resolved and staged, merge still in progress (the caller commits and
#         pushes; required checks run on that new head as for any push).
# Exit 1: declined. The merge is aborted and the tree is as it was; hand the
#         conflict to an agent as before.
# Exit 2: the merge is clean; there is nothing derived to resolve.
set -euo pipefail

base_ref="${1:?usage: derived-conflict-merge.sh <base-ref> <trusted-base-dir>}"
trusted="$(cd -- "${2:?usage: derived-conflict-merge.sh <base-ref> <trusted-base-dir>}" && pwd)"
pr="$(pwd)"

# No write credential may reach the generator or the scripts.
unset GH_TOKEN GITHUB_TOKEN GITHUB_ENTERPRISE_TOKEN

INDEX=src/pkg/dashboard/static/index.html
API_RE='^src/docs/api-reference(\.md|/[^/]+\.md)$'
LB_PAGES=(src/docs/dashboard-copy-inventory.md src/docs/dashboard-sections/activity-monitor.md)

decline() {
  echo "derived-conflict-merge: declined: $*" >&2
  git merge --abort 2>/dev/null || git reset -q --hard HEAD
  exit 1
}

if git merge --no-commit --no-ff "$base_ref" >/dev/null 2>&1; then
  git merge --abort 2>/dev/null || true
  echo "derived-conflict-merge: merge is clean; nothing to resolve"
  exit 2
fi
unmerged="$(git diff --name-only --diff-filter=U)"
[ -n "$unmerged" ] || decline "merge failed without conflicts"

is_lb_page() { local p; for p in "${LB_PAGES[@]}"; do [ "$p" = "$1" ] && return 0; done; return 1; }

# Every conflicted file must be a known derived file with a content conflict.
while IFS= read -r f; do
  [ "$(git status --porcelain -- "$f" | cut -c1-2)" = "UU" ] || decline "$f is not a content conflict"
  if [ "$f" = "$INDEX" ] || [[ "$f" =~ $API_RE ]] || is_lb_page "$f"; then continue; fi
  decline "$f is not a derived file"
done <<<"$unmerged"

# Succeeds when every hunk's two sides are equal once citation line numbers are blanked.
citation_only_hunks() {
  awk '
    function norm(s) { gsub(/`pkg\/[^`:]+:[0-9]+`/, "`pkg/N`", s); return s }
    /^<<<<<<< / { side = 1; o = ""; t = ""; next }
    /^\|\|\|\|\|\|\| / && side == 1 { side = 3; next }
    /^=======$/ && (side == 1 || side == 3) { side = 2; next }
    /^>>>>>>> / && side == 2 { if (o != t) bad = 1; side = 0; hunks++; next }
    side == 1 { o = o norm($0) "\n"; next }
    side == 2 { t = t norm($0) "\n"; next }
    END { exit (bad || hunks == 0 || side != 0) ? 1 : 0 }
  ' "$1"
}

take_ours() {
  awk '
    /^<<<<<<< / { side = 1; next }
    /^\|\|\|\|\|\|\| / && side == 1 { side = 3; next }
    /^=======$/ && (side == 1 || side == 3) { side = 2; next }
    /^>>>>>>> / && side == 2 { side = 0; next }
    side == 0 || side == 1 { print }
  ' "$1" > "$1.tmp" && mv "$1.tmp" "$1"
}

need_index=0
need_lb=0
api_files=()
while IFS= read -r f; do
  if [ "$f" = "$INDEX" ]; then
    need_index=1
  elif is_lb_page "$f"; then
    need_lb=1
  else
    citation_only_hunks "$f" || decline "$f conflicts beyond citation line numbers"
    take_ours "$f"
    api_files+=("$f")
  fi
done <<<"$unmerged"

if [ "$need_lb" = 1 ]; then
  python3 -I "$trusted/.github/scripts/docs-line-breaks.py" --merge >/dev/null || decline "a docs page still conflicts after the line-break merge"
fi

if [ "${#api_files[@]}" -gt 0 ]; then
  # The base branch's checker against the PR's data: a scratch src/ whose
  # scripts are the base's and whose pkg/ is the PR's.
  scratch="$(mktemp -d)"
  trap 'rm -rf "$scratch"' EXIT
  mkdir -p "$scratch/src/scripts"
  cp "$trusted/src/scripts/check-api-reference-citations.sh" "$scratch/src/scripts/"
  ln -s "$pr/src/pkg" "$scratch/src/pkg"
  abs=()
  for f in "${api_files[@]}"; do abs+=("$pr/$f"); done
  bash "$scratch/src/scripts/check-api-reference-citations.sh" --fix "${abs[@]}" >/dev/null || decline "citations did not resolve with --fix"
  git add -- "${api_files[@]}"
fi

if [ "$need_index" = 1 ]; then
  # Generator code from the base branch; the PR contributes static-src/ as data.
  ( cd "$trusted/src" && go run ./pkg/dashboard/webstatic/gen -src "$pr/src/pkg/dashboard/static-src" -out "$pr/$INDEX" ) \
    >/dev/null 2>&1 || decline "the generator failed"
  git add -- "$INDEX"
fi

[ -z "$(git diff --name-only --diff-filter=U)" ] || decline "conflicts remain"
if git diff --cached | grep -qE '^\+(<<<<<<<|>>>>>>>) '; then decline "conflict markers remain"; fi
echo "derived-conflict-merge: resolved: $(printf '%s' "$unmerged" | tr '\n' ' ')"
