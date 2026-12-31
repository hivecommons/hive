#!/usr/bin/env bash
# v7-sync-resolve.sh — finish a conflicted v6 -> v7 forward-merge by
# re-applying v7's one intentional divergence, the Crux module cut.
#
# v7 is v6 plus one transformation (#22792, #23243, #23341): the nested
# src/crux module is deleted and consumed as the external
# github.com/hivecommons/crux module instead. Everything else on v7 is v6's
# own history. Once v7 took that shape every v6 change under src/crux, and
# every v6 change to a Crux import, makes the forward-merge conflict, so the
# merge in .github/workflows/v7-sync.yml never gets far enough to open a PR.
#
# Contract: run from the repository root with `git merge origin/v6` in
# progress and conflicted. Exit 0: every conflict is resolved, the imported
# module is rewritten to the external path, the coherence checks pass, and the
# caller commits. Exit 1: something outside the pattern below is present and a
# human has to look at it; the caller aborts the merge and pushes nothing.
#
# Contract: exit 0 does NOT mean the tree builds. v7-sync.yml builds the
# staged tree before it pushes; a tree that does not build is never pushed.
#
# The pattern, and why each part is safe to apply without a human:
#
#   - src/crux/**, .github/workflows/crux-sync.yml and
#     .github/workflows/crux-file-size-ratchet.yml are deleted on v7.
#     Keep v7's deletion. Any v6-only file under src/crux is removed too: the
#     module does not exist on this line at all, not even partially.
#   - Every import of github.com/hivecommons/hive/crux becomes
#     github.com/hivecommons/crux. This is the same rewrite
#     src/scripts/crux-publish.sh applies to the published module.
#   - src/go.work drops ./crux; src/go.mod drops the nested require/replace
#     and requires the external module.
#   - src/internal/testutil/dashboard_import_allowlist.txt names the external
#     module.
#   - .github/release-lines.yml drops the crux-sync.yml classification.
#   - .shellcheck-ratchet.txt drops its src/crux entries: the ratchet fails on
#     an entry whose script is gone (#28430).
#   - .github/workflows/v2-tests.yml keeps the current branch's side of its
#     conflict hunks: v6's side re-adds the in-tree crux/agent test shard,
#     which cannot exist on this line. v6's other changes to the file are kept.
#   - A file v7 owns semantically (V7_KEEP below, or a non-Go file that names
#     Crux in either version) also keeps v7's side of its conflict hunks and
#     the merged content elsewhere: these files carry the external-module
#     adaptations themselves (Dockerfile.contributor, the v2-ci and
#     go-security Crux steps, NOTICE's pin block, the external-module test
#     scans). Taking v6's side of their conflicts reset those adaptations on
#     every sync, and they had to be re-applied by hand four times (#25247).
#     v6's changes outside the conflicting hunks still merge.
#   - changelog.d/** is v7's release-notes backlog, not v6 content to reset:
#     v6's releases consume fragments (compile them into CHANGELOG.md and
#     delete them) while v7 has not compiled them yet, so the forward-merge
#     carries v6's deletion and v7 silently loses notes it still owes — the
#     docs-currency review of #26961 found exactly that, and e4ca0342ce
#     restored thirteen fragments by hand. Every fragment v7's tree still
#     carries is kept (and restored when the merge deleted it); v7's own
#     releases compile them and drop them then. A fragment v7's release
#     already consumed is allowed to stay deleted even while v6 still has it.
#     A fragment v6 both added and released between two syncs never existed
#     on v7, so it is restored from v6's history instead (#27408).
#
# Every other conflicted file takes v6's side. That discards v7's side, which
# is only ever v6's older content plus the rewrite above; the rewrite below
# re-applies it. To prove that, the resolver then pins every path that still
# differs from v6 back to v6's content, except the Crux-specific files listed
# in V7_KEEP below. A v7-only edit the resolver does not know about therefore
# comes out as an unexpected diff and fails the run instead of being dropped
# silently. A .go file v7 edited beyond the import rewrite is that same
# silent-loss class (reset-to-v6 drops it without a diff to see), so an
# up-front guard proves v7's Go divergence from the merge base is the import
# rewrite, the V7_KEEP adaptations and the exact reviewed stopgaps in
# V7_SUPERSEDED (which v6 replaces), and nothing else.
#
# Deliberately NOT resolved here: a conflict whose incoming file needs a new
# dependency only v6 has (go.mod/go.sum are edited but not tidied), and the
# generated integration workflows. The caller runs `go mod tidy`, the
# generator, and a build before it pushes.
set -euo pipefail

