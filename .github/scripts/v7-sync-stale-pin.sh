#!/usr/bin/env bash
# v7-sync-stale-pin.sh — turn the stale external Crux pin's bare compile error
# into the port / pin / NOTICE recipe (#24038).
#
# v7 consumes the Crux agent runtime as the external module
# github.com/hivecommons/crux; v6 develops it in-tree at src/crux. When v6
# adds Crux API, the resolver (v7-sync-resolve.sh) rewrites the imports, but
# the new API is not in hivecommons/crux until a human ports it (the mirror
# retired in #23890; crux#192 made that repository the source of truth), so
# the post-resolve `go build` fails on undefined Crux symbols and the run
# used to stop on a bare compile error (#23980, #24024, #24032). The fix is
# a known, mechanical cycle a human runs: port the v6 src/crux delta to
# hivecommons/crux, bump the v7 pin, regenerate NOTICE.
#
# Contract: run from the repository root with the resolved v6 -> v7 merge
# still in progress (MERGE_HEAD = origin/v6), after the caller's
# `go get github.com/hivecommons/crux@main` and failed `go build ./...` in
# src/. $1 is the captured go build output. Exit 0: the failure is the
# stale-pin class; a markdown report naming the undefined Crux symbols, the
# v6 src/crux commits since the pinned version, and the port / pin / NOTICE
# recipe is written to stdout. Exit 1: the failure is something else (or the
# output does not parse); the caller fails with the bare build output as
# before.
#
# Env: GH_TOKEN authenticates the single hivecommons/crux commit lookup.
# Without it, or when the lookup fails, the commit list falls back to every
# v6 src/crux commit since the last sync, with a caveat. CRUX_PINNED_SUBJECT
# overrides the lookup with the pinned commit's subject line (tests).
#
# The script is read-only: it inspects the merge in progress and writes
# nothing outside its mktemp directory.
set -euo pipefail

CRUX_MODULE='github.com/hivecommons/crux'
CRUX_REPO='hivecommons/crux'
RETIRED_DIR='src/crux'
GO_MOD='src/go.mod'
BUILD_LOG="${1:?usage: v7-sync-stale-pin.sh <go-build-output>}"

die() { echo "v7-sync-stale-pin: $*" >&2; exit 1; }

[ -f "${BUILD_LOG}" ] || die "no build output at ${BUILD_LOG}"
[ -f "${GO_MOD}" ] || die "no ${GO_MOD}; run this from the repository root"
v6_ref="$(git rev-parse --verify -q MERGE_HEAD || true)"
if [ -z "${v6_ref}" ]; then
  v6_ref="$(git rev-parse --verify -q origin/v6 || die "no MERGE_HEAD and no origin/v6")"
fi

WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

# --- 1. Is the failure the stale-pin class? --------------------------------
#
# go build reports the shape in two forms (it runs in src/, so the paths are
# src-relative):
#   pkg/app/app.go:11:19: undefined: agent.HeadlessPromptCommandWithEffort
#   pkg/app/app.go:12:22: c.SetResponseBodyTaint undefined (type agent.Client has no field or method SetResponseBodyTaint)
# An error is a Crux error when the referencing file imports the named
# package (the import alias or the real package name — go renders types with
# the real name, not the alias) from github.com/hivecommons/crux..., or the
# message quotes the module path itself. awk rather than sed: the output is
# tab-separated and BSD sed has no \t in the replacement.
awk '
  match($0, /^[^ :]+\.go:[0-9]+:[0-9]+: /) {
    prefix = substr($0, 1, RLENGTH)
    sub(/ $/, "", prefix)
    split(prefix, f, ":")
    printf "%s\t%s\t%s\n", f[1], f[2], substr($0, RLENGTH + 1)
  }
' "${BUILD_LOG}" > "${WORK}/errors.tsv"
[ -s "${WORK}/errors.tsv" ] || exit 1

# go build runs in src/; this script runs from the repository root.
normalize_path() {
  local p="${1#./}"
  [ -f "${p}" ] || p="src/${p}"
  printf '%s\n' "${p}"
}

