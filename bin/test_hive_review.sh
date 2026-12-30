#!/usr/bin/env bash
# Tests for bin/hive-review.sh — the agent PR-review chokepoint.
#
# Validates CLI argument parsing, required-field validation, event mapping,
# body requirements, and JSON request file structure.
#
# Run: bash bin/test_hive_review.sh
set -euo pipefail

PASS=0
FAIL=0

SCRIPT="$(cd "$(dirname "$0")" && pwd)/hive-review.sh"

check() {
  local label="$1" want="$2" got="$3"
  if [ "$want" = "$got" ]; then
    echo "  PASS: $label"; PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"; echo "        want: '$want'"; echo "        got:  '$got'"; FAIL=$((FAIL + 1))
  fi
}

check_exit() {
  local label="$1" want_exit="$2"; shift 2
  local actual_exit=0
  "$@" >/dev/null 2>&1 || actual_exit=$?
  if [ "$want_exit" -eq "$actual_exit" ]; then
    echo "  PASS: $label"; PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"; echo "        want exit: $want_exit"; echo "        got exit:  $actual_exit"; FAIL=$((FAIL + 1))
  fi
}

echo "=== hive-review.sh tests ==="

TMPDIR_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMPDIR_ROOT"' EXIT
REQ_DIR="$TMPDIR_ROOT/review-requests"

MODIFIED_SCRIPT="$TMPDIR_ROOT/hive-review-test.sh"
sed -e "s|REQ_DIR=.*|REQ_DIR=\"$REQ_DIR\"|" \
    -e 's|UID_MAP=.*|UID_MAP="/nonexistent/uid-map.json"|' \
    "$SCRIPT" > "$MODIFIED_SCRIPT"
chmod +x "$MODIFIED_SCRIPT"

run_script() { local agent="$1"; shift; env HIVE_AGENT="$agent" bash "$MODIFIED_SCRIPT" "$@" 2>/dev/null; }
find_req() {
  local agent="$1"; local files=("$REQ_DIR"/${agent}-*.json)
  [ -f "${files[0]}" ] && echo "${files[0]}"
}
field() { python3 -c "import json,sys; d=json.load(open(sys.argv[1])); print(d.get(sys.argv[2],''))" "$1" "$2"; }

# --- Required argument validation ---
echo ""
echo "--- Required argument validation ---"
mkdir -p "$REQ_DIR"
check_exit "missing event exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 5
check_exit "missing number exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo --approve
check_exit "missing repo exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" 5 --approve
check_exit "request-changes without body exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 5 --request-changes
check_exit "comment without body exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 5 --comment
check_exit "resolve-thread without thread id exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 5 --resolve-thread ""
check_exit "thread with approve exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 5 --approve --thread PRRT_x
check_exit "thread comment without body exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 5 --comment --thread PRRT_x

# --- review-bot threads (#7360): in-thread reply + resolve ---
echo ""
echo "--- review-bot threads ---"
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
run_script "tbot" --repo "org/repo" 21 --comment --thread PRRT_kwDOAbc --body "fixed the nil check"
REQ_FILE="$(find_req tbot)"
if [ -n "$REQ_FILE" ]; then
  check "thread reply event" "comment" "$(field "$REQ_FILE" event)"
  check "thread reply thread_id" "PRRT_kwDOAbc" "$(field "$REQ_FILE" thread_id)"
  check "thread reply body" "fixed the nil check" "$(field "$REQ_FILE" body)"
else
  echo "  FAIL: thread reply request not created"; FAIL=$((FAIL + 3))
fi
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
run_script "rbot" --repo "org/repo" 21 --resolve-thread PRRT_kwDOAbc
REQ_FILE="$(find_req rbot)"
if [ -n "$REQ_FILE" ]; then
  check "resolve event" "resolve_thread" "$(field "$REQ_FILE" event)"
  check "resolve thread_id" "PRRT_kwDOAbc" "$(field "$REQ_FILE" thread_id)"
  check "resolve needs no body" "" "$(field "$REQ_FILE" body)"
else
  echo "  FAIL: resolve_thread request not created"; FAIL=$((FAIL + 3))
