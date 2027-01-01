#!/bin/bash
# reviewer-farm.test.sh — tests for the local reviewer farm and its trust gate.
#
# Most cases use local JSON files for the gate and queue so they run without a
# hive. One case starts a stub HTTP server and exercises the real auth_curl
# path, including loading the token from a file, so a worker that never loads
# its token cannot pass.
set -euo pipefail

TEST_DIR="$(cd "$(dirname "$0")" && pwd)"
FARM="$TEST_DIR/reviewer-farm.sh"
CLAIM="$TEST_DIR/reviewer-claim.sh"

tmp="$(mktemp -d)"
cleanup() {
  if [[ -n "${stub_pid:-}" ]]; then
    kill "$stub_pid" 2>/dev/null || true
  fi
  if [[ -n "${scanner_stub_pid:-}" ]]; then
    kill "$scanner_stub_pid" 2>/dev/null || true
  fi
  if [[ -n "${oldscanner_stub_pid:-}" ]]; then
    kill "$oldscanner_stub_pid" 2>/dev/null || true
  fi
  if [[ -n "${src_stub_pid:-}" ]]; then
    kill "$src_stub_pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT
export HIVE_REVIEWER_FARM_CONFIG=/dev/null
export HIVE_REVIEWER_FARM_STATE="$tmp/state"
export HIVE_REVIEWER_FARM_POLL_SEC=1
export HIVE_REVIEWER_FARM_CLAIM_TTL=1800
export HIVE_REVIEWER_TOKEN=test-token
# The reviewer cases below rely on the role default. Pin it: this suite is
# often run from a farm pod whose environment exports
# HIVE_REVIEWER_FARM_ROLE=scanner, which would silently turn every reviewer
# case into a scanner case. The scanner cases set the role per case.
unset HIVE_REVIEWER_FARM_ROLE
# The file-seam cases below never talk to a hive for gate or queue, but the
# presence heartbeat still posts to HIVE_URL. Port 1 refuses instantly, so a
# beat fails fast (and logged-once) instead of hanging on a slow timeout; the
# real-HTTP cases override this with a stub server.
export HIVE_URL="${HIVE_URL:-http://127.0.0.1:1}"
# The file-seam cases have no hub to claim through, so they run in the
# explicit single-machine mode, where an unconfirmed hub claim falls back to
# the local ledger. The DEFAULT (fail closed: no confirmed hub claim, no turn)
# is exercised by section 12, which unsets this.
export HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1
# What a read-only token may do is asked of GitHub. No case here does that over
# the network: port 1 refuses, which reads as "GitHub did not say". So the
# read-only tokens below look like fine-grained ones.
export HIVE_REVIEW_TURN_SCOPE_API="http://127.0.0.1:1"
unset HIVE_REVIEW_TURN_TOKEN_FILE
# No start jitter unless a case asks for it: every worker here starts alone.
export HIVE_REVIEWER_FARM_START_JITTER_SEC=0
# The cases below pin WHICH row a worker takes, so they walk the lane exactly
# as it is listed. The DEFAULT (each worker walks a priority tier in its own
# order, so a fleet does not all ask for the first row) is exercised by
# section 12g onward, which turns this back on.
export HIVE_LANE_CLAIM_SPREAD=0

pass=0
fail=0
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s\n' "$1"; }

# ── 1. claim is atomic: exactly one of N concurrent claims wins ─────────────
mkdir -p "$tmp/claims-race"
: >"$tmp/claims-race/wins"
for i in $(seq 1 10); do
  ( "$CLAIM" claim "acme/widget" 7 "worker-$i" >/dev/null 2>&1 && echo win >>"$tmp/claims-race/wins" ) &
done
wait
wins="$(wc -l <"$tmp/claims-race/wins" | tr -d ' ')"
if [[ "$wins" == "1" ]]; then ok "exactly one concurrent claim wins"; else bad "concurrent claims: got $wins winners, want 1"; fi
rm -rf "$tmp/state/claims"
mkdir -p "$tmp/state/claims"

# ── 1b. claim stays exclusive when mkdir reports success on an existing dir ─
# uutils coreutils (Ubuntu 26.04) mkdir can exit 0 for a directory that already
# exists (#25251). A shim that always behaves that way makes the race
# deterministic: the second claim must still lose.
real_mkdir="$(command -v mkdir)"
mkdir -p "$tmp/lax-mkdir"
cat >"$tmp/lax-mkdir/mkdir" <<SHIM
#!/bin/bash
args=()
for a in "\$@"; do [[ "\$a" == -p ]] || args+=("\$a"); done
exec "$real_mkdir" -p "\${args[@]}"
SHIM
chmod +x "$tmp/lax-mkdir/mkdir"
if PATH="$tmp/lax-mkdir:$PATH" "$CLAIM" claim "acme/widget" 8 worker-a >/dev/null 2>&1 \
  && ! PATH="$tmp/lax-mkdir:$PATH" "$CLAIM" claim "acme/widget" 8 worker-b >/dev/null 2>&1 \
  && [[ "$(sed -n '1p' "$tmp/state/claims/acme_widget_8/claim")" == worker-a ]]; then
  ok "claim stays exclusive when mkdir succeeds on an existing directory"
else
  bad "second claim won under a non-exclusive mkdir"
fi
rm -rf "$tmp/state/claims"
mkdir -p "$tmp/state/claims"

# ── 2. prune cannot delete a live claim in the mkdir/write window ──────────
live_dir="$tmp/state/claims/acme_widget_11"
mkdir -p "$live_dir" # deliberately no claim file yet
if "$CLAIM" prune 1800 && [[ -d "$live_dir" ]]; then
  ok "prune keeps a fresh claim directory with no claim file yet"
else
  bad "prune deleted a fresh claim directory"
fi
stale_dir="$tmp/state/claims/acme_widget_12"
mkdir -p "$stale_dir"
touch -t 202001010000 "$stale_dir"
if "$CLAIM" prune 60 && [[ ! -d "$stale_dir" ]]; then
  ok "prune removes a stale claim"
else
  bad "prune kept a stale claim"
fi
rm -rf "$tmp/state/claims"
mkdir -p "$tmp/state/claims"

# ── 2b. renew refreshes a claim, and only its holder may renew ─────────────
"$CLAIM" claim "acme/widget" 20 "worker-a" >/dev/null
printf 'worker-a\n1\n' >"$tmp/state/claims/acme_widget_20/claim"
if "$CLAIM" renew "acme/widget" 20 "worker-a"; then
  renew_stamp="$(sed -n '2p' "$tmp/state/claims/acme_widget_20/claim")"
  if [[ "$renew_stamp" =~ ^[0-9]+$ ]] && (( renew_stamp > 1 )); then
    ok "renew refreshes the claim timestamp"
  else
    bad "renew did not refresh the claim timestamp"
  fi
else
  bad "the claim holder could not renew"
fi
if "$CLAIM" renew "acme/widget" 20 "worker-b" 2>/dev/null; then
  bad "a different worker renewed someone else's claim"
else
  ok "renew is refused for a worker that does not hold the claim"
fi
rm -rf "$tmp/state/claims"
mkdir -p "$tmp/state/claims"

# ── helpers for worker tests ────────────────────────────────────────────────
# mark_delivered stands in for a successful hive-review-verdict.sh call: it
# appends the "delivered" line that command writes to the turn's delivery log
# for the PR the prompt names. The farm counts a turn as finished only when
# that log holds a delivery for its PR (hivecommons/hive#25963), so a stub
# agent that models a reviewer that DID deliver calls this; a stub that models
# a lost verdict does not.
export MARK_DELIVERED="$tmp/mark-delivered.sh"
cat >"$MARK_DELIVERED" <<'STUB'
#!/bin/bash
pr="$(printf '%s' "$1" | grep -o '[A-Za-z0-9_.-]*/[A-Za-z0-9_.-]*#[0-9][0-9]*' | head -1)"
[ -n "$pr" ] && [ -n "${HIVE_REVIEW_DELIVERY_LOG:-}" ] || exit 0
jq -cn --arg repo "${pr%%#*}" --argjson number "${pr##*#}" \
  '{outcome: "delivered", repo: $repo, number: $number, perspectives: ["correctness"]}' >>"$HIVE_REVIEW_DELIVERY_LOG"
STUB
chmod +x "$MARK_DELIVERED"

stub_agent="$tmp/stub-agent.sh"
cat >"$stub_agent" <<'STUB'
#!/bin/bash
echo INVOKED >>"$INVOCATIONS"
"$MARK_DELIVERED" "$1"
STUB
chmod +x "$stub_agent"
export HIVE_REVIEWER_FARM_AGENT_CMD="$stub_agent"
export INVOCATIONS="$tmp/invocations.txt"
: >"$INVOCATIONS"

queue_unreviewed="$tmp/queue-unreviewed.json"
cat >"$queue_unreviewed" <<'JSON'
{"items":[
  {"position":1,"repo":"acme/widget","number":7,"head_sha":"abc123","reviewed":false},
  {"position":2,"repo":"acme/widget","number":8,"head_sha":"def456","reviewed":true,"confidence_score":5}
]}
JSON
export HIVE_REVIEWER_FARM_QUEUE_FILE="$queue_unreviewed"

gate_allow="$tmp/gate-allow.json"
printf '{"allowed":true,"role":"reviewer"}\n' >"$gate_allow"
export HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow"

# ── 3. N workers cannot review one PR twice ────────────────────────────────
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
"$FARM" worker 1 --once >"$tmp/w1.log" 2>&1 &
p1=$!
"$FARM" worker 2 --once >"$tmp/w2.log" 2>&1 &
p2=$!
wait "$p1" "$p2"
invocations="$(wc -l <"$INVOCATIONS" | tr -d ' ')"
if [[ "$invocations" == "1" ]]; then ok "two workers review one unreviewed PR exactly once"; else bad "workers invoked the agent $invocations times, want 1"; fi
if "$CLAIM" list | grep -q 'acme_widget_7'; then ok "the claim names the unreviewed queue row"; else bad "wrong PR was claimed"; fi
if "$CLAIM" list | grep -q 'acme_widget_8'; then bad "an already-reviewed PR was claimed"; else ok "the already-reviewed row was never claimed"; fi
# These file-seam cases cannot reach a hub (HIVE_URL is port 1) and run with
# HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1, the single-machine opt-in: the
# worker falls back to the local claim and says so once, naming the opt-in.
if grep -q 'hub claim unavailable' "$tmp/w1.log" "$tmp/w2.log" &&
  grep -q 'HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1' "$tmp/w1.log" "$tmp/w2.log"; then
  ok "with the single-machine opt-in an unreachable hub claim falls back with a logged warning"
else
  bad "the opted-in local fallback was silent or fatal"
fi

# ── 3b. a restarted worker releases its own stale claims first ─────────────
: >"$INVOCATIONS"
"$CLAIM" release acme/widget 7 worker-1
"$CLAIM" release acme/widget 7 worker-2
"$CLAIM" claim acme/widget 7 worker-21 >/dev/null
"$CLAIM" claim acme/widget 8 worker-22 >/dev/null
"$FARM" worker 21 --once >"$tmp/restart-w21.log" 2>&1
if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == 1 ]] &&
  "$CLAIM" list | grep -qx 'acme_widget_8 worker-22'; then
  ok "restarted worker can review its only queued PR and leaves another worker's claim alone"
else
  bad "restarted worker did not recover its old claim or touched another worker's claim"
fi

# ── 4. a fully reviewed PR is skipped ──────────────────────────────────────
# reviewed=true alone is not "done": the hive sets it when the FIRST
# perspective lands. A row is finished when the hive no longer marks it
# review_incomplete.
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
cat >"$tmp/queue-reviewed.json" <<'JSON'
{"items":[{"position":1,"repo":"acme/widget","number":8,"head_sha":"def456","reviewed":true,"confidence_score":5}]}
JSON
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-reviewed.json" "$FARM" worker 3 --once >"$tmp/w3.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]]; then ok "a fully covered PR is skipped"; else bad "fully covered PR was claimed and reviewed"; fi
if grep -q 'found no reviewable PRs' "$tmp/w3.log"; then ok "worker reports an empty reviewable set"; else bad "worker did not report an empty reviewable set"; fi

# ── 4a. a partially covered PR is offered again ────────────────────────────
# A row the hive marks reviewed=true AND review_incomplete=true still owes
# perspectives; offering only reviewed!=true left it unretried forever
# (hivecommons/hive#25460: reviewed=true, confidence_score=3, stuck 20h).
partial_case() { # $1=queue json, $2=worker id, $3=extra env assignments
  : >"$INVOCATIONS"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  local q="$tmp/queue-partial-$2.json"
  printf '%s\n' "$1" >"$q"
  env $3 HIVE_REVIEWER_FARM_QUEUE_FILE="$q" "$FARM" worker "$2" --once >"$tmp/w$2.log" 2>&1
}

partial_case \
  '{"items":[{"position":1,"repo":"acme/widget","number":41,"head_sha":"c0ffee","reviewed":true,"review_incomplete":true,"confidence_score":3}]}' \
  30 ""
if "$CLAIM" list | grep -q 'acme_widget_41'; then ok "a reviewed row the hive marks incomplete is offered again"; else bad "a partially covered row was never offered"; fi

# A fully covered head with findings or a changes_requested verdict also sits
# at confidence 3. It is settled, not partial: re-offering it would loop a
# reviewer turn over identical code every cycle.
partial_case \
  '{"items":[{"position":1,"repo":"acme/widget","number":42,"head_sha":"c0ffee","reviewed":true,"confidence_score":3}]}' \
  31 ""
if "$CLAIM" list | grep -q 'acme_widget_42'; then bad "a settled row at confidence 3 was offered"; else ok "a settled row below full confidence is skipped"; fi

# review_incomplete=false is settled too, whatever the score.
partial_case \
  '{"items":[{"position":1,"repo":"acme/widget","number":43,"head_sha":"c0ffee","reviewed":true,"review_incomplete":false,"confidence_score":4}]}' \
  32 ""
if "$CLAIM" list | grep -q 'acme_widget_43'; then bad "a row with review_incomplete=false was offered"; else ok "review_incomplete=false is settled"; fi

# A hive too old to send review_incomplete: a reviewed row is skipped, as
# before this field existed, rather than re-offered every cycle.
partial_case \
  '{"items":[{"position":1,"repo":"acme/widget","number":44,"head_sha":"c0ffee","reviewed":true}]}' \
  33 ""
if "$CLAIM" list | grep -q 'acme_widget_44'; then bad "a reviewed row without review_incomplete was offered"; else ok "a reviewed row from an older hive is skipped"; fi

# The other skips still apply to a partially covered row.
partial_case \
  '{"items":[{"position":1,"repo":"acme/widget","number":45,"head_sha":"c0ffee","reviewed":true,"review_incomplete":true,"confidence_score":3,"pending_since":"2026-12-17T00:00:00Z"}]}' \
  34 ""
if "$CLAIM" list | grep -q 'acme_widget_45'; then bad "a pending partially covered row was offered"; else ok "pending_since still suppresses a partially covered row"; fi
partial_case \
  '{"items":[{"position":1,"repo":"acme/widget","number":46,"head_sha":"c0ffee","reviewed":true,"review_incomplete":true,"confidence_score":3}]}' \
  35 "HIVE_REVIEWER_FARM_REPOS=otherOrg/otherRepo"
if "$CLAIM" list | grep -q 'acme_widget_46'; then bad "an out-of-allowlist partially covered row was offered"; else ok "the repo allowlist still scopes partially covered rows"; fi

# A non-owner still skips its own authored row, partial or not.
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
printf '{"allowed":true,"role":"reviewer","github_username":"alice","is_owner":false}\n' >"$tmp/gate-partial-self.json"
printf '%s\n' '{"items":[{"position":1,"repo":"acme/widget","number":47,"head_sha":"c0ffee","reviewed":true,"review_incomplete":true,"confidence_score":3,"author":"alice"}]}' >"$tmp/queue-partial-self.json"
HIVE_REVIEWER_FARM_GATE_FILE="$tmp/gate-partial-self.json" \
  HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-partial-self.json" \
  "$FARM" worker 38 --once >"$tmp/w38.log" 2>&1
if "$CLAIM" list | grep -q 'acme_widget_47'; then bad "a non-owner claimed its own partially covered PR"; else ok "the self-author skip still applies to a partially covered row"; fi

# ── 4b. self-authored rows: skipped for a non-owner, kept for the owner ────
# The hive's role-trust answer now carries is_owner. A worker that is not the
# owner still skips the PRs its own login authored (the verdict would be
# refused as author_self_review); the owner keeps them, because the owner's
# review comes from a different session and agent run than the authoring work.
cat >"$tmp/queue-self.json" <<'JSON'
{"items":[
  {"position":1,"repo":"acme/widget","number":21,"head_sha":"aaa222","reviewed":false,"author":"alice"},
  {"position":2,"repo":"acme/widget","number":22,"head_sha":"bbb333","reviewed":false,"author":"bob"}
]}
JSON

self_worker() { # $1=gate json body, $2=worker id, $3=out file
  printf '%s\n' "$1" >"$tmp/gate-self.json"
  : >"$INVOCATIONS"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  HIVE_REVIEWER_FARM_GATE_FILE="$tmp/gate-self.json" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-self.json" \
    "$FARM" worker "$2" --once >"$3" 2>&1
}

# A non-owner's own row is skipped, so the other author's row is the one taken.
self_worker '{"allowed":true,"role":"reviewer","github_username":"alice","is_owner":false}' 10 "$tmp/w10.log"
if "$CLAIM" list | grep -q 'acme_widget_21'; then bad "non-owner worker claimed its own authored PR"; else ok "non-owner worker skips its own authored PR"; fi
if "$CLAIM" list | grep -q 'acme_widget_22'; then ok "non-owner worker takes the other author's PR"; else bad "non-owner worker did not take the other author's PR"; fi

# is_owner absent (an older hive) keeps today's skip behaviour.
self_worker '{"allowed":true,"role":"reviewer","github_username":"alice"}' 11 "$tmp/w11.log"
if "$CLAIM" list | grep -q 'acme_widget_21'; then bad "absent is_owner admitted an authored PR"; else ok "absent is_owner keeps the self-authored skip"; fi

# The owner keeps its own row, and it is the first one taken.
self_worker '{"allowed":true,"role":"reviewer","github_username":"alice","is_owner":true}' 12 "$tmp/w12.log"
if "$CLAIM" list | grep -q 'acme_widget_21'; then ok "the owner's self-authored PR is kept"; else bad "the owner's self-authored PR was skipped"; fi

# ── 5. a PR with a pending swarm dispatch is skipped ───────────────────────
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
cat >"$tmp/queue-dispatched.json" <<'JSON'
{"items":[{"position":1,"repo":"acme/widget","number":10,"head_sha":"aaa111","reviewed":false,"pending_since":"2026-12-17T00:00:00Z","redispatch_count":1}]}
JSON
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-dispatched.json" "$FARM" worker 5 --once >"$tmp/w5.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]]; then ok "a dispatched, unreviewed PR is skipped"; else bad "dispatched PR was claimed and reviewed"; fi

# A retained pending_since is historical, not authoritative: the queue marks
# an expired dispatch so the external farm can offer the head again.
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
cat >"$tmp/queue-dispatched-expired.json" <<'JSON'
{"items":[{"position":1,"repo":"acme/widget","number":11,"head_sha":"aaa112","reviewed":false,"pending_since":"2026-12-17T00:00:00Z","pending_expired":true,"redispatch_count":1}]}
JSON
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-dispatched-expired.json" "$FARM" worker 6 --once >"$tmp/w6.log" 2>&1
if [[ -s "$INVOCATIONS" ]]; then ok "an expired dispatch is offered again despite retained pending_since"; else bad "expired dispatch was not offered"; fi

# ── 5a. the reviewer lane: every claimable head is reachable (#25953) ──────
# The farm used to read the first page of the ranked review queue and filter
# it locally. The queue ranks reviewed heads above unreviewed ones within a
# class, so a page of settled heads hid every claimable head behind it and
# workers idled beside them. It now reads the reviewer role-work lane, the
# hive's own list of claimable heads. lane_agent records which PR each turn
# was handed, so a case can name the head that was (or was not) taken.
lane_agent="$tmp/lane-agent.sh"
cat >"$lane_agent" <<'STUB'
#!/bin/bash
printf '%s' "$1" | grep -o 'acme/widget#[0-9]*' | head -1 >>"$INVOCATIONS"
"$MARK_DELIVERED" "$1"
STUB
chmod +x "$lane_agent"
lane_case() { # $1=lane json file, $2=worker id, $3=extra env assignments
  : >"$INVOCATIONS"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  # shellcheck disable=SC2086
  env $3 HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$1" "$FARM" worker "$2" --once >"$tmp/w$2.log" 2>&1
}

# A lapsed claim record (claimed_by set, claim_expires_at in the past) names a
# holder that is gone. The hive prunes it on the next claim, so the head is
# takeable; skipping it would strand the head until someone else looked. The
# fractional seconds are the shape the hive really sends.
cat >"$tmp/lane-lapsed.json" <<'JSON'
{"role":"reviewer","offerable_total":1,"withheld":[],"items":[
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":61,"head_sha":"l61","author":"bob",
   "claimed_by":"reviewer-login#pod-gone-worker-3","claim_expires_at":"2020-01-01T00:00:00.123456789Z"}
]}
JSON
lane_case "$tmp/lane-lapsed.json" 61 ""
if grep -qx 'acme/widget#61' "$INVOCATIONS"; then
  ok "a head whose claim record has lapsed is taken, not skipped"
else
  bad "a lapsed claim record hid its head: $(cat "$tmp/w61.log")"
fi

# A live record (expiry ahead) is another worker's turn in progress: pass it
# over without spending a claim call, and take the next head.
cat >"$tmp/lane-live.json" <<'JSON'
{"role":"reviewer","offerable_total":2,"withheld":[],"items":[
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":62,"head_sha":"l62","author":"bob",
   "claimed_by":"reviewer-login#pod-busy-worker-1","claim_expires_at":"2099-01-01T00:00:00Z"},
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":63,"head_sha":"l63","author":"bob"}
]}
JSON
lane_case "$tmp/lane-live.json" 62 ""
if grep -qx 'acme/widget#63' "$INVOCATIONS" && ! grep -qx 'acme/widget#62' "$INVOCATIONS"; then
  ok "a head another worker holds live is passed over for the next one"
else
  bad "live claim record: reviewed $(tr '\n' ' ' <"$INVOCATIONS"), want only acme/widget#63"
fi
if "$CLAIM" list | grep -q 'acme_widget_62'; then
  bad "a local claim was spent on a head another worker holds"
else
  ok "no local claim is spent on a head another worker holds"
fi

# A live record that is the ONLY row leaves nothing to take.
cat >"$tmp/lane-live-only.json" <<'JSON'
{"role":"reviewer","offerable_total":1,"withheld":[],"items":[
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":64,"head_sha":"l64","author":"bob",
   "claimed_by":"reviewer-login#pod-busy-worker-1","claim_expires_at":"2099-01-01T00:00:00Z"}
]}
JSON
lane_case "$tmp/lane-live-only.json" 64 "HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-idle"
if [[ ! -s "$INVOCATIONS" ]] && grep -q 'found no reviewable' "$tmp/w64.log"; then
  ok "a lane holding only live-claimed heads leaves the worker idle"
else
  bad "a live-claimed head was reviewed by a second worker"
fi

# The same live record, but left behind by THIS worker (claimed_by ends in
# #<its own instance>): a restarted worker picks its PR back up, because the
# hive answers the holder's own claim as a renewal. Worker 64 on host pod-busy
# composes the instance pod-busy-worker-64.
cat >"$tmp/lane-own.json" <<'JSON'
{"role":"reviewer","offerable_total":1,"withheld":[],"items":[
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":65,"head_sha":"l65","author":"bob",
   "claimed_by":"reviewer-login#pod-busy-worker-64","claim_expires_at":"2099-01-01T00:00:00Z"}
]}
JSON
lane_case "$tmp/lane-own.json" 64 "HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-busy"
if grep -qx 'acme/widget#65' "$INVOCATIONS"; then
  ok "a worker retakes the head its own instance still holds"
else
  bad "a worker waited out its own leftover claim"
fi
# The instance must match whole, after the # separator: worker-4 is not
# pod-busy-worker-64's holder.
lane_case "$tmp/lane-own.json" 4 "HIVE_REVIEWER_FARM_INSTANCE_HOST=other"
if [[ ! -s "$INVOCATIONS" ]]; then
  ok "another worker's live claim is not mistaken for its own"
else
  bad "a worker took a head held by a different instance"
fi

# A record of ANOTHER holder with no readable expiry cannot be called lapsed
# from here, so it stays held: the worker passes it over and takes the next
# head. Reading it as lapsed is what sent workers after rows other workers
# held (the cases below).
cat >"$tmp/lane-noexpiry.json" <<'JSON'
{"role":"reviewer","offerable_total":1,"withheld":[],"items":[
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":66,"head_sha":"l66","author":"bob",
   "claimed_by":"reviewer-login#pod-old-worker-1"}
]}
JSON
lane_case "$tmp/lane-noexpiry.json" 66 ""
if [[ ! -s "$INVOCATIONS" ]] && grep -q 'found no reviewable' "$tmp/w66.log"; then
  ok "another holder's claim record with no expiry stays held"
else
  bad "a claim record with no expiry was read as lapsed: reviewed $(tr '\n' ' ' <"$INVOCATIONS")"
fi

# The hive has sent claim_expires_at with a LOCAL OFFSET instead of "Z"
# ("2026-12-22T08:30:00-05:00"). jq's fromdateiso8601 reads only "Z", the
# failed parse was mapped to "expired", and every live claim read as lapsed:
# each worker asked for rows other workers held. expiry_case serves one row
# another worker holds with the given expiry, and a free row behind it, and
# prints which of the two the worker took.
expiry_case() { # $1=worker id, $2=claim_expires_at value (a JSON literal)
  cat >"$tmp/lane-expiry-$1.json" <<JSON
{"role":"reviewer","offerable_total":2,"withheld":[],"items":[
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":${1}1,"head_sha":"held","author":"bob",
   "claimed_by":"reviewer-login#pod-busy-worker-1","claim_expires_at":$2},
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":${1}2,"head_sha":"free","author":"bob"}
]}
JSON
  lane_case "$tmp/lane-expiry-$1.json" "$1" "HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-idle"
  tr '\n' ' ' <"$INVOCATIONS"
}
# Live claims: the held row is passed over and the free row behind it taken.
while IFS='|' read -r wid stamp what; do
  [[ -n "$wid" ]] || continue
  took="$(expiry_case "$wid" "$stamp")"
  if [[ "$took" == "acme/widget#${wid}2 " ]]; then
    ok "a live claim of another worker is held when its expiry is $what"
  else
    bad "live claim, expiry $what ($stamp): took '$took', want only acme/widget#${wid}2: $(cat "$tmp/w$wid.log")"
  fi
done <<'CASES'
70|"2099-01-01T00:00:00Z"|a Z stamp
71|"2099-01-01T08:30:00-05:00"|a negative-offset stamp
72|"2099-01-01T08:30:00.123456789+05:30"|a positive-offset stamp with fractional seconds
73|"2099-01-01T08:30:00.5-0500"|an offset stamp with no colon
74|"next tuesday"|unparsable
75|""|an empty string
76|20990101|not a string
77|"2099-01-01"|a date with no time
CASES
# Lapsed claims, in both shapes: the row is takeable, and it is listed first.
while IFS='|' read -r wid stamp what; do
  [[ -n "$wid" ]] || continue
  took="$(expiry_case "$wid" "$stamp")"
  if [[ "$took" == "acme/widget#${wid}1 " ]]; then
    ok "a lapsed claim is offered when its expiry is $what"
  else
    bad "lapsed claim, expiry $what ($stamp): took '$took', want acme/widget#${wid}1: $(cat "$tmp/w$wid.log")"
  fi
done <<'CASES'
78|"2020-01-01T00:00:00Z"|a Z stamp
79|"2020-01-01T00:00:00-05:00"|a negative-offset stamp
80|"2020-01-01T00:00:00.123456789+05:30"|a positive-offset stamp with fractional seconds
CASES
# The offset is applied, not dropped: a stamp whose wall-clock reading is
# hours ahead but whose instant has passed is lapsed, and one whose wall clock
# has passed but whose instant is still ahead is live. Both are built around
# the present, 14 hours off UTC, with a one-hour margin.
OFFSET_EDGE_SEC=3600
now_epoch="$(date -u +%s)"
ahead_wall="$(jq -rn --argjson t "$((now_epoch - OFFSET_EDGE_SEC))" '($t + 14 * 3600) | strftime("%Y-%m-%dT%H:%M:%S") + "+14:00"')"
behind_wall="$(jq -rn --argjson t "$((now_epoch + OFFSET_EDGE_SEC))" '($t - 12 * 3600) | strftime("%Y-%m-%dT%H:%M:%S") + "-12:00"')"
took="$(expiry_case 81 "\"$ahead_wall\"")"
if [[ "$took" == "acme/widget#811 " ]]; then
  ok "an offset stamp that lapsed an hour ago is offered although its wall clock reads ahead"
else
  bad "lapsed +14:00 stamp ($ahead_wall): took '$took', want acme/widget#811"
fi
took="$(expiry_case 82 "\"$behind_wall\"")"
if [[ "$took" == "acme/widget#822 " ]]; then
  ok "an offset stamp with an hour left is held although its wall clock reads past"
else
  bad "live -12:00 stamp ($behind_wall): took '$took', want only acme/widget#822"
fi
# The worker's own record stays selectable whatever its expiry reads as: the
# hive answers the holder's own claim as a renewal.
cat >"$tmp/lane-own-offset.json" <<'JSON'
{"role":"reviewer","offerable_total":2,"withheld":[],"items":[
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":831,"head_sha":"o1","author":"bob",
   "claimed_by":"reviewer-login#pod-busy-worker-83","claim_expires_at":"2099-01-01T08:30:00-05:00"}
]}
JSON
lane_case "$tmp/lane-own-offset.json" 83 "HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-busy"
if grep -qx 'acme/widget#831' "$INVOCATIONS"; then
  ok "a worker retakes its own claim when the expiry carries an offset"
else
  bad "a worker waited out its own offset-stamped claim: $(cat "$tmp/w83.log")"
fi
sed 's/"claim_expires_at":"[^"]*"/"claim_expires_at":"next tuesday"/' "$tmp/lane-own-offset.json" >"$tmp/lane-own-garbled.json"
lane_case "$tmp/lane-own-garbled.json" 83 "HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-busy"
if grep -qx 'acme/widget#831' "$INVOCATIONS"; then
  ok "a worker retakes its own claim when the expiry is unparsable"
else
  bad "a worker waited out its own claim with an unparsable expiry: $(cat "$tmp/w83.log")"
fi

# A head with a swarm review in flight is WITHHELD by the lane (reason
# in_flight), so it is not in items and offerable_total does not count it. The
# farm takes work from items only: a withheld head is never a candidate.
cat >"$tmp/lane-pending.json" <<'JSON'
{"role":"reviewer","offerable_total":0,"lane_total":1,"items":[],"withheld":[
  {"repo":"acme/widget","number":67,"title":"dispatched","reason":"in_flight","filtered":"in_flight"}
]}
JSON
lane_case "$tmp/lane-pending.json" 67 ""
if [[ ! -s "$INVOCATIONS" ]] && grep -q 'found no reviewable' "$tmp/w67.log"; then
  ok "a head the lane withholds for a pending dispatch is not taken"
else
  bad "a withheld (pending dispatch) head was reviewed"
fi

# The lane row carries the author, so the self-authored skip still applies.
cat >"$tmp/lane-self.json" <<'JSON'
{"role":"reviewer","offerable_total":2,"withheld":[],"items":[
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":68,"head_sha":"l68","author":"Alice"},
  {"source":"review-queue","role":"reviewer","repo":"acme/widget","number":69,"head_sha":"l69","author":"bob"}
]}
JSON
printf '{"allowed":true,"role":"reviewer","github_username":"alice"}\n' >"$tmp/gate-lane-self.json"
lane_case "$tmp/lane-self.json" 68 "HIVE_REVIEWER_FARM_GATE_FILE=$tmp/gate-lane-self.json"
if grep -qx 'acme/widget#69' "$INVOCATIONS" && ! grep -qx 'acme/widget#68' "$INVOCATIONS"; then
  ok "a lane row this worker authored is skipped by its author field"
else
  bad "lane self-authorship: reviewed $(tr '\n' ' ' <"$INVOCATIONS"), want only acme/widget#69"
fi

# Over real HTTP: the stub hive holds a review queue of LANE_REVIEWED settled
# heads (more than two pages of the old 50-row read) ranked ABOVE one
# unreviewed head and one head with a dispatch pending, exactly the order
# src/pkg/github/review_queue.go produces. /review-queue serves the ranked
# rows a page at a time; /role-work serves only the claimable head. A farm
# that still read the queue's first page would see settled heads only.
cat >"$tmp/stub-lane.py" <<'PY'
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import parse_qs, urlparse

port_file, paths_file = sys.argv[1], sys.argv[2]
LANE_REVIEWED = 120
LANE_PAGE_CAP = 200
queue = [{"position": n, "repo": "acme/widget", "number": n, "head_sha": "s%d" % n,
          "author": "bob", "reviewed": True, "confidence_score": 5}
         for n in range(1, LANE_REVIEWED + 1)]
queue.append({"position": LANE_REVIEWED + 1, "repo": "acme/widget", "number": 501,
              "head_sha": "c501", "author": "bob", "reviewed": False})
