#!/bin/bash
# clanker-worker-k8s.test.sh - tests for the one worker manifest template
# parametrised by role (hivecommons/hive#26319 step 8).
#
# The generator prints deployment material for Clanker roles, which until now
# every fleet wrote itself. These tests pin the contract the rest of the
# repository already assumes: the role is the only required parameter, the
# ROLE picks the entry point (the reviewer farm for reviewer, the
# role-generic lane worker for everything else, the producer entry point for
# --producer), the objects are named and labelled the way the Clanker
# autoscaler expects, no credential passes through the script, and the
# manifest never ships a second scaler.
#
# No cluster, no network: every assertion reads the printed YAML. Structural
# parsing runs only when PyYAML is importable (the same skip the deploy
# contract tests use); the line-level assertions below it always run.
set -euo pipefail

TEST_DIR="$(cd "$(dirname "$0")" && pwd)"
GENERATOR="$TEST_DIR/clanker-worker-k8s.sh"

tmp="$(mktemp -d)"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

pass=0
fail=0
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s\n' "$1"; }

export HIVE_URL="https://hive.example.com"

# gen ROLE [KIND] [extra env as VAR=VAL ...] - run the generator into a file.
gen() {
  local role="$1" kind="${2:-lane}"
  local out="$tmp/$role-$kind.yaml"
  shift 2 || true
  env HIVE_CLANKER_WORKER_KIND="$kind" "$@" "$GENERATOR" "$role" \
    >"$out" 2>"$tmp/$role-$kind.hint"
  printf '%s' "$out"
}

# has FILE PATTERN [DESCRIPTION] - a line-level assertion.
has() {
  if grep -qE "$2" "$1"; then ok "${3:-$2}"; else bad "missing in $(basename "$1"): ${3:-$2}"; fi
}
hasnt() {
  if grep -qE "$2" "$1"; then bad "unexpected in $(basename "$1"): ${3:-$2}"; else ok "absent: ${3:-$2}"; fi
}

# ── 1. the lane worker: the role names everything and picks the loop ────────
lane="$(gen scanner lane)"
has "$lane" '^  name: clanker-scanner$' "the Deployment is named clanker-<role> (what the autoscaler manages)"
has "$lane" '^    clanker-role: scanner$' "the fleet's role label"
has "$lane" '/usr/local/bin/scanner-worker\.sh' "the role-generic lane worker is the entry point"
has "$lane" 'HIVE_SCANNER_ROLE' "the role reaches the worker"
has "$lane" 'value: "scanner"' "the role value is the generator's argument"
has "$lane" 'fieldPath: metadata\.name' "the worker id is the pod name"
has "$lane" 'secretName: clanker-secrets' "the token comes from the fleet Secret"
has "$lane" 'scanner-token' "the lane worker reads the scanner token file"
has "$lane" 'terminationGracePeriodSeconds: 60' "TERM reaches the worker before the pod goes"
# The Secret volume is root-owned with defaultMode 0440: without an fsGroup
# matching the pod's own group, uid 1000 cannot read its token files.
has "$lane" 'fsGroup: 1000' "the lane pod's fsGroup can read the 0440 Secret files"
has "$lane" 'replicas: 1' "one worker per pod, one item at a time"
# A pod runs no relay beside the worker, so the scanner poll must take every
# lane source: with the script default it would leave issue_lane to a
# websocket that is not there.
has "$lane" 'HIVE_SCANNER_REST_SOURCES' "the scanner's REST sources are named"
has "$lane" 'value: "\*"' "every lane source (no relay shares the lane)"
has "$lane" 'emptyDir: \{\}' "worker state is pod-local"
# No credential is generated and no second scaler ships.
hasnt "$lane" 'kind: (Secret|HorizontalPodAutoscaler|ScaledObject)' "no Secret and no second scaler"

