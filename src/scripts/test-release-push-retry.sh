#!/usr/bin/env bash
# test-release-push-retry.sh — exercises the `push_line` step of
# .github/workflows/tagged-release.yml (#5142, #5222) by extracting its script
# from the workflow file itself and driving it with stubbed `git`/`gh`, so the
# merge state machine is proven against the shipped source rather than a copy.
#
# Since #5222 the step opens a PR from the scratch branch into v5 and merges
# it (SHA-keyed required-status evaluation) instead of doing a raw `git push`
# to v5 (ref-keyed evaluation, which is why the raw push could never succeed
# — see the workflow's RACES header comment).
#
# Since #5318/#5324 that merge is `gh api -X PUT .../pulls/{n}/merge -f
# sha=...` rather than `gh pr merge`. `gh pr merge` consults the PR's
# AGGREGATE mergeStateStatus, which a pending NON-required status (`tide`)
# forces to BLOCKED forever even when required contexts are healthy — so the
# retry window was burned waiting on a state that could not
# change. The API endpoint is evaluated against the required contexts for
# that SHA instead. The step distinguishes three ways that merge can fail:
#   not-yet-mergeable — HTTP 405: a required check has not landed / GitHub is
#                    still settling: retry on a deadline, then hard-fail. A
#                    405 whose PR is CONFLICTING (mergeable_state dirty) is
#                    hard-failed at once: no retry resolves a conflict.
#   base moved       — HTTP 409 "Base branch was modified": v5 advanced since
#                    GitHub computed mergeability. Since the tag names the
#                    RELEASE COMMIT (parented on the built SHA) rather than
#                    the merge commit, a moved tip is no reason to defer: the
#                    merge-commit PR is retried on the same deadline. (Until
#                    2026-11 this deferred green, which under sustained
#                    merges stalled tagging for three weeks.)
#   head moved       — HTTP 409 "Head branch was modified": the `sha=` guard
#                    fired; hard-fail, nothing legitimate rewrites the
#                    scratch branch.
#   anything else    — hard-fail immediately, no retry.
#
# Since #5356 the step first mirrors the already-verified docker.yml check-run
# as a SHA-scoped `gate` commit status. workflow_dispatch check-runs have no PR
# association and never enter the release PR's required-context rollup; commit
# statuses do. The status POST must succeed before the PR is opened, and the
# tests below pin that fail-closed ordering.
#
# Since #6380 a successful release merge immediately dispatches docker.yml with
# the merge endpoint's returned SHA. GITHUB_TOKEN merges cannot trigger another
# workflow's push event, so this explicit exact-SHA handoff is what gives the
# release commit immutable images and advances its release-line tags.
#
# Usage: src/scripts/test-release-push-retry.sh
set -uo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd -- "$script_dir/../.." && pwd)
workflow="$repo_root/.github/workflows/tagged-release.yml"
tmp_root=${TMPDIR:-"$script_dir/../.test-tmp"}
mkdir -p "$tmp_root"
tmp=$(mktemp -d "$tmp_root/release-push.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

fail=0
note_fail() { echo "  FAIL: $*"; fail=1; }
note_ok()   { echo "  ok: $*"; }

if ! python3 -c 'import yaml' 2>/dev/null; then
  echo "FAIL: python3 with PyYAML is required to extract the step under test" >&2
  exit 1
fi

# --- extract the step's script verbatim from the workflow ---------------------
python3 - "$workflow" > "$tmp/push_line.sh" <<'PY'
import sys, yaml
w = yaml.safe_load(open(sys.argv[1]))
for st in w["jobs"]["release"]["steps"]:
    if st.get("id") == "push_line":
        sys.stdout.write(st["run"])
        break
else:
    sys.exit("no step with id push_line in the release job")
PY

# --- stub git + gh + sleep -----------------------------------------------------
# The stubs read their scenario from RPR_SCENARIO and count merge attempts in
# RPR_STATE. The merge stub's output mimics real `gh api` rejection text so
# the ORDER of the step's grep checks is exercised, not just their presence:
# a 409 "base branch was modified" must NOT be captured as a generic retry
# case, and a 405 not-yet-mergeable rejection must NOT be captured by the
# base-moved pattern.
mkdir -p "$tmp/bin"
cat > "$tmp/bin/git" <<'STUB'
#!/usr/bin/env bash
state="$RPR_STATE"
# NOTE the trailing "${3:-}" makes every key carry a trailing space when
# invoked with two args, so the two-word patterns below are written with one
# too. Getting this wrong silently returns an empty commit_sha, which now
# matters: the merge call passes it as `-f sha=` (#5318/#5324).
case "$1 $2 ${3:-}" in
  "rev-parse HEAD ")
    echo "deadbeefcafe0000000000000000000000000000"; exit 0 ;;
  "rev-parse origin/v5 ")
    # RPR_TIP=moved simulates v5 having advanced past the built SHA.
    if [ "${RPR_TIP:-built}" = moved ]; then echo "0123456789abcdef0123456789abcdef01234567"; else echo "deadbeefcafe"; fi; exit 0 ;;
  "fetch origin "*)
    exit 0 ;;
  "tag "*)
    echo "${3:-}" > "$state/tag_target"
    exit 0 ;;
  "push origin --delete"*)
    exit 0 ;;
  "push origin HEAD:refs/heads/v5"*)
    echo "remote: error: GH006: Protected branch update failed for refs/heads/v5." >&2
    echo "error: failed to push some refs to 'https://github.com/hivecommons/hive'" >&2
    exit 1 ;;
  "push origin refs/tags/"*)
    n=$(( $(cat "$state/tag" 2>/dev/null || echo 0) + 1 ))
    echo "$n" > "$state/tag"
    case "${RPR_TAG_SCENARIO:-ok}" in
      ok) exit 0 ;;
      flaky_twice) [ "$n" -le 2 ] && exit 1; exit 0 ;;
      dead) exit 1 ;;
    esac ;;
  *) exit 0 ;;