CRUX_OLD='github.com/hivecommons/hive/crux'
CRUX_NEW='github.com/hivecommons/crux'
RETIRED_DIR='src/crux'
RETIRED_WORKFLOW='.github/workflows/crux-sync.yml'
# The file-size ratchet ran against src/crux; it moved to the module (#22792).
RETIRED_RATCHET='.github/workflows/crux-file-size-ratchet.yml'
V2_TESTS='.github/workflows/v2-tests.yml'
GO_WORK='src/go.work'
GO_MOD='src/go.mod'
ALLOWLIST='src/internal/testutil/dashboard_import_allowlist.txt'
WIRE_ALLOWLIST='src/internal/testutil/wire_contract_allowlist.txt'
RELEASE_LINES='.github/release-lines.yml'
SHELLCHECK_RATCHET='.shellcheck-ratchet.txt'
GOVERNANCE='.github/scripts/integration-governance.cjs'

# Files v7 owns semantically (not just by the import rewrite) because they
# describe or enforce the external-module boundary, plus the v7-line CI
# adaptations the Crux-name heuristic below cannot see. They keep v7's side
# of their conflict hunks, reset-to-v6 skips them, and the final Go-diff
# check exempts them. Keep in sync with the comments in each file and with
# the v7 tree: a v7-owned .go adaptation missing from this list fails the
# unknown-Go-edit guard below instead of being reset silently (#25247).
V7_KEEP=(
  .github/workflows/hive-action-smoke-tests.yml
  src/internal/settingsparity/settingsparity.go
  src/internal/testutil/crux_file_size_ratchet_test.go
  src/internal/testutil/crux_outbound_ratchet_test.go
  src/internal/testutil/sleep_ratchet_test.go
  src/pkg/config/coverage_package_partition_test.go
  src/pkg/config/env_vars_doc_parity_test.go
  src/pkg/github/cross_repo_verified_close_test.go
  src/pkg/hivectl/relay_intake.go
  src/pkg/hivectl/relay_permit.go
  src/pkg/hub/sandbox_policy_crux_copy_test.go
  src/pkg/policies/policy_tools_exist_test.go
  src/pkg/prosefilter/outbound_sites_test.go
  src/scripts/check-prometheusrule.sh
)

# Stopgap Go edits on v7 that v6 already supersedes, as PATH@BLOB. The merge
# takes v6's side of these files; V7_KEEP would keep the stopgap and drop
# v6's version. BLOB is the reviewed v7 content (git rev-parse v7:PATH), so
# any later v7 edit to the file beyond the Crux import rewrite is refused by
# the unknown-Go-edit guard again.
# Remove an entry once the sync that replaces the stopgap has merged.
#
# v6's #29013 relaxation of the integration producer workflow test (accept a
# literal persist-credentials: false next to the composed spelling), ported
# to v7 by #29029 so the ported gosec-gate-selftest job passes v7's producer
# test. The guard diffs v7 against the merge base, not against v6's tip, so
# until a sync carries v6's own side the port is indistinguishable from an
# unknown edit and the first regeneration after #29029 merges would refuse
# and push nothing (reproduced: resolver exit 1 at 2a94c4d4 x v6 d096ff18).
# This entry is v7-side only: the regeneration it lets through pins this
# script back to v6's copy (dropping the entry) and carries v6's side of the
# file, so later syncs never consult it.
V7_SUPERSEDED=(
  'src/pkg/github/integration_producer_workflows_test.go@03dea5936e0105b56725f3cdcc9bf292e3d1a445'
)

die() { echo "v7-sync-resolve: $*" >&2; exit 1; }
say() { echo "v7-sync-resolve: $*"; }

