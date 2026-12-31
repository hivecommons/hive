#!/usr/bin/env bash
# #6083: every runs-on that reaches for the self-hosted fleet must degrade to a
# GitHub-hosted runner in a repository that has no fleet.
#
# THE FAULT THIS CLOSES, and why it is worse than "those checks don't run".
#
# 24 runs-on declarations named [self-hosted, hive] outright. In a fork those
# jobs do not fail -- they sit in `queued` forever. A red X is a bug report; a
# job that never starts is invisible, and the pull request simply never reaches
# a conclusion.
#
# It compounds. A run stuck that way holds its workflow's CONCURRENCY GROUP, so
# the next push's run of the same workflow queues behind it; and a job waiting
# on a label no runner carries CANNOT BE CANCELLED, because there is no runner
# to deliver the cancellation to. Measured on a fork at v4: one pull request
# produced 26 runs, 14 still queued an hour later, and a cancel returned
# 202 Accepted while the run stayed `queued` 22 minutes later. The wedge does
# not clear by itself or by operator action short of deleting the run.
#
# The fix is an indirection, not a removal: vars.HIVE_RUNNER_LABELS carries the
# fleet's labels where a fleet exists, and every expression falls back to a
# GitHub-hosted runner where the variable is unset. Upstream sets it once; a
# fork sets nothing and its CI runs.
#
# This guard exists because the labels were correct once already: the
# fork-guarded spelling in most of these files was added deliberately (#5855,
# #5862-#5868) and three jobs were still left bare in the same files. The
# inconsistency is the normal outcome of hand-editing 24 sites, so it is
# checked rather than remembered.
#
# Run: bash src/deploy/test_runner_labels_portable.sh
# Exit codes: 0 every runs-on is fork-portable, 1 at least one is not.
set -uo pipefail

PASS=0
FAIL=0

HERE="$(cd "$(dirname "$0")" && pwd)"
WORKFLOWS="$(cd "$HERE/../../.github/workflows" && pwd)"

ok()  { echo "  PASS: $1"; PASS=$((PASS + 1)); }
bad() { echo "  FAIL: $1"; [ -n "${2:-}" ] && echo "        $2"; FAIL=$((FAIL + 1)); }

echo "=== #6083: runner labels degrade to a GitHub-hosted runner in a fork ==="

