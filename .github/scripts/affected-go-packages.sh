#!/usr/bin/env bash
# Affected-package Go test selection for v2-tests.yml pull requests (#12454).
#
# Usage (from the Go module root, src/):
#   affected-go-packages.sh <base-rev> <head-rev> <out-file>
#
# Writes <out-file> as EITHER the single line `all` (run the full suite) OR the
# sorted import paths of the packages the diff can affect, one per line. An
# empty file is a valid answer: no Go package is affected (for example a
# changelog.d-only diff), and every shard reports success without running.
#
# Selection is deliberately conservative. A package is selected when:
#   1. a changed .go file lives in its directory, or
#   2. it, its test variant or its test binary transitively imports a package
#      with a changed non-test .go file (reverse dependencies over the Deps of
#      `go list -test`; _test.go files are never compiled into importers), or
#   3. one of its _test.go files names a changed file or directory as a string
#      literal (tests that read other packages' sources as text, e.g.
#      "../../cmd/hive/main.go"), or
#   4. it is in ALWAYS_PKGS below (tests that walk the whole source tree).
#
# Dashboard assets are the one non-Go exception: a non-Go file under
# src/pkg/dashboard/ (embedded static assets, widgets, JS tests) or the
# top-level dashboard/ widget tree (not openapi.json, which stays a fallback,
# nor any testdata/) selects every package in the src/pkg/dashboard tree plus
# their reverse dependencies, and rule 3 below still selects any test that
# names the file. The static tree is go:embed'ed into that package only.
#
# A change under .github/workflows/ (other than the v2/go-security/integration
# harness workflows) or bin/ selects only the packages whose tests read those
# trees (GITHUB_READERS / BIN_READERS below, measured by hiding the trees on a
# CI runner), plus the literal rule and the always-on packages.
#
# Anything else this script cannot reason about falls back to `all`: a change
# outside src/ (harness workflows, CI scripts, bin/ via crux-scope, config/, Justfile, Makefile,
# dashboard/openapi.json — all read or executed by tests or shards), go.mod,
# go.sum, go.work or the nested Crux module's crux/go.mod and crux/go.sum,
# src/scripts/, the shared test harness under src/internal/, any
# non-Go file under src/ (embedded static assets, docs, policies, fixtures —
# several are read across packages), any testdata/ file, a .go file whose
# directory is not a package in the module, an empty diff, or any git/go
# failure. Push and scheduled runs never call this script: they always run the
# full suite, which is the safety net for anything this misses.
#
# Never fails the job on an analysis problem: every error path writes `all`.
set -uo pipefail

base=${1:?base revision}
head=${2:?head revision}
out=${3:?output file}

# Packages whose tests scan the whole source tree as text rather than through
# imports, so any .go change anywhere can move their verdict. KEEP IN SYNC when
# adding such a test (the push/schedule full runs catch a stale entry).
#   internal/...  sleep/dashboard-import ratchets and settings parity
#   pkg/config    env-vars.md parity walks all of src/
#   pkg/rotation  walks src/ for credential-handling call sites
#   pkg/writeback direct-write ratchet walks src/{pkg,cmd,internal} (#22626:
#                  #22593 merged green with an un-baselined raw write because
#                  partial selection never ran it; only the scheduled run caught it)
ALWAYS_PATTERNS=(./internal/... ./pkg/config ./pkg/rotation ./pkg/writeback)

full() {
  echo "affected-go-packages: running the full suite: $*" >&2
  echo all > "$out"
  exit 0
}

repo_root=$(git rev-parse --show-toplevel 2>/dev/null) || full "not inside a git checkout"
module_root=$(pwd -P)
case "$module_root/" in
  "$repo_root/src/") ;;
  *) full "must run from $repo_root/src (ran from $module_root)" ;;
esac

