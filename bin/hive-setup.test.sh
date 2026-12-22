#!/bin/bash
# hive-setup.test.sh — tests for hive-setup.sh's secret ingestion (#26058).
#
# The installer itself cannot run in CI (apt-get, Docker Engine, /opt/hive),
# so HIVE_SETUP_PARSE_ONLY is the documented seam: the script stops after
# argument parsing, secret resolution and validation, and reports the SOURCE
# of each secret (argv/env/none) — never the value. What is asserted:
#
#   - the environment form works with no flags at all; before #26058 the
#     script exited here with "ERROR: --gh-token is required", which is what
#     pushed operators to put the PAT on the command line;
#   - a secret passed as a flag draws a warning naming the ps(1)/shell-history
#     exposure and the env-var alternative;
#   - argv wins over env when both are given (escape-hatch precedence);
#   - no token from any source and no terminal on stdin still fails loudly,
#     with an error that names the environment form;
#   - the parse-only summary never echoes a secret value back.
#
# The interactive `read -rs` prompt is guarded by [[ -t 0 ]] precisely so a
# piped invocation (the curl|bash form) cannot consume script bytes as a
# token; that makes it untestable without a pty, so it is covered by the
# non-TTY failure path below instead.
set -euo pipefail

TEST_DIR="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="$TEST_DIR/hive-setup.sh"

pass=0
fail=0
ok()  { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s\n' "$1"; }

# run_setup [VAR=value...] bash-invocation... — wraps the script in a clean
# secret environment (the contributor host's own tokens can never affect a
# verdict) and stops it at the parse-only seam. VAR=value words placed before
# the bash invocation become environment assignments, exactly as `env` reads
# them.
run_setup() {
  env -u HIVE_GITHUB_TOKEN -u HIVE_DASHBOARD_TOKEN -u ANTHROPIC_API_KEY \
    HIVE_SETUP_PARSE_ONLY=1 "$@" </dev/null
}

tmp="$(mktemp -d)"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

# ── 1. environment form: no flags, no warning, token resolved ──────────────
out="$(run_setup HIVE_GITHUB_TOKEN=ghp_env_only_test bash "$SCRIPT" --repo org/acme 2>"$tmp/err")"
if [[ "$(sed -n 's/^gh-token=//p' <<<"$out")" == "env" ]]; then
  ok "HIVE_GITHUB_TOKEN alone satisfies the token requirement"
else
  bad "env-only run did not report gh-token=env: $(tr '\n' ' ' <<<"$out")"
fi
if [[ ! -s "$tmp/err" ]]; then
  ok "env-only run emits no warning"
else
  bad "env-only run warned on stderr: $(cat "$tmp/err")"
fi

# ── 2. argv flags still work, but warn and name the alternative ────────────
out="$(run_setup bash "$SCRIPT" --repo org/acme --gh-token ghp_argv_test \
  --dashboard-token dash_argv_test 2>"$tmp/err")"
if [[ "$(sed -n 's/^gh-token=//p' <<<"$out")" == "argv" \
  && "$(sed -n 's/^dashboard-token=//p' <<<"$out")" == "argv" ]]; then
  ok "argv flags keep working (escape hatch)"
else
  bad "argv run did not report both secrets as argv: $(tr '\n' ' ' <<<"$out")"
fi
if grep -q -- "--gh-token" "$tmp/err" && grep -q "HIVE_GITHUB_TOKEN" "$tmp/err" \
  && grep -q "ps(1)" "$tmp/err"; then
  ok "argv secrets warn about ps(1) exposure and the env alternative"
else
  bad "argv-secret warning missing or incomplete: $(cat "$tmp/err")"
fi

# ── 3. argv wins over env when both are supplied ───────────────────────────
out="$(run_setup HIVE_GITHUB_TOKEN=ghp_env_loses bash "$SCRIPT" --repo org/acme \
  --gh-token ghp_argv_wins 2>/dev/null)"
if [[ "$(sed -n 's/^gh-token=//p' <<<"$out")" == "argv" ]]; then
  ok "an explicit flag takes precedence over the environment"
else
  bad "argv precedence broken: $(tr '\n' ' ' <<<"$out")"
fi

# ── 4. optional secrets resolve from their env vars too ────────────────────
out="$(run_setup HIVE_GITHUB_TOKEN=ghp_env_only_test \
  HIVE_DASHBOARD_TOKEN=dash_env_test ANTHROPIC_API_KEY=sk_env_test \
  bash "$SCRIPT" --repo org/acme 2>/dev/null)"
if [[ "$(sed -n 's/^dashboard-token=//p' <<<"$out")" == "env" \
  && "$(sed -n 's/^anthropic-key=//p' <<<"$out")" == "env" ]]; then
  ok "HIVE_DASHBOARD_TOKEN and ANTHROPIC_API_KEY resolve from the environment"
else
  bad "optional-secret env resolution broken: $(tr '\n' ' ' <<<"$out")"
fi

# ── 5. no token anywhere, stdin not a TTY: loud failure, env form named ────
rc=0
run_setup bash "$SCRIPT" --repo org/acme >"$tmp/out" 2>"$tmp/err" || rc=$?
if [[ "$rc" -eq 1 ]]; then
  ok "a piped run with no token fails instead of hanging on a prompt"
else
  bad "no-token run exited $rc, want 1"
fi
if grep -q "HIVE_GITHUB_TOKEN" "$tmp/out"; then
  ok "the no-token error names the HIVE_GITHUB_TOKEN form"
else
  bad "no-token error does not name the env form: $(cat "$tmp/out")"
fi

# ── 6. missing --repo usage line shows the env form, not --gh-token ────────
rc=0
run_setup HIVE_GITHUB_TOKEN=ghp_env_only_test bash "$SCRIPT" >"$tmp/out" 2>"$tmp/err" || rc=$?
if [[ "$rc" -eq 1 ]] && grep '^Usage:' "$tmp/out" | grep -q "HIVE_GITHUB_TOKEN"; then
  ok "the missing-repo usage line documents the env-var form"
else
  bad "missing-repo usage line wrong (rc=$rc): $(cat "$tmp/out")"
fi

# ── 7. the summary never echoes a secret value back ────────────────────────
out="$(run_setup HIVE_GITHUB_TOKEN=ghp_env_only_test \
  HIVE_DASHBOARD_TOKEN=dash_env_test ANTHROPIC_API_KEY=sk_env_test \
  bash "$SCRIPT" --repo org/acme --gh-token ghp_argv_test 2>/dev/null)"
if ! grep -qE "ghp_env_only_test|ghp_argv_test|dash_env_test|sk_env_test" <<<"$out"; then
  ok "parse-only output carries no secret values"
else
  bad "parse-only output leaked a secret value: $(tr '\n' ' ' <<<"$out")"
fi

printf '\n%d passed, %d failed\n' "$pass" "$fail"
(( fail == 0 ))