# One package name per line for every import of the Crux module in the file:
# the alias when the import carries one, plus the real package name (the last
# path segment), because go renders types with the real name, not the alias.
crux_qualifiers() {
  local f="$1"
  [ -f "${f}" ] || return 0
  awk -v mod="${CRUX_MODULE}" '
    /^import[ \t]*\(/ { inblock = 1; next }
    inblock && /^\)/ { inblock = 0; next }
    {
      line = $0
      if (!inblock) {
        if (line !~ /^import[ \t]/) next
        sub(/^import[ \t]*/, "", line)
      }
      if (index(line, "\"" mod) == 0) next
      sub(/\/\/.*/, "", line)
      if (match(line, /"[^"]*"/) == 0) next
      path = substr(line, RSTART + 1, RLENGTH - 2)
      if (path != mod && index(path, mod "/") != 1) next
      pre = substr(line, 1, RSTART - 1)
      gsub(/[ \t]/, "", pre)
      if (pre ~ /^[A-Za-z_][A-Za-z0-9_]*$/) print pre
      n = split(path, seg, "/")
      print seg[n]
    }
  ' "${f}" | sort -u
}

: > "${WORK}/files.txt"
while IFS="$(printf '\t')" read -r file line msg; do
  [ -n "${file}" ] || continue
  normalize_path "${file}" >> "${WORK}/files.txt"
done < "${WORK}/errors.tsv"
sort -u "${WORK}/files.txt" -o "${WORK}/files.txt"

: > "${WORK}/quals.tsv"
while IFS= read -r f; do
  [ -n "${f}" ] || continue
  while IFS= read -r q; do
    [ -n "${q}" ] || continue
    printf '%s\t%s\n' "${f}" "${q}" >> "${WORK}/quals.tsv"
  done < <(crux_qualifiers "${f}")
done < "${WORK}/files.txt"

crux_errors=()
other_undefined=0
while IFS="$(printf '\t')" read -r file line msg; do
  [ -n "${msg}" ] || continue
  f="$(normalize_path "${file}")"
  is_crux=0
  if printf '%s' "${msg}" | grep -qF "\"${CRUX_MODULE}"; then
    is_crux=1
  else
    for tok in $(printf '%s' "${msg}" \
                   | grep -oE '[A-Za-z_][A-Za-z0-9_]*\.' | sed 's/\.$//'); do
      if grep -qxF "$(printf '%s\t%s' "${f}" "${tok}")" "${WORK}/quals.tsv"; then
        is_crux=1
        break
      fi
    done
  fi
  if [ "${is_crux}" = 1 ]; then
    crux_errors+=("${f}:${line}: ${msg}")
  else
    case "${msg}" in
      'undefined: '*|*' undefined ('*) other_undefined=$((other_undefined + 1)) ;;
    esac
  fi
done < "${WORK}/errors.tsv"

# No Crux symbol among the undefined ones: not this failure class.
[ "${#crux_errors[@]}" -gt 0 ] || exit 1

# --- 2. Which v6 src/crux commits are un-ported? ---------------------------
#
# The pin (bumped to crux main by the caller's `go get @main` before the
# build) names a hivecommons/crux commit. Port commits carry the v6 subject
# (the PR-reference suffix differs), and the retired mirror's sync commits
# named the hive sha directly, so either maps the pin to the v6 src/crux
# commit it was cut from; everything after that in v6's src/crux is the
# delta to port.
mod_re="$(printf '%s' "${CRUX_MODULE}" | sed 's/\./\\./g')"
pinned="$(sed -nE "s|^(require )?[[:space:]]*${mod_re} (v[0-9][^[:space:]]*)\$|\2|p" \
  "${GO_MOD}" | head -n 1)"
[ -n "${pinned}" ] || die "no ${CRUX_MODULE} require in ${GO_MOD}"
pinned_sha="${pinned##*-}"
printf '%s' "${pinned_sha}" | grep -qE '^[0-9a-f]{12}$' || pinned_sha=''

subject=''
if [ -n "${CRUX_PINNED_SUBJECT:-}" ]; then
  subject="${CRUX_PINNED_SUBJECT}"
elif [ -n "${pinned_sha}" ] && command -v gh >/dev/null 2>&1 && [ -n "${GH_TOKEN:-}" ]; then
  subject="$(gh api "repos/${CRUX_REPO}/commits/${pinned_sha}" \
    --jq '.commit.message' 2>/dev/null | head -n 1 || true)"
fi