esac
STUB
cat > "$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
state="$RPR_STATE"
# The merge is `gh api -X PUT repos/<repo>/pulls/<n>/merge ...` (#5318/#5324),
# so dispatch on the argv containing a /merge endpoint rather than on $1 $2.
args="$*"
case "$args" in
  *"/commits/"*)
    # The release step reads the merged commit back and refuses to tag when its
    # body has no Signed-off-by trailer (#24045). An unsigned merge commit on
    # protected history blocks every later v6 -> v7 forward merge on DCO.
    echo commits >> "$state/timeline"
    # The step passes --jq '.commit.message', which the stub does not interpret,
    # so answer with the extracted text itself: subject, blank line, trailer.
    if [ "$RPR_SCENARIO" = unsigned_merge_commit ]; then
      printf '%s\n' 'release: v4.0.1'
    else
      printf '%s\n\n%s\n' 'release: v4.0.1' 'Signed-off-by: Andy Anderson <andy@clubanderson.com>'
    fi
    exit 0 ;;
  *"/statuses/"*)
    echo status >> "$state/timeline"
    if [ "$RPR_SCENARIO" = status_fails ]; then
      echo "gh: Resource not accessible by integration (HTTP 403)" >&2
      exit 1
    fi
    echo '{"context":"gate","state":"success"}'
    exit 0 ;;
  *"/merge"*)
    echo merge >> "$state/timeline"
    n=$(( $(cat "$state/merge" 2>/dev/null || echo 0) + 1 ))
    echo "$n" > "$state/merge"
    # A missing `-f sha=` would silently reintroduce the head-moved race the
    # 409 deferral branch depends on, so assert the step still passes it.
    case "$args" in
      *"sha=deadbeefcafe0000000000000000000000000000"*) ;;
      *) echo "STUBFAIL: merge called without -f sha=<head commit>: $args" >&2; exit 1 ;;
    esac
    # merge_method=merge synthesises the commit server-side, so the sign-off can
    # only arrive through commit_message. Dropping it silently reintroduces the
    # unsigned-merge-commit class (#24045).
    case "$args" in
      *"commit_message="*"Signed-off-by: "*) ;;
      *) echo "STUBFAIL: merge called without a Signed-off-by commit_message: $args" >&2; exit 1 ;;
    esac
    case "$RPR_SCENARIO" in
      ok|dispatch_fails|unsigned_merge_commit) echo '{"sha":"feedfacefeedfacefeedfacefeedfacefeedface","merged":true,"message":"Pull Request successfully merged"}'; exit 0 ;;
      missing_merge_sha) echo '{"merged":true,"message":"Pull Request successfully merged"}'; exit 0 ;;
      settle_then_ok)
        if [ "$n" -le 2 ]; then
          echo "gh: Required status check \"gate\" is expected. (HTTP 405)"
          exit 1
        fi
        echo '{"sha":"feedfacefeedfacefeedfacefeedfacefeedface","merged":true,"message":"Pull Request successfully merged"}'; exit 0 ;;
      settle_forever)
        echo "gh: Required status check \"gate\" is expected. (HTTP 405)"
        exit 1 ;;
      base_moved)
        echo "gh: Base branch was modified. Review and try the merge again. (HTTP 409)"
        exit 1 ;;
      base_moved_then_ok)
        if [ "$n" -le 2 ]; then
          echo "gh: Base branch was modified. Review and try the merge again. (HTTP 409)"
          exit 1
        fi
        echo '{"sha":"feedfacefeedfacefeedfacefeedfacefeedface","merged":true,"message":"Pull Request successfully merged"}'; exit 0 ;;
      conflict)
        echo "gh: Pull Request is not mergeable (HTTP 405)"
        exit 1 ;;
      head_moved)
        echo "gh: Head branch was modified. Review and try the merge again. (HTTP 409)"
        exit 1 ;;
      unknown)
        echo "gh: connection reset by peer"
        exit 1 ;;
    esac ;;
