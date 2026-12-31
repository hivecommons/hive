#!/bin/bash
# clanker-worker-k8s.test.sh - tests for the one worker manifest template
# parametrised by role (hivecommons/hive#26319 step 8).
#
# The generator prints deployment material for Clanker roles, which until now
# every fleet wrote itself. These tests pin the contract the rest of the
# repository already assumes: the role is the only required parameter, the
# ROLE picks the entry point (the reviewer farm for reviewer, the
# role-generic lane worker for everything else, the producer entry point
# for HIVE_CLANKER_WORKER_KIND=producer), the objects are named and labelled the way the Clanker
# autoscaler expects, no credential passes through the script, and the
# manifest never ships a second scaler. Each lane/farm pod must project only
# its own role's key from the fleet Secret, disable the service-account
# token, and run bin/clanker-worker-entrypoint.sh in front of the worker
# loop - whose credential staging (gh token cache, git identity,
# github.com-scoped credential helper) section 10 runs offline with a stub
# git.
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
has "$lane" 'clanker-worker-entrypoint\.sh' "the lane worker runs behind the credential-staging entry wrapper"
has "$lane" 'HIVE_SCANNER_ROLE' "the role reaches the worker"
has "$lane" 'value: "scanner"' "the role value is the generator's argument"
has "$lane" 'fieldPath: metadata\.name' "the worker id is the pod name"
has "$lane" 'secretName: clanker-secrets' "the token comes from the fleet Secret"
has "$lane" 'scanner-token' "the lane worker reads the scanner token file"
# Only the role's own key is projected from the Secret: the workers strip
# their token env before launching the agent, but that does not hide the
# other role's file from the same uid, so the other key is never mounted.
has "$lane" 'key: scanner-token' "only the scanner's own key is projected from the Secret"
hasnt "$lane" 'reviewer-token' "the lane pod never mounts the reviewer's token"
has "$lane" 'terminationGracePeriodSeconds: 60' "TERM reaches the worker before the pod goes"
# The Secret volume is root-owned with defaultMode 0440: without an fsGroup
# matching the pod's own group, uid 1000 cannot read its token files.
has "$lane" 'fsGroup: 1000' "the lane pod's fsGroup can read the 0440 Secret files"
# These pods need no Kubernetes API and no in-cluster service discovery
# (the workers call the hive, the forges and the model endpoints from
# outside the cluster), so the pod-level hardening k8s_iso_pod_security
# applies to the brokered generator's pods.
has "$lane" 'automountServiceAccountToken: false' "no service-account token in the lane pod"
has "$lane" 'enableServiceLinks: false' "no service environment variables in the lane pod"
has "$lane" 'replicas: 1' "one worker per pod, one item at a time"
# A pod runs no relay beside the worker, so the scanner poll must take every
# lane source. The container is the boundary (the contributor image's own
# marker makes agent_turn_confined true), so the worker's default is every
# source here too; the pin keeps that explicit for anyone reading the
# manifest (hivecommons/hive#26319).
has "$lane" 'HIVE_SCANNER_REST_SOURCES' "the scanner's REST sources are named"
has "$lane" 'value: "\*"' "every lane source (no relay shares the lane)"
has "$lane" 'emptyDir: \{\}' "worker state is pod-local"
has "$lane" 'ephemeral-storage: "8Gi"' "a lane worker asks for node disk"
has "$lane" 'ephemeral-storage: "15Gi"' "a lane worker's node disk is bounded"
HIVE_CLANKER_WORKER_DISK_REQUEST=3Gi HIVE_CLANKER_WORKER_DISK_LIMIT=20Gi "$GENERATOR" guide >"$tmp/disk.yaml" 2>/dev/null || true
has "$tmp/disk.yaml" 'ephemeral-storage: "3Gi"' "the disk request is a parameter"
has "$tmp/disk.yaml" 'ephemeral-storage: "20Gi"' "the disk limit is a parameter"
# No credential is generated and no second scaler ships.
hasnt "$lane" 'kind: (Secret|HorizontalPodAutoscaler|ScaledObject)' "no Secret and no second scaler"

rev_disk="$tmp/reviewer-disk.yaml"
"$GENERATOR" reviewer >"$rev_disk" 2>/dev/null || true
has "$rev_disk" 'HIVE_REVIEWER_FARM_SWEEP_DIR' "a reviewer pod clears leftover checkouts"
hasnt "$lane" 'HIVE_REVIEWER_FARM_SWEEP_DIR' "the lane worker has no such setting"

