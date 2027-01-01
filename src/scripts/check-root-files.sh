#!/usr/bin/env bash
# check-root-files.sh — allowlist gate over the repository root (#29400).
#
# WHY: local scratch keeps landing on the release branches. `.ci-log.txt`
# (#16771, closed again by #20017), `pr-body.txt` / `issue14138.txt` /
# `section.md` (#14543), a `workflow-survey` binary (#17679), `__pycache__`
# bytecode (#22163), and `ci-watch.log` + `notes-docs.txt` (#29400) were all
# committed from dirty working trees by automation or PRs that staged more
# than they meant to. Every remedy applied was filename-specific — delete
# the file, ignore that one name — and #20017 declined a root-file allowlist
# gate while the class had only two recorded instances, a bar the class has
# since passed. A filename-shaped guard cannot see the NEXT filename; this
# gate checks the invariant instead: every file at the repository root is
# one this repository deliberately keeps, named in
# .root-files-allowlist.txt.
#
# WHAT IT CHECKS: every file `git ls-files` reports directly under the
# repository root — dotfiles included, anything in a subdirectory excluded —
# must be listed in the allowlist. A stale allowlist entry for a file that
# no longer exists passes with a notice naming the line to remove, the same
# shrink-only posture as the file-size ratchet (#20019, enforced #29106):
# the gate tightens on cleanup instead of failing it. Adding a root file
# becomes a review-visible one-line allowlist edit, and stray scratch fails
# CI with the file named and the two ways out (allow it with a reason, or
# delete it).
#
# Usage: src/scripts/check-root-files.sh [<repo-root>]
#   The root defaults to the working directory; it must be a git work tree
#   carrying .root-files-allowlist.txt. Exit 0 = every tracked root file is
#   allowed, 1 = at least one is not, 2 = usage, unreadable inputs, or a
#   malformed allowlist.
set -uo pipefail

ROOT="${1:-.}"
ALLOWLIST_NAME=".root-files-allowlist.txt"
ALLOWLIST="$ROOT/$ALLOWLIST_NAME"

[ "$#" -le 1 ] || { echo "usage: $0 [<repo-root>]" >&2; exit 2; }
[ -d "$ROOT" ] || { echo "::error::repository root $ROOT is not a directory" >&2; exit 2; }
[ -f "$ALLOWLIST" ] || { echo "::error::$ALLOWLIST_NAME not found under $ROOT — the gate needs the allowlist in the tree it checks" >&2; exit 2; }
git -C "$ROOT" rev-parse --git-dir >/dev/null 2>&1 || { echo "::error::$ROOT is not a git work tree" >&2; exit 2; }

# Validate the allowlist up front: a typo'd or duplicated entry must not
# silently shadow a real file (or fail for the wrong reason later). One
# root-file path per line — an entry with a directory part belongs to no
# file this gate can see.
if ! awk '
  /^[[:space:]]*(#|$)/ { next }
  $0 ~ /\// { printf "%s:%d: entry must name a root file, no directory part: %s\n", FILENAME, FNR, $0; bad = 1; next }
  NF != 1 { printf "%s:%d: malformed entry: %s\n", FILENAME, FNR, $0; bad = 1; next }
  seen[$1]++ { printf "%s:%d: duplicate entry for %s\n", FILENAME, FNR, $1; bad = 1 }
  END { exit bad }
' "$ALLOWLIST" >&2; then
  echo "::error::$ALLOWLIST_NAME is malformed (expected one root-file path per line, # comments ignored)" >&2
  exit 2
fi

# Tracked files directly under the root: git ls-files reports files only
# (no directories), so filtering out every name that contains a slash
# leaves exactly the root inventory, dotfiles included. -z keeps names
# with spaces or non-ASCII bytes raw instead of C-quoted.
current="$(
  git -C "$ROOT" ls-files -z |
    tr '\0' '\n' |
    awk 'index($0, "/") == 0' |
    LC_ALL=C sort
)"

# First input is the allowlist, second the current inventory. Match on
# FILENAME, not FNR == NR: with a zero-byte allowlist NR never advances
# during it, and the first inventory name would be read as an allowlist
# entry and allowed. Errors and notices are GitHub annotations, so they
# also show on the PR diff.
status=0
awk -v allowlist="$ALLOWLIST" '
  FILENAME == allowlist {
    if ($0 ~ /^[[:space:]]*(#|$)/) next
    allowed[$1] = 1
    next
  }
  NF == 0 { next }
  {
    present[$1] = 1
    if (!($1 in allowed)) {
      printf "::error file=%s::%s is tracked at the repository root but is not in %s. If it is deliberate source, add a line naming it there and say why in the PR; if it is local scratch, delete it and extend .gitignore for its shape (#29400).\n", $1, $1, allowlist
      fail = 1
    }
  }
  END {
    if (!fail)
      for (f in allowed)
        if (!(f in present))
          printf "::notice file=%s::%s no longer exists at the repository root. Remove its line from %s so the allowlist names only files that are there.\n", f, f, allowlist
    exit fail
  }
' "$ALLOWLIST" - <<<"$current" || status=$?

if [ "$status" -eq 0 ]; then
  count="$(printf '%s\n' "$current" | awk 'NF' | wc -l)"
  echo "root-files allowlist: ok ($count tracked root files, allowlist $ALLOWLIST_NAME)"
fi
exit "$status"