git rev-parse -q --verify "${base}^{commit}" >/dev/null || full "base revision $base is not available"
git rev-parse -q --verify "${head}^{commit}" >/dev/null || full "head revision $head is not available"

# --no-renames lists both sides of a rename, so a moved file selects (or
# invalidates) both its old and new package.
changed=$(git diff --no-renames --name-only "$base" "$head") || full "git diff $base $head failed"
[ -n "$changed" ] || full "empty changed-file list"

# src/go.work puts the go tool in workspace mode: `go list -m` prints every
# workspace module and `./...` covers the root module only, so the nested
# Crux module (src/crux, #13536) is addressed explicitly as ./crux/... .
mod_path=$(GOWORK=off go list -m 2>/dev/null) || full "go list -m failed"

# Directory -> import path for every package in the module.
dir_map=$(go list -f '{{.Dir}}|{{.ImportPath}}' ./... ./crux/... 2>/dev/null) || full "go list ./... ./crux/... failed"
[ -n "$dir_map" ] || full "go list ./... ./crux/... returned no packages"

seeds=""
rdep_seeds=""
literals=""

# Packages whose tests read files under .github/workflows (or bin/), found by
# hiding those trees on a CI runner and running the whole module; every package
# that changed result is listed. KEEP IN SYNC when a test starts reading them
# (push and schedule runs are always full and catch a stale entry).
GITHUB_READERS=(pkg/dashboard pkg/github pkg/firsttimer pkg/prgate pkg/oktotest pkg/config internal/testutil)
BIN_READERS=(pkg/dashboard pkg/github pkg/nousdeps pkg/stageengine pkg/config crux/agent crux/logscrub)

