#!/usr/bin/env bash
# Deterministic changelog.d fragment guard shared by CI and the PR-open precheck.
set -euo pipefail

work_dir=$(mktemp -d)
trap 'rm -rf "$work_dir"' EXIT

base_ref="${BASE_REF:-${1:-}}"
if [ -z "$base_ref" ]; then
  echo "BASE_REF (or first argument) is required" >&2
  exit 2
fi
has_no_changelog_label="${HAS_NO_CHANGELOG_LABEL:-false}"
diff_base="${BASE_SHA:-origin/${base_ref}}"

# Optional, used only to name the fragment a failing PR should add (#24596):
# PR_NUMBER and PR_TITLE come from the pull_request event in CI and from the
# PR object in the integration precheck; HEAD_REF is read below.
pr_number="${PR_NUMBER:-}"
pr_title="${PR_TITLE:-}"

# category_for TEXT — the changelog category a PR title or branch name implies,
# or nothing when it implies none. The workflow's autofix step creates exactly
# the file this guard names (SUGGESTED_OUT), so the two never disagree.
category_for() {
  local lower
  lower="$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')"
  case "$lower" in
    *🐛*|fix*|bug*|*"fix("*|*"fix:"*|*"fix/"*)            echo fixed ;;
    *✨*|feat*|add*|*"feat("*|*"feat:"*|*"feat/"*)        echo added ;;
    *🔒*|*security*|*"sec("*|*"sec:"*|*"sec/"*|*cve-*)     echo security ;;
    *deprecat*)                                            echo deprecated ;;
  esac
}

# Forward-merge sync PRs (v5-topup.yml / v6-topup.yml and the hand-rolled ones
# opened when those conflict) carry the source line's whole history, so the
# three-dot diff below re-attributes every carried src/ change and the
# release-time CHANGELOG.md compilation edit to the sync PR — it can never
# satisfy this guard, and each carried change already passed it on its own PR
# (#7783). Human-opened top-ups live on sync/*; agent-opened ones are forced
# onto <lane>/sync-vN-to-vM by the push broker, which the workflow's own
# sync/* exemption missed and then autofixed with a bogus fragment (#10475).
# Exempting here too keeps the autofix (gated on this script failing) from
# ever pushing to a sync branch, whatever the workflow-level check does.
head_ref="${HEAD_REF:-${GITHUB_HEAD_REF:-}}"
case "$head_ref" in
  sync/*|*/sync-v[0-9]*-to-v[0-9]*)
    echo "OK: forward-merge sync branch '$head_ref' — carried changes passed the guard on their own PRs; no fragment needed."
    exit 0
    ;;
esac

# Two views of the diff: ALL changed paths (deletions included — a PR that only
# removes code is still a code change an operator can see), and paths still
# present at HEAD (a deleted fragment can be neither validated nor counted).
# --no-replace-objects (#28988): in CI this script runs after PR-tree scripts
# (the workflow-boundary unit test), and a `git replace` they planted could
# otherwise stand an impostor in for BASE_SHA whose diff against HEAD is empty
# — an unchanged PR, a green guard.
git --no-replace-objects diff --name-only "${diff_base}...HEAD" > "$work_dir"/changed-files.txt
git --no-replace-objects diff --name-only --diff-filter=d "${diff_base}...HEAD" > "$work_dir"/present-files.txt
echo "Changed files vs merge base with origin/${base_ref}:"
sed 's/^/  /' "$work_dir"/changed-files.txt

grep -E '^changelog\.d/[^/]+\.md$' "$work_dir"/present-files.txt | grep -v '^changelog\.d/README\.md$' > "$work_dir"/fragments.txt || true
bad=0

# compile-changelog.sh only reads the repo-root changelog.d/, so a fragment
# under src/changelog.d/ never reaches CHANGELOG.md, and the code-change check
# below would count it as "src/ code" and let the autofix add a title-only
# twin (#11919). Deletions are fine: moving fragments out must pass.
grep -E '^src/changelog\.d/[^/]+\.md$' "$work_dir"/present-files.txt | grep -v '^src/changelog\.d/README\.md$' > "$work_dir"/misplaced.txt || true
while IFS= read -r f; do
  [ -z "$f" ] && continue
  echo "::error file=$f::fragment is under src/changelog.d/; fragments live in changelog.d/ at the repo root — run: git mv $f changelog.d/$(basename "$f")"
  bad=1
done < "$work_dir"/misplaced.txt
if [ "$bad" -ne 0 ]; then
  if [ -n "${MISPLACED_OUT:-}" ]; then
    cp "$work_dir"/misplaced.txt "$MISPLACED_OUT"
  fi
  exit 1
fi

