#!/usr/bin/env bash
# test-check-roadmap-lines.sh — executes src/scripts/check-roadmap-lines.sh
# against fixtures to prove it still detects the failures it exists to catch
# (#26017).
#
# The guard exists because the roadmap line-status tables were hand-edited
# after every release-line cut and lagged the configuration four times
# (#8167, #7599, #8251, #22896) with nothing red. Each case below is one of
# those lags, replayed against the repository's real files with a one-line
# mutation, so a checker that has quietly stopped detecting anything fails
# here instead of passing the CI step for the wrong reason.
#
# Usage: src/scripts/test-check-roadmap-lines.sh
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
GUARD="${HERE}/check-roadmap-lines.sh"
REAL_MANIFEST="${REPO_ROOT}/.github/release-lines.yml"
REAL_WORKFLOWS="${REPO_ROOT}/.github/workflows"
REAL_DOCS_ROADMAP="${REPO_ROOT}/src/docs/roadmap.md"
REAL_ROOT_ROADMAP="${REPO_ROOT}/ROADMAP.md"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fail=0
pass() { echo "  ok: $*"; }
bad()  { echo "  FAIL: $*"; fail=1; }

# expect <expected-exit> <description> -- <guard args...>
# On an unexpected result the guard's own output is echoed, since that output
# is the thing under test.
expect() {
  local want="$1" desc="$2"; shift 3
  local out rc
  out="$(bash "$GUARD" "$@" 2>&1)"; rc=$?
  if [[ $rc -eq $want ]]; then
    LAST_OUT="$out"
    pass "$desc"
    return 0
  fi
  bad "$desc (guard exited ${rc}, expected ${want})"
  echo "$out" | sed 's/^/      | /'
  LAST_OUT="$out"
  return 1
}

expect_mentions() {
  local needle="$1" desc="$2"
  if grep -qF -- "$needle" <<< "$LAST_OUT"; then
    pass "$desc"
  else
    bad "$desc (no mention of '${needle}' in the guard's output)"
    echo "$LAST_OUT" | sed 's/^/      | /'
  fi
}

echo "== Roadmap drift guard self-test =="

# ---------------------------------------------------------------------------
# 1. The repository as it stands is in sync — and the run asserts every
#    surface, so deleting a check from the guard (or a claim from the docs)
#    is a failing test rather than a quieter guard.
# ---------------------------------------------------------------------------
expect 0 "the repository's roadmap tables are in sync" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "$REAL_DOCS_ROADMAP" "$REAL_ROOT_ROADMAP"
expect_mentions "publishes 'edge'" "the real run asserts docker.yml's channel rows"
expect_mentions "allow-list claim" "the real run asserts the allow-list claims"
expect_mentions "names the stable promotion" "the real run asserts stable ownership"

# ---------------------------------------------------------------------------
# 2. THE DEMONSTRATION (#26017's acceptance criterion): cut a plausible
#    future release line in the manifest and change nothing else. Both
#    tables must be reported as missing its row — the docs half of the
#    release-line cut that release-line-guard.md step 9 exists for.
# ---------------------------------------------------------------------------
sed -E 's/^(release_lines: \[[^]]*)\]/\1, v8]/' "$REAL_MANIFEST" > "${TMP}/v8-manifest.yml"
expect 1 "a new release line with no docs edits fails the check" -- \
  "${TMP}/v8-manifest.yml" "$REAL_WORKFLOWS" "$REAL_DOCS_ROADMAP" "$REAL_ROOT_ROADMAP"
expect_mentions "has no row for v8" "the failure names the line the tables do not cover"

# ---------------------------------------------------------------------------
# 3. The exact pre-fix drift: the operator table claims the release
#    allow-list is still the pre-re-cut set.
# ---------------------------------------------------------------------------
sed 's/`\[v5, v6, v7\]`/`[v4, v5]`/' "$REAL_DOCS_ROADMAP" > "${TMP}/stale-allowlist.md"
expect 1 "a stale allow-list claim in the status table fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "${TMP}/stale-allowlist.md" "$REAL_ROOT_ROADMAP"
expect_mentions "claims the release allow-list is '[v4, v5]'" "the failure quotes the stale list"

