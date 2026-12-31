#!/usr/bin/env bash
# check-action-pins.sh — assert every SHA-pinned GitHub Action actually exists.
#
# WHY: tagged-release.yml shipped `anchore/sbom-action@f4dccdb4...`, a 40-hex
# SHA that resolves to no commit in that repository (#4908). It LOOKS like a
# correct pin
# — right shape, plausible `# v0.20.9` comment beside it — and nothing catches a
# fabricated SHA until the workflow runs and dies at "Prepare all required
# actions". For a tag-triggered release workflow that means the break is only
# discovered when someone cuts a release, which is the worst time to find it.
#
# This checks the pin shape statically and, when a token is available, resolves
# each SHA against the GitHub API.
#
# Usage: src/scripts/check-action-pins.sh [workflow-dir]
set -uo pipefail

DIR="${1:-.github/workflows}"
fail=0
RESOLVE_ERR=""

# Every `uses:` on a third-party action must be a 40-hex SHA, not a tag or
# branch. A moving ref is a supply-chain hole; that part is shape-only and needs
# no network.
while IFS= read -r line; do
  file="${line%%:*}"
  ref="$(printf '%s' "$line" | grep -oE '[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+@[^ ]+' | head -1)"
  [ -z "$ref" ] && continue
  sha="${ref#*@}"
  case "$sha" in
    [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) ;;
    *) echo "NOT-PINNED $file: $ref (use a 40-hex commit SHA)"; fail=1; continue ;;
  esac
# -H keeps the file name in front of the line number even for a single-file
# DIR, so `${line%%:*}` names the workflow and not its line number.
done < <(grep -rHnE '^\s*(-\s*)?uses:\s*[a-zA-Z0-9._-]+/' "$DIR" 2>/dev/null | grep -v '^\s*#')

# resolve_pin OWNER/REPO SHA — 0 the commit exists, 1 the API says it does not
# (422 "No commit found for SHA" or 404 for the repository itself), 2 the API
# gave no verdict, 3 the API refused for a reason no re-run can change: the
# pin's repository sits in an organization whose IP allow list blocks this
# runner fleet's egress IP. Only a definite 404/422 may be reported as
# MISSING-SHA: a rate limit, a 5xx or a dropped connection says nothing about
# the pin, and calling it "does not exist" sent crux main red on a README-only
# commit whose setup-go pin was tagged v7.0.0 upstream all along. Transient
# errors are retried briefly, then reported as UNRESOLVED so a re-run — not a
# pin bump — is the visible next step. The IP-allow-list refusal is reported
# as UNVERIFIED and does NOT fail the check: it is deterministic for this
# fleet, so failing closed would ban every action published under such an
# org (aquasecurity, the trivy-action home, is the first this repository
# pins, #28837) while catching nothing — the pin's existence is still proven
# the first time a workflow actually runs the action, which is the #4908
# failure mode this gate front-runs.
resolve_pin() {
  local repo="$1" sha="$2" err attempt
  for attempt in 1 2 3; do
    if err="$(gh api "repos/$repo/commits/$sha" --jq '.sha' 2>&1 >/dev/null)"; then
      return 0
    fi
    case "$err" in
      *"(HTTP 404)"*|*"(HTTP 422)"*) return 1 ;;
      *"IP allow list"*|*"IP address is not permitted"*)
        RESOLVE_ERR="$(printf '%s' "$err" | head -1)"
        return 3 ;;
    esac
    [ "$attempt" -lt 3 ] && sleep "$attempt"
  done
  RESOLVE_ERR="$(printf '%s' "$err" | head -1)"
  return 2
}

