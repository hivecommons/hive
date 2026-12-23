#!/usr/bin/env bash
# Exhaustive Spin verification of lane-claims.pml — every property, every run.
#
# Each row of the matrix below carries an EXPECTED verdict:
#   pass — the property must hold (0 errors); a violation fails this script.
#   fail — a KNOWN counterexample exists (documented design gap or open bug;
#          see README.md). The run must still find it: if a "fail" row stops
#          failing, either the model no longer encodes the gap or the shipped
#          behavior changed. Either way, a human must look, so this exits
#          nonzero.
#
# Requirements: spin (>= 6.x, the Bell Labs model checker) and a C compiler.
set -u

cd "$(dirname "$0")" || exit 2

SPIN=${SPIN:-spin}
if ! command -v "$SPIN" >/dev/null 2>&1; then
    echo "error: spin not found (install: apt-get install spin / brew install spin)" >&2
    exit 2
fi
if ! "$SPIN" -V 2>/dev/null | grep -q "Spin Version"; then
    echo "error: '$SPIN -V' does not look like the Spin model checker" >&2
    exit 2
fi
CC=${CC:-}
if [ -z "$CC" ]; then
    CC=$(command -v gcc || command -v cc) || { echo "error: no C compiler" >&2; exit 2; }
fi
PAN_DEPTH=${PAN_DEPTH:-500000}

workdir=$(mktemp -d)
trap 'rm -rf "$workdir"' EXIT

failures=0
printf '%-28s %-10s %-10s %12s\n' "RUN" "EXPECT" "RESULT" "STATES"
printf '%-28s %-10s %-10s %12s\n' "---" "------" "------" "------"

# run <name> <expect:pass|fail> <spin-defines> <cc-extra> <pan-args>
run() {
    local name=$1 expect=$2 defines=$3 ccextra=$4 panargs=$5
    local dir="$workdir/$name"
    mkdir -p "$dir"
    # shellcheck disable=SC2086
    if ! (cd "$dir" && "$SPIN" -a $defines "$OLDPWD/lane-claims.pml" >/dev/null 2>&1 &&
          "$CC" -O2 -DCOLLAPSE $ccextra -o pan pan.c >/dev/null 2>&1); then
        printf '%-28s %-10s %-10s %12s\n' "$name" "$expect" "BUILD-ERR" "-"
        failures=$((failures + 1))
        return
    fi
    local out
    # shellcheck disable=SC2086
    out=$(cd "$dir" && ./pan -m"$PAN_DEPTH" $panargs 2>&1)
    local states result verdict
    states=$(printf '%s\n' "$out" | sed -n 's/^ *\([0-9.e+]*\) states, stored.*/\1/p' | head -1)
    if printf '%s\n' "$out" | grep -q "errors: 0"; then
        result=pass
    elif printf '%s\n' "$out" | grep -Eq "errors: [1-9]"; then
        result=fail
    else
        result=inconclusive
    fi
    if [ "$result" = "$expect" ]; then
        verdict=$result
    else
        verdict="UNEXPECTED-$result"
        failures=$((failures + 1))
    fi
    printf '%-28s %-10s %-10s %12s\n' "$name" "$expect" "$verdict" "${states:-?}"
}

SAFETY="-DSAFETY -DNOCLAIM"

# --- properties expected to HOLD -------------------------------------------
# P1: at most one live holder per item, and a "held" refusal always names a
#     live holder (a lapsed record never blocks; #25906's lane contract).
run p1_single_holder     pass ""                    "$SAFETY" ""
run p2_held_names_live   pass "-DMON_HELD"          "$SAFETY" ""
# P3: the per-instance fan-out and the per-login fleet cap — minting worker
#     instance strings cannot reset the grant's max_runners count.
run p3_fleet_cap         pass "-DCAPS -DMON_CAP"    "$SAFETY" ""
# P4: an item released after a push is not re-offered until its head moves
#     or the settle window lapses.
run p4_settle_gate       pass "-DMON_SETTLE"        "$SAFETY" ""
# P5: a claim on a gone item (issue closed / PR merged) is never extended:
#     renew answers item_gone and releases it, and the lane listing sweeps
#     it (hivecommons/hive#25952, fixed by #25961).
run p5_gone_not_extended pass "-DMON_GONE"          "$SAFETY" ""

# --- witnesses expected to FAIL --------------------------------------------
# The durable ledger's lock timeout: a process that cannot take the flock
# serves its claim process-locally, so two processes can answer "claimed"
# for the same item (#25906's availability-over-consistency tradeoff).
run w_lock_timeout       fail "-DLOCK_TIMEOUT"      "$SAFETY" ""
# A close (issue closed / PR merged) releases nothing: the claim record
# lives on to its TTL, and a renewing holder can extend it past that
# (hivecommons/hive#25952).
run w_close_keeps_claim  fail "-DMON_CLOSE"         "$SAFETY" ""

echo
if [ "$failures" -ne 0 ]; then
    echo "FORMAL VERIFICATION: $failures run(s) diverged from the expected verdicts."
    exit 1
fi
echo "FORMAL VERIFICATION: all runs matched their expected verdicts."