# keep_ours_hunks FILE: resolve a conflicted file by keeping the current
# branch's side of every conflict hunk and the merged content elsewhere, so
# the other side's changes outside the conflicting hunks survive. The base
# section of a diff3-style hunk (|||||||) is discarded with the incoming
# side.
keep_ours_hunks() {
  local f="$1"
  awk '
    /^<<<<<<< / { side = 1; next }
    /^\|\|\|\|\|\|\| / && side == 1 { side = 3; next }
    /^=======$/ && (side == 1 || side == 3) { side = 2; next }
    /^>>>>>>> / && side == 2 { side = 0; next }
    side != 2 && side != 3 { print }
  ' "${f}" > "${f}.resolved"
  mv "${f}.resolved" "${f}"
  git add -- "${f}"
}

# v7_owned PATH: does v7 own this path's content rather than just carrying
# the import rewrite of it? The V7_KEEP list first: entries there are owned
# by declaration, whatever their type. A non-Go file that mentions Crux in
# either version carries an externalization edit (a workflow that no longer
# addresses ./crux/..., NOTICE, a doc, a Dockerfile). Go files outside
# V7_KEEP are never owned: their only legitimate v7-side delta is the
# import rewrite, which the guard below and the final check enforce.
v7_owned() {
  local path="$1" entry
  for entry in "${V7_KEEP[@]}"; do
    [ "${path}" = "${entry}" ] && return 0
  done
  case "${path}" in
    *.go) return 1 ;;
    # The sync's own scripts name Crux but are maintained on v6. Keeping v7's
    # hunks left v7 a stale resolver and a test that skipped its cases.
    .github/scripts/v7-sync-*.sh|.github/scripts/test-v7-sync-resolve.sh) return 1 ;;
    # Its comments name Crux packages, but v6 maintains the list. Keeping v7's
    # hunks dropped an entry v6 added (#28879).
    "${WIRE_ALLOWLIST}") return 1 ;;
  esac
  # `|| true` on both: a path can exist on only one side, and pipefail would
  # otherwise surface that as the pipeline's status instead of grep's.
  if { git show "HEAD:${path}" 2>/dev/null || true
       git show "${theirs}:${path}" 2>/dev/null || true
     } | grep -qi 'crux'; then
    return 0
  fi
  return 1
}

# drop_superseded: filter stdin's paths, removing each one whose content on v7
# is exactly the stopgap V7_SUPERSEDED records for it.
drop_superseded() {
  local path blob
  while IFS= read -r path; do
    blob="$(git rev-parse -q --verify "HEAD:${path}" || true)"
    printf '%s\n' "${V7_SUPERSEDED[@]}" | grep -qxF -- "${path}@${blob}" \
      || printf '%s\n' "${path}"
  done
}

# superseded_paths: the PATH half of every V7_SUPERSEDED entry, one per line
# and none at all once the entries are removed after a sync merges. The guard
# matches changed paths against these, without the recorded blob.
superseded_paths() {
  local entry
  for entry in "${V7_SUPERSEDED[@]}"; do
    printf '%s\n' "${entry%%@*}"
  done
}

git rev-parse --git-dir >/dev/null 2>&1 || die "not a git checkout"
gitdir="$(git rev-parse --git-dir)"
[ -f "${gitdir}/MERGE_HEAD" ] || die "run this with a git merge in progress"
theirs="$(git rev-parse MERGE_HEAD)"

# --- 1. Resolve the conflicts by pattern -----------------------------------
#
# First, prove v7's own Go edits are all known: the conflict loop and the
# reset-to-v6 below take v6's side of everything that is not a v7-owned
# path, so a .go file v7 edited beyond the Crux import rewrite (an
# external-module test adaptation) would be reset with no diff left to see
# - the #25247 sync wiped that class four times before someone re-applied
# it by hand. Fail instead: v7's Go divergence from the merge base is the
# import rewrite plus the V7_KEEP adaptations, nothing else (a reviewed
# stopgap in V7_SUPERSEDED is safe to reset and passes). A hit means the
# path belongs in V7_KEEP, a V7_SUPERSEDED entry's blob needs re-recording
# after review, or the edit belongs back on v6; a maintainer decides which.
#
# Then the pattern itself. Delete-side conflicts (the retired module and
# workflow) keep v7's deletion. v2-tests.yml and the other v7-owned files
# keep the current branch's hunks. Everything else takes the incoming (v6)
# side.
unmerged="$(git status --porcelain | grep -E '^(DD|AU|UD|UA|DU|AA|UU) ' || true)"
[ -n "${unmerged}" ] || die "no conflicted paths; nothing to resolve"