# Resolve each unique pin. Skipped without a token so the script stays usable
# offline; CI always has one.
if command -v gh >/dev/null 2>&1; then
  # Extract owner/repo from the `uses:` VALUE, taking only the first two path
  # segments: a reusable workflow is `owner/repo/.github/workflows/x.yml@SHA`,
  # so naively splitting on the last '/' asks the API about a path, not a repo.
  #
  # Collected first, then iterated: when the pipeline's status fed `|| fail=1`
  # directly, a tree with no SHA-pinned `uses:` at all made grep exit 1 and
  # pipefail turned that into a FAILED verdict with no finding printed.
  # Nothing to resolve is a pass, not a failure.
  pins="$(grep -rhoE 'uses:[[:space:]]*[a-zA-Z0-9._-]+/[a-zA-Z0-9._/-]+@[0-9a-f]{40}' "$DIR" 2>/dev/null \
    | sed -E 's/^uses:[[:space:]]*//' | sort -u)"
  while read -r ref; do
    [ -z "$ref" ] && continue
    sha="${ref#*@}"; path="${ref%@*}"
    repo="$(printf '%s' "$path" | cut -d/ -f1,2)"
    resolve_pin "$repo" "$sha"
    case "$?" in
      1)
        echo "MISSING-SHA $repo@$sha does not exist in that repository"
        fail=1
        ;;
      2)
        echo "UNRESOLVED $repo@$sha: the GitHub API gave no verdict after 3 attempts ($RESOLVE_ERR); re-run, this is not a missing pin"
        fail=1
        ;;
      3)
        echo "UNVERIFIED $repo@$sha: the pin's organization has an IP allow list that blocks this runner fleet's IP, so the API can say nothing about the pin ($RESOLVE_ERR). Not a missing pin and not re-runnable away; the shape check above still applies, and the first workflow run that uses the action proves it fetches."
        ;;
    esac
  done <<<"$pins"
fi

# An EMPTY workflow-expression delimiter pair anywhere in a workflow file is a
# hard parse error in GitHub's workflow parser ("An expression was expected"),
# and the parser scans `run:` blocks in full without honouring shell comments —
# so one written inside a comment, purely to illustrate a point, still kills the
# file. The failure mode is why this is worth a CI gate rather than a code
# review note (#5339): GitHub does not reject the push or annotate the file. It
# silently falls back to naming the workflow by its PATH, never reads its `on:`
# block, and stops firing its triggers. release.yml sat like that for four days
# with the entire tagged-release pipeline dead, while its only visible symptom
# was job-less "failed" runs that looked like unrelated CI flake.
empty_expr=$(grep -rnE '\$\{\{[[:space:]]*\}\}' "$DIR" 2>/dev/null || true)
if [ -n "$empty_expr" ]; then
  echo "EMPTY-EXPRESSION an empty \${{ }} is a workflow parse error, not a comment:"
  echo "$empty_expr"
  fail=1
fi

# A bare `git config user.email "hive-release[bot]@users.noreply.github.com"`
# LOOKS like a normal bot address but the probot DCO app rejects the local
# part's `[`/`]` as malformed before it ever compares the email to the
# commit's Signed-off-by trailer, so `git commit -s` cannot make the commit
# pass DCO no matter what it signs with (#9471, following the #6251/#6276
# convention of a bracket-free `<slug>@hive.kubestellar.io` address). This
# caught the same bug recurring in `cli-pin-bump.yml`, `v5-topup.yml` and
# `v6-topup.yml` after #6276 had already fixed it once.
#
# The numeric GitHub noreply form (`<id>+<login>[bot]@users.noreply.github.com`,
# e.g. `changelog-fragment-guard.yml`'s `github-actions[bot]`) is excluded: it
# names a real GitHub account whose login legitimately contains brackets, and
# probot DCO already accepts it.
bad_email=$(grep -rnE 'git config[[:space:]]+user\.email[[:space:]]+"[^"]*[][][^"]*"' "$DIR" 2>/dev/null \
  | grep -vE '"[0-9]+\+[^"]*[][][^"]*"' || true)
if [ -n "$bad_email" ]; then
  echo "BRACKETED-EMAIL a git user.email containing [ or ] fails DCO validation:"
  echo "$bad_email"
  fail=1
fi

if [ "$fail" -ne 0 ]; then
  echo "action pin check FAILED"
  exit 1
fi
echo "action pin check OK"
