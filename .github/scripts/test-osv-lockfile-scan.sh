#!/usr/bin/env bash
# Self-test for the reusable OSV lockfile scan gate (#29540).
#
# The scan runner lives inline in .github/workflows/osv-lockfile-scan.yml
# between its BEGIN/END markers (the same trick as
# test-contributing-drift.py), so a caller's pinned SHA pins the runner too.
# This test pulls the runner out of the workflow file, runs it against a
# FAKE osv-scanner that records its arguments and exits with a scripted
# code, and asserts the exit-code mapping that IS the gate's contract:
#
#   scanner 0   (no vulnerabilities)          -> runner 0, clean message
#   scanner 1   (vulnerabilities found)       -> runner 1, ::error
#   scanner 128 (no packages found)           -> runner 0, ::notice no-op
#   scanner 127/130 (scanner broke)           -> runner propagates, ::error
#
# It also asserts the workflow ships the pieces the contract depends on:
# the workflow_call trigger, the read-only permission, the pinned download
# (version tag plus 64-hex sha256, verified by sha256sum), a SHA-pinned
# checkout, and the extra-args plumbing from the scan-args input. The
# DOWNLOAD itself is exercised separately (with the network) by
# osv-lockfile-scan-test.yml; this script is offline.
#
# Usage: bash .github/scripts/test-osv-lockfile-scan.sh   (from the repo root)
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORKFLOW="${ROOT}/.github/workflows/osv-lockfile-scan.yml"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/osv-lockfile-scan-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

failures=0
pass() { printf '  ok: %s\n' "$*"; }
bad() {
  printf '  FAIL: %s\n' "$*"
  failures=$((failures + 1))
}
assert_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then pass "$msg"; else bad "$msg (missing: $needle)"; fi
}
assert_exit() {
  local want="$1" got="$2" msg="$3"
  if [ "$want" = "$got" ]; then pass "$msg (exit $got)"; else bad "$msg (want exit $want, got $got)"; fi
}
assert_match() {
  local file="$1" pattern="$2" msg="$3"
  if grep -qE -- "$pattern" "$file"; then pass "$msg"; else bad "$msg (no line matches: $pattern)"; fi
}

printf '=== workflow ships its contract (#29540) ===\n\n'
[ -f "$WORKFLOW" ] || { echo "FAIL: $WORKFLOW does not exist"; exit 1; }
assert_match "$WORKFLOW" '^on:' "gate has a trigger block"
assert_match "$WORKFLOW" '^  workflow_call:' "gate is a reusable workflow"
assert_match "$WORKFLOW" '^permissions:' "gate declares permissions"
assert_match "$WORKFLOW" '^  contents: read' "gate needs only contents: read"
assert_match "$WORKFLOW" '^  OSV_SCANNER_VERSION: v[0-9]+\.[0-9]+\.[0-9]+$' "scanner version pinned as a release tag"
assert_match "$WORKFLOW" '^  OSV_SCANNER_SHA256: [0-9a-f]{64}$' "scanner checksum pinned as 64-hex sha256"
assert_match "$WORKFLOW" 'releases/download/\$\{OSV_SCANNER_VERSION\}/osv-scanner_linux_amd64' "download URL follows the pinned version"
assert_match "$WORKFLOW" 'sha256sum -c -' "download verified against the pinned checksum"
assert_match "$WORKFLOW" 'actions/checkout@[0-9a-f]{40}' "checkout action SHA-pinned"
assert_match "$WORKFLOW" 'OSV_SCANNER_BIN: \$\{\{ runner\.temp \}\}/osv-scanner' "scan step runs the installed binary"

printf '\n=== runner extracted from the workflow ===\n\n'
RUNNER="${TMP}/runner.sh"
awk '
  /^[[:space:]]*# BEGIN osv-lockfile-scan runner[[:space:]]*$/ {
    in_block = 1
    match($0, /^[[:space:]]*/)
    indent = RLENGTH
    next
  }
  /^[[:space:]]*# END osv-lockfile-scan runner[[:space:]]*$/ { in_block = 0 }
  in_block { print substr($0, indent + 1) }
' "$WORKFLOW" >"$RUNNER"
if [ ! -s "$RUNNER" ]; then
  echo "FAIL: no runner found between the BEGIN/END markers in $WORKFLOW"
  exit 1
fi
pass "runner extracted ($(wc -l <"$RUNNER") lines)"

