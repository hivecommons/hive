#!/usr/bin/env bash
# test-tagged-release-signoff.sh — pin the release merge commit's sign-off.
#
# Why this exists (#24045)
#
# tagged-release.yml merges each release PR through
# `gh api -X PUT /pulls/{n}/merge` with `merge_method=merge`. GitHub
# synthesises that merge commit server-side, so its body comes from whatever
# `commit_message` the call passes — and an omitted message yields an empty
# body with no trailer. Eight such commits reached v6 on 2026-12-15
# (a654ca27, 45bf48ed, d37f1cb8, cfc837d6, c6b7b423, 038e86cc, 28ddb092,
# 5efca05b). They are invisible on v6, which merges through Tide, but the
# next v6 -> v7 forward merge carries them into v7, where the DCO provider
# flags them and `native-queue-policy` fails closed. That PR (#24045) could
# not be repaired: the head is a regenerated bot branch and the commits sit
# on protected history. The hive then burned six fix re-dispatches against a
# SHA that cannot change and escalated to needs-human.
#
# Two invariants keep that from recurring, and both are cheap to lose by
# accident:
#
#   1. The merge call passes a commit_message whose trailer is a sign-off.
#      The version must be interpolated outside the ANSI-C quoted fragment:
#      `$'...'` does not expand ${VERSION}, so a message written entirely
#      inside it lands the literal text "v${VERSION}" in the release commit.
#   2. The workflow reads the merged commit back and fails the release when
#      the trailer is missing. The merge is irreversible at that point, but a
#      failed release is loud and attributable; a silent unsigned merge commit
#      is not.

set -u -o pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORKFLOW="${REPO_ROOT}/.github/workflows/tagged-release.yml"

fail=0
pass=0

ok() { pass=$((pass + 1)); }
bad() {
  fail=$((fail + 1))
  echo "FAIL: $*" >&2
}

[ -f "$WORKFLOW" ] || {
  echo "FAIL: ${WORKFLOW} is missing" >&2
  exit 1
}

# 1. The merge call sends an interpolated message variable.
if grep -qE -- '-f commit_message="\$\{merge_message\}"' "$WORKFLOW"; then
  ok
else
  bad "the release merge call does not pass -f commit_message=\"\${merge_message}\""
fi

# 2. That variable carries a sign-off trailer naming a real address.
if grep -qE 'Signed-off-by: \$\{RELEASE_SIGNOFF\}' "$WORKFLOW"; then
  ok
else
  bad "merge_message no longer ends with a Signed-off-by trailer"
fi

# 3. The version is interpolated, not frozen inside the ANSI-C quoted part.
if grep -qE 'merge_message="release: v\$\{VERSION\}"' "$WORKFLOW"; then
  ok
else
  bad "merge_message must start with a double-quoted \"release: v\${VERSION}\" so the version expands"
fi

# 4. No regression to the non-expanding form that shipped first.
if grep -qE "commit_message=\\\$'" "$WORKFLOW"; then
  bad "commit_message is back to the ANSI-C quoted form, which does not expand \${VERSION}"
else
  ok
fi

# 5. The merged commit is read back and the trailer asserted.
if grep -qE 'commits/\$\{release_sha\}' "$WORKFLOW"; then
  ok
else
  bad "the workflow does not read the merged commit back"
fi
if grep -qE "grep -qE '\^Signed-off-by:" "$WORKFLOW"; then
  ok
else
  bad "the read-back does not assert a Signed-off-by trailer on the merge commit"
fi

echo "tagged-release sign-off invariants: ${pass} passed, ${fail} failed"
[ "$fail" -eq 0 ]
