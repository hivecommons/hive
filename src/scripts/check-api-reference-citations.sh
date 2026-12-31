#!/usr/bin/env bash
# check-api-reference-citations.sh — verify the Source column of the API
# reference pages names files that still register the route on their row
# (hivecommons/hive#6628, hivecommons/hive#15299, hivecommons/hive#28954).
#
# The Source column cites route-registration sites as `pkg/<file>.go`, with no
# line number: a line number moves whenever a route is added above it, which
# renumbered unrelated rows and made every API-reference PR conflict. For each
# route row (Method cell a backticked HTTP method, or several joined by `/`)
# and each Method on it, at least one cited file must register the route: it
# contains `"<METHOD> <path>"` (as in mux.HandleFunc("GET /api/version", h)),
# or `"<METHOD> "+IDENT` with IDENT defined in that file (or, for a
# package-qualified IDENT, under pkg/<package>/) as exactly `"<path>"`, or,
# for a route registered without its method in the string, the exact string
# literal `"<path>"`.
#
# The check fails, with a LINENO line, when a `pkg/<file>.go:<line>` citation
# is added anywhere on a page; with DRIFT when a cited file is missing or no
# cited file registers the route; with DUPLICATE when a route is listed twice
# in one `## ` section (hivecommons/hive#22720); and with LONGROW when a route
# row is over 1000 characters (put the detail in a `### <METHOD> <path>`
# section, one sentence per line, and link it from the Purpose cell).
#
# Usage:
#   src/scripts/check-api-reference-citations.sh [--fix] [doc-path ...]
#
# With no doc-path the checker walks src/docs/api-reference.md plus every
# src/docs/api-reference/*.md area page. A doc-path may be a single Markdown
# file or a directory (every *.md directly inside it is checked).
# --fix is accepted for compatibility with check-docs-citations.py and does
# nothing: citations carry no line number, so none can drift.
set -u -o pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
SRC_ROOT="$(cd -- "${SCRIPT_DIR}/.." && pwd)"

FIX=0
DOC_ARGS=()
for arg in "$@"; do
  case "$arg" in
    --fix) FIX=1 ;;
    -h|--help)
      sed -n '2,29p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    -*)
      echo "unknown option: $arg" >&2
      exit 2
      ;;
    *)
      DOC_ARGS+=("$arg")
      ;;
  esac
done

# Resolve the pages to check: explicit files/directories, or the default
# index page plus every per-area page beside it.
DOCS=()
add_doc_path() {
  local p="$1"
  if [ -d "$p" ]; then
    local f
    for f in "$p"/*.md; do
      [ -f "$f" ] && DOCS+=("$f")
    done
  elif [ -f "$p" ]; then
    DOCS+=("$p")
  else
    echo "cannot find api-reference doc at $p" >&2
    exit 2
  fi
}
if [ "${#DOC_ARGS[@]}" -eq 0 ]; then
  add_doc_path "${SRC_ROOT}/docs/api-reference.md"
  [ -d "${SRC_ROOT}/docs/api-reference" ] && add_doc_path "${SRC_ROOT}/docs/api-reference"
else
  for p in "${DOC_ARGS[@]}"; do add_doc_path "$p"; done
fi

# Resolve the pages to check: explicit files/directories, or the default
# index page plus every per-area page beside it.
DOCS=()
add_doc_path() {
  local p="$1"
  if [ -d "$p" ]; then
    local f
    for f in "$p"/*.md; do
      [ -f "$f" ] && DOCS+=("$f")
    done
  elif [ -f "$p" ]; then
    DOCS+=("$p")
  else
    echo "cannot find api-reference doc at $p" >&2
    exit 2
  fi
}
if [ "${#DOC_ARGS[@]}" -eq 0 ]; then
  add_doc_path "${SRC_ROOT}/docs/api-reference.md"
  [ -d "${SRC_ROOT}/docs/api-reference" ] && add_doc_path "${SRC_ROOT}/docs/api-reference"
else
  for p in "${DOC_ARGS[@]}"; do add_doc_path "$p"; done
fi

# Extract one line per (route row, method) with its cited files:
#   <doc-line-number>\t<METHOD>\t</path>\t<file> <file> ...
extract_routes() {
  awk -F'|' '
    function trim(s) { gsub(/^[ \t]+|[ \t]+$/, "", s); return s }
    {
      if (NF < 4) next
      method = trim($2)
      if (method !~ /^`(GET|POST|PUT|PATCH|DELETE)`( ?\/ ?`(GET|POST|PUT|PATCH|DELETE)`)*$/) next
      path = trim($3)
      gsub(/`/, "", path)
      source_cell = trim($(NF - 1))
      files = ""
      rest = source_cell
      while (match(rest, /`pkg\/[^`]+`/)) {
        files = files " " substr(rest, RSTART + 1, RLENGTH - 2)
        rest = substr(rest, RSTART + RLENGTH)
      }
      n = split(method, ms, /[^A-Z]+/)
      for (i = 1; i <= n; i++) if (ms[i] != "") printf "%d\t%s\t%s\t%s\n", NR, ms[i], path, substr(files, 2)
      if (length($0) > 1000) printf "%d\tLONGROW\t%s\t%d\n", NR, path, length($0)
    }
  ' "$DOC"
}

# One line per `pkg/<file>.go:<line>` citation left anywhere on the page.
extract_linenos() {
  grep -noE 'pkg/[A-Za-z0-9_/.-]+\.go:[0-9]+' "$DOC" || true
}

# Does $2 (a file under src/) register "<method> <path>"?
registers() {
  local target="${SRC_ROOT}/$1" method="$2" path="${3%%\?*}" tail needle ident const_pkg const_name
  [ -f "$target" ] || return 1
  needle="\"${method} ${path}\""
  grep -qF -- "$needle" "$target" && return 0
  while IFS= read -r ident; do
    [ -n "$ident" ] || continue
    case "$ident" in
      *.*)
        const_pkg="${ident%%.*}"
        const_name="${ident#*.}"
        grep -qE -- "\\b${const_name}\\b[[:space:]]*=[[:space:]]*\"${path}\"" "${SRC_ROOT}"/pkg/*/"${const_pkg}"*.go "${SRC_ROOT}"/pkg/*/"${const_pkg}"/*.go "${SRC_ROOT}/pkg/${const_pkg}"/*.go 2>/dev/null && return 0
        ;;
      *)
        grep -qE -- "\\b${ident}\\b[[:space:]]*=[[:space:]]*\"${path}\"" "$target" && return 0
        ;;
    esac
  done < <(grep -oE -- "\"${method} \"\+[A-Za-z_][A-Za-z0-9_.]*" "$target" | sed -E 's/^.*\+//')
  # Last resort, for a route registered without its method in the string
  # (mux.HandleFunc(pathConst, h) with the method checked inside, or a
  # `Path = "/x"` constant the hub's router reads): the path as an exact
  # string literal in the file.
  grep -qF -- "\"${path}\"" "$target" && return 0
  # A path built from a base constant ("POST "+base+"/registrations"): the
  # path from its last brace-free segment on, closed by the quote.
  tail="$path"
  while [ "${tail#/*/}" != "$tail" ]; do
    tail="/${tail#/*/}"
    grep -qE -- "\"${method} \"\+.*\+\"$(printf '%s' "$tail" | sed 's/[][{}.*^$\\]/\\&/g')\"" "$target" && return 0
  done
  # A prefix constant followed by a final path parameter ("GET "+prefix+"{name}").
  tail="${path##*/}"
  grep -qE -- "\"${method} \"\+[A-Za-z_][A-Za-z0-9_.]*\+\"$(printf '%s' "$tail" | sed 's/[][{}.*^$\\]/\\&/g')\"" "$target"
}

