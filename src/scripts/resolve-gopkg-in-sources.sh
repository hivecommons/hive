#!/usr/bin/env bash
# resolve-gopkg-in-sources.sh — repair "Source:   Unknown" entries for gopkg.in
# modules in a rendered go-licenses report (edited in place).
#
# WHY THIS EXISTS (#22543)
#
# go-licenses resolves a module's source URL with a live HTTP go-import /
# go-source meta lookup against the module's own domain. For gopkg.in modules
# that lookup goes to gopkg.in itself, and when gopkg.in is slow or down the
# lookup fails after a 20s timeout. go-licenses logs that only as a warning
# and renders the entry with "Source:   Unknown", so the byte-exact
# notice-drift gate reports a transient network failure as a red gate on the
# default branch and every open PR (#11487, #11497, #22543).
#
# gopkg.in is a redirector, not a forge: every gopkg.in module lives in a
# GitHub repository whose location follows a documented convention that
# gopkg.in's own go-source meta tags simply restate:
#
#   gopkg.in/<user>/<pkg>.vN  ->  github.com/<user>/<pkg>
#   gopkg.in/<pkg>.vN         ->  github.com/go-<pkg>/<pkg>
#
# (Verified against the live service: gopkg.in/yaml.v3's go-source tag points
# at github.com/go-yaml/yaml and gopkg.in/natefinch/lumberjack.v2's at
# github.com/natefinch/lumberjack, which is exactly what a healthy go-licenses
# run records in NOTICE for those modules.) So even when gopkg.in will not
# answer, the GitHub repository for a gopkg.in module can be derived offline.
#
# THE URL IS VERIFIED, NEVER TRUSTED
#
# The notice-drift gate is byte-exact, so a guessed URL that differs from what
# a successful lookup would produce would surface as phantom drift. This
# script therefore never substitutes a URL on the convention alone. For each
# unresolved gopkg.in entry it fetches the candidate license file from
# raw.githubusercontent.com and substitutes the github.com blob URL only when
# that content is byte-identical (modulo the generator's end-of-line
# whitespace normalization) to the license text go-licenses already read out
# of the local module cache and rendered into the report. A match proves the
# URL serves the exact license text the entry carries, which is the same file
# a healthy gopkg.in lookup would have pointed at.
#
# On any mismatch, fetch failure, non-plain version, or package outside the
# gopkg.in convention the entry is left as "Source:   Unknown" for the
# existing gates (validate-generated-notice.sh, check-notice-drift.sh) to
# reject. This script can narrow the gopkg.in failure mode; it can never mask
# real NOTICE drift or a genuinely unresolvable module.
#
# Usage: resolve-gopkg-in-sources.sh <report-file>
#   <report-file> is a rendered go-licenses report body (the format emitted by
#   generate-notice.sh's notice.tpl). It is rewritten in place; with nothing
#   to resolve it is left untouched and the script exits 0 without network
#   access.
set -euo pipefail

REPORT_FILE="${1:?usage: resolve-gopkg-in-sources.sh <report-file>}"

# Marker go-licenses writes into the Source field when it could not resolve a
# module's repository URL; same literal generate-notice.sh greps for.
UNRESOLVED_SOURCE_PATTERN='^Source:   Unknown$'

# Same 20s ceiling go-licenses' own HTTP client uses, so this fallback never
# stalls the gate longer than the primary lookup it stands in for.
FETCH_TIMEOUT_SECONDS=20
FETCH_RETRY_COUNT=2

# Candidate names for the license file at the module root, tried in this
# order. The content comparison decides acceptance; this list only bounds how
# many candidate URLs are probed per unresolved entry.
LICENSE_FILE_CANDIDATES=(LICENSE LICENCE LICENSE.txt LICENSE.md COPYING COPYRIGHT)

# A plain release tag. gopkg.in serves tagged versions, and the GitHub blob
# URL needs a real tag. Pseudo-versions (v0.0.0-<timestamp>-<hash>) and the
# "Unknown" go-licenses writes for an empty version are deliberately excluded.
PLAIN_TAG_PATTERN='^v[0-9]+(\.[0-9]+)*(-[0-9A-Za-z.]+)?$'

# Owner and repository name components gopkg.in paths are built from.
GOPKG_IN_PATH_PART_PATTERN='^[A-Za-z0-9_.-]+$'

if ! command -v curl >/dev/null 2>&1; then
  echo "resolve-gopkg-in-sources.sh: curl not found; leaving 'Source:   Unknown' entries untouched." >&2
  exit 0
fi

# Fast path: nothing unresolved, nothing to do, no network touched.
if ! grep -qE "${UNRESOLVED_SOURCE_PATTERN}" -- "${REPORT_FILE}"; then
  exit 0
fi

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

# Every unresolved entry as "pkg<TAB>version" lines.
awk '
  /^Package:  / { pkg = $0; sub(/^Package:  /, "", pkg) }
  /^Version:  / { ver = $0; sub(/^Version:  /, "", ver) }
  /^Source:   Unknown$/ { print pkg "\t" ver }
' "${REPORT_FILE}" > "${WORK_DIR}/unresolved.tsv"

