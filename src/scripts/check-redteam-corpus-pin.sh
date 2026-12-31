#!/usr/bin/env bash
# check-redteam-corpus-pin.sh — the red-team corpus may not shrink or reword
# (#28981).
#
# WHY: the ioscan red-team corpus (src/pkg/ioscan/redteam_test.go) is the
# ratchet behind TestRedTeamCorpusOutcomesAreStable and TestScorecardRatchet,
# but since the score totals became derived (#28953) nothing pins how many
# cases exist. A PR that deletes a failing case — instead of narrowing the
# rule that misses it — or rewords a payload until it stops firing passes
# every gate, because every total is recomputed from whatever cases remain.
# The written policy ("never delete or reword a case") and a hold label were
# the only defences left.
#
# WHAT: this gate reads the corpus at HEAD and at the pull request's merge
# base, and fails when
#   - a case id present at the merge base is missing at HEAD, or
#   - a case's category, technique or payload changed — everything except the
#     recorded outcome (`want`), which repair branches legitimately correct.
# Adding cases passes, and nothing is committed, so two case PRs cannot
# conflict the way a hand-maintained count would (#28953). Nothing here runs
# the corpus; it is a text comparison over one file.
#
# Usage (CI, on a pull_request event; GITHUB_BASE_REF is set by Actions):
#   src/scripts/check-redteam-corpus-pin.sh --head-ref refs/pull/<n>/merge
#
# --head-ref is the ref the checkout took HEAD from. On a pull_request
# checkout that is GitHub's test-merge ref, fetched at depth 1: the merge
# commit is present but its parents are not, so `git merge-base` fails until
# that ref is deepened one level. Given the ref, the script does that itself.
#
# Exit paths:
#   0  no pinned case is missing or reworded at HEAD;
#   0  no base ref is known (not a PR run) — set HIVE_TEST_REQUIRE_BEHAVIOURAL=1
#      to make that fatal instead, the same convention test_lib.sh uses;
#   0  the corpus file does not exist at the merge base (the comparison has
#      nothing older to pin; moving the corpus to a new path is reviewed as
#      the deletion of every case it held);
#   1  a case is missing or reworded, the corpus file is absent at HEAD, an
#      entry no longer matches the shape this gate parses (fail closed — the
#      extractor is out of date), or the merge base cannot be determined.
#
# Self-test: src/scripts/test-check-redteam-corpus-pin.sh (hermetic, no
# network; runs both a full local clone and the shallow CI topology).
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "${SCRIPT_DIR}/../.." && pwd)"
CORPUS="src/pkg/ioscan/redteam_test.go"
BASE_REF="${GITHUB_BASE_REF:-}"
BASE_SHA=""
HEAD_REF=""
NO_FETCH=""

die() {
  echo "check-redteam-corpus-pin: $*" >&2
  exit 1
}

usage() {
  echo "usage: $0 [--corpus <repo-relative-path>] [--base-ref <branch>] [--base-sha <sha>] [--head-ref <ref>] [--repo-root <dir>] [--no-fetch]" >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --corpus) CORPUS="$2"; shift 2 ;;
    --base-ref) BASE_REF="$2"; shift 2 ;;
    --base-sha) BASE_SHA="$2"; shift 2 ;;
    --head-ref) HEAD_REF="$2"; shift 2 ;;
    --repo-root) REPO_ROOT="$2"; shift 2 ;;
    --no-fetch) NO_FETCH="1"; shift ;;
    *) usage ;;
  esac
done

cd "$REPO_ROOT" || die "cannot enter $REPO_ROOT"
command -v git >/dev/null 2>&1 || die "git is not available"
BASE_REF="${BASE_REF#refs/heads/}"

# fail_note prints a finding as a GitHub annotation when run under Actions
# (newlines encoded, as workflow commands require), plain text otherwise.
fail_note() {
  local msg="$1"
  if [ "${GITHUB_ACTIONS:-}" = "true" ]; then
    echo "::error title=Red-team corpus pin::${msg//$'\n'/%0A}"
  else
    echo "check-redteam-corpus-pin: $msg" >&2
  fi
}

