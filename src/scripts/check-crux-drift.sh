#!/usr/bin/env bash
# check-crux-drift.sh — advisory drift report between v6's in-tree Crux
# module (src/crux) and the hivecommons/crux repository (#28905).
#
# WHY: since the crux mirror retired (#23890 / crux#192) made
# hivecommons/crux the source of truth, both trees stay open for change
# ("developing Crux first is preferred but not enforced", crux README), and
# the drift guard that used to compare them was deleted with the mirror.
# Nothing on either side records whether a difference is a deliberate
# divergence or a missed port: v6 silently misses source-of-truth fixes
# (crux#260's BackgroundLoopStatus, RepeatFailureCheckShellUnavailable),
# and hivecommons/crux plus v7 silently miss v6 behaviour fixes that add no
# new symbol (the v7-sync backstop only sees undefined symbols, and only in
# the v6→crux direction).
#
# This script measures the delta instead of guessing at it. It checks out
# both trees, normalizes the one mechanical rewrite a faithful port applies
# — the module-path rewrite src/scripts/crux-publish.sh defines — by
# INVERTING it on the crux side, and reports every file that still differs,
# in both directions, as counts plus file lists.
#
# It is ADVISORY ON PURPOSE, mirroring the ruling recorded in
# .github/workflows/crux-port-reminder.yml: the port lands in a different
# repository, so no state a hive PR can carry would ever satisfy a block,
# and a red check would just sit on every crux PR until a human dismissed
# it. Drift therefore NEVER fails this script. Only operational failures do
# (an unreadable tree, a missing go.mod, a failed clone): those mean no
# measurement happened, which is worth being loud about. The scheduled
# .github/workflows/crux-drift-report.yml turns the report into a job
# summary and a comment on one standing tracking issue, so the first run
# doubles as the missing record of which diverged files are deliberate and
# which are missed ports.
#
# The rules it inverts are read from src/scripts/crux-publish.sh itself —
# the KEEP list of crux-side hand-maintained scaffolding, the module paths
# from both go.mod files, the README.md -> docs/MODULE.md mapping — so the
# detector follows the publish rules instead of duplicating them here.
#
# Usage:
#   src/scripts/check-crux-drift.sh [--hive <path>] [--crux <path>]
#                                   [--crux-url <url>] [--report-file <path>]
#                                   [--max-list <n>]
#
# --hive     a hive checkout whose src/crux is the v6 side (default: the
#            checkout this script lives in).
# --crux     a hivecommons/crux checkout (or fixture git repository); that
#            is how test-check-crux-drift.sh exercises this script without
#            the network. Default: shallow-clone --crux-url.
# --crux-url the repository to clone when --crux is not given.
# --report-file  write a bounded Markdown report there (lists capped at
#            --max-list entries). The full, uncapped report always goes to
#            stdout, so the run log holds every file.
#
# Compares the WORKING TREES of both checkouts (git ls-files decides what
# counts; untracked files are invisible, matching what a port would copy).
#
# Exit codes: 0 the comparison ran (drift or not — drift is reported, never
# fatal); 1 operational failure (unreadable tree, missing go.mod, missing
# KEEP list, failed clone); 2 usage error.
set -euo pipefail

SCRIPT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HIVE="$(cd "$SCRIPT_ROOT/.." && pwd)"
CRUX=""
CRUX_URL="https://github.com/hivecommons/crux.git"
REPORT_FILE=""
MAX_LIST=200

die_usage() {
  echo "usage: $0 [--hive <path>] [--crux <path>] [--crux-url <url>] [--report-file <path>] [--max-list <n>]" >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --hive)        [ $# -ge 2 ] || die_usage; HIVE="$2"; shift 2 ;;
    --crux)        [ $# -ge 2 ] || die_usage; CRUX="$2"; shift 2 ;;
    --crux-url)    [ $# -ge 2 ] || die_usage; CRUX_URL="$2"; shift 2 ;;
    --report-file) [ $# -ge 2 ] || die_usage; REPORT_FILE="$2"; shift 2 ;;
    --max-list)    [ $# -ge 2 ] || die_usage; MAX_LIST="$2"; shift 2 ;;
    *) die_usage ;;
  esac