# ── 2. replicas and namespace are parameters, not edits ─────────────────────
lane3="$(env HIVE_CLANKER_WORKER_REPLICAS=3 "$GENERATOR" architect fleet-ns >"$tmp/architect.yaml" 2>/dev/null; printf '%s' "$tmp/architect.yaml")"
has "$lane3" '^  replicas: 3$' "the replica count is a parameter"
has "$lane3" '^  namespace: fleet-ns$' "the namespace is a parameter"
has "$lane3" '^  name: clanker-architect$' "a second role names its own objects"
# An issue role other than scanner keeps the script's own source default
# (every source: no websocket shares its lane), so the manifest must not pin
# the scanner's allowlist on it.
hasnt "$lane3" 'HIVE_SCANNER_REST_SOURCES' "a non-scanner role keeps the worker's own default"

# ── 3. reviewer: the farm's own loop, the verdict path ──────────────────────
farm="$(gen reviewer lane)"
# shellcheck disable=SC2016  # the pattern matches the literal $POD_NAME
has "$farm" 'reviewer-farm\.sh worker "\$POD_NAME"' "reviewer runs the farm worker, named by its pod"
has "$farm" 'HIVE_REVIEWER_FARM_ROLE' "the farm is told its role"
has "$farm" 'reviewer-queue\.md' "the reviewer queue policy from the image"
has "$farm" 'reviewer-token' "the farm reads the reviewer token file"
hasnt "$farm" 'scanner-worker\.sh' "reviewer never runs the lane worker's loop"

# ── 4. ci-maintainer and adjudicator: the lane worker, their own role ───────
ci="$(gen ci-maintainer lane)"
has "$ci" '^  name: clanker-ci-maintainer$' "the CI role names its own Deployment"
has "$ci" 'value: "ci-maintainer"' "the CI role reaches the worker (its fix-turn contract)"

# ── 5. producer: the one-shot turn as a CronJob, nothing else ───────────────
prod="$(env HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_PRODUCER_REPOS=org/one,org/two "$GENERATOR" quality >"$tmp/quality.yaml" 2>/dev/null; printf '%s' "$tmp/quality.yaml")"
has "$prod" '^kind: CronJob$' "a producer role emits a CronJob"
has "$prod" 'producer-entrypoint\.sh' "the producer entry point is the command"
has "$prod" 'HIVE_PRODUCER_ROLE' "the role reaches the entry point"
has "$prod" 'HIVE_PRODUCER_REPOS' "the repositories are configured"
has "$prod" 'org/one,org/two' "the repositories are the operator's list"
has "$prod" 'concurrencyPolicy: Forbid' "one turn of a role at a time"
has "$prod" 'schedule: "\*/10 \* \* \* \*"' "the schedule is a polling tick"
has "$prod" 'restartPolicy: Never' "a CronJob pod never restarts a finished turn"
has "$prod" 'fsGroup: 1000' "the producer pod's fsGroup can read the 0440 Secret files"
has "$prod" 'clanker-producer-secrets' "the producer Secret is the entry point's own"
has "$prod" 'contributor\.env' "the Secret carries the contributor identity files"
has "$prod" '/opt/clanker-prompts' "the prompts are mounted where the entry point reads them"
has "$prod" 'quality\.md' "the prompt ConfigMap carries the role's file"
hasnt "$prod" '^kind: Deployment$' "a producer role emits no lane Deployment"
# The governor, not the schedule, paces the turn: the check the entry point
# makes must be reachable from the manifest's own comments for an operator.
has "$prod" 'producer-allowed' "the manifest names the gate that paces the turn"

# ── 6. the schedule is a parameter ──────────────────────────────────────────
prod5="$(env HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_WORKER_SCHEDULE="*/5 * * * *" HIVE_CLANKER_PRODUCER_REPOS=org/one "$GENERATOR" telemetry >"$tmp/telemetry.yaml" 2>/dev/null; printf '%s' "$tmp/telemetry.yaml")"
has "$prod5" 'schedule: "\*/5 \* \* \* \*"' "the schedule is a parameter"