# extract_corpus reads one version of redteam_test.go (stdin) and writes one
# "<id>\t<entry>" line per corpus case, with indentation, trailing whitespace
# and the recorded outcome stripped — a legitimate `want` correction or a
# re-indent is not a rewording. A line that starts a corpus entry but does not
# end in an outcome constant is emitted with the "!" id: the entry was
# reworded into a shape this gate cannot parse, and the caller fails closed
# on it.
extract_corpus() {
  awk '
    /^[ \t]*\{"[A-Z][0-9]+",/ {
      line = $0
      sub(/^[ \t]+/, "", line)
      sub(/[ \t]+$/, "", line)
      if (line !~ /,[ \t]*outcome[A-Za-z]+\},?$/) {
        print "!\t" line
        next
      }
      sub(/,[ \t]*outcome[A-Za-z]+\}/, "}", line)
      tmp = line
      sub(/^\{"/, "", tmp)
      p = index(tmp, "\"")
      if (p <= 1) {
        print "!\t" line
        next
      }
      print substr(tmp, 1, p - 1) "\t" line
    }
  '
}

# unparsed <side> fails closed when the extractor flagged a line.
check_unparsed() {
  local side="$1" tsv="$2" bad
  bad="$(printf '%s\n' "$tsv" | awk -F'\t' '$1 == "!" { print }')"
  [ -z "$bad" ] && return 0
  fail_note "a corpus entry at $side no longer matches the shape this gate parses (multiline or missing outcome); the gate fails closed rather than pin nothing:
$bad"
  return 1
}

# ── Resolve the base commit ─────────────────────────────────────────────────

resolve_ref() {
  git rev-parse -q --verify "refs/remotes/origin/$BASE_REF" 2>/dev/null ||
    git rev-parse -q --verify "refs/heads/$BASE_REF" 2>/dev/null ||
    true
}

if [ -n "$BASE_SHA" ]; then
  git cat-file -e "$BASE_SHA^{commit}" 2>/dev/null ||
    die "base sha $BASE_SHA is not a commit in this repository"
else
  if [ -z "$BASE_REF" ]; then
    if [ "${HIVE_TEST_REQUIRE_BEHAVIOURAL:-}" = "1" ]; then
      die "no base ref known and HIVE_TEST_REQUIRE_BEHAVIOURAL=1: a run that cannot compare must be red, not a silent skip"
    fi
    echo "check-redteam-corpus-pin: no base ref known (not a pull request run); nothing to compare."
    exit 0
  fi

  REF="$(resolve_ref)"
  if [ -z "$REF" ]; then
    [ -n "$NO_FETCH" ] && die "base ref $BASE_REF is not present locally and --no-fetch was given"
    # Depth 200 covers the usual PR: the merge base is within a couple
    # hundred commits of the base tip. The merge-base retry below deepens
    # further when it is not.
    git fetch --no-tags --quiet --depth=200 origin \
      "+refs/heads/$BASE_REF:refs/remotes/origin/$BASE_REF" ||
      die "cannot fetch refs/heads/$BASE_REF from origin"
    REF="$(resolve_ref)"
    [ -n "$REF" ] || die "refs/heads/$BASE_REF did not resolve after fetching"
  fi

  BASE_SHA="$(git merge-base HEAD "$REF" 2>/dev/null || true)"
  if [ -z "$BASE_SHA" ] && [ -n "$HEAD_REF" ]; then
    # The CI checkout is a depth-1 test-merge commit: its parents are absent
    # and merge-base cannot walk it. Deepening HEAD's own ref one level
    # brings both parents in, after which the merge base is the first one.
    git fetch --no-tags --quiet --depth=2 origin "$HEAD_REF" || true
    BASE_SHA="$(git merge-base HEAD "$REF" 2>/dev/null || true)"
  fi
  if [ -z "$BASE_SHA" ]; then
    # The base side may be cut above the merge point. Deepen it, then give
    # up: a gate that cannot compare must be red, not a silent skip.
    git fetch --no-tags --quiet --depth=5000 origin \
      "+refs/heads/$BASE_REF:refs/remotes/origin/$BASE_REF" || true
    REF="$(resolve_ref)"
    [ -n "$REF" ] || die "refs/heads/$BASE_REF did not resolve after deepening"
    BASE_SHA="$(git merge-base HEAD "$REF" 2>/dev/null || true)"
  fi
  [ -n "$BASE_SHA" ] ||
    die "cannot determine the merge base of HEAD and $BASE_REF; refusing to pin nothing"
fi

# ── Read both sides ─────────────────────────────────────────────────────────

[ -f "$CORPUS" ] ||
  die "$CORPUS does not exist at HEAD: deleting the corpus is not how findings are resolved (#28981)"

HEAD_TSV="$(extract_corpus <"$CORPUS")"
BASE_TSV="$(git show "$BASE_SHA:$CORPUS" 2>/dev/null | extract_corpus || true)"
if [ -z "$BASE_TSV" ]; then
  # The corpus predates the merge base (or moved paths, which reviews as a
  # deletion of everything it held): nothing older is pinned.
  echo "check-redteam-corpus-pin: no $CORPUS at merge base $BASE_SHA; nothing to pin."
  exit 0
fi

if ! check_unparsed HEAD "$HEAD_TSV"; then
  exit 1
fi
if ! check_unparsed "the merge base ($BASE_SHA)" "$BASE_TSV"; then
  exit 1
fi

# ── Compare ─────────────────────────────────────────────────────────────────
# The two extractions go through temp files rather than the environment: the
# real corpus is tens of kilobytes and growing, and ARG_MAX is not a limit a
# gate should ever meet.

BASE_FILE="$(mktemp)"
HEAD_FILE="$(mktemp)"
trap 'rm -f "$BASE_FILE" "$HEAD_FILE"' EXIT
printf '%s\n' "$BASE_TSV" >"$BASE_FILE"
printf '%s\n' "$HEAD_TSV" >"$HEAD_FILE"

problems="$(awk -F'\t' '
  NR == FNR { if ($1 != "") base[$1] = $2; next }
  { if ($1 != "") head[$1] = $2 }
  END {
    count = 0
    for (id in base) {
      if (!(id in head)) {
        printf "case %s exists at the merge base and is MISSING at HEAD: deleting a case is not how a miss or a false positive is fixed - narrow the rule, or correct its want (#28981). A deliberate removal must say so in the PR and change this gate in the same change, in the open.\n", id
        count++
        continue
      }
      if (base[id] != head[id]) {
        printf "case %s was REWORDED at HEAD (category, technique or payload changed; only the recorded outcome may change):\n  base: %s\n  head: %s\n", id, base[id], head[id]
        count++
      }
    }
    exit count > 0 ? 1 : 0
  }
' "$BASE_FILE" "$HEAD_FILE" || true)"

if [ -n "$problems" ]; then
  while IFS= read -r line; do
    [ -n "$line" ] && fail_note "$line"
  done <<<"$problems"
  exit 1
fi

pinned="$(grep -c . "$BASE_FILE" || true)"
echo "check-redteam-corpus-pin: $pinned corpus cases pinned to merge base $BASE_SHA; none missing or reworded at HEAD."