done

SRC="$HIVE/src/crux"
PUBLISH="$HIVE/src/scripts/crux-publish.sh"

[ -d "$SRC" ] || { echo "::error::$SRC not found — the v6 side must be a hive checkout" >&2; exit 1; }
[ -f "$SRC/go.mod" ] || { echo "::error::$SRC/go.mod not found — the v6 side is not the crux module" >&2; exit 1; }
[ -f "$PUBLISH" ] || { echo "::error file=src/scripts/crux-publish.sh::not found — the KEEP list and rewrite rules are read from it" >&2; exit 1; }

# ── The KEEP list: crux-side hand-maintained scaffolding ───────────────────
# Parsed out of crux-publish.sh so this detector follows the publish rules
# rather than duplicating them: whatever a publish run would not touch is
# not drift when it differs. .git never appears in ls-files; .hive-sync is
# the retired mirror's bookkeeping file and is ignored the same way.
KEEP_RAW="$(grep -m1 -E '^KEEP=\(' "$PUBLISH" || true)"
KEEP_RAW="${KEEP_RAW#KEEP=(}"
KEEP_RAW="${KEEP_RAW%)}"
[ -n "${KEEP_RAW// /}" ] || { echo "::error file=src/scripts/crux-publish.sh::no KEEP=(...) list found — the scaffolding exclusions are unreadable, so the trees cannot be compared against a guessed rule" >&2; exit 1; }
KEEP="$(printf '%s\n' ".git" ".hive-sync" $KEEP_RAW | sort -u)"

kept() {
  case "$KEEP" in
    "$1")              return 0 ;;
    "$1"$'\n'*)        return 0 ;;
    *$'\n'"$1")        return 0 ;;
    *$'\n'"$1"$'\n'*)  return 0 ;;
    *)                 return 1 ;;
  esac
}

# ── Materialize the crux side ──────────────────────────────────────────────

CRUX_REPO=""
CRUX_OWNED=0
cleanup_repo() { [ "$CRUX_OWNED" -eq 1 ] && [ -n "$CRUX_REPO" ] && [ -d "$CRUX_REPO" ] && rm -rf "$CRUX_REPO" || true; }
trap cleanup_repo EXIT

if [ -n "$CRUX" ]; then
  [ -d "$CRUX" ] || { echo "::error::--crux $CRUX is not a directory" >&2; exit 1; }
  CRUX_REPO="$(cd "$CRUX" && pwd)"
else
  CRUX_REPO="$(mktemp -d)"
  CRUX_OWNED=1
  if ! git clone --quiet --depth 1 "$CRUX_URL" "$CRUX_REPO"; then
    echo "could not clone $CRUX_URL — the drift cannot be measured without it" >&2
    exit 1
  fi
fi

[ -f "$CRUX_REPO/go.mod" ] || { echo "::error file=$CRUX_REPO/go.mod::not found — the crux side is not the crux repository" >&2; exit 1; }

# ── The module-path rewrite, derived not hardcoded ─────────────────────────
# crux-publish.sh step 4 rewrites OLD_MODULE (v6's nested module) to
# NEW_MODULE (the public module) on the way OUT; a faithful port applies the
# same rewrite, so the comparison inverts it on the crux side. Deriving both
# from the go.mod files means a module rename on either side fails loudly
# instead of silently passing every file.
OLD_MODULE="$(awk '/^module / && !seen { print $2; seen = 1 }' "$SRC/go.mod")"
NEW_MODULE="$(awk '/^module / && !seen { print $2; seen = 1 }' "$CRUX_REPO/go.mod")"
if [ -z "$OLD_MODULE" ] || [ -z "$NEW_MODULE" ] || [ "$OLD_MODULE" = "$NEW_MODULE" ]; then
  echo "::error::could not derive the module-path rewrite (v6 '$OLD_MODULE', crux '$NEW_MODULE') — refusing to compare against a guessed rule" >&2
  exit 1