# ---------------------------------------------------------------------------
# 4. A channel on the wrong row: v7's row claims `candidate` (docker.yml
#    assigns candidate to v6). The pre-fix table did this with `edge` on the
#    v6 row.
# ---------------------------------------------------------------------------
sed 's/`edge`/`candidate`/' "$REAL_DOCS_ROADMAP" > "${TMP}/wrong-channel.md"
expect 1 "a channel word in a non-owning row fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "${TMP}/wrong-channel.md" "$REAL_ROOT_ROADMAP"
expect_mentions "which docker.yml assigns to v6" "the failure names the owning line"

# ---------------------------------------------------------------------------
# 5. The most operator-critical pre-fix lie: a row claiming to be the
#    stable line when stable follows another line's candidate.
# ---------------------------------------------------------------------------
sed 's#^| v5 |.*#| v5 | Supported stable line since 2026-09-21 | `stable` and `candidate` follow v5. |#' \
  "$REAL_DOCS_ROADMAP" > "${TMP}/wrong-stable.md"
expect 1 "a non-owning row claiming stable fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "${TMP}/wrong-stable.md" "$REAL_ROOT_ROADMAP"
expect_mentions "stable is promoted from v6's candidate" "the failure names where stable is promoted from"

# ---------------------------------------------------------------------------
# 6. A retired line presented as current: v4's row without the retirement
#    wording (the pre-fix table kept a live support window for it).
# ---------------------------------------------------------------------------
sed 's#^| v4 |.*#| v4 | Maintenance line | Security and critical fixes only. |#' \
  "$REAL_DOCS_ROADMAP" > "${TMP}/zombie-v4.md"
expect 1 "a non-release line presented as current fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "${TMP}/zombie-v4.md" "$REAL_ROOT_ROADMAP"
expect_mentions "presented as a current line" "the failure names the zombie row"

# ---------------------------------------------------------------------------
# 7. The root roadmap can drift on its own: drop its v7 row.
# ---------------------------------------------------------------------------
sed '/^| v7 |/d' "$REAL_ROOT_ROADMAP" > "${TMP}/no-v7-root.md"
expect 1 "ROADMAP.md missing a release-line row fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "$REAL_DOCS_ROADMAP" "${TMP}/no-v7-root.md"
expect_mentions "'Release lines at a glance' has no row for v7" "the failure names the root table"

# ---------------------------------------------------------------------------
# 8. Guard rot: the section itself gone. A checker that silently checks
#    nothing when its anchor heading is renamed would pass case 1 for the
#    wrong reason.
# ---------------------------------------------------------------------------
sed '/^## Release status and operator action/d' "$REAL_DOCS_ROADMAP" > "${TMP}/no-section.md"
expect 1 "a missing status section fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "${TMP}/no-section.md" "$REAL_ROOT_ROADMAP"
expect_mentions "has no '## Release status and operator action' section" "the failure names the missing section"

# ---------------------------------------------------------------------------
# 9. Guard rot, docker.yml side: the CHANNELS case rows renamed or moved
#    leaves the channel-ownership check asserting nothing.
# ---------------------------------------------------------------------------
mkdir -p "${TMP}/workflows"
grep -v 'CHANNELS=' "$REAL_WORKFLOWS/docker.yml" > "${TMP}/workflows/docker.yml"
expect 1 "a docker.yml without CHANNELS rows fails" -- \
  "$REAL_MANIFEST" "${TMP}/workflows" "$REAL_DOCS_ROADMAP" "$REAL_ROOT_ROADMAP"
expect_mentions "asserting nothing" "the failure says the channel check is empty"

