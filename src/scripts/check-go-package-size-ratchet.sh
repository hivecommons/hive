#!/usr/bin/env bash
# check-go-package-size-ratchet.sh — non-test-file-count ratchet for Go packages.
#
# Sibling of check-go-file-size-ratchet.sh (#20019) one level up: that gate
# blocks "god files", but a package still grows without limit by adding new
# files under the file limit, so nothing bounded the number of files sharing
# one package namespace (hivecommons/hive#29576). This gate does:
#
#   - a package directory listed in the baseline fails the gate when it holds
#     more non-test .go files than its recorded count;
#   - an unlisted package directory fails the gate when it holds more than
#     LIMIT non-test .go files.
#
# The unit is the directory: the non-test .go files directly inside it share
# the one package namespace, with no compile-enforced seam between them.
# Subpackages are separate namespaces and counted separately. Like the file
# ratchet, the find prunes ./crux, which keeps its own ratchet
# (.github/workflows/crux-file-size-ratchet.yml).
#
# Shrinking is always allowed. When a listed package is now smaller than its
# baseline (or no longer over LIMIT, or gone), the gate still passes and prints
# the exact baseline line to edit, so an extraction can lower the ratchet in
# the same pull request.
#
# Baseline format: one "<files> <dir>" entry per line, path relative to the
# module root; blank lines and lines starting with # are ignored.
#
# Usage: scripts/check-go-package-size-ratchet.sh [baseline]
#   Run from src/ (the module root). The baseline defaults to
#   .go-package-size-ratchet.txt. Exit 0 = pass, 1 = ratchet violated,
#   2 = usage or malformed baseline.
set -euo pipefail

LIMIT=200
BASELINE="${1:-.go-package-size-ratchet.txt}"

[ "$#" -le 1 ] || { echo "usage: $0 [baseline]" >&2; exit 2; }
[ -f "$BASELINE" ] || { echo "::error::baseline $BASELINE not found" >&2; exit 2; }

# Validate the baseline up front: a typo must not silently grandfather a
# package (or un-grandfather one and fail for the wrong reason).
if ! awk '
  /^[[:space:]]*(#|$)/ { next }
  NF != 2 || $1 !~ /^[0-9]+$/ { printf "%s:%d: malformed entry: %s\n", FILENAME, FNR, $0; bad = 1; next }
  seen[$2]++ { printf "%s:%d: duplicate entry for %s\n", FILENAME, FNR, $2; bad = 1 }
  END { exit bad }
' "$BASELINE" >&2; then
  echo "::error::$BASELINE is malformed (expected \"<files> <dir>\" per line)" >&2
  exit 2
fi

# "<files> <dir>" for every directory that holds non-test Go files directly,
# paths without the leading ./.
current="$(
  find . \( -path ./.git -o -path ./crux \) -prune -o -type d -print |
    LC_ALL=C sort |
    while IFS= read -r d; do
      n=$(find "$d" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' | wc -l)
      if [ "$n" -gt 0 ]; then
        printf '%d %s\n' "$n" "${d#./}"
      fi
    done
)"

# First input is the baseline, second the current counts. Match on FILENAME,
# not FNR == NR: with a zero-byte baseline NR never advances during it, and the
# first current entry would be read as a baseline entry and grandfathered.
# Errors and notices are GitHub annotations, so they also show on the PR diff.
status=0
awk -v limit="$LIMIT" -v baseline="$BASELINE" '
  FILENAME == baseline {
    if ($0 ~ /^[[:space:]]*(#|$)/) next
    base[$2] = $1
    next
  }
  NF == 0 { next }
  {
    files = $1; path = $2; present[path] = 1
    if (path in base) {
      if (files > base[path]) {
        printf "::error file=%s::%s holds %d non-test Go files, over its ratchet baseline of %d. Extract a subpackage instead of adding files to this one.\n", path, path, files, base[path]
        fail = 1
      } else if (files <= limit) {
        printf "::notice file=%s::%s is down to %d non-test Go files (limit %d). Remove this line from %s: %d %s\n", path, path, files, limit, baseline, base[path], path
      } else if (files < base[path]) {
        printf "::notice file=%s::%s shrank to %d non-test Go files. Lower its baseline in %s: change \"%d %s\" to \"%d %s\"\n", path, path, files, baseline, base[path], path, files, path
      }
    } else if (files > limit) {
      printf "::error file=%s::%s holds %d non-test Go files, over the %d-file limit for a Go package. Split it into subpackages; new packages are not added to %s.\n", path, path, files, limit, baseline
      fail = 1
    }
  }
  END {
    for (path in base)
      if (!(path in present))
        printf "::notice::%s no longer exists. Remove this line from %s: %d %s\n", path, baseline, base[path], path
    exit fail
  }
' "$BASELINE" - <<<"$current" || status=$?

if [ "$status" -eq 0 ]; then
  echo "package-size ratchet: ok (limit ${LIMIT} non-test files, baseline ${BASELINE})"
fi
exit "$status"
