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
# used to stop on a bare compile error (#23980, #24024, #24032). The cycle
# is mechanical: port the v6 src/crux delta to hivecommons/crux, bump the v7
# pin to the ported commit, regenerate NOTICE.
#
# Contract: run from the repository root with the resolved v6 -> v7 merge
# still in progress (MERGE_HEAD = origin/v6), after the caller pinned crux
# main's tip (v7-sync-pin-crux.sh) and `go build ./...` failed in src/.
# $1 is the captured go build output. Exit 0: the failure is the
# stale-pin class; a markdown report naming the undefined Crux symbols, the
# v6 src/crux commits since the pinned version, and the port / pin / NOTICE
# recipe is written to stdout. Exit 1 (EXIT_NOT_STALE): the failure is
# something else (or the output does not parse); the caller fails with the
# bare build output as before.
#
# `--apply` runs the cycle instead of only reporting it (#24038): it pushes a
# `v6-port-missing` branch to hivecommons/crux with the delta, opens the port
# PR, bumps the v7 pin to that branch commit, regenerates NOTICE, and proves
# the tree builds. When the delta is already on crux main - a human or an
# agent ported it by hand, which the subject-based pin-to-delta mapping
# cannot see (#25247: the re-port collided on agent/advisor_hook.go and
# blocked the sync) - the port is skipped and the pin is re-bumped to main's
# tip instead, so a landed port never fails the cycle twice. The port runs
# commit by commit (#27573): a v6 commit named by a crux commit's
# `Hive-Commit: <full v6 sha>` trailer, or whose changes are already there,
# is skipped; one that applies is committed with that trailer; only the ones
# that do neither are named for a person, and the ones that did apply are
# still pushed as a (partial) port PR. Every port, complete or partial and in
# either mode, uses that one branch, so later runs find its open PR instead of
# opening another (#28873). While the branch is based on crux main's tip and
# holds only the sync's own commits, with exactly the change this run would
# push, the PR is reused as it is and the pin names its tip. When main has
# moved, the sync rebuilds its own branch on the new tip before it pins; if it
# cannot push that, v7 keeps its pin and the report says why. A branch a
# person pushed to is never overwritten and never pinned: the run stops and
# says so, and v7 keeps its pin until the port merges. A commit pushed under
# the sync's own email is not trusted on the email alone: with a different
# change it is replaced by the sync's own rebuild and never pinned. Port
# commits that follow a failed one get a subject suffix, so merging a partial
# port cannot move the pin-to-delta
# mapping past the failed commit. Hand ports add the same trailer, so a
# squashed or reshaped port is not retried. Exit 3
# (EXIT_APPLIED): the port PR is open (or was not needed) and the v7 tree is
# ready to commit. Exit 4 (EXIT_APPLY_FAILED): a named step failed; the
# normal report is still written to stdout and the failing step is named on
# stderr, so the caller stops rather than committing a half-resolved sync.
# Exit 0/1 keep their meaning, so a caller can fall back to the report.
#
# Env: GH_TOKEN authenticates the single hivecommons/crux commit lookup.
# Without it, or when the lookup fails, the commit list falls back to every
# v6 src/crux commit since the last sync, with a caveat. CRUX_PINNED_SUBJECT
# overrides the lookup with the pinned commit's subject line (tests).
# CRUX_PORTED_THROUGH overrides PORTED_THROUGH (tests). When that commit is not
# in v6's history, the pinned commit's subject picks the window as before.
# `--apply` additionally reads CRUX_TOKEN (a credential that can write
# hivecommons/crux), CRUX_REMOTE (default https://github.com/hivecommons/crux),
# and the test seams GO_BIN, GH_BIN, GIT_BIN (the port push), NOTICE_GENERATOR.
#
# `--missing` runs only the port, for a tree that builds (#27855). A v6 change
# that still compiles against the old pin breaks no build, so nothing ported
# it. This mode takes no build log and changes neither the v7 pin nor the
# tree: it opens, updates or reuses the same port PR as `--apply`. Exit 0:
# nothing is missing, or the port PR holds everything that is. Exit 4: some
# commits do not apply and are named, or a step failed.
#
# The window starts at PORTED_THROUGH, the v6 commit up to which crux main was
# checked by hand to hold every `src/crux` change (crux#523). After it, only a
# `Hive-Commit:` line, or the change itself on crux main, counts as ported, so
# no v6 commit can drop out of the window unported.
#
# Without `--apply` or `--missing` the script is read-only: it inspects the
# merge in progress and writes nothing outside its mktemp directory.
set -euo pipefail