# ── 2. replicas and namespace are parameters, not edits ─────────────────────
lane3="$(env HIVE_CLANKER_WORKER_REPLICAS=3 "$GENERATOR" architect fleet-ns >"$tmp/architect.yaml" 2>/dev/null; printf '%s' "$tmp/architect.yaml")"
has "$lane3" '^  replicas: 3$' "the replica count is a parameter"
has "$lane3" '^  namespace: fleet-ns$' "the namespace is a parameter"
has "$lane3" '^  name: clanker-architect$' "a second role names its own objects"
# An issue role other than scanner keeps the script's own source default
# (every source: no websocket shares its lane), so the manifest must not pin
# the scanner's allowlist on it.
hasnt "$lane3" 'HIVE_SCANNER_REST_SOURCES' "a non-scanner role keeps the worker's own default"
# The worker resolves the role's OWN policy from the image's policy directory
# (architect-full.md here), so the manifest names the directory, never the
# scanner's policy file (hivecommons/hive#26319).
has "$lane3" 'HIVE_SCANNER_POLICY_DIR' "the worker is pointed at the image's policy directory"
hasnt "$lane3" 'policies/scanner\.md' "a non-scanner role is not pinned to the scanner's policy"

# ── 3. reviewer: the farm's own loop, the verdict path ──────────────────────
farm="$(gen reviewer lane)"
# shellcheck disable=SC2016  # the pattern matches the literal $POD_NAME
has "$farm" 'reviewer-farm\.sh worker "\$POD_NAME"' "reviewer runs the farm worker, named by its pod"
has "$farm" 'clanker-worker-entrypoint\.sh' "the farm worker runs behind the credential-staging entry wrapper"
has "$farm" 'HIVE_REVIEWER_FARM_ROLE' "the farm is told its role"
has "$farm" 'reviewer-queue\.md' "the reviewer queue policy from the image"
has "$farm" 'reviewer-token' "the farm reads the reviewer token file"
has "$farm" 'key: reviewer-token' "only the reviewer's own key is projected from the Secret"
hasnt "$farm" 'scanner-token' "the farm pod never mounts the scanner's token"
has "$farm" 'automountServiceAccountToken: false' "no service-account token in the farm pod"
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
has "$prod" 'ephemeral-storage: "2Gi"' "a producer asks for node disk"
has "$prod" 'ephemeral-storage: "8Gi"' "a producer's node disk is bounded"
has "$prod" 'schedule: "\*/10 \* \* \* \*"' "the schedule is a polling tick"
has "$prod" 'restartPolicy: Never' "a CronJob pod never restarts a finished turn"
has "$prod" 'fsGroup: 1000' "the producer pod's fsGroup can read the 0440 Secret files"
has "$prod" 'automountServiceAccountToken: false' "no service-account token in the producer pod"
has "$prod" 'enableServiceLinks: false' "no service environment variables in the producer pod"
has "$prod" 'clanker-producer-secrets' "the producer Secret is the entry point's own"
has "$prod" 'contributor\.env' "the Secret carries the contributor identity files"
has "$prod" '/opt/clanker-prompts' "the prompts are mounted where the entry point reads them"
has "$prod" 'quality\.md' "the prompt ConfigMap carries the role's file"
hasnt "$prod" '^kind: Deployment$' "a producer role emits no lane Deployment"
# The governor, not the schedule, paces the turn: the check the entry point
# makes must be reachable from the manifest's own comments for an operator.
has "$prod" 'producer-allowed' "the manifest names the gate that paces the turn"

# A role whose prompt ships in the repository gets that prompt, not the
# placeholder, and it survives the trip through the YAML block scalar.
red="$(env HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_PRODUCER_REPOS=org/one "$GENERATOR" redteam >"$tmp/redteam.yaml" 2>/dev/null; printf '%s' "$tmp/redteam.yaml")"
hasnt "$red" 'REPLACE THIS PLACEHOLDER' "the shipped red-team prompt replaces the placeholder"
sed -n '/^  redteam\.md: |$/,/^---$/{/^  redteam\.md: |$/d;/^---$/d;s/^    //;p;}' "$red" >"$tmp/redteam.md"
if cmp -s "$tmp/redteam.md" "$(dirname "$GENERATOR")/../src/deploy/clanker-producer/prompts/redteam.md"; then
  ok "the ConfigMap carries the shipped red-team prompt unchanged"