queue.append({"position": LANE_REVIEWED + 2, "repo": "acme/widget", "number": 502,
              "head_sha": "p502", "author": "bob", "reviewed": False,
              "pending_since": "2026-12-17T00:00:00Z"})

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _json(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        with open(paths_file, "a", encoding="utf-8") as fh:
            fh.write(self.path + "\n")
        url = urlparse(self.path)
        try:
            limit = int(parse_qs(url.query).get("limit", ["50"])[0])
        except ValueError:
            limit = 0
        if url.path == "/api/contribute/role-trust":
            self._json(200, {"allowed": True, "role": "reviewer"})
        elif url.path == "/api/contribute/review-queue":
            self._json(200, {"items": queue[:limit], "total": len(queue)})
        elif url.path == "/api/contribute/role-work":
            # The hive refuses a limit above its page cap, as the real one does.
            if limit < 1 or limit > LANE_PAGE_CAP:
                self._json(400, {"error": "invalid limit"})
                return
            claimable = [r for r in queue if not r["reviewed"] and not r.get("pending_since")]
            pending = [r for r in queue if not r["reviewed"] and r.get("pending_since")]
            # A listing that names its worker instance is counted as waiting
            # for its login's turn, as the hive's round-robin rotation does
            # (hivecommons/hive#26271): 90 s turn bound, 15 s retry hint.
            rotation = None
            if parse_qs(url.query).get("instance", [""])[0]:
                rotation = {"enabled": True, "waiting": True,
                            "turn_pass_after_s": 90, "retry_after_s": 15}
            self._json(200, {
                "role": "reviewer", "limit": limit, "rotation": rotation,
                "offerable_total": len(claimable), "lane_total": len(queue),
                "items": [{"source": "review-queue", "role": "reviewer", "repo": r["repo"],
                           "number": r["number"], "head_sha": r["head_sha"],
                           "author": r["author"]} for r in claimable[:limit]],
                "withheld": [{"repo": r["repo"], "number": r["number"],
                              "reason": "in_flight"} for r in pending],
            })
        else:
            self._json(404, {"error": "not found"})

    def do_POST(self):
        self._json(404, {"error": "not found"})

server = HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY
lane_paths="$tmp/lane-paths.txt"
rm -f "$tmp/lane-port" "$lane_paths"
python3 -I "$tmp/stub-lane.py" "$tmp/lane-port" "$lane_paths" &
stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$tmp/lane-port" ]] && break
  sleep 0.1
done
if [[ ! -s "$tmp/lane-port" ]]; then
  bad "lane stub hive did not start"
else
  lane_port="$(cat "$tmp/lane-port")"
  lane_http() { # $1=worker id, $2=extra env assignments
    : >"$INVOCATIONS"
    : >"$lane_paths"
    rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
    # shellcheck disable=SC2086
    env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE $2 \
      HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
      HIVE_URL="http://127.0.0.1:$lane_port" \
      "$FARM" worker "$1" --once >"$tmp/w$1.log" 2>&1 || true
  }
  lane_http 71 ""
  if grep -qx 'acme/widget#501' "$INVOCATIONS"; then
    ok "a claimable head ranked after more than one page of reviewed heads is selected"
  else
    bad "the claimable head behind the reviewed pages was not selected: $(cat "$tmp/w71.log")"
  fi
  if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then
    ok "the worker reviewed exactly that one head, never a settled or dispatched one"
  else
    bad "the worker reviewed $(tr '\n' ' ' <"$INVOCATIONS"), want only acme/widget#501"
  fi
  if grep -Eq '^/api/contribute/role-work\?role=reviewer&limit=200&instance=[A-Za-z0-9._-]+-worker-71$' "$lane_paths" \
    && ! grep -q '/api/contribute/review-queue' "$lane_paths"; then
    ok "the reviewer reads its role-work lane at the hive's page cap, not the review queue"
  else
    bad "the reviewer read the wrong surface: $(tr '\n' ' ' <"$lane_paths")"
  fi
  # A configured limit is sent as given; one above the hive's page cap (or
  # not a number) is clamped to the cap instead of earning a 400 every cycle.
  lane_http 72 "HIVE_REVIEWER_FARM_QUEUE_LIMIT=7"
  if grep -Eq '^/api/contribute/role-work\?role=reviewer&limit=7&instance=[A-Za-z0-9._-]+-worker-72$' "$lane_paths" \
    && grep -qx 'acme/widget#501' "$INVOCATIONS"; then
    ok "a configured lane limit is honoured"
  else
    bad "configured lane limit was not sent: $(tr '\n' ' ' <"$lane_paths")"
  fi
  for lane_limit in 5000 0 many; do
    lane_http 73 "HIVE_REVIEWER_FARM_QUEUE_LIMIT=$lane_limit"
    if grep -Eq '^/api/contribute/role-work\?role=reviewer&limit=200&instance=[A-Za-z0-9._-]+-worker-73$' "$lane_paths" \
      && grep -qx 'acme/widget#501' "$INVOCATIONS"; then
      ok "an unusable lane limit ($lane_limit) is clamped to the hive's page cap"
    else
      bad "lane limit $lane_limit was not clamped: $(tr '\n' ' ' <"$lane_paths")"
    fi
  done
  # The idle listing names this worker's hub claim instance, so the hive can
  # count it as waiting for its login's review turn (hivecommons/hive#26271),
  # and sends no `sources`: the reviewer lane does not read it. Every listing
  # of a pass is the idle poll: a worker lists before it claims.
  lane_http 75 "HIVE_REVIEWER_FARM_INSTANCE_HOST=farmhost"
  if [[ "$(grep -c '^/api/contribute/role-work?' "$lane_paths")" -ge 1 ]] \
    && ! grep '^/api/contribute/role-work?' "$lane_paths" | grep -vqx '/api/contribute/role-work?role=reviewer&limit=200&instance=farmhost-worker-75' \
    && ! grep -q 'sources=' "$lane_paths"; then
    ok "the reviewer's idle listing sends its worker instance and no sources"
  else
    bad "the reviewer listing did not name its instance: $(tr '\n' ' ' <"$lane_paths")"
  fi
  # Polling: POLL_SEC (60 s by default) is shorter than the hive's 90 s turn
  # bound, so it is kept; a POLL_SEC that is not shorter than the bound would
  # outlive the worker's wait, so the hive's 15 s retry hint is used instead.
  lane_http 76 ""
  if ! grep -q 'next idle poll in' "$tmp/w76.log"; then
    ok "a POLL_SEC shorter than the hive's turn bound is kept"
  else
    bad "POLL_SEC 60 was replaced by the retry hint: $(cat "$tmp/w76.log")"
  fi
  lane_http 77 "HIVE_REVIEWER_FARM_POLL_SEC=90"
  if grep -q 'worker-77 next idle poll in 15s' "$tmp/w77.log"; then
    ok "a POLL_SEC not shorter than the hive's turn bound polls at the retry hint"
  else
    bad "POLL_SEC 90 did not take the retry hint: $(cat "$tmp/w77.log")"
  fi
  # A role with no reviewer lane keeps reading the review queue as before.
  # Its one role-work read is the lane-kind probe (limit=1) that tells an
  # adjudicator role apart; it never lists the lane to pick work from.
  lane_http 74 "HIVE_REVIEWER_FARM_ROLE=auditor"
  if grep -q '^/api/contribute/review-queue?limit=' "$lane_paths" \
    && ! grep '^/api/contribute/role-work' "$lane_paths" | grep -qv '^/api/contribute/role-work?role=auditor&limit=1$'; then
    ok "a non-reviewer role still reads the review queue"
  else
    bad "a non-reviewer role read: $(tr '\n' ' ' <"$lane_paths")"
  fi
fi
kill "$stub_pid" 2>/dev/null || true
wait "$stub_pid" 2>/dev/null || true
stub_pid=""

# ── 5b. HIVE_REVIEWER_FARM_REPOS scopes the queue to the granted repos ─────
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
HIVE_REVIEWER_FARM_REPOS="otherOrg/otherRepo" \
  HIVE_REVIEWER_FARM_QUEUE_FILE="$queue_unreviewed" "$FARM" worker 8 --once >"$tmp/w8.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]]; then ok "a repo outside the allowlist is skipped"; else bad "a repo outside the allowlist was reviewed"; fi
if grep -q 'found no reviewable PRs' "$tmp/w8.log"; then ok "allowlist worker reports an empty reviewable set"; else bad "allowlist worker did not report an empty reviewable set"; fi

: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
HIVE_REVIEWER_FARM_REPOS="acme/widget" \
  HIVE_REVIEWER_FARM_QUEUE_FILE="$queue_unreviewed" "$FARM" worker 9 --once >"$tmp/w9.log" 2>&1
if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then ok "a repo inside the allowlist is reviewed"; else bad "a repo inside the allowlist was not reviewed"; fi

# The brokered generator hands this list the same owner/* wildcards the
# broker's own allowlist uses, so an entry must scope a whole owner, not
# just the exact spelling (an exact-only match would leave a wildcard grant
# filtering out every repo and the worker would idle forever).
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
HIVE_REVIEWER_FARM_REPOS="otherOrg/*" \
  HIVE_REVIEWER_FARM_QUEUE_FILE="$queue_unreviewed" "$FARM" worker 10 --once >"$tmp/w10.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]]; then ok "a repo outside an owner wildcard is skipped"; else bad "a repo outside an owner wildcard was reviewed"; fi

: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
HIVE_REVIEWER_FARM_REPOS="acme/*" \
  HIVE_REVIEWER_FARM_QUEUE_FILE="$queue_unreviewed" "$FARM" worker 11 --once >"$tmp/w11.log" 2>&1
if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then ok "a repo inside an owner wildcard is reviewed"; else bad "a repo inside an owner wildcard was not reviewed"; fi

# ── 5b2. the farm's repository coverage comes from the hive ────────────────
# hivecommons/hive#28769, the checker half of the merged producer change: the
# farm's repository filter is resolved from GET /api/contribute/role-repos —
# the same route bin/scanner-worker.sh reads — every cycle, so a repository
# the hive manages is covered on the next poll with no worker-side change,
# and one a pause holds back is skipped while the write-restricting settings
# are only named. The worker-side HIVE_REVIEWER_FARM_REPOS may only NARROW
# the hive's answer (a brokered farm's list is the read boundary the broker
# enforces), and the narrowing is named in the log — reported, not silently
# honoured. The seam file serves the route; with no file the hive is
# unreachable (port 1), which is the fallback case.
repos_agent="$tmp/repos-agent.sh"
cat >"$repos_agent" <<'STUB'
#!/bin/bash
printf '%s' "$1" | grep -oE '[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+' | head -1 >>"$INVOCATIONS"
"$MARK_DELIVERED" "$1"
STUB
chmod +x "$repos_agent"
repos_case() { # $1=queue json file, $2=worker id, $3=extra env assignments
  : >"$INVOCATIONS"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  # shellcheck disable=SC2086
  env $3 HIVE_REVIEWER_FARM_AGENT_CMD="$repos_agent" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$1" "$FARM" worker "$2" --once >"$tmp/w$2.log" 2>&1
}
farm_repos_answer="$tmp/farm-role-repos.json"
cat >"$farm_repos_answer" <<'JSON'
{"role":"reviewer","repos":["acme/hive","acme/crux"],
 "restricted":[{"repo":"acme/paused","setting":"paused"}]}
JSON
cat >"$tmp/queue-farm-repos.json" <<'JSON'
{"items":[
  {"position":1,"repo":"strangers/one","number":9,"head_sha":"h9","reviewed":false},
  {"position":2,"repo":"acme/paused","number":10,"head_sha":"h10","reviewed":false},
  {"position":3,"repo":"acme/hive","number":11,"head_sha":"h11","reviewed":false}
]}
JSON
repos_case "$tmp/queue-farm-repos.json" 112 "HIVE_REVIEWER_FARM_ROLE_REPOS_FILE=$farm_repos_answer"
if [[ "$(cat "$INVOCATIONS")" == "acme/hive#11" ]]; then
  ok "the farm takes the hive's managed repositories and skips the paused one"
else
  bad "the farm's coverage did not follow the hive: took '$(cat "$INVOCATIONS")'"
fi
if grep -q 'lane repositories from the hive: acme/hive,acme/crux' "$tmp/w112.log" \
   && grep -q 'acme/paused (paused)' "$tmp/w112.log"; then
  ok "the farm's lane resolution logs the hive's list and the paused repository"
else
  bad "the farm's resolution log lines are missing: $(grep -iE 'repositor|restrict' "$tmp/w112.log" | head -3)"
fi

cat >"$tmp/queue-farm-narrow.json" <<'JSON'
{"items":[
  {"position":1,"repo":"acme/hive","number":12,"head_sha":"h12","reviewed":false},
  {"position":2,"repo":"acme/crux","number":13,"head_sha":"h13","reviewed":false}
]}
JSON
repos_case "$tmp/queue-farm-narrow.json" 113 "HIVE_REVIEWER_FARM_ROLE_REPOS_FILE=$farm_repos_answer HIVE_REVIEWER_FARM_REPOS=acme/crux"
if [[ "$(cat "$INVOCATIONS")" == "acme/crux#13" ]]; then
  ok "a worker-side list narrows the farm's hive coverage to the repositories it names"
else
  bad "the narrowed farm took '$(cat "$INVOCATIONS")', want acme/crux#13"
fi
if grep -q 'HIVE_REVIEWER_FARM_REPOS narrows' "$tmp/w113.log" \
   && grep -q 'skipping managed repositories: acme/hive' "$tmp/w113.log"; then
  ok "the farm's narrowing is reported, not silently honoured"
else
  bad "the farm's narrowing is not reported: $(grep -i 'narrows' "$tmp/w113.log" | head -2)"
fi

printf '{"role":"reviewer","repos":[]}\n' >"$farm_repos_answer"
cat >"$tmp/queue-farm-empty.json" <<'JSON'
{"items":[
  {"position":1,"repo":"acme/hive","number":14,"head_sha":"h14","reviewed":false}
]}
JSON
repos_case "$tmp/queue-farm-empty.json" 114 "HIVE_REVIEWER_FARM_ROLE_REPOS_FILE=$farm_repos_answer"
if [[ ! -s "$INVOCATIONS" ]] && ! "$CLAIM" list | grep -q 'acme_hive_14'; then
  ok "an authoritative empty hive list takes no farm item"
else
  bad "the empty hive list still took '$(cat "$INVOCATIONS")'"
fi
if grep -q 'the hive serves no repository for reviewer: no lane item is taken' "$tmp/w114.log"; then
  ok "the farm's authoritative empty answer is logged"
else
  bad "the farm's empty answer is not reported: $(grep -i 'serves no repository' "$tmp/w114.log" | head -2)"
fi

cat >"$tmp/queue-farm-fallback.json" <<'JSON'
{"items":[
  {"position":1,"repo":"acme/hive","number":15,"head_sha":"h15","reviewed":false},
  {"position":2,"repo":"strangers/two","number":16,"head_sha":"h16","reviewed":false}
]}
JSON
repos_case "$tmp/queue-farm-fallback.json" 115 "HIVE_REVIEWER_FARM_REPOS=acme/hive"
if [[ "$(cat "$INVOCATIONS")" == "acme/hive#15" ]]; then
  ok "an unreachable hive falls back to the farm's worker-side list"
else
  bad "the farm's fallback did not use the worker-side list: took '$(cat "$INVOCATIONS")'"
fi
if grep -q 'lane repository list unavailable from the hive (http 000); keeping the worker-side list: acme/hive' "$tmp/w115.log"; then
  ok "the farm's fallback says so in the log"
else
  bad "the farm's fallback is not reported: $(grep -i 'repositor' "$tmp/w115.log" | head -2)"
fi

# ── 5c. the lane source knobs: allowlist, denylist, preference ─────────────
# The scanner lane lists issue work beside pull requests that need finishing.
# The scanner cases run against a stub hive that grants every role-work claim,
# exactly as section 6a: a scanner turn must never run on a claim the hub
# could not confirm (there is no local-claim fallback to exercise against
# port 1, unlike the reviewer cases above), and a finished scanner turn gives
# its LOCAL claim back with the turn, so the ledger cannot show what was
# taken. The row a worker takes is therefore read from the stub's claim log.
src_lane="$tmp/src-lane.json"
cat >"$src_lane" <<'JSON'
{"items":[
  {"source":"issue_lane","repo":"acme/widget","number":201,"priority_tier":1},
  {"source":"rework_author_owned","repo":"acme/widget","number":202,"head_sha":"r202","priority_tier":1},
  {"source":"fix_ci","repo":"acme/widget","number":203,"head_sha":"c203","priority_tier":1},
  {"repo":"acme/widget","number":204,"priority_tier":1}
]}
JSON
src_port_file="$tmp/src-hub-port"
src_claims_log="$tmp/src-claims.jsonl"
cat >"$tmp/src-hub.py" <<'PY'
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

port_file, claims_log = sys.argv[1], sys.argv[2]

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _json(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode("utf-8", "replace") if length else ""
        try:
            body = json.loads(raw)
        except ValueError:
            body = {}
        if self.path.startswith("/api/contribute/role-work/claim"):
            # Grant the claim to whoever asked: the holder must name the
            # requester's instance, or lane_claims_claim reads the answer as
            # instance-unaware and the worker gives the claim back.
            with open(claims_log, "a", encoding="utf-8") as fh:
                fh.write(json.dumps({"path": self.path, "body": body}) + "\n")
            self._json(200, {"status": "claimed",
                             "claim": {"holder": "tester#%s" % body.get("instance", "")},
                             "claim_ttl_s": 600})
        elif self.path.startswith("/api/contribute/role-work/renew"):
            self._json(200, {"status": "renewed"})
        elif self.path.startswith("/api/contribute/role-work/release"):
            self._json(200, {"status": "released"})
        elif self.path.startswith("/api/contribute/worker-presence"):
            self._json(200, {"ok": True})
        else:
            self._json(404, {"error": "not found"})

server = HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY
src_stub_pid=""
rm -f "$src_port_file" "$src_claims_log"
python3 -I "$tmp/src-hub.py" "$src_port_file" "$src_claims_log" &
src_stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$src_port_file" ]] && break
  sleep 0.1
done
if [[ -s "$src_port_file" ]]; then
  src_hive="http://127.0.0.1:$(cat "$src_port_file")"
else
  src_hive="http://127.0.0.1:1"
  bad "source-filter stub hub did not start"
fi
# src_take <worker-id> <lane-file> [VAR=value ...] prints the item numbers the
# worker claimed in one pass, space-joined (empty when it took nothing).
src_take() {
  local id="$1" lane="$2"
  shift 2
  : >"$INVOCATIONS"
  : >"$src_claims_log"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  env HIVE_URL="$src_hive" HIVE_REVIEWER_FARM_QUEUE_FILE="$lane" "$@" \
    "$FARM" worker "$id" --once >"$tmp/src-$id.log" 2>&1 || true
  jq -r 'select(.path == "/api/contribute/role-work/claim") | .body.number' \
    "$src_claims_log" 2>/dev/null | tr '\n' ' ' | sed 's/ $//' || true
}
src_case() {
  local label="$1" want="$2" got
  shift 2
  got="$(src_take "$@")"
  if [[ "$got" == "$want" ]]; then ok "$label"; else bad "$label: took '$got', want '$want'"; fi
}

src_case "with no source knob the worker takes the first listed row" 201 \
  301 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner
if grep -q 'lane sources:' "$tmp/src-301.log"; then
  bad "a farm with no source knob logged a source filter"
else
  ok "a farm with no source knob logs no source filter"
fi
src_case "empty source knobs equal unset ones" 201 \
  302 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES= \
  HIVE_REVIEWER_FARM_SOURCES_EXCLUDE= HIVE_REVIEWER_FARM_PREFER_SOURCES=
src_case "the allowlist keeps only rows whose source is listed" 202 \
  303 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES="fix_review, rework_author_owned"
src_case "an allowlist no row matches leaves the worker idle" "" \
  304 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES=fix_review
if grep -q 'found no reviewable' "$tmp/src-304.log"; then
  ok "a worker whose allowlist matches nothing reports an empty set"
else
  bad "a worker whose allowlist matches nothing did not report an empty set"
fi
src_case "an allowlist of * keeps every source" 201 \
  305 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES='*'
src_case "the denylist drops rows whose source is listed" 203 \
  306 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES_EXCLUDE=issue_lane,rework_author_owned
src_case "the denylist wins over the allowlist" 203 \
  307 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES=rework_author_owned,fix_ci \
  HIVE_REVIEWER_FARM_SOURCES_EXCLUDE=rework_author_owned

# A row with no source counts as the role's default: issue_lane for the
# scanner role, review_queue for the reviewer role.
cat >"$tmp/src-untagged.json" <<'JSON'
{"items":[{"repo":"acme/widget","number":204,"head_sha":"u204"}]}
JSON
src_case "a scanner farm limited to PR rework does not take a row with no source" "" \
  308 "$tmp/src-untagged.json" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES=rework_author_owned,fix_ci,fix_review
src_case "a scanner row with no source counts as issue_lane" 204 \
  309 "$tmp/src-untagged.json" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES=issue_lane
src_case "a scanner row with no source is dropped when issue_lane is excluded" "" \
  310 "$tmp/src-untagged.json" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES_EXCLUDE=issue_lane
src_case "a reviewer row with no source counts as review_queue" 204 \
  311 "$tmp/src-untagged.json" HIVE_REVIEWER_FARM_ROLE=reviewer HIVE_REVIEWER_FARM_SOURCES=review_queue
src_case "a reviewer row with no source is not issue_lane" "" \
  312 "$tmp/src-untagged.json" HIVE_REVIEWER_FARM_ROLE=reviewer HIVE_REVIEWER_FARM_SOURCES=issue_lane

# Preference: rework first, nothing dropped.
src_case "a preferred source is taken before an earlier listed issue" 203 \
  313 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_PREFER_SOURCES=fix_ci,rework_author_owned
cat >"$tmp/src-rework-held.json" <<'JSON'
{"items":[
  {"source":"issue_lane","repo":"acme/widget","number":201,"priority_tier":1},
  {"source":"rework_author_owned","repo":"acme/widget","number":202,"head_sha":"r202","priority_tier":1,
   "claimed_by":"carol#pod-z-worker-9","claim_expires_at":"2999-01-01T00:00:00Z"}
]}
JSON
src_case "with rework preferred a worker still takes an issue when no rework row is claimable" 201 \
  314 "$tmp/src-rework-held.json" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_PREFER_SOURCES=rework_author_owned
if grep -q 'lane sources: only=<all> exclude=<none> prefer=rework_author_owned; a row with no source counts as issue_lane' "$tmp/src-314.log"; then
  ok "a worker logs its source knobs once at start"
else
  bad "a worker did not log its source knobs at start"
fi

# The order inside each group is the order the rows arrived in: the hive's
# tiers, and the worker's own walk inside a tier.
SRC_FILTER="$(sed -n '/^FARM_SOURCES=/,/^# queue_json prints/p' "$FARM")"
src_order() {
  local lane="$1"
  shift
  env "$@" bash -c 'ROLE="${HIVE_REVIEWER_FARM_ROLE:-reviewer}"; eval "$1"; source "$2"
    lane_claims_order <"$3" | farm_source_rows | jq -r "[.items[].number] | join(\" \")"' \
    _ "$SRC_FILTER" "$TEST_DIR/lib/lane-claims.sh" "$lane"
}
cat >"$tmp/src-tiers.json" <<'JSON'
{"items":[
  {"source":"issue_lane","repo":"acme/widget","number":401,"end_user":true,"priority_tier":3},
  {"source":"rework_author_owned","repo":"acme/widget","number":402,"end_user":true,"priority_tier":3},
  {"source":"issue_lane","repo":"acme/widget","number":403,"priority_tier":2},
  {"source":"fix_ci","repo":"acme/widget","number":404,"priority_tier":2},
  {"source":"rework_author_owned","repo":"acme/widget","number":405,"priority_tier":2},
  {"source":"rework_author_owned","repo":"acme/widget","number":406,"priority_tier":1},
  {"source":"issue_lane","repo":"acme/widget","number":407,"priority_tier":1}
]}
JSON
got="$(src_order "$tmp/src-tiers.json" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_LANE_CLAIM_SPREAD=0 HIVE_REVIEWER_FARM_PREFER_SOURCES=rework_author_owned,fix_ci)"
if [[ "$got" == "402 405 406 404 401 403 407" ]]; then
  ok "preferred sources lead in the order they are named, each group keeping the hive's tier order"
else
  bad "preference order was '$got', want '402 405 406 404 401 403 407'"
fi
got="$(src_order "$tmp/src-tiers.json" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_LANE_CLAIM_SPREAD=0)"
if [[ "$got" == "401 402 403 404 405 406 407" ]]; then
  ok "with no source knob the listing keeps its order"
else
  bad "a listing with no source knob was reordered to '$got'"
fi
# One tier of rework and issues, spreading on: each group must be the
# worker's own walk of that tier, with the other group's rows taken out.
jq -c '{items: [range(0; 12) | {source: (if . % 2 == 0 then "rework_author_owned" else "issue_lane" end), repo: "acme/widget", number: (500 + .), priority_tier: 1}]}' \
  <<<'null' >"$tmp/src-spread.json"
spread_ok=1
spread_orders=""
for inst in pod-a-worker-1 pod-b-worker-1; do
  walk="$(HIVE_LANE_CLAIM_SPREAD=1 bash -c 'source "$1"; LANE_CLAIMS_INSTANCE="$3" lane_claims_order <"$2" | jq -c .' _ "$TEST_DIR/lib/lane-claims.sh" "$tmp/src-spread.json" "$inst")"
  want="$(jq -r '[((.items[] | select(.source == "rework_author_owned")), (.items[] | select(.source != "rework_author_owned"))) | .number] | join(" ")' <<<"$walk")"
  got="$(src_order "$tmp/src-spread.json" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_LANE_CLAIM_SPREAD=1 LANE_CLAIMS_INSTANCE="$inst" HIVE_REVIEWER_FARM_PREFER_SOURCES=rework_author_owned)"
  [[ -n "$got" && "$got" == "$want" ]] || spread_ok=0
  spread_orders="$spread_orders|$got"
done
if [[ "$spread_ok" == 1 && "${spread_orders#|}" != "${spread_orders##*|}|${spread_orders##*|}" ]]; then
  ok "preference keeps each worker's own walk inside a group, and two workers still differ"
else
  bad "preference broke the per-worker walk: $spread_orders"
fi
# A row this worker's own instance still holds stays first under a preference.
cat >"$tmp/src-own.json" <<'JSON'
{"items":[
  {"source":"rework_author_owned","repo":"acme/widget","number":601,"priority_tier":1},
  {"source":"issue_lane","repo":"acme/widget","number":602,"priority_tier":1,"claimed_by":"carol#pod-a-worker-1"}
]}
JSON
got="$(src_order "$tmp/src-own.json" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_LANE_CLAIM_SPREAD=1 LANE_CLAIMS_INSTANCE=pod-a-worker-1 HIVE_REVIEWER_FARM_PREFER_SOURCES=rework_author_owned)"
if [[ "$got" == "602 601" ]]; then
  ok "a row the worker's own instance holds stays first under a preference"
else
  bad "the worker's own held row lost its place under a preference: '$got'"
fi
# A listing jq cannot read, or one without .items, passes through.
garbled="$(printf 'not json' | HIVE_REVIEWER_FARM_SOURCES=fix_ci bash -c 'ROLE=scanner; eval "$1"; farm_source_rows' _ "$SRC_FILTER")"
no_items="$(printf '{"error":"nope"}' | HIVE_REVIEWER_FARM_SOURCES=fix_ci bash -c 'ROLE=scanner; eval "$1"; farm_source_rows' _ "$SRC_FILTER" | jq -c .)"
if [[ "$garbled" == "not json" && "$no_items" == '{"error":"nope"}' ]]; then
  ok "a listing the source filter cannot read passes through untouched"
else
  bad "the source filter changed an unreadable listing: '$garbled' / '$no_items'"
fi

# An unknown source is accepted and named once at start; a known one is not.
src_case "an unknown source value is accepted and still matched exactly" "" \
  315 "$src_lane" HIVE_REVIEWER_FARM_ROLE=scanner HIVE_REVIEWER_FARM_SOURCES="fix_conflict, rework-author-owned" \
  HIVE_REVIEWER_FARM_PREFER_SOURCES=fix_ci
if [[ "$(grep -c 'does not know' "$tmp/src-315.log")" == 1 ]] &&
  grep -q 'HIVE_REVIEWER_FARM_SOURCES names lane source(s) this farm does not know: fix_conflict, rework-author-owned;' "$tmp/src-315.log"; then
  ok "unknown source values are logged once at start, per knob that has one"
else
  bad "unknown source values were not logged exactly once"
fi
kill "$src_stub_pid" 2>/dev/null || true
wait "$src_stub_pid" 2>/dev/null || true
src_stub_pid=""

# ── 6. a worker that finds no queue exits cleanly ──────────────────────────
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
printf '{"items":[]}\n' >"$tmp/queue-empty.json"
set +e
HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-empty.json" "$FARM" worker 4 --once >"$tmp/w4.log" 2>&1
rc=$?
set -e
if [[ "$rc" == "0" ]]; then ok "worker with no queue exits 0"; else bad "worker with no queue exited $rc, want 0"; fi

# ── 6a. the scanner role works the role-work lane, not the review queue ────
# The scanner lane serves two shapes — actionable issues (no head_sha) and
# fix-queue/rework pull requests (head_sha set) — and a row a live holder
# already claims is never taken. The prompt must follow the item's shape: the
# first cut told the agent to PR-read an issue (hivecommons/hive#25896), and
# the issue row's EMPTY head_sha must not shift the title into the head field
# (the unit separator exists for exactly that).
#
# The scanner cases run against a stub hive that answers the role-work claim
# endpoint: a scanner turn must never run on a claim the hub could not make
# reliable (see 6c), so unlike the reviewer cases there is no local-claim
# fallback to exercise against port 1.
scanner_agent="$tmp/scanner-agent.sh"
cat >"$scanner_agent" <<'STUB'
#!/bin/bash
printf '%s\n' "$1" >"$SCANNER_PROMPT_OUT"
echo INVOKED >>"$INVOCATIONS"
STUB
chmod +x "$scanner_agent"
export SCANNER_PROMPT_OUT="$tmp/scanner-prompt.txt"

scanner_port_file="$tmp/scanner-port"
scanner_claims_log="$tmp/scanner-claims.jsonl"
cat >"$tmp/scanner-hub.py" <<'PY'
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import parse_qs, urlparse

port_file, claims_log = sys.argv[1], sys.argv[2]
# Optional 3rd argument "oldhub": the claim answer names the bare shared
# login instead of login#instance — an older hive without instance-aware
# holders, whose claim cannot serialize the fleet.
oldhub = len(sys.argv) > 3 and sys.argv[3] == "oldhub"
# Optional 4th argument: a JSON file served as the role-work lane on GET, so
# a case can exercise queue_json's real auth_curl path (no QUEUE_FILE seam).
lane_file = sys.argv[4] if len(sys.argv) > 4 else ""

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _json(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        # GETs land in the same log (path only) so a case can assert which
        # surface the worker actually read — the file seams above never
        # exercise queue_json's scanner branch.
        with open(claims_log, "a", encoding="utf-8") as fh:
            fh.write(json.dumps({"path": self.path}) + "\n")
        url = urlparse(self.path)
        if url.path == "/api/contribute/role-trust":
            self._json(200, {"allowed": True, "role": "scanner",
                             "github_username": "tester"})
        elif url.path == "/api/contribute/role-work":
            try:
                with open(lane_file, encoding="utf-8") as fh:
                    lane = json.load(fh)
            except (OSError, ValueError):
                lane = {"items": []}
            self._json(200, lane)
        else:
            self._json(404, {"error": "not found"})

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode("utf-8", "replace") if length else ""
        try:
            body = json.loads(raw)
        except ValueError:
            body = {}
        if self.path.startswith("/api/contribute/worker-presence"):
            # Presence bodies land in the same log (with their path) so the
            # cases below can assert the item kind a scanner worker beats.
            with open(claims_log, "a", encoding="utf-8") as fh:
                fh.write(json.dumps({"path": self.path, "body": body}) + "\n")
            self._json(200, {"ok": True})
            return
        if not self.path.startswith("/api/contribute/role-work"):
            self._json(404, {"error": "not found"})
            return
        with open(claims_log, "a", encoding="utf-8") as fh:
            fh.write(json.dumps({"path": self.path, "body": body}) + "\n")
        if self.path.startswith("/api/contribute/role-work/claim"):
            # Grant the claim to whoever asked: the holder must name the
            # requester's instance, or lane_claims_claim reads the answer as
            # instance-unaware and the worker releases it again (the oldhub
            # mode does exactly that on purpose).
            holder = "tester" if oldhub else "tester#%s" % body.get("instance", "")
            self._json(200, {"status": "claimed",
                             "claim": {"holder": holder},
                             "claim_ttl_s": 600})
        elif self.path.startswith("/api/contribute/role-work/renew"):
            self._json(200, {"status": "renewed"})
        elif self.path.startswith("/api/contribute/role-work/release"):
            self._json(200, {"status": "released"})
        else:
            self._json(404, {"error": "not found"})

server = HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY
rm -f "$scanner_port_file" "$scanner_claims_log"
python3 -I "$tmp/scanner-hub.py" "$scanner_port_file" "$scanner_claims_log" &
scanner_stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$scanner_port_file" ]] && break
  sleep 0.1
done
if [[ -s "$scanner_port_file" ]]; then
  scanner_hive="http://127.0.0.1:$(cat "$scanner_port_file")"
else
  scanner_hive="http://127.0.0.1:1"
  bad "scanner stub hub did not start"
fi

scanner_case() { # $1=queue json, $2=worker id
  : >"$INVOCATIONS"; : >"$SCANNER_PROMPT_OUT"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  printf '%s\n' "$1" >"$tmp/queue-scanner-$2.json"
  HIVE_REVIEWER_FARM_ROLE=scanner \
    HIVE_REVIEWER_FARM_AGENT_CMD="$scanner_agent" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-scanner-$2.json" \
    HIVE_URL="$scanner_hive" \
    "$FARM" worker "$2" --once >"$tmp/ws$2.log" 2>&1
}

scanner_case '{"items":[
  {"repo":"acme/widget","number":31,"title":"claimed by another worker","url":"https://example/i/31","source":"issue_lane","claimed_by":"someone#other-instance","claim_expires_at":"2099-01-01T00:00:00Z"},
  {"repo":"acme/widget","number":32,"title":"an actionable\nissue spanning lines","url":"https://example/i/32","source":"issue_lane"}
]}' 31
if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]] \
  && grep -q '^Item: acme/widget#32$' "$SCANNER_PROMPT_OUT" \
  && grep -q '^Title: an actionable issue spanning lines$' "$SCANNER_PROMPT_OUT" \
  && grep -q '^Lane: issue_lane$' "$SCANNER_PROMPT_OUT" \
  && grep -q '^Head: none' "$SCANNER_PROMPT_OUT" \
  && grep -q 'This item is an issue, not a pull request' "$SCANNER_PROMPT_OUT" \
  && ! grep -q 'hive-pr-read' "$SCANNER_PROMPT_OUT"; then
  ok "scanner worker skips a claimed row and kicks an issue-shaped prompt"