CRUX_MODULE='github.com/hivecommons/crux'
CRUX_REPO='hivecommons/crux'
RETIRED_DIR='src/crux'
# What a port carries: src/crux and the two sandbox admission policies, which
# must be byte-identical to crux's kubejob/testdata copies (#27734, #27855).
PORT_PATHS=(
  "${RETIRED_DIR}"
  src/deploy/k8s/sandbox-job-admission.yaml
  src/deploy/k8s/sandbox-job-copy-admission.yaml
)
GO_MOD='src/go.mod'
NOTICE='NOTICE'
# Named exit statuses so the caller can tell "report", "not this class",
# "ported", and "tried but a step failed" apart.
EXIT_NOT_STALE=1
EXIT_APPLIED=3
EXIT_APPLY_FAILED=4
# The one port branch, and so one PR. The same port recurs on every sync run
# until it merges, and may go from partial to complete in between; a name that
# held the v6 head or the kind of port opened a new PR each time (#28873).
PORT_BRANCH='v6-port-missing'
PORTED_THROUGH="${CRUX_PORTED_THROUGH:-daff635ce2c245496c6112f98f6aacc1c47dc097}"
USAGE='usage: v7-sync-stale-pin.sh <go-build-output> [--apply] | --missing'
BUILD_LOG="${1:?${USAGE}}"
APPLY=0
MISSING=0
[ "${BUILD_LOG}" != '--missing' ] || MISSING=1
for arg in "$@"; do
  [ "${arg}" = '--apply' ] && APPLY=1
done

die() { echo "v7-sync-stale-pin: $*" >&2; exit 1; }
apply_failed=''
# apply_fail STEP DETAIL: name the failed step, still emit the report on
# stdout, and use the dedicated status so a caller never confuses "this is not
# the stale-pin class" with "the port failed halfway".
apply_fail() {
  echo "v7-sync-stale-pin: apply failed at ${1}: ${2}" >&2
  apply_failed="${1}: ${2}"
  write_report
  exit "${EXIT_APPLY_FAILED}"
}

[ "${MISSING}" = 1 ] || [ -f "${BUILD_LOG}" ] || die "no build output at ${BUILD_LOG}"
[ "${MISSING}" = 1 ] || [ -f "${GO_MOD}" ] || die "no ${GO_MOD}; run this from the repository root"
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
# message quotes the module path itself.
#
# A package v6 added that crux main does not have fails earlier, in
# `go mod tidy`, before there is any go build output (#27926: cmdguard):
#   github.com/hivecommons/crux/cmdguard: module github.com/hivecommons/crux@latest found (v0.6.0), but does not contain package github.com/hivecommons/crux/cmdguard
# awk rather than sed: the output is tab-separated and BSD sed has no \t in
# the replacement.
classify_build_log() {
awk '
  match($0, /^[^ :]+\.go:[0-9]+:[0-9]+: /) {
    prefix = substr($0, 1, RLENGTH)
    sub(/ $/, "", prefix)
    split(prefix, f, ":")
    printf "%s\t%s\t%s\n", f[1], f[2], substr($0, RLENGTH + 1)
  }
' "${BUILD_LOG}" > "${WORK}/errors.tsv"
crux_errors=()
other_undefined=0
missing_package='does not contain package '
while IFS= read -r pkg; do
  [ -n "${pkg}" ] || continue
  crux_errors+=("${pkg}: package not in \`${CRUX_REPO}\`")
done < <(grep -F "${missing_package}${CRUX_MODULE}/" "${BUILD_LOG}" \
           | sed "s#.*${missing_package}##" | awk '{ print $1 }' | sort -u)
[ -s "${WORK}/errors.tsv" ] || [ "${#crux_errors[@]}" -gt 0 ] || exit "${EXIT_NOT_STALE}"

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
[ "${#crux_errors[@]}" -gt 0 ] || exit "${EXIT_NOT_STALE}"
}

crux_errors=()
other_undefined=0
[ "${MISSING}" = 1 ] || classify_build_log

# --- 2. Which v6 src/crux commits are un-ported? ---------------------------
#
# The pin (bumped to crux main's tip by the caller before the build) names a
# hivecommons/crux commit. PORTED_THROUGH starts the window; the mapping below
# only stands in for it where that commit is not in v6. Port commits carry the
# v6 subject
# (the PR-reference suffix differs), and the retired mirror's sync commits
# named the hive sha directly, so either maps the pin to the v6 src/crux
# commit it was cut from; everything after that in v6's src/crux is the
# delta to port.
mod_re="$(printf '%s' "${CRUX_MODULE}" | sed 's/\./\\./g')"
# --missing changes no pin, and the checkout may be a line without one.
pinned=''
pinned_sha=''
subject=''
if [ "${MISSING}" = 0 ]; then
  pinned="$(sed -nE "s|^(require )?[[:space:]]*${mod_re} (v[0-9][^[:space:]]*)\$|\2|p" \
    "${GO_MOD}" | head -n 1)"
  [ -n "${pinned}" ] || die "no ${CRUX_MODULE} require in ${GO_MOD}"
  pinned_sha="${pinned##*-}"
  printf '%s' "${pinned_sha}" | grep -qE '^[0-9a-f]{12}$' || pinned_sha=''
  if [ -n "${CRUX_PINNED_SUBJECT:-}" ]; then
    subject="${CRUX_PINNED_SUBJECT}"
  elif [ -n "${pinned_sha}" ] && command -v gh >/dev/null 2>&1 && [ -n "${GH_TOKEN:-}" ]; then
    subject="$(gh api "repos/${CRUX_REPO}/commits/${pinned_sha}" \
      --jq '.commit.message' 2>/dev/null | head -n 1 || true)"
  fi