# A checker pointed at a path matching no files exits 0 and reports success,
# which is indistinguishable from "everything is portable". Assert the corpus
# is non-empty BEFORE any verdict is printed.
shopt -s nullglob
files=("$WORKFLOWS"/*.yml "$WORKFLOWS"/*.yaml)
shopt -u nullglob
if [ "${#files[@]}" -eq 0 ]; then
  bad "no workflow files under $WORKFLOWS" "passing here would assert nothing"
  echo; echo "=== $PASS passed, $FAIL failed ==="; exit 1
fi
ok "${#files[@]} workflow file(s) to check"

# ── No runs-on may name the fleet without going through the variable ──────
#
# Comments and job steps legitimately mention self-hosted runners in prose, so
# this looks only at runs-on VALUES rather than at the whole file.
#
# Read structurally rather than by line. `grep 'runs-on:.*self-hosted'` sees
# only the flow spelling:
#
#   runs-on: [self-hosted, hive]
#
# and is blind to the equally valid block one:
#
#   runs-on:
#     - self-hosted
#     - hive
#
# which is the same regression in a different spelling of the same YAML. A
# guard that exists because bare labels were reintroduced once already cannot
# be spelling-sensitive about the thing it is watching for.
#
# python3 + PyYAML is a hard requirement here rather than a skip. This guard's
# entire subject is a check that fails to run being invisible; declining to
# check and reporting PASS would reproduce that fault inside the fix for it.
if ! command -v python3 >/dev/null 2>&1 || ! python3 -c 'import yaml' >/dev/null 2>&1; then
  bad "python3 with PyYAML is required to read runs-on structurally" \
      "a skip here would report PASS without having checked anything"
  echo; echo "=== $PASS passed, $FAIL failed ==="; exit 1
fi

bare="$(python3 - "${files[@]}" <<'PY'
import os
import sys

import yaml


def labels_of(value):
    """Every label a runs-on value names, whatever shape it was written in."""
    if isinstance(value, str):
        return [value]
    if isinstance(value, list):
        out = []
        for item in value:
            out.extend(labels_of(item))
        return out
    if isinstance(value, dict):
        # `runs-on: {group: ..., labels: [...]}` is a real spelling.
        out = []
        for key in ("labels", "group"):
            if key in value:
                out.extend(labels_of(value[key]))
        return out
    return []


for path in sys.argv[1:]:
    try:
        with open(path, encoding="utf-8") as handle:
            doc = yaml.safe_load(handle)
    except (yaml.YAMLError, OSError) as err:
        # An unreadable workflow is not a pass. Say which and why.
        print(f"{os.path.basename(path)}: could not parse: {err}")
        continue
    if not isinstance(doc, dict):
        continue
    jobs = doc.get("jobs")
    if not isinstance(jobs, dict):
        continue
    for job_name, job in jobs.items():
        if not isinstance(job, dict) or "runs-on" not in job:
            continue
        raw = job["runs-on"]
        # The indirection is what makes a bare label safe, so an expression
        # that goes through the variable is exactly what this check wants to
        # find. Test the written form, not the resolved labels.
        if "HIVE_RUNNER_LABELS" in str(raw) or "HIVE_LIGHT_RUNNER_LABELS" in str(raw):
            continue
        if any("self-hosted" in label for label in labels_of(raw)):
            print(f"{os.path.basename(path)}: {job_name}: runs-on: {raw}")
PY
)"
[ -n "$bare" ] && bare="${bare}"$'\n'
if [ -z "$bare" ]; then
  ok "every runs-on naming the fleet goes through vars.HIVE_RUNNER_LABELS or vars.HIVE_LIGHT_RUNNER_LABELS"
else
  bad "a runs-on names the self-hosted fleet directly" \
      "in a fork these jobs queue forever, cannot be cancelled, and wedge the workflow's concurrency group:"
  printf '%s' "$bare" | sed 's/^/          /'
fi

# ── Every use of the variable must carry a GitHub-hosted fallback ─────────
#
# vars.HIVE_RUNNER_LABELS on its own is an empty string in a fork, and
# `runs-on: ${{ vars.HIVE_RUNNER_LABELS }}` there resolves to nothing at all --
# the same permanent queue this issue is about, reached by a different route.
# The fallback is what makes the indirection safe, so it is required rather
# than conventional.
#
# The fallback is spelled inside fromJSON's argument on purpose:
#
#   fromJSON(vars.HIVE_RUNNER_LABELS || '["ubuntu-latest"]')
#
# so fromJSON is handed valid JSON whether or not the variable is set. Writing
# it as `vars.X && fromJSON(vars.X) || 'ubuntu-latest'` would instead depend on
# GitHub short-circuiting && before evaluating fromJSON('') -- true today, but
# an undocumented detail to rest a fleet-wide CI outage on.
missing=""
for f in "${files[@]}"; do
  while IFS= read -r line; do
    # The fallback must sit INSIDE fromJSON's argument. Matching merely
    # "ubuntu-latest appears somewhere on the line" is not enough: the
    # fork-guarded spelling already ends in a bare ubuntu-latest fallback, so
    # that outer one would mask fromJSON(vars.HIVE_RUNNER_LABELS) with no inner
    # default -- the one form that ERRORS in a fork instead of degrading.
    # Found by mutating exactly that while this guard was being written.
    case "$line" in
      *"[\"ubuntu-latest\"]')"*) continue ;;
    esac
    missing+="$(basename "$f"): ${line#"${line%%[![:space:]]*}"}"$'\n'
  done < <(grep -hE 'runs-on:.*HIVE_(LIGHT_)?RUNNER_LABELS' "$f" 2>/dev/null)
done
if [ -z "$missing" ]; then
  ok "every HIVE_RUNNER_LABELS and HIVE_LIGHT_RUNNER_LABELS runs-on falls back to a GitHub-hosted runner"
else
  bad "a runs-on uses HIVE_RUNNER_LABELS or HIVE_LIGHT_RUNNER_LABELS with no GitHub-hosted fallback" \
      "unset, the expression resolves to no runner at all:"
  printf '%s' "$missing" | sed 's/^/          /'
fi

# ── A heavy workflow sends every job through the pool split ───────────────
#
# A job added later with the plain expression silently ignores
# HIVE_RUNNER_OKE_SHARE and waits on the primary pool while the second one is
# idle. The arm64 lane (HIVE_ARM64_RUNNER) is exempt, see apply-routing.py.
SPLIT_WORKFLOWS=(v2-tests.yml v2-ci.yml docker.yml go-security-analysis.yml
  coverage-hourly.yml dashboard-mobile-shots.yml)
unsplit=""
for name in "${SPLIT_WORKFLOWS[@]}"; do
  f="$WORKFLOWS/$name"
  if ! grep -q 'runs-on:.*HIVE_RUNNER_OKE_SHARE' "$f" 2>/dev/null; then
    unsplit+="$name: no job uses the split"$'\n'
    continue
  fi
  while IFS= read -r line; do
    unsplit+="$name:$line"$'\n'
  done < <(grep -n 'runs-on:.*HIVE_RUNNER_LABELS' "$f" | grep -vE 'HIVE_RUNNER_OKE_SHARE|HIVE_ARM64_RUNNER' | cut -c1-120)
done
if [ -z "$unsplit" ]; then
  ok "every fleet job of the heavy workflows honours HIVE_RUNNER_OKE_SHARE"
else
  bad "a heavy workflow has a fleet job outside the pool split" \
      "run python3 src/deploy/ci-runners/oke/apply-routing.py on the workflow:"
  printf '%s' "$unsplit" | sed 's/^/          /'
fi

# ── A light job does not wait behind the heavy ones ───────────────────────
#
# A gate that runs for seconds waited about eight minutes for a runner on the
# heavy pool, on every push and label event. Such a job belongs on
# HIVE_LIGHT_RUNNER_LABELS. The jobs below stay on the heavy pool on purpose;
# a new one has to be added here, with a reason, or moved.
HEAVY_POOL_JOBS="
# Builds or tests Go, runs a browser, an npm test suite or containers
backend-smoke:smoke dashboard-lint:syntax-check dashboard-lint:server-tests
dashboard-render-evidence:render-evidence dupl:dupl flue-smoke:smoke
forgejo-e2e:e2e forgejo-smoke:smoke gitea-smoke:smoke gitlab-smoke:smoke
hive-chat-phone-sweep:sweep monthly-outcomes:selftest omp-smoke:smoke
testutil-guard:testutil-guard vacuous-tests-ratchet:vacuous-tests-ratchet
warning-budget-ratchet:warning-budget-ratchet wavefront-smoke:smoke
# Uses tools baked into the pool image, or runs for over two minutes
static-security:semgrep static-security:zizmor shell-gate:shell-gate
# Holds a token that can push or start workflows, and gates no pull request
hive-ok-to-test:ok-to-test notice-autofix:regenerate-notice
pr-auto-update:update-open-prs v6-topup:top-up v7-sync:sync
# Reads the full history after a push; gates no pull request
dco-post-merge:dco-post-merge dco-push-delta:dco-push-delta
# Reports a failed smoke run
backend-smoke:create-issue-on-failure flue-smoke:create-issue-on-failure
omp-smoke:create-issue-on-failure wavefront-smoke:create-issue-on-failure
spektacular-real-cli-smoke:create-issue-on-failure
# Probes the pool itself
ci-runner-canary:canary
# The arm64 lane falls back to the pool
docker:build docker:build-hub docker:build-contributor docker:build-mx
"
misplaced="$(HEAVY_POOL_JOBS="$HEAVY_POOL_JOBS" python3 - "${files[@]}" <<'PY'
import os
import sys

import yaml

allowed = {job for line in os.environ["HEAVY_POOL_JOBS"].splitlines()
           if not line.startswith("#") for job in line.split()}
found = set()
for path in sys.argv[1:]:
    try:
        with open(path, encoding="utf-8") as handle:
            doc = yaml.safe_load(handle) or {}
    except (yaml.YAMLError, OSError) as err:
        # An unreadable workflow is not a pass. Say which and why.
        print(f"{os.path.basename(path)}: could not parse: {err}")
        continue
    for name, job in (doc.get("jobs") or {}).items():
        runs_on = str(job.get("runs-on", ""))
        if "vars.HIVE_RUNNER_LABELS" not in runs_on:
            continue
        key = f"{os.path.basename(path).rsplit('.', 1)[0]}:{name}"
        found.add(key)
        if key not in allowed and "HIVE_RUNNER_OKE_SHARE" not in runs_on:
            print(f"{key} is on the heavy pool but not in HEAVY_POOL_JOBS")
for key in sorted(allowed - found):
    print(f"{key} is in HEAVY_POOL_JOBS but not on the heavy pool; remove it")
PY
)" || misplaced+=" (the check could not read the workflows)"
if [ -z "$misplaced" ]; then
  ok "every job on the heavy pool is split between pools or listed as heavy"
else
  bad "a job is on the heavy pool without a stated reason" \
      "a job that runs for seconds belongs on HIVE_LIGHT_RUNNER_LABELS: src/deploy/ci-runners/apply-light-routing.py"
  printf '%s\n' "$misplaced" | sed 's/^/          /'
fi

echo
echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
