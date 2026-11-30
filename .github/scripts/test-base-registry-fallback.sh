#!/usr/bin/env bash
# Exercises base-registry-fallback.sh with hermetic test doubles: no real
# docker, registry, or network is used. Each case gets its own GITHUB_ENV and
# GITHUB_OUTPUT files and asserts the retry decision the script made.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="${ROOT}/.github/scripts/base-registry-fallback.sh"
TMP_ROOT="${ROOT}/.github/.test-tmp"
mkdir -p "$TMP_ROOT"
TMP="$(mktemp -d "$TMP_ROOT/base-registry-fallback.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

MIRROR="mirror.gcr.io/library"
FALLBACK="docker.io/library"

failures=0
pass() { printf '  ok: %s\n' "$*"; }
bad() {
  printf '  FAIL: %s\n' "$*"
  failures=$((failures + 1))
}
expect_rc() {
  local want="$1" got="$2" msg="$3"
  if [ "$want" = "$got" ]; then
    pass "$msg"
  else
    bad "$msg (exit $got, want $want)"
  fi
}
assert_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then
    pass "$msg"
  else
    bad "$msg (missing '$needle')"
  fi
}
assert_not_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then
    bad "$msg (unexpected '$needle')"
  else
    pass "$msg"
  fi
}

RATE_LIMIT='ERROR: failed to solve: golang:1.27-alpine: failed to copy: httpReadSeeker: failed open: unexpected status code https://mirror.gcr.io/v2/library/golang/blobs/sha256:f958af8e: 429 Too Many Requests'
RESOLVE='ERROR: failed to solve: failed to resolve source metadata for mirror.gcr.io/library/golang:1.27-alpine@sha256:f2c872bc: failed to do request'
CODE_ERR='ERROR: failed to solve: process "/bin/sh -c go build ./..." did not complete successfully: exit code: 1'
DOCKERIO_429='ERROR: failed to solve: docker.io/library/golang: 429 Too Many Requests'

echo "match"
match() { bash "$SCRIPT" match <<<"$1"; }
match "$RATE_LIMIT"; expect_rc 0 $? "mirror blob GET 429 matches"
match "$RESOLVE"; expect_rc 0 $? "mirror source metadata failure matches"
match "$(printf 'pulling mirror.gcr.io/library/node\nerror: toomanyrequests: rate exceeded\n')"; expect_rc 0 $? "toomanyrequests on another line matches"
match "$CODE_ERR"; expect_rc 1 $? "a code failure does not match"
match "$DOCKERIO_429"; expect_rc 1 $? "a docker.io 429 does not match"
match "$(printf 'mirror.gcr.io/library/golang resolved\n%s\n' "$CODE_ERR")"; expect_rc 1 $? "mirror named but build failed in code does not match"
printf '%s\n' "$RATE_LIMIT" >"$TMP/log"
bash "$SCRIPT" match "$TMP/log"; expect_rc 0 $? "match reads a log file"

# Fake build command: records its args per call and fails with $FAKE_MSG
# while the BASE_REGISTRY build arg is the mirror.
BIN="$TMP/bin"
mkdir -p "$BIN"
cat >"$BIN/fake-build" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$CALLS"
for a in "$@"; do
  if [ "$a" = "BASE_REGISTRY=mirror.gcr.io/library" ]; then
    printf '%s\n' "$FAKE_MSG"
    exit 1
  fi
done
[ -n "${FAKE_ALWAYS_FAIL:-}" ] && { echo "$FAKE_MSG"; exit 1; }
echo "built"
SH
chmod +x "$BIN/fake-build"

# run_case NAME BASE_REGISTRY FAKE_MSG [VAR=VALUE ...]
run_case() {
  local name="$1" reg="$2" msg="$3"
  shift 3
  local dir="$TMP/$name"
  mkdir -p "$dir"
  : >"$dir/env"
  : >"$dir/calls"
  env CALLS="$dir/calls" FAKE_MSG="$msg" GITHUB_ENV="$dir/env" RUNNER_TEMP="$dir" \
    BASE_REGISTRY="$reg" "$@" \
    bash "$SCRIPT" run -- "$BIN/fake-build" --build-arg "BASE_REGISTRY=$reg" -t img . >"$dir/out" 2>&1
  echo $? >"$dir/rc"
}