fi

normalize_subject() { printf '%s' "$1" | sed -E 's/[[:space:]]+\(#[0-9]+\)$//'; }

base=''
if git merge-base --is-ancestor "${PORTED_THROUGH}" "${v6_ref}" 2>/dev/null; then
  base="${PORTED_THROUGH}"
elif [ -n "${pinned_sha}" ]; then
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
    done < <(git log --format='%H %s' "${v6_ref}" -- "${PORT_PATHS[@]}")
  fi
fi
base_note=''
if [ -z "${base}" ]; then
  # No mapping: fall back to everything since the last sync. The list may
  # name already-ported commits; the caveat says so.
  base="$(git merge-base HEAD "${v6_ref}")"
  base_note='The pinned Crux commit could not be mapped to a v6 `src/crux` commit, so the list above is every v6 `src/crux` commit since the last sync; entries already ported to `hivecommons/crux` are harmless to re-check.'
fi

count="$(git rev-list --count "${base}..${v6_ref}" -- "${PORT_PATHS[@]}")"

# --- 3. The report ----------------------------------------------------------

write_missing_header() {
  echo '### v6 `src/crux` commits missing from crux (#27855)'
  echo ''
  echo "The v7 tree builds, but \`${CRUX_REPO}\` main does not have every v6 \`src/crux\` or sandbox admission policy change, and the port did not finish (the reason is on stderr). v7 lacks these changes until they are ported. The v7 sync itself is not blocked."
  write_port_outcome
}

write_stale_header() {
  echo '### v6 -> v7 sync blocked on a stale Crux pin (#24038)'
  echo ''
  if [ "${APPLY}" = 1 ]; then
    echo 'The Crux conflicts resolved, but the post-resolve `go build ./...` failed: v6 added Crux API that the external `github.com/hivecommons/crux` module does not have yet. `--apply` tried to port the delta, bump the pin, and regenerate NOTICE, but a step failed (named on stderr). Nothing further was committed, so the sync stops here rather than landing a half-resolved tree.'
  else
    echo 'The Crux conflicts resolved, but the post-resolve `go build ./...` failed: v6 added Crux API that the external `github.com/hivecommons/crux` module does not have yet. The build step already bumps the pin to crux `main`, so the missing API has to be ported to `hivecommons/crux` first. Nothing was pushed and the merge is aborted, so `sync/v6-to-v7` is unchanged.'
  fi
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
    echo "**No un-ported v6 \`src/crux\` commits were found after the pinned commit.** The symbols may have landed on \`hivecommons/crux\` main after this run pinned it; re-run the sync before porting anything."
  else
    echo "**v6 \`src/crux\` commits since the pinned version (${count})** - the delta to port:"
    echo ''
    git log --format='- `%h` %s' --reverse "${base}..${v6_ref}" -- "${PORT_PATHS[@]}"
  fi
  if [ -n "${base_note}" ]; then
    echo ''
    echo "${base_note}"
  fi
  if [ "${APPLY}" = 1 ]; then
    write_port_outcome
  fi
}

write_report() {
  if [ "${MISSING}" = 1 ]; then
    write_missing_header
  else
    write_stale_header
  fi
  if [ -n "${apply_failed}" ]; then
    echo ''
    echo "**Stopped at ${apply_failed}.** v7 keeps the Crux commit it is pinned to now."
  fi
  echo ''
  echo '**Recipe** (the manual cycle from #24024 / #24032 - mechanical, a human merges the crux port):'
  echo ''
  echo '```'
  cat <<'RECIPE'
# 1. Port to hivecommons/crux one v6 commit at a time, oldest first, from a
#    hive checkout: the commits listed above as needing a hand port or, with
#    no such list, each listed commit that is not on crux main yet. Do not
#    run crux-publish.sh: it replaces the whole tree, overwriting crux-only
#    fixes and reshaped ports.
git fetch origin v6
git clone https://github.com/hivecommons/crux /tmp/crux
git -C /tmp/crux switch -c v6-hand-port
commit_port() {
  git -C /tmp/crux commit -s --author="$(git log -1 --format='%an <%ae>' "$c")" \
    -m "$(git log -1 --format=%s "$c")" -m "Hive-Commit: $c"
}
# repeat from here through `fi` for each v6 commit
c="$(git rev-parse <v6-sha>)"
git show --format= --no-renames --binary "$c" -- src/crux \
    src/deploy/k8s/sandbox-job-admission.yaml src/deploy/k8s/sandbox-job-copy-admission.yaml \
  | sed -e 's#a/src/crux/README\.md#a/docs/MODULE.md#g' \
        -e 's#b/src/crux/README\.md#b/docs/MODULE.md#g' \
        -e 's#a/src/crux/#a/#g' \
        -e 's#b/src/crux/#b/#g' \
        -e 's#\([ab]\)/src/deploy/k8s/\(sandbox-job[a-z-]*admission\.yaml\)#\1/kubejob/testdata/\2#g' \
        -e 's#github.com/hivecommons/hive/crux#github.com/hivecommons/crux#g' \
  > /tmp/crux-port.patch
# only a clean apply is committed: after a failed one the trailer would stop
# the sync retrying whatever was left out
if git -C /tmp/crux apply --index /tmp/crux-port.patch; then
  commit_port
else
  git -C /tmp/crux apply --reject /tmp/crux-port.patch
  echo "NOT COMMITTED: $c needs a hand port"
fi
# after NOT COMMITTED, finish that commit before the next one: port the *.rej
# hunks and any file git apply skipped whole (those leave no *.rej), delete
# the *.rej files, then run:  git -C /tmp/crux add -A && commit_port
# a squashed or reshaped port carries one `Hive-Commit: <full v6 sha>` line
# per v6 commit, so the sync stops retrying them; then push the branch, open
# a PR against hivecommons/crux, and merge it
# 2. Bump the v7 pin to the ported commit, from a checkout of v7:
cd src && GOWORK=off go get github.com/hivecommons/crux@<ported-commit-sha> && go mod tidy
# 3. Regenerate NOTICE (the module graph changed), from the repository root:
src/scripts/generate-notice.sh NOTICE
# 4. Commit, push, and PR the pin bump against v7; the next v7-sync run
#    then goes green.
RECIPE
  echo '```'
}