esac
case "$args" in
  *"/pulls/9999"*)
    # mergeable_state probe on a 405 (conflict detection).
    # The step applies --jq '.mergeable_state', so answer with the bare value.
    if [ "$RPR_SCENARIO" = conflict ]; then echo dirty; else echo blocked; fi
    exit 0 ;;
esac
case "$1 $2" in
  "workflow run")
    echo dispatch >> "$state/timeline"
    case "$args" in
      *"docker.yml --ref v5"*"release_sha=feedfacefeedfacefeedfacefeedfacefeedface"*) ;;
      *) echo "STUBFAIL: release dispatch did not carry exact merge SHA: $args" >&2; exit 1 ;;
    esac
    # The merge commit may self-report the tag only when v5 was still at the
    # built SHA; a merge onto a moved tip carries newer work and must not.
    tip="${RPR_TIP:-built}"
    # A 409 base-moved retry means v5 moved mid-flight, same as a moved tip.
    [ "$RPR_SCENARIO" = base_moved_then_ok ] && tip=moved
    case "${tip}:$args" in
      built:*"release_version=v4.0.1"*) ;;
      moved:*"release_version="*) echo "STUBFAIL: release_version passed although v5 had moved past the built SHA: $args" >&2; exit 1 ;;
      moved:*) ;;
      *) echo "STUBFAIL: release dispatch lacks release_version although v5 was at the built SHA: $args" >&2; exit 1 ;;
    esac
    if [ "$RPR_SCENARIO" = dispatch_fails ]; then
      echo "gh: failed to create workflow dispatch event (HTTP 422)" >&2
      exit 1
    fi
    exit 0 ;;
  "pr create")
    echo pr >> "$state/timeline"
    if [ "$RPR_SCENARIO" = pr_create_fails ]; then
      echo "gh: a pull request for branch release-gate/v4.0.1 already exists"
      exit 1
    fi
    echo "https://github.com/hivecommons/hive/pull/9999"
    exit 0 ;;
  "pr close")
    exit 0 ;;
  *) exit 0 ;;
esac
STUB
cat > "$tmp/bin/sleep" <<'STUB'
#!/usr/bin/env bash
echo "$1" >> "$RPR_STATE/sleeps"
exit 0
STUB
chmod +x "$tmp/bin/git" "$tmp/bin/gh" "$tmp/bin/sleep"

# run_step <scenario> [tag-scenario] [gh006-window] — runs the extracted step;
# sets rc, output, ghout (the $GITHUB_OUTPUT contents), state dir in $st.
run_step() {
  # mktemp guarantees a fresh dir; $RANDOM collided across cases and leaked
  # a prior case's gh_output/attempt counters into later assertions.
  st="$(mktemp -d "$tmp/state.XXXXXX")"
  : > "$st/out"
  RPR_SCENARIO="$1" RPR_TAG_SCENARIO="${2:-ok}" RPR_STATE="$st" RPR_TIP="${RPR_TIP:-built}" \
    RELEASE_MERGE_WAIT_SECONDS="${3:-120}" RELEASE_MERGE_POLL_SECONDS=8 \
    VERSION="4.0.1" SHA="deadbeefcafe" GITHUB_OUTPUT="$st/gh_output" \
    ACTIONS_TOKEN="actions-token-for-test" \
    RELEASE_LINE="v5" \
    GITHUB_REPOSITORY="hivecommons/hive" \
    PATH="$tmp/bin:$PATH" bash "$tmp/push_line.sh" > "$st/out" 2>&1
  rc=$?
  output=$(cat "$st/out")
  ghout=$(cat "$st/gh_output" 2>/dev/null || true)
}

