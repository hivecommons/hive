#!/usr/bin/env bash
# Behavioural tests for bin/gh-wrapper.sh's enforcement gates.
# Run: bash bin/test_gh_wrapper_gates.sh
#
# Unlike src/deploy/test_entrypoint_*.sh, which grep the script TEXT, this
# harness EXECUTES the wrapper against a stub gh and asserts on exit codes and
# on whether the stub was reached. A parser bug cannot be caught by grepping —
# the audit's N7 bypass (`gh pr --repo o/r merge 123`) looks perfectly normal in
# source and only misbehaves when run.
#
# The stub records its argv to $STUB_LOG. "Reached the stub" means every gate
# allowed the command through — for a merge that is the failure condition unless
# the PR is genuinely merge-eligible.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WRAPPER_SRC="${REPO_ROOT}/bin/gh-wrapper.sh"

PASS=0
FAIL=0

WORK="$(mktemp -d "${REPO_ROOT}/.gh-wrapper-gates.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

# ── Run against a marker-redirected COPY, not the wrapper in place ───────────
#
# Every case below means "a staff agent, not a contributor". The wrapper decides
# that from /etc/hive/contributor-mode — a root-owned marker it reads by
# CONSTANT path, deliberately ignoring HIVE_CONTRIBUTOR_MODE, because an agent
# must not be able to redirect its own trust check (#3249). So the env var this
# harness sets is, correctly, not consulted.
#
# Which means the harness silently mis-ran anywhere that marker exists — most
# obviously INSIDE a hive contributor container, which is exactly where someone
# debugging contributor behaviour would run it. Eight cases then failed for a
# reason having nothing to do with the gate under test: `gh auth token` was
# refused by the contributor auth gate rather than the surface allowlist, the
# #4044 trusted-file oracle is contributor-gated off, and so on. All eight pass
# again once the marker is out of the picture.
#
# Redirect the constant in a temporary copy — the same pattern, and the same
# fail-fast guard, that bin/gh-wrapper.test.sh already uses. Production keeps no
# environment override for this boundary.
WRAPPER="${WORK}/gh-wrapper-under-test.sh"
SPOOL="${WORK}/token-access-events"
mkdir -p "$SPOOL"
sed -e "s|CONTRIBUTOR_MODE_MARKER=\"/etc/hive/contributor-mode\"|CONTRIBUTOR_MODE_MARKER=\"${WORK}/contributor-marker\"|" \
  -e "s|TOKEN_ACCESS_SPOOL=\"/var/run/hive-metrics/token-access-events\"|TOKEN_ACCESS_SPOOL=\"${SPOOL}\"|" \
  -e "s|LABEL_CACHE_BASE=\"/tmp/.hive-labels-ensured\"|LABEL_CACHE_BASE=\"${WORK}/.hive-labels-ensured\"|" \
  -e "s|MERGE_ELIGIBLE_FILE=\"/var/run/hive-metrics/merge-eligible.json\"|MERGE_ELIGIBLE_FILE=\"${WORK}/merge-eligible.json\"|" \
  "$WRAPPER_SRC" >"$WRAPPER"
if ! grep -q "CONTRIBUTOR_MODE_MARKER=\"${WORK}/contributor-marker\"" "$WRAPPER"; then
  echo "FATAL: failed to redirect CONTRIBUTOR_MODE_MARKER in the test copy — wrapper constant changed?" >&2
  exit 1
fi
if ! grep -q "TOKEN_ACCESS_SPOOL=\"${SPOOL}\"" "$WRAPPER"; then
  echo "FATAL: failed to redirect TOKEN_ACCESS_SPOOL in the test copy — wrapper constant changed?" >&2
  exit 1
fi
if ! grep -q "LABEL_CACHE_BASE=\"${WORK}/.hive-labels-ensured\"" "$WRAPPER"; then
  echo "FATAL: failed to redirect LABEL_CACHE_BASE in the test copy — wrapper constant changed?" >&2
  exit 1
fi
if ! grep -q "MERGE_ELIGIBLE_FILE=\"${WORK}/merge-eligible.json\"" "$WRAPPER"; then
  echo "FATAL: failed to redirect MERGE_ELIGIBLE_FILE in the test copy — wrapper constant changed?" >&2
  exit 1
fi
# Absent by default so the merge-gate cases below see "cannot verify".
rm -f "${WORK}/merge-eligible.json"
# Absent unless a case creates it: these tests are all non-contributor.
rm -f "${WORK}/contributor-marker"

STUB="${WORK}/gh-stub"
STUB_LOG="${WORK}/stub.log"
cat >"$STUB" <<'STUBEOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${STUB_LOG}"
exit 0
STUBEOF
chmod +x "$STUB"

# A scoped-token file, so the H3 token gate near the top of the wrapper does not
# short-circuit every case before we reach the gates under test.
TOKEN_CACHE="${WORK}/token"
echo "ghs_stubtoken" >"$TOKEN_CACHE"

# run_wrapper <mode> <acmm> -- <args...>
# Echoes "exit=<code> stub=<yes|no>" for the assertions below.
run_wrapper() {
  local mode="$1" acmm="$2"; shift 2
  [ "${1:-}" = "--" ] && shift
  : >"$STUB_LOG"
  local out rc
  out="$(
    HIVE_GH_WRAPPER_REAL_GH="$STUB" \
    STUB_LOG="$STUB_LOG" \
    HIVE_AGENT="testagent" \
    HIVE_AGENT_ID="testagent" \
    HIVE_AGENT_MODE="$mode" \
    HIVE_ACMM_LEVEL="$acmm" \
    HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE" \
    HIVE_CONTRIBUTOR_MODE="false" \
    bash "$WRAPPER" "$@" 2>&1
  )"
  rc=$?
  local reached=no
  [ -s "$STUB_LOG" ] && reached=yes

  # A wrapper that cannot find the stub exits 1 from the availability guard near
  # the top, which looks EXACTLY like "a gate blocked this". That would make
  # every assert_blocked pass for the wrong reason and hide a real regression —
  # it did, the first time this harness was run. Treat it as a harness error,
  # not a result.
  if [[ "$out" == *"gh CLI is not available"* ]]; then
    echo "harness-error: wrapper could not find the stub gh"
    return 0
  fi
  # Same for the H3 scoped-token gate, which also exits 1 before any mode gate.
  if [[ "$out" == *"per-agent scoped GitHub token not available"* ]]; then
    echo "harness-error: scoped-token gate fired before the gates under test"
    return 0
  fi

  # Tag WHICH gate blocked, so a test cannot pass because some unrelated gate
  # happened to fire. `pr merge` is gated by both the mode case and the
  # merge-eligibility check; without this tag an unknown-mode merge test would
  # go green off the eligibility gate even with the mode arm deleted.
  local gate=other
  [[ "$out" == *"unrecognized agent mode"* ]] && gate=mode-default
  [[ "$out" == *"NOT in merge-eligible.json"* || "$out" == *"cannot verify merge eligibility"* ]] && gate=eligibility
  [[ "$out" == *"needs an explicit PR number or URL"* ]] && gate=no-identifier
  [[ "$out" == *"is not on the hive's allowlist"* ]] && gate=surface
  [[ "$out" == *"reason=ci_watch_blocked"* ]] && gate=ci_watch_blocked
  [[ "$out" == *"reason=body_file_reference"* ]] && gate=file-reference

  echo "exit=${rc} stub=${reached} gate=${gate}"
  # Surface wrapper output only when debugging a failure.
  [ -n "${GH_WRAPPER_TEST_VERBOSE:-}" ] && printf '    wrapper said: %s\n' "$out" >&2
  return 0
}

