#!/usr/bin/env bash
# Behavioural tests for bin/git-credential-hive.sh.
# Run: bash bin/test_git_credential_hive.sh
#
# #4289 regression harness: git uses the SAME credential helper for
# fetch/clone and push, and the credential protocol's `get` operation cannot
# distinguish them. The helper used to exit 1 in ADVISORY/ISSUES_ONLY/
# NO_GITHUB modes (and the sub-L3 ACMM fallback), which blocked every git
# READ for advisory agents — agents whose entire job is reading the repo.
# These tests EXECUTE the helper and assert that `get` now returns a
# credential in those modes (write-prevention is server-side: the per-agent
# token at those tiers has no contents:write, so GitHub 403s any push), while
# the security-critical refusals that DO still apply — no per-agent token
# file, empty token file, non-https protocols (audit H3) — stay fail-closed.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
HELPER="${REPO_ROOT}/bin/git-credential-hive.sh"

PASS=0
FAIL=0

WORK="$(mktemp -d "${REPO_ROOT}/.git-credential-hive.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

TOKEN_CACHE="${WORK}/token"
echo "ghs_stubtoken" >"$TOKEN_CACHE"

# Unique agent name so /tmp/.hive-mode-<agent> from a real deployment can
# never shadow the HIVE_AGENT_MODE env var the harness sets.
TEST_AGENT="cred-harness-$$"

# The unique name alone is not enough on a live per-UID hive: the helper
# derives AGENT from /var/run/hive/uid-map.json whenever it runs as a
# per-agent UID (>= 2001) — deliberately ignoring HIVE_AGENT, which an agent
# could spoof. Run there, the harness's own UID resolved to the REAL agent
# name, and the helper read that agent's live /tmp/.hive-mode-<agent> instead
# of the mode each case sets — so the mode-notice assertions passed or failed
# with the host's deployment state, not the code. Stub `id -u` to report a
# sub-2001 UID so the helper takes the HIVE_AGENT/HIVE_AGENT_MODE path the
# harness controls; every other `id` invocation passes through.
STUB_BIN="${WORK}/bin"
mkdir -p "$STUB_BIN"
REAL_ID="$(command -v id)"
cat >"$STUB_BIN/id" <<EOF
#!/bin/sh
if [ "\${1:-}" = "-u" ] && [ \$# -eq 1 ]; then echo 1000; exit 0; fi
exec "$REAL_ID" "\$@"
EOF
chmod +x "$STUB_BIN/id"

# run_helper <mode> <acmm> <token_file> <stdin> -- <helper args...>
# Echoes "exit=<code>\n<combined stdout+stderr>" for the assertions below.
run_helper() {
  local mode="$1" acmm="$2" token_file="$3" stdin="$4"; shift 4
  [ "${1:-}" = "--" ] && shift
  local out rc
  out="$(
    printf '%b' "$stdin" | \
    PATH="${STUB_BIN}:${PATH}" \
    HIVE_AGENT="$TEST_AGENT" \
    HIVE_AGENT_MODE="$mode" \
    HIVE_ACMM_LEVEL="$acmm" \
    HIVE_AGENT_TOKEN_CACHE="$token_file" \
    bash "$HELPER" "$@" 2>&1
  )"
  rc=$?
  printf 'exit=%d\n%s\n' "$rc" "$out"
}

# assert <name> <result> <want>
# want format: "exit=<code> ::: <glob over combined output>"
assert() {
  local name="$1" result="$2" want="$3"
  local want_exit="${want%% ::: *}"
  local want_glob="${want#* ::: }"
  local got_exit got_out
  got_exit="$(printf '%s\n' "$result" | head -n1)"
  got_out="$(printf '%s\n' "$result" | tail -n +2)"
  # Glob matching on the RHS is intentional (want_glob is a pattern).
  # shellcheck disable=SC2053
  if [ "$got_exit" = "$want_exit" ] && [[ "$got_out" == $want_glob ]]; then
    PASS=$((PASS + 1))
    echo "PASS: $name"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: $name"
    echo "  want: $want"
    echo "  got:  $got_exit output: $got_out"
  fi
}