echo "case: clean merge succeeds first try"
run_step ok
[ "$rc" -eq 0 ] && note_ok "exit 0" || note_fail "exit $rc, want 0: $output"
grep -q '^pushed=true$' <<<"$ghout" && note_ok "pushed=true" || note_fail "GITHUB_OUTPUT lacks pushed=true: $ghout"
[ "$(cat "$st/tag" 2>/dev/null)" = 1 ] && note_ok "tag pushed once" || note_fail "tag not pushed exactly once"
[ "$(cat "$st/tag_target" 2>/dev/null)" = deadbeefcafe0000000000000000000000000000 ] \
  && note_ok "version tag targets the release commit (built tree + changelog), not the merge commit" \
  || note_fail "version tag did not target the release commit: $(cat "$st/tag_target" 2>/dev/null)"
[ "$(tr '\n' ' ' < "$st/timeline")" = "status pr merge commits dispatch status " ] \
  && note_ok "gate, PR, merge, exact-SHA dispatch, and hold-clear status are ordered" \
  || note_fail "unexpected status/PR/merge order: $(tr '\n' ' ' < "$st/timeline")"

echo "case: merged commit without a sign-off refuses to tag (#24045)"
run_step unsigned_merge_commit
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "an unsigned merge commit must fail the release, got exit 0"
grep -q 'no Signed-off-by trailer' <<<"$output" \
  && note_ok "the failure names the missing trailer" \
  || note_fail "the release did not report the missing trailer: $output"
[ -f "$st/tag" ] && note_fail "tag was pushed despite an unsigned merge commit" || note_ok "no tag pushed"
grep -q '^pushed=true$' <<<"$ghout" && note_fail "pushed=true was reported despite the refusal" || note_ok "pushed is not reported"

echo "case: gate status publication failure stops before opening the PR"
run_step status_fails
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "status failure must fail closed, got exit 0"
grep -q 'Resource not accessible' <<<"$output" && note_ok "status API error preserved" || note_fail "status API error masked: $output"
[ "$(tr '\n' ' ' < "$st/timeline")" = "status " ] \
  && note_ok "no PR or merge attempted" \
  || note_fail "workflow continued after status failure: $(tr '\n' ' ' < "$st/timeline")"
[ -f "$st/tag" ] && note_fail "tag was pushed despite status failure" || note_ok "no tag pushed"

echo "case: PR creation failure preserves the API response"
run_step pr_create_fails
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "PR creation failure must fail, got exit 0"
grep -q 'a pull request for branch release-gate/v4.0.1 already exists' <<<"$output" \
  && note_ok "gh pr create response preserved" \
  || note_fail "gh pr create response masked: $output"
[ "$(tr '\n' ' ' < "$st/timeline")" = "status pr " ] \
  && note_ok "merge not attempted" \
  || note_fail "workflow continued after PR creation failure: $(tr '\n' ' ' < "$st/timeline")"
[ -f "$st/tag" ] && note_fail "tag was pushed despite PR creation failure" || note_ok "no tag pushed"

echo "case: successful merge without an exact returned SHA fails closed"
run_step missing_merge_sha
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "missing merge SHA must fail, got exit 0"
grep -q 'did not contain the exact 40-character release SHA' <<<"$output" \
  && note_ok "ambiguous merge response diagnosed" \
  || note_fail "missing-SHA diagnostic absent: $output"
[ -f "$st/tag" ] && note_fail "tag was pushed without an exact merge SHA" || note_ok "no tag pushed"

echo "case: release-image dispatch failure stops before tagging"
run_step dispatch_fails
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "dispatch failure must fail, got exit 0"
grep -q 'failed to create workflow dispatch event' <<<"$output" \
  && note_ok "dispatch API error preserved" \
  || note_fail "dispatch failure diagnostic absent: $output"
[ "$(tr '\n' ' ' < "$st/timeline")" = "status pr merge commits dispatch " ] \
  && note_ok "dispatch attempted immediately after merge" \
  || note_fail "unexpected dispatch ordering: $(tr '\n' ' ' < "$st/timeline")"
[ -f "$st/tag" ] && note_fail "tag was pushed despite dispatch failure" || note_ok "no tag pushed"

