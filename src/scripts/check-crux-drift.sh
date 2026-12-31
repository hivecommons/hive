#!/usr/bin/env bash
# check-crux-drift.sh — advisory drift report between v6's in-tree Crux
# module (src/crux) and the hivecommons/crux repository (#28905).
#
# WHY: since the crux mirror retired (#23890 / crux#192) made
# hivecommons/crux the source of truth, both trees stay open for change
# ("developing Crux first is preferred but not enforced", crux README).
# hivecommons/crux has measured the delta daily since 2026-12-29: its
# v6-drift workflow (crux#478) rewrites v6's src/crux the way the sync's
# ports do and rows every divergent path in a crux-side tracking issue.
# What that report cannot give the hive side is a report that lives here:
# a v6 contributor or release cutter watching this repository sees none of
# it. This script is the hive-side mirror of the same comparison, so the
# drift is also measured where v6 development happens — feeding the counts
# and file lists to .github/workflows/crux-drift-report.yml as a job
# summary, and (scheduled and dispatch lanes only) as a comment on one
# standing hive-side tracking issue that records which diverged files are
# deliberate and which are missed ports.
#
# It checks out both trees, normalizes the mechanical rewrites a faithful
# port applies, and reports every file that still differs, in both
# directions, as counts plus file lists. The module-path rewrite
# src/scripts/crux-publish.sh defines is applied FORWARD on the v6 side
# (exactly what a publish run does on the way out); only the parts of a
# publish no v6 tree can carry — the docs/MODULE.md sync header and its
# sha-pinned hive URLs, which name the sync's commit — are inverted on the
# crux side.
#
# It is ADVISORY ON PURPOSE, mirroring the ruling recorded in
# .github/workflows/crux-port-reminder.yml: the port lands in a different
# repository, so no state a hive PR can carry would ever satisfy a block,
# and a red check would just sit on every crux PR until a human dismissed
# it. Drift therefore NEVER fails this script. Only operational failures do
# (an unreadable tree, a missing go.mod, a failed clone): those mean no
# measurement happened, which is worth being loud about. The scheduled
# .github/workflows/crux-drift-report.yml turns the report into a job
# summary and a comment on one standing tracking issue, which becomes the
# hive-side record of which diverged files are deliberate and which are
# missed ports.
#
# The rules it mirrors: the KEEP list of crux-side hand-maintained
# scaffolding is parsed out of src/scripts/crux-publish.sh, and both module
# paths are read from the two go.mod files, so those follow the sources
# instead of being duplicated here. The README.md -> docs/MODULE.md mapping
# (the path move, the sync header, the ../docs/ link re-anchoring) and the
# rsync basename excludes (a nested README.md is un-portable) are the
# exception: they mirror crux-publish.sh steps 3-4 by hand, and a publish
# rewrite that changed them would have to change this script with it.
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
# fatal); 1 operational failure (unreadable or non-git tree, missing go.mod,
# missing or multi-line KEEP list, a module path that is not a plain go
# module path, failed clone); 2 usage error.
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

case "$MAX_LIST" in
  ''|*[!0-9]*) echo "::error::--max-list must be a non-negative integer, got '$MAX_LIST'" >&2; exit 2 ;;
esac

SRC="$HIVE/src/crux"
PUBLISH="$HIVE/src/scripts/crux-publish.sh"

[ -d "$SRC" ] || { echo "::error::$SRC not found — the v6 side must be a hive checkout" >&2; exit 1; }
[ -f "$SRC/go.mod" ] || { echo "::error::$SRC/go.mod not found — the v6 side is not the crux module" >&2; exit 1; }
[ -f "$PUBLISH" ] || { echo "::error file=src/scripts/crux-publish.sh::not found — the KEEP list and rewrite rules are read from it" >&2; exit 1; }
# git ls-files decides what counts on both sides; a tree it cannot read
# would silently compare against nothing (every count 0), so it is an
# operational failure, not an empty answer.
git -C "$HIVE" rev-parse --is-inside-work-tree >/dev/null 2>&1 || {
  echo "::error::$HIVE is not a git work tree — the v6 side's tracked files cannot be listed" >&2
  exit 1
}

# ── The KEEP list: crux-side hand-maintained scaffolding ───────────────────
# Parsed out of crux-publish.sh so this detector follows the publish rules
# rather than duplicating them: whatever a publish run would not touch is
# not drift when it differs. The parser reads the single KEEP=(...) line;
# a list reformatted across lines would be silently truncated, so that is
# an operational failure too. .git never appears in ls-files; .hive-sync is
# the retired mirror's bookkeeping file and is ignored the same way.
KEEP_LINE="$(grep -m1 -E '^KEEP=\(' "$PUBLISH" || true)"
if [ -z "$KEEP_LINE" ]; then
  echo "::error file=src/scripts/crux-publish.sh::no KEEP=(...) list found — the scaffolding exclusions are unreadable, so the trees cannot be compared against a guessed rule" >&2
  exit 1