# Print one line per table row that repeats an earlier row's Method cell and
# Path in the same `## ` section of the page:
#   <doc-line-number>\t<method-cell>\t</path>\t<first-doc-line-number>
extract_duplicates() {
  awk -F'|' '
    function trim(s) {
      gsub(/^[ \t]+|[ \t]+$/, "", s)
      return s
    }
    /^## / { split("", first); next }
    {
      if (NF < 3) next
      method = trim($2)
      if (method !~ /^`(GET|POST|PUT|PATCH|DELETE)`(\/`(GET|POST|PUT|PATCH|DELETE)`)*$/) next
      gsub(/`/, "", method)
      path = trim($3)
      if (path !~ /^`[^`]+`$/) next
      gsub(/`/, "", path)
      key = method "\t" path
      if (key in first) {
        printf "%d\t%s\t%s\t%d\n", NR, method, path, first[key]
      } else {
        first[key] = NR
      }
    }
  ' "$DOC"
}

drifted=0
duplicated=0
bad=0

check_doc() {
DOC="$1"
DOC_LABEL="${DOC#*/docs/}"
while IFS=$'\t' read -r doc_line method path first_line; do
  [ -n "${doc_line:-}" ] || continue
  echo "DUPLICATE ${DOC_LABEL}:${doc_line} ${method} ${path} (already listed at line ${first_line}; delete the stale copy)" >&2
  duplicated=$((duplicated + 1))
done < <(extract_duplicates)

while IFS=: read -r doc_line cite; do
  [ -n "${doc_line:-}" ] || continue
  echo "LINENO ${DOC_LABEL}:${doc_line} ${cite} (cite the file without a line number)" >&2
  bad=$((bad + 1))
done < <(extract_linenos)

while IFS=$'\t' read -r doc_line method path files; do
  [ -n "${doc_line:-}" ] || continue
  if [ "$method" = "LONGROW" ]; then
    echo "LONGROW ${DOC_LABEL}:${doc_line} ${path} (${files} characters; move the detail to a '### <METHOD> <path>' section, one sentence per line)" >&2
    bad=$((bad + 1))
    continue
  fi
  if [ -z "$files" ]; then
    echo "DRIFT ${DOC_LABEL}:${doc_line} ${method} ${path} (Source cell cites no pkg/<file>.go)" >&2
    drifted=$((drifted + 1))
    continue
  fi
  ok=0
  for f in $files; do
    if registers "$f" "$method" "$path"; then ok=1; break; fi
  done
  if [ "$ok" -eq 0 ]; then
    echo "DRIFT ${DOC_LABEL}:${doc_line} ${method} ${path} -> ${files} (no cited file registers it)" >&2
    drifted=$((drifted + 1))
  fi
done < <(extract_routes)
}

for DOC in "${DOCS[@]}"; do
  check_doc "$DOC"
done

status=0
if [ "$drifted" -ne 0 ]; then
  echo "api-reference citations: ${drifted} route(s) no cited file registers. Fix the Source cell by hand." >&2
  status=1
fi
if [ "$duplicated" -ne 0 ]; then
  echo "api-reference routes: ${duplicated} route row(s) listed twice in one page. Delete the stale copy of each DUPLICATE row." >&2
  status=1
fi
if [ "$bad" -ne 0 ]; then
  echo "api-reference pages: ${bad} line-number citation(s) or over-long route row(s)." >&2
  status=1
fi
[ "$status" -eq 0 ] && echo "api-reference citations: every route row cites a file that registers it."
exit "$status"