echo "case: mergeable_state settling twice, then success"
run_step settle_then_ok
[ "$rc" -eq 0 ] && note_ok "exit 0 after retries" || note_fail "exit $rc, want 0: $output"
[ "$(cat "$st/merge")" = 3 ] && note_ok "3 merge attempts" || note_fail "$(cat "$st/merge") attempts, want 3"
grep -q '^pushed=true$' <<<"$ghout" && note_ok "pushed=true" || note_fail "GITHUB_OUTPUT lacks pushed=true"
grep -qx '8' "$st/sleeps" && note_ok "waited between retries" || note_fail "no 8s sleep recorded between retries"
# A generic not-yet-mergeable rejection must not have been misread as the
# base having moved — that would defer green on a settling-time artifact and
# silently skip the release.
grep -q 'pushed=false' <<<"$ghout" && note_fail "settling rejection was misclassified as base-moved and deferred" || note_ok "settling rejection not misread as base-moved"

echo "case: settling past the deadline hard-fails"
run_step settle_forever ok 0
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "exhausted retries must fail, got exit 0"
grep -q '::error::' <<<"$output" && note_ok "::error:: emitted" || note_fail "no ::error:: on exhaustion: $output"
[ -f "$st/tag" ] && note_fail "tag was pushed despite the merge failing" || note_ok "no tag pushed"

echo "case: base branch moved is retried and the release still lands (tag names the release commit)"
run_step base_moved_then_ok
[ "$rc" -eq 0 ] && note_ok "exit 0" || note_fail "exit $rc, want 0: $output"
[ "$(cat "$st/merge")" = 3 ] && note_ok "3 merge attempts" || note_fail "$(cat "$st/merge") attempts, want 3"
grep -q '^pushed=true$' <<<"$ghout" && note_ok "pushed=true" || note_fail "GITHUB_OUTPUT lacks pushed=true: $ghout"
grep -q 'pushed=false' <<<"$ghout" && note_fail "base-moved was still deferred — that is the 2026-10/11 three-week stall" || note_ok "no deferral on a moved base"
[ "$(cat "$st/tag_target" 2>/dev/null)" = deadbeefcafe0000000000000000000000000000 ] \
  && note_ok "tag still names the release commit after a merge-commit landing" \
  || note_fail "tag target after base-moved retry: $(cat "$st/tag_target" 2>/dev/null)"

echo "case: base branch moving past the deadline hard-fails (no silent deferral)"
run_step base_moved ok 0
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "exhausted base-moved retries must fail, got exit 0"
grep -q 'pushed=' <<<"$ghout" && note_fail "wrote a pushed= output on exhaustion" || note_ok "no pushed= output"
[ -f "$st/tag" ] && note_fail "tag was pushed although the merge never landed" || note_ok "no tag pushed"

echo "case: head branch moved hard-fails (409 sha= guard)"
run_step head_moved
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "head-moved must fail closed, got exit $rc: $output"
grep -q '::error::' <<<"$output" && note_ok "::error:: emitted" || note_fail "no ::error:: for head-moved: $output"
[ -f "$st/tag" ] && note_fail "tag was pushed for a rewritten scratch branch" || note_ok "no tag pushed"
[ "$(cat "$st/merge")" = 1 ] && note_ok "no pointless retry" || note_fail "head-moved was retried; it can never succeed"

echo "case: conflicting release PR hard-fails at once"
run_step conflict
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "a CONFLICTING PR must fail, got exit 0"
grep -q 'conflicts with v5' <<<"$output" && note_ok "conflict diagnosed" || note_fail "conflict diagnostic absent: $output"
[ "$(cat "$st/merge")" = 1 ] && note_ok "not retried" || note_fail "$(cat "$st/merge") attempts, want 1"
[ -f "$st/tag" ] && note_fail "tag pushed despite conflict" || note_ok "no tag pushed"

echo "case: v5 already past the built SHA goes straight to the PR path and releases"
RPR_TIP=moved run_step ok
[ "$rc" -eq 0 ] && note_ok "exit 0" || note_fail "exit $rc, want 0: $output"
grep -q '^pushed=true$' <<<"$ghout" && note_ok "pushed=true" || note_fail "GITHUB_OUTPUT lacks pushed=true: $ghout"
grep -q 'past the built commit' <<<"$output" && note_ok "moved tip announced, not deferred" || note_fail "moved-tip path not taken: $output"
grep -q 'Trying direct v5 push' <<<"$output" && note_fail "direct push attempted although it can only be non-fast-forward" || note_ok "direct push skipped"
[ "$(tr '\n' ' ' < "$st/timeline")" = "status pr merge commits dispatch status " ] \
  && note_ok "PR path ordered as usual" \
  || note_fail "unexpected order on moved tip: $(tr '\n' ' ' < "$st/timeline")"