GET_STDIN='protocol=https\nhost=github.com\n\n'

# ── #4289: `get` must return a credential in sub-push-capable modes ──
assert "ADVISORY mode + get returns a credential (the read path, #4289)" \
  "$(run_helper ADVISORY 2 "$TOKEN_CACHE" "$GET_STDIN" -- get)" \
  "exit=0 ::: *username=x-access-token*password=ghs_stubtoken*"
assert "ISSUES_ONLY mode + get returns a credential" \
  "$(run_helper ISSUES_ONLY 1 "$TOKEN_CACHE" "$GET_STDIN" -- get)" \
  "exit=0 ::: *username=x-access-token*password=ghs_stubtoken*"
assert "NO_GITHUB mode + get returns a credential (token delivery is the gate)" \
  "$(run_helper NO_GITHUB 0 "$TOKEN_CACHE" "$GET_STDIN" -- get)" \
  "exit=0 ::: *username=x-access-token*password=ghs_stubtoken*"
assert "ACMM L2 fallback (no mode) + get returns a credential" \
  "$(run_helper "" 2 "$TOKEN_CACHE" "$GET_STDIN" -- get)" \
  "exit=0 ::: *username=x-access-token*password=ghs_stubtoken*"

# ── the notice replaces the hard block: agents must see WHY a push 403s ──
assert "ADVISORY mode emits the read-only notice (no silent 403 loops)" \
  "$(run_helper ADVISORY 2 "$TOKEN_CACHE" "$GET_STDIN" -- get)" \
  "exit=0 ::: *READ-ONLY*rejected by GitHub*"
assert "ACMM L2 fallback emits the read-only notice" \
  "$(run_helper "" 2 "$TOKEN_CACHE" "$GET_STDIN" -- get)" \
  "exit=0 ::: *READ-ONLY*rejected by GitHub*"
assert "push-capable mode emits no notice" \
  "$(run_helper CONTRIBUTOR 4 "$TOKEN_CACHE" "$GET_STDIN" -- get)" \
  "exit=0 ::: *username=x-access-token*"
PUSHCAP_OUT="$(run_helper CONTRIBUTOR 4 "$TOKEN_CACHE" "$GET_STDIN" -- get | tail -n +2)"
if [[ "$PUSHCAP_OUT" == *"READ-ONLY"* ]]; then
  FAIL=$((FAIL + 1))
  echo "FAIL: push-capable mode wrongly emitted the read-only notice"
else
  PASS=$((PASS + 1))
  echo "PASS: push-capable mode has no read-only notice text"
fi

# ── the audit-log append must never leak into the agent's transcript ──
# The helper appends one line to /var/run/hive-metrics/token-access.jsonl on
# every `get`. On a per-UID hive that directory is 0755 dev:node by design
# (#4044) and the file is not pre-created, so the append's REDIRECTION fails.
# `>> f 2>/dev/null` only mutes the printf — the shell reports a failed
# redirection on its own stderr — so every clone/fetch/push showed
# "git-credential-hive.sh: line N: .../token-access.jsonl: Permission denied"
# in the agent's pane. The harness has no /var/run/hive-metrics either, so the
# same redirection fails here and this assertion reproduces the leak exactly.
LEAK_OUT="$(run_helper CONTRIBUTOR 4 "$TOKEN_CACHE" "$GET_STDIN" -- get | tail -n +2)"
if [[ "$LEAK_OUT" == *"token-access.jsonl"* ]] || [[ "$LEAK_OUT" == *"Permission denied"* ]] || [[ "$LEAK_OUT" == *"No such file"* ]]; then
  FAIL=$((FAIL + 1))
  echo "FAIL: audit-log append failure leaked into helper output"
  echo "  got: $LEAK_OUT"