# ---------------------------------------------------------------------------
# 10. No false positive from link targets: `grep -w` treats hyphens as word
#     boundaries, so a non-owning row linking stable-soak-policy.md must not
#     count as a `stable` claim (#26031 review). The v5 row (which owns no
#     channel) gains such a link — with link text that names no channel — and
#     the guard must still pass.
# ---------------------------------------------------------------------------
sed '/^| v5 |/ s/|$/ See the [soak policy](stable-soak-policy.md). |/' \
  "$REAL_DOCS_ROADMAP" > "${TMP}/link-target.md"
expect 0 "a non-owning row linking stable-soak-policy.md is not a stable claim" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "${TMP}/link-target.md" "$REAL_ROOT_ROADMAP"

# ---------------------------------------------------------------------------
# 11. The zombie form of the retirement drift: a v4 row that says "EOL" but
#     pins the end of the window to a date still in the future. The substring
#     match alone would pass it (#26031 review). The date is generated one
#     year out so the case never rots.
# ---------------------------------------------------------------------------
future_eol="$(date -u -d '+1 year' +%F)"
sed "s#^| v4 |.*#| v4 | Maintenance line | Security and critical fixes until EOL ${future_eol}. |#" \
  "$REAL_DOCS_ROADMAP" > "${TMP}/zombie-window.md"
expect 1 "a retired-worded row with a still-future EOL date fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "${TMP}/zombie-window.md" "$REAL_ROOT_ROADMAP"
expect_mentions "still names the future date ${future_eol}" "the failure quotes the zombie window's date"

# ---------------------------------------------------------------------------
# 12. The owning row that never names its channel: v6's row drops the word
#     `candidate` (docker.yml still assigns candidate to v6). An operator
#     reading the table could not tell what the line publishes.
# ---------------------------------------------------------------------------
sed 's/`candidate` is built from v6 and promoted to `stable`/Built from v6 and promoted to `stable`/' \
  "$REAL_DOCS_ROADMAP" > "${TMP}/no-channel-word.md"
expect 1 "an owning row that never names its channel fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "${TMP}/no-channel-word.md" "$REAL_ROOT_ROADMAP"
expect_mentions "never names its channel 'candidate'" "the failure names the missing channel word"

# ---------------------------------------------------------------------------
# 13. The root roadmap's allow-list can drift on its own: a stale backticked
#     list inside ROADMAP.md's at-a-glance section must fail, not only the
#     docs-tree table's.
# ---------------------------------------------------------------------------
sed '/^| v7 |/a\
The release allowlist is `[v4, v5]`.
' "$REAL_ROOT_ROADMAP" > "${TMP}/root-allowlist.md"
expect 1 "a stale allow-list claim in ROADMAP.md fails" -- \
  "$REAL_MANIFEST" "$REAL_WORKFLOWS" "$REAL_DOCS_ROADMAP" "${TMP}/root-allowlist.md"
expect_mentions "claims the release allow-list is '[v4, v5]'" "the failure names the root file's stale list"

# ---------------------------------------------------------------------------
# 14. Guard rot on the ownership map: docker.yml assigning one channel to two
#     release lines (v6 claiming edge as well as v7) must fail — a roadmap row
#     cannot say which line owns the word.
# ---------------------------------------------------------------------------
mkdir -p "${TMP}/workflows-dup"
sed 's/v6) CHANNELS=candidate/v6) CHANNELS=edge/' \
  "$REAL_WORKFLOWS/docker.yml" > "${TMP}/workflows-dup/docker.yml"
expect 1 "docker.yml assigning one channel to two release lines fails" -- \
  "$REAL_MANIFEST" "${TMP}/workflows-dup" "$REAL_DOCS_ROADMAP" "$REAL_ROOT_ROADMAP"
expect_mentions "assigns channel 'edge' to both" "the failure names the conflicting owners"

echo
if [[ $fail -ne 0 ]]; then
  echo "RESULT: FAIL — the roadmap drift guard no longer detects every drift class."
  exit 1
fi
echo "RESULT: PASS — the roadmap drift guard detects every drift class it exists for."