[ "$(cat "$st/tag_target" 2>/dev/null)" = deadbeefcafe0000000000000000000000000000 ] \
  && note_ok "tag names the release commit, not the merge onto the moved tip" \
  || note_fail "tag target on moved tip: $(cat "$st/tag_target" 2>/dev/null)"

echo "case: unrecognized merge failure hard-fails"
run_step unknown
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "unknown failure must not be retried or deferred, got exit 0"
grep -q 'pushed=' <<<"$ghout" && note_fail "unknown failure still wrote a pushed= output" || note_ok "no pushed= output"
[ "$(cat "$st/merge")" = 1 ] && note_ok "unrecognized failure not retried" || note_fail "$(cat "$st/merge") attempts, want 1"

echo "case: transient tag-push failure is retried"
run_step ok flaky_twice
[ "$rc" -eq 0 ] && note_ok "exit 0" || note_fail "exit $rc, want 0: $output"
[ "$(cat "$st/tag")" = 3 ] && note_ok "3 tag-push attempts" || note_fail "$(cat "$st/tag") tag attempts, want 3"
grep -q '^pushed=true$' <<<"$ghout" && note_ok "pushed=true" || note_fail "GITHUB_OUTPUT lacks pushed=true"

echo "case: tag push dead after 3 attempts hard-fails"
run_step ok dead
[ "$rc" -ne 0 ] && note_ok "non-zero exit" || note_fail "a tag that never pushed must fail the run, got exit 0"
grep -q '^pushed=true$' <<<"$ghout" && note_fail "pushed=true written although the tag never landed" || note_ok "no pushed=true"

# --- structural pins on the workflow itself -----------------------------------
# These can't be driven as scripts (they are `if:` expressions and job wiring),
# so pin them the way the Justfile tests pin recipes: by asserting the source.
echo "case: workflow wiring"
python3 - "$workflow" <<'PY' && note_ok "precheck + release-gating wiring intact" || fail=1
import sys, yaml
w = yaml.safe_load(open(sys.argv[1]))
jobs = w["jobs"]
ok = True
def bad(msg):
    global ok; ok = False; print(f"  FAIL: {msg}")
pre = jobs.get("precheck")
if not pre:
    bad("the precheck job is gone — a superseded run will re-enter the gate dance it is guaranteed to lose (#5142)")
elif "proceed" not in (pre.get("outputs") or {}):
    bad("precheck no longer exposes a proceed output")
rel = jobs.get("release", {})
needs = rel.get("needs")
needs = [needs] if isinstance(needs, str) else (needs or [])
if "precheck" not in needs:
    bad("the release job no longer waits on precheck")
if "needs.precheck.outputs.proceed == 'true'" not in (rel.get("if") or ""):
    bad("the release job no longer honors precheck's proceed output")
gh_release = next((s for s in rel.get("steps", [])
                   if "Create GitHub Release" in (s.get("name") or "")), None)
if gh_release is None:
    bad("the Create GitHub Release step was not found")
elif "steps.push_line.outputs.pushed == 'true'" not in (gh_release.get("if") or ""):
    bad("Create GitHub Release is not gated on pushed=true — a deferred run would "
        "publish a Release for a tag that was never pushed")
release_perms = rel.get("permissions", {})
# Workflow-level permissions are read-only (zizmor excessive-permissions);
# the scope is granted on the release job that runs the PR-merge path.
if release_perms.get("pull-requests") != "write":
    bad("the release job no longer grants pull-requests: write — the #5222 PR-merge path needs it")
if (w.get("permissions") or {}).get("contents") != "read":
    bad("workflow-level permissions are no longer read-only — jobs must declare their own write scopes")
if release_perms.get("statuses") != "write":
    bad("the release job no longer grants statuses: write — the #5356 gate mirror cannot be published")
# #5318: the deferral chain has no terminating condition of its own — a
# superseded run correctly stands down, and a cancelled docker.yml run never
# fires workflow_run at all. The schedule trigger is what eventually comes
# back for that work. Without it, releases silently stop under sustained
# merge traffic, which is exactly the failure this guards.
triggers = w.get(True) or w.get("on") or {}
if "schedule" not in triggers:
    bad("the schedule backstop is gone — a deferred or never-fired release "
        "opportunity would again be lost with nothing to recover it (#5318)")