add_reader_pkgs() {
  local f=$1 rel pkg
  shift
  for rel in "$@"; do
    pkg=$(awk -F'|' -v d="$repo_root/src/$rel" '$1 == d { print $2; exit }' <<<"$dir_map")
    [ -n "$pkg" ] || full "$f: reader package src/$rel not found"
    seeds="$seeds$pkg"$'\n'
  done
  literals="$literals$(basename "$f")\""$'\n'
}
while IFS= read -r f; do
  [ -n "$f" ] || continue
  case "$f" in
    changelog.d/*|CHANGELOG.md|docs/*) continue ;;  # never read by Go tests
    src/*) ;;
    dashboard/openapi.json) full "$f is read by tests across packages" ;;
    dashboard/*) ;;
    # Measured readers (full-suite run with .github and bin hidden, CI run
    # 49866219719): only these packages' tests read workflow or bin/ files.
    # Harness workflows stay on the full suite: they define the lanes and the
    # generated integration entrypoints.
    .github/workflows/v2-tests.yml|.github/workflows/v2-ci.yml|.github/workflows/go-security-analysis.yml|.github/workflows/integration-*) full "$f is CI harness" ;;
    .github/workflows/*) add_reader_pkgs "$f" "${GITHUB_READERS[@]}"; continue ;;
    bin/*) add_reader_pkgs "$f" "${BIN_READERS[@]}"; continue ;;
    *) full "$f is outside src/" ;;
  esac
  case "$f" in
    dashboard/*|src/pkg/dashboard/*)
      case "$f" in
        */testdata/*|*.go) ;;
        *)
          # Dashboard asset: seed the whole src/pkg/dashboard package tree.
          dash=$(awk -F'|' -v d="$repo_root/src/pkg/dashboard" '$1 == d || index($1, d "/") == 1 { print $2 }' <<<"$dir_map")
          [ -n "$dash" ] || full "$f: no src/pkg/dashboard packages found"
          seeds="$seeds$dash"$'\n'
          rdep_seeds="$rdep_seeds$dash"$'\n'
          literals="$literals$(basename "$f")\""$'\n'
          continue
          ;;
      esac
      ;;
  esac
  case "$f" in
    dashboard/*) full "$f is a Go file outside src/" ;;
  esac
  rel=${f#src/}
  case "$rel" in
    go.mod|go.sum|go.work|go.work.sum|crux/go.mod|crux/go.sum) full "$f changes the module graph" ;;
    scripts/*) full "$f is a repository script" ;;
    internal/*) full "$f is part of the shared test harness" ;;
    testdata/*|*/testdata/*) full "$f is a test fixture (fixtures are read across packages)" ;;
    *.go) ;;
    *) full "$f is not a Go source file (assets, docs and fixtures can be read by any package's tests)" ;;
  esac
  dir="$repo_root/$(dirname "$f")"
  pkg=$(awk -F'|' -v d="$dir" '$1 == d { print $2; exit }' <<<"$dir_map")
  [ -n "$pkg" ] || full "$f is not in a package of $mod_path (deleted or build-constrained package)"
  seeds="$seeds$pkg"$'\n'
  # _test.go files are never compiled into importers, so only a non-test
  # change has to be expanded to reverse dependencies.
  case "$f" in
    *_test.go) ;;
    *) rdep_seeds="$rdep_seeds$pkg"$'\n' ;;
  esac
  # Literal forms a test uses to read this file or its package directory.
  literals="$literals$(basename "$f")\""$'\n'"$(dirname "$rel")\""$'\n'
done <<<"$changed"

selected="$out.unsorted"
: > "$selected"
trap 'rm -f "$selected"' EXIT

if [ -n "$seeds" ]; then
  # Every package, test variant ("p [p.test]", "p_test [p.test]") and test
  # binary ("p.test") with its transitive deps; a line's owning package is its
  # import path with the variant/binary decoration stripped.
  graph=$(go list -test -f '{{.ImportPath}}|{{join .Deps "|"}}' ./... ./crux/... 2>/dev/null) || full "go list -test ./... ./crux/... failed"
  printf '%s' "$seeds" >> "$selected"
  awk -F'|' '
    NR == FNR { if ($0 != "") seed[$0] = 1; next }
    {
      owner = $1
      sub(/ \[.*$/, "", owner)
      sub(/\.test$/, "", owner)
      sub(/_test$/, "", owner)
      hit = (owner in seed)
      for (i = 2; !hit && i <= NF; i++) {
        d = $i
        sub(/ \[.*$/, "", d)
        if (d in seed) hit = 1
      }
      if (hit) print owner
    }
  ' <(printf '%s' "$rdep_seeds") <(printf '%s\n' "$graph") >> "$selected" || full "reverse-dependency expansion failed"

  # Text references from _test.go files (see rule 3 in the header).
  refs=$(printf '%s' "$literals" | LC_ALL=C sort -u | grep -vx '\."' || true)
  if [ -n "$refs" ]; then
    while IFS= read -r tf; do
      d="$repo_root/src/$(dirname "${tf#./}")"
      awk -F'|' -v d="$d" '$1 == d { print $2; exit }' <<<"$dir_map" >> "$selected"
    done < <(grep -rlF --include='*_test.go' -f <(printf '%s\n' "$refs") . 2>/dev/null || true)
  fi

  go list "${ALWAYS_PATTERNS[@]}" >> "$selected" 2>/dev/null || full "go list ${ALWAYS_PATTERNS[*]} failed"
fi

# Bound the answer by the package set the shards actually test.
# ./deploy/... joined that set in #28103 (the stream authproxy); keep this
# list in sync with the partition step's `go list` in v2-tests.yml.
universe=$(go list ./pkg/... ./cmd/... ./internal/... ./crux/... ./deploy/... 2>/dev/null) || full "go list of the tested package set failed"
LC_ALL=C sort -u "$selected" | grep -Fx -f <(printf '%s\n' "$universe") > "$out" || true

echo "affected-go-packages: $(grep -c . "$out" || true) of $(printf '%s\n' "$universe" | grep -c .) tested packages selected" >&2
sed 's/^/  /' "$out" >&2