while IFS= read -r f; do
  [ -z "$f" ] && continue
  base="$(basename "$f")"
  if ! printf '%s' "$base" | grep -qE '^(added|changed|deprecated|fixed|security)-[A-Za-z0-9][A-Za-z0-9._-]*\.md$'; then
    # Name the rename when the prefix is a near miss (fix-, feat-, ...), the
    # usual agent slip (#24596).
    fix_hint=""
    rest="${base#*-}"
    case "${base%%-*}" in
      fix|fixes|bug|bugfix)       fix_hint="fixed" ;;
      add|adds|feat|feature)      fix_hint="added" ;;
      change|changes|chore|perf|refactor) fix_hint="changed" ;;
      deprecate|deprecates)       fix_hint="deprecated" ;;
      sec|secure)                 fix_hint="security" ;;
    esac
    if [ -n "$fix_hint" ] && [ "$rest" != "$base" ] && printf '%s' "$rest" | grep -qE '^[A-Za-z0-9][A-Za-z0-9._-]*\.md$'; then
      fix_hint=" — run: git mv $f changelog.d/${fix_hint}-${rest}"
    else
      fix_hint=""
    fi
    echo "::error file=$f::fragment name must be <category>-<pr-or-slug>.md with category exactly one of added/changed/deprecated/fixed/security (see changelog.d/README.md)${fix_hint}"
    bad=1
    continue
  fi
  first_line="$(grep -m1 '[^[:space:]]' "$f" || true)"
  case "$first_line" in
    '- '*|'<!-- release:'*|'<!--release:'*) ;;
    *)
      echo "::error file=$f::a fragment must start with a '- ' entry bullet (or a '<!-- release: major|minor|patch -->' marker) — it IS the entry; the compiler owns the ### headings"
      bad=1
      ;;
  esac
  # A fragment persists until the next release consumes it, and a
  # `<!-- release: none -->` marker is exactly what prevents that release — so
  # one in a fragment vetoes every later merge, forever (#12928 stalled the
  # release train for three weeks this way). Test-only/no-op changes want the
  # `no-changelog` label and no fragment, not a none marker.
  if grep -qE '<!-- *release: *none *-->' "$f"; then
    echo "::error file=$f::'<!-- release: none -->' is not allowed in a fragment: fragments accumulate until a release is cut, so this marker would block every release until a human deletes it. Delete the fragment (and label the PR no-changelog) if the change is not user-visible; only major|minor|patch markers may ride in a fragment."
    bad=1
  fi
done < "$work_dir"/fragments.txt
if [ "$bad" -ne 0 ]; then
  exit 1
fi

grep -E '^src/' "$work_dir"/changed-files.txt \
  | grep -vE '^src/docs/' \
  | grep -vE '^src/changelog\.d/' \
  | grep -vE '_test\.go$' \
  | grep -vE '^src/(deploy|scripts)/test[-_][^/]+\.sh$' \
  > "$work_dir"/code-files.txt || true

if [ ! -s "$work_dir"/code-files.txt ]; then
  echo "OK: no non-exempt code changes under src/ — no fragment needed."
  exit 0
fi
echo "Code files that make this PR changelog-relevant:"
sed 's/^/  /' "$work_dir"/code-files.txt

if [ -s "$work_dir"/fragments.txt ]; then
  echo "OK: the PR adds a changelog.d fragment."
  exit 0
fi

if [ "$has_no_changelog_label" = "true" ]; then
  echo "OK: the PR carries the no-changelog label — author judged it not user-visible."
  exit 0
fi

# Name the exact file to create (#24596): an author handed a filename writes
# the right one first time. Category from the PR title, else the branch name;
# id from the PR number plus a slug of the branch's last segment.
category="$(category_for "$pr_title")"
[ -n "$category" ] || category="$(category_for "$head_ref")"
[ -n "$category" ] || category=changed
slug="$(printf '%s' "${head_ref##*/}" | tr '[:upper:]' '[:lower:]' | sed -E 's/[^a-z0-9]+/-/g; s/^-+//; s/-+$//' | cut -c1-48 | sed -E 's/-+$//')"
id="$pr_number"
if [ -n "$slug" ]; then
  id="${id:+$id-}$slug"
fi
[ -n "$id" ] || id="<pr-or-slug>"
suggested="changelog.d/${category}-${id}.md"
if [ -n "${SUGGESTED_OUT:-}" ]; then
  printf '%s\n' "$suggested" > "$SUGGESTED_OUT"
fi

if grep -qx 'CHANGELOG.md' "$work_dir"/changed-files.txt; then
  echo "::error::This PR edits CHANGELOG.md's Unreleased section directly. Move the entry into $suggested (see below; #5675)."
fi

echo "::error::src/ code changed without a changelog.d fragment: create $suggested (one '- ' bullet), or label the PR no-changelog if the change is not user-visible (#5675)"
cat <<GUIDANCE

CHANGELOG FRAGMENT GUARD (#5675):

This PR changes code under src/ and neither adds a changelog fragment nor carries
the \`no-changelog\` label.

If the change is user-visible, create this file (from the repository root):

  $suggested

Its content is exactly your entry: one '- ' bullet of one or two sentences in
the voice of CHANGELOG.md (what changed for an operator, with the issue link).
Change the category prefix if it is wrong; it must be exactly one of
added | changed | deprecated | fixed | security (not fix-, feat-, ...).

changelog.d/ is at the repository root, NOT under src/ (src/changelog.d/ is
never compiled and fails this guard). From inside src/, write ../$suggested

If the change is not user-visible (refactor, dependency churn, test plumbing),
the \`no-changelog\` label exempts it instead: add it, or ask a maintainer to
(\`gh pr edit ${pr_number:-<pr>} --add-label no-changelog\`). Do NOT append to CHANGELOG.md's
Unreleased section.
GUIDANCE
exit 1