normalize_subject() { printf '%s' "$1" | sed -E 's/[[:space:]]+\(#[0-9]+\)$//'; }

base=''
if [ -n "${pinned_sha}" ]; then
  # The retired mirror's publish commits: "sync: hive@<sha> (src/crux)".
  synced_hive="$(printf '%s' "${subject}" \
    | sed -nE 's/.*hive@([0-9a-f]{7,40}).*/\1/p' | head -n 1)"
  if [ -n "${synced_hive}" ] \
     && git merge-base --is-ancestor "${synced_hive}" "${v6_ref}" 2>/dev/null; then
    base="${synced_hive}"
  elif [ -n "${subject}" ]; then
    want="$(normalize_subject "${subject}")"
    while read -r sha subj; do
      [ -n "${sha}" ] || continue
      if [ "$(normalize_subject "${subj}")" = "${want}" ]; then
        base="${sha}"
        break
      fi
    done < <(git log --format='%H %s' "${v6_ref}" -- "${RETIRED_DIR}")
  fi
fi
base_note=''
if [ -z "${base}" ]; then
  # No mapping: fall back to everything since the last sync. The list may
  # name already-ported commits; the caveat says so.
  base="$(git merge-base HEAD "${v6_ref}")"
  base_note='The pinned Crux commit could not be mapped to a v6 `src/crux` commit, so the list above is every v6 `src/crux` commit since the last sync; entries already ported to `hivecommons/crux` are harmless to re-check.'
fi

count="$(git rev-list --count "${base}..${v6_ref}" -- "${RETIRED_DIR}")"

# --- 3. The report ----------------------------------------------------------

{
  echo '### v6 -> v7 sync blocked on a stale Crux pin (#24038)'
  echo ''
  echo 'The Crux conflicts resolved, but the post-resolve `go build ./...` failed: v6 added Crux API that the external `github.com/hivecommons/crux` module does not have yet. The build step already bumps the pin to crux `main`, so the missing API has to be ported to `hivecommons/crux` first. Nothing was pushed and the merge is aborted, so `sync/v6-to-v7` is unchanged.'
  echo ''
  echo "Pinned version: \`${pinned}\`"
  echo ''
  echo '**Undefined Crux symbols** (`go build ./...` in `src/`):'
  echo ''
  for e in "${crux_errors[@]}"; do
    echo "- \`${e}\`"
  done
  if [ "${other_undefined}" -gt 0 ]; then
    echo ''
    echo "Plus ${other_undefined} non-Crux undefined symbol(s); those are part of the same v6 delta or a separate problem - check the build log."
  fi
  echo ''
  if [ "${count}" -eq 0 ]; then
    echo "**No un-ported v6 \`src/crux\` commits were found after the pinned commit.** The symbols may have landed on \`hivecommons/crux\` main after \`go get @main\` resolved (the module proxy caches); re-run the sync before porting anything."
  else
    echo "**v6 \`src/crux\` commits since the pinned version (${count})** - the delta to port:"
    echo ''
    git log --format='- `%h` %s' --reverse "${base}..${v6_ref}" -- "${RETIRED_DIR}"
  fi
  if [ -n "${base_note}" ]; then
    echo ''
    echo "${base_note}"
  fi
  echo ''
  echo '**Recipe** (the manual cycle from #24024 / #24032 - mechanical, a human merges the crux port):'
  echo ''
  echo '```'
  cat <<'RECIPE'
# 1. Port the delta to hivecommons/crux, from a hive checkout of origin/v6
#    (copy of src/crux + module-path rewrite, the crux-publish.sh shape):
git fetch origin v6 && git checkout origin/v6
git clone https://github.com/hivecommons/crux /tmp/crux
bash src/scripts/crux-publish.sh "$PWD" /tmp/crux
# review /tmp/crux, commit with the v6 subjects (authorship preserved),
# push to a branch, open a PR against hivecommons/crux, and merge it
# 2. Bump the v7 pin to the ported commit, from a checkout of v7:
cd src && GOWORK=off go get github.com/hivecommons/crux@<ported-commit-sha> && go mod tidy
# 3. Regenerate NOTICE (the module graph changed), from the repository root:
src/scripts/generate-notice.sh NOTICE
# 4. Commit, push, and PR the pin bump against v7; the next v7-sync run
#    then goes green.
RECIPE
  echo '```'
}
exit 0