run_wrapper_without_token_cache() {
  : >"$STUB_LOG"
  local out rc
  out="$(
    HIVE_GH_WRAPPER_REAL_GH="$STUB" \
    STUB_LOG="$STUB_LOG" \
    HIVE_AGENT="testagent" \
    HIVE_AGENT_ID="testagent" \
    HIVE_AGENT_MODE="ADVISORY" \
    HIVE_ACMM_LEVEL="2" \
    HIVE_CONTRIBUTOR_MODE="false" \
    bash "$WRAPPER" version 2>&1
  )"
  rc=$?
  local reached=no
  [ -s "$STUB_LOG" ] && reached=yes
  if [[ "$rc" = 1 && "$reached" = no && "$out" == *"HIVE_AGENT_TOKEN_CACHE unset"* && "$out" == *"GH_HOST"* && "$out" == *"troubleshooting.md#hive_agent_token_cache-unset-no-read-credential-available"* ]]; then
    echo "exit=1 stub=no gate=token-cache-remedy"
  else
    echo "exit=${rc} stub=${reached} gate=other"
    [ -n "${GH_WRAPPER_TEST_VERBOSE:-}" ] && printf '    wrapper said: %s\n' "$out" >&2
  fi
}

# assert_blocked <label> <result> [expected-gate]
# Passing the gate name pins WHICH check did the blocking.
assert_blocked() {
  local label="$1" result="$2" want_gate="${3:-}"
  local want="exit=1 stub=no"
  [ -n "$want_gate" ] && want="exit=1 stub=no gate=${want_gate}"
  if [[ "$result" == "$want"* && ( -z "$want_gate" || "$result" == *"gate=${want_gate}" ) ]]; then
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"
    echo "        got '$result', want '${want}' (blocked before reaching gh)"
    FAIL=$((FAIL + 1))
  fi
}

assert_reached() {
  local label="$1" result="$2"
  if [[ "$result" == exit=0*stub=yes* ]]; then
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"
    echo "        got '$result', want 'exit=0 stub=yes' (allowed through to gh)"
    FAIL=$((FAIL + 1))
  fi
}