else
  PASS=$((PASS + 1))
  echo "PASS: audit-log append failure is silent (no token-access.jsonl noise)"
fi

# ── refusals that MUST stay fail-closed (audit H3) ──
assert "missing per-agent token file refuses loudly (H3: no shared-cache fallback)" \
  "$(run_helper ADVISORY 2 "${WORK}/no-such-token" "$GET_STDIN" -- get)" \
  "exit=1 ::: *git push blocked*scoped GitHub token not available*"
assert "HIVE_AGENT_TOKEN_CACHE unset refuses loudly" \
  "$(run_helper ADVISORY 2 "" "$GET_STDIN" -- get)" \
  "exit=1 ::: *git push blocked*"

EMPTY_TOKEN="${WORK}/empty-token"
: >"$EMPTY_TOKEN"
assert "empty token file yields no credential" \
  "$(run_helper ADVISORY 2 "$EMPTY_TOKEN" "$GET_STDIN" -- get)" \
  "exit=1 ::: *"

# ── #20222: a hive with no GitHub repository names the relays ──
# HIVE_NO_GITHUB_FORGE only changes the wording of a refusal that already
# exits 1; it never hands out a credential and never changes the path where a
# scoped token exists.
# The helper only runs for GitHub hosts, so it names the host it refuses and
# points at the relays for the hive's own repos; push only for a push mode.
assert "no-GitHub Forgejo hive, push mode, missing token: refused, names host and relays, no token fault" \
  "$(HIVE_NO_GITHUB_FORGE=forgejo run_helper ISSUES_AND_PRS 4 "${WORK}/no-such-token" "$GET_STDIN" -- get)" \
  "exit=1 ::: *no GitHub repository (forge: forgejo)*no credential for github.com*hive-clone --repo*hive-push-branch*not a token fault*"
NOGH_RO="$(HIVE_NO_GITHUB_FORGE=forgejo run_helper ADVISORY 2 "${WORK}/no-such-token" "$GET_STDIN" -- get)"
if [[ "$NOGH_RO" == "exit=1"* && "$NOGH_RO" == *"hive-clone --repo"* && "$NOGH_RO" != *"hive-push-branch"* \
  && "$NOGH_RO" != *"password="* && "$NOGH_RO" != *"token delivery is repaired"* ]]; then
  PASS=$((PASS + 1))
  echo "PASS: no-GitHub Forgejo hive, read-only mode: refused without naming hive-push-branch"
else
  FAIL=$((FAIL + 1))
  echo "FAIL: no-GitHub Forgejo hive, read-only mode: refused without naming hive-push-branch"
  echo "  got:  $NOGH_RO"
fi
assert "no-GitHub Forgejo hive, empty token: refused with the same wording" \
  "$(HIVE_NO_GITHUB_FORGE=forgejo run_helper ADVISORY 2 "$EMPTY_TOKEN" "$GET_STDIN" -- get)" \
  "exit=1 ::: *no GitHub repository (forge: forgejo)*"
NOGH_GENERIC="$(HIVE_NO_GITHUB_FORGE=gitlab run_helper ADVISORY 2 "" "$GET_STDIN" -- get)"
if [[ "$NOGH_GENERIC" == "exit=1"* && "$NOGH_GENERIC" == *"forge: gitlab"* \
  && "$NOGH_GENERIC" != *"hive-clone"* && "$NOGH_GENERIC" != *"password="* ]]; then
  PASS=$((PASS + 1))
  echo "PASS: no-GitHub non-Forgejo hive is refused with the generic hint"
else
  FAIL=$((FAIL + 1))
  echo "FAIL: no-GitHub non-Forgejo hive is refused with the generic hint"
  echo "  got:  $NOGH_GENERIC"
fi
assert "HIVE_NO_GITHUB_FORGE does not change the path where a scoped token exists" \
  "$(HIVE_NO_GITHUB_FORGE=forgejo run_helper ADVISORY 2 "$TOKEN_CACHE" "$GET_STDIN" -- get)" \
  "exit=0 ::: *username=x-access-token*password=ghs_stubtoken*"

