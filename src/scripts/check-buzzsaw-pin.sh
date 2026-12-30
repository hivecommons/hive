#!/usr/bin/env bash
# check-buzzsaw-pin.sh — drift gate over the pinned buzzsaw merge queue
# contract (#28857).
#
# WHY: src/pkg/forge/testdata/buzzsaw/ is a hand-maintained copy of buzzsaw's
# merge queue contract, fake and conformance suite, pinned to one buzzsaw
# commit in PIN.md. Every QueueForge adapter (GitHub, GitLab, Gitea, Forgejo)
# is conformance-tested against that copy (queue_conformance_test.go), so a
# copy that no longer matches its pin — a local edit, or an unfaithful
# re-copy — silently redefines the contract all four adapters are held to,
# and nothing failed red. PIN.md's maintenance procedure was purely manual:
# "change buzzsaw, then re-copy and bump the commit above."
#
# Two verdicts, deliberately different:
#
#   verify  the copy does not match its pin            -> exit 1, a defect in
#           THIS repository that fails the pull request that caused it.
#   watch   buzzsaw main has moved past the pinned commit, or published a
#           newer tag                                 -> reported (stdout and
#           --drift-file), exit 0. Upstream movement is not something a hive
#           PR can fix; the scheduled run of
#           .github/workflows/buzzsaw-pin-check.yml files it as an issue so
#           the re-copy is prompted instead of remembered.
#
# The mapping (which local file mirrors which upstream path) and the single
# allowed difference (the import-path rewrite) are read from PIN.md itself,
# so the gate follows the pin file instead of duplicating it here. The
# rewrite is derived, not hardcoded: buzzsaw's module path comes from the
# pinned commit's go.mod, hive's from src/go.mod, and the copy's location
# relative to it, so a module rename on either side fails loudly instead of
# silently passing every file.
#
# Usage:
#   src/scripts/check-buzzsaw-pin.sh [--upstream <git-url-or-local-path>]
#                                    [--pin-file <path>] [--copy-root <path>]
#                                    [--go-mod <path>] [--default-branch <name>]
#                                    [--drift-file <path>]
#
# --upstream accepts a local path to a buzzsaw checkout (or fixture git
# repository); that is how test-check-buzzsaw-pin.sh exercises this script
# without the network. --default-branch overrides the branch whose HEAD the
# watch compares with the pin (default: the upstream's origin/HEAD, else
# main).
#
# Exit codes: 0 the copy matches its pin (upstream drift, if any, is only
# reported), 1 it does not — or the pin file is unreadable or
# self-inconsistent, 2 usage error.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
UPSTREAM="https://github.com/hivecommons/buzzsaw.git"
PIN_FILE="${ROOT}/src/pkg/forge/testdata/buzzsaw/PIN.md"
COPY_ROOT="${ROOT}/src/pkg/forge/testdata/buzzsaw"
GO_MOD="${ROOT}/src/go.mod"
DEFAULT_BRANCH=""
DRIFT_FILE=""

die_usage() {
  echo "usage: $0 [--upstream <git-url-or-path>] [--pin-file <path>] [--copy-root <path>] [--go-mod <path>] [--default-branch <name>] [--drift-file <path>]" >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --upstream)        [ $# -ge 2 ] || die_usage; UPSTREAM="$2"; shift 2 ;;
    --pin-file)        [ $# -ge 2 ] || die_usage; PIN_FILE="$2"; shift 2 ;;
    --copy-root)       [ $# -ge 2 ] || die_usage; COPY_ROOT="$2"; shift 2 ;;
    --go-mod)          [ $# -ge 2 ] || die_usage; GO_MOD="$2"; shift 2 ;;
    --default-branch)  [ $# -ge 2 ] || die_usage; DEFAULT_BRANCH="$2"; shift 2 ;;
    --drift-file)      [ $# -ge 2 ] || die_usage; DRIFT_FILE="$2"; shift 2 ;;
    *) die_usage ;;
  esac
done

# Everything below reports through one failure flag so a run names EVERY
# drifted file, not just the first.
fail=0

rel() { printf '%s' "${1#"$ROOT"/}"; }