rm -f "${SPOOL}"/*.json "${SPOOL}"/*.tmp 2>/dev/null || true
hostile_result="$(run_wrapper ADVISORY 2 -- version 'x","agent":"reviewer' 'path\with\slashes')"
assert_reached "token-access audit allows command with hostile args" "$hostile_result"
EVENTS=("${SPOOL}"/*.json)
if [ -f "${EVENTS[0]:-}" ] && [ "${#EVENTS[@]}" -eq 1 ] && python3 - "${EVENTS[0]}" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as f:
    event = json.load(f)
assert event["agent"] == "testagent", event
assert event["op"] == "gh", event
assert event["cmd"].startswith("gh version "), event
assert "reviewer" in event["cmd"], event
assert "\\with\\slashes" in event["cmd"], event
PY
then
  echo "  PASS: hostile args are JSON-encoded without forging the agent"
  PASS=$((PASS + 1))
else
  echo "  FAIL: hostile args did not produce a safe JSON event"
  [ -f "${EVENTS[0]:-}" ] && cat "${EVENTS[0]}"
  FAIL=$((FAIL + 1))
fi

echo "=== gh-wrapper gate tests ==="

assert_blocked "missing token cache reports operator remedy" "$(run_wrapper_without_token_cache)" "token-cache-remedy"

# ── N15 chain A: unknown mode must fail CLOSED ────────────────────────────────
# Before the fix an unrecognized mode matched no case arm and fell through with
# ZERO enforcement. The mode is read from a world-writable /tmp path whose name
# derives from agent-controlled env, so this was plantable and durable.
echo "-- unknown mode fails closed (N15 chain A) --"
assert_blocked "garbage mode blocks pr merge" \
  "$(run_wrapper "TOTALLY_BOGUS" 5 -- pr merge 123)" mode-default
assert_blocked "garbage mode blocks issue create" \
  "$(run_wrapper "TOTALLY_BOGUS" 5 -- issue create --title x --body y)" mode-default
assert_blocked "lowercase variant of a real mode is still unknown" \
  "$(run_wrapper "issues_only" 5 -- pr merge 123)" mode-default
assert_blocked "mode with trailing junk is unknown" \
  "$(run_wrapper "ISSUES_ONLY_EXTRA" 5 -- pr merge 123)" mode-default

# ── gh run watch is refused (#13587, #13594) ──────────────────────────────────
echo "-- gh run watch is blocked --"
assert_blocked "run watch is blocked" \
  "$(run_wrapper ISSUES_ONLY 5 -- run watch 123)" ci_watch_blocked
assert_blocked "run watch with --repo before the action is blocked" \
  "$(run_wrapper ISSUES_ONLY 5 -- run --repo o/r watch 123)" ci_watch_blocked
assert_reached "run view still reaches gh" \
  "$(run_wrapper ISSUES_ONLY 5 -- run view 123)"
assert_blocked "pr checks --watch is blocked" \
  "$(run_wrapper ISSUES_ONLY 5 -- pr checks 123 --watch)" ci_watch_blocked
assert_blocked "pr checks -w is blocked" \
  "$(run_wrapper ISSUES_ONLY 5 -- pr checks -w 123)" ci_watch_blocked
assert_blocked "pr checks --watch with --repo before the action is blocked" \
  "$(run_wrapper ISSUES_ONLY 5 -- pr --repo o/r checks 123 --watch)" ci_watch_blocked
assert_reached "pr checks without --watch still reaches gh" \
  "$(run_wrapper ISSUES_ONLY 5 -- pr checks 123)"

# ── Known modes keep working (no over-correction) ─────────────────────────────
echo "-- known modes still enforce as before --"
assert_blocked "NO_GITHUB blocks pr" \
  "$(run_wrapper "NO_GITHUB" 5 -- pr view 1)"
assert_blocked "NO_GITHUB blocks issue" \
  "$(run_wrapper "NO_GITHUB" 5 -- issue view 1)"
assert_blocked "ISSUES_ONLY blocks pr merge" \
  "$(run_wrapper "ISSUES_ONLY" 5 -- pr merge 123)"
assert_blocked "ISSUES_AND_PRS blocks pr merge" \
  "$(run_wrapper "ISSUES_AND_PRS" 5 -- pr merge 123)"

# A read-only command under a permissive mode must still reach gh, or the
# wrapper would be useless.
assert_reached "ISSUES_PRS_MERGE allows a read (pr view)" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr view 1)"
assert_reached "NO_GITHUB allows a non-issue/pr subcommand (repo view)" \
  "$(run_wrapper "NO_GITHUB" 5 -- repo view)"

# ── N7: the flag-reorder bypass (documents the CURRENT state) ─────────────────
# `gh pr --repo o/r merge 123` makes the subcmd/action extractor read --repo's
# VALUE as the action, so action != "merge" and every gate is skipped. The fix
# is a real flag parser; until it lands these cases record the live bypass so
# the harness fails loudly the moment behaviour changes in either direction.
# ── N7: the flag-reorder bypass ───────────────────────────────────────────────
# `gh pr --repo o/r merge 123` used to make the subcmd/action extractor read
# --repo's VALUE as the action, so action != "merge" and every gate was skipped.
# Each of these must be gated for the SAME reason the un-reordered form is.
echo "-- N7 flag-reorder must not skip the gates --"
assert_blocked "reordered merge is gated under ISSUES_AND_PRS" \
  "$(run_wrapper "ISSUES_AND_PRS" 5 -- pr --repo owner/repo merge 123)"
assert_blocked "reordered merge is gated under ISSUES_ONLY" \
  "$(run_wrapper "ISSUES_ONLY" 5 -- pr --repo owner/repo merge 123)"
assert_blocked "reordered merge is gated under ADVISORY" \
  "$(run_wrapper "ADVISORY" 5 -- pr --repo owner/repo merge 123)"
assert_blocked "-R short form is gated too" \
  "$(run_wrapper "ISSUES_AND_PRS" 5 -- pr -R owner/repo merge 123)"
assert_blocked "a value-taking flag before the action does not hide it (--title)" \
  "$(run_wrapper "ISSUES_ONLY" 5 -- pr --title 'merge me' merge 123)"
# --flag=value is self-contained and must NOT consume the next token.
assert_blocked "--repo=value form is gated" \
  "$(run_wrapper "ISSUES_AND_PRS" 5 -- pr --repo=owner/repo merge 123)"

# At the most permissive mode the merge-eligibility gate is the wall. A PR that
# is not in merge-eligible.json must be refused however the args are arranged.
echo "-- N7 eligibility gate applies to every merge form --"
assert_blocked "reordered merge still hits eligibility at ISSUES_PRS_MERGE" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr --repo owner/repo merge 123)" eligibility
assert_blocked "plain merge hits eligibility at ISSUES_PRS_MERGE" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr merge 123)" eligibility
# No identifier => cannot be checked against merge-eligible.json => denied.
# The wrapper cannot resolve the current branch's PR without calling gh, which
# is the very thing under gate, so requiring an explicit number is the only
# fail-closed answer.
assert_blocked "bare 'pr merge' (current branch, no number) is not a free pass" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr merge)" no-identifier
assert_blocked "'pr merge --repo o/r' with no number is not a free pass" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr merge --repo owner/repo)" no-identifier

# Availability: forms that gh accepts must reach the eligibility check rather
# than being wrongly denied. A PR URL previously landed in pr_num verbatim and
# never matched a number, so a legitimate merge was refused.
assert_blocked "PR URL is normalized and reaches the eligibility gate" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr merge https://github.com/owner/repo/pull/123)" eligibility
assert_blocked "-R form reaches the eligibility gate (not a parse denial)" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr merge 123 -R owner/repo)" eligibility

# ── #3840: general command surface is an ALLOWLIST, not a denylist ───────────
# Before the fix the script ended in a bare `exec "$REAL_GH" "$@"`, so any
# subcommand no gate named reached GitHub with the App token attached. Each of
# these was verified reaching gh with rc=0 on v4 @ c9ea2cc8 — several in
# NO_GITHUB mode, because the mode gates only ever inspect `issue`/`pr`.
#
# These assert on `gate=surface` specifically. Without that pin a test could go
# green off some unrelated gate (NO_GITHUB blocks pr/issue, ADVISORY blocks
# creates) and keep passing even if the allowlist were deleted entirely.
echo "-- general surface denies by default (#3840) --"
assert_blocked "gh auth token cannot exfiltrate the App token (NO_GITHUB)" \
  "$(run_wrapper "NO_GITHUB" 5 -- auth token)" surface
assert_blocked "gh secret set is denied (NO_GITHUB)" \
  "$(run_wrapper "NO_GITHUB" 5 -- secret set FOO --body bar)" surface
assert_blocked "gh ssh-key add is denied (NO_GITHUB)" \
  "$(run_wrapper "NO_GITHUB" 5 -- ssh-key add /tmp/k.pub)" surface
assert_blocked "gh variable set is denied (NO_GITHUB)" \
  "$(run_wrapper "NO_GITHUB" 5 -- variable set X --body y)" surface
assert_blocked "gh repo delete is denied (ISSUES_ONLY)" \
  "$(run_wrapper "ISSUES_ONLY" 5 -- repo delete owner/repo --yes)" surface
assert_blocked "gh release create is denied (ISSUES_ONLY)" \
  "$(run_wrapper "ISSUES_ONLY" 5 -- release create v9.9.9)" surface
assert_blocked "gh gist create is denied (ISSUES_ONLY)" \
  "$(run_wrapper "ISSUES_ONLY" 5 -- gist create /etc/passwd)" surface
assert_blocked "gh workflow run is denied (ADVISORY)" \
  "$(run_wrapper "ADVISORY" 5 -- workflow run deploy.yml)" surface
# #6659: the contributor-mode `gh auth` gate was narrowed from a substring match
# over the whole argv to a match on the parsed SUBCOMMAND. This harness runs
# NON-contributor, where that gate never applied — so these pin what actually
# protects a staff agent: the deny-by-default surface allowlist, which does not
# list `auth` at all. If someone ever "simplifies" by deleting the contributor
# gate on the assumption it was the only thing blocking auth, these stay green
# and say why.
assert_blocked "gh auth token is denied for staff agents (surface allowlist, not the contributor gate)" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- auth token)" surface
assert_blocked "gh auth login is denied for staff agents" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- auth login)" surface
# The mirror image: a command whose ARGUMENTS mention auth is decided on its own
# merits. `search prs` is allowlisted, and the query text is just text.
assert_reached "a search whose query text is 'auth file' still reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- search prs --repo owner/repo 'auth file')"
# Denial is per-ACTION, not per-subcommand: an allowed subcommand must not carry
# a destructive action through with it.
assert_blocked "an unlisted action on an allowed subcommand is denied (repo archive)" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- repo archive owner/repo)" surface
assert_blocked "an unlisted action on an allowed subcommand is denied (release delete)" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- release delete v1)" surface
# The N7 flag parser feeds this gate, so the reorder trick must not smuggle a
# denied verb past it either.
assert_blocked "flag-reordered denied verb is still denied" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- secret --repo owner/repo set FOO)" surface

# ── POSITIVE CONTROL: the allowlist must not be "deny everything" ────────────
# This is the control that makes the block-assertions above meaningful. If these
# fail, the fix has broken real agent workflows — which is a worse outcome than
# the vulnerability, and exactly how a "security fix" gets reverted wholesale.
# Every command here is one agents actually run per src/policies/*.md,
# examples/kubestellar/agents/** and bin/*.sh.
echo "-- allowlist preserves the operations agents actually perform --"
assert_reached "issue view reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- issue view 1 --repo owner/repo)"
assert_reached "pr view reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr view 1 --repo owner/repo)"
assert_reached "pr diff reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr diff 1 --repo owner/repo)"
assert_reached "pr checks reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr checks 1 --repo owner/repo)"
assert_reached "search issues reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- search issues --repo owner/repo)"
assert_reached "search prs reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- search prs --repo owner/repo)"
assert_reached "run list reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- run list --repo owner/repo)"
assert_reached "run view reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- run view 123 --repo owner/repo)"
assert_reached "release list reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- release list --repo owner/repo)"
assert_reached "repo view reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- repo view owner/repo)"
assert_reached "repo fork (contributor flow) reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- repo fork owner/repo --clone=false)"
assert_reached "read-only gh api reaches gh" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- api repos/owner/repo/pulls)"

# ── #20789: a body that is only a file reference is refused ─────────────────
# `gh api -f body=@reply.md` posts the literal filename; only `-F` reads it.
# The allowed cases assert only that THIS gate stayed quiet: whether a later
# gate or the stub decides them is not what is under test here.
assert_not_file_reference() {
  local label="$1" result="$2"
  if [[ "$result" != *"gate=file-reference"* && "$result" != harness-error* ]]; then
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"
    echo "        got '$result', want the file-reference gate not to fire"
    FAIL=$((FAIL + 1))
  fi
}
echo "-- #20789 file-reference comment bodies --"
assert_blocked "gh api -f body=@reply.md is refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- api repos/owner/repo/issues/1/comments -f body=@reply-6119971561.md)" file-reference
assert_blocked "gh api -fbody=@reply.md (attached) is refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- api repos/owner/repo/issues/1/comments -fbody=@reply.md)" file-reference
assert_blocked "gh api --raw-field body=@dir/reply is refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- api repos/owner/repo/issues/1/comments --raw-field body=@out/reply)" file-reference
assert_blocked "gh api --raw-field=body=@reply.md is refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- api repos/owner/repo/issues/1/comments --raw-field=body=@reply.md)" file-reference
assert_blocked "gh pr comment --body @reply.md is refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr comment 1 --repo owner/repo --body @reply.md)" file-reference
assert_blocked "gh issue comment -b @reply.md is refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- issue comment 1 --repo owner/repo -b @reply.md)" file-reference
assert_not_file_reference "gh api -F body=@reply.md (reads the file) is not refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- api repos/owner/repo/issues/1/comments -F body=@reply.md)"
assert_not_file_reference "gh api -f body=@octocat (a mention) is not refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- api repos/owner/repo/issues/1/comments -f body=@octocat)"
assert_not_file_reference "gh pr comment --body @octocat (a mention) is not refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr comment 1 --repo owner/repo --body @octocat)"
assert_not_file_reference "gh pr comment with a mention and prose is not refused" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr comment 1 --repo owner/repo --body '@octocat see reply.md')"
# The filesystem arm: a dot-free token that names a regular file in the
# working directory is a file reference, but a directory of the same shape
# (clones live at /tmp/<repo>) must not turn a real mention into a refusal.
FSPROBE="${WORK}/fsprobe"
mkdir -p "${FSPROBE}/octodir"
: >"${FSPROBE}/replyfile"
assert_blocked "gh pr comment --body @replyfile (a regular file in cwd) is refused" \
  "$(cd "$FSPROBE" && run_wrapper "ISSUES_PRS_MERGE" 5 -- pr comment 1 --repo owner/repo --body @replyfile)" file-reference
assert_not_file_reference "gh pr comment --body @octodir (a directory, not a file) is not refused" \
  "$(cd "$FSPROBE" && run_wrapper "ISSUES_PRS_MERGE" 5 -- pr comment 1 --repo owner/repo --body @octodir)"

# The allowlist admits `pr merge` as a VERB; the merge-eligibility allowlist is
# what actually decides it. Asserting gate=eligibility here proves the surface
# gate did not swallow the merge path — if it had, the eligibility gate would
# never run and this would report gate=surface.
assert_blocked "pr merge passes the surface gate and is held by eligibility" \
  "$(run_wrapper "ISSUES_PRS_MERGE" 5 -- pr merge 123)" eligibility

# ── #4043: label injection is best-effort, never a wall ──────────────────────
# The edit/create arms append the agent/hive provenance labels. When the label
# does not exist on the target repo, gh fails the WHOLE operation with
# "'<label>' not found" — which took down a fleet owner's edit lane. The
# wrapper must retry without labels. This stub simulates gh's behavior by
# failing any invocation that carries a label-injection flag; the wrapper runs
# under `set -e`, so these tests also pin that the retry is not dead code.
echo "-- label injection falls back instead of failing the operation (#4043) --"
LABEL_STUB="${WORK}/gh-stub-labelfail"
cat >"$LABEL_STUB" <<'STUBEOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${STUB_LOG}"
case " $* " in
  *" --add-label "*|*" --label "*) exit 1 ;;
esac
exit 0
STUBEOF
chmod +x "$LABEL_STUB"

# run_label_wrapper <args...> — like run_wrapper but with the label-failing
# stub, and it reports the LAST stub invocation so the assertions can prove the
# retry dropped the injected labels. Per-repo ensure caches are redirected into
# WORK above; clear
# ours so the label-create calls are deterministic.
run_label_wrapper() {
  : >"$STUB_LOG"
  rm -f "${WORK}/.hive-labels-ensured-owner_repo"
  local out rc last
  out="$(
    HIVE_GH_WRAPPER_REAL_GH="$LABEL_STUB" \
    STUB_LOG="$STUB_LOG" \
    HIVE_AGENT="testagent" \
    HIVE_AGENT_ID="testagent" \
    HIVE_AGENT_MODE="ISSUES_PRS_MERGE" \
    HIVE_ACMM_LEVEL=5 \
    HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE" \
    HIVE_CONTRIBUTOR_MODE="false" \
    bash "$WRAPPER" "$@" 2>&1
  )"
  rc=$?
  rm -f "${WORK}/.hive-labels-ensured-owner_repo"
  last="$(tail -n 1 "$STUB_LOG" 2>/dev/null)"
  echo "exit=${rc} last=${last}"
}

result="$(run_label_wrapper pr edit 5 --repo owner/repo --title x)"
if [[ "$result" == "exit=0 last=pr edit 5 --repo owner/repo --title x" ]]; then
  echo "  PASS: pr edit retries without injected labels and succeeds"
  PASS=$((PASS + 1))
else
  echo "  FAIL: pr edit retries without injected labels and succeeds"
  echo "        got '$result', want exit=0 with an unlabeled final retry"
  FAIL=$((FAIL + 1))
fi

result="$(run_label_wrapper issue edit 7 --repo owner/repo --add-assignee z)"
if [[ "$result" == "exit=0 last=issue edit 7 --repo owner/repo --add-assignee z" ]]; then
  echo "  PASS: issue edit retries without injected labels and succeeds"
  PASS=$((PASS + 1))
else
  echo "  FAIL: issue edit retries without injected labels and succeeds"
  echo "        got '$result', want exit=0 with an unlabeled final retry"
  FAIL=$((FAIL + 1))
fi

result="$(run_label_wrapper issue create --repo owner/repo --title t --body b)"
if [[ "$result" == exit=0* && "$result" != *"--label"* ]]; then
  echo "  PASS: issue create retries without injected labels and succeeds"
  PASS=$((PASS + 1))
else
  echo "  FAIL: issue create retries without injected labels and succeeds"
  echo "        got '$result', want exit=0 with an unlabeled final retry"
  FAIL=$((FAIL + 1))
fi

# ── #4043: empty per-agent token cache must fail LOUD, not go unauthenticated ─
# A pre-created-but-not-yet-minted (0-byte) cache passed the old -f check and
# exported an EMPTY GH_TOKEN, sending every call out unauthenticated. Direct
# invocation (not run_wrapper) because the harness treats this gate's message
# as a harness error elsewhere.
echo "-- empty token cache fails loud (#4043) --"
EMPTY_CACHE="${WORK}/empty-token"
: >"$EMPTY_CACHE"
out="$(
  HIVE_GH_WRAPPER_REAL_GH="$STUB" \
  STUB_LOG="$STUB_LOG" \
  HIVE_AGENT="testagent" \
  HIVE_AGENT_ID="testagent" \
  HIVE_AGENT_MODE="ISSUES_PRS_MERGE" \
  HIVE_AGENT_TOKEN_CACHE="$EMPTY_CACHE" \
  HIVE_CONTRIBUTOR_MODE="false" \
  bash "$WRAPPER" issue view 1 --repo owner/repo 2>&1
)"
rc=$?
if [[ $rc -eq 1 && "$out" == *"per-agent scoped GitHub token not available"* ]]; then
  echo "  PASS: empty token cache blocks with the fail-loud message"
  PASS=$((PASS + 1))
else
  echo "  FAIL: empty token cache blocks with the fail-loud message"
  echo "        got rc=$rc out='$out'"
  FAIL=$((FAIL + 1))
fi

# ── #20222: a hive with no GitHub repository names the forge tools ───────────
# On a Forgejo-only hive no GitHub token is minted, so the token-delivery
# message sent operators to repair something that is not broken. With
# HIVE_NO_GITHUB_FORGE set the call is still denied (rc 1, stub never called),
# with reason=no_github_repo. The text must say only that gh cannot reach the
# repo and name the hive-gh reads that the read relay serves (#20233, #20279),
# never that hive-gh cannot reach Forgejo or that checks cannot be read.
echo "-- no-GitHub hive denies with the forge tools, not a token fault (#20222) --"
# nogh_run <forge> <mode>: a direct gh call with no scoped token on a hive
# whose repos are all on <forge>, as an agent in <mode>.
nogh_run() {
  : >"$STUB_LOG"
  HIVE_GH_WRAPPER_REAL_GH="$STUB" \
  STUB_LOG="$STUB_LOG" \
  HIVE_AGENT="testagent" \
  HIVE_AGENT_ID="testagent" \
  HIVE_AGENT_MODE="$2" \
  HIVE_AGENT_TOKEN_CACHE="$EMPTY_CACHE" \
  HIVE_NO_GITHUB_FORGE="$1" \
  HIVE_CONTRIBUTOR_MODE="false" \
  bash "$WRAPPER" pr view 50 --repo owner/repo 2>&1
}
# nogh_check <label> <rc> <out> <wanted...> -- <unwanted...>: rc must be 1,
# the stub must never be reached, every wanted string present and every
# unwanted one absent. The denial must never blame token delivery.
nogh_check() {
  local label="$1" rc="$2" out="$3" ok=true seen_sep=false s
  shift 3
  for s in "$@" "--" "repair token delivery"; do
    if [[ "$s" == "--" ]]; then seen_sep=true; continue; fi
    if ! $seen_sep; then
      [[ "$out" == *"$s"* ]] || { ok=false; echo "        missing: $s"; }
    else
      [[ "$out" != *"$s"* ]] || { ok=false; echo "        unexpected: $s"; }
    fi
  done
  if [[ $rc -eq 1 && "$ok" == true && ! -s "$STUB_LOG" ]]; then
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"
    echo "        got rc=$rc out='$out'"
    FAIL=$((FAIL + 1))
  fi
}
# A push-capable agent on Forgejo: only gh is said to be unable to reach the
# repo, and the hive-gh reads served by the read relay (#20233, #20279),
# hive-clone and hive-push-branch are named. Never that hive-gh cannot reach
# Forgejo, that checks cannot be read, or that no agent tool exists.
out="$(nogh_run forgejo ISSUES_PRS_MERGE)"; rc=$?
nogh_check "Forgejo-only hive, push-capable mode: names the hive-gh reads, hive-clone and hive-push-branch" "$rc" "$out" \
  "reason=no_github_repo" "gh cannot reach its repos" "do not report a token fault" \
  "hive-gh pr view <N>" "hive-gh issue view <N>" "hive-gh pr checks <N>" "hive-gh run view" \
  "hive-clone --repo" "hive-push-branch" "read relay did not answer" \
  -- "hive-gh cannot" "and hive-gh" "no agent tool" "checks cannot"
# A read-only agent is pointed at the reads but not told to push, which the
# push relay would refuse.
out="$(nogh_run forgejo ADVISORY)"; rc=$?
nogh_check "Forgejo-only hive, read-only mode: names the reads, not hive-push-branch" "$rc" "$out" \
  "reason=no_github_repo" "hive-gh pr view <N>" "hive-clone --repo" \
  -- "hive-push-branch" "no agent tool"
# A NO_GITHUB agent is told it has no forge access, as its kick text says.
out="$(nogh_run forgejo NO_GITHUB)"; rc=$?
nogh_check "Forgejo-only hive, NO_GITHUB mode: told it has no forge access" "$rc" "$out" \
  "reason=no_github_repo" "no forge access" "bead store" \
  -- "hive-gh pr view <N>" "Read one pull request"
# Any other off-GitHub forge (or a mixed one) is denied too, with the generic
# hint and without the Forgejo-only relay tools.
out="$(nogh_run gitlab ISSUES_PRS_MERGE)"; rc=$?
nogh_check "non-Forgejo no-GitHub hive: generic hint" "$rc" "$out" \
  "reason=no_github_repo" "forge: gitlab" "do not report a token fault" "hive's relays" \
  -- "hive-clone" "hive-gh pr view"

# ── #23443: a user session runs the person's own gh login ────────────────────
# A dashboard session holds no hive token by design, and its guidance tells the
# person to file with their own `gh auth login`. The wrapper used to refuse
# that with the token-delivery fault text. With HIVE_SESSION_ID set and no
# scoped token, the call must reach the real gh unchanged with no hive token
# injected; without HIVE_SESSION_ID the fail-loud denial stays.
echo "-- user session passes gh through to the person's own login (#23443) --"
session_run() {
  : >"$STUB_LOG"
  env -u GH_TOKEN -u GH_ENTERPRISE_TOKEN -u GITHUB_TOKEN \
  HIVE_GH_WRAPPER_REAL_GH="$STUB" \
  STUB_LOG="$STUB_LOG" \
  HIVE_SESSION_ID="$1" \
  HIVE_AGENT_TOKEN_CACHE="$EMPTY_CACHE" \
  HIVE_CONTRIBUTOR_MODE="false" \
  bash "$WRAPPER" auth login --hostname github.com 2>&1
}
out="$(session_run sess-1)"; rc=$?
if [[ $rc -eq 0 && "$(cat "$STUB_LOG")" == "auth login --hostname github.com" && "$out" != *"BLOCKED"* ]]; then
  echo "  PASS: session gh auth login reaches the real gh unchanged"
  PASS=$((PASS + 1))
else
  echo "  FAIL: session gh auth login reaches the real gh unchanged"
  echo "        got rc=$rc out='$out' stub='$(cat "$STUB_LOG")'"
  FAIL=$((FAIL + 1))
fi
out="$(session_run "")"; rc=$?
if [[ $rc -eq 1 && "$out" == *"reason=token_cache_unavailable"* && ! -s "$STUB_LOG" ]]; then
  echo "  PASS: without HIVE_SESSION_ID a missing token still fails loud"
  PASS=$((PASS + 1))
else
  echo "  FAIL: without HIVE_SESSION_ID a missing token still fails loud"
  echo "        got rc=$rc out='$out'"
  FAIL=$((FAIL + 1))
fi

# ── #4044: author gate must work for App INSTALLATION tokens ─────────────────
# Staff agents hold ghs_ installation tokens, for which `gh api user` 403s
# unconditionally — the #3982 oracle could NEVER resolve for them, so every
# author-gated list failed closed fleet-wide. The fix: the hive (which mints
# the tokens) publishes the bot login to a trusted file in the agent-token dir
# (dev-owned; no agent UID can write it). These tests drive the wrapper with a
# stub that reproduces the 403, exactly like production installation tokens.
#
# HIVE_GH_WRAPPER_BOT_LOGIN_FILE relocates the trusted file for the harness
# only — the wrapper honors it solely under HIVE_GH_WRAPPER_REAL_GH, where the
# caller already substitutes the gh binary itself and the override grants
# nothing new.
echo "-- author gate resolves staff identity from the trusted file (#4044) --"

# Stub reproducing an App installation token: /user is structurally
# unavailable (HTTP 403 "Resource not accessible by integration").
INSTALL_STUB="${WORK}/gh-stub-installation"
cat >"$INSTALL_STUB" <<'STUBEOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${STUB_LOG}"
if [ "${1:-}" = "api" ] && [ "${2:-}" = "user" ]; then
  echo "gh: Resource not accessible by integration (HTTP 403)" >&2
  exit 1
fi
exit 0
STUBEOF
chmod +x "$INSTALL_STUB"

# Stub reproducing a USER token (contributor path): /user resolves normally.
USER_STUB="${WORK}/gh-stub-usertoken"
cat >"$USER_STUB" <<'STUBEOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${STUB_LOG}"
if [ "${1:-}" = "api" ] && [ "${2:-}" = "user" ]; then
  echo "someuser"
fi
exit 0
STUBEOF
chmod +x "$USER_STUB"

TRUSTED_LOGIN_FILE="${WORK}/gh-bot-login"
printf 'test-app[bot]\n' >"$TRUSTED_LOGIN_FILE"

# run_author_wrapper <stub> <login-file> [extra VAR=val...] -- <args...>
# Reports "exit=<rc> last=<final stub argv> ::: <wrapper output>" so assertions
# can pin both the decision and WHAT was forwarded to gh.
run_author_wrapper() {
  local stub="$1" login_file="$2"; shift 2
  local extra_env=()
  while [ $# -gt 0 ] && [ "$1" != "--" ]; do extra_env+=("$1"); shift; done
  [ "${1:-}" = "--" ] && shift
  : >"$STUB_LOG"
  local out rc
  # ${arr[@]+...} keeps the empty-array case safe under `set -u` on bash 3.x.
  out="$(
    env ${extra_env[@]+"${extra_env[@]}"} \
    HIVE_GH_WRAPPER_REAL_GH="$stub" \
    HIVE_GH_WRAPPER_BOT_LOGIN_FILE="$login_file" \
    STUB_LOG="$STUB_LOG" \
    HIVE_AGENT="testagent" \
    HIVE_AGENT_ID="testagent" \
    HIVE_AGENT_MODE="ISSUES_PRS_MERGE" \
    HIVE_ACMM_LEVEL=5 \
    HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE" \
    HIVE_CONTRIBUTOR_MODE="false" \
    bash "$WRAPPER" "$@" 2>&1
  )"
  rc=$?
  local last
  last="$(tail -n 1 "$STUB_LOG" 2>/dev/null)"
  echo "exit=${rc} last=${last} ::: ${out}"
}

assert_author() {
  local label="$1" result="$2" want="$3"
  if [[ "$result" == $want ]]; then
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"
    echo "        got '$result'"
    echo "        want glob '$want'"
    FAIL=$((FAIL + 1))
  fi
}

# THE regression: an installation-token agent with the trusted file present
# must be able to list its own items — and only its own.
assert_author "installation token + trusted file: self-listing by bot login works" \
  "$(run_author_wrapper "$INSTALL_STUB" "$TRUSTED_LOGIN_FILE" -- issue list --repo owner/repo --author 'test-app[bot]')" \
  "exit=0 last=issue list --repo owner/repo --author test-app\[bot\] ::: *"
assert_author "matching is [bot]-suffix-insensitive (bare slug allowed)" \
  "$(run_author_wrapper "$INSTALL_STUB" "$TRUSTED_LOGIN_FILE" -- pr list --repo owner/repo --author test-app)" \
  "exit=0 last=pr list --repo owner/repo --author test-app ::: *"
# @me has no server-side meaning for an installation token — the wrapper must
# substitute the trusted identity, or there is no working self-listing form.
assert_author "--author @me is rewritten to the trusted bot identity" \
  "$(run_author_wrapper "$INSTALL_STUB" "$TRUSTED_LOGIN_FILE" -- pr list --repo owner/repo --author @me)" \
  "exit=0 last=pr list --repo owner/repo --author test-app\[bot\] ::: *"
assert_author "--author=@me equals-form is rewritten too" \
  "$(run_author_wrapper "$INSTALL_STUB" "$TRUSTED_LOGIN_FILE" -- pr list --repo owner/repo --author=@me)" \
  "exit=0 last=pr list --repo owner/repo --author=test-app\[bot\] ::: *"

# The gate itself must keep gating: a foreign author is still refused.
assert_author "trusted file does not open listing OTHER authors" \
  "$(run_author_wrapper "$INSTALL_STUB" "$TRUSTED_LOGIN_FILE" -- issue list --repo owner/repo --author someone-else)" \
  "exit=1 last= ::: *must match the authenticated GitHub identity*"

# Fail-closed is preserved when no trusted identity exists: the installation
# token cannot resolve /user, so with the file missing there is NO oracle.
assert_author "missing trusted file + installation token: explicit author fails closed" \
  "$(run_author_wrapper "$INSTALL_STUB" "${WORK}/no-such-login-file" -- issue list --repo owner/repo --author 'test-app[bot]')" \
  "exit=1 last=api user --jq .login ::: *requires authenticated GitHub identity*"
: >"${WORK}/empty-login-file"
assert_author "EMPTY trusted file + installation token: fails closed (no empty identity)" \
  "$(run_author_wrapper "$INSTALL_STUB" "${WORK}/empty-login-file" -- issue list --repo owner/repo --author 'test-app[bot]')" \
  "exit=1 last=api user --jq .login ::: *requires authenticated GitHub identity*"
assert_author "missing trusted file + installation token: @me fails closed with the #4044 diagnosis" \
  "$(run_author_wrapper "$INSTALL_STUB" "${WORK}/no-such-login-file" -- pr list --repo owner/repo --author @me)" \
  "exit=1 last=api user --jq .login ::: *cannot work with an App installation token*"

# POSITIVE CONTROL (the #3982 invariant): agent-controlled environment must
# never seed the trusted identity. With no trusted file and a 403ing /user,
# these env vars are the ONLY place the claimed identity appears — if any of
# them were consulted, this listing would succeed.
assert_author "env vars cannot seed the identity (#3982 invariant holds)" \
  "$(run_author_wrapper "$INSTALL_STUB" "${WORK}/no-such-login-file" \
      HIVE_AUTH_LOGIN_CACHED="test-app[bot]" HIVE_BOT_LOGIN="test-app[bot]" GITHUB_USER="test-app[bot]" \
      -- issue list --repo owner/repo --author 'test-app[bot]')" \
  "exit=1 last=api user --jq .login ::: *requires authenticated GitHub identity*"

# USER-token path unchanged: with no trusted file, `gh api user` remains the
# oracle — resolves, matches, mismatches refuse. (Contributor mode itself is an
# image marker the harness cannot plant; the oracle chain is what's under test.)
assert_author "user token without trusted file still resolves via gh api user" \
  "$(run_author_wrapper "$USER_STUB" "${WORK}/no-such-login-file" -- issue list --repo owner/repo --author someuser)" \
  "exit=0 last=issue list --repo owner/repo --author someuser ::: *"
assert_author "user token without trusted file still refuses a foreign author" \
  "$(run_author_wrapper "$USER_STUB" "${WORK}/no-such-login-file" -- issue list --repo owner/repo --author someone-else)" \
  "exit=1 last=api user --jq .login ::: *must match the authenticated GitHub identity*"

# ── #6908: `search prs|issues` is on the identity-checked path too ───────────
#
# The check used to gate on action=list, so `gh search prs --author X` reached
# the API with no validation at all. That is not a theoretical hole: the
# contributor relay's PR review cycle moved from `gh pr list --author @me` to
# `gh search prs --author @me` and thereby left this code path without the
# change being visible at the call site.
#
# A foreign author must be refused for search exactly as it is for list.
assert_author "#6908 search prs refuses a foreign author" \
  "$(run_author_wrapper "$USER_STUB" "${WORK}/no-such-login-file" -- search prs --author someone-else --state open)" \
  "exit=1 last=api user --jq .login ::: *must match the authenticated GitHub identity*"

assert_author "#6908 search issues refuses a foreign author" \
  "$(run_author_wrapper "$USER_STUB" "${WORK}/no-such-login-file" -- search issues --author someone-else)" \
  "exit=1 last=api user --jq .login ::: *must match the authenticated GitHub identity*"

# The matching author is still allowed, so the fix is a validation and not a ban.
assert_author "#6908 search prs allows the authenticated login" \
  "$(run_author_wrapper "$USER_STUB" "${WORK}/no-such-login-file" -- search prs --author someuser --state open)" \
  "exit=0 last=search prs --author someuser --state open*"

# An AUTHORLESS search names no identity to validate. Widening the --author
# check must not quietly turn into an enumeration ban riding in on an identity
# fix, so this stays allowed for a non-contributor agent.
assert_author "#6908 an authorless search is still allowed" \
  "$(run_author_wrapper "$USER_STUB" "${WORK}/no-such-login-file" -- search prs --state open)" \
  "exit=0 last=search prs --state open*"

# ── #27622: only the login on file owns an App draft ─────────────────────────
#
# Anyone who can edit the body can write a `-- hive:` mark, so it proves
# nothing: `gh pr ready` needs the author to be the login on file, and with no
# login on file an App draft is refused as unverified.
echo "-- pr ready compares an App draft with the login on file (#27622) --"
READY_STUB="${WORK}/gh-stub-ready"
cat >"$READY_STUB" <<'STUBEOF'
#!/usr/bin/env bash
printf '%s\n' "$1 $2" >> "${STUB_LOG}"
case "$1 $2" in
  "api user") [ -n "${READY_SELF:-}" ] || exit 1; echo "$READY_SELF" ;;
  "pr view")
    while [ $# -gt 0 ] && [ "$1" != "--jq" ]; do shift; done
    jq -nr --arg login "$READY_AUTHOR" '{number: 9, url: "https://github.com/owner/repo/pull/9",
      state: "OPEN", isDraft: true, author: {login: $login, is_bot: ($login | startswith("app/"))},
      labels: [], body: "x\n-- hive: backend=claude", comments: [], reviews: []} | '"$2" ;;
esac
STUBEOF
chmod +x "$READY_STUB"
assert_author "pr ready goes through for the App login on file" \
  "$(run_author_wrapper "$READY_STUB" "$TRUSTED_LOGIN_FILE" READY_AUTHOR=app/test-app -- pr ready 9 --repo owner/repo)" \
  "exit=0 last=pr ready ::: *"
assert_author "pr ready refuses another App's draft, hive mark or not" \
  "$(run_author_wrapper "$READY_STUB" "$TRUSTED_LOGIN_FILE" READY_AUTHOR=app/other-app -- pr ready 9 --repo owner/repo)" \
  "exit=1 last=pr view ::: *reason=pr_ready_not_owned*"
assert_author "pr ready refuses a marked App draft where the login file is missing" \
  "$(run_author_wrapper "$READY_STUB" "${WORK}/no-such-login-file" READY_AUTHOR=app/test-app -- pr ready 9 --repo owner/repo)" \
  "exit=1 *reason=pr_ready_unverified*"
EMPTY_LOGIN_FILE="${WORK}/gh-bot-login-empty"
printf '\n' >"$EMPTY_LOGIN_FILE"
assert_author "pr ready refuses a marked App draft where the login file is empty" \
  "$(run_author_wrapper "$READY_STUB" "$EMPTY_LOGIN_FILE" READY_AUTHOR=app/test-app -- pr ready 9 --repo owner/repo)" \
  "exit=1 *reason=pr_ready_unverified*"
# With a user token the login resolves, but it is not the hive App's.
assert_author "pr ready refuses an App draft as unverified when only a user login is known" \
  "$(run_author_wrapper "$READY_STUB" "${WORK}/no-such-login-file" READY_AUTHOR=app/test-app READY_SELF=someuser -- pr ready 9 --repo owner/repo)" \
  "exit=1 *reason=pr_ready_unverified*"
assert_author "pr ready goes through for a user login's own draft with no login on file" \
  "$(run_author_wrapper "$READY_STUB" "${WORK}/no-such-login-file" READY_AUTHOR=someuser READY_SELF=someuser -- pr ready 9 --repo owner/repo)" \
  "exit=0 last=pr ready ::: *"

# ── #12545: routing/provenance labels only on the hive's OWN PRs ─────────────
#
# `agent/<lane>` routes work (prOwningLane, classifier); the `hive/<id>`
# provenance label it used to ride with is retired (#12539), so the injected
# label set is agent/<lane> alone. The pr edit fall-through, pr merge and pr comment arms stamped
# both onto any PR the agent touched: a review-fix kick (review.fix_human_prs)
# ran `gh pr edit 12495 --body …` on a contributor's PR and the scanner
# "owned" it. The wrapper must look the PR's author up and compare it with
# the identity it authenticates as; mismatch or unknown → no labels, edit
# still goes through untouched.
echo "-- PR provenance labels require hive authorship (#12545) --"
OWNER_STUB="${WORK}/gh-stub-prowner"
cat >"$OWNER_STUB" <<'STUBEOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${STUB_LOG}"
if [ "${1:-}" = "api" ] && [ "${2:-}" = "user" ]; then
  echo "gh: Resource not accessible by integration (HTTP 403)" >&2
  exit 1
fi
if [ "${1:-}" = "pr" ] && [ "${2:-}" = "view" ]; then
  case "${3:-}" in
    5)   echo "test-app[bot]" ;;
    777) echo "mendezr" ;;
    *)   echo "gh: Could not resolve to a PullRequest" >&2; exit 1 ;;
  esac
fi
exit 0
STUBEOF
chmod +x "$OWNER_STUB"

# run_owner_wrapper <login-file> -- <args...>  → "exit=<rc> ::: <stub log>"
run_owner_wrapper() {
  local login_file="$1"; shift
  [ "${1:-}" = "--" ] && shift
  : >"$STUB_LOG"
  rm -f "${WORK}"/.hive-labels-ensured-*
  local out rc
  out="$(
    HIVE_GH_WRAPPER_REAL_GH="$OWNER_STUB" \
    HIVE_GH_WRAPPER_BOT_LOGIN_FILE="$login_file" \
    STUB_LOG="$STUB_LOG" \
    HIVE_AGENT="testagent" \
    HIVE_AGENT_ID="testagent" \
    HIVE_ID="hive-test" \
    HIVE_AGENT_MODE="ISSUES_PRS_MERGE" \
    HIVE_ACMM_LEVEL=5 \
    HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE" \
    HIVE_CONTRIBUTOR_MODE="false" \
    bash "$WRAPPER" "$@" 2>&1
  )"
  rc=$?
  rm -f "${WORK}"/.hive-labels-ensured-*
  echo "exit=${rc} ::: $(tr '\n' '|' <"$STUB_LOG")"
}

# Self-authored PR: labels still injected (the existing behaviour is kept).
result="$(run_owner_wrapper "$TRUSTED_LOGIN_FILE" -- pr edit 5 --repo owner/repo --body b)"
if [[ "$result" == exit=0* && "$result" == *"pr edit 5 --repo owner/repo --body b --add-label agent/testagent|"* ]]; then
  echo "  PASS: pr edit on a self-authored PR still injects the agent/ label"
  PASS=$((PASS + 1))
else
  echo "  FAIL: pr edit on a self-authored PR still injects the agent/ label"
  echo "        got '$result'"
  FAIL=$((FAIL + 1))
fi

# THE regression: contributor-authored PR, body edit goes through, no labels,
# and no `gh label create` either (nothing to ensure for).
result="$(run_owner_wrapper "$TRUSTED_LOGIN_FILE" -- pr edit 777 --repo owner/repo --body b)"
if [[ "$result" == exit=0* && "$result" == *"|pr edit 777 --repo owner/repo --body b|"* && "$result" != *"add-label"* && "$result" != *"label create"* ]]; then
  echo "  PASS: pr edit on a contributor PR passes through with NO routing labels"
  PASS=$((PASS + 1))
else
  echo "  FAIL: pr edit on a contributor PR passes through with NO routing labels"
  echo "        got '$result'"
  FAIL=$((FAIL + 1))
fi

# The ownership cache lives in world-writable /tmp, so a planted "yes" must
# not short-circuit the author lookup: only a cached "no" is honoured, and a
# positive verdict is re-verified against the API every time. Seed the file
# for the contributor PR and prove the lookup still runs and still says no.
OWNER_CACHE_777="${WORK}/.hive-labels-ensured-owner-owner_repo-777"
run_owner_wrapper_seeded() {
  local login_file="$1"; shift
  [ "${1:-}" = "--" ] && shift
  : >"$STUB_LOG"
  rm -f "${WORK}"/.hive-labels-ensured-*
  printf 'yes\n' >"$OWNER_CACHE_777"
  local out rc
  out="$(
    HIVE_GH_WRAPPER_REAL_GH="$OWNER_STUB" \
    HIVE_GH_WRAPPER_BOT_LOGIN_FILE="$login_file" \
    STUB_LOG="$STUB_LOG" \
    HIVE_AGENT="testagent" \
    HIVE_AGENT_ID="testagent" \
    HIVE_ID="hive-test" \
    HIVE_AGENT_MODE="ISSUES_PRS_MERGE" \
    HIVE_ACMM_LEVEL=5 \
    HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE" \
    HIVE_CONTRIBUTOR_MODE="false" \
    bash "$WRAPPER" "$@" 2>&1
  )"
  rc=$?
  local cached="(absent)"
  [ -f "$OWNER_CACHE_777" ] && cached="$(tr -d '[:space:]' <"$OWNER_CACHE_777")"
  rm -f "${WORK}"/.hive-labels-ensured-*
  echo "exit=${rc} cache=${cached} ::: $(tr '\n' '|' <"$STUB_LOG")"
}
result="$(run_owner_wrapper_seeded "$TRUSTED_LOGIN_FILE" -- pr edit 777 --repo owner/repo --body b)"
if [[ "$result" == "exit=0 cache=no :::"* && "$result" == *"::: pr view 777 --repo owner/repo --json author"* && "$result" == *"|pr edit 777 --repo owner/repo --body b|"* && "$result" != *"add-label"* ]]; then
  echo "  PASS: a planted 'yes' in the owner cache is ignored; author is re-checked and no labels are stamped"
  PASS=$((PASS + 1))
else
  echo "  FAIL: a planted 'yes' in the owner cache is ignored; author is re-checked and no labels are stamped"
  echo "        got '$result'"
  FAIL=$((FAIL + 1))
fi

# Unknown author (view failed) → fail closed: edit proceeds, no labels.
result="$(run_owner_wrapper "$TRUSTED_LOGIN_FILE" -- pr edit 999 --repo owner/repo --title t)"
if [[ "$result" == exit=0* && "$result" == *"|pr edit 999 --repo owner/repo --title t|"* && "$result" != *"add-label"* ]]; then
  echo "  PASS: pr edit with unresolvable author fails closed (no labels, edit kept)"
  PASS=$((PASS + 1))
else
  echo "  FAIL: pr edit with unresolvable author fails closed (no labels, edit kept)"
  echo "        got '$result'"
  FAIL=$((FAIL + 1))
fi

# Unknown SELF identity (no trusted file, installation token) → fail closed too.
result="$(run_owner_wrapper "${WORK}/no-such-login-file" -- pr edit 5 --repo owner/repo --body b)"
if [[ "$result" == exit=0* && "$result" != *"add-label"* ]]; then
  echo "  PASS: pr edit with unresolvable self identity injects no labels"
  PASS=$((PASS + 1))
else
  echo "  FAIL: pr edit with unresolvable self identity injects no labels"
  echo "        got '$result'"
  FAIL=$((FAIL + 1))
fi

# pr merge post-label follows the same rule. Both PRs are merge-eligible so
# the merge gate lets us reach the arm under test.
cat >"${WORK}/merge-eligible.json" <<'EOF2'
{"merge_eligible":[{"number":5,"repo":"owner/repo"},{"number":777,"repo":"owner/repo"}]}
EOF2
result="$(run_owner_wrapper "$TRUSTED_LOGIN_FILE" -- pr merge 777 --repo owner/repo --squash)"
if [[ "$result" == *"pr merge 777 --repo owner/repo --squash|"* && "$result" != *"add-label"* ]]; then
  echo "  PASS: pr merge on a contributor PR does not stamp routing labels"
  PASS=$((PASS + 1))
else
  echo "  FAIL: pr merge on a contributor PR does not stamp routing labels"
  echo "        got '$result'"
  FAIL=$((FAIL + 1))
fi
result="$(run_owner_wrapper "$TRUSTED_LOGIN_FILE" -- pr merge 5 --repo owner/repo --squash)"
if [[ "$result" == *"pr edit 5 --repo owner/repo --add-label agent/testagent|"* ]]; then
  echo "  PASS: pr merge on a self-authored PR still stamps routing labels"
  PASS=$((PASS + 1))
else
  echo "  FAIL: pr merge on a self-authored PR still stamps routing labels"
  echo "        got '$result'"
  FAIL=$((FAIL + 1))
fi

rm -f "${WORK}/merge-eligible.json"

# Issues are unaffected: the lane routing label on an issue is intended.
result="$(run_owner_wrapper "$TRUSTED_LOGIN_FILE" -- issue edit 42 --repo owner/repo --title t)"
if [[ "$result" == exit=0* && "$result" == *"issue edit 42 --repo owner/repo --title t --add-label agent/testagent|"* ]]; then
  echo "  PASS: issue edit still injects the lane routing label"
  PASS=$((PASS + 1))
else
  echo "  FAIL: issue edit still injects the lane routing label"
  echo "        got '$result'"
  FAIL=$((FAIL + 1))
fi

echo
echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ] || exit 1