# --- 4. --apply: run the cycle ---------------------------------------------

# write_branch_kept: the report line for a port branch left alone because it
# holds commits the sync did not write, so nothing was pushed or pinned.
write_branch_kept() {
  echo "\`${branch}\` on \`${CRUX_REPO}\` has commits the sync did not write, so this run left it as it is, pushed nothing and did not pin v7 to it. Merge its PR, or delete the branch if it is a leftover, and the next run can go on.${pr_url:+ Open PR: ${pr_url}}"
}

# write_port_outcome: the per-commit result of --apply (#27573), so a person
# is pointed only at the commits that did not apply.
write_port_outcome() {
  local total=$(( ${#port_ported[@]} + ${#port_present[@]} + ${#port_recorded[@]} + ${#port_failed[@]} ))
  [ "${total}" -gt 0 ] || return 0
  echo ''
  echo "**Per-commit port of the v6 \`src/crux\` window (${total} commits):**"
  echo ''
  echo "- Ported now: ${#port_ported[@]}"
  echo "- Already on \`${CRUX_REPO}\` (nothing left to apply): ${#port_present[@]}"
  echo "- Recorded by a \`Hive-Commit:\` trailer on \`${CRUX_REPO}\`: ${#port_recorded[@]}"
  echo "- Do not apply: ${#port_failed[@]}"
  local c
  if [ "${#port_failed[@]}" -gt 0 ]; then
    echo ''
    echo "**Commits that need a hand port** - port each to \`${CRUX_REPO}\` and add \`Hive-Commit: <full v6 sha>\` to the crux commit message (one line per v6 commit, also for a squashed or reshaped port), so the next sync treats it as ported:"
    echo ''
    for c in "${port_failed[@]}"; do
      echo "- \`${c}\` $(git log -1 --format=%s "${c}")"
    done
    # pr_url, branch and branch_kept are apply_cycle's locals; pr_url is set
    # only once the partial port PR is open.
    if [ -n "${branch_kept:-}" ]; then
      echo ''
      write_branch_kept
      echo ''
      echo "${PARTIAL_MERGE_WARNING}"
    elif [ -n "${pr_url:-}" ]; then
      echo ''
      echo "Partial port PR with the commits that did apply: ${pr_url}"
      echo ''
      echo "${PARTIAL_MERGE_WARNING}"
    fi
  elif [ -n "${branch_kept:-}" ]; then
    echo ''
    write_branch_kept
  fi
}

PARTIAL_MERGE_WARNING='v7 does not have these changes until someone ports them. Every sync run names them again until a commit on crux main carries their `Hive-Commit:` line.'

CRUX_OLD_MODULE='github.com/hivecommons/hive/crux'
PORT_BOT_NAME='hive-release[bot]'
PORT_BOT_EMAIL='hive-release@hive.kubestellar.io'
CRUX_REMOTE="${CRUX_REMOTE:-https://github.com/hivecommons/crux}"
GO_BIN="${GO_BIN:-go}"
GH_BIN="${GH_BIN:-gh}"
GIT_BIN="${GIT_BIN:-git}"
NOTICE_GENERATOR="${NOTICE_GENERATOR:-src/scripts/generate-notice.sh}"

# rewrite_patch FILE: the mechanical port of a v6 src/crux patch - path
# rewrite from src/crux/<path> to the crux repo root and module-path rewrite,
# which the reminder and the retired mirror describe. README.md lands at
# docs/MODULE.md, exactly as src/scripts/crux-publish.sh places it. The two
# sandbox admission policies land in kubejob/testdata.
rewrite_patch() {
  sed -i.bak \
    -e 's#a/src/crux/README\.md#a/docs/MODULE.md#g' \
    -e 's#b/src/crux/README\.md#b/docs/MODULE.md#g' \
    -e 's#a/src/crux/#a/#g' \
    -e 's#b/src/crux/#b/#g' \
    -e 's#\([ab]\)/src/deploy/k8s/\(sandbox-job[a-z-]*admission\.yaml\)#\1/kubejob/testdata/\2#g' \
    -e "s#${CRUX_OLD_MODULE}#${CRUX_MODULE}#g" \
    "$1"
  rm -f -- "$1.bak"
}

# undoes_after_later REPO WANT: a later commit can rewrite an earlier one's
# lines, so with both on the port branch the earlier one does not
# reverse-apply on its own. Undo the window newest first on a scratch index
# of the branch and succeed if WANT comes off. Only meaningful for a commit
# that does not apply: undoing a deletion also "succeeds" on a tree that
# never had the file.
undoes_after_later() {
  local repo="$1" want="$2" c index="${WORK}/present.index"
  GIT_INDEX_FILE="${index}" git -C "${repo}" read-tree HEAD \
    || apply_fail port "cannot read the ${CRUX_REPO} port branch into a scratch index"
  while IFS= read -r c; do
    if GIT_INDEX_FILE="${index}" git -C "${repo}" apply --cached --reverse "${WORK}/${c}.patch" 2>/dev/null; then
      [ "${c}" != "${want}" ] || return 0
    else
      [ "${c}" != "${want}" ] || return 1
    fi
  done < <(git rev-list --no-merges "${base}..${v6_ref}" -- "${PORT_PATHS[@]}")
  return 1
}

# has_foreign_commits REPO BRANCH: the branch on the remote holds a commit,
# not on main, that the sync did not both author and commit.
has_foreign_commits() {
  local repo="$1" remote_ref="refs/remotes/origin/$2" emails
  git -C "${repo}" rev-parse --verify -q "${remote_ref}" >/dev/null || return 1
  emails="$(git -C "${repo}" log --format='%ae%n%ce' "refs/remotes/origin/main..${remote_ref}")" \
    || apply_fail port "cannot read the commits on ${2} in ${CRUX_REPO}"
  [ -n "${emails}" ] && grep -qvxF "${PORT_BOT_EMAIL}" <<< "${emails}"
}

# branch_holds_port REPO BRANCH: the branch on the remote already carries
# every commit this run ported, is based on main's current tip, and changes
# exactly what this run would change, so pushing it again would only restart CI
# and drop the PR's approval. A branch behind main is rebuilt instead: pinned
# as it is, it would leave out what main gained since. The change is compared,
# not only the commit emails, because v7 is pinned to the branch and an email
# is easy to forge.
branch_holds_port() {
  local repo="$1" remote_ref="refs/remotes/origin/$2"
  git -C "${repo}" rev-parse --verify -q "${remote_ref}" >/dev/null || return 1
  [ -z "$(comm -13 \
    <(git -C "${repo}" log --format=%B "refs/remotes/origin/main..${remote_ref}" \
        | sed -nE 's/^Hive-Commit:[[:space:]]*([0-9a-f]{40})[[:space:]]*$/\1/p' | sort -u) \
    <(printf '%s\n' "${port_ported[@]}" | sort -u))" ] || return 1
  git -C "${repo}" merge-base --is-ancestor refs/remotes/origin/main "${remote_ref}" || return 1
  [ "$(git -C "${repo}" diff refs/remotes/origin/main "${remote_ref}" | git patch-id --stable | cut -d' ' -f1)" \
    = "$(git -C "${repo}" diff refs/remotes/origin/main HEAD | git patch-id --stable | cut -d' ' -f1)" ]
}

# open_port_pr BRANCH: the URL of the open port PR for BRANCH, or nothing.
# --head also matches a fork's branch of the same name, which is not ours.
open_port_pr() {
  GH_TOKEN="${CRUX_TOKEN:-}" "${GH_BIN}" pr list --repo "${CRUX_REPO}" \
    --head "$1" --base main --state open --json url,isCrossRepository \
    --jq '[.[] | select(.isCrossRepository | not)][0].url // empty'
}

# Per-commit outcome of --apply, read by write_report and the summary.
port_ported=()
port_present=()
port_recorded=()
port_failed=()

apply_cycle() {
  [ -n "${base}" ] || apply_fail port "the pinned Crux commit does not map to a v6 src/crux commit, so the delta is unknown"
  if [ "${count}" -eq 0 ] && [ "${MISSING}" = 1 ]; then
    echo "No v6 \`src/crux\` commit since \`${base:0:12}\`, so nothing is missing from \`${CRUX_REPO}\`."
    exit 0
  fi
  [ "${count}" -gt 0 ] || apply_fail port "no un-ported v6 src/crux commits since the pinned version"

  local crux="${WORK}/crux"
  local branch="${PORT_BRANCH}"
  local err="${WORK}/apply.err"
  local ported_sha pr_url='' branch_kept='' already_ported=0 branch_current=''
  : > "${err}"

  git clone --quiet --no-tags "${CRUX_REMOTE}" "${crux}" 2>"${err}" \
    || apply_fail port "cannot clone ${CRUX_REMOTE}: $(head -n 2 "${err}" | tr '\n' ' ')"
  git -C "${crux}" checkout -q -b "${branch}" \
    || apply_fail port "cannot create ${branch} in the ${CRUX_REPO} checkout"

  # Port commit by commit (#27573). Crux is partly ported by hand and takes
  # its own fixes, so the v6 window is usually partly on crux main already;
  # one patch for the whole window then neither reverse-applies nor applies,
  # and the sync stalls on every commit instead of the ones that really
  # need a person. Each v6 commit is, in order:
  #   recorded - a crux commit carries `Hive-Commit: <full v6 sha>` (an
  #              earlier port, or a hand port that may be squashed or
  #              reshaped, adds the same trailer), so it is not retried;
  #   present  - its changes are already there (ported by hand without the
  #              trailer, #25247): its rewritten patch reverse-applies,
  #              --3way leaves nothing to commit, or it does not apply and
  #              comes off once the later commits are undone;
  #   ported   - it applies, and is committed with its v6 subject and the
  #              trailer, so the next run sees it as recorded;
  #   failed   - none of those; named, and left to a person.
  local recorded="${WORK}/recorded.txt"
  git -C "${crux}" log --format='%B' HEAD \
    | sed -nE 's/^Hive-Commit:[[:space:]]*([0-9a-f]{40})[[:space:]]*$/\1/p' \
    | sort -u > "${recorded}"

  # Every patch is written up front: undoes_after_later reads the later ones.
  local c patch subj when
  while IFS= read -r c; do
    patch="${WORK}/${c}.patch"
    git show --format= --no-renames --binary "${c}" -- "${PORT_PATHS[@]}" > "${patch}" \
      || apply_fail port "cannot compute the src/crux patch of v6 ${c:0:12}"
    [ ! -s "${patch}" ] || rewrite_patch "${patch}"
  done < <(git rev-list --no-merges "${base}..${v6_ref}" -- "${PORT_PATHS[@]}")

  while IFS= read -r c; do
    [ -n "${c}" ] || continue
    subj="$(git log -1 --format=%s "${c}")"
    if grep -qxF "${c}" "${recorded}"; then
      port_recorded+=("${c}")
      continue
    fi
    patch="${WORK}/${c}.patch"
    if [ ! -s "${patch}" ] \
       || git -C "${crux}" apply --check --reverse "${patch}" 2>/dev/null; then
      port_present+=("${c}")
      continue
    fi
    if git -C "${crux}" apply --index "${patch}" 2>>"${err}" \
       || git -C "${crux}" apply --3way --index "${patch}" 2>>"${err}"; then
      if git -C "${crux}" diff --cached --quiet; then
        port_present+=("${c}")
        continue
      fi
      # The pin maps to a v6 commit by subject, and everything before it
      # counts as ported. A commit ported past a failed one must not map,
      # or merging the partial port would drop the failed one for good.
      # The v6 commit's date makes an unchanged port the same commit on every
      # run, so repeating it does not rewrite the branch under its PR.
      when="$(git log -1 --format=%cI "${c}")"
      GIT_AUTHOR_DATE="${when}" GIT_COMMITTER_DATE="${when}" \
        git -C "${crux}" -c user.name="${PORT_BOT_NAME}" -c user.email="${PORT_BOT_EMAIL}" \
        commit -q --signoff \
        -m "${subj}${port_failed[0]:+ [after unported commits]}" \
        -m "Mechanical port of hivecommons/hive@${c:0:12} (v6 src/crux; path + module-path rewrite). Refs hivecommons/hive#24038." \
        -m "Hive-Commit: ${c}" \
        || apply_fail port "cannot commit the port of v6 ${c:0:12} in the ${CRUX_REPO} checkout"
      port_ported+=("${c}")
    else
      # A failed --3way can leave conflict markers; drop them so the next
      # commit is tried against the clean port branch.
      git -C "${crux}" reset -q --hard HEAD
      git -C "${crux}" clean -q -fd
      if undoes_after_later "${crux}" "${c}"; then
        port_present+=("${c}")
      else
        port_failed+=("${c}")
      fi
    fi
  done < <(git rev-list --reverse --no-merges "${base}..${v6_ref}" -- "${PORT_PATHS[@]}")

  echo "v7-sync-stale-pin: ${#port_ported[@]} ported, ${#port_present[@]} already present, ${#port_recorded[@]} recorded by Hive-Commit, ${#port_failed[@]} do not apply" >&2

  if [ "${#port_ported[@]}" -eq 0 ] && [ "${#port_failed[@]}" -eq 0 ]; then
    # Nothing to port or push: main already carries the whole window, so the
    # pin target is main's tip exactly as cloned.
    already_ported=1
    echo "v7-sync-stale-pin: the v6 src/crux delta is already on ${CRUX_REPO} main; skipping the port" >&2
    ported_sha="$(git -C "${crux}" rev-parse HEAD)"
  elif [ "${#port_ported[@]}" -gt 0 ]; then
    ported_sha="$(git -C "${crux}" rev-parse HEAD)"
    if ! has_foreign_commits "${crux}" "${branch}" && branch_holds_port "${crux}" "${branch}"; then
      pr_url="$(open_port_pr "${branch}" 2>/dev/null)" || pr_url=''
    fi
    if [ -n "${pr_url}" ]; then
      branch_current=1
      ported_sha="$(git -C "${crux}" rev-parse "refs/remotes/origin/${branch}")"
    elif has_foreign_commits "${crux}" "${branch}"; then
      branch_kept=1
      pr_url="$(open_port_pr "${branch}" 2>/dev/null)" || pr_url=''
      [ "${#port_failed[@]}" -gt 0 ] \
        || apply_fail port "${branch} on ${CRUX_REPO} has commits the sync did not write, so it was not overwritten and v7 was not pinned to it; merge its PR, or delete the branch if it is a leftover"
    fi
  fi

  if [ "${#port_ported[@]}" -gt 0 ] && [ -z "${branch_kept}${branch_current}" ]; then
    # Push the branch the PR is opened from. A credential that can write
    # hivecommons/crux is required; there is deliberately no tokenless fallback
    # except when the caller supplied a remote that already accepts the push
    # (the test harness's local bare repository). The branch is rebuilt from
    # crux main on every run, so a re-run force-updates it, but only from the
    # tip checked above (or from no branch at all): a commit pushed to it since
    # the clone fails the push instead of being overwritten.
    local push_opts=() remote_tip
    remote_tip="$(git -C "${crux}" rev-parse --verify -q "refs/remotes/origin/${branch}" || true)"
    if [ -n "${CRUX_TOKEN:-}" ]; then
      # GitHub's git smart-HTTP endpoint takes Basic auth, not Bearer: a
      # Bearer extraheader is answered with 401 and git, with no terminal to
      # prompt on, dies with "could not read Username" (runs 50640050078 /
      # 50640449794). Same shape as changelog-fragment-guard.yml and
      # refresh-only-head.sh; the header only matches https://github.com
      # remotes, so the harness's file remote ignores it.
      local crux_auth
      crux_auth="$(printf 'x-access-token:%s' "${CRUX_TOKEN}" | base64 | tr -d '\n')"
      push_opts=(-c "http.https://github.com/.extraheader=AUTHORIZATION: basic ${crux_auth}")
    fi
    "${GIT_BIN}" -C "${crux}" "${push_opts[@]}" push -q \
        --force-with-lease="refs/heads/${branch}:${remote_tip}" \
        origin "HEAD:refs/heads/${branch}" 2>"${err}" \
      || apply_fail port "cannot push ${branch} to ${CRUX_REMOTE} (set CRUX_TOKEN to a credential that can write ${CRUX_REPO}; a stale lease means the branch moved during this run): $(head -n 2 "${err}" | tr '\n' ' ')"

    local title="🌱 port: v6 src/crux ${base:0:7}..${v6_ref:0:7}"
    local body="Mechanical port of ${#port_ported[@]} v6 \`src/crux\` commit(s), one crux commit each with a \`Hive-Commit:\` trailer: path rewrite \`src/crux/<path> -> <path>\` and module-path rewrite \`${CRUX_OLD_MODULE} -> ${CRUX_MODULE}\`. Opened by the v7 sync at ${v6_ref} (hivecommons/hive#24038, #27573)."
    if [ "${#port_failed[@]}" -gt 0 ]; then
      title="${title} (partial)"
      body="${body}"$'\n\n'"Partial: ${#port_failed[@]} commit(s) do not apply and need a hand port (add \`Hive-Commit: <full v6 sha>\` to the crux commit so the sync stops retrying them):"
      for c in "${port_failed[@]}"; do
        body="${body}"$'\n'"- ${c} $(git log -1 --format=%s "${c}")"
      done
      body="${body}"$'\n\n'"${PARTIAL_MERGE_WARNING}"
    elif [ "${MISSING}" = 1 ]; then
      body="${body}"$'\n\n'"v7 builds without these changes, so nothing else reports them (hivecommons/hive#27855). The first v7 sync after this merges picks them up."
    else
      body="${body} Merge this first; v7's pin already points at ${ported_sha:0:12}."
    fi
    pr_url="$(open_port_pr "${branch}" 2>"${err}")" \
      || apply_fail port-pr "cannot look up the ${CRUX_REPO} PR for ${branch}: $(head -n 2 "${err}" | tr '\n' ' ')"
    if [ -n "${pr_url}" ]; then
      GH_TOKEN="${CRUX_TOKEN:-}" "${GH_BIN}" pr edit "${pr_url}" \
          --title "${title}" --body "${body}" >/dev/null 2>"${err}" \
        || echo "v7-sync-stale-pin: warning: cannot update the description of ${pr_url}: $(head -n 2 "${err}" | tr '\n' ' ')" >&2
    else
      pr_url="$(GH_TOKEN="${CRUX_TOKEN:-}" "${GH_BIN}" pr create \
          --repo "${CRUX_REPO}" --base main --head "${branch}" \
          --title "${title}" --body "${body}" 2>"${err}")" \
        || apply_fail port-pr "cannot open the ${CRUX_REPO} PR for ${branch}: $(head -n 2 "${err}" | tr '\n' ' ')"
    fi
  fi

  if [ "${#port_failed[@]}" -gt 0 ]; then
    local names='' pushed=''
    for c in "${port_failed[@]}"; do
      names="${names}${names:+, }${c:0:12}"
    done
    if [ -n "${branch_kept}" ]; then
      pushed="; ${branch} has commits the sync did not write, so it was not overwritten${pr_url:+ (${pr_url})}"
    elif [ -n "${pr_url}" ]; then
      pushed="; the ${#port_ported[@]} that apply are on ${branch} (${pr_url})"
    fi
    apply_fail port "${#port_failed[@]} v6 src/crux commit(s) do not apply on ${CRUX_REPO} main: ${names}${pushed}"
  fi

  if [ "${MISSING}" = 1 ]; then
    echo '### v6 `src/crux` commits missing from crux'
    echo ''
    if [ -n "${branch_kept}" ]; then
      write_branch_kept
    elif [ -n "${pr_url}" ]; then
      echo "Port PR: ${pr_url}${branch_current:+ (already up to date)}"
    else
      echo "None: \`${CRUX_REPO}\` main has every v6 \`src/crux\` change."
    fi
    write_port_outcome
    exit 0
  fi

  # Pin v7 to the ported commit. The commit is reachable from the pushed
  # branch, so the module proxy can resolve its pseudo-version.
  ( cd src
    export GOWORK=off GOFLAGS=-mod=mod
    "${GO_BIN}" get "${CRUX_MODULE}@${ported_sha}" && "${GO_BIN}" mod tidy
  ) || apply_fail pin "${GO_BIN} get ${CRUX_MODULE}@${ported_sha:0:12} or ${GO_BIN} mod tidy failed"

  bash "${NOTICE_GENERATOR}" "${NOTICE}" \
    || apply_fail notice "${NOTICE_GENERATOR} ${NOTICE} failed; NOTICE would drift from the new module graph"

  ( cd src
    export GOWORK=off GOFLAGS=-mod=mod
    "${GO_BIN}" build ./...
  ) || apply_fail verify "${GO_BIN} build ./... failed on the ported tree"

  git add -A

  local pinned_new
  pinned_new="$(sed -nE "s|^(require )?[[:space:]]*$(printf '%s' "${CRUX_MODULE}" | sed 's#\.#\\.#g') (v[0-9][^[:space:]]*)\$|\2|p" \
    "${GO_MOD}" | head -n 1)"
  {
    if [ "${already_ported}" = 1 ]; then
      echo '### v6 -> v7 sync found the Crux delta already ported (#24038)'
      echo ''
      echo "The post-resolve build failed on Crux API, but the v6 \`src/crux\` delta turned out to be already on \`${CRUX_REPO}\` main (ported by hand or by an earlier run; the pin-to-delta mapping cannot see that), so no port PR was opened and nothing was pushed to \`${CRUX_REPO}\`:"
      echo ''
      echo "- \`${CRUX_REPO}\` main tip: \`${ported_sha:0:12}\`"
      echo "- v7 pin: \`${pinned_new}\` (re-bumped to that commit)"
      echo "- NOTICE regenerated from the new module graph"
      echo ''
      echo "The v7 sync PR pins main's tip, so it builds without a port PR. Nothing needs merging first."
    else
      echo '### v6 -> v7 sync auto-ported the Crux delta (#24038)'
      echo ''
      echo "The post-resolve build failed on Crux API that \`${CRUX_REPO}\` main did not carry, so the stale-pin resolver ported the v6 \`src/crux\` delta itself:"
      echo ''
      echo "- Port branch: \`${branch}\` in \`${CRUX_REPO}\` (\`${ported_sha:0:12}\`)"
      echo "- Port PR: ${pr_url}${branch_current:+ (already open, reused as it is)}"
      echo "- v7 pin: \`${pinned_new}\`"
      echo "- NOTICE regenerated from the new module graph"
      echo ''
      echo "Merge the port PR first. The v7 sync PR pins the ported commit, so it builds without a hand-run port + pin + NOTICE cycle."
    fi
    write_port_outcome
  }
  exit "${EXIT_APPLIED}"
}

if [ "${APPLY}" = 1 ] || [ "${MISSING}" = 1 ]; then
  apply_cycle
fi

write_report
exit 0