fi
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
run_script "plainbot" --repo "org/repo" 21 --comment --body "nit"
REQ_FILE="$(find_req plainbot)"
if [ -n "$REQ_FILE" ]; then
  check "plain comment carries no thread_id" "" "$(field "$REQ_FILE" thread_id)"
else
  echo "  FAIL: plain comment request not created"; FAIL=$((FAIL + 1))
fi

# --- approve (no body needed) ---
echo ""
echo "--- approve ---"
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
APPROVE_OUTPUT="$(run_script "revbot" --repo "org/repo" 12 --approve)"
printf '%s\n' "$APPROVE_OUTPUT"
REQ_FILE="$(find_req revbot)"
if [ -n "$REQ_FILE" ]; then
  check "approve repo" "org/repo" "$(field "$REQ_FILE" repo)"
  check "approve number" "12" "$(field "$REQ_FILE" number)"
  check "approve event" "approve" "$(field "$REQ_FILE" event)"
  check "approve agent" "revbot" "$(field "$REQ_FILE" agent)"
  if printf '%s\n' "$APPROVE_OUTPUT" | grep -Fq "result appears at ${REQ_FILE%.json}.result.json"; then
    echo "  PASS: result path advertised"; PASS=$((PASS + 1))
  else
    echo "  FAIL: result path not advertised"; FAIL=$((FAIL + 1))
  fi
else
  echo "  FAIL: approve request not created"; FAIL=$((FAIL + 5))
fi

# --- request_changes with body ---
echo ""
echo "--- request_changes ---"
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
run_script "rcbot" --repo "org/repo" 13 --request-changes --body "please fix the null deref"
REQ_FILE="$(find_req rcbot)"
if [ -n "$REQ_FILE" ]; then
  check "request_changes event" "request_changes" "$(field "$REQ_FILE" event)"
  check "request_changes body" "please fix the null deref" "$(field "$REQ_FILE" body)"
else
  echo "  FAIL: request_changes request not created"; FAIL=$((FAIL + 2))
fi

# --- comment maps + URL positional ---
echo ""
echo "--- comment + URL positional ---"
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
run_script "cbot" --repo "org/repo" "https://github.com/org/repo/pull/44" --comment --body "nit"
REQ_FILE="$(find_req cbot)"
if [ -n "$REQ_FILE" ]; then
  check "comment event" "comment" "$(field "$REQ_FILE" event)"
  check "number parsed from PR URL" "44" "$(field "$REQ_FILE" number)"
else
  echo "  FAIL: comment request not created"; FAIL=$((FAIL + 2))
fi