# Prints the license text of one entry: the lines between its Source line and
# the separator dash line that ends the entry.
extract_license_text() {
  awk -v want="$2" '
    /^Package:  / { pkg = $0; sub(/^Package:  /, "", pkg); inentry = (pkg == want) }
    inentry && /^Source:   / { intext = 1; next }
    inentry && intext {
      if ($0 ~ /^-+$/) { exit }
      print
    }
  ' "$1"
}

# Normalizes text for comparison the same way render_report in
# generate-notice.sh does: strip end-of-line whitespace, then drop leading
# and trailing blank lines (idempotent on already-normalized report text).
normalize_for_compare() {
  awk '
    { sub(/[ \t\r]+$/, "") }
    !started && $0 == "" { next }
    { started = 1; n++; buf[n] = $0 }
    END {
      last = 0
      for (i = n; i >= 1; i--) {
        if (buf[i] != "") { last = i; break }
      }
      for (i = 1; i <= last; i++) { print buf[i] }
    }
  '
}

# Derives the GitHub repository the gopkg.in convention assigns to a gopkg.in
# module path. Prints "owner repo" on success, returns nonzero otherwise.
gopkg_in_github_repo() {
  local path="$1" rest owner name repo
  rest="${path#gopkg.in/}"
  if [[ "${rest}" == "${path}" ]]; then
    return 1
  fi
  case "${rest}" in
    */*/*)
      # gopkg.in paths have at most two elements; deeper paths are not part
      # of the convention and are left to the existing gates.
      return 1
      ;;
    */*)
      owner="${rest%%/*}"
      name="${rest##*/}"
      ;;
    *)
      owner=""
      name="${rest}"
      ;;
  esac
  if [[ ! "${name}" =~ ^(.+)\.v[0-9]+$ ]]; then
    return 1
  fi
  repo="${BASH_REMATCH[1]}"
  # One-element paths (gopkg.in/<pkg>.vN) redirect to github.com/go-<pkg>/<pkg>.
  if [[ -z "${owner}" ]]; then
    owner="go-${repo}"
  fi
  if [[ ! "${owner}" =~ ${GOPKG_IN_PATH_PART_PATTERN} || ! "${repo}" =~ ${GOPKG_IN_PATH_PART_PATTERN} ]]; then
    return 1
  fi
  printf '%s %s\n' "${owner}" "${repo}"
}

RESOLVED_MAP="${WORK_DIR}/resolved.tsv"
: > "${RESOLVED_MAP}"

while IFS=$'\t' read -r pkg version; do
  [[ -n "${pkg}" ]] || continue
  if ! repo_parts="$(gopkg_in_github_repo "${pkg}")"; then
    echo "resolve-gopkg-in-sources.sh: ${pkg}: not a gopkg.in module path the convention covers; leaving 'Source:   Unknown'." >&2
    continue
  fi
  if [[ ! "${version}" =~ ${PLAIN_TAG_PATTERN} ]]; then
    echo "resolve-gopkg-in-sources.sh: ${pkg}: version '${version}' is not a plain release tag; leaving 'Source:   Unknown'." >&2
    continue
  fi
  read -r owner repo <<<"${repo_parts}"
  extract_license_text "${REPORT_FILE}" "${pkg}" | normalize_for_compare > "${WORK_DIR}/entry-text"
  resolved_url=""
  for license_file in "${LICENSE_FILE_CANDIDATES[@]}"; do
    raw_url="https://raw.githubusercontent.com/${owner}/${repo}/${version}/${license_file}"
    if ! curl -fsSL --max-time "${FETCH_TIMEOUT_SECONDS}" --retry "${FETCH_RETRY_COUNT}" -o "${WORK_DIR}/fetched" "${raw_url}"; then
      continue
    fi
    normalize_for_compare < "${WORK_DIR}/fetched" > "${WORK_DIR}/fetched.norm"
    if cmp -s "${WORK_DIR}/entry-text" "${WORK_DIR}/fetched.norm"; then
      resolved_url="https://github.com/${owner}/${repo}/blob/${version}/${license_file}"
      break
    fi
  done
  if [[ -n "${resolved_url}" ]]; then
    printf '%s\t%s\n' "${pkg}" "${resolved_url}" >> "${RESOLVED_MAP}"
    echo "resolve-gopkg-in-sources.sh: resolved ${pkg} to ${resolved_url} (gopkg.in convention, license text verified against raw.githubusercontent.com)." >&2
  else
    echo "resolve-gopkg-in-sources.sh: ${pkg}: no candidate license file at github.com/${owner}/${repo} matched the rendered license text; leaving 'Source:   Unknown'." >&2
  fi
done < "${WORK_DIR}/unresolved.tsv"

# Rewrite the report substituting only the Source lines of resolved entries;
# every other byte of the file is reproduced verbatim because the drift gate
# compares byte-for-byte.
if [[ -s "${RESOLVED_MAP}" ]]; then
  awk -v map_file="${RESOLVED_MAP}" '
    BEGIN {
      while ((getline line < map_file) > 0) {
        split(line, pair, "\t")
        resolved[pair[1]] = pair[2]
      }
      close(map_file)
    }
    /^Package:  / { pkg = $0; sub(/^Package:  /, "", pkg) }
    /^Source:   Unknown$/ && (pkg in resolved) { print "Source:   " resolved[pkg]; next }
    { print }
  ' "${REPORT_FILE}" > "${WORK_DIR}/rewritten"
  mv -- "${WORK_DIR}/rewritten" "${REPORT_FILE}"
fi