else
  bad "the ConfigMap's red-team prompt differs from src/deploy/clanker-producer/prompts/redteam.md"
fi
sec="$(env HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_PRODUCER_REPOS=org/one "$GENERATOR" sec-check >"$tmp/sec-check.yaml" 2>/dev/null; printf '%s' "$tmp/sec-check.yaml")"
hasnt "$sec" 'REPLACE THIS PLACEHOLDER' "the shipped sec-check prompt replaces the placeholder"
sed -n '/^  sec-check\.md: |$/,/^---$/{/^  sec-check\.md: |$/d;/^---$/d;s/^    //;p;}' "$sec" >"$tmp/sec-check.md"
if cmp -s "$tmp/sec-check.md" "$(dirname "$GENERATOR")/../src/deploy/clanker-producer/prompts/sec-check.md"; then
  ok "the ConfigMap carries the shipped sec-check prompt unchanged"
else
  bad "the ConfigMap's sec-check prompt differs from src/deploy/clanker-producer/prompts/sec-check.md"
fi

# ── 6. the schedule is a parameter ──────────────────────────────────────────
prod5="$(env HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_WORKER_SCHEDULE="*/5 * * * *" HIVE_CLANKER_PRODUCER_REPOS=org/one "$GENERATOR" telemetry >"$tmp/telemetry.yaml" 2>/dev/null; printf '%s' "$tmp/telemetry.yaml")"
has "$prod5" 'schedule: "\*/5 \* \* \* \*"' "the schedule is a parameter"

# A producer needs no worker-side repository list (hivecommons/hive#28769):
# the entry point takes its repositories from the hive, so a manifest with
# none set is valid and simply carries no HIVE_PRODUCER_REPOS key — an empty
# value would read as a configured empty list.
prod6="$(env HIVE_CLANKER_WORKER_KIND=producer "$GENERATOR" quality >"$tmp/quality-norepos.yaml" 2>/dev/null; printf '%s' "$tmp/quality-norepos.yaml")"
has "$prod6" '^kind: CronJob$' "a producer with no worker-side repository list is valid"
hasnt "$prod6" 'HIVE_PRODUCER_REPOS' "an unset fallback list emits no HIVE_PRODUCER_REPOS key"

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
ARGS=(scanner)
HIVE_CLANKER_WORKER_REPLICAS=010 refuses "a replica count with a leading zero (bash (( )) and YAML 1.1 would both read 010 as 8)"
ARGS=(scanner)
HIVE_CLANKER_WORKER_REPLICAS=09 refuses "a replica count of 09 (not a decimal number)"
ARGS=(scanner)
HIVE_CLANKER_WORKER_DISK_REQUEST=8 refuses "a disk request without its unit"
ARGS=(scanner)
HIVE_CLANKER_WORKER_DISK_LIMIT=$'15Gi"\n  injected: "x' refuses "a disk limit with a second line"
ARGS=(scanner)
HIVE_CLANKER_WORKER_DISK_REQUEST=16Gi refuses "a disk request above the limit"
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

# ── 10. the entry wrapper stages the agent turn's GitHub credential ────────
# The lane/farm pod command (section 1 and 3) runs bin/clanker-worker-entrypoint.sh
# in front of the worker loop because the workers strip their own token env
# before launching the agent: without the wrapper a fresh pod's agent turn has
# no gh auth, no git credential helper and no git identity. These assertions
# run the wrapper itself, offline, with a stub git on PATH.
ENTRY="$TEST_DIR/clanker-worker-entrypoint.sh"
wtmp="$(mktemp -d)"
mkdir -p "$wtmp/bin" "$wtmp/home"
cat >"$wtmp/bin/git" <<'STUB'
#!/bin/bash
printf '%s\n' "$*" >>"${GIT_STUB_LOG:?}"
STUB
chmod +x "$wtmp/bin/git"
printf 'tok-123' >"$wtmp/scanner-token"

# The exec'd command prints its environment; the assertions read it after.
env -i HOME="$wtmp/home" PATH="$wtmp/bin:/usr/bin:/bin" \
  GIT_STUB_LOG="$wtmp/git.log" HIVE_SCANNER_TOKEN_FILE="$wtmp/scanner-token" \
  HIVE_SCANNER_ROLE=scanner HIVE_CONTRIBUTOR_USERNAME=test-login \
  "$ENTRY" /bin/bash -c 'env' >"$wtmp/exec-env" 2>"$wtmp/exec-err"

