#!/usr/bin/env bash
# Usage: slice-tests.sh <all-tests.txt> <total> <idx> [weights-file]
#
# Prints slice <idx> (1-based) of <total> of the test names in <all-tests.txt>.
# Slices are pairwise disjoint and jointly exhaustive by construction. Without
# a weights file this is the historical `NR % total` round robin. With one
# ("<TestName> <centiseconds>" per line), tests are assigned longest-first to
# the lightest slice (LPT); unlisted tests weigh DEFAULT_WEIGHT centiseconds.
# Weights only move work between slices: a stale entry makes a slice slower,
# never a test unrun.
set -euo pipefail
all=${1:?all-tests file}
n=${2:?total}
i=${3:?idx}
weights=${4:-}
DEFAULT_WEIGHT=3

if [ -z "$weights" ] || [ ! -s "$weights" ]; then
  awk -v n="$n" -v i="$i" 'NR % n == i - 1' "$all"
  exit 0
fi

awk -v d="$DEFAULT_WEIGHT" '
  NR == FNR { w[$1] = $2; next }
  { print (($1 in w) ? w[$1] : d), $1 }
' "$weights" "$all" | LC_ALL=C sort -k1,1nr -k2,2 | awk -v n="$n" -v i="$i" '
  BEGIN { for (b = 1; b <= n; b++) load[b] = 0 }
  {
    best = 1
    for (b = 2; b <= n; b++) if (load[b] < load[best]) best = b
    load[best] += $1
    if (best == i) print $2
  }
' | LC_ALL=C sort