fi

hive_sha="$(git -C "$HIVE" rev-parse HEAD 2>/dev/null || echo unknown)"
crux_sha="$(git -C "$CRUX_REPO" rev-parse HEAD 2>/dev/null || echo unknown)"

# ── Path and content mapping (the inverse of crux-publish.sh) ──────────────
# Step 3 of the publish copies src/crux/<path> to <path> at the crux root,
# except src/crux/README.md which lands as docs/MODULE.md behind a sync
# header. map_path inverts that; normalize_crux_file inverts step 4 (and the
# MODULE.md header/link rewrites) on the content, turning a crux file into
# the hive shape so the comparison sees only substantive differences.
map_path() {
  case "$1" in
    docs/MODULE.md) echo "src/crux/README.md" ;;
    *)              echo "src/crux/$1" ;;
  esac
}

normalize_crux_file() {
  local p="$1" f="$2"
  case "$p" in
    go.mod)
      sed -e "s#^module ${NEW_MODULE}\$#module ${OLD_MODULE}#" "$f"
      ;;
    *.go)
      # Quote-anchored, exactly the inverse of the publish rewrite: a
      # hypothetical "...cruxfoo" import must not be mangled either way.
      sed -e "s#\"${NEW_MODULE}/#\"${OLD_MODULE}/#g" -e "s#\"${NEW_MODULE}\"#\"${OLD_MODULE}\"#g" "$f"
      ;;
    Makefile)
      sed -e "s#${NEW_MODULE}#${OLD_MODULE}#g" "$f"
      ;;
    docs/MODULE.md)
      # Invert the three MODULE.md rewrites: the module path, the
      # ../docs/ links re-anchored to a sha-pinned hive URL (any sha — the
      # pin moves with each sync), and the two-line sync header the publish
      # prepends (header plus a blank line). GNU sed's `.` crosses the
      # newline N joins, so `s/^.*\n//` strips exactly the header line; the
      # `d` branch drops header AND blank line together, which is what a
      # faithful publish always wrote.
      sed -e "s#${NEW_MODULE}#${OLD_MODULE}#g" \
          -e "s#](https://github.com/hivecommons/hive/blob/[0-9a-f]\{40\}/src/docs/#](../docs/#g" "$f" \
        | sed -e '1{ /^<!-- Synced from /{ N; /\n$/{ d; }; s/^.*\n//; } }'
      ;;
    *)
      cat "$f"
      ;;
  esac
}

# ── Compare ────────────────────────────────────────────────────────────────

ident=0
div_non_test_go=()
div_test_go=()
div_other=()
v6_only=()
crux_only_go=()
crux_only_other=()

# crux-side pass: every tracked file outside the KEEP scaffolding.
while IFS= read -r f; do
  [ -n "$f" ] || continue
  kept "${f%%/*}" && continue
  hive_path="$(map_path "$f")"
  if [ ! -f "$HIVE/$hive_path" ]; then
    case "$f" in
      *.go) crux_only_go+=("$f") ;;
      *)    crux_only_other+=("$f") ;;
    esac
    continue
  fi
  if cmp -s <(normalize_crux_file "$f" "$CRUX_REPO/$f") "$HIVE/$hive_path"; then
    ident=$((ident + 1))
  else
    case "$f" in
      *_test.go) div_test_go+=("$f") ;;
      *.go)      div_non_test_go+=("$f") ;;
      *)         div_other+=("$f") ;;
    esac
  fi
done < <(git -C "$CRUX_REPO" ls-files | LC_ALL=C sort)

# v6-side pass: every tracked src/crux file no crux file maps to. This is
# the direction nothing watched before #28905: a v6 change that was never
# ported, or a file crux dropped.
declare -A covered=()
while IFS= read -r f; do
  [ -n "$f" ] || continue
  kept "${f%%/*}" && continue
  covered["$(map_path "$f")"]=1
