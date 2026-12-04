#!/usr/bin/env bash
# #19040: the hive is the only source of the PR-contents gate.
#
# History. pr-verifier.yml posted the required `verify PR contents` (and the
# `PR Type` / `PR Issue` checks) from a `pull_request_target` workflow. #6085
# and #18764 hardened it (no registry, one completed create per check). From
# 2026-12-02 GitHub blocks `pull_request_target` workflows by default on public
# repositories, so the hive now posts the three contexts itself as commit
# statuses (src/pkg/prgate, `auto_merge.pr_gate.mode: enforce`) and #19040
# retired the workflow.
#
# The posture this suite pins:
#
#   - pr-verifier.yml and its recorder (.github/scripts/pr-verifier.cjs) are
#     gone, so nothing can come back as a second source of a required name
#     (a second verdict that can disagree with the hive's);
#   - no workflow triggered by a PR event runs a job named `verify PR
#     contents`, `PR Type` or `PR Issue`;
#   - the in-repo verdict code the Go port is held to stays: the shared golden
#     corpus and the JS verdicts in integration-governance.cjs that replay it.
#
# Run: bash src/deploy/test_pr_verifier_advisory.sh
# Exit codes: 0 the posture is coherent, 1 it is not.
set -uo pipefail

PASS=0
FAIL=0

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
WORKFLOWS="$ROOT/.github/workflows"
SCRIPTS="$ROOT/.github/scripts"

ok()  { echo "  PASS: $1"; PASS=$((PASS + 1)); }
bad() { echo "  FAIL: $1"; [ -n "${2:-}" ] && echo "        $2"; FAIL=$((FAIL + 1)); }

echo "=== #19040: the hive is the only source of the PR-contents gate ==="

if [ -e "$WORKFLOWS/pr-verifier.yml" ]; then
  bad "pr-verifier.yml is back" "the hive posts verify PR contents; a workflow of that name is a second source (#19040)"
else
  ok "pr-verifier.yml is retired"
fi

if [ -e "$SCRIPTS/pr-verifier.cjs" ]; then
  bad ".github/scripts/pr-verifier.cjs is back" "nothing should record PR Type / PR Issue check runs any more"
else
  ok "the check-run recorder is retired"
fi

if [ -s "$SCRIPTS/testdata/pr-gate/verdict-corpus.json" ] &&
   grep -q "prTypeVerdict" "$SCRIPTS/integration-governance.cjs" &&
   grep -q "prIssueVerdict" "$SCRIPTS/integration-governance.cjs"; then
  ok "the shared verdict corpus and its JS replay stay"
else
  bad "the shared verdict corpus or the JS verdicts are missing" "src/pkg/prgate's Go port is held to them (verdict_corpus_test.go)"
fi

# python3 + PyYAML is a hard requirement, not an optional nicety: a skip would
# report green in exactly the environment where nothing ran, which is the
# failure the repo's wiring guards (#4363, #5529) exist to stop.
if ! command -v python3 >/dev/null 2>&1 || ! python3 -c 'import yaml' >/dev/null 2>&1; then
  bad "python3 + PyYAML unavailable, so the workflows were NOT checked"
  echo; echo "=== $PASS passed, $FAIL failed ==="; exit 1
fi

# One python pass over the PARSED workflows -- not greps -- because a job's
# reported name and its triggers are structure.
verdict="$(python3 - "$WORKFLOWS" <<'PY'
import pathlib, sys, yaml

contexts = {"verify PR contents", "PR Type", "PR Issue"}
pr_events = {"pull_request", "pull_request_target"}
scanned = 0
for path in sorted(pathlib.Path(sys.argv[1]).glob("*.y*ml")):
    doc = yaml.safe_load(path.read_text()) or {}
    scanned += 1
    # PyYAML's YAML 1.1 loader reads the key `on` as True.
    events = doc.get("on", doc.get(True)) or {}
    if isinstance(events, str):
        events = {events}
    if not pr_events & set(events):
        continue
    for key, job in (doc.get("jobs") or {}).items():
        name = job.get("name", key) if isinstance(job, dict) else key
        if name in contexts:
            print(f"PROBLEM {path.name}: job {key!r} reports {name!r} on a PR event")
print(f"SCANNED {scanned}")
PY
)"

scanned="$(printf '%s\n' "$verdict" | sed -n 's/^SCANNED //p')"
if [ -z "$scanned" ] || [ "$scanned" -eq 0 ]; then
  bad "the workflow scan saw no workflows" "a silent pass here would assert nothing"
  echo; echo "=== $PASS passed, $FAIL failed ==="; exit 1
fi

while IFS= read -r line; do
  case "$line" in
    PROBLEM*) bad "${line#PROBLEM }" ;;
  esac
done <<<"$verdict"

if ! printf '%s' "$verdict" | grep -q '^PROBLEM'; then
  ok "no PR-event workflow job reports a hive-posted context ($scanned workflows scanned)"
fi

echo
echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