else
  bad "scanner issue turn did not skip the claimed row or shape the prompt"
fi
# A scanner turn reports no verdict a queue later reads, so the LOCAL claim
# goes back with the turn instead of shadowing the machine for CLAIM_TTL.
if "$CLAIM" list | grep -q 'acme_widget_32'; then
  bad "a finished scanner turn left its local claim behind"
else
  ok "a finished scanner turn releases the local claim"
fi
# The turn ran the real hub-claim path: one claim for the item it worked (not
# the row another holder already had), claimed under the scanner role, and
# released as completed when the turn ended.
if grep -q '"path": "/api/contribute/role-work/claim"' "$scanner_claims_log" \
  && grep -q '"role": "scanner"' "$scanner_claims_log" \
  && grep -q '"number": 32' "$scanner_claims_log" \
  && ! grep -q '"number": 31' "$scanner_claims_log" \
  && grep -q '"outcome": "completed"' "$scanner_claims_log"; then
  ok "a scanner turn claims and releases through the hub as the scanner role"
else
  bad "the scanner hub-claim path did not record the expected claim/release"
fi

scanner_case '{"items":[
  {"repo":"acme/gadget","number":33,"title":"CI is red","url":"https://example/pull/33","source":"fix_ci","head_sha":"abc123def456"}
]}' 33
if grep -q '^Item: acme/gadget#33$' "$SCANNER_PROMPT_OUT" \
  && grep -q '^Title: CI is red$' "$SCANNER_PROMPT_OUT" \
  && grep -q '^Lane: fix_ci$' "$SCANNER_PROMPT_OUT" \
  && grep -q '^Head: abc123def456$' "$SCANNER_PROMPT_OUT" \
  && grep -q 'This item is a pull request' "$SCANNER_PROMPT_OUT" \
  && grep -q -- '--repo acme/gadget --number 33 --head abc123def456' "$SCANNER_PROMPT_OUT"; then
  ok "a lane row with a head kicks a pull-request-shaped prompt"
else
  bad "scanner PR turn did not carry the head into the prompt"
fi

scanner_case '{"items":[{"repo":"acme/widget","number":34,"title":"held","claimed_by":"x#y","claim_expires_at":"2099-01-01T00:00:00Z"}]}' 34
if [[ ! -s "$INVOCATIONS" ]] && grep -q 'found no reviewable lane items' "$tmp/ws34.log"; then
  ok "an empty scanner lane reports no reviewable items"
else
  bad "scanner worker did not report the empty lane"
fi

# The claim-record rule the scanner lane shares with the reviewer lane
# (hivecommons/hive#25896 review): a row whose claim record has LAPSED names
# a holder that is gone — the hive prunes the record on the next claim, so
# the row is takeable, and skipping any claimed_by outright would strand the
# item forever, because nobody else sends the claim that prunes it. The
# fractional seconds are the shape the hive really sends.
scanner_case '{"items":[
  {"repo":"acme/widget","number":41,"title":"holder died","url":"https://example/i/41","source":"issue_lane",
   "claimed_by":"someone#pod-gone-worker-9","claim_expires_at":"2020-01-01T00:00:00.123456789Z"}
]}' 41
if grep -q '^Item: acme/widget#41$' "$SCANNER_PROMPT_OUT" \
  && [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then
  ok "a scanner row whose claim record has lapsed is taken, not skipped"
else
  bad "a lapsed claim record hid its scanner row: $(cat "$tmp/ws41.log")"
fi

# A live record left behind by THIS worker (claimed_by ends in #<its own
# instance>): the hive answers the holder's own claim as a renewal, so a
# restarted worker picks its item back up instead of waiting out its own
# lease — and a different worker of the same login still passes the row
# over. Worker 37 on host pod-busy composes the instance pod-busy-worker-37.
cat >"$tmp/queue-scanner-own.json" <<'JSON'
{"items":[
  {"repo":"acme/widget","number":42,"title":"own leftover","url":"https://example/i/42","source":"issue_lane",
   "claimed_by":"someone#pod-busy-worker-37","claim_expires_at":"2099-01-01T00:00:00Z"}
]}
JSON
scanner_own_case() { # $1=worker id, $2=instance host
  : >"$INVOCATIONS"; : >"$SCANNER_PROMPT_OUT"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  HIVE_REVIEWER_FARM_ROLE=scanner \
    HIVE_REVIEWER_FARM_AGENT_CMD="$scanner_agent" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-scanner-own.json" \
    HIVE_REVIEWER_FARM_INSTANCE_HOST="$2" \
    HIVE_URL="$scanner_hive" \
    "$FARM" worker "$1" --once >"$tmp/ws-own-$1.log" 2>&1
}
scanner_own_case 37 pod-busy
if grep -q '^Item: acme/widget#42$' "$SCANNER_PROMPT_OUT"; then
  ok "a scanner worker retakes the row its own instance still holds"
else
  bad "a scanner worker waited out its own leftover claim: $(cat "$tmp/ws-own-37.log")"
fi
scanner_own_case 4 other-host
if [[ ! -s "$INVOCATIONS" ]] && grep -q 'found no reviewable lane items' "$tmp/ws-own-4.log"; then
  ok "another worker's live scanner claim is not mistaken for its own"
else
  bad "a scanner worker took a row held by a different instance"
fi

# ── 6b. a failed scanner turn releases both claims and names its role ──────
scanner_fail_agent="$tmp/scanner-fail-agent.sh"
cat >"$scanner_fail_agent" <<'STUB'
#!/bin/bash
printf '%s\n' "$1" >"$SCANNER_PROMPT_OUT"
echo INVOKED >>"$INVOCATIONS"
exit 3
STUB
chmod +x "$scanner_fail_agent"
: >"$INVOCATIONS"; : >"$SCANNER_PROMPT_OUT"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
printf '%s\n' '{"items":[{"repo":"acme/widget","number":36,"title":"boom","url":"https://example/i/36","source":"issue_lane"}]}' >"$tmp/queue-scanner-fail.json"
HIVE_REVIEWER_FARM_ROLE=scanner \
  HIVE_REVIEWER_FARM_AGENT_CMD="$scanner_fail_agent" \
  HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-scanner-fail.json" \
  HIVE_URL="$scanner_hive" \
  "$FARM" worker 36 --once >"$tmp/ws36.log" 2>&1
if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]] \
  && grep -q 'scanner turn failed for acme/widget#36' "$tmp/ws36.log" \
  && ! "$CLAIM" list | grep -q 'acme_widget_36' \
  && grep -q '"outcome": "failed"' "$scanner_claims_log"; then
  ok "a failed scanner turn releases the local and hub claims"
else
  bad "a failed scanner turn kept a claim or misnamed the turn"
fi

# ── 6c. a scanner turn never runs on an unreliable hub claim ───────────────
# A reviewer turn may fall back to the local claim when the hub claim cannot
# be made: the hub refuses a duplicate verdict at submission (the reviewer's
# HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1 opt-in). A scanner turn lands its
# result on the forge, where nothing refuses a duplicate, so it must release
# the local claim and fail closed — the same backoff path a reviewer turn
# takes, never the opt-in.
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
printf '%s\n' '{"items":[{"repo":"acme/widget","number":35,"title":"an issue","url":"https://example/i/35","source":"issue_lane"}]}' >"$tmp/queue-scanner-unreachable.json"
HIVE_REVIEWER_FARM_ROLE=scanner \
  HIVE_REVIEWER_FARM_AGENT_CMD="$scanner_agent" \
  HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-scanner-unreachable.json" \
  HIVE_URL="http://127.0.0.1:1" \
  "$FARM" worker 35 --once >"$tmp/ws35.log" 2>&1
if [[ ! -s "$INVOCATIONS" ]] \
  && ! "$CLAIM" list | grep -q 'acme_widget_35' \
  && grep -q 'not starting the scanner turn without a confirmed hub claim' "$tmp/ws35.log" \
  && ! grep -q 'HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1' "$tmp/ws35.log"; then
  ok "a scanner turn refuses to run without a reliable hub claim"
else
  bad "a scanner turn ran on (or kept a claim from) an unreliable hub claim"
fi

# ── 6d. an instance-unaware hive still gets its scanner turn ────────────────
# Rollout skew: the hub does not key claims on the worker instance, so its
# answer cannot serialize the fleet. The worker detects that, gives the
# useless claim back (released as abandoned), warns once, and still runs the
# turn on the local ledger — the instance-unaware exception is the one escape
# hatch the scanner role shares with the reviewer (an older hive that
# answered cannot serialize this login's workers whatever the farm does).
oldscanner_port_file="$tmp/oldscanner-port"
oldscanner_claims_log="$tmp/oldscanner-claims.jsonl"
rm -f "$oldscanner_port_file" "$oldscanner_claims_log"
python3 -I "$tmp/scanner-hub.py" "$oldscanner_port_file" "$oldscanner_claims_log" oldhub &
oldscanner_stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$oldscanner_port_file" ]] && break
  sleep 0.1
done
if [[ -s "$oldscanner_port_file" ]]; then
  oldscanner_hive="http://127.0.0.1:$(cat "$oldscanner_port_file")"
  : >"$INVOCATIONS"; : >"$SCANNER_PROMPT_OUT"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  printf '%s\n' '{"items":[{"repo":"acme/widget","number":43,"title":"old hub","url":"https://example/i/43","source":"issue_lane"}]}' >"$tmp/queue-scanner-oldhub.json"
  HIVE_REVIEWER_FARM_ROLE=scanner \
    HIVE_REVIEWER_FARM_AGENT_CMD="$scanner_agent" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-scanner-oldhub.json" \
    HIVE_URL="$oldscanner_hive" \
    "$FARM" worker 43 --once >"$tmp/ws43.log" 2>&1
  if grep -q '^Item: acme/widget#43$' "$SCANNER_PROMPT_OUT" \
    && [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then
    ok "an instance-unaware hub still gets its scanner turn"
  else
    bad "an instance-unaware hub stopped the scanner worker: $(cat "$tmp/ws43.log")"
  fi
  if grep -q 'continuing on the local claim only' "$tmp/ws43.log"; then
    ok "the instance-unaware scanner turn is reported with the fallback warning"
  else
    bad "the instance-unaware hub was not reported on the scanner turn"
  fi
  if grep -q '"outcome": "abandoned"' "$oldscanner_claims_log" \
    && ! "$CLAIM" list | grep -q 'acme_widget_43'; then
    ok "the useless claim from an instance-unaware hub is given back and the local claim released"
  else
    bad "the scanner worker kept a claim an older hub could not arbitrate"
  fi
else
  bad "oldhub scanner stub did not start"
fi
kill "$oldscanner_stub_pid" 2>/dev/null || true
wait "$oldscanner_stub_pid" 2>/dev/null || true
oldscanner_stub_pid=""

# ── 6e. a scanner turn reports its own outcome on release ──────────────────
# A pull request with nothing left to push must not come back as a plain
# "completed" release, which the hub only records: the row would be re-offered
# on the worker's next poll and — its local claim already gone — re-claimed
# for another full turn over it (hivecommons/hive#25896 review; the poll nap
# itself is section 6g). The agent writes ONE line to the outcome file the
# prompt names, and the hub release carries it: `superseded` names the merged
# pull request, `no_work_needed` carries a one-line reason — the same words
# bin/scanner-worker.sh reports.
scanner_outcome_agent="$tmp/scanner-outcome-agent.sh"
cat >"$scanner_outcome_agent" <<'STUB'
#!/bin/bash
printf '%s\n' "$1" >"$SCANNER_PROMPT_OUT"
echo INVOKED >>"$INVOCATIONS"
outcome_file="$(printf '%s\n' "$1" | sed -n 's/^Outcome file: //p')"
if [[ -n "${SCANNER_OUTCOME_LINE:-}" && -n "$outcome_file" && "$outcome_file" != "unknown" ]]; then
  printf '%s\n' "$SCANNER_OUTCOME_LINE" >"$outcome_file"
fi
STUB
chmod +x "$scanner_outcome_agent"

scanner_outcome_case() { # $1=queue json, $2=worker id
  : >"$INVOCATIONS"; : >"$SCANNER_PROMPT_OUT"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  printf '%s\n' "$1" >"$tmp/queue-scanner-out-$2.json"
  HIVE_REVIEWER_FARM_ROLE=scanner \
    HIVE_REVIEWER_FARM_AGENT_CMD="$scanner_outcome_agent" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-scanner-out-$2.json" \
    HIVE_URL="$scanner_hive" \
    "$FARM" worker "$2" --once >"$tmp/ws-out-$2.log" 2>&1
}

# A stale outcome left by an earlier turn must never count for this one: the
# file starts empty every turn, and a line that names nothing (or an
# unrecognized word) is an ordinary completed turn.
mkdir -p "$tmp/state/scanner-outcome"
printf 'superseded stale/leftover#1\n' >"$tmp/state/scanner-outcome/53"
export SCANNER_OUTCOME_LINE="superseded"
scanner_outcome_case '{"items":[
  {"repo":"acme/widget","number":53,"title":"nothing to push","url":"https://example/pull/53","source":"fix_review","head_sha":"fed654cba321"}
]}' 53
if grep -q '^Outcome file: ' "$SCANNER_PROMPT_OUT" \
  && grep -q 'outcome=completed' "$tmp/ws-out-53.log" \
  && ! grep -q 'stale/leftover' "$scanner_claims_log" \
  && [[ ! -e "$tmp/state/scanner-outcome/53" ]]; then
  ok "a superseded line naming nothing, and a stale outcome file, stay completed"
else
  bad "a stale or empty scanner outcome leaked into the release: $(cat "$tmp/ws-out-53.log")"
fi
unset SCANNER_OUTCOME_LINE

export SCANNER_OUTCOME_LINE="superseded acme/other#9"
scanner_outcome_case '{"items":[
  {"repo":"acme/widget","number":54,"title":"already landed elsewhere","url":"https://example/pull/54","source":"fix_ci","head_sha":"abc999def111"}
]}' 54
if grep -q '"outcome": "superseded"' "$scanner_claims_log" \
  && grep -q '"superseded_by": "acme/other#9"' "$scanner_claims_log" \
  && grep -q 'outcome=superseded: acme/other#9' "$tmp/ws-out-54.log" \
  && ! "$CLAIM" list | grep -q 'acme_widget_54'; then
  ok "a superseded scanner turn releases naming the merged pull request"
else
  bad "a nothing-to-push scanner turn did not report superseded: $(cat "$tmp/ws-out-54.log")"
fi

export SCANNER_OUTCOME_LINE="no_work_needed CI is green at this head"
scanner_outcome_case '{"items":[
  {"repo":"acme/widget","number":55,"title":"green again","url":"https://example/pull/55","source":"fix_ci","head_sha":"bcd888ef012"}
]}' 55
if grep -q '"outcome": "no_work_needed"' "$scanner_claims_log" \
  && grep -q '"reason": "CI is green at this head"' "$scanner_claims_log" \
  && grep -q 'outcome=no_work_needed: CI is green at this head' "$tmp/ws-out-55.log" \
  && ! "$CLAIM" list | grep -q 'acme_widget_55'; then
  ok "a no_work_needed scanner turn releases carrying its reason"
else
  bad "a no-change scanner turn did not report no_work_needed: $(cat "$tmp/ws-out-55.log")"
fi

# hivecommons/hive#26624: a farm worker that may not push says so once.
export SCANNER_OUTCOME_LINE="not_writable it still needs a rebase"
scanner_outcome_case '{"items":[
  {"repo":"acme/widget","number":56,"title":"not ours to push","url":"https://example/pull/56","source":"rework_author_owned","head_sha":"cde777fa0123"}
]}' 56
if grep -q '"outcome": "not_writable"' "$scanner_claims_log" \
  && grep -q '"reason": "it still needs a rebase"' "$scanner_claims_log"; then
  ok "a not_writable scanner turn releases carrying its reason"
else
  bad "a scanner turn that may not push did not report not_writable: $(cat "$tmp/ws-out-56.log")"
fi
unset SCANNER_OUTCOME_LINE

# The presence item's kind follows the role (a scanner holding a fix-lane PR
# is not its live reviewer, api_external_worker_presence.go reviewClaims), so
# every beat the scanner cases above sent names the scanner's work, never a
# review.
if grep -q '"kind": "issue"' "$scanner_claims_log" \
  && ! grep -q '"kind": "review"' "$scanner_claims_log"; then
  ok "a scanner worker beats presence with the scanner's work kind"
else
  bad "a scanner worker's presence row named the wrong work kind"
fi

# ── 6f. the scanner branch of queue_json runs against the real lane URL ─────
# Every scanner case above feeds its lane through HIVE_REVIEWER_FARM_QUEUE_FILE,
# which short-circuits queue_json before its scanner branch: nothing exercised
# the role actually reaching the role-work URL — the exact class of bug (a role
# that never reaches the path that uses it) this farm's scanner support exists
# to fix (hivecommons/hive#25896 review). Here no file seam is set: the worker
# loads a token, passes the gate and reads the scanner lane through the real
# auth_curl path, against a fresh stub started with a lane to serve.
scanner_lane_file="$tmp/scanner-lane.json"
printf '%s\n' '{"items":[
  {"repo":"acme/widget","number":44,"title":"read over http","url":"https://example/i/44","source":"issue_lane"}
]}' >"$scanner_lane_file"
kill "$scanner_stub_pid" 2>/dev/null || true
wait "$scanner_stub_pid" 2>/dev/null || true
scanner_stub_pid=""
rm -f "$scanner_port_file"
: >"$scanner_claims_log"
python3 -I "$tmp/scanner-hub.py" "$scanner_port_file" "$scanner_claims_log" "" "$scanner_lane_file" &
scanner_stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$scanner_port_file" ]] && break
  sleep 0.1
done
if [[ -s "$scanner_port_file" ]]; then
  scanner_hive="http://127.0.0.1:$(cat "$scanner_port_file")"
  : >"$INVOCATIONS"; : >"$SCANNER_PROMPT_OUT"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  env -u HIVE_REVIEWER_FARM_QUEUE_FILE -u HIVE_REVIEWER_FARM_GATE_FILE \
    HIVE_REVIEWER_FARM_ROLE=scanner \
    HIVE_REVIEWER_FARM_AGENT_CMD="$scanner_agent" \
    HIVE_REVIEWER_TOKEN=stub-token \
    HIVE_URL="$scanner_hive" \
    "$FARM" worker 44 --once >"$tmp/ws44.log" 2>&1
  if grep -q '"path": "/api/contribute/role-work?role=scanner&limit=200"' "$scanner_claims_log" \
    && ! grep -q '/api/contribute/review-queue' "$scanner_claims_log"; then
    ok "a scanner worker reads its role-work lane over real HTTP, not the review queue"
  else
    bad "the scanner lane URL was not read: $(tr '\n' ' ' <"$scanner_claims_log")"
  fi
  if grep -q '^Item: acme/widget#44$' "$SCANNER_PROMPT_OUT" \
    && [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then
    ok "the lane row read over HTTP reaches the scanner prompt"
  else
    bad "the HTTP lane row did not reach the agent: $(cat "$tmp/ws44.log")"
  fi

  # ── 6g. a finished scanner turn still takes its poll nap ──────────────────
  # TURN_FINISHED is what lets run_worker re-read the lane without waiting.
  # A reviewer verdict settles the item, so the nap-free re-read is safe; a
  # scanner turn's result lands on the forge and its item may stay in the
  # lane (the hub settles it only on the superseded / no_work_needed outcome
  # words), so a nap-free re-read would re-claim the same item and run
  # unbounded back-to-back full turns over work already done
  # (hivecommons/hive#25896 review). The loop worker below finishes one
  # scanner turn over the still-offered item; the nap-skip log line must not
  # follow, and the agent must have run exactly once.
  : >"$INVOCATIONS"; : >"$SCANNER_PROMPT_OUT"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  env -u HIVE_REVIEWER_FARM_QUEUE_FILE -u HIVE_REVIEWER_FARM_GATE_FILE \
    HIVE_REVIEWER_FARM_ROLE=scanner \
    HIVE_REVIEWER_FARM_AGENT_CMD="$scanner_agent" \
    HIVE_REVIEWER_TOKEN=stub-token \
    HIVE_REVIEWER_FARM_POLL_SEC=30 \
    HIVE_URL="$scanner_hive" \
    "$FARM" worker 45 >"$tmp/ws45.log" 2>&1 &
  loop_pid=$!
  finished=0
  for _ in $(seq 1 100); do
    if grep -q 'finished acme/widget#44 (outcome=completed)' "$tmp/ws45.log"; then
      finished=1
      break
    fi
    sleep 0.1
  done
  # Give a buggy worker (one that skips the nap) a moment to make the
  # re-claim visible; a correct worker is napping for POLL_SEC here.
  sleep 2
  if (( finished )) && [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]] \
    && ! grep -q 'reading the lane again without waiting' "$tmp/ws45.log"; then
    ok "a finished scanner turn takes its poll nap before re-reading the lane"
  else
    bad "a finished scanner turn re-read the lane without waiting: $(tail -3 "$tmp/ws45.log")"
  fi
  kill "$loop_pid" 2>/dev/null || true
  wait "$loop_pid" 2>/dev/null || true
else
  bad "lane-serving scanner stub did not start"
fi

kill "$scanner_stub_pid" 2>/dev/null || true
wait "$scanner_stub_pid" 2>/dev/null || true
scanner_stub_pid=""
unset SCANNER_PROMPT_OUT

# ── 7. the real auth_curl path: worker loads a token from a 0600 file ──────
# A stub HTTP server serves the gate, the queue and the presence heartbeat,
# and records the Authorization header. No GATE_FILE/QUEUE_FILE override is
# set here, so a worker that never calls load_token fails under set -u.
port_file="$tmp/port"
auth_file="$tmp/auth.txt"
presence_log="$tmp/presence.jsonl"
cat >"$tmp/stub-server.py" <<'PY'
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

port_file, auth_file = sys.argv[1], sys.argv[2]
# Optional: a file recording every worker-presence POST (one JSON object per
# line: auth header, path, parsed body) and the status code to answer with.
presence_file = sys.argv[3] if len(sys.argv) > 3 else ""
presence_rc = int(sys.argv[4]) if len(sys.argv) > 4 else 200

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        with open(auth_file, "a", encoding="utf-8") as fh:
            fh.write(self.headers.get("Authorization", "") + "\n")
        if self.path.startswith("/api/contribute/role-trust"):
            body = {"allowed": True, "role": "reviewer"}
        elif self.path.startswith("/api/contribute/role-work"):
            body = {"items": [
                {"position": 1, "repo": "acme/widget", "number": 9,
                 "head_sha": "abc1234def", "reviewed": False},
            ]}
        else:
            self.send_response(404)
            self.end_headers()
            return
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_POST(self):
        if not presence_file or not self.path.startswith("/api/contribute/worker-presence"):
            self.send_response(404)
            self.end_headers()
            return
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode("utf-8", "replace") if length else ""
        try:
            body = json.loads(raw)
        except ValueError:
            body = {"raw": raw}
        with open(presence_file, "a", encoding="utf-8") as fh:
            fh.write(json.dumps({
                "auth": self.headers.get("Authorization", ""),
                "path": self.path,
                "body": body,
            }) + "\n")
        data = b'{"ok":true}'
        self.send_response(presence_rc)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

server = HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY
rm -f "$port_file" "$auth_file" "$presence_log"
python3 -I "$tmp/stub-server.py" "$port_file" "$auth_file" "$presence_log" 200 &
stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$port_file" ]] && break
  sleep 0.1
done
if [[ ! -s "$port_file" ]]; then
  bad "stub server did not start"
else
  port="$(cat "$port_file")"
  token_file="$tmp/token"
  printf 'file-token\n' >"$token_file"
  chmod 600 "$token_file"
  : >"$INVOCATIONS"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  set +e
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    HIVE_REVIEWER_TOKEN_FILE="$token_file" \
    HIVE_REVIEWER_TOKEN= \
    HIVE_URL="http://127.0.0.1:$port" \
    "$FARM" worker 6 --once >"$tmp/w6.log" 2>&1
  rc=$?
  set -e
  kill "$stub_pid" 2>/dev/null || true
  wait "$stub_pid" 2>/dev/null || true
  stub_pid=""
  # rc alone is not enough: a gate refusal also exits 0 in one-shot mode.
  # Require the positive completion log line plus the agent invocation.
  if [[ "$rc" == "0" ]] && grep -q 'finished acme/widget#9' "$tmp/w6.log"; then
    ok "worker succeeds against a real HTTP gate and queue"
  else
    bad "worker did not complete against a real HTTP server (rc=$rc)"
  fi
  if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then ok "real-HTTP worker ran the reviewer agent once"; else bad "real-HTTP worker did not run the agent"; fi
  if grep -q '^Bearer file-token$' "$auth_file"; then ok "worker loaded the token from the 0600 file"; else bad "worker did not present the file token"; fi
  # Presence is announced for the worker's whole life, not only while it holds
  # a claim: an idle beat before the queue is read, the claimed PR during the
  # turn, and a final empty beat when the turn ends. Without the idle beats a
  # farm whose queue is empty never appears in the hive's "All agents" list.
  if [[ -s "$presence_log" ]] \
    && grep -q '"instance": "worker-6"' "$presence_log" \
    && grep -q '"role": "reviewer"' "$presence_log" \
    && grep -q '"items": \[\]' "$presence_log" \
    && grep -q '"repo": "acme/widget"' "$presence_log" \
    && grep -q '"number": 9' "$presence_log"; then
    ok "worker announces idle and claimed presence over HTTP"
  else
    bad "worker did not announce presence: $(cat "$presence_log" 2>/dev/null)"
  fi
  if [[ "$(tail -n 1 "$presence_log" 2>/dev/null)" == *'"items": []'* ]]; then
    ok "the final presence beat clears the claimed item"
  else
    bad "the last presence beat still reported an item"
  fi
  if grep -q '"auth": "Bearer file-token"' "$presence_log"; then ok "presence beats carry the file token"; else bad "presence beat was not authenticated"; fi
  # The hive pairs a presence row with the lane claim ledger
  # (hivecommons/hive#26140), so a beat says what the ledger cannot: the
  # phase, the head under review, and the instance this worker claims as,
  # which is NOT its presence instance. The beat that names the PR says
  # "reviewing" with the head; an idle beat names no item, no head and "idle".
  claimed_beat="$(jq -c '.body | select((.items | length) > 0)' "$presence_log" 2>/dev/null | head -n 1)"
  want_claim_instance="$(HIVE_LANE_CLAIM_INSTANCE_HOST="${HOSTNAME:-$(hostname 2>/dev/null || printf 'host')}" bash -c 'source "$1"; lane_claims_instance 6' _ "$(dirname "$FARM")/lib/lane-claims.sh")"
  if printf '%s' "$claimed_beat" | jq -e --arg ci "$want_claim_instance" \
    '.phase == "reviewing" and .claim_instance == $ci and .claim_instance != .instance
     and .items[0].repo == "acme/widget" and .items[0].number == 9 and .items[0].kind == "review"
     and (.items[0].head_sha | test("^[0-9a-f]{7,64}$"))' >/dev/null 2>&1; then
    ok "the claimed beat names its phase, the head under review and the instance it claims as"
  else
    bad "the claimed beat lacks the phase, head or claim instance (want claim_instance $want_claim_instance): $claimed_beat"
  fi
  # The sign-off is not a heartbeat (it removes the row), so it names no phase.
  if jq -e '.body | select(.leaving != true) | select((.items | length) == 0) | select(.phase != "idle" and .phase != "claiming")' "$presence_log" >/dev/null 2>&1; then
    bad "a beat with no item named a phase other than idle or claiming: $(jq -c '.body | select(.leaving != true) | select((.items | length) == 0) | .phase' "$presence_log" | sort -u | tr '\n' ' ')"
  else
    ok "a beat with no item says idle or claiming, never a working phase"
  fi
  if [[ "$(jq -r '.body | select(.leaving != true) | .phase' "$presence_log" 2>/dev/null | tail -n 1)" == "idle" ]]; then
    ok "the last heartbeat before the sign-off says idle"
  else
    bad "the last heartbeat before the sign-off did not say idle: $(jq -c '.body | select(.leaving != true)' "$presence_log" | tail -n 1)"
  fi
fi

# ── 7b. a refused presence heartbeat is logged, never swallowed ────────────
# curl exits 0 on an HTTP 403 unless the status is checked, so a farm whose
# presence is refused (revoked grant, expired login) used to run silently
# while the hub showed "no runner registered". The refusal must appear in the
# worker log exactly because presence must never stop the farm.
port_file2="$tmp/port2"
presence_403="$tmp/presence-403.jsonl"
rm -f "$port_file2" "$presence_403"
python3 -I "$tmp/stub-server.py" "$port_file2" "$auth_file" "$presence_403" 403 &
stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$port_file2" ]] && break
  sleep 0.1
done
if [[ ! -s "$port_file2" ]]; then
  bad "403 stub server did not start"
else
  port2="$(cat "$port_file2")"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  set +e
  HIVE_URL="http://127.0.0.1:$port2" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-empty.json" \
    "$FARM" worker 15 --once >"$tmp/w15.log" 2>&1
  rc=$?
  set -e
  kill "$stub_pid" 2>/dev/null || true
  wait "$stub_pid" 2>/dev/null || true
  stub_pid=""
  if [[ "$rc" == "0" ]] && grep -q 'worker-15 presence heartbeat failed (HTTP 403' "$tmp/w15.log"; then
    ok "a refused presence heartbeat is logged and does not stop the worker"
  else
    bad "refused presence heartbeat was swallowed or failed the worker (rc=$rc)"
  fi
fi

# ── 8. untrusted identity is refused before any worker starts ──────────────
gate_deny="$tmp/gate-deny.json"
cat >"$gate_deny" <<'JSON'
{"allowed":false,"role":"reviewer","reason":"no explicit contributor-setting grant for agent role \"reviewer\""}
JSON
set +e
HIVE_REVIEWER_FARM_GATE_FILE="$gate_deny" "$FARM" gate --role reviewer >"$tmp/gate.out" 2>"$tmp/gate.err"
rc=$?
set -e
if [[ "$rc" != "0" ]]; then ok "gate refuses an ungranted identity"; else bad "gate admitted an ungranted identity"; fi
if grep -q 'no explicit contributor-setting grant' "$tmp/gate.err"; then ok "refusal names the missing grant"; else bad "refusal did not name the missing grant"; fi

# start must refuse before invoking tmux.
mkdir -p "$tmp/fakebin"
cat >"$tmp/fakebin/tmux" <<'FAKE'
#!/bin/bash
printf '%s\n' "$*" >>"$TMUX_LOG"
if [[ "${1:-}" == "has-session" ]]; then
  exit "${FAKE_HAS_SESSION_RC:-1}"
fi
if [[ "${1:-}" == "list-sessions" ]]; then
  for s in ${FAKE_SESSIONS:-}; do printf '%s\n' "$s"; done
  exit 0
fi
exit 0
FAKE
chmod +x "$tmp/fakebin/tmux"
: >"$tmp/tmux.log"
set +e
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_deny" "$FARM" start --workers 2 >"$tmp/start.out" 2>"$tmp/start.err"
rc=$?
set -e
if [[ "$rc" != "0" ]]; then ok "start refuses an untrusted identity"; else bad "start admitted an untrusted identity"; fi
if [[ ! -s "$tmp/tmux.log" ]]; then ok "start created no worker session when refused"; else bad "start invoked tmux despite refusal"; fi

# ── 9. an allowed identity starts the requested number of workers ──────────
: >"$tmp/tmux.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 3 >"$tmp/start-ok.out" 2>&1
started="$(grep -c 'new-session' "$tmp/tmux.log" || true)"
if [[ "$started" == "3" ]]; then ok "allowed identity starts exactly N workers"; else bad "started $started workers, want 3"; fi

: >"$tmp/tmux.log"
set +e
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" HIVE_REVIEW_TURN_TOKEN_FILE="$tmp/no-such-token" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 2 >"$tmp/start-badtok.out" 2>&1
rc=$?
set -e
if [[ "$rc" == "78" ]] && ! grep -q 'new-session' "$tmp/tmux.log" && grep -q 'HIVE_REVIEW_TURN_TOKEN_FILE' "$tmp/start-badtok.out"; then
  ok "start refuses an unusable read-only token file before starting workers"
else
  bad "start with a missing read-only token: rc=$rc $(tail -3 "$tmp/start-badtok.out" | tr '\n' ' ')"
fi

# ── 9b. start propagates the role into every worker it spawns ──────────────
# `start --role scanner` is the documented entry point for the scanner lane.
# The role must travel IN the tmux command string: the tmux server does not
# inherit the start process's environment when it was already running, so an
# export in the start process would silently spawn reviewer workers behind a
# scanner gate (hivecommons/hive#25896 review).
: >"$tmp/tmux.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 2 --role scanner >"$tmp/start-role.out" 2>&1
role_spawns="$(grep -c "HIVE_REVIEWER_FARM_ROLE='scanner'" "$tmp/tmux.log" || true)"
if [[ "$role_spawns" == "2" ]] \
  && ! grep -q "HIVE_REVIEWER_FARM_ROLE='reviewer'" "$tmp/tmux.log" \
  && grep -q "worker '1'" "$tmp/tmux.log"; then
  ok "start --role scanner reaches every spawned worker"
else
  bad "start --role scanner reached $role_spawns of 2 spawned workers"
fi

: >"$tmp/tmux.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 1 >"$tmp/start-def.out" 2>&1
if grep -q "HIVE_REVIEWER_FARM_ROLE='reviewer'" "$tmp/tmux.log"; then
  ok "start without --role spawns reviewer workers"
else
  bad "default start did not name the reviewer role in the spawn"
fi