base="$(git merge-base HEAD "${theirs}")"
[ -n "${base}" ] || die "no merge base between HEAD and ${theirs}"
unknown_go="$(git diff -U0 "${base}" HEAD -- '*.go' | awk \
  -v old="${CRUX_OLD}" -v new="${CRUX_NEW}" '
  /^diff --git / { f = $3; sub(/^a\//, "", f); removed = 0; next }
  /^(deleted|new) file mode/ { removed = 1; next }
  /^[+-][^+-]/ {
    if (!removed && index($0, old) == 0 && index($0, new) == 0) print f
  }
' | sort -u | grep -vxF -f <(printf '%s\n' "${V7_KEEP[@]}") \
  | drop_superseded || true)"
if [ -n "${unknown_go}" ]; then
  # A refusal must name a remedy that actually applies. A path V7_SUPERSEDED
  # lists is not an unknown edit: it is a recorded stopgap whose v7 content
  # has drifted from the reviewed blob, and neither V7_KEEP (which would keep
  # the stopgap and drop v6's version of the file) nor a bare revert is the
  # reviewed answer. Say so, and keep the unknown-edit refusal for the rest.
  drifted_go="$(printf '%s\n' "${unknown_go}" \
    | grep -xF -f <(superseded_paths) || true)"
  if [ -n "${drifted_go}" ]; then
    echo "v7-sync-resolve: a V7_SUPERSEDED file on v7 no longer matches its recorded blob," >&2
    echo "v7-sync-resolve: so only the recorded stopgap is safe to reset to v6. Review the new" >&2
    echo "v7-sync-resolve: content, then update the entry's blob (git rev-parse v7:PATH) or" >&2
    echo "v7-sync-resolve: revert the edit on v7. If a sync already replaced the stopgap, the" >&2
    echo "v7-sync-resolve: entry is stale: remove it from V7_SUPERSEDED and re-run:" >&2
    printf '%s\n' "${drifted_go}" >&2
  fi
  unknown_rest="$(printf '%s\n' "${unknown_go}" \
    | grep -vxF -f <(superseded_paths) || true)"
  if [ -n "${unknown_rest}" ]; then
    echo "v7-sync-resolve: v7 carries Go edits beyond the Crux rewrite that are not in V7_KEEP;" >&2
    echo "v7-sync-resolve: taking v6's side would drop them silently. Add them to V7_KEEP or revert them on v7:" >&2
    printf '%s\n' "${unknown_rest}" >&2
  fi
  exit 1
fi

while IFS= read -r entry; do
  [ -n "${entry}" ] || continue
  status="${entry%% *}"
  path="${entry#* }"
  case "${path}" in
    "${RETIRED_DIR}"/*|"${RETIRED_WORKFLOW}"|"${RETIRED_RATCHET}")
      git rm -q -f -- "${path}" ;;
    *)
      # A delete/modify conflict anywhere else is a v7 deletion the resolver
      # must not undo or a v6 deletion it must not keep by guessing.
      case "${status}" in
        DU|UD) die "delete/modify conflict outside the retired Crux paths: ${path}" ;;
      esac
      ;;
  esac
done <<<"${unmerged}"

# v2-tests.yml: keep the "ours" side of each conflict hunk (the current v7
# branch), keep the rest of the merged file.
if git status --porcelain -- "${V2_TESTS}" | grep -qE '^(AA|UU) '; then
  keep_ours_hunks "${V2_TESTS}"
fi

# Re-read the status once: the first loop staged deletions for the retired
# paths, and those are no longer conflicts.
remaining="$(git status --porcelain | grep -E '^(AA|UU|AU|UA|DU|UD) ' || true)"
take_theirs=()
keep_ours=()
while IFS= read -r entry; do
  [ -n "${entry}" ] || continue
  status="${entry%% *}"
  path="${entry#* }"
  case "${path}" in
    "${RETIRED_DIR}"/*|"${RETIRED_WORKFLOW}"|"${RETIRED_RATCHET}") continue ;;
  esac
  case "${status}" in
    DD|AU|UD|UA|DU|AA|UU) ;;
    *) continue ;;
  esac
  # The dashboard import allowlist is v6-maintained data: v6 adds and
  # justifies the entries, and the sed in section 3 rewrites their module
  # path to the external form. Keeping v7's side of its conflict hunks
  # silently dropped every entry v6 added inside the Crux block (#28450's
  # metricscache and proxy went missing that way and
  # TestDashboardImportRatchet failed on the merged tree, #28430), so it
  # takes v6's side like any other v6-maintained file and the rewrite
  # converts it below.
  case "${path}" in
    "${ALLOWLIST}") take_theirs+=("${path}"); continue ;;
  esac
  # A v7-owned file keeps v7's side of its conflict hunks (with v6's changes
  # outside them); everything else takes v6's side and the rewrite below
  # re-applies v7's transformation on top.
  if { [ "${status}" = AA ] || [ "${status}" = UU ]; } && v7_owned "${path}"; then
    keep_ours+=("${path}")
  else
    take_theirs+=("${path}")
  fi
done <<<"${remaining}"
if [ "${#keep_ours[@]}" -gt 0 ]; then
  for path in "${keep_ours[@]}"; do
    keep_ours_hunks "${path}"
  done
fi
if [ "${#take_theirs[@]}" -gt 0 ]; then
  # One checkout for the whole set: a per-path call costs seconds each in a
  # tree this size.
  git checkout --theirs -- "${take_theirs[@]}" 2>/dev/null \
    || die "cannot take v6's side of one or more conflicted paths"
  git add -- "${take_theirs[@]}"
fi

if git status --porcelain | grep -qE '^(DD|AU|UD|UA|DU|AA|UU) '; then
  die "conflicts remain after resolution"
fi

# The module is retired whether or not git saw a conflict: v6 can add a new
# file under src/crux, and a new file has nothing on v7 to conflict with.
if [ -e "${RETIRED_DIR}" ] || [ -n "$(git ls-files -- "${RETIRED_DIR}")" ]; then
  git rm -r -q -f --cached -- "${RETIRED_DIR}" 2>/dev/null || true
  rm -rf -- "${RETIRED_DIR}"
fi
git rm -q -f --ignore-unmatch -- "${RETIRED_WORKFLOW}" "${RETIRED_RATCHET}" 2>/dev/null || true

# v6's releases consume changelog.d fragments (compile them into CHANGELOG.md
# and delete them) while v7 has not compiled them yet, so the forward-merge
# carries v6's deletion and v7 silently loses release notes it still owes
# (the docs-currency review of #26961; e4ca0342ce restored thirteen fragments
# by hand after exactly that). Keep every fragment v7's tree still carries:
# v7's own releases compile them and drop them then. HEAD is still v7's
# pre-merge tip here, so this restores the fragment byte-identical.
while IFS="$(printf '\t')" read -r status path rest; do
  [ "${status}" = D ] || continue
  case "${path}" in
    changelog.d/*) git checkout HEAD -- "${path}" ;;
  esac
done <<<"$(git diff --name-status HEAD -- changelog.d/)"

# A fragment v6 added and released since the last sync never reached v7, so
# HEAD has no copy to restore. Take the text v6 released from the parent of
# the first-parent commit that deleted it. Only a deletion that also changed
# CHANGELOG.md is a release (a revert drops the note for good), and a path
# v7's own history already touched is v7's to keep or release.
while IFS= read -r path; do
  [ -n "${path}" ] || continue
  case "${path}" in
    changelog.d/*.md) ;;
    *) continue ;;
  esac
  [ ! -e "${path}" ] || continue
  ! git cat-file -e "${theirs}:${path}" 2>/dev/null || continue
  [ -z "$(git log -1 --format=%H "${base}..HEAD" -- "${path}")" ] || continue
  # On the merge base, so an earlier sync already merged this note and v7 left
  # it out. The log above cannot show that: it simplifies the merge away.
  ! git cat-file -e "${base}:${path}" 2>/dev/null || continue
  released="$(git log -1 --first-parent -m --diff-filter=D --format=%H \
    "${base}..${theirs}" -- "${path}")"
  [ -n "${released}" ] || continue
  ! git diff --quiet "${released}^1" "${released}" -- CHANGELOG.md || continue
  git checkout "${released}^1" -- "${path}"
done <<<"$(git log --first-parent -m --diff-filter=D --name-only --format= \
  "${base}..${theirs}" -- changelog.d/ | sort -u)"

# --- 2. Pin everything the merge touched back to v6's content --------------
#
# A 3-way merge can combine two sides into content neither has (two v6-origin
# additions at different offsets, for example). v7's tree is v6's tree, so any
# path that is not a Crux-specific file goes back to exactly v6's version. A
# path that exists only on v7 is content the resolver cannot re-apply, so it
# refuses unless it is Crux documentation or a changelog.d fragment v7 still
# owes a release note for. v7-owned paths (V7_KEEP, or the Crux-naming non-Go
# files) keep the merge result instead: their v7 side is the adaptation
# itself, not something the rewrite can re-apply.

reset_paths=()
while IFS="$(printf '\t')" read -r status path rest; do
  [ -n "${path}" ] || continue
  case "${status}" in
    A)
      v7_owned "${path}" && continue
      # A changelog.d fragment is v7's release-notes backlog, restored above
      # or carried from a hand restore (#26961); keep it, do not refuse it.
      case "${path}" in
        changelog.d/*) continue ;;
      esac
      # v7 added a file v6 does not have. That is v7-only content the resolver
      # cannot re-apply, so refuse instead of deleting it.
      die "v7-only addition outside the Crux externalization: ${path}"
      ;;
    M|T)
      v7_owned "${path}" && continue
      reset_paths+=("${path}")
      ;;
  esac
done <<<"$(git diff --cached --name-status "${theirs}")"

if [ "${#reset_paths[@]}" -gt 0 ]; then
  git checkout "${theirs}" -- "${reset_paths[@]}"
fi

# --- 3. Re-apply the external-module rewrite -------------------------------

# One scan, then a sed per matching file. A per-file grep over the whole tree
# costs thousands of processes and dominates the run time.
while IFS= read -r f; do
  # Two substitutions rather than one alternation: BSD sed has no \|.
  sed -i.bak \
    -e "s#\"${CRUX_OLD}/#\"${CRUX_NEW}/#g" \
    -e "s#\"${CRUX_OLD}\"#\"${CRUX_NEW}\"#g" "${f}"
  rm -f -- "${f}.bak"
done < <(grep -rl --include='*.go' "\"${CRUX_OLD}" . 2>/dev/null || true)

if [ -f "${ALLOWLIST}" ]; then
  # The file now takes v6's side in the merge, so the rewrite also carries
  # v6's header wording over to the external-module phrasing v7 kept there.
  sed -i.bak \
    -e "s#${CRUX_OLD}#${CRUX_NEW}#g" \
    -e 's/: the nested Crux module,/: the external Crux module on/' \
    -e 's/^# hivecommons\/hive#13536)/# this line)/' "${ALLOWLIST}"
  rm -f -- "${ALLOWLIST}.bak"
fi

# src/go.work: one module, no ./crux. Preserve the go directive rather than
# hard-coding a version that drifts with every toolchain bump.
[ -f "${GO_WORK}" ] || die "${GO_WORK} is missing"
go_version="$(sed -nE 's/^go ([0-9][0-9.]*)$/\1/p' "${GO_WORK}" | head -n 1)"
[ -n "${go_version}" ] || die "${GO_WORK} has no go directive"
{
  echo '// Workspace for the Go module in src/. Crux is consumed as the external'
  echo '// module github.com/hivecommons/crux (required by go.mod), so there is'
  echo '// only the root module here and a bare `./...` covers the whole in-repo'
  echo '// Go surface. The file stays so the Docker builds keep their single'
  echo '// module-download workspace layout and a future second module can be'
  echo '// added with one line.'
  echo "go ${go_version}"
  echo ''
  echo 'use ('
  printf '\t.\n'
  echo ')'
} > "${GO_WORK}.new"
mv "${GO_WORK}.new" "${GO_WORK}"

# src/go.mod: drop the nested module's require/replace and the comment block
# that explains it. The external require comes from v7's side of the merge;
# if it is absent, the caller can supply the version instead of guessing.
[ -f "${GO_MOD}" ] || die "${GO_MOD} is missing"
awk -v old="${CRUX_OLD}" '
  function flush() { for (i = 1; i <= nb; i++) print buf[i]; nb = 0 }
  {
    if ($0 ~ ("^[[:space:]]*" old " v0\\.0\\.0")) { nb = 0; next }
    if ($0 ~ ("^replace " old " =>")) { nb = 0; next }
    if ($0 ~ /^[[:space:]]*\/\//) { buf[++nb] = $0; next }
    flush(); print
  }
  END { flush() }
' "${GO_MOD}" > "${GO_MOD}.new"
mv "${GO_MOD}.new" "${GO_MOD}"

if ! grep -qE "^[[:space:]]*$(printf '%s' "${CRUX_NEW}" | sed 's#\.#\\.#g') v" "${GO_MOD}"; then
  [ -n "${CRUX_MODULE_VERSION:-}" ] \
    || die "${GO_MOD} has no require for ${CRUX_NEW}; set CRUX_MODULE_VERSION"
  awk -v line="	${CRUX_NEW} ${CRUX_MODULE_VERSION}" '
    /^require \(/ && !done { print; print line; done = 1; next }
    { print }
  ' "${GO_MOD}" > "${GO_MOD}.new"
  mv "${GO_MOD}.new" "${GO_MOD}"
fi

# .github/release-lines.yml: the retired workflow has no entry. Drop its
# classification together with the comment block immediately above it.
if grep -q '^  crux-sync\.yml:' "${RELEASE_LINES}"; then
  awk '
    /^  crux-sync\.yml:/ { nb = 0; next }
    /^  #/ { buf[++nb] = $0; next }
    { for (i = 1; i <= nb; i++) print buf[i]; nb = 0; print }
    END { for (i = 1; i <= nb; i++) print buf[i] }
  ' "${RELEASE_LINES}" > "${RELEASE_LINES}.new"
  mv "${RELEASE_LINES}.new" "${RELEASE_LINES}"
fi

# .shellcheck-ratchet.txt: an entry for a script this line does not have fails
# the ratchet, so the retired module's entries go with it.
if [ -f "${SHELLCHECK_RATCHET}" ]; then
  sed -i.bak -e "\\#^${RETIRED_DIR}/#d" "${SHELLCHECK_RATCHET}"
  rm -f -- "${SHELLCHECK_RATCHET}.bak"
fi

# A workflow v7 owns keeps v7's side of its conflicts, and with it the runner
# line v7 had. v6 decides which pool each job uses, so every job both lines
# have takes v6's runs-on (#28939: a job missed the pool split). Copying the
# line covers every routing v6 applies, without running each routing script
# with its list of jobs.
while IFS= read -r path; do
  [ -n "${path}" ] || continue
  git show "${theirs}:${path}" > "${path}.v6"
  awk '
    FNR == 1 { in_jobs = 0; job = "" }
    /^[^[:space:]#]/ { in_jobs = ($0 ~ /^jobs:/); job = "" }
    in_jobs && /^  [A-Za-z0-9_-]+:[[:space:]]*(#.*)?$/ {
      job = $1; sub(/:.*/, "", job)
    }
    in_jobs && job != "" && /^    runs-on:[[:space:]]*[^[:space:]#]/ {
      if (NR == FNR) runs_on[job] = $0
      else if (job in runs_on) $0 = runs_on[job]
    }
    NR != FNR { print }
  ' "${path}.v6" "${path}" > "${path}.new"
  cat "${path}.new" > "${path}"
  rm -f -- "${path}.v6" "${path}.new"