done < <(git -C "$CRUX_REPO" ls-files)
while IFS= read -r f; do
  [ -n "$f" ] || continue
  [ -n "${covered[$f]:-}" ] || v6_only+=("${f#src/crux/}")
done < <(git -C "$HIVE" ls-files -- src/crux | LC_ALL=C sort)

div_total=$(( ${#div_non_test_go[@]} + ${#div_test_go[@]} + ${#div_other[@]} ))
crux_only_total=$(( ${#crux_only_go[@]} + ${#crux_only_other[@]} ))
drift_total=$(( div_total + ${#v6_only[@]} + crux_only_total ))

# ── Report ─────────────────────────────────────────────────────────────────
# Bounded for the report file (default 200 entries per list), uncapped on
# stdout so the run log always holds every file. A list section is only
# printed when it has entries; the counts above are the whole story when it
# does not.

list_section() {
  # list_section TITLE CAP entries…
  # No `printf | head` here: under pipefail, head's early exit can SIGPIPE
  # the writer and turn a long list into a pipeline failure (the same trap
  # check-buzzsaw-pin.sh documents).
  local title="$1" cap="$2"
  shift 2
  local total=$#
  [ "$total" -gt 0 ] || return 0
  echo
  echo "### $title"
  echo '```'
  local n=0
  for entry in "$@"; do
    n=$((n + 1))
    if [ "$cap" -gt 0 ] && [ "$n" -gt "$cap" ]; then
      echo "… and $(( total - cap )) more (full list in this run's log)"
      break
    fi
    printf '%s\n' "$entry"
  done
  echo '```'
}

emit_report() {
  local cap="$1"
  {
    echo "## Crux drift report: v6 \`src/crux\` vs hivecommons/crux"
    echo
    echo "Compared v6 \`src/crux\` at \`${hive_sha}\` with hivecommons/crux at \`${crux_sha}\`, after inverting the module-path rewrite \`src/scripts/crux-publish.sh\` applies (\`${NEW_MODULE}\` → \`${OLD_MODULE}\`) and excluding crux's hand-maintained scaffolding (the KEEP list in \`crux-publish.sh\`)."
    echo
    echo "- identical after the rewrite: ${ident}"
    echo "- diverged beyond the rewrite: ${div_total} (${#div_non_test_go[@]} non-test Go, ${#div_test_go[@]} test Go, ${#div_other[@]} other)"
    echo "- only in hivecommons/crux (v6 \`src/crux\` lacks them): ${crux_only_total} (${#crux_only_go[@]} Go, ${#crux_only_other[@]} non-Go)"
    echo "- only in v6 \`src/crux\` (hivecommons/crux lacks them): ${#v6_only[@]}"
    list_section "Diverged beyond the rewrite — non-test Go" "$cap" "${div_non_test_go[@]}"
    list_section "Diverged beyond the rewrite — test Go" "$cap" "${div_test_go[@]}"
    list_section "Diverged beyond the rewrite — other files" "$cap" "${div_other[@]}"
    list_section "Only in hivecommons/crux — Go (missed reverse ports unless deliberate)" "$cap" "${crux_only_go[@]}"
    list_section "Only in hivecommons/crux — non-Go (crux-side scaffolding or testdata unless deliberate)" "$cap" "${crux_only_other[@]}"
    list_section "Only in v6 src/crux (missed ports unless deliberate)" "$cap" "${v6_only[@]}"
  }
}

emit_report 0

if [ -n "$REPORT_FILE" ]; then
  emit_report "$MAX_LIST" > "$REPORT_FILE"
fi

echo
echo "drift-total: ${drift_total} (${div_total} diverged, ${crux_only_total} crux-only, ${#v6_only[@]} v6-only; advisory — never a gate, see .github/workflows/crux-drift-report.yml)"
