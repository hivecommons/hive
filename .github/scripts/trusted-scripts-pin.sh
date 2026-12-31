#!/usr/bin/env bash
# trusted-scripts-pin.sh [TREE-ISH] — print the pin for src/scripts: one line
# per file, "<mode> <blob> <path>", sorted by path. Default TREE-ISH is HEAD.
# This is the content of .github/scripts/trusted-scripts.pin, which
# integration-governance.cjs compares against the tree. Re-pin with
#   .github/scripts/trusted-scripts-pin.sh > .github/scripts/trusted-scripts.pin
# Resolvers pass the tree from `git write-tree` to pin a merge in progress.
set -euo pipefail
git ls-tree -r -z --format='%(objectmode) %(objectname) %(path)' "${1:-HEAD}" -- src/scripts \
  | tr '\0' '\n' | LC_ALL=C sort -t' ' -k3