# An unknown role is refused before any session is created: the role is
# embedded in a shell command string, so it must be a known word.
: >"$tmp/tmux.log"
set +e
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 1 --role auditor >"$tmp/start-bad.out" 2>"$tmp/start-bad.err"
rc=$?
set -e
if [[ "$rc" != "0" ]] && [[ ! -s "$tmp/tmux.log" ]] && grep -q 'unknown role' "$tmp/start-bad.err"; then
  ok "start refuses an unknown role before spawning"
else
  bad "start accepted an unknown role (rc=$rc)"
fi

# ── 9c. a live farm cannot change role ──────────────────────────────────────
# `start --role scanner` over a running reviewer farm used to rewrite farm.env
# to ROLE=scanner while spawning nothing (every session answers "already
# running"): the reviewers kept working the review queue while status and every
# LaunchAgent restart spoke of a scanner farm. The role change must be refused
# before farm.env is touched; the operator stops the farm first
# (hivecommons/hive#25896 review).
rolestate="$tmp/rolestate"
mkdir -p "$rolestate"
printf 'WORKERS=1\nROLE=reviewer\n' >"$rolestate/farm.env"
: >"$tmp/tmux.log"
set +e
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  FAKE_SESSIONS="reviewer-farm-1" \
  HIVE_REVIEWER_FARM_STATE="$rolestate" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 1 --role scanner >"$tmp/start-rolechg.out" 2>"$tmp/start-rolechg.err"
rc=$?
set -e
if [[ "$rc" != "0" ]] \
  && grep -q "a farm is already running as role 'reviewer'" "$tmp/start-rolechg.err" \
  && grep -q '^ROLE=reviewer$' "$rolestate/farm.env" \
  && ! grep -q 'new-session' "$tmp/tmux.log"; then
  ok "start --role scanner refuses over a live reviewer farm"
else
  bad "a role change over a live farm was not refused (rc=$rc)"
fi

# The same role over the same live farm is the ordinary "top up workers" path:
# the running session is kept, farm.env is rewritten with the same role.
: >"$tmp/tmux.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux.log" \
  FAKE_SESSIONS="reviewer-farm-1" FAKE_HAS_SESSION_RC=0 \
  HIVE_REVIEWER_FARM_STATE="$rolestate" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 1 >"$tmp/start-same.out" 2>&1
if grep -q 'worker 1 already running' "$tmp/start-same.out" \
  && grep -q '^ROLE=reviewer$' "$rolestate/farm.env"; then
  ok "start over a live farm of the same role is the ordinary top-up"
else
  bad "start over a same-role live farm was refused: $(cat "$tmp/start-same.out")"
fi

# ── 10. stop is durable and authoritative across restarts ──────────────────
stop_state="$tmp/stopstate"
: >"$tmp/tmux-stop.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-stop.log" \
  FAKE_HAS_SESSION_RC=0 FAKE_SESSIONS="reviewer-farm-1 reviewer-farm-9" \
  HIVE_REVIEWER_FARM_STATE="$stop_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" stop >"$tmp/stop.out" 2>&1
if grep -q 'kill-session -t reviewer-farm-1' "$tmp/tmux-stop.log" && grep -q 'kill-session -t reviewer-farm-9' "$tmp/tmux-stop.log"; then
  ok "stop kills every discovered worker, including an orphan"
else
  bad "stop did not kill every discovered worker"
fi
if [[ -f "$stop_state/stopped" ]]; then ok "stop writes a durable stopped marker"; else bad "stop did not write a stopped marker"; fi

: >"$tmp/tmux-restart.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-restart.log" \
  HIVE_REVIEWER_FARM_STATE="$stop_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 2 >"$tmp/restart.out" 2>&1
if [[ ! -s "$tmp/tmux-restart.log" ]]; then ok "start honours the stopped marker"; else bad "start ignored the stopped marker"; fi
if grep -q 'start --force' "$tmp/restart.out"; then ok "start tells the operator how to resume"; else bad "start did not explain how to resume"; fi

: >"$tmp/tmux-force.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-force.log" \
  HIVE_REVIEWER_FARM_STATE="$stop_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --force --workers 2 >"$tmp/force.out" 2>&1
forced="$(grep -c 'new-session' "$tmp/tmux-force.log" || true)"
if [[ "$forced" == "2" ]]; then ok "start --force resumes a stopped farm"; else bad "start --force started $forced workers, want 2"; fi

# ── 11. a failed start --force keeps the stop marker ───────────────────────
forcefail_state="$tmp/forcefail"
mkdir -p "$forcefail_state"
date +%s >"$forcefail_state/stopped"
: >"$tmp/tmux-forcefail.log"
set +e
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-forcefail.log" \
  HIVE_REVIEWER_FARM_STATE="$forcefail_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_deny" "$FARM" start --force --workers 2 >"$tmp/forcefail.out" 2>&1
rc=$?
set -e
if [[ "$rc" != "0" && -f "$forcefail_state/stopped" ]]; then
  ok "a failed start --force keeps the stopped marker"
else
  bad "a failed start --force removed the stopped marker"
fi
: >"$tmp/tmux-afterfail.log"
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-afterfail.log" \
  HIVE_REVIEWER_FARM_STATE="$forcefail_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" start --workers 2 >"$tmp/afterfail.out" 2>&1
if [[ ! -s "$tmp/tmux-afterfail.log" ]]; then
  ok "the LaunchAgent's next plain start still honours the stop"
else
  bad "a plain start resurrected the farm after a failed --force"
fi

# ── 12. stop reaches a hand-started worker and the signal exits ────────────
hand_state="$tmp/handstate"
HIVE_REVIEWER_FARM_STATE="$hand_state" \
  HIVE_REVIEWER_FARM_POLL_SEC=5 \
  HIVE_REVIEWER_FARM_QUEUE_FILE="$tmp/queue-empty.json" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" \
  "$FARM" worker 7 >"$tmp/hand.log" 2>&1 &
hand_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$hand_state/pids/worker-7.pid" ]] && break
  sleep 0.1
done
if [[ -s "$hand_state/pids/worker-7.pid" ]]; then
  ok "a hand-started worker records its pid"
else
  bad "a hand-started worker did not record its pid"
fi
PATH="$tmp/fakebin:$PATH" TMUX_LOG="$tmp/tmux-hand.log" \
  FAKE_HAS_SESSION_RC=1 FAKE_SESSIONS="" \
  HIVE_REVIEWER_FARM_STATE="$hand_state" \
  HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" "$FARM" stop >"$tmp/hand-stop.out" 2>&1
for _ in $(seq 1 50); do
  kill -0 "$hand_pid" 2>/dev/null || break
  sleep 0.1
done
if ! kill -0 "$hand_pid" 2>/dev/null; then
  ok "stop terminates a hand-started worker"
else
  kill -9 "$hand_pid" 2>/dev/null || true
  bad "stop did not terminate a hand-started worker"
fi
if grep -q 'stopped worker pid' "$tmp/hand-stop.out"; then
  ok "stop reports the hand-started worker it terminated"
else
  bad "stop did not report the hand-started worker"
fi

# ── 13. the hub claim serializes workers across machines ───────────────────
# The incident this closes: N machines, one shared reviewer login, one ranked
# queue — every machine's local mkdir ledger is its own, so each worker picked
# the same top PR and ran the full turn. The stub hub below has a REAL claim
# registry keyed on (repo, number) with login#instance holders, and its single
# thread serializes the two claim POSTs, so exactly one worker wins PR #7; the
# other must read the 409 and take PR #8. Two workers run with SEPARATE state
# dirs (two machines: the local ledger cannot arbitrate) and distinct
# HIVE_REVIEWER_FARM_INSTANCE_HOST values (two pods reusing worker id 41).
cat >"$tmp/stub-hub.py" <<'PY'
import json
import os
import sys
import time
from http.server import BaseHTTPRequestHandler, HTTPServer

port_file, events_file, mode = sys.argv[1], sys.argv[2], sys.argv[3]
# mode "race": a real claim registry; holders are login#instance, so two
# workers sharing one login still conflict. mode "oldhub": claims always
# succeed and name the bare login, an older hive without instance-aware
# holders. The 4th argument is the claim TTL in seconds (default 1800): a
# claim nobody renews is dropped once it lapses, so another worker can take
# the item over with no operator action.
ttl = float(sys.argv[4]) if len(sys.argv) > 4 else 1800.0
# The 5th argument makes the claim endpoint answer HTTP 500 (a hive that is up
# enough to serve the lane but cannot take a claim, as during a restart): the
# first N claim POSTs fail, or every one when N is negative. Default 0.
fail_claims = int(sys.argv[5]) if len(sys.argv) > 5 else 0
# Per-item claim answers, each a comma-separated list of PR numbers from the
# environment: STUB_FAIL_NUMBERS answer the claim HTTP 500, STUB_DROP_NUMBERS
# close the connection without answering (the worker's curl reports HTTP 000,
# an unreachable endpoint), STUB_HELD_NUMBERS answer 409 held by another
# worker, STUB_WITHHELD_NUMBERS answer 409 because every verdict for the head is
# already on file. STUB_LANE_FILE, when set, is the role-work listing served instead of
# the two-row default.
def numbers(name):
    return {int(n) for n in os.environ.get(name, "").split(",") if n.strip()}
fail_numbers = numbers("STUB_FAIL_NUMBERS")
drop_numbers = numbers("STUB_DROP_NUMBERS")
held_numbers = numbers("STUB_HELD_NUMBERS")
withheld_numbers = numbers("STUB_WITHHELD_NUMBERS")
lane_file = os.environ.get("STUB_LANE_FILE", "")
# mode "hang": the claim works, then the release and the presence sign-off
# hold the connection open for this long without answering.
HANG_S = 20
claim_posts = 0
claims = {}  # (repo, number) -> [login#instance holder, expiry epoch]
LOGIN = "reviewer-login"

def drop_expired():
    now = time.time()
    for k in [k for k, v in claims.items() if v[1] <= now]:
        del claims[k]

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _json(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _event(self, kind, body):
        with open(events_file, "a", encoding="utf-8") as fh:
            fh.write(json.dumps({"kind": kind, "body": body}) + "\n")

    def do_GET(self):
        if self.path.startswith("/api/contribute/role-trust"):
            self._json(200, {"allowed": True, "role": "reviewer", "github_username": LOGIN})
        elif self.path.startswith("/api/contribute/role-work") and lane_file:
            self._event("lane", {})
            with open(lane_file, encoding="utf-8") as fh:
                self._json(200, json.load(fh))
        elif self.path.startswith("/api/contribute/role-work"):
            self._event("lane", {})
            self._json(200, {"items": [
                {"position": 1, "repo": "acme/widget", "number": 7,
                 "head_sha": "aaa", "reviewed": False},
                {"position": 2, "repo": "acme/widget", "number": 8,
                 "head_sha": "bbb", "reviewed": False},
            ]})
        else:
            self._json(404, {"error": "not found"})

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode("utf-8", "replace") if length else ""
        try:
            body = json.loads(raw)
        except ValueError:
            body = {}
        if self.path.startswith("/api/contribute/worker-presence"):
            self._event("presence", body)
            if mode == "hang" and body.get("leaving"):
                time.sleep(HANG_S)
            self._json(200, {"ok": True})
            return
        if mode == "hang" and self.path.endswith("/release"):
            # A hive that accepts the connection and never answers: the
            # sign-off must give up on its own clock, not on curl's.
            self._event("release_hung", body)
            time.sleep(HANG_S)
        if not self.path.startswith("/api/contribute/role-work"):
            self._json(404, {"error": "not found"})
            return
        global claim_posts
        if self.path.endswith("/claim"):
            asked = int(body.get("number") or 0)
            if asked in drop_numbers:
                self._event("claim_dropped", body)
                self.close_connection = True
                return
            if asked in fail_numbers:
                self._event("claim_failed", body)
                self._json(500, {"error": "claim store unavailable"})
                return
            if asked in withheld_numbers:
                self._event("conflict", body)
                self._json(409, {"ok": False, "status": "not_in_lane",
                                 "withheld_reason": "review_settled"})
                return
            if asked in held_numbers:
                self._event("conflict", body)
                self._json(409, {"ok": False, "status": "held",
                                 "held_by": LOGIN + "#pod-other-worker-1",
                                 "reason": "already claimed"})
                return
            claim_posts += 1
            if fail_claims < 0 or claim_posts <= fail_claims:
                self._event("claim_failed", body)
                self._json(500, {"error": "claim store unavailable"})
                return
        if mode == "oldhub" and self.path.endswith("/claim"):
            self._event("claim", body)
            self._json(200, {"ok": True, "status": "claimed",
                             "claim": {"holder": LOGIN,
                                       "expires_at": "2030-01-01T00:00:00Z"},
                             "claim_ttl_s": int(ttl)})
            return
        drop_expired()
        key = (body.get("repo", ""), int(body.get("number") or 0))
        holder = LOGIN + "#" + body.get("instance", "")
        if self.path.endswith("/claim"):
            self._event("claim", dict(body, holder=holder))
            owner = claims.get(key)
            if owner is None or owner[0] == holder:
                claims[key] = [holder, time.time() + ttl]
                self._json(200, {"ok": True,
                                 "status": "claimed" if owner is None else "renewed",
                                 "claim": {"holder": holder,
                                           "expires_at": "2030-01-01T00:00:00Z"},
                                 "claim_ttl_s": int(ttl)})
            else:
                self._event("conflict", dict(body, holder=holder, owner=owner[0]))
                self._json(409, {"ok": False, "status": "held", "held_by": owner[0],
                                 "reason": "already claimed by " + owner[0]})
        elif self.path.endswith("/renew"):
            owner = claims.get(key)
            if owner is not None and owner[0] == holder:
                owner[1] = time.time() + ttl
                self._json(200, {"ok": True, "status": "renewed", "claim_ttl_s": int(ttl)})
            elif owner is None:
                self._json(200, {"ok": False, "status": "not_held"})
            else:
                self._json(409, {"ok": False, "status": "held", "held_by": owner[0]})
        elif self.path.endswith("/release"):
            self._event("release", dict(body, holder=holder))
            if claims.get(key) is not None and claims[key][0] == holder:
                del claims[key]
                self._json(200, {"ok": True, "status": "released"})
            else:
                self._json(200, {"ok": False, "status": "not_held"})
        else:
            self._json(404, {"error": "not found"})

server = HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY

# The race agent waits until the hub has recorded claims from BOTH workers
# (both are then inside their turns, holding different PRs), and records
# which PR its prompt reviews.
race_agent="$tmp/race-agent.sh"
cat >"$race_agent" <<'STUB'
#!/bin/bash
for _ in $(seq 1 100); do
  n="$(grep -c '"kind": "claim"' "$RACE_EVENTS" 2>/dev/null || true)"
  [ "${n:-0}" -ge 2 ] && break
  sleep 0.1
done
printf '%s' "$1" | grep -o 'acme/widget#[0-9]*' | head -1 >>"$INVOCATIONS"
"$MARK_DELIVERED" "$1"
STUB
chmod +x "$race_agent"

race_events="$tmp/race-events.jsonl"
export RACE_EVENTS="$race_events"
rm -f "$race_events" "$tmp/race-port"
python3 -I "$tmp/stub-hub.py" "$tmp/race-port" "$race_events" race &
stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$tmp/race-port" ]] && break
  sleep 0.1
done
if [[ ! -s "$tmp/race-port" ]]; then
  bad "race stub hub did not start"
else
  race_port="$(cat "$tmp/race-port")"
  : >"$INVOCATIONS"
  rm -rf "$tmp/race-state-a/claims" "$tmp/race-state-b/claims"
  mkdir -p "$tmp/race-state-a/claims" "$tmp/race-state-b/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-a \
    HIVE_REVIEWER_FARM_STATE="$tmp/race-state-a" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$race_agent" \
    HIVE_URL="http://127.0.0.1:$race_port" \
    "$FARM" worker 41 --once >"$tmp/race-a.log" 2>&1 &
  race_a=$!
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-b \
    HIVE_REVIEWER_FARM_STATE="$tmp/race-state-b" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$race_agent" \
    HIVE_URL="http://127.0.0.1:$race_port" \
    "$FARM" worker 41 --once >"$tmp/race-b.log" 2>&1 &
  race_b=$!
  wait "$race_a" "$race_b"
  kill "$stub_pid" 2>/dev/null || true
  wait "$stub_pid" 2>/dev/null || true
  stub_pid=""
  pr7="$(grep -cx 'acme/widget#7' "$INVOCATIONS" 2>/dev/null || true)"
  pr8="$(grep -cx 'acme/widget#8' "$INVOCATIONS" 2>/dev/null || true)"
  if [[ "$pr7" == "1" && "$pr8" == "1" ]]; then
    ok "two workers on two machines review two different PRs, not one PR twice"
  else
    bad "hub race: PR#7 reviewed ${pr7:-0} time(s) and PR#8 ${pr8:-0}, want 1 each"
  fi
  if grep -q '"kind": "conflict"' "$race_events" 2>/dev/null; then
    ok "the hub refused the second worker's claim of the same PR with a conflict"
  else
    bad "the hub never answered a conflicting claim"
  fi
fi

# ── 14. an older hive that ignores the worker instance falls back ──────────
# Rollout skew: the image carries this script, the hub does not yet key claims
# on the worker instance, so its claim answer names the bare shared login and
# cannot serialize the fleet. The worker must detect that, give the useless
# claim back (it would count against the login's capacity), warn once, and
# still run the turn.
oldhub_events="$tmp/oldhub-events.jsonl"
rm -f "$oldhub_events" "$tmp/oldhub-port"
python3 -I "$tmp/stub-hub.py" "$tmp/oldhub-port" "$oldhub_events" oldhub &
stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$tmp/oldhub-port" ]] && break
  sleep 0.1
done
if [[ ! -s "$tmp/oldhub-port" ]]; then
  bad "oldhub stub hub did not start"
else
  oldhub_port="$(cat "$tmp/oldhub-port")"
  : >"$INVOCATIONS"
  rm -rf "$tmp/oldhub-state/claims"; mkdir -p "$tmp/oldhub-state/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    HIVE_REVIEWER_FARM_STATE="$tmp/oldhub-state" \
    HIVE_URL="http://127.0.0.1:$oldhub_port" \
    "$FARM" worker 42 --once >"$tmp/oldhub-w.log" 2>&1
  kill "$stub_pid" 2>/dev/null || true
  wait "$stub_pid" 2>/dev/null || true
  stub_pid=""
  if grep -q 'finished acme/widget#7' "$tmp/oldhub-w.log" \
    && [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]]; then
    ok "an instance-unaware hub still gets its review turn"
  else
    bad "an instance-unaware hub stopped the worker"
  fi
  if grep -q 'hub claim for acme/widget#7' "$tmp/oldhub-w.log" \
    && grep -q 'continuing on the local claim only' "$tmp/oldhub-w.log"; then
    ok "an instance-unaware hub is reported once with the fallback warning"
  else
    bad "the instance-unaware hub was not reported"
  fi
  if grep -q '"kind": "release"' "$oldhub_events" 2>/dev/null; then
    ok "the useless claim from an instance-unaware hub is given back"
  else
    bad "the worker kept a claim an older hub could not arbitrate"
  fi
fi

# ── 15. a dead worker's hub claim lapses and another worker takes over ─────
# The claim lifecycle: A claims, A is SIGKILLed mid-turn (no trap runs, so
# only the renewer's parent-liveness check and the hub TTL can end the
# claim), the claim lapses with the stub's 15s TTL — the floor the farm
# honours, so it renews at 5s while alive — and B, another machine sharing
# the login, claims the SAME PR and completes the review. No operator
# action, no manual cleanup.
takeover_events="$tmp/takeover-events.jsonl"
rm -f "$takeover_events" "$tmp/takeover-port"
python3 -I "$tmp/stub-hub.py" "$tmp/takeover-port" "$takeover_events" race 15 &
stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$tmp/takeover-port" ]] && break
  sleep 0.1
done
if [[ ! -s "$tmp/takeover-port" ]]; then
  bad "takeover stub hub did not start"
else
  takeover_port="$(cat "$tmp/takeover-port")"
  cat >"$tmp/sleep-agent.sh" <<'STUB'
#!/bin/bash
# A reviewer turn that outlives its worker: the worker is killed while this
# sleeps, so the claim's survival depends entirely on the renewer's parent
# check and the hub TTL.
sleep 20
STUB
  chmod +x "$tmp/sleep-agent.sh"
  : >"$INVOCATIONS"
  rm -rf "$tmp/takeover-state-a/claims" "$tmp/takeover-state-b/claims"
  mkdir -p "$tmp/takeover-state-a/claims" "$tmp/takeover-state-b/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-a \
    HIVE_REVIEWER_FARM_STATE="$tmp/takeover-state-a" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$tmp/sleep-agent.sh" \
    HIVE_URL="http://127.0.0.1:$takeover_port" \
    "$FARM" worker 51 --once >"$tmp/takeover-a.log" 2>&1 &
  takeover_a=$!
  # Wait until A actually holds the claim.
  for _ in $(seq 1 100); do
    grep -q '"kind": "claim"' "$takeover_events" 2>/dev/null && break
    sleep 0.1
  done
  kill -9 "$takeover_a" 2>/dev/null || true
  wait "$takeover_a" 2>/dev/null || true
  # The orphaned renewer stops within its 5s tick (its worker is gone), and
  # the claim itself lapses with the 15s TTL.
  sleep 17
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-c \
    HIVE_REVIEWER_FARM_STATE="$tmp/takeover-state-b" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$race_agent" \
    HIVE_URL="http://127.0.0.1:$takeover_port" \
    "$FARM" worker 51 --once >"$tmp/takeover-b.log" 2>&1
  kill "$stub_pid" 2>/dev/null || true
  wait "$stub_pid" 2>/dev/null || true
  stub_pid=""
  if grep -qx 'acme/widget#7' "$INVOCATIONS" \
    && grep -q '"instance": "pod-c-worker-51"' "$takeover_events"; then
    ok "a dead worker's claim lapses with the TTL and another worker takes the PR over"
  else
    bad "the PR stayed held (or was never retaken) after its worker died; renewer parent guard or TTL takeover is broken"
  fi
  if ! grep -q '"kind": "conflict"' "$takeover_events"; then
    ok "the takeover needed no conflict: the lapsed claim was simply gone"
  else
    bad "the takeover went through a conflict the lapsed claim should not have caused"
  fi
fi

# ── 9. the verdict client: the HTTP answer IS the delivery ─────────────────
# hivecommons/hive#25925: the reviewer wrote a request file nothing drained and
# believed it had submitted (31 requests, 0 results across 18 pods). The
# verdict is now delivered by POST and the API's answer is the completion
# signal. Each measured API outcome gets its own case, and every case asserts
# that no spool file was written.
VERDICT_SH="$TEST_DIR/hive-review-verdict.sh"
spool="$tmp/verdict-spool"

cat >"$tmp/verdict-api.py" <<'PY'
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

port_file, log_file, mode = sys.argv[1], sys.argv[2], sys.argv[3]
# Optional fixed port: the "refused, then reachable" case must start the stub
# on a port the client is ALREADY retrying against.
fixed_port = int(sys.argv[4]) if len(sys.argv) > 4 else 0
CAP = 2000
OK_ANSWER = {"ok": True, "status": "recorded", "perspective": "correctness",
             "head_sha": "abc", "recorded": True}
RATE_LIMITED = {"ok": False, "status": "rate_limited",
                "reason": "reviewer rate limit reached; raise review.external_verdicts.reviewer_limit_per_hour"}


def posts_so_far():
    try:
        with open(log_file, encoding="utf-8") as fh:
            return sum(1 for _ in fh)
    except OSError:
        return 0


def summaries(body):
    report = body.get("report")
    reports = report if isinstance(report, list) else [report]
    for r in reports:
        if not isinstance(r, dict):
            continue
        yield r.get("summary") or ""
        for f in (r.get("findings") or []):
            if isinstance(f, dict):
                yield f.get("summary") or ""


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def reply(self, code, body, headers=None):
        data = json.dumps(body).encode()
        self.send_response(code)
        for name, value in (headers or {}).items():
            self.send_header(name, value)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def reply_raw(self, code, content_type, data):
        self.send_response(code)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        # The capability probe for --defer-comment / --progressive.
        if self.path.startswith("/api/contribute/review-verdict"):
            self.reply(200, {"ok": True, "post_comment": True})
        else:
            self.reply(404, {})

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode("utf-8", "replace") if length else ""
        try:
            body = json.loads(raw)
        except ValueError:
            body = {"raw": raw}
        # What the farm's phase file (log_file + ".phase", when a case points
        # the verdict client at it) said while this POST was in flight.
        try:
            with open(log_file + ".phase", encoding="utf-8") as fh:
                phase_seen = fh.read().strip()
        except OSError:
            phase_seen = None
        with open(log_file, "a", encoding="utf-8") as fh:
            fh.write(json.dumps({"auth": self.headers.get("Authorization", ""), "body": body, "phase_seen": phase_seen}) + "\n")
        nth = posts_so_far()  # this POST included
        if mode == "html200":
            # A proxy's 200 page (login wall, maintenance page): a 2xx that is
            # NOT the route's JSON success answer.
            self.reply_raw(200, "text/html", b"<html><body>Sign in to continue</body></html>\n")
        elif mode == "json200_not_recorded":
            # JSON, 2xx, but not the route's success answer.
            self.reply(200, {"status": "up"})
        elif mode == "empty200":
            self.reply_raw(200, "text/plain", b"")
        elif mode == "always503":
            self.reply_raw(503, "text/html", b"<html><body>503 Service Unavailable</body></html>\n")
        elif mode == "503x2_then_ok":
            # A hive restarting behind its proxy: two gateway errors, then up.
            if nth <= 2:
                self.reply_raw(503, "text/html", b"<html><body>503 Service Unavailable</body></html>\n")
            else:
                self.reply(200, OK_ANSWER)
        elif mode == "429_header_then_ok":
            if nth == 1:
                self.reply(429, RATE_LIMITED, {"Retry-After": "1"})
            else:
                self.reply(200, OK_ANSWER)
        elif mode == "429_field_then_ok":
            if nth == 1:
                self.reply(429, dict(RATE_LIMITED, retry_after_s=1))
            else:
                self.reply(200, OK_ANSWER)
        elif mode == "429_bare_then_ok":
            if nth == 1:
                self.reply(429, RATE_LIMITED)
            else:
                self.reply(200, OK_ANSWER)
        elif mode == "429_long":
            self.reply(429, dict(RATE_LIMITED, retry_after_s=3600), {"Retry-After": "3600"})
        elif mode == "stale_holder":
            self.reply(409, {"ok": False, "status": "stale_holder",
                             "reason": "stale holder: the reviewer lane claim for acme/widget#9 is held by another worker of reviewer-login"})
        elif mode == "duplicate":
            self.reply(409, {"ok": False, "status": "duplicate",
                             "reason": 'a verdict for acme/widget#9 perspective "correctness" at head abc is already recorded; a repeat is refused'})
        elif mode == "red_ci":
            self.reply(409, {"ok": False, "status": "red_ci",
                             "reason": "the head is red (ci/test); the review swarm leaves it to the rework lane, so re-review when a green head exists"})
        elif mode == "summary422" and any(len(s) > CAP for s in summaries(body)):
            self.reply(422, {"ok": False, "status": "malformed",
                             "reason": "malformed verdict: summary must be at most 2000 characters"})
        elif mode == "still422":
            # The repair cannot help: the same summary refusal comes back for
            # the truncated report too, so the run must report exit 4 after
            # exactly one retry, never loop.
            self.reply(422, {"ok": False, "status": "malformed",
                             "reason": "malformed verdict: summary must be at most 2000 characters"})
        elif mode == "shape422":
            # A malformed refusal whose reason is NOT the summary cap: the
            # truncating repair must not fire (summary_refused discrimination).
            self.reply(422, {"ok": False, "status": "malformed",
                             "reason": "malformed verdict: perspective must be one of the configured names"})
        elif mode == "stalehead":
            self.reply(422, {"ok": False, "status": "stale_head",
                             "reason": "stale head: the verdict judged abc but the PR is at def; re-review the current head"})
        elif mode == "html502":
            # A proxy answer: not the hive's JSON, so no status field exists.
            self.reply_raw(502, "text/html", b"<html><body>502 Bad Gateway</body></html>\n")
        else:
            self.reply(200, OK_ANSWER)


server = HTTPServer(("127.0.0.1", fixed_port), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY

# verdict_stub <mode> — start the API stub, set $vport and reset its log.
verdict_stub() {
  local mode="$1"
  rm -f "$tmp/vport" "$tmp/vlog.jsonl"
  python3 -I "$tmp/verdict-api.py" "$tmp/vport" "$tmp/vlog.jsonl" "$mode" &
  stub_pid=$!
  local _
  for _ in $(seq 1 50); do
    [[ -s "$tmp/vport" ]] && break
    sleep 0.1
  done
  [[ -s "$tmp/vport" ]] || { bad "verdict stub ($mode) did not start"; return 1; }
  vport="$(cat "$tmp/vport")"
}

verdict_stub_stop() {
  kill "$stub_pid" 2>/dev/null || true
  wait "$stub_pid" 2>/dev/null || true
  stub_pid=""
}

# write_verdict <file> <summary> — one schema-valid perspective verdict.
write_verdict() {
  jq -cn --arg summary "$2" '{
    lane: "review-swarm", kind: "review", perspective: "correctness",
    verdict: "approve", repo: "acme/widget", number: 9, head_sha: "abc",
    summary: $summary, findings: [], prs_opened: [], beads_filed: []
  }' >"$1"
}

# run_verdict <verdict file> [VAR=value ...] — deliver one verdict against the
# stub. Prints the exit status into $vrc; stderr goes to $tmp/vstderr and the
# delivery log (one JSON line per outcome) to $vjournal. The retry bounds
# default to ONE attempt and no wait, so a case that is not about retrying
# sees exactly the POSTs its outcome needs; the retry cases pass their own.
vjournal="$tmp/vjournal.jsonl"
run_verdict() {
  local file="$1"
  shift
  rm -rf "$spool"; mkdir -p "$spool"
  : >"$vjournal"
  set +e
  env HIVE_URL="http://127.0.0.1:$vport" \
    HIVE_REVIEWER_TOKEN=verdict-token \
    HIVE_WORKER_PRESENCE=0 \
    HIVE_REVIEW_REQUEST_DIR="$spool" \
    HIVE_REVIEW_DELIVERY_LOG="$vjournal" \
    HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=1 \
    HIVE_REVIEW_VERDICT_RETRY_BASE_S=0 \
    "$@" \
    "$VERDICT_SH" --repo acme/widget --number 9 --head abc \
    --verdict-file "$file" >"$tmp/vstdout" 2>"$tmp/vstderr"
  vrc=$?
  set -e
}

# journal_is <outcome> <case> — the delivery log holds exactly one line and it
# names this outcome. The log is what the farm reads, so every outcome that
# has its own exit path must also have its own word here.
journal_is() {
  local lines word
  lines="$(wc -l <"$vjournal" | tr -d ' ')"
  word="$(jq -r '.outcome' "$vjournal" 2>/dev/null | tail -n 1)"
  if [[ "$lines" == "1" && "$word" == "$1" ]]; then
    ok "$2 is recorded as $1 in the delivery log"
  else
    bad "$2: delivery log has $lines line(s), last outcome '$word' (want one '$1')"
  fi
}

# no_spool_file <case> — the invariant every case shares.
no_spool_file() {
  local left
  left="$(ls -A "$spool" 2>/dev/null || true)"
  if [[ -z "$left" ]]; then ok "$1 writes no spool file"; else bad "$1 left spool files: $left"; fi
}

vfd="$tmp/verdict.json"
write_verdict "$vfd" "looks good"

# 9a. A completed review records with no spool file present.
if verdict_stub ok; then
  run_verdict "$vfd"
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "0" ]] && [[ "$posts" == "1" ]]; then
    ok "a verdict is recorded over HTTP with no spool file present"
  else
    bad "verdict delivery: rc=$vrc posts=$posts (want 0 and 1); $(cat "$tmp/vstderr")"
  fi
  if jq -e '.body.report.perspective == "correctness" and .body.repo == "acme/widget" and .body.head_sha == "abc"' "$tmp/vlog.jsonl" >/dev/null 2>&1; then
    ok "the recorded verdict reached the API as one POST"
  else
    bad "the API stub never saw a recorded verdict"
  fi
  no_spool_file "a recorded verdict"
  journal_is delivered "a recorded verdict"
  if jq -e '.repo == "acme/widget" and .number == 9 and .head_sha == "abc" and .perspectives == ["correctness"] and .http_code == "200" and .attempts == 1' "$vjournal" >/dev/null 2>&1; then
    ok "the delivery log names the PR, head, perspective, status and attempts"
  else
    bad "the delivery log line is incomplete: $(cat "$vjournal")"
  fi
  # Under the farm the verdict client is told where the worker's presence
  # phase lives (hivecommons/hive#26140): it reads "delivering" while the
  # verdict is being posted and is back to "reviewing" when the command ends,
  # so the worker's row can say it is delivering. Without the variable (the
  # run above) nothing is written anywhere.
  if [[ ! -e "$tmp/vlog.jsonl.phase" ]] && jq -e '.phase_seen == null' "$tmp/vlog.jsonl" >/dev/null 2>&1; then
    ok "a verdict delivered outside the farm writes no presence phase"
  else
    bad "a verdict with no phase file configured wrote one: $(cat "$tmp/vlog.jsonl.phase" 2>/dev/null)"
  fi
  rm -f "$tmp/vlog.jsonl"
  printf 'reviewing\n' >"$tmp/vlog.jsonl.phase"
  run_verdict "$vfd" HIVE_WORKER_PRESENCE_PHASE_FILE="$tmp/vlog.jsonl.phase"
  if [[ "$vrc" == "0" ]] && jq -e '.phase_seen == "delivering"' "$tmp/vlog.jsonl" >/dev/null 2>&1; then
    ok "the presence phase reads delivering while the verdict is posted"
  else
    bad "the phase during the POST was not delivering: rc=$vrc $(cat "$tmp/vlog.jsonl" 2>/dev/null)"
  fi
  if [[ "$(cat "$tmp/vlog.jsonl.phase" 2>/dev/null)" == "reviewing" ]]; then
    ok "the presence phase is back to reviewing when the verdict command ends"
  else
    bad "the phase after the verdict command is '$(cat "$tmp/vlog.jsonl.phase" 2>/dev/null)', want reviewing"
  fi
  rm -f "$tmp/vlog.jsonl.phase"
  # The review model (hivecommons/hive#29378) is set in every report, over a
  # name the agent wrote; with none configured the report is sent as written.
  if jq -es 'all(.[]; .body.report | has("review_model") | not)' "$tmp/vlog.jsonl" >/dev/null 2>&1; then
    ok "a verdict with no review model configured is sent as written"
  else
    bad "a review model appeared from nowhere: $(cat "$tmp/vlog.jsonl")"
  fi
  rm -f "$tmp/vlog.jsonl"
  jq -c '.review_model = "what-the-agent-thinks"' "$vfd" >"$tmp/verdict-named.json"
  run_verdict "$tmp/verdict-named.json" HIVE_REVIEW_MODEL=glm-5.3
  if [[ "$vrc" == "0" ]] && jq -e '.body.report.review_model == "glm-5.3" and .body.report.summary == "looks good"' "$tmp/vlog.jsonl" >/dev/null 2>&1; then
    ok "the configured review model is sent in the report"
  else
    bad "review model in one report: rc=$vrc $(cat "$tmp/vlog.jsonl" 2>/dev/null) $(cat "$tmp/vstderr")"
  fi
  rm -f "$tmp/vlog.jsonl"
  jq -cs '[.[0], (.[0] | .perspective = "security")]' "$vfd" >"$tmp/verdicts-two.json"
  env HIVE_URL="http://127.0.0.1:$vport" HIVE_REVIEWER_TOKEN=verdict-token HIVE_WORKER_PRESENCE=0 \
    HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=1 HIVE_REVIEW_MODEL=glm-5.3 \
    "$VERDICT_SH" --repo acme/widget --number 9 --head abc --verdicts-file "$tmp/verdicts-two.json" >"$tmp/vstdout" 2>"$tmp/vstderr" || true
  if jq -e '[.body.report[].review_model] == ["glm-5.3", "glm-5.3"]' "$tmp/vlog.jsonl" >/dev/null 2>&1; then
    ok "the configured review model is sent in every report of an array"
  else
    bad "review model in an array: $(cat "$tmp/vlog.jsonl" 2>/dev/null) $(cat "$tmp/vstderr")"
  fi
  verdict_stub_stop