fi
case "$KEEP_LINE" in
  *\)*) ;;
  *) echo "::error file=src/scripts/crux-publish.sh::the KEEP=(...) list spans more than one line — this parser reads a single line and the exclusions would be silently truncated; reformat the list onto one line or extend the parser" >&2
     exit 1 ;;
esac
KEEP_RAW="${KEEP_LINE#KEEP=(}"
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
git -C "$CRUX_REPO" rev-parse --is-inside-work-tree >/dev/null 2>&1 || {
  echo "::error file=$CRUX_REPO::not a git work tree — the crux side's tracked files cannot be listed" >&2
  exit 1
}

# ── The module-path rewrite, derived not hardcoded ─────────────────────────
# crux-publish.sh step 4 rewrites OLD_MODULE (v6's nested module) to
# NEW_MODULE (the public module) on the way OUT; a faithful port applies the
# same rewrite, so the comparison applies it forward to the v6 side.
# Deriving both from the go.mod files means a module rename on either side
# fails loudly instead of silently passing every file.
OLD_MODULE="$(awk '/^module / && !seen { print $2; seen = 1 }' "$SRC/go.mod")"
NEW_MODULE="$(awk '/^module / && !seen { print $2; seen = 1 }' "$CRUX_REPO/go.mod")"
if [ -z "$OLD_MODULE" ] || [ -z "$NEW_MODULE" ] || [ "$OLD_MODULE" = "$NEW_MODULE" ]; then
  echo "::error::could not derive the module-path rewrite (v6 '$OLD_MODULE', crux '$NEW_MODULE') — refusing to compare against a guessed rule" >&2
  exit 1
fi

# Both module paths are interpolated into the sed scripts below, and the
# crux side's go.mod is external content this script clones and parses on
# every run: a module token carrying sed syntax ('#' closes the s-delimiter
# and opens a comment, ';' ends a command, 'e' executes the result through
# sh, '&' and '\' are replacement metacharacters) would not just mangle the
# comparison but inject sed commands — e.g. a crux go.mod line
#   module m#id>/tmp/pwned#e;
# makes the Makefile-case script parse as s#m#id>/tmp/pwned#e plus a
# comment, and GNU sed's `e` flag runs the substituted line as a shell
# command. Real go module paths are built from letters, digits, '.', '-',
# '_' and '/' only, so anything else is refused as an operational failure
# rather than trusted to be inert.
for m in "$OLD_MODULE" "$NEW_MODULE"; do
  case "$m" in
    *[!A-Za-z0-9._/-]*)
      echo "::error::module path '$m' (v6 '$OLD_MODULE', crux '$NEW_MODULE') contains characters no go module path uses — refusing to build sed rewrites from it" >&2
      exit 1
      ;;
  esac
done

hive_sha="$(git -C "$HIVE" rev-parse HEAD 2>/dev/null || echo unknown)"
crux_sha="$(git -C "$CRUX_REPO" rev-parse HEAD 2>/dev/null || echo unknown)"

# ── Path and content mapping (mirroring crux-publish.sh) ───────────────────
# Step 3 of the publish copies src/crux/<path> to <path> at the crux root,
# except src/crux/README.md which lands as docs/MODULE.md behind a sync
# header. map_path inverts that. On the content, each side is normalized
# the way that is exact for it:
#
# - the v6 side FORWARD, applying exactly the rewrites crux-publish.sh
#   step 4 applies on the way out. Forward is the only exact direction
#   for the module path: the publish rewrites only the OLD path (its sed
#   is grep-gated on files that contain it), so a v6 file that already
#   carries the public path in a quoted string — an instrumentation name
#   like "github.com/hivecommons/crux/sandbox/substratebroker" — is
#   copied to crux UNCHANGED. Inverting on the crux side instead would
#   rewrite those occurrences back to the hive path and report the
#   byte-identical port as diverged forever; forward normalization makes
#   both compare equal.
# - the crux side only where a publish writes something no v6 tree can
#   carry: the docs/MODULE.md sync header and the sha-pinned hive URLs
#   its ../docs/ links are re-anchored to (the sha moves with every
#   sync). Those are inverted on the crux side.
map_path() {
  case "$1" in
    docs/MODULE.md) echo "src/crux/README.md" ;;
    *)              echo "src/crux/$1" ;;
  esac
}