echo "run"
run_case retry "$MIRROR" "$RATE_LIMIT"
expect_rc 0 "$(cat "$TMP/retry/rc")" "mirror 429 retries and the retry succeeds"
expect_rc 2 "$(wc -l <"$TMP/retry/calls" | tr -d ' ')" "build ran exactly twice"
assert_contains "$(sed -n 2p "$TMP/retry/calls")" "BASE_REGISTRY=$FALLBACK" "retry uses docker.io/library"
assert_contains "$(cat "$TMP/retry/env")" "BASE_REGISTRY=$FALLBACK" "later steps see docker.io/library"

run_case code "$MIRROR" "$CODE_ERR"
expect_rc 1 "$(cat "$TMP/code/rc")" "a code failure keeps its exit code"
expect_rc 1 "$(wc -l <"$TMP/code/calls" | tr -d ' ')" "a code failure is not retried"
assert_not_contains "$(cat "$TMP/code/env")" "BASE_REGISTRY" "a code failure leaves BASE_REGISTRY alone"

run_case dockerio "$FALLBACK" "$DOCKERIO_429" FAKE_ALWAYS_FAIL=1
expect_rc 1 "$(cat "$TMP/dockerio/rc")" "a build already on docker.io fails as before"
expect_rc 1 "$(wc -l <"$TMP/dockerio/calls" | tr -d ' ')" "a build already on docker.io is not retried"

run_case twice "$MIRROR" "$RATE_LIMIT" FAKE_ALWAYS_FAIL=1
expect_rc 1 "$(cat "$TMP/twice/rc")" "a failing retry fails the step"
expect_rc 2 "$(wc -l <"$TMP/twice/calls" | tr -d ' ')" "retry happens only once"

dir="$TMP/success"
mkdir -p "$dir"
: >"$dir/env"
env CALLS="$dir/calls" GITHUB_ENV="$dir/env" RUNNER_TEMP="$dir" BASE_REGISTRY="$FALLBACK" \
  bash "$SCRIPT" run -- "$BIN/fake-build" --build-arg "BASE_REGISTRY=$FALLBACK" . >"$dir/out" 2>&1
expect_rc 0 $? "a passing build passes through"
expect_rc 1 "$(wc -l <"$dir/calls" | tr -d ' ')" "a passing build runs once"

# Fake docker for `history`: prints $FAKE_RECORD for inspect and logs.
cat >"$BIN/docker" <<'SH'
#!/usr/bin/env bash
if [ "$1 $2 $3" = "buildx history inspect" ] || [ "$1 $2 $3" = "buildx history logs" ]; then
  printf '%s\n' "$FAKE_RECORD"
  exit 0
fi
exit 1
SH
chmod +x "$BIN/docker"

# history_case NAME BASE_REGISTRY RECORD
history_case() {
  local dir="$TMP/h-$1"
  mkdir -p "$dir"
  : >"$dir/env"
  : >"$dir/output"
  env PATH="$BIN:$PATH" FAKE_RECORD="$3" GITHUB_ENV="$dir/env" GITHUB_OUTPUT="$dir/output" \
    BASE_REGISTRY="$2" bash "$SCRIPT" history >"$dir/out" 2>&1
  echo $? >"$dir/rc"
}

echo "history"
history_case retry "$MIRROR" "$RATE_LIMIT"
expect_rc 0 "$(cat "$TMP/h-retry/rc")" "history: mirror 429 asks for a retry"
assert_contains "$(cat "$TMP/h-retry/output")" "retry=true" "history: retry=true output"
assert_contains "$(cat "$TMP/h-retry/env")" "BASE_REGISTRY=$FALLBACK" "history: switches BASE_REGISTRY"

history_case code "$MIRROR" "$CODE_ERR"
expect_rc 1 "$(cat "$TMP/h-code/rc")" "history: a code failure still fails"
assert_contains "$(cat "$TMP/h-code/output")" "retry=false" "history: retry=false output"
assert_not_contains "$(cat "$TMP/h-code/env")" "BASE_REGISTRY" "history: code failure leaves BASE_REGISTRY alone"

history_case dockerio "$FALLBACK" "$RATE_LIMIT"
expect_rc 1 "$(cat "$TMP/h-dockerio/rc")" "history: no retry when already on docker.io"
assert_contains "$(cat "$TMP/h-dockerio/output")" "retry=false" "history: docker.io gives retry=false"

if [ "$failures" -ne 0 ]; then
  echo "base-registry-fallback tests: $failures failure(s)"
  exit 1
fi
echo "base-registry-fallback tests: all passed"
