#!/usr/bin/env bash
# The crux port reminder must never fail a PR (#24037, built on #4440's lesson).
# Run: bash src/deploy/test_crux_port_reminder.sh
#
# WHY THIS EXECUTES THE STEP RATHER THAN GREPPING IT. The changelog reminder
# taught the lesson this workflow inherits: the bug class is an exit status —
# `gh api ... comments` answers `Resource not accessible by integration
# (HTTP 403)` on every fork PR, and `shell: bash -e` turns that into a red
# check on every external contribution. A grep over the YAML would happily
# pass on a script that still dies on the first non-zero command. So this
# EXTRACTS the real `run:` blocks out of the workflow and runs them, with a
# stub `gh` that fails exactly the way GitHub does.
#
# Two steps are under test, both shipped, never restated here:
#   - "Check whether this PR touches src/crux" — the detection the reminder
#     keys on. A missed src/crux file is a false all-clear, which is the one
#     failure mode this reminder cannot have, so the stub serves file lists
#     (including a beyond-one-page batch) with and without src/crux paths.
#   - "Remind once" — the delivery ladder: summary + annotation first, PR
#     comment only where the token can write, fork PRs never attempt the POST,
#     every failure tolerated.
set -uo pipefail

PASS=0
FAIL=0

# Shared skip discipline (#5388): hive_test_skip is permissive by default and
# FATAL under HIVE_TEST_REQUIRE_BEHAVIOURAL=1, so a lane whose runner GUARANTEES
# the precondition below turns a silent skip into a red build.
# shellcheck source=src/deploy/test_lib.sh
. "$(cd "$(dirname "$0")" && pwd)/test_lib.sh"
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() { echo "  FAIL: $1"; [ $# -gt 1 ] && echo "        $2"; FAIL=$((FAIL + 1)); }

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WF="${ROOT}/.github/workflows/crux-port-reminder.yml"

echo "=== crux port reminder never blocks a merge (#24037) ==="

if [ ! -f "$WF" ]; then
  fail "the workflow exists" "not found at $WF"
  echo ""; echo "=== Results: $PASS passed, $FAIL failed ==="; exit 1
fi
if ! command -v python3 >/dev/null 2>&1 || ! python3 -c 'import yaml' >/dev/null 2>&1; then
  hive_test_skip "python3 + PyYAML unavailable — cannot extract the step scripts"
  hive_test_report; exit $?
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# THE SCRIPTS UNDER TEST ARE THE SHIPPED ONES. Extracted from the workflow,
# never restated here — a copy would keep passing after the real step
# regressed, which is the failure mode this repo keeps hitting.
extract_step() { # $1 = step name, $2 = output file
  python3 - "$WF" >"$2" <<PY
import sys, yaml
wf = yaml.safe_load(open(sys.argv[1]))
steps = wf["jobs"]["remind"]["steps"]
for s in steps:
    if s.get("name") == "$1":
        sys.stdout.write(s["run"])
        sys.exit(0)
sys.exit(1)
PY
}

if ! extract_step "Check whether this PR touches src/crux" "${WORK}/check.sh"; then
  fail "extract the check step from the workflow" "the step name or job id moved"
  echo ""; echo "=== Results: $PASS passed, $FAIL failed ==="; exit 1
fi
pass "the check step was extracted from the workflow (not restated here)"
if ! extract_step "Remind once" "${WORK}/remind.sh"; then
  fail "extract the 'Remind once' step from the workflow" "the step name or job id moved"
  echo ""; echo "=== Results: $PASS passed, $FAIL failed ==="; exit 1
fi
pass "the 'Remind once' script was extracted from the workflow (not restated here)"

# ---------------------------------------------------------------------------
# The check step: src/crux detection
# ---------------------------------------------------------------------------

# A stub gh that serves a pull-request file list on the files GET and nothing
# else. The check step's only gh call is
#   gh api --paginate repos/$REPO/pulls/$PR/files --jq '.[].filename'
make_gh_files() { # $1.. = filenames the API returns
  cat >"${WORK}/bin/gh" <<SH
#!/usr/bin/env bash
for f in "$@"; do printf '%s\n' "\$f"; done
exit 0
SH
  chmod +x "${WORK}/bin/gh"
}

run_check() { # sets CHECK_RC / CHECK_OUT; $1 = output file to use as GITHUB_OUTPUT
  : >"$1"
  CHECK_OUT="$(cd "$WORK" && env PATH="${WORK}/bin:${PATH}" \
    GH_TOKEN=stub PR=4439 REPO=hivecommons/hive \
    GITHUB_OUTPUT="$1" \
    bash "${WORK}/check.sh" 2>&1)"
  CHECK_RC=$?
}

mkdir -p "${WORK}/bin"
echo ""
echo "-- detection: a PR touching src/crux --"
make_gh_files "src/crux/agent/session.go" "src/internal/hub/api.go" "changelog.d/fixed-thing.md"
run_check "${WORK}/out-crux.env"
[ "$CHECK_RC" -eq 0 ] && pass "exits 0" || fail "exits 0" "rc=$CHECK_RC, output: $CHECK_OUT"
grep -q 'touched=true' "${WORK}/out-crux.env" \
  && pass "flags a src/crux file among unrelated changes" \
  || fail "flags a src/crux file" "output was: $(cat "${WORK}/out-crux.env")"

echo ""
echo "-- detection: a PR NOT touching src/crux --"
make_gh_files "src/crux-adjacent/thing.go" "src/internal/hub/api.go" "docs/page.md"
run_check "${WORK}/out-nocrux.env"
[ "$CHECK_RC" -eq 0 ] && pass "exits 0" || fail "exits 0" "rc=$CHECK_RC, output: $CHECK_OUT"
grep -q 'touched=false' "${WORK}/out-nocrux.env" \
  && pass "a path that merely starts with the prefix does not trip it" \
  || fail "must not trip on src/crux-adjacent/" "output was: $(cat "${WORK}/out-nocrux.env")"

# ---------------------------------------------------------------------------
# The remind step: the #4440 delivery ladder
# ---------------------------------------------------------------------------

# A stub gh that reproduces GitHub's fork behaviour: reads succeed, writes 403.
make_gh_comment() { # $1 = post behaviour: forbidden | ok
  cat >"${WORK}/bin/gh" <<SH
#!/usr/bin/env bash
printf 'gh %s\n' "\$*" >>"${WORK}/gh-calls.log"
# A POST is any invocation carrying -F (the body upload).
for a in "\$@"; do
  if [ "\$a" = "-F" ]; then
    if [ "$1" = "forbidden" ]; then
      echo 'gh: Resource not accessible by integration (HTTP 403)' >&2
      exit 1
    fi
    echo '{"id":1}'
    exit 0
  fi
done
# Reads: return no existing comments so the dedupe does not short-circuit.
exit 0
SH
  chmod +x "${WORK}/bin/gh"
}

run_remind() { # $1 = IS_FORK value
  : >"${WORK}/gh-calls.log"
  : >"${WORK}/summary.md"
  REMIND_OUT="$(cd "$WORK" && env PATH="${WORK}/bin:${PATH}" \
    GH_TOKEN=stub PR=4439 REPO=hivecommons/hive IS_FORK="$1" \
    GITHUB_STEP_SUMMARY="${WORK}/summary.md" \
    bash "${WORK}/remind.sh" 2>&1)"
  REMIND_RC=$?
  SUMMARY="$(cat "${WORK}/summary.md" 2>/dev/null)"
  CALLS="$(cat "${WORK}/gh-calls.log" 2>/dev/null)"
}

# --- the bug this workflow inherits: a fork PR must not fail -------------------
echo ""
echo "-- fork PR (GITHUB_TOKEN is read-only: the #4440 case) --"
make_gh_comment forbidden
run_remind true
[ "$REMIND_RC" -eq 0 ] && pass "exits 0 — the check does not block the merge" \
                    || fail "exits 0" "rc=$REMIND_RC, output: $REMIND_OUT"
grep -q "Crux port reminder" <<<"$SUMMARY" \
  && pass "the reminder IS delivered, as a job summary" \
  || fail "the reminder is delivered as a job summary" "summary was: '${SUMMARY}'"
grep -q "frozen on v6" <<<"$SUMMARY" \
  && pass "the summary carries the freeze verdict" \
  || fail "the summary carries the freeze verdict" "got: '${SUMMARY}'"
grep -q "crux-publish.sh" <<<"$SUMMARY" \
  && pass "the summary carries the redirect rewrite" \
  || fail "the summary carries the redirect rewrite" "got: '${SUMMARY}'"
grep -q "::notice title=Crux port reminder::" <<<"$REMIND_OUT" \
  && pass "and as a check annotation" \
  || fail "emits a ::notice:: annotation" "got: $REMIND_OUT"
grep -q '\-F' <<<"$CALLS" \
  && fail "a fork PR must not attempt the POST" "it called: $CALLS" \
  || pass "no doomed POST attempted — no misleading 403 in the log"
grep -q '<!-- crux-port-reminder -->' <<<"$SUMMARY" \
  && fail "the HTML dedupe marker must not leak into the summary" "got: '${SUMMARY}'" \
  || pass "the HTML dedupe marker is kept out of the summary"

# --- same-repo PR: still comments ----------------------------------------------
echo ""
echo "-- same-repo PR (token can write) --"
make_gh_comment ok
run_remind false
[ "$REMIND_RC" -eq 0 ] && pass "exits 0" || fail "exits 0" "rc=$REMIND_RC"
grep -q '\-F' <<<"$CALLS" \
  && pass "still posts the PR comment where it can" \
  || fail "posts the PR comment on a same-repo PR" "calls: $CALLS"
grep -q "Crux port reminder" <<<"$SUMMARY" \
  && pass "and still writes the summary, so both surfaces agree" \
  || fail "writes the summary too"
grep -q "github.com/hivecommons/crux" <<<"$SUMMARY" \
  && pass "the comment names the redirect target repo" \
  || fail "names the redirect target repo" "got: '${SUMMARY}'"
grep -q "recorded" <<<"$SUMMARY" \
  && pass "the comment names the back-port exception rule" \
  || fail "names the back-port exception rule" "got: '${SUMMARY}'"

# --- same-repo PR where the POST fails anyway ----------------------------------
# An org policy can narrow GITHUB_TOKEN even on a same-repo PR. The reminder
# has already been delivered by then, so a failed POST must still not fail the
# job.
echo ""
echo "-- same-repo PR, POST refused by policy --"
make_gh_comment forbidden
run_remind false
[ "$REMIND_RC" -eq 0 ] \
  && pass "a refused POST is tolerated, not fatal" \
  || fail "a refused POST must not fail the job" "rc=$REMIND_RC, output: $REMIND_OUT"
grep -q "could not post" <<<"$REMIND_OUT" \
  && pass "and says where the reminder went instead" \
  || fail "explains the fallback" "got: $REMIND_OUT"

# --- the promise, stated as a property -----------------------------------------
echo ""
echo "-- the step never uses errexit, which is what made a 403 fatal --"
grep -qE '^[[:space:]]*set -e|^[[:space:]]*set -[a-z]*e[a-z]*o?' "${WORK}/remind.sh" \
  && fail "the step must not run under errexit" "a non-zero gh call would kill it again" \
  || pass "the step does not enable errexit"
grep -q 'set -uo pipefail' "${WORK}/remind.sh" \
  && pass "it still keeps nounset and pipefail" \
  || fail "nounset/pipefail retained"

echo ""
echo "=== Results: $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