fi

# 9a-2. Which model a review turn reports (hivecommons/hive#29378): the
# configured name, or the full id ANTHROPIC_MODEL pins for the default claude
# launch. Anything less certain is no name.
turn_model() {
  local bin="$1" cmd="$2"
  shift 2
  env -u HIVE_REVIEW_MODEL -u ANTHROPIC_MODEL -u CLAUDE_CODE_SUBAGENT_MODEL "$@" \
    bash -c 'set -euo pipefail; source "$1"; review_turn_model "$2" "$3"' _ "$TEST_DIR/lib/review-turn-env.sh" "$bin" "$cmd"
}
turn_model_is() {
  local want="$1" what="$2" got
  shift 2
  got="$(turn_model "$@")" || got="failed"
  if [[ "$got" == "$want" ]]; then ok "review model: $what"; else bad "review model: $what: got '$got', want '$want'"; fi
}
turn_model_is "" "none when nothing names it" claude ""
turn_model_is glm-5.3 "the configured name, also for a custom command" claude /x/run HIVE_REVIEW_MODEL=glm-5.3 ANTHROPIC_MODEL=claude-opus-5-5
turn_model_is claude-opus-5-5 "the id ANTHROPIC_MODEL pins" /usr/bin/claude "" 'ANTHROPIC_MODEL=claude-opus-5-5[1m]'
turn_model_is "" "none for an alias" claude "" ANTHROPIC_MODEL=opus
turn_model_is "" "none for an ARN" claude "" ANTHROPIC_MODEL=arn:aws:bedrock:us-east-1:123456789012:inference-profile/x
turn_model_is "" "none for a custom command" claude /x/run ANTHROPIC_MODEL=claude-opus-5-5
turn_model_is "" "none for another binary" codex "" ANTHROPIC_MODEL=claude-opus-5-5
turn_model_is "" "none when sub-agents run another model" claude "" ANTHROPIC_MODEL=claude-opus-5-5 CLAUDE_CODE_SUBAGENT_MODEL=claude-haiku-5-5

# 9b. A 409 duplicate at the same head is success: already recorded.
if verdict_stub duplicate; then
  run_verdict "$vfd"
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "0" ]] && [[ "$posts" == "1" ]]; then
    ok "a 409 duplicate is success, not a retry"
  else
    bad "duplicate handling: rc=$vrc posts=$posts (want 0 and 1)"
  fi
  if grep -qi 'already recorded' "$tmp/vstderr"; then
    ok "the duplicate is reported as already recorded"
  else
    bad "the duplicate was not reported as already recorded"
  fi
  no_spool_file "a duplicate"
  journal_is duplicate "a 409 duplicate"
  verdict_stub_stop
fi

# 9c. A 422 for a summary over the 2000-character cap is truncated and
#     delivered once more, never dropped. The comment keeps the full text.
long_summary="$(python3 -c 'print("s" * 2600)')"
write_verdict "$tmp/verdict-long.json" "$long_summary"
if verdict_stub summary422; then
  run_verdict "$tmp/verdict-long.json"
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "0" ]] && [[ "$posts" == "2" ]]; then
    ok "a 422 summary-too-long is truncated and delivered (one retry)"
  else
    bad "422 repair: rc=$vrc posts=$posts (want 0 and 2); $(cat "$tmp/vstderr")"
  fi
  recorded_len="$(sed -n '2p' "$tmp/vlog.jsonl" | jq -r '.body.report.summary | length')"
  if [[ "$recorded_len" =~ ^[0-9]+$ ]] && (( recorded_len <= 2000 )); then
    ok "the recorded summary fits the 2000-character cap (got $recorded_len)"
  else
    bad "the second submission's summary is $recorded_len characters, cap is 2000"
  fi
  body_len="$(sed -n '2p' "$tmp/vlog.jsonl" | jq -r '.body.body | length')"
  if (( body_len >= 2600 )); then
    ok "the review comment still carries the full untruncated text"
  else
    bad "the review body lost text: $body_len characters, want >= 2600"
  fi
  no_spool_file "a repaired verdict"
  verdict_stub_stop
fi

# 9d. red_ci is refused on purpose: reported distinctly, never retried.
if verdict_stub red_ci; then
  run_verdict "$vfd"
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "3" ]] && [[ "$posts" == "1" ]]; then
    ok "a red_ci refusal exits 3 and is not retried"
  else
    bad "red_ci handling: rc=$vrc posts=$posts (want 3 and 1)"
  fi
  if grep -q 'red_ci' "$tmp/vstderr"; then
    ok "the red_ci refusal is reported distinctly"
  else
    bad "the red_ci refusal was not reported distinctly"
  fi
  no_spool_file "a red_ci refusal"
  journal_is red_ci "a red_ci refusal"
  verdict_stub_stop
fi

# 9e. An unreachable hive is exit 1 with the reason on stderr: a transport
#     failure must never read as a delivered verdict (and never as exit 4).
rm -rf "$spool"; mkdir -p "$spool"
set +e
: >"$vjournal"
env HIVE_URL="http://127.0.0.1:1" \
  HIVE_REVIEWER_TOKEN=verdict-token \
  HIVE_WORKER_PRESENCE=0 \
  HIVE_REVIEW_REQUEST_DIR="$spool" \
  HIVE_REVIEW_DELIVERY_LOG="$vjournal" \
  HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=2 \
  HIVE_REVIEW_VERDICT_RETRY_BASE_S=0 \
  "$VERDICT_SH" --repo acme/widget --number 9 --head abc \
  --verdict-file "$vfd" >"$tmp/vstdout" 2>"$tmp/vstderr"
unreach_rc=$?
set -e
if [[ "$unreach_rc" == "1" ]]; then
  ok "an unreachable hive exits 1"
else
  bad "an unreachable hive exited $unreach_rc (want 1)"
fi
if grep -q 'could not reach' "$tmp/vstderr"; then
  ok "the unreachable hive is reported on stderr"
else
  bad "the unreachable hive was not reported: $(cat "$tmp/vstderr")"
fi
no_spool_file "an unreachable hive"
journal_is unreachable "an unreachable hive"
if grep -q 'gave up after 2 attempt' "$tmp/vstderr" &&
  [[ "$(grep -c 'holding the verdict and sending it again' "$tmp/vstderr")" == "1" ]]; then
  ok "an unreachable hive is retried up to the attempt bound, then given up"
else
  bad "an unreachable hive was not retried to its bound: $(cat "$tmp/vstderr")"
fi

# 9f. A 422 that survives the one truncating repair is exit 4 after exactly
#     two POSTs: reported distinctly, never looped.
if verdict_stub still422; then
  run_verdict "$tmp/verdict-long.json"
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "4" ]] && [[ "$posts" == "2" ]]; then
    ok "a 422 that survives the repair exits 4 after one retry"
  else
    bad "still-malformed handling: rc=$vrc posts=$posts (want 4 and 2)"
  fi
  if grep -q 'NOT DELIVERED (malformed' "$tmp/vstderr"; then
    ok "the surviving 422 is reported as malformed"
  else
    bad "the surviving 422 was not reported distinctly: $(cat "$tmp/vstderr")"
  fi
  no_spool_file "a still-malformed verdict"
  journal_is malformed "a 422 that survives the repair"
  verdict_stub_stop
fi

# 9g. A 422 whose reason is NOT the summary cap must NOT trigger the
#     truncating retry: exactly one POST, exit 4. The summary_refused
#     discrimination is load-bearing.
if verdict_stub shape422; then
  run_verdict "$vfd"
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "4" ]] && [[ "$posts" == "1" ]]; then
    ok "a non-summary 422 is reported, never retried"
  else
    bad "non-summary 422 handling: rc=$vrc posts=$posts (want 4 and 1)"
  fi
  if grep -q 'NOT DELIVERED (malformed' "$tmp/vstderr"; then
    ok "the non-summary 422 is reported as malformed"
  else
    bad "the non-summary 422 was not reported distinctly: $(cat "$tmp/vstderr")"
  fi
  no_spool_file "a non-summary 422 refusal"
  verdict_stub_stop
fi

# 9g2. A stale_head refusal is a head mismatch, not a malformed report: exit 1
#      with its own message naming the remedy.
if verdict_stub stalehead; then
  run_verdict "$vfd"
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "1" ]] && [[ "$posts" == "1" ]]; then
    ok "a stale_head refusal exits 1 and is not retried"
  else
    bad "stale_head handling: rc=$vrc posts=$posts (want 1 and 1)"
  fi
  if grep -q 're-review the current head' "$tmp/vstderr"; then
    ok "the stale_head refusal names the remedy"
  else
    bad "the stale_head remedy was not named: $(cat "$tmp/vstderr")"
  fi
  no_spool_file "a stale_head refusal"
  journal_is stale_head "a stale_head refusal"
  verdict_stub_stop
fi

# 9h. A non-JSON error body (a proxy's HTML 502 page) is exit 1 with a message
#     on stderr once its retries (here: one attempt) are spent. Regression: response_status' jq parse error used to kill the
#     script under set -e with exit 4 and an EMPTY stderr, so a transport
#     failure read as a malformed report.
if verdict_stub html502; then
  run_verdict "$vfd"
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "1" ]] && [[ "$posts" == "1" ]]; then
    ok "a non-JSON error body exits 1"
  else
    bad "non-JSON body handling: rc=$vrc posts=$posts (want 1 and 1)"
  fi
  if grep -q 'NOT DELIVERED' "$tmp/vstderr" && [[ -s "$tmp/vstderr" ]]; then
    ok "a non-JSON error body is reported on stderr"
  else
    bad "a non-JSON error body produced no diagnosis (rc=$vrc): $(cat "$tmp/vstderr")"
  fi
  no_spool_file "a non-JSON error body"
  journal_is unreachable "a 502 gateway page"
  verdict_stub_stop
fi

# 9i. A 2xx is a delivery only when the body is the route's JSON success
#     answer (hivecommons/hive#25963). A proxy's 200 HTML page, a 200 with
#     some other JSON, and a 200 with no body all used to read as recorded.
for not_recorded in html200 json200_not_recorded empty200; do
  if verdict_stub "$not_recorded"; then
    run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=3
    posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
    if [[ "$vrc" == "1" ]] && [[ "$posts" == "1" ]]; then
      ok "a 200 that is not the route's success answer ($not_recorded) exits 1 and is not retried"
    else
      bad "$not_recorded handling: rc=$vrc posts=$posts (want 1 and 1); $(cat "$tmp/vstderr")"
    fi
    if grep -q 'NOT DELIVERED' "$tmp/vstderr" && grep -q 'HTTP 200' "$tmp/vstderr"; then
      ok "the $not_recorded answer is reported as not delivered with its status"
    else
      bad "the $not_recorded answer was not diagnosed: $(cat "$tmp/vstderr")"
    fi
    journal_is refused "a 200 that is not the success answer ($not_recorded)"
    verdict_stub_stop
  fi
done

# 9j. A hive restarting behind its proxy: two 503 pages, then up. The finished
#     verdict is held and delivered inside the retry bound, not discarded.
if verdict_stub 503x2_then_ok; then
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=5
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "0" ]] && [[ "$posts" == "3" ]]; then
    ok "a verdict refused twice with 503 is delivered on the third attempt"
  else
    bad "5xx retry: rc=$vrc posts=$posts (want 0 and 3); $(cat "$tmp/vstderr")"
  fi
  journal_is delivered "a verdict delivered after two 503s"
  if jq -e '.attempts == 3' "$vjournal" >/dev/null 2>&1; then
    ok "the delivery log counts the attempts the delivery took"
  else
    bad "the delivery log attempt count is wrong: $(cat "$vjournal")"
  fi
  verdict_stub_stop
fi

# 9k. The retry is bounded: a hive that never comes back costs exactly the
#     configured attempts, then exit 1 with the bound named.
if verdict_stub always503; then
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=3
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "1" ]] && [[ "$posts" == "3" ]]; then
    ok "a hive that stays down costs exactly the attempt bound, then exits 1"
  else
    bad "retry bound: rc=$vrc posts=$posts (want 1 and 3); $(cat "$tmp/vstderr")"
  fi
  if grep -q 'gave up after 3 attempt' "$tmp/vstderr"; then
    ok "the exhausted retry names how many attempts were made"
  else
    bad "the exhausted retry did not name its bound: $(cat "$tmp/vstderr")"
  fi
  journal_is unreachable "a hive that stays down"

  # The wait budget bounds the same loop from the other side: a backoff that
  # would pass it ends the run before the wait, whatever attempts remain.
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=5 \
    HIVE_REVIEW_VERDICT_RETRY_BASE_S=30 HIVE_REVIEW_VERDICT_RETRY_BUDGET_S=10
  posts_after="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "1" ]] && (( posts_after - posts == 1 )) && grep -q 'wait budget' "$tmp/vstderr"; then
    ok "a backoff that would pass the wait budget ends the run without waiting"
  else
    bad "wait budget: rc=$vrc posts=$((posts_after - posts)) (want 1 and 1); $(cat "$tmp/vstderr")"
  fi

  # The backoff doubles from the base and stops at the cap.
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=4 \
    HIVE_REVIEW_VERDICT_RETRY_BASE_S=1 HIVE_REVIEW_VERDICT_RETRY_CAP_S=2
  waits="$(sed -n 's/.*sending it again in \([0-9]*\)s$/\1/p' "$tmp/vstderr" | tr '\n' ' ')"
  if [[ "$waits" == "1 2 2 " ]]; then
    ok "the backoff doubles from the base and stops at the cap"
  else
    bad "backoff waits were '$waits' (want '1 2 2 ')"
  fi

  # A mistyped knob falls back to its default instead of breaking the loop.
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=lots \
    HIVE_REVIEW_VERDICT_RETRY_BASE_S=soon HIVE_REVIEW_VERDICT_RETRY_BUDGET_S=0
  if [[ "$vrc" == "1" ]] && grep -q 'next wait of 5s would pass the 0s wait budget' "$tmp/vstderr"; then
    ok "a non-numeric retry knob falls back to its default"
  else
    bad "non-numeric knobs: rc=$vrc; $(cat "$tmp/vstderr")"
  fi
  verdict_stub_stop
fi

# 9l. Connection refused, then the hive comes back: the client is already
#     retrying against a port nothing listens on when the stub starts there.
free_port="$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')"
rm -rf "$spool"; mkdir -p "$spool"
: >"$vjournal"
rm -f "$tmp/vport" "$tmp/vlog.jsonl"
env HIVE_URL="http://127.0.0.1:$free_port" \
  HIVE_REVIEWER_TOKEN=verdict-token \
  HIVE_WORKER_PRESENCE=0 \
  HIVE_REVIEW_REQUEST_DIR="$spool" \
  HIVE_REVIEW_DELIVERY_LOG="$vjournal" \
  HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=30 \
  HIVE_REVIEW_VERDICT_RETRY_BASE_S=1 \
  HIVE_REVIEW_VERDICT_RETRY_CAP_S=1 \
  "$VERDICT_SH" --repo acme/widget --number 9 --head abc \
  --verdict-file "$vfd" >"$tmp/vstdout" 2>"$tmp/vstderr" &
refused_pid=$!
# Start the hive only once the client has been refused at least once.
for _ in $(seq 1 100); do
  grep -q 'could not be reached on attempt 1/' "$tmp/vstderr" 2>/dev/null && break
  sleep 0.1
done
python3 -I "$tmp/verdict-api.py" "$tmp/vport" "$tmp/vlog.jsonl" ok "$free_port" &
stub_pid=$!
set +e
wait "$refused_pid"
vrc=$?
set -e
posts="$(wc -l <"$tmp/vlog.jsonl" 2>/dev/null | tr -d ' ')"
if [[ "$vrc" == "0" ]] && [[ "$posts" == "1" ]] && grep -q 'could not be reached on attempt 1/' "$tmp/vstderr"; then
  ok "a refused connection is waited out and the verdict delivered when the hive returns"
else
  bad "refused-then-up: rc=$vrc posts=${posts:-0} (want 0 and 1); $(cat "$tmp/vstderr")"
fi
journal_is delivered "a verdict delivered after a refused connection"
verdict_stub_stop

# 9m. A 429 holds the verdict for the wait the hive names and redelivers it.
#     The base backoff is 0 in these cases, so a wait of 1s can only have come
#     from the hive's answer: the Retry-After header, or retry_after_s when
#     the header is absent. A 429 that names neither falls back to the backoff.
for limited in 429_header_then_ok:1 429_field_then_ok:1 429_bare_then_ok:0; do
  limited_mode="${limited%%:*}"; limited_wait="${limited##*:}"
  if verdict_stub "$limited_mode"; then
    run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=3
    posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
    if [[ "$vrc" == "0" ]] && [[ "$posts" == "2" ]]; then
      ok "a 429 ($limited_mode) is held and redelivered"
    else
      bad "$limited_mode: rc=$vrc posts=$posts (want 0 and 2); $(cat "$tmp/vstderr")"
    fi
    if grep -q "rate limiting this reviewer (HTTP 429) on attempt 1/3; holding the verdict and sending it again in ${limited_wait}s" "$tmp/vstderr"; then
      ok "the 429 wait ($limited_mode) is ${limited_wait}s, the wait the hive named"
    else
      bad "$limited_mode waited the wrong time: $(cat "$tmp/vstderr")"
    fi
    journal_is delivered "a verdict delivered after a 429 ($limited_mode)"
    verdict_stub_stop
  fi
done

# 9n. A Retry-After longer than the wait budget is not slept through: the run
#     ends at once, reports rate_limited, and says the verdict file is kept.
if verdict_stub 429_long; then
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=5 HIVE_REVIEW_VERDICT_RETRY_BUDGET_S=60
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "1" ]] && [[ "$posts" == "1" ]]; then
    ok "a Retry-After past the wait budget exits 1 without sleeping through it"
  else
    bad "long Retry-After: rc=$vrc posts=$posts (want 1 and 1)"
  fi
  if grep -q 'NOT DELIVERED (rate_limited' "$tmp/vstderr" && grep -q 'next wait of 3600s would pass the 60s wait budget' "$tmp/vstderr" &&
    grep -q 'verdict file is untouched' "$tmp/vstderr"; then
    ok "the rate limit is reported distinctly, with the wait it asked for"
  else
    bad "the rate limit was not reported distinctly: $(cat "$tmp/vstderr")"
  fi
  journal_is rate_limited "a 429 past the wait budget"
  verdict_stub_stop
fi

# 9o. stale_holder is the hive's decision, like red_ci: distinct, exit 1, and
#     never retried even with attempts to spare.
if verdict_stub stale_holder; then
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=5
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "1" ]] && [[ "$posts" == "1" ]] && grep -q 'NOT DELIVERED (stale_holder' "$tmp/vstderr"; then
    ok "a stale_holder refusal exits 1, is reported distinctly and is not retried"
  else
    bad "stale_holder handling: rc=$vrc posts=$posts (want 1 and 1); $(cat "$tmp/vstderr")"
  fi
  journal_is stale_holder "a stale_holder refusal"
  verdict_stub_stop
fi

# 9p. The hive's other decisions are not retried either, with attempts to
#     spare: a duplicate stays one POST and success, red_ci one POST and exit 3.
if verdict_stub duplicate; then
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=5
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "0" ]] && [[ "$posts" == "1" ]]; then ok "a duplicate is not retried when retries are enabled"; else bad "duplicate with retries: rc=$vrc posts=$posts"; fi
  verdict_stub_stop
fi
if verdict_stub red_ci; then
  run_verdict "$vfd" HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=5
  posts="$(wc -l <"$tmp/vlog.jsonl" | tr -d ' ')"
  if [[ "$vrc" == "3" ]] && [[ "$posts" == "1" ]]; then ok "red_ci is not retried when retries are enabled"; else bad "red_ci with retries: rc=$vrc posts=$posts"; fi
  verdict_stub_stop
fi

# 9q. Without HIVE_REVIEW_DELIVERY_LOG the client writes no log anywhere: the
#     log is the farm's per-turn file, not a side effect for every caller.
if verdict_stub ok; then
  run_verdict "$vfd" HIVE_REVIEW_DELIVERY_LOG=
  if [[ "$vrc" == "0" ]] && [[ ! -s "$vjournal" ]]; then
    ok "no delivery log is written unless the caller names one"
  else
    bad "a delivery log was written without being asked for (rc=$vrc)"
  fi
  verdict_stub_stop
fi

# ── 10. the spool cannot be used from a farm turn ─────────────────────────
# The farm hard-disables the spool shim and watches a private spool dir, so a
# turn that writes a request file instead of POSTing FAILS instead of
# reporting success.
request_target="$tmp/refused-spool"
rm -rf "$request_target"; mkdir -p "$request_target"
set +e
env HIVE_REVIEW_SPOOL_DISABLED=1 \
  HIVE_REVIEW_REQUEST_DIR="$request_target" \
  "$TEST_DIR/hive-review.sh" 9 --repo acme/widget --comment --body "x" \
  >/dev/null 2>"$tmp/spoolrefuse.err"
refuse_rc=$?
set -e
if [[ "$refuse_rc" == "2" ]] && [[ -z "$(ls -A "$request_target")" ]]; then
  ok "the spool shim refuses instead of writing an undrained request"
else
  bad "the spool shim wrote a request (rc=$refuse_rc, files: $(ls -A "$request_target"))"
fi
if grep -q 'hive-review-verdict.sh' "$tmp/spoolrefuse.err"; then
  ok "the refusal names the path that does deliver"
else
  bad "the refusal did not name hive-review-verdict.sh"
fi

spool_agent="$tmp/spool-agent.sh"
cat >"$spool_agent" <<'STUB'
#!/bin/bash
echo INVOKED >>"$INVOCATIONS"
# Simulate a reviewer that wrote a request file instead of POSTing a verdict.
printf '{"repo":"acme/widget"}' >"${HIVE_REVIEW_REQUEST_DIR}/agent-fake.json"
STUB
chmod +x "$spool_agent"
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims" "$tmp/state/review-spool"; mkdir -p "$tmp/state/claims"
set +e
HIVE_REVIEWER_FARM_AGENT_CMD="$spool_agent" \
  "$FARM" worker 91 --once >"$tmp/w91.log" 2>&1
spool_turn_rc=$?
set -e
if grep -q 'DELIVERY FAILED' "$tmp/w91.log"; then
  ok "a turn that spooled its verdict is reported as a delivery failure"
else
  bad "a spooled verdict was reported as success"
fi
if ! grep -q 'finished acme/widget#7' "$tmp/w91.log"; then
  ok "a spooled verdict is never counted as a finished turn"
else
  bad "the worker logged a finished turn for a spooled verdict"
fi
if ! "$CLAIM" list | grep -q 'acme_widget_7'; then
  ok "a failed delivery releases the claim so the PR is offered again"
else
  bad "a failed delivery kept the claim (rc=$spool_turn_rc)"
fi
if grep -q 'hive-review-verdict.sh' "$tmp/w91.log"; then
  ok "the delivery-failure log names the delivery path to use"
else
  bad "the delivery-failure log did not name hive-review-verdict.sh"
fi

# ── 11. the farm verifies delivery itself ──────────────────────────────────
# hivecommons/hive#25963: worker_once looked only at the agent's exit status,
# and the verdict client's refusals are seen only by the agent. An agent that
# exited 0 after a refused or unreachable POST was logged as finished and its
# hub claim released as completed. The farm now reads the per-turn delivery
# log the client writes. These cases run against the stub hub so the release
# outcome the hub records is asserted too.

# hub_stub <events file> [ttl] [failing claims] [mode] — start stub-hub.py (in
# race mode unless one is named) and set $hub_port.
hub_stub() {
  rm -f "$tmp/hub-port" "$1"
  python3 -I "$tmp/stub-hub.py" "$tmp/hub-port" "$1" "${4:-race}" "${2:-1800}" "${3:-0}" &
  stub_pid=$!
  local _
  for _ in $(seq 1 50); do
    [[ -s "$tmp/hub-port" ]] && break
    sleep 0.1
  done
  [[ -s "$tmp/hub-port" ]] || { bad "stub hub did not start"; return 1; }
  hub_port="$(cat "$tmp/hub-port")"
}

hub_stub_stop() {
  kill "$stub_pid" 2>/dev/null || true
  wait "$stub_pid" 2>/dev/null || true
  stub_pid=""
}

# hub_worker <id> <state dir> <agent> <log> [VAR=value ...] — one --once worker
# against the stub hub, with the DEFAULT claim policy (no local fallback).
hub_worker() {
  local id="$1" state="$2" agent="$3" out="$4"
  shift 4
  mkdir -p "$state/claims"
  set +e
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-d \
    HIVE_REVIEWER_FARM_STATE="$state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$agent" \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$@" \
    "$FARM" worker "$id" --once >"$out" 2>&1
  set -e
}

# release_outcome <events file> — the outcome word of the last release.
release_outcome() {
  jq -r 'select(.kind == "release") | .body.outcome // ""' "$1" 2>/dev/null | tail -n 1
}

# An agent that exits 0 and delivers nothing: it never ran the verdict client.
silent_agent="$tmp/silent-agent.sh"
cat >"$silent_agent" <<'STUB'
#!/bin/bash
echo INVOKED >>"$INVOCATIONS"
exit 0
STUB
chmod +x "$silent_agent"

# An agent that runs the REAL verdict client against the verdict stub and then
# exits 0 whatever the client answered, as a reviewer that ignores (or
# misreports) the exit status does. The farm strips the reviewer token from
# the agent's environment, so the stub supplies the one the client reads.
real_client_agent="$tmp/real-client-agent.sh"
cat >"$real_client_agent" <<'STUB'
#!/bin/bash
echo INVOKED >>"$INVOCATIONS"
jq -cn '{lane: "review-swarm", kind: "review", perspective: "correctness",
  verdict: "approve", repo: "acme/widget", number: 7, head_sha: "aaa",
  summary: "looks good", findings: [], prs_opened: [], beads_filed: []}' >"$AGENT_VERDICT_FILE"
HIVE_URL="$AGENT_VERDICT_URL" HIVE_REVIEWER_TOKEN=verdict-token HIVE_WORKER_PRESENCE=0 \
  HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=1 HIVE_REVIEW_VERDICT_RETRY_BASE_S=0 \
  "$AGENT_VERDICT_SH" --repo acme/widget --number 7 --verdict-file "$AGENT_VERDICT_FILE" >/dev/null 2>&1
exit 0
STUB
chmod +x "$real_client_agent"
export AGENT_VERDICT_SH="$VERDICT_SH" AGENT_VERDICT_FILE="$tmp/agent-verdict.json"

# An agent that writes the delivery-log lines a case names (one JSON object
# per line in $AGENT_JOURNAL_LINES) and exits with $AGENT_RC.
journal_agent="$tmp/journal-agent.sh"
cat >"$journal_agent" <<'STUB'
#!/bin/bash
echo INVOKED >>"$INVOCATIONS"
printf '%s\n' "$AGENT_JOURNAL_LINES" >>"$HIVE_REVIEW_DELIVERY_LOG"
exit "${AGENT_RC:-0}"
STUB
chmod +x "$journal_agent"

d_events="$tmp/delivery-events.jsonl"
d_state="$tmp/delivery-state"

# 11a. The real client delivers and the hub is told the turn completed.
if verdict_stub ok; then
  verdict_pid="$stub_pid"
  export AGENT_VERDICT_URL="http://127.0.0.1:$vport"
  if hub_stub "$d_events"; then
    rm -rf "$d_state"
    hub_worker 95 "$d_state" "$real_client_agent" "$tmp/d-ok.log"
    if grep -q 'finished acme/widget#7' "$tmp/d-ok.log" && [[ "$(release_outcome "$d_events")" == "completed" ]]; then
      ok "a turn whose verdict the client delivered is finished and released as completed"
    else
      bad "a delivered turn was not finished/completed (outcome '$(release_outcome "$d_events")'): $(cat "$tmp/d-ok.log")"
    fi
    hub_stub_stop

    # 11b. The SAME worker id, next turn, agent exits 0 and delivers nothing.
    #      The earlier turn's delivery must not count: the log starts empty.
    if hub_stub "$d_events"; then
      # Only the local claim is cleared: the worker's delivery log from 11a,
      # with its delivered line for this PR, is still on disk.
      rm -rf "$d_state/claims"; mkdir -p "$d_state/claims"
      hub_worker 95 "$d_state" "$silent_agent" "$tmp/d-silent.log"
      if grep -q 'NOT DELIVERED for acme/widget#7' "$tmp/d-silent.log" && grep -q 'the agent exited 0' "$tmp/d-silent.log"; then
        ok "an agent that exits 0 with nothing delivered is logged as not delivered"
      else
        bad "a silent turn was not reported as undelivered: $(cat "$tmp/d-silent.log")"
      fi
      if ! grep -q 'finished acme/widget#7' "$tmp/d-silent.log"; then
        ok "an undelivered turn is never logged as finished"
      else
        bad "an undelivered turn was logged as finished"
      fi
      if [[ "$(release_outcome "$d_events")" == "not_delivered" ]] && ! jq -e 'select(.kind == "release") | select(.body.outcome == "completed")' "$d_events" >/dev/null 2>&1; then
        ok "an undelivered turn releases the hub claim as not_delivered, never completed"
      else
        bad "an undelivered turn was released as '$(release_outcome "$d_events")'"
      fi
      if ! HIVE_REVIEWER_FARM_STATE="$d_state" "$CLAIM" list | grep -q 'acme_widget_7'; then
        ok "an undelivered turn releases the local claim so the PR is offered again"
      else
        bad "an undelivered turn kept its local claim"
      fi
      hub_stub_stop
    fi
  fi
  stub_pid="$verdict_pid"
  verdict_stub_stop
fi

# 11c. The real client is refused (red_ci) and the agent exits 0 anyway: the
#      farm names the client's own outcome and does not call the turn finished.
if verdict_stub red_ci; then
  verdict_pid="$stub_pid"
  export AGENT_VERDICT_URL="http://127.0.0.1:$vport"
  if hub_stub "$d_events"; then
    rm -rf "$d_state"
    hub_worker 96 "$d_state" "$real_client_agent" "$tmp/d-red.log"
    if grep -q 'NOT DELIVERED for acme/widget#7' "$tmp/d-red.log" && grep -q 'last outcome: red_ci' "$tmp/d-red.log" &&
      ! grep -q 'finished acme/widget#7' "$tmp/d-red.log" && [[ "$(release_outcome "$d_events")" == "not_delivered" ]]; then
      ok "a refused verdict behind an exit-0 agent is not delivered, and the log names the refusal"
    else
      bad "a refused verdict was not reported (outcome '$(release_outcome "$d_events")'): $(cat "$tmp/d-red.log")"
    fi
    hub_stub_stop
  fi
  stub_pid="$verdict_pid"
  verdict_stub_stop
fi

# 11d-h run on the file seams (local claim only): they are about how the farm
# reads the delivery log, not about the hub.
journal_case() { # $1=worker id, $2=log, $3=journal lines, $4=agent rc
  : >"$INVOCATIONS"
  rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
  set +e
  AGENT_JOURNAL_LINES="$3" AGENT_RC="${4:-0}" HIVE_REVIEWER_FARM_AGENT_CMD="$journal_agent" \
    "$FARM" worker "$1" --once >"$2" 2>&1
  set -e
}
line_ok_correctness='{"outcome":"delivered","repo":"acme/widget","number":7,"perspectives":["correctness"]}'
line_dup_security='{"outcome":"duplicate","repo":"Acme/Widget","number":7,"perspectives":["security"]}'
line_refused_security='{"outcome":"unreachable","repo":"acme/widget","number":7,"perspectives":["security"]}'
line_refused_correctness='{"outcome":"malformed","repo":"acme/widget","number":7,"perspectives":["correctness"]}'
line_other_pr='{"outcome":"delivered","repo":"acme/widget","number":999,"perspectives":["correctness"]}'

