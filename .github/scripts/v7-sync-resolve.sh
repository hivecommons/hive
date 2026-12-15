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
#   - src/crux/** and .github/workflows/crux-sync.yml are deleted on v7.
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
#   - .github/workflows/v2-tests.yml keeps the current branch's side of its
#     conflict hunks: v6's side re-adds the in-tree crux/agent test shard,
#     which cannot exist on this line. v6's other changes to the file are kept.
#
# Every other conflicted file takes v6's side. That discards v7's side, which
# is only ever v6's older content plus the rewrite above; the rewrite below
# re-applies it. To prove that, the resolver then pins every path that still
# differs from v6 back to v6's content, except the Crux-specific files listed
# in V7_KEEP below. A v7-only edit the resolver does not know about therefore
# comes out as an unexpected diff and fails the run instead of being dropped
# silently.
#
# Deliberately NOT resolved here: a conflict whose incoming file needs a new
# dependency only v6 has (go.mod/go.sum are edited but not tidied), and the
# generated integration workflows. The caller runs `go mod tidy`, the
# generator, and a build before it pushes.
#
# Second mode, for the caller's build step: `v7-sync-resolve.sh
# --explain-build-failure BUILD_LOG`. When the post-resolve `go build` fails on
# undefined crux.* / external-module symbols, v6 added crux API the pinned
# external module lacks (#24038). The mode prints an actionable message naming
# the stale pin, the v6 src/crux commits since that pin to port, and the pin
# command, and exits 1. A build log without that signature exits 2 and prints
# nothing, so the caller keeps its own error. It does not port or bump anything.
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
RELEASE_LINES='.github/release-lines.yml'
GOVERNANCE='.github/scripts/integration-governance.cjs'

# Files v7 owns semantically (not just by the import rewrite) because they
# describe or enforce the external-module boundary. Reset-to-v6 skips them.
# Keep in sync with the comments in each file and with the v7 tree.
V7_KEEP=(
  src/internal/testutil/crux_file_size_ratchet_test.go
  src/internal/testutil/crux_outbound_ratchet_test.go
)

die() { echo "v7-sync-resolve: $*" >&2; exit 1; }
say() { echo "v7-sync-resolve: $*"; }

git rev-parse --git-dir >/dev/null 2>&1 || die "not a git checkout"
gitdir="$(git rev-parse --git-dir)"
[ -f "${gitdir}/MERGE_HEAD" ] || die "run this with a git merge in progress"
theirs="$(git rev-parse MERGE_HEAD)"

# --- Mode: explain a post-resolve build failure ----------------------------
explain_build_failure() {
  local log="$1" pin ts since commits
  [ -f "${log}" ] || die "build log not found: ${log}"
  # go build reports a missing symbol as `undefined: crux.X` (or pkg.X), or as
  # `has no field or method` / `does not contain package` for the module.
  grep -qE 'undefined: |has no field or method|does not contain package' "${log}" \
    || return 2
  grep -qiE 'crux' "${log}" || return 2
  pin="$(git show "HEAD:${GO_MOD}" 2>/dev/null \
    | sed -nE "s#^[[:space:]]*(require[[:space:]]+)?github\.com/hivecommons/crux (v[^[:space:]]+).*#\2#p" | head -n 1)"
  [ -n "${pin}" ] || pin="unknown"
  # A pseudo-version ends in -YYYYMMDDHHMMSS-<12 hex>: the timestamp bounds the
  # v6 src/crux history the pinned module already contains.
  ts="$(printf '%s' "${pin}" | sed -nE 's/.*-([0-9]{14})-[0-9a-f]{12}.*/\1/p')"
  since=""
  if [ -n "${ts}" ]; then
    since="${ts:0:4}-${ts:4:2}-${ts:6:2}T${ts:8:2}:${ts:10:2}:${ts:12:2}Z"
    commits="$(git log --format='    %h %s' --since="${since}" "${theirs}" -- "${RETIRED_DIR}" 2>/dev/null || true)"
  else
    commits="$(git log --format='    %h %s' -n 20 "${theirs}" -- "${RETIRED_DIR}" 2>/dev/null || true)"
  fi
  [ -n "${commits}" ] || commits="    (none found; compare v6's ${RETIRED_DIR} with the pinned module by hand)"
  {
    echo "v7-sync-resolve: the build failed on undefined ${CRUX_NEW} symbols: the pinned external module is stale."
    echo "  Stale pin: ${CRUX_NEW} ${pin}"
    if [ -n "${since}" ]; then
      echo "  v6 ${RETIRED_DIR} commits since the pin (${since}) to port to the crux repo:"
    else
      echo "  Latest v6 ${RETIRED_DIR} commits (the pin has no timestamp, so the list is unbounded) to port to the crux repo:"
    fi
    echo "${commits}"
    echo "  Next: port those commits to ${CRUX_NEW} (path + import rewrite, as src/scripts/crux-publish.sh does) and merge the port PR there. Then on v7 run"
    echo "    (cd src && go get ${CRUX_NEW}@<ported-commit> && go mod tidy) && bash src/scripts/generate-notice.sh"
    echo "  and re-run v7-sync. See #24038."
  } >&2
  return 1
}