done <<<"$(git diff --name-only --diff-filter=M "${theirs}" -- .github/workflows)"

# --- 4. Coherence checks ---------------------------------------------------

git add -A

[ ! -e "${RETIRED_DIR}" ] || die "${RETIRED_DIR} is still present"
[ -z "$(git ls-files -- "${RETIRED_WORKFLOW}")" ] || die "${RETIRED_WORKFLOW} is still tracked"
! grep -q '\./crux' "${GO_WORK}" || die "${GO_WORK} still lists ./crux"
! grep -q "${CRUX_OLD}" "${GO_MOD}" || die "${GO_MOD} still requires the nested module"
grep -q "${CRUX_NEW}" "${GO_MOD}" || die "${GO_MOD} does not require ${CRUX_NEW}"
! grep -rq --include='*.go' "\"${CRUX_OLD}" . || die "in-tree Crux imports remain"
# git diff --check also reports plain whitespace, so look for the markers
# themselves. The three-token forms do not occur in normal source.
if git grep --cached -qE '^(<<<<<<< |\|\|\|\|\|\|\| |>>>>>>> )'; then
  die "conflict markers remain"
fi

# Re-pin the integration-governance trusted tree to the merged src/scripts
# tree, the same way v6-topup-autoresolve.sh does for the v5 -> v6 top-up.
if [ -f "${GOVERNANCE}" ] \
   && grep -qE "^const TRUSTED_SCRIPTS_TREE = '[0-9a-f]{40}';$" "${GOVERNANCE}"; then
  tree="$(git write-tree)"
  scripts_tree="$(git rev-parse "${tree}:src/scripts")"
  sed -i.bak -E \
    "s/^const TRUSTED_SCRIPTS_TREE = '[0-9a-f]{40}';$/const TRUSTED_SCRIPTS_TREE = '${scripts_tree}';/" \
    "${GOVERNANCE}"
  rm -f -- "${GOVERNANCE}.bak"
  git add -- "${GOVERNANCE}"
  say "re-pinned TRUSTED_SCRIPTS_TREE to ${scripts_tree}"
