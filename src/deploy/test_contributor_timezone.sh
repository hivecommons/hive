#!/usr/bin/env bash
# The contributor container gets the host's time zone (hivecommons/hive#25504).
# Run: bash src/deploy/test_contributor_timezone.sh
set -uo pipefail

PASS=0
FAIL=0
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() { echo "  FAIL: $1"; [ $# -gt 1 ] && echo "        $2"; FAIL=$((FAIL + 1)); }

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
JUSTFILE="${ROOT}/Justfile"

echo "=== contributor container gets the host time zone (#25504) ==="

# 1. The container-run invocation passes TZ.
RUN_BLOCK="$(awk '/"\$RUNTIME" run -d/{inblock=1} inblock{print} inblock && /hive_image/{exit}' "$JUSTFILE")"
if ! grep -qF -- '-e HIVE_CONTAINER_NAME=' <<<"$RUN_BLOCK"; then
  fail "locate the contributor container-run invocation" "the anchors moved"
elif grep -qF -- '${HOST_TZ:+-e TZ="${HOST_TZ}"}' <<<"$RUN_BLOCK"; then
  pass "the run passes -e TZ from HOST_TZ"
else
  fail "the run passes -e TZ from HOST_TZ"
fi

# 2. The derivation, read from the Justfile and run with TZ set. The block is
# extracted by its content (HOST_TZ= through the esac that sanitises it), the
# same structural anchoring test_attach_hint_runtime.sh uses on the run block,
# not by marker comments.
SNIPPET="$(awk '/HOST_TZ="\$\{TZ:-\}"/{on=1} on{print} on && /esac/{exit}' "$JUSTFILE")"
if [ -z "$SNIPPET" ]; then
  fail "locate the host-tz derivation" "no HOST_TZ=... esac derivation in the Justfile"
else
  derive() { TZ="$1" bash -c "$SNIPPET"$'\n''printf %s "$HOST_TZ"'; }
  check() {
    local got
    got="$(derive "$1")"
    if [ "$got" = "$2" ]; then pass "TZ='$1' -> '$2'"; else fail "TZ='$1' -> '$2'" "got '$got'"; fi
  }
  check "Europe/Berlin" "Europe/Berlin"
  check ":America/New_York" "America/New_York"
  check "Etc/GMT+5" "Etc/GMT+5"
  check "/usr/share/zoneinfo/America/New_York" ""
  check "../../etc/passwd" ""
  check 'America/New_York;rm -rf /' ""
fi

echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