# Lint the extracted runner when shellcheck is available, so the script the
# gate ships is held to the same warning severity as every other .sh here.
# --shell=bash because the runner is fed to `bash -s` and carries no
# shebang of its own.
if command -v shellcheck >/dev/null 2>&1; then
  if shellcheck --shell=bash "$RUNNER"; then pass "extracted runner passes shellcheck"; else bad "extracted runner has shellcheck findings"; fi
else
  echo "  skip: shellcheck not on PATH"
fi

# Fake osv-scanner: records its arguments, prints one scripted line, exits
# with the scripted code. The runner must not care about the output shape.
BIN="${TMP}/bin"
mkdir -p "$BIN"
cat >"${BIN}/osv-scanner" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"${FAKE_LOG:?}"
printf '%s\n' "${FAKE_STDOUT:-osv-scanner fake output}"
exit "${FAKE_EXIT:?}"
SH
chmod +x "${BIN}/osv-scanner"

invoke_runner() {
  # $1 = OSV_SCAN_EXTRA_ARGS, $2 = FAKE_EXIT, $3 = FAKE_STDOUT (optional)
  OSV_SCANNER_BIN="${BIN}/osv-scanner" \
    OSV_SCAN_EXTRA_ARGS="${1:-}" \
    FAKE_LOG="${TMP}/args.log" \
    FAKE_EXIT="$2" \
    FAKE_STDOUT="${3:-}" \
    bash "$RUNNER" >"${TMP}/out" 2>&1
  RUNNER_RC=$?
}
output() { cat "${TMP}/out"; }

printf '\n=== exit-code mapping is the gate ===\n\n'

: >"${TMP}/args.log"
invoke_runner '' 0 'no vulnerabilities found'
assert_exit 0 "$RUNNER_RC" "clean scan passes the gate"
assert_contains "$(output)" "free of known vulnerabilities" "clean scan says so"
assert_contains "$(cat "${TMP}/args.log")" "scan source --recursive ./" "scanner invoked recursively on the checkout"

: >"${TMP}/args.log"
invoke_runner '' 1 'GHSA-fake: vulnerable-package 1.0.1'
assert_exit 1 "$RUNNER_RC" "vulnerabilities found fail the gate"
assert_contains "$(output)" "::error" "findings are an error annotation"

: >"${TMP}/args.log"
invoke_runner '' 128 'no packages found'
assert_exit 0 "$RUNNER_RC" "no supported lockfile (128) passes as a no-op"
assert_contains "$(output)" "::notice" "no-op is a notice, not an error"
assert_contains "$(output)" "no supported lockfile found" "no-op says why"

: >"${TMP}/args.log"
invoke_runner '' 127 'general error'
assert_exit 127 "$RUNNER_RC" "scanner general error (127) propagates"
assert_contains "$(output)" "::error" "scanner error is an error annotation"

: >"${TMP}/args.log"
invoke_runner '' 130 'non result related error'
assert_exit 130 "$RUNNER_RC" "non-result error (130) propagates"

printf '\n=== extra scan args reach the scanner ===\n\n'

: >"${TMP}/args.log"
invoke_runner $'--lockfile=requirements.txt:requirements-ci.txt\n--x-exclude=vendor' 0
assert_contains "$(cat "${TMP}/args.log")" \
  "scan source --recursive ./ --lockfile=requirements.txt:requirements-ci.txt --x-exclude=vendor" \
  "one input line becomes one scanner argument, after the recursive scan"

: >"${TMP}/args.log"
invoke_runner '' 0
args="$(cat "${TMP}/args.log")"
assert_contains "$args" "scan source --recursive ./" "empty input adds no arguments"
if grep -qF -- "--lockfile" <<<"$args"; then bad "empty input leaked an argument"; else pass "empty input adds nothing"; fi

printf '\n=== the runner fails closed without a scanner ===\n\n'
OSV_SCAN_EXTRA_ARGS='' FAKE_LOG="${TMP}/args.log" FAKE_EXIT=0 \
  env -u OSV_SCANNER_BIN bash "$RUNNER" >"${TMP}/out" 2>&1
assert_exit 1 "$?" "missing OSV_SCANNER_BIN fails the runner"
assert_contains "$(cat "${TMP}/out")" "OSV_SCANNER_BIN" "failure names the missing variable"

printf '\nChecked the osv-lockfile-scan gate contract: %d failure(s).\n' "$failures"
[ "$failures" -eq 0 ]