# 11d. One perspective delivered, another not: coverage is incomplete.
journal_case 97 "$tmp/d-partial.log" "$line_ok_correctness"$'\n'"$line_refused_security"
if grep -q 'NOT DELIVERED for acme/widget#7: 1 verdict call(s) were delivered but 1 were not (last outcome: unreachable)' "$tmp/d-partial.log" &&
  ! grep -q 'finished acme/widget#7' "$tmp/d-partial.log"; then
  ok "a turn that delivered one perspective and lost another is not finished"
else
  bad "a partially delivered turn was not reported: $(cat "$tmp/d-partial.log")"
fi

# 11e. A refused call the agent then repaired and delivered is made good, and
#      a duplicate counts as delivered (repo names compare case-insensitively).
journal_case 97 "$tmp/d-repaired.log" "$line_refused_correctness"$'\n'"$line_ok_correctness"$'\n'"$line_dup_security"
if grep -q 'finished acme/widget#7' "$tmp/d-repaired.log" && ! grep -q 'NOT DELIVERED' "$tmp/d-repaired.log"; then
  ok "a failed call that a later delivery of the same perspective made good does not fail the turn"
else
  bad "a repaired delivery failed the turn: $(cat "$tmp/d-repaired.log")"
fi

# 11f. A failure AFTER the delivery of the same perspective is not made good
#      by it: order matters.
journal_case 97 "$tmp/d-order.log" "$line_ok_correctness"$'\n'"$line_refused_correctness"
if grep -q 'NOT DELIVERED for acme/widget#7' "$tmp/d-order.log"; then
  ok "a failure after a delivery is not made good by the earlier delivery"
else
  bad "an earlier delivery hid a later failure: $(cat "$tmp/d-order.log")"
fi

# 11g. A delivery for ANOTHER pull request, or a line that is not JSON, proves
#      nothing about this turn.
journal_case 97 "$tmp/d-other.log" "$line_other_pr"$'\n''not json at all'
if grep -q 'NOT DELIVERED for acme/widget#7' "$tmp/d-other.log" && grep -q 'recorded no delivered verdict' "$tmp/d-other.log"; then
  ok "a delivery recorded for another PR does not finish this turn"
else
  bad "another PR's delivery finished this turn: $(cat "$tmp/d-other.log")"
fi

# 11h. An agent that FAILED keeps the failed outcome even when a perspective
#      was delivered: the farm cannot know the set was complete.
journal_case 97 "$tmp/d-agentfail.log" "$line_ok_correctness" 3
if grep -q 'reviewer turn failed for acme/widget#7 (outcome failed; 1 verdict call(s) delivered)' "$tmp/d-agentfail.log" &&
  ! grep -q 'finished acme/widget#7' "$tmp/d-agentfail.log"; then
  ok "a failed agent turn stays failed and reports what was delivered"
else
  bad "a failed agent turn was misreported: $(cat "$tmp/d-agentfail.log")"
fi

# ── 12. the hub claim fails closed ─────────────────────────────────────────
# hivecommons/hive#25963: when the claim endpoint could not be relied on the
# worker ran the review on the local ledger alone. Each pod has its own
# ledger, so 20 pods restarting while the hive answered 500 produced 11
# local-only claims and 7 simultaneous reviews of one head. Without the
# explicit single-machine opt-in, no confirmed hub claim means no turn.
c_events="$tmp/claim-events.jsonl"
c_state="$tmp/claim-state"

# 12a. The claim endpoint answers 500: no agent turn, the local claim is given
#      back, and the log says why.
if hub_stub "$c_events" 1800 -1; then
  : >"$INVOCATIONS"
  rm -rf "$c_state"
  hub_worker 61 "$c_state" "$lane_agent" "$tmp/c-500.log"
  if [[ ! -s "$INVOCATIONS" ]] && grep -q 'could not claim acme/widget#7: the claim endpoint answered HTTP 500; not starting the review without a confirmed hub claim' "$tmp/c-500.log"; then
    ok "a claim endpoint answering 500 starts no agent turn"
  else
    bad "a 500 claim still ran a turn ($(wc -l <"$INVOCATIONS" | tr -d ' ') invocation(s)): $(cat "$tmp/c-500.log")"
  fi
  if ! HIVE_REVIEWER_FARM_STATE="$c_state" "$CLAIM" list | grep -q 'acme_widget_7'; then
    ok "an unconfirmed hub claim gives the local claim back"
  else
    bad "an unconfirmed hub claim kept the local claim"
  fi
  # Both rows are tried (one unconfirmed row is no reason to wait on it), the
  # pass then reports that it confirmed nothing, and with the per-pass limit
  # at 1 the pass stops after the first row.
  if [[ "$(grep -c '"kind": "claim_failed"' "$c_events")" == "2" ]] &&
    grep -q 'could not claim acme/widget#7: .*trying the next candidate' "$tmp/c-500.log" &&
    grep -q 'confirmed no hub claim this pass (2 unconfirmed)' "$tmp/c-500.log"; then
    ok "an unconfirmed claim moves on to the next row, and a pass that confirmed none says so"
  else
    bad "the worker tried $(grep -c '"kind": "claim_failed"' "$c_events") claims in one pass (want 2): $(cat "$tmp/c-500.log")"
  fi
  rm -f "$c_events"; rm -rf "$c_state"
  hub_worker 61 "$c_state" "$lane_agent" "$tmp/c-500-one.log" HIVE_LANE_CLAIM_PASS_TRIES=1
  if [[ "$(grep -c '"kind": "claim_failed"' "$c_events")" == "1" ]] &&
    grep -q 'not asking for another row this pass' "$tmp/c-500-one.log" && [[ ! -s "$INVOCATIONS" ]]; then
    ok "a pass spends no more unconfirmed claims than HIVE_LANE_CLAIM_PASS_TRIES"
  else
    bad "the per-pass claim limit was not kept ($(grep -c '"kind": "claim_failed"' "$c_events") claims, want 1): $(cat "$tmp/c-500-one.log")"
  fi

  # 12b. The single-machine opt-in still runs the turn on the local claim.
  : >"$INVOCATIONS"
  rm -rf "$c_state"
  hub_worker 61 "$c_state" "$lane_agent" "$tmp/c-optin.log" HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1
  if [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]] && grep -q 'falling back to the local claim only because HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1' "$tmp/c-optin.log"; then
    ok "the single-machine opt-in still reviews on the local claim, and says so"
  else
    bad "the opt-in fallback did not run the turn: $(cat "$tmp/c-optin.log")"
  fi

  # 12c. The retry backoff is jittered: with a 0s base and 0..3s of jitter,
  #      seven consecutive waits are all inside the bound and not all equal.
  : >"$INVOCATIONS"
  rm -rf "$c_state"; mkdir -p "$c_state/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-d \
    HIVE_REVIEWER_FARM_STATE="$c_state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
    HIVE_REVIEWER_FARM_CLAIM_RETRY_SEC=0 \
    HIVE_REVIEWER_FARM_CLAIM_RETRY_JITTER_SEC=3 \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 62 >"$tmp/c-jitter.log" 2>&1 &
  jitter_pid=$!
  for _ in $(seq 1 400); do
    [[ "$(grep -c 'retrying the claim in' "$tmp/c-jitter.log" 2>/dev/null || true)" -ge 7 ]] && break
    sleep 0.1
  done
  kill "$jitter_pid" 2>/dev/null || true
  wait "$jitter_pid" 2>/dev/null || true
  jitter_waits="$(sed -n 's/.*retrying the claim in \([0-9]*\)s .*/\1/p' "$tmp/c-jitter.log" | head -7)"
  jitter_n="$(printf '%s\n' "$jitter_waits" | grep -c . || true)"
  jitter_max="$(printf '%s\n' "$jitter_waits" | sort -n | tail -n 1)"
  jitter_distinct="$(printf '%s\n' "$jitter_waits" | sort -u | grep -c . || true)"
  if [[ "$jitter_n" == "7" ]] && (( jitter_max <= 3 )) && (( jitter_distinct > 1 )) && [[ ! -s "$INVOCATIONS" ]]; then
    ok "the claim retry waits are jittered inside their bound and start no turn"
  else
    bad "claim retry jitter: $jitter_n waits, max ${jitter_max:-none}, $jitter_distinct distinct: $(printf '%s' "$jitter_waits" | tr '\n' ' ')"
  fi
  hub_stub_stop
fi

# 12d. The claim endpoint is unreachable (gate and lane come from the file
#      seams, the hub is port 1): same refusal, no turn.
: >"$INVOCATIONS"
rm -rf "$tmp/state/claims"; mkdir -p "$tmp/state/claims"
set +e
env -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
  "$FARM" worker 63 --once >"$tmp/c-unreach.log" 2>&1
set -e
if [[ ! -s "$INVOCATIONS" ]] && grep -q 'could not claim acme/widget#7: the claim endpoint was unreachable' "$tmp/c-unreach.log" &&
  grep -q 'not starting the review without a confirmed hub claim' "$tmp/c-unreach.log" &&
  ! "$CLAIM" list | grep -q 'acme_widget_7'; then
  ok "an unreachable claim endpoint starts no agent turn and keeps no local claim"
else
  bad "an unreachable claim endpoint still ran a turn: $(cat "$tmp/c-unreach.log")"
fi

# 12e. Two whole passes fail (both rows each, so four claims), then the hive
#      is back: the worker backs off once per failed PASS (1s, then 2s:
#      doubling, no jitter here), claims, and the turn for that PR starts
#      exactly once.
if hub_stub "$c_events" 1800 4; then
  : >"$INVOCATIONS"
  rm -rf "$c_state"; mkdir -p "$c_state/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-d \
    HIVE_REVIEWER_FARM_STATE="$c_state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
    HIVE_REVIEWER_FARM_CLAIM_RETRY_SEC=1 \
    HIVE_REVIEWER_FARM_CLAIM_RETRY_JITTER_SEC=0 \
    HIVE_REVIEWER_FARM_POLL_SEC=30 \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 64 >"$tmp/c-recover.log" 2>&1 &
  recover_pid=$!
  for _ in $(seq 1 200); do
    grep -q 'finished acme/widget#7' "$tmp/c-recover.log" 2>/dev/null && break
    sleep 0.1
  done
  kill "$recover_pid" 2>/dev/null || true
  wait "$recover_pid" 2>/dev/null || true
  recover_waits="$(sed -n 's/.*retrying the claim in \([0-9]*\)s .*/\1/p' "$tmp/c-recover.log" | tr '\n' ' ')"
  if [[ "$(grep -c 'acme/widget#7' "$INVOCATIONS" || true)" == "1" ]] && [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]] &&
    grep -q 'finished acme/widget#7' "$tmp/c-recover.log"; then
    ok "a claim that succeeds after two failed passes starts the turn exactly once"
  else
    bad "claim recovery ran $(wc -l <"$INVOCATIONS" | tr -d ' ') turn(s): $(cat "$tmp/c-recover.log")"
  fi
  if [[ "$recover_waits" == "1 2 " ]]; then
    ok "the claim retry backs off 1s then 2s before the hive answers"
  else
    bad "claim retry waits were '$recover_waits' (want '1 2 ')"
  fi
  # The lane is read again before every pass: three passes, three reads.
  if [[ "$(grep -c '"kind": "lane"' "$c_events")" -ge 3 ]]; then
    ok "every pass after a backoff reads the lane again"
  else
    bad "the lane was read $(grep -c '"kind": "lane"' "$c_events") time(s) over three passes (want at least 3)"
  fi
  hub_stub_stop
fi

# 12f. Start jitter: a worker waits a random 0..N seconds before its first
#      poll. Run until a non-zero wait is drawn (a zero draw logs nothing) and
#      check it is inside the bound; with the jitter off no wait is logged.
empty_queue="$tmp/queue-empty.json"
printf '{"items":[]}\n' >"$empty_queue"
start_wait=""
for _ in $(seq 1 12); do
  HIVE_REVIEWER_FARM_QUEUE_FILE="$empty_queue" HIVE_REVIEWER_FARM_START_JITTER_SEC=2 \
    "$FARM" worker 65 --once >"$tmp/c-start.log" 2>&1 || true
  start_wait="$(sed -n 's/.*waiting \([0-9]*\)s before its first poll.*/\1/p' "$tmp/c-start.log")"
  [[ -n "$start_wait" ]] && break
done
if [[ -n "$start_wait" ]] && (( start_wait >= 1 && start_wait <= 2 )); then
  ok "a worker waits a bounded random time before its first poll"
else
  bad "start jitter was '${start_wait:-never drawn}' (want 1..2)"
fi
HIVE_REVIEWER_FARM_QUEUE_FILE="$empty_queue" "$FARM" worker 65 --once >"$tmp/c-nostart.log" 2>&1 || true
if ! grep -q 'before its first poll' "$tmp/c-nostart.log"; then
  ok "start jitter 0 waits for nothing"
else
  bad "a worker waited with the start jitter off"
fi

# ── 12g. a fleet does not all ask for the same row (hivecommons/hive#26024) ─
# 15 workers read one listing, walked it top-down and all claimed the first
# row: 82 refused claims and 42 unanswered ones in 30 minutes, 9 workers idle
# beside 9 unclaimed heads. These cases run with the DEFAULT order (each
# worker's own walk inside a priority tier) against the stub hub, and read the
# claim calls the hub actually received.
h_events="$tmp/herd-events.jsonl"
h_state="$tmp/herd-state"
LANE_LIB="$TEST_DIR/lib/lane-claims.sh"
# claimed_numbers <events file>: the PR numbers of every claim call the hub
# received, in order, whatever it answered.
claimed_numbers() {
  jq -r 'select(.kind == "claim" or .kind == "claim_failed" or .kind == "claim_dropped" or .kind == "conflict")
         | .body.number' "$1" 2>/dev/null | tr '\n' ' '
}

# 12g. The first listed row is held live by another worker: no claim call is
#      spent on it, and the second row is claimed and reviewed.
cat >"$tmp/herd-held.json" <<'JSON'
{"role":"reviewer","items":[
  {"repo":"acme/widget","number":71,"head_sha":"h71","author":"bob",
   "claimed_by":"reviewer-login#pod-busy-worker-1","claim_expires_at":"2099-01-01T00:00:00Z"},
  {"repo":"acme/widget","number":72,"head_sha":"h72","author":"bob"}
]}
JSON
if STUB_LANE_FILE="$tmp/herd-held.json" hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"
  hub_worker 71 "$h_state" "$lane_agent" "$tmp/h-held.log" HIVE_LANE_CLAIM_SPREAD=1
  if [[ "$(claimed_numbers "$h_events")" == "72 " ]] && grep -qx 'acme/widget#72' "$INVOCATIONS"; then
    ok "a row the listing shows held by another worker gets no claim call, and the next row is claimed"
  else
    bad "held first row: claim calls for '$(claimed_numbers "$h_events")' (want '72 '), reviewed '$(tr '\n' ' ' <"$INVOCATIONS")'"
  fi
  hub_stub_stop
fi

# 12h. Two workers with different instance ids start on different rows, and
#      one worker starts on the same row every time. Eight free rows in one
#      tier; each worker runs alone against a fresh hub, so the first claim
#      call it sends is its own first candidate, not the loser's second pick.
{
  printf '{"role":"reviewer","items":['
  for n in 81 82 83 84 85 86 87 88; do
    printf '{"repo":"acme/widget","number":%s,"head_sha":"h%s","author":"bob"}' "$n" "$n"
    [[ "$n" == "88" ]] || printf ','
  done
  printf ']}\n'
} >"$tmp/herd-free.json"
first_claim() { # $1=instance host, $2=log tag
  local first=""
  if STUB_LANE_FILE="$tmp/herd-free.json" hub_stub "$h_events"; then
    rm -rf "$h_state"
    hub_worker 81 "$h_state" "$lane_agent" "$tmp/h-first-$2.log" \
      HIVE_LANE_CLAIM_SPREAD=1 HIVE_REVIEWER_FARM_INSTANCE_HOST="$1"
    first="$(claimed_numbers "$h_events" | cut -d' ' -f1)"
    hub_stub_stop
  fi
  printf '%s' "$first"
}
first_a="$(first_claim pod-a a)"
first_b="$(first_claim pod-b b)"
first_a_again="$(first_claim pod-a a2)"
if [[ -n "$first_a" && -n "$first_b" && "$first_a" != "$first_b" ]]; then
  ok "two workers with different instance ids start on different rows"
else
  bad "workers pod-a and pod-b both started on row '${first_a:-none}' / '${first_b:-none}'"
fi
if [[ -n "$first_a" && "$first_a" == "$first_a_again" ]]; then
  ok "one worker walks the same lane in the same order every pass"
else
  bad "worker pod-a started on '${first_a:-none}' then '${first_a_again:-none}'"
fi
# With the spread off both walk the listing as it is: the first listed row.
first_listed="$(HIVE_LANE_CLAIM_SPREAD=0 bash -c 'source "$1"; LANE_CLAIMS_INSTANCE=pod-b-worker-81 lane_claims_order <"$2" | jq -r ".items[0].number"' _ "$LANE_LIB" "$tmp/herd-free.json")"
if [[ "$first_listed" == "81" ]]; then
  ok "HIVE_LANE_CLAIM_SPREAD=0 walks the lane exactly as the hive listed it"
else
  bad "the spread-off order started on '$first_listed' (want 81)"
fi

# 12i. The order keeps the hive's priority tiers and loses no row: an
#      end-user tier, then tier 1, then tier 2, each shuffled only inside
#      itself, for a spread of worker instances.
cat >"$tmp/herd-tiers.json" <<'JSON'
{"role":"scanner","total":9,"items":[
  {"repo":"acme/widget","number":1,"end_user":true,"priority_tier":2},
  {"repo":"acme/widget","number":2,"end_user":true,"priority_tier":2},
  {"repo":"acme/widget","number":3,"end_user":true,"priority_tier":2},
  {"repo":"acme/widget","number":4,"priority_tier":1},
  {"repo":"acme/widget","number":5,"priority_tier":1},
  {"repo":"acme/widget","number":6,"priority_tier":1},
  {"repo":"acme/widget","number":7,"priority_tier":2},
  {"repo":"acme/widget","number":8,"priority_tier":2},
  {"repo":"acme/widget","number":9,"priority_tier":2}
]}
JSON
tier_bad=""
tier_orders=""
for inst in pod-a-worker-1 pod-b-worker-1 pod-c-worker-1 pod-d-worker-2 pod-e-worker-3 pod-f-worker-1; do
  order="$(HIVE_LANE_CLAIM_SPREAD=1 bash -c 'source "$1"; LANE_CLAIMS_INSTANCE="$3" lane_claims_order <"$2" | jq -r "[.items[].number] | join(\" \")"' _ "$LANE_LIB" "$tmp/herd-tiers.json" "$inst")"
  tier_orders+="$order"$'\n'
  # shellcheck disable=SC2086
  set -- $order
  [[ "$#" == "9" ]] || tier_bad+=" $inst:count=$#"
  [[ "$(printf '%s\n' "$1" "$2" "$3" | sort -n | tr '\n' ' ')" == "1 2 3 " ]] || tier_bad+=" $inst:tier1=$1,$2,$3"
  [[ "$(printf '%s\n' "$4" "$5" "$6" | sort -n | tr '\n' ' ')" == "4 5 6 " ]] || tier_bad+=" $inst:tier2=$4,$5,$6"
  [[ "$(printf '%s\n' "$7" "$8" "$9" | sort -n | tr '\n' ' ')" == "7 8 9 " ]] || tier_bad+=" $inst:tier3=$7,$8,$9"
done
if [[ -z "$tier_bad" ]]; then
  ok "the per-worker order keeps every priority tier in the hive's order and drops no row"
else
  bad "the per-worker order crossed a priority tier:$tier_bad"
fi
if [[ "$(printf '%s' "$tier_orders" | sort -u | grep -c .)" -ge 3 ]]; then
  ok "different workers get different orders inside a tier"
else
  bad "six workers produced fewer than three distinct orders: $(printf '%s' "$tier_orders" | tr '\n' '|')"
fi
# 12i2. Priority items (hub.priority_items, hivecommons/hive#26224) are a run
#      of their own. A reviewer lane row carries neither end_user nor
#      priority_tier, so before `priority` was part of the run key the whole
#      lane was one run and a starred head was walked in hashed order with the
#      rest. The hive lists P P P o P o o (its starvation guard puts one
#      ordinary row after three priority rows): every worker must walk the
#      first three priority rows first, then row 34, then row 35, then the
#      two ordinary rows, whatever its instance.
cat >"$tmp/herd-priority.json" <<'JSON'
{"role":"reviewer","total":7,"items":[
  {"repo":"acme/widget","number":31,"priority":true,"priority_reasons":["starred"]},
  {"repo":"acme/widget","number":32,"priority":true,"priority_reasons":["high_priority"]},
  {"repo":"acme/widget","number":33,"priority":true,"priority_reasons":["starred"]},
  {"repo":"acme/widget","number":34},
  {"repo":"acme/widget","number":35,"priority":true,"priority_reasons":["starred"]},
  {"repo":"acme/widget","number":36},
  {"repo":"acme/widget","number":37}
]}
JSON
prio_bad=""
prio_orders=""
for inst in pod-a-worker-1 pod-b-worker-1 pod-c-worker-1 pod-d-worker-2 pod-e-worker-3 pod-f-worker-1; do
  order="$(HIVE_LANE_CLAIM_SPREAD=1 bash -c 'source "$1"; LANE_CLAIMS_INSTANCE="$3" lane_claims_order <"$2" | jq -r "[.items[].number] | join(\" \")"' _ "$LANE_LIB" "$tmp/herd-priority.json" "$inst")"
  prio_orders+="$order"$'\n'
  # shellcheck disable=SC2086
  set -- $order
  [[ "$#" == "7" ]] || prio_bad+=" $inst:count=$#"
  [[ "$(printf '%s\n' "$1" "$2" "$3" | sort -n | tr '\n' ' ')" == "31 32 33 " ]] || prio_bad+=" $inst:first=$1,$2,$3"
  [[ "$4" == "34" && "$5" == "35" ]] || prio_bad+=" $inst:guard=$4,$5"
  [[ "$(printf '%s\n' "$6" "$7" | sort -n | tr '\n' ' ')" == "36 37 " ]] || prio_bad+=" $inst:rest=$6,$7"
done
if [[ -z "$prio_bad" ]]; then
  ok "priority rows are walked before ordinary rows by every worker, in the hive's order"
else
  bad "a worker walked an ordinary row before a priority row:$prio_bad"
fi
if [[ "$(printf '%s' "$prio_orders" | sort -u | grep -c .)" -ge 2 ]]; then
  ok "workers still spread inside a run of priority rows"
else
  bad "six workers walked the priority rows in one order: $(printf '%s' "$prio_orders" | tr '\n' '|')"
fi
# A hive too old to send `priority` lists none: the order is what it was.
legacy_a="$(jq -c 'del(.items[].priority, .items[].priority_reasons)' "$tmp/herd-priority.json" | HIVE_LANE_CLAIM_SPREAD=1 bash -c 'source "$1"; LANE_CLAIMS_INSTANCE=pod-a-worker-1 lane_claims_order | jq -r "[.items[].number] | sort | join(\" \")"' _ "$LANE_LIB")"
if [[ "$legacy_a" == "31 32 33 34 35 36 37" ]]; then
  ok "a listing without priority marks keeps every row"
else
  bad "a listing without priority marks lost rows: '$legacy_a'"
fi
# A listing the filter cannot read passes through untouched, so the caller's
# own error handling still sees it.
garbled="$(HIVE_LANE_CLAIM_SPREAD=1 bash -c 'source "$1"; printf "not json" | LANE_CLAIMS_INSTANCE=pod-a-worker-1 lane_claims_order' _ "$LANE_LIB")"
no_items="$(HIVE_LANE_CLAIM_SPREAD=1 bash -c 'source "$1"; printf "{\"error\":\"nope\"}" | LANE_CLAIMS_INSTANCE=pod-a-worker-1 lane_claims_order' _ "$LANE_LIB" | jq -c .)"
if [[ "$garbled" == "not json" && "$no_items" == '{"error":"nope"}' ]]; then
  ok "a listing with no readable items passes through the order untouched"
else
  bad "the order rewrote an unreadable listing: '$garbled' / '$no_items'"
fi

# 12j. A row this worker's own instance still holds (unexpired) is asked for
#      FIRST and renewed, not skipped and not left behind seven free rows.
#      Worker 82 on host pod-d composes the instance pod-d-worker-82.
jq -c '.items += [{"repo":"acme/widget","number":89,"head_sha":"h89","author":"bob",
  "claimed_by":"reviewer-login#pod-d-worker-82","claim_expires_at":"2099-01-01T00:00:00Z"}]' \
  "$tmp/herd-free.json" >"$tmp/herd-own.json"
if STUB_LANE_FILE="$tmp/herd-own.json" hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"
  hub_worker 82 "$h_state" "$lane_agent" "$tmp/h-own.log" HIVE_LANE_CLAIM_SPREAD=1
  if [[ "$(claimed_numbers "$h_events")" == "89 " ]] && grep -qx 'acme/widget#89' "$INVOCATIONS"; then
    ok "a worker's own unexpired claim is asked for first and renewed, not skipped"
  else
    bad "own live claim: claim calls for '$(claimed_numbers "$h_events")' (want '89 '), reviewed '$(tr '\n' ' ' <"$INVOCATIONS")'"
  fi
  hub_stub_stop
fi

# 12k. The claim for row A is unreachable (the hub closes the connection: the
#      worker's curl reports HTTP 000) and row B's claim succeeds IN THE SAME
#      PASS: B is reviewed, A never is, the local claim on A is given back,
#      and the worker does not back off.
if STUB_DROP_NUMBERS=7 hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"; mkdir -p "$h_state/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-d \
    HIVE_REVIEWER_FARM_STATE="$h_state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
    HIVE_REVIEWER_FARM_POLL_SEC=30 \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 83 >"$tmp/h-next.log" 2>&1 &
  next_pid=$!
  for _ in $(seq 1 200); do
    grep -q 'finished acme/widget#8' "$tmp/h-next.log" 2>/dev/null && break
    sleep 0.1
  done
  kill "$next_pid" 2>/dev/null || true
  wait "$next_pid" 2>/dev/null || true
  # The worker reads the lane again as soon as #8 is finished (12n), and that
  # second pass asks for the unreachable #7 again and backs off. This case is
  # about the FIRST pass, so it reads the log up to the finished turn and the
  # first two claim calls.
  sed '/finished acme\/widget#8/q' "$tmp/h-next.log" >"$tmp/h-next-first.log"
  if grep -q 'could not claim acme/widget#7: the claim endpoint was unreachable (HTTP 000); not starting the review without a confirmed hub claim, trying the next candidate' "$tmp/h-next-first.log" &&
    [[ "$(cat "$INVOCATIONS")" == "acme/widget#8" ]] && [[ "$(claimed_numbers "$h_events" | cut -d' ' -f1-2)" == "7 8" ]]; then
    ok "an unreachable claim on one row is followed by a confirmed claim on the next row in the same pass"
  else
    bad "unreachable-then-next: claim calls '$(claimed_numbers "$h_events")', reviewed '$(tr '\n' ' ' <"$INVOCATIONS")': $(cat "$tmp/h-next.log")"
  fi
  if ! grep -q 'retrying the claim in' "$tmp/h-next-first.log" && ! grep -q 'confirmed no hub claim this pass' "$tmp/h-next-first.log"; then
    ok "a pass that confirmed a claim does not back off"
  else
    bad "the worker backed off although a claim was confirmed: $(cat "$tmp/h-next.log")"
  fi
  if ! HIVE_REVIEWER_FARM_STATE="$h_state" "$CLAIM" list | grep -q 'acme_widget_7'; then
    ok "the row whose claim went unanswered keeps no local claim"
  else
    bad "the unanswered row kept its local claim"
  fi
  hub_stub_stop
fi

# 12l. A whole pass with no confirmed claim backs off: row A unreachable, row
#      B answers 500. No turn, both rows asked once per pass, and the wait is
#      the claim backoff, not the poll interval.
if STUB_DROP_NUMBERS=7 STUB_FAIL_NUMBERS=8 hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"; mkdir -p "$h_state/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-d \
    HIVE_REVIEWER_FARM_STATE="$h_state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
    HIVE_REVIEWER_FARM_CLAIM_RETRY_SEC=1 \
    HIVE_REVIEWER_FARM_CLAIM_RETRY_JITTER_SEC=0 \
    HIVE_REVIEWER_FARM_POLL_SEC=30 \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 84 >"$tmp/h-pass.log" 2>&1 &
  pass_pid=$!
  for _ in $(seq 1 200); do
    [[ "$(grep -c 'retrying the claim in' "$tmp/h-pass.log" 2>/dev/null || true)" -ge 2 ]] && break
    sleep 0.1
  done
  kill "$pass_pid" 2>/dev/null || true
  wait "$pass_pid" 2>/dev/null || true
  pass_waits="$(sed -n 's/.*retrying the claim in \([0-9]*\)s .*/\1/p' "$tmp/h-pass.log" | head -2 | tr '\n' ' ')"
  if [[ "$pass_waits" == "1 2 " ]] && [[ ! -s "$INVOCATIONS" ]] &&
    grep -q 'confirmed no hub claim this pass (2 unconfirmed)' "$tmp/h-pass.log" &&
    [[ "$(claimed_numbers "$h_events" | cut -d' ' -f1-4)" == "7 8 7 8" ]]; then
    ok "a whole pass with no confirmed claim backs off with a growing wait and starts no turn"
  else
    bad "whole-pass failure: waits '$pass_waits' (want '1 2 '), claim calls '$(claimed_numbers "$h_events")': $(cat "$tmp/h-pass.log")"
  fi
  hub_stub_stop
fi

# 12m. "Held by another" is an answer, not a failure: a pass whose every claim
#      is refused 409 never enters the claim backoff, and a 409 beside one
#      unconfirmed claim is not counted with it.
if STUB_HELD_NUMBERS=7,8 hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"; mkdir -p "$h_state/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-d \
    HIVE_REVIEWER_FARM_STATE="$h_state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
    HIVE_REVIEWER_FARM_CLAIM_RETRY_SEC=1 \
    HIVE_REVIEWER_FARM_CLAIM_RETRY_JITTER_SEC=0 \
    HIVE_REVIEWER_FARM_POLL_SEC=1 \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 85 >"$tmp/h-409.log" 2>&1 &
  held_pid=$!
  for _ in $(seq 1 200); do
    [[ "$(grep -c 'found no reviewable' "$tmp/h-409.log" 2>/dev/null || true)" -ge 2 ]] && break
    sleep 0.1
  done
  kill "$held_pid" 2>/dev/null || true
  wait "$held_pid" 2>/dev/null || true
  if [[ "$(grep -c 'found no reviewable' "$tmp/h-409.log")" -ge 2 ]] &&
    grep -q 'skipped acme/widget#7: another holder has it in the hive' "$tmp/h-409.log" &&
    ! grep -q 'retrying the claim in' "$tmp/h-409.log" && [[ ! -s "$INVOCATIONS" ]]; then
    ok "a pass refused 409 on every row polls again and never enters the claim backoff"
  else
    bad "409-only passes were treated as failures: $(cat "$tmp/h-409.log")"
  fi
  hub_stub_stop
fi
if STUB_DROP_NUMBERS=7 STUB_HELD_NUMBERS=8 hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"
  hub_worker 86 "$h_state" "$lane_agent" "$tmp/h-mixed.log"
  if grep -q 'confirmed no hub claim this pass (1 unconfirmed)' "$tmp/h-mixed.log" &&
    grep -q 'skipped acme/widget#8: another holder has it in the hive' "$tmp/h-mixed.log" && [[ ! -s "$INVOCATIONS" ]]; then
    ok "a 409 is not counted with the unconfirmed claims of its pass"
  else
    bad "a 409 was counted as an unconfirmed claim: $(cat "$tmp/h-mixed.log")"
  fi
  hub_stub_stop
fi

# 12m2. A head that was fully reviewed after the lane was read is refused by the
#       claim, which comes right before the turn: no review starts on it.
if STUB_WITHHELD_NUMBERS=7,8 hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"
  hub_worker 87 "$h_state" "$lane_agent" "$tmp/h-settled.log"
  if grep -q 'skipped acme/widget#7: the hive no longer offers it (review_settled)' "$tmp/h-settled.log" && [[ ! -s "$INVOCATIONS" ]]; then
    ok "a head whose verdicts are all on file is skipped before the turn starts"
  else
    bad "a reviewed head was not skipped: $(cat "$tmp/h-settled.log")"
  fi
  hub_stub_stop
fi

# 12n. A worker that just delivered a review reads the lane again at once: it
#      does not sit out POLL_SEC beside unclaimed work. Two free rows and a
#      poll interval far longer than the case: both are reviewed by ONE
#      worker, back to back, and the worker naps only after the pass that
#      found nothing left to take.
lane_reads() {
  jq -r 'select(.kind == "lane") | .kind' "$1" 2>/dev/null | wc -l | tr -d ' '
}
NO_NAP_POLL_SEC=300
if hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"; mkdir -p "$h_state/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-d \
    HIVE_REVIEWER_FARM_STATE="$h_state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$lane_agent" \
    HIVE_REVIEWER_FARM_POLL_SEC="$NO_NAP_POLL_SEC" \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 87 >"$tmp/h-nonap.log" 2>&1 &
  nonap_pid=$!
  for _ in $(seq 1 200); do
    grep -q 'found no reviewable' "$tmp/h-nonap.log" 2>/dev/null && break
    sleep 0.1
  done
  nonap_reads="$(lane_reads "$h_events")"
  kill "$nonap_pid" 2>/dev/null || true
  wait "$nonap_pid" 2>/dev/null || true
  if [[ "$(sort "$INVOCATIONS" | tr '\n' ' ')" == "acme/widget#7 acme/widget#8 " ]] &&
    [[ "$(grep -c 'finished a turn; reading the lane again without waiting' "$tmp/h-nonap.log")" == "2" ]]; then
    ok "a worker that delivered a review takes the next unclaimed row without waiting out the poll interval"
  else
    bad "no-nap: reviewed '$(tr '\n' ' ' <"$INVOCATIONS")' (want #7 and #8 inside one ${NO_NAP_POLL_SEC}s poll interval): $(cat "$tmp/h-nonap.log")"
  fi
  if [[ "$nonap_reads" == "3" ]] && grep -q 'found no reviewable' "$tmp/h-nonap.log"; then
    ok "the pass that finds nothing left to take ends the run of back-to-back turns"
  else
    bad "no-nap: $nonap_reads lane reads (want 3: two turns, then the empty pass): $(cat "$tmp/h-nonap.log")"
  fi
  hub_stub_stop
fi
# A turn that was NOT DELIVERED still waits out the poll interval: the worker
# must not go straight back to the lane with an agent that delivers nothing.
# NOT_DELIVERED_SETTLE_SEC is how long the case watches for a second pass.
NOT_DELIVERED_SETTLE_SEC=2
if hub_stub "$h_events"; then
  : >"$INVOCATIONS"
  rm -rf "$h_state"; mkdir -p "$h_state/claims"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-d \
    HIVE_REVIEWER_FARM_STATE="$h_state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$silent_agent" \
    HIVE_REVIEWER_FARM_POLL_SEC="$NO_NAP_POLL_SEC" \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 88 >"$tmp/h-napfail.log" 2>&1 &
  napfail_pid=$!
  for _ in $(seq 1 200); do
    grep -q 'reviewer turn failed' "$tmp/h-napfail.log" 2>/dev/null && break
    sleep 0.1
  done
  sleep "$NOT_DELIVERED_SETTLE_SEC"
  napfail_reads="$(lane_reads "$h_events")"
  kill "$napfail_pid" 2>/dev/null || true
  wait "$napfail_pid" 2>/dev/null || true
  if grep -q 'NOT DELIVERED' "$tmp/h-napfail.log" && [[ "$napfail_reads" == "1" ]] &&
    [[ "$(wc -l <"$INVOCATIONS" | tr -d ' ')" == "1" ]] &&
    ! grep -q 'reading the lane again without waiting' "$tmp/h-napfail.log"; then
    ok "a turn that was not delivered still waits out the poll interval"
  else
    bad "not-delivered turn: $napfail_reads lane read(s), $(wc -l <"$INVOCATIONS" | tr -d ' ') turn(s) (want 1 and 1): $(cat "$tmp/h-napfail.log")"
  fi
  hub_stub_stop
fi

# ── 13. a stopped worker signs off ─────────────────────────────────────────
# hivecommons/hive#25963: deleted reviewer pods stayed listed, with the PR
# they had been reviewing, until their presence rows lapsed minutes later,
# and their hub claims until the claim TTL. A worker that gets SIGTERM now
# ends its agent turn, releases the hub claim as "stopped", tells the hive it
# is leaving, and exits, all inside a bound that holds when the hive does not
# answer.

# A turn that would outlive any test: it records its pid and sleeps.
long_agent="$tmp/long-agent.sh"
cat >"$long_agent" <<'STUB'
#!/bin/bash
echo "$$" >"$LONG_AGENT_PID_FILE"
exec sleep 120
STUB
chmod +x "$long_agent"
export LONG_AGENT_PID_FILE="$tmp/long-agent.pid"

# stop_worker_mid_turn <id> <state> <log> [VAR=value ...] — start a worker
# against the stub hub, wait until its agent turn is running, send SIGTERM,
# and set $stop_rc and $stop_elapsed (whole seconds from the signal to exit).
stop_worker_mid_turn() {
  local id="$1" state="$2" out="$3" started
  shift 3
  rm -rf "$state"; mkdir -p "$state/claims"
  rm -f "$LONG_AGENT_PID_FILE"
  env -u HIVE_REVIEWER_FARM_GATE_FILE -u HIVE_REVIEWER_FARM_QUEUE_FILE \
    -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_INSTANCE_HOST=pod-s \
    HIVE_REVIEWER_FARM_STATE="$state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$long_agent" \
    HIVE_REVIEWER_FARM_AGENT_STOP_GRACE_SEC=1 \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$@" \
    "$FARM" worker "$id" >"$out" 2>&1 &
  stop_pid=$!
  local _
  for _ in $(seq 1 100); do
    [[ -s "$LONG_AGENT_PID_FILE" ]] && break
    sleep 0.1
  done
  [[ -s "$LONG_AGENT_PID_FILE" ]] || { bad "worker $id never started its agent turn: $(cat "$out")"; kill "$stop_pid" 2>/dev/null || true; return 1; }
  if [[ -n "${STOP_BEFORE_SIGNAL:-}" ]]; then "$STOP_BEFORE_SIGNAL"; fi
  started=$SECONDS
  kill -TERM "$stop_pid"
  set +e
  wait "$stop_pid"
  stop_rc=$?
  set -e
  stop_elapsed=$((SECONDS - started))
}

s_events="$tmp/stop-events.jsonl"
s_state="$tmp/stop-state"

# 13a. SIGTERM during a turn, hive answering.
if hub_stub "$s_events"; then
  if stop_worker_mid_turn 71 "$s_state" "$tmp/s-term.log"; then
    if [[ "$stop_rc" == "143" ]] && (( stop_elapsed <= 5 )); then
      ok "a worker stopped mid-turn exits promptly with the signal status"
    else
      bad "stopped worker: rc=$stop_rc after ${stop_elapsed}s (want 143 within 5s): $(cat "$tmp/s-term.log")"
    fi
    if ! kill -0 "$(cat "$LONG_AGENT_PID_FILE")" 2>/dev/null; then
      ok "a stopped worker ends the agent turn it was running"
    else
      bad "the agent turn outlived its stopped worker"
      kill -KILL "$(cat "$LONG_AGENT_PID_FILE")" 2>/dev/null || true
    fi
    if [[ "$(release_outcome "$s_events")" == "stopped" ]] && [[ "$(grep -c '"kind": "release"' "$s_events")" == "1" ]]; then
      ok "a stopped worker releases its hub claim once, with the stopped outcome"
    else
      bad "stopped worker released as '$(release_outcome "$s_events")' ($(grep -c '"kind": "release"' "$s_events") release(s))"
    fi
    if ! HIVE_REVIEWER_FARM_STATE="$s_state" "$CLAIM" list | grep -q 'acme_widget_7'; then
      ok "a stopped worker releases its local claim"
    else
      bad "a stopped worker kept its local claim"
    fi
    # The heartbeat loop is gone, so nothing re-asserts the row: after a
    # moment the sign-off is still the last word the hive heard.
    sleep 1
    last_presence="$(jq -c 'select(.kind == "presence") | .body' "$s_events" | tail -n 1)"
    if printf '%s' "$last_presence" | jq -e '.leaving == true and .role == "reviewer" and .instance == "worker-71" and .items == []' >/dev/null 2>&1 &&
      [[ "$(jq -c 'select(.kind == "presence") | select(.body.leaving == true)' "$s_events" | wc -l | tr -d ' ')" == "1" ]]; then
      ok "a stopped worker signs off its presence row, once, as the last presence call"
    else
      bad "the last presence call was not one sign-off: $last_presence"
    fi
    if jq -e 'select(.kind == "presence") | select(.body.leaving != true) | select(.body.ttl_s != 90)' "$s_events" >/dev/null 2>&1; then
      bad "a heartbeat asked for a lifetime other than three 30s beats: $(jq -c 'select(.kind == "presence") | .body.ttl_s' "$s_events" | sort -u | tr '\n' ' ')"
    else
      ok "heartbeats ask for a lifetime of three missed beats (90s)"
    fi
    if grep -q 'received a stop signal; signing off' "$tmp/s-term.log" && grep -q 'releasing the claim as stopped' "$tmp/s-term.log"; then
      ok "the stop and its outcome are logged"
    else
      bad "the stop was not logged: $(cat "$tmp/s-term.log")"
    fi
  fi
  hub_stub_stop
fi

# 13b. SIGTERM while idle: the worker is napping through a long poll
#      interval, and must not wait it out before signing off.
if hub_stub "$s_events"; then
  rm -rf "$s_state"; mkdir -p "$s_state/claims"
  env -u HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$empty_queue" \
    HIVE_REVIEWER_FARM_STATE="$s_state" \
    HIVE_REVIEWER_FARM_POLL_SEC=120 \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 72 >"$tmp/s-idle.log" 2>&1 &
  idle_pid=$!
  for _ in $(seq 1 100); do
    grep -q 'found no reviewable PRs' "$tmp/s-idle.log" 2>/dev/null && break
    sleep 0.1
  done
  idle_started=$SECONDS
  kill -TERM "$idle_pid"
  set +e
  wait "$idle_pid"
  idle_rc=$?
  set -e
  if [[ "$idle_rc" == "143" ]] && (( SECONDS - idle_started <= 5 )) &&
    jq -e 'select(.kind == "presence") | select(.body.leaving == true and .body.instance == "worker-72")' "$s_events" >/dev/null 2>&1 &&
    ! grep -q '"kind": "release"' "$s_events"; then
    ok "an idle worker stopped mid-poll signs off at once and releases nothing it does not hold"
  else
    bad "idle stop: rc=$idle_rc after $((SECONDS - idle_started))s: $(cat "$tmp/s-idle.log")"
  fi
  hub_stub_stop
fi

# 13c. The hive accepts the sign-off calls and never answers. The worker gives
#      up on its own clock (2s here), far inside curl's own timeouts (15s for
#      the release, 5s for the presence call), and says what lapses instead.
if hub_stub "$s_events" 1800 0 hang; then
  if stop_worker_mid_turn 73 "$s_state" "$tmp/s-hang.log" HIVE_REVIEWER_FARM_SIGNOFF_TIMEOUT_SEC=2; then
    if [[ "$stop_rc" == "143" ]] && (( stop_elapsed <= 6 )); then
      ok "a sign-off the hive never answers is abandoned at the sign-off timeout"
    else
      bad "hung sign-off: rc=$stop_rc after ${stop_elapsed}s (want 143 within 6s)"
    fi
    if grep -q 'sign-off did not finish inside 2s' "$tmp/s-hang.log"; then
      ok "an abandoned sign-off is logged with what lapses instead"
    else
      bad "the abandoned sign-off was not logged: $(cat "$tmp/s-hang.log")"
    fi
    if ! kill -0 "$(cat "$LONG_AGENT_PID_FILE")" 2>/dev/null; then
      ok "the agent turn is ended even when the sign-off cannot finish"
    else
      bad "the agent turn outlived a worker whose sign-off hung"
      kill -KILL "$(cat "$LONG_AGENT_PID_FILE")" 2>/dev/null || true
    fi
  fi
  hub_stub_stop
fi

# 13d. The hive is gone by the time the worker is stopped (connection
#      refused): still a prompt exit, and the unconfirmed sign-off is logged.
if hub_stub "$s_events"; then
  STOP_BEFORE_SIGNAL=hub_stub_stop
  if stop_worker_mid_turn 74 "$s_state" "$tmp/s-gone.log"; then
    if [[ "$stop_rc" == "143" ]] && (( stop_elapsed <= 5 )) && grep -q 'presence sign-off was not confirmed (HTTP 000' "$tmp/s-gone.log"; then
      ok "a worker stopped while the hive is unreachable still exits promptly and says the sign-off was not confirmed"
    else
      bad "unreachable sign-off: rc=$stop_rc after ${stop_elapsed}s: $(cat "$tmp/s-gone.log")"
    fi
  fi
  STOP_BEFORE_SIGNAL=""
  hub_stub_stop
fi

# 13e. A worker that exits on its own (--once) signs off too: its process is
#      gone, so its row must not wait for the TTL.
if hub_stub "$s_events"; then
  rm -rf "$s_state"; mkdir -p "$s_state/claims"
  env HIVE_REVIEWER_FARM_QUEUE_FILE="$empty_queue" HIVE_REVIEWER_FARM_STATE="$s_state" \
    HIVE_URL="http://127.0.0.1:$hub_port" \
    "$FARM" worker 75 --once >"$tmp/s-once.log" 2>&1 || true
  if [[ "$(jq -c 'select(.kind == "presence") | .body' "$s_events" | tail -n 1 | jq -r '.leaving')" == "true" ]]; then
    ok "a worker that exits after one cycle signs off its presence row"
  else
    bad "a --once worker left its presence row to the TTL: $(cat "$s_events")"
  fi
  hub_stub_stop
fi

# 13f. The lifetime follows the heartbeat interval and the missed-beat count,
#      and an explicit TTL still overrides the product.
if hub_stub "$s_events"; then
  for ttl_case in "HIVE_REVIEWER_FARM_PRESENCE_SEC=10:30" "HIVE_REVIEWER_FARM_PRESENCE_MISSED_BEATS=4:120" "HIVE_REVIEWER_FARM_PRESENCE_TTL=45:45"; do
    : >"$s_events"
    rm -rf "$s_state"; mkdir -p "$s_state/claims"
    env HIVE_REVIEWER_FARM_QUEUE_FILE="$empty_queue" HIVE_REVIEWER_FARM_STATE="$s_state" \
      HIVE_URL="http://127.0.0.1:$hub_port" "${ttl_case%%:*}" \
      "$FARM" worker 76 --once >"$tmp/s-ttl.log" 2>&1 || true
    asked="$(jq -r 'select(.kind == "presence") | select(.body.leaving != true) | .body.ttl_s' "$s_events" | sort -u | tr '\n' ' ')"
    if [[ "$asked" == "${ttl_case##*:} " ]]; then
      ok "presence lifetime with ${ttl_case%%:*} is ${ttl_case##*:}s"
    else
      bad "presence lifetime with ${ttl_case%%:*} was '$asked' (want ${ttl_case##*:})"
    fi
  done
  hub_stub_stop
fi

# ── renew retries an unanswered renewal inside one heartbeat ───────────────
# A renewal the hub did not answer (no reply, a 500, a 429) is asked again
# after a short pause, not left until the next heartbeat while the lease runs
# down (hivecommons/hive#26188). The hub's own refusals stop at once.
renew_case() { # <answers, space separated: none|500|renewed|held|not_held> -> "<rc> <calls> <status>"
  (
    # shellcheck source=/dev/null
    source "$LANE_LIB"
    HIVE_URL="http://hub.invalid" LANE_CLAIMS_INSTANCE="w-1" LANE_CLAIMS_ROLE="reviewer"
    LANE_CLAIMS_RENEW_RETRY_S=0
    answers=($1)
    calls=0
    lane_claims_post() {
      local answer="${answers[$calls]:-none}"
      calls=$((calls + 1))
      LANE_CLAIMS_BODY="" LANE_CLAIMS_HTTP_CODE="000"
      case "$answer" in
        none) return 1 ;;
        500) LANE_CLAIMS_HTTP_CODE="500" LANE_CLAIMS_BODY='{"ok":false,"reason":"lane_unreadable"}' ;;
        *) LANE_CLAIMS_HTTP_CODE="200" LANE_CLAIMS_BODY="{\"status\":\"$answer\"}" ;;
      esac
    }
    rc=0
    lane_claims_renew "acme/widget" 7 || rc=$?
    printf '%s %s %s' "$rc" "$calls" "$LANE_CLAIM_STATUS"
  )
}
for renew_want in \
  "renewed|0 1 renewed|an answered renewal is asked once" \
  "none renewed|0 2 renewed|an unanswered renewal is asked again and succeeds" \
  "500 none renewed|0 3 renewed|a 500 then no answer is retried to the third try" \
  "none none none renewed|0 3 |three unanswered tries keep the heartbeat and stop asking" \
  "none held|1 2 held|a retry the hub answers held stops the heartbeat" \
  "not_held|1 1 not_held|a lost claim stops the heartbeat without a retry"; do
  IFS='|' read -r renew_answers renew_expect renew_name <<<"$renew_want"
  renew_got="$(renew_case "$renew_answers")"
  if [[ "$renew_got" == "$renew_expect" ]]; then
    ok "renew: $renew_name"
  else
    bad "renew: $renew_name (got '$renew_got', want '$renew_expect')"
  fi