# --- atomic write leaves no .tmp ---
echo ""
echo "--- atomic write ---"
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
run_script "atombot" --repo "org/repo" 9 --approve
TMP_FILES=("$REQ_DIR"/*.tmp)
if [ -e "${TMP_FILES[0]}" ]; then
  echo "  FAIL: .tmp file remains after successful write"; FAIL=$((FAIL + 1))
else
  echo "  PASS: no .tmp file remains (atomic replace)"; PASS=$((PASS + 1))
fi

# --- sandbox spool (#14986): HIVE_REVIEW_REQUEST_DIR redirects the request ---
# Runs the UNMODIFIED script: the override is the script's own behavior.
echo ""
echo "--- sandbox spool via HIVE_REVIEW_REQUEST_DIR ---"
SPOOL_DIR="$TMPDIR_ROOT/workspace/.hive/review-requests"
env HIVE_AGENT="spoolbot" HIVE_REVIEW_REQUEST_DIR="$SPOOL_DIR" bash "$SCRIPT" --repo "org/repo" 12 --comment --body "ran on the card" >/dev/null 2>&1 || true
SPOOL_FILES=("$SPOOL_DIR"/spoolbot-*.json)
if [ -f "${SPOOL_FILES[0]}" ]; then
  check "spooled request is a comment" "comment" "$(field "${SPOOL_FILES[0]}" event)"
  check "spooled request names the PR" "12" "$(field "${SPOOL_FILES[0]}" number)"
else
  echo "  FAIL: request not written to HIVE_REVIEW_REQUEST_DIR"; FAIL=$((FAIL + 2))
fi

# --- sandbox spool key: the request is MACed with HIVE_REVIEW_SPOOL_KEY ---
echo ""
echo "--- sandbox spool signed with HIVE_REVIEW_SPOOL_KEY ---"
SIGNED_DIR="$TMPDIR_ROOT/signed/.hive/review-requests"
SPOOL_KEY="0123456789abcdef0123456789abcdef"
env HIVE_AGENT="spoolbot" HIVE_REVIEW_REQUEST_DIR="$SIGNED_DIR" HIVE_REVIEW_SPOOL_KEY="$SPOOL_KEY" bash "$SCRIPT" --repo "org/repo" 12 --comment --body "signed" >/dev/null 2>&1 || true
SIGNED_FILES=("$SIGNED_DIR"/spoolbot-*.json)
if [ -f "${SIGNED_FILES[0]}" ]; then
  # The relay recomputes HMAC-SHA256(key, request) over the exact request text.
  check "envelope MAC verifies under the run key" "ok" "$(python3 -c '
import hashlib, hmac, json, sys
env = json.load(open(sys.argv[1]))
want = hmac.new(sys.argv[2].encode(), env["request"].encode(), hashlib.sha256).hexdigest()
print("ok" if hmac.compare_digest(env["mac"], want) else "bad")' "${SIGNED_FILES[0]}" "$SPOOL_KEY")"
  check "signed request is a comment" "comment" "$(python3 -c 'import json,sys; print(json.loads(json.load(open(sys.argv[1]))["request"])["event"])' "${SIGNED_FILES[0]}")"
  if grep -q "$SPOOL_KEY" "${SIGNED_FILES[0]}"; then
    echo "  FAIL: the spool key itself was written into the spool"; FAIL=$((FAIL + 1))
  else
    echo "  PASS: the spool key is not in the spool file"; PASS=$((PASS + 1))
  fi
else
  echo "  FAIL: signed request not written to HIVE_REVIEW_REQUEST_DIR"; FAIL=$((FAIL + 3))
fi

# --- inline comments (hivecommons/hive#18531) ---
echo ""
echo "--- --comments-file carries line-anchored findings ---"
CDIR="$TMPDIR_ROOT/comments"; mkdir -p "$CDIR"
printf '%s' '[{"path":"a.go","line":3,"body":"x"},{"path":"b.go","line":9,"start_line":7,"side":"left","body":"y"}]' > "$CDIR/ok.json"
run_script inliner 31 --repo org/repo --comment --body "summary" --comments-file "$CDIR/ok.json" >/dev/null || true
INLINE_REQ="$(find_req inliner || true)"
if [ -n "$INLINE_REQ" ]; then
  check "two comments relayed" "2" "$(python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1]))["comments"]))' "$INLINE_REQ")"
  check "side defaults to RIGHT" "RIGHT" "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["comments"][0]["side"])' "$INLINE_REQ")"
  check "side is upper-cased and range kept" "LEFT 7" "$(python3 -c 'import json,sys; c=json.load(open(sys.argv[1]))["comments"][1]; print(c["side"], c["start_line"])' "$INLINE_REQ")"
else
  echo "  FAIL: inline request not written"; FAIL=$((FAIL + 3))
fi
printf '%s' '{"path":"a.go"}' > "$CDIR/notarray.json"
printf '%s' '[{"path":"/abs","line":1,"body":"x"}]' > "$CDIR/abs.json"
printf '%s' '[{"path":"a","line":0,"body":"x"}]' > "$CDIR/line.json"
printf '%s' '[{"path":"a","line":2,"body":" "}]' > "$CDIR/body.json"
printf '%s' '[{"path":"a","line":2,"side":"up","body":"x"}]' > "$CDIR/side.json"
printf '%s' '[{"path":"a","line":2,"start_line":2,"body":"x"}]' > "$CDIR/range.json"
printf '%s' 'not json' > "$CDIR/bad.json"
for f in notarray abs line body side range bad; do
  check_exit "comments file '$f' is refused" 2 \
    env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 31 --comment --body s --comments-file "$CDIR/$f.json"
done
check_exit "missing comments file exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 31 --comment --body s --comments-file "$CDIR/nope.json"
check_exit "comments with --record-verdict exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 31 --record-verdict --verdict-file "$CDIR/ok.json" --comments-file "$CDIR/ok.json"
check_exit "comments with --thread exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 31 --comment --body s --thread PRRT_x --comments-file "$CDIR/ok.json"

# --- record_verdict says queued, not recorded (hivecommons/hive#20290) ---
echo ""
echo "--- --record-verdict reports the request as queued ---"
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
printf '%s' '{"lane":"review-swarm","kind":"review","perspective":"correctness","verdict":"approve","repo":"org/repo","number":41,"summary":"ok","findings":[],"prs_opened":[],"beads_filed":[]}' > "$CDIR/verdict.json"
VERDICT_OUTPUT="$(run_script "verdictbot" --repo "org/repo" 41 --record-verdict --verdict-file "$CDIR/verdict.json" || true)"
if printf '%s\n' "$VERDICT_OUTPUT" | grep -Fq "hive-review: queued verdict for org/repo#41 for the relay (not recorded until the result file says accepted; no comment posted)"; then
  echo "  PASS: record_verdict says queued for the relay"; PASS=$((PASS + 1))
else
  echo "  FAIL: record_verdict does not say queued for the relay"; echo "        got: '$VERDICT_OUTPUT'"; FAIL=$((FAIL + 1))
fi
if printf '%s\n' "$VERDICT_OUTPUT" | grep -Fq "recorded verdict for"; then
  echo "  FAIL: record_verdict still claims the verdict was recorded"; FAIL=$((FAIL + 1))
else
  echo "  PASS: record_verdict does not claim the verdict was recorded"; PASS=$((PASS + 1))
fi

# --- recommendation (hivecommons/hive#28818) ---
echo ""
echo "--- --recommendation-file carries the adjudicator's answer ---"
rm -rf "$REQ_DIR"; mkdir -p "$REQ_DIR"
printf '%s' '{"type":"issue","recommendation":"needs-owner","reason":"I cannot tell.","checked":["the issue"],"revision":"digest-1"}' > "$CDIR/rec.json"
run_script adjbot 51 --repo org/repo --recommendation-file "$CDIR/rec.json" >/dev/null || true
REC_REQ="$(find_req adjbot || true)"
if [ -n "$REC_REQ" ]; then
  check "event is recommendation" "recommendation" "$(field "$REC_REQ" event)"
  check "payload recommendation kept" "needs-owner" "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["recommendation"]["recommendation"])' "$REC_REQ")"
  check "payload revision kept" "digest-1" "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["recommendation"]["revision"])' "$REC_REQ")"
  check "no body on a recommendation" "" "$(field "$REC_REQ" body)"
else
  echo "  FAIL: recommendation request not written"; FAIL=$((FAIL + 3))
fi
printf '%s' '{"type":"issue","recommendation":"send-back","reason":"x","revision":"d"}' > "$CDIR/rec-nonote.json"
printf '%s' '{"type":"issue","reason":"x","revision":"d"}' > "$CDIR/rec-noreco.json"
printf '%s' '{"type":"issue","recommendation":"approve","reason":"x"}' > "$CDIR/rec-norev.json"
printf '%s' 'not json' > "$CDIR/rec-bad.json"
for f in rec-nonote rec-noreco rec-norev rec-bad; do
  check_exit "recommendation file '$f' is refused" 2 \
    env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 51 --recommendation-file "$CDIR/$f.json"
done
check_exit "recommendation missing file exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 51 --recommendation-file "$CDIR/nope.json"
check_exit "recommendation with --body exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 51 --recommendation-file "$CDIR/rec.json" --body "hi"
check_exit "recommendation with --verdict-file exits 2" 2 \
  env HIVE_AGENT=x bash "$MODIFIED_SCRIPT" --repo org/repo 51 --recommendation-file "$CDIR/rec.json" --verdict-file "$CDIR/verdict.json"

echo ""
echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