# ── protocol / host handling unchanged ──
NONHTTPS_RESULT="$(run_helper CONTRIBUTOR 4 "$TOKEN_CACHE" 'protocol=ssh\nhost=github.com\n\n' -- get)"
NONHTTPS_EXIT="$(printf '%s\n' "$NONHTTPS_RESULT" | head -n1)"
NONHTTPS_OUT="$(printf '%s\n' "$NONHTTPS_RESULT" | tail -n +2)"
if [ "$NONHTTPS_EXIT" = "exit=0" ] && [[ "$NONHTTPS_OUT" != *"password="* ]]; then
  PASS=$((PASS + 1))
  echo "PASS: non-https protocol gets no credential"
else
  FAIL=$((FAIL + 1))
  echo "FAIL: non-https protocol gets no credential"
  echo "  got:  $NONHTTPS_EXIT output: $NONHTTPS_OUT"
fi
assert "GHE host is echoed back, not hardcoded github.com" \
  "$(run_helper ADVISORY 2 "$TOKEN_CACHE" 'protocol=https\nhost=ghe.example.com\n\n' -- get)" \
  "exit=0 ::: *host=ghe.example.com*password=ghs_stubtoken*"
assert "store op emits no credential" \
  "$(run_helper ADVISORY 2 "$TOKEN_CACHE" "$GET_STDIN" -- store)" \
  "exit=0 ::: *"

# store/erase must never leak the token to stdout
STORE_OUT="$(run_helper ADVISORY 2 "$TOKEN_CACHE" "$GET_STDIN" -- store | tail -n +2)"
if [[ "$STORE_OUT" == *"ghs_stubtoken"* ]]; then
  FAIL=$((FAIL + 1))
  echo "FAIL: store op leaked the token: $STORE_OUT"
else
  PASS=$((PASS + 1))
  echo "PASS: store op does not leak the token"
fi

# #6287: the helper must never write the durable audit log itself. It drops
# one event file per `get` into the hive-ingested spool (write-then-rename,
# 0640 so only the hive's group can read it) and the log path does not appear
# in the helper at all. Production deliberately has no environment override
# for the spool path, so redirect the constant in a temporary copy, the same
# way gh-wrapper.test.sh redirects CONTRIBUTOR_MODE_MARKER.
SPOOL="${WORK}/token-access-events"
AUDIT_LOG="${WORK}/token-access.jsonl"
mkdir -p "$SPOOL"
HELPER_COPY="${WORK}/git-credential-hive-spool.sh"
sed "s|TOKEN_ACCESS_SPOOL=\"/var/run/hive-metrics/token-access-events\"|TOKEN_ACCESS_SPOOL=\"${SPOOL}\"|" "$HELPER" >"$HELPER_COPY"
if ! grep -q "TOKEN_ACCESS_SPOOL=\"${SPOOL}\"" "$HELPER_COPY"; then
  FAIL=$((FAIL + 1))
  echo "FAIL: could not redirect TOKEN_ACCESS_SPOOL in the test copy (helper constant changed?)"