fi

# Every path the merge did not touch is untouched; every path it did touch is
# v6's content, a Crux-specific rewrite, or one of the files edited above.
# Anything else means v7 carries an edit the resolver does not know about, and
# it fails the run rather than dropping it silently.
# Go files may differ from v6 only on Crux import lines. Compute that in one
# diff pass: a per-file `git diff` is ~600 processes and dominates the run.
keep_go="$(printf '%s\n' "${V7_KEEP[@]}")"
bad_go="$(git diff --cached -U0 "${theirs}" -- '*.go' | awk '
  /^diff --git / { f = $3; sub(/^a\//, "", f); removed = 0; next }
  /^(deleted|new) file mode/ { removed = 1; next }
  /^[+-][^+-]/ {
    if (!removed && index($0, "github.com/hivecommons/hive/crux") == 0 \
        && index($0, "github.com/hivecommons/crux") == 0) print f
  }
' | sort -u | grep -vxF -f <(printf '%s\n' "${keep_go}") || true)"

unexpected=""
[ -z "${bad_go}" ] || unexpected="${bad_go}"$'\n'
while IFS="$(printf '\t')" read -r status path rest; do
  [ -n "${path}" ] || continue
  case "${status}" in
    D)
      case "${path}" in
        # A fragment v7's own release already consumed while v6 still carries
        # it: the deletion is the release mechanism working, not content loss
        # (v7's CHANGELOG.md has the note).
        "${RETIRED_DIR}"/*|"${RETIRED_WORKFLOW}"|"${RETIRED_RATCHET}"|\
        changelog.d/*) ;;
        *) unexpected="${unexpected}${status} ${path}"$'\n' ;;
      esac
      ;;
    A|M|T)
      v7_owned "${path}" && continue
      case "${path}" in
        *.go) ;;
        changelog.d/*) ;;
        "${GO_MOD}"|"src/go.sum"|"${GO_WORK}"|"src/go.work.sum"|\
        "${ALLOWLIST}"|"${RELEASE_LINES}"|"${GOVERNANCE}"|"${V2_TESTS}") ;;
        *) unexpected="${unexpected}${status} ${path}"$'\n' ;;
      esac
      ;;
  esac
done <<<"$(git diff --cached --name-status "${theirs}")"
if [ -n "${unexpected}" ]; then
  echo "v7-sync-resolve: unexpected changes against v6:" >&2
  printf '%s' "${unexpected}" >&2
  exit 1
fi

say "resolved; staged tree is v6 + the external Crux rewrite"
exit 0