# ── 7. refusals: no role, no URL, no repositories, never supervisor ─────────
# ARGS is an array, so it is assigned on its own line before each call:
# `ARGS=(scanner) refuses ...` as a command prefix would export the literal
# string "(scanner)" instead of passing the arguments, and the generator
# would refuse that string at the role check - every assertion below would
# pass without its condition ever running.
refuses() { # refuses DESCRIPTION [env as VAR=VAL ...] -- args in ARGS
  local desc="$1"; shift
  if env "$@" "$GENERATOR" ${ARGS[@]+"${ARGS[@]}"} >/dev/null 2>&1; then
    bad "accepted: $desc"
  else
    ok "refused: $desc"
  fi
}
ARGS=()
refuses "no role"
ARGS=("")
refuses "the empty role"
ARGS=(supervisor)
refuses "supervisor (never runnable)"
ARGS=(Bad_Role)
refuses "a role outside the object-name alphabet"
ARGS=(scanner)
HIVE_URL="" refuses "no HIVE_URL"
ARGS=(scanner)
HIVE_URL="https://user:pass@hive.example.com" refuses "a HIVE_URL with credentials"
ARGS=(scanner)
HIVE_URL="https://hive.example.com/hive?x=1" refuses "a HIVE_URL with a query string"
ARGS=(scanner)
HIVE_CLANKER_WORKER_KIND=bogus refuses "an unknown kind"
ARGS=(scanner)
HIVE_CLANKER_WORKER_REPLICAS=many refuses "a non-numeric replica count"
ARGS=(scanner "not a namespace")
refuses "a namespace outside the object-name alphabet"
ARGS=(scanner)
# shellcheck disable=SC2016  # the literal $(id) is the injection payload
HIVE_CLANKER_WORKER_IMAGE='ghcr.io/hivecommons/hive-contributor:v6-latest"$(id)"' \
  refuses "an image reference with a quote"
ARGS=(scanner)
HIVE_CLANKER_WORKER_SECRET="two words" refuses "a lane Secret name with a space"
ARGS=(scanner)
HIVE_CLANKER_WORKER_SCHEDULE=$'0 9 * * *\n      name: injected' \
  refuses "a schedule with a second line"
ARGS=(quality)
HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_PRODUCER_REPOS="org/one,not a repo" \
  refuses "a producer repositories list that is not owner/name pairs"
ARGS=(quality)
HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_PRODUCER_REPOS="org/one" \
  HIVE_CLANKER_PRODUCER_SECRET="two words" refuses "a producer Secret name with a space"
ARGS=(quality)
HIVE_CLANKER_WORKER_KIND=producer refuses "a producer without repositories"
ARGS=(scanner a b)
refuses "too many arguments"

# ── 8. no credential passes through: the Secret is only named ───────────────
"$GENERATOR" scanner >"$tmp/hint-check.yaml" 2>"$tmp/hint-check.err"
if grep -q 'create secret generic clanker-secrets' "$tmp/hint-check.err"; then
  ok "the stderr hint names the Secret command"
else
  bad "no stderr hint for the Secret"
fi
if grep -qE '^\s*(password|token|api_key|key):' "$tmp/hint-check.yaml"; then
  bad "a credential-shaped key is in the YAML"
else
  ok "no credential-shaped key is in the YAML"
fi

# ── 9. structural parse, when PyYAML is importable ──────────────────────────
if command -v python3 >/dev/null 2>&1 && python3 -c 'import yaml' >/dev/null 2>&1; then
  python3 - "$tmp" <<'PY'
import sys, yaml, pathlib
tmp = pathlib.Path(sys.argv[1])
checked = 0
for f in sorted(tmp.glob("*.yaml")):
    docs = [d for d in yaml.safe_load_all(f.read_text()) if d]
    kinds = [d["kind"] for d in docs]
    assert "Namespace" in kinds, f"{f}: no Namespace"
    for d in docs:
        assert d["apiVersion"] and d["kind"] and d["metadata"]["name"], f"{f}: unnamed object"
        if d["kind"] in ("Deployment", "CronJob"):
            assert d["metadata"]["name"].startswith("clanker-"), f"{f}: {d['metadata']['name']}"
    checked += 1
print(f"ok   {checked} manifest files parse as YAML documents")
PY
else
  echo "ok   (skipped) PyYAML unavailable - structural parse not run"
fi

echo
echo "passed: $pass  failed: $fail"
[[ $fail -eq 0 ]]