# contains_line LIST NEEDLE — exact-line membership in a newline-separated
# list. Deliberately not `printf | grep -qFx`: under pipefail, grep -q's
# early exit can SIGPIPE the writer and turn a match into a pipeline
# failure.
contains_line() {
  case "$1" in
    "$2")            return 0 ;;
    "$2"$'\n'*)      return 0 ;;
    *$'\n'"$2")      return 0 ;;
    *$'\n'"$2"$'\n'*) return 0 ;;
    *)               return 1 ;;
  esac
}

# ── The pin ────────────────────────────────────────────────────────────────

if [ ! -f "$PIN_FILE" ]; then
  echo "::error file=$(rel "$PIN_FILE")::pin file not found" >&2
  exit 1
fi

# The commit line carries prose after the SHA ("main after #82 and #83; the
# next buzzsaw tag ..."); only the leading 40-hex token is the pin.
PIN_SHA=""
while IFS= read -r line; do
  if [[ $line =~ ^Commit:[[:space:]]+([0-9a-f]{40}) ]]; then
    PIN_SHA="${BASH_REMATCH[1]}"
    break
  fi
done < "$PIN_FILE"
if [ -z "$PIN_SHA" ]; then
  echo "::error file=$(rel "$PIN_FILE")::no 'Commit: <40-hex sha>' line — the pin is unreadable, so the copy cannot be verified against anything" >&2
  exit 1
fi