done

# ── an adjudicator role is handed to the lane worker ───────────────────────
# The adjudicator's lane is the adjudication queue, not the review queue: a
# farm worker started with that role must not run review turns. It asks the
# hive for the role's lane kind and becomes scanner-worker.sh for that role.
adj_dir="$tmp/adjudicator-handover"
mkdir -p "$adj_dir"
cat >"$adj_dir/stub.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlparse
port_file, paths_file = sys.argv[1], sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _send(self, body):
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def do_GET(self):
        with open(paths_file, "a") as f: f.write("GET " + self.path + "\n")
        path = urlparse(self.path).path
        if path == "/api/contribute/role-trust":
            self._send({"allowed": True, "role": "adjudicator", "github_username": "tester"})
        elif path == "/api/contribute/role-work":
            self._send({"role": "adjudicator", "lane": "adjudication_queue", "total": 0, "items": []})
        else:
            self._send({})
    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        self.rfile.read(n)
        with open(paths_file, "a") as f: f.write("POST " + self.path + "\n")
        self._send({"ok": True})
srv = HTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
: >"$adj_dir/paths"
python3 -I "$adj_dir/stub.py" "$adj_dir/port" "$adj_dir/paths" &
adj_stub_pid=$!
for _ in $(seq 1 50); do [[ -s "$adj_dir/port" ]] && break; sleep 0.1; done
if [[ ! -s "$adj_dir/port" ]]; then
  bad "the adjudicator hand-over stub did not start"
else
  HIVE_URL="http://127.0.0.1:$(cat "$adj_dir/port")" \
    HIVE_REVIEWER_FARM_ROLE=adjudicator HIVE_REVIEWER_TOKEN=test-token \
    HIVE_REVIEWER_FARM_STATE="$adj_dir/state" HIVE_REVIEWER_FARM_START_JITTER_SEC=0 \
    HIVE_SCANNER_PRESENCE=0 HIVE_REVIEWER_FARM_PRESENCE=0 \
    "$FARM" worker adj1 --once >"$adj_dir/out.log" 2>&1 || true
  if grep -q 'role adjudicator works the adjudication_queue lane, not the review queue; handing over to scanner-worker.sh' "$adj_dir/out.log"; then
    ok "a farm worker whose role has the adjudication lane hands over to the lane worker"
  else
    bad "the adjudicator farm worker did not hand over: $(tail -3 "$adj_dir/out.log" | tr '\n' ' ')"
  fi
  if grep -q 'starting (role=adjudicator' "$adj_dir/state/lane-worker-adj1/logs/worker.log" 2>/dev/null; then
    ok "the lane worker runs under the farm's role"
  else
    bad "the lane worker did not start under role adjudicator"
  fi
  # The lane read is the lane worker's own idle poll, so it carries the
  # instance and sources query parameters every idle poll names for the
  # round-robin hand-out (#26265): pin the role and the limit, not the bare
  # URL.
  if grep -q '^GET /api/contribute/role-work?role=adjudicator&limit=50&instance=' "$adj_dir/paths" \
     && ! grep -q 'review-queue\|review-verdict' "$adj_dir/paths"; then
    ok "the adjudicator reads its own lane and never the review queue"
  else
    bad "the adjudicator did not read its own lane, or touched the review queue: $(tr '\n' ' ' <"$adj_dir/paths")"
  fi
  # A lane role never reads HIVE_REVIEW_TURN_TOKEN_FILE (its turns keep the
  # worker's login in scanner-worker.sh), so an unusable read-only token must
  # not refuse the worker at start: only a reviewer turn needs it, and a
  # review turn that runs before the handover refuses per turn instead
  # (review_turn_env). The start-time gate is reviewer-only, like the git
  # floor beside it.
  HIVE_URL="http://127.0.0.1:$(cat "$adj_dir/port")" \
    HIVE_REVIEWER_FARM_ROLE=adjudicator HIVE_REVIEWER_TOKEN=test-token \
    HIVE_REVIEW_TURN_TOKEN_FILE="$adj_dir/no-such-token" \
    HIVE_REVIEWER_FARM_STATE="$adj_dir/state-badtok" HIVE_REVIEWER_FARM_START_JITTER_SEC=0 \
    HIVE_SCANNER_PRESENCE=0 HIVE_REVIEWER_FARM_PRESENCE=0 \
    "$FARM" worker adj2 --once >"$adj_dir/badtok.log" 2>&1 || true
  if grep -q 'role adjudicator works the adjudication_queue lane, not the review queue; handing over to scanner-worker.sh' "$adj_dir/badtok.log" \
     && ! grep -q 'HIVE_REVIEW_TURN_TOKEN_FILE' "$adj_dir/badtok.log"; then
    ok "a lane-role worker is not refused at start for a read-only token it never reads"
  else
    bad "a lane-role worker was refused for the read-only token: $(tail -3 "$adj_dir/badtok.log" | tr '\n' ' ')"
  fi
fi
kill "$adj_stub_pid" 2>/dev/null || true
wait "$adj_stub_pid" 2>/dev/null || true

# ── a ci-maintainer role is handed to the lane worker too ──────────────────
# The CI lane's work is a fix pushed to the pull request's own head, never a
# review turn: a farm worker started with that role must hand over to
# scanner-worker.sh exactly as an adjudicator does.
ci_dir="$tmp/ci-maintainer-handover"
mkdir -p "$ci_dir"
cat >"$ci_dir/stub.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlparse
port_file, paths_file = sys.argv[1], sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _send(self, body):
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def do_GET(self):
        with open(paths_file, "a") as f: f.write("GET " + self.path + "\n")
        path = urlparse(self.path).path
        if path == "/api/contribute/role-trust":
            self._send({"allowed": True, "role": "ci-maintainer", "github_username": "tester"})
        elif path == "/api/contribute/role-work":
            self._send({"role": "ci-maintainer", "lane": "ci_queue", "total": 0, "items": []})
        else:
            self._send({})
    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        self.rfile.read(n)
        with open(paths_file, "a") as f: f.write("POST " + self.path + "\n")
        self._send({"ok": True})
srv = HTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
: >"$ci_dir/paths"
python3 -I "$ci_dir/stub.py" "$ci_dir/port" "$ci_dir/paths" &
ci_stub_pid=$!
for _ in $(seq 1 50); do [[ -s "$ci_dir/port" ]] && break; sleep 0.1; done
if [[ ! -s "$ci_dir/port" ]]; then
  bad "the ci-maintainer hand-over stub did not start"
else
  HIVE_URL="http://127.0.0.1:$(cat "$ci_dir/port")" \
    HIVE_REVIEWER_FARM_ROLE=ci-maintainer HIVE_REVIEWER_TOKEN=test-token \
    HIVE_REVIEWER_FARM_STATE="$ci_dir/state" HIVE_REVIEWER_FARM_START_JITTER_SEC=0 \
    HIVE_SCANNER_PRESENCE=0 HIVE_REVIEWER_FARM_PRESENCE=0 \
    "$FARM" worker ci1 --once >"$ci_dir/out.log" 2>&1 || true
  if grep -q 'role ci-maintainer works the ci_queue lane, not the review queue; handing over to scanner-worker.sh' "$ci_dir/out.log"; then
    ok "a farm worker whose role has the CI lane hands over to the lane worker"
  else
    bad "the ci-maintainer farm worker did not hand over: $(tail -3 "$ci_dir/out.log" | tr '\n' ' ')"
  fi
  if grep -q 'starting (role=ci-maintainer' "$ci_dir/state/lane-worker-ci1/logs/worker.log" 2>/dev/null; then
    ok "the lane worker runs under the farm's ci-maintainer role"
  else
    bad "the lane worker did not start under role ci-maintainer"
  fi
  if grep -q '^GET /api/contribute/role-work?role=ci-maintainer&limit=50&instance=' "$ci_dir/paths" \
     && ! grep -q 'review-queue\|review-verdict' "$ci_dir/paths"; then
    ok "the ci-maintainer reads its own lane and never the review queue"
  else
    bad "the ci-maintainer did not read its own lane, or touched the review queue: $(tr '\n' ' ' <"$ci_dir/paths")"
  fi
fi
kill "$ci_stub_pid" 2>/dev/null || true
wait "$ci_stub_pid" 2>/dev/null || true

# ── a cadence-lane producer role is handed to the lane worker too ──────────
# hivecommons/hive#26319 step 5: a producer role with no item lane
# (strategist) resolves to the cadence lane, whose one item is the role's due
# turn - never a review turn: a farm worker started with that role must hand
# over to scanner-worker.sh exactly as an adjudicator or a ci-maintainer
# does.
cad_dir="$tmp/strategist-handover"
mkdir -p "$cad_dir"
cat >"$cad_dir/stub.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlparse
port_file, paths_file = sys.argv[1], sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _send(self, body):
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def do_GET(self):
        with open(paths_file, "a") as f: f.write("GET " + self.path + "\n")
        path = urlparse(self.path).path
        if path == "/api/contribute/role-trust":
            self._send({"allowed": True, "role": "strategist", "github_username": "tester"})
        elif path == "/api/contribute/role-work":
            self._send({"role": "strategist", "lane": "cadence", "total": 0, "items": []})
        else:
            self._send({})
    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        self.rfile.read(n)
        with open(paths_file, "a") as f: f.write("POST " + self.path + "\n")
        self._send({"ok": True})
srv = HTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
: >"$cad_dir/paths"
python3 -I "$cad_dir/stub.py" "$cad_dir/port" "$cad_dir/paths" &
cad_stub_pid=$!
for _ in $(seq 1 50); do [[ -s "$cad_dir/port" ]] && break; sleep 0.1; done
if [[ ! -s "$cad_dir/port" ]]; then
  bad "the strategist hand-over stub did not start"
else
  HIVE_URL="http://127.0.0.1:$(cat "$cad_dir/port")" \
    HIVE_REVIEWER_FARM_ROLE=strategist HIVE_REVIEWER_TOKEN=test-token \
    HIVE_REVIEWER_FARM_STATE="$cad_dir/state" HIVE_REVIEWER_FARM_START_JITTER_SEC=0 \
    HIVE_SCANNER_PRESENCE=0 HIVE_REVIEWER_FARM_PRESENCE=0 \
    "$FARM" worker strat1 --once >"$cad_dir/out.log" 2>&1 || true
  if grep -q 'role strategist works the cadence lane, not the review queue; handing over to scanner-worker.sh' "$cad_dir/out.log"; then
    ok "a farm worker whose role has the cadence lane hands over to the lane worker"
  else
    bad "the strategist farm worker did not hand over: $(tail -3 "$cad_dir/out.log" | tr '\n' ' ')"
  fi
  if grep -q 'starting (role=strategist' "$cad_dir/state/lane-worker-strat1/logs/worker.log" 2>/dev/null; then
    ok "the lane worker runs under the farm's strategist role"
  else
    bad "the lane worker did not start under role strategist"
  fi
  if grep -q '^GET /api/contribute/role-work?role=strategist&limit=50&instance=' "$cad_dir/paths" \
     && ! grep -q 'review-queue\|review-verdict' "$cad_dir/paths"; then
    ok "the strategist reads its own lane and never the review queue"
  else
    bad "the strategist did not read its own lane, or touched the review queue: $(tr '\n' ' ' <"$cad_dir/paths")"
  fi
fi
kill "$cad_stub_pid" 2>/dev/null || true
wait "$cad_stub_pid" 2>/dev/null || true

# ── a mounted token file reaches the review turn's own commands ───────────
# (hivecommons/hive#27875). A generated reviewer pod mounts its token outside
# ~/.config/hive and names it only in HIVE_REVIEWER_TOKEN_FILE. The agent here
# reads the pull request and delivers through the REAL hive-pr-read.sh and
# hive-review-verdict.sh: with the token in a mounted file, with the token in
# the worker's environment, and with a read-only token for the turn. In the
# first two the turn goes through the read-only broker and is told nothing
# about the worker's token (hivecommons/hive#27876).
tok_dir="$tmp/token-file"
mkdir -p "$tok_dir"
cat >"$tok_dir/stub.py" <<'PY'
import json, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse
port_file, log_file = sys.argv[1], sys.argv[2]
OK_ANSWER = {"ok": True, "status": "recorded", "perspective": "correctness", "head_sha": "abc1234abc1234", "recorded": True}
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _send(self, body, code=200):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def _auth(self):
        return self.headers.get("Authorization") in ("Bearer file-token", "Bearer github_pat_read")
    def do_GET(self):
        path = urlparse(self.path).path
        with open(log_file, "a") as f: f.write("GET " + path + " " + str(self.headers.get("Authorization")) + "\n")
        if path == "/api/contribute/role-trust":
            self._send({"allowed": True, "role": "reviewer", "github_username": "tester"})
        elif path == "/api/contribute/role-work":
            self._send({"role": "reviewer", "lane": "review_queue", "total": 1,
                        "items": [{"repo": "acme/widget", "number": 7, "head_sha": "abc1234abc1234", "title": "t"}]})
        elif path.startswith("/gh/"):
            time.sleep(1)
            self._send({})
        elif path == "/api/contribute/pr-read":
            self._send({"title": "t"} if self._auth() else {"error": "bad token"}, 200 if self._auth() else 401)
        elif path == "/api/contribute/role-repos":
            # The farm resolves its lane's repositories from the hive every
            # cycle (hivecommons/hive#28769): the catch-all {} below would
            # read as the hive's authoritative "no repository is served",
            # and no review turn would ever be taken.
            self._send({"role": "reviewer", "repos": ["acme/widget"]})
        else:
            self._send({})
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        with open(log_file, "a") as f: f.write(self.path + " " + str(self._auth()) + " " + str(body.get("outcome", "")) + "\n")
        if self.path.endswith("/review-verdict"):
            with open(log_file, "a") as f: f.write("review-model " + str(body["report"].get("review_model")) + "\n")
            self._send(OK_ANSWER if self._auth() else {"ok": False, "status": "unauthorized"}, 200 if self._auth() else 401)
        elif self.path.endswith("/claim"):
            self._send({"status": "claimed", "claim_ttl_s": 60, "claim": {"holder": "tester#" + body.get("instance", "")}})
        else:
            self._send({"ok": True, "status": "renewed"})
srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
printf 'file-token\n' >"$tok_dir/token"
cat >"$tok_dir/deliver.sh" <<SH
#!/bin/bash
[[ -z "\${HIVE_REVIEWER_TOKEN:-}" ]] || printf 'token\n' >"\$TOK_MARK.leak"
env >"\$TOK_MARK.env"
cat "\$HIVE_REVIEWER_TOKEN_FILE" >"\$TOK_MARK.told"
if [[ -n "\${HIVE_REVIEW_GITHUB_API:-}" ]]; then
  # Reads of the repository under review work; a write and another repository do
  # not. The stub is slow on these routes, so ps sees each command as it runs.
  ( while :; do ps -ww -axo command; sleep 0.1; done >"\$TOK_MARK.ps" 2>/dev/null ) &
  ps_pid=\$!
  curl -sS -H @"\$HIVE_REVIEW_GITHUB_HEADER" -o /dev/null -w 'read=%{http_code}\n' "\$HIVE_REVIEW_GITHUB_API/repos/acme/widget/pulls/7" >"\$TOK_MARK.api"
  curl -sS -H @"\$HIVE_REVIEW_GITHUB_HEADER" -o /dev/null -w 'write=%{http_code}\n' -X POST -d '{}' "\$HIVE_REVIEW_GITHUB_API/repos/acme/widget/issues/7/comments" >>"\$TOK_MARK.api"
  curl -sS -H @"\$HIVE_REVIEW_GITHUB_HEADER" -o /dev/null -w 'other=%{http_code}\n' "\$HIVE_REVIEW_GITHUB_API/repos/acme/secret" >>"\$TOK_MARK.api"
  curl -sS -o /dev/null -w 'nokey=%{http_code}\n' "\$HIVE_REVIEW_GITHUB_API/repos/acme/widget" >>"\$TOK_MARK.api"
  git ls-remote https://github.com/acme/widget.git >"\$TOK_MARK.git" 2>&1 || true
  kill "\$ps_pid" 2>/dev/null || true
  broker_dir="\$(dirname "\$HIVE_REVIEWER_TOKEN_FILE")"
  cp "\$broker_dir/pid" "\$TOK_MARK.pid"
  cp "\$broker_dir/log" "\$TOK_MARK.brokerlog"
  ls -l "\$broker_dir/key" "\$broker_dir/header" | cut -c1-10 | sort -u >"\$TOK_MARK.modes"
fi
"$TEST_DIR/hive-pr-read.sh" --repo acme/widget --number 7 >"\$TOK_MARK.read" 2>&1 || exit 1
jq -cn '{lane:"review-swarm",kind:"review",perspective:"correctness",verdict:"approve",repo:"acme/widget",number:7,head_sha:"abc1234abc1234",summary:"fine",findings:[],prs_opened:[],beads_filed:[]}' >"\$TOK_MARK.verdict"
HIVE_REVIEW_VERDICT_MAX_ATTEMPTS=1 HIVE_REVIEW_VERDICT_RETRY_BASE_S=0 \
  "$TEST_DIR/hive-review-verdict.sh" --repo acme/widget --number 7 --head abc1234abc1234 --verdict-file "\$TOK_MARK.verdict" >"\$TOK_MARK.out" 2>&1 || true