# The backstop releases v4's CURRENT tip, so it must first prove docker.yml
# published images for that tip; otherwise it would tag a commit whose
# digest does not exist (this workflow retags, it never rebuilds).
# #5339 (7th recurrence): opening the release PR re-triggers docker.yml on the
# SAME SHA under `pull_request`. That run is created by GITHUB_TOKEN, so
# GitHub's recursion guard never starts its jobs and it completes as `failure`
# in ~2s — superseding the green `gate` this workflow just earned, because
# protection resolves a required context to the most recent check-run of that
# name. The merge is then refused for the whole retry window with no path to
# recovery. docker.yml's `gate` job must therefore skip `release-gate/*` PRs.
import os
dpath = os.path.join(os.path.dirname(sys.argv[1]), "docker.yml")
if os.path.exists(dpath):
    dw = yaml.safe_load(open(dpath))
    gate_if = (dw.get("jobs", {}).get("gate", {}) or {}).get("if") or ""
    # #5339: the gate job must NOT skip release-gate/* — see the note in
    # docker.yml. A prior fix added that skip on a supersession theory that was
    # disproven (those pull_request suites contain zero check-runs, so they
    # never superseded anything); the skip only removed the one path that could
    # attach a PR-associated `gate`.
    if "release-gate/" in gate_if:
        bad("docker.yml's gate job skips release-gate/* again — that was "
            "reverted in #5339: it fixes nothing (the release PR's runs never "
            "start) and removes the only path to a PR-associated gate")
    # #5339 (8th): branch protection evaluates the whole check SUITE, not just
    # the `gate` check-run. The dispatched run on the scratch branch publishes
    # nothing (gate forces push=false), but while its multi-arch build jobs run
    # the suite stays in_progress and `gate` is not treated as satisfied — and
    # a ~10min build can never fit the merge's 120s window.
    for jb in ("build", "build-contributor", "build-hub"):
        jif = (dw.get("jobs", {}).get(jb, {}) or {}).get("if") or ""
        if "release-gate/" not in jif:
            bad(f"docker.yml's {jb} job no longer skips release-gate/* — its "
                "build keeps the check suite in_progress, so the release merge "
                "waits out its window on an already-green gate (#5339)")
else:
    bad("docker.yml not found next to the release workflow")

dec = jobs.get("decide", {})
guard = next((s for s in dec.get("steps", [])
              if "Require published images" in (s.get("name") or "")), None)
if guard is None:
    bad("the backstop's published-images guard is gone — a scheduled run could "
        "tag a v5 tip whose docker.yml build was cancelled or is still running (#5318)")
else:
    guard_run = guard.get("run") or ""
    # #6380: the exact-SHA docker.yml handoff is a workflow_dispatch run on v5,
    # not a push. The backstop may count that publishing run. #10866 also
    # needs a backstop-primed v5 workflow_dispatch docker run to re-enter this
    # workflow once the images exist; post-release handoffs are harmless
    # because Unreleased is empty by then.
    if '.event == \\"workflow_dispatch\\"' not in guard_run or '.head_branch == \\"${RELEASE_LINE}\\"' not in guard_run:
        bad("the backstop no longer accepts the release line's workflow_dispatch docker.yml publishing runs (#6380)")
    if 'gh workflow run docker.yml --ref "$RELEASE_LINE"' not in guard_run:
        bad("the backstop no longer primes docker.yml when the release line's tip images are missing (#10866)")
    decide_if = dec.get("if") or ""
    if "github.event.workflow_run.event != 'workflow_dispatch'" in decide_if:
        bad("decide still rejects workflow_dispatch docker completions on the line, so a backstop-primed image build cannot release (#10866)")
    if ("github.event.workflow_run.event == 'push'" not in decide_if
            or "github.event.workflow_run.event == 'workflow_dispatch'" not in decide_if
            or "github.event.workflow_run.head_branch == github.ref_name" not in decide_if):
        bad("decide must admit only push/workflow_dispatch workflow_run events on the release line itself — "
            "a pull_request run's head_branch is fork-controlled (#9154)")
push_step = next((s for s in rel.get("steps", [])
                   if s.get("id") == "push_line"), None)
if push_step is None:
    bad("no step with id push_line found")