if grep -q '^HIVE_AGENT_TOKEN_CACHE=' "$wtmp/exec-env"; then
  ok "the wrapper exports the gh wrapper's token cache path"
else
  bad "no HIVE_AGENT_TOKEN_CACHE in the exec'd command's env"
fi
wcache="$(sed -n 's/^HIVE_AGENT_TOKEN_CACHE=//p' "$wtmp/exec-env")"
if [ "$(cat "$wcache" 2>/dev/null)" = "tok-123" ]; then
  ok "the token cache holds the role's own token"
else
  bad "the token cache does not hold the token"
fi
if [ "$(stat -c %a "$wcache" 2>/dev/null)" = "600" ]; then
  ok "the token cache is 0600"
else
  bad "the token cache is not 0600"
fi
if grep -q '^HIVE_CONTRIBUTOR_MODE=true$' "$wtmp/exec-env" \
  && grep -q '^HIVE_AGENT_ID=contributor$' "$wtmp/exec-env" \
  && grep -q '^HIVE_AGENT_SESSION=clanker-worker-scanner$' "$wtmp/exec-env"; then
  ok "the relay's contributor agent environment is matched"
else
  bad "the contributor agent environment is not matched"
fi
if grep -qE '^(GH_TOKEN|GITHUB_TOKEN)=' "$wtmp/exec-env"; then
  bad "a token value env var survived into the exec'd command"
else
  ok "no token value env var survives into the exec'd command"
fi
# The git identity and the github.com-scoped credential helper (the staging
# bin/producer-entrypoint.sh does; the stub git records every config call).
if grep -qxF 'config --global user.name test-login' "$wtmp/git.log" \
  && grep -qxF 'config --global user.email test-login@users.noreply.github.com' "$wtmp/git.log"; then
  ok "the git identity is the token's login"
else
  bad "the git identity was not configured"
fi
if grep -qxF "config --global credential.https://github.com.helper $wtmp/home/.config/hive/git-credential-worker.sh" "$wtmp/git.log"; then
  ok "the git credential helper is scoped to github.com"
else
  bad "the git credential helper was not wired"
fi
if [ -x "$wtmp/home/.config/hive/git-credential-worker.sh" ] \
  && [ "$("$wtmp/home/.config/hive/git-credential-worker.sh")" = "$(printf 'username=test-login\npassword=tok-123')" ]; then
  ok "the credential helper answers with the login and the token"
else
  bad "the credential helper does not answer with the login and the token"
fi

# Without a username gh is still authenticated; only git stays unconfigured.
rm -f "$wtmp/git.log"
env -i HOME="$wtmp/home" PATH="$wtmp/bin:/usr/bin:/bin" \
  GIT_STUB_LOG="$wtmp/git.log" HIVE_SCANNER_TOKEN_FILE="$wtmp/scanner-token" \
  "$ENTRY" /bin/true >"$wtmp/nouser-out" 2>"$wtmp/nouser-err"
if [ ! -s "$wtmp/git.log" ]; then
  ok "without a username no git config is written"
else
  bad "git config was written without a username"
fi
if grep -q 'HIVE_CONTRIBUTOR_USERNAME is not set' "$wtmp/nouser-err"; then
  ok "without a username the wrapper says so on stderr"
else
  bad "no warning for the missing username"
fi

# A missing token file env, a missing file and an empty file all refuse.
if env -i HOME="$wtmp/home" PATH="$wtmp/bin:/usr/bin:/bin" \
  "$ENTRY" /bin/true >/dev/null 2>&1; then
  bad "accepted: no token file env"
else
  ok "refused: no token file env"
fi
if env -i HOME="$wtmp/home" PATH="$wtmp/bin:/usr/bin:/bin" \
  HIVE_REVIEWER_TOKEN_FILE="$wtmp/no-such-token" \
  "$ENTRY" /bin/true >/dev/null 2>&1; then
  bad "accepted: a token file that does not exist"
else
  ok "refused: a token file that does not exist"
fi
: >"$wtmp/empty-token"
if env -i HOME="$wtmp/home" PATH="$wtmp/bin:/usr/bin:/bin" \
  HIVE_SCANNER_TOKEN_FILE="$wtmp/empty-token" \
  "$ENTRY" /bin/true >/dev/null 2>&1; then
  bad "accepted: an empty token file"
else
  ok "refused: an empty token file"
fi
rm -rf "$wtmp"

echo
echo "passed: $pass  failed: $fail"
[[ $fail -eq 0 ]]