exit 0
SH
chmod +x "$tok_dir/deliver.sh"
printf 'github_pat_read\n' >"$tok_dir/ro-token"
for tok_case in mounted-file environment read-only; do
  tok_home="$tok_dir/$tok_case"
  mkdir -p "$tok_home/home"
  : >"$tok_home/requests"
  python3 -I "$tok_dir/stub.py" "$tok_home/port" "$tok_home/requests" &
  tok_stub_pid=$!
  for _ in $(seq 1 50); do [[ -s "$tok_home/port" ]] && break; sleep 0.1; done
  tok_from=(HIVE_REVIEWER_TOKEN_FILE="$tok_dir/token")
  [[ "$tok_case" == environment ]] && tok_from=(HIVE_REVIEWER_TOKEN=file-token)
  [[ "$tok_case" == read-only ]] && tok_from+=(HIVE_REVIEW_TURN_TOKEN_FILE="$tok_dir/ro-token")
  env -u HIVE_REVIEWER_TOKEN -u HIVE_REVIEWER_FARM_QUEUE_FILE -u HIVE_REVIEWER_FARM_GATE_FILE \
    "${tok_from[@]}" HOME="$tok_home/home" HIVE_URL="http://127.0.0.1:$(cat "$tok_home/port")" \
    HIVE_BROKER_GITHUB_API_URL="http://127.0.0.1:$(cat "$tok_home/port")/gh" \
    HIVE_BROKER_GITHUB_GIT_URL="http://127.0.0.1:$(cat "$tok_home/port")/gh" \
    HIVE_REVIEWER_FARM_STATE="$tok_home/state" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$tok_dir/deliver.sh" TOK_MARK="$tok_home/agent" HIVE_REVIEW_MODEL=glm-5.3 \
    "$FARM" worker tok1 --once >"$tok_home/out.log" 2>&1 || true
  if grep -q 'review-verdict True' "$tok_home/requests" && grep -q 'role-work/release True completed' "$tok_home/requests" &&
    [[ ! -e "$tok_home/agent.leak" && ! -e "$tok_home/state/turn-token-tok1" ]]; then
    ok "$tok_case token: the review turn delivers its verdict, without the token in its environment"
  else
    bad "$tok_case token: the review was not recorded: $(tail -3 "$tok_home/out.log" | tr '\n' ' ') $(tail -1 "$tok_home/agent.out" 2>/dev/null)"
  fi
  if grep -qx 'review-model glm-5.3' "$tok_home/requests"; then
    ok "$tok_case token: the delivered review names the worker's model"
  else
    bad "$tok_case token: model sent: $(grep '^review-model' "$tok_home/requests" | tr '\n' ' ')"
  fi
  if [[ "$tok_case" == read-only ]]; then
    if [[ "$(cat "$tok_home/agent.told")" == github_pat_read ]] &&
      grep -qx "HIVE_REVIEWER_TOKEN_FILE=$tok_dir/ro-token" "$tok_home/agent.env" &&
      ! grep -q 'HIVE_REVIEW_GITHUB_API=' "$tok_home/agent.env"; then
      ok "a read-only token is the one the review turn is told about"
    else
      bad "read-only token: $(grep -E 'TOKEN_FILE|HIVE_URL' "$tok_home/agent.env" | tr '\n' ' ')"
    fi
  else
    if ! grep -qE "file-token|$tok_dir/token|turn-token-" "$tok_home/agent.env" "$tok_home/agent.told"; then
      ok "$tok_case token: the review turn is told neither the worker's token nor its path"
    else
      bad "$tok_case token: the worker's token reached the turn: $(grep -hE "file-token|$tok_dir/token|turn-token-" "$tok_home/agent.env" | tr '\n' ' ')"
    fi
    if [[ "$(tr '\n' ' ' <"$tok_home/agent.api")" == "read=200 write=403 other=403 nokey=401 " ]] &&
      grep -q 'GET /gh/repos/acme/widget/pulls/7 Bearer file-token' "$tok_home/requests" &&
      grep -q "GET /gh/acme/widget.git/info/refs Basic $(printf 'x-access-token:file-token' | base64 | tr -d '\r\n')" "$tok_home/requests"; then
      ok "$tok_case token: the review turn reads the repository under review through the broker, and cannot write"
    else
      bad "$tok_case token: broker answers $(tr '\n' ' ' <"$tok_home/agent.api") requests: $(grep ' /gh' "$tok_home/requests" | tr '\n' ' ')"
    fi
    tok_key="$(cat "$tok_home/agent.told")"
    if [[ ${#tok_key} -ge 32 && "$(cat "$tok_home/agent.modes")" == "-rw-------" ]] &&
      grep -q 'curl .*127\.0\.0\.1:.*/github/repos/acme/widget' "$tok_home/agent.ps" &&
      grep -q 'git.remote-http.*127\.0\.0\.1:.*/git/acme/widget' "$tok_home/agent.ps" &&
      ! grep -qF "$tok_key" "$tok_home/agent.ps" "$tok_home/agent.brokerlog" "$tok_home/out.log" "$tok_home/agent.git" "$tok_home/agent.out"; then
      ok "$tok_case token: the broker's key is in no process's arguments and in no log"
    else
      bad "$tok_case token: the broker's key leaked, or its commands were not seen: modes=$(tr '\n' ' ' <"$tok_home/agent.modes") $(grep -lF "$tok_key" "$tok_home"/agent.* "$tok_home/out.log" | tr '\n' ' ') $(grep -c '127\.0\.0\.1' "$tok_home/agent.ps")"
    fi
    if [[ ! -e "$tok_home/state/review-turn/tok1-broker" ]] && ! kill -0 "$(cat "$tok_home/agent.pid")" 2>/dev/null; then
      ok "$tok_case token: the broker ends with the turn"
    else
      bad "$tok_case token: the broker outlived its turn"
    fi
  fi
  kill "$tok_stub_pid" 2>/dev/null || true
  wait "$tok_stub_pid" 2>/dev/null || true
done

# ── a new commit ends the review of the replaced head (hivecommons/hive#27819)
moved_dir="$tmp/moved"
mkdir -p "$moved_dir"
cat >"$moved_dir/stub.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse
port_file, log_file = sys.argv[1], sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _send(self, body, code=200):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def do_GET(self):
        path = urlparse(self.path).path
        if path == "/api/contribute/role-trust":
            self._send({"allowed": True, "role": "reviewer", "github_username": "tester"})
        elif path == "/api/contribute/role-work":
            self._send({"role": "reviewer", "lane": "review_queue", "total": 1,
                        "items": [{"repo": "acme/widget", "number": 7, "head_sha": "abc1234", "title": "t"}]})
        elif path == "/api/contribute/role-repos":
            # As the token stub above: the farm asks every cycle
            # (hivecommons/hive#28769), and the catch-all {} would answer
            # "no repository is served", so the replaced head's claim would
            # never be taken.
            self._send({"role": "reviewer", "repos": ["acme/widget"]})
        else:
            self._send({})
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        with open(log_file, "a") as f: f.write("POST " + self.path + " " + str(body.get("outcome", "")) + "\n")
        if self.path.endswith("/claim"):
            self._send({"status": "claimed", "claim_ttl_s": 60, "claim": {"holder": "tester#" + body.get("instance", "")}})
        elif self.path.endswith("/renew"):
            self._send({"status": "not_held", "withheld_reason": "review_head_moved"}, 409)
        else:
            self._send({"ok": True})
srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
open(port_file, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
printf '#!/bin/bash\nexec sleep 60\n' >"$moved_dir/slow.sh"
chmod +x "$moved_dir/slow.sh"
: >"$moved_dir/requests"
# The hang needs a worker short of CPU: it shares one CPU with the stub and five
# busy loops, and the timeout turns a hung worker into a failure, not a hung job.
moved_cpu="$(awk '/^Cpus_allowed_list/ { split($2, c, /[,-]/); print c[1] }' /proc/self/status)"
taskset -c "$moved_cpu" python3 -I "$moved_dir/stub.py" "$moved_dir/port" "$moved_dir/requests" &
moved_stub_pid=$!
for _ in $(seq 1 50); do [[ -s "$moved_dir/port" ]] && break; sleep 0.1; done
moved_hogs=()
for _ in 1 2 3 4 5; do
  taskset -c "$moved_cpu" timeout 40 bash -c 'while :; do :; done' &
  moved_hogs+=($!)
done
SECONDS=0
env -u HIVE_REVIEWER_FARM_QUEUE_FILE -u HIVE_REVIEWER_FARM_GATE_FILE \
  HIVE_URL="http://127.0.0.1:$(cat "$moved_dir/port")" HIVE_REVIEWER_TOKEN=test-token \
  HIVE_REVIEWER_FARM_STATE="$moved_dir/state" HIVE_REVIEWER_FARM_RENEW_SEC=1 \
  HIVE_REVIEWER_FARM_AGENT_CMD="$moved_dir/slow.sh" \
  taskset -c "$moved_cpu" "$FARM" worker moved1 --once >"$moved_dir/out.log" 2>&1 &
moved_worker=$!
for _ in $(seq 1 300); do kill -0 "$moved_worker" 2>/dev/null || break; sleep 0.1; done
kill -9 "$moved_worker" 2>/dev/null || true
wait "$moved_worker" 2>/dev/null || true
kill "${moved_hogs[@]}" 2>/dev/null || true
if (( SECONDS < 40 )) && grep -q 'a new commit replaced acme/widget#7' "$moved_dir/out.log" &&
  grep -q 'role-work/release' "$moved_dir/requests"; then
  ok "a new commit ends the review of the replaced head and frees the worker"
else
  bad "the review of a replaced head ran on (${SECONDS}s): $(tail -4 "$moved_dir/out.log" | tr '\n' ' ')"
fi
kill "$moved_stub_pid" 2>/dev/null || true
wait "$moved_stub_pid" 2>/dev/null || true

# ── a review turn holds no write credential (hivecommons/hive#27876) ────────
# The host has a write login everywhere a turn's tools would look for one.
ro="$tmp/read-only-turn"
mkdir -p "$ro/home"
printf '#!/bin/sh\necho username=worker\necho password=write-secret\n' >"$ro/helper.sh"
chmod +x "$ro/helper.sh"
HOME="$ro/home" git config --global credential.https://github.com.helper "$ro/helper.sh"
printf '#!/bin/sh\necho write-secret\n' >"$ro/askpass.sh"
chmod +x "$ro/askpass.sh"
printf 'write-secret\n' >"$ro/write-token"
printf 'github_pat_read-secret\n' >"$ro/read-token"
cat >"$ro/agent.sh" <<'STUB'
#!/bin/bash
{
  printf 'gh_env=%s\n' "${GH_TOKEN:-}${GITHUB_TOKEN:-}"
  printf 'gh_config=%s\n' "$(sed -n 's/^    oauth_token: //p' "${GH_CONFIG_DIR:-/nonexistent}/hosts.yml" 2>/dev/null)"
  printf 'token_cache=%s\n' "$(cat "${HIVE_AGENT_TOKEN_CACHE:-/nonexistent}" 2>/dev/null)"
  printf 'git=%s\n' "$(printf 'protocol=https\nhost=github.com\n\n' | git credential fill 2>/dev/null | sed -n 's/^password=//p')"
  printf 'hive_token_file=%s\n' "${HIVE_REVIEWER_TOKEN_FILE:-}"
  [[ "$1" != *"No GitHub login in this turn"* ]] || echo "told_no_login"
} >"$ENV_OUT"
"$MARK_DELIVERED" "$1"
STUB
chmod +x "$ro/agent.sh"

read_only_case() { # $1=case name, $2=role, $3=HIVE_REVIEW_TURN_TOKEN_FILE
  local queue="$queue_unreviewed" hive="http://127.0.0.1:1"
  if [[ "$2" == "scanner" ]]; then
    queue="$ro/queue-scanner.json"
    hive="$scanner_hive"
    printf '{"items":[{"repo":"acme/widget","number":91,"title":"t","source":"issue_lane"}]}\n' >"$queue"
  fi
  : >"$ro/$1.env"
  env HOME="$ro/home" GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 \
    GH_TOKEN=write-secret GITHUB_TOKEN= HIVE_AGENT_TOKEN_CACHE="$ro/write-token" \
    GIT_ASKPASS="$ro/askpass.sh" SSH_ASKPASS="$ro/askpass.sh" \
    HIVE_REVIEW_TURN_TOKEN_FILE="$3" HIVE_REVIEWER_FARM_ROLE="$2" \
    HIVE_REVIEWER_FARM_STATE="$ro/state-$1" HIVE_REVIEWER_FARM_QUEUE_FILE="$queue" \
    HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" HIVE_URL="$hive" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$ro/agent.sh" ENV_OUT="$ro/$1.env" \
    "$FARM" worker "ro-$1" --once >"$ro/$1.log" 2>&1
}
turn_saw() { # $1=case name, then the exact lines its agent must have recorded
  local name="$1"
  shift
  [[ "$(cat "$ro/$name.env")" == "$(printf '%s\n' "$@")" ]]
}

read_only_case nologin reviewer "" || true
if turn_saw nologin 'gh_env=' 'gh_config=review-turn-has-no-github-login' \
  'token_cache=review-turn-has-no-github-login' 'git=' \
  "hive_token_file=$ro/state-nologin/review-turn/ro-nologin-broker/key" 'told_no_login' &&
  grep -q 'WARNING: no read-only token is set' "$ro/nologin.log"; then
  ok "a reviewer turn gets none of the host's write login"
else
  bad "reviewer turn credentials: $(tr '\n' ' ' <"$ro/nologin.env") $(tail -3 "$ro/nologin.log" | tr '\n' ' ')"
fi
read_only_case readtoken reviewer "$ro/read-token" || true
if turn_saw readtoken 'gh_env=' 'gh_config=github_pat_read-secret' 'token_cache=github_pat_read-secret' \
  'git=github_pat_read-secret' "hive_token_file=$ro/read-token"; then
  ok "a configured read-only token is the only login a reviewer turn gets"
else
  bad "reviewer turn with a read token: $(tr '\n' ' ' <"$ro/readtoken.env") $(tail -3 "$ro/readtoken.log" | tr '\n' ' ')"
fi
ro_rc=0
read_only_case missing reviewer "$ro/no-such-token" || ro_rc=$?
if [[ "$ro_rc" == "78" && ! -s "$ro/missing.env" ]] && grep -q 'HIVE_REVIEW_TURN_TOKEN_FILE' "$ro/missing.log"; then
  ok "an unreadable read-only token refuses the worker instead of using the write login"
else
  bad "unreadable read token: rc=$ro_rc $(tail -3 "$ro/missing.log" | tr '\n' ' ')"
fi
# The scanner case needs a hub that grants its claim; the earlier stubs are
# stopped by now.
rm -f "$scanner_port_file"
python3 -I "$tmp/scanner-hub.py" "$scanner_port_file" "$scanner_claims_log" &
scanner_stub_pid=$!
for _ in $(seq 1 50); do
  [[ -s "$scanner_port_file" ]] && break
  sleep 0.1
done
scanner_hive="http://127.0.0.1:$(cat "$scanner_port_file" 2>/dev/null || echo 1)"
read_only_case scanner scanner "$ro/read-token" || true
if grep -qx 'gh_env=write-secret' "$ro/scanner.env" && grep -qx 'git=write-secret' "$ro/scanner.env"; then
  ok "a scanner turn keeps the login it pushes with"
else
  bad "scanner turn lost its login: $(tr '\n' ' ' <"$ro/scanner.env") $(tail -3 "$ro/scanner.log" | tr '\n' ' ')"
fi
kill "$scanner_stub_pid" 2>/dev/null || true
wait "$scanner_stub_pid" 2>/dev/null || true
scanner_stub_pid=""

# The lib is a sourced production script: name it and exercise it directly,
# because the wired inventory (bin/test_shell_scripts_wired.sh) does not count
# the farm's own source line (#26040; same as lib/lane-claims.sh above).
te="$tmp/turn-env-direct"
te_rc=0
mkdir -p "$te-broker"
printf 'turn-key\n' >"$te-broker/key"
printf 'Authorization: Bearer turn-key\n' >"$te-broker/header"
env -u HIVE_REVIEW_TURN_TOKEN_FILE bash -c '
  source "$1"
  review_turn_prompt_note acme/widget
  (review_turn_env "$2") && echo "started with nothing to read or deliver with"
  REVIEW_TURN_BROKER_PORT=4
  review_turn_env "$2" "$2-broker" acme/widget || exit 78
  printf "config=%s cache=%s ssh=%s token=%s\n" "$GH_CONFIG_DIR" \
    "$HIVE_AGENT_TOKEN_CACHE" "$GIT_SSH_COMMAND" "$(cat "$HIVE_AGENT_TOKEN_CACHE")"
  printf "hive=%s file=%s\n" "$HIVE_URL" "$HIVE_REVIEWER_TOKEN_FILE"
  for te_url in https://github.com/acme/widget.git git@github.com:acme/widget.git https://github.com/acme/widget-docs git@github.com:acme/other.git; do
    git ls-remote --get-url "$te_url"
  done
' _ "$TEST_DIR/lib/review-turn-env.sh" "$te" >"$te.out" 2>&1 || te_rc=$?
if [[ "$te_rc" == 0 && "$(tail -6 "$te.out")" == "$(printf '%s\n' \
  "config=$te/gh cache=$te/token ssh=false token=review-turn-has-no-github-login" \
  "hive=http://127.0.0.1:4/hive file=$te-broker/key" \
  'http://127.0.0.1:4/git/acme/widget.git' \
  'http://127.0.0.1:4/git/acme/widget.git' \
  'https://github.com/acme/widget-docs' 'https://github.com/acme/other.git')" ]] \
  && grep -q "No GitHub login in this turn" "$te.out" && ! grep -q 'started with nothing' "$te.out"; then
  ok "review-turn-env.sh sends only the repository under review through the broker, and refuses a turn with neither"
else
  bad "review-turn-env.sh direct: rc=$te_rc $(tr '\n' ' ' <"$te.out")"
fi

# What the operator sets as the read-only token must not be able to write. A
# stub answers for GitHub.
ts="$tmp/turn-scopes"
mkdir -p "$ts" "$ts/bin"
cat >"$ts/stub.py" <<'PY'
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
SCOPES = {"writer": "read:org, repo", "reader": "read:org, user:email", "none": ""}
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        self.send_response(200)
        name = self.headers.get("Authorization", "").replace("Bearer ", "")
        if name in SCOPES: self.send_header("X-OAuth-Scopes", SCOPES[name])
        self.send_header("Content-Length", "0")
        self.end_headers()
srv = HTTPServer(("127.0.0.1", 0), H)
open(sys.argv[1], "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 -I "$ts/stub.py" "$ts/port" &
ts_pid=$!
for _ in $(seq 1 50); do [[ -s "$ts/port" ]] && break; sleep 0.1; done
ts_got=""
for ts_token in writer reader none classic-unanswered github_pat_unanswered; do
  printf '%s\n' "$ts_token" >"$ts/$ts_token"
  if HIVE_REVIEW_TURN_SCOPE_API="http://127.0.0.1:$(cat "$ts/port")" HIVE_REVIEW_TURN_TOKEN_FILE="$ts/$ts_token" \
    bash -c 'source "$1"; review_turn_token_ok' _ "$TEST_DIR/lib/review-turn-env.sh" 2>"$ts/$ts_token.err"; then
    ts_got+="$ts_token=yes "
  else
    ts_got+="$ts_token=no "
  fi
done
kill "$ts_pid" 2>/dev/null || true
wait "$ts_pid" 2>/dev/null || true
if [[ "$ts_got" == "writer=no reader=yes none=yes classic-unanswered=no github_pat_unanswered=yes " ]] &&
  grep -q "can write (scope 'repo')" "$ts/writer.err" && grep -q 'did not say' "$ts/classic-unanswered.err" &&
  grep -q 'is fine-grained' "$ts/github_pat_unanswered.err"; then
  ok "only a token GitHub says is read-only, or a fine-grained one, is taken as the read-only token"
else
  bad "read-only token scopes: $ts_got $(cat "$ts"/*.err | tr '\n' ' ')"
fi
# No read-only token and no way to run the broker: refused with the reason, and
# never the worker's token instead.
ts_rc=0
ts_out="$(env -u HIVE_REVIEW_TURN_TOKEN_FILE bash -c '
  source "$1"; REVIEW_TURN_BROKER=/no/such/broker.js; review_turn_token_ok' _ "$TEST_DIR/lib/review-turn-env.sh" 2>&1)" || ts_rc=$?
if [[ "$ts_rc" != 0 && "$ts_out" == *HIVE_REVIEW_TURN_TOKEN_FILE* && "$ts_out" == *node* ]]; then
  ok "a worker with neither a read-only token nor a broker says what is missing"
else
  bad "no token and no broker: rc=$ts_rc $ts_out"
fi
# GitHub out of reach: the same rule, so an outage does not let a token in.
ts_got=""
for ts_token in reader github_pat_unanswered; do
  if HIVE_REVIEW_TURN_TOKEN_FILE="$ts/$ts_token" bash -c 'source "$1"; review_turn_token_ok' _ "$TEST_DIR/lib/review-turn-env.sh" 2>/dev/null; then
    ts_got+="$ts_token=yes "
  else
    ts_got+="$ts_token=no "
  fi
done
if [[ "$ts_got" == "reader=no github_pat_unanswered=yes " ]]; then
  ok "with GitHub out of reach only a fine-grained token is taken as read-only"
else
  bad "read-only token with GitHub out of reach: $ts_got"
fi
# Copilot keeps its own sign-in. A Copilot worker that could sign in only with
# the GitHub login a review turn does not get stops before it claims anything.
cat >"$ts/bin/copilot" <<SH
#!/bin/bash
printf '%s|%s|%s\n' "\${COPILOT_GITHUB_TOKEN:-}" "\${GITHUB_TOKEN:-}\${GH_TOKEN:-}" "\${HIVE_REVIEWER_TOKEN:-}" >>"$ts/copilot.calls"
[[ -n "\${COPILOT_GITHUB_TOKEN:-}\${GITHUB_TOKEN:-}\${GH_TOKEN:-}" || -e "$ts/logged-in" ]]
SH
chmod +x "$ts/bin/copilot"
copilot_worker() { # $1=case name, then the environment
  local name="$1"
  shift
  : >"$ts/copilot.calls"
  ts_rc=0
  env -u COPILOT_GITHUB_TOKEN GITHUB_TOKEN=write-secret GH_TOKEN=write-secret "$@" \
    HIVE_REVIEWER_FARM_AGENT_BIN="$ts/bin/copilot" HIVE_REVIEWER_FARM_AGENT_CMD= \
    HIVE_REVIEWER_FARM_STATE="$ts/state-$name" HIVE_REVIEWER_FARM_QUEUE_FILE="$ts/no-rows.json" \
    HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" \
    "$FARM" worker "cp-$name" --once >"$ts/$name.log" 2>&1 || ts_rc=$?
}
printf '{"items":[]}\n' >"$ts/no-rows.json"
copilot_worker nologin
if [[ "$ts_rc" == 78 && "$(cat "$ts/copilot.calls")" == "||" ]] &&
  grep -q 'Copilot cannot sign in from a review turn.*COPILOT_GITHUB_TOKEN' "$ts/nologin.log" &&
  [[ ! -e "$ts/state-nologin/review-turn/cp-nologin-broker" && ! -e "$ts/state-nologin/turn-token-cp-nologin" ]]; then
  ok "a Copilot reviewer with no sign-in of its own refuses to start and says why"
else
  bad "copilot without a sign-in: rc=$ts_rc calls=$(cat "$ts/copilot.calls") $(tail -2 "$ts/nologin.log" | tr '\n' ' ')"
fi
copilot_worker token COPILOT_GITHUB_TOKEN=model-only
ts_token_rc="$ts_rc" ts_token_calls="$(cat "$ts/copilot.calls")"
: >"$ts/logged-in"
copilot_worker stored
if [[ "$ts_token_rc" == 0 && -z "$ts_token_calls" && "$ts_rc" == 0 && "$(cat "$ts/copilot.calls")" == "||" ]]; then
  ok "a Copilot reviewer with its own token or a stored login starts"
else
  bad "copilot sign-in: token rc=$ts_token_rc calls=$ts_token_calls stored rc=$ts_rc $(tail -2 "$ts/stored.log" | tr '\n' ' ')"
fi
ts_kept="$(COPILOT_GITHUB_TOKEN=model-only GITHUB_TOKEN=write-secret HIVE_REVIEW_TURN_TOKEN_FILE="$ts/reader" bash -c '
  source "$1"; review_turn_env "$2" && printf "%s|%s" "$COPILOT_GITHUB_TOKEN" "${GITHUB_TOKEN-}"' _ "$TEST_DIR/lib/review-turn-env.sh" "$ts/turn")"
if [[ "$ts_kept" == "model-only|" ]]; then
  ok "a Copilot review turn keeps COPILOT_GITHUB_TOKEN and nothing else"
else
  bad "copilot turn environment: $ts_kept"
fi

# A header set for one owner outranks the host-wide reset, so the lib has to
# clear it by its own key. It is set in the repository's own config, which the
# filtered copy of the user's config does not cover.
th="$tmp/turn-env-header"
th_rc=0
git init -q "$th.repo"
git -C "$th.repo" config 'http.https://github.com/owner/.extraheader' \
  'AUTHORIZATION: basic write-login'
git -C "$th.repo" config 'http.https://github.com/owner/.cookiefile' \
  "$th.cookies"
th_header="$(env -u HIVE_REVIEW_TURN_TOKEN_FILE GIT_CONFIG_GLOBAL=/dev/null \
  GIT_CONFIG_NOSYSTEM=1 bash -c '
    source "$1"
    cd "$2.repo" || exit 1
    REVIEW_TURN_BROKER_PORT=4
    review_turn_env "$2" "$3" acme/widget || exit 78
    git config --get-urlmatch http.extraheader https://github.com/owner/repo.git
    git config --get-urlmatch http.cookiefile https://github.com/owner/repo.git
  ' _ "$TEST_DIR/lib/review-turn-env.sh" "$th" "$te-broker" 2>&1)" || th_rc=$?
if [[ "$th_rc" == 0 && -z "$th_header" ]]; then
  ok "a header or cookie file configured for one owner does not reach a review turn's git"
else
  bad "owner header or cookie file survived the review turn: rc=$th_rc got=$th_header"
fi

# The config scrub needs GIT_CONFIG_GLOBAL, which git before 2.32 ignores.
to="$tmp/turn-env-oldgit"
mkdir -p "$to.bin"
printf '#!/bin/sh\necho "git version 2.31.1"\n' >"$to.bin/git"
chmod +x "$to.bin/git"
to_rc=0
env -u HIVE_REVIEW_TURN_TOKEN_FILE PATH="$to.bin:$PATH" bash -c '
  source "$1"
  review_turn_env "$2" || exit 78
' _ "$TEST_DIR/lib/review-turn-env.sh" "$to" >"$to.out" 2>&1 || to_rc=$?
if [[ "$to_rc" == 78 ]] && grep -q 'git 2.32 or newer' "$to.out"; then
  ok "a git too old to scrub its config refuses the review turn"
else
  bad "old git was accepted for a review turn: rc=$to_rc $(tr '\n' ' ' <"$to.out")"
fi

# git also logs in through an askpass program, and through a token written into
# a url.<base>.insteadOf rule. The rest of the user's config stays.
tl="$tmp/turn-env-logins"
printf '#!/bin/sh\necho write-secret\n' >"$tl.askpass"
chmod +x "$tl.askpass"
git config -f "$tl.gitconfig" core.askPass "$tl.askpass"
git config -f "$tl.gitconfig" 'url.https://worker:write-secret@github.com/.insteadOf' \
  'https://github.com/'
git config -f "$tl.gitconfig" hive.kept yes
git config -f "$tl.gitconfig" http.cookieFile "$tl.cookies"
git config -f "$tl.gitconfig" 'http.https://github.com/.cookieFile' "$tl.cookies"
tl_rc=0
tl_out="$(env -u HIVE_REVIEW_TURN_TOKEN_FILE GIT_CONFIG_GLOBAL="$tl.gitconfig" \
  GIT_CONFIG_NOSYSTEM=1 GIT_ASKPASS="$tl.askpass" SSH_ASKPASS="$tl.askpass" \
  GIT_CONFIG_COUNT=1 \
  GIT_CONFIG_KEY_0='url.https://worker:env-secret@github.com/owner/.insteadOf' \
  GIT_CONFIG_VALUE_0='https://github.com/owner/' bash -c '
    source "$1"
    REVIEW_TURN_BROKER_PORT=4
    review_turn_env "$2" "$3" acme/widget || exit 78
    printf "askpass=%s\n" "${GIT_ASKPASS-}${SSH_ASKPASS-}"
    printf "url=%s\n" "$(git ls-remote --get-url https://github.com/owner/repo.git)"
    printf "password=%s\n" "$(printf "protocol=https\nhost=github.com\n\n" |
      git credential fill 2>/dev/null | sed -n "s/^password=//p")"
    printf "kept=%s\n" "$(git config --get hive.kept)"
    printf "cookies=%s\n" \
      "$(git config -f "$GIT_CONFIG_GLOBAL" --name-only --get-regexp cookiefile)"
  ' _ "$TEST_DIR/lib/review-turn-env.sh" "$tl" "$te-broker" 2>&1)" || tl_rc=$?
if [[ "$tl_rc" == 0 && "$tl_out" == "$(printf '%s\n' 'askpass=' \
  'url=https://github.com/owner/repo.git' 'password=' 'kept=yes' 'cookies=')" ]]; then
  ok "an askpass program, cookie file or token in an insteadOf rule does not log a review turn in"
else
  bad "git login survived the review turn: rc=$tl_rc $(tr '\n' ' ' <<<"$tl_out")"
fi

# -- A turn's clones go when the turn ends -------------------------------------
# Reviewers cloned into /tmp and left every clone there: 26 pods held 182 GB
# and the nodes evicted them. The agent stub makes clones where the prompt says
# and, like some models do anyway, directly in the temporary directory.
sc="$tmp/scratch"
mkdir -p "$sc/home" "$sc/tmp"
cat >"$sc/agent.sh" <<'STUB'
#!/bin/bash
printf 'tmpdir=%s\n' "${TMPDIR:-}" >"$ENV_OUT"
[[ "$1" != *"$TMPDIR"* ]] || echo "told" >>"$ENV_OUT"
[[ ! -e "$TMPDIR/from-last-turn" ]] || echo "saw_last_turn" >>"$ENV_OUT"
touch "$TMPDIR/from-last-turn"
mkdir -p "$TMPDIR/pr1/.git" "$TMPDIR/modcache/ro"
: >"$TMPDIR/modcache/ro/f"
chmod 500 "$TMPDIR/modcache/ro"
mkdir -p "$SWEEP/rev1/.git" "$SWEEP/rev2/repo/.git" "$SWEEP/notes"
[[ "${STUB_RC:-0}" == 0 ]] || exit "$STUB_RC"
"$MARK_DELIVERED" "$1"
STUB
chmod +x "$sc/agent.sh"
scratch_case() { # $1=case name, $2=HIVE_REVIEWER_FARM_SWEEP_DIR
  env HOME="$sc/home" GIT_CONFIG_NOSYSTEM=1 HIVE_REVIEW_TURN_TOKEN_FILE="$ro/read-token" \
    HIVE_REVIEWER_FARM_ROLE=reviewer HIVE_REVIEWER_FARM_STATE="$sc/state" \
    HIVE_REVIEWER_FARM_QUEUE_FILE="$queue_unreviewed" HIVE_REVIEWER_FARM_GATE_FILE="$gate_allow" \
    HIVE_URL="http://127.0.0.1:1" HIVE_REVIEWER_FARM_SWEEP_DIR="$2" SWEEP="$sc/tmp" \
    HIVE_REVIEWER_FARM_AGENT_CMD="$sc/agent.sh" ENV_OUT="$sc/$1.env" \
    "$FARM" worker sc --once >"$sc/$1.log" 2>&1 || true
}
sc_dir="$sc/state/review-turn/sc-scratch"
scratch_case off ""
if [[ "$(cat "$sc/off.env")" == "tmpdir=$sc_dir"$'\n'"told" && ! -e "$sc_dir" ]]; then
  ok "scratch: the turn's temporary directory is its own, the prompt names it, and it goes with its clones"
else
  bad "scratch: $(tr '\n' ' ' <"$sc/off.env") left: $(ls -A "$sc_dir" 2>/dev/null | tr '\n' ' ') $(tail -3 "$sc/off.log" | tr '\n' ' ')"
fi
if [[ -d "$sc/tmp/rev1/.git" && -d "$sc/tmp/rev2/repo/.git" ]]; then
  ok "scratch: without the sweep setting nothing else is touched"
else
  bad "scratch: checkouts outside the scratch directory went without the setting"
fi
# A worker killed mid-turn leaves its scratch directory behind; the next turn
# must not start over the killed turn's files (the stub records that it saw
# one as a third line, saw_last_turn).
mkdir -p "$sc_dir"
: >"$sc_dir/from-last-turn"
scratch_case start ""
if [[ "$(cat "$sc/start.env")" == "tmpdir=$sc_dir"$'\n'"told" ]]; then
  ok "scratch: what a killed turn left is gone before the next turn starts"
else
  bad "scratch: the next turn ran over the last turn's files: $(tr '\n' ' ' <"$sc/start.env")"
fi
STUB_RC=1 scratch_case failed ""
if [[ ! -e "$sc_dir" ]]; then ok "scratch: a review that failed leaves nothing either"; else bad "scratch: a failed review left $(ls -A "$sc_dir" | tr '\n' ' ')"; fi
mkdir -p "$sc/tmp/keep/.git" "$sc/tmp/keep/inner" "$sc/tmp/.hid/repo/.git" "$sc/tmp/plain/.hid/.git"
ln -s "$sc/tmp/keep" "$sc/tmp/link"
HIVE_REVIEWER_FARM_WORKDIR="$sc/tmp/keep/inner" scratch_case sweep "$sc/tmp"
if [[ ! -e "$sc/tmp/rev1" && ! -e "$sc/tmp/rev2" && ! -e "$sc/tmp/.hid" && ! -e "$sc/tmp/plain" &&
  -d "$sc/tmp/notes" && -d "$sc/tmp/keep/.git" && -L "$sc/tmp/link" ]]; then
  ok "sweep: leftover checkouts go, hidden ones too; other files, links and the checkout the worker runs from stay"
else
  bad "sweep: left $(ls -A "$sc/tmp" | tr '\n' ' ') $(tail -3 "$sc/sweep.log" | tr '\n' ' ')"
fi
sc_fn="$(sed -n '/^review_turn_dir()/p;/^turn_scratch_dir()/p;/^remove_tree()/,/^}/p;/^sweep_checkouts()/,/^}/p;/^end_turn_files()/,/^}/p' "$FARM")"
sc_left() { # $1=role, $2=exit status: is the scratch directory still there?
  mkdir -p "$sc/one/repo/.git"
  # ROLE, SWEEP_DIR and STATE are read by the farm functions pulled in below.
  # shellcheck disable=SC2034
  ( log() { :; }; ROLE="$1" SWEEP_DIR="" STATE="$sc"; eval "$sc_fn"; end_turn_files "$sc/one" "$2" )
  [[ -d "$sc/one" ]] && echo kept || echo gone
}
if [[ "$(sc_left scanner 1) $(sc_left scanner 0) $(sc_left reviewer 1)" == "kept gone gone" ]]; then
  ok "scratch: a turn that pushes keeps its files when it failed, until the next one starts"
else
  bad "scratch: scanner failed/ok, reviewer failed = $(sc_left scanner 1) $(sc_left scanner 0) $(sc_left reviewer 1)"
fi

printf '\n%d passed, %d failed\n' "$pass" "$fail"
[[ "$fail" == "0" ]]