else
  SPOOL_OUT="$(
    printf '%b' "$GET_STDIN" | \
    HIVE_AGENT="$TEST_AGENT" HIVE_AGENT_MODE=ADVISORY HIVE_ACMM_LEVEL=2 \
    HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE" \
    bash "$HELPER_COPY" get 2>&1
  )"
  EVENTS=("$SPOOL"/*.json)
  if [[ "$SPOOL_OUT" == *"password=ghs_stubtoken"* ]] && [ -f "${EVENTS[0]:-}" ] && [ "${#EVENTS[@]}" -eq 1 ]; then
    PASS=$((PASS + 1))
    echo "PASS: get drops exactly one event into the spool"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: get did not drop exactly one spool event (found: ${EVENTS[*]:-none}); output: $SPOOL_OUT"
  fi
  if [ -f "${EVENTS[0]:-}" ] && grep -q '"op":"git-credential"' "${EVENTS[0]}" \
     && grep -q "\"agent\":\"${TEST_AGENT}\"" "${EVENTS[0]}" \
     && grep -q '"host":"github.com"' "${EVENTS[0]}"; then
    PASS=$((PASS + 1))
    echo "PASS: spool event records op, agent and host"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: spool event content is wrong: $(cat "${EVENTS[0]:-/dev/null}" 2>/dev/null)"
  fi
  rm -f "${SPOOL}"/*.json "${SPOOL}"/*.tmp 2>/dev/null || true
  HOSTILE_STDIN=$'protocol=https\nhost=github.com","agent":"reviewer\\path\n\n'
  HOSTILE_OUT="$(
    printf '%b' "$HOSTILE_STDIN" | \
    HIVE_AGENT="$TEST_AGENT" HIVE_AGENT_MODE=ADVISORY HIVE_ACMM_LEVEL=2 \
    HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE" \
    bash "$HELPER_COPY" get 2>&1
  )"
  HOSTILE_EVENTS=("$SPOOL"/*.json)
  if [ -f "${HOSTILE_EVENTS[0]:-}" ] \
    && python3 -m json.tool "${HOSTILE_EVENTS[0]}" >/dev/null \
    && grep -Fq "\"agent\":\"${TEST_AGENT}\"" "${HOSTILE_EVENTS[0]}" \
    && grep -Fq 'reviewer' "${HOSTILE_EVENTS[0]}"
  then
    PASS=$((PASS + 1))
    echo "PASS: hostile credential host is JSON-encoded without forging the agent"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: hostile credential host did not produce safe JSON: $(cat "${HOSTILE_EVENTS[0]:-/dev/null}" 2>/dev/null)"
  fi
  EVENTS=("$SPOOL"/*.json)
  if ! compgen -G "${SPOOL}/*.tmp" >/dev/null; then
    PASS=$((PASS + 1))
    echo "PASS: no half-written .tmp event left behind"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: a .tmp event was left in the spool"
  fi
  EVENT_MODE="$(stat -c '%a' "${EVENTS[0]:-/dev/null}" 2>/dev/null || stat -f '%OLp' "${EVENTS[0]:-/dev/null}" 2>/dev/null || echo '?')"
  if [ "$EVENT_MODE" = "640" ]; then
    PASS=$((PASS + 1))
    echo "PASS: spool event is 0640 regardless of the caller's umask"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: spool event mode is ${EVENT_MODE}, want 640"
  fi
  if [ ! -e "$AUDIT_LOG" ] && ! grep -q "token-access.jsonl" "$HELPER"; then
    PASS=$((PASS + 1))
    echo "PASS: helper never opens the durable audit log (only the hive writes it)"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: helper touched or references the durable audit log path"
  fi
  # An unwritable spool must not break the credential flow: the audit relay
  # fails silent, the credential still flows (#4043 stderr-hygiene contract).
  chmod 500 "$SPOOL"
  RO_OUT="$(
    printf '%b' "$GET_STDIN" | \
    HIVE_AGENT="$TEST_AGENT" HIVE_AGENT_MODE=ADVISORY HIVE_ACMM_LEVEL=2 \
    HIVE_AGENT_TOKEN_CACHE="$TOKEN_CACHE" \
    bash "$HELPER_COPY" get 2>&1
  )"
  chmod 700 "$SPOOL"
  if [[ "$RO_OUT" == *"password=ghs_stubtoken"* ]] && [[ "$RO_OUT" != *"Permission denied"* ]]; then
    PASS=$((PASS + 1))
    echo "PASS: unwritable spool neither blocks the credential nor leaks EACCES to stderr"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: unwritable spool changed helper behaviour: $RO_OUT"
  fi
fi

echo
echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ] || exit 1