if [ "${1:-}" = "--explain-build-failure" ]; then
  [ -n "${2:-}" ] || die "usage: $0 --explain-build-failure BUILD_LOG"
  rc=0
  explain_build_failure "$2" || rc=$?
  exit "${rc}"
fi

# --- 1. Resolve the conflicts by pattern -----------------------------------
#
# Delete-side conflicts (the retired module and workflow) keep v7's deletion.
# v2-tests.yml keeps the current branch's hunks. Everything else takes the
# incoming (v6) side.
unmerged="$(git status --porcelain | grep -E '^(DD|AU|UD|UA|DU|AA|UU) ' || true)"
[ -n "${unmerged}" ] || die "no conflicted paths; nothing to resolve"

while IFS= read -r entry; do
  [ -n "${entry}" ] || continue
  status="${entry%% *}"
  path="${entry#* }"
  case "${path}" in
    "${RETIRED_DIR}"/*|"${RETIRED_WORKFLOW}")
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
# branch), keep the rest of the merged file. The base section of a
# diff3-style hunk (|||||||) is discarded with the incoming side.
if git status --porcelain -- "${V2_TESTS}" | grep -qE '^(AA|UU) '; then
  awk '
    /^<<<<<<< / { side = 1; next }
    /^\|\|\|\|\|\|\| / && side == 1 { side = 3; next }
    /^=======$/ && (side == 1 || side == 3) { side = 2; next }
    /^>>>>>>> / && side == 2 { side = 0; next }
    side != 2 { print }
  ' "${V2_TESTS}" > "${V2_TESTS}.resolved"
  mv "${V2_TESTS}.resolved" "${V2_TESTS}"
  git add -- "${V2_TESTS}"
fi

# Re-read the status once: the first loop staged deletions for the retired
# paths, and those are no longer conflicts.
remaining="$(git status --porcelain | grep -E '^(AA|UU|AU|UA|DU|UD) ' || true)"
take_theirs=()
while IFS= read -r entry; do
  [ -n "${entry}" ] || continue
  status="${entry%% *}"
  path="${entry#* }"
  case "${path}" in
    "${RETIRED_DIR}"/*|"${RETIRED_WORKFLOW}") continue ;;
  esac
  case "${status}" in
    DD|AU|UD|UA|DU|AA|UU) ;;
    *) continue ;;
  esac
  take_theirs+=("${path}")
done <<<"${remaining}"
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
git rm -q -f --ignore-unmatch -- "${RETIRED_WORKFLOW}" 2>/dev/null || true

# --- 2. Pin everything the merge touched back to v6's content --------------
#
# A 3-way merge can combine two sides into content neither has (two v6-origin
# additions at different offsets, for example). v7's tree is v6's tree, so any
# path that is not a Crux-specific file goes back to exactly v6's version. A
# path that exists only on v7 is content the resolver cannot re-apply, so it
# refuses unless it is Crux documentation.
v7_owned() {
  local path="$1" entry
  for entry in "${V7_KEEP[@]}"; do
    [ "${path}" = "${entry}" ] && return 0
  done
  # A non-Go file that mentions Crux in either version carries an
  # externalization edit (a workflow that no longer addresses ./crux/...,
  # NOTICE, a doc, a Dockerfile). Keep the merge result for it.
  case "${path}" in
    *.go) return 1 ;;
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

reset_paths=()
while IFS="$(printf '\t')" read -r status path rest; do
  [ -n "${path}" ] || continue
  case "${status}" in
    A)
      v7_owned "${path}" && continue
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
  sed -i.bak "s#${CRUX_OLD}#${CRUX_NEW}#g" "${ALLOWLIST}"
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
        "${RETIRED_DIR}"/*|"${RETIRED_WORKFLOW}"|"${RETIRED_RATCHET}") ;;
        *) unexpected="${unexpected}${status} ${path}"$'\n' ;;
      esac
      ;;
    A|M|T)
      v7_owned "${path}" && continue
      case "${path}" in
        *.go) ;;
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