else:
    run = push_step.get("run", "")
    # Comments in this step DISCUSS `gh pr merge` (explaining why it was
    # abandoned), so the regression pins below must look at code only.
    code = "\n".join(l for l in run.splitlines()
                     if not l.lstrip().startswith("#"))
    if "gh pr create" not in code:
        bad("push_line no longer merges via a PR (#5222) — check for a regression back to a raw v5 push")
    if "/merge" not in code or "gh api -X PUT" not in code:
        bad("push_line no longer merges via the SHA-keyed merge API (#5318/#5324)")
    if '-f sha="${commit_sha}"' not in code:
        bad("the merge API call no longer passes -f sha=<head> — without it a mid-flight "
            "head move merges the wrong tree instead of deferring (#5318/#5324)")
    if "${{" in code:
        bad("push_line's code uses a ${{ }} expression — this step is extracted and run under "
            "plain bash by this test, where that is a bad-substitution. Use the runner's "
            "environment variables (e.g. $GITHUB_REPOSITORY) instead.")
    if "gh pr merge" in code:
        bad("push_line regressed to `gh pr merge`, which refuses any PR whose AGGREGATE "
            "mergeStateStatus is BLOCKED — a pending non-required `tide` status alone is "
            "enough to block every release forever (#5318/#5324)")
    # #5356: workflow_dispatch check-runs are not PR-associated, even when
    # dispatched after the PR exists. The verified gate must be mirrored as a
    # SHA-scoped commit status BEFORE opening the PR so its rollup can see it.
    status_endpoint = 'repos/${GITHUB_REPOSITORY}/statuses/${commit_sha}'
    if status_endpoint not in code:
        bad("push_line no longer publishes the SHA-scoped gate status — the release PR "
            "rollup cannot see workflow_dispatch check-runs and protection 405s (#5356)")
    else:
        status_at = code.index(status_endpoint)
        pr_at = code.index("gh pr create")
        merge_at = code.index("gh api -X PUT")
        if not status_at < pr_at < merge_at:
            bad("push_line must publish gate status, then open the PR, then merge it (#5356)")
    if "-f state=success" not in code or "-f context=gate" not in code:
        bad("push_line's commit status is not the required gate:success verdict (#5356)")
    if "RELEASE_MERGE_WAIT_SECONDS" not in code or ":-300" not in code:
        bad("push_line no longer waits up to the 5-minute release merge deadline (#10863)")
    if "required_checks_state" not in code:
        bad("push_line no longer polls the release PR's required checks before giving up (#10795)")
    # #6380: a release PR merged with GITHUB_TOKEN cannot emit docker.yml's
    # push event. Dispatch immediately after the SHA-keyed merge, before tag
    # retries widen the window in which a later v5 push could get an earlier
    # docker.yml run number. The exact merge SHA must be an explicit input.
    merge_at = code.index("gh api -X PUT")
    dispatch_call = 'gh workflow run docker.yml --ref "$RELEASE_LINE"'
    if dispatch_call not in code:
        bad("push_line no longer dispatches docker.yml after the GITHUB_TOKEN merge (#6380)")
    else:
        dispatch_at = code.rindex(dispatch_call)
        tag_at = code.index('git tag "v${VERSION}"')
        if not merge_at < dispatch_at < tag_at:
            bad("release-image dispatch must occur after merge succeeds and before tag publication")
    if 'release_sha=${release_sha}' not in code:
        bad("release-image dispatch no longer passes the merge API's exact release_sha")
if os.path.exists(dpath):
    dispatch_inputs = ((dw.get(True) or dw.get("on") or {})
                       .get("workflow_dispatch") or {}).get("inputs") or {}
    if "release_sha" not in dispatch_inputs:
        bad("docker.yml no longer accepts the exact release_sha dispatch input (#6380)")
    dgate = (dw.get("jobs", {}).get("gate", {}) or {})
    if "sha" not in (dgate.get("outputs") or {}):
        bad("docker.yml gate no longer exposes one validated target SHA to every image job")
    def strings(value):
        if isinstance(value, str):
            yield value
        elif isinstance(value, dict):
            for child in value.values():
                yield from strings(child)
        elif isinstance(value, list):
            for child in value:
                yield from strings(child)
    for jb in ("build", "merge", "build-contributor", "merge-contributor", "build-hub", "merge-hub"):
        job = (dw.get("jobs", {}).get(jb, {}) or {})
        checkout = next((s for s in job.get("steps", [])
                         if (s.get("name") or "").startswith("Checkout")), None)
        if checkout is None or "needs.gate.outputs.sha" not in ((checkout.get("with") or {}).get("ref") or ""):
            bad(f"docker.yml's {jb} job does not checkout the validated target SHA (#6380)")
        if any("github.sha" in value for value in strings(job)):
            bad(f"docker.yml's {jb} job bypasses the validated target SHA with github.sha (#6380)")
sys.exit(0 if ok else 1)
PY

if [ "$fail" -ne 0 ]; then
  echo "FAILED"
  exit 1
fi
echo "PASSED"