normalize_hive_file() {
  local p="$1" f="$2"
  case "$p" in
    go.mod)
      sed -e "s#^module ${OLD_MODULE}\$#module ${NEW_MODULE}#" "$f"
      ;;
    *.go)
      # Quote-anchored, exactly the publish rewrite: a hypothetical
      # "...cruxfoo" import must not be mangled either way.
      sed -e "s#\"${OLD_MODULE}/#\"${NEW_MODULE}/#g" -e "s#\"${OLD_MODULE}\"#\"${NEW_MODULE}\"#g" "$f"
      ;;
    Makefile)
      sed -e "s#${OLD_MODULE}#${NEW_MODULE}#g" "$f"
      ;;
    docs/MODULE.md)
      # The content half of the README.md -> docs/MODULE.md mapping: the
      # publish rewrites the module path in the moved file. The sync
      # header and the ../docs/ link re-anchoring stay crux-side (below):
      # both name the sync's hive sha, which no v6 tree can predict.
      sed -e "s#${OLD_MODULE}#${NEW_MODULE}#g" "$f"
      ;;
    *)
      cat "$f"
      ;;
  esac
}

normalize_crux_file() {
  local p="$1" f="$2"
  case "$p" in
    docs/MODULE.md)
      # Invert only what no v6 tree can carry: the ../docs/ links
      # re-anchored to a sha-pinned hive URL (any sha — the pin moves
      # with each sync) and the two-line sync header the publish prepends
      # (header plus a blank line). GNU sed's `.` crosses the newline N
      # joins, so `s/^.*\n//` strips exactly the header line; the `d`
      # branch drops header AND blank line together, which is what a
      # faithful publish always wrote.
      sed -e "s#](https://github.com/hivecommons/hive/blob/[0-9a-f]\{40\}/src/docs/#](../docs/#g" "$f" \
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
  if cmp -s <(normalize_crux_file "$f" "$CRUX_REPO/$f") <(normalize_hive_file "$f" "$HIVE/$hive_path"); then
    ident=$((ident + 1))
  else
    case "$f" in
      *_test.go) div_test_go+=("$f") ;;
      *.go)      div_non_test_go+=("$f") ;;
      *)         div_other+=("$f") ;;
    esac
  fi
done < <(git -C "$CRUX_REPO" ls-files | LC_ALL=C sort)

# v6-side pass: every tracked src/crux file no crux file maps to — a v6
# change that was never ported, or a file crux dropped. crux's v6-drift
# rows these from its side; this pass keeps the hive-side report complete.
declare -A covered=()
while IFS= read -r f; do
  [ -n "$f" ] || continue
  kept "${f%%/*}" && continue
  covered["$(map_path "$f")"]=1
done < <(git -C "$CRUX_REPO" ls-files)
while IFS= read -r f; do
  [ -n "$f" ] || continue
  # crux-publish.sh step 3's rsync --exclude 'README.md' matches the
  # basename at ANY depth, so no nested README.md can ever be ported: the
  # root one is moved to docs/MODULE.md, and any deeper one is silently
  # dropped by every publish run. Listing a nested one as v6-only would
  # point a reader of the tracking issue at a port the publish
  # mechanically discards, so it is un-portable by construction — the
  # root README stays in the comparison via the docs/MODULE.md mapping.
  case "$f" in
    src/crux/README.md) ;;
    */README.md)        continue ;;
  esac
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
    # Entries are file names from the cloned crux tree — untrusted
    # content, the same trust boundary the module-path charset guard
    # holds. A bare name could abuse two downstream parsers: one starting
    # with '::' is a workflow command when this output reaches a run log
    # (crux-drift-report.yml echoes stdout back, so '::error::' or
    # '::stop-commands::' would be honoured by the runner), and a name
    # that is itself a run of backticks closes the ``` fence around the
    # list in the job summary and the tracking-issue comment, letting the
    # remaining lines render as Markdown. The '- ' bullet defeats both:
    # the line starts with '-', so it is neither a workflow command nor a
    # closing fence, and the name stays readable and greppable.
    printf '%s\n' "- $entry"
  done
  echo '```'
}

emit_report() {
  local cap="$1"
  {
    echo "## Crux drift report: v6 \`src/crux\` vs hivecommons/crux"
    echo
    echo "Compared v6 \`src/crux\` at \`${hive_sha}\` with hivecommons/crux at \`${crux_sha}\`, after applying the module-path rewrite \`src/scripts/crux-publish.sh\` applies to the v6 side (\`${OLD_MODULE}\` → \`${NEW_MODULE}\`) and excluding crux's hand-maintained scaffolding (the KEEP list in \`crux-publish.sh\`) and the files its rsync excludes can never port (nested \`README.md\`)."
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