# ── The mapping table ──────────────────────────────────────────────────────
# Rows look like:
#   | `forge/forge.go` | `internal/mergeq/forge/forge.go` |
#   | `fake/fake.go`, `fake/support.go` | `internal/mergeq/fake/` |
# The last backticked token of a row is the upstream path (a trailing slash
# means a directory whose files pair with the row's local files by basename);
# every earlier token is a local path relative to the copy root.
declare -a ROW_UP=() ROW_LOCALS=()
while IFS= read -r row; do
  tokens=()
  while IFS= read -r tok; do
    tokens+=("$tok")
  done < <(printf '%s\n' "$row" | grep -oE '`[^`]+`' | tr -d '`')
  [ "${#tokens[@]}" -ge 2 ] || continue
  up="${tokens[${#tokens[@]}-1]}"
  locals="${tokens[0]}"
  for ((i = 1; i < ${#tokens[@]} - 1; i++)); do
    locals+=$'\n'"${tokens[i]}"
  done
  ROW_UP+=("$up")
  ROW_LOCALS+=("$locals")
done < <(grep -E '^\|' "$PIN_FILE")

if [ "${#ROW_UP[@]}" -eq 0 ]; then
  echo "::error file=$(rel "$PIN_FILE")::the mapping table lists no local/upstream file pairs" >&2
  exit 1
fi

ALL_LOCALS="${ROW_LOCALS[0]}"
for ((r = 1; r < ${#ROW_LOCALS[@]}; r++)); do
  ALL_LOCALS+=$'\n'"${ROW_LOCALS[r]}"
done

# ── Materialize buzzsaw at the pin ─────────────────────────────────────────

UP_REPO=""
# Remove only the clone this script made. A --upstream the caller passed as
# a local path is the caller's directory and must survive the run — that is
# how the hermetic test suite reuses one fixture across many invocations.
cleanup_repo() { [ "${UP_REPO_OWNED:-0}" -eq 1 ] && [ -n "$UP_REPO" ] && [ -d "$UP_REPO" ] && rm -rf "$UP_REPO" || true; }
trap cleanup_repo EXIT

if [ -d "$UPSTREAM" ]; then
  UP_REPO="$(cd "$UPSTREAM" && pwd)"
  UP_REPO_OWNED=0
else
  UP_REPO="$(mktemp -d)"
  UP_REPO_OWNED=1
  if ! git clone --quiet "$UPSTREAM" "$UP_REPO"; then
    echo "could not clone $UPSTREAM — the pin cannot be verified without it" >&2
    exit 1
  fi
fi

upgit() { git -C "$UP_REPO" "$@"; }

# A pin on a still-live branch is reachable from the default branch after a
# clone; one whose branch was deleted or rewritten needs an explicit fetch.
if ! upgit cat-file -e "${PIN_SHA}^{commit}" 2>/dev/null; then
  if [ "$UP_REPO_OWNED" -ne 1 ] || ! upgit fetch --quiet origin "$PIN_SHA"; then
    echo "::error file=$(rel "$PIN_FILE")::commit $PIN_SHA does not exist in $UPSTREAM — the pin points at nothing, re-copy from a commit that does and bump PIN.md" >&2
    exit 1
  fi
fi

# ── The one allowed difference: the import-path rewrite ────────────────────

HIVE_MODULE="$(awk '/^module / && !seen { print $2; seen = 1 }' "$GO_MOD")"
UP_MODULE="$(upgit show "${PIN_SHA}:go.mod" | awk '/^module / && !seen { print $2; seen = 1 }')"
SRC_DIR="$(cd "$(dirname "$GO_MOD")" && pwd)"
COPY_ABS="$(cd "$COPY_ROOT" && pwd)"
COPY_REL="$(realpath --relative-to="$SRC_DIR" "$COPY_ABS")"
# The copy must live inside the Go module for the rewrite to be expressible.
copy_outside=0
case "$COPY_REL" in
  ../*|*/../*|..) copy_outside=1 ;;
esac
if [ -z "$HIVE_MODULE" ] || [ -z "$UP_MODULE" ] || [ "$COPY_REL" = "." ] || [ "$copy_outside" -ne 0 ]; then
  echo "::error::could not derive the import-path rewrite (hive module '$HIVE_MODULE', buzzsaw module '$UP_MODULE', copy '$COPY_REL' relative to $(rel "$SRC_DIR")) — refusing to verify against a guessed rule" >&2
  exit 1
fi
# PIN.md: "The files are verbatim except the import paths, which point at
# this directory." Upstream internal/mergeq packages become packages of the
# copy, under hive's module.
rewrite="s#${UP_MODULE}/internal/mergeq#${HIVE_MODULE}/${COPY_REL}#g"

# ── Verify every mapped pair ───────────────────────────────────────────────

verify_pair() {
  local lpath="$1" upath="$2"
  local lfile="${COPY_ROOT}/${lpath}"
  if ! upgit cat-file -e "${PIN_SHA}:${upath}" 2>/dev/null; then
    echo "::error file=$(rel "$PIN_FILE")::mapping names upstream path '${upath}' which does not exist at the pinned commit $PIN_SHA" >&2
    fail=1
    return
  fi
  if [ ! -f "$lfile" ]; then
    echo "::error file=$(rel "$COPY_ROOT")/${lpath}::mapped to buzzsaw ${upath} but missing from the copy — re-copy it from buzzsaw at $PIN_SHA (see PIN.md)" >&2
    fail=1
    return
  fi
  if ! diff -u <(upgit show "${PIN_SHA}:${upath}" | sed -e "$rewrite") "$lfile"; then
    echo "::error file=$(rel "$lfile")::does not match buzzsaw ${upath} at the pinned commit ${PIN_SHA} (only the import-path rewrite is allowed; see PIN.md)" >&2
    fail=1
  fi
}

for ((r = 0; r < ${#ROW_UP[@]}; r++)); do
  upath="${ROW_UP[r]}"
  # Split the row's local cell back into an array.
  row_locals=()
  while IFS= read -r l; do
    [ -n "$l" ] && row_locals+=("$l")
  done <<< "${ROW_LOCALS[r]}"
  case "$upath" in
    */)
      # Directory row: each local file pairs, by basename, with a file the
      # upstream directory holds at the pin. Upstream files the row does
      # not list are deliberately NOT drift: the table is the pin's record
      # of what is copied, and it excludes buzzsaw's own _test.go files —
      # testdata/ is invisible to the go tool, so one would never compile
      # here. A row local with no upstream counterpart IS drift: the
      # mapping names something the pin does not have.
      up_files=()
      while IFS= read -r upfile; do
        [ -n "$upfile" ] && up_files+=("$upfile")
      done < <(upgit ls-tree -r --name-only "$PIN_SHA" -- "${upath}")
      for upfile in "${up_files[@]}"; do
        base="${upfile##*/}"
        for l in "${row_locals[@]}"; do
          if [ "${l##*/}" = "$base" ]; then
            verify_pair "$l" "$upfile"
          fi
        done
      done
      for l in "${row_locals[@]}"; do
        base="${l##*/}"
        found=0
        for upfile in "${up_files[@]}"; do
          [ "${upfile##*/}" = "$base" ] && found=1
        done
        if [ "$found" -ne 1 ]; then
          echo "::error file=$(rel "$PIN_FILE")::mapping row lists ${l} but upstream directory ${upath} holds no ${base} at the pin" >&2
          fail=1
        fi
      done
      ;;
    *)
      if [ "${#row_locals[@]}" -ne 1 ]; then
        echo "::error file=$(rel "$PIN_FILE")::mapping row lists ${#row_locals[@]} local files for the single upstream file ${upath}; a file row maps exactly one" >&2
        fail=1
        continue
      fi
      verify_pair "${row_locals[0]}" "$upath"
      ;;
  esac
done

# ── Every file in the copy must be mapped ──────────────────────────────────
# A file that sits beside the pinned copy but in no mapping row is invisible
# to the verify above and to the conformance suite's idea of what is pinned.
while IFS= read -r f; do
  [ -n "$f" ] || continue
  lrel="${f#"$COPY_ROOT"/}"
  [ "$lrel" = "PIN.md" ] && continue
  if ! contains_line "$ALL_LOCALS" "$lrel"; then
    echo "::error file=$(rel "$f")::sits in the pinned copy but no PIN.md mapping row lists it — map it or remove it" >&2
    fail=1
  fi
done < <(find "$COPY_ROOT" -type f | sort)

if [ "$fail" -ne 0 ]; then
  echo "The pinned copy does not match its pin ($PIN_SHA). Do not edit the files under $(rel "$COPY_ROOT") by hand: change buzzsaw, then re-copy and bump the commit in PIN.md, as its own procedure says." >&2
  exit 1
fi
echo "The pinned copy matches buzzsaw $PIN_SHA exactly (modulo the PIN.md import-path rewrite)."

# ── Watch: has buzzsaw moved past the pin? ─────────────────────────────────
# Report only, never fatal: no hive PR can make buzzsaw main younger, and a
# red PR check for an upstream commit would just sit there. The scheduled
# buzzsaw-pin-check workflow turns this report into an issue.

if [ -z "$DEFAULT_BRANCH" ]; then
  DEFAULT_BRANCH="$(upgit symbolic-ref --short refs/remotes/origin/HEAD 2>/dev/null | sed 's#^origin/##' || true)"
  [ -n "$DEFAULT_BRANCH" ] || DEFAULT_BRANCH="main"
fi

HEAD_SHA=""
for ref in "refs/remotes/origin/${DEFAULT_BRANCH}" "refs/heads/${DEFAULT_BRANCH}"; do
  if HEAD_SHA="$(upgit rev-parse --verify --quiet "$ref")"; then
    break
  fi
  HEAD_SHA=""
done

drift=""
if [ -z "$HEAD_SHA" ]; then
  echo "note: could not resolve buzzsaw's '$DEFAULT_BRANCH' HEAD; the upstream watch is skipped" >&2
elif [ "$HEAD_SHA" != "$PIN_SHA" ]; then
  subject="$(upgit log -1 --format=%s "$HEAD_SHA")"
  if upgit merge-base --is-ancestor "$PIN_SHA" "$HEAD_SHA"; then
    drift="- buzzsaw main has moved past the pinned commit: pin \`$PIN_SHA\`, main is now at \`$HEAD_SHA\` (${subject})."$'\n'
  else
    drift="- buzzsaw main no longer contains the pinned commit \`$PIN_SHA\` (main is at \`$HEAD_SHA\`, ${subject}): the pin's commit was rewritten away or deleted."
  fi
fi

latest_tag="$(upgit for-each-ref --sort=-v:refname --count=1 --format='%(refname:short)' refs/tags)"
if [ -n "$latest_tag" ]; then
  tag_sha="$(upgit rev-parse --quiet "${latest_tag}^{commit}" || true)"
  if [ "$tag_sha" != "$PIN_SHA" ]; then
    drift+="- the newest buzzsaw tag is \`$latest_tag\` (\`$tag_sha\`), not the pinned commit; buzzsaw's design (buzzsaw docs/design-merge-queue.md section 3) pins this copy to a tag, so land the pin on it when re-copying."$'\n'
  fi
fi

if [ -n "$drift" ]; then
  echo "Upstream drift (report only — the copy still matches its pin):"
  printf '%s' "$drift"
  if [ -n "$DRIFT_FILE" ]; then
    printf '%s' "$drift" > "$DRIFT_FILE"
  fi
else
  echo "buzzsaw is at the pinned commit $PIN_SHA; nothing to re-copy."
  if [ -n "$DRIFT_FILE" ]; then
    : > "$DRIFT_FILE"
  fi
fi
